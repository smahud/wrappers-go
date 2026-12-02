// Parity: dashboard/app.py:246-296 | DASHBOARD-001, DASHBOARD-002, DASHBOARD-003, DASHBOARD-004, DASHBOARD-005, DASHBOARD-006

package dashboardd

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/envfile"
	webdash "github.com/smahud/wrappers-go/web/dashboard"
)

const scopeUnavailable = `{"detail":"Authoritative wrapper scope is unavailable"}`

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func TestC_DASHBOARD_001_process_identity_port_bind_and_scope_isolation(t *testing.T) {
	spec := Spec()
	if spec.Name != "dashboard" || spec.DefaultPort != 9106 || spec.DefaultHost != "127.0.0.1" {
		t.Fatalf("identity: name=%q port=%d host=%q", spec.Name, spec.DefaultPort, spec.DefaultHost)
	}
	if spec.EnvFile != os.DevNull {
		t.Fatalf("the dashboard must not read an env file with provider credentials: EnvFile=%q", spec.EnvFile)
	}
	if spec.Build == nil || spec.Drain == nil || len(spec.OnStop) != 1 {
		t.Fatal("spec must own build, drain and stop")
	}

	// The dashboard entry lives outside the active set: a "dashboard" name or service_kind in wrappers{} is never
	// probed, never a card, and never counted (the reference excludes both).
	w := fixtureWrappers()
	w["dashboard"] = map[string]any{"status": "production", "port": 19899, "upstream": "self"}
	w["panel"] = map[string]any{"status": "production", "port": 19898, "service_kind": "dashboard"}
	e := newEnv(t, w, nil)
	data := e.status()
	if got := len(data["wrappers"].([]any)); got != 4 {
		t.Fatalf("cards = %d, want 4 (alpha, beta, blackbox, opencode)", got)
	}
	for _, p := range e.net.ports() {
		if p == 19899 || p == 19898 {
			t.Fatalf("dashboard entry was probed on %d", p)
		}
	}
	if c := data["counts"].(map[string]any); c["active"] != float64(2) || c["pending"] != float64(2) {
		t.Fatalf("counts = %v", c)
	}
}

// TestC_DASHBOARD_001_runs_as_a_real_process_and_serves_health is the live smoke: the real Spec under app.Run on a
// loopback ephemeral port answers /health, reads only wrappers.json and exits 0 on stop.
func TestC_DASHBOARD_001_runs_as_a_real_process_and_serves_health(t *testing.T) {
	dir := t.TempDir()
	writeWrappers(t, dir, fixtureWrappers(), nil)
	out := &lockedBuf{}
	stop, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrCh := make(chan net.Addr, 1)
	codeCh := make(chan int, 1)
	go func() {
		codeCh <- app.RunWith(Spec(), app.RunOptions{
			Args:    []string{"--host", "127.0.0.1", "--port", "0"},
			Environ: []string{"WRAPPER_REPO_DIR=" + dir, "WRAPPER_SKIP_DOTENV=true"},
			Stdout:  out, Stderr: out, Stop: stop,
			Store:    envfile.NewStore(nil),
			OnListen: func(a net.Addr) { addrCh <- a },
		})
	}()
	var addr net.Addr
	select {
	case addr = <-addrCh:
	case code := <-codeCh:
		t.Fatalf("dashboard exited early with %d: %s", code, out.String())
	case <-time.After(5 * time.Second):
		t.Fatal("dashboard did not start")
	}
	res, err := http.Get("http://" + addr.String() + "/health")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || string(b) != `{"status":"ok","service":"wrapper-dashboard","read_only":true}` {
		t.Fatalf("/health = %d %s", res.StatusCode, b)
	}
	cancel()
	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("exit code %d: %s", code, out.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("dashboard did not stop")
	}
}

