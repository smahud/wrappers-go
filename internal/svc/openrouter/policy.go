// Parity: openrouter/src/main.py:1-4300; openrouter/src/key_pool.py; openrouter/src/metrics.py | KEYPOOL-037, KEYPOOL-038, KEYPOOL-039, OPENROUTER-001, OPENROUTER-002, OPENROUTER-003, OPENROUTER-004, OPENROUTER-005, OPENROUTER-006, OPENROUTER-008, OPENROUTER-009, OPENROUTER-010, OPENROUTER-011, OPENROUTER-012, OPENROUTER-013, OPENROUTER-014, OPENROUTER-015, OPENROUTER-016, OPENROUTER-017, OPENROUTER-018, OPENROUTER-019, OPENROUTER-020, OPENROUTER-021, OPENROUTER-022, OPENROUTER-023, OPENROUTER-024, OPENROUTER-025, OPENROUTER-026, OPENROUTER-027, OPENROUTER-028, OPENROUTER-029, OPENROUTER-030, OPENROUTER-031, OPENROUTER-032, OPENROUTER-033, OPENROUTER-034, OPENROUTER-035, OPENROUTER-036, OPENROUTER-037, OPENROUTER-038, OPENROUTER-039, OPENROUTER-040, OPENROUTER-041, OPENROUTER-042, OPENROUTER-048, OPENROUTER-049, OPENROUTER-050, STREAMING-008, STREAMING-031, STREAMING-032, STREAMING-037, STREAMING-056, TRANSLATIONS-039, TRANSLATIONS-042, TRANSLATIONS-043, RESPONSES-045, METRICS-011, METRICS-012, DEPLOY-029
package openrouter

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/pump"
	"github.com/smahud/wrappers-go/internal/respstore"
	"github.com/smahud/wrappers-go/internal/translate/responses"
)

// Settings holds the import-time OpenRouter configuration (AUTH-005, AUTH-035).
type Settings struct {
	DisableAuth              bool     // DISABLE_AUTH in {1,true,yes}
	RequireAuth              bool     // REQUIRE_AUTH not in {0,false,no,off}
	Origins                  []string // ALLOWED_ORIGINS or loopback defaults
	ManagementEnabled        bool     // MANAGEMENT_ENABLED at boot
	NativeMessagesMode       string   // NATIVE_MESSAGES_MODE: native|translate
	NativeProtocolValidation bool     // NATIVE_PROTOCOL_VALIDATION
	FreeOnlyEnabled          bool     // FREE_ONLY (also checked against catalog)
	HeartbeatMS              int      // HEARTBEAT_INTERVAL_MS
	KeyExhaustedRetryAfter   int      // KEY_EXHAUSTED_RETRY_AFTER
	ResponsesStoreMaxEntries int
	ResponsesStoreTTLSec     float64
	ResponsesStoreMaxBytes   int64
	CompatLayerEnv           string  // COMPATIBILITY_LAYER raw value
	ResponsesUpstreamModeEnv string  // RESPONSES_UPSTREAM_MODE raw value
	CompatProbeTTLSec        float64 // COMPATIBILITY_PROBE_TTL_SEC

	// Last exhaustion state (populated at runtime by the proxy core)
	LastExhaustedStatus  int
	LastExhaustedBody    []byte
	LastExhaustedHeaders http.Header
}

