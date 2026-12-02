// Parity: n/a (contract tests AUTH-001..009 and AUTH-041, AUTH-044; the code under test carries the Parity headers)
package httpx

import (
	"net/http"
	"strings"
	"testing"
)

func post(h http.Handler, path string, hd http.Header) resp {
	return serve(h, "POST", path, hd, []byte(`{"model":"m"}`), loopback)
}

func authErr(t *testing.T, r resp, status int, msg, typ string) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("status %d, want %d (body %q)", r.Status, status, r.Body)
	}
	want := string(OpenAIErrorBody(msg, typ))
	if r.Body != want {
		t.Fatalf("body %q, want %q", r.Body, want)
	}
}

func TestC_AUTH_001_bearer_token_is_read_per_request_and_stripped(t *testing.T) {
	set := withLiveEnv(t, "BEARER_TOKEN", "  token-A \n")
	h := NvidiaStack(NvidiaConfig{}).Wrap(nvidiaRouter(&testApp{Gate: make(chan struct{})})) // Env nil: the live process view
	bearer := func(tok string) http.Header { return hdr("Authorization", "Bearer "+tok) }
	if r := post(h, "/v1/chat/completions", bearer("token-A")); r.Status != 200 {
		t.Fatalf("surrounding whitespace of the configured token is stripped: %d", r.Status)
	}
	// Rotation without restart: A is revoked immediately, B accepted.
	set(map[string]string{"BEARER_TOKEN": "token-B"})
	authErr(t, post(h, "/v1/chat/completions", bearer("token-A")), 401, "Unauthorized", "authentication_error")
	if r := post(h, "/v1/chat/completions", bearer("token-B")); r.Status != 200 {
		t.Fatalf("new token must be accepted: %d", r.Status)
	}
	// Removal: unset and whitespace-only both mean "no token configured" -> 503.
	for _, v := range []map[string]string{{}, {"BEARER_TOKEN": "   "}} {
		set(v)
		authErr(t, post(h, "/v1/chat/completions", bearer("token-B")), 503, "Server auth not configured", "authentication_error")
	}
	// The helper reads call-time values too.
	if got := BearerToken(newEnv("BEARER_TOKEN", " \t x \r\n").Func(), ""); got != "x" {
		t.Fatalf("BearerToken strip: %q", got)
	}
}

