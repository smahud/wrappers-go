// Parity: n/a (contract tests DEPLOY-037, CONTRACT-027, CONTRACT-028, CONTRACT-032; code under test carries the Parity headers)
package httpx

import (
	"net/http"
	"testing"
)

type pathCase struct {
	method, path string
	public       bool
}

func passes(st int) bool { return st != 401 && st != 403 && st != 503 }

// matrixCheck runs one wrapper through the three token states: unset (fail closed 503 on protected paths),
// wrong (401, or the 404 mask on NVIDIA unknown paths) and right (passes); public paths pass in every state.
func matrixCheck(t *testing.T, name string, mk func(kv ...string) http.Handler, cases []pathCase, maskOK func(path string) bool) {
	t.Helper()
	for _, c := range cases {
		body := []byte(`{}`)
		// unset
		r := serve(mk(), c.method, c.path, nil, body, loopback)
		if c.public && !passes(r.Status) || !c.public && r.Status != 503 {
			t.Errorf("%s %s %s token unset: %d (public=%v)", name, c.method, c.path, r.Status, c.public)
		}
		// wrong
		r = serve(mk("BEARER_TOKEN", "tok"), c.method, c.path, hdr("Authorization", "Bearer nope"), body, loopback)
		if c.public && !passes(r.Status) {
			t.Errorf("%s %s %s wrong token on a public path: %d", name, c.method, c.path, r.Status)
		}
		if !c.public && r.Status != 401 && !(r.Status == 404 && maskOK != nil && maskOK(c.path)) {
			t.Errorf("%s %s %s wrong token: %d", name, c.method, c.path, r.Status)
		}
		// right, via both header styles
		for _, h := range []http.Header{hdr("Authorization", "Bearer tok"), hdr("x-api-key", "tok")} {
			if r := serve(mk("BEARER_TOKEN", "tok"), c.method, c.path, h, body, loopback); !passes(r.Status) {
				t.Errorf("%s %s %s right token: %d", name, c.method, c.path, r.Status)
			}
		}
	}
}

func TestC_DEPLOY_037_probe_routes_unauthenticated_others_fail_closed(t *testing.T) {
	nvidia := []pathCase{
		{"GET", "/health", true}, {"GET", "/ready", true}, {"GET", "/version", true}, {"GET", "/metrics", true}, {"GET", "/metrics/prom", true}, {"GET", "/stats", true},
		{"GET", "/dashboard", true}, {"GET", "/v1/models", true}, {"GET", "/v1/models/x", true}, {"GET", "/api/tags", true}, {"GET", "/v1/capabilities", true},
		{"GET", "/catalog/models", true}, {"GET", "/mcp/sse", true}, {"GET", "/v1/nim/metadata", true},
		{"POST", "/v1/chat/completions", false}, {"POST", "/v1/messages", false}, {"POST", "/v1/embeddings", false}, {"POST", "/v1/responses", false}, {"POST", "/api/show", false},
		{"POST", "/mcp/messages", false}, {"POST", "/anything", false},
	}
	matrixCheck(t, "nvidia", func(kv ...string) http.Handler { return newNvidia(t, kv...).H }, nvidia,
		func(p string) bool { return !NvidiaKnownPath(p) })
	openrouter := []pathCase{
		{"GET", "/health", true}, {"GET", "/ready", true}, {"GET", "/metrics", true}, {"GET", "/stats", true}, {"GET", "/version", true}, {"GET", "/v1/models", true},
		{"GET", "/v1/models/x/endpoints", true}, {"GET", "/catalog/health", true}, {"GET", "/api/tags", true},
		{"POST", "/v1/chat/completions", false}, {"POST", "/v1/messages", false}, {"POST", "/v1/embeddings", false}, {"POST", "/mcp/messages", false},
		{"POST", "/v1/models", false}, {"GET", "/dashboard.html", false}, {"GET", "/api/version", false},
	}
	matrixCheck(t, "openrouter", func(kv ...string) http.Handler { return newOpenRouter(t, defaultOR(), kv...).H }, openrouter, nil)
	// OpenRouter management routes are loopback-only and never public.
	m := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H
	if r := serve(m, "GET", "/openrouter/keys/x", nil, nil, "203.0.113.1:1"); r.Status != 403 || r.Body != `{"error":{"message":"OpenRouter management API is loopback-only","type":"authentication_error"}}` {
		t.Errorf("management from a remote host: %d %s", r.Status, r.Body)
	}
	// Nous: no middleware, per-route auth: every GET is open, the protected POSTs are not.
	for _, mk := range []func(kv ...string) *nousApp{func(kv ...string) *nousApp { return newNous(t, kv...) }} {
		for _, p := range []string{"/health", "/v1/models", "/unknown"} {
			if r := serve(mk().H, "GET", p, nil, nil, loopback); !passes(r.Status) {
				t.Errorf("nous GET %s must be open: %d", p, r.Status)
			}
		}
		for _, p := range []string{"/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens", "/v1/completions", "/v1/responses", "/v1/embeddings", "/v1/anything"} {
			if r := serve(mk().H, "POST", p, nil, []byte(`{}`), loopback); r.Status != 503 {
				t.Errorf("nous POST %s with no token: %d", p, r.Status)
			}
			if r := serve(mk("BEARER_TOKEN", "tok").H, "POST", p, hdr("Authorization", "Bearer no"), []byte(`{}`), loopback); r.Status != 401 {
				t.Errorf("nous POST %s wrong token: %d", p, r.Status)
			}
			if r := serve(mk("BEARER_TOKEN", "tok").H, "POST", p, hdr("x-api-key", "tok"), []byte(`{}`), loopback); !passes(r.Status) {
				t.Errorf("nous POST %s right token: %d", p, r.Status)
			}
		}
	}
}

