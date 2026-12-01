// Parity: tests/e2e_runtime/process_isolation.py:1-72, conftest.py:1-125, tests/test_wrapper_scope.py:62-108 | DEPLOY-007, CONTRACT-051
package isolation

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

// TestMain doubles as the trivial dummy service of the launcher self-test: when
// TESTKIT_DUMMY is set the test binary behaves as a tiny HTTP service that
// binds --port, writes its state under the isolated TMPDIR and exits 0 on SIGTERM.
func TestMain(m *testing.M) {
	if os.Getenv("TESTKIT_DUMMY") != "" {
		os.Exit(dummyService())
	}
	os.Exit(m.Run())
}

func dummyService() int {
	port := ""
	for i, a := range os.Args {
		if a == "--port" && i+1 < len(os.Args) {
			port = os.Args[i+1]
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		return 3
	}
	state := filepath.Join(os.Getenv("TMPDIR"), "dummy-state.txt")
	_ = os.WriteFile(state, []byte(fmt.Sprintf("pid=%d\n", os.Getpid())), 0o600)
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	mux.HandleFunc("/env", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(os.Environ())
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		for i := 0; i < 5; i++ {
			io.WriteString(w, "tick\n")
			w.(http.Flusher).Flush()
			time.Sleep(60 * time.Millisecond)
		}
	})
	srv := &http.Server{Handler: mux}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() { _ = srv.Serve(l) }()
	fmt.Println("dummy listening on", l.Addr())
	<-sig
	_ = os.WriteFile(state, []byte("stopped\n"), 0o600)
	return 0
}

func TestEnvIsAllowListedAndStateIsTemp(t *testing.T) {
	os.Setenv("PARENT_ONLY_SECRET", "must-not-leak")
	defer os.Unsetenv("PARENT_ONLY_SECRET")
	e := NewEnv(t)
	m := e.Map()
	if _, ok := m["PARENT_ONLY_SECRET"]; ok {
		t.Fatal("parent environment leaked into the isolated env")
	}
	if m["WRAPPER_SKIP_DOTENV"] != "true" || m["FREE_ONLY"] != "no" || m["MODEL_REGISTRY_URL"] != "" {
		t.Errorf("fixed isolation values wrong: %v", m)
	}
	for _, k := range []string{"MODEL_STATE_DB", "MODEL_REGISTRY_DB", "METRICS_DB", "METRICS_SNAPSHOT_FILE", "CATALOG_DB", "LOG_FILE", "EVENTS_FILE", "ALERT_OUTPUT", "NGC_CONTEXT_CACHE_FILE", "AUTH_PATH", "HOME", "TMPDIR"} {
		if !strings.HasPrefix(m[k], e.Dir) {
			t.Errorf("%s=%q is outside the temp state dir %s", k, m[k], e.Dir)
		}
	}
	if !strings.HasPrefix(m["LOKI_PUSH_URL"], "http://127.0.0.1:0/") || m["VERIFY_ON_BOOT"] != "false" {
		t.Errorf("network-facing settings not disabled: %v", m)
	}
	env := e.Environ()
	for i := 1; i < len(env); i++ {
		if env[i-1] >= env[i] {
			t.Fatal("Environ is not sorted")
		}
	}
	e.Set("X", "1")
	if e.Get("X") != "1" || len(FakeKeys("nvidia", 3)) != 3 || FakeKeys("nvidia", 3)[2] != "fake-nvidia-k3" {
		t.Error("Set/FakeKeys")
	}
	if err := GuardReference(e.Dir); err != nil {
		t.Errorf("temp dir refused: %v", err)
	}
}

func TestFreePortAvoidsReservedRange(t *testing.T) {
	for i := 0; i < 20; i++ {
		p, err := FreePort()
		if err != nil || (p >= ReservedLow && p <= ReservedHigh) || p < 1024 {
			t.Fatalf("FreePort = %d, %v", p, err)
		}
	}
	if err := AssertPortsFree(9150); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("reserved port accepted: %v", err)
	}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	defer l.Close()
	busy := l.Addr().(*net.TCPAddr).Port
	if err := AssertPortsFree(busy); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Errorf("busy port accepted: %v", err)
	}
	free, _ := FreePort()
	if err := AssertPortsFree(free); err != nil {
		t.Errorf("free port refused: %v", err)
	}
}

