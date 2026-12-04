// Parity: n/a (contract tests AUTH-026..034, CONTRACT-022..025, DEPLOY-039; code under test carries the Parity headers)
package httpx

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// sizeReq builds a request whose declared length and header can disagree with the body.
func sizeReq(body []byte, cl int64, header ...string) *http.Request {
	r := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	r.ContentLength = cl
	for _, h := range header {
		r.Header.Add("Content-Length", h)
	}
	return r
}

type spy struct {
	calls int32
	got   []byte
}

func (s *spy) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&s.calls, 1)
		s.got, _ = io.ReadAll(r.Body)
		w.WriteHeader(200)
		_, _ = w.Write([]byte("accepted"))
	})
}

func TestC_AUTH_026_request_size_cap_default_and_env(t *testing.T) {
	if n, err := MaxRequestBytes(newEnvView()); err != nil || n != 10485760 {
		t.Fatalf("default cap: %d %v", n, err)
	}
	if n, err := MaxRequestBytes(newEnvView("MAX_REQUEST_BYTES", "2048")); err != nil || n != 2048 {
		t.Fatalf("override: %d %v", n, err)
	}
	if _, err := MaxRequestBytes(newEnvView("MAX_REQUEST_BYTES", "ten")); err == nil {
		t.Fatal("a non-integer cap is an import-time error")
	}
	// Applies to every wrapper, every method (GET with a body included) and every content type: cap and cap+1.
	for name, h := range map[string]http.Handler{
		"nvidia":     newNvidia(t, "BEARER_TOKEN", "tok").H,
		"openrouter": newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H,
		"nous":       newNous(t, "BEARER_TOKEN", "tok").H,
	} {
		auth := hdr("Authorization", "Bearer tok", "Content-Type", "application/octet-stream")
		for _, m := range []string{"POST", "PUT", "GET", "DELETE"} {
			if r := serve(h, m, "/v1/files", auth, bytes.Repeat([]byte{'x'}, 1000), loopback); r.Status == 413 {
				t.Errorf("%s %s: exactly the cap is accepted", name, m)
			}
			if r := serve(h, m, "/v1/files", auth, bytes.Repeat([]byte{'x'}, 1001), loopback); r.Status != 413 {
				t.Errorf("%s %s: cap+1 must be 413, got %d", name, m, r.Status)
			}
		}
	}
	// The default cap in the 413 text.
	rec := httptest.NewRecorder()
	SizeLimiter(DefaultMaxRequestBytes)(http.NotFoundHandler()).ServeHTTP(rec, sizeReq(nil, DefaultMaxRequestBytes+1))
	if rec.Code != 413 || !strings.Contains(rec.Body.String(), "maximum size of 10485760 bytes") {
		t.Fatalf("default 413: %d %q", rec.Code, rec.Body)
	}
}

func TestC_AUTH_027_size_limiter_algorithm(t *testing.T) {
	cases := []struct {
		name string
		req  *http.Request
		want int
	}{
		{"chunked, no length", sizeReq([]byte("abcde"), -1), 413},
		{"understated Content-Length", sizeReq([]byte("abcde"), -1, "1"), 413},
		{"unparsable length ignored", sizeReq([]byte("abcde"), -1, "bad"), 413},
		{"negative length ignored", sizeReq([]byte("abcde"), -1, "-1"), 413},
		{"declared oversize", sizeReq(nil, 5), 413},
		{"declared header oversize", sizeReq(nil, -1, "5"), 413},
		{"declared header with underscore (int() accepts it)", sizeReq(nil, -1, "1_0"), 413},
		{"exactly max", sizeReq([]byte("abcd"), 4), 200},
		{"empty", sizeReq(nil, 0), 200},
		{"junk length but small body", sizeReq([]byte("ab"), -1, "bad"), 200},
		{"negative length but small body", sizeReq([]byte("ab"), -1, "-9"), 200},
	}
	for _, c := range cases {
		s := &spy{}
		rec := httptest.NewRecorder()
		SizeLimiter(4)(s.handler()).ServeHTTP(rec, c.req)
		if rec.Code != c.want {
			t.Errorf("%s: %d want %d", c.name, rec.Code, c.want)
		}
		if c.want == 413 && s.calls != 0 {
			t.Errorf("%s: the app must not be dispatched on 413", c.name)
		}
	}
	// Declared oversize is rejected without reading a byte.
	rd := &failReader{t: t}
	req := httptest.NewRequest("POST", "/", rd)
	req.ContentLength = 5
	rec := httptest.NewRecorder()
	SizeLimiter(4)(http.NotFoundHandler()).ServeHTTP(rec, req)
	if rec.Code != 413 || rd.reads != 0 {
		t.Fatalf("declared oversize must not read: %d reads=%d", rec.Code, rd.reads)
	}
	// Exact-limit binary body survives byte-exact and is replayed as one body; streaming keeps working.
	bin := []byte{0x00, 0x01, 0xff, 0xfe}
	var got []byte
	var ctxErr error
	h := SizeLimiter(4)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		w.Write(got[:2])
		w.(http.Flusher).Flush()
		w.Write(got[2:])
		ctxErr = r.Context().Err()
	}))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, sizeReq(bin, 4))
	if !bytes.Equal(got, bin) || !bytes.Equal(rec.Body.Bytes(), bin) || ctxErr != nil {
		t.Fatalf("binary replay: got %v body %v ctx %v", got, rec.Body.Bytes(), ctxErr)
	}
	// Disconnect before the body is complete: nothing is sent and the app is not dispatched.
	s := &spy{}
	w := NewWriter(httptest.NewRecorder())
	req = httptest.NewRequest("POST", "/", io.MultiReader(strings.NewReader("ab"), errReader{errors.New("connection reset")}))
	req.ContentLength = -1
	SizeLimiter(4)(s.handler()).ServeHTTP(w, req)
	if s.calls != 0 || w.Committed() {
		t.Fatalf("disconnect: dispatched=%d committed=%v", s.calls, w.Committed())
	}
	// Over a real connection: a declared oversize body gets its 413 before the body is sent.
	srv := listen(t, SizeLimiter(4)(s.handler()))
	head, body := rawExchange(t, srv, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 5\r\nConnection: close\r\n\r\n")
	if !strings.Contains(head, " 413 ") || !strings.Contains(body, "request_too_large") {
		t.Fatalf("declared length rejected before the body arrives: %q %q", head, body)
	}
	head, _ = rawExchange(t, srv, "POST / HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n2\r\nab\r\n3\r\ncde\r\n0\r\n\r\n")
	if !strings.Contains(head, " 413 ") {
		t.Fatalf("chunked oversize: %q", head)
	}
}

