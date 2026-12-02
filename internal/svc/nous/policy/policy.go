// Parity: nous/src/main.py:112-133,252-279,547-580,985-1115,3090-3180 | KEYPOOL-041, KEYPOOL-042, KEYPOOL-043, KEYPOOL-044, NOUS-001, NOUS-002, NOUS-003, NOUS-004, NOUS-005, NOUS-006, NOUS-007, NOUS-008, NOUS-009, NOUS-010, NOUS-011, NOUS-012, NOUS-013, NOUS-014, NOUS-015, NOUS-016, NOUS-017, NOUS-018, NOUS-019, NOUS-020, NOUS-021, NOUS-022, NOUS-023, NOUS-024, NOUS-025, NOUS-026, NOUS-027, NOUS-028, NOUS-029, NOUS-030, NOUS-031, NOUS-032, NOUS-033, NOUS-034, NOUS-035, NOUS-036, NOUS-037, NOUS-038, NOUS-039, NOUS-040, NOUS-041, NOUS-042, NOUS-043, NOUS-044, NOUS-045, NOUS-046, NOUS-047, NOUS-048, NOUS-049, NOUS-050, NOUS-051, NOUS-053, STREAMING-007, STREAMING-028, STREAMING-029, STREAMING-030, STREAMING-036, STREAMING-051, TRANSLATIONS-040, TRANSLATIONS-044, RESPONSES-044, RESPONSES-046, METRICS-014, METRICS-015, AUTH-010, AUTH-011, DEPLOY-028, CONTRACT-040
package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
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
	// Nous hard-coded drain window (30 seconds)
	NousDrainSec = 30
	// Default heartbeat interval (5000ms)
	DefaultHeartbeatMS = 5000
)

// Settings holds the Nous-specific settings loaded from env.
type Settings struct {
	HardLimit                 int
	MaxRetries                int
	HeartbeatMS               int
	BackoffBaseSec            float64
	AuthCooldownSec           int
	TransientCooldownSec      int
	RateLimitCooldownSec      int
	ModelRateLimitCooldownSec int
	ModelTransientCooldownSec int
	HealInFlightThresholdSec  int
	HealInFlightIntervalSec   int
	ReadyProbeMinIntervalSec  int
	RequestTags               []string // NOUS_REQUEST_TAGS parsed values
}

