// Parity: tests/test_env_reload_hot_swap.py:113-147 | HOT-009, HOT-012, HOT-013, HOT-014, HOT-015, HOT-016, HOT-023, HOT-029, HOT-030, HOT-040, HOT-043
package envfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestC_HOT_009_initialize_boot_snapshot_and_failure_mode(t *testing.T) {
	f := newFixture(t, "NVIDIA_API_KEY="+keyA+"\nBEARER_TOKEN=tok\n")
	f.store.Publish(NewView(map[string]string{"UNTOUCHED": "1"}))
	applied := 0
	svc := f.service(func(Snapshot, *View) error { applied++; return nil }, nil)
	if !svc.Initialize() {
		t.Fatal("Initialize on a valid file must return true")
	}
	st := svc.Status()
	if !st.BootSnapshotRecorded || st.OwnedVariables != 2 || st.Generation != 0 || st.LastResult != ResultNotRun {
		t.Fatalf("status after Initialize: %+v", st)
	}
	if applied != 0 || f.store.Load().Len() != 1 {
		t.Fatal("Initialize records the baseline but never applies or publishes")
	}
	snap, _ := ParseFile(f.path)
	if svc.fingerprint != Fingerprint(snap) {
		t.Fatal("fingerprint must be recorded at boot")
	}

	// Corrupt boot file: failed, 'boot parse: <error>', empty baseline, still usable.
	f2 := newFixture(t, "")
	write(t, f2.path, "A=1\x00B=2")
	svc2 := f2.service(nil, nil)
	if svc2.Initialize() {
		t.Fatal("Initialize on a corrupt file must return false")
	}
	st = svc2.Status()
	if st.LastResult != ResultFailed || st.LastError == nil || *st.LastError != "boot parse: binary/corrupt content (NUL byte)" {
		t.Fatalf("status: %+v", st)
	}
	if st.BootSnapshotRecorded || st.OwnedVariables != 0 || svc2.fingerprint != "" {
		t.Fatalf("baseline must stay empty: %+v fp=%q", st, svc2.fingerprint)
	}
	if !f2.logs.Has("[env-reload] " + f2.path + ": binary/corrupt content (NUL byte)") {
		t.Fatalf("warning line missing: %q", f2.logs.String())
	}
	// The service still starts and recovers once the file is repaired.
	write(t, f2.path, "A=1\n")
	if !svc2.ReloadNow("test") || svc2.Status().LastError != nil {
		t.Fatal("recovery after a failed boot parse")
	}
}

func TestC_HOT_012_service_defaults_and_constructor(t *testing.T) {
	if DefaultDebounce != 250*time.Millisecond || DefaultPollInterval != time.Second {
		t.Fatal("defaults must be debounce 0.25 s and poll 1.0 s")
	}
	svc := NewService(Config{Path: "some/./dir/../.env", Store: NewStore(nil)})
	if svc.cfg.Debounce != DefaultDebounce || svc.cfg.PollInterval != DefaultPollInterval {
		t.Fatalf("constructor defaults: %v %v", svc.cfg.Debounce, svc.cfg.PollInterval)
	}
	if svc.Path() != filepath.Clean("some/./dir/../.env") {
		t.Fatalf("path = %q", svc.Path())
	}
	st := svc.Status()
	if st.Generation != 0 || st.LastResult != "not_run" || st.LastError != nil || st.LastEventAt != nil ||
		st.LastAppliedAt != nil || st.LastReloadMS != nil || st.Watcher != "stopped" || st.BootSnapshotRecorded || st.OwnedVariables != 0 {
		t.Fatalf("initial status: %+v", st)
	}
	// Non-positive overrides fall back to the defaults; explicit values are kept.
	svc = NewService(Config{Path: "x", Debounce: -1, PollInterval: 0, Store: NewStore(nil)})
	if svc.cfg.Debounce != DefaultDebounce || svc.cfg.PollInterval != DefaultPollInterval {
		t.Fatal("non-positive values use defaults")
	}
	svc = NewService(Config{Path: "x", Debounce: 5 * time.Millisecond, PollInterval: 7 * time.Millisecond, Store: NewStore(nil)})
	if svc.cfg.Debounce != 5*time.Millisecond || svc.cfg.PollInterval != 7*time.Millisecond {
		t.Fatal("explicit values are kept")
	}
}

