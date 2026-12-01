// Parity: common/translations/shared.py:370-464; openrouter/src/key_pool.py:71-137,237-270; nous/src/main.py:162-217,362-384 | KEYPOOL-035, KEYPOOL-040, KEYPOOL-045, CONTRACT-011, CONTRACT-012
package errclass

import "strings"

// EnvFunc is a call-time environment lookup (envfile.Current().Lookup in
// production, a map in tests). A nil EnvFunc means "nothing is set".
type EnvFunc func(name string) (string, bool)

// EnvInt reads an integer variable with Python int() grammar. A missing
// variable yields def; an unparseable value also yields def (the original
// raises ValueError there, which only ever surfaced as an HTTP 500 for a
// malformed operator setting; the deviation is reported in the WP04 hand-off
// notes and is not a contract row).
func EnvInt(env EnvFunc, name string, def int) int {
	if env == nil {
		return def
	}
	v, ok := env(name)
	if !ok {
		return def
	}
	n, ok := pyIntString(v)
	if !ok {
		return def
	}
	if n > 1<<30 {
		return 1 << 30
	}
	if n < -(1 << 30) {
		return -(1 << 30)
	}
	return int(n)
}

// EnvIntChain reads the first set variable of names (os.environ.get(a, os.environ.get(b, d))).
func EnvIntChain(env EnvFunc, def int, names ...string) (int, bool) {
	if env != nil {
		for _, name := range names {
			if v, ok := env(name); ok {
				n, ok := pyIntString(v)
				if !ok {
					return def, false
				}
				if n > 1<<30 {
					n = 1 << 30
				}
				return int(n), true
			}
		}
	}
	return def, true
}

