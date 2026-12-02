// Parity: dashboard/app.py:247-270,662-666 (three independent asyncio.Semaphore(8) pools) | DASHBOARD-009, DASHBOARD-031

package dashboardd

import (
	"context"
	"sync"
)

// slotPool is a counting semaphore with FIFO hand-off and context-aware acquisition. A slot is handed to a waiter
// by Release itself, so a waiter that gave up concurrently with the hand-off returns the slot instead of losing it.
type slotPool struct {
	mu      sync.Mutex
	size    int
	free    int
	waiters []*slotWaiter
}

type slotWaiter struct {
	ready   context.Context // done when a slot was handed over
	grant   context.CancelFunc
	granted bool
}

func newSlotPool(size int) *slotPool { return &slotPool{size: size, free: size} }

// Free is the number of unused slots.
func (p *slotPool) Free() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.free
}

// Acquire takes one slot, waiting until ctx ends. The returned release is idempotent.
func (p *slotPool) Acquire(ctx context.Context) (release func(), err error) {
	p.mu.Lock()
	if p.free > 0 && len(p.waiters) == 0 {
		p.free--
		p.mu.Unlock()
		return p.releaser(), nil
	}
	rctx, grant := context.WithCancel(context.Background())
	w := &slotWaiter{ready: rctx, grant: grant}
	p.waiters = append(p.waiters, w)
	p.mu.Unlock()

	select {
	case <-w.ready.Done():
		return p.releaser(), nil
	case <-ctx.Done():
	}
	p.mu.Lock()
	if w.granted { // the hand-off won the race: the slot is ours
		p.mu.Unlock()
		return p.releaser(), nil
	}
	for i, x := range p.waiters {
		if x == w {
			p.waiters = append(p.waiters[:i], p.waiters[i+1:]...)
			break
		}
	}
	p.mu.Unlock()
	w.grant()
	return nil, ctx.Err()
}

func (p *slotPool) releaser() func() {
	var once sync.Once
	return func() { once.Do(p.release) }
}

func (p *slotPool) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.waiters) > 0 {
		w := p.waiters[0]
		p.waiters = p.waiters[1:]
		w.granted = true
		w.grant()
		return
	}
	if p.free < p.size {
		p.free++
	}
}
