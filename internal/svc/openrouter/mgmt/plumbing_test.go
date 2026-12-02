// Parity: openrouter/src/main.py:3511-3554,562-576 | OPENROUTER-043
package mgmt

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestC_OPENROUTER_043_provisioning_plumbing covers OPENROUTER-043: hard-coded base, credentials, headers, the
// enable/key gates, relay of status and JSON, and the 502 text for every failure of the call.
func TestC_OPENROUTER_043_provisioning_plumbing(t *testing.T) {
	t.Run("hard-coded base ignores OPENROUTER_BASE_URL", func(t *testing.T) {
		var seen []string
		cl := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			seen = append(seen, r.Method+" "+r.URL.String())
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"ok":true}`)), Request: r}, nil
		})}
		env := newEnv("OPENROUTER_MANAGEMENT_TOKEN", fakeMgmtTok, "OPENROUTER_MANAGEMENT_KEY", fakeProvKey,
			"OPENROUTER_BASE_URL", "http://127.0.0.1:1/other/v1")
		s := newSvcWithEnv(t, env, func(d *Deps) { d.BaseURL = ""; d.Client = cl })
		assertStatus(t, s.post("/openrouter/keys/list", ""), 200)
		assertStatus(t, s.get("/openrouter/keys/abc123"), 200)
		want := []string{"GET https://openrouter.ai/api/v1/keys", "GET https://openrouter.ai/api/v1/keys/abc123"}
		if strings.Join(seen, "|") != strings.Join(want, "|") {
			t.Fatalf("upstream URLs = %v, want %v", seen, want)
		}
		for _, n := range env.Read() {
			if n == "OPENROUTER_BASE_URL" {
				t.Fatal("OPENROUTER_BASE_URL was consulted by the management surface")
			}
		}
		if ProvisioningBase != "https://openrouter.ai/api/v1/keys" {
			t.Fatalf("ProvisioningBase = %q", ProvisioningBase)
		}
	})

	t.Run("credentials and headers", func(t *testing.T) {
		s := newSvc(t)
		s.env.Set("OPENROUTER_MANAGEMENT_KEY", "  \t"+fakeProvKey+" \n")
		assertStatus(t, s.get("/openrouter/keys/h1"), 200)
		r := s.prov.only(t)
		assertEq(t, "Authorization", r.Header.Get("Authorization"), "Bearer "+fakeProvKey)
		assertEq(t, "Content-Type", r.Header.Get("Content-Type"), "application/json")
		// the client's own credential is never forwarded
		if strings.Contains(strings.Join(r.Header.Values("Authorization"), ","), fakeMgmtTok) {
			t.Fatal("the management token leaked to the provisioning API")
		}
		if r.Header.Get("X-Api-Key") != "" {
			t.Fatal("x-api-key forwarded")
		}
	})

	t.Run("the key is re-read on every call", func(t *testing.T) {
		s := newSvc(t)
		s.get("/openrouter/keys/a")
		s.env.Set("OPENROUTER_MANAGEMENT_KEY", "second-key")
		s.get("/openrouter/keys/b")
		rs := s.prov.Requests()
		if len(rs) != 2 || rs[0].Header.Get("Authorization") != "Bearer "+fakeProvKey || rs[1].Header.Get("Authorization") != "Bearer second-key" {
			t.Fatalf("authorization per call = %+v", rs)
		}
	})

	t.Run("inference environment is not the provisioning credential", func(t *testing.T) {
		env := newEnv("OPENROUTER_MANAGEMENT_TOKEN", fakeMgmtTok, "BEARER_TOKEN", "inference-token",
			"OPENROUTER_API_KEY", "inference-key", "OPENROUTER_API_KEY_1", "inference-key-1")
		s := newSvcWithEnv(t, env)
		// no OPENROUTER_MANAGEMENT_KEY: 501, and none of the inference secrets goes upstream
		r := s.get("/openrouter/keys/h")
		assertStatus(t, r, 501)
		assertEq(t, "body", r.Body, `{"error":"OPENROUTER_MANAGEMENT_KEY not configured"}`)
		if n := len(s.prov.Requests()); n != 0 {
			t.Fatalf("upstream called %d times without a management key", n)
		}
	})

	t.Run("gate order: disabled wins over missing key", func(t *testing.T) {
		s := newSvc(t, func(d *Deps) { d.Enabled = false })
		s.env.Unset("OPENROUTER_MANAGEMENT_KEY")
		r := s.get("/openrouter/keys/h")
		assertStatus(t, r, 501)
		if !strings.Contains(r.Body, "management not enabled") {
			t.Fatalf("body = %q", r.Body)
		}
	})

	t.Run("upstream status and JSON are relayed (compact, UTF-8)", func(t *testing.T) {
		s := newSvc(t)
		for _, c := range []struct {
			status int
			in     string
			want   string
		}{
			{200, `{"data": [{"hash": "h", "name": "café", "limit": 1.0, "n": 2}]}`, `{"data":[{"hash":"h","name":"café","limit":1.0,"n":2}]}`},
			{404, `{"error": {"message": "No such key", "code": 404}}`, `{"error":{"message":"No such key","code":404}}`},
			{401, `{"error":"bad"}`, `{"error":"bad"}`},
			{500, `[1, 2 , 3]`, `[1,2,3]`},
			{200, `"text"`, `"text"`},
			{201, "  \n{\"a\":1}\t ", `{"a":1}`},
		} {
			c := c
			s.prov.program(func(int, recorded) step { return jsonStep(c.status, c.in) })
			r := s.get("/openrouter/keys/h")
			assertStatus(t, r, c.status)
			assertEq(t, "body", r.Body, c.want)
			assertEq(t, "content-type", ctOf(r), "application/json")
		}
	})

	t.Run("an empty JSON body is null, a 204 has no body", func(t *testing.T) {
		s := newSvc(t)
		s.prov.program(func(int, recorded) step { return jsonStep(200, "   ") })
		r := s.get("/openrouter/keys/h")
		assertStatus(t, r, 200)
		assertEq(t, "body", r.Body, "null")
		s.prov.program(func(int, recorded) step { return jsonStep(204, "") })
		r = s.delete("/openrouter/keys/h")
		assertStatus(t, r, 204)
		assertEq(t, "body", r.Body, "")
	})

	t.Run("non-JSON upstream is a 502 with the aiohttp ContentTypeError text", func(t *testing.T) {
		s := newSvc(t)
		s.prov.program(func(int, recorded) step {
			return step{Status: 200, ContentType: "text/html; charset=UTF-8", Body: []byte("<html>blocked</html>")}
		})
		r := s.get("/openrouter/keys/h")
		assertStatus(t, r, 502)
		assertEq(t, "body", r.Body,
			`{"error":"200, message='Attempt to decode JSON with unexpected mimetype: text/html; charset=utf-8', url='`+s.prov.base()+`/h'"}`)

		s.prov.program(func(int, recorded) step { return step{Status: 503, Body: []byte("down")} })
		r = s.get("/openrouter/keys/h")
		assertStatus(t, r, 502)
		assertEq(t, "no content type", r.Body,
			`{"error":"503, message='Attempt to decode JSON with unexpected mimetype: ', url='`+s.prov.base()+`/h'"}`)
	})

	t.Run("malformed JSON upstream is a 502 with the JSONDecodeError text", func(t *testing.T) {
		s := newSvc(t)
		for _, c := range []struct{ in, msg string }{
			{`<oops>`, "Expecting value: line 1 column 1 (char 0)"},
			{`{"a": 1,}`, "Expecting property name enclosed in double quotes: line 1 column 9 (char 8)"},
			{`{"a":1} x`, "Extra data: line 1 column 9 (char 8)"},
		} {
			c := c
			s.prov.program(func(int, recorded) step { return jsonStep(200, c.in) })
			r := s.get("/openrouter/keys/h")
			assertStatus(t, r, 502)
			assertEq(t, "body", r.Body, `{"error":"`+c.msg+`"}`)
		}
		// NaN cannot be rendered by the Starlette JSON encoder
		s.prov.program(func(int, recorded) step { return jsonStep(200, `{"a": NaN}`) })
		r := s.get("/openrouter/keys/h")
		assertStatus(t, r, 502)
		assertEq(t, "NaN", r.Body, `{"error":"Out of range float values are not JSON compliant"}`)
	})

	t.Run("a UTF-8 BOM in the answer is a JSON error, as for a decoded str", func(t *testing.T) {
		s := newSvc(t)
		s.prov.program(func(int, recorded) step { return jsonStep(200, "\xef\xbb\xbf{\"a\":1}") })
		r := s.get("/openrouter/keys/h")
		assertStatus(t, r, 502)
		assertEq(t, "body", r.Body, `{"error":"Unexpected UTF-8 BOM (decode using utf-8-sig): line 1 column 1 (char 0)"}`)
	})

	t.Run("charsets", func(t *testing.T) {
		s := newSvc(t)
		s.prov.program(func(int, recorded) step {
			return step{Status: 200, ContentType: "application/json; charset=latin-1", Body: []byte("{\"n\":\"caf\xe9\"}")}
		})
		r := s.get("/openrouter/keys/h")
		assertStatus(t, r, 200)
		assertEq(t, "latin-1", r.Body, `{"n":"café"}`)
		s.prov.program(func(int, recorded) step {
			return step{Status: 200, ContentType: "application/json; charset=ascii", Body: []byte("{\"n\":\"caf\xe9\"}")}
		})
		r = s.get("/openrouter/keys/h")
		assertStatus(t, r, 502)
		assertEq(t, "ascii", r.Body, `{"error":"'ascii' codec can't decode byte 0xe9 in position 9: ordinal not in range(128)"}`)
		s.prov.program(func(int, recorded) step { return jsonStep(200, "{\"n\":\"caf\xe9\"}") })
		r = s.get("/openrouter/keys/h")
		assertStatus(t, r, 502)
		if !strings.Contains(r.Body, "codec can't decode byte 0xe9") {
			t.Fatalf("invalid UTF-8 body = %q", r.Body)
		}
	})

	t.Run("JSON content types", func(t *testing.T) {
		s := newSvc(t)
		for ct, ok := range map[string]bool{
			"application/json": true, "Application/JSON; charset=utf-8": true, "application/vnd.api+json": true,
			"application/problem+json": true, "text/json": false, "application/jsonx": true, "text/plain": false,
		} {
			ct, ok := ct, ok
			s.prov.program(func(int, recorded) step { return step{Status: 200, ContentType: ct, Body: []byte(`{}`)} })
			r := s.get("/openrouter/keys/h")
			if ok && r.Status != 200 || !ok && r.Status != 502 {
				t.Fatalf("content type %q gave %d", ct, r.Status)
			}
		}
	})

	t.Run("transport failures are 502 with a bare string error and never leak the key", func(t *testing.T) {
		s := newSvc(t)
		s.prov.srv.CloseClientConnections()
		s.prov.srv.Close()
		r := s.post("/openrouter/keys/list", "")
		assertStatus(t, r, 502)
		if !strings.HasPrefix(r.Body, `{"error":"`) || strings.Contains(r.Body, fakeProvKey) || strings.Contains(r.Body, fakeMgmtTok) {
			t.Fatalf("body = %q", r.Body)
		}
		if got := s.Errors(); len(got) != 1 || got[0] != 502 {
			t.Fatalf("error metric = %v", got)
		}
	})

	t.Run("an empty JSON object body is not sent", func(t *testing.T) {
		s := newSvc(t)
		assertStatus(t, s.patch("/openrouter/keys/h", `{}`), 200)
		r := s.prov.only(t)
		if len(r.Body) != 0 || r.Method != "PATCH" {
			t.Fatalf("upstream got %s with body %q", r.Method, r.Body)
		}
	})

	t.Run("connection settings come from the environment and a bad value is the int() ValueError", func(t *testing.T) {
		s := newSvc(t, func(d *Deps) { d.Client = nil })
		s.env.Set("MAX_CONNECTIONS", "abc")
		r := s.get("/openrouter/keys/h")
		assertStatus(t, r, 502)
		assertEq(t, "body", r.Body, `{"error":"invalid literal for int() with base 10: 'abc'"}`)
		s.env.Set("MAX_CONNECTIONS", "10")
		s.env.Set("REQUEST_TIMEOUT_SEC", "x1")
		r = s.get("/openrouter/keys/h")
		assertStatus(t, r, 502)
		assertEq(t, "timeout", r.Body, `{"error":"invalid literal for int() with base 10: 'x1'"}`)
		s.env.Set("REQUEST_TIMEOUT_SEC", "20")
		s.env.Set("CONNECT_TIMEOUT_SEC", "5")
		assertStatus(t, s.get("/openrouter/keys/h"), 200)
		// the session is built once: later changes do not apply
		s.env.Set("MAX_CONNECTIONS", "junk")
		assertStatus(t, s.get("/openrouter/keys/h"), 200)
	})
}

// TestC_OPENROUTER_043_enabled_at_boot covers the import-time gate: module importable AND the flag in
// (yes,true,1,y) AND a non-empty key.
func TestC_OPENROUTER_043_enabled_at_boot(t *testing.T) {
	cases := []struct {
		module bool
		flag   string
		key    string
		want   bool
	}{
		{true, "yes", "k", true}, {true, "true", "k", true}, {true, "1", "k", true}, {true, "y", "k", true},
		{true, " YES ", " k ", true}, {true, "Y", "k", true},
		{true, "no", "k", false}, {true, "", "k", false}, {true, "on", "k", false}, {true, "0", "k", false},
		{true, "yes", "", false}, {true, "yes", "   ", false},
		{false, "yes", "k", false},
	}
	for _, c := range cases {
		env := newEnv("OPENROUTER_MANAGEMENT_ENABLED", c.flag, "OPENROUTER_MANAGEMENT_KEY", c.key)
		if got := EnabledAtBoot(env.Get, c.module); got != c.want {
			t.Fatalf("EnabledAtBoot(module=%v flag=%q key=%q) = %v, want %v", c.module, c.flag, c.key, got, c.want)
		}
	}
}
