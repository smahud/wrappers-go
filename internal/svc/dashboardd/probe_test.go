// Parity: dashboard/app.py:235-243,247-270,298-357,415-500 | DASHBOARD-009, DASHBOARD-010, DASHBOARD-011, DASHBOARD-012, DASHBOARD-013, DASHBOARD-020, DASHBOARD-021

package dashboardd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

func TestC_DASHBOARD_009_client_config_pools_and_loopback_only(t *testing.T) {
	// Defaults of the shared client: direct (no proxy environment), 24 pooled connections, redirects not followed.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	c := newClient(nil)
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil || tr.MaxIdleConns != 24 || tr.MaxIdleConnsPerHost != 24 || !tr.DisableCompression {
		t.Fatalf("transport = %#v", c.Transport)
	}
	if c.CheckRedirect == nil {
		t.Fatal("redirects must not be followed")
	}
	cfg := Config{}
	cfg.defaults()
	if cfg.Timeouts != (Timeouts{ProbeTotal: 4 * time.Second, ProbeSockRead: 3 * time.Second, ProxyTotal: 8 * time.Second,
		ProxySockRead: 5 * time.Second, EventsSockRead: 45 * time.Second}) || connectTimeout != 1500*time.Millisecond {
		t.Fatalf("timeouts = %+v connect=%v", cfg.Timeouts, connectTimeout)
	}
	if cfg.FetcherPort != 8787 || cfg.MCPPort != 9100 || cfg.ProbeHost != "127.0.0.1" || maxBody != 4<<20 {
		t.Fatalf("defaults: %+v", cfg)
	}

	e := newEnv(t, nil, nil)
	if p, x, s := e.srv.SlotsFree(); p != 8 || x != 8 || s != 8 {
		t.Fatalf("idle slots = %d %d %d", p, x, s)
	}
	healthyWrapper(e.net, 19811)
	healthyWrapper(e.net, 19812)
	e.status()
	for _, c := range e.net.snapshot() {
		if c.Host != "127.0.0.1" {
			t.Fatalf("non-loopback target %s", c.Host)
		}
	}
	if p, x, s := e.srv.SlotsFree(); p != 8 || x != 8 || s != 8 {
		t.Fatalf("slots after status = %d %d %d", p, x, s)
	}
}