func TestC_AUTH_002_credentials_are_extracted_independently(t *testing.T) {
	tab := []struct {
		name string
		h    http.Header
		want []string
	}{
		{"bearer", hdr("Authorization", "Bearer abc"), []string{"abc"}},
		{"bearer mixed case", hdr("Authorization", "bEaReR valid"), []string{"valid"}},
		{"raw token without scheme", hdr("Authorization", "rawtoken"), []string{"rawtoken"}},
		{"basic is a whole-value candidate", hdr("Authorization", "Basic stale"), []string{"Basic stale"}},
		{"only Bearer", hdr("Authorization", "Bearer"), []string{"Bearer"}},
		{"Bearer + trailing space strips to Bearer", hdr("Authorization", "Bearer "), []string{"Bearer"}},
		{"two spaces after the scheme", hdr("Authorization", "Bearer   spaced  "), []string{"spaced"}},
		{"tab is not the scheme separator", hdr("Authorization", "Bearer\tabc"), []string{"Bearer\tabc"}},
		{"x-api-key only", hdr("x-api-key", "valid"), []string{"valid"}},
		{"both: authorization first", hdr("Authorization", "Bearer wrong", "x-api-key", "also-wrong"), []string{"wrong", "also-wrong"}},
		{"empty values skipped", hdr("Authorization", "   ", "x-api-key", ""), nil},
		{"other credential headers ignored", hdr("api-key", "k", "x-goog-api-key", "k", "cookie", "a=b"), nil},
		{"stale authorization + valid key", hdr("Authorization", "Bearer stale", "x-api-key", "valid"), []string{"stale", "valid"}},
	}
	for _, c := range tab {
		got := ExtractClientTokens(c.h)
		if strings.Join(got, "\x00") != strings.Join(c.want, "\x00") || len(got) != len(c.want) {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
	// A stale/garbage Authorization must not mask a valid x-api-key and vice versa (e2e).
	a := newNvidia(t, "BEARER_TOKEN", "valid")
	for _, h := range []http.Header{
		hdr("Authorization", "Bearer stale", "x-api-key", "valid"),
		hdr("Authorization", "Basic stale", "x-api-key", "valid"),
		hdr("x-api-key", "valid"),
		hdr("Authorization", "bEaReR valid"),
		hdr("Authorization", "valid"),
		hdr("Authorization", "Bearer valid", "x-api-key", "stale"),
	} {
		if r := post(a.H, "/v1/chat/completions", h); r.Status != 200 {
			t.Errorf("%v must authenticate, got %d", h, r.Status)
		}
	}
	for _, h := range []http.Header{
		hdr("api-key", "valid"), hdr("x-goog-api-key", "valid"), hdr("Cookie", "k=valid"), hdr("Authorization", "Bearer  wrong"),
	} {
		if r := post(a.H, "/v1/chat/completions", h); r.Status != 401 {
			t.Errorf("%v must not authenticate, got %d", h, r.Status)
		}
	}
	if r := serve(a.H, "POST", "/v1/chat/completions?x-api-key=valid&api_key=valid", nil, nil, loopback); r.Status != 401 {
		t.Errorf("query-string credentials are not accepted: %d", r.Status)
	}
}

func TestC_AUTH_003_token_comparison_is_byte_based_and_never_panics(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"tökén", "tökén", true}, {"tökén", "other", false}, {"", "x", false}, {"x", "", false}, {"", "", false},
		{"abc", "abcd", false}, {strings.Repeat("a", 10000), strings.Repeat("a", 10000), true},
		{"a\xffb", "a\xffb", false}, // not valid UTF-8: Python UnicodeError -> False
		{"x", "a\xffb", false},
	} {
		if got := TokensMatch(c.a, c.b); got != c.want {
			t.Errorf("TokensMatch(%q,%q)=%v want %v", c.a, c.b, got, c.want)
		}
	}
	// Wire behaviour, decided explicitly: header bytes are latin-1 decoded like Starlette and the result is
	// re-encoded as UTF-8, so a client that sends the UTF-8 bytes of a non-ASCII token does NOT match the env
	// token, while a client that sends the latin-1 bytes does.
	a := newNvidia(t, "BEARER_TOKEN", "tökén")
	srv := listen(t, a.H)
	req := func(tokBytes string) string {
		head, _ := rawExchange(t, srv, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer "+tokBytes+"\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}")
		return strings.SplitN(head, "\r\n", 2)[0]
	}
	if got := req("t\xc3\xb6k\xc3\xa9n"); !strings.Contains(got, " 401 ") {
		t.Errorf("UTF-8 bytes of the token must give a clean 401 (latin-1 quirk), got %q", got)
	}
	if got := req("t\xf6k\xe9n"); !strings.Contains(got, " 200 ") {
		t.Errorf("latin-1 bytes of the token match after the latin-1 -> UTF-8 round trip, got %q", got)
	}
	if got := req("t\xf6k\xe9"); !strings.Contains(got, " 401 ") {
		t.Errorf("length mismatch is a plain 401, got %q", got)
	}
}

