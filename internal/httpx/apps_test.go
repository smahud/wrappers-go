// Parity: n/a (test applications assembled from the stack presets)
package httpx

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/logx"
)

type testApp struct {
	H       http.Handler
	Env     *fakeEnv
	Limiter *RateLimiter
	Clock   *fakeClock
	Tracker *Tracker
	Errors  []int
	errMu   sync.Mutex
	Gate    chan struct{} // closed by a test to let /stream finish
}

func routeEcho(rt *Router) {
	rt.Post("/v1/chat/completions", echoHandler)
	rt.Post("/v1/messages", echoHandler)
	rt.Post("/v1/messages/count_tokens", echoHandler)
	rt.Post("/v1/completions", echoHandler)
	rt.Post("/v1/embeddings", echoHandler)
	rt.Post("/v1/responses", echoHandler)
	rt.Post("/v1/files", echoHandler)
}

func (a *testApp) streamHandler(w *Writer, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Request-ID", "from-upstream")
	w.Header().Set("X-Process-Time", "from-upstream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("data: first\n\n"))
	w.Flush()
	select {
	case <-a.Gate:
	case <-r.Context().Done():
	case <-time.After(5 * time.Second):
	}
	_, _ = w.Write([]byte("data: last\n\n"))
}

func nvidiaRouter(a *testApp) *Router {
	rt := NewRouter()
	rt.Get("/health", echoHandler)
	rt.Get("/stats", echoHandler)
	rt.Get("/metrics", echoHandler)
	rt.Post("/metrics/reset", echoHandler)
	rt.Get("/v1/models", echoHandler)
	rt.Get("/v1/models/{id:path}", echoHandler)
	rt.Post("/stream", a.streamHandler)
	routeEcho(rt)
	rt.Handle([]string{"GET", "POST", "PUT", "DELETE", "PATCH"}, "/{path:path}", echoHandler)
	return rt
}

// newNvidia builds the NVIDIA stack around a representative route table.
func newNvidia(t *testing.T, kv ...string) *testApp {
	t.Helper()
	a := &testApp{Env: newEnv(kv...), Clock: newClock(), Tracker: NewTracker(), Gate: make(chan struct{})}
	a.Limiter = NewRateLimiter(LimiterConfig{RPM: 600, Now: a.Clock.Now, Prune: PruneNvidia})
	root := logx.Setup(logx.Config{Stdout: nil})
	a.H = NvidiaStack(NvidiaConfig{
		Env: a.Env.Func(), Limiter: a.Limiter, MaxRequestBytes: 1000, Log: root.Logger("nvidia"),
		Tracker: a.Tracker, Now: a.Clock.Now, NewID: func() string { return "00000000-0000-4000-8000-0000000000aa" },
	}).Wrap(nvidiaRouter(a))
	return a
}

func openRouterRouter(a *testApp) *Router {
	rt := NewRouter()
	rt.Get("/health", echoHandler)
	rt.Get("/v1/models", echoHandler)
	rt.Get("/v1/models/{id:path}", echoHandler)
	rt.Get("/catalog/health", echoHandler)
	rt.Post("/stream", a.streamHandler)
	rt.Handle([]string{"GET", "POST", "PATCH", "DELETE"}, "/openrouter/keys/{h}", echoHandler)
	routeEcho(rt)
	return rt
}

// newOpenRouter builds the OpenRouter stack; settings are boot-time values.
func newOpenRouter(t *testing.T, s OpenRouterSettings, kv ...string) *testApp {
	t.Helper()
	a := &testApp{Env: newEnv(kv...), Clock: newClock(), Tracker: NewTracker(), Gate: make(chan struct{})}
	a.Limiter = NewRateLimiter(LimiterConfig{RPM: 600, Now: a.Clock.Now, Prune: PruneOpenRouter})
	root := logx.Setup(logx.Config{Stdout: nil})
	a.H = OpenRouterStack(OpenRouterConfig{
		Settings: s, Env: a.Env.Func(), Limiter: a.Limiter, MaxRequestBytes: 1000, Log: root.Logger("openrouter"),
		RecordError: func(st int) { a.errMu.Lock(); a.Errors = append(a.Errors, st); a.errMu.Unlock() }, Tracker: a.Tracker, Now: a.Clock.Now,
		NewID: func() string { return "00000000-0000-4000-8000-0000000000bb" },
	}).Wrap(openRouterRouter(a))
	return a
}

// defaultOR are the OpenRouter boot settings of an unconfigured process.
func defaultOR() OpenRouterSettings {
	return OpenRouterSettings{RequireAuth: true, Origins: ParseAllowedOrigins("")}
}

type nousApp struct {
	*testApp
	Policy *NousRoutePolicy
}

// newNous builds the Nous stack; protected routes call Authenticate and Limit like the handlers of WP22.
func newNous(t *testing.T, kv ...string) *nousApp {
	t.Helper()
	a := &testApp{Env: newEnv(kv...), Clock: newClock(), Tracker: NewTracker(), Gate: make(chan struct{})}
	a.Limiter = NewRateLimiter(LimiterConfig{RPM: 600, Now: a.Clock.Now, Prune: PruneNous})
	root := logx.Setup(logx.Config{Stdout: nil})
	pol := NewNousRoutePolicy(NousConfig{
		Env: a.Env.Func(), Limiter: a.Limiter, MaxRequestBytes: 1000, Log: root.Logger("nous"),
		Tracker: a.Tracker, Now: a.Clock.Now,
	})
	protected := func(anthropic bool) HandlerFunc {
		return func(w *Writer, r *http.Request) {
			if !pol.Authenticate(w, r) {
				return
			}
			if !pol.Limit(w, r, anthropic) {
				return
			}
			echoHandler(w, r)
		}
	}
	rt := NewRouter()
	rt.Get("/health", echoHandler)
	rt.Get("/v1/models", echoHandler)
	rt.Post("/v1/chat/completions", protected(false))
	rt.Post("/v1/responses", protected(false))
	rt.Post("/v1/completions", protected(false))
	rt.Post("/v1/embeddings", protected(false))
	rt.Post("/v1/messages", protected(true))
	rt.Post("/v1/messages/count_tokens", protected(true))
	rt.Post("/stream", a.streamHandler)
	rt.Handle([]string{"GET", "POST"}, "/{path:path}", func(w *Writer, r *http.Request) {
		if r.Method == http.MethodPost {
			if !pol.Authenticate(w, r) || !pol.Limit(w, r, false) {
				return
			}
		}
		_ = WriteJSON(w, http.StatusNotFound, OpenAIErrorBody("Unsupported: "+Param(r, "path"), "not_found_error"), nil)
	})
	a.H = pol.Stack().Wrap(rt)
	return &nousApp{testApp: a, Policy: pol}
}

// listen starts a real HTTP server around h and registers cleanup.
func listen(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
