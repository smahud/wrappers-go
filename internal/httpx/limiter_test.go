// Parity: n/a (contract tests AUTH-012, 013, 016, 021..025, RESPONSES-006, METRICS-018, CONTRACT-029, 031; code under test carries the Parity headers)
package httpx

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestC_AUTH_012_openrouter_auth_flow_and_order(t *testing.T) {
	good := hdr("Authorization", "Bearer tok")
	o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
	// (5) request id and latency after the request was passed on; (3) dual headers.
	r := post(o.H, "/v1/chat/completions", hdr("Authorization", "Bearer stale", "x-api-key", "tok"))
	if r.Status != 200 || r.Header.Get("X-Request-Id") != "00000000-0000-4000-8000-0000000000bb" || r.Header.Get("X-Process-Time") != "0.000" {
		t.Errorf("dual headers authenticate and the response carries id/latency: %d %v", r.Status, r.Header)
	}
	// Auth precedes the rate limit: unauthenticated requests do not consume the bucket.
	for i := 0; i < 20; i++ {
		post(o.H, "/v1/chat/completions", nil)
	}
	if o.Limiter.Keys() != 1 { // only the authorised call above
		t.Errorf("unauthenticated requests must not touch the limiter store: %d keys", o.Limiter.Keys())
	}
	// Unknown non-public paths are 401 before routing; authorised they get FastAPI's 404.
	authErr(t, post(o.H, "/no/such/route", nil), 401, "Unauthorized", "authentication_error")
	if r := post(o.H, "/no/such/route", good); r.Status != 404 || r.Body != `{"detail":"Not Found"}` {
		t.Errorf("authorised unknown path: %d %q", r.Status, r.Body)
	}
	// OPTIONS passes without auth and without limiting.
	if r := serve(o.H, "OPTIONS", "/v1/chat/completions", nil, nil, loopback); r.Status != 405 || r.Body != `{"detail":"Method Not Allowed"}` {
		t.Errorf("OPTIONS goes to routing: %d %q", r.Status, r.Body)
	}
	// The error metric counts every local error of the auth layer.
	o = newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
	post(o.H, "/v1/chat/completions", nil)
	o.Limiter.rpm = 1
	post(o.H, "/v1/chat/completions", good)
	post(o.H, "/v1/chat/completions", good)
	serve(o.H, "GET", "/openrouter/keys/x", nil, nil, "203.0.113.9:1")
	if fmt.Sprint(o.Errors) != "[401 429 403]" {
		t.Errorf("error metric calls: %v", o.Errors)
	}
	// Management: loopback only (403 first, no token check), dedicated token, never open.
	m := newOpenRouter(t, OpenRouterSettings{DisableAuth: true, Origins: ParseAllowedOrigins("")}, "BEARER_TOKEN", "inference", "OPENROUTER_MANAGEMENT_TOKEN", "mgmt")
	remote := serve(m.H, "GET", "/openrouter/keys/x", hdr("Authorization", "Bearer mgmt"), nil, "203.0.113.9:1")
	authErr(t, remote, 403, "OpenRouter management API is loopback-only", "authentication_error")
	if r := serve(m.H, "GET", "/openrouter/keys/x", hdr("Authorization", "Bearer mgmt"), nil, ""); r.Status != 403 {
		t.Errorf("a missing peer is not loopback: %d", r.Status)
	}
	r = serve(m.H, "GET", "/openrouter/keys/x", hdr("Authorization", "Bearer inference"), nil, loopback)
	authErr(t, r, 401, "Unauthorized", "authentication_error")
	if r.Header.Get("WWW-Authenticate") != "Bearer" {
		t.Error("management 401 carries WWW-Authenticate: Bearer")
	}
	if r := serve(m.H, "GET", "/openrouter/keys/x", hdr("Authorization", "Bearer mgmt"), nil, "[::1]:5000"); r.Status != 200 {
		t.Errorf("IPv6 loopback with the management token: %d", r.Status)
	}
	// '/openrouter' without a trailing slash is not management.
	if r := serve(m.H, "GET", "/openrouter", nil, nil, "203.0.113.9:1"); r.Status == 403 {
		t.Error("/openrouter is not a management path")
	}
	// No management token anywhere -> 503, even with DISABLE_AUTH and REQUIRE_AUTH=false.
	m = newOpenRouter(t, OpenRouterSettings{DisableAuth: true, RequireAuth: false})
	authErr(t, serve(m.H, "GET", "/openrouter/keys/x", nil, nil, loopback), 503, "Server auth not configured", "authentication_error")
	// Token chain: OPENROUTER_MANAGEMENT_TOKEN, MANAGEMENT_TOKEN, BEARER_TOKEN; a blank dedicated token does not fall back.
	for _, c := range []struct {
		kv   []string
		want string
	}{
		{[]string{"OPENROUTER_MANAGEMENT_TOKEN", " a ", "MANAGEMENT_TOKEN", "b", "BEARER_TOKEN", "c"}, "a"},
		{[]string{"MANAGEMENT_TOKEN", "b", "BEARER_TOKEN", "c"}, "b"},
		{[]string{"BEARER_TOKEN", " c "}, "c"},
		{[]string{"OPENROUTER_MANAGEMENT_TOKEN", "   ", "BEARER_TOKEN", "c"}, ""},
		{nil, ""},
	} {
		if got := ManagementToken(newEnv(c.kv...).Func()); got != c.want {
			t.Errorf("ManagementToken(%v)=%q want %q", c.kv, got, c.want)
		}
	}
}