func TestC_HOT_013_status_shape(t *testing.T) {
	f := newFixture(t, "A=1\n")
	svc := f.service(nil, nil)
	b, err := json.Marshal(svc.Status())
	if err != nil {
		t.Fatal(err)
	}
	want := `{"source":"` + f.path + `","watcher":"stopped","generation":0,"last_result":"not_run","last_error":null,` +
		`"last_event_at":null,"last_applied_at":null,"last_reload_ms":null,"boot_snapshot_recorded":false,"owned_variables":0}`
	if string(b) != want {
		t.Fatalf("status JSON\n got %s\nwant %s", b, want)
	}
	svc.Initialize()
	svc.ReloadNow("test")
	var m map[string]interface{}
	b, _ = json.Marshal(svc.Status())
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if len(m) != 10 {
		t.Fatalf("status has %d fields, want exactly 10", len(m))
	}
	if m["generation"].(float64) != 1 || m["last_result"] != "ok" || m["last_error"] != nil ||
		m["boot_snapshot_recorded"] != true || m["owned_variables"].(float64) != 1 {
		t.Fatalf("status after reload: %v", m)
	}
	if _, ok := m["last_applied_at"].(float64); !ok {
		t.Fatal("last_applied_at must be a float epoch")
	}
	if _, ok := m["last_reload_ms"].(float64); !ok {
		t.Fatal("last_reload_ms must be a float")
	}

	// Not exposed over HTTP: the package neither imports net/http nor installs signal handlers.
	entries, _ := os.ReadDir(".")
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), e.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range file.Imports {
			if p := strings.Trim(imp.Path.Value, `"`); p == "net/http" || p == "os/signal" {
				t.Fatalf("%s imports %s: no route or signal may trigger a reload", e.Name(), p)
			}
		}
	}
}

func TestC_HOT_014_reload_now_generation_accounting(t *testing.T) {
	// Port of test_service_reload_applies_and_reports_generations.
	f := newFixture(t, "NVIDIA_API_KEY="+keyA+"\nBEARER_TOKEN=tok1\n")
	pool := &keysApply{}
	svc := f.service(pool.fn, nil)
	if !svc.Initialize() {
		t.Fatal("initialize")
	}
	write(t, f.path, "NVIDIA_API_KEY="+keyB+"\nBEARER_TOKEN=tok1\n")
	if !svc.ReloadNow("test") || svc.Generation() != 1 || svc.Status().LastResult != "ok" {
		t.Fatalf("gen1: %+v", svc.Status())
	}
	if keys, _ := pool.last(); !eq(keys, []string{keyB}) {
		t.Fatalf("applied = %v", keys)
	}
	// Zero-key file applies (gen2).
	write(t, f.path, "BEARER_TOKEN=tok1\n")
	if !svc.ReloadNow("test") {
		t.Fatal("zero-key reload")
	}
	if keys, _ := pool.last(); len(keys) != 0 {
		t.Fatalf("zero-key apply: %v", keys)
	}
	// Corrupt file returns false, generation stays 2, status failed, LKG semantics.
	before := f.store.Load()
	write(t, f.path, "\x00\x01garbage")
	if svc.ReloadNow("test") {
		t.Fatal("corrupt reload must return false")
	}
	st := svc.Status()
	if st.Generation != 2 || st.LastResult != "failed" || st.LastError == nil || *st.LastError != "binary/corrupt content (NUL byte)" {
		t.Fatalf("after corrupt: %+v", st)
	}
	if f.store.Load() != before {
		t.Fatal("a corrupt file must not publish anything")
	}
	if !f.logs.Has("[env-reload] keeping last-known-good (test): binary/corrupt content (NUL byte)") {
		t.Fatalf("log: %q", f.logs.String())
	}
	// Repair applies again and clears the error.
	write(t, f.path, "NVIDIA_API_KEY="+keyC+"\n")
	if !svc.ReloadNow("test") || svc.Status().LastError != nil {
		t.Fatal("repair")
	}
	if keys, _ := pool.last(); !eq(keys, []string{keyC}) {
		t.Fatalf("applied = %v", keys)
	}

	// Generation advances on EVERY successful reload, even when the file content is unchanged.
	g := svc.Generation()
	svc.ReloadNow("touch")
	svc.ReloadNow("touch")
	if svc.Generation() != g+2 {
		t.Fatalf("unchanged file: generation %d -> %d", g, svc.Generation())
	}
	if !f.logs.Has("[env-reload] generation 1 applied (test): set=2 removed=0 keys_in_file=2") {
		t.Fatalf("applied log line missing: %q", f.logs.String())
	}

	// Apply failure: returns false, last_error 'apply failed: <exc>', generation and ownership baseline
	// NOT updated; the reconciled view is still published (the original mutated os.environ first).
	f3 := newFixture(t, "K=1\n")
	var fail atomic.Bool
	fail.Store(true)
	svc3 := f3.service(func(Snapshot, *View) error {
		if fail.Load() {
			return errors.New("pool exploded")
		}
		return nil
	}, nil)
	svc3.Initialize()
	write(t, f3.path, "K=2\nNEW=1\n")
	if svc3.ReloadNow("test") {
		t.Fatal("apply failure must return false")
	}
	st = svc3.Status()
	if st.Generation != 0 || st.LastResult != "failed" || st.LastError == nil || *st.LastError != "apply failed: pool exploded" {
		t.Fatalf("apply failure status: %+v", st)
	}
	if st.OwnedVariables != 1 || svc3.fingerprint == Fingerprint(Snapshot{"K": "2", "NEW": "1"}) {
		t.Fatal("previous/fingerprint must not be updated by a failed apply")
	}
	if f3.store.Load().Get("K") != "2" || f3.store.Load().Get("NEW") != "1" {
		t.Fatal("reconcile effects are visible even though apply failed (parity with the original)")
	}
	if !f3.logs.Has("[env-reload] apply failed (test): pool exploded") {
		t.Fatalf("log: %q", f3.logs.String())
	}
	fail.Store(false)
	if !svc3.ReloadNow("retry") || svc3.Generation() != 1 || svc3.Status().LastError != nil {
		t.Fatal("a later successful reload recovers")
	}
	// A panicking hook is an apply failure, not a crash.
	svc4 := f3.service(func(Snapshot, *View) error { panic("boom") }, nil)
	if svc4.ReloadNow("p") || *svc4.Status().LastError != "apply failed: boom" {
		t.Fatalf("panic handling: %+v", svc4.Status())
	}
}