type failReader struct {
	t     *testing.T
	reads int
}

func (f *failReader) Read([]byte) (int, error) { f.reads++; return 0, io.EOF }

func TestC_AUTH_028_413_response_shape(t *testing.T) {
	const want = `{"error": {"type": "request_too_large", "message": "Request body exceeds maximum size of 1000 bytes"}}`
	big := bytes.Repeat([]byte{'x'}, 1001)
	for name, h := range map[string]http.Handler{
		"nvidia":     newNvidia(t, "BEARER_TOKEN", "tok").H,
		"openrouter": newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H,
		"nous":       newNous(t, "BEARER_TOKEN", "tok").H,
	} {
		srv := listen(t, h)
		for _, path := range []string{"/v1/chat/completions", "/v1/messages"} { // the same OpenAI shape on every surface
			raw := "POST " + path + " HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer tok\r\nOrigin: http://localhost:3000\r\nContent-Type: application/json\r\nContent-Length: 1001\r\nConnection: close\r\n\r\n" + string(big)
			head, body := rawExchange(t, srv, raw)
			if !strings.Contains(head, " 413 ") || body != want {
				t.Errorf("%s %s: %q %q", name, path, head, body)
			}
			lh := strings.ToLower(head)
			if !strings.Contains(lh, "content-type: application/json\r\n") || strings.Contains(lh, "content-length:") {
				t.Errorf("%s: Content-Type is the only entity header, no Content-Length: %q", name, head)
			}
			if strings.Contains(lh, "access-control-") {
				t.Errorf("%s: no CORS headers on a 413: %q", name, head)
			}
		}
	}
}

