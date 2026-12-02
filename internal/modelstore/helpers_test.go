// Parity: shared test helpers (fake clock, temp databases, Python-format fixture rows) | MODEL-039, MODEL-036, MODEL-050
package modelstore

import (
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// fakeClock is a settable wall clock.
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

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func (c *fakeClock) Sec() float64 { return model.NowSec(c.Now()) }

func openDB(t *testing.T, path string, clk *fakeClock) *DB {
	t.Helper()
	opts := Options{}
	if clk != nil {
		opts.Now = clk.Now
	}
	d, err := Open(path, opts)
	if err != nil {
		t.Fatalf("Open(%s): %v", path, err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func tempDBPath(t *testing.T) string { return filepath.Join(t.TempDir(), "registry-state.db") }

// rawDB opens the file with a plain sqlite connection (the way a foreign process, e.g. the Python reference during
// a rollback, would see it).
func rawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", path+"?_busy_timeout=10000")
	if err != nil {
		t.Fatalf("raw open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func mustObj(t *testing.T, doc string) *jsonedit.Obj {
	t.Helper()
	o, err := jsonedit.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse %s: %v", doc, err)
	}
	return o
}

func objEntries(t *testing.T, docs ...string) []model.CatalogEntry {
	t.Helper()
	out := make([]model.CatalogEntry, len(docs))
	for i, d := range docs {
		out[i] = model.ObjectEntry(mustObj(t, d))
	}
	return out
}

func countRows(t *testing.T, db *sql.DB, q string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}