func TestC_AUTH_013_openrouter_public_path_matrix(t *testing.T) {
	o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
	pubAny := []string{"/health", "/ready", "/metrics", "/metrics/prom", "/dashboard", "/stats", "/catalog/health", "/catalog/ready", "/catalog/metrics"}
	for _, p := range pubAny {
		for _, m := range []string{"GET", "POST", "DELETE"} {
			if !OpenRouterIsPublic(p, m) {
				t.Errorf("%s %s must be public", m, p)
			}
		}
	}
	pubGet := []string{"/api/tags", "/v1/models", "/v1/capabilities", "/v1/capabilities/params", "/version", "/mcp/sse", "/mcp", "/metrics/models", "/metrics/keys",
		"/metrics/activity", "/metrics/chart/hourly", "/metrics/chart/daily", "/metrics/tokens", "/metrics/rate-limits", "/metrics/model-status", "/v1/models/x", "/v1/models/a/b", "/catalog/stats", "/catalog/models"}
	for _, p := range pubGet {
		if !OpenRouterIsPublic(p, "GET") {
			t.Errorf("GET %s must be public", p)
		}
		if OpenRouterIsPublic(p, "POST") || OpenRouterIsPublic(p, "PUT") || OpenRouterIsPublic(p, "DELETE") {
			t.Errorf("non-GET %s must be protected", p)
		}
	}
	for _, p := range []string{"/", "/dashboard.html", "/favicon.ico", "/api/version", "/metrics/other", "/v1/models-anything", "/v1/models-internal", "/mcp/messages", "/v1/chat/completions", "/health/", "/Health", "/catalog", "/metrics/chart", "/stats/x"} {
		if OpenRouterIsPublic(p, "GET") && p != "/" {
			t.Errorf("GET %s must be protected", p)
		}
	}
	if OpenRouterIsPublic("/", "GET") {
		t.Error("/ is protected")
	}
	if OpenRouterIsPublic("/v1/models", "HEAD") {
		t.Error("HEAD is not GET")
	}
	// e2e: public GET passes without a token, POST to the same path needs one.
	if r := serve(o.H, "GET", "/v1/models", nil, nil, loopback); r.Status != 200 {
		t.Errorf("GET /v1/models: %d", r.Status)
	}
	authErr(t, post(o.H, "/v1/models", nil), 401, "Unauthorized", "authentication_error")
	authErr(t, serve(o.H, "GET", "/v1/models-internal", nil, nil, loopback), 401, "Unauthorized", "authentication_error")
	authErr(t, post(o.H, "/mcp/messages", nil), 401, "Unauthorized", "authentication_error")
	if r := serve(o.H, "GET", "/catalog/health", nil, nil, loopback); r.Status != 200 {
		t.Errorf("GET /catalog/health: %d", r.Status)
	}
	// Public-but-unrouted paths answer the router's 404 without auth.
	if r := serve(o.H, "GET", "/metrics/tokens", nil, nil, loopback); r.Status != 404 {
		t.Errorf("public path without a route: %d", r.Status)
	}
}