func TestC_DASHBOARD_009_pools_are_independent_and_return_to_eight(t *testing.T) {
	chk := inv.Start()
	e := newEnv(t, nil, func(c *Config) { c.ProxyWait = 50 * time.Millisecond })
	for _, p := range []int{19811, 19812} {
		e.net.body(p, "/health", 200, map[string]any{"status": "ok"})
		e.net.body(p, "/ready", 200, map[string]any{"ready": true})
		e.net.body(p, "/stats", 200, map[string]any{"total_requests": 9})
	}
	pw := e.net.stream(19811, "/events", 200, "text/event-stream")
	e.net.hang(19811, "/metrics")
	ts := fakeServe(t, e)
	cl := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64}}
	t.Cleanup(cl.CloseIdleConnections)

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var bodies []io.Closer
	var mu sync.Mutex
	for i := 0; i < 8; i++ {
		req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/wrappers/alpha/events", nil)
		res, err := cl.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		bodies = append(bodies, res.Body)
		mu.Unlock()
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/wrappers/alpha/metrics", nil)
			if res, err := cl.Do(req); err == nil {
				res.Body.Close()
			}
		}()
	}
	waitUntil(t, 3*time.Second, "pools full", func() bool { _, x, s := e.srv.SlotsFree(); return x == 0 && s == 0 })
	// A ninth buffered request waits 50 ms for a slot and gets 503, a ninth stream likewise.
	for _, p := range []string{"/wrappers/alpha/metrics", "/wrappers/alpha/events"} {
		res, err := cl.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 503 || string(b) != `{"detail":"Dashboard connection capacity reached; retry shortly"}` {
			t.Fatalf("%s at capacity: %d %s", p, res.StatusCode, b)
		}
	}
	// Polling still progresses while both the stream and the proxy pools are exhausted.
	res, err := cl.Get(ts.URL + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(b), `"online":2`) || !strings.Contains(string(b), `"ready":2`) {
		t.Fatalf("status with full pools: %d %.400s", res.StatusCode, b)
	}
	cancel()
	for _, c := range bodies {
		c.Close()
	}
	wg.Wait()
	_ = pw.Close()
	waitUntil(t, 3*time.Second, "slots restored", func() bool { p, x, s := e.srv.SlotsFree(); return p == 8 && x == 8 && s == 8 })
	chk.Probe("dashboard in flight", func() error {
		if n := e.srv.Tracker().InFlight(); n != 0 {
			return fmt.Errorf("%d requests in flight", n)
		}
		return nil
	})
	ts.Close()
	cl.CloseIdleConnections()
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_009_close_cancels_inflight_refresh_and_is_idempotent(t *testing.T) {
	chk := inv.Start()
	e := newEnv(t, nil, nil)
	e.net.hang(19811, "/health")
	done := make(chan reply, 1)
	go func() { done <- e.get("/api/status") }()
	waitUntil(t, 2*time.Second, "probe in flight", func() bool { return e.net.countPort(19811) > 0 })
	closed := make(chan struct{})
	go func() { e.srv.Close(); e.srv.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not return: in-flight refresh was not cancelled")
	}
	select {
	case r := <-done:
		if r.Status != 503 || !strings.Contains(r.text(), "shutting down") {
			t.Fatalf("status during shutdown: %d %s", r.Status, r.Body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("request did not finish")
	}
	// After Close no refresh starts.
	if r := e.get("/api/status"); r.Status != 503 {
		t.Fatalf("after close: %d %s", r.Status, r.Body)
	}
	chk.AssertQuiescent(t)
}

// rawServer is a TCP listener answering each connection with a canned HTTP response and recording the raw
// request head (so header-name case and the exact header set are observable).
type rawServer struct {
	ln    net.Listener
	mu    sync.Mutex
	heads []string
	resp  func(path string) string
	wg    sync.WaitGroup
}

func newRawServer(t *testing.T, resp func(path string) string) *rawServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &rawServer{ln: ln, resp: resp}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				defer c.Close()
				br := bufio.NewReader(c)
				for {
					var head strings.Builder
					for {
						line, err := br.ReadString('\n')
						if err != nil {
							return
						}
						head.WriteString(line)
						if line == "\r\n" {
							break
						}
					}
					h := head.String()
					s.mu.Lock()
					s.heads = append(s.heads, h)
					s.mu.Unlock()
					path := strings.Fields(h)[1]
					if _, err := io.WriteString(c, s.resp(path)); err != nil {
						return
					}
				}
			}()
		}
	}()
	t.Cleanup(func() { ln.Close(); s.wg.Wait() })
	return s
}

func (s *rawServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *rawServer) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.heads...)
}

func httpResp(status int, ctype, body string) string {
	return fmt.Sprintf("HTTP/1.1 %d X\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n%s", status, ctype, len(body), body)
}