// EnvTruthy mirrors os.environ.get(name, 'false').lower() in ('1','true','yes','on').
func EnvTruthy(env EnvFunc, name string) bool {
	if env == nil {
		return false
	}
	v, ok := env(name)
	if !ok {
		return false
	}
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// Cooldown defaults (seconds) of the three pool variants.
const (
	DefaultRateLimitCooldown = 65  // RATE_LIMIT_COOLDOWN_SEC
	DefaultAuthCooldown      = 300 // AUTH_KEY_COOLDOWN_SEC
	DefaultTransientCooldown = 15  // TRANSIENT_KEY_COOLDOWN_SEC
	DefaultCooldownMax       = 300 // KEY_COOLDOWN_MAX_SEC
)

// ClampCooldown mirrors block(): max(1, min(int(seconds or 1), KEY_COOLDOWN_MAX_SEC)).
func ClampCooldown(seconds int, env EnvFunc) int {
	if seconds == 0 {
		seconds = 1
	}
	max := EnvInt(env, "KEY_COOLDOWN_MAX_SEC", DefaultCooldownMax)
	if seconds > max {
		seconds = max
	}
	if seconds < 1 {
		seconds = 1
	}
	return seconds
}

// ShouldCooldownKey mirrors shared.should_cooldown_key (used by OpenRouter and
// Nous, never by the NVIDIA path; no wrapper may shadow it locally).
func ShouldCooldownKey(status int, p Payload) bool {
	// A 429/404 caused by model capacity must not cool the credential.
	if (status == 429 || status == 404) && LooksModelCapacity(p) {
		return false
	}
	// Anti-bot/Cloudflare transport blocks are not credential failures.
	if (status == 401 || status == 402 || status == 403) && LooksAntiBot(p) {
		return false
	}
	// A 403 describing a model-level restriction is not a credential failure.
	if status == 403 && LooksModelScopedForbidden(p) {
		return false
	}
	switch status {
	case 429, 401, 402, 403:
		return true
	}
	if status == 408 || status == 409 || status >= 500 {
		return true
	}
	// A 200-ish error envelope mentioning rate limits.
	if errObj := p.errObject(); errObj != nil {
		msg := ""
		if m, ok := errObj.get("message"); ok {
			msg = m.pyStr()
		}
		msg = strings.ToLower(msg)
		if strings.Contains(msg, "rate limit") || strings.Contains(msg, "quota") || strings.Contains(msg, "too many requests") {
			return true
		}
	}
	return false
}

// Scope is where a cooldown applies.
type Scope int

// Cooldown scopes.
const (
	ScopeNone  Scope = iota // no cooldown
	ScopeKey                // whole credential
	ScopeModel              // key+model pair only
)

// Plan is the cooldown a failure produces for an OpenRouter or Nous pool.
type Plan struct {
	Scope      Scope
	Seconds    int // unclamped; the pool clamps with ClampCooldown
	Reason     string
	CountsRate bool // block() increments total_429s only for reason "rate_limit"
}

// PlanOpenRouter mirrors openrouter KeyPool.mark_failure. availableKeys is the
// pool's available-key count computed before the block.
func PlanOpenRouter(f Failure, env EnvFunc, availableKeys int) Plan {
	status := f.Status
	retryAfter := f.RetryAfter
	switch {
	case status == 429:
		cd := orDefault(retryAfter, EnvInt(env, "RATE_LIMIT_COOLDOWN_SEC", DefaultRateLimitCooldown))
		return scoped(f.Model, cd, "rate_limit", "rate_limit")
	case status == 401 || status == 403 || status == 402:
		cd := orDefault(retryAfter, EnvInt(env, "AUTH_KEY_COOLDOWN_SEC", DefaultAuthCooldown))
		return Plan{Scope: ScopeKey, Seconds: cd, Reason: "auth_or_quota"}
	case status >= 500 || status == 408 || status == 409:
		cd := orDefault(retryAfter, EnvInt(env, "TRANSIENT_KEY_COOLDOWN_SEC", DefaultTransientCooldown))
		if availableKeys <= 0 && cd > 1 {
			cd = 1
		}
		return scoped(f.Model, cd, "transient", "transient")
	case f.Reason != "":
		// Transport failures (timeout / exception) call mark_failure without
		// model=, so the block is always whole-key (main.py:1442,1449).
		return Plan{Scope: ScopeKey, Seconds: orDefault(retryAfter, 15), Reason: f.Reason, CountsRate: f.Reason == "rate_limit"}
	}
	return Plan{}
}

// PlanNous mirrors nous KeyPool.mark_failure (retry_after is always >= 1 on
// the main path, so the env fallbacks are effectively unused).
func PlanNous(f Failure, env EnvFunc) Plan {
	status := f.Status
	if f.ModelScoped && f.Model != "" {
		if status == 429 {
			return Plan{Scope: ScopeModel, Seconds: orDefault(f.CapacityRetryAfter, EnvInt(env, "RATE_LIMIT_COOLDOWN_SEC", DefaultRateLimitCooldown)), Reason: "model_rate_limit"}
		}
		return Plan{Scope: ScopeModel, Seconds: orDefault(f.CapacityRetryAfter, EnvInt(env, "TRANSIENT_KEY_COOLDOWN_SEC", DefaultTransientCooldown)), Reason: "model_transient"}
	}
	switch {
	case status == 429:
		return Plan{Scope: ScopeKey, Seconds: orDefault(f.RetryAfter, EnvInt(env, "RATE_LIMIT_COOLDOWN_SEC", DefaultRateLimitCooldown)), Reason: "rate_limit", CountsRate: true}
	case status == 401 || status == 402 || status == 403:
		return Plan{Scope: ScopeKey, Seconds: orDefault(f.RetryAfter, EnvInt(env, "AUTH_KEY_COOLDOWN_SEC", DefaultAuthCooldown)), Reason: "auth_or_quota"}
	case status >= 500 || status == 408 || status == 409:
		cd := orDefault(f.RetryAfter, EnvInt(env, "TRANSIENT_KEY_COOLDOWN_SEC", DefaultTransientCooldown))
		if f.Model != "" && status >= 500 {
			return Plan{Scope: ScopeModel, Seconds: cd, Reason: "model_transient"}
		}
		return Plan{Scope: ScopeKey, Seconds: cd, Reason: "transient"}
	}
	return Plan{}
}

func orDefault(v, def int) int {
	if v != 0 {
		return v
	}
	return def
}

// scoped chooses a model-scoped block when a model is known (block_model) and a
// whole-key block otherwise; only the whole-key "rate_limit" block counts a 429.
func scoped(model string, seconds int, reason, keyReason string) Plan {
	if model != "" {
		return Plan{Scope: ScopeModel, Seconds: seconds, Reason: reason}
	}
	return Plan{Scope: ScopeKey, Seconds: seconds, Reason: keyReason, CountsRate: keyReason == "rate_limit"}
}

// BackoffSeconds mirrors the retry backoff RETRY_BACKOFF_BASE_SEC*attempt +
// uniform(0, RETRY_BACKOFF_BASE_SEC); u is the uniform draw in [0, 1).
func BackoffSeconds(base float64, attempt int, u float64) float64 {
	return base*float64(attempt) + u*base
}