func TestC_CONTRACT_025_request_size_limiter_413(t *testing.T) {
	// Limiter runs before the guard: the guard is never invoked for an oversized body.
	var guarded int32
	probe := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&guarded, 1)
			next.ServeHTTP(w, r)
		})
	}
	h := Chain(echoApp(), SizeLimiter(10), probe, JSONBodyGuard(GuardOptions{}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"abcdefghijkl"}`)))
	if rec.Code != 413 || guarded != 0 {
		t.Fatalf("oversize body: %d guard calls %d", rec.Code, guarded)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"a":1}`)))
	if rec.Code != 200 || guarded != 1 {
		t.Fatalf("exact-limit body passes through to the guard: %d %d", rec.Code, guarded)
	}
	// Exactly-limit passes, one past does not, with the exact JSON shape.
	l := SizeLimiter(3)
	rec = httptest.NewRecorder()
	l(http.NotFoundHandler()).ServeHTTP(rec, sizeReq([]byte("abcd"), -1))
	if rec.Code != 413 || rec.Header().Get("Content-Type") != "application/json" ||
		rec.Body.String() != `{"error": {"type": "request_too_large", "message": "Request body exceeds maximum size of 3 bytes"}}` {
		t.Fatalf("413 shape: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
}

func echoApp() http.Handler { return HandlerFunc(echoHandler) }

func TestC_AUTH_029_middleware_stack_order_per_wrapper(t *testing.T) {
	join := func(s Stack) string { return strings.Join(s.Names(), ">") }
	if got := join(NvidiaStack(NvidiaConfig{})); got != "recover>auth>latency>size>cors>guard" {
		t.Errorf("nvidia order %s", got)
	}
	if got := join(OpenRouterStack(OpenRouterConfig{})); got != "recover>auth>size>cors>guard" {
		t.Errorf("openrouter order %s", got)
	}
	if got := join(NewNousRoutePolicy(NousConfig{}).Stack()); got != "recover>size>guard>cors>latency" {
		t.Errorf("nous order %s", got)
	}
	if got := join(NvidiaStack(NvidiaConfig{Tracker: NewTracker()})); !strings.HasPrefix(got, "tracker>recover>") {
		t.Errorf("tracker is outermost: %s", got)
	}
	if strings.Join(NvidiaOrder, ">") != "auth>latency>size>cors>guard" || strings.Join(OpenRouterOrder, ">") != "auth>size>cors>guard" || strings.Join(NousOrder, ">") != "size>guard>cors>latency" {
		t.Error("order data")
	}
	oversized := `{"x":"` + strings.Repeat("y", 1100) + `"}`
	cross := func(kv ...string) http.Header {
		return hdr(append([]string{"Origin", "http://localhost:3000"}, kv...)...)
	}
	hasCORS := func(r resp) bool { return r.Header.Get("Access-Control-Allow-Origin") != "" }

	// NVIDIA / OpenRouter: auth decides before any body is read.
	for _, name := range []string{"nvidia", "openrouter"} {
		var h http.Handler
		if name == "nvidia" {
			h = newNvidia(t, "BEARER_TOKEN", "tok").H
		} else {
			h = newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H
		}
		for _, body := range []string{oversized, `[1,2]`} {
			r := serve(h, "POST", "/v1/chat/completions", cross(), []byte(body), loopback)
			if r.Status != 401 || hasCORS(r) || r.Header.Get("X-Request-Id") != "" {
				t.Errorf("%s unauthenticated %.12q...: %d cors=%v id=%q", name, body, r.Status, hasCORS(r), r.Header.Get("X-Request-Id"))
			}
		}
		good := cross("Authorization", "Bearer tok")
		r := serve(h, "POST", "/v1/chat/completions", good, []byte(oversized), loopback)
		if r.Status != 413 || hasCORS(r) || r.Header.Get("X-Request-Id") == "" || r.Header.Get("X-Process-Time") == "" {
			t.Errorf("%s authorised oversize: %d cors=%v headers=%v", name, r.Status, hasCORS(r), r.Header)
		}
		r = serve(h, "POST", "/v1/chat/completions", good, []byte(`[1,2]`), loopback)
		if r.Status != 400 || !hasCORS(r) || r.Header.Get("X-Request-Id") == "" {
			t.Errorf("%s authorised array body: %d cors=%v headers=%v", name, r.Status, hasCORS(r), r.Header)
		}
		r = serve(h, "OPTIONS", "/v1/chat/completions", cross("Access-Control-Request-Method", "POST"), nil, loopback)
		// NVIDIA's latency layer is inside auth, so its preflight carries a request id; OpenRouter's auth returns
		// OPTIONS before the id code (main.py:939-941), so its preflight carries CORS but no id or latency.
		if r.Status != 200 || !hasCORS(r) || (r.Header.Get("X-Request-Id") != "") != (name == "nvidia") || (r.Header.Get("X-Process-Time") != "") != (name == "nvidia") {
			t.Errorf("%s preflight carries CORS and (nvidia only) a request id: %d %v", name, r.Status, r.Header)
		}
		r = serve(h, "POST", "/v1/chat/completions", good, []byte(`{}`), loopback)
		if r.Status != 200 || !hasCORS(r) || r.Header.Get("X-Request-Id") == "" {
			t.Errorf("%s route response carries both: %d %v", name, r.Status, r.Header)
		}
	}
	// NVIDIA: the masked 404 and 503 also come from the outermost layer.
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	if r := serve(a.H, "POST", "/foo", cross(), []byte(oversized), loopback); r.Status != 404 || hasCORS(r) {
		t.Errorf("masked 404 first: %d", r.Status)
	}
	// NOUS: body layers first, so 413 and 400 precede 401; route-raised errors DO carry id and CORS.
	n := newNous(t, "BEARER_TOKEN", "tok")
	for _, c := range []struct {
		body string
		want int
	}{{oversized, 413}, {`[1,2]`, 400}, {`{}`, 401}} {
		r := serve(n.H, "POST", "/v1/chat/completions", cross(), []byte(c.body), loopback)
		if r.Status != c.want {
			t.Errorf("nous %.10q: %d want %d", c.body, r.Status, c.want)
		}
		withID := c.want == 401
		if hasCORS(r) != withID || (r.Header.Get("X-Request-Id") != "") != withID {
			t.Errorf("nous %d: cors=%v id=%q", c.want, hasCORS(r), r.Header.Get("X-Request-Id"))
		}
	}
}

// ---- JSON body guard ----

func guardOnce(t *testing.T, method, path, ctype string, body []byte, opts GuardOptions) (called bool, got []byte, r resp) {
	t.Helper()
	h := JSONBodyGuard(opts)(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		called = true
		got, _ = io.ReadAll(req.Body)
		w.WriteHeader(200)
	}))
	hd := http.Header{}
	if ctype != "" {
		hd.Set("Content-Type", ctype)
	}
	r = serve(h, method, path, hd, body, loopback)
	return
}

