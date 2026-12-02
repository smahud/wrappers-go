// Parity: n/a (shutdown accounting of design D10 / section 3.1; no Python counterpart: uvicorn drains by connection) | enabling for DEPLOY-030 via app.Run
package httpx

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// Tracker counts in-flight requests so shutdown can wait for them (design D10, section 3.1 step 2). It is the
// outermost layer of every stack. One mutex guards the counter.
type Tracker struct {
	mu sync.Mutex
	n  int
}

// NewTracker returns an empty tracker.
func NewTracker() *Tracker { return &Tracker{} }

// Begin registers one request; the returned function ends it (idempotent).
func (t *Tracker) Begin() (end func()) {
	t.mu.Lock()
	t.n++
	t.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			t.n--
			t.mu.Unlock()
		})
	}
}

// InFlight is the number of requests currently being served.
func (t *Tracker) InFlight() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n
}

// Middleware is the tracking layer.
func (t *Tracker) Middleware() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			end := t.Begin()
			defer end()
			next.ServeHTTP(rw, r)
		})
	}
}

// Wait blocks until no request is in flight or ctx ends (then ctx.Err()).
func (t *Tracker) Wait(ctx context.Context) error {
	for {
		if t.InFlight() == 0 {
			return nil
		}
		timer := time.NewTimer(2 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
