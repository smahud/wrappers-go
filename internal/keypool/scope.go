// Parity: nvidia-python/src/main.py:4393-4405,4600-4616; openrouter/src/main.py:1172,1228,1261-1270; nous/src/main.py:1079-1108 | KEYPOOL-014, CONTRACT-014
package keypool

import (
	"context"
	"sync"
	"sync/atomic"
)

type scopeCtxKey struct{}

// Scope records every lease acquired under its context so a deferred
// ReleaseAll in proxy.Wrap is a backstop for leaks on panic, cancel and
// disconnect (D5).
type Scope struct {
	mu     sync.Mutex
	leases []*Lease
}

// WithScope returns a context carrying a fresh Scope.
func WithScope(ctx context.Context) (context.Context, *Scope) {
	s := &Scope{}
	return context.WithValue(ctx, scopeCtxKey{}, s), s
}

// ScopeFrom returns the Scope bound to ctx, or nil.
func ScopeFrom(ctx context.Context) *Scope {
	s, _ := ctx.Value(scopeCtxKey{}).(*Scope)
	return s
}

func (s *Scope) add(l *Lease) {
	s.mu.Lock()
	s.leases = append(s.leases, l)
	s.mu.Unlock()
}

// ReleaseAll releases every lease that was never released and returns how many
// had leaked; the process-wide leak counter is incremented by that number.
func (s *Scope) ReleaseAll() (leaked int) {
	s.mu.Lock()
	ls := s.leases
	s.leases = nil
	s.mu.Unlock()
	for _, l := range ls {
		if l.releaseOnce() {
			leaked++
		}
	}
	if leaked > 0 {
		atomic.AddInt64(&leaseLeaks, int64(leaked))
	}
	return leaked
}

func register(ctx context.Context, l *Lease) {
	if s := ScopeFrom(ctx); s != nil {
		s.add(l)
	}
}
