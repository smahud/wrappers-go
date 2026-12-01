// Parity: nvidia-python/src/main.py:5390-5430; nous/src/main.py:3105-3180; openrouter/src/main.py:755-822; common/middleware.py:111-125; WRAPPER_CONTRACT.md:228-232,279-324 | DEPLOY-026, DEPLOY-032, CONTRACT-002, CONTRACT-036, CONTRACT-038, HOT-004, HOT-031, HOT-032, HOT-039, AUTH-042, LOG-002, LOG-003
package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

func newTestLogger(out io.Writer) *logx.Logger {
	return logx.Setup(logx.Config{Stdout: out, Label: "t"}).Logger("t")
}

const helperEnv = "WP03_APP_HELPER"

// TestMain turns the test binary into the dummy service used by the subprocess tests: the real
// Run(spec) with real signal handling, exactly what a cmd/*/main.go does.
func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		os.Exit(Run(helperSpec()))
	}
	os.Exit(m.Run())
}

// helperSpec is a dummy service: /slow streams 6 chunks 250 ms apart and ends with "done"; the supervised
// task and OnStop print markers so the shutdown order is visible in the process output.
func helperSpec() Spec {
	s := testSpec(func(ctx context.Context, rt *Runtime) (http.Handler, []Task, error) {
		mux := http.NewServeMux()
		mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
			fl := w.(http.Flusher)
			w.WriteHeader(200)
			for i := 0; i < 6; i++ {
				fmt.Fprintf(w, "chunk-%d\n", i)
				fl.Flush()
				time.Sleep(250 * time.Millisecond)
			}
			fmt.Fprint(w, "done\n")
		})
		mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "pong") })
		task := Task{Name: "ticker", Run: func(ctx context.Context) error {
			<-ctx.Done()
			fmt.Println("MARK TASK-JOINED")
			return nil
		}}
		return mux, []Task{task}, nil
	})
	s.OnStop = []func(context.Context){
		func(context.Context) { fmt.Println("MARK ONSTOP-1") },
		func(context.Context) { fmt.Println("MARK ONSTOP-2") },
	}
	return s
}

var readyRE = regexp.MustCompile(`READY 127\.0\.0\.1:(\d+)`)

type helperProc struct {
	cmd    *exec.Cmd
	out    *syncBuf
	port   int
	exited chan struct{}
	code   int
}

func startHelper(t *testing.T, extra ...string) *helperProc {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append([]string{
		helperEnv + "=1",
		"HOME=" + t.TempDir(),
		"WRAPPER_SKIP_DOTENV=true",
		"LISTEN_HOST=127.0.0.1",
		"LISTEN_PORT=0",
		"LOG_FILE=" + filepath.Join(t.TempDir(), "helper.log"),
	}, extra...)
	p := &helperProc{cmd: cmd, out: &syncBuf{}, exited: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = p.out, p.out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		err := cmd.Wait()
		p.code = cmd.ProcessState.ExitCode()
		_ = err
		close(p.exited)
	}()
	t.Cleanup(func() {
		select {
		case <-p.exited:
		default:
			_ = cmd.Process.Kill()
			<-p.exited
		}
	})
	waitFor(t, 15*time.Second, "helper READY line", func() bool { return readyRE.MatchString(p.out.String()) })
	m := readyRE.FindStringSubmatch(p.out.String())
	p.port, _ = strconv.Atoi(m[1])
	return p
}

func (p *helperProc) hasExited() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

func (p *helperProc) addr() string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(p.port)) }

// drainWithSignal opens a slow stream, delivers sig mid-stream and asserts the stream completes in full,
// the process stays alive until the drain ends, the listener closes, and the exit code is 0.
func drainWithSignal(t *testing.T, sig syscall.Signal) *helperProc {
	t.Helper()
	p := startHelper(t)
	started := time.Now()
	resp, err := http.Get("http://" + p.addr() + "/slow")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	rd := bufio.NewReader(resp.Body)
	line, err := rd.ReadString('\n')
	if err != nil || line != "chunk-0\n" {
		t.Fatalf("first chunk %q %v", line, err)
	}
	if err := p.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	// The listener closes promptly: new connections are refused while the old stream continues.
	waitFor(t, 3*time.Second, "listener closed after "+sig.String(), func() bool {
		c, err := net.DialTimeout("tcp", p.addr(), 200*time.Millisecond)
		if err == nil {
			c.Close()
			return false
		}
		return true
	})
	var got []string
	for {
		l, err := rd.ReadString('\n')
		if l != "" {
			got = append(got, strings.TrimSuffix(l, "\n"))
		}
		// The process is still alive while the stream is open (until the drain ends).
		if len(got) == 2 && p.hasExited() {
			t.Fatal("process exited before the open stream completed")
		}
		if err != nil {
			if err != io.EOF {
				t.Fatalf("stream broke: %v after %v", err, got)
			}
			break
		}
	}
	want := []string{"chunk-1", "chunk-2", "chunk-3", "chunk-4", "chunk-5", "done"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("stream chunks %v, want %v", got, want)
	}
	select {
	case <-p.exited:
	case <-time.After(10 * time.Second):
		t.Fatalf("process did not exit after the drain:\n%s", p.out.String())
	}
	if p.code != 0 {
		t.Fatalf("exit code %d, want 0:\n%s", p.code, p.out.String())
	}
	if el := time.Since(started); el > 15*time.Second {
		t.Fatalf("shutdown took %v (must be far below TimeoutStopSec)", el)
	}
	return p
}

