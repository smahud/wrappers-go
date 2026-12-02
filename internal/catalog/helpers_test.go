// Parity: shared test helpers (fake clock, temp state DB, fake sink, counting fetch) | MODEL-048, MODEL-049, MODEL-050, MODEL-057
package catalog

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/modelstore"
	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

// compile-time proof that the production implementations satisfy the catalog's ports.
var (
	_ Store           = (*modelstore.StateStore)(nil)
	_ Registry        = (*model.Local)(nil)
	_ ProbeStore      = (*modelstore.StateStore)(nil)
	_ model.Persister = (*modelstore.DB)(nil)
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }
func (c *fakeClock) Sec() float64            { return model.NowSec(c.Now()) }

// quiesce registers the goroutine baseline check LAST (cleanups run in reverse order).
func quiesce(t *testing.T) {
	t.Helper()
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })
}

func mustObj(t testing.TB, doc string) *jsonedit.Obj {
	t.Helper()
	o, err := jsonedit.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse %s: %v", doc, err)
	}
	return o
}

func raws(docs ...string) []json.RawMessage {
	out := make([]json.RawMessage, len(docs))
	for i, d := range docs {
		out[i] = json.RawMessage(d)
	}
	return out
}

type sinkCall struct {
	Provider string
	Models   []interface{}
	Revision string
}

type fakeSink struct {
	mu    sync.Mutex
	calls []sinkCall
}

func (s *fakeSink) ScheduleCatalog(provider string, models []interface{}, revision string) {
	s.mu.Lock()
	s.calls = append(s.calls, sinkCall{provider, models, revision})
	s.mu.Unlock()
}
func (s *fakeSink) n() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.calls) }

// env is a catalog wired to a real SQLite state store and a real local registry.
type env struct {
	clk   *fakeClock
	path  string
	db    *modelstore.DB
	store *modelstore.StateStore
	local *model.Local
	sink  *fakeSink
	cat   *Catalog
}

const testSource = "https://provider.test/v1/models"

func newEnv(t *testing.T, path string, clk *fakeClock, source string, ttl float64) *env {
	t.Helper()
	if clk == nil {
		clk = newClock()
	}
	if path == "" {
		path = filepath.Join(t.TempDir(), "state.db")
	}
	db, err := modelstore.Open(path, modelstore.Options{Now: clk.Now})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	store := db.State("nous", modelstore.StateConfig{CatalogTTLSec: int64(ttl), StatusWriteIntervalSec: 60})
	local, err := model.NewLocal("nous", model.Options{Persister: db, Now: clk.Now})
	if err != nil {
		t.Fatalf("local: %v", err)
	}
	sink := &fakeSink{}
	e := &env{clk: clk, path: path, db: db, store: store, local: local, sink: sink}
	e.cat = New(store, local, sink, source, ttl, Options{Now: clk.Now})
	t.Cleanup(e.cat.Close)
	return e
}

// fetcher counts calls and optionally blocks / fails.
type fetcher struct {
	calls atomic.Int32
	gate  chan struct{} // when non-nil, each call waits for it to be closed (or ctx)
	err   error
	docs  []string
}

func (f *fetcher) fetch(ctx context.Context) ([]json.RawMessage, error) {
	f.calls.Add(1)
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	return raws(f.docs...), nil
}

func ids(models []*jsonedit.Obj) []string {
	out := make([]string, len(models))
	for i, m := range models {
		out[i], _ = m.Str("id")
	}
	return out
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
