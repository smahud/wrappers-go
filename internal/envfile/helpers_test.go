// Parity: n/a (test helpers)
package envfile

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/logx"
)

// syncBuf is a goroutine-safe log capture.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (s *syncBuf) Has(sub string) bool { return strings.Contains(s.String(), sub) }

type fixture struct {
	t     *testing.T
	dir   string
	path  string
	store *Store
	logs  *syncBuf
	log   *logx.Logger
}

func newFixture(t *testing.T, content string) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{t: t, dir: dir, path: filepath.Join(dir, ".env"), logs: &syncBuf{}}
	if content != "" {
		write(t, f.path, content)
	}
	f.store = NewStore(NewView(nil))
	root := logx.Setup(logx.Config{Stdout: f.logs})
	f.log = root.Logger("wrapper.env_reload")
	return f
}

func (f *fixture) service(apply ApplyFunc, mut func(*Config)) *Service {
	cfg := Config{Path: f.path, Apply: apply, Store: f.store, Log: f.log,
		Debounce: 50 * time.Millisecond, PollInterval: 100 * time.Millisecond,
		SkipDotenv: func() bool { return false }}
	if mut != nil {
		mut(&cfg)
	}
	s := NewService(cfg)
	f.t.Cleanup(s.Stop)
	return s
}

func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout after %s waiting for %s", d, what)
}

func settle() { time.Sleep(400 * time.Millisecond) }

// keysApply records the credential list derived from each applied FILE snapshot.
type keysApply struct {
	mu   sync.Mutex
	seen [][]string
}

func (k *keysApply) fn(snap Snapshot, _ *View) error {
	keys, err := ScanKeys(snap, `^NVIDIA_API_KEY(_\d+)?$`, DefaultMinKeyLength)
	if err != nil {
		return err
	}
	k.mu.Lock()
	k.seen = append(k.seen, keys)
	k.mu.Unlock()
	return nil
}

func (k *keysApply) last() ([]string, int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.seen) == 0 {
		return nil, 0
	}
	return k.seen[len(k.seen)-1], len(k.seen)
}

func atomicWrite(t *testing.T, dir, name, content string) {
	t.Helper()
	tmp := filepath.Join(dir, ".env.incoming")
	write(t, tmp, content)
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

func goroutinesSettle(base int) int {
	n := runtime.NumGoroutine()
	for i := 0; i < 100 && n > base; i++ {
		time.Sleep(20 * time.Millisecond)
		n = runtime.NumGoroutine()
	}
	return n
}

func eq(a, b []string) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

const (
	keyA = "fake-key-aaaaaaaaaaaaaaaaaa"
	keyB = "fake-key-bbbbbbbbbbbbbbbbbb"
	keyC = "fake-key-cccccccccccccccccc"
)

func contextCancelled() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}
