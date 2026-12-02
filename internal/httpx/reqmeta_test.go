// Parity: n/a (contract tests AUTH-037, AUTH-038, STREAMING-002, METRICS-017, DEPLOY-040, CONTRACT-041; code under test carries the Parity headers)
package httpx

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/logx"
)

var (
	uuid4RE   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	msRE      = regexp.MustCompile(`^\d+\.\d{2}ms$`)
	secondsRE = regexp.MustCompile(`^\d+\.\d{3}$`)
)

// metaApp is a minimal stack that advances a fake clock inside the handler so the latency is deterministic.
func metaHandler(style ReqIDStyle, clk *fakeClock, spent time.Duration, log *logx.Logger) http.Handler {
	return ReqMeta(ReqMetaConfig{Style: style, AppTitle: "wrapper-test", Log: log, Now: clk.Now, NewID: func() string { return "11111111-2222-4333-8444-555555555555" }})(
		HandlerFunc(func(w *Writer, r *http.Request) {
			clk.Advance(spent)
			_ = WriteJSON(w, 200, []byte(`{}`), nil)
		}))
}

func TestC_AUTH_037_request_id_and_process_time_headers(t *testing.T) {
	clk := newClock()
	cases := []struct {
		name     string
		style    ReqIDStyle
		incoming http.Header
		wantID   string
		wantTime string
	}{
		{"nvidia generated", ReqIDNvidia, nil, "11111111-2222-4333-8444-555555555555", "12.34ms"},
		{"nvidia echoed", ReqIDNvidia, hdr("x-request-id", "client-id-é"), "client-id-é", "12.34ms"},
		{"nvidia empty header counts as absent", ReqIDNvidia, hdr("x-request-id", ""), "11111111-2222-4333-8444-555555555555", "12.34ms"},
		{"nous literal N/A", ReqIDNous, nil, "N/A", "12.34ms"},
		{"nous echoed verbatim, no validation", ReqIDNous, hdr("x-request-id", strings.Repeat("z", 500)), strings.Repeat("z", 500), "12.34ms"},
		{"nous empty header is kept", ReqIDNous, hdr("x-request-id", ""), "", "12.34ms"},
		{"openrouter generated", ReqIDOpenRouter, nil, "11111111-2222-4333-8444-555555555555", "0.012"},
		{"openrouter empty header is kept", ReqIDOpenRouter, hdr("x-request-id", ""), "", "0.012"},
		{"openrouter echoed", ReqIDOpenRouter, hdr("X-Request-ID", "abc"), "abc", "0.012"},
	}
	for _, c := range cases {
		h := metaHandler(c.style, clk, 12340*time.Microsecond, nil)
		r := serve(h, "GET", "/", c.incoming, nil, loopback)
		if r.Header.Get("X-Request-Id") != c.wantID || r.Header.Get("X-Process-Time") != c.wantTime {
			t.Errorf("%s: id=%q time=%q want %q %q", c.name, r.Header.Get("X-Request-Id"), r.Header.Get("X-Process-Time"), c.wantID, c.wantTime)
		}
	}
	// Default id generator: 36-character hyphenated uuid4 without a "req_" prefix.
	h := ReqMeta(ReqMetaConfig{Style: ReqIDNvidia})(HandlerFunc(echoHandler))
	id := serve(h, "GET", "/", nil, nil, loopback).Header.Get("X-Request-Id")
	if !uuid4RE.MatchString(id) || len(id) != 36 {
		t.Errorf("default id %q", id)
	}
	if id2 := NewUUID4(); id2 == id || !uuid4RE.MatchString(id2) {
		t.Errorf("NewUUID4 %q", id2)
	}
	// Coverage per wrapper: which responses carry the headers.
	big := bytes.Repeat([]byte{'x'}, 1500)
	good := hdr("Authorization", "Bearer tok")
	type probe struct {
		name string
		do   func(h http.Handler) resp
	}
	probes := []probe{
		{"200", func(h http.Handler) resp {
			return serve(h, "POST", "/v1/chat/completions", good, []byte(`{}`), loopback)
		}},
		{"401", func(h http.Handler) resp {
			return serve(h, "POST", "/v1/chat/completions", nil, []byte(`{}`), loopback)
		}},
		{"413", func(h http.Handler) resp { return serve(h, "POST", "/v1/chat/completions", good, big, loopback) }},
		{"guard400", func(h http.Handler) resp {
			return serve(h, "POST", "/v1/chat/completions", good, []byte(`[1]`), loopback)
		}},
		{"preflight", func(h http.Handler) resp {
			return serve(h, "OPTIONS", "/v1/chat/completions", hdr("Origin", "http://localhost", "Access-Control-Request-Method", "POST"), nil, loopback)
		}},
		{"404", func(h http.Handler) resp { return serve(h, "GET", "/v1/models/../nope", good, nil, loopback) }},
	}
	want := map[string]map[string]bool{ // wrapper -> probe -> carries X-Request-ID
		"nvidia":     {"200": true, "401": false, "413": true, "guard400": true, "preflight": true, "404": true},
		"openrouter": {"200": true, "401": false, "413": true, "guard400": true, "preflight": false, "404": true},  // OPTIONS leaves auth before the header code (main.py:939-941)
		"nous":       {"200": true, "401": true, "413": false, "guard400": false, "preflight": false, "404": true}, // CORS sits outside the latency layer
	}
	build := map[string]func() http.Handler{
		"nvidia":     func() http.Handler { return newNvidia(t, "BEARER_TOKEN", "tok").H },
		"openrouter": func() http.Handler { return newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H },
		"nous":       func() http.Handler { return newNous(t, "BEARER_TOKEN", "tok").H },
	}
	for name, mk := range build {
		for _, p := range probes {
			r := p.do(mk())
			if (r.Header.Get("X-Request-Id") != "") != want[name][p.name] {
				t.Errorf("%s %s: X-Request-ID=%q want present=%v (status %d)", name, p.name, r.Header.Get("X-Request-Id"), want[name][p.name], r.Status)
			}
		}
	}
	// OpenRouter OPTIONS never carries the headers: neither a preflight nor a plain OPTIONS that falls through to
	// the router's 405. NVIDIA's latency layer sits inside auth, so both of its OPTIONS variants carry them.
	for _, tc := range []struct {
		name, kind string
		h          http.Header
		status     int
	}{
		{"openrouter", "plain OPTIONS", nil, 405}, {"nvidia", "plain OPTIONS", nil, 405},
		{"openrouter", "preflight", hdr("Origin", "http://localhost", "Access-Control-Request-Method", "POST"), 200},
		{"nvidia", "preflight", hdr("Origin", "http://localhost", "Access-Control-Request-Method", "POST"), 200},
	} {
		r := serve(build[tc.name](), "OPTIONS", "/v1/chat/completions", tc.h, nil, loopback)
		wantMeta := tc.name == "nvidia"
		got := r.Header.Get("X-Request-Id") != "" || r.Header.Get("X-Process-Time") != ""
		both := r.Header.Get("X-Request-Id") != "" && r.Header.Get("X-Process-Time") != ""
		if r.Status != tc.status || (wantMeta && !both) || (!wantMeta && got) {
			t.Errorf("%s %s: status %d (want %d) headers %v, want request id and latency present=%v", tc.name, tc.kind, r.Status, tc.status, r.Header, wantMeta)
		}
	}
	// Format on a real route response per wrapper.
	r := serve(newNvidia(t, "BEARER_TOKEN", "tok").H, "POST", "/v1/chat/completions", good, []byte(`{}`), loopback)
	if !msRE.MatchString(r.Header.Get("X-Process-Time")) {
		t.Errorf("nvidia X-Process-Time %q", r.Header.Get("X-Process-Time"))
	}
	r = serve(newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H, "POST", "/v1/chat/completions", good, []byte(`{}`), loopback)
	if !secondsRE.MatchString(r.Header.Get("X-Process-Time")) {
		t.Errorf("openrouter x-process-time %q", r.Header.Get("X-Process-Time"))
	}
}