func TestC_AUTH_004_fail_closed_unless_require_auth_is_false(t *testing.T) {
	tokens := map[string][]string{"unset": nil, "empty": {"BEARER_TOKEN", ""}, "blank": {"BEARER_TOKEN", " \t "}}
	for tn, tok := range tokens {
		for _, ra := range []struct {
			set  bool
			v    string
			open bool
		}{{false, "", false}, {true, "", false}, {true, "false", true}, {true, "n", true}, {true, "no", true}, {true, "0", true},
			{true, "off", true}, {true, " OFF ", true}, {true, "maybe", false}, {true, "true", false}} {
			kv := append([]string(nil), tok...)
			if ra.set {
				kv = append(kv, "REQUIRE_AUTH", ra.v)
			}
			// NVIDIA / common rule, evaluated per request.
			a := newNvidia(t, kv...)
			r := post(a.H, "/v1/chat/completions", nil) // even with no credentials the 503 comes first
			if ra.open {
				if r.Status != 200 {
					t.Errorf("nvidia %s token, REQUIRE_AUTH=%q: open mode must serve, got %d", tn, ra.v, r.Status)
				}
				if r := post(a.H, "/v1/chat/completions", hdr("Authorization", "Bearer whatever")); r.Status != 200 {
					t.Errorf("open mode serves regardless of credentials: %d", r.Status)
				}
			} else {
				authErr(t, r, 503, "Server auth not configured", "authentication_error")
			}
			// OpenRouter: the rule is evaluated once at boot and has no "n".
			orRequire := RequireAuthOpenRouter(ra.v, ra.set)
			want := ra.open && ra.v != "n"
			if !orRequire != want {
				t.Errorf("openrouter REQUIRE_AUTH=%q: require=%v, want open=%v", ra.v, orRequire, want)
			}
			o := newOpenRouter(t, OpenRouterSettings{RequireAuth: orRequire, Origins: ParseAllowedOrigins("")}, tok...)
			ro := post(o.H, "/v1/chat/completions", nil)
			if want {
				if ro.Status != 200 {
					t.Errorf("openrouter open mode: %d", ro.Status)
				}
			} else {
				authErr(t, ro, 503, "Server auth not configured", "authentication_error")
			}
			// common.auth.check_auth (Nous, MCP).
			res := CheckAuth(http.Header{}, newEnv(kv...).Func(), "", "/x", nil)
			if res.OK != ra.open || (!res.OK && (res.Status != 503 || res.Message != "Server auth not configured")) {
				t.Errorf("CheckAuth %s REQUIRE_AUTH=%q: %+v", tn, ra.v, res)
			}
		}
	}
}

func TestC_AUTH_005_disable_auth_semantics_differ_per_wrapper(t *testing.T) {
	disable := []string{"1", "true", "yes", "on", "y", " TRUE ", "Yes"}
	keep := []string{"0", "false", "no", "off", "n", "", "maybe", "2"}
	bad := hdr("Authorization", "Bearer wrong")
	// common.auth / Nous: {1,true,yes,on,y}.
	for _, v := range append(append([]string{}, disable...), keep...) {
		n := newNous(t, "BEARER_TOKEN", "tok", "DISABLE_AUTH", v)
		r := post(n.H, "/v1/chat/completions", bad)
		want := 401
		for _, d := range disable {
			if d == v {
				want = 200
			}
		}
		if r.Status != want {
			t.Errorf("nous DISABLE_AUTH=%q: %d want %d", v, r.Status, want)
		}
	}
	// NVIDIA: any non-empty value (even "0", "false", " ") disables auth on non-public paths.
	for _, v := range []string{"1", "0", "false", "no", "off", " ", "anything"} {
		a := newNvidia(t, "BEARER_TOKEN", "tok", "DISABLE_AUTH", v)
		if r := post(a.H, "/v1/chat/completions", bad); r.Status != 200 {
			t.Errorf("nvidia DISABLE_AUTH=%q must disable auth: %d", v, r.Status)
		}
	}
	if a := newNvidia(t, "BEARER_TOKEN", "tok", "DISABLE_AUTH", ""); post(a.H, "/v1/chat/completions", bad).Status != 401 {
		t.Error("nvidia: an empty DISABLE_AUTH does not disable auth")
	}
	// NVIDIA evaluates it per request.
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	if post(a.H, "/v1/chat/completions", bad).Status != 401 {
		t.Fatal("precondition")
	}
	a.Env.Set("DISABLE_AUTH", "0")
	if post(a.H, "/v1/chat/completions", bad).Status != 200 {
		t.Error("nvidia reads DISABLE_AUTH on every request")
	}
	// OpenRouter: {1,true,yes} only, read once at boot; a later change has no effect.
	for _, c := range []struct {
		v    string
		want bool
	}{{"1", true}, {"true", true}, {" YES ", true}, {"on", false}, {"y", false}, {"0", false}, {"", false}} {
		if got := AuthDisabledOpenRouter(c.v); got != c.want {
			t.Errorf("openrouter DISABLE_AUTH=%q: %v want %v", c.v, got, c.want)
		}
	}
	boot := OpenRouterSettingsFrom(newEnvView("BEARER_TOKEN", "tok", "DISABLE_AUTH", "false"))
	o := newOpenRouter(t, boot, "BEARER_TOKEN", "tok", "DISABLE_AUTH", "false")
	o.Env.Set("DISABLE_AUTH", "true") // changed after import: no effect
	if post(o.H, "/v1/chat/completions", bad).Status != 401 {
		t.Error("openrouter must ignore a DISABLE_AUTH change after boot")
	}
	bootOn := OpenRouterSettingsFrom(newEnvView("DISABLE_AUTH", "yes"))
	o = newOpenRouter(t, bootOn, "BEARER_TOKEN", "tok")
	if post(o.H, "/v1/chat/completions", bad).Status != 200 {
		t.Error("openrouter DISABLE_AUTH=yes at boot skips inference auth")
	}
	// ... but the management surface never honours it.
	if r := serve(o.H, "GET", "/openrouter/keys/abc", bad, nil, loopback); r.Status != 401 {
		t.Errorf("management routes must ignore DISABLE_AUTH: %d", r.Status)
	}
}