func TestC_HOT_015_corrupt_or_unreadable_keeps_last_known_good(t *testing.T) {
	f := newFixture(t, "NVIDIA_API_KEY="+keyA+"\nBEARER_TOKEN=tok\n")
	f.store.Publish(NewView(map[string]string{"NVIDIA_API_KEY": keyA, "BEARER_TOKEN": "tok"}))
	pool := &keysApply{}
	svc := f.service(pool.fn, nil)
	svc.Initialize()
	if !svc.ReloadNow("t") {
		t.Fatal("initial reload")
	}
	lkg := f.store.Load()
	_, n := pool.last()

	corrupt := map[string][]byte{
		"NUL":      []byte("NVIDIA_API_KEY=x\x00\x01\x02 corrupt"),
		"non-UTF8": []byte("NVIDIA_API_KEY=\xff\xfe\n"),
	}
	for name, content := range corrupt {
		if err := os.WriteFile(f.path, content, 0o644); err != nil {
			t.Fatal(err)
		}
		if svc.ReloadNow("t") {
			t.Fatalf("%s: must fail", name)
		}
		if f.store.Load() != lkg || f.store.Load().Get("NVIDIA_API_KEY") != keyA {
			t.Fatalf("%s: environment must be unchanged", name)
		}
		if _, n2 := pool.last(); n2 != n {
			t.Fatalf("%s: nothing partial may be applied", name)
		}
		if st := svc.Status(); st.LastResult != "failed" || st.LastError == nil {
			t.Fatalf("%s: status %+v", name, st)
		}
	}
	// I/O error: the path is now a directory.
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.path, 0o755); err != nil {
		t.Fatal(err)
	}
	if svc.ReloadNow("t") || !strings.HasPrefix(*svc.Status().LastError, "read error: ") {
		t.Fatalf("I/O error: %+v", svc.Status())
	}
	if f.store.Load() != lkg {
		t.Fatal("I/O error must keep the last-known-good environment")
	}
	// Repair: the next reload applies normally and last_error is cleared.
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	write(t, f.path, "NVIDIA_API_KEY="+keyB+"\nBEARER_TOKEN=tok\n")
	if !svc.ReloadNow("t") {
		t.Fatal("recovery")
	}
	if st := svc.Status(); st.LastResult != "ok" || st.LastError != nil {
		t.Fatalf("status after repair: %+v", st)
	}
	if keys, _ := pool.last(); !eq(keys, []string{keyB}) || f.store.Load().Get("NVIDIA_API_KEY") != keyB {
		t.Fatalf("repair not applied: %v", keys)
	}
}