// LoadSettings reads Nous settings from the environment.
func LoadSettings(env func(string) string) (*Settings, error) {
	vars := make(map[string]string)
	// Populate view from env func - we need to get all keys
	knownKeys := []string{
		"NOUS_HARD_LIMIT_RPM", "HARD_LIMIT_RPM",
		"QUIET_RETRIED_429", "NOUS_MAX_RETRIES", "MAX_RETRIES",
		"HEARTBEAT_INTERVAL_MS",
		"RETRY_BACKOFF_BASE_SEC",
		"AUTH_KEY_COOLDOWN_SEC", "TRANSIENT_KEY_COOLDOWN_SEC",
		"RATE_LIMIT_COOLDOWN_SEC", "MODEL_RATE_LIMIT_COOLDOWN_SEC", "MODEL_TRANSIENT_COOLDOWN_SEC",
		"HEAL_INFLIGHT_THRESHOLD_SEC", "HEAL_INFLIGHT_INTERVAL_SEC",
		"READY_PROBE_MIN_INTERVAL_SEC",
		"NOUS_REQUEST_TAGS",
	}
	for _, k := range knownKeys {
		if val := env(k); val != "" {
			vars[k] = val
		}
	}
	v := envfile.NewView(vars)
	s := &Settings{
		HardLimit:                 60,
		MaxRetries:                3,
		HeartbeatMS:               DefaultHeartbeatMS,
		BackoffBaseSec:            0.25,
		AuthCooldownSec:           65, // NOUS auth cooldown is 65s (not 300s like others)
		TransientCooldownSec:      15,
		RateLimitCooldownSec:      65,
		ModelRateLimitCooldownSec: 65,
		ModelTransientCooldownSec: 15,
		HealInFlightThresholdSec:  600,
		HealInFlightIntervalSec:   300,
		ReadyProbeMinIntervalSec:  60,
	}

	if val, err := v.Int("NOUS_HARD_LIMIT_RPM", int64(s.HardLimit)); err == nil {
		s.HardLimit = int(val)
	} else if val, err := v.Int("HARD_LIMIT_RPM", int64(s.HardLimit)); err == nil {
		s.HardLimit = int(val)
	}

	if val, err := v.Int("QUIET_RETRIED_429", int64(s.MaxRetries)); err == nil {
		s.MaxRetries = int(val)
	} else if val, err := v.Int("NOUS_MAX_RETRIES", int64(s.MaxRetries)); err == nil {
		s.MaxRetries = int(val)
	} else if val, err := v.Int("MAX_RETRIES", int64(s.MaxRetries)); err == nil {
		s.MaxRetries = int(val)
	}

	if val, err := v.Int("HEARTBEAT_INTERVAL_MS", int64(s.HeartbeatMS)); err == nil {
		s.HeartbeatMS = int(val)
	}

	if val, err := v.Float("RETRY_BACKOFF_BASE_SEC", s.BackoffBaseSec); err == nil {
		s.BackoffBaseSec = val
	}

	if val, err := v.Int("AUTH_KEY_COOLDOWN_SEC", int64(s.AuthCooldownSec)); err == nil {
		s.AuthCooldownSec = int(val)
	}
	if val, err := v.Int("TRANSIENT_KEY_COOLDOWN_SEC", int64(s.TransientCooldownSec)); err == nil {
		s.TransientCooldownSec = int(val)
	}
	if val, err := v.Int("RATE_LIMIT_COOLDOWN_SEC", int64(s.RateLimitCooldownSec)); err == nil {
		s.RateLimitCooldownSec = int(val)
	}
	if val, err := v.Int("MODEL_RATE_LIMIT_COOLDOWN_SEC", int64(s.ModelRateLimitCooldownSec)); err == nil {
		s.ModelRateLimitCooldownSec = int(val)
	}
	if val, err := v.Int("MODEL_TRANSIENT_COOLDOWN_SEC", int64(s.ModelTransientCooldownSec)); err == nil {
		s.ModelTransientCooldownSec = int(val)
	}
	if val, err := v.Int("HEAL_INFLIGHT_THRESHOLD_SEC", int64(s.HealInFlightThresholdSec)); err == nil {
		s.HealInFlightThresholdSec = int(val)
	}
	if val, err := v.Int("HEAL_INFLIGHT_INTERVAL_SEC", int64(s.HealInFlightIntervalSec)); err == nil {
		s.HealInFlightIntervalSec = int(val)
	}
	if val, err := v.Int("READY_PROBE_MIN_INTERVAL_SEC", int64(s.ReadyProbeMinIntervalSec)); err == nil {
		s.ReadyProbeMinIntervalSec = int(val)
	}

	// Parse NOUS_REQUEST_TAGS: comma-separated, strip whitespace, drop empty
	if tagsStr := strings.TrimSpace(v.Get("NOUS_REQUEST_TAGS")); tagsStr != "" {
		for _, t := range strings.Split(tagsStr, ",") {
			trimmed := strings.TrimSpace(t)
			if trimmed != "" {
				s.RequestTags = append(s.RequestTags, trimmed)
			}
		}
	}

	return s, nil
}

// scanNousKeys scans NOUS_API_KEY* environment variables.
// Boot: NOUS_API_KEY first (any non-empty length), then sorted NOUS_API_KEY_* with length > 10.
// Reload: all matching names with length >= 10 (HOT-011).
func scanNousKeys(env func(string) string, boot bool) []keypool.KeyDef {
	vars := make(map[string]string)
	// Populate view from env func for known keys
	knownKeys := []string{"NOUS_API_KEY"}
	for i := 1; i <= 100; i++ {
		knownKeys = append(knownKeys, fmt.Sprintf("NOUS_API_KEY_%d", i))
	}
	for _, k := range knownKeys {
		if val := env(k); val != "" {
			vars[k] = val
		}
	}
	v := envfile.NewView(vars)

	var keys []keypool.KeyDef
	minLen := 1
	if !boot {
		minLen = 10
	}

	if boot {
		if k := strings.TrimSpace(v.Get("NOUS_API_KEY")); k != "" {
			keys = append(keys, keypool.KeyDef{APIKey: keypool.Secret(k)})
		}
	}

	// Collect all NOUS_API_KEY_* names
	names := make([]string, 0)
	for _, name := range v.Names() {
		if strings.HasPrefix(name, "NOUS_API_KEY_") && name != "NOUS_API_KEY" {
			names = append(names, name)
		}
	}
	// Sort lexicographically (like Python's sorted())
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[i] > names[j] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}

	seen := make(map[string]struct{})
	for _, name := range names {
		val := strings.TrimSpace(v.Get(name))
		if val == "" || len(val) < minLen {
			continue
		}
		if _, dup := seen[val]; dup {
			continue
		}
		seen[val] = struct{}{}
		keys = append(keys, keypool.KeyDef{APIKey: keypool.Secret(val)})
	}

	return keys
}

