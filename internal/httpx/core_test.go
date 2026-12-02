// Parity: n/a (tests of the Router, Writer, Recover and Tracker building blocks; contract tests are TestC_*)
package httpx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

type routerVector struct {
	RedirectSlashes bool `json:"redirect_slashes"`
	Cases           []struct {
		Method   string   `json:"method"`
		Path     string   `json:"path"`
		Status   int      `json:"status"`
		Body     string   `json:"body"`
		Allow    []string `json:"allow"`
		Location *string  `json:"location"`
	} `json:"cases"`
}

func vectorRouter() *Router {
	rt := NewRouter()
	rt.Get("/health", func(w *Writer, r *http.Request) { _ = WriteJSON(w, 200, []byte(`{"ok":1}`), nil) })
	rt.Post("/v1/chat", func(w *Writer, r *http.Request) { _ = WriteJSON(w, 200, []byte(`{"ok":1}`), nil) })
	rt.Get("/v1/models/{mid:path}", func(w *Writer, r *http.Request) {
		_ = WriteJSON(w, 200, obj("mid", Param(r, "mid")).Bytes(), nil)
	})
	rt.Handle([]string{"GET", "POST", "DELETE"}, "/multi", func(w *Writer, r *http.Request) { _ = WriteJSON(w, 200, []byte(`{"ok":1}`), nil) })
	return rt
}

// The recorded Starlette/FastAPI router behaviour (router_vectors.json) is reproduced with redirect_slashes on.
func TestRouter_matches_recorded_fastapi_vectors(t *testing.T) {
	var v routerVector
	readVectors(t, "router_vectors.json", &v)
	rt := vectorRouter()
	rt.RedirectSlashes = v.RedirectSlashes
	for _, c := range v.Cases {
		req := httptest.NewRequest(c.Method, "http://127.0.0.1:9103"+c.Path, nil)
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		res := rec.Result()
		if res.StatusCode != c.Status {
			t.Errorf("%s %s: status %d, want %d", c.Method, c.Path, res.StatusCode, c.Status)
		}
		if c.Method != "HEAD" && rec.Body.String() != c.Body {
			t.Errorf("%s %s: body %q, want %q", c.Method, c.Path, rec.Body.String(), c.Body)
		}
		var allow []string
		if a := res.Header.Get("Allow"); a != "" {
			for _, m := range strings.Split(a, ",") {
				allow = append(allow, strings.TrimSpace(m))
			}
			sort.Strings(allow)
		}
		if strings.Join(allow, ",") != strings.Join(c.Allow, ",") {
			t.Errorf("%s %s: Allow %v, want %v", c.Method, c.Path, allow, c.Allow)
		}
		loc := res.Header.Get("Location")
		if (c.Location == nil && loc != "") || (c.Location != nil && loc != *c.Location) {
			t.Errorf("%s %s: Location %q, want %v", c.Method, c.Path, loc, c.Location)
		}
	}
}

// With RedirectSlashes off (the default, and the dashboard's redirect_slashes=False) nothing redirects.
func TestRouter_no_slash_redirect_and_no_implicit_head_by_default(t *testing.T) {
	rt := vectorRouter()
	for _, tc := range []struct {
		m, p string
		st   int
	}{{"GET", "/health/", 404}, {"GET", "/v1/models", 404}, {"HEAD", "/health", 405}, {"GET", "/health", 200}} {
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, httptest.NewRequest(tc.m, tc.p, nil))
		if rec.Code != tc.st || rec.Header().Get("Location") != "" {
			t.Errorf("%s %s: %d loc=%q want %d without redirect", tc.m, tc.p, rec.Code, rec.Header().Get("Location"), tc.st)
		}
	}
}

