// Parity: n/a (test helpers: in-process runner and the re-exec helper process)
package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuf) String() string      { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
func (s *syncBuf) Has(sub string) bool { return strings.Contains(s.String(), sub) }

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

// running is an in-process RunWith instance.
type running struct {
	t      *testing.T
	out    *syncBuf
	store  *envfile.Store
	stop   context.CancelFunc
	addr   atomic.Value // net.Addr
	code   atomic.Int64
	done   atomic.Bool
	wg     sync.WaitGroup
	logDir string
}

// testSpec is a minimal service Spec: stdout logging, no validation unless set.
func testSpec(build func(ctx context.Context, rt *Runtime) (http.Handler, []Task, error)) Spec {
	return Spec{
		Name: "testsvc", DefaultHost: "127.0.0.1", DefaultPort: 0, HostEnv: "LISTEN_HOST", PortEnv: "LISTEN_PORT",
		EnvFile: ".env", Log: LogSpec{Name: "wrapper-test"}, Build: build,
		Messages: Messages{Ready: "READY %s:%d", Stopping: "STOPPING", Drained: "DRAINED", DrainTimeout: "DRAIN-TIMEOUT %d", Complete: "COMPLETE"},
	}
}

func okHandler() func(context.Context, *Runtime) (http.Handler, []Task, error) {
	return func(context.Context, *Runtime) (http.Handler, []Task, error) {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }), nil, nil
	}
}

func startApp(t *testing.T, spec Spec, environ []string, args ...string) *running {
	t.Helper()
	r := &running{t: t, out: &syncBuf{}, store: envfile.NewStore(nil), logDir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	r.stop = cancel
	environ = append([]string{"LOG_FILE=" + filepath.Join(r.logDir, "app.log")}, environ...)
	if len(args) == 0 {
		args = []string{"--port", "0"}
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		code := RunWith(spec, RunOptions{Args: args, Environ: environ, Stdout: r.out, Stderr: r.out, Stop: ctx, Store: r.store,
			OnListen: func(a net.Addr) { r.addr.Store(a) }})
		r.code.Store(int64(code))
		r.done.Store(true)
	}()
	t.Cleanup(func() { cancel(); r.wg.Wait() })
	return r
}

func (r *running) waitListening() net.Addr {
	r.t.Helper()
	waitFor(r.t, 10*time.Second, "listener", func() bool { return r.addr.Load() != nil || r.done.Load() })
	if r.addr.Load() == nil {
		r.t.Fatalf("app exited with %d before listening:\n%s", r.code.Load(), r.out.String())
	}
	return r.addr.Load().(net.Addr)
}

func (r *running) url(path string) string {
	a := r.waitListening().(*net.TCPAddr)
	return fmt.Sprintf("http://127.0.0.1:%d%s", a.Port, path)
}

func (r *running) shutdown() int {
	r.t.Helper()
	r.stop()
	r.wg.Wait()
	return int(r.code.Load())
}

// runToExit runs a spec that is expected to fail startup and returns its exit code and output.
func runToExit(t *testing.T, spec Spec, environ []string, args ...string) (int, string) {
	t.Helper()
	out := &syncBuf{}
	environ = append([]string{"LOG_FILE=" + filepath.Join(t.TempDir(), "app.log")}, environ...)
	if len(args) == 0 {
		args = []string{"--port", "0"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	code := RunWith(spec, RunOptions{Args: args, Environ: environ, Stdout: out, Stderr: out, Stop: ctx, Store: envfile.NewStore(nil)})
	return code, out.String()
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := c.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func writeEnv(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
