// Parity: dashboard/app.py:25-33,41,645-706 | DASHBOARD-027, DASHBOARD-028, DASHBOARD-029, DASHBOARD-030, DASHBOARD-031, DASHBOARD-032, DASHBOARD-033

package dashboardd

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

const (
	detailUnknown  = `{"detail":"Unknown wrapper"}`
	detailFrozen   = `{"detail":"Pending wrapper is frozen; dashboard access is disabled"}`
	detailGone     = `{"detail":"Per-wrapper dashboards are disabled; use the unified dashboard"}`
	detailNotAllow = `{"detail":"Dashboard proxy permits only selected read-only endpoints"}`
	detailCapacity = `{"detail":"Dashboard connection capacity reached; retry shortly"}`
	detailRedirect = `{"detail":"Wrapper redirect blocked by dashboard"}`
	detailTooBig   = `{"detail":"Wrapper response exceeds dashboard limit"}`
	detailDown     = `{"detail":"Wrapper is unavailable or timed out"}`
)

func TestC_DASHBOARD_027_gating_order_and_codes_before_any_outbound_call(t *testing.T) {
	chk := inv.Start()
	w := fixtureWrappers()
	w["dashboard"] = map[string]any{"status": "production", "port": 19899}
	w["panel"] = map[string]any{"status": "production", "port": 19898, "service_kind": "dashboard"}
	e := newEnv(t, w, nil)
	cases := []struct {
		name, path string
		status     int
		body       string
	}{
		{"unknown wrapper", "/wrappers/ghost/health", 404, detailUnknown},
		{"unknown wrapper, bad path (name checked first)", "/wrappers/ghost/v1/chat/completions", 404, detailUnknown},
		{"pending wrapper", "/wrappers/blackbox/health", 409, detailFrozen},
		{"pending, per-wrapper dashboard (pending checked first)", "/wrappers/opencode/dashboard", 409, detailFrozen},
		{"pending, bad path", "/wrappers/blackbox/v1/chat/completions", 409, detailFrozen},
		{"dashboard entry cannot be proxied", "/wrappers/dashboard/health", 409, detailFrozen},
		{"service_kind dashboard cannot be proxied", "/wrappers/panel/health", 409, detailFrozen},
		{"per-wrapper dashboard", "/wrappers/alpha/dashboard", 410, detailGone},
		{"per-wrapper dashboard.html", "/wrappers/alpha/dashboard.html", 410, detailGone},
		{"dashboard is checked before the allow-list", "/wrappers/beta/dashboard", 410, detailGone},
		{"path outside the allow-list", "/wrappers/alpha/v1/chat/completions", 404, detailNotAllow},
		{"empty path is not allow-listed", "/wrappers/alpha/", 404, detailNotAllow},
		{"dashboard prefix is not a dashboard", "/wrappers/alpha/dashboard/x", 404, detailNotAllow},
	}
	for _, c := range cases {
		r := e.get(c.path)
		if r.Status != c.status || r.text() != c.body {
			t.Errorf("%s: GET %s = %d %s, want %d %s", c.name, c.path, r.Status, r.Body, c.status, c.body)
		}
		for _, h := range []string{"Cache-Control", "X-Content-Type-Options", "Referrer-Policy"} {
			if r.Header.Get(h) == "" {
				t.Errorf("%s: missing %s", c.name, h)
			}
		}
	}
	// Non-GET is 405 from the router, never an upstream call.
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE", "HEAD"} {
		if r := e.do(m, "/wrappers/alpha/health"); r.Status != 405 {
			t.Errorf("%s = %d", m, r.Status)
		}
	}
	if n := e.net.count(); n != 0 {
		t.Fatalf("%d outbound calls happened for rejected requests", n)
	}

	// The scope check is first: an unusable file or an invalid active port is 503 even for an unknown name.
	writeRaw(t, e.dir, "nope")
	if r := e.get("/wrappers/ghost/health"); r.Status != 503 || r.text() != scopeUnavailable {
		t.Fatalf("invalid scope: %d %s", r.Status, r.Body)
	}
	w2 := fixtureWrappers()
	w2["alpha"].(map[string]any)["port"] = 0
	writeWrappers(t, e.dir, w2, nil)
	if r := e.get("/wrappers/ghost/health"); r.Status != 503 || r.text() != `{"detail":"Invalid port metadata for alpha"}` {
		t.Fatalf("invalid port: %d %s", r.Status, r.Body)
	}
	if n := e.net.count(); n != 0 {
		t.Fatalf("%d outbound calls", n)
	}
	chk.AssertQuiescent(t)
}