func TestC_CONTRACT_028_auth_mechanism_public_paths_and_differences(t *testing.T) {
	// nvidia: any-method exact list plus prefixes, GET-only list; quirk: POST /metrics/reset is unauthenticated.
	a := newNvidia(t, "BEARER_TOKEN", "tok").H
	for _, c := range []struct {
		m, p string
		want int
	}{
		{"POST", "/metrics/reset", 200}, {"POST", "/statsXYZ", 200}, {"GET", "/v1/models/a/b", 200}, {"POST", "/v1/models", 401}, {"GET", "/mcp/sse", 200},
		{"POST", "/unknown/x", 404}, {"POST", "/v1/messages", 401}, {"POST", "/v1/messagesXYZ", 401},
	} {
		if r := serve(a, c.m, c.p, nil, []byte(`{}`), loopback); r.Status != c.want {
			t.Errorf("nvidia %s %s: %d want %d", c.m, c.p, r.Status, c.want)
		}
	}
	authErr(t, post(a, "/unknown/x", nil), 404, "Unknown endpoint: /unknown/x", "invalid_request_error")
	// 503/401 bodies on Anthropic routes: OpenAI-shaped for nvidia and openrouter, Nous detail envelope on all routes.
	authErr(t, post(a, "/v1/messages", nil), 401, "Unauthorized", "authentication_error")
	o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H
	authErr(t, post(o, "/v1/messages", nil), 401, "Unauthorized", "authentication_error")
	if r := post(o, "/v1/messages", nil); r.Header.Get("WWW-Authenticate") != "Bearer" {
		t.Error("openrouter 401 adds WWW-Authenticate: Bearer")
	}
	n := newNous(t, "BEARER_TOKEN", "tok").H
	if r := post(n, "/v1/messages", nil); r.Body != `{"error":{"type":"authentication_error","message":"Unauthorized"}}` {
		t.Errorf("nous: %s", r.Body)
	}
	// openrouter public set: PUBLIC_ANY any method, PUBLIC_GET GET only, management never.
	for _, c := range []struct {
		m, p string
		want bool
	}{{"POST", "/health", true}, {"DELETE", "/catalog/metrics", true}, {"POST", "/v1/models", false}, {"GET", "/v1/models/x", true},
		{"GET", "/mcp/sse", true}, {"POST", "/mcp/messages", false}, {"GET", "/openrouter/keys/list", false}} {
		if OpenRouterIsPublic(c.p, c.m) != c.want {
			t.Errorf("openrouter public %s %s", c.m, c.p)
		}
	}
}