func TestC_AUTH_016_options_preflight_bypasses_auth_and_rate_limit(t *testing.T) {
	pre := hdr("Origin", "http://localhost:3000", "Access-Control-Request-Method", "POST", "Access-Control-Request-Headers", "authorization,content-type")
	for _, tok := range [][]string{{"BEARER_TOKEN", "tok"}, nil} {
		a := newNvidia(t, tok...)
		for i := 0; i < 1000; i++ {
			r := serve(a.H, "OPTIONS", "/v1/chat/completions", pre, nil, loopback)
			if r.Status != 200 || r.Body != "OK" {
				t.Fatalf("preflight %d: %d %q", i, r.Status, r.Body)
			}
		}
		if a.Limiter.Keys() != 0 {
			t.Error("OPTIONS must never consume the per-IP bucket")
		}
		o := newOpenRouter(t, defaultOR(), tok...)
		for i := 0; i < 1000; i++ {
			if r := serve(o.H, "OPTIONS", "/v1/chat/completions", pre, nil, loopback); r.Status != 200 {
				t.Fatalf("openrouter preflight %d: %d", i, r.Status)
			}
		}
		if o.Limiter.Keys() != 0 {
			t.Error("openrouter: OPTIONS must never consume the per-IP bucket")
		}
		n := newNous(t, tok...)
		if r := serve(n.H, "OPTIONS", "/v1/chat/completions", pre, nil, loopback); r.Status != 200 {
			t.Errorf("nous preflight: %d", r.Status)
		}
	}
	// Without Origin / Access-Control-Request-Method the request falls through to routing: 405.
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	for _, h := range []http.Header{nil, hdr("Origin", "http://localhost"), hdr("Access-Control-Request-Method", "POST")} {
		r := serve(a.H, "OPTIONS", "/v1/chat/completions", h, nil, loopback)
		if r.Status != 405 || r.Body != `{"detail":"Method Not Allowed"}` {
			t.Errorf("OPTIONS without a full preflight: %d %q", r.Status, r.Body)
		}
	}
	// The same on Nous: auth is per route, so an OPTIONS never reaches a protected handler; Authenticate lets it through anyway.
	n := newNous(t, "BEARER_TOKEN", "tok")
	if !n.Policy.Authenticate(NewWriter(httptest.NewRecorder()), httptest.NewRequest("OPTIONS", "/v1/chat/completions", nil)) {
		t.Error("Authenticate must let OPTIONS through")
	}
}

func TestC_AUTH_021_principal_derivation(t *testing.T) {
	const (
		tok   = "1a7674eb4ee78df7e1ac439a93c3fa8e3c945784d4dec9fd8e3011738b2f1d62"
		ip    = "12ca17b49af2289436f303e0166030a21e525d266e209267433801a8fd4071a0"
		anon  = "e7ceb6ce2b3bbdcae6df1ec351c29952e2f6174145d7b5bc87d96249a85475bf"
		anonU = "18de02fef42459c4b1a588f4626232788188a17f4b6b5a43f3b32db316c44e0c"
	)
	env := newEnv("BEARER_TOKEN", "tok").Func()
	req := func(h http.Header, peer string) *http.Request {
		r := httptest.NewRequest("POST", "/v1/responses", nil)
		r.RemoteAddr = peer
		for k, v := range h {
			r.Header[k] = v
		}
		return r
	}
	for _, c := range []struct {
		name  string
		style PrincipalStyle
		h     http.Header
		peer  string
		want  string
	}{
		{"nvidia bearer", PrincipalNvidia, hdr("Authorization", "Bearer tok"), loopback, tok[:24]},
		{"nvidia x-api-key gives the same principal", PrincipalNvidia, hdr("x-api-key", "tok"), loopback, tok[:24]},
		{"nvidia stale secondary header does not change it", PrincipalNvidia, hdr("Authorization", "Bearer stale", "x-api-key", "tok"), loopback, tok[:24]},
		{"nvidia stale first, valid second, reversed", PrincipalNvidia, hdr("Authorization", "Bearer tok", "x-api-key", "stale"), loopback, tok[:24]},
		{"nvidia no match: first candidate", PrincipalNvidia, hdr("Authorization", "Bearer other"), loopback, "3f08aace122ee2368432c1ca23a049bc640bafbf00fdf33a52429f38ba12dbf9"[:0] + sha24("other")},
		{"nvidia no token: client host", PrincipalNvidia, nil, loopback, ip[:24]},
		{"nvidia no token, no client", PrincipalNvidia, nil, "", "anonymous"},
		{"openrouter bearer", PrincipalOpenRouter, hdr("Authorization", "Bearer tok"), loopback, tok[:16]},
		{"openrouter no token: no IP fallback", PrincipalOpenRouter, nil, loopback, "anon"},
		{"common bearer", PrincipalCommon, hdr("Authorization", "Bearer tok"), loopback, tok[:24]},
		{"common anon with ip", PrincipalCommon, nil, loopback, anon[:24]},
		{"common anon unknown", PrincipalCommon, nil, "", anonU[:24]},
	} {
		if got := Principal(c.style, req(c.h, c.peer), env); got != c.want {
			t.Errorf("%s: %q want %q", c.name, got, c.want)
		}
	}
	// Different tokens never share a principal; the raw credential is never the key.
	p1 := Principal(PrincipalNvidia, req(hdr("Authorization", "Bearer token-1"), loopback), env)
	p2 := Principal(PrincipalNvidia, req(hdr("Authorization", "Bearer token-2"), loopback), env)
	if p1 == p2 || strings.Contains(p1, "token-1") || p1 != "3f08aace122ee2368432c1ca23a049bc640bafbf00fdf33a52429f38ba12dbf9"[:24] {
		t.Errorf("principals: %q %q", p1, p2)
	}
	// Open deployments keep the first supplied credential as the namespace.
	open := newEnv().Func()
	if got := Principal(PrincipalNvidia, req(hdr("Authorization", "Bearer token-1", "x-api-key", "zzz"), loopback), open); got != p1 {
		t.Errorf("open mode principal: %q", got)
	}
}

