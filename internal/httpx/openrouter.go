// Parity: openrouter/src/main.py:831-1007,424-432 | AUTH-004, AUTH-005, AUTH-006, AUTH-007, AUTH-012, AUTH-013, AUTH-014, AUTH-016, AUTH-024, AUTH-025, AUTH-029, AUTH-037, DEPLOY-037, DEPLOY-040, CONTRACT-028, CONTRACT-031, CONTRACT-041
package httpx

import (
	"net/http"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/logx"
)

// OpenRouterSettings are the import-time values of the OpenRouter wrapper (AUTH-005, AUTH-035): they are read
// once at boot and never change while the process runs, which differs from NVIDIA and Nous on purpose.
type OpenRouterSettings struct {
	DisableAuth bool     // DISABLE_AUTH in {1,true,yes}
	RequireAuth bool     // REQUIRE_AUTH not in {0,false,no,off}; default true
	Origins     []string // ALLOWED_ORIGINS or the loopback defaults
}

// OpenRouterSettingsFrom reads the boot values from v.
func OpenRouterSettingsFrom(v *envfile.View) OpenRouterSettings {
	_, requireSet := v.Lookup("REQUIRE_AUTH")
	return OpenRouterSettings{
		DisableAuth: AuthDisabledOpenRouter(v.Get("DISABLE_AUTH")),
		RequireAuth: RequireAuthOpenRouter(v.Get("REQUIRE_AUTH"), requireSet),
		Origins:     ParseAllowedOrigins(v.Get("ALLOWED_ORIGINS")),
	}
}

// OpenRouterConfig configures the OpenRouter stack preset.
type OpenRouterConfig struct {
	Settings OpenRouterSettings
	// Env reads call-time variables (BEARER_TOKEN and the management tokens); nil = envfile.Current().
	Env EnvFunc
	// Limiter is the per-IP limiter; nil disables limiting.
	Limiter *RateLimiter
	// MaxRequestBytes is the size cap; <= 0 selects 10 MiB.
	MaxRequestBytes int64
	// RecordError is called for every locally generated error response of the auth layer (401, 403, 429, 503):
	// the original counts them in the error metric (AUTH-012).
	RecordError func(status int)
	Log         *logx.Logger
	Tracker     *Tracker
	Recover     RecoverOptions
	Now         func() time.Time
	NewID       func() string
}

// ManagementToken is _management_token: OPENROUTER_MANAGEMENT_TOKEN, else MANAGEMENT_TOKEN, else BEARER_TOKEN
// (the first non-empty raw value wins, then it is stripped; a whitespace-only dedicated token therefore means
// "none configured" and does not fall back) (AUTH-014).
func ManagementToken(env EnvFunc) string {
	if v := env.get("OPENROUTER_MANAGEMENT_TOKEN"); v != "" {
		return pyStrip(v)
	}
	if v := env.get("MANAGEMENT_TOKEN"); v != "" {
		return pyStrip(v)
	}
	return BearerToken(env, "BEARER_TOKEN")
}

// OpenRouterStack encodes AUTH-029 for OpenRouter: [tracker], recover, auth (then rate limit), size limiter,
// JSON guard, CORS. x-request-id / x-process-time are added after the request passed auth and the limiter, so
// 401/403/429/503 responses carry neither them nor CORS headers, while 413 and guard 400 do. OPTIONS requests
// (preflights and the router's 405) leave auth before that code (main.py:939-941 returns call_next directly), so
// they carry neither header (AUTH-037; the matrix text claiming otherwise is corrected in testdata/waivers/WP06.json).
func OpenRouterStack(cfg OpenRouterConfig) Stack {
	max := cfg.MaxRequestBytes
	if max <= 0 {
		max = DefaultMaxRequestBytes
	}
	meta := ReqMeta(ReqMetaConfig{Style: ReqIDOpenRouter, Now: cfg.Now, NewID: cfg.NewID})
	auth := openRouterAuth(cfg)
	var s Stack
	if cfg.Tracker != nil {
		s = append(s, Layer{LayerTracker, cfg.Tracker.Middleware()})
	}
	return append(s,
		Layer{LayerRecover, Recover(cfg.Recover)},
		Layer{LayerAuth, func(next http.Handler) http.Handler { return auth(next, meta(next)) }},
		Layer{LayerSize, SizeLimiter(max)},
		Layer{LayerCORS, CORS(OpenRouterCORS(cfg.Settings.Origins))},
		Layer{LayerGuard, JSONBodyGuard(GuardOptions{Log: cfg.Log})},
	)
}

// openRouterAuth is auth_middleware. raw is the downstream handler used for OPTIONS (returned before the
// request-id/latency code); timed is the same handler wrapped by ReqMeta, used after auth and the limiter.
func openRouterAuth(cfg OpenRouterConfig) func(raw, timed http.Handler) http.Handler {
	reject := func(w *Writer, status int, body []byte, extra http.Header) {
		if cfg.RecordError != nil {
			cfg.RecordError(status)
		}
		_ = WriteJSON(w, status, body, extra)
	}
	return func(raw, timed http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			w := AsWriter(rw)
			if r.Method == http.MethodOptions {
				raw.ServeHTTP(w, r)
				return
			}
			path := pathText(r.URL.Path)
			mgmt := len(path) >= len(OpenRouterManagementPrefix) && path[:len(OpenRouterManagementPrefix)] == OpenRouterManagementPrefix
			if mgmt && !IsLoopbackClient(r) {
				host := ""
				if r.RemoteAddr != "" {
					host = ClientIP(r)
				}
				cfg.Log.Warnf("%s", logx.AuthNonLoopbackManagement(host, path))
				reject(w, http.StatusForbidden, OpenAIErrorBody("OpenRouter management API is loopback-only", "authentication_error"), nil)
				return
			}
			if mgmt || (!cfg.Settings.DisableAuth && !OpenRouterIsPublic(path, r.Method)) {
				var token string
				if mgmt {
					token = ManagementToken(cfg.Env)
				} else {
					token = BearerToken(cfg.Env, "BEARER_TOKEN")
				}
				if token == "" {
					if mgmt || cfg.Settings.RequireAuth {
						cfg.Log.Errorf("%s", logx.AuthOpenRouterRefusing(mgmt, path))
						reject(w, http.StatusServiceUnavailable, OpenAIErrorBody("Server auth not configured", "authentication_error"), nil)
						return
					}
					cfg.Log.Warnf("%s", logx.AuthOpenRouterOpen(path))
				} else {
					ok := false
					for _, c := range ExtractClientTokens(r.Header) {
						if TokensMatch(c, token) {
							ok = true
							break
						}
					}
					if !ok {
						h := http.Header{}
						h.Set("WWW-Authenticate", "Bearer")
						reject(w, http.StatusUnauthorized, OpenAIErrorBody("Unauthorized", "authentication_error"), h)
						return
					}
				}
			}
			// Rate limit: after auth, so unauthenticated requests do not consume the bucket (AUTH-024).
			if !cfg.Limiter.Allow(ClientIP(r)) {
				h := http.Header{}
				h.Set("Retry-After", "60")
				reject(w, http.StatusTooManyRequests, OpenAIErrorBody("Rate limit exceeded", "rate_limit_error"), h)
				return
			}
			timed.ServeHTTP(w, r)
		})
	}
}
