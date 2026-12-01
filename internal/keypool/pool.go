// Parity: openrouter/src/key_pool.py:140-235; nous/src/main.py:232-360,411-418 | KEYPOOL-002, KEYPOOL-003, KEYPOOL-012, KEYPOOL-013, KEYPOOL-014, KEYPOOL-049, AUTH-039, HOT-020, HOT-021, CONTRACT-015
package keypool

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

// Pool is the OpenRouter / Nous key pool: least-effective-load selection with a
// shared round-robin tie-break, hard-RPM immediate exhaustion (no pacing
// queue, no soft limit) and class-based cooldowns. One mutex guards everything.
type Pool struct {
	core
	soft, hard int
}

// NewOpenRouter builds an OpenRouter pool (hard RPM per entry snapshot, pool fallback).
func NewOpenRouter(cfg Config, set PoolSettings, keys []KeyDef) *Pool {
	p := &Pool{soft: set.SoftLimit, hard: set.HardLimit}
	p.core.cfg = cfg
	p.core.variant = variantOpenRouter
	p.core.failFn = p.failOpenRouter
	p.core.fill(keys)
	return p
}

// NewNous builds a Nous pool (hard limit only; NOUS_API_KEY first at boot).
func NewNous(cfg Config, set PoolSettings, keys []KeyDef) *Pool {
	p := &Pool{hard: set.HardLimit}
	p.core.cfg = cfg
	p.core.variant = variantNous
	p.core.failFn = p.failNous
	p.core.fill(keys)
	return p
}

// Acquire reserves the best available key: load shedding (OpenRouter only,
// opt in), expiry sweep, candidates (not hard-blocked, not excluded by api_key,
// not model-blocked, rpm below the hard limit), least effective load, shared
// round-robin counter. No candidate means an immediate *NoKeyError.
func (p *Pool) Acquire(ctx context.Context, r AcquireReq) (*Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	now := p.cfg.now()
	if p.variant == variantOpenRouter {
		cap := errclass.EnvInt(p.cfg.LookupEnv, "INFLIGHT_SOFT_CAP", 500)
		if errclass.EnvTruthy(p.cfg.LookupEnv, "LOAD_SHEDDING_ENABLED") {
			total := 0
			for _, e := range p.keys {
				total += e.inFlight
			}
			if total >= cap {
				p.mu.Unlock()
				p.cfg.log("warning", fmt.Sprintf("[openrouter] Load shedding: in-flight >= %d", cap))
				return nil, noKey(ReasonLoadShed)
			}
		}
	}
	for _, e := range p.keys {
		e.expireBlock(now)
		e.expireModelBlocks(now)
	}
	var cands []*entry
	for _, e := range p.keys {
		if e.isHardBlocked(now) {
			continue
		}
		if _, ex := r.Exclude[e.apiKey]; ex && len(r.Exclude) > 0 {
			continue
		}
		if r.Model != "" && e.isModelBlocked(r.Model, now) {
			continue
		}
		if e.currentRPM(now) >= p.hardFor(e) {
			continue
		}
		cands = append(cands, e)
	}
	if len(cands) == 0 {
		p.mu.Unlock()
		return nil, noKey(ReasonNoEligible)
	}
	minLoad := cands[0].effectiveLoad(now)
	for _, e := range cands[1:] {
		if l := e.effectiveLoad(now); l < minLoad {
			minLoad = l
		}
	}
	var best []*entry
	for _, e := range cands {
		if e.effectiveLoad(now) == minLoad {
			best = append(best, e)
		}
	}
	chosen := best[p.rr%len(best)]
	p.rr++
	chosen.record(now)
	chosen.incInFlight()
	if p.variant == variantOpenRouter {
		p.inFlightTotal++
	}
	l := p.newLease(chosen)
	p.mu.Unlock()
	register(ctx, l)
	return l, nil
}

// hardFor is the hard RPM limit applied to an entry: OpenRouter honours the
// per-entry snapshot (falling back to the pool limit when it is 0), Nous the pool limit.
func (p *Pool) hardFor(e *entry) int {
	if p.variant == variantOpenRouter && e.hardRPM != 0 {
		return e.hardRPM
	}
	return p.hard
}

// failOpenRouter applies OpenRouter mark_failure (only when the provider's
// should_cooldown_key policy allowed it, or for a transport failure).
func (p *Pool) failOpenRouter(e *entry, f errclass.Failure) {
	if f.Status != 0 && !f.CoolKey {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	avail := p.availableLocked(now)
	p.applyPlan(e, errclass.PlanOpenRouter(f, p.cfg.LookupEnv, avail), f.Model, now, "[openrouter]")
}

// failNous applies Nous mark_failure (CoolKey / ModelScoped were decided by
// errclass.Classify under the retriability rule of post_nous_with_retries).
func (p *Pool) failNous(e *entry, f errclass.Failure) {
	if !f.CoolKey && !f.ModelScoped {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	p.applyPlan(e, errclass.PlanNous(f, p.cfg.LookupEnv), f.Model, now, "[key_pool]")
}

func (p *Pool) applyPlan(e *entry, pl errclass.Plan, model string, now time.Time, tag string) {
	switch pl.Scope {
	case errclass.ScopeKey:
		e.block(pl.Seconds, pl.Reason, now, p.cfg.LookupEnv)
		p.cfg.log("warning", fmt.Sprintf("%s key %s cooled down for %ds (%s)", tag, e.label, errclass.ClampCooldown(pl.Seconds, p.cfg.LookupEnv), pl.Reason))
	case errclass.ScopeModel:
		e.blockModel(model, pl.Seconds, now, p.cfg.LookupEnv)
		p.cfg.log("warning", fmt.Sprintf("%s key %s model %q cooled down for %ds (%s)", tag, e.label, model, errclass.ClampCooldown(pl.Seconds, p.cfg.LookupEnv), pl.Reason))
	}
}

func (p *Pool) availableLocked(now time.Time) int {
	n := 0
	for _, e := range p.keys {
		if !e.isHardBlocked(now) && e.currentRPM(now) < p.hardFor(e) {
			n++
		}
	}
	return n
}

// AvailableKeys counts keys that are not hard-blocked and below their hard RPM.
func (p *Pool) AvailableKeys() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.availableLocked(p.cfg.now())
}

// InFlightTotal returns the OpenRouter pool-level in-flight counter (retained keys only).
func (p *Pool) InFlightTotal() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inFlightTotal
}

// Limits returns the configured soft (OpenRouter) and hard limits.
func (p *Pool) Limits() (soft, hard int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.soft, p.hard
}

// Peek returns the first non-blocked credential (else the first one) without
// reserving it; used by get_token when no OAuth token exists (Nous peek()).
func (p *Pool) Peek() (key Secret, label string, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	for _, e := range p.keys {
		e.expireBlock(now)
		e.expireModelBlocks(now)
		if !e.isHardBlocked(now) {
			return Secret(e.apiKey), e.label, true
		}
	}
	if len(p.keys) > 0 {
		return Secret(p.keys[0].apiKey), p.keys[0].label, true
	}
	return "", "", false
}

// Format renders the pool without any key material.
func (p *Pool) Format(f fmt.State, verb rune) {
	if p == nil {
		_, _ = io.WriteString(f, "<nil>")
		return
	}
	_, _ = io.WriteString(f, fmt.Sprintf("keypool.Pool{keys:%d}", p.TotalKeys()))
}