func sha24(s string) string { return shaHex(s, 24) }

func TestC_RESPONSES_006_tenant_principal_derivation(t *testing.T) {
	env := newEnv("BEARER_TOKEN", "tok").Func()
	mk := func(h http.Header, peer string) *http.Request {
		r := httptest.NewRequest("POST", "/v1/responses", nil)
		r.RemoteAddr = peer
		for k, v := range h {
			r.Header[k] = v
		}
		return r
	}
	want := "1a7674eb4ee78df7e1ac439a93c3fa8e3c945784d4dec9fd8e3011738b2f1d62"[:24]
	for _, h := range []http.Header{hdr("Authorization", "Bearer tok"), hdr("x-api-key", "tok"), hdr("Authorization", "Bearer stale", "x-api-key", "tok"), hdr("Authorization", "tok")} {
		if got := Principal(PrincipalNvidia, mk(h, loopback), env); got != want {
			t.Errorf("%v: %q want %q", h, got, want)
		}
	}
	if got := Principal(PrincipalNvidia, mk(nil, loopback), env); got != "12ca17b49af2289436f303e0166030a21e525d266e209267433801a8fd4071a0"[:24] {
		t.Errorf("client host fallback: %q", got)
	}
	if got := Principal(PrincipalNvidia, mk(nil, ""), env); got != "anonymous" {
		t.Errorf("anonymous: %q", got)
	}
	if got := Principal(PrincipalOpenRouter, mk(hdr("x-api-key", "tok"), loopback), env); got != want[:16] {
		t.Errorf("openrouter: %q", got)
	}
	if got := Principal(PrincipalOpenRouter, mk(nil, loopback), env); got != "anon" {
		t.Errorf("openrouter without token: %q", got)
	}
	// The configured token is read per call: after a rotation the new token's header selects the principal.
	e := newEnv("BEARER_TOKEN", "old")
	h := hdr("Authorization", "Bearer stale", "x-api-key", "new")
	before := Principal(PrincipalNvidia, mk(h, loopback), e.Func())
	e.Set("BEARER_TOKEN", "new")
	after := Principal(PrincipalNvidia, mk(h, loopback), e.Func())
	if before != sha24("stale") || after != sha24("new") {
		t.Errorf("rotation: %q %q", before, after)
	}
	// IPv6 peer.
	if got := Principal(PrincipalNvidia, mk(nil, "[::1]:9"), env); got != "eff8e7ca506627fe15dda5e0e512fcaad70b6d520f37cc76597fdb4f2d83a1a3"[:24] {
		t.Errorf("ipv6 fallback: %q", got)
	}
}

func TestC_AUTH_022_rate_limit_default_and_disable(t *testing.T) {
	if n, err := RateLimitRPM(newEnvView()); err != nil || n != 600 {
		t.Fatalf("default: %d %v", n, err)
	}
	if n, err := RateLimitRPM(newEnvView("RATE_LIMIT_RPM", " 25 ")); err != nil || n != 25 {
		t.Fatalf("explicit: %d %v", n, err)
	}
	for _, bad := range []string{"", "abc", "1.5", "6e2"} {
		if _, err := RateLimitRPM(newEnvView("RATE_LIMIT_RPM", bad)); err == nil {
			t.Errorf("RATE_LIMIT_RPM=%q must be an import-time error", bad)
		}
	}
	clk := newClock()
	for _, rpm := range []int{0, -5} {
		l := NewRateLimiter(LimiterConfig{RPM: rpm, Now: clk.Now})
		for i := 0; i < 2000; i++ {
			if !l.Allow("1.2.3.4") {
				t.Fatalf("rpm=%d disables limiting", rpm)
			}
		}
		if l.Keys() != 0 {
			t.Error("a disabled limiter records nothing")
		}
	}
	// Each limiter is independent (per wrapper process).
	a := NewRateLimiter(LimiterConfig{RPM: 1, Now: clk.Now})
	b := NewRateLimiter(LimiterConfig{RPM: 1, Now: clk.Now})
	if !a.Allow("x") || a.Allow("x") || !b.Allow("x") {
		t.Error("limiters share no state")
	}
	var nilLimiter *RateLimiter
	if !nilLimiter.Allow("x") {
		t.Error("a nil limiter allows everything")
	}
	// e2e with RATE_LIMIT_RPM=0: more than 600 requests pass.
	app := newNvidia(t, "BEARER_TOKEN", "tok")
	app.Limiter.rpm = 0
	for i := 0; i < 700; i++ {
		if r := serve(app.H, "GET", "/health", nil, nil, loopback); r.Status != 200 {
			t.Fatalf("request %d: %d", i, r.Status)
		}
	}
}