func TestC_STREAMING_002_streaming_responses_get_headers_at_response_start(t *testing.T) {
	// The headers are set when the response STARTS (time to first response, not stream end) and overwrite
	// same-named upstream headers. Real clocks: the stream stays open 150 ms after the first event.
	build := func(style string, a *testApp) http.Handler {
		env := newEnv("BEARER_TOKEN", "tok")
		switch style {
		case "nvidia":
			return NvidiaStack(NvidiaConfig{Env: env.Func()}).Wrap(nvidiaRouter(a))
		case "openrouter":
			return OpenRouterStack(OpenRouterConfig{Settings: defaultOR(), Env: env.Func()}).Wrap(openRouterRouter(a))
		}
		rt := NewRouter()
		rt.Post("/stream", a.streamHandler)
		return NewNousRoutePolicy(NousConfig{Env: env.Func()}).Stack().Wrap(rt)
	}
	for _, style := range []string{"nvidia", "openrouter", "nous"} {
		a := &testApp{Gate: make(chan struct{})}
		srv := listen(t, build(style, a))
		req, _ := http.NewRequest("POST", srv.URL+"/stream", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer tok")
		res, err := http.DefaultClient.Do(req) // returns as soon as the response head arrived
		if err != nil {
			t.Fatal(err)
		}
		id, pt := res.Header.Get("X-Request-Id"), res.Header.Get("X-Process-Time")
		if id == "from-upstream" || id == "" || pt == "from-upstream" || pt == "" {
			t.Errorf("%s: upstream values must be overwritten: id=%q time=%q", style, id, pt)
		}
		time.Sleep(150 * time.Millisecond)
		close(a.Gate)
		if got := readAll(t, res.Body); got != "data: first\n\ndata: last\n\n" {
			t.Errorf("%s: stream body %q", style, got)
		}
		res.Body.Close()
		if style == "openrouter" {
			if !secondsRE.MatchString(pt) || pt >= "0.100" {
				t.Errorf("openrouter latency is the time to response start: %q", pt)
			}
		} else {
			if !msRE.MatchString(pt) {
				t.Errorf("%s latency format %q", style, pt)
			}
			var ms float64
			fmt.Sscanf(pt, "%fms", &ms)
			if ms >= 100 {
				t.Errorf("%s latency must be fixed at response start, got %s", style, pt)
			}
		}
	}
	// An inbound id is echoed on a stream as well.
	a := &testApp{Gate: make(chan struct{})}
	close(a.Gate)
	srv := listen(t, build("nvidia", a))
	req, _ := http.NewRequest("POST", srv.URL+"/stream", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("X-Request-ID", "trace-42")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = readAll(t, res.Body)
	res.Body.Close()
	if res.Header.Get("X-Request-Id") != "trace-42" {
		t.Errorf("echoed id on stream: %q", res.Header.Get("X-Request-Id"))
	}
}

func TestC_METRICS_017_request_id_and_latency_header_formats_and_log_line(t *testing.T) {
	var buf bytes.Buffer
	root := logx.Setup(logx.Config{Stdout: &buf, Label: "wrapper-nvidia"})
	clk := newClock()
	for _, c := range []struct {
		style ReqIDStyle
		id    string
	}{{ReqIDNvidia, "rid-1"}, {ReqIDNous, "rid-1"}} {
		buf.Reset()
		h := ReqMeta(ReqMetaConfig{Style: c.style, AppTitle: "wrapper-x", Log: root.Logger("x"), Now: clk.Now})(HandlerFunc(func(w *Writer, r *http.Request) {
			clk.Advance(12340 * time.Microsecond)
			_ = WriteJSON(w, 201, []byte(`{}`), nil)
		}))
		r := serve(h, "POST", "/v1/chat/completions?secret=1&x=2", hdr("x-request-id", c.id), nil, loopback)
		if r.Header.Get("X-Process-Time") != "12.34ms" || r.Header.Get("X-Request-Id") != "rid-1" {
			t.Errorf("headers %v", r.Header)
		}
		want := "[wrapper-x] request_id=rid-1 method=POST path=/v1/chat/completions latency=12.34ms status=201"
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log line missing %q in %q", want, buf.String())
		}
		if strings.Contains(buf.String(), "secret=1") {
			t.Error("the query string is never logged")
		}
	}
	// OpenRouter logs nothing from this layer.
	buf.Reset()
	h := ReqMeta(ReqMetaConfig{Style: ReqIDOpenRouter, Log: root.Logger("x"), Now: clk.Now})(HandlerFunc(echoHandler))
	serve(h, "GET", "/", nil, nil, loopback)
	if buf.Len() != 0 {
		t.Errorf("openrouter has no request log line: %q", buf.String())
	}
	// A route that writes no body is logged with status 200.
	buf.Reset()
	h = ReqMeta(ReqMetaConfig{Style: ReqIDNvidia, AppTitle: "wrapper-x", Log: root.Logger("x"), Now: clk.Now})(HandlerFunc(func(w *Writer, r *http.Request) { w.Finish() }))
	serve(h, "GET", "/p", nil, nil, loopback)
	if !strings.Contains(buf.String(), "path=/p latency=0.00ms status=200") {
		t.Errorf("default status: %q", buf.String())
	}
}

func TestC_DEPLOY_040_response_headers_x_request_id_x_process_time(t *testing.T) {
	good := hdr("Authorization", "Bearer tok", "x-request-id", "trace-7")
	for name, h := range map[string]http.Handler{
		"nvidia": newNvidia(t, "BEARER_TOKEN", "tok").H, "openrouter": newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H, "nous": newNous(t, "BEARER_TOKEN", "tok").H,
	} {
		r := serve(h, "POST", "/v1/chat/completions", good, []byte(`{}`), loopback)
		if r.Status != 200 || r.Header.Get("X-Request-Id") != "trace-7" || r.Header.Get("X-Process-Time") == "" {
			t.Errorf("%s: %d %v", name, r.Status, r.Header)
		}
	}
	// Absent id: nvidia/openrouter generate a uuid4, nous uses the literal N/A.
	none := hdr("Authorization", "Bearer tok")
	if r := serve(newNvidia(t, "BEARER_TOKEN", "tok").H, "POST", "/v1/chat/completions", none, []byte(`{}`), loopback); !uuid4RE.MatchString(r.Header.Get("X-Request-Id")) {
		t.Errorf("nvidia id %q", r.Header.Get("X-Request-Id"))
	}
	if r := serve(newNous(t, "BEARER_TOKEN", "tok").H, "POST", "/v1/chat/completions", none, []byte(`{}`), loopback); r.Header.Get("X-Request-Id") != "N/A" {
		t.Errorf("nous id %q", r.Header.Get("X-Request-Id"))
	}
	// openrouter CORS exposes the headers and restricts origins to the loopback defaults.
	o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H
	r := serve(o, "GET", "/health", hdr("Origin", "http://localhost"), nil, loopback)
	if r.Header.Get("Access-Control-Expose-Headers") != "x-request-id, x-process-time" || r.Header.Get("Access-Control-Allow-Origin") != "http://localhost" {
		t.Errorf("openrouter CORS exposure: %v", r.Header)
	}
	if r := serve(o, "GET", "/health", hdr("Origin", "http://evil.test"), nil, loopback); r.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("non-loopback origin gets no Allow-Origin")
	}
	// openrouter local errors are counted in the error metric (429 with Retry-After 60).
	app := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
	app.Limiter.rpm = 1
	serve(app.H, "GET", "/health", nil, nil, loopback)
	r = serve(app.H, "GET", "/health", nil, nil, loopback)
	if r.Status != 429 || r.Header.Get("Retry-After") != "60" || len(app.Errors) != 1 || app.Errors[0] != 429 {
		t.Errorf("429 metric: %d %v %v", r.Status, r.Header, app.Errors)
	}
}