func TestC_HOT_016_zero_key_generation_is_valid(t *testing.T) {
	f := newFixture(t, "NVIDIA_API_KEY="+keyA+"\nBEARER_TOKEN=tok\n")
	f.store.Publish(NewView(map[string]string{"NVIDIA_API_KEY": keyA, "BEARER_TOKEN": "tok", "OS_ONLY": "x"}))
	pool := &keysApply{}
	svc := f.service(pool.fn, nil)
	svc.Initialize()

	for name, mutate := range map[string]func(){
		"empty file":        func() { write(t, f.path, "") },
		"no provider lines": func() { write(t, f.path, "SOMETHING_ELSE=1\n") },
		"deleted file":      func() { _ = os.Remove(f.path) },
	} {
		write(t, f.path, "NVIDIA_API_KEY="+keyA+"\nBEARER_TOKEN=tok\n")
		if !svc.ReloadNow("setup") {
			t.Fatal("setup reload")
		}
		if keys, _ := pool.last(); !eq(keys, []string{keyA}) {
			t.Fatalf("%s: setup keys %v", name, keys)
		}
		mutate()
		if !svc.ReloadNow(name) {
			t.Fatalf("%s: a zero-key snapshot is a valid generation", name)
		}
		if keys, _ := pool.last(); len(keys) != 0 {
			t.Fatalf("%s: pool must be empty, got %v", name, keys)
		}
		v := f.store.Load()
		if _, ok := v.Lookup("NVIDIA_API_KEY"); ok || v.Get("OS_ONLY") != "x" {
			t.Fatalf("%s: file-owned variables removed, others kept", name)
		}
		if st := svc.Status(); st.LastResult != "ok" || st.LastError != nil {
			t.Fatalf("%s: %+v", name, st)
		}
	}
	// Recovery: re-adding a key makes the pool non-empty again with no restart.
	write(t, f.path, "NVIDIA_API_KEY="+keyB+"\n")
	if !svc.ReloadNow("recover") {
		t.Fatal("recover")
	}
	if keys, _ := pool.last(); !eq(keys, []string{keyB}) || f.store.Load().Get("NVIDIA_API_KEY") != keyB {
		t.Fatalf("recovery keys %v", keys)
	}
}

func TestC_HOT_023_apply_hook_is_synchronous_with_error_isolation(t *testing.T) {
	f := newFixture(t, "K=1\n")
	set := NewCallbackSet(f.log)
	var order []string
	var mu sync.Mutex
	rec := func(n string) { mu.Lock(); order = append(order, n); mu.Unlock() }
	set.Register(func(Snapshot, *View) error { rec("pool-sync"); time.Sleep(30 * time.Millisecond); return nil })
	set.Register(func(Snapshot, *View) error { rec("failing"); return errors.New("callback broke") })
	set.Register(func(Snapshot, *View) error { rec("panicking"); panic("callback panic") })
	set.Register(func(Snapshot, *View) error { rec("last"); return nil })
	svc := f.service(set.Apply, nil)
	svc.Initialize()
	write(t, f.path, "K=2\n")

	start := time.Now()
	ok := svc.ReloadNow("t")
	took := time.Since(start)

	// Synchronous: every callback finished before the reload returned and the generation advanced.
	mu.Lock()
	got := fmt.Sprint(order)
	mu.Unlock()
	if got != "[pool-sync failing panicking last]" {
		t.Fatalf("callback order/isolation: %s", got)
	}
	if took < 30*time.Millisecond {
		t.Fatalf("reload returned after %v, before the slow callback finished", took)
	}
	// Error isolation: callback failures never fail the reload.
	if !ok || svc.Generation() != 1 || svc.Status().LastResult != "ok" {
		t.Fatalf("callback failures must not fail the reload: %+v", svc.Status())
	}
	if !f.logs.Has("[env] reload callback failed: callback broke") || !f.logs.Has("[env] reload callback failed: callback panic") {
		t.Fatalf("callback failure log lines missing: %q", f.logs.String())
	}
	// last_reload_ms covers the (synchronous) apply.
	if ms := *svc.Status().LastReloadMS; ms < 30 {
		t.Fatalf("last_reload_ms = %v, apply took >= 30 ms", ms)
	}
	// The hook receives the FILE snapshot and the reconciled view.
	var gotSnap Snapshot
	var gotView *View
	svc2 := f.service(func(s Snapshot, v *View) error { gotSnap, gotView = s, v; return nil }, nil)
	svc2.ReloadNow("t")
	if gotSnap["K"] != "2" || gotView.Get("K") != "2" {
		t.Fatal("apply must receive snapshot and view")
	}
}

