// Parity: docs/architecture/CORE_V2_DESIGN.md:305-308 (universal invariants, section 5.6) | DEPLOY-049, CONTRACT-051
// Package inv holds the universal invariants every scenario is judged by:
// quiescence (pools idle, no live lease, goroutines and file descriptors back
// to baseline, mock connections closed) and the secret scanner.
package inv

import (
	"fmt"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/mockup"
)

// TB is the subset of testing.TB the assertions use. *testing.T satisfies it;
// self-tests pass a recorder to prove an assertion fails when it should.
type TB interface {
	Helper()
	Errorf(format string, args ...interface{})
}

// Violation is one broken invariant.
type Violation struct {
	Kind   string // goroutine, fd, probe, mock-conn
	Detail string
}

func (v Violation) String() string { return v.Kind + ": " + v.Detail }

type probe struct {
	name string
	fn   func() error
}

// Checker captures a baseline when started and verifies it later.
type Checker struct {
	// Settle bounds how long Check waits for the system to quiesce (default 2 s).
	Settle time.Duration
	// FDSlack tolerates this many extra descriptors (default 0).
	FDSlack int

	baseG  map[string]int
	baseFD int
	mocks  []*mockup.Server
	probes []probe
	hooks  []func()
}

// Start snapshots the goroutine and file-descriptor baseline.
func Start() *Checker {
	c := &Checker{Settle: 2 * time.Second}
	closeIdle()
	c.baseG, _ = goroutineSigs()
	c.baseFD = fdCount()
	return c
}

func closeIdle() {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		t.CloseIdleConnections()
	}
}

// WatchMock adds a mock upstream whose connections must all be closed.
func (c *Checker) WatchMock(m *mockup.Server) { c.mocks = append(c.mocks, m) }

// Probe adds a custom invariant; fn returns nil when satisfied.
func (c *Checker) Probe(name string, fn func() error) { c.probes = append(c.probes, probe{name, fn}) }

// InFlight asserts a pool/limiter in-flight gauge is zero.
func (c *Checker) InFlight(name string, fn func() int) {
	c.Probe(name+" in_flight", func() error {
		if n := fn(); n != 0 {
			return fmt.Errorf("%d in flight (live lease)", n)
		}
		return nil
	})
}

// Counter asserts a leak counter (for example wrapper_lease_leaks_total) is zero.
func (c *Checker) Counter(name string, fn func() int64) {
	c.Probe(name, func() error {
		if n := fn(); n != 0 {
			return fmt.Errorf("counter is %d, want 0", n)
		}
		return nil
	})
}

// BeforeCheck registers a hook run before every evaluation (for example to
// close idle client connections).
func (c *Checker) BeforeCheck(fn func()) { c.hooks = append(c.hooks, fn) }

// Check evaluates every invariant, polling until clean or Settle elapsed.
func (c *Checker) Check() []Violation {
	settle := c.Settle
	if settle <= 0 {
		settle = 2 * time.Second
	}
	deadline := time.Now().Add(settle)
	for {
		v := c.evaluate()
		if len(v) == 0 || time.Now().After(deadline) {
			return v
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (c *Checker) evaluate() []Violation {
	closeIdle()
	for _, h := range c.hooks {
		h()
	}
	var out []Violation
	for _, p := range c.probes {
		if err := p.fn(); err != nil {
			out = append(out, Violation{"probe", p.name + ": " + err.Error()})
		}
	}
	for i, m := range c.mocks {
		if st := m.Conns(); st.Open != 0 {
			out = append(out, Violation{"mock-conn", fmt.Sprintf("mock %d: %d connection(s) still open (opened %d, closed %d)", i, st.Open, st.Opened, st.Closed)})
		}
	}
	now, tops := goroutineSigs()
	var leaks []string
	for sig, n := range now {
		if n > c.baseG[sig] {
			leaks = append(leaks, fmt.Sprintf("%dx %s (e.g. blocked in %s)", n-c.baseG[sig], sig, tops[sig]))
		}
	}
	sort.Strings(leaks)
	for _, l := range leaks {
		out = append(out, Violation{"goroutine", l})
	}
	if c.baseFD >= 0 {
		if fd := fdCount(); fd > c.baseFD+c.FDSlack {
			out = append(out, Violation{"fd", fmt.Sprintf("%d open descriptors, baseline %d", fd, c.baseFD)})
		}
	}
	return out
}

// AssertQuiescent fails t for every violated invariant.
func (c *Checker) AssertQuiescent(t TB) {
	t.Helper()
	for _, v := range c.Check() {
		t.Errorf("quiescence violated: %s", v)
	}
}

// goroutineSigs counts live goroutines by the function that started them
// ("created by"; the top frame when there is no creator), ignoring runtime and
// test-framework goroutines. The top frame is not part of the key because it
// changes with scheduling state. tops holds one example top frame per key.
func goroutineSigs() (counts map[string]int, tops map[string]string) {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	out := map[string]int{}
	tops = map[string]string{}
	for _, block := range strings.Split(string(buf), "\n\n") {
		lines := strings.Split(strings.TrimSpace(block), "\n")
		if len(lines) < 2 || !strings.HasPrefix(lines[0], "goroutine ") {
			continue
		}
		top := funcName(lines[1])
		created := ""
		for _, l := range lines {
			if strings.HasPrefix(l, "created by ") {
				created = funcName(strings.TrimPrefix(l, "created by "))
			}
		}
		if ignored(top, created) {
			continue
		}
		key := "created by " + created
		if created == "" {
			key = "top " + top
		}
		out[key]++
		tops[key] = top
	}
	return out, tops
}

func funcName(line string) string {
	line = strings.TrimSpace(line)
	if i := strings.LastIndex(line, "("); i > 0 && strings.HasSuffix(line, ")") {
		line = line[:i]
	}
	if i := strings.Index(line, " in goroutine"); i > 0 {
		line = line[:i]
	}
	return line
}

func ignored(top, created string) bool {
	switch {
	case strings.HasPrefix(top, "runtime."), strings.HasPrefix(created, "runtime."):
		return true
	case strings.HasPrefix(top, "testing."), strings.HasPrefix(created, "testing."):
		return true
	case strings.HasPrefix(top, "os/signal."), strings.HasPrefix(created, "os/signal."):
		return true
	}
	return false
}

// fdCount returns the number of open descriptors of this process, -1 if unknown.
func fdCount() int {
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	return len(ents) - 1 // the directory handle used by ReadDir itself
}
