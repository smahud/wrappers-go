// Parity: n/a (test helpers: fake loopback network, fake clock, wrappers.json fixtures)

package dashboardd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// call is one upstream request seen by the fake network.
type call struct {
	Port   int
	Path   string
	Query  string
	Host   string
	Header http.Header
}

type routeFn func(req *http.Request) (*http.Response, error)

// fakeNet is the Transport the dashboard talks to in tests: every request is recorded and answered by the route
// registered for (port, path); unrouted requests get 404 {} like the reference tests' default upstream.
type fakeNet struct {
	mu     sync.Mutex
	routes map[string]routeFn
	calls  []call
	gate   func(c call) // runs before routing, may block (concurrency tests)
	opened int
	closed int
}

func newFakeNet() *fakeNet { return &fakeNet{routes: map[string]routeFn{}} }

func routeKey(port int, path string) string { return strconv.Itoa(port) + " " + path }

func (f *fakeNet) handle(port int, path string, fn routeFn) {
	f.mu.Lock()
	f.routes[routeKey(port, path)] = fn
	f.mu.Unlock()
}

// body serves a JSON-encoded value (or raw bytes) with the given status.
func (f *fakeNet) body(port int, path string, status int, v any) {
	f.handle(port, path, func(*http.Request) (*http.Response, error) {
		return f.resp(status, "application/json", jsonBytes(v)), nil
	})
}

func (f *fakeNet) raw(port int, path string, status int, ctype string, b []byte) {
	f.handle(port, path, func(*http.Request) (*http.Response, error) { return f.resp(status, ctype, b), nil })
}

