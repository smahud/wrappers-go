// Parity: nvidia-python/src/main.py:4305-4618,4722-4883; nvidia-python/src/key_pool.py:438-627 | AUTH-019, AUTH-020, AUTH-040, KEYPOOL-019, KEYPOOL-020, KEYPOOL-021, KEYPOOL-022, KEYPOOL-023, KEYPOOL-025, KEYPOOL-026, KEYPOOL-029, KEYPOOL-030, KEYPOOL-050, HOT-017, NVIDIA-015, NVIDIA-016, NVIDIA-025, NVIDIA-026, NVIDIA-027, NVIDIA-030, NVIDIA-031, NVIDIA-032, TRANSLATIONS-048, STREAMING-010, STREAMING-011, STREAMING-034, RESPONSES-029, RESPONSES-030, MODEL-044, MODEL-047, CONTRACT-008, CONTRACT-013, CONTRACT-034, CONTRACT-044, CONTRACT-047
package policy

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/pump"
)

const (
	// PRE_RESPONSE_TIMEOUT_MS is the pre-response timeout in milliseconds (300s = 300000ms)
	PRE_RESPONSE_TIMEOUT_MS = 300000
)

// Settings holds the NVIDIA-specific settings loaded from env.
type Settings struct {
	SoftLimit       int
	HardLimit       int
	QueueLimit      float64
	MaxQueueSize    int
	PacingMaxWait   float64
	MaxRetries      int
	WallClockSec    float64
	HeadersTimeout  float64
	FastFailEnabled bool
	FastFailTTL     float64
	HeartbeatMS     int
}

// LoadSettings reads NVIDIA settings from the environment view.
func LoadSettings(v *envfile.View) (*Settings, error) {
	s := &Settings{
		SoftLimit:       30,
		HardLimit:       40,
		QueueLimit:      60,
		MaxQueueSize:    1000,
		PacingMaxWait:   600,
		MaxRetries:      3,
		WallClockSec:    600,
		HeadersTimeout:  60,
		FastFailEnabled: true,
		FastFailTTL:     300,
		HeartbeatMS:     5000,
	}

	var err error
	if val, err := v.Int("NVIDIA_SOFT_LIMIT_RPM", int64(s.SoftLimit)); err != nil {
		if val, err := v.Int("SOFT_LIMIT_RPM", int64(s.SoftLimit)); err == nil {
			s.SoftLimit = int(val)
		}
	} else {
		s.SoftLimit = int(val)
	}
	if val, err := v.Int("NVIDIA_HARD_LIMIT_RPM", int64(s.HardLimit)); err != nil {
		if val, err := v.Int("HARD_LIMIT_RPM", int64(s.HardLimit)); err == nil {
			s.HardLimit = int(val)
		}
	} else {
		s.HardLimit = int(val)
	}
	if s.QueueLimit, err = v.Float("NVIDIA_QUEUE_LIMIT_RPS", s.QueueLimit); err != nil {
		s.QueueLimit, _ = v.Float("QUEUE_LIMIT_RPS", s.QueueLimit)
	}
	if val, err := v.Int("NVIDIA_MAX_QUEUE_SIZE", int64(s.MaxQueueSize)); err != nil {
		if val, err := v.Int("MAX_QUEUE_SIZE", int64(s.MaxQueueSize)); err == nil {
			s.MaxQueueSize = int(val)
		}
	} else {
		s.MaxQueueSize = int(val)
	}
	if s.PacingMaxWait, err = v.Float("NVIDIA_PACING_MAX_WAIT_SEC", s.PacingMaxWait); err != nil {
		s.PacingMaxWait, _ = v.Float("PACING_MAX_WAIT_SEC", s.PacingMaxWait)
	}
	// Use QUIET_RETRIED_429 as primary (matches Python), with NVIDIA_MAX_RETRIES and MAX_RETRIES as fallbacks
	if val, err := v.Int("QUIET_RETRIED_429", int64(s.MaxRetries)); err != nil {
		if val, err := v.Int("NVIDIA_MAX_RETRIES", int64(s.MaxRetries)); err != nil {
			if val, err := v.Int("MAX_RETRIES", int64(s.MaxRetries)); err == nil {
				s.MaxRetries = int(val)
			}
		} else {
			s.MaxRetries = int(val)
		}
	} else {
		s.MaxRetries = int(val)
	}
	if s.WallClockSec, err = v.Float("REQUEST_RETRY_WALLCLOCK_SEC", s.WallClockSec); err != nil {
		// Already have default
	}
	if s.HeadersTimeout, err = v.Float("STREAM_HEADERS_TIMEOUT_SEC", s.HeadersTimeout); err != nil {
		// Already have default
	}
	if val, err := v.Int("HEARTBEAT_INTERVAL_MS", int64(s.HeartbeatMS)); err != nil {
		// Already have default
	} else {
		s.HeartbeatMS = int(val)
	}

	s.FastFailEnabled = envfile.Truthy(v.Get("MODEL_FASTFAIL_ENABLED"))
	if s.FastFailTTL, err = v.Float("MODEL_FASTFAIL_TTL_SEC", s.FastFailTTL); err != nil {
		// Already have default
	}

	return s, nil
}