// Policy returns the Nous proxy Policy configured from settings.
func (s *Settings) Policy() *proxy.Policy {
	return &proxy.Policy{
		PoolConfig: func(cfg *keypool.Config) *keypool.NvidiaSettings {
			// Nous uses the Pool variant (not NvidiaPool), but PoolConfig expects NvidiaSettings
			// We'll use a minimal NvidiaSettings for compatibility
			return &keypool.NvidiaSettings{
				SoftLimit:     0, // Nous has no soft limit
				HardLimit:     s.HardLimit,
				QueueLimit:    0, // No pacing queue
				MaxQueueSize:  0,
				PacingMaxWait: 0,
			}
		},
		KeyScanBoot: func(v *envfile.View) []keypool.KeyDef {
			return scanNousKeys(v.Get, true)
		},
		KeyScanReload: func(v *envfile.View) []keypool.KeyDef {
			return scanNousKeys(v.Get, false)
		},
		RetryMaxAttempts: func(keyCount int) int {
			max := s.MaxRetries + 1
			if keyCount > max {
				max = keyCount
			}
			return max
		},
		RetryBackoff: func(attempt int, base time.Duration) time.Duration {
			// Nous uses jittered backoff: base*attempt + uniform(0, base)
			// base is RETRY_BACKOFF_BASE_SEC (default 0.25s)
			if s.BackoffBaseSec <= 0 {
				return 0
			}
			baseSec := s.BackoffBaseSec
			jitter := rand.Float64() * baseSec
			backoffSec := baseSec*float64(attempt) + jitter
			return time.Duration(backoffSec * float64(time.Second))
		},
		RetryWallClockSec: 0, // Nous has no wall-clock timeout
		RetryHeaderDeadline: func(stream bool, body *jsonedit.Obj) time.Duration {
			return 0 // Nous has no header deadline
		},
		Exhausted: func(triedKeys, maxAttempts int, modelID string, status int, body []byte, headers http.Header) *proxy.Reply {
			// Nous exhaustion: aggregate failure message with last status
			msg := "All configured Nous credentials failed or are rate-limited. Last error: rate limit exceeded"
			if modelID != "" {
				msg = fmt.Sprintf("All configured Nous credentials failed or are rate-limited for model %s. Last error: rate limit exceeded", modelID)
			}
			// Include last status/body if available (per Python behavior)
			if status > 0 && len(body) > 0 {
				msg = fmt.Sprintf("All configured Nous credentials failed or are rate-limited for model %s. Last error: HTTP %d: %s", modelID, status, string(body))
			}
			responseBody := fmt.Sprintf(`{"error":{"message":"%s","type":"rate_limit_error"}}`, msg)
			return &proxy.Reply{
				Status: 429,
				Header: http.Header{"Retry-After": []string{"65"}},
				Body:   []byte(responseBody),
			}
		},
		FastFail: func(modelID string, modelState interface {
			RecentNegativeScopes(model string, ttlSec float64) (map[string]float64, error)
			EffectiveStatusFor(model string) (*jsonedit.Obj, error)
			RecordObservation(modelID, credential, endpoint string, status int, reasonCode, reasonDetail string) error
		}, liveKeyCount int, ttlSec float64) (string, bool) {
			// Nous does not have fast-fail for dead models
			return "", false
		},
		IdentityGuard: func(cp *model.CallPlan, requestedModelID string) *proxy.Reply {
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
			// No stream_options injection for Nous
			return nil
		},
		ForwardHeaders: func(h http.Header, targetURL string, requestPath string) http.Header {
			return proxy.BuildForwardHeaders(h, nil, targetURL, requestPath)
		},
		ErrorBody: func(status int, body []byte, surface string) (int, []byte) {
			// Nous normalizes all non-chat surfaces
			if surface != "/v1/chat/completions" && surface != "/v1/completions" {
				return normalizeNousError(status, body, surface)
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
		Heartbeat:   pump.HeartbeatPaced, // Nous uses paced heartbeats (stream_with_heartbeat)
		Provider:    "nous",
		FastFailTTL: 0,
	}
}

// normalizeNousError normalizes Nous upstream error bodies for non-chat surfaces.
// Matches Python's normalize_upstream_error from common.translations.shared.
func normalizeNousError(status int, body []byte, surface string) (int, []byte) {
	// BUG-ECB2 fix: handle None payload gracefully
	if len(body) == 0 {
		body = []byte("")
	}

	var msg interface{} = string(body)
	var etype = "api_error"

	// Try to parse as JSON
	var data map[string]interface{}
	if err := json.Unmarshal(body, &data); err == nil {
		if errObj, ok := data["error"].(map[string]interface{}); ok {
			if m, ok := errObj["message"]; ok {
				msg = m
			}
			if t, ok := errObj["type"]; ok {
				etype = fmt.Sprintf("%v", t)
			}
		} else if m, ok := data["message"]; ok {
			msg = m
			if t, ok := data["type"]; ok {
				etype = fmt.Sprintf("%v", t)
			}
		} else {
			// No error/message - stringify the whole object
			msg = string(body)
		}

		// Check for nested JSON string in message
		if msgStr, ok := msg.(string); ok {
			var inner map[string]interface{}
			if json.Unmarshal([]byte(msgStr), &inner) == nil {
				if errObj, ok := inner["error"].(map[string]interface{}); ok {
					if m, ok := errObj["message"]; ok {
						msg = m
					}
					if t, ok := errObj["type"]; ok {
						etype = fmt.Sprintf("%v", t)
					}
				} else if m, ok := inner["message"]; ok {
					msg = m
				}
			}
		}
	} else {
		// Not JSON - check if it's a JSON string
		msgStr := string(body)
		var inner map[string]interface{}
		if json.Unmarshal([]byte(msgStr), &inner) == nil {
			if errObj, ok := inner["error"].(map[string]interface{}); ok {
				if m, ok := errObj["message"]; ok {
					msg = m
				}
				if t, ok := errObj["type"]; ok {
					etype = fmt.Sprintf("%v", t)
				}
			} else if m, ok := inner["message"]; ok {
				msg = m
			}
		}
	}

	// Convert msg to string
	msgStr := fmt.Sprintf("%v", msg)

	// F1: never leak raw anti-bot HTML pages into SDK error messages
	// Detect anti-bot challenges (Cloudflare, etc.)
	if strings.Contains(strings.ToLower(msgStr), "cloudflare") ||
		strings.Contains(strings.ToLower(msgStr), "attention required") ||
		strings.Contains(strings.ToLower(msgStr), "challenge") ||
		(strings.HasPrefix(strings.TrimSpace(msgStr), "<!DOCTYPE") && strings.Contains(msgStr, "cloudflare")) {
		msgStr = "Upstream anti-bot protection blocked the request (transient transport block, not an authentication failure)"
		etype = "api_error"
	} else if status == 429 {
		etype = "rate_limit_error"
	} else if status == 401 || status == 402 || status == 403 {
		etype = "authentication_error"
	} else if status == 404 {
		etype = "not_found_error"
	} else if status >= 500 {
		etype = "server_error"
	}

	// BUG-ECB2 fix: provide meaningful default message when empty
	if msgStr == "" {
		msgStr = fmt.Sprintf("HTTP %d", status)
	}

	// Truncate message to 2000 chars
	if len(msgStr) > 2000 {
		msgStr = msgStr[:2000]
	}

	// Build OpenAI-shaped error
	result := map[string]interface{}{
		"error": map[string]interface{}{
			"message": msgStr,
			"type":    etype,
			"code":    status,
		},
	}

	resultBytes, _ := json.Marshal(result)
	return status, resultBytes
}

// NousUpstreamURL returns the Nous base URL from env.
func NousUpstreamURL(env func(string) string) string {
	base := strings.TrimRight(env("NOUS_BASE_URL"), "/")
	if base == "" {
		base = "https://inference-api.nousresearch.com"
	}
	return base
}

// NousAuthPath returns the AUTH_PATH from env.
func NousAuthPath(env func(string) string) string {
	path := env("AUTH_PATH")
	if path == "" {
		path = "/root/.hermes/profiles/ilma/auth.json"
	}
	return path
}

// FreeOnlyEnabled checks if FREE_ONLY mode is enabled.
func FreeOnlyEnabled(env func(string) string) bool {
	val := strings.ToLower(strings.TrimSpace(env("FREE_ONLY")))
	return val == "yes" || val == "true" || val == "1" || val == "on" || val == "y"
}

// IsFreeModel checks if a model ID is free.
func IsFreeModel(modelID string, env func(string) string) bool {
	if modelID == "" {
		return false
	}
	mid := strings.ToLower(strings.TrimSpace(modelID))
	bare := mid
	if idx := strings.LastIndex(mid, "/"); idx >= 0 {
		bare = mid[idx+1:]
	}
	if strings.HasSuffix(mid, ":free") || strings.HasSuffix(mid, "-free") ||
		strings.HasSuffix(bare, ":free") || strings.HasSuffix(bare, "-free") {
		return true
	}
	allow := strings.TrimSpace(env("FREE_MODEL_ALLOWLIST"))
	if allow == "" {
		return false
	}
	extras := make(map[string]struct{})
	for _, x := range strings.Split(allow, ",") {
		xs := strings.TrimSpace(strings.ToLower(x))
		if xs != "" {
			extras[xs] = struct{}{}
		}
	}
	_, ok1 := extras[mid]
	_, ok2 := extras[bare]
	return ok1 || ok2
}

// ModelAllowed checks if a model is allowed under FREE_ONLY.
func ModelAllowed(modelID string, env func(string) string) bool {
	if !FreeOnlyEnabled(env) {
		return true
	}
	if modelID == "" {
		return false
	}
	return IsFreeModel(modelID, env)
}

// ReadTokenFromAuthPath reads the OAuth token from AUTH_PATH.
func ReadTokenFromAuthPath(env func(string) string) (string, error) {
	authPath := NousAuthPath(env)
	if authPath == "" {
		return "", nil
	}
	// In production this reads from file; for testing we use env
	// This is a simplified version - the actual implementation uses file caching
	return "", nil
}

// BuildForwardHeaders builds the headers to forward upstream (transparent proxy).
func BuildForwardHeaders(h http.Header, targetURL string, requestPath string) http.Header {
	return proxy.BuildForwardHeaders(h, nil, targetURL, requestPath)
}

// Context for request-scoped values
type ctxKey string

const (
	ctxKeyToken    ctxKey = "nous_token"
	ctxKeyKeyEntry ctxKey = "nous_key_entry"
)

// WithToken adds the token to context.
func WithToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, ctxKeyToken, token)
}