func TestGuardReferenceRefusesTheReadOnlyTree(t *testing.T) {
	for _, p := range []string{ReferenceRoot, ReferenceRoot + "/nous/src", ReferenceRoot + "/../wrapper/common"} {
		if err := GuardReference(p); err == nil {
			t.Errorf("%s was not refused", p)
		}
	}
	if err := GuardReference("/usr/bin", "", t.TempDir()); err != nil {
		t.Errorf("unrelated paths refused: %v", err)
	}
	link := filepath.Join(t.TempDir(), "sneaky")
	if err := os.Symlink(ReferenceRoot, link); err == nil {
		if GuardReference(link) == nil {
			t.Error("symlink into the reference tree was not refused")
		}
	}
	e := NewEnv(t)
	if _, err := Start(Spec{Bin: "/bin/true", Env: e, Dir: ReferenceRoot}); err == nil {
		t.Error("Start accepted a working directory inside the reference tree")
	}
	if _, err := Start(Spec{Bin: "/bin/true", Env: e, ExtraEnv: map[string]string{"PYTHONPATH": ReferenceRoot + "/common"}}); err == nil {
		t.Error("Start accepted a PYTHONPATH inside the reference tree")
	}
	if _, err := Start(Spec{Bin: "/bin/true"}); err == nil {
		t.Error("Start accepted a missing Env")
	}
}

func TestLauncherBootsDummyOnRandomPortWithTempState(t *testing.T) {
	os.Setenv("PARENT_ONLY_SECRET", "must-not-leak")
	defer os.Unsetenv("PARENT_ONLY_SECRET")
	c := inv.Start()
	e := NewEnv(t)
	p, err := Start(Spec{Bin: os.Args[0], Env: e, PortFlag: "--port", ExtraEnv: map[string]string{"TESTKIT_DUMMY": "1"}, StopTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	if p.Port < 1024 || (p.Port >= ReservedLow && p.Port <= ReservedHigh) || !strings.HasSuffix(p.URL, fmt.Sprint(p.Port)) {
		t.Fatalf("port %d url %s", p.Port, p.URL)
	}
	if err := p.WaitReady("/health", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	// temp state written inside the isolated dir
	st, err := os.ReadFile(filepath.Join(e.Dir, "dummy-state.txt"))
	if err != nil || !strings.HasPrefix(string(st), "pid=") {
		t.Fatalf("state file: %q %v", st, err)
	}
	// the child received only the allow-listed environment
	resp, err := http.Get(p.URL + "/env")
	if err != nil {
		t.Fatal(err)
	}
	var env []string
	_ = json.NewDecoder(resp.Body).Decode(&env)
	resp.Body.Close()
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "PARENT_ONLY_SECRET") || !strings.Contains(joined, "WRAPPER_SKIP_DOTENV=true") || !strings.Contains(joined, "TMPDIR="+e.Dir) {
		t.Errorf("child environment not isolated:\n%s", joined)
	}
	// SIGTERM: a stream in progress completes, exit code 0
	done := make(chan string, 1)
	go func() {
		r, err := http.Get(p.URL + "/slow")
		if err != nil {
			done <- "err " + err.Error()
			return
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		done <- string(b)
	}()
	time.Sleep(80 * time.Millisecond)
	if code := p.Stop(); code != 0 {
		t.Errorf("exit code %d, log: %s", code, p.Log())
	}
	if got := <-done; !strings.Contains(got, "tick") {
		t.Errorf("stream: %q", got)
	}
	if st, _ := os.ReadFile(filepath.Join(e.Dir, "dummy-state.txt")); string(st) != "stopped\n" {
		t.Errorf("state after stop: %q", st)
	}
	if p.Stop() != 0 {
		t.Error("Stop is not idempotent")
	}
	if !strings.Contains(p.Log(), "dummy listening") {
		t.Errorf("log not captured: %q", p.Log())
	}
	http.DefaultClient.CloseIdleConnections()
	c.Settle = time.Second
	if v := c.Check(); len(v) != 0 {
		t.Errorf("launcher leaked: %v", v)
	}
}

func TestLauncherKillsAChildThatIgnoresSIGTERM(t *testing.T) {
	e := NewEnv(t)
	p, err := Start(Spec{Bin: "/bin/sh", Args: []string{"-c", "trap '' TERM; while true; do sleep 1; done"}, Env: e, StopTimeout: 300 * time.Millisecond})
	if err != nil {
		t.Skip("no /bin/sh")
	}
	time.Sleep(100 * time.Millisecond)
	if code := p.Stop(); code != -1 {
		t.Errorf("killed child exit = %d, want -1", code)
	}
	if _, err := p.Wait(time.Second); err != nil {
		t.Error(err)
	}
	if err := p.WaitReady("/health", 200*time.Millisecond); err == nil || !strings.Contains(err.Error(), "exited") {
		t.Errorf("WaitReady on a dead child: %v", err)
	}
}
