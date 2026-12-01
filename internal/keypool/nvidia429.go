// Parity: nvidia-python/src/key_pool.py:152-174,374-435; nvidia-python/src/main.py:4429-4466 | KEYPOOL-015, KEYPOOL-016, KEYPOOL-017, KEYPOOL-049
package keypool

import (
	"fmt"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

// Scope429 is the scope a 429 was classified as.
type Scope429 string

// 429 scopes.
const (
	Scope429Key   Scope429 = "key"
	Scope429Model Scope429 = "model"
)

const (
	defaultKey429Hints = "account rate limit,api key rate limit,organization rate limit," +
		"your key rate limit,credential rate limit,key quota exceeded," +
		"account quota exceeded"
	defaultModel429Hints = "rate limit exceeded for model,model rate limit exceeded," +
		"per-model rate limit,requests for this model exceeded," +
		"model quota exceeded,model capacity exceeded"
)

// hints re-reads a CSV hint list from the environment on every call: comma
// split, trimmed, lowercased, empties dropped. A variable that is set but
// empty yields no hints (the default applies only when it is unset).
func (p *NvidiaPool) hints(name, def string) []string {
	raw := def
	if p.cfg.LookupEnv != nil {
		if v, ok := p.cfg.LookupEnv(name); ok {
			raw = v
		}
	}
	var out []string
	for _, h := range strings.Split(raw, ",") {
		h = strings.ToLower(errclass.PyStrip(h))
		if h != "" {
			out = append(out, h)
		}
	}
	return out
}

func containsAny(txt string, hints []string) bool {
	for _, h := range hints {
		if strings.Contains(txt, h) {
			return true
		}
	}
	return false
}

// classify429 decides whether a 429 is key-level or model-level: body hints
// first, then the model name, then corroboration within CORROBORATION_WINDOW_S
// over the recent 429s, finally the RPM ratio at the time of the 429.
func (p *NvidiaPool) classify429(e *entry, model, body string, rpmAt429, effHard int, now time.Time) (Scope429, string) {
	txt := strings.ToLower(body)
	if containsAny(txt, p.hints("KEY_429_HINTS", defaultKey429Hints)) {
		return Scope429Key, "key-hint-in-body"
	}
	if containsAny(txt, p.hints("MODEL_429_HINTS", defaultModel429Hints)) {
		return Scope429Model, "model-hint-in-body"
	}
	if model != "" && strings.Contains(txt, strings.ToLower(model)) {
		return Scope429Model, "model-name-in-body"
	}
	window := errclass.EnvInt(p.cfg.LookupEnv, "CORROBORATION_WINDOW_S", 60)
	p.recent = p.trimRecent(now, window)
	otherKeysForModel := false
	otherModelsForKey := false
	for _, it := range p.recent {
		if it.model == model && it.keyLabel != e.label {
			otherKeysForModel = true
		}
		if it.keyLabel == e.label && it.model != model {
			otherModelsForKey = true
		}
	}
	if otherModelsForKey {
		return Scope429Key, "multi-model-on-key"
	}
	if otherKeysForModel {
		return Scope429Model, "multi-key-for-model"
	}
	ratio := 0.8
	if p.cfg.LookupEnv != nil {
		if v, ok := p.cfg.LookupEnv("KEY_LEVEL_RPM_RATIO"); ok {
			if f, ok := parseFloat(v); ok {
				ratio = f
			}
		}
	}
	if effHard != 0 && float64(rpmAt429) >= float64(effHard)*ratio {
		return Scope429Key, fmt.Sprintf("rpm-near-cap(%d/%d)", rpmAt429, effHard)
	}
	return Scope429Model, fmt.Sprintf("rpm-low(%d/%d)", rpmAt429, effHard)
}

// onRateLimit mirrors KeyEntry.on_rate_limit: counters, an RPM timestamp, then
// a model block (min(raw,10) s) or a whole-key block (min(raw,30) s) where
// raw = retry_after or 8.
func (p *NvidiaPool) onRateLimit(e *entry, scope Scope429, model string, retryAfter int, now time.Time) {
	e.total429s++
	e.totalRotations++
	e.addTimestamp(now)
	raw := retryAfter
	if raw == 0 {
		raw = 8
	}
	if scope == Scope429Model && model != "" {
		secs := raw
		if secs > 10 {
			secs = 10
		}
		e.modelBlocks[model] = now.Add(time.Duration(secs) * time.Second)
		e.totalModel429s++
		p.cfg.log("warning", fmt.Sprintf("[wrapper-nvidia] Key %s: MODEL '%s' rate-limited — blocked %ds", e.label, model, secs))
		return
	}
	secs := raw
	if secs > 30 {
		secs = 30
	}
	e.hardBlockedUntil = now.Add(time.Duration(secs) * time.Second)
	e.totalKey429s++
	p.cfg.log("warning", fmt.Sprintf("[wrapper-nvidia] Key %s: KEY-LEVEL rate-limited — whole key blocked %ds", e.label, secs))
}

// registerRateLimit is register_rate_limit under the pool lock.
func (p *NvidiaPool) registerRateLimit(e *entry, model string, retryAfter int, body string) (Scope429, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	rpm := e.currentRPM(now)
	effHard := p.effHard(e)
	scope, reason := p.classify429(e, model, body, rpm, effHard, now)
	p.onRateLimit(e, scope, model, retryAfter, now)
	p.recent = append(p.recent, recent429{ts: now, keyLabel: e.label, model: model})
	if scope == Scope429Model && model != "" {
		p.noteModel429(model, p.modelRPM(model, now), e.label)
	}
	return scope, reason
}

// Register429 records an upstream 429 for the leased key and reports the scope
// and the classification reason. retryAfter is the value of
// errclass.ParseRetryAfterNvidia (0 means "cool for 8 s").
func (p *NvidiaPool) Register429(l *Lease, model string, retryAfter int, body string) (scope Scope429, reason string) {
	return p.registerRateLimit(l.e, model, retryAfter, body)
}

// failNvidia: a 429 is the only status that creates a cooldown. Every other
// failure (401/402/403/404/5xx/408/425, timeouts, transport errors) leaves the
// key untouched; rotation happens by exclusion in the caller (KEYPOOL-017).
func (p *NvidiaPool) failNvidia(e *entry, f errclass.Failure) {
	if f.Status != 429 {
		return
	}
	p.registerRateLimit(e, f.Model, f.RetryAfter, f.Body)
}