func TestC_HOT_029_reloads_are_serialised_and_never_run_after_stop(t *testing.T) {
	f := newFixture(t, "A=1\n")
	var active, maxActive, applied int32
	svc := f.service(func(Snapshot, *View) error {
		n := atomic.AddInt32(&active, 1)
		for {
			m := atomic.LoadInt32(&maxActive)
			if n <= m || atomic.CompareAndSwapInt32(&maxActive, m, n) {
				break
			}
		}
		time.Sleep(2 * time.Millisecond)
		atomic.AddInt32(&applied, 1)
		atomic.AddInt32(&active, -1)
		return nil
	}, nil)
	svc.Initialize()

	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if !svc.ReloadNow(fmt.Sprintf("t%d", i)) {
				t.Errorf("reload %d failed", i)
			}
		}(i)
	}
	wg.Wait()
	if maxActive != 1 {
		t.Fatalf("concurrent triggers must run one after another, saw %d at once", maxActive)
	}
	if applied != 64 || svc.Generation() != 64 {
		t.Fatalf("each trigger re-parses and applies: applied=%d gen=%d", applied, svc.Generation())
	}

	// A watcher trigger that fires while the service is stopping is dropped with the original warning.
	f2 := newFixture(t, "A=1\n")
	svc2 := f2.service(nil, nil)
	ctx, cancel := contextCancelled()
	cancel()
	svc2.scheduleReload(ctx)
	if svc2.Generation() != 0 || !f2.logs.Has("[env-reload] service loop unavailable; reload dropped") {
		t.Fatalf("trigger after stop must be dropped: gen=%d logs=%q", svc2.Generation(), f2.logs.String())
	}
}

func TestC_HOT_030_stop_is_idempotent_and_joins(t *testing.T) {
	base := goroutinesSettle(0)
	f := newFixture(t, "X=1\n")
	for _, force := range []bool{false, true} {
		svc := f.service(nil, func(c *Config) { c.ForcePolling = force })
		svc.Initialize()
		svc.Stop() // stop before start is safe
		if svc.Status().Watcher != WatcherStopped {
			t.Fatal("watcher must be 'stopped'")
		}
		if !svc.Start() {
			t.Fatal("start")
		}
		mode := svc.Status().Watcher
		if mode != WatcherWatchdog && mode != WatcherPolling {
			t.Fatalf("mode %q", mode)
		}
		if !svc.Start() { // a second Start does not spawn another goroutine
			t.Fatal("second start")
		}
		svc.Stop()
		svc.Stop() // idempotent
		if svc.Status().Watcher != "stopped" {
			t.Fatalf("watcher after stop = %q", svc.Status().Watcher)
		}
		// A stopped service can be started again (wrappers stop before creating a new one).
		if !svc.Start() {
			t.Fatal("restart")
		}
		svc.Stop()
	}
	if n := goroutinesSettle(base); n > base {
		t.Fatalf("goroutines after Stop: %d, baseline %d", n, base)
	}
	// With WRAPPER_SKIP_DOTENV truthy stop leaves 'disabled'.
	skip := true
	svc := f.service(nil, func(c *Config) { c.SkipDotenv = func() bool { return skip } })
	svc.Stop()
	if svc.Status().Watcher != WatcherDisabled {
		t.Fatal("stop with skip must report 'disabled'")
	}
}