func TestC_AUTH_006_401_envelope_and_headers_per_wrapper(t *testing.T) {
	cross := hdr("Origin", "http://localhost:3000")
	for _, path := range []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"} {
		// NVIDIA and OpenRouter: always the OpenAI shape, no code/param.
		a := newNvidia(t, "BEARER_TOKEN", "tok")
		r := post(a.H, path, cross)
		authErr(t, r, 401, "Unauthorized", "authentication_error")
		if r.Header.Get("WWW-Authenticate") != "" || r.Header.Get("X-Request-Id") != "" || r.Header.Get("X-Process-Time") != "" || r.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("nvidia 401 must carry no WWW-Authenticate, request id or CORS headers: %v", r.Header)
		}
		o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
		r = post(o.H, path, cross)
		authErr(t, r, 401, "Unauthorized", "authentication_error")
		if r.Header.Get("WWW-Authenticate") != "Bearer" || r.Header.Get("X-Request-Id") != "" || r.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("openrouter 401: WWW-Authenticate Bearer, no request id, no CORS: %v", r.Header)
		}
		if len(o.Errors) == 0 || o.Errors[len(o.Errors)-1] != 401 {
			t.Errorf("openrouter counts the 401 in the error metric: %v", o.Errors)
		}
		// Nous: type before message, raised inside the route so request id and CORS headers are present.
		n := newNous(t, "BEARER_TOKEN", "tok")
		r = post(n.H, path, cross)
		if r.Status != 401 || r.Body != `{"error":{"type":"authentication_error","message":"Unauthorized"}}` {
			t.Fatalf("nous 401 envelope: %d %q", r.Status, r.Body)
		}
		if r.Header.Get("WWW-Authenticate") != "" || r.Header.Get("X-Request-Id") != "N/A" || r.Header.Get("X-Process-Time") == "" || r.Header.Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
			t.Errorf("nous 401 carries request id, latency and CORS headers: %v", r.Header)
		}
	}
}

func TestC_AUTH_007_503_envelope_per_wrapper(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/totally/unknown"} {
		a := newNvidia(t)
		r := post(a.H, path, nil)
		authErr(t, r, 503, "Server auth not configured", "authentication_error") // before the unknown-path 404
		if r.Header.Get("Retry-After") != "" || r.Header.Get("WWW-Authenticate") != "" {
			t.Errorf("503 has no Retry-After or WWW-Authenticate: %v", r.Header)
		}
	}
	o := newOpenRouter(t, defaultOR())
	r := post(o.H, "/v1/chat/completions", nil)
	authErr(t, r, 503, "Server auth not configured", "authentication_error")
	if r.Header.Get("Retry-After") != "" || r.Header.Get("WWW-Authenticate") != "" {
		t.Errorf("openrouter 503 headers: %v", r.Header)
	}
	n := newNous(t)
	r = post(n.H, "/v1/messages", nil)
	if r.Status != 503 || r.Body != `{"error":{"type":"authentication_error","message":"Server auth not configured"}}` {
		t.Fatalf("nous 503 keeps the key order type,message: %d %q", r.Status, r.Body)
	}
}

