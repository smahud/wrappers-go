// Parity: docs/architecture/CORE_V2_DESIGN.md:304-305 (O2: no fake key in any log line), 283-291 (rule 1) | enabling WP09, owns no contract IDs
package runner

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/diff"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// TestMain lets this test binary act as a stand-in service: started with
// WD_STANDIN=1 (a scenario "env" entry) it answers HTTP on --port and, depending
// on WD_STANDIN_LOG, writes its fake upstream key to its log at boot, on a
// request to /v1/chat/*, or on SIGTERM. It is a real child process, so the log
// scanner of the runner sees what a leaking service would write.
func TestMain(m *testing.M) {
	if os.Getenv("WD_STANDIN") == "1" {
		standin()
		return
	}
	os.Exit(m.Run())
}

func standin() {
	port := ""
	for i, a := range os.Args {
		if a == "--port" && i+1 < len(os.Args) {
			port = os.Args[i+1]
		}
	}
	key := os.Getenv("NOUS_API_KEY_1")
	leak := func() { fmt.Fprintf(os.Stderr, "upstream auth header: Bearer %s\n", key) }
	mode := os.Getenv("WD_STANDIN_LOG")
	if mode == "boot" {
		leak()
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	go func() {
		<-term
		if mode == "term" {
			leak()
		}
		os.Exit(0)
	}()
	_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode == "request" && strings.HasPrefix(r.URL.Path, "/v1/chat/") {
			leak()
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
}

func standinTarget(t *testing.T) *ServiceTarget {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tg, err := NewServiceTarget(ServiceConfig{Kind: KindGo, Label: "standin", Bins: map[string]string{"nous": exe}, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tg.Close() })
	return tg
}

func standinScenario(t *testing.T, id, mode, path string, isolate bool) *scenario.Scenario {
	t.Helper()
	s := &scenario.Scenario{ID: id, Service: "nous", Keys: 1, Isolate: isolate,
		Env:      map[string]string{"WD_STANDIN": "1", "WD_STANDIN_LOG": mode},
		Requests: []scenario.Request{{Path: path, Method: "GET"}}}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	return s
}

func leaksOf(o *diff.Observation) string { return strings.Join(o.Leaks, "|") }

// O2: a fake key in a process log line fails the scenario (fresh process: the
// whole log is read when it stops).
func TestLogLeakInFreshProcessFailsTheScenario(t *testing.T) {
	tg := standinTarget(t)
	leaky := standinScenario(t, "leak-fresh", "request", "/v1/chat/completions", true)
	o, err := tg.Observe(leaky)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(leaksOf(o), "process log") && !strings.Contains(leaksOf(o), "log: credential") {
		t.Fatalf("a key written to the log must be reported: %q", leaksOf(o))
	}
	if r := Judge(leaky, o, o, &diff.AllowList{}); r.Verdict != diff.Fail || len(r.Diffs) == 0 || r.Diffs[0].Level != "O2" {
		t.Fatalf("a log leak must fail the scenario at O2: %+v", r)
	}
	clean := standinScenario(t, "clean-fresh", "none", "/v1/chat/completions", true)
	o, err = tg.Observe(clean)
	if err != nil || len(o.Leaks) != 0 {
		t.Fatalf("a clean log must not be reported: %v %v", o, err)
	}
}

// A shared process: findings during a scenario are attached to that scenario
// once, not again to the scenarios that follow it on the same process.
func TestLogLeakInSharedProcessIsAttributedOnce(t *testing.T) {
	tg := standinTarget(t)
	first, err := tg.Observe(standinScenario(t, "leak-shared-1", "request", "/v1/chat/completions", false))
	if err != nil {
		t.Fatal(err)
	}
	if leaksOf(first) == "" {
		t.Fatal("the leak during the first scenario must be reported on it")
	}
	second, err := tg.Observe(standinScenario(t, "leak-shared-2", "request", "/v1/other", false))
	if err != nil {
		t.Fatal(err)
	}
	if leaksOf(second) != "" {
		t.Fatalf("the already reported log lines must not be reported again: %q", leaksOf(second))
	}
	if ll := tg.LogLeaks(); len(ll) != 0 {
		t.Fatalf("nothing is left over: %v", ll)
	}
}

// A key written while a shared process stops (after its last scenario) cannot be
// attached to a scenario: Run reports it as a failing run-level result.
func TestLogLeakAfterTheLastScenarioFailsTheRun(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	mk := func() (Target, error) {
		return NewServiceTarget(ServiceConfig{Kind: KindGo, Label: "standin", Bins: map[string]string{"nous": exe}})
	}
	s := standinScenario(t, "leak-term", "term", "/v1/other", false)
	rs, _, _, err := Run(Options{Ref: mk, Cand: mk, Scenarios: []*scenario.Scenario{s}, Allowed: &diff.AllowList{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 2 || rs[0].Verdict != diff.Pass || rs[1].ID != LogLeaksID || rs[1].Verdict != diff.Fail {
		t.Fatalf("want the scenario to pass and a failing %s result: %+v", LogLeaksID, rs)
	}
	if !strings.Contains(rs[1].Error, "credential") || strings.Contains(rs[1].Error, "fake-nous-k1") {
		t.Fatalf("the finding must name the credential masked: %q", rs[1].Error)
	}
	res := diff.Summarise(diff.KindDifferential, "r", diff.TargetInfo{}, diff.TargetInfo{}, rs, time.Unix(0, 0))
	if res.Totals.Fail != 1 {
		t.Fatalf("the run must count as failed: %+v", res.Totals)
	}
	ors, _, err := RunOracle(OracleOptions{Target: mk, Scenarios: []*scenario.Scenario{s}, Allowed: &diff.AllowList{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ors) != 2 || ors[1].ID != LogLeaksID || ors[1].Verdict != diff.Fail {
		t.Fatalf("the oracle run must report it too: %+v", ors)
	}
}

// Design 5.3 rule 1 at the point of use: a scenario built in code that sends the
// service into the reference tree is refused before any process starts.
func TestObserveRefusesEnvPointingIntoTheReference(t *testing.T) {
	tg := standinTarget(t)
	s := &scenario.Scenario{ID: "env-ref", Service: "nous", Keys: 1, Env: map[string]string{"LOG_FILE": "/root/wrapper/x.log"},
		Requests: []scenario.Request{{Path: "/x", Method: "GET"}}}
	if _, err := tg.Observe(s); err == nil || !strings.Contains(err.Error(), "reference") {
		t.Fatalf("must be refused: %v", err)
	}
}

// Several workers share one copy and start groups concurrently while python
// reads _launch.py: the file is never empty or partial.
func TestWriteLauncherIsAtomicUnderConcurrentStarts(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "_launch.py"), []byte("import sys\n# stale, shorter"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var readers sync.WaitGroup
	bad := make(chan string, 1)
	for r := 0; r < 4; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				b, err := os.ReadFile(filepath.Join(dir, "_launch.py"))
				if err != nil {
					continue
				}
				if s := string(b); s != launcherPy && s != "import sys\n# stale, shorter" {
					select {
					case bad <- s:
					default:
					}
					return
				}
			}
		}()
	}
	var writers sync.WaitGroup
	for w := 0; w < 8; w++ {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for i := 0; i < 150; i++ {
				if _, err := writeLauncher(dir); err != nil {
					select {
					case bad <- "error: " + err.Error():
					default:
					}
					return
				}
			}
		}()
	}
	writers.Wait()
	close(stop)
	readers.Wait()
	select {
	case s := <-bad:
		t.Fatalf("a reader saw an empty or partial launcher: %q", s)
	default:
	}
	b, _ := os.ReadFile(filepath.Join(dir, "_launch.py"))
	if string(b) != launcherPy {
		t.Fatalf("launcher content %q", b)
	}
	if es, _ := filepath.Glob(filepath.Join(dir, "_launch-*.tmp")); len(es) != 0 {
		t.Fatalf("temporary launcher files left behind: %v", es)
	}
	// unchanged content is not rewritten
	st1, _ := os.Stat(filepath.Join(dir, "_launch.py"))
	if _, err := writeLauncher(dir); err != nil {
		t.Fatal(err)
	}
	st2, _ := os.Stat(filepath.Join(dir, "_launch.py"))
	if !os.SameFile(st1, st2) {
		t.Fatal("an up-to-date launcher must be left alone")
	}
}
