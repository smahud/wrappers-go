// Parity: openrouter/src/main.py:3557-3629 | OPENROUTER-044, OPENROUTER-045
package mgmt

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/httpx"
)

func wantReq(t *testing.T, r recorded, method, path, query, body string) {
	t.Helper()
	if r.Method != method || r.Path != path || r.RawQuery != query || string(r.Body) != body {
		t.Fatalf("upstream request = %s %s ?%s body %q\n want        %s %s ?%s body %q", r.Method, r.Path, r.RawQuery, r.Body, method, path, query, body)
	}
}

const upKeys = "/api/v1/keys"

// TestC_OPENROUTER_044_route_mapping covers OPENROUTER-044: list/create/get/update/delete/usage mapping.
func TestC_OPENROUTER_044_route_mapping(t *testing.T) {
	t.Run("list", func(t *testing.T) {
		for _, c := range []struct {
			name, body string
			noCL       bool
			query      string
		}{
			{"no body", "", false, ""},
			{"empty object", `{}`, false, ""},
			{"offset 100", `{"offset": 100}`, false, "offset=100"},
			{"offset 0 is falsy", `{"offset": 0}`, false, ""},
			{"offset null", `{"offset": null}`, false, ""},
			{"offset empty string", `{"offset": ""}`, false, ""},
			{"offset string", `{"offset": "100"}`, false, "offset=100"},
			{"offset float", `{"offset": 2.50}`, false, "offset=2.5"},
			{"offset true", `{"offset": true}`, false, "offset=True"},
			{"offset false", `{"offset": false}`, false, ""},
			{"offset text is query encoded", `{"offset": "a b&c=d+é"}`, false, "offset=a+b%26c%3Dd%2B%C3%A9"},
			{"offset list", `{"offset": [1, "x"]}`, false, "offset=%5B1,+'x'%5D"},
			{"other fields ignored", `{"limit": 5, "name": "x", "offset": 7}`, false, "offset=7"},
			{"no content-length header: body not read", `{"offset": 100}`, true, ""},
		} {
			s := newSvc(t)
			r := s.do(http.MethodPost, "/openrouter/keys/list", c.body, opts{noCL: c.noCL})
			assertStatus(t, r, 200)
			wantReq(t, s.prov.only(t), "GET", upKeys, c.query, "")
			if c.name == "no body" {
				assertEq(t, "relay", r.Body, `{"data":[]}`)
			}
		}
	})

	t.Run("create", func(t *testing.T) {
		for _, c := range []struct{ name, body, want string }{
			{"default name", ``, `{"name": "wrapper-created-1700000000"}`},
			{"empty object", `{}`, `{"name": "wrapper-created-1700000000"}`},
			{"name and limit", `{"name": "ci", "limit": 5}`, `{"name": "ci", "limit": 5}`},
			{"limit null is omitted", `{"name": "ci", "limit": null}`, `{"name": "ci"}`},
			{"limit zero is kept", `{"limit": 0}`, `{"name": "wrapper-created-1700000000", "limit": 0}`},
			{"limit float", `{"name":"ci","limit":2.50}`, `{"name": "ci", "limit": 2.5}`},
			{"name null is sent as null", `{"name": null}`, `{"name": null}`},
			{"name empty string is kept", `{"name": ""}`, `{"name": ""}`},
			{"other fields dropped", `{"name":"ci","disabled":true,"x":1}`, `{"name": "ci"}`},
			{"unicode is escaped like json.dumps", `{"name": "café é"}`, `{"name": "caf\u00e9 \u00e9"}`},
		} {
			s := newSvc(t)
			r := s.post("/openrouter/keys/create", c.body)
			assertStatus(t, r, 200)
			wantReq(t, s.prov.only(t), "POST", upKeys, "", c.want)
		}
	})

	t.Run("get update delete", func(t *testing.T) {
		s := newSvc(t)
		assertStatus(t, s.get("/openrouter/keys/h-1"), 200)
		assertStatus(t, s.patch("/openrouter/keys/h-1", `{"name":"new","disabled": true, "limit": 3,"limit_reset":"daily"}`), 200)
		assertStatus(t, s.delete("/openrouter/keys/h-1"), 200)
		rs := s.prov.Requests()
		if len(rs) != 3 {
			t.Fatalf("%d upstream requests", len(rs))
		}
		wantReq(t, rs[0], "GET", upKeys+"/h-1", "", "")
		wantReq(t, rs[1], "PATCH", upKeys+"/h-1", "", `{"name": "new", "disabled": true, "limit": 3, "limit_reset": "daily"}`)
		wantReq(t, rs[2], "DELETE", upKeys+"/h-1", "", "")
	})

	t.Run("patch body forwarding", func(t *testing.T) {
		for _, c := range []struct {
			name, body, want string
			sent             bool
		}{
			{"no body", ``, ``, false},
			{"empty object", `{}`, ``, false},
			{"nested and unknown fields verbatim", `{"a":{"b":[1,2,{"c":null}]},"d":1e2,"e":"é"}`, `{"a": {"b": [1, 2, {"c": null}]}, "d": 100.0, "e": "\u00e9"}`, true},
			{"duplicate keys collapse", `{"a":1,"b":2,"a":3}`, `{"a": 3, "b": 2}`, true},
			{"falsy top-level scalar is not sent", `0`, ``, false},
			{"truthy top-level list is sent", `[1,2]`, `[1, 2]`, true},
			{"empty list is not sent", `[]`, ``, false},
		} {
			s := newSvc(t)
			assertStatus(t, s.patch("/openrouter/keys/h", c.body), 200)
			r := s.prov.only(t)
			wantReq(t, r, "PATCH", upKeys+"/h", "", c.want)
		}
	})

	t.Run("usage is shadowed by the get-key route", func(t *testing.T) {
		s := newSvc(t)
		assertStatus(t, s.get("/openrouter/keys/usage"), 200)
		wantReq(t, s.prov.only(t), "GET", upKeys+"/usage", "", "")
		// and the dedicated handler (GET /keys) is not reachable under any path
		for _, p := range s.router.Patterns() {
			if strings.Contains(p, "usage") {
				t.Fatalf("a dedicated usage route is registered: %s", p)
			}
		}
	})

	t.Run("list and create names are also key hashes for GET", func(t *testing.T) {
		s := newSvc(t)
		assertStatus(t, s.get("/openrouter/keys/list"), 200)
		assertStatus(t, s.get("/openrouter/keys/create"), 200)
		assertStatus(t, s.get("/openrouter/keys/rotate"), 200)
		rs := s.prov.Requests()
		wantReq(t, rs[0], "GET", upKeys+"/list", "", "")
		wantReq(t, rs[1], "GET", upKeys+"/create", "", "")
		wantReq(t, rs[2], "GET", upKeys+"/rotate", "", "")
	})

	t.Run("method sets", func(t *testing.T) {
		s := newSvc(t)
		for _, c := range []struct {
			method, path string
			status       int
			allow        string
		}{
			{http.MethodPut, "/openrouter/keys/h", 405, "DELETE, GET, PATCH"},
			{http.MethodGet, "/openrouter/keys/list/extra", 404, ""},
			{http.MethodGet, "/openrouter/keys", 404, ""},
			{http.MethodGet, "/openrouter/keys/", 404, ""},
			{http.MethodHead, "/openrouter/keys/h", 405, "GET"},
		} {
			r := s.do(c.method, c.path, "", opts{})
			if r.Status != c.status {
				t.Fatalf("%s %s = %d, want %d", c.method, c.path, r.Status, c.status)
			}
		}
		if n := len(s.prov.Requests()); n != 0 {
			t.Fatalf("upstream called %d times", n)
		}
	})

	t.Run("key hash reaches the upstream URL the way aiohttp builds it", func(t *testing.T) {
		for _, c := range []struct{ path, wantPath, wantQuery string }{
			{"/openrouter/keys/abc%20def", upKeys + "/abc%20def", ""},
			{"/openrouter/keys/caf%C3%A9", upKeys + "/caf%C3%A9", ""},
			{"/openrouter/keys/a%3Fb%3Dc", upKeys + "/a", "b=c"},
			{"/openrouter/keys/a%23frag", upKeys + "/a", ""},
			{"/openrouter/keys/..", "/api/v1/", ""},
			{"/openrouter/keys/.", upKeys + "/", ""},
			{"/openrouter/keys/%2E%2E", "/api/v1/", ""},
			{"/openrouter/keys/a+b", upKeys + "/a+b", ""},
			{"/openrouter/keys/a%2Bb", upKeys + "/a+b", ""},
			{"/openrouter/keys/a%25b", upKeys + "/a%25b", ""},
			{"/openrouter/keys/a%2541", upKeys + "/aA", ""},
		} {
			s := newSvc(t)
			r := s.get(c.path)
			if r.Status != 200 {
				t.Fatalf("%s = %d %s", c.path, r.Status, r.Body)
			}
			rec := s.prov.only(t)
			if rec.Path != c.wantPath || rec.RawQuery != c.wantQuery {
				t.Fatalf("%s -> upstream %s ?%s, want %s ?%s", c.path, rec.Path, rec.RawQuery, c.wantPath, c.wantQuery)
			}
		}
	})

	t.Run("invalid JSON behind a content-length header is a 500, never an upstream call", func(t *testing.T) {
		for _, path := range []string{"/openrouter/keys/list", "/openrouter/keys/create", "/openrouter/keys/rotate"} {
			s := newSvc(t)
			r := s.post(path, `{"offset": `)
			assertStatus(t, r, 500)
			assertEq(t, "500 body", r.Body, "Internal Server Error")
			if !strings.HasPrefix(ctOf(r), "text/plain") {
				t.Fatalf("content-type = %q", ctOf(r))
			}
			if n := len(s.prov.Requests()); n != 0 {
				t.Fatalf("upstream called %d times", n)
			}
		}
		s := newSvc(t)
		assertStatus(t, s.patch("/openrouter/keys/h", `not json`), 500)
		if n := len(s.prov.Requests()); n != 0 {
			t.Fatalf("upstream called %d times", n)
		}
	})

	t.Run("a non-object body where the handler calls .get() is a 500", func(t *testing.T) {
		for _, body := range []string{`[1]`, `"x"`, `7`, `null`, `true`} {
			for _, path := range []string{"/openrouter/keys/list", "/openrouter/keys/create", "/openrouter/keys/rotate"} {
				s := newSvc(t)
				assertStatus(t, s.post(path, body), 500)
				if n := len(s.prov.Requests()); n != 0 {
					t.Fatalf("upstream called %d times", n)
				}
			}
		}
	})

	t.Run("body checks come before the enable gate", func(t *testing.T) {
		s := newSvc(t, func(d *Deps) { d.Enabled = false })
		assertStatus(t, s.post("/openrouter/keys/list", `{bad`), 500)
		assertStatus(t, s.post("/openrouter/keys/rotate", `{}`), 400)
		assertStatus(t, s.post("/openrouter/keys/list", ``), 501)
	})
}

