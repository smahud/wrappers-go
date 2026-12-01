// Parity: nvidia-python/src/key_pool.py:38-204; openrouter/src/key_pool.py:23-137; nous/src/main.py:132-217 | KEYPOOL-005, KEYPOOL-007, KEYPOOL-009, KEYPOOL-011, KEYPOOL-015, KEYPOOL-032, KEYPOOL-036, KEYPOOL-040, KEYPOOL-049
package keypool

import (
	"strconv"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

// entry is the per-credential state. Every field is guarded by the owning
// pool's single mutex; an entry that a Sync retired stays valid for the leases
// that hold it (HOT-021).
type entry struct {
	label  string
	apiKey string

	// soft/hard RPM snapshot taken from the environment at construction.
	softRPM, hardRPM int

	ts               []time.Time // request timestamps, oldest first
	hardBlockedUntil time.Time   // zero = not blocked
	blockReason      string
	modelBlocks      map[string]time.Time
	detectedLimit    int // 0 = unset

	inFlight       int
	totalRequests  int
	total429s      int
	totalKey429s   int
	totalModel429s int
	totalRotations int
	totalFailures  int
	lastUsed       time.Time
	lastAdmit      time.Time
}

func newEntry(label, apiKey string) *entry {
	return &entry{label: label, apiKey: apiKey, modelBlocks: map[string]time.Time{}}
}

func (e *entry) incInFlight() { e.inFlight++ }

func (e *entry) decInFlight() {
	if e.inFlight > 0 {
		e.inFlight--
	}
}

// currentRPM counts the rolling 60 s window and trims older timestamps.
func (e *entry) currentRPM(now time.Time) int {
	cutoff := now.Add(-60 * time.Second)
	i := 0
	for i < len(e.ts) && !e.ts[i].After(cutoff) {
		i++
	}
	if i > 0 {
		e.ts = append(e.ts[:0], e.ts[i:]...)
	}
	return len(e.ts)
}

func (e *entry) effectiveLoad(now time.Time) int { return e.currentRPM(now) + e.inFlight }

// addTimestamp appends keeping the slice ordered (clocks may step backwards in tests).
func (e *entry) addTimestamp(t time.Time) {
	n := len(e.ts)
	e.ts = append(e.ts, t)
	for i := n; i > 0 && e.ts[i-1].After(e.ts[i]); i-- {
		e.ts[i-1], e.ts[i] = e.ts[i], e.ts[i-1]
	}
}

// record is telemetry only (timestamp, total_requests, last_used); in-flight
// accounting is a separate call (CONTRACT-014).
func (e *entry) record(now time.Time) {
	e.addTimestamp(now)
	e.totalRequests++
	e.lastUsed = now
}

func (e *entry) isHardBlocked(now time.Time) bool { return now.Before(e.hardBlockedUntil) }

func (e *entry) isModelBlocked(model string, now time.Time) bool {
	if model == "" {
		return false
	}
	until, ok := e.modelBlocks[model]
	if !ok || until.IsZero() {
		return false
	}
	return now.Before(until)
}

func (e *entry) expireModelBlocks(now time.Time) {
	for m, until := range e.modelBlocks {
		if !until.After(now) {
			delete(e.modelBlocks, m)
		}
	}
}

// expireBlock clears an elapsed whole-key block (OpenRouter/Nous only; the
// NVIDIA entry never resets hard_blocked_until).
func (e *entry) expireBlock(now time.Time) {
	if !e.hardBlockedUntil.IsZero() && !now.Before(e.hardBlockedUntil) {
		e.hardBlockedUntil = time.Time{}
		e.blockReason = ""
	}
}

// block mirrors OpenRouter/Nous KeyEntry.block: blocks only lengthen,
// total_failures counts, total_429s counts only for reason "rate_limit".
func (e *entry) block(seconds int, reason string, now time.Time, env errclass.EnvFunc) {
	secs := errclass.ClampCooldown(seconds, env)
	until := now.Add(time.Duration(secs) * time.Second)
	if until.After(e.hardBlockedUntil) {
		e.hardBlockedUntil = until
	}
	e.blockReason = reason
	e.totalFailures++
	if reason == "rate_limit" {
		e.total429s++
	}
}

// blockModel mirrors KeyEntry.block_model: a no-op without a model.
func (e *entry) blockModel(model string, seconds int, now time.Time, env errclass.EnvFunc) {
	if model == "" {
		return
	}
	secs := errclass.ClampCooldown(seconds, env)
	until := now.Add(time.Duration(secs) * time.Second)
	if cur := e.modelBlocks[model]; until.After(cur) {
		e.modelBlocks[model] = until
	}
	e.totalFailures++
}

// secondsUntilBelow is KeyEntry.seconds_until_below over the 60 s window.
func (e *entry) secondsUntilBelow(limit int, now time.Time) float64 {
	e.currentRPM(now)
	rpm := len(e.ts)
	if rpm < limit {
		return 0
	}
	idx := rpm - limit
	if idx < 0 || idx >= rpm {
		return 0
	}
	w := 60 - now.Sub(e.ts[idx]).Seconds()
	if w < 0 {
		return 0
	}
	return w
}

func (e *entry) admitReady(interval float64, now time.Time) bool {
	if interval <= 0 {
		return true
	}
	return now.Sub(e.lastAdmit).Seconds() >= interval
}

func (e *entry) secondsUntilAdmit(interval float64, now time.Time) float64 {
	if interval <= 0 {
		return 0
	}
	v := interval - now.Sub(e.lastAdmit).Seconds()
	if v < 0 {
		return 0
	}
	return v
}

// activeModelBlocks returns remaining seconds of unexpired model blocks, each
// rounded to 0.1 s the NVIDIA way (round(rem*10)/10).
func (e *entry) remaining(until, now time.Time) float64 { return until.Sub(now).Seconds() }

func lower(s string) string { return strings.ToLower(s) }

func itoa(n int) string { return strconv.Itoa(n) }