func TestC_AUTH_008_nvidia_auth_order_and_unknown_path_masking(t *testing.T) {
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	// (1) OPTIONS bypasses auth and the limiter (the catch-all excludes OPTIONS, so routing answers 405).
	if r := serve(a.H, "OPTIONS", "/v1/chat/completions", nil, nil, loopback); r.Status != 405 {
		t.Errorf("OPTIONS passes to routing: %d", r.Status)
	}
	// (5) unknown paths are masked as 404 when the credential is wrong; known stems give 401.
	for _, p := range []string{"/foo/bar", "/adm/no", "/v3/x", "/openai", "/v1/chat", "/v1"} {
		r := post(a.H, p, nil)
		authErr(t, r, 404, "Unknown endpoint: "+p, "invalid_request_error")
	}
	for _, p := range []string{"/v1/chat/completions", "/v1/messages", "/v1/messagesXYZ", "/v1/complete", "/v1/completeXYZ", "/admin/x", "/admin", "/v2", "/v2/x", "/api/show",
		"/api", "/catalog", "/catalog/x", "/mcp", "/mcp/messages", "/dashboard.htmlx", "/v1/nim", "/v1/nimbus", "/v1/embeddings", "/v1/models-internal", "/v1/files/x"} {
		authErr(t, post(a.H, p, nil), 401, "Unauthorized", "authentication_error")
	}
	if r := post(a.H, "/foo/%FF", nil); r.Status != 404 || !strings.Contains(r.Body, "Unknown endpoint: /foo/�") {
		t.Errorf("undecodable path bytes are replaced like Python's decode: %d %q", r.Status, r.Body)
	}
	// Valid credentials pass the mask: an unknown path then reaches the router.
	if r := post(a.H, "/foo/bar", hdr("Authorization", "Bearer tok")); r.Status != 200 {
		t.Errorf("authorised unknown path reaches routing: %d", r.Status)
	}
	// (3) the per-IP limit wins over 401 and 503, and counts public paths.
	l := newNvidia(t, "BEARER_TOKEN", "tok")
	l.Limiter.rpm = 3
	for i := 0; i < 3; i++ {
		if r := post(l.H, "/v1/chat/completions", nil); r.Status != 401 {
			t.Fatalf("request %d: %d", i, r.Status)
		}
	}
	authErr(t, post(l.H, "/v1/chat/completions", nil), 429, "Too many requests", "rate_limit_error")
	authErr(t, serve(l.H, "GET", "/health", nil, nil, loopback), 429, "Too many requests", "rate_limit_error")
	l.Env.Unset("BEARER_TOKEN")
	authErr(t, post(l.H, "/v1/chat/completions", nil), 429, "Too many requests", "rate_limit_error")
	// OPTIONS never consumes the bucket.
	if r := serve(l.H, "OPTIONS", "/v1/chat/completions", nil, nil, loopback); r.Status == 429 {
		t.Error("OPTIONS must bypass the rate limit")
	}
}

func TestC_AUTH_009_nvidia_public_path_matrix(t *testing.T) {
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	anyMethod := []string{"/health", "/ready", "/metrics", "/metrics/prom", "/metrics/models", "/metrics/models/timeseries", "/metrics/keys",
		"/metrics/activity", "/metrics/rate-limits", "/metrics/model-status", "/metrics/chart", "/stats", "/events", "/version", "/api/version",
		"/", "/favicon.ico", "/dashboard", "/dashboard.html", "/metrics/anything/else", "/metrics/reset", "/statsXYZ", "/stats/x"}
	for _, p := range anyMethod {
		for _, m := range []string{"GET", "POST", "DELETE"} {
			if r := serve(a.H, m, p, nil, []byte("{}"), loopback); r.Status != 200 {
				t.Errorf("%s %s must be public: %d", m, p, r.Status)
			}
		}
	}
	// Quirk reproduced on purpose: POST /metrics/reset needs no token.
	if !NvidiaIsPublic("/metrics/reset", "POST") || !NvidiaIsPublic("/dashboard", "POST") {
		t.Error("POST /metrics/reset and POST /dashboard are public in the reference")
	}
	getOnly := []string{"/v1/models", "/v1/models/abc", "/v1/models/a/b", "/v1/engines", "/v1/engines/x", "/version", "/api/version", "/api/tags", "/api/v1/models",
		"/models", "/props", "/v1/props", "/v1/capabilities", "/v1/capabilities/params", "/v1/nim/metadata", "/v1/nim/metadata/x", "/catalog/x", "/mcp/sse"}
	for _, p := range getOnly {
		if r := serve(a.H, "GET", p, nil, nil, loopback); r.Status != 200 {
			t.Errorf("GET %s must be public: %d", p, r.Status)
		}
	}
	for _, p := range getOnly {
		if p == "/version" || p == "/api/version" {
			continue // any-method public
		}
		if r := serve(a.H, "POST", p, nil, []byte("{}"), loopback); r.Status != 401 && r.Status != 404 {
			t.Errorf("POST %s must require auth: %d", p, r.Status)
		}
	}
	for _, c := range []struct{ m, p string }{{"POST", "/v1/chat/completions"}, {"POST", "/v1/completions"}, {"POST", "/v1/embeddings"}, {"POST", "/api/show"},
		{"POST", "/admin/heal-in-flight"}, {"POST", "/v1/files"}, {"DELETE", "/v1/files/x"}, {"POST", "/anything"}, {"GET", "/v1/chat/completions"}, {"GET", "/v1/modelsX"}, {"PUT", "/v1/models"}} {
		if r := serve(a.H, c.m, c.p, nil, []byte("{}"), loopback); r.Status != 401 && r.Status != 404 {
			t.Errorf("%s %s must require auth: %d", c.m, c.p, r.Status)
		}
	}
}