func TestC_AUTH_023_sliding_window_algorithm(t *testing.T) {
	for _, mode := range []PruneMode{PruneNvidia, PruneOpenRouter, PruneNous} {
		clk := newClock()
		l := NewRateLimiter(LimiterConfig{RPM: 600, Now: clk.Now, Prune: mode})
		for i := 0; i < 600; i++ {
			if !l.Allow("10.0.0.1") {
				t.Fatalf("mode %d: request %d of 600 must pass", mode, i+1)
			}
		}
		if l.Allow("10.0.0.1") {
			t.Fatalf("mode %d: the 601st request gets 429", mode)
		}
		// Rejected requests are not recorded: the window recovers exactly 60 s after the oldest counted request.
		clk.Advance(59*time.Second + 999*time.Millisecond)
		if l.Allow("10.0.0.1") {
			t.Fatal("still inside the window at 59.999 s")
		}
		clk.Advance(time.Millisecond)
		if !l.Allow("10.0.0.1") {
			t.Fatal("window recovers exactly 60 s after the oldest counted request")
		}
		// Different literals are different keys, no normalisation.
		for _, k := range []string{"::1", "127.0.0.1", "::ffff:127.0.0.1", "unknown"} {
			if !l.Allow(k) {
				t.Errorf("key %q is its own bucket", k)
			}
		}
	}
	// Staggered requests: only those within the last 60 s count.
	clk := newClock()
	l := NewRateLimiter(LimiterConfig{RPM: 3, Now: clk.Now})
	for i := 0; i < 3; i++ {
		l.Allow("a")
		clk.Advance(10 * time.Second)
	}
	if l.Allow("a") {
		t.Fatal("3 requests in the last 30 s")
	}
	clk.Advance(30 * time.Second) // oldest is now 60 s old
	if !l.Allow("a") || l.Allow("a") {
		t.Fatal("exactly one slot freed")
	}
	// Peer identity: spoofed forwarding headers are ignored; a request without a peer is "unknown".
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	a.Limiter.rpm = 2
	for i := 0; i < 2; i++ {
		serve(a.H, "GET", "/health", hdr("X-Forwarded-For", fmt.Sprintf("9.9.9.%d", i), "X-Real-IP", "8.8.8.8"), nil, loopback)
	}
	authErr(t, serve(a.H, "GET", "/health", hdr("X-Forwarded-For", "7.7.7.7"), nil, loopback), 429, "Too many requests", "rate_limit_error")
	if ClientIP(&http.Request{RemoteAddr: ""}) != "unknown" || ClientIP(&http.Request{RemoteAddr: "[::1]:80"}) != "::1" || ClientIP(&http.Request{RemoteAddr: "1.2.3.4:5"}) != "1.2.3.4" {
		t.Error("ClientIP")
	}
	// Bounded store: stale addresses are pruned.
	clk = newClock()
	l = NewRateLimiter(LimiterConfig{RPM: 5, Now: clk.Now, Prune: PruneNous})
	for i := 0; i < 500; i++ {
		l.Allow(fmt.Sprintf("ip-%d", i))
	}
	clk.Advance(61 * time.Second)
	l.Allow("fresh")
	if l.Keys() != 1 {
		t.Errorf("stale keys must be pruned, %d left", l.Keys())
	}
	l = NewRateLimiter(LimiterConfig{RPM: 5, Now: clk.Now, Prune: PruneNvidia})
	for i := 0; i < 1100; i++ {
		l.Allow(fmt.Sprintf("ip-%d", i))
	}
	clk.Advance(61 * time.Second)
	l.Allow("fresh")
	if l.Keys() != 1 {
		t.Errorf("nvidia prune above 1024 keys: %d left", l.Keys())
	}
	l = NewRateLimiter(LimiterConfig{RPM: 5, Now: clk.Now, Prune: PruneOpenRouter})
	for i := 0; i < 50; i++ {
		l.Allow(fmt.Sprintf("ip-%d", i))
	}
	clk.Advance(301 * time.Second)
	l.Allow("fresh")
	if l.Keys() != 1 {
		t.Errorf("openrouter sweep after 300 s: %d left", l.Keys())
	}
}

