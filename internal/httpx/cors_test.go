// Parity: n/a (contract tests AUTH-035, AUTH-036, CONTRACT-033; code under test carries the Parity headers)
package httpx

import (
	"net/http"
	"strings"
	"testing"
)

type corsVectors struct {
	Cases []struct {
		Kind  string `json:"kind"`
		Cases []struct {
			Name    string            `json:"name"`
			Method  string            `json:"method"`
			Path    string            `json:"path"`
			Headers map[string]string `json:"headers"`
			Result  struct {
				Status  int               `json:"status"`
				Body    string            `json:"body"`
				Headers map[string]string `json:"headers"`
			} `json:"result"`
		} `json:"cases"`
	} `json:"cases"`
}

var corsKeep = []string{"access-control-allow-origin", "access-control-allow-credentials", "access-control-allow-methods",
	"access-control-allow-headers", "access-control-max-age", "access-control-expose-headers", "vary",
	"access-control-allow-private-network", "content-type"}

func corsFor(kind string) CORSConfig {
	switch kind {
	case "nvidia":
		return NvidiaCORS()
	case "nous":
		return NousCORS()
	case "openrouter":
		return OpenRouterCORS(ParseAllowedOrigins(""))
	default:
		return OpenRouterCORS(ParseAllowedOrigins(" https://dash.example.test , ,http://10.0.0.5:3000 "))
	}
}

func corsHandler(cfg CORSConfig) http.Handler {
	rt := NewRouter()
	ok := func(w *Writer, r *http.Request) { _ = WriteJSON(w, 200, []byte(`{"ok":true}`), nil) }
	rt.Get("/x", ok)
	rt.Post("/x", ok)
	return CORS(cfg)(rt)
}

// Every recorded Starlette CORSMiddleware response (simple and preflight, allowed and disallowed origins, all
// four configurations) is reproduced: status, body and every CORS-relevant header.
func TestC_AUTH_036_cors_runtime_matches_recorded_starlette(t *testing.T) {
	var v corsVectors
	readVectors(t, "cors_vectors.json", &v)
	total := 0
	for _, k := range v.Cases {
		h := corsHandler(corsFor(k.Kind))
		for _, c := range k.Cases {
			hd := http.Header{}
			for n, val := range c.Headers {
				hd.Add(n, val)
			}
			r := serve(h, c.Method, c.Path, hd, nil, loopback)
			total++
			if r.Status != c.Result.Status || r.Body != c.Result.Body {
				t.Errorf("%s/%s: %d %q want %d %q", k.Kind, c.Name, r.Status, r.Body, c.Result.Status, c.Result.Body)
			}
			for _, key := range corsKeep {
				got, want := r.Header.Get(key), c.Result.Headers[key]
				if got != want {
					t.Errorf("%s/%s: header %s = %q want %q", k.Kind, c.Name, key, got, want)
				}
			}
		}
	}
	if total < 200 {
		t.Fatalf("only %d recorded cases ran", total)
	}
	// Documented sample of the semantics (also asserted by the vectors): no Origin only gets Vary: Origin; a failed
	// preflight is 400 text/plain; a disallowed simple request is still served, without Allow-Origin.
	h := corsHandler(NvidiaCORS())
	if r := serve(h, "GET", "/x", nil, nil, loopback); r.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Error("no Origin: no CORS headers")
	}
	r := serve(h, "OPTIONS", "/x", hdr("Origin", "http://evil.com", "Access-Control-Request-Method", "POST", "Access-Control-Request-Private-Network", "true"), nil, loopback)
	if r.Status != 400 || r.Body != "Disallowed CORS origin, private-network" || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("combined failure text: %d %q %v", r.Status, r.Body, r.Header)
	}
	r = serve(h, "GET", "/x", hdr("Origin", "http://evil.com"), nil, loopback)
	if r.Status != 200 || r.Header.Get("Access-Control-Allow-Origin") != "" || r.Header.Get("Access-Control-Allow-Credentials") != "true" || r.Header.Get("Access-Control-Expose-Headers") != "*" {
		t.Errorf("disallowed simple request: %d %v", r.Status, r.Header)
	}
	// Preflight mirrors Access-Control-Request-Headers.
	r = serve(h, "OPTIONS", "/x", hdr("Origin", "http://localhost", "Access-Control-Request-Method", "POST", "Access-Control-Request-Headers", "x-a, X-B"), nil, loopback)
	if r.Header.Get("Access-Control-Allow-Headers") != "x-a, X-B" || r.Header.Get("Access-Control-Max-Age") != "600" {
		t.Errorf("mirrored headers: %v", r.Header)
	}
	// An existing Vary header is extended, not replaced.
	vh := CORS(NvidiaCORS())(HandlerFunc(func(w *Writer, r *http.Request) {
		w.Header().Set("Vary", "Accept-Encoding")
		_ = WriteJSON(w, 200, []byte(`{}`), nil)
	}))
	if r := serve(vh, "GET", "/", hdr("Origin", "http://localhost"), nil, loopback); r.Header.Get("Vary") != "Accept-Encoding, Origin" {
		t.Errorf("Vary: %q", r.Header.Get("Vary"))
	}
	// Starlette 1.7.0: QUERY is part of "*" methods, and every response that is not an explicit-origin match
	// (no Origin, disallowed origin) gets Vary: Origin appended to any existing Vary.
	if r := serve(h, "OPTIONS", "/x", hdr("Origin", "http://localhost", "Access-Control-Request-Method", "QUERY"), nil, loopback); r.Status != 200 ||
		r.Header.Get("Access-Control-Allow-Methods") != "DELETE, GET, HEAD, OPTIONS, PATCH, POST, PUT, QUERY" ||
		r.Header.Get("Vary") != "Origin, Access-Control-Request-Method, Access-Control-Request-Headers, Access-Control-Request-Private-Network" {
		t.Errorf("1.7.0 preflight: %d %v", r.Status, r.Header)
	}
	for _, oh := range []http.Header{nil, hdr("Origin", "http://evil.com")} {
		if r := serve(vh, "GET", "/", oh, nil, loopback); r.Header.Get("Vary") != "Accept-Encoding, Origin" || r.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("non-matching origin %v: Vary %q headers %v", oh, r.Header.Get("Vary"), r.Header)
		}
	}
	if r := serve(h, "GET", "/x", nil, nil, loopback); r.Header.Get("Vary") != "Origin" || r.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("no Origin: Vary %q headers %v", r.Header.Get("Vary"), r.Header)
	}
	// Starlette semantics when "*" is among the origins.
	star := CORSConfig{AllowOrigins: []string{"*"}, AllowMethods: []string{"GET"}, AllowHeaders: []string{"X-Only"}}
	r = serve(corsHandler(star), "OPTIONS", "/x", hdr("Origin", "http://any.test", "Access-Control-Request-Method", "GET", "Access-Control-Request-Headers", "x-only, content-type"), nil, loopback)
	if r.Status != 200 || r.Header.Get("Access-Control-Allow-Origin") != "*" || r.Header.Get("Access-Control-Allow-Headers") != "Accept, Accept-Language, Content-Language, Content-Type, X-Only" {
		t.Errorf("wildcard origin preflight: %d %v", r.Status, r.Header)
	}
	r = serve(corsHandler(star), "OPTIONS", "/x", hdr("Origin", "http://any.test", "Access-Control-Request-Method", "GET", "Access-Control-Request-Headers", "x-nope"), nil, loopback)
	if r.Status != 400 || r.Body != "Disallowed CORS headers" {
		t.Errorf("disallowed header: %d %q", r.Status, r.Body)
	}
}

