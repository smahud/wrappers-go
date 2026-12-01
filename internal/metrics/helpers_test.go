// Parity: n/a (test helpers for the metrics package)
package metrics

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const t0 = 1_700_000_000 // fixed fake-clock origin (unix seconds)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(t0, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Set(sec int64) {
	c.mu.Lock()
	c.t = time.Unix(sec, 0)
	c.mu.Unlock()
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newNvidia(t *testing.T, clk Clock, mut func(*Config)) (*Recorder, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "metrics.db")
	cfg := Config{Profile: ProfileNvidia, DBPath: path, Clock: clk}
	if mut != nil {
		mut(&cfg)
	}
	r, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { r.Close() })
	return r, path
}

// roDB opens a second, read-only connection: it sees committed data only.
func roDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func readGolden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// goldenSchema parses testdata/schema_golden.txt into name -> stored sql.
func goldenSchema(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, blk := range strings.Split(readGolden(t, "schema_golden.txt"), "== ")[1:] {
		nl := strings.Index(blk, "\n")
		out[blk[:nl]] = strings.TrimRight(blk[nl+1:], "\n")
	}
	return out
}

func f64(v float64) *float64 { return &v }
func i64(v int64) *int64     { return &v }
func str(v string) *string   { return &v }

func intVal(t *testing.T, v interface{}) int64 {
	t.Helper()
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	}
	t.Fatalf("not numeric: %#v", v)
	return 0
}

func contextWithCancel() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}