func TestC_AUTH_024_where_the_limit_applies_per_wrapper(t *testing.T) {
	// NVIDIA: public GETs count, evaluated before auth: unauthenticated POSTs get 429 not 401.
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	a.Limiter.rpm = 3
	for i := 0; i < 3; i++ {
		serve(a.H, "GET", "/health", nil, nil, loopback)
	}
	authErr(t, serve(a.H, "GET", "/health", nil, nil, loopback), 429, "Too many requests", "rate_limit_error")
	authErr(t, post(a.H, "/v1/chat/completions", nil), 429, "Too many requests", "rate_limit_error")
	// OpenRouter: after auth. Unauthenticated -> 401 and no quota used; authorised public GETs count.
	o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
	o.Limiter.rpm = 3
	for i := 0; i < 10; i++ {
		authErr(t, post(o.H, "/v1/chat/completions", nil), 401, "Unauthorized", "authentication_error")
	}
	for i := 0; i < 3; i++ {
		if r := serve(o.H, "GET", "/health", nil, nil, loopback); r.Status != 200 {
			t.Fatalf("public GET %d: %d", i, r.Status)
		}
	}
	r := serve(o.H, "GET", "/health", nil, nil, loopback)
	if r.Status != 429 {
		t.Errorf("public GETs consume the budget: %d", r.Status)
	}
	// Nous: only inside the protected POST handlers; GETs are never limited; auth first; the body layers precede it.
	n := newNous(t, "BEARER_TOKEN", "tok")
	n.Limiter.rpm = 2
	for i := 0; i < 50; i++ {
		if r := serve(n.H, "GET", "/health", nil, nil, loopback); r.Status != 200 {
			t.Fatalf("nous GET %d: %d", i, r.Status)
		}
	}
	good := hdr("Authorization", "Bearer tok")
	for i := 0; i < 2; i++ {
		if r := post(n.H, "/v1/chat/completions", good); r.Status != 200 {
			t.Fatalf("nous POST %d: %d", i, r.Status)
		}
	}
	if r := post(n.H, "/v1/chat/completions", good); r.Status != 429 {
		t.Errorf("nous POST over the limit: %d", r.Status)
	}
	// Unauthenticated POST on Nous: 401 without consuming a slot (auth is checked first).
	n2 := newNous(t, "BEARER_TOKEN", "tok")
	n2.Limiter.rpm = 1
	for i := 0; i < 5; i++ {
		if r := post(n2.H, "/v1/chat/completions", nil); r.Status != 401 {
			t.Fatalf("nous unauthenticated: %d", r.Status)
		}
	}
	if r := post(n2.H, "/v1/chat/completions", good); r.Status != 200 {
		t.Errorf("slot still free after unauthenticated calls: %d", r.Status)
	}
	// The catch-all POST is authenticated and limited; unknown GET is a cheap 404.
	if r := serve(n2.H, "POST", "/v1/unknown", good, []byte("{}"), loopback); r.Status != 429 {
		t.Errorf("catch-all POST is limited: %d", r.Status)
	}
	if r := serve(n2.H, "GET", "/v1/unknown", nil, nil, loopback); r.Status != 404 || r.Body != `{"error":{"message":"Unsupported: v1/unknown","type":"not_found_error"}}` {
		t.Errorf("catch-all GET: %d %q", r.Status, r.Body)
	}
}