var wantProxyPaths = []string{
	"/health", "/ready", "/stats", "/version", "/api/version", "/events", "/metrics", "/metrics/prom", "/metrics/tokens",
	"/metrics/models", "/metrics/models/timeseries", "/metrics/keys", "/metrics/activity", "/metrics/rate-limits",
	"/metrics/model-status", "/metrics/chart/hourly", "/metrics/chart/daily", "/v1/models", "/v1/capabilities",
	"/catalog/health", "/catalog/stats", "/catalog/providers", "/catalog/models", "/catalog/model", "/catalog/provider-models",
}

func TestC_DASHBOARD_028_proxy_allowlist_is_exact_and_get_only(t *testing.T) {
	chk := inv.Start()
	got := ProxyPaths()
	sort.Strings(got)
	want := append([]string(nil), wantProxyPaths...)
	sort.Strings(want)
	if strings.Join(got, " ") != strings.Join(want, " ") || len(got) != 25 {
		t.Fatalf("allow-list = %v", got)
	}
	e := newEnv(t, nil, nil)
	for _, p := range wantProxyPaths {
		if p == "/events" {
			e.net.raw(19811, p, 200, "application/json", []byte(`{"ok":true}`))
		} else {
			e.net.raw(19811, p, 200, "application/json", []byte(`{"path":"`+p+`"}`))
		}
	}
	for _, p := range wantProxyPaths {
		r := e.get("/wrappers/alpha" + p)
		if r.Status != 200 || !strings.Contains(r.text(), `"ok":true`) && !strings.Contains(r.text(), p) {
			t.Errorf("allow-listed %s = %d %s", p, r.Status, r.Body)
		}
	}
	if e.net.count() != len(wantProxyPaths) {
		t.Fatalf("%d upstream calls for %d allow-listed paths", e.net.count(), len(wantProxyPaths))
	}
	e.net.reset()

	rejected := []string{
		"/v1/chat/completions", "/v1/messages", "/v1/responses", "/openrouter/keys/list", "/metrics/reset", "/internal/status",
		"/../health", "/%2e%2e/health", "/http://elsewhere/health", "/v1/models/some-model", "/health/", "/ready/", "/stats/",
		"/metrics/", "/metrics/chart", "/metrics/chart/hourly/", "/catalog", "/catalog/models/x", "/Health", "/HEALTH",
		"/events/", "/version/", "//health", "/./health", "/health%00", "/health;x", "/dashboard", "/dashboard.html",
		"/v1/models%2fx", "/api/version/x", "/openapi.json", "/docs",
	}
	for _, p := range rejected {
		r := e.get("/wrappers/alpha" + p)
		switch p {
		case "/dashboard", "/dashboard.html":
			if r.Status != 410 {
				t.Errorf("%s = %d, want 410", p, r.Status)
			}
		default:
			if r.Status != 404 && r.Status != 400 {
				t.Errorf("rejected %q = %d %s", p, r.Status, r.Body)
			}
		}
	}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		for _, p := range wantProxyPaths {
			if r := e.do(m, "/wrappers/alpha"+p); r.Status != 405 {
				t.Errorf("%s %s = %d, want 405", m, p, r.Status)
			}
		}
	}
	if n := e.net.count(); n != 0 {
		t.Fatalf("a rejected path reached an upstream (%d calls): %v", n, e.net.snapshot())
	}
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_029_query_credentials_are_stripped(t *testing.T) {
	chk := inv.Start()
	e := newEnv(t, nil, nil)
	e.net.raw(19811, "/metrics/models", 200, "application/json", []byte(`{}`))
	cases := []struct{ in, want string }{
		// the reference vector
		{"window=24h&token=bad&api_key=bad&auth=bad&secret=bad&limit=3", "window=24h&limit=3"},
		{"", ""},
		{"window=24h", "window=24h"},
		// duplicates, order and blank values are kept
		{"a=1&b=&a=2&c", "a=1&b=&a=2&c="},
		{"b=2&a=1", "b=2&a=1"},
		// case-insensitive substring match on the KEY: these are dropped as well
		{"max_tokens=5&limit=1", "limit=1"},
		{"next_token=x&limit=1", "limit=1"},
		{"author=me&limit=1", "limit=1"},
		{"API-Key=1&apikey=2&Api_Key=3&x=1", "x=1"},
		{"Authorization=Bearer+zzz&PASSWORD=p&Credential=c&SECRET=s&x=1", "x=1"},
		{"mytokenx=1&x=1", "x=1"},
		// values are never inspected, only keys
		{"q=token&r=secret", "q=token&r=secret"},
		// urlencode rebuild: spaces, percent escapes and non-ASCII are re-encoded
		{"q=a+b&r=a%20b&s=%C3%A9", "q=a+b&r=a+b&s=%C3%A9"},
		{"q=a%2Bb&r=x%26y", "q=a%2Bb&r=x%26y"},
		{"k%20ey=v", "k+ey=v"},
	}
	for _, c := range cases {
		e.net.reset()
		target := "/wrappers/alpha/metrics/models"
		if c.in != "" {
			target += "?" + c.in
		}
		if r := e.get(target); r.Status != 200 {
			t.Fatalf("%q: %d %s", c.in, r.Status, r.Body)
		}
		calls := e.net.snapshot()
		if len(calls) != 1 || calls[0].Port != 19811 || calls[0].Path != "/metrics/models" || calls[0].Query != c.want {
			t.Errorf("query %q -> upstream %+v, want query %q", c.in, calls, c.want)
		}
	}
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_030_proxy_forwards_exactly_four_request_headers(t *testing.T) {
	chk := inv.Start()
	srv := newRawServer(t, func(string) string { return httpResp(200, "application/json", `{}`) })
	w := map[string]any{"alpha": map[string]any{"status": "production", "port": srv.port()}}
	e := newEnv(t, w, func(c *Config) { c.Transport = nil })
	e.get("/wrappers/alpha/stats",
		"Authorization", "Bearer abc", "X-API-Key", "k1", "Accept", "text/event-stream", "Last-Event-ID", "42",
		"Cookie", "sid=1", "X-Forwarded-For", "9.9.9.9", "X-Forwarded-Host", "evil", "User-Agent", "agent-x",
		"X-Wrapper-Dashboard", "0", "Accept-Encoding", "gzip", "Origin", "http://x", "Referer", "http://x/y", "Proxy-Authorization", "p")
	reqs := srv.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d upstream requests", len(reqs))
	}
	names, vals := headerLines(reqs[0])
	want := []string{"accept", "authorization", "host", "last-event-id", "x-api-key"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("upstream header names = %v, want %v\n%s", names, want, reqs[0])
	}
	if vals["authorization"] != "Bearer abc" || vals["x-api-key"] != "k1" || vals["accept"] != "text/event-stream" || vals["last-event-id"] != "42" {
		t.Fatalf("values = %v", vals)
	}
	// Names are sent lower-case, as the original sent them.
	for _, n := range []string{"\r\nauthorization: ", "\r\nx-api-key: ", "\r\naccept: ", "\r\nlast-event-id: "} {
		if !strings.Contains(reqs[0], n) {
			t.Errorf("request head lacks lower-case %q:\n%s", strings.TrimSpace(n), reqs[0])
		}
	}

	// No defaults are added on the proxy path (unlike status probes): no Accept, no X-Wrapper-Dashboard.
	e.get("/wrappers/alpha/stats")
	reqs = srv.requests()
	names, _ = headerLines(reqs[1])
	if strings.Join(names, ",") != "host" {
		t.Fatalf("bare request carried defaults: %v\n%s", names, reqs[1])
	}
	e.srv.Close() // closes the idle upstream connections, which ends the raw server's connection goroutines
	_ = srv.ln.Close()
	srv.wg.Wait()
	chk.AssertQuiescent(t)
}

