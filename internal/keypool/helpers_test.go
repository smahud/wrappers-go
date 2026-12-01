// Parity: n/a (test helpers for the keypool contract tests)
package keypool

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

// clk is a fake clock whose Sleep advances time instead of blocking.
type clk struct {
	mu     sync.Mutex
	t      time.Time
	sleeps []time.Duration
}

func newClk() *clk { return &clk{t: time.Unix(1_800_000_000, 0).UTC()} }

func (c *clk) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clk) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func (c *clk) Sleep(ctx context.Context, d time.Duration, abort Abort) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if abortSet(abort) {
		return true, nil
	}
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	c.t = c.t.Add(d)
	c.mu.Unlock()
	return false, nil
}

func (c *clk) sleepCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sleeps)
}

func envOf(m map[string]string) errclass.EnvFunc {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

// logSink collects pool log lines.
type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSink) log(level, msg string) {
	l.mu.Lock()
	l.lines = append(l.lines, level+": "+msg)
	l.mu.Unlock()
}

func (l *logSink) has(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func cfgWith(c *clk, env map[string]string) Config {
	return Config{LookupEnv: envOf(env), Now: c.Now, Sleep: c.Sleep}
}

func newNvidia(t *testing.T, c *clk, env map[string]string, mod func(*NvidiaSettings), keys ...string) *NvidiaPool {
	t.Helper()
	set := DefaultNvidiaSettings()
	if mod != nil {
		mod(&set)
	}
	return NewNvidia(cfgWith(c, env), set, Keys(keys...), nil)
}

func newOR(c *clk, env map[string]string, keys ...string) *Pool {
	set, _ := OpenRouterSettingsFromEnv(envOf(env))
	return NewOpenRouter(cfgWith(c, env), set, Keys(keys...))
}

func newNous(c *clk, env map[string]string, keys ...string) *Pool {
	set, _ := NousSettingsFromEnv(envOf(env))
	return NewNous(cfgWith(c, env), set, Keys(keys...))
}

func exclude(keys ...string) map[string]struct{} {
	m := map[string]struct{}{}
	for _, k := range keys {
		m[k] = struct{}{}
	}
	return m
}

func lockFree(p *core) bool {
	if !p.mu.TryLock() {
		return false
	}
	p.mu.Unlock()
	return true
}

func mustAcquireOR(t *testing.T, p *Pool, r AcquireReq) *Lease {
	t.Helper()
	l, err := p.Acquire(context.Background(), r)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	return l
}

func mustAcquireNv(t *testing.T, p *NvidiaPool, r AcquireReq) (*Lease, WaitedMs) {
	t.Helper()
	l, w, err := p.Acquire(context.Background(), r)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	return l, w
}

func label(l *Lease) string { return l.Label() }

// statByLabel finds a key's counters through the white-box entry list.
func entryOf(p *core, key string) *entry {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.keys {
		if e.apiKey == key {
			return e
		}
	}
	return nil
}

func inflightOf(p *core, key string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.keys {
		if e.apiKey == key {
			return e.inFlight
		}
	}
	return -1
}

const (
	kA = "sk-test-aaaaaaaaaaaa"
	kB = "sk-test-bbbbbbbbbbbb"
	kC = "sk-test-cccccccccccc"
	kD = "sk-test-dddddddddddd"
	kE = "sk-test-eeeeeeeeeeee"
)