func TestC_CONTRACT_041_observability_headers(t *testing.T) {
	clk := newClock()
	for _, c := range []struct {
		style      ReqIDStyle
		hasInbound bool
		wantID     string
		wantTime   string
	}{
		{ReqIDNvidia, false, "11111111-2222-4333-8444-555555555555", "12.34ms"},
		{ReqIDNous, false, "N/A", "12.34ms"},
		{ReqIDOpenRouter, false, "11111111-2222-4333-8444-555555555555", "0.012"},
		{ReqIDNvidia, true, "caller", "12.34ms"},
		{ReqIDNous, true, "caller", "12.34ms"},
		{ReqIDOpenRouter, true, "caller", "0.012"},
	} {
		var in http.Header
		if c.hasInbound {
			in = hdr("x-request-id", "caller")
		}
		r := serve(metaHandler(c.style, clk, 12340*time.Microsecond, nil), "GET", "/", in, nil, loopback)
		if r.Header.Get("X-Request-Id") != c.wantID || r.Header.Get("X-Process-Time") != c.wantTime {
			t.Errorf("style %d inbound=%v: %v", c.style, c.hasInbound, r.Header)
		}
	}
	// nvidia auth/rate-limit rejections lack the headers (auth is outermost); openrouter 401/403/429/503 too;
	// nous route-raised errors carry them.
	if r := post(newNvidia(t, "BEARER_TOKEN", "tok").H, "/v1/chat/completions", nil); r.Header.Get("X-Request-Id") != "" {
		t.Error("nvidia 401 has no request id")
	}
	if r := post(newOpenRouter(t, defaultOR()).H, "/v1/chat/completions", nil); r.Status != 503 || r.Header.Get("X-Request-Id") != "" {
		t.Error("openrouter 503 has no request id")
	}
	if r := post(newNous(t).H, "/v1/chat/completions", nil); r.Status != 503 || r.Header.Get("X-Request-Id") != "N/A" {
		t.Error("nous 503 carries the id")
	}
	// The caller's id is available for upstream forwarding (nvidia forwards it; generation only when missing).
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("X-Request-Id", "keep-me")
	if firstValue(req.Header, "x-request-id") != "keep-me" {
		t.Error("inbound id readable")
	}
}

