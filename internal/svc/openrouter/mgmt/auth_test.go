// Parity: openrouter/src/main.py:884-929,943-986 | AUTH-014, OPENROUTER-007, CONTRACT-030
package mgmt

import (
	"net/http"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/httpx"
)

const (
	body403 = `{"error":{"message":"OpenRouter management API is loopback-only","type":"authentication_error"}}`
	body503 = `{"error":{"message":"Server auth not configured","type":"authentication_error"}}`
	body401 = `{"error":{"message":"Unauthorized","type":"authentication_error"}}`
)

func bearer(tok string) http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+tok)
	return h
}

// TestC_OPENROUTER_007_loopback_only_separate_token_never_fails_open covers OPENROUTER-007: the loopback check
// comes first and looks at the socket peer only; the token chain is OPENROUTER_MANAGEMENT_TOKEN, MANAGEMENT_TOKEN,
// BEARER_TOKEN (read per request, stripped); nothing configured is 503, a mismatch 401 with WWW-Authenticate;
// DISABLE_AUTH and REQUIRE_AUTH never open it.
func TestC_OPENROUTER_007_loopback_only_separate_token_never_fails_open(t *testing.T) {
	t.Run("remote peers get 403 before any token check", func(t *testing.T) {
		for _, peer := range []string{remotePeer, "10.1.2.3:80", "[2001:db8::1]:9000", "192.168.0.7:1", "localhost.evil:1", "127.0.0.2:5"} {
			s := newSvc(t)
			r := s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{peer: peer}) // valid token
			assertStatus(t, r, 403)
			assertEq(t, "403 body "+peer, r.Body, body403)
			if got := ctOf(r); got != "application/json" {
				t.Fatalf("content-type = %q", got)
			}
			// wrong token, and no token configured at all: still 403, never 401 or 503
			if r := s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{peer: peer, hdr: bearer("wrong")}); r.Status != 403 {
				t.Fatalf("remote + wrong token = %d, want 403", r.Status)
			}
			s.env.Unset("OPENROUTER_MANAGEMENT_TOKEN")
			if r := s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{peer: peer, hdr: http.Header{}}); r.Status != 403 {
				t.Fatalf("remote + no token configured = %d, want 403", r.Status)
			}
			if n := len(s.prov.Requests()); n != 0 {
				t.Fatalf("upstream was called %d times for a rejected request", n)
			}
		}
	})

	t.Run("loopback peers are the four literal hosts only", func(t *testing.T) {
		for _, peer := range []string{"127.0.0.1:1", "[::1]:2", "localhost:3", "testclient:50000", "127.0.0.1", "::1"} {
			s := newSvc(t)
			if r := s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{peer: peer}); r.Status != 200 {
				t.Fatalf("peer %q = %d (%s), want 200", peer, r.Status, r.Body)
			}
		}
	})

	t.Run("missing peer address is not loopback", func(t *testing.T) {
		s := newSvc(t)
		req, _ := http.NewRequest(http.MethodGet, "/openrouter/keys/abc", nil)
		req.RemoteAddr = ""
		req.Header.Set("Authorization", "Bearer "+fakeMgmtTok)
		rr := newRecorder()
		s.h.ServeHTTP(rr, req)
		if rr.Code != 403 || rr.Body.String() != body403 {
			t.Fatalf("no peer = %d %q, want 403 %q", rr.Code, rr.Body.String(), body403)
		}
	})

	t.Run("forwarded headers are ignored", func(t *testing.T) {
		s := newSvc(t)
		h := authHdr()
		h.Set("X-Forwarded-For", "127.0.0.1")
		h.Set("X-Real-IP", "127.0.0.1")
		h.Set("Forwarded", "for=127.0.0.1")
		if r := s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{peer: remotePeer, hdr: h}); r.Status != 403 {
			t.Fatalf("remote peer with spoofed X-Forwarded-For = %d, want 403", r.Status)
		}
		h2 := authHdr()
		h2.Set("X-Forwarded-For", "203.0.113.9")
		if r := s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{peer: loopbackPeer, hdr: h2}); r.Status != 200 {
			t.Fatalf("loopback peer with a remote X-Forwarded-For = %d, want 200", r.Status)
		}
	})

	t.Run("token chain order and stripping", func(t *testing.T) {
		cases := []struct {
			name string
			env  []string
			ok   string // token that must be accepted
			bad  string // token that must be refused
		}{
			{"dedicated wins over the others", []string{"OPENROUTER_MANAGEMENT_TOKEN", "m1", "MANAGEMENT_TOKEN", "m2", "BEARER_TOKEN", "b"}, "m1", "m2"},
			{"MANAGEMENT_TOKEN second", []string{"MANAGEMENT_TOKEN", "m2", "BEARER_TOKEN", "b"}, "m2", "b"},
			{"BEARER_TOKEN fallback", []string{"BEARER_TOKEN", "b"}, "b", "m2"},
			{"stripped", []string{"OPENROUTER_MANAGEMENT_TOKEN", "  m1\t\n"}, "m1", "m1x"},
		}
		for _, c := range cases {
			s2 := newSvcWithEnv(t, newEnv(append(c.env, "OPENROUTER_MANAGEMENT_KEY", fakeProvKey)...))
			if r := s2.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: bearer(c.ok)}); r.Status != 200 {
				t.Fatalf("%s: accepted token refused (%d %s)", c.name, r.Status, r.Body)
			}
			r := s2.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: bearer(c.bad)})
			assertStatus(t, r, 401)
			assertEq(t, c.name+" 401 body", r.Body, body401)
			assertEq(t, c.name+" WWW-Authenticate", r.Header.Get("WWW-Authenticate"), "Bearer")
		}
	})

	t.Run("a whitespace-only dedicated token means none configured and does not fall back", func(t *testing.T) {
		s := newSvcWithEnv(t, newEnv("OPENROUTER_MANAGEMENT_TOKEN", "   ", "BEARER_TOKEN", "b", "OPENROUTER_MANAGEMENT_KEY", fakeProvKey))
		r := s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: bearer("b")})
		assertStatus(t, r, 503)
		assertEq(t, "body", r.Body, body503)
	})

	t.Run("no token configured is 503 even with DISABLE_AUTH and REQUIRE_AUTH=false", func(t *testing.T) {
		env := newEnv("OPENROUTER_MANAGEMENT_KEY", fakeProvKey, "DISABLE_AUTH", "true", "REQUIRE_AUTH", "false")
		s := newSvcWithEnv(t, env)
		for _, h := range []http.Header{{}, bearer("anything")} {
			r := s.do(http.MethodPost, "/openrouter/keys/list", "", opts{hdr: h})
			assertStatus(t, r, 503)
			assertEq(t, "503 body", r.Body, body503)
		}
		if n := len(s.prov.Requests()); n != 0 {
			t.Fatalf("fail-open: upstream called %d times", n)
		}
	})

	t.Run("mismatch is 401 with WWW-Authenticate and DISABLE_AUTH does not exempt", func(t *testing.T) {
		env := newEnv("OPENROUTER_MANAGEMENT_TOKEN", fakeMgmtTok, "OPENROUTER_MANAGEMENT_KEY", fakeProvKey, "DISABLE_AUTH", "yes", "REQUIRE_AUTH", "0")
		s := newSvcWithEnv(t, env)
		for _, h := range []http.Header{{}, bearer("nope"), bearer(""), {"X-Api-Key": []string{"nope"}}} {
			r := s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: h})
			assertStatus(t, r, 401)
			assertEq(t, "401 body", r.Body, body401)
			assertEq(t, "WWW-Authenticate", r.Header.Get("WWW-Authenticate"), "Bearer")
		}
		if n := len(s.prov.Requests()); n != 0 {
			t.Fatalf("upstream called %d times for rejected requests", n)
		}
	})

	t.Run("the inference token is refused when a distinct management token is configured", func(t *testing.T) {
		env := newEnv("BEARER_TOKEN", "inference-token", "OPENROUTER_MANAGEMENT_TOKEN", fakeMgmtTok, "OPENROUTER_MANAGEMENT_KEY", fakeProvKey)
		s := newSvcWithEnv(t, env)
		assertStatus(t, s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: bearer("inference-token")}), 401)
		assertStatus(t, s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: bearer(fakeMgmtTok)}), 200)
	})

	t.Run("x-api-key and mixed credentials", func(t *testing.T) {
		s := newSvc(t)
		h := http.Header{}
		h.Set("X-API-Key", fakeMgmtTok)
		assertStatus(t, s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: h}), 200)
		// a stale Authorization header does not mask a valid x-api-key
		h.Set("Authorization", "Bearer stale")
		assertStatus(t, s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: h}), 200)
		// scheme is case-insensitive
		h2 := http.Header{}
		h2.Set("Authorization", "bEaReR "+fakeMgmtTok)
		assertStatus(t, s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: h2}), 200)
	})

	t.Run("token is re-read on every request", func(t *testing.T) {
		s := newSvc(t)
		assertStatus(t, s.get("/openrouter/keys/abc"), 200)
		s.env.Set("OPENROUTER_MANAGEMENT_TOKEN", "rotated-token")
		assertStatus(t, s.get("/openrouter/keys/abc"), 401)
		assertStatus(t, s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: bearer("rotated-token")}), 200)
		s.env.Unset("OPENROUTER_MANAGEMENT_TOKEN")
		assertStatus(t, s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: bearer("rotated-token")}), 503)
	})

	t.Run("every route is guarded", func(t *testing.T) {
		s := newSvc(t)
		routes := [][2]string{
			{http.MethodPost, "/openrouter/keys/list"}, {http.MethodPost, "/openrouter/keys/create"},
			{http.MethodGet, "/openrouter/keys/h"}, {http.MethodPatch, "/openrouter/keys/h"},
			{http.MethodDelete, "/openrouter/keys/h"}, {http.MethodPost, "/openrouter/keys/rotate"},
			{http.MethodGet, "/openrouter/keys/usage"},
		}
		for _, rt := range routes {
			if r := s.do(rt[0], rt[1], "", opts{peer: remotePeer}); r.Status != 403 {
				t.Fatalf("%s %s from a remote peer = %d", rt[0], rt[1], r.Status)
			}
			if r := s.do(rt[0], rt[1], "", opts{hdr: http.Header{}}); r.Status != 401 {
				t.Fatalf("%s %s without credentials = %d", rt[0], rt[1], r.Status)
			}
		}
		if n := len(s.prov.Requests()); n != 0 {
			t.Fatalf("upstream called %d times", n)
		}
	})

	t.Run("rejections are counted in the error metric", func(t *testing.T) {
		s := newSvc(t)
		s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{peer: remotePeer})
		s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: bearer("x")})
		s.env.Unset("OPENROUTER_MANAGEMENT_TOKEN")
		s.do(http.MethodGet, "/openrouter/keys/abc", "", opts{})
		got := s.Errors()
		want := []int{403, 401, 503}
		if len(got) != len(want) {
			t.Fatalf("recorded %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("recorded %v, want %v", got, want)
			}
		}
	})
}