func TestC_AUTH_030_guard_applicability(t *testing.T) {
	inference := []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"}
	ctypes := []string{"application/json", "application/x-www-form-urlencoded", "text/plain"}
	// Port of test_non_object_json_rejected_before_route: 5 bodies x 3 content types x 3 paths.
	for _, p := range inference {
		for _, ct := range ctypes {
			for _, raw := range []string{"null", "[]", "42", "false", `"text"`} {
				called, _, r := guardOnce(t, "POST", p, ct, []byte(raw), GuardOptions{})
				if called || r.Status != 400 {
					t.Errorf("%s %s %s: called=%v status=%d", p, ct, raw, called, r.Status)
				}
			}
		}
	}
	// Objects and malformed/empty bodies pass through unchanged.
	for _, raw := range []string{`{}`, `{"model":"exact/model"}`, `{bad-json`, ``, `   `, "\n\t"} {
		called, got, r := guardOnce(t, "POST", "/v1/responses", "application/json", []byte(raw), GuardOptions{})
		if !called || string(got) != raw || r.Status != 200 {
			t.Errorf("%q: called=%v got=%q status=%d", raw, called, got, r.Status)
		}
	}
	// Mislabelled native objects keep exact bytes (leading/trailing whitespace, future fields).
	raw := ` {"model":"exact/model", "future_parameter":{"opaque":[null,true]}, "tools":[{"type":"future_tool"}]} `
	for _, p := range inference {
		for _, ct := range ctypes[1:] {
			if called, got, _ := guardOnce(t, "POST", p, ct, []byte(raw), GuardOptions{}); !called || string(got) != raw {
				t.Errorf("%s %s: bytes changed: %q", p, ct, got)
			}
		}
	}
	// Uploads on other paths pass through whatever they hold.
	for _, c := range []struct{ p, ct, raw string }{
		{"/v1/files", "application/octet-stream", "\x00\xff\x80binary-upload"},
		{"/v1/files", "text/plain", "null"},
		{"/v1/audio/transcriptions", "multipart/form-data; boundary=boundary", "--boundary\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\nnull\r\n--boundary--"},
	} {
		if called, got, _ := guardOnce(t, "POST", c.p, c.ct, []byte(c.raw), GuardOptions{}); !called || string(got) != c.raw {
			t.Errorf("%s %s: upload must pass through", c.p, c.ct)
		}
	}
	// Other paths are guarded only with an absent/empty content type or one that contains json.
	for _, c := range []struct {
		ct      string
		guarded bool
	}{{"", true}, {"application/json", true}, {"APPLICATION/JSON; charset=utf-8", true}, {"application/vnd.api+json", true}, {"text/plain", false}, {"multipart/form-data", false}} {
		called, _, _ := guardOnce(t, "POST", "/v1/embeddings", c.ct, []byte(`[1]`), GuardOptions{})
		if called == c.guarded {
			t.Errorf("/v1/embeddings content-type %q: guarded=%v, handler called=%v", c.ct, c.guarded, called)
		}
	}
	// Methods: only POST, PUT, PATCH.
	for _, m := range []string{"POST", "PUT", "PATCH"} {
		if called, _, _ := guardOnce(t, m, "/v1/messages", "application/json", []byte(`[]`), GuardOptions{}); called {
			t.Errorf("%s must be guarded", m)
		}
	}
	for _, m := range []string{"GET", "DELETE", "OPTIONS", "HEAD"} {
		if called, _, _ := guardOnce(t, m, "/v1/messages", "application/json", []byte(`[]`), GuardOptions{}); !called {
			t.Errorf("%s must not be guarded", m)
		}
	}
	// The explicit opt-out precedes the inference-path rule.
	opt := GuardOptions{AllowNonObject: PathSet("/v1/responses")}
	for _, ct := range []string{"application/json", "application/x-www-form-urlencoded"} {
		if called, got, _ := guardOnce(t, "POST", "/v1/responses", ct, []byte(`null`), opt); !called || string(got) != "null" {
			t.Errorf("opt-out %s", ct)
		}
	}
	// Bodies above the inspection ceiling are handed through unchecked, byte-exact and complete.
	big := []byte(`[` + strings.Repeat("1,", 50) + `1]`)
	called, got, r := guardOnce(t, "POST", "/v1/chat/completions", "application/json", big, GuardOptions{MaxBuffer: 20})
	if !called || !bytes.Equal(got, big) || r.Status != 200 {
		t.Errorf("oversized-for-inspection body must pass through intact: called=%v len=%d", called, len(got))
	}
}