func TestC_DASHBOARD_010_probe_primitive_headers_redirects_limits_and_errors(t *testing.T) {
	big := strings.Repeat("x", 1024*1024+1)
	srv := newRawServer(t, func(path string) string {
		switch path {
		case "/json":
			return httpResp(200, "application/json", `{"a":1}`)
		case "/list":
			return httpResp(200, "application/json", `[1,2]`)
		case "/scalar":
			return httpResp(200, "application/json", `42`)
		case "/html":
			return httpResp(200, "text/html", `<html>no</html>`)
		case "/err500":
			return httpResp(500, "application/json", `{"error":"x"}`)
		case "/huge":
			return httpResp(200, "application/json", `{"pad":"`+big+`"}`)
		case "/redirect":
			return "HTTP/1.1 302 Found\r\nLocation: http://127.0.0.1:1/\r\nContent-Length: 0\r\n\r\n"
		}
		return httpResp(404, "application/json", `{}`)
	})
	e := newEnv(t, nil, func(c *Config) {
		c.Transport = nil
		c.Timeouts = Timeouts{ProbeTotal: 2 * time.Second, ProbeSockRead: 300 * time.Millisecond}
	})
	ctx := context.Background()
	fwd := map[string]string{"authorization": "Bearer fake-token"}
	cases := []struct {
		path    string
		limit   int
		reached bool
		code    int
		list    bool
		obj     string
	}{
		{"/json", probeLimit, true, 200, false, `{"a":1}`},
		{"/list", probeLimit, true, 200, true, ""},
		{"/scalar", probeLimit, true, 200, false, `{}`},
		{"/html", probeLimit, true, 200, false, `{}`},
		{"/err500", probeLimit, true, 500, false, `{"error":"x"}`},
		{"/huge", probeLimit, false, 0, false, ""},
		{"/huge", modelsLimit, true, 200, false, ""},
		{"/redirect", probeLimit, true, 302, false, `{}`},
	}
	for _, tc := range cases {
		r := e.srv.probe(ctx, srv.port(), tc.path, fwd, tc.limit)
		if r.reached != tc.reached || r.code != tc.code {
			t.Errorf("%s limit=%d: reached=%v code=%d", tc.path, tc.limit, r.reached, r.code)
			continue
		}
		if tc.reached && r.body.isList != tc.list {
			t.Errorf("%s: list=%v", tc.path, r.body.isList)
		}
		if tc.obj != "" && string(r.body.obj.Bytes()) != tc.obj {
			t.Errorf("%s: body %s", tc.path, r.body.obj.Bytes())
		}
		if string(r.codeRaw()) != map[bool]string{true: strconv.Itoa(tc.code), false: "null"}[tc.reached] {
			t.Errorf("%s: codeRaw %s", tc.path, r.codeRaw())
		}
	}
	// Connection refused: a port nobody listens on.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if r := e.srv.probe(ctx, dead, "/health", nil, probeLimit); r.reached {
		t.Fatal("refused connection reported as reached")
	}
	// Slot released on every path.
	if p, _, _ := e.srv.SlotsFree(); p != 8 {
		t.Fatalf("poll slots = %d", p)
	}
	// Exact request head: GET, Accept and X-Wrapper-Dashboard defaults, forwarded credentials in lower case, no
	// redirect followed (the redirect target was never requested: only our 12 requests arrived).
	heads := srv.requests()
	first := heads[0]
	for _, want := range []string{"GET /json HTTP/1.1\r\n", "Accept: application/json\r\n", "X-Wrapper-Dashboard: 1\r\n", "authorization: Bearer fake-token\r\n"} {
		if !strings.Contains(first, want) {
			t.Errorf("request head lacks %q:\n%s", want, first)
		}
	}
	for _, h := range heads {
		if strings.Contains(h, "127.0.0.1:1") {
			t.Fatal("redirect was followed")
		}
	}
	// A body that stalls past the sock_read window is "unreachable" and releases its slot.
	stall := newRawServer(t, func(string) string { return "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{" })
	start := time.Now()
	if r := e.srv.probe(ctx, stall.port(), "/health", nil, probeLimit); r.reached {
		t.Fatal("stalled body reported as reached")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("stalled probe took %s", time.Since(start))
	}
	if p, _, _ := e.srv.SlotsFree(); p != 8 {
		t.Fatalf("poll slots after stall = %d", p)
	}
}

func TestC_DASHBOARD_010_probe_holds_one_poll_slot_and_caps_concurrency_at_eight(t *testing.T) {
	e := newEnv(t, nil, nil)
	var mu sync.Mutex
	cur, peak := 0, 0
	e.net.handle(19811, "/health", func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		cur++
		if cur > peak {
			peak = cur
		}
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		mu.Lock()
		cur--
		mu.Unlock()
		return e.net.resp(200, "application/json", []byte(`{}`)), nil
	})
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); e.srv.probe(context.Background(), 19811, "/health", nil, probeLimit) }()
	}
	wg.Wait()
	if peak > 8 || peak < 2 {
		t.Fatalf("peak concurrent probes = %d, want 2..8", peak)
	}
	if p, _, _ := e.srv.SlotsFree(); p != 8 {
		t.Fatalf("slots = %d", p)
	}
}