// headerLines parses a raw request head into the sorted lower-case header names and their values.
func headerLines(head string) ([]string, map[string]string) {
	vals := map[string]string{}
	var names []string
	for i, line := range strings.Split(strings.TrimRight(head, "\r\n"), "\r\n") {
		if i == 0 {
			continue
		}
		k, v, _ := strings.Cut(line, ":")
		k = strings.ToLower(k)
		names = append(names, k)
		vals[k] = strings.TrimSpace(v)
	}
	sort.Strings(names)
	return names, vals
}

func TestC_DASHBOARD_031_slot_capacity_503_and_independent_pools(t *testing.T) {
	chk := inv.Start()
	e := healthyEnv(t, func(c *Config) { c.ProxyWait = 60 * time.Millisecond })
	hold := make(chan struct{})
	e.net.gate = func(c call) {
		if _, dash := c.Header["X-Wrapper-Dashboard"]; !dash && c.Path == "/metrics" { // proxied request, not a probe
			<-hold
		}
	}
	e.net.raw(19811, "/metrics", 200, "text/plain", []byte("m 1\n"))
	e.net.raw(19811, "/version", 200, "application/json", []byte(`{"v":1}`))
	e.net.raw(19811, "/events", 200, "text/event-stream", []byte("data: x\n\n"))

	var wg sync.WaitGroup
	statuses := make([]int, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); statuses[i] = e.get("/wrappers/alpha/metrics").Status }(i)
	}
	waitUntil(t, 3*time.Second, "proxy pool full", func() bool { p, x, s := e.srv.SlotsFree(); return x == 0 && p == 8 && s == 8 })
	// Ninth caller waits (ProxyWait here, 2 s by default) and is refused.
	start := time.Now()
	if r := e.get("/wrappers/alpha/version"); r.Status != 503 || r.text() != detailCapacity {
		t.Fatalf("ninth request: %d %s", r.Status, r.Body)
	} else if time.Since(start) < 50*time.Millisecond {
		t.Fatal("capacity refusal did not wait for a slot")
	}
	// The three pools are independent: SSE and status polling still work while the proxy pool is exhausted.
	if r := e.get("/wrappers/alpha/events"); r.Status != 200 || r.text() != "data: x\n\n" {
		t.Fatalf("events with a full proxy pool: %d %s", r.Status, r.Body)
	}
	if r := e.get("/api/status"); r.Status != 200 {
		t.Fatalf("status with a full proxy pool: %d", r.Status)
	}
	close(hold)
	wg.Wait()
	for i, s := range statuses {
		if s != 200 {
			t.Errorf("held request %d = %d", i, s)
		}
	}
	if p, x, s := e.srv.SlotsFree(); p != 8 || x != 8 || s != 8 {
		t.Fatalf("slots after release = %d %d %d", p, x, s)
	}
	if o, c := e.net.bodies(); o != c {
		t.Fatalf("%d upstream bodies opened, %d closed", o, c)
	}
	if defaultTimeouts().ProxyTotal != 8*time.Second || defaultTimeouts().ProxySockRead != 5*time.Second || defaultTimeouts().EventsSockRead != 45*time.Second {
		t.Fatalf("default proxy timeouts: %+v", defaultTimeouts())
	}
	cfg := Config{}
	cfg.defaults()
	if cfg.ProxyWait != 2*time.Second {
		t.Fatalf("default slot wait %v", cfg.ProxyWait)
	}
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_031_upstream_failures_map_to_502_and_release_the_slot(t *testing.T) {
	chk := inv.Start()
	e := newEnv(t, nil, func(c *Config) {
		c.Timeouts = Timeouts{ProbeTotal: time.Second, ProbeSockRead: time.Second, ProxyTotal: 150 * time.Millisecond,
			ProxySockRead: 100 * time.Millisecond, EventsSockRead: 100 * time.Millisecond}
	})
	var redirects int32
	e.net.handle(19811, "/stats", func(*http.Request) (*http.Response, error) {
		atomic.AddInt32(&redirects, 1)
		r := e.net.resp(302, "text/html", []byte("moved"))
		r.Header.Set("Location", "http://127.0.0.1:19812/health")
		return r, nil
	})
	e.net.refuse(19811, "/ready")
	e.net.hang(19811, "/metrics")
	e.net.raw(19811, "/metrics/prom", 200, "text/plain", bytes.Repeat([]byte("x"), 4<<20+1))
	e.net.raw(19811, "/metrics/tokens", 200, "text/plain", bytes.Repeat([]byte("x"), 4<<20))
	e.net.hang(19811, "/events")
	for _, c := range []struct {
		path   string
		status int
		body   string
	}{
		{"/stats", 502, detailRedirect},
		{"/ready", 502, detailDown},
		{"/metrics", 502, detailDown}, // total timeout
		{"/metrics/prom", 502, detailTooBig},
		{"/events", 502, detailDown}, // no response headers within sock_read
	} {
		r := e.get("/wrappers/alpha" + c.path)
		if r.Status != c.status || r.text() != c.body {
			t.Errorf("%s = %d %s, want %d %s", c.path, r.Status, r.Body, c.status, c.body)
		}
		if p, x, s := e.srv.SlotsFree(); p != 8 || x != 8 || s != 8 {
			t.Errorf("%s: slots = %d %d %d", c.path, p, x, s)
		}
	}
	if atomic.LoadInt32(&redirects) != 1 {
		t.Errorf("the redirect was followed (%d requests)", redirects)
	}
	// Exactly 4 MiB is allowed.
	if r := e.get("/wrappers/alpha/metrics/tokens"); r.Status != 200 || len(r.Body) != 4<<20 {
		t.Fatalf("4 MiB body: %d (%d bytes)", r.Status, len(r.Body))
	}
	waitUntil(t, 2*time.Second, "upstream bodies closed", func() bool { o, c := e.net.bodies(); return o == c })
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_032_non_stream_passthrough_is_verbatim(t *testing.T) {
	chk := inv.Start()
	e := newEnv(t, nil, nil)
	secretBody := []byte(`{"live_keys":["nvapi-SECRET"],"token":"t","error":"boom","data":[1,2,3]}` + "\n")
	for _, st := range []int{200, 201, 401, 404, 429, 500, 503} {
		e.net.handle(19811, "/stats", func(*http.Request) (*http.Response, error) {
			r := e.net.resp(st, "application/json; charset=utf-8", secretBody)
			r.Header.Set("Retry-After", "30")
			r.Header.Set("Set-Cookie", "sid=1")
			r.Header.Set("X-Request-ID", "abc")
			r.Header.Set("Cache-Control", "max-age=60")
			r.Header.Set("Content-Encoding", "identity")
			return r, nil
		})
		r := e.get("/wrappers/alpha/stats")
		if r.Status != st || !bytes.Equal(r.Body, secretBody) {
			t.Fatalf("%d: got %d %q (the body must not be redacted or rewritten)", st, r.Status, r.Body)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
			t.Errorf("%d: content-type %q", st, ct)
		}
		for _, h := range []string{"Retry-After", "Set-Cookie", "X-Request-Id", "Content-Encoding"} {
			if r.Header.Get(h) != "" {
				t.Errorf("%d: upstream header %s was forwarded", st, h)
			}
		}
		// Global headers win over the upstream Cache-Control.
		if r.Header.Get("Cache-Control") != "no-store" || r.Header.Get("X-Content-Type-Options") != "nosniff" || r.Header.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%d: global headers %v", st, r.Header)
		}
	}
	// Non-JSON and binary bodies are passed byte for byte; a missing Content-Type becomes octet-stream.
	bin := []byte{0, 1, 2, 0xff, 0xfe, '\r', '\n', '{'}
	e.net.raw(19811, "/version", 200, "", bin)
	r := e.get("/wrappers/alpha/version")
	if !bytes.Equal(r.Body, bin) || r.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("binary: %q %q", r.Body, r.Header.Get("Content-Type"))
	}
	e.net.raw(19811, "/api/version", 200, "text/html", []byte("<html>\r\n<body>x</body></html>"))
	r = e.get("/wrappers/alpha/api/version")
	if r.text() != "<html>\r\n<body>x</body></html>" || r.Header.Get("Content-Type") != "text/html" {
		t.Fatalf("html: %q %q", r.Body, r.Header.Get("Content-Type"))
	}
	// An empty body is still a complete response with the upstream status.
	e.net.raw(19811, "/ready", 204, "application/json", nil)
	if r := e.get("/wrappers/alpha/ready"); r.Status != 204 || len(r.Body) != 0 {
		t.Fatalf("empty body: %d %q", r.Status, r.Body)
	}
	chk.AssertQuiescent(t)
}

