// Parity: common/compat.py:134-240 | TRANSLATIONS-006, CONTRACT-039
package responses

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/mockup"
)

func newMock(t *testing.T) *mockup.Server {
	t.Helper()
	srv, err := mockup.New(mockup.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return srv
}

func step(status int, body string) mockup.Step {
	return mockup.Step{Status: status, Body: []byte(body), Times: -1}
}

func autoCompat(now func() time.Time) *Compat {
	l := "3"
	return NewCompat(envFunc(&l, nil), 300, now)
}

func paths(srv *mockup.Server) []string {
	var out []string
	for _, r := range srv.Requests() {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

func eq(a, b []string) bool { return strings.Join(a, "|") == strings.Join(b, "|") }

func TestC_TRANSLATIONS_006_ProbeOrderAndResults(t *testing.T) {
	cases := []struct {
		name  string
		steps map[string]mockup.Step
		want  string
		reqs  []string
	}{
		{"openai models data", map[string]mockup.Step{"/v1/models": step(200, `{"object":"list","data":[]}`)}, LayerOpenAI,
			[]string{"GET /v1/models"}},
		{"models key models", map[string]mockup.Step{"/v1/models": step(200, `{"models":[]}`)}, LayerOpenAI,
			[]string{"GET /v1/models"}},
		{"unprefixed models second", map[string]mockup.Step{"/v1/models": step(404, `{}`), "/models": step(200, `{"data":[]}`)}, LayerOpenAI,
			[]string{"GET /v1/models", "GET /models"}},
		{"anthropic messages 400", map[string]mockup.Step{"/v1/models": step(404, `{}`), "/models": step(404, `{}`),
			"/v1/messages": step(400, `{"type":"error"}`)}, LayerAnthropic,
			[]string{"GET /v1/models", "GET /models", "POST /v1/messages"}},
		{"anthropic messages 401", map[string]mockup.Step{"/v1/models": step(401, `{}`), "/models": step(401, `{}`),
			"/v1/messages": step(401, `{}`)}, LayerAnthropic,
			[]string{"GET /v1/models", "GET /models", "POST /v1/messages"}},
		{"messages 404 chat 400", map[string]mockup.Step{"/v1/models": step(404, `{}`), "/models": step(404, `{}`),
			"/v1/messages": step(404, `{}`), "/v1/chat/completions": step(400, `{}`)}, LayerOpenAI,
			[]string{"GET /v1/models", "GET /models", "POST /v1/messages", "POST /v1/chat/completions"}},
		{"messages 405 chat 200", map[string]mockup.Step{"/v1/models": step(500, `x`), "/models": step(500, `x`),
			"/v1/messages": step(405, `{}`), "/v1/chat/completions": step(200, `{}`)}, LayerOpenAI,
			[]string{"GET /v1/models", "GET /models", "POST /v1/messages", "POST /v1/chat/completions"}},
		{"everything missing defaults to openai", map[string]mockup.Step{"/v1/models": step(404, `{}`), "/models": step(404, `{}`),
			"/v1/messages": step(404, `{}`), "/v1/chat/completions": step(405, `{}`)}, LayerOpenAI,
			[]string{"GET /v1/models", "GET /models", "POST /v1/messages", "POST /v1/chat/completions"}},
		{"models 200 without data key falls through", map[string]mockup.Step{"/v1/models": step(200, `{"x":1}`), "/models": step(200, `[]`),
			"/v1/messages": step(200, `{}`)}, LayerAnthropic,
			[]string{"GET /v1/models", "GET /models", "POST /v1/messages"}},
		{"models 200 invalid json falls through", map[string]mockup.Step{"/v1/models": step(200, `not json`), "/models": step(200, `{`),
			"/v1/messages": step(404, `{}`), "/v1/chat/completions": step(404, `{}`)}, LayerOpenAI,
			[]string{"GET /v1/models", "GET /models", "POST /v1/messages", "POST /v1/chat/completions"}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			srv := newMock(t)
			for p, st := range tc.steps {
				srv.OnPath(p, st)
			}
			c := autoCompat(nil)
			got := c.Probe(context.Background(), http.DefaultClient, srv.URL())
			if got != tc.want {
				t.Fatalf("probe = %q want %q", got, tc.want)
			}
			if p := paths(srv); !eq(p, tc.reqs) {
				t.Fatalf("requests = %v want %v", p, tc.reqs)
			}
		})
	}
}

func TestC_TRANSLATIONS_006_ProbeBodiesAndNoCredentials(t *testing.T) {
	srv := newMock(t)
	srv.OnPath("/v1/models", step(404, `{}`))
	srv.OnPath("/models", step(404, `{}`))
	srv.OnPath("/v1/messages", step(404, `{}`))
	srv.OnPath("/v1/chat/completions", step(404, `{}`))
	c := autoCompat(nil)
	if got, err := c.InitializeUpstream(context.Background(), srv.URL()); err != nil || got != LayerOpenAI {
		t.Fatalf("initialize = %q %v", got, err)
	}
	reqs := srv.Requests()
	if len(reqs) != 4 {
		t.Fatalf("requests = %v", paths(srv))
	}
	for _, r := range reqs {
		for _, h := range []string{"Authorization", "X-Api-Key", "Cookie", "Proxy-Authorization"} {
			if r.Header.Get(h) != "" {
				t.Fatalf("%s %s carried %s", r.Method, r.Path, h)
			}
		}
	}
	if string(reqs[2].Body) != `{"model": "probe", "max_tokens": 1, "messages": [{"role": "user", "content": "hi"}]}` {
		t.Fatalf("messages probe body = %s", reqs[2].Body)
	}
	if string(reqs[3].Body) != `{"model": "probe", "messages": [{"role": "user", "content": "hi"}]}` {
		t.Fatalf("chat probe body = %s", reqs[3].Body)
	}
	for _, r := range reqs[2:] {
		if r.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("content-type = %q", r.Header.Get("Content-Type"))
		}
	}
}

func TestC_TRANSLATIONS_006_NeverV1V1(t *testing.T) {
	srv := newMock(t)
	srv.OnPath("/v1/models", step(404, `{}`))
	srv.OnPath("/v1/messages", step(200, `{}`))
	c := autoCompat(nil)
	// A base that already ends with /v1 (OpenRouter style) probes {base}/models once (dict.fromkeys) and {base}/messages.
	got := c.Probe(context.Background(), http.DefaultClient, srv.URL()+"/v1/")
	if got != LayerAnthropic {
		t.Fatalf("probe = %q", got)
	}
	if p := paths(srv); !eq(p, []string{"GET /v1/models", "POST /v1/messages"}) {
		t.Fatalf("requests = %v", p)
	}
}

func TestC_TRANSLATIONS_006_CacheTTLAndKey(t *testing.T) {
	srv := newMock(t)
	srv.OnPath("/v1/models", step(200, `{"data":[]}`))
	var mu sync.Mutex
	now := time.Unix(5000, 0)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	c := autoCompat(clock)
	ctx := context.Background()
	if c.Probe(ctx, http.DefaultClient, srv.URL()) != LayerOpenAI {
		t.Fatal("first probe")
	}
	// Trailing slashes are stripped from the cache key: same entry, no new request.
	if c.Probe(ctx, http.DefaultClient, srv.URL()+"/") != LayerOpenAI || len(srv.Requests()) != 1 {
		t.Fatalf("second probe must hit the cache: %v", paths(srv))
	}
	advance(299 * time.Second)
	c.Probe(ctx, http.DefaultClient, srv.URL())
	if len(srv.Requests()) != 1 {
		t.Fatal("still cached at 299 s")
	}
	advance(2 * time.Second) // 301 s > TTL 300 s
	c.Probe(ctx, http.DefaultClient, srv.URL())
	if len(srv.Requests()) != 2 {
		t.Fatalf("expired entry must probe again: %v", paths(srv))
	}
	// The key keeps the full path: another path on the same host is a different upstream.
	c.Probe(ctx, http.DefaultClient, srv.URL()+"/other")
	if len(srv.Requests()) < 3 {
		t.Fatalf("a different path must not share the cache entry: %v", paths(srv))
	}
}

func TestC_TRANSLATIONS_006_ConcurrentProbesRunOnce(t *testing.T) {
	srv := newMock(t)
	srv.OnPath("/v1/models", step(200, `{"data":[]}`))
	c := autoCompat(nil)
	var wg sync.WaitGroup
	results := make([]string, 16)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = c.Probe(context.Background(), http.DefaultClient, srv.URL())
		}(i)
	}
	wg.Wait()
	for _, r := range results {
		if r != LayerOpenAI {
			t.Fatalf("results = %v", results)
		}
	}
	if n := len(srv.Requests()); n != 1 {
		t.Fatalf("double-checked locking: %d probes ran, want 1 (%v)", n, paths(srv))
	}
}