func TestC_DASHBOARD_002_global_headers_on_every_response(t *testing.T) {
	e := newEnv(t, nil, nil)
	healthyWrapper(e.net, 19811)
	e.net.body(19811, "/metrics", 200, map[string]any{"keys": 2})
	check := func(what string, r reply) {
		t.Helper()
		for k, v := range map[string]string{"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer"} {
			if got := r.Header.Get(k); got != v {
				t.Errorf("%s: %s = %q, want %q", what, k, got, v)
			}
		}
		for _, k := range []string{"X-Request-Id", "X-Process-Time", "Access-Control-Allow-Origin", "Access-Control-Allow-Credentials"} {
			if r.Header.Get(k) != "" {
				t.Errorf("%s: unexpected header %s", what, k)
			}
		}
	}
	check("200 health", e.get("/health"))
	check("200 status", e.get("/api/status"))
	check("200 page", e.get("/"))
	check("404", e.get("/nope"))
	check("405", e.do("POST", "/health"))
	check("proxy 200", e.get("/wrappers/alpha/metrics"))
	check("proxy 404", e.get("/wrappers/alpha/v1/chat/completions"))
	check("proxy 409", e.get("/wrappers/blackbox/health"))
	check("origin header gets no CORS", e.get("/health", "Origin", "http://evil.example"))
	writeRaw(t, e.dir, "{")
	check("503", e.get("/health"))

	// SSE: the handler's Cache-Control: no-cache is overridden by the middleware (final value no-store).
	writeWrappers(t, e.dir, fixtureWrappers(), nil)
	ts := fakeServe(t, e)
	res, err := http.Get(ts.URL + "/api/status/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	buf := make([]byte, 13)
	if _, err := io.ReadFull(res.Body, buf); err != nil {
		t.Fatal(err)
	}
	check("sse", reply{Header: res.Header})
	if res.Header.Get("X-Accel-Buffering") != "no" {
		t.Errorf("sse X-Accel-Buffering = %q", res.Header.Get("X-Accel-Buffering"))
	}
	if got := res.Header.Get("Content-Type"); got != "text/event-stream; charset=utf-8" {
		t.Errorf("sse Content-Type = %q", got)
	}
}

func TestC_DASHBOARD_003_health_is_self_health_with_no_probes(t *testing.T) {
	e := newEnv(t, nil, nil)
	r := e.get("/health")
	if r.Status != 200 || r.text() != `{"status":"ok","service":"wrapper-dashboard","read_only":true}` {
		t.Fatalf("valid: %d %s", r.Status, r.Body)
	}
	if ct := r.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type %q", ct)
	}
	cases := map[string]func(){
		"invalid JSON":    func() { writeRaw(t, e.dir, "{not json") },
		"empty wrappers":  func() { writeRaw(t, e.dir, `{"wrappers":{}}`) },
		"missing wrapper": func() { writeRaw(t, e.dir, `{"metadata":{}}`) },
		"missing file":    func() { _ = os.Remove(e.dir + "/wrappers.json") },
	}
	for name, mutate := range cases {
		mutate()
		r := e.get("/health")
		if r.Status != 503 || r.text() != scopeUnavailable {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	if n := e.net.count(); n != 0 {
		t.Fatalf("/health made %d upstream probes", n)
	}
}

func TestC_DASHBOARD_004_ready_exact_json_and_503(t *testing.T) {
	e := newEnv(t, nil, nil)
	r := e.get("/ready")
	if r.Status != 200 || r.text() != `{"ready":true,"service":"wrapper-dashboard","scope":"dashboard_service"}` {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	writeRaw(t, e.dir, `{"wrappers":[]}`)
	if r := e.get("/ready"); r.Status != 503 || r.text() != scopeUnavailable {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if e.net.count() != 0 {
		t.Fatal("/ready probed a wrapper")
	}
}

func TestC_DASHBOARD_005_home_and_dashboard_serve_the_embedded_page(t *testing.T) {
	e := newEnv(t, nil, nil)
	for _, p := range []string{"/", "/dashboard"} {
		r := e.get(p)
		if r.Status != 200 {
			t.Fatalf("%s = %d", p, r.Status)
		}
		if ct := r.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Fatalf("%s content-type %q", p, ct)
		}
		if !bytes.Equal(r.Body, webdash.IndexHTML) {
			t.Fatalf("%s body differs from the embedded index.html (%d vs %d bytes)", p, len(r.Body), len(webdash.IndexHTML))
		}
		html := r.text()
		for _, want := range []string{`id="wrapper-select"`, "Per-wrapper dashboards are disabled", `id="models-section"`, `id="model-detail"`,
			`data-target="models-section"`, `<header class="topbar">`, "<title>Unified wrapper control room</title>"} {
			if !strings.Contains(html, want) {
				t.Errorf("%s: page lacks %q", p, want)
			}
		}
		for _, bad := range []string{"wrapper-frame", "registry:"} {
			if strings.Contains(html, bad) {
				t.Errorf("%s: page must not contain %q", p, bad)
			}
		}
	}
	if e.net.count() != 0 {
		t.Fatal("page load probed a wrapper")
	}
	writeRaw(t, e.dir, "[]")
	if r := e.get("/"); r.Status != 503 || r.text() != scopeUnavailable {
		t.Fatalf("invalid scope: %d %s", r.Status, r.Body)
	}
}

func TestC_DASHBOARD_005_page_is_served_from_memory_not_disk(t *testing.T) {
	// The documented deviation: a replaced page body is only picked up by a new Server (restart/redeploy).
	e := newEnv(t, nil, func(c *Config) { c.HTML = []byte("<html>custom</html>") })
	if r := e.get("/"); r.text() != "<html>custom</html>" {
		t.Fatalf("custom page not served: %q", r.Body)
	}
}

func TestC_DASHBOARD_006_error_shape_404_405_no_head_no_slash_redirect(t *testing.T) {
	e := newEnv(t, nil, nil)
	r := e.get("/nope")
	if r.Status != 404 || r.text() != `{"detail":"Not Found"}` {
		t.Fatalf("unknown route: %d %s", r.Status, r.Body)
	}
	routes := []string{"/health", "/ready", "/", "/dashboard", "/api/status", "/api/status/stream", "/wrappers/alpha/health"}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE", "HEAD"} {
		for _, p := range routes {
			r := e.do(m, p)
			if r.Status != 405 {
				t.Errorf("%s %s = %d, want 405", m, p, r.Status)
				continue
			}
			if m != "HEAD" && r.text() != `{"detail":"Method Not Allowed"}` {
				t.Errorf("%s %s body %q", m, p, r.Body)
			}
			if r.Header.Get("Allow") != "GET" {
				t.Errorf("%s %s Allow = %q", m, p, r.Header.Get("Allow"))
			}
		}
	}
	// No redirect_slashes: neither form redirects.
	for _, p := range []string{"/wrappers/alpha", "/health/", "/ready/", "/api/status/"} {
		r := e.get(p)
		if r.Status != 404 || r.Header.Get("Location") != "" {
			t.Errorf("%s = %d Location=%q", p, r.Status, r.Header.Get("Location"))
		}
	}
	// The FastAPI docs routes are deliberately not served (reference: low priority, may be dropped).
	for _, p := range []string{"/docs", "/redoc", "/openapi.json"} {
		if r := e.get(p); r.Status != 404 {
			t.Errorf("%s = %d", p, r.Status)
		}
	}
	if e.net.count() != 0 {
		t.Fatal("a rejected method or path reached an upstream")
	}
}