func TestC_CONTRACT_027_authentication_fail_closed_per_request_token_dual_headers(t *testing.T) {
	set := withLiveEnv(t, "BEARER_TOKEN", " tok-1 ")
	h := NvidiaStack(NvidiaConfig{}).Wrap(nvidiaRouter(&testApp{Gate: make(chan struct{})}))
	call := func(hd http.Header) int { return post(h, "/v1/chat/completions", hd).Status }
	if call(hdr("Authorization", "Bearer tok-1")) != 200 || call(hdr("x-api-key", "tok-1")) != 200 || call(hdr("Authorization", "Bearer stale", "x-api-key", "tok-1")) != 200 {
		t.Fatal("either credential authorises; a stale Authorization cannot mask a valid x-api-key")
	}
	set(map[string]string{"BEARER_TOKEN": "tok-2"})
	if call(hdr("Authorization", "Bearer tok-1")) != 401 || call(hdr("Authorization", "Bearer tok-2")) != 200 {
		t.Fatal("rotation is immediate")
	}
	set(map[string]string{})
	if call(hdr("Authorization", "Bearer tok-2")) != 503 {
		t.Fatal("no token: fail closed")
	}
	set(map[string]string{"REQUIRE_AUTH": "false"})
	if call(nil) != 200 {
		t.Fatal("REQUIRE_AUTH=false serves open")
	}
	set(map[string]string{"BEARER_TOKEN": "tok-1", "DISABLE_AUTH": "1"})
	if call(nil) != 200 {
		t.Fatal("DISABLE_AUTH allows")
	}
	// Non-ASCII / unencodable credentials yield a clean 401, never a panic or 500.
	set(map[string]string{"BEARER_TOKEN": "tok-1"})
	for _, v := range []string{"Bearer tök", "Bearer Āā", "Bearer \xff\xfe", "\x80", "Bearer " + string([]byte{0xc3, 0x28})} {
		if got := call(http.Header{"Authorization": {v}}); got != 401 {
			t.Errorf("%q: %d", v, got)
		}
	}
	// Invalid UTF-8 in the configured token never matches (Python UnicodeError -> False), also without a panic.
	set(map[string]string{"BEARER_TOKEN": "bad\xffbyte"})
	if call(hdr("Authorization", "Bearer bad\xffbyte")) != 401 {
		t.Error("a configured token that is not UTF-8 never matches")
	}
	// OPTIONS preflight bypasses auth.
	set(map[string]string{"BEARER_TOKEN": "tok-1"})
	if r := serve(h, "OPTIONS", "/v1/chat/completions", hdr("Origin", "http://localhost", "Access-Control-Request-Method", "POST"), nil, loopback); r.Status != 200 {
		t.Errorf("preflight: %d", r.Status)
	}
	// The response-store principal is the accepted credential.
	req, _ := http.NewRequest("POST", "http://x/v1/responses", nil)
	req.Header.Set("Authorization", "Bearer stale")
	req.Header.Set("X-Api-Key", "tok-1")
	if got := Principal(PrincipalNvidia, req, nil); got != shaHex("tok-1", 24) {
		t.Errorf("principal: %q", got)
	}
}

func TestC_CONTRACT_032_disable_auth_parsing_is_not_uniform(t *testing.T) {
	values := []string{"false", "0", "no", "off", "yes", "on", "y", ""}
	nvidiaOff := map[string]bool{"": true}                          // only the empty string keeps auth on
	commonOn := map[string]bool{"yes": true, "on": true, "y": true} // {1,true,yes,on,y}
	orOn := map[string]bool{"yes": true}                            // {1,true,yes}
	bad := hdr("Authorization", "Bearer wrong")
	for _, v := range values {
		a := newNvidia(t, "BEARER_TOKEN", "tok", "DISABLE_AUTH", v)
		if got := post(a.H, "/v1/chat/completions", bad).Status == 200; got != !nvidiaOff[v] {
			t.Errorf("nvidia DISABLE_AUTH=%q disabled=%v", v, got)
		}
		n := newNous(t, "BEARER_TOKEN", "tok", "DISABLE_AUTH", v)
		if got := post(n.H, "/v1/chat/completions", bad).Status == 200; got != commonOn[v] {
			t.Errorf("nous DISABLE_AUTH=%q disabled=%v", v, got)
		}
		s := OpenRouterSettingsFrom(newEnvView("DISABLE_AUTH", v))
		o := newOpenRouter(t, s, "BEARER_TOKEN", "tok")
		if got := post(o.H, "/v1/chat/completions", bad).Status == 200; got != orOn[v] {
			t.Errorf("openrouter DISABLE_AUTH=%q disabled=%v", v, got)
		}
	}
	// REQUIRE_AUTH false set {0,false,no,off,n}; openrouter has no "n".
	for _, v := range []string{"0", "false", "no", "off", "n", " FALSE "} {
		if RequireAuthCommon(newEnv("REQUIRE_AUTH", v).Func()) {
			t.Errorf("REQUIRE_AUTH=%q must be false", v)
		}
	}
	if RequireAuthOpenRouter("n", true) != true || RequireAuthOpenRouter("off", true) != false {
		t.Error("openrouter REQUIRE_AUTH list has no n")
	}
}