func TestC_TRANSLATIONS_006_InitializeLayersAndFailures(t *testing.T) {
	srv := newMock(t)
	// Layers 1 and 2 never open a session.
	for _, l := range []string{"", "1", "2"} {
		ll := l
		c := NewCompat(envFunc(&ll, nil), 300, nil)
		got, err := c.InitializeUpstream(context.Background(), srv.URL())
		want := l
		if l == "" {
			want = LayerOpenAI
		}
		if err != nil || got != want {
			t.Fatalf("layer %q: %q %v", l, got, err)
		}
	}
	if n := len(srv.Requests()); n != 0 {
		t.Fatalf("explicit layers must not probe: %v", paths(srv))
	}
	// An invalid configuration fails startup (ValueError).
	bad := "7"
	if _, err := NewCompat(envFunc(&bad, nil), 300, nil).InitializeUpstream(context.Background(), srv.URL()); err == nil {
		t.Fatal("invalid layer must fail")
	}
	// Layer 3 resolves to the probed dialect; Layer() keeps reporting 3 and IsAutoDiscovery stays true.
	srv.OnPath("/v1/models", step(404, `{}`))
	srv.OnPath("/models", step(404, `{}`))
	srv.OnPath("/v1/messages", step(200, `{}`))
	c := autoCompat(nil)
	if !c.IsOpenAIUpstream() { // default until resolved: OpenAI
		t.Fatal("auto defaults to 1 until resolved")
	}
	got, err := c.InitializeUpstream(context.Background(), srv.URL())
	if err != nil || got != LayerAnthropic {
		t.Fatalf("initialize = %q %v", got, err)
	}
	if c.Layer() != LayerAuto || !c.IsAutoDiscovery() || !c.IsAnthropicUpstream() || c.IsOpenAIUpstream() || c.Resolved() != LayerAnthropic {
		t.Fatalf("flags: layer=%q auto=%v anth=%v openai=%v", c.Layer(), c.IsAutoDiscovery(), c.IsAnthropicUpstream(), c.IsOpenAIUpstream())
	}
	// Unreachable upstream: any failure resolves to OpenAI (warning only), the configured value stays 3.
	dead := newMock(t)
	url := dead.URL()
	dead.Close()
	c2 := autoCompat(nil)
	got, err = c2.InitializeUpstream(context.Background(), url)
	if err != nil || got != LayerOpenAI || c2.Layer() != LayerAuto || !c2.IsOpenAIUpstream() {
		t.Fatalf("unreachable: %q %v layer=%q", got, err, c2.Layer())
	}
}