// Policy returns the NVIDIA proxy Policy configured from settings.
func (s *Settings) Policy() *proxy.Policy {
	return &proxy.Policy{
		PoolConfig: func(cfg *keypool.Config) *keypool.NvidiaSettings {
			return &keypool.NvidiaSettings{
				SoftLimit:     s.SoftLimit,
				HardLimit:     s.HardLimit,
				QueueLimit:    s.QueueLimit,
				MaxQueueSize:  s.MaxQueueSize,
				PacingMaxWait: s.PacingMaxWait,
			}
		},
		KeyScanBoot: func(v *envfile.View) []keypool.KeyDef {
			return scanNvidiaKeys(v, true)
		},
		KeyScanReload: func(v *envfile.View) []keypool.KeyDef {
			return scanNvidiaKeys(v, false)
		},
		RetryMaxAttempts: func(keyCount int) int {
			max := s.MaxRetries + 1
			if keyCount > max {
				max = keyCount
			}
			return max
		},
		RetryBackoff: func(attempt int, base time.Duration) time.Duration {
			// NVIDIA uses pacing queue wait, not exponential backoff
			return 0
		},
		RetryWallClockSec: s.WallClockSec,
		RetryHeaderDeadline: func(stream bool, body *jsonedit.Obj) time.Duration {
			if !stream {
				return 0
			}
			if s.HeadersTimeout <= 0 {
				return 0
			}
			base := time.Duration(s.HeadersTimeout) * time.Second
			// Estimate prefill time from body size - use JSON-serialized length like Python's json.dumps
			var estTokens float64 = 4096
			if body != nil {
				// Python uses json.dumps(body) which includes whitespace; body.Bytes() is compact.
				// Use a reasonable approximation: compact JSON * 1.2 for typical whitespace overhead
				estTokens = float64(len(body.Bytes())) * 1.2 / 4.0
			}
			prefillSec := estTokens / 13000.0
			minCap := base                                                      // 60s (HeadersTimeout)
			maxCap := time.Duration(PRE_RESPONSE_TIMEOUT_MS/1000) * time.Second // 300s
			calculated := time.Duration(prefillSec+20.0) * time.Second
			if calculated < minCap {
				calculated = minCap
			}
			if calculated > maxCap {
				calculated = maxCap
			}
			return calculated
		},
		Exhausted: func(triedKeys, maxAttempts int, modelID string) *proxy.Reply {
			return &proxy.Reply{
				Status: 429,
				Header: http.Header{"Retry-After": []string{"30"}},
				Body:   ExhaustionBody(modelID),
			}
		},
		FastFail: func(modelID string, modelState interface {
			RecentNegativeScopes(model string, ttlSec float64) map[string]float64
			EffectiveStatusFor(model string) map[string]interface{}
			RecordObservation(modelID, credential, endpoint string, status int, reasonCode, reasonDetail string)
		}, liveKeyCount int, ttlSec float64) (string, bool) {
			if modelID == "" || modelState == nil || liveKeyCount == 0 {
				return "", false
			}
			negatives := modelState.RecentNegativeScopes(modelID, ttlSec)
			if len(negatives) >= liveKeyCount && len(negatives) > 0 {
				// Find newest age (minimum age = most recent observation)
				// Python uses min(negatives.values()) since age is time since observation
				newestAge := math.MaxFloat64
				for _, age := range negatives {
					if age < newestAge {
						newestAge = age
					}
				}
				return string(FastFail404Body(modelID, len(negatives), newestAge)), true
			}
			return "", false
		},
		IdentityGuard: func(cp *model.CallPlan, requestedModelID string) *proxy.Reply {
			// Check for model substitution - compare provider model ID against original requested model ID
			if cp.Model.ProviderModelID != requestedModelID {
				return &proxy.Reply{
					Status: 500,
					Header: http.Header{},
					Body:   []byte(`{"error":{"message":"Model identity changed during call-plan resolution","type":"server_error","code":"MODEL_ID_MUTATION"}}`),
				}
			}
			return nil
		},
		BodyEdit: func(obj *jsonedit.Obj, cp *model.CallPlan, pol *proxy.Policy) error {
			// Set the exact model field
			if err := obj.Set("model", cp.Model.ProviderModelID); err != nil {
				return err
			}
			// Map max_completion_tokens -> max_tokens for non-chat paths when max_tokens is absent
			// This matches Python's _prepare_proxy_body (main.py:4282-4288)
			// cp.Path is the upstream path (e.g., "/v1/chat/completions", "/v1/embeddings")
			if cp.Path != "/v1/chat/completions" && cp.Path != "/v1/completions" {
				if maxCompTok, ok := obj.Get("max_completion_tokens"); ok {
					if _, hasMaxTokens := obj.Get("max_tokens"); !hasMaxTokens {
						if err := obj.Set("max_tokens", maxCompTok); err != nil {
							return err
						}
						obj.Delete("max_completion_tokens")
					}
				}
			}
			// stream_options only when telemetry env is truthy
			// This is handled by the handler based on env
			return nil
		},
		ForwardHeaders: func(h http.Header, targetURL string, requestPath string) http.Header {
			return proxy.BuildForwardHeaders(h, nil, targetURL, requestPath)
		},
		ErrorBody: func(status int, body []byte, surface string) (int, []byte) {
			// NVIDIA normalizes non-chat surfaces (embeddings, ranking, images, etc.)
			// surface is the request path like "/v1/chat/completions", "/v1/embeddings", etc.
			if surface != "/v1/chat/completions" && surface != "/v1/completions" {
				return normalizeUpstreamError(status, body, surface)
			}
			return status, body
		},
		ResponsesMode: func(v *envfile.View) string {
			mode := strings.ToLower(v.Get("RESPONSES_UPSTREAM_MODE"))
			switch mode {
			case "native", "chat", "auto":
				return mode
			default:
				return "auto"
			}
		},
		CompatLayer: func(v *envfile.View) int {
			val, _ := v.Int("COMPATIBILITY_LAYER", 0)
			if val < 0 {
				val = 0
			}
			if val > 3 {
				val = 3
			}
			return int(val)
		},
		Heartbeat:   pump.HeartbeatBoundary,
		Provider:    "nvidia",
		FastFailTTL: s.FastFailTTL,
	}
}