func TestC_AUTH_041_public_path_helper_semantics(t *testing.T) {
	any := PathSet("/health", "/metrics")
	get := PathSet("/v1/models", "/version")
	pre := []string{"/v1/models/", "/catalog/"}
	for _, c := range []struct {
		path, m string
		want    bool
	}{
		{"/health", "POST", true}, {"/health", "GET", true}, {"/health/", "GET", false}, {"/HEALTH", "GET", false},
		{"/v1/models", "GET", true}, {"/v1/models", "POST", false}, {"/v1/models-internal", "GET", false},
		{"/v1/models/x", "GET", true}, {"/v1/models/x", "POST", false}, {"/v1/models/", "GET", true}, {"/catalog/a", "GET", true},
		{"/v1/models", "HEAD", false}, {"/health?x=1", "GET", false}, {"/v1/models%2Fx", "GET", false}, {"/version", "DELETE", false},
	} {
		if got := IsPublicPath(c.path, c.m, any, get, pre); got != c.want {
			t.Errorf("IsPublicPath(%q,%q)=%v want %v", c.path, c.m, got, c.want)
		}
	}
	// A request line with a percent-encoded path is matched on the decoded path.
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	if r := serve(a.H, "GET", "/v1/models%2Fx", nil, nil, loopback); r.Status != 200 {
		t.Errorf("decoded path /v1/models/x is public: %d", r.Status)
	}
}

func TestC_AUTH_044_duplicate_headers_first_occurrence_wins(t *testing.T) {
	a := newNvidia(t, "BEARER_TOKEN", "good")
	srv := listen(t, a.H)
	status := func(extra string) string {
		head, _ := rawExchange(t, srv, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\n"+extra+"Content-Length: 2\r\nConnection: close\r\n\r\n{}")
		return strings.SplitN(head, "\r\n", 2)[0]
	}
	if got := status("Authorization: Bearer good\r\nAuthorization: Bearer bad\r\n"); !strings.Contains(got, " 200 ") {
		t.Errorf("first Authorization (good) wins: %q", got)
	}
	if got := status("Authorization: Bearer bad\r\nAuthorization: Bearer good\r\n"); !strings.Contains(got, " 401 ") {
		t.Errorf("later duplicates are ignored: %q", got)
	}
	if got := status("X-Api-Key: bad\r\nx-api-key: good\r\n"); !strings.Contains(got, " 401 ") {
		t.Errorf("first x-api-key wins: %q", got)
	}
	if got := status("X-Api-Key: good\r\nAuthorization: Bearer bad\r\nauthorization: Bearer good\r\n"); !strings.Contains(got, " 200 ") {
		t.Errorf("independent headers, first of each: %q", got)
	}
	h := http.Header{"Authorization": {"Bearer one", "Bearer two"}}
	if got := ExtractClientTokens(h); len(got) != 1 || got[0] != "one" {
		t.Errorf("ExtractClientTokens duplicates: %q", got)
	}
}
