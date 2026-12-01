// Parity: nvidia-python/src/key_pool.py:438-495; openrouter/src/key_pool.py:190-222 | KEYPOOL-006, KEYPOOL-012, KEYPOOL-013, AUTH-039
package keypool

import (
	"errors"
	"fmt"
	"io"
)

// ErrNoKey is matched (errors.Is) by every "acquire returned None" outcome; the
// caller answers it as key exhaustion (HTTP 429), never as a server error.
var ErrNoKey = errors.New("keypool: no key available")

// Reasons carried by NoKeyError (KEYPOOL-006 cases a..g plus the OpenRouter/Nous rows).
const (
	ReasonAllExcluded    = "all_excluded"    // (a) every key is in the exclusion set
	ReasonLoadShed       = "load_shed"       // (b) LOAD_SHEDDING_ENABLED and in-flight >= INFLIGHT_SOFT_CAP
	ReasonAborted        = "aborted"         // (c) abort signal already set (or set while waiting)
	ReasonQueueFull      = "queue_full"      // (d) waiting queue >= MAX_QUEUE_SIZE
	ReasonNoEligible     = "no_eligible_key" // (e) no eligible key (blocked/model-blocked/excluded)
	ReasonModelSaturated = "model_saturated" // (f) every eligible key saturated for the model
	ReasonMaxWait        = "max_wait"        // (g) PACING_MAX_WAIT elapsed
)

// NoKeyError says why Acquire produced no key.
type NoKeyError struct{ Reason string }

// Error implements error.
func (e *NoKeyError) Error() string { return "keypool: no key available (" + e.Reason + ")" }

// Is makes errors.Is(err, ErrNoKey) true.
func (e *NoKeyError) Is(target error) bool { return target == ErrNoKey }

func noKey(reason string) error { return &NoKeyError{Reason: reason} }

// WaitedMs is the time an NVIDIA acquire spent queued, in milliseconds.
type WaitedMs int64

// AcquireReq is the input of every Acquire.
type AcquireReq struct {
	// Model is the upstream model id ("" = no model-scoped checks).
	Model string
	// Exclude holds credentials already tried by this request, keyed by the
	// raw api_key (never by label, HOT-022).
	Exclude map[string]struct{}
	// Abort cancels an NVIDIA wait (production request paths pass nil).
	Abort Abort
}

// Format keeps the exclusion set (raw credentials) out of every rendering.
func (r AcquireReq) Format(f fmt.State, verb rune) {
	_, _ = io.WriteString(f, fmt.Sprintf("keypool.AcquireReq{Model:%q Exclude:%d key(s)}", r.Model, len(r.Exclude)))
}