func TestC_TRANSLATIONS_006_ProbeTimeoutFallsThrough(t *testing.T) {
	srv := newMock(t)
	srv.OnPath("/v1/models", mockup.Step{Fault: mockup.FaultNoHeaders, Times: -1})
	srv.OnPath("/models", step(404, `{}`))
	srv.OnPath("/v1/messages", step(404, `{}`))
	srv.OnPath("/v1/chat/completions", step(200, `{}`))
	c := autoCompat(nil)
	client := &http.Client{Timeout: 150 * time.Millisecond}
	got := c.Probe(context.Background(), client, srv.URL())
	srv.Release()
	if got != LayerOpenAI {
		t.Fatalf("probe = %q", got)
	}
	if p := paths(srv); len(p) != 4 || p[3] != "POST /v1/chat/completions" {
		t.Fatalf("requests = %v", p)
	}
}

func TestC_CONTRACT_039_AutoDiscoveryAgainstMock(t *testing.T) {
	srv := newMock(t)
	srv.OnPath("/v1/models", step(200, `{"data":[{"id":"m"}]}`))
	c := autoCompat(nil)
	got, err := c.InitializeUpstream(context.Background(), srv.URL())
	if err != nil || got != LayerOpenAI {
		t.Fatalf("openai-like upstream: %q %v", got, err)
	}
	if native, err := c.UseNativeUpstream(); err != nil || !native {
		t.Fatalf("auto layer resolved to openai selects the native Responses path: %v %v", native, err)
	}
	srv2 := newMock(t)
	srv2.OnPath("/v1/models", step(404, `{}`))
	srv2.OnPath("/models", step(404, `{}`))
	srv2.OnPath("/v1/messages", step(200, `{}`))
	c2 := autoCompat(nil)
	if got, _ := c2.InitializeUpstream(context.Background(), srv2.URL()); got != LayerAnthropic {
		t.Fatalf("anthropic-like upstream: %q", got)
	}
	if native, _ := c2.UseNativeUpstream(); native {
		t.Fatal("an Anthropic upstream is never native Responses")
	}
	if ok, _ := c2.FallbackAllowed(404, PayloadFromText("not found")); ok {
		t.Fatal("no chat fallback on an Anthropic upstream")
	}
}