// SettingsFromView builds Settings from an envfile.View.
func SettingsFromView(v *envfile.View) Settings {
	_, requireSet := v.Lookup("REQUIRE_AUTH")
	heartbeatMS, _ := v.Int("HEARTBEAT_INTERVAL_MS", 5000)
	keyExhaustedRetryAfter, _ := v.Int("KEY_EXHAUSTED_RETRY_AFTER", 30)
	responsesStoreMaxEntries, _ := v.Int("RESPONSES_STORE_MAX_ENTRIES", 200)
	responsesStoreTTLSec, _ := v.Float("RESPONSES_STORE_TTL_SEC", 3600)
	responsesStoreMaxBytes, _ := v.Int("RESPONSES_STORE_MAX_BYTES", 32*1024*1024)
	compatProbeTTLSec, _ := v.Float("COMPATIBILITY_PROBE_TTL_SEC", 300)
	return Settings{
		DisableAuth:              httpx.AuthDisabledOpenRouter(v.Get("DISABLE_AUTH")),
		RequireAuth:              httpx.RequireAuthOpenRouter(v.Get("REQUIRE_AUTH"), requireSet),
		Origins:                  httpx.ParseAllowedOrigins(v.Get("ALLOWED_ORIGINS")),
		ManagementEnabled:        false, // Set by caller via EnabledAtBoot
		NativeMessagesMode:       strings.ToLower(strings.TrimSpace(v.Get("NATIVE_MESSAGES_MODE"))),
		NativeProtocolValidation: strings.ToLower(strings.TrimSpace(v.Get("NATIVE_PROTOCOL_VALIDATION"))) == "true",
		FreeOnlyEnabled:          freeOnlyFromEnv(v.Get("FREE_ONLY")),
		HeartbeatMS:              int(heartbeatMS),
		KeyExhaustedRetryAfter:   int(keyExhaustedRetryAfter),
		ResponsesStoreMaxEntries: int(responsesStoreMaxEntries),
		ResponsesStoreTTLSec:     responsesStoreTTLSec,
		ResponsesStoreMaxBytes:   responsesStoreMaxBytes,
		CompatLayerEnv:           strings.TrimSpace(v.Get("COMPATIBILITY_LAYER")),
		ResponsesUpstreamModeEnv: strings.ToLower(strings.TrimSpace(v.Get("RESPONSES_UPSTREAM_MODE"))),
		CompatProbeTTLSec:        compatProbeTTLSec,
	}
}

func freeOnlyFromEnv(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	return v == "yes" || v == "true" || v == "1" || v == "on" || v == "y"
}