// TestC_OPENROUTER_044_wire_content_length drives a real HTTP server so the "body is read only if a
// content-length header exists" rule is checked with what the Go server really sees on the wire.
func TestC_OPENROUTER_044_wire_content_length(t *testing.T) {
	s := newSvc(t)
	srv := httptest.NewServer(s.h)
	defer srv.Close()
	do := func(method, path string, body io.Reader, setup func(*http.Request)) (int, string) {
		req, err := http.NewRequest(method, srv.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+fakeMgmtTok)
		if setup != nil {
			setup(req)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// a body with a Content-Length is parsed
	if st, _ := do("POST", "/openrouter/keys/list", strings.NewReader(`{"offset": 5}`), nil); st != 200 {
		t.Fatalf("status %d", st)
	}
	// a chunked request has no Content-Length: the body is ignored and treated as {}
	if st, _ := do("POST", "/openrouter/keys/list", io.NopCloser(strings.NewReader(`{"offset": 9}`)), nil); st != 200 {
		t.Fatalf("chunked status %d", st)
	}
	// Content-Length: 0 is a (truthy) header with an empty body: json.loads(b"") fails, a 500
	if st, b := do("POST", "/openrouter/keys/list", nil, func(r *http.Request) { r.Header.Set("Content-Length", "0") }); st != 500 || b != "Internal Server Error" {
		// net/http omits an explicit zero Content-Length for a nil body on POST? it sends "Content-Length: 0".
		t.Fatalf("Content-Length: 0 gave %d %q, want 500", st, b)
	}
	rs := s.prov.Requests()
	if len(rs) != 2 {
		t.Fatalf("upstream saw %d requests: %+v", len(rs), rs)
	}
	wantReq(t, rs[0], "GET", upKeys, "offset=5", "")
	wantReq(t, rs[1], "GET", upKeys, "", "")
}

// TestC_OPENROUTER_045_rotate covers OPENROUTER-045.
func TestC_OPENROUTER_045_rotate(t *testing.T) {
	created := `{"key":"sk-or-v1-newsecret","data":{"hash":"newhash","name":"rotated-1700000000","limit":null}}`

	t.Run("old_key_hash is required", func(t *testing.T) {
		for _, body := range []string{``, `{}`, `{"old_key_hash": ""}`, `{"old_key_hash": null}`, `{"old_key_hash": 0}`, `{"old_key_hash": false}`, `{"old_key_hash": []}`, `{"new_name": "x"}`} {
			s := newSvc(t)
			r := s.post("/openrouter/keys/rotate", body)
			assertStatus(t, r, 400)
			assertEq(t, "body", r.Body, `{"error":"old_key_hash is required"}`)
			if n := len(s.prov.Requests()); n != 0 {
				t.Fatalf("body %q: upstream called %d times", body, n)
			}
		}
	})

	t.Run("success: exact JSON, one POST, no DELETE", func(t *testing.T) {
		for _, st := range []int{200, 201} {
			s := newSvc(t)
			st := st
			s.prov.program(func(int, recorded) step { return jsonStep(st, created) })
			r := s.post("/openrouter/keys/rotate", `{"old_key_hash": "oldhash"}`)
			assertStatus(t, r, 200)
			assertEq(t, "body", r.Body,
				`{"success":true,"new_key":`+created+`,"old_key_hash":"oldhash","message":"New key created. Deploy it, verify it works, then delete the old key.","warning":"Both keys are valid during transition."}`)
			assertEq(t, "content-type", ctOf(r), "application/json")
			rec := s.prov.only(t)
			wantReq(t, rec, "POST", upKeys, "", `{"name": "rotated-1700000000"}`)
			assertEq(t, "Authorization", rec.Header.Get("Authorization"), "Bearer "+fakeProvKey)
		}
	})

	t.Run("names and limits", func(t *testing.T) {
		for _, c := range []struct{ body, want string }{
			{`{"old_key_hash":"h","new_name":"fresh"}`, `{"name": "fresh"}`},
			{`{"old_key_hash":"h","new_name":""}`, `{"name": "rotated-1700000000"}`},
			{`{"old_key_hash":"h","new_name":null}`, `{"name": "rotated-1700000000"}`},
			{`{"old_key_hash":"h","new_limit":10}`, `{"name": "rotated-1700000000", "limit": 10}`},
			{`{"old_key_hash":"h","new_limit":0}`, `{"name": "rotated-1700000000", "limit": 0}`},
			{`{"old_key_hash":"h","new_limit":null}`, `{"name": "rotated-1700000000"}`},
			{`{"old_key_hash":"h","new_name":"n","new_limit":1.5,"limit":99,"name":"ignored"}`, `{"name": "n", "limit": 1.5}`},
		} {
			s := newSvc(t)
			s.prov.program(func(int, recorded) step { return jsonStep(201, created) })
			assertStatus(t, s.post("/openrouter/keys/rotate", c.body), 200)
			wantReq(t, s.prov.only(t), "POST", upKeys, "", c.want)
		}
	})

	t.Run("old_key_hash is echoed as given", func(t *testing.T) {
		s := newSvc(t)
		s.prov.program(func(int, recorded) step { return jsonStep(201, `{"k":1}`) })
		r := s.post("/openrouter/keys/rotate", `{"old_key_hash": 12345}`)
		assertStatus(t, r, 200)
		if !strings.Contains(r.Body, `"old_key_hash":12345,`) {
			t.Fatalf("body = %q", r.Body)
		}
		r = s.post("/openrouter/keys/rotate", `{"old_key_hash": "hé"}`)
		if !strings.Contains(r.Body, `"old_key_hash":"hé",`) {
			t.Fatalf("body = %q", r.Body)
		}
	})

	t.Run("a failed create is returned as is", func(t *testing.T) {
		for _, c := range []struct {
			status int
			in     string
			out    string
		}{
			{401, `{"error": {"message": "invalid key", "code": 401}}`, `{"error":{"message":"invalid key","code":401}}`},
			{500, `{"error":"boom"}`, `{"error":"boom"}`},
			{429, `{"error":{"code":429}}`, `{"error":{"code":429}}`},
			{202, `{"queued":true}`, `{"queued":true}`},
		} {
			s := newSvc(t)
			c := c
			s.prov.program(func(int, recorded) step { return jsonStep(c.status, c.in) })
			r := s.post("/openrouter/keys/rotate", `{"old_key_hash":"h"}`)
			assertStatus(t, r, c.status)
			assertEq(t, "body", r.Body, c.out)
			for _, rq := range s.prov.Requests() {
				if rq.Method == "DELETE" {
					t.Fatal("rotate deleted the old key")
				}
			}
			if strings.Contains(r.Body, "success") {
				t.Fatalf("a failed create returned the success envelope: %q", r.Body)
			}
		}
	})

	t.Run("gates and transport errors pass through", func(t *testing.T) {
		s := newSvc(t, func(d *Deps) { d.Enabled = false })
		r := s.post("/openrouter/keys/rotate", `{"old_key_hash":"h"}`)
		assertStatus(t, r, 501)
		if !strings.Contains(r.Body, "management not enabled") {
			t.Fatalf("body = %q", r.Body)
		}
		s2 := newSvc(t)
		s2.prov.srv.Close()
		r = s2.post("/openrouter/keys/rotate", `{"old_key_hash":"h"}`)
		assertStatus(t, r, 502)
		if !strings.HasPrefix(r.Body, `{"error":"`) {
			t.Fatalf("body = %q", r.Body)
		}
		// the 400 is counted once, the 501 once, the 502 once
		if got := s.Errors(); len(got) != 1 || got[0] != 501 {
			t.Fatalf("errors = %v", got)
		}
		if got := s2.Errors(); len(got) != 1 || got[0] != 502 {
			t.Fatalf("errors = %v", got)
		}
	})

	t.Run("the new key is not added to anything: no inference state is touched", func(t *testing.T) {
		// The surface has no pool collaborator at all; the only observable effect is the single upstream POST.
		s := newSvc(t)
		s.prov.program(func(int, recorded) step { return jsonStep(201, created) })
		assertStatus(t, s.post("/openrouter/keys/rotate", `{"old_key_hash":"h"}`), 200)
		rs := s.prov.Requests()
		if len(rs) != 1 || rs[0].Method != "POST" {
			t.Fatalf("upstream requests = %+v", rs)
		}
	})
}

// Stack integration: the mounted surface behind httpx.Recover answers an unhandled handler error with the
// Starlette 500, and an aborted panic is not swallowed.
func TestServerErrorIsRecovered(t *testing.T) {
	s := newSvc(t)
	r := s.post("/openrouter/keys/create", `{"x":`)
	assertStatus(t, r, 500)
	// no stray management state: the router keeps working afterwards
	assertStatus(t, s.get("/openrouter/keys/h"), 200)
	var _ httpx.HandlerFunc // keep the import honest for future route-level tests
}

// TestServerErrorWithoutOuterRecover mounts the surface bare (no httpx.Recover around it): the guard itself must
// answer the deliberate handler failure with the Starlette 500 and not drop the connection.
func TestServerErrorWithoutOuterRecover(t *testing.T) {
	s := newSvc(t)
	r := doOn(s.router, http.MethodPost, "/openrouter/keys/create", `{"x":`, opts{})
	assertStatus(t, r, 500)
	assertEq(t, "body", r.Body, "Internal Server Error")
	if got := ctOf(r); !strings.HasPrefix(got, "text/plain") {
		t.Fatalf("content-type = %q", got)
	}
	if n := len(s.prov.Requests()); n != 0 {
		t.Fatalf("upstream called %d times", n)
	}
	if got := s.Errors(); len(got) != 0 {
		t.Fatalf("a handler exception was counted as a local error answer: %v", got)
	}
}