// TestC_AUTH_014_management_surface_isolation covers AUTH-014: isolation of /openrouter/*, the handlers' own
// answers after auth (501 string errors, 502, 400) and the fact that "/openrouter" without a trailing slash is
// not management.
func TestC_AUTH_014_management_surface_isolation(t *testing.T) {
	t.Run("routes", func(t *testing.T) {
		s := newSvc(t)
		want := []string{
			"POST /openrouter/keys/list", "POST /openrouter/keys/create",
			"GET /openrouter/keys/{key_hash}", "PATCH /openrouter/keys/{key_hash}", "DELETE /openrouter/keys/{key_hash}",
			"POST /openrouter/keys/rotate",
		}
		got := s.router.Patterns()
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("routes = %v, want %v", got, want)
		}
	})

	t.Run("/openrouter without a trailing slash is not management", func(t *testing.T) {
		s := newSvc(t)
		for _, p := range []string{"/openrouter", "/openrouterx", "/Openrouter/keys/list"} {
			r := s.do(http.MethodPost, p, "", opts{peer: remotePeer, hdr: http.Header{}})
			assertStatus(t, r, 404) // no route, no management guard: the router's own answer
		}
	})

	t.Run("unknown method on a management path is the router's 405", func(t *testing.T) {
		s := newSvc(t)
		r := s.do(http.MethodPost, "/openrouter/keys/abc", "", opts{})
		assertStatus(t, r, 405)
		assertEq(t, "Allow", r.Header.Get("Allow"), "GET")
	})

	t.Run("501 when management is disabled, string-valued error", func(t *testing.T) {
		s := newSvc(t, func(d *Deps) { d.Enabled = false })
		r := s.get("/openrouter/keys/abc")
		assertStatus(t, r, 501)
		assertEq(t, "body", r.Body, `{"error":"OpenRouter management not enabled. Set OPENROUTER_MANAGEMENT_ENABLED=yes and configure OPENROUTER_MANAGEMENT_KEY"}`)
		if n := len(s.prov.Requests()); n != 0 {
			t.Fatalf("upstream called %d times while disabled", n)
		}
	})

	t.Run("501 when the key is empty at call time", func(t *testing.T) {
		s := newSvc(t)
		s.env.Set("OPENROUTER_MANAGEMENT_KEY", "  \t")
		r := s.get("/openrouter/keys/abc")
		assertStatus(t, r, 501)
		assertEq(t, "body", r.Body, `{"error":"OPENROUTER_MANAGEMENT_KEY not configured"}`)
	})

	t.Run("502 with the exception text when the upstream fails", func(t *testing.T) {
		s := newSvc(t)
		s.prov.srv.Close() // connection refused
		r := s.get("/openrouter/keys/abc")
		assertStatus(t, r, 502)
		if !strings.HasPrefix(r.Body, `{"error":"`) || strings.Contains(r.Body, fakeProvKey) {
			t.Fatalf("502 body = %q", r.Body)
		}
	})

	t.Run("rotate without old_key_hash is 400", func(t *testing.T) {
		s := newSvc(t)
		r := s.post("/openrouter/keys/rotate", `{"new_name":"x"}`)
		assertStatus(t, r, 400)
		assertEq(t, "body", r.Body, `{"error":"old_key_hash is required"}`)
	})

	t.Run("management never goes through the stack's DISABLE_AUTH bypass", func(t *testing.T) {
		// Behind the real OpenRouter stack preset the same answers appear, decided by the stack first.
		s := newSvc(t)
		stack := httpx.OpenRouterStack(httpx.OpenRouterConfig{
			Settings: httpx.OpenRouterSettings{DisableAuth: true, RequireAuth: false},
			Env:      s.env.Get,
			Recover:  httpx.RecoverOptions{},
			RecordError: func(status int) {
				s.mu.Lock()
				s.statuses = append(s.statuses, status)
				s.mu.Unlock()
			},
		})
		h := stack.Wrap(s.router)
		r := doOn(h, http.MethodGet, "/openrouter/keys/abc", "", opts{peer: remotePeer})
		assertStatus(t, r, 403)
		assertEq(t, "stack 403", r.Body, body403)
		r = doOn(h, http.MethodGet, "/openrouter/keys/abc", "", opts{hdr: http.Header{}})
		assertStatus(t, r, 401)
		assertEq(t, "stack 401", r.Body, body401)
		r = doOn(h, http.MethodGet, "/openrouter/keys/abc", "", opts{})
		assertStatus(t, r, 200)
		// the stack rejected twice: each rejection is counted once, not again by the mounted guard
		if got := s.Errors(); len(got) != 2 || got[0] != 403 || got[1] != 401 {
			t.Fatalf("error metric = %v, want [403 401]", got)
		}
	})
}