func TestC_AUTH_035_cors_configuration_per_wrapper(t *testing.T) {
	// NVIDIA and Nous: credentials on, everything exposed, ALLOWED_ORIGINS ignored, no static origin list.
	for _, c := range []CORSConfig{NvidiaCORS(), NousCORS()} {
		if !c.AllowCredentials || len(c.AllowOrigins) != 0 || strings.Join(c.ExposeHeaders, ",") != "*" || c.AllowOriginRegex != loopbackOriginRegex ||
			strings.Join(c.AllowMethods, ",") != "*" || strings.Join(c.AllowHeaders, ",") != "*" {
			t.Errorf("nvidia/nous CORS: %+v", c)
		}
	}
	// OpenRouter: no credentials, request id / latency exposed, ALLOWED_ORIGINS parsing.
	c := OpenRouterCORS(ParseAllowedOrigins(""))
	if c.AllowCredentials || strings.Join(c.ExposeHeaders, ",") != "x-request-id,x-process-time" || strings.Join(c.AllowOrigins, ",") != "http://127.0.0.1,http://localhost,http://[::1]" {
		t.Errorf("openrouter default: %+v", c)
	}
	for _, tc := range []struct{ raw, want string }{
		{"", "http://127.0.0.1,http://localhost,http://[::1]"}, {"   ", "http://127.0.0.1,http://localhost,http://[::1]"},
		{"https://a.test", "https://a.test"}, {" https://a.test , ,http://b.test:81,", "https://a.test,http://b.test:81"},
	} {
		if got := strings.Join(ParseAllowedOrigins(tc.raw), ","); got != tc.want {
			t.Errorf("ParseAllowedOrigins(%q)=%q want %q", tc.raw, got, tc.want)
		}
	}
	if got := OpenRouterSettingsFrom(newEnvView("ALLOWED_ORIGINS", "https://a.test")).Origins; len(got) != 1 || got[0] != "https://a.test" {
		t.Errorf("settings: %v", got)
	}
	// The origin matrix through the three full stacks.
	type tc struct {
		origin  string
		allowed bool
	}
	origins := []tc{{"http://localhost:3000", true}, {"https://127.0.0.1", true}, {"http://[::1]:8080", true}, {"http://localhost", true},
		{"http://evil.com", false}, {"http://localhost.evil.com", false}, {"http://127.0.0.1.evil.com", false}, {"http://localhost:", false}, {"ftp://localhost", false}}
	apps := map[string]http.Handler{
		"nvidia": newNvidia(t, "BEARER_TOKEN", "tok", "ALLOWED_ORIGINS", "http://evil.com").H, // ignored
		"nous":   newNous(t, "BEARER_TOKEN", "tok", "ALLOWED_ORIGINS", "http://evil.com").H,   // ignored
		"openrouter": newOpenRouter(t, OpenRouterSettingsFrom(newEnvView("ALLOWED_ORIGINS", "http://evil.com")),
			"BEARER_TOKEN", "tok").H,
	}
	for name, h := range apps {
		for _, o := range origins {
			r := serve(h, "OPTIONS", "/v1/chat/completions", hdr("Origin", o.origin, "Access-Control-Request-Method", "POST"), nil, loopback)
			// Only OpenRouter honours ALLOWED_ORIGINS (here http://evil.com); the others ignore the variable.
			allowed := o.allowed || (name == "openrouter" && o.origin == "http://evil.com")
			if (r.Status == 200) != allowed {
				t.Errorf("%s preflight %s: status %d allowed=%v", name, o.origin, r.Status, allowed)
			}
		}
	}
	// OpenRouter default origin list is matched exactly (no port) in addition to the regex.
	d := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H
	for _, o := range []string{"http://127.0.0.1", "http://localhost", "http://[::1]"} {
		if r := serve(d, "OPTIONS", "/v1/models", hdr("Origin", o, "Access-Control-Request-Method", "GET"), nil, loopback); r.Status != 200 {
			t.Errorf("%s: %d", o, r.Status)
		}
	}
	// model-registry has no CORS: simply no layer is built for it (WP17 mounts none).
}