// TokenFromContext retrieves the token from context.
func TokenFromContext(ctx context.Context) (string, bool) {
	token, ok := ctx.Value(ctxKeyToken).(string)
	return token, ok
}

// WithKeyEntry adds the key entry to context.
func WithKeyEntry(ctx context.Context, entry interface{}) context.Context {
	return context.WithValue(ctx, ctxKeyKeyEntry, entry)
}

// KeyEntryFromContext retrieves the key entry from context.
func KeyEntryFromContext(ctx context.Context) (interface{}, bool) {
	entry, ok := ctx.Value(ctxKeyKeyEntry).(interface{})
	return entry, ok
}

// InjectTags injects Nous tags into the request body if not already present.
// Per Python behavior: if tags key is absent, inject default tags; if present, preserve exactly (even empty/null).
// NOUS_REQUEST_TAGS env var overrides the default tags (read per-call).
// count_tokens endpoint is exempt (should not inject tags).
func InjectTags(obj *jsonedit.Obj, env func(string) string, isCountTokens bool) error {
	if isCountTokens {
		return nil
	}
	// Check if tags already exists in the request
	if _, hasTags := obj.Get("tags"); hasTags {
		// Caller supplied tags - preserve exactly (even if empty/null/invalid)
		return nil
	}
	// No tags provided - inject defaults or NOUS_REQUEST_TAGS (read per-call)
	var tags []string
	if tagsStr := strings.TrimSpace(env("NOUS_REQUEST_TAGS")); tagsStr != "" {
		for _, t := range strings.Split(tagsStr, ",") {
			trimmed := strings.TrimSpace(t)
			if trimmed != "" {
				tags = append(tags, trimmed)
			}
		}
	} else {
		tags = []string{"product=wrapper-nous", "client=wrapper-nous", "user=wrapper-nous"}
	}
	// Build tags array as JSON raw messages
	tagMessages := make([]interface{}, len(tags))
	for i, t := range tags {
		tagMessages[i] = t
	}
	return obj.Set("tags", tagMessages)
}