func TestC_AUTH_025_429_envelope_per_wrapper_and_family(t *testing.T) {
	for _, p := range []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/messages/count_tokens", "/v1/embeddings"} {
		a := newNvidia(t, "BEARER_TOKEN", "tok")
		a.Limiter.rpm = 1
		serve(a.H, "GET", "/health", nil, nil, loopback)
		r := post(a.H, p, nil)
		authErr(t, r, 429, "Too many requests", "rate_limit_error") // OpenAI shape even for /v1/messages
		if r.Header.Get("Retry-After") != "" {
			t.Errorf("nvidia 429 has no Retry-After: %v", r.Header)
		}
		o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
		o.Limiter.rpm = 1
		post(o.H, p, hdr("Authorization", "Bearer tok"))
		r = post(o.H, p, hdr("Authorization", "Bearer tok"))
		authErr(t, r, 429, "Rate limit exceeded", "rate_limit_error")
		if r.Header.Get("Retry-After") != "60" {
			t.Errorf("openrouter 429 carries Retry-After: 60: %v", r.Header)
		}
		if o.Errors[len(o.Errors)-1] != 429 {
			t.Error("openrouter counts the 429")
		}
		n := newNous(t, "BEARER_TOKEN", "tok")
		n.Limiter.rpm = 1
		post(n.H, p, hdr("Authorization", "Bearer tok"))
		r = post(n.H, p, hdr("Authorization", "Bearer tok"))
		want := `{"error":{"type":"rate_limit_error","message":"Too many requests"}}`
		if strings.HasPrefix(p, "/v1/messages") {
			want = `{"type":"error","error":{"type":"rate_limit_error","message":"Too many requests"}}`
		}
		if r.Status != 429 || r.Body != want || r.Header.Get("Retry-After") != "" {
			t.Errorf("nous 429 on %s: %d %q %v", p, r.Status, r.Body, r.Header)
		}
	}
}

func TestC_METRICS_018_rate_limit_applies_to_telemetry_endpoints(t *testing.T) {
	// More than 600 requests per minute from one IP: NVIDIA limits /health and /metrics, OpenRouter limits
	// authorised public paths, Nous never limits GETs.
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	n429 := 0
	for i := 0; i < 700; i++ {
		p := "/health"
		if i%2 == 1 {
			p = "/metrics"
		}
		r := serve(a.H, "GET", p, nil, nil, loopback)
		if r.Status == 429 {
			n429++
			authErr(t, r, 429, "Too many requests", "rate_limit_error")
		}
	}
	if n429 != 100 {
		t.Errorf("nvidia: %d of 700 limited, want exactly 100", n429)
	}
	o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
	n429 = 0
	for i := 0; i < 700; i++ {
		r := serve(o.H, "GET", "/health", nil, nil, loopback)
		if r.Status == 429 {
			n429++
			authErr(t, r, 429, "Rate limit exceeded", "rate_limit_error")
		}
	}
	if n429 != 100 {
		t.Errorf("openrouter: %d of 700 limited, want 100", n429)
	}
	n := newNous(t, "BEARER_TOKEN", "tok")
	for i := 0; i < 700; i++ {
		if r := serve(n.H, "GET", "/health", nil, nil, loopback); r.Status != 200 {
			t.Fatalf("nous never limits GETs: %d", r.Status)
		}
	}
	// The dashboard's polling load (about 9 probes per wrapper per 5 s) stays below 600 per minute.
	if 9*12 >= 600 {
		t.Fatal("dashboard polling budget")
	}
}

func TestC_CONTRACT_031_per_ip_rate_limiting(t *testing.T) {
	// One test over the three wrappers: identity is the peer, limit 600 default, <=0 disables, shapes differ.
	if DefaultRateLimitRPM != 600 {
		t.Fatal("default RPM")
	}
	for _, spoof := range []http.Header{hdr("X-Forwarded-For", "1.1.1.1"), hdr("X-Real-IP", "2.2.2.2"), nil} {
		a := newNvidia(t, "BEARER_TOKEN", "tok")
		a.Limiter.rpm = 4
		codes := ""
		for i := 0; i < 6; i++ {
			codes += fmt.Sprint(serve(a.H, "GET", "/health", spoof, nil, loopback).Status, " ")
		}
		if codes != "200 200 200 200 429 429 " {
			t.Errorf("nvidia burst with %v: %s", spoof, codes)
		}
	}
	o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
	o.Limiter.rpm = 2
	good := hdr("Authorization", "Bearer tok")
	// auth failures do not consume budget
	for i := 0; i < 5; i++ {
		post(o.H, "/v1/chat/completions", hdr("Authorization", "Bearer bad"))
	}
	c1, c2 := post(o.H, "/v1/chat/completions", good).Status, post(o.H, "/v1/chat/completions", good).Status
	if c1 != 200 || c2 != 200 || post(o.H, "/v1/chat/completions", good).Status != 429 {
		t.Error("openrouter budget accounting")
	}
	n := newNous(t, "BEARER_TOKEN", "tok")
	n.Limiter.rpm = 1
	post(n.H, "/v1/responses", good)
	r := post(n.H, "/v1/responses", good)
	if r.Status != 429 || r.Body != `{"error":{"type":"rate_limit_error","message":"Too many requests"}}` {
		t.Errorf("nous responses 429: %d %q", r.Status, r.Body)
	}
	r = post(n.H, "/v1/messages", good)
	if r.Status != 429 || r.Body != `{"type":"error","error":{"type":"rate_limit_error","message":"Too many requests"}}` {
		t.Errorf("nous messages 429: %d %q", r.Status, r.Body)
	}
	// concurrent use is race free and admits exactly RPM requests
	l := NewRateLimiter(LimiterConfig{RPM: 100, Now: newClock().Now})
	done := make(chan int, 8)
	for g := 0; g < 8; g++ {
		go func() {
			ok := 0
			for i := 0; i < 50; i++ {
				if l.Allow("same") {
					ok++
				}
			}
			done <- ok
		}()
	}
	total := 0
	for g := 0; g < 8; g++ {
		total += <-done
	}
	if total != 100 {
		t.Errorf("concurrent admission: %d, want exactly 100", total)
	}
}

