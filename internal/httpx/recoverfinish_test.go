// Parity: starlette/middleware/errors.py (ServerErrorMiddleware is outermost); starlette/responses.py; nvidia-python/src/main.py:2740-2759,3924-3932; nous/src/main.py:3956-3961 | STREAMING-002, AUTH-037, AUTH-034, CONTRACT-024, CONTRACT-041
package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/logx"
)

func bodylessStack(t *testing.T, h HandlerFunc) *bodylessServer {
	t.Helper()
	root := logx.Setup(logx.Config{Stdout: nil})
	st := NvidiaStack(NvidiaConfig{
		Env: newEnv("BEARER_TOKEN", "tok").Func(), Log: root.Logger("nvidia"),
		NewID:   func() string { return "00000000-0000-4000-8000-0000000000bb" },
		Recover: RecoverOptions{Log: root.Logger("nvidia")},
	}).Wrap(h)
	return &bodylessServer{h: st}
}

type bodylessServer struct{ h http.Handler }

func (s *bodylessServer) get(t *testing.T, path string) *http.Response {
	t.Helper()
	srv := listen(t, s.h)
	req, err := http.NewRequest("GET", srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Origin", "http://localhost:3000")
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func TestC_STREAMING_002_bodyless_handler_return_commits_status_and_hooks(t *testing.T) {
	// A handler that only calls WriteHeader (204) or only sets headers (implicit 200) never writes a byte;
	// the layer stack must still hand the recorded status and the OnCommit headers to the connection.
	res := bodylessStack(t, func(w *Writer, r *http.Request) { w.WriteHeader(http.StatusNoContent) }).get(t, "/health")
	if res.StatusCode != 204 {
		t.Errorf("WriteHeader-only: status %d want 204", res.StatusCode)
	}
	if res.Header.Get("X-Request-Id") != "00000000-0000-4000-8000-0000000000bb" || res.Header.Get("X-Process-Time") == "" ||
		res.Header.Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
		t.Errorf("WriteHeader-only: hooks did not run: %v", res.Header)
	}

	res = bodylessStack(t, func(w *Writer, r *http.Request) { w.Header().Set("X-Custom", "1") }).get(t, "/health")
	if res.StatusCode != 200 || res.Header.Get("X-Custom") != "1" || res.Header.Get("X-Request-Id") == "" ||
		res.Header.Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
		t.Errorf("headers-only 200: %d %v", res.StatusCode, res.Header)
	}

	res = bodylessStack(t, func(w *Writer, r *http.Request) {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusFound)
	}).get(t, "/health")
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/elsewhere" || res.Header.Get("X-Request-Id") == "" {
		t.Errorf("headers-only 302: %d %v", res.StatusCode, res.Header)
	}
}

func TestC_AUTH_037_recovered_panic_500_bypasses_inner_header_layers(t *testing.T) {
	// ServerErrorMiddleware is outermost in Starlette: its 500 carries no X-Request-ID, X-Process-Time or CORS
	// headers, and the latency middleware logs nothing when call_next raised.
	root := logx.Setup(logx.Config{Stdout: nil})
	h := NvidiaStack(NvidiaConfig{
		Env: newEnv("BEARER_TOKEN", "tok").Func(), Log: root.Logger("nvidia"), Recover: RecoverOptions{Log: root.Logger("nvidia")},
	}).Wrap(HandlerFunc(func(w *Writer, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		panic("boom")
	}))
	r := serve(h, "GET", "/health", hdr("Authorization", "Bearer tok", "Origin", "http://localhost:3000"), nil, loopback)
	if r.Status != 500 || r.Body != "Internal Server Error" {
		t.Fatalf("panic reply: %d %q", r.Status, r.Body)
	}
	for _, k := range []string{"X-Request-Id", "X-Process-Time", "Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Access-Control-Expose-Headers", "Vary"} {
		if v := r.Header.Get(k); v != "" {
			t.Errorf("500 must not carry %s (got %q)", k, v)
		}
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content-type %q", ct)
	}
}

func TestWriter_DiscardSince_keeps_outer_hooks(t *testing.T) {
	w := NewWriter(httptest.NewRecorder())
	var ran []string
	w.OnCommit(func(*Writer) { ran = append(ran, "outer") })
	mark := w.HookMark()
	w.OnCommit(func(*Writer) { ran = append(ran, "inner") })
	w.WriteHeader(202)
	w.DiscardSince(mark)
	w.Finish()
	if strings.Join(ran, ",") != "outer" || w.Status() != 200 {
		t.Fatalf("ran=%v status=%d", ran, w.Status())
	}
	w.DiscardSince(0) // after commit: no-op
}

func TestC_CONTRACT_024_messages_max_tokens_per_surface(t *testing.T) {
	const (
		req = "max_tokens is required and must be a positive integer"
		pos = "max_tokens must be a positive integer"
		cap = "max_tokens exceeds maximum allowed value of 1000000"
	)
	cases := []struct{ body, nvidia, nous string }{
		{`{}`, req, req},
		{`{"max_tokens":null}`, req, req},
		{`{"max_tokens":true}`, req, pos},
		{`{"max_tokens":false}`, req, pos},
		{`{"max_tokens":0}`, req, pos},
		{`{"max_tokens":-1}`, req, pos},
		{`{"max_tokens":"5"}`, req, pos},
		{`{"max_tokens":1.5}`, req, pos},
		{`{"max_tokens":5.0}`, req, pos},
		{`{"max_tokens":[]}`, req, pos},
		{`{"max_tokens":-99999999999999999999999}`, req, pos},
		{`{"max_tokens":1}`, "", ""},
		{`{"max_tokens":1000000}`, "", ""},
		{`{"max_tokens":1000001}`, cap, cap},
		{`{"max_tokens":99999999999999999999999}`, cap, cap},
	}
	for _, c := range cases {
		o, err := jsonedit.Parse([]byte(c.body))
		if err != nil {
			t.Fatal(err)
		}
		if got := ValidateMessagesMaxTokensNvidia(o); got != c.nvidia {
			t.Errorf("nvidia %s: %q want %q", c.body, got, c.nvidia)
		}
		if got := ValidateMessagesMaxTokens(o); got != c.nous {
			t.Errorf("nous %s: %q want %q", c.body, got, c.nous)
		}
	}
}