func TestC_AUTH_038_no_security_headers(t *testing.T) {
	banned := []string{"Strict-Transport-Security", "X-Content-Type-Options", "X-Frame-Options", "Content-Security-Policy", "Referrer-Policy",
		"Permissions-Policy", "Cross-Origin-Opener-Policy", "Cross-Origin-Resource-Policy", "X-Xss-Protection", "Server"}
	allowed := map[string]bool{"Content-Type": true, "Content-Length": true, "X-Request-Id": true, "X-Process-Time": true, "Www-Authenticate": true, "Retry-After": true,
		"Vary": true, "Access-Control-Allow-Origin": true, "Access-Control-Allow-Credentials": true, "Access-Control-Expose-Headers": true, "Access-Control-Allow-Methods": true,
		"Access-Control-Max-Age": true, "Access-Control-Allow-Headers": true, "Allow": true}
	good := hdr("Authorization", "Bearer tok", "Origin", "http://localhost")
	for name, h := range map[string]http.Handler{
		"nvidia": newNvidia(t, "BEARER_TOKEN", "tok").H, "openrouter": newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok").H, "nous": newNous(t, "BEARER_TOKEN", "tok").H,
	} {
		for _, r := range []resp{
			serve(h, "POST", "/v1/chat/completions", good, []byte(`{}`), loopback),
			serve(h, "POST", "/v1/chat/completions", hdr("Origin", "http://localhost"), []byte(`{}`), loopback),
			serve(h, "POST", "/v1/chat/completions", good, []byte(`[]`), loopback),
			serve(h, "POST", "/v1/chat/completions", good, bytes.Repeat([]byte{'a'}, 2000), loopback),
			serve(h, "OPTIONS", "/v1/chat/completions", hdr("Origin", "http://localhost", "Access-Control-Request-Method", "POST"), nil, loopback),
			serve(h, "PUT", "/v1/models", good, nil, loopback),
		} {
			for _, b := range banned {
				if r.Header.Get(b) != "" {
					t.Errorf("%s: unexpected security header %s", name, b)
				}
			}
			for k := range r.Header {
				if !allowed[k] {
					t.Errorf("%s: header %q is not in the reference's set (status %d)", name, k, r.Status)
				}
			}
		}
	}
}