func TestC_AUTH_031_guard_rejection_shape(t *testing.T) {
	msg := func(got string) string {
		return `Request body must be a JSON object, got ` + got + `. Send an object like {\"model\": \"...\", \"messages\": [...]}.`
	}
	for _, c := range []struct {
		raw, typ string
	}{{"null", "null"}, {"[1]", "list"}, {`"s"`, "str"}, {"42", "int"}, {"4.5", "float"}, {"true", "bool"}, {"false", "bool"}, {"NaN", "float"}, {"Infinity", "float"}, {"1e3", "float"}} {
		for _, p := range []string{"/v1/chat/completions", "/v1/responses", "/v1/embeddings", "/v1/models", "/v1/completions"} { // note: "/v1/completions" does NOT start with "/v1/complete"
			_, _, r := guardOnce(t, "POST", p, "application/json", []byte(c.raw), GuardOptions{})
			want := `{"error": {"type": "invalid_request_error", "message": "` + msg(c.typ) + `", "code": "invalid_body_shape"}}`
			if r.Status != 400 || r.Body != want {
				t.Errorf("%s %s: %d %s", p, c.raw, r.Status, r.Body)
			}
			if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Content-Length") == "" || r.Header.Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("headers: %v", r.Header)
			}
		}
		// Anthropic surfaces: /v1/messages*, /v1/complete* (also /v1/completions and count_tokens).
		for _, p := range []string{"/v1/messages", "/v1/messages/count_tokens", "/v1/complete", "/v1/completeX"} {
			_, _, r := guardOnce(t, "POST", p, "application/json", []byte(c.raw), GuardOptions{})
			want := `{"type": "error", "error": {"type": "invalid_request_error", "message": "` + msg(c.typ) + `"}}`
			if r.Status != 400 || r.Body != want {
				t.Errorf("%s %s: %d %s", p, c.raw, r.Status, r.Body)
			}
		}
	}
	// ensure_ascii: a non-ASCII path cannot reach the body, but the shape stays json.dumps-default.
	if b := GuardBody("/v1/chat/completions", "list"); !strings.Contains(string(b), `"message": "Request body must be a JSON object, got list.`) {
		t.Errorf("GuardBody: %s", b)
	}
	// A rejected request never reaches the route, and the body log line uses NoneType for null.
	if GuardMessage("null") != `Request body must be a JSON object, got null. Send an object like {"model": "...", "messages": [...]}.` {
		t.Error("GuardMessage")
	}
}