func TestC_DEPLOY_041_rate_limit_and_size_defaults(t *testing.T) {
	if n, err := RateLimitRPM(newEnvView()); err != nil || n != 600 {
		t.Fatalf("RATE_LIMIT_RPM default: %d %v", n, err)
	}
	if n, err := MaxRequestBytes(newEnvView()); err != nil || n != 10485760 {
		t.Fatalf("MAX_REQUEST_BYTES default: %d %v", n, err)
	}
	if DefaultMaxRequestBytes != 10*1024*1024 || DefaultRateLimitRPM != 600 {
		t.Fatal("constants")
	}
	// 429 shapes: nvidia 'Too many requests', openrouter 'Rate limit exceeded' + Retry-After 60.
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	a.Limiter.rpm = 1
	serve(a.H, "GET", "/health", nil, nil, loopback)
	authErr(t, serve(a.H, "GET", "/health", nil, nil, loopback), 429, "Too many requests", "rate_limit_error")
	o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
	o.Limiter.rpm = 1
	serve(o.H, "GET", "/health", nil, nil, loopback)
	r := serve(o.H, "GET", "/health", nil, nil, loopback)
	authErr(t, r, 429, "Rate limit exceeded", "rate_limit_error")
	if r.Header.Get("Retry-After") != "60" {
		t.Error("Retry-After: 60")
	}
}

func TestC_CONTRACT_029_every_post_surface_is_authenticated_and_limited(t *testing.T) {
	// nvidia: unknown POST paths, embeddings, MCP messages need auth (masked as 404 for unknown stems).
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	authErr(t, post(a.H, "/v1/embeddings", nil), 401, "Unauthorized", "authentication_error")
	authErr(t, post(a.H, "/v1/unknown", nil), 404, "Unknown endpoint: /v1/unknown", "invalid_request_error") // masked
	authErr(t, post(a.H, "/mcp/messages", nil), 401, "Unauthorized", "authentication_error")
	authErr(t, post(a.H, "/unknown/thing", nil), 404, "Unknown endpoint: /unknown/thing", "invalid_request_error")
	b := newNvidia(t)
	authErr(t, post(b.H, "/v1/embeddings", nil), 503, "Server auth not configured", "authentication_error")
	o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
	for _, p := range []string{"/v1/embeddings", "/v1/unknown", "/mcp/messages", "/openrouter/keys/x"} {
		if r := post(o.H, p, nil); r.Status != 401 {
			t.Errorf("openrouter POST %s: %d", p, r.Status)
		}
	}
	// nous: unauthenticated POST to the catch-all and embeddings -> 401/503, authenticated -> limited then 404 envelope.
	n := newNous(t, "BEARER_TOKEN", "tok")
	for _, p := range []string{"/v1/embeddings", "/v1/unknown"} {
		if r := post(n.H, p, nil); r.Status != 401 {
			t.Errorf("nous POST %s: %d", p, r.Status)
		}
	}
	m := newNous(t)
	if r := post(m.H, "/v1/unknown", nil); r.Status != 503 {
		t.Errorf("nous unconfigured: %d", r.Status)
	}
	n.Limiter.rpm = 1
	good := hdr("Authorization", "Bearer tok")
	r := post(n.H, "/v1/unknown", good)
	if r.Status != 404 || r.Body != `{"error":{"message":"Unsupported: v1/unknown","type":"not_found_error"}}` {
		t.Errorf("catch-all after auth and limit: %d %q", r.Status, r.Body)
	}
	if r := post(n.H, "/v1/unknown", good); r.Status != 429 {
		t.Errorf("catch-all POST is rate limited: %d", r.Status)
	}
}