// TestC_CONTRACT_030_management_api_isolation covers CONTRACT-030: never public, never DISABLE_AUTH, 403 for
// non-loopback, 503 'Server auth not configured' even when REQUIRE_AUTH=false, 401 + WWW-Authenticate, and the
// inference token is not accepted when a distinct management token is configured.
func TestC_CONTRACT_030_management_api_isolation(t *testing.T) {
	env := newEnv(
		"BEARER_TOKEN", "inference-token",
		"OPENROUTER_MANAGEMENT_TOKEN", fakeMgmtTok,
		"OPENROUTER_MANAGEMENT_KEY", fakeProvKey,
		"DISABLE_AUTH", "true", "REQUIRE_AUTH", "false",
	)
	s := newSvcWithEnv(t, env)
	routes := [][2]string{
		{http.MethodPost, "/openrouter/keys/list"}, {http.MethodPost, "/openrouter/keys/create"}, {http.MethodPost, "/openrouter/keys/rotate"},
		{http.MethodGet, "/openrouter/keys/h"}, {http.MethodGet, "/openrouter/keys/usage"},
		{http.MethodPatch, "/openrouter/keys/h"}, {http.MethodDelete, "/openrouter/keys/h"},
	}
	for _, rt := range routes {
		r := s.do(rt[0], rt[1], "", opts{peer: remotePeer, hdr: bearer(fakeMgmtTok)})
		if r.Status != 403 || r.Body != body403 {
			t.Fatalf("%s %s remote = %d %q", rt[0], rt[1], r.Status, r.Body)
		}
		r = s.do(rt[0], rt[1], "", opts{hdr: http.Header{}})
		if r.Status != 401 || r.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("%s %s no credentials = %d (DISABLE_AUTH must not open management)", rt[0], rt[1], r.Status)
		}
		r = s.do(rt[0], rt[1], "", opts{hdr: bearer("inference-token")})
		if r.Status != 401 {
			t.Fatalf("%s %s inference token = %d, want 401", rt[0], rt[1], r.Status)
		}
	}
	if n := len(s.prov.Requests()); n != 0 {
		t.Fatalf("upstream called %d times for rejected management requests", n)
	}

	env.Unset("OPENROUTER_MANAGEMENT_TOKEN")
	env.Unset("BEARER_TOKEN")
	r := s.get("/openrouter/keys/h")
	if r.Status != 503 || r.Body != body503 {
		t.Fatalf("no token configured = %d %q, want 503 %q (REQUIRE_AUTH=false must not open management)", r.Status, r.Body, body503)
	}
	env.Set("MANAGEMENT_TOKEN", "generic")
	if r := s.do(http.MethodGet, "/openrouter/keys/h", "", opts{hdr: bearer("generic")}); r.Status != 200 {
		t.Fatalf("MANAGEMENT_TOKEN fallback = %d", r.Status)
	}
}