func TestC_DASHBOARD_011_eight_probes_per_wrapper_and_stats_fallback(t *testing.T) {
	e := newEnv(t, nil, nil)
	healthyWrapper(e.net, 19811)
	healthyWrapper(e.net, 19812)
	data := e.status()
	perPort := map[int]map[string]string{}
	for _, c := range e.net.snapshot() {
		if perPort[c.Port] == nil {
			perPort[c.Port] = map[string]string{}
		}
		perPort[c.Port][c.Path+"?"+c.Query] = ""
	}
	want := []string{"/health?", "/ready?", "/stats?", "/v1/models?availability=all", "/v1/capabilities?availability=all",
		"/metrics/models?", "/metrics/activity?limit=50", "/metrics/chart/hourly?hours=24"}
	for _, port := range []int{19811, 19812} {
		if len(perPort[port]) != 8 || e.net.countPort(port) != 8 {
			t.Fatalf("port %d probes: %d calls %v", port, e.net.countPort(port), perPort[port])
		}
		for _, w := range want {
			if _, ok := perPort[port][w]; !ok {
				t.Errorf("port %d: no probe %s", port, w)
			}
		}
	}
	for _, port := range []int{19813, 19814} {
		if e.net.countPort(port) != 0 {
			t.Fatalf("pending port %d probed", port)
		}
	}
	alpha := findCard(t, data, "alpha")
	es := alpha["endpoint_status"].(map[string]any)
	wantKeys := []string{"activity", "capabilities", "chart_hourly", "health", "metrics", "models", "ready", "stats", "usage"}
	if !equalStrings(sortedKeys(es), wantKeys) {
		t.Fatalf("endpoint_status keys %v", sortedKeys(es))
	}
	if es["metrics"] != nil || es["health"] != float64(200) || es["usage"] != float64(404) {
		t.Fatalf("endpoint_status = %v", es)
	}

	// /stats 404 -> an extra /metrics probe whose body replaces the stats body; stats stays 404.
	e.net.reset()
	e.clk.Advance(10 * time.Second)
	e.net.body(19811, "/stats", 404, map[string]any{})
	e.net.body(19811, "/metrics", 200, map[string]any{"total_requests": 77, "errors": 2})
	data = e.status()
	alpha = findCard(t, data, "alpha")
	es = alpha["endpoint_status"].(map[string]any)
	if es["stats"] != float64(404) || es["metrics"] != float64(200) {
		t.Fatalf("fallback endpoint_status = %v", es)
	}
	if c := alpha["counters"].(map[string]any); c["total_requests"] != float64(77) || c["errors"] != float64(2) || c["keys"] != float64(2) {
		t.Fatalf("fallback counters = %v", c)
	}
	if e.net.countPort(19811) != 9 || e.net.countPort(19812) != 8 {
		t.Fatalf("probe counts %d/%d", e.net.countPort(19811), e.net.countPort(19812))
	}
	if beta := findCard(t, data, "beta"); beta["endpoint_status"].(map[string]any)["metrics"] != nil {
		t.Fatal("beta must not report a metrics code")
	}

	// Only an HTTP 404 on /stats triggers the fallback (500 or unreachable do not).
	for name, setup := range map[string]func(){
		"500":         func() { e.net.body(19811, "/stats", 500, map[string]any{}) },
		"unreachable": func() { e.net.refuse(19811, "/stats") },
	} {
		setup()
		e.net.reset()
		e.clk.Advance(10 * time.Second)
		e.status()
		if n := e.net.countPort(19811); n != 8 {
			t.Errorf("stats %s: %d probes, want 8", name, n)
		}
	}
	// A /metrics that is unreachable records null for metrics while stats stays 404.
	e.net.body(19811, "/stats", 404, map[string]any{})
	e.net.refuse(19811, "/metrics")
	e.clk.Advance(10 * time.Second)
	es = findCard(t, e.status(), "alpha")["endpoint_status"].(map[string]any)
	if es["stats"] != float64(404) || es["metrics"] != nil {
		t.Fatalf("unreachable /metrics: %v", es)
	}
}