func (f *fakeNet) refuse(port int, path string) {
	f.handle(port, path, func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") })
}

func jsonBytes(v any) []byte {
	if b, ok := v.([]byte); ok {
		return b
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

type trackedBody struct {
	io.Reader
	once   sync.Once
	closer func()
}

func (b *trackedBody) Close() error { b.once.Do(b.closer); return nil }

func (f *fakeNet) resp(status int, ctype string, b []byte) *http.Response {
	f.mu.Lock()
	f.opened++
	f.mu.Unlock()
	h := http.Header{}
	if ctype != "" {
		h.Set("Content-Type", ctype)
	}
	return &http.Response{StatusCode: status, Header: h, ContentLength: int64(len(b)),
		Body: &trackedBody{Reader: bytes.NewReader(b), closer: func() { f.mu.Lock(); f.closed++; f.mu.Unlock() }}}
}

// stream answers with a body fed by the returned pipe writer; the body is released when the request context ends
// or the dashboard closes it.
func (f *fakeNet) stream(port int, path string, status int, ctype string) *io.PipeWriter {
	pr, pw := io.Pipe()
	var once sync.Once
	f.handle(port, path, func(req *http.Request) (*http.Response, error) {
		once.Do(func() {})
		f.mu.Lock()
		f.opened++
		f.mu.Unlock()
		done := make(chan struct{})
		go func() {
			select {
			case <-req.Context().Done():
				_ = pr.CloseWithError(req.Context().Err())
			case <-done:
			}
		}()
		h := http.Header{}
		h.Set("Content-Type", ctype)
		return &http.Response{StatusCode: status, Header: h, ContentLength: -1, Body: &trackedBody{Reader: pr, closer: func() {
			close(done)
			_ = pr.Close()
			f.mu.Lock()
			f.closed++
			f.mu.Unlock()
		}}}, nil
	})
	return pw
}

// hang answers after blocking until the request context ends (a wrapper that never replies).
func (f *fakeNet) hang(port int, path string) {
	f.handle(port, path, func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
}

func (f *fakeNet) RoundTrip(req *http.Request) (*http.Response, error) {
	port, _ := strconv.Atoi(req.URL.Port())
	c := call{Port: port, Path: req.URL.Path, Query: req.URL.RawQuery, Host: req.URL.Hostname(), Header: req.Header.Clone()}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	gate := f.gate
	fn := f.routes[routeKey(port, req.URL.Path)]
	f.mu.Unlock()
	if gate != nil {
		gate(c)
	}
	if fn == nil {
		return f.resp(404, "application/json", []byte("{}")), nil
	}
	return fn(req)
}

func (f *fakeNet) snapshot() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

func (f *fakeNet) reset() { f.mu.Lock(); f.calls = nil; f.mu.Unlock() }

func (f *fakeNet) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

func (f *fakeNet) countPort(port int) int {
	n := 0
	for _, c := range f.snapshot() {
		if c.Port == port {
			n++
		}
	}
	return n
}

func (f *fakeNet) ports() []int {
	seen := map[int]bool{}
	for _, c := range f.snapshot() {
		seen[c.Port] = true
	}
	var out []int
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

func (f *fakeNet) bodies() (opened, closed int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opened, f.closed
}

// clock is a settable wall clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Unix(1_800_000_000, 0)} }

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

func (c *clock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// fixture is the reference tests' wrappers.json: two active wrappers and two frozen cards.
func fixtureWrappers() map[string]any {
	return map[string]any{
		"alpha":    map[string]any{"status": "production", "port": 19811, "upstream": "Alpha", "supports": []string{"openai_chat"}},
		"beta":     map[string]any{"status": "production", "port": 19812, "upstream": "Beta"},
		"blackbox": map[string]any{"status": "pending", "port": 19813, "upstream": "Frozen one"},
		"opencode": map[string]any{"status": "pending", "port": 19814, "upstream": "Frozen two"},
	}
}

// testEnv is one dashboard on a fake network with a temp repo.
type testEnv struct {
	t     *testing.T
	dir   string
	net   *fakeNet
	clk   *clock
	srv   *Server
	reads []string
	mu    sync.Mutex
}

func writeWrappers(t *testing.T, dir string, wrappers map[string]any, extra map[string]any) {
	t.Helper()
	doc := map[string]any{"wrappers": wrappers}
	for k, v := range extra {
		doc[k] = v
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "wrappers.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeRaw(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "wrappers.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newEnv builds a dashboard over the fixture (or the given wrappers map) with a fake network and clock.
func newEnv(t *testing.T, wrappers map[string]any, mod func(*Config)) *testEnv {
	t.Helper()
	if wrappers == nil {
		wrappers = fixtureWrappers()
	}
	e := &testEnv{t: t, dir: t.TempDir(), net: newFakeNet(), clk: newClock()}
	writeWrappers(t, e.dir, wrappers, nil)
	cfg := Config{Repo: e.dir, Transport: e.net, Now: e.clk.Now,
		ReadFile: func(p string) ([]byte, error) {
			e.mu.Lock()
			e.reads = append(e.reads, p)
			e.mu.Unlock()
			return os.ReadFile(p)
		}}
	if mod != nil {
		mod(&cfg)
	}
	e.srv = New(cfg)
	t.Cleanup(e.srv.Close)
	return e
}

// reply is a recorded response.
type reply struct {
	Status int
	Header http.Header
	Body   []byte
}

func (r reply) text() string { return string(r.Body) }

func (r reply) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("response is not a JSON object: %v: %.300s", err, r.Body)
	}
	return m
}

// do serves one request through the full handler stack.
func (e *testEnv) do(method, target string, hdr ...string) reply {
	e.t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	res := rec.Result()
	b, _ := io.ReadAll(res.Body)
	return reply{Status: res.StatusCode, Header: res.Header, Body: b}
}

func (e *testEnv) get(target string, hdr ...string) reply {
	return e.do(http.MethodGet, target, hdr...)
}

// status fetches /api/status and decodes it.
func (e *testEnv) status(hdr ...string) map[string]any {
	e.t.Helper()
	r := e.get("/api/status", hdr...)
	if r.Status != 200 {
		e.t.Fatalf("/api/status = %d %s", r.Status, r.Body)
	}
	return r.json(e.t)
}

// card returns the wrapper card named name from a status payload.
func findCard(t *testing.T, status map[string]any, name string) map[string]any {
	t.Helper()
	for _, w := range status["wrappers"].([]any) {
		m := w.(map[string]any)
		if m["name"] == name {
			return m
		}
	}
	t.Fatalf("no card %q", name)
	return nil
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func fakeServe(t *testing.T, e *testEnv) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(e.srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// healthyWrapper registers the standard good answers for a wrapper port.
func healthyWrapper(n *fakeNet, port int) {
	n.body(port, "/health", 200, map[string]any{"status": "ok", "keys": 2, "available": 2, "total_requests": port})
	n.body(port, "/ready", 200, map[string]any{"ready": true})
	n.body(port, "/stats", 200, map[string]any{"total_requests": port, "total_tokens": 12})
	n.body(port, "/v1/models", 200, map[string]any{"object": "list", "data": []any{map[string]any{"id": "m-1"}, map[string]any{"id": "m-2"}}})
	n.body(port, "/v1/capabilities", 200, map[string]any{"object": "list", "models": []any{map[string]any{"id": "m-1"}}})
}

func waitUntil(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout after %s waiting for %s", d, what)
}

func ctxTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