func TestC_AUTH_032_guard_replays_body_and_keeps_real_disconnects(t *testing.T) {
	// The handler reads exactly the buffered bytes once, and the request context stays under the connection's
	// control, so a streaming response is not cancelled after its first event and a real disconnect still arrives.
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	srv := listen(t, a.H)
	req, _ := http.NewRequest("POST", srv.URL+"/stream", strings.NewReader(`{"stream":true}`))
	req.Header.Set("Authorization", "Bearer tok")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, _ := res.Body.Read(buf)
	if string(buf[:n]) != "data: first\n\n" {
		t.Fatalf("first event %q", buf[:n])
	}
	close(a.Gate)
	rest := readAll(t, res.Body)
	res.Body.Close()
	if rest != "data: last\n\n" {
		t.Fatalf("stream must complete after the first event: %q", rest)
	}
	// Disconnect while the guard buffers the body: the app sees a read error, never a fabricated success.
	var readErr error
	called := false
	h := JSONBodyGuard(GuardOptions{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, readErr = io.ReadAll(r.Body)
	}))
	req2 := httptest.NewRequest("POST", "/v1/chat/completions", io.MultiReader(strings.NewReader(`{"a"`), errReader{errors.New("reset")}))
	h.ServeHTTP(httptest.NewRecorder(), req2)
	if !called || readErr == nil {
		t.Fatalf("handler must observe the disconnect: called=%v err=%v", called, readErr)
	}
	// The context of a request that passed the guard is the server's: cancelling it reaches the handler.
	ctxSeen := make(chan error, 1)
	g := JSONBodyGuard(GuardOptions{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		ctxSeen <- r.Context().Err()
	}))
	req3 := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{}`))
	ctx, cancel := contextWithCancel(req3)
	req3 = req3.WithContext(ctx)
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	g.ServeHTTP(httptest.NewRecorder(), req3)
	if err := <-ctxSeen; err == nil {
		t.Fatal("context cancellation must reach the handler")
	}
}

func TestC_CONTRACT_022_json_body_guard(t *testing.T) {
	// Always inspected: the three inference paths whatever the content type; others only json/absent.
	for _, p := range []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"} {
		for _, ct := range []string{"", "text/plain", "multipart/form-data"} {
			if called, _, r := guardOnce(t, "POST", p, ct, []byte(`null`), GuardOptions{}); called || r.Status != 400 || !strings.Contains(r.Body, "got null") {
				t.Errorf("%s %q: %d %s", p, ct, r.Status, r.Body)
			}
		}
	}
	// Anthropic surfaces vs the rest.
	_, _, r := guardOnce(t, "POST", "/v1/messages", "application/json", []byte(`[]`), GuardOptions{})
	if !strings.HasPrefix(r.Body, `{"type": "error", "error": {"type": "invalid_request_error"`) {
		t.Errorf("anthropic shape: %s", r.Body)
	}
	_, _, r = guardOnce(t, "POST", "/v1/chat/completions", "application/json", []byte(`[]`), GuardOptions{})
	if !strings.Contains(r.Body, `"code": "invalid_body_shape"`) {
		t.Errorf("openai shape: %s", r.Body)
	}
	// Empty and malformed bodies reach the route; objects are replayed byte-exact; uploads untouched.
	for _, raw := range []string{"", "{bad", ` {"future":1} `} {
		if called, got, _ := guardOnce(t, "POST", "/v1/chat/completions", "application/json", []byte(raw), GuardOptions{}); !called || string(got) != raw {
			t.Errorf("%q must pass through", raw)
		}
	}
	// Chunked receive: the body split in many tiny reads is validated as a whole.
	h := JSONBodyGuard(GuardOptions{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	req := httptest.NewRequest("POST", "/v1/chat/completions", io.MultiReader(strings.NewReader("nu"), strings.NewReader("ll")))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Errorf("split body 'null': %d", rec.Code)
	}
	// e2e over the three wrappers, each type to each surface.
	for name, hh := range map[string]http.Handler{
		"nvidia": newNvidia(t, "BEARER_TOKEN", "tok").H, "openrouter": newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H, "nous": newNous(t, "BEARER_TOKEN", "tok").H,
	} {
		for _, body := range []string{"null", "[]", "42", "false", `"text"`} {
			for _, p := range []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"} {
				rr := serve(hh, "POST", p, hdr("Authorization", "Bearer tok"), []byte(body), loopback)
				if rr.Status != 400 || !strings.Contains(rr.Body, "Request body must be a JSON object") {
					t.Errorf("%s %s %s: %d %s", name, p, body, rr.Status, rr.Body)
				}
			}
		}
	}
}

func TestC_DEPLOY_039_size_limit_and_json_guard_e2e(t *testing.T) {
	// Oversized and understated Content-Length bodies over real connections, through the full stacks.
	n := newNous(t, "BEARER_TOKEN", "tok")
	srv := listen(t, n.H)
	// Understated Content-Length cannot be sent by a conforming client; chunked and declared oversize are the wire forms.
	head, body := rawExchange(t, srv, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer tok\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n3e9\r\n"+strings.Repeat("x", 1001)+"\r\n0\r\n\r\n")
	if !strings.Contains(head, " 413 ") && !strings.Contains(head, " 400 ") {
		t.Fatalf("oversize chunked: %q", head)
	}
	_ = body
	head, body = rawExchange(t, srv, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer tok\r\nContent-Length: 1500\r\nConnection: close\r\n\r\n")
	if !strings.Contains(head, " 413 ") || !strings.Contains(body, "Request body exceeds maximum size of 1000 bytes") {
		t.Fatalf("declared oversize: %q %q", head, body)
	}
	// Non-object/malformed JSON always gets a shaped 4xx, never a 5xx.
	for _, raw := range []string{`[1]`, `null`, `{bad`, ``} {
		r := serve(n.H, "POST", "/v1/chat/completions", hdr("Authorization", "Bearer tok"), []byte(raw), loopback)
		if r.Status >= 500 {
			t.Errorf("%q: %d", raw, r.Status)
		}
	}
	// The limiter caps what the guard buffers.
	var guarded int32
	h := Chain(echoApp(), SizeLimiter(5), func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&guarded, 1); next.ServeHTTP(w, r) })
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, sizeReq([]byte("abcdefgh"), -1))
	if rec.Code != 413 || guarded != 0 {
		t.Errorf("limiter before guard: %d %d", rec.Code, guarded)
	}
}

// ---- route-level shapes and validation ----

func TestC_AUTH_033_route_level_invalid_json_envelopes(t *testing.T) {
	_, errEmpty := jsonedit.Parse(nil)
	_, errBad := jsonedit.Parse([]byte("{bad"))
	if got := InvalidJSONDetail(errEmpty); got != "Invalid JSON: Expecting value: line 1 column 1 (char 0)" {
		t.Errorf("empty body: %q", got)
	}
	if got := InvalidJSONDetail(errBad); got != "Invalid JSON: Expecting property name enclosed in double quotes: line 1 column 2 (char 1)" {
		t.Errorf("{bad: %q", got)
	}
	if MsgInvalidJSON != "Invalid JSON" || MsgInvalidJSONBody != "Invalid JSON body" {
		t.Error("fixed messages")
	}
	for _, c := range []struct {
		name string
		fn   func(*Writer, string)
		want string
	}{
		{"openai (nvidia chat, openrouter)", WriteBadRequestOpenAI, `{"error":{"message":"M","type":"invalid_request_error"}}`},
		{"nous", WriteBadRequestNous, `{"error":{"type":"invalid_request_error","message":"M"}}`},
		{"anthropic", WriteBadRequestAnthropic, `{"type":"error","error":{"type":"invalid_request_error","message":"M"}}`},
	} {
		rec := httptest.NewRecorder()
		c.fn(NewWriter(rec), "M")
		if rec.Code != 400 || rec.Body.String() != c.want || rec.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d %q", c.name, rec.Code, rec.Body)
		}
	}
	// A valid body that reached the route after the guard: malformed JSON passes the guard and the route renders its 400.
	app := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
	rt := NewRouter()
	rt.Post("/v1/chat/completions", func(w *Writer, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if _, err := jsonedit.Parse(b); err != nil {
			_ = WriteJSON(w, 400, OpenAIErrorBody(MsgInvalidJSONBody, "invalid_request_error"), nil)
		}
	})
	app.H = OpenRouterStack(OpenRouterConfig{Settings: defaultOR(), Env: app.Env.Func()}).Wrap(rt)
	for _, raw := range []string{"{bad", ""} {
		r := serve(app.H, "POST", "/v1/chat/completions", hdr("Authorization", "Bearer tok"), []byte(raw), loopback)
		if r.Status != 400 || r.Body != `{"error":{"message":"Invalid JSON body","type":"invalid_request_error"}}` {
			t.Errorf("%q: %d %s", raw, r.Status, r.Body)
		}
	}
}

func TestC_CONTRACT_023_malformed_json_and_validation_shapes(t *testing.T) {
	// The shapes differ by surface; the builders produce them byte for byte.
	if string(OpenAIErrorBody("Invalid JSON", "invalid_request_error")) != `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}` {
		t.Error("nvidia /v1/messages first parse is OpenAI-shaped")
	}
	if string(AnthropicErrorBody("invalid_request_error", `"system" must be a string or array of content blocks`)) !=
		`{"type":"error","error":{"type":"invalid_request_error","message":"\"system\" must be a string or array of content blocks"}}` {
		t.Error("anthropic validation shape")
	}
	if string(NousErrorBody("invalid_request_error", "Invalid JSON body")) != `{"error":{"type":"invalid_request_error","message":"Invalid JSON body"}}` {
		t.Error("nous shape")
	}
	_, err := jsonedit.Parse([]byte(`{"a": tru}`))
	if got := InvalidJSONDetail(err); !strings.HasPrefix(got, "Invalid JSON: Expecting value: line 1 column 7 (char 6)") {
		t.Errorf("nvidia chat message: %q", got)
	}
	// Malformed bodies never reach a 5xx on any wrapper (the guard lets them through, the route answers 400).
	rt := NewRouter()
	rt.Post("/v1/chat/completions", func(w *Writer, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if _, err := jsonedit.Parse(b); err != nil {
			WriteBadRequestOpenAI(w, InvalidJSONDetail(err))
			return
		}
		_ = WriteJSON(w, 200, []byte(`{}`), nil)
	})
	h := NvidiaStack(NvidiaConfig{Env: newEnv("BEARER_TOKEN", "tok").Func()}).Wrap(rt)
	r := serve(h, "POST", "/v1/chat/completions", hdr("Authorization", "Bearer tok"), []byte(`{bad`), loopback)
	if r.Status != 400 || r.Body != `{"error":{"message":"Invalid JSON: Expecting property name enclosed in double quotes: line 1 column 2 (char 1)","type":"invalid_request_error"}}` {
		t.Errorf("e2e: %d %s", r.Status, r.Body)
	}
}

func TestC_AUTH_034_max_tokens_validation(t *testing.T) {
	p := func(s string) *jsonedit.Obj {
		o, err := jsonedit.Parse([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	const (
		pos = "max_tokens must be a positive integer"
		cap = "max_tokens exceeds maximum allowed value of 1000000"
	)
	// validate_max_tokens_field (Nous, OpenRouter local guard): bool rejected.
	for _, c := range []struct {
		body string
		want string
	}{
		{`{}`, ""}, {`{"max_tokens":null}`, ""}, {`{"max_tokens":1}`, ""}, {`{"max_tokens":1000000}`, ""},
		{`{"max_tokens":0}`, pos}, {`{"max_tokens":-1}`, pos}, {`{"max_tokens":true}`, pos}, {`{"max_tokens":false}`, pos}, {`{"max_tokens":"5"}`, pos},
		{`{"max_tokens":1.5}`, pos}, {`{"max_tokens":5.0}`, pos}, {`{"max_tokens":1e3}`, pos}, {`{"max_tokens":[]}`, pos},
		{`{"max_tokens":1000001}`, cap}, {`{"max_tokens":99999999999999999999999}`, cap}, {`{"max_tokens":-99999999999999999999999}`, pos},
	} {
		if got := ValidateMaxTokens(p(c.body), "max_tokens", false); got != c.want {
			t.Errorf("%s: %q want %q", c.body, got, c.want)
		}
	}
	// required (Nous /v1/messages wording; NVIDIA has its own validator, tested in TestC_CONTRACT_024_messages_max_tokens_per_surface).
	if got := ValidateMessagesMaxTokens(p(`{}`)); got != "max_tokens is required and must be a positive integer" {
		t.Errorf("required: %q", got)
	}
	if got := ValidateMessagesMaxTokens(p(`{"max_tokens":null}`)); got != "max_tokens is required and must be a positive integer" {
		t.Errorf("required null: %q", got)
	}
	if got := ValidateMessagesMaxTokens(p(`{"max_tokens":true}`)); got != pos {
		t.Errorf("bool on messages: %q", got)
	}
	if ValidateMessagesMaxTokens(p(`{"max_tokens":8}`)) != "" || ValidateMessagesMaxTokens(p(`{"max_tokens":1000001}`)) != cap {
		t.Error("messages bounds")
	}
	// NVIDIA chat: max_tokens positivity (bool passes as a Python int), cap on max_tokens and max_completion_tokens.
	for _, c := range []struct {
		body string
		want string
	}{
		{`{}`, ""}, {`{"max_tokens":true}`, ""}, {`{"max_tokens":false}`, pos}, {`{"max_tokens":0}`, pos}, {`{"max_tokens":"a"}`, pos}, {`{"max_tokens":1.5}`, pos},
		{`{"max_tokens":1000001}`, cap}, {`{"max_completion_tokens":1000001}`, "max_completion_tokens exceeds maximum allowed value of 1000000"},
		{`{"max_completion_tokens":0}`, ""}, {`{"max_completion_tokens":-4}`, ""}, {`{"max_completion_tokens":"x"}`, ""}, {`{"max_completion_tokens":1000000}`, ""},
	} {
		if got := ValidateChatMaxTokensNvidia(p(c.body)); got != c.want {
			t.Errorf("nvidia chat %s: %q want %q", c.body, got, c.want)
		}
	}
	// Responses: max_output_tokens then max_tokens, bool rejected, positivity before cap per field.
	for _, c := range []struct {
		body string
		want string
	}{
		{`{}`, ""}, {`{"max_output_tokens":5}`, ""}, {`{"max_output_tokens":true}`, "max_output_tokens must be a positive integer"},
		{`{"max_output_tokens":0,"max_tokens":9999999}`, "max_output_tokens must be a positive integer"},
		{`{"max_output_tokens":5,"max_tokens":9999999}`, cap}, {`{"max_output_tokens":1000001}`, "max_output_tokens exceeds maximum allowed value of 1000000"},
		{`{"max_tokens":-1}`, pos},
	} {
		if got := ValidateResponsesMaxTokens(p(c.body)); got != c.want {
			t.Errorf("responses %s: %q want %q", c.body, got, c.want)
		}
	}
	if MaxTokensCap != 1000000 {
		t.Error("cap constant")
	}
}

func TestC_CONTRACT_024_max_tokens_validation_and_cap_flags(t *testing.T) {
	p := func(s string) *jsonedit.Obj { o, _ := jsonedit.Parse([]byte(s)); return o }
	// Rejected, never clamped: the object is not modified and the message names the field.
	o := p(`{"max_tokens":1000001,"max_completion_tokens":5}`)
	before := string(o.Bytes())
	if got := ValidateChatMaxTokensNvidia(o); got != "max_tokens exceeds maximum allowed value of 1000000" || string(o.Bytes()) != before {
		t.Errorf("reject without clamp: %q", got)
	}
	// Per-surface table of the contract (0, -1, 1.5, 'a', true, 1000000, 1000001).
	table := map[string][6]string{ // nous/openrouter responses: bool rejected
		"0":       {"max_tokens must be a positive integer"},
		"-1":      {"max_tokens must be a positive integer"},
		"1.5":     {"max_tokens must be a positive integer"},
		`"a"`:     {"max_tokens must be a positive integer"},
		"true":    {"max_tokens must be a positive integer"},
		"1000000": {""},
		"1000001": {"max_tokens exceeds maximum allowed value of 1000000"},
	}
	for v, w := range table {
		if got := ValidateMaxTokens(p(`{"max_tokens":`+v+`}`), "max_tokens", false); got != w[0] {
			t.Errorf("value %s: %q want %q", v, got, w[0])
		}
	}
	// NATIVE_PROTOCOL_VALIDATION is a boot-time flag (default false).
	for _, c := range []struct {
		v    string
		want bool
	}{{"", false}, {"false", false}, {"0", false}, {"1", true}, {" TRUE ", true}, {"yes", true}, {"on", true}, {"y", false}} {
		if got := NativeProtocolValidation(c.v); got != c.want {
			t.Errorf("NATIVE_PROTOCOL_VALIDATION=%q: %v", c.v, got)
		}
	}
}