func TestC_DASHBOARD_012_status_derivation_table(t *testing.T) {
	type tc struct {
		name         string
		health       func(n *fakeNet)
		ready        func(n *fakeNet)
		want         string
		reachableWas bool
	}
	h := func(code int, body any) func(*fakeNet) {
		return func(n *fakeNet) { n.body(19811, "/health", code, body) }
	}
	r := func(code int, body any) func(*fakeNet) {
		return func(n *fakeNet) { n.body(19811, "/ready", code, body) }
	}
	down := func(path string) func(*fakeNet) { return func(n *fakeNet) { n.refuse(19811, path) } }
	cases := []tc{
		{"ok", h(200, map[string]any{"status": "ok"}), r(200, map[string]any{"ready": true}), "online", true},
		{"health 401 protected", h(401, map[string]any{}), r(200, map[string]any{"ready": true}), "protected", true},
		{"health 403 protected", h(403, map[string]any{}), r(200, map[string]any{}), "protected", true},
		{"protected beats degraded body", h(401, map[string]any{"status": "degraded"}), r(200, map[string]any{"ready": false}), "protected", true},
		{"unreachable", down("/health"), r(200, map[string]any{"ready": true}), "offline", false},
		{"offline beats ready", down("/health"), r(200, map[string]any{"ready": false}), "offline", false},
		{"status degraded", h(200, map[string]any{"status": "degraded"}), r(200, map[string]any{}), "degraded", true},
		{"status error", h(200, map[string]any{"status": "error"}), r(200, map[string]any{}), "degraded", true},
		{"status unhealthy", h(200, map[string]any{"status": "unhealthy"}), r(200, map[string]any{}), "degraded", true},
		{"status other string", h(200, map[string]any{"status": "starting"}), r(200, map[string]any{}), "online", true},
		{"status not a string", h(200, map[string]any{"status": 5}), r(200, map[string]any{}), "online", true},
		{"health list body", h(200, []any{"degraded"}), r(200, map[string]any{}), "online", true},
		{"health 503", h(503, map[string]any{"status": "ok"}), r(200, map[string]any{"ready": true}), "degraded", true},
		{"health 500", h(500, map[string]any{}), r(200, map[string]any{}), "degraded", true},
		{"health 404", h(404, map[string]any{}), r(200, map[string]any{}), "degraded", true},
		{"ready false degrades", h(200, map[string]any{"status": "ok"}), r(200, map[string]any{"ready": false}), "degraded", true},
		{"ready 503 false does not degrade", h(200, map[string]any{"status": "ok"}), r(503, map[string]any{"ready": false}), "online", true},
		{"ready unreachable does not degrade", h(200, map[string]any{"status": "ok"}), down("/ready"), "online", true},
		{"ready non-bool", h(200, map[string]any{"status": "ok"}), r(200, map[string]any{"ready": "false"}), "online", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, nil, nil)
			c.health(e.net)
			c.ready(e.net)
			card := findCard(t, e.status(), "alpha")
			if card["status"] != c.want || card["reachable"] != c.reachableWas {
				t.Fatalf("status=%v reachable=%v, want %s/%v", card["status"], card["reachable"], c.want, c.reachableWas)
			}
		})
	}
}

func TestC_DASHBOARD_013_readiness_derivation_table(t *testing.T) {
	cases := []struct {
		name      string
		code      int
		body      any
		down      bool
		ready     any
		readiness string
	}{
		{"true", 200, map[string]any{"ready": true}, false, true, "ready"},
		{"false", 200, map[string]any{"ready": false}, false, false, "not_ready"},
		{"string", 200, map[string]any{"ready": "yes"}, false, nil, "unknown"},
		{"number", 200, map[string]any{"ready": 1}, false, nil, "unknown"},
		{"null", 200, map[string]any{"ready": nil}, false, nil, "unknown"},
		{"absent", 200, map[string]any{}, false, nil, "unknown"},
		{"list", 200, []any{true}, false, nil, "unknown"},
		{"503 false", 503, map[string]any{"ready": false}, false, nil, "unknown"},
		{"500 true", 500, map[string]any{"ready": true}, false, nil, "unknown"},
		{"401", 401, map[string]any{}, false, nil, "protected"},
		{"403", 403, map[string]any{"ready": true}, false, nil, "protected"},
		{"unreachable", 0, nil, true, nil, "unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, nil, nil)
			e.net.body(19811, "/health", 200, map[string]any{"status": "ok"})
			if c.down {
				e.net.refuse(19811, "/ready")
			} else {
				e.net.body(19811, "/ready", c.code, c.body)
			}
			card := findCard(t, e.status(), "alpha")
			if card["ready"] != c.ready || card["readiness"] != c.readiness {
				t.Fatalf("ready=%v readiness=%v, want %v/%s", card["ready"], card["readiness"], c.ready, c.readiness)
			}
			if card["health_http_status"] != float64(200) {
				t.Fatalf("health_http_status = %v", card["health_http_status"])
			}
			if c.down {
				if card["ready_http_status"] != nil {
					t.Fatalf("ready_http_status = %v", card["ready_http_status"])
				}
			} else if card["ready_http_status"] != float64(c.code) {
				t.Fatalf("ready_http_status = %v", card["ready_http_status"])
			}
			// A non-200 ready never degrades the wrapper; only ready:false on a 200 does.
			if want := map[bool]string{true: "degraded", false: "online"}[c.ready == false]; card["status"] != want {
				t.Fatalf("status = %v, want %s", card["status"], want)
			}
		})
	}
}

