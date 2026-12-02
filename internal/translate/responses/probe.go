// Parity: common/compat.py:134-240 | TRANSLATIONS-006, CONTRACT-039
package responses

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// probeTimeout is the per-request and session timeout of the discovery probe (aiohttp ClientTimeout(total=5)).
const probeTimeout = 5 * time.Second

// maxProbeBody bounds the models listing read by the probe.
const maxProbeBody = 8 << 20

// aiohttp ClientResponse.json() accepts only application/json and application/<x>+json media types.
var jsonMediaRE = regexp.MustCompile(`^application/(?:[\w.+-]+?\+)?json`)

// InitializeUpstream is initialize_upstream_compatibility: layers 1 and 2 return the configured value and never open a
// session; layer 3 probes the upstream once with a credential-free client that ignores proxy environment variables
// (trust_env=False) and stores the result as the resolved layer. Anything but "1" or "2", or any failure, resolves to
// "1". An invalid configuration is returned as the ValueError (fail fast at startup).
func (c *Compat) InitializeUpstream(ctx context.Context, baseURL string) (string, error) {
	configured, err := c.Validate()
	if err != nil {
		return "", err
	}
	if configured != LayerAuto {
		return configured, nil
	}
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	client := &http.Client{Transport: tr, Timeout: probeTimeout}
	defer tr.CloseIdleConnections()
	layer := c.Probe(ctx, client, baseURL)
	if layer == LayerOpenAI || layer == LayerAnthropic {
		c.resolved.Store(layer)
	} else {
		c.resolved.Store(LayerOpenAI)
	}
	return c.Resolved(), nil
}

// Probe is probe_upstream_compatibility: the cached best-effort probe of baseURL. The cache key is the base URL with
// trailing slashes stripped (full path kept); an entry younger than COMPATIBILITY_PROBE_TTL_SEC is returned without
// any request. Probes are serialised and the cache is checked again under the lock. client must carry no credentials.
func (c *Compat) Probe(ctx context.Context, client *http.Client, baseURL string) string {
	base := strings.TrimRight(baseURL, "/")
	if l, ok := c.cached(base); ok {
		return l
	}
	c.pmu.Lock()
	defer c.pmu.Unlock()
	if l, ok := c.cached(base); ok {
		return l
	}
	layer := probe(ctx, client, base)
	c.cmu.Lock()
	c.cache[base] = probeEntry{at: c.now(), layer: layer}
	c.cmu.Unlock()
	return layer
}

// cached returns a fresh cache entry; cmu is never held across I/O, so a probe in flight does not block readers.
func (c *Compat) cached(base string) (string, bool) {
	c.cmu.Lock()
	defer c.cmu.Unlock()
	e, ok := c.cache[base]
	if !ok {
		return "", false
	}
	if c.now().Sub(e.at).Seconds() < c.probeTTL {
		return e.layer, true
	}
	return "", false
}

func probe(ctx context.Context, client *http.Client, base string) string {
	base = strings.TrimRight(base, "/")
	apiBase := base
	if !strings.HasSuffix(base, "/v1") {
		apiBase = base + "/v1"
	}
	// 1. model listing -> OpenAI (dict.fromkeys dedupes when api_base == base)
	urls := []string{apiBase + "/models"}
	if base+"/models" != urls[0] {
		urls = append(urls, base+"/models")
	}
	for _, u := range urls {
		if modelsListing(ctx, client, u) {
			return LayerOpenAI
		}
	}
	// 2. Anthropic messages endpoint: anything but 404/405 means the route exists.
	if st, ok := postStatus(ctx, client, apiBase+"/messages",
		`{"model": "probe", "max_tokens": 1, "messages": [{"role": "user", "content": "hi"}]}`); ok && st != 404 && st != 405 {
		return LayerAnthropic
	}
	// 3. OpenAI chat completions endpoint.
	if st, ok := postStatus(ctx, client, apiBase+"/chat/completions",
		`{"model": "probe", "messages": [{"role": "user", "content": "hi"}]}`); ok && st != 404 && st != 405 {
		return LayerOpenAI
	}
	// 4. default: OpenAI (historical assumption)
	return LayerOpenAI
}

// modelsListing is the GET step: HTTP 200 whose JSON-typed body is a dict with a "data" or "models" key.
func modelsListing(ctx context.Context, client *http.Client, url string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return false
	}
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0]))
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProbeBody))
	if err != nil || !jsonMediaRE.MatchString(ct) {
		return false // aiohttp ContentTypeError / read failure -> body = {}
	}
	o, err := jsonedit.Parse(body)
	if err != nil {
		return false
	}
	return o.Has("data") || o.Has("models")
}

func postStatus(ctx context.Context, client *http.Client, url, body string) (int, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return 0, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode, true
}