func TestC_DEPLOY_026_sigterm_drains_open_stream_and_exits_zero(t *testing.T) {
	p := drainWithSignal(t, syscall.SIGTERM)
	out := p.out.String()
	for _, m := range []string{"STOPPING", "DRAINED", "MARK TASK-JOINED", "MARK ONSTOP-2", "MARK ONSTOP-1", "COMPLETE"} {
		if !strings.Contains(out, m) {
			t.Fatalf("missing %q in shutdown output:\n%s", m, out)
		}
	}
	if strings.Contains(out, "DRAIN-TIMEOUT") {
		t.Fatalf("drain must not time out:\n%s", out)
	}
}

func TestC_CONTRACT_036_graceful_shutdown_order_sigint_and_sigterm(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		sig := sig
		t.Run(sig.String(), func(t *testing.T) {
			p := drainWithSignal(t, sig)
			out := p.out.String()
			order := []string{"STOPPING", "DRAINED", "MARK TASK-JOINED", "MARK ONSTOP-2", "MARK ONSTOP-1", "COMPLETE"}
			last := -1
			for _, m := range order {
				i := strings.Index(out, m)
				if i < 0 || i < last {
					t.Fatalf("shutdown steps out of order at %q:\n%s", m, out)
				}
				last = i
			}
		})
	}
}

// gate is a handler that blocks until released or its request context ends.
type gate struct {
	entered  chan struct{}
	release  chan struct{}
	inFlight atomic.Int64
	ctxEnded atomic.Bool
}

func newGate() *gate { return &gate{entered: make(chan struct{}, 8), release: make(chan struct{})} }

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.inFlight.Add(1)
	defer g.inFlight.Add(-1)
	fl, _ := w.(http.Flusher)
	w.WriteHeader(200)
	fmt.Fprint(w, "open\n")
	if fl != nil {
		fl.Flush()
	}
	g.entered <- struct{}{}
	select {
	case <-g.release:
		fmt.Fprint(w, "closed\n")
	case <-r.Context().Done():
		g.ctxEnded.Store(true)
	}
}