func TestC_CONTRACT_033_cors_and_options_preflight(t *testing.T) {
	// OPTIONS passes without auth; localhost origins only; methods and headers '*'.
	n := newNvidia(t, "BEARER_TOKEN", "tok")
	pre := func(origin string) resp {
		return serve(n.H, "OPTIONS", "/v1/chat/completions", hdr("Origin", origin, "Access-Control-Request-Method", "POST", "Access-Control-Request-Headers", "authorization, x-stainless-os"), nil, loopback)
	}
	r := pre("http://localhost:5173")
	if r.Status != 200 || r.Header.Get("Access-Control-Allow-Origin") != "http://localhost:5173" || r.Header.Get("Access-Control-Allow-Credentials") != "true" ||
		r.Header.Get("Access-Control-Allow-Methods") != "DELETE, GET, HEAD, OPTIONS, PATCH, POST, PUT, QUERY" || r.Header.Get("Access-Control-Allow-Headers") != "authorization, x-stainless-os" {
		t.Errorf("allowed preflight: %d %v", r.Status, r.Header)
	}
	if r := pre("https://example.com"); r.Status != 400 || r.Body != "Disallowed CORS origin" {
		t.Errorf("disallowed preflight: %d %q", r.Status, r.Body)
	}
	o := newOpenRouter(t, OpenRouterSettingsFrom(newEnvView("ALLOWED_ORIGINS", "https://dash.test")), "BEARER_TOKEN", "tok")
	r = serve(o.H, "OPTIONS", "/v1/models", hdr("Origin", "https://dash.test", "Access-Control-Request-Method", "GET"), nil, loopback)
	if r.Status != 200 || r.Header.Get("Access-Control-Allow-Origin") != "https://dash.test" || r.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("openrouter ALLOWED_ORIGINS replaces the default list: %d %v", r.Status, r.Header)
	}
	r = serve(o.H, "OPTIONS", "/v1/models", hdr("Origin", "http://[::1]", "Access-Control-Request-Method", "GET"), nil, loopback)
	if r.Status != 200 { // the loopback regex still applies
		t.Errorf("regex stays active: %d", r.Status)
	}
	r = serve(o.H, "OPTIONS", "/v1/models", hdr("Origin", "http://10.1.1.1", "Access-Control-Request-Method", "GET"), nil, loopback)
	if r.Status != 400 {
		t.Errorf("non-loopback origin rejected: %d", r.Status)
	}
	if r := serve(o.H, "GET", "/v1/models", hdr("Origin", "https://dash.test"), nil, loopback); r.Header.Get("Access-Control-Expose-Headers") != "x-request-id, x-process-time" {
		t.Errorf("openrouter exposes request id and latency: %v", r.Header)
	}
}
