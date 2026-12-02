// Parity: nvidia-python/src/main.py:2740-2846,5354-5374 | AUTH-004, AUTH-005, AUTH-006, AUTH-007, AUTH-008, AUTH-009, AUTH-016, AUTH-024, AUTH-025, AUTH-029, AUTH-037, DEPLOY-037, CONTRACT-028, CONTRACT-029, CONTRACT-031, CONTRACT-041
package httpx

import (
	"net/http"
	"time"

	"github.com/smahud/wrappers-go/internal/logx"
)

// NvidiaConfig configures the NVIDIA stack preset.
type NvidiaConfig struct {
	// Env reads call-time variables (BEARER_TOKEN, REQUIRE_AUTH, DISABLE_AUTH); nil = envfile.Current().
	Env EnvFunc
	// Limiter is the per-IP limiter; nil disables limiting.
	Limiter *RateLimiter
	// MaxRequestBytes is the size cap (MAX_REQUEST_BYTES); <= 0 selects the 10 MiB default.
	MaxRequestBytes int64
	// Log receives the auth lines and the per-request latency line.
	Log *logx.Logger
	// AppTitle is the latency log tag (default "wrapper-nvidia").
	AppTitle string
	// CORS overrides NvidiaCORS (tests only).
	CORS *CORSConfig
	// Tracker, when set, becomes the outermost layer.
	Tracker *Tracker
	// Recover configures the panic layer.
	Recover RecoverOptions
	// Now and NewID are test hooks for ReqMeta.
	Now   func() time.Time
	NewID func() string
}

// NvidiaStack encodes AUTH-029 for NVIDIA as data: outermost first, [tracker], recover, auth (with the per-IP
// limiter), latency / X-Request-ID, size limiter, JSON guard, CORS. Consequences: auth and the rate limit are
// decided before any body is read (an unauthenticated oversized or non-object body gets 401/429, never
// 413/400); auth, 404-mask, 503 and 429 responses carry no X-Request-ID and no CORS headers; preflights, 413
// and guard 400s do carry X-Request-ID.
func NvidiaStack(cfg NvidiaConfig) Stack {
	max := cfg.MaxRequestBytes
	if max <= 0 {
		max = DefaultMaxRequestBytes
	}
	cc := NvidiaCORS()
	if cfg.CORS != nil {
		cc = *cfg.CORS
	}
	title := cfg.AppTitle
	if title == "" {
		title = "wrapper-nvidia"
	}
	var s Stack
	if cfg.Tracker != nil {
		s = append(s, Layer{LayerTracker, cfg.Tracker.Middleware()})
	}
	s = append(s,
		Layer{LayerRecover, Recover(cfg.Recover)},
		Layer{LayerAuth, nvidiaAuth(cfg)},
		Layer{LayerLatency, ReqMeta(ReqMetaConfig{Style: ReqIDNvidia, AppTitle: title, Log: cfg.Log, Now: cfg.Now, NewID: cfg.NewID})},
		Layer{LayerSize, SizeLimiter(max)},
		Layer{LayerGuard, JSONBodyGuard(GuardOptions{Log: cfg.Log})},
		Layer{LayerCORS, CORS(cc)},
	)
	return s
}

func nvidiaAuth(cfg NvidiaConfig) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			w := AsWriter(rw)
			if r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}
			path := pathText(r.URL.Path)
			public := NvidiaIsPublic(path, r.Method)

			// Per-IP limit: every non-OPTIONS request, public or not, before auth (AUTH-008, AUTH-024).
			if !cfg.Limiter.Allow(ClientIP(r)) {
				_ = WriteJSON(w, http.StatusTooManyRequests, OpenAIErrorBody("Too many requests", "rate_limit_error"), nil)
				return
			}

			tok := BearerToken(cfg.Env, "BEARER_TOKEN")
			disabled := AuthDisabledNvidia(cfg.Env)
			if !public && !disabled && tok == "" {
				if RequireAuthCommon(cfg.Env) {
					cfg.Log.Errorf("%s", logx.AuthNvidiaRefusing(path))
					_ = WriteJSON(w, http.StatusServiceUnavailable, OpenAIErrorBody("Server auth not configured", "authentication_error"), nil)
					return
				}
				cfg.Log.Warnf("%s", logx.AuthNvidiaOpen(path))
			}

			if tok != "" && !public && !disabled {
				ok := false
				for _, c := range ExtractClientTokens(r.Header) {
					if TokensMatch(c, tok) {
						ok = true
						break
					}
				}
				if !ok {
					// D11: unknown paths are 404, not 401, so the route table is not leaked.
					if !NvidiaKnownPath(path) {
						_ = WriteJSON(w, http.StatusNotFound, OpenAIErrorBody("Unknown endpoint: "+path, "invalid_request_error"), nil)
						return
					}
					_ = WriteJSON(w, http.StatusUnauthorized, OpenAIErrorBody("Unauthorized", "authentication_error"), nil)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