// scanNvidiaKeys scans NVIDIA_API_KEY* environment variables.
func scanNvidiaKeys(v *envfile.View, boot bool) []keypool.KeyDef {
	var keys []keypool.KeyDef
	minLen := 1
	if boot {
		minLen = 8 // Boot requires at least 8 chars
	}
	// NVIDIA keys are NVIDIA_API_KEY, NVIDIA_API_KEY_1, NVIDIA_API_KEY_2, ...
	// Also support bare API_KEY, API_KEY_1 for compatibility
	prefixes := []string{"NVIDIA_API_KEY", "API_KEY"}
	for _, prefix := range prefixes {
		// First check the base name (no digit suffix)
		if val := v.Get(prefix); val != "" && len(val) >= minLen {
			if boot {
				// Boot: skip base name (no digit suffix in env var name)
			} else {
				keys = append(keys, keypool.KeyDef{APIKey: keypool.Secret(val)})
			}
		}
		// Then numbered variants (have digit suffix in env var name)
		for i := 1; i <= 100; i++ {
			key := fmt.Sprintf("%s_%d", prefix, i)
			if val := v.Get(key); val != "" && len(val) >= minLen {
				keys = append(keys, keypool.KeyDef{APIKey: keypool.Secret(val)})
			}
		}
	}
	return keys
}