func TestC_DASHBOARD_020_model_planes_probes_shape_and_isolation(t *testing.T) {
	w := fixtureWrappers()
	w["model-registry"] = map[string]any{"status": "production", "port": 19200, "upstream": "internal", "service_kind": "internal"}
	e := newEnv(t, w, func(c *Config) { c.FetcherPort, c.MCPPort = 18787, 19100 })
	healthyWrapper(e.net, 19811)
	catalog := map[string]any{"models": []any{map[string]any{"catalog_id": "nvidia/demo", "served_model_id": "demo", "title": "Demo",
		"secret": "PRIVATE_TOKEN", "description": strings.Repeat("x", 300000)}}, "count": 1}
	e.net.body(18787, "/health", 200, map[string]any{"ok": true})
	e.net.body(18787, "/ready", 200, map[string]any{"ready": true})
	e.net.body(18787, "/stats", 200, map[string]any{"models": 1})
	e.net.body(18787, "/providers", 200, map[string]any{"providers": []any{map[string]any{"id": "nvidia"}}})
	e.net.body(18787, "/models", 200, catalog)
	e.net.body(19100, "/health", 200, map[string]any{"status": "ok"})
	e.net.body(19100, "/ready", 200, map[string]any{"ready": true})
	e.net.body(19100, "/mcp", 406, map[string]any{"error": "needs accept"})
	e.net.body(19200, "/health", 200, map[string]any{"status": "ok"})
	e.net.body(19200, "/ready", 200, map[string]any{"ready": true})
	e.net.body(19200, "/stats", 200, map[string]any{"models": 12, "live_keys": []any{"PRIVATE_TOKEN"}})
	r := e.get("/api/status")
	if r.Status != 200 || strings.Contains(r.text(), "PRIVATE_TOKEN") || len(r.Body) > 250_000 {
		t.Fatalf("status %d len=%d private=%v", r.Status, len(r.Body), strings.Contains(r.text(), "PRIVATE_TOKEN"))
	}
	planes := r.json(t)["model_planes"].(map[string]any)
	if !equalStrings(sortedKeys(planes), []string{"model_fetcher", "model_fetcher_mcp", "model_registry", "refresh_interval_sec", "stream_transport"}) ||
		planes["stream_transport"] != "server_poll_to_sse" || planes["refresh_interval_sec"] != float64(5) {
		t.Fatalf("planes = %v", sortedKeys(planes))
	}
	f := planes["model_fetcher"].(map[string]any)
	if !equalStrings(sortedKeys(f), []string{"backend_uplink", "dashboard_available", "endpoint_status", "health", "models", "models_count", "note",
		"port", "providers", "public_model_feed", "ready", "role", "service", "stats", "status"}) {
		t.Fatalf("model_fetcher keys = %v", sortedKeys(f))
	}
	if f["service"] != "model-fetcher-catalog-api" || f["port"] != float64(18787) || f["role"] != "auxiliary_metadata_only" ||
		f["public_model_feed"] != false || f["backend_uplink"] != false || f["status"] != "online" || f["dashboard_available"] != false ||
		f["note"] != "Reference metadata only; live wrapper /v1/models remains the public model feed and inference backend." ||
		f["models_count"] != float64(1) {
		t.Fatalf("model_fetcher = %.600v", f)
	}
	if fe := f["endpoint_status"].(map[string]any); !equalStrings(sortedKeys(fe), []string{"health", "models", "providers", "ready", "stats"}) || fe["models"] != float64(200) {
		t.Fatalf("fetcher endpoint_status = %v", fe)
	}
	if m := f["models"].([]any)[0].(map[string]any); m["catalog_id"] != "nvidia/demo" || len(m["description"].(string)) != 2000 {
		t.Fatalf("model row = %.200v", m)
	}
	if p := f["providers"].([]any); len(p) != 1 {
		t.Fatalf("providers = %v", p)
	}
	mcp := planes["model_fetcher_mcp"].(map[string]any)
	if !equalStrings(sortedKeys(mcp), []string{"dashboard_available", "endpoint_status", "health", "note", "port", "protocol", "ready", "service", "status"}) ||
		mcp["service"] != "model-fetcher-mcp" || mcp["port"] != float64(19100) || mcp["status"] != "online" ||
		mcp["note"] != "MCP transport remains available; its local dashboard is disabled." {
		t.Fatalf("mcp = %v", mcp)
	}
	if pr := mcp["protocol"].(map[string]any); pr["http_status"] != float64(406) || pr["transport"] != "streamable_http" {
		t.Fatalf("protocol = %v", pr)
	}
	if me := mcp["endpoint_status"].(map[string]any); !equalStrings(sortedKeys(me), []string{"health", "mcp", "ready"}) {
		t.Fatalf("mcp endpoint_status = %v", me)
	}
	reg := planes["model_registry"].(map[string]any)
	if !equalStrings(sortedKeys(reg), []string{"dashboard_available", "endpoint_status", "health", "model_feed", "models_count", "note", "port",
		"providers", "ready", "service", "stats", "status"}) {
		t.Fatalf("registry keys = %v", sortedKeys(reg))
	}
	if reg["service"] != "model-registry" || reg["port"] != float64(19200) || reg["model_feed"] != "excluded" || reg["models_count"] != float64(0) ||
		len(reg["providers"].(map[string]any)) != 0 || reg["status"] != "online" ||
		reg["note"] != "Control-plane dependency only; provider model rows are excluded from the dashboard feed. Runtime wrappers own their live model metadata and call plans." {
		t.Fatalf("registry = %v", reg)
	}
	if st := reg["stats"].(map[string]any); st["models"] != float64(12) || st["live_keys"] != nil {
		if _, has := st["live_keys"]; has || st["models"] != float64(12) {
			t.Fatalf("registry stats not redacted: %v", st)
		}
	}
	// Probe set per plane (query on /models), same credential headers.
	wantPaths := map[int][]string{18787: {"/health", "/ready", "/stats", "/providers", "/models?limit=250"}, 19100: {"/health", "/ready", "/mcp"}}
	for port, paths := range wantPaths {
		got := map[string]bool{}
		for _, c := range e.net.snapshot() {
			if c.Port == port {
				p := c.Path
				if c.Query != "" {
					p += "?" + c.Query
				}
				got[p] = true
			}
		}
		for _, p := range paths {
			if !got[p] {
				t.Errorf("port %d: no probe %s (%v)", port, p, got)
			}
		}
	}

	// A plane outage never affects wrapper status: everything down, alpha stays online.
	e2 := newEnv(t, nil, nil)
	e2.net.body(19811, "/health", 200, map[string]any{"status": "ok"})
	e2.net.body(19811, "/ready", 200, map[string]any{"ready": true})
	d2 := e2.status()
	if findCard(t, d2, "alpha")["status"] != "online" {
		t.Fatal("alpha not online during plane outage")
	}
	for _, k := range []string{"model_fetcher", "model_fetcher_mcp", "model_registry"} {
		if s := d2["model_planes"].(map[string]any)[k].(map[string]any)["status"]; s != "degraded" {
			// unrouted ports answer 404 (reachable), so a plane with 404 health is degraded; refused would be offline.
			t.Errorf("%s status = %v", k, s)
		}
	}
	e2.net.refuse(8787, "/health")
	e2.clk.Advance(10 * time.Second)
	if s := e2.status()["model_planes"].(map[string]any)["model_fetcher"].(map[string]any)["status"]; s != "offline" {
		t.Fatalf("refused fetcher status = %v", s)
	}
	// Default registry port is 9200 when wrappers.json has no model-registry entry; defaults are 8787 and 9100.
	if e2.net.countPort(9200) == 0 || e2.net.countPort(8787) == 0 || e2.net.countPort(9100) == 0 {
		t.Fatalf("default plane ports not probed: %v", e2.net.ports())
	}
}