func TestRouter_first_partial_match_wins_but_later_full_match_is_preferred(t *testing.T) {
	rt := NewRouter()
	rt.Get("/a", func(w *Writer, r *http.Request) { _ = WriteJSON(w, 200, []byte(`{"route":"get"}`), nil) })
	rt.Handle([]string{"POST", "PUT"}, "/{p:path}", func(w *Writer, r *http.Request) { _ = WriteJSON(w, 200, []byte(`{"route":"catch"}`), nil) })
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, httptest.NewRequest("POST", "/a", nil))
	if !strings.Contains(rec.Body.String(), "catch") {
		t.Fatalf("later full match must win over the earlier partial one: %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	rt.ServeHTTP(rec, httptest.NewRequest("DELETE", "/a", nil))
	if rec.Code != 405 || rec.Header().Get("Allow") != "GET" {
		t.Fatalf("first partial match answers 405: %d %q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestWriter_commit_semantics(t *testing.T) {
	rec := httptest.NewRecorder()
	w := NewWriter(rec)
	w.WriteHeader(201)
	w.WriteHeader(500) // ignored
	if w.Committed() {
		t.Fatal("WriteHeader alone must not commit")
	}
	if w.Superfluous() != 1 || w.Status() != 201 {
		t.Fatalf("superfluous=%d status=%d", w.Superfluous(), w.Status())
	}
	if n, _ := w.Write(nil); n != 0 || w.Committed() {
		t.Fatal("an empty write must not commit")
	}
	var order []string
	w.OnCommit(func(*Writer) { order = append(order, "outer") })
	w.OnCommit(func(*Writer) { order = append(order, "inner") })
	if _, err := w.Write([]byte("x")); err != nil || !w.Committed() {
		t.Fatal("first byte commits")
	}
	if strings.Join(order, ",") != "inner,outer" {
		t.Fatalf("hooks must run last-registered first: %v", order)
	}
	if rec.Code != 201 {
		t.Fatalf("underlying status %d", rec.Code)
	}
	if err := w.Fail(502, nil, []byte("late")); err != ErrCommitted {
		t.Fatalf("Fail after commit must return ErrCommitted, got %v", err)
	}
	w.OnCommit(func(*Writer) { t.Error("hook registered after commit must not run") })
	w.Finish()
}

func TestWriter_fail_replaces_staged_response_before_commit(t *testing.T) {
	rec := httptest.NewRecorder()
	w := NewWriter(rec)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Keep", "1")
	w.WriteHeader(200)
	if err := WriteJSON(w, 429, []byte(`{"e":1}`), http.Header{"Retry-After": {"30"}}); err != nil {
		t.Fatal(err)
	}
	res := rec.Result()
	if res.StatusCode != 429 || res.Header.Get("Content-Type") != "application/json" || res.Header.Get("X-Keep") != "1" || res.Header.Get("Retry-After") != "30" {
		t.Fatalf("unexpected replaced response: %d %v", res.StatusCode, res.Header)
	}
	if rec.Body.String() != `{"e":1}` {
		t.Fatalf("body %q", rec.Body.String())
	}
}

func TestWriter_underlying_WriteHeader_called_exactly_once(t *testing.T) {
	srv := listen(t, HandlerFunc(func(w *Writer, r *http.Request) {
		w.WriteHeader(200)
		w.WriteHeader(404)
		_, _ = w.Write([]byte("a"))
		w.WriteHeader(500)
		_, _ = w.Write([]byte("b"))
	}))
	res, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || readAll(t, res.Body) != "ab" {
		t.Fatalf("status %d", res.StatusCode)
	}
}

func TestRecover_envelope_and_abort_semantics(t *testing.T) {
	var logs int
	h := Recover(RecoverOptions{})(HandlerFunc(func(w *Writer, r *http.Request) { panic("boom") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != 500 || rec.Body.String() != "Internal Server Error" {
		t.Fatalf("default panic reply: %d %q", rec.Code, rec.Body)
	}
	h = Recover(RecoverOptions{Respond: func(w *Writer, r *http.Request) {
		logs++
		_ = WriteJSON(w, 500, OpenAIErrorBody("Internal server error", "api_error"), nil)
	}})(HandlerFunc(func(w *Writer, r *http.Request) { panic("boom") }))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != 500 || logs != 1 || !strings.Contains(rec.Body.String(), "api_error") {
		t.Fatalf("custom panic reply: %d %q", rec.Code, rec.Body)
	}
	// ErrAbortHandler is always re-panicked.
	h = Recover(RecoverOptions{})(HandlerFunc(func(w *Writer, r *http.Request) { panic(http.ErrAbortHandler) }))
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler {
				t.Fatalf("ErrAbortHandler must propagate, got %v", v)
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
	}()
	// A panic after the first byte aborts the connection instead of writing an envelope.
	h = Recover(RecoverOptions{})(HandlerFunc(func(w *Writer, r *http.Request) {
		_, _ = w.Write([]byte("partial"))
		panic("late")
	}))
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler {
				t.Fatalf("panic after commit must abort the handler, got %v", v)
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
	}()
}

func TestRecover_over_a_real_server_truncates_after_commit(t *testing.T) {
	srv := listen(t, Recover(RecoverOptions{})(HandlerFunc(func(w *Writer, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: 1\n\n"))
		w.Flush()
		panic("late")
	})))
	res, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b := make([]byte, 64)
	n, _ := res.Body.Read(b)
	if string(b[:n]) != "data: 1\n\n" {
		t.Fatalf("first chunk %q", b[:n])
	}
	if _, err := res.Body.Read(b); err == nil {
		t.Fatal("the connection must be cut so the client sees an error, not a clean EOF")
	}
}

func TestTracker_drain_accounting(t *testing.T) {
	tr := NewTracker()
	release := make(chan struct{})
	entered := make(chan struct{}, 8)
	h := tr.Middleware()(HandlerFunc(func(w *Writer, r *http.Request) {
		entered <- struct{}{}
		<-release
	}))
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
		}()
	}
	for i := 0; i < 5; i++ {
		<-entered
	}
	if tr.InFlight() != 5 {
		t.Fatalf("in flight %d", tr.InFlight())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	if err := tr.Wait(ctx); err == nil {
		t.Fatal("Wait must time out while requests are in flight")
	}
	cancel()
	close(release)
	ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := tr.Wait(ctx); err != nil {
		t.Fatalf("Wait after drain: %v", err)
	}
	wg.Wait()
	if tr.InFlight() != 0 {
		t.Fatal("in flight must return to zero")
	}
	end := tr.Begin()
	end()
	end() // idempotent
	if tr.InFlight() != 0 {
		t.Fatal("end must be idempotent")
	}
}

func TestStack_wraps_first_layer_outermost(t *testing.T) {
	var order []string
	mk := func(n string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, n)
				next.ServeHTTP(w, r)
			})
		}
	}
	s := Stack{{"a", mk("a")}, {"b", mk("b")}, {"c", mk("c")}}
	s.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { order = append(order, "h") })).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if strings.Join(order, "") != "abch" || strings.Join(s.Names(), "") != "abc" {
		t.Fatalf("order %v", order)
	}
}