// normalizeUpstreamError normalizes NVIDIA upstream error bodies for non-chat surfaces.
// Matches Python's _normalize_upstream_error (main.py:2053-2074).
func normalizeUpstreamError(status int, body []byte, surface string) (int, []byte) {
	// Convert upstream NIM errors to OpenAI-compatible format
	if len(body) == 0 {
		return status, body
	}

	var data map[string]interface{}
	if err := json.Unmarshal(body, &data); err != nil {
		// Not JSON, wrap in error format
		return status, []byte(fmt.Sprintf(`{"error":{"message":"%s","type":"api_error","code":%d}}`, strings.ReplaceAll(string(body), `"`, `\"`), status))
	}

	// Ensure error object exists
	if _, ok := data["error"].(map[string]interface{}); !ok {
		if status >= 400 {
			detail := data["detail"]
			if detail == nil {
				detail = data["message"]
			}
			if detail == nil {
				detail = fmt.Sprintf("HTTP %d", status)
			}
			data = map[string]interface{}{
				"error": map[string]interface{}{
					"message": fmt.Sprintf("%v", detail),
					"type":    "api_error",
					"code":    status,
				},
			}
		}
	}

	// Special handling for 404
	if status == 404 {
		errObj, _ := data["error"].(map[string]interface{})
		msg := ""
		if errObj != nil {
			if m, ok := errObj["message"].(string); ok {
				msg = m
			}
		}
		lower := strings.ToLower(msg)
		// NVIDIA's account-scoped function miss must remain visible to the caller
		if strings.Contains(lower, "not found for account") || (strings.Contains(lower, "function") && strings.Contains(lower, "for account")) {
			// Return as-is
			result, _ := json.Marshal(data)
			return status, result
		}
		if strings.Contains(lower, "page not found") || strings.Contains(lower, "route") {
			// Convert to invalid_request_error
			data = map[string]interface{}{
				"error": map[string]interface{}{
					"message": fmt.Sprintf("Model not found at upstream provider"),
					"type":    "invalid_request_error",
					"code":    "model_not_found",
				},
			}
			result, _ := json.Marshal(data)
			return 400, result
		}
	}

	result, _ := json.Marshal(data)
	return status, result
}

// ExhaustionBody returns the standard NVIDIA exhaustion response body.
func ExhaustionBody(modelID string) []byte {
	return []byte(fmt.Sprintf(`{"error":{"message":"All API keys exhausted or rate-limited for model %s","type":"rate_limit_error"}}`, modelID))
}

// WallClockTimeoutBody returns the 504 UPSTREAM_WALLCLOCK response body.
func WallClockTimeoutBody(modelID string, elapsedSec, attempts int) []byte {
	return []byte(fmt.Sprintf(`{"error":{"message":"Upstream timeout: model %s did not respond within %ds across %d attempt(s). The provider endpoint appears unresponsive right now.","type":"api_error","code":"UPSTREAM_WALLCLOCK"}}`, modelID, elapsedSec, attempts))
}

// DeadModel404Body returns the R-DEAD3 synthesized 404 response body.
func DeadModel404Body(modelID string, misses, attempts int) []byte {
	msg := "Model " + modelID + " is not deployed on any configured account (" + fmt.Sprintf("%d", misses) + " distinct credentials just returned 404 Not Found in this request). It cannot be served by this endpoint — pick a model with available=true in /v1/models."
	return []byte(fmt.Sprintf(`{"error":{"message":"%s","type":"not_found_error","code":"MODEL_NOT_DEPLOYED_ON_ANY_ACCOUNT"}}`, msg))
}

// FastFail404Body returns the R-DEAD1 fast-fail 404 response body.
func FastFail404Body(modelID string, negativeScopes int, newestAgeSec float64) []byte {
	msg := fmt.Sprintf("Model %s is not deployed on any configured account (%d distinct credentials/accounts returned 404 Not Found, newest observation %ds ago). It cannot be served by this endpoint — pick a model with available=true in /v1/models.", modelID, negativeScopes, int(newestAgeSec))
	return []byte(fmt.Sprintf(`{"error":{"message":"%s","type":"not_found_error","code":"MODEL_NOT_DEPLOYED_ON_ANY_ACCOUNT"}}`, msg))
}