func TestC_DASHBOARD_020_fetcher_models_cap_is_four_mib(t *testing.T) {
	e := newEnv(t, nil, nil)
	for _, c := range []struct {
		size int
		want float64
	}{{3 << 20, 200}, {5 << 20, -1}} {
		pad := strings.Repeat("a", c.size)
		e.net.raw(8787, "/models", 200, "application/json", []byte(`{"models":[],"pad":"`+pad+`"}`))
		e.clk.Advance(10 * time.Second)
		es := e.status()["model_planes"].(map[string]any)["model_fetcher"].(map[string]any)["endpoint_status"].(map[string]any)
		if c.want < 0 {
			if es["models"] != nil {
				t.Errorf("5 MiB models body accepted: %v", es["models"])
			}
		} else if es["models"] != c.want {
			t.Errorf("3 MiB models body: %v", es["models"])
		}
	}
}

func TestC_DASHBOARD_021_source_state_table(t *testing.T) {
	pr := func(code int, body string) probeResult {
		if code == 0 {
			return probeResult{body: emptyBody()}
		}
		return probeResult{code: code, reached: true, body: parseBody([]byte(body))}
	}
	cases := []struct {
		name   string
		h, r   probeResult
		wanted string
	}{
		{"health unreachable", pr(0, ""), pr(200, `{"ready":true}`), "offline"},
		{"health 401", pr(401, `{}`), pr(200, `{}`), "protected"},
		{"health 403", pr(403, `{}`), pr(0, ""), "protected"},
		{"ready 401", pr(200, `{}`), pr(401, `{}`), "protected"},
		{"ready 403", pr(200, `{}`), pr(403, `{}`), "protected"},
		{"health 500", pr(500, `{}`), pr(200, `{}`), "degraded"},
		{"health 404", pr(404, `{}`), pr(200, `{}`), "degraded"},
		{"ready 503 degrades (unlike wrappers)", pr(200, `{}`), pr(503, `{"ready":false}`), "degraded"},
		{"ready 404 degrades", pr(200, `{}`), pr(404, `{}`), "degraded"},
		{"ready unreachable keeps online", pr(200, `{}`), pr(0, ""), "online"},
		{"ready false", pr(200, `{}`), pr(200, `{"ready":false}`), "degraded"},
		{"ready true", pr(200, `{}`), pr(200, `{"ready":true}`), "online"},
		{"ready non-bool", pr(200, `{}`), pr(200, `{"ready":"no"}`), "online"},
		{"ready absent", pr(200, `{"status":"degraded"}`), pr(200, `{}`), "online"},
	}
	for _, c := range cases {
		if got := sourceState(c.h, c.r); got != c.wanted {
			t.Errorf("%s: %s, want %s", c.name, got, c.wanted)
		}
	}
	// Through the API: a fetcher whose /ready is 503 is degraded while an identical wrapper stays online.
	e := newEnv(t, nil, nil)
	e.net.body(8787, "/health", 200, map[string]any{"ok": true})
	e.net.body(8787, "/ready", 503, map[string]any{"ready": false})
	e.net.body(19811, "/health", 200, map[string]any{"status": "ok"})
	e.net.body(19811, "/ready", 503, map[string]any{"ready": false})
	d := e.status()
	if d["model_planes"].(map[string]any)["model_fetcher"].(map[string]any)["status"] != "degraded" || findCard(t, d, "alpha")["status"] != "online" {
		t.Fatalf("plane vs wrapper derivation differ: %v", d["model_planes"])
	}
}
