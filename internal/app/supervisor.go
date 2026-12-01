// Parity: WRAPPER_CONTRACT.md:228-232 (retained background tasks awaited/cancelled at shutdown); nvidia-python/src/main.py:5411-5418; nous/src/main.py:3147-3158; openrouter/src/main.py:807-812 | CONTRACT-036, DEPLOY-026
package app

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/logx"
)

// Supervisor owns the background goroutines of a service (model refresh loops, heal loops, metrics
// flushers). Every task gets the supervisor context; Stop cancels it and joins the tasks, bounded.
// A panicking task is recovered and logged, a task that returns a non-nil error is logged; tasks are
// not restarted (the original tasks are plain create_task loops).
type Supervisor struct {
	ctx    context.Context
	cancel context.CancelFunc
	log    *logx.Logger

	wg      sync.WaitGroup
	mu      sync.Mutex
	running map[int]string
	next    int
	stopped bool
}

// NewSupervisor derives a supervisor from parent.
func NewSupervisor(parent context.Context, log *logx.Logger) *Supervisor {
	ctx, cancel := context.WithCancel(parent)
	return &Supervisor{ctx: ctx, cancel: cancel, log: log, running: map[int]string{}}
}

// Go starts a task. After Stop it is a no-op (returns false).
func (s *Supervisor) Go(t Task) bool {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return false
	}
	id := s.next
	s.next++
	s.running[id] = t.Name
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.running, id)
			s.mu.Unlock()
		}()
		defer func() {
			if r := recover(); r != nil {
				s.log.Errorf("[supervisor] task %s panicked: %v", t.Name, r)
			}
		}()
		if err := t.Run(s.ctx); err != nil && s.ctx.Err() == nil {
			s.log.Warnf("[supervisor] task %s stopped: %v", t.Name, err)
		}
	}()
	return true
}

// Running returns the sorted names of the tasks that have not returned yet.
func (s *Supervisor) Running() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.running))
	for _, n := range s.running {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Stop cancels the tasks and waits at most timeout for them to return. It returns the names of the
// tasks that are still running (empty when everything was joined). Stop is idempotent.
func (s *Supervisor) Stop(timeout time.Duration) []string {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	s.cancel()
	done, doneCancel := context.WithCancel(context.Background())
	go func() {
		s.wg.Wait()
		doneCancel()
	}()
	select {
	case <-done.Done():
		return nil
	case <-time.After(timeout):
		left := s.Running()
		if len(left) > 0 {
			s.log.Warnf("[supervisor] %s", fmt.Sprintf("%d task(s) did not stop within %s: %v", len(left), timeout, left))
		}
		return left
	}
}
