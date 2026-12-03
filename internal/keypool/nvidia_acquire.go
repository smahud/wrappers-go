// Parity: nvidia-python/src/key_pool.py:438-627 | KEYPOOL-006, KEYPOOL-007, KEYPOOL-008, KEYPOOL-009, KEYPOOL-010, KEYPOOL-011, KEYPOOL-049, AUTH-039, HOT-022
package keypool

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

// Acquire reserves a key for r.Model. It returns *NoKeyError (errors.Is
// ErrNoKey) when the original returned None, and ctx.Err() when the context
// ends first; in every non-success case the waiting ticket is removed and no
// lock is held. The returned WaitedMs is round(waited_seconds*1000).
func (p *NvidiaPool) Acquire(ctx context.Context, r AcquireReq) (*Lease, WaitedMs, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	start := p.cfg.now()
	model := r.Model

	// (a) every key excluded (guard skipped for an empty pool).
	// (b) opt-in load shedding.
	p.mu.Lock()
	if len(p.keys) > 0 {
		all := true
		for _, e := range p.keys {
			if _, ex := r.Exclude[e.apiKey]; !ex {
				all = false
				break
			}
		}
		if all {
			p.mu.Unlock()
			return nil, 0, noKey(ReasonAllExcluded)
		}
	}
	shedOn := errclass.EnvTruthy(p.cfg.LookupEnv, "LOAD_SHEDDING_ENABLED")
	softCap := errclass.EnvInt(p.cfg.LookupEnv, "INFLIGHT_SOFT_CAP", 500)
	if shedOn {
		total := 0
		for _, e := range p.keys {
			total += e.inFlight
		}
		if total >= softCap {
			p.mu.Unlock()
			p.cfg.log("warning", fmt.Sprintf("[wrapper-nvidia] Load shedding: total in-flight %d >= INFLIGHT_SOFT_CAP %d. Rejecting with 429.", total, softCap))
			return nil, 0, noKey(ReasonLoadShed)
		}
	}
	p.mu.Unlock()

	// (c) abort signal already set.
	if abortSet(r.Abort) {
		return nil, 0, noKey(ReasonAborted)
	}

	ticket := -1
	defer func() {
		// V-03: the ticket is always removed, including on context cancellation.
		if ticket >= 0 {
			p.mu.Lock()
			delete(p.waiting, ticket)
			p.mu.Unlock()
		}
	}()

	for {
		if abortSet(r.Abort) {
			return nil, 0, noKey(ReasonAborted)
		}
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}

		sleep, lease, reason := p.admitOnce(r, model, start, &ticket)
		if lease != nil {
			waited := p.cfg.now().Sub(start).Seconds()
			l := lease
			register(ctx, l)
			return l, WaitedMs(math.RoundToEven(waited * 1000)), nil
		}
		if reason != "" {
			return nil, 0, noKey(reason)
		}
		aborted, err := p.cfg.sleep()(ctx, sleep, r.Abort)
		if err != nil {
			return nil, 0, err
		}
		if aborted {
			return nil, 0, noKey(ReasonAborted)
		}
	}
}

// AcquireWithWaited is an alias for Acquire for compatibility with code expecting the 3-value return.
func (p *NvidiaPool) AcquireWithWaited(ctx context.Context, r AcquireReq) (*Lease, WaitedMs, error) {
	return p.Acquire(ctx, r)
}

// admitOnce is one pass of the admission loop under the pool lock. It returns
// the lease on admission, a non-empty reason when the call must give up, or
// the sleep duration when the caller must wait.
func (p *NvidiaPool) admitOnce(r AcquireReq, model string, start time.Time, ticket *int) (sleep time.Duration, lease *Lease, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	// (d) queue backpressure applies at first admission only.
	if *ticket < 0 {
		if len(p.waiting) >= p.set.MaxQueueSize {
			p.cfg.log("warning", fmt.Sprintf("[wrapper-nvidia] Queue backpressure load shed: waiting queue size %d exceeds max %d. Rejecting request.", len(p.waiting), p.set.MaxQueueSize))
			return 0, nil, ReasonQueueFull
		}
		*ticket = p.ticketSeq
		p.ticketSeq++
		p.waiting[*ticket] = model
	}

	now := p.cfg.now()
	for _, e := range p.keys {
		e.expireModelBlocks(now)
	}
	// (e) eligibility: not excluded, not hard-blocked, not model-blocked. An
	// empty set returns at once instead of waiting on blocked keys.
	var avail []*entry
	for _, e := range p.keys {
		if _, ex := r.Exclude[e.apiKey]; ex {
			continue
		}
		if e.isHardBlocked(now) || e.isModelBlocked(model, now) {
			continue
		}
		avail = append(avail, e)
	}
	if len(avail) == 0 {
		return 0, nil, ReasonNoEligible
	}

	// (f) every eligible key already at its learned per-model quota.
	if model != "" {
		all := true
		for _, e := range avail {
			if !p.keyModelSaturated(e.label, model, now) {
				all = false
				break
			}
		}
		if all {
			return 0, nil, ReasonModelSaturated
		}
	}

	interval := p.admitInterval
	idle := 3
	limitFor := func(e *entry) int {
		if p.pacing {
			return p.effSoft(e)
		}
		return p.effHard(e)
	}
	rpmOK := func(e *entry) bool {
		cur := e.currentRPM(now)
		if cur < idle {
			return true
		}
		return cur < limitFor(e)
	}
	nearCap := func(e *entry) bool {
		cur := e.currentRPM(now)
		if cur < idle {
			return false
		}
		f := 0.8
		thr := int(float64(limitFor(e)) * f)
		if thr < 1 {
			thr = 1
		}
		return cur >= thr
	}
	var ready []*entry
	for _, e := range avail {
		if !rpmOK(e) {
			continue
		}
		if nearCap(e) && !e.admitReady(interval, now) {
			continue
		}
		if model != "" && p.keyModelSaturated(e.label, model, now) {
			continue
		}
		ready = append(ready, e)
	}

	// FIFO rank: other waiting tickets with a smaller id and the same model.
	// For an empty model the original's True==str comparison makes it always 0.
	rank := 0
	if model != "" {
		for t, m := range p.waiting {
			if t < *ticket && m == model {
				rank++
			}
		}
	}

	if len(ready) > 0 && (interval <= 0 || rank < len(ready)) {
		chosen := p.pickKey(ready, now)
		chosen.record(now)
		chosen.incInFlight()
		chosen.lastAdmit = now
		p.recordModel(model, chosen.label, now)
		delete(p.waiting, *ticket)
		*ticket = -1
		return 0, p.newLease(chosen), ""
	}

	wait := 0.0
	first := true
	for _, e := range avail {
		rpmW := e.secondsUntilBelow(p.effSoft(e), now)
		admW := 0.0
		if nearCap(e) {
			admW = e.secondsUntilAdmit(interval, now)
		}
		w := math.Max(rpmW, admW)
		if first || w < wait {
			wait, first = w, false
		}
	}
	if wait < 0.02 {
		wait = 0.02
	}
	if wait > 5.0 {
		wait = 5.0
	}
	elapsed := now.Sub(start).Seconds()
	// (g) pacing window exhausted.
	if elapsed >= p.set.PacingMaxWait {
		return 0, nil, ReasonMaxWait
	}
	sl := math.Min(wait, p.set.PacingMaxWait-elapsed+0.01)
	return time.Duration(math.Round(sl * float64(time.Second))), nil, ""
}

// waitingLen is the number of queued tickets (tests assert no ghost tickets).
func (p *NvidiaPool) waitingLen() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.waiting)
}