func TestC_HOT_040_log_lines_carry_no_key_material(t *testing.T) {
	f := newFixture(t, "NVIDIA_API_KEY="+keyA+"\nBEARER_TOKEN=very-secret-token\nQUOTED=\"sekrit value\"\n")
	svc := f.service(func(Snapshot, *View) error { return nil }, nil)
	svc.Initialize()
	write(t, f.path, "NVIDIA_API_KEY="+keyB+"\nBEARER_TOKEN=very-secret-token-2\n")
	svc.ReloadNow("file-event")
	write(t, f.path, "NVIDIA_API_KEY="+keyC+"\x00")
	svc.ReloadNow("file-event")
	failing := f.service(func(Snapshot, *View) error { return errors.New("sync failed") }, nil)
	write(t, f.path, "NVIDIA_API_KEY="+keyC+"\n")
	failing.ReloadNow("file-event")
	svc.Start()
	svc.Stop()

	logs := f.logs.String()
	for _, secret := range []string{keyA, keyB, keyC, "very-secret-token", "sekrit value", "fake-key-"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("log contains key material %q:\n%s", secret, logs)
		}
	}
	for _, want := range []string{
		"[env-reload] generation 1 applied (file-event): set=2 removed=0 keys_in_file=2", // numbers only
		"[env-reload] keeping last-known-good (file-event): binary/corrupt content (NUL byte)",
		"[env-reload] apply failed (file-event): sync failed",
		"[env-reload] watching " + f.path,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("missing log line %q in:\n%s", want, logs)
		}
	}
	// The status carries no credential either.
	b, _ := json.Marshal(svc.Status())
	if strings.Contains(string(b), "fake-key") {
		t.Fatal("status leaked key material")
	}
	// Logger naming: the service logs under wrapper.env_reload (set by the caller); View/Snapshot never print values.
	if s := fmt.Sprint(f.store.Load(), Snapshot{"K": "secret"}); strings.Contains(s, "secret") {
		t.Fatal("View/Snapshot must not print values")
	}
}

func TestC_HOT_043_status_timestamps_and_types(t *testing.T) {
	f := newFixture(t, "A=1\n")
	fake := time.Date(2026, 12, 1, 12, 0, 0, 500_000_000, time.UTC)
	var clockMu sync.Mutex
	now := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return fake }
	svc := f.service(func(Snapshot, *View) error { time.Sleep(25 * time.Millisecond); return nil }, func(c *Config) {
		c.Now = now
		c.Debounce = 300 * time.Millisecond
	})
	svc.Initialize()
	svc.ReloadNow("t")
	st := svc.Status()
	wantEpoch := float64(fake.UnixNano()) / 1e9
	if st.LastAppliedAt == nil || *st.LastAppliedAt != wantEpoch {
		t.Fatalf("last_applied_at = %v, want wall-clock epoch seconds %v", st.LastAppliedAt, wantEpoch)
	}
	if st.LastReloadMS == nil || *st.LastReloadMS < 25 || *st.LastReloadMS > 5000 {
		t.Fatalf("last_reload_ms = %v (parse+reconcile+apply, milliseconds)", st.LastReloadMS)
	}
	if st.LastEventAt != nil {
		t.Fatal("no event yet")
	}

	// last_event_at is updated on every raw relevant event, BEFORE the debounce elapses (watch mode).
	if !svc.Start() || svc.Status().Watcher != WatcherWatchdog {
		t.Skip("kernel file watcher unavailable in this environment")
	}
	clockMu.Lock()
	fake = fake.Add(10 * time.Second)
	later := float64(fake.UnixNano()) / 1e9
	clockMu.Unlock()
	write(t, f.path, "A=2\n")
	waitFor(t, 2*time.Second, "last_event_at", func() bool { return svc.Status().LastEventAt != nil })
	if got := *svc.Status().LastEventAt; got != later {
		t.Fatalf("last_event_at = %v, want %v", got, later)
	}
	if svc.Generation() != 1 {
		t.Fatalf("event timestamp must precede the debounced reload (gen=%d)", svc.Generation())
	}
	svc.Stop()

	// Polling mode never sets last_event_at.
	f2 := newFixture(t, "A=1\n")
	p := f2.service(nil, func(c *Config) { c.ForcePolling = true })
	p.Initialize()
	p.Start()
	write(t, f2.path, "A=2\n")
	waitFor(t, 3*time.Second, "poll reload", func() bool { return p.Generation() == 1 })
	if p.Status().LastEventAt != nil {
		t.Fatal("last_event_at is never set in polling mode")
	}
}
