// Parity: nvidia-python/src/main.py:752-778; openrouter/src/main.py:439-463; nous/src/main.py:2968-2990; common/base_wrapper.py:318-340 | AUTH-022, AUTH-023, METRICS-018, CONTRACT-031, DEPLOY-041
package httpx

import (
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
)

// DefaultRateLimitRPM is the default of RATE_LIMIT_RPM.
const DefaultRateLimitRPM = 600

// RateLimitRPM is int(os.environ.get("RATE_LIMIT_RPM", "600")) evaluated once at boot: a non-integer value
// is an error (the original fails at import). A value <= 0 disables limiting (AUTH-022).
func RateLimitRPM(v *envfile.View) (int, error) {
	n, err := v.Int("RATE_LIMIT_RPM", DefaultRateLimitRPM)
	return int(n), err
}

// PruneMode selects the housekeeping of a wrapper's store. It is not externally visible; all modes admit
// exactly the same requests.
type PruneMode int

const (
	// PruneNvidia drops fully stale addresses when the store holds more than 1024 keys.
	PruneNvidia PruneMode = iota
	// PruneOpenRouter sweeps every 300 s.
	PruneOpenRouter
	// PruneNous drops every other fully stale address after each allowed request.
	PruneNous
)

const (
	window            = 60 * time.Second
	nvidiaPruneAbove  = 1024
	openRouterSweepIn = 300 * time.Second
)

// LimiterConfig configures a RateLimiter.
type LimiterConfig struct {
	// RPM is the number of requests allowed per 60 s per client address; <= 0 disables limiting.
	RPM int
	// Now is the clock (default time.Now); tests inject a fake one.
	Now func() time.Time
	// Prune selects the housekeeping.
	Prune PruneMode
}

// RateLimiter is the per-IP sliding-window limiter: a request is allowed iff fewer than RPM timestamps lie in
// the last 60 s; an allowed request is recorded, a rejected one is not, so the window recovers exactly 60 s
// after the oldest counted request (AUTH-023). One mutex guards the whole store (D6).
type RateLimiter struct {
	mu        sync.Mutex
	rpm       int
	now       func() time.Time
	prune     PruneMode
	store     map[string][]time.Time
	lastSweep time.Time
}

// NewRateLimiter builds a limiter.
func NewRateLimiter(cfg LimiterConfig) *RateLimiter {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &RateLimiter{rpm: cfg.RPM, now: now, prune: cfg.Prune, store: map[string][]time.Time{}}
}

// RPM returns the configured limit.
func (l *RateLimiter) RPM() int { return l.rpm }

// Keys is the number of tracked addresses (the store is bounded by pruning).
func (l *RateLimiter) Keys() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.store)
}

func fresh(ts []time.Time, now time.Time) []time.Time {
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= window {
		i++
	}
	if i == 0 {
		return ts
	}
	return append(ts[:0:0], ts[i:]...)
}

func stale(ts []time.Time, now time.Time) bool {
	for _, t := range ts {
		if now.Sub(t) < window {
			return false
		}
	}
	return true
}

// Allow reports whether the request from ip may proceed, recording it when it does.
func (l *RateLimiter) Allow(ip string) bool {
	if l == nil || l.rpm <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	switch l.prune {
	case PruneNvidia:
		if len(l.store) > nvidiaPruneAbove {
			l.dropStale(now, "")
		}
	case PruneOpenRouter:
		if now.Sub(l.lastSweep) > openRouterSweepIn {
			l.lastSweep = now
			l.dropStale(now, "")
		}
	}
	win := fresh(l.store[ip], now)
	if len(win) >= l.rpm {
		l.store[ip] = win
		return false
	}
	l.store[ip] = append(win, now)
	if l.prune == PruneNous {
		l.dropStale(now, ip)
	}
	return true
}

func (l *RateLimiter) dropStale(now time.Time, except string) {
	for k, ts := range l.store {
		if k != except && stale(ts, now) {
			delete(l.store, k)
		}
	}
}