func TestC_DEPLOY_026_drain_timeout_cancels_base_context_and_still_exits_zero(t *testing.T) {
	checker := inv.Start()
	g := newGate()
	spec := testSpec(func(context.Context, *Runtime) (http.Handler, []Task, error) { return g, nil, nil })
	spec.InFlight = func() int { return int(g.inFlight.Load()) }
	var tracker sync.WaitGroup
	spec.Drain = func(ctx context.Context) error {
		done := make(chan struct{})
		go func() { tracker.Wait(); close(done) }()
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r := startApp(t, spec, []string{"SHUTDOWN_DRAIN_SEC=1"})
	url := r.url("/")
	tracker.Add(1)
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Get(url)
	if err != nil {
		t.Fatal(err)
	}
	<-g.entered
	started := time.Now()
	go func() {
		// the tracker is released when the handler returns (base context cancelled)
		for g.inFlight.Load() > 0 || !g.ctxEnded.Load() {
			time.Sleep(5 * time.Millisecond)
		}
		tracker.Done()
	}()
	code := r.shutdown()
	elapsed := time.Since(started)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if code != 0 {
		t.Fatalf("exit code %d after drain timeout, want 0:\n%s", code, r.out.String())
	}
	if elapsed < 900*time.Millisecond || elapsed > 8*time.Second {
		t.Fatalf("drain window not honoured: %v", elapsed)
	}
	if !g.ctxEnded.Load() {
		t.Fatal("the base context must be cancelled when the drain window expires so streams abort")
	}
	if strings.Contains(string(body), "closed") {
		t.Fatalf("stream was aborted, not completed: %q", body)
	}
	if !r.out.Has("DRAIN-TIMEOUT 1") {
		t.Fatalf("drain timeout warning with the remaining count missing:\n%s", r.out.String())
	}
	checker.AssertQuiescent(t)
}

func TestC_DEPLOY_026_shutdown_waits_for_open_request_without_timeout(t *testing.T) {
	g := newGate()
	spec := testSpec(func(context.Context, *Runtime) (http.Handler, []Task, error) { return g, nil, nil })
	r := startApp(t, spec, nil)
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Get(r.url("/"))
	if err != nil {
		t.Fatal(err)
	}
	<-g.entered
	r.stop()
	time.Sleep(300 * time.Millisecond)
	if r.done.Load() {
		t.Fatal("the process must stay alive while a request is in progress")
	}
	close(g.release)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "open\nclosed\n" {
		t.Fatalf("body %q", body)
	}
	r.wg.Wait()
	if r.code.Load() != 0 || !r.out.Has("DRAINED") || r.out.Has("DRAIN-TIMEOUT") {
		t.Fatalf("code=%d\n%s", r.code.Load(), r.out.String())
	}
}

func TestC_HOT_031_env_watcher_stops_first_on_shutdown(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	writeEnv(t, envPath, "NVIDIA_API_KEY=fake-key-aaaaaaaaaaaaaa\n")
	g := newGate()
	var reloads atomic.Int64
	var rtp atomic.Pointer[Runtime]
	spec := testSpec(func(ctx context.Context, rt *Runtime) (http.Handler, []Task, error) {
		rtp.Store(rt)
		rt.OnReload(func(envfile.Snapshot, *envfile.View) error { reloads.Add(1); return nil })
		return g, nil, nil
	})
	r := startApp(t, spec, []string{"WRAPPER_ENV_FILE=" + envPath})
	r.waitListening()
	rt := rtp.Load()
	waitFor(t, 5*time.Second, "env watcher running", func() bool {
		w := rt.ReloadStatus().Watcher
		return w == envfile.WatcherWatchdog || w == envfile.WatcherPolling
	})
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Get(r.url("/"))
	if err != nil {
		t.Fatal(err)
	}
	<-g.entered
	r.stop()
	// While the request is still draining the watcher is already stopped, and file edits are ignored.
	waitFor(t, 5*time.Second, "watcher stopped before the drain ends", func() bool {
		return rt.ReloadStatus().Watcher == envfile.WatcherStopped
	})
	if r.done.Load() {
		t.Fatal("the process must still be draining")
	}
	writeEnv(t, envPath, "NVIDIA_API_KEY=fake-key-bbbbbbbbbbbbbb\n")
	time.Sleep(1500 * time.Millisecond)
	if reloads.Load() != 0 {
		t.Fatal("no reload may race the drain/teardown")
	}
	close(g.release)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	r.wg.Wait()
	if r.code.Load() != 0 {
		t.Fatalf("code %d", r.code.Load())
	}
}

func TestC_HOT_032_pool_is_built_before_the_watcher_starts(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	writeEnv(t, envPath, "NVIDIA_API_KEY=fake-key-aaaaaaaaaaaaaa\n")
	var watcherAtBuild atomic.Value
	var applies atomic.Int64
	var rtp atomic.Pointer[Runtime]
	spec := testSpec(func(ctx context.Context, rt *Runtime) (http.Handler, []Task, error) {
		rtp.Store(rt)
		watcherAtBuild.Store(rt.ReloadStatus().Watcher)
		rt.OnReload(func(envfile.Snapshot, *envfile.View) error { applies.Add(1); return nil })
		// The file changes while Build (the destructive boot pool rebuild) is still running: nothing
		// watches yet, so nothing may be applied concurrently with it.
		writeEnv(t, envPath, "NVIDIA_API_KEY=fake-key-bbbbbbbbbbbbbb\n")
		time.Sleep(600 * time.Millisecond)
		if n := applies.Load(); n != 0 {
			t.Errorf("a reload applied during Build (%d)", n)
		}
		if g := rt.ReloadStatus().Generation; g != 0 {
			t.Errorf("generation advanced during Build: %d", g)
		}
		return okHandler_(), nil, nil
	})
	r := startApp(t, spec, []string{"WRAPPER_ENV_FILE=" + envPath})
	r.waitListening()
	rt := rtp.Load()
	if w := watcherAtBuild.Load(); w != envfile.WatcherStopped {
		t.Fatalf("watcher state during Build = %v, want stopped (pool load first)", w)
	}
	if st := rt.ReloadStatus(); st.Watcher == envfile.WatcherStopped || st.Generation != 0 || !st.BootSnapshotRecorded {
		t.Fatalf("after Build the watcher runs, the boot snapshot is recorded and nothing was applied: %+v", st)
	}
	// Starting the watcher never applies the file by itself: only a later change does.
	time.Sleep(500 * time.Millisecond)
	if rt.ReloadStatus().Generation != 0 || applies.Load() != 0 {
		t.Fatal("Start must not apply")
	}
	writeEnv(t, envPath, "NVIDIA_API_KEY=fake-key-cccccccccccccc\n")
	waitFor(t, 5*time.Second, "reload after Build", func() bool { return rt.ReloadStatus().Generation == 1 })
	if applies.Load() != 1 {
		t.Fatalf("applies %d", applies.Load())
	}
}

func okHandler_() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") })
}