// Policy returns the proxy.Policy for OpenRouter.
func Policy(s Settings, compat *responses.Compat, store *respstore.Store, modelLocal *model.Local, pool interface {
	TotalKeys() int
	AvailableKeys() int
}) proxy.Policy {
	return proxy.Policy{
		Provider:  "openrouter",
		Heartbeat: pump.HeartbeatEveryTick, // OpenRouter: heartbeat on EVERY idle tick (no boundary check)

		PoolConfig: func(cfg *keypool.Config) *keypool.NvidiaSettings {
			// OpenRouter uses PoolSettings, not NvidiaSettings; this is a stub for the proxy core.
			return nil
		},

		KeyScanBoot: func(v *envfile.View) []keypool.KeyDef {
			keys, _ := keypool.Scan(v.Map(), keypool.OpenRouterBoot)
			return keys
		},
		KeyScanReload: func(v *envfile.View) []keypool.KeyDef {
			keys, _ := keypool.Scan(v.Map(), keypool.OpenRouterReload)
			return keys
		},

		RetryMaxAttempts: func(keyCount int) int {
			if keyCount <= 0 {
				return 1
			}
			return keyCount
		},
		RetryBackoff: func(attempt int, _ time.Duration) time.Duration {
			// OpenRouter has no jittered backoff (that's Nous). Immediate retry on transport/5xx.
			return 0
		},
		RetryWallClockSec: 0, // No wall-clock cap for OpenRouter
		RetryHeaderDeadline: func(stream bool, _ *jsonedit.Obj) time.Duration {
			if stream {
				return 300 * time.Second // STREAM_SOCK_READ_TIMEOUT_SEC
			}
			return 30 * time.Second // CONNECT_TIMEOUT_SEC
		},

		// Exhaustion: preserve last failure status and error data (per Python).
		// Returns actual last failure status when it's a retryable error class (429, 401, 402, 403, 408, 409),
		// otherwise 429. Preserves upstream error body and headers including retry-after.
		Exhausted: func(tried, maxAttempts int, modelID string) *proxy.Reply {
			// Use last status if it's a retryable error class, otherwise 429
			status := s.LastExhaustedStatus
			if status != 429 && status != 401 && status != 402 && status != 403 && status != 408 && status != 409 {
				status = 429
			}
			// Use last body if available, otherwise default message
			body := s.LastExhaustedBody
			if len(body) == 0 {
				bodyObj := jsonedit.NewObj()
				err := jsonedit.NewObj()
				_ = err.Set("message", "All keys exhausted or rate-limited")
				_ = err.Set("type", "rate_limit_error")
				bodyObj.SetRaw("error", err.Bytes())
				var err2 error
				body, err2 = bodyObj.Encode(jsonedit.Starlette)
				if err2 != nil {
					body = []byte(`{"error":{"message":"All keys exhausted or rate-limited","type":"rate_limit_error"}}`)
				}
			}
			// Build headers: merge last headers with retry-after (preserve upstream if present)
			h := http.Header{}
			for k, v := range s.LastExhaustedHeaders {
				h[k] = v
			}
			// Python: headers={**last_headers, "retry-after": last_headers.get('retry-after', retry_after)}
			if upstreamRetryAfter := s.LastExhaustedHeaders.Get("Retry-After"); upstreamRetryAfter != "" {
				h.Set("Retry-After", upstreamRetryAfter)
			} else {
				h.Set("Retry-After", fmt.Sprintf("%d", s.KeyExhaustedRetryAfter))
			}
			if h.Get("Content-Type") == "" {
				h.Set("Content-Type", "application/json")
			}
			return &proxy.Reply{Status: status, Header: h, Body: body}
		},

		// FastFail for dead models (R-DEAD1)
		FastFail: func(providerModelID string, modelState interface {
			RecentNegativeScopes(model string, ttlSec float64) map[string]float64
			EffectiveStatusFor(model string) map[string]interface{}
			RecordObservation(modelID, credential, endpoint string, status int, reasonCode, reasonDetail string)
		}, liveKeyCount int, fastFailTTL float64) (string, bool) {
			if liveKeyCount == 0 {
				return "", false
			}
			// Check if all keys have negative scope for this model
			scopes := modelState.RecentNegativeScopes(providerModelID, fastFailTTL)
			if scopes == nil {
				return "", false
			}
			if len(scopes) == liveKeyCount && liveKeyCount > 0 {
				return fmt.Sprintf(`{"error":{"message":"Model %s is not deployed on any configured account (%d distinct credentials just returned 404 Not Found in this request). It cannot be served by this endpoint — pick a model with available=true in /v1/models.","type":"not_found_error","code":"MODEL_NOT_DEPLOYED_ON_ANY_ACCOUNT"}}`, providerModelID, liveKeyCount), true
			}
			return "", false
		},
		FastFailTTL: 300, // 5 minutes

		// Identity guard: compare resolved model against original requested
		IdentityGuard: func(callPlan *model.CallPlan, originalModel string) *proxy.Reply {
			if originalModel != "" && callPlan.Model.ProviderModelID != originalModel {
				// Only guard when the user provided an explicit model that was aliased
				if !callPlan.Model.IsAlias {
					return nil
				}
				body := jsonedit.NewObj()
				err := jsonedit.NewObj()
				_ = err.Set("type", "server_error")
				_ = err.Set("message", "Model identity changed during call-plan resolution")
				_ = err.Set("code", "MODEL_ID_MUTATION")
				body.SetRaw("error", err.Bytes())
				b, _ := body.Encode(jsonedit.Starlette)
				return &proxy.Reply{Status: 500, Header: http.Header{"Content-Type": {"application/json"}}, Body: b}
			}
			return nil
		},

		// BodyEdit: set model field to resolved provider model ID, add stream_options for streaming
		BodyEdit: func(obj *jsonedit.Obj, callPlan *model.CallPlan, policy *proxy.Policy) error {
			// Set the model field to the resolved provider model ID
			_ = obj.Set("model", callPlan.Model.ProviderModelID)
			// stream_options is added by the handler when telemetry env is truthy
			return nil
		},

		ForwardHeaders: func(clientHeader http.Header, targetURL, requestPath string) http.Header {
			return buildForwardHeaders(clientHeader, targetURL, requestPath)
		},

		// ErrorBody normalizes upstream error bodies per surface
		ErrorBody: func(status int, body []byte, requestPath string) (int, []byte) {
			return normalizeErrorBody(status, body, requestPath)
		},

		ResponsesMode: func(v *envfile.View) string {
			mode := strings.ToLower(strings.TrimSpace(v.Get("RESPONSES_UPSTREAM_MODE")))
			if mode == "" {
				mode = "auto"
			}
			return mode
		},

		CompatLayer: func(v *envfile.View) int {
			raw := strings.TrimSpace(v.Get("COMPATIBILITY_LAYER"))
			switch raw {
			case "1":
				return 1
			case "2":
				return 2
			case "3":
				return 3
			default:
				return 1
			}
		},
	}
}

