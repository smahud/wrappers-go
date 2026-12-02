// Parity: nous/src/main.py:2968-3010,3187-3269,3604-3680,4197-4207 | AUTH-006, AUTH-007, AUTH-010, AUTH-016, AUTH-024, AUTH-025, AUTH-029, AUTH-037, DEPLOY-037, CONTRACT-028, CONTRACT-029, CONTRACT-031, CONTRACT-041
package httpx

import (
	"net/http"
	"time"

	"github.com/smahud/wrappers-go/internal/logx"
)

// NousConfig configures the Nous route policy.
type NousConfig struct {
	// Env reads call-time variables; nil = envfile.Current().
	Env EnvFunc
	// Limiter is the per-IP limiter (use PruneNous); nil disables limiting.
	Limiter         *RateLimiter
	MaxRequestBytes int64
	Log             *logx.Logger
	// AppTitle is the latency log tag (default "wrapper-nous").
	AppTitle string
	Tracker  *Tracker
	Recover  RecoverOptions
	Now      func() time.Time
}

// NousRoutePolicy is the Nous counterpart of the NVIDIA and OpenRouter stacks. Nous has no auth middleware:
// the stack below carries only the body layers and the request-id layer, and each protected route calls
// Authenticate (and Limit) itself, so oversized or non-object bodies get 413/400 before 401 (AUTH-010,
// AUTH-029). Auth and rate-limit failures are raised inside the route, therefore they pass through the latency
// and CORS layers and DO carry X-Request-ID, X-Process-Time and CORS headers.
type NousRoutePolicy struct{ cfg NousConfig }

// NewNousRoutePolicy builds the policy.
func NewNousRoutePolicy(cfg NousConfig) *NousRoutePolicy { return &NousRoutePolicy{cfg: cfg} }

// Stack returns [tracker], recover, size limiter, JSON guard, CORS, latency (outermost first).
func (p *NousRoutePolicy) Stack() Stack {
	max := p.cfg.MaxRequestBytes
	if max <= 0 {
		max = DefaultMaxRequestBytes
	}
	title := p.cfg.AppTitle
	if title == "" {
		title = "wrapper-nous"
	}
	var s Stack
	if p.cfg.Tracker != nil {
		s = append(s, Layer{LayerTracker, p.cfg.Tracker.Middleware()})
	}
	return append(s,
		Layer{LayerRecover, Recover(p.cfg.Recover)},
		Layer{LayerSize, SizeLimiter(max)},
		Layer{LayerGuard, JSONBodyGuard(GuardOptions{Log: p.cfg.Log})},
		Layer{LayerCORS, CORS(NousCORS())},
		Layer{LayerLatency, ReqMeta(ReqMetaConfig{Style: ReqIDNous, AppTitle: title, Log: p.cfg.Log, Now: p.cfg.Now})},
	)
}

// Authenticate is _auth_check: OPTIONS passes; otherwise common.auth.check_auth with the request path as the
// surface. On failure it writes the HTTPException envelope {"error":{"type":"authentication_error","message":m}}
// with status 401 or 503 (no WWW-Authenticate, no Retry-After) and returns false; the route must return.
func (p *NousRoutePolicy) Authenticate(w *Writer, r *http.Request) bool {
	if r.Method == http.MethodOptions {
		return true
	}
	res := CheckAuth(r.Header, p.cfg.Env, "BEARER_TOKEN", pathText(r.URL.Path), p.cfg.Log)
	if res.OK {
		return true
	}
	_ = WriteJSON(w, res.Status, NousErrorBody("authentication_error", res.Message), nil)
	return false
}

// Limit applies the per-IP limit of a protected route. anthropic selects the Anthropic-shaped 429 used by
// /v1/messages and /v1/messages/count_tokens; every other route gets the OpenAI-style Nous envelope. There is
// never a Retry-After (AUTH-025). It returns false after writing the 429.
func (p *NousRoutePolicy) Limit(w *Writer, r *http.Request, anthropic bool) bool {
	if p.cfg.Limiter.Allow(ClientIP(r)) {
		return true
	}
	body := NousErrorBody("rate_limit_error", "Too many requests")
	if anthropic {
		body = AnthropicErrorBody("rate_limit_error", "Too many requests")
	}
	_ = WriteJSON(w, http.StatusTooManyRequests, body, nil)
	return false
}