func TestC_DEPLOY_026_supervised_tasks_are_cancelled_and_joined(t *testing.T) {
	checker := inv.Start()
	var order []string
	var mu sync.Mutex
	rec := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	var started sync.WaitGroup
	started.Add(3)
	spec := testSpec(func(ctx context.Context, rt *Runtime) (http.Handler, []Task, error) {
		mk := func(name string) Task {
			return Task{Name: name, Run: func(c context.Context) error {
				started.Done()
				<-c.Done()
				time.Sleep(20 * time.Millisecond) // slow cleanup must still be joined before OnStop
				rec("task-" + name)
				return nil
			}}
		}
		return okHandler_(), []Task{mk("a"), mk("b"), mk("c")}, nil
	})
	spec.OnStop = []func(context.Context){
		func(context.Context) { rec("onstop-1") },
		func(context.Context) { rec("onstop-2") },
	}
	r := startApp(t, spec, nil)
	r.waitListening()
	started.Wait()
	if code := r.shutdown(); code != 0 {
		t.Fatalf("code %d", code)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 5 {
		t.Fatalf("order %v", order)
	}
	for i := 0; i < 3; i++ {
		if !strings.HasPrefix(order[i], "task-") {
			t.Fatalf("every supervised task must be joined before OnStop: %v", order)
		}
	}
	if order[3] != "onstop-2" || order[4] != "onstop-1" {
		t.Fatalf("OnStop runs in reverse order: %v", order)
	}
	checker.AssertQuiescent(t)
}

func TestSupervisorRecoversPanicsAndStopIsIdempotent(t *testing.T) {
	checker := inv.Start()
	out := &syncBuf{}
	log := newTestLogger(out)
	s := NewSupervisor(context.Background(), log)
	s.Go(Task{Name: "boom", Run: func(context.Context) error { panic("kaboom") }})
	s.Go(Task{Name: "fail", Run: func(context.Context) error { return fmt.Errorf("broken") }})
	stuck := make(chan struct{})
	s.Go(Task{Name: "stuck", Run: func(context.Context) error { <-stuck; return nil }})
	waitFor(t, 2*time.Second, "panic logged", func() bool { return out.Has("task boom panicked: kaboom") && out.Has("task fail stopped: broken") })
	left := s.Stop(100 * time.Millisecond)
	if len(left) != 1 || left[0] != "stuck" {
		t.Fatalf("Stop must report the task that did not return: %v", left)
	}
	if s.Go(Task{Name: "late", Run: func(context.Context) error { return nil }}) {
		t.Fatal("Go after Stop must be refused")
	}
	close(stuck)
	if left := s.Stop(2 * time.Second); len(left) != 0 {
		t.Fatalf("second Stop joins the rest: %v", left)
	}
	checker.AssertQuiescent(t)
}

func TestC_CONTRACT_002_port_plan_and_bind_defaults(t *testing.T) {
	want := map[string]int{NameNvidia: 9101, NameNous: 9102, NameOpenRouter: 9103, NameDashboard: 9106, NameRegistry: 9200}
	if len(Ports) != len(want) {
		t.Fatalf("Ports %v", Ports)
	}
	for n, p := range want {
		if Ports[n] != p {
			t.Errorf("%s port %d, want %d", n, Ports[n], p)
		}
	}
	for n, p := range Ports {
		if p == 9100 || p == 9104 || p == 9105 {
			t.Errorf("%s uses reserved port %d (9100 model-fetcher MCP, 9104-9105 frozen)", n, p)
		}
	}
	type bind struct {
		spec Spec
		host string
		port int
		hEnv string
		pEnv string
	}
	for _, b := range []bind{
		{Nvidia(), "127.0.0.1", 9101, "LISTEN_HOST", "LISTEN_PORT"},
		{Nous(), "127.0.0.1", 9102, "LISTEN_HOST", "LISTEN_PORT"},
		{OpenRouter(), "0.0.0.0", 9103, "LISTEN_HOST", "LISTEN_PORT"},
		{Dashboard(), "127.0.0.1", 9106, "LISTEN_HOST", "LISTEN_PORT"},
		{Registry(), "127.0.0.1", 9200, "MODEL_REGISTRY_HOST", "MODEL_REGISTRY_PORT"},
	} {
		if b.spec.DefaultHost != b.host || b.spec.DefaultPort != b.port || b.spec.HostEnv != b.hEnv || b.spec.PortEnv != b.pEnv {
			t.Errorf("%s: %s:%d (%s/%s), want %s:%d (%s/%s)", b.spec.Name, b.spec.DefaultHost, b.spec.DefaultPort,
				b.spec.HostEnv, b.spec.PortEnv, b.host, b.port, b.hEnv, b.pEnv)
		}
	}
	// A non-integer LISTEN_PORT fails startup.
	spec := Nous()
	spec.Log.DefaultFile = ""
	spec.Build = okHandler()
	code, out := runToExit(t, spec, []string{"LISTEN_PORT=abc", "WRAPPER_SKIP_DOTENV=true"}, "--host", "127.0.0.1")
	if code != 1 || !strings.Contains(out, "❌ ERROR: LISTEN_PORT: invalid literal for int() with base 10: 'abc'") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestC_DEPLOY_032_bind_precedence_flags_env_defaults(t *testing.T) {
	free := func() int {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
	listenAddr := func(spec Spec, environ []string, args ...string) *net.TCPAddr {
		spec.Log.DefaultFile = ""
		spec.Build = okHandler()
		r := startApp(t, spec, append(environ, "WRAPPER_SKIP_DOTENV=true"), args...)
		return r.waitListening().(*net.TCPAddr)
	}
	// Environment-driven bind (LISTEN_HOST/LISTEN_PORT) is honoured when no flag is given.
	p1 := free()
	a := listenAddr(Nvidia(), []string{"NVIDIA_API_KEY=k", "BEARER_TOKEN=t", "LISTEN_HOST=127.0.0.1", "LISTEN_PORT=" + strconv.Itoa(p1)}, "--")
	if a.Port != p1 || !a.IP.IsLoopback() {
		t.Fatalf("env bind: %v want 127.0.0.1:%d", a, p1)
	}
	// --host/--port are authoritative over LISTEN_* (systemd passes them).
	p2 := free()
	b := listenAddr(Nous(), []string{"LISTEN_HOST=0.0.0.0", "LISTEN_PORT=" + strconv.Itoa(p1)}, "--host", "127.0.0.1", "--port", strconv.Itoa(p2))
	if b.Port != p2 || !b.IP.IsLoopback() {
		t.Fatalf("flag bind: %v want 127.0.0.1:%d", b, p2)
	}
	// The registry has no CLI args in the original: its bind is env-driven by MODEL_REGISTRY_HOST/PORT.
	p3 := free()
	c := listenAddr(Registry(), []string{"MODEL_REGISTRY_HOST=127.0.0.1", "MODEL_REGISTRY_PORT=" + strconv.Itoa(p3)}, "--")
	if c.Port != p3 {
		t.Fatalf("registry bind %v want port %d", c, p3)
	}
	// A bad flag value is a usage error (exit 2) and nothing starts.
	spec := Nous()
	spec.Build = okHandler()
	if code, _ := runToExit(t, spec, nil, "--port", "notanumber"); code != 2 {
		t.Fatalf("bad flag exit code %d, want 2", code)
	}
}

// AUTH-042 is covered here only for its bind half (default host and port per wrapper). The routes half
// (/docs, /redoc, /openapi.json: not served on nvidia, unauthenticated on nous, 401 without a token on
// openrouter) is asserted by the service owners (WP22 nous, WP23 openrouter, WP24 nvidia, with the auth
// middleware of WP06) and is recorded as a partial waiver in testdata/waivers/WP03.json. The name
// deliberately does not claim the whole ID.
func TestAUTH_042_bind_half_default_bind_exposure_per_wrapper(t *testing.T) {
	// NVIDIA and NOUS default to loopback; OPENROUTER defaults to all interfaces (code, not docs).
	if Nvidia().DefaultHost != "127.0.0.1" || Nous().DefaultHost != "127.0.0.1" {
		t.Fatal("nvidia and nous bind loopback by default")
	}
	if OpenRouter().DefaultHost != "0.0.0.0" {
		t.Fatal("openrouter binds 0.0.0.0 by default (BIND_HOST/LISTEN_HOST default in the original code)")
	}
	// The default is really what listens: no env, no flags.
	spec := OpenRouter()
	spec.Log.DefaultFile = ""
	spec.DefaultPort = 0
	spec.Build = okHandler()
	r := startApp(t, spec, []string{"WRAPPER_SKIP_DOTENV=true"}, "--")
	if a := r.waitListening().(*net.TCPAddr); !a.IP.IsUnspecified() {
		t.Fatalf("openrouter default listener %v is not the wildcard address", a)
	}
}

func TestC_CONTRACT_038_invalid_integer_env_fails_startup(t *testing.T) {
	spec := Nvidia()
	spec.Log.DefaultFile = ""
	spec.Build = okHandler()
	base := []string{"NVIDIA_API_KEY=fake-key-aaaaaaaaaaaaaa", "BEARER_TOKEN=tok", "WRAPPER_SKIP_DOTENV=true"}
	// Every module-level int()/float() read of the nvidia import chain fails startup on its own (the
	// original raises ValueError while importing): proven per variable, with the variable named.
	// REQUEST_TIMEOUT_SEC is the or-chain, covered below.
	var bad []string
	for _, n := range NvidiaIntVars {
		bad = append(bad, n+"=abc", n+"=", n+"=1.5")
	}
	for _, n := range NvidiaFloatVars {
		bad = append(bad, n+"=soon", n+"=")
	}
	if len(NvidiaIntVars) < 20 {
		t.Fatalf("the nvidia preset lists %d integer variables; the original converts 14 in main.py alone", len(NvidiaIntVars))
	}
	for _, b := range bad {
		code, out := runToExit(t, spec, append([]string{b}, base...), "--port", "0")
		if code != 1 || !strings.Contains(out, "❌ ERROR: "+strings.SplitN(b, "=", 2)[0]+": ") {
			t.Errorf("%s: code=%d out=%q", b, code, out)
		}
	}
	// The port variable is always checked.
	if code, out := runToExit(t, spec, append([]string{"LISTEN_PORT=x"}, base...), "--port", "0"); code != 1 || !strings.Contains(out, "LISTEN_PORT") {
		t.Errorf("LISTEN_PORT: code=%d out=%q", code, out)
	}
	// Valid forms (int() accepts surrounding whitespace, a sign and underscores) start.
	good := append([]string{"MAX_CONNECTIONS= 200 ", "RATE_LIMIT_RPM=+6_00", "RESPONSES_STORE_TTL_SEC=3600.5",
		"GEN_TIMEOUT_SEC=900", "VERIFY_INTERVAL=1_800", "LOKI_FLUSH_INTERVAL=2.5"}, base...)
	r := startApp(t, spec, good, "--port", "0")
	r.waitListening()
	r.shutdown()
}

// REQUEST_TIMEOUT_SEC is int(env.get("REQUEST_TIMEOUT_SEC") or env.get("REQUEST_TIMEOUT") or "600"):
// an empty first name falls through to the legacy name and then to the default; the first non-empty
// value is the one converted (nvidia-python/src/main.py:1274).
func TestC_CONTRACT_038_request_timeout_or_chain_quirk(t *testing.T) {
	spec := Nvidia()
	spec.Log.DefaultFile = ""
	spec.Build = okHandler()
	base := []string{"NVIDIA_API_KEY=fake-key-aaaaaaaaaaaaaa", "BEARER_TOKEN=tok", "WRAPPER_SKIP_DOTENV=true"}
	fail := func(env ...string) {
		t.Helper()
		code, out := runToExit(t, spec, append(append([]string{}, env...), base...), "--port", "0")
		if code != 1 || !strings.Contains(out, "❌ ERROR: ") {
			t.Errorf("%v: code=%d out=%q, want startup failure", env, code, out)
		}
	}
	ok := func(env ...string) {
		t.Helper()
		r := startApp(t, spec, append(append([]string{}, env...), base...), "--port", "0")
		r.waitListening()
		r.shutdown()
	}
	fail("REQUEST_TIMEOUT_SEC=abc")
	fail("REQUEST_TIMEOUT_SEC=abc", "REQUEST_TIMEOUT=30") // the first non-empty name is converted
	fail("REQUEST_TIMEOUT_SEC= ")                         // whitespace is truthy in Python, int(" ") fails
	fail("REQUEST_TIMEOUT=abc")                           // legacy name converted when the new one is absent
	fail("REQUEST_TIMEOUT_SEC=", "REQUEST_TIMEOUT=abc")   // empty new name falls through to the legacy one
	ok("REQUEST_TIMEOUT_SEC=")                            // empty means the default
	ok("REQUEST_TIMEOUT_SEC=", "REQUEST_TIMEOUT=")        // both empty: default
	ok("REQUEST_TIMEOUT_SEC=60", "REQUEST_TIMEOUT=abc")   // legacy name is never read when the new one is set
	ok("REQUEST_TIMEOUT=45")
}

// HOT-003: the boot grammar is per wrapper. nvidia and openrouter call python-dotenv load_dotenv(), nous
// has a private loader, the hot-reload service keeps the shared grammar (HOT-005).
func TestC_HOT_003_presets_select_the_boot_grammar_of_each_wrapper(t *testing.T) {
	if Nvidia().Boot.Dialect != envfile.DialectDotenv || OpenRouter().Boot.Dialect != envfile.DialectDotenv {
		t.Fatal("nvidia and openrouter boot with python-dotenv semantics")
	}
	if Nous().Boot.Dialect != envfile.DialectNousBoot {
		t.Fatal("nous boots with its private loader")
	}
	// End to end: the quoted value with an inline comment, an escape and an interpolation load like
	// python-dotenv for nvidia/openrouter, and keep the shared/nous reading for nous.
	dir := t.TempDir()
	envPath := dir + "/.env"
	writeEnv(t, envPath, "NVIDIA_API_KEY=\"nvapi-abc def\" # primary\nNOTE=\"a\\nb\"\nREF=${HOME_FAKE}x\n")
	run := func(spec Spec) map[string]string {
		var rtp atomic.Pointer[Runtime]
		spec.Log.DefaultFile = ""
		spec.Validate = nil
		spec.IntVars, spec.IntChains, spec.FloatVars = nil, nil, nil
		spec.Build = func(ctx context.Context, rt *Runtime) (http.Handler, []Task, error) {
			rtp.Store(rt)
			return okHandler_(), nil, nil
		}
		r := startApp(t, spec, []string{"WRAPPER_ENV_FILE=" + envPath, "HOME_FAKE=/fake"})
		r.waitListening()
		defer r.shutdown()
		return rtp.Load().Env.Load().Map()
	}
	for _, spec := range []Spec{Nvidia(), OpenRouter()} {
		got := run(spec)
		if got["NVIDIA_API_KEY"] != "nvapi-abc def" || got["NOTE"] != "a\nb" || got["REF"] != "/fakex" {
			t.Errorf("%s: python-dotenv reading expected, got %q %q %q", spec.Name, got["NVIDIA_API_KEY"], got["NOTE"], got["REF"])
		}
	}
	if got := run(Nous()); got["NVIDIA_API_KEY"] != `"nvapi-abc def"` || got["REF"] != "${HOME_FAKE}x" {
		t.Errorf("nous: private loader reading expected, got %q %q", got["NVIDIA_API_KEY"], got["REF"])
	}
}

func TestC_HOT_004_skip_dotenv_exact_true_at_boot_and_truthy_set_for_the_service(t *testing.T) {
	dir := t.TempDir()
	envPath := dir + "/.env"
	newSpec := func() (Spec, *atomic.Pointer[Runtime]) {
		var rtp atomic.Pointer[Runtime]
		s := testSpec(func(ctx context.Context, rt *Runtime) (http.Handler, []Task, error) {
			rtp.Store(rt)
			return okHandler_(), nil, nil
		})
		return s, &rtp
	}
	boot := func(skip string) (*Runtime, *running) {
		writeEnv(t, envPath, "FROM_FILE=yes\n")
		s, rtp := newSpec()
		r := startApp(t, s, []string{"WRAPPER_ENV_FILE=" + envPath, "WRAPPER_SKIP_DOTENV=" + skip})
		r.waitListening()
		return rtp.Load(), r
	}
	// exactly "true" (any case): the boot load is skipped and no service exists.
	for _, v := range []string{"true", "TRUE"} {
		rt, r := boot(v)
		if _, ok := r.store.Load().Lookup("FROM_FILE"); ok {
			t.Errorf("%q: the boot load must be skipped", v)
		}
		if st := rt.ReloadStatus(); st.Watcher != envfile.WatcherStopped || st.Generation != 0 {
			t.Errorf("%q: no watcher service: %+v", v, st)
		}
		r.shutdown()
	}
	// "1"/"yes"/"on" and " yes " are NOT exact "true": the boot load runs, but the reload service is disabled.
	for _, v := range []string{"1", "yes", "on", " yes "} {
		rt, r := boot(v)
		if got := r.store.Load().Get("FROM_FILE"); got != "yes" {
			t.Errorf("%q: the boot load must run, FROM_FILE=%q", v, got)
		}
		st := rt.ReloadStatus()
		if st.Watcher != envfile.WatcherDisabled && st.Watcher != envfile.WatcherStopped {
			t.Errorf("%q: reload service must not run: %+v", v, st)
		}
		writeEnv(t, envPath, "FROM_FILE=changed\n")
		time.Sleep(500 * time.Millisecond)
		if got := r.store.Load().Get("FROM_FILE"); got != "yes" || rt.ReloadStatus().Generation != 0 {
			t.Errorf("%q: hot reload must be disabled (FROM_FILE=%q)", v, got)
		}
		r.shutdown()
	}
	// Unset: the service runs and reloads.
	s, rtp := newSpec()
	writeEnv(t, envPath, "FROM_FILE=one\n")
	r := startApp(t, s, []string{"WRAPPER_ENV_FILE=" + envPath})
	r.waitListening()
	writeEnv(t, envPath, "FROM_FILE=two\n")
	waitFor(t, 5*time.Second, "reload", func() bool { return r.store.Load().Get("FROM_FILE") == "two" })
	if rtp.Load().ReloadStatus().Generation < 1 {
		t.Fatal("generation")
	}
}

func TestC_HOT_039_each_process_reloads_independently(t *testing.T) {
	// No cross-process coordination, locking or shared state: two services on the same file each keep
	// their own generation counter and apply the same content on their own.
	dir := t.TempDir()
	envPath := dir + "/.env"
	writeEnv(t, envPath, "NVIDIA_API_KEY=fake-key-aaaaaaaaaaaaaa\n")
	mk := func() (*Runtime, *running) {
		var rtp atomic.Pointer[Runtime]
		s := testSpec(func(ctx context.Context, rt *Runtime) (http.Handler, []Task, error) {
			rtp.Store(rt)
			return okHandler_(), nil, nil
		})
		r := startApp(t, s, []string{"WRAPPER_ENV_FILE=" + envPath})
		r.waitListening()
		return rtp.Load(), r
	}
	a, ra := mk()
	b, rb := mk()
	writeEnv(t, envPath, "NVIDIA_API_KEY=fake-key-bbbbbbbbbbbbbb\n")
	waitFor(t, 5*time.Second, "both reload", func() bool { return a.ReloadStatus().Generation >= 1 && b.ReloadStatus().Generation >= 1 })
	// A forced reload of one process does not advance the other.
	gb := b.ReloadStatus().Generation
	if !a.Reload("manual") || a.ReloadStatus().Generation < 2 {
		t.Fatal("manual reload of a")
	}
	if b.ReloadStatus().Generation != gb {
		t.Fatal("generation is per process")
	}
	if ra.store.Load().Get("NVIDIA_API_KEY") != "fake-key-bbbbbbbbbbbbbb" || rb.store.Load().Get("NVIDIA_API_KEY") != "fake-key-bbbbbbbbbbbbbb" {
		t.Fatal("both processes converge on the file content")
	}
}

func TestC_LOG_002_json_log_mode_through_run(t *testing.T) {
	spec := testSpec(okHandler())
	r := startApp(t, spec, []string{"WRAPPER_JSON_LOG=TRUE", "WRAPPER_SKIP_DOTENV=true"})
	r.waitListening()
	r.shutdown()
	sc := bufio.NewScanner(strings.NewReader(r.out.String()))
	n := 0
	re := regexp.MustCompile(`^\{"ts": "\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ", "level": "INFO", "logger": "wrapper-test", "msg": ".*"\}$`)
	for sc.Scan() {
		if !re.MatchString(sc.Text()) {
			t.Fatalf("not a JSON log record: %q", sc.Text())
		}
		n++
	}
	if n < 3 {
		t.Fatalf("expected the lifecycle records, got %d:\n%s", n, r.out.String())
	}
}

func TestC_LOG_003_unwritable_log_file_never_prevents_startup(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "afile")
	writeEnv(t, blocker, "x")
	spec := testSpec(okHandler())
	out := &syncBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	var addr atomic.Value
	done := make(chan int, 1)
	go func() {
		done <- RunWith(spec, RunOptions{Args: []string{"--port", "0"}, Environ: []string{"LOG_FILE=" + filepath.Join(blocker, "sub", "x.log"), "WRAPPER_SKIP_DOTENV=true"},
			Stdout: out, Stderr: out, Stop: ctx, Store: envfile.NewStore(nil), OnListen: func(a net.Addr) { addr.Store(a) }})
	}()
	waitFor(t, 10*time.Second, "listening despite an unwritable LOG_FILE", func() bool { return addr.Load() != nil })
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("code %d", code)
	}
	if !out.Has("log file unavailable") || !out.Has("READY 127.0.0.1:") {
		t.Fatalf("stdout logging must continue:\n%s", out.String())
	}
}