// buildForwardHeaders builds the headers to forward upstream (allowlist from Python).
func buildForwardHeaders(clientHeader http.Header, targetURL, requestPath string) http.Header {
	fwd := http.Header{}
	allowlist := []string{
		"anthropic-beta", "anthropic-version", "openai-beta", "x-request-id", "user-agent",
	}
	for _, h := range allowlist {
		if v := clientHeader.Get(h); v != "" {
			fwd.Set(h, v)
		}
	}
	// Never forward authorization, x-api-key, hop-by-hop, host, content-length
	return fwd
}

// normalizeErrorBody normalizes upstream error bodies per surface (request path).
func normalizeErrorBody(status int, body []byte, requestPath string) (int, []byte) {
	// OpenRouter passes through upstream error bodies mostly unchanged,
	// but ensures they are valid JSON with the OpenAI error envelope structure.
	if len(body) == 0 {
		err := jsonedit.NewObj()
		e := jsonedit.NewObj()
		_ = e.Set("message", "Upstream error")
		_ = e.Set("type", "upstream_error")
		err.SetRaw("error", e.Bytes())
		b, _ := err.Encode(jsonedit.Starlette)
		return status, b
	}

	// Try to parse as JSON
	obj, err := jsonedit.Parse(body)
	if err != nil {
		// Non-JSON body: wrap in error envelope
		errObj := jsonedit.NewObj()
		e := jsonedit.NewObj()
		_ = e.Set("message", string(body)[:2000])
		_ = e.Set("type", "upstream_error")
		errObj.SetRaw("error", e.Bytes())
		b, _ := errObj.Encode(jsonedit.Starlette)
		return status, b
	}

	// Already has error envelope?
	if _, ok := obj.Get("error"); ok {
		return status, body
	}

	// Wrap in error envelope
	errObj := jsonedit.NewObj()
	e := jsonedit.NewObj()
	_ = e.Set("message", "Upstream error")
	_ = e.Set("type", "upstream_error")
	errObj.SetRaw("error", e.Bytes())
	b, _ := errObj.Encode(jsonedit.Starlette)
	return status, b
}

// ResponseStoreConfig returns the response store configuration.
func (s Settings) ResponseStoreConfig() respstore.Config {
	return respstore.Config{
		MaxEntries: s.ResponsesStoreMaxEntries,
		TTLSec:     s.ResponsesStoreTTLSec,
		MaxBytes:   s.ResponsesStoreMaxBytes,
	}
}

// OpenRouterPolicy is the complete OpenRouter policy including settings and dependencies.
type OpenRouterPolicy struct {
	Settings   Settings
	Compat     *responses.Compat
	Store      *respstore.Store
	ModelLocal *model.Local
	Pool       interface {
		TotalKeys() int
		AvailableKeys() int
	}
	Metrics       *metrics.Recorder
	Env           func(string) string
	Tracker       *httpx.Tracker
	Observe       func(model.Observation)
	ProbeUpstream func(ctx context.Context, modelID string) (string, error) // For context recovery layer-3
}

// NewOpenRouterPolicy builds the complete policy from Settings and dependencies.
func NewOpenRouterPolicy(p OpenRouterPolicy) *OpenRouterPolicy {
	if p.Compat == nil {
		p.Compat = responses.NewCompat(p.Env, p.Settings.CompatProbeTTLSec, nil)
	}
	if p.Store == nil {
		p.Store = respstore.New(p.Settings.ResponseStoreConfig())
	}
	return &p
}

// ToProxyPolicy converts to proxy.Policy.
func (p *OpenRouterPolicy) ToProxyPolicy() proxy.Policy {
	return Policy(p.Settings, p.Compat, p.Store, p.ModelLocal, p.Pool)
}