// eventsServer serves the real handler over loopback so chunking, flushing and aborts are observable.
func TestC_DASHBOARD_033_events_passthrough_is_byte_exact(t *testing.T) {
	chk := inv.Start()
	e := newEnv(t, nil, nil)
	pw := e.net.stream(19811, "/events", 200, "text/event-stream; charset=utf-8")
	ts := fakeServe(t, e)
	res, sr, stop := openStream(t, ts.URL+"/wrappers/alpha/events?token=x", "Last-Event-ID", "7")
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" || res.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("head: %d %v", res.StatusCode, res.Header)
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("global headers missing on SSE passthrough: %v", res.Header)
	}
	// CRLF framing, unknown event names, comments and a partial frame all arrive untouched and promptly.
	chunks := []string{"event: weird-name\r\ndata: 1\r\n\r\n", ": comment\n\n", "id: 9\nretry: 10\ndata: [DONE]\n\n", "data: par"}
	go func() {
		for _, c := range chunks {
			_, _ = pw.Write([]byte(c))
			time.Sleep(5 * time.Millisecond)
		}
	}()
	want := strings.Join(chunks, "")
	got := make([]byte, 0, len(want))
	buf := make([]byte, 256)
	deadline := time.Now().Add(3 * time.Second)
	for len(got) < len(want) && time.Now().Before(deadline) {
		n, err := sr.br.Read(buf)
		got = append(got, buf[:n]...)
		if err != nil {
			break
		}
	}
	if string(got) != want {
		t.Fatalf("passthrough bytes differ:\n got %q\nwant %q", got, want)
	}
	if calls := e.net.snapshot(); len(calls) != 1 || calls[0].Query != "" || calls[0].Header["last-event-id"] == nil {
		t.Fatalf("upstream call: %+v", calls)
	}
	if _, x, s := e.srv.SlotsFree(); s != 7 || x != 8 {
		t.Fatalf("an open /events stream must hold one stream slot: proxy=%d stream=%d", x, s)
	}
	// Normal EOF: the slot and the upstream connection are released and the client sees a clean end.
	_ = pw.Close()
	if rest, err := io.ReadAll(sr.br); err != nil {
		t.Fatalf("clean EOF expected: %q %v", rest, err)
	}
	waitUntil(t, 3*time.Second, "slot released at EOF", func() bool { _, _, s := e.srv.SlotsFree(); return s == 8 })
	stop()
	waitUntil(t, 3*time.Second, "bodies closed", func() bool { o, c := e.net.bodies(); return o == c })
	ts.Close()
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_033_events_cleanup_on_disconnect_upstream_error_and_idle_timeout(t *testing.T) {
	chk := inv.Start()
	e := newEnv(t, nil, func(c *Config) {
		c.Timeouts = Timeouts{ProbeTotal: time.Second, ProbeSockRead: time.Second, ProxyTotal: time.Second, ProxySockRead: time.Second,
			EventsSockRead: 300 * time.Millisecond}
	})
	ts := fakeServe(t, e)
	release := func() bool { _, x, s := e.srv.SlotsFree(); return x == 8 && s == 8 }

	// Client disconnect.
	pw := e.net.stream(19811, "/events", 200, "text/event-stream")
	_, sr, stop := openStream(t, ts.URL+"/wrappers/alpha/events")
	go func() { _, _ = pw.Write([]byte("data: 1\n\n")) }()
	if f := sr.frame(t); f[0] != 'd' {
		t.Fatalf("first frame %q", f)
	}
	stop()
	waitUntil(t, 3*time.Second, "slot released after client disconnect", release)
	waitUntil(t, 3*time.Second, "upstream closed after client disconnect", func() bool { o, c := e.net.bodies(); return o == c })

	// Upstream read error after the head: the client sees a truncated body (never a clean end).
	pw2 := e.net.stream(19811, "/events", 200, "text/event-stream")
	res, sr2, stop2 := openStream(t, ts.URL+"/wrappers/alpha/events")
	go func() { _, _ = pw2.Write([]byte("data: 2\n\n")); _ = pw2.CloseWithError(io.ErrUnexpectedEOF) }()
	sr2.frame(t)
	if rest, err := io.ReadAll(sr2.br); err == nil {
		t.Fatalf("upstream error must truncate the response, got a clean end (%q, status %d)", rest, res.StatusCode)
	}
	stop2()
	waitUntil(t, 3*time.Second, "slot released after upstream error", release)

	// Idle longer than sock_read (45 s in production): the stream is cut and the slot is returned.
	pw3 := e.net.stream(19811, "/events", 200, "text/event-stream")
	_, sr3, stop3 := openStream(t, ts.URL+"/wrappers/alpha/events")
	go func() { _, _ = pw3.Write([]byte("data: 3\n\n")) }()
	sr3.frame(t)
	if _, err := io.ReadAll(sr3.br); err == nil {
		t.Fatal("an idle upstream must end the passthrough abnormally")
	}
	stop3()
	waitUntil(t, 3*time.Second, "slot released after idle timeout", release)

	// The client goes away before the upstream even answers: the slot is returned too.
	e.net.hang(19811, "/events")
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/wrappers/alpha/events", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req); err == nil {
			res.Body.Close()
		}
	}()
	waitUntil(t, 3*time.Second, "slot held while waiting for the upstream", func() bool { _, _, s := e.srv.SlotsFree(); return s == 7 })
	cancel()
	<-done
	waitUntil(t, 3*time.Second, "slot released after pre-response disconnect", release)

	waitUntil(t, 3*time.Second, "handlers to finish", func() bool { return e.srv.Tracker().InFlight() == 0 })
	ts.Close()
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_033_non_200_or_non_sse_events_reply_is_buffered_like_any_path(t *testing.T) {
	chk := inv.Start()
	e := newEnv(t, nil, nil)
	e.net.raw(19811, "/events", 200, "application/json", []byte(`{"not":"sse"}`))
	r := e.get("/wrappers/alpha/events")
	if r.Status != 200 || r.text() != `{"not":"sse"}` || r.Header.Get("X-Accel-Buffering") != "" || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("non-SSE 200: %d %v %q", r.Status, r.Header, r.Body)
	}
	e.net.raw(19811, "/events", 503, "text/event-stream", []byte("data: unavailable\n\n"))
	r = e.get("/wrappers/alpha/events")
	if r.Status != 503 || r.text() != "data: unavailable\n\n" || r.Header.Get("X-Accel-Buffering") != "" {
		t.Fatalf("non-200 SSE: %d %v %q", r.Status, r.Header, r.Body)
	}
	e.net.raw(19811, "/events", 401, "application/json", []byte(`{"detail":"auth"}`))
	if r = e.get("/wrappers/alpha/events"); r.Status != 401 || r.text() != `{"detail":"auth"}` {
		t.Fatalf("401: %d %q", r.Status, r.Body)
	}
	if p, x, s := e.srv.SlotsFree(); p != 8 || x != 8 || s != 8 {
		t.Fatalf("slots = %d %d %d", p, x, s)
	}
	// Only /events takes the stream path: an SSE content type elsewhere is an ordinary buffered body.
	e.net.raw(19811, "/metrics", 200, "text/event-stream", []byte("data: x\n\n"))
	if r = e.get("/wrappers/alpha/metrics"); r.Status != 200 || r.text() != "data: x\n\n" || r.Header.Get("X-Accel-Buffering") != "" {
		t.Fatalf("SSE type on another path: %d %v", r.Status, r.Header)
	}
	chk.AssertQuiescent(t)
}
