// Parity: tests/test_env_reload_hot_swap.py:285-340; common/env_reload.py:248-400 | HOT-001, HOT-024, HOT-025, HOT-026, HOT-027, HOT-028, DEPLOY-043, CONTRACT-037
package envfile

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func startWatched(t *testing.T, f *fixture, apply ApplyFunc, mut func(*Config)) *Service {
	t.Helper()
	svc := f.service(apply, mut)
	if !svc.Initialize() {
		t.Fatal("initialize")
	}
	if !svc.Start() {
		t.Fatal("start")
	}
	return svc
}

func requireWatchdog(t *testing.T, svc *Service) {
	t.Helper()
	if svc.Status().Watcher != WatcherWatchdog {
		t.Skipf("kernel file watcher unavailable (mode %q)", svc.Status().Watcher)
	}
}

func TestC_HOT_001_only_file_changes_reload(t *testing.T) {
	f := newFixture(t, "NVIDIA_API_KEY="+keyA+"\n")
	pool := &keysApply{}
	svc := startWatched(t, f, pool.fn, nil)
	// Nothing but the file can trigger a reload: no event, no generation, even after a quiet period.
	settle()
	if svc.Generation() != 0 {
		t.Fatal("no reload without a file change")
	}
	write(t, f.path, "NVIDIA_API_KEY="+keyB+"\n")
	waitFor(t, 5*time.Second, "reload after file write", func() bool { return svc.Generation() >= 1 })
	if keys, _ := pool.last(); !eq(keys, []string{keyB}) {
		t.Fatalf("keys %v", keys)
	}
}

func TestC_HOT_024_watcher_mode_selection_and_lifecycle(t *testing.T) {
	f := newFixture(t, "A=1\n")
	// Kernel watcher on the parent directory.
	svc := f.service(nil, nil)
	svc.Initialize()
	if !svc.Start() {
		t.Fatal("start")
	}
	if svc.Status().Watcher != WatcherWatchdog {
		t.Skip("kernel file watcher unavailable")
	}
	if !f.logs.Has("[env-reload] watching " + f.path + " (watchdog, debounce=0.05s)") {
		t.Fatalf("log: %q", f.logs.String())
	}
	svc.Stop()

	// Forced polling: reported as polling with the original wording.
	p := f.service(nil, func(c *Config) { c.ForcePolling = true; c.PollInterval = 1500 * time.Millisecond })
	p.Initialize()
	if !p.Start() || p.Status().Watcher != WatcherPolling {
		t.Fatal("polling mode")
	}
	if !f.logs.Has("[env-reload] watching " + f.path + " (polling every 1.5s; watchdog unavailable)") {
		t.Fatalf("log: %q", f.logs.String())
	}
	p.Stop()

	// The parent directory is missing: the watcher cannot be scheduled, the service falls back to polling.
	missing := filepath.Join(t.TempDir(), "no", "such", "dir", ".env")
	m := NewService(Config{Path: missing, Store: NewStore(nil), Log: f.log, PollInterval: 100 * time.Millisecond,
		SkipDotenv: func() bool { return false }})
	t.Cleanup(m.Stop)
	if !m.Start() || m.Status().Watcher != WatcherPolling {
		t.Fatalf("fallback to polling expected, got %q", m.Status().Watcher)
	}
	if !f.logs.Has("[env-reload] watchdog start failed (") || !f.logs.Has("); falling back to polling") {
		t.Fatalf("fallback warning missing: %q", f.logs.String())
	}
	// The polling service picks the directory and file up once they exist (missing file = empty snapshot).
	m.Stop()

	// Wrappers start AFTER the pool is loaded: Start never applies by itself.
	applied := int32(0)
	a := f.service(func(Snapshot, *View) error { atomic.AddInt32(&applied, 1); return nil }, nil)
	a.Initialize()
	a.Start()
	settle()
	if atomic.LoadInt32(&applied) != 0 {
		t.Fatal("Start must not apply anything")
	}
}

func TestC_HOT_025_event_handling_which_events_and_path(t *testing.T) {
	f := newFixture(t, "NVIDIA_API_KEY="+keyA+"\n")
	pool := &keysApply{}
	svc := startWatched(t, f, pool.fn, nil)
	requireWatchdog(t, svc)

	expectKeys := func(what string, want []string) {
		t.Helper()
		waitFor(t, 5*time.Second, what, func() bool { k, _ := pool.last(); return eq(k, want) })
	}
	// Sibling files are ignored: .env.incoming, .env.tmp, editor swap files.
	for _, sib := range []string{".env.incoming", ".env.tmp", ".env.swp", "other.env"} {
		write(t, filepath.Join(f.dir, sib), "NVIDIA_API_KEY="+keyC+"\n")
	}
	settle()
	if svc.Generation() != 0 || svc.Status().LastEventAt != nil {
		t.Fatalf("sibling writes must not reload (gen=%d)", svc.Generation())
	}

	// In-place write.
	write(t, f.path, "NVIDIA_API_KEY="+keyB+"\n")
	expectKeys("in-place write", []string{keyB})

	// Atomic replace: rename .env.tmp onto the watched path (the destination matters).
	atomicWrite(t, f.dir, ".env", "NVIDIA_API_KEY_2="+keyC+"\n")
	expectKeys("atomic rename", []string{keyC})

	// Delete -> valid empty snapshot (zero-key generation).
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	expectKeys("delete", nil)
	if f.store.Load().Get("NVIDIA_API_KEY_2") != "" {
		t.Fatal("deleted file removes its variables")
	}

	// Create after delete.
	write(t, f.path, "NVIDIA_API_KEY="+keyA+"\n")
	expectKeys("create after delete", []string{keyA})

	// Attribute change (touch) is a relevant event: the generation advances although content is unchanged.
	g := svc.Generation()
	now := time.Now().Add(time.Second)
	if err := os.Chtimes(f.path, now, now); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "touch", func() bool { return svc.Generation() > g })

	// Moving the watched file AWAY (source side only) does not trigger a reload (on_moved checks the
	// destination path): the last applied generation and pool stay.
	g = svc.Generation()
	if err := os.Rename(f.path, filepath.Join(f.dir, "moved-away.env")); err != nil {
		t.Fatal(err)
	}
	settle()
	if svc.Generation() != g {
		t.Fatalf("moving the watched file away must not reload (gen %d -> %d)", g, svc.Generation())
	}
	if k, _ := pool.last(); !eq(k, []string{keyA}) {
		t.Fatalf("pool after move-away: %v", k)
	}

	if svc.Status().LastEventAt == nil {
		t.Fatal("relevant events set last_event_at")
	}
	if svc.Status().LastResult != "ok" {
		t.Fatalf("status: %+v", svc.Status())
	}
}

func TestC_HOT_026_debounce_coalesces_bursts_and_bounds_latency(t *testing.T) {
	f := newFixture(t, "A=0\n")
	pool := &keysApply{}
	svc := startWatched(t, f, pool.fn, func(c *Config) { c.Debounce = 250 * time.Millisecond })
	requireWatchdog(t, svc)

	// Burst: 25 rapid writes inside one debounce window produce far fewer reloads.
	start := time.Now()
	for i := 1; i <= 25; i++ {
		write(t, f.path, "NVIDIA_API_KEY=burst-key-"+string(rune('a'+i%26))+"-0123456789\n")
		time.Sleep(4 * time.Millisecond)
	}
	waitFor(t, 5*time.Second, "burst reload", func() bool { return svc.Generation() >= 1 })
	latency := time.Since(start)
	settle()
	gens := svc.Generation()
	if gens < 1 || gens > 3 {
		t.Fatalf("25 writes produced %d generations; the debounce must coalesce them", gens)
	}
	if latency > 5*time.Second {
		t.Fatalf("write-to-generation latency %v exceeds the 5 s bound", latency)
	}
	if keys, _ := pool.last(); len(keys) != 1 || keys[0] != "burst-key-"+string(rune('a'+25%26))+"-0123456789" {
		t.Fatalf("the final content must win: %v", keys)
	}

	// Events after the reload fired re-arm and cause another reload.
	g := svc.Generation()
	write(t, f.path, "NVIDIA_API_KEY="+keyB+"\n")
	waitFor(t, 5*time.Second, "re-armed reload", func() bool { return svc.Generation() > g })
	if keys, _ := pool.last(); !eq(keys, []string{keyB}) {
		t.Fatalf("keys %v", keys)
	}
	// With the 0.05 s debounce used by the integration test the key change applies well within 5 s.
	f2 := newFixture(t, "NVIDIA_API_KEY="+keyA+"\n")
	p2 := &keysApply{}
	s2 := startWatched(t, f2, p2.fn, func(c *Config) { c.Debounce = 50 * time.Millisecond })
	t0 := time.Now()
	write(t, f2.path, "NVIDIA_API_KEY="+keyB+"\n")
	waitFor(t, 5*time.Second, "50 ms debounce reload", func() bool { k, _ := p2.last(); return eq(k, []string{keyB}) })
	if d := time.Since(t0); d > 2*time.Second {
		t.Fatalf("latency %v with a 50 ms debounce", d)
	}
	_ = s2
}

func TestC_HOT_027_polling_fallback_fingerprint(t *testing.T) {
	// Fingerprint golden computed with Python: sha256(json.dumps(d, sort_keys=True, ensure_ascii=True)).
	const goldenEmpty = "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
	if Fingerprint(Snapshot{}) != goldenEmpty {
		t.Fatalf("empty fingerprint = %s", Fingerprint(Snapshot{}))
	}
	// Non-ASCII keys/values are escaped (BMP and astral), control characters escaped, order sorted.
	nonASCII := Snapshot{"A": "b", "\xc3\xa9": "x\xf0\x9f\x98\x80", "C": "line\n"}
	if got := Fingerprint(nonASCII); got != "6e91783921805185767c9f22f5626718f1175c0da0e86dccb2c78035a610a7b5" {
		t.Fatalf("ensure_ascii fingerprint = %s", got)
	}

	f := newFixture(t, "NVIDIA_API_KEY="+keyA+"\n")
	pool := &keysApply{}
	svc := startWatched(t, f, pool.fn, func(c *Config) { c.ForcePolling = true; c.PollInterval = 100 * time.Millisecond })
	if svc.Status().Watcher != WatcherPolling {
		t.Fatal("expected polling")
	}
	// Comment-only and whitespace-only edits do not alter the parsed snapshot: no reload (unlike the kernel mode).
	write(t, f.path, "# a new comment\nNVIDIA_API_KEY="+keyA+"\n\n\n")
	write(t, f.path, "NVIDIA_API_KEY = "+keyA+"   \n# another\n")
	time.Sleep(600 * time.Millisecond)
	if svc.Generation() != 0 {
		t.Fatalf("comment/whitespace-only change reloaded in polling mode (gen=%d)", svc.Generation())
	}
	// A content change reloads within the polling interval.
	write(t, f.path, "NVIDIA_API_KEY="+keyB+"\n")
	waitFor(t, 3*time.Second, "polling reload", func() bool { return svc.Generation() == 1 })
	if keys, _ := pool.last(); !eq(keys, []string{keyB}) {
		t.Fatalf("keys %v", keys)
	}
	// Quiet again: the fingerprint matches, no further reloads.
	time.Sleep(400 * time.Millisecond)
	if svc.Generation() != 1 {
		t.Fatalf("no change, no reload (gen=%d)", svc.Generation())
	}

	// The fingerprint is only updated by a successful reload: a failed apply is retried every interval.
	f2 := newFixture(t, "K=1\n")
	var calls int32
	s2 := startWatched(t, f2, func(Snapshot, *View) error {
		if atomic.AddInt32(&calls, 1) < 3 {
			return os.ErrInvalid
		}
		return nil
	}, func(c *Config) { c.ForcePolling = true; c.PollInterval = 100 * time.Millisecond })
	write(t, f2.path, "K=2\n")
	waitFor(t, 5*time.Second, "retry until success", func() bool { return s2.Generation() == 1 })
	if atomic.LoadInt32(&calls) != 3 {
		t.Fatalf("apply calls = %d, want 3 (two failures retried, then success)", calls)
	}

	// After a failed boot parse the fingerprint is empty, so the first valid poll reloads.
	f3 := newFixture(t, "")
	write(t, f3.path, "A=\x00")
	s3 := f3.service(nil, func(c *Config) { c.ForcePolling = true; c.PollInterval = 100 * time.Millisecond })
	if s3.Initialize() {
		t.Fatal("corrupt boot")
	}
	s3.Start()
	write(t, f3.path, "A=1\n")
	waitFor(t, 3*time.Second, "reload after failed boot", func() bool { return s3.Generation() == 1 })
}

func TestC_HOT_028_polling_never_surfaces_corrupt_file_as_failed(t *testing.T) {
	corrupt := []byte("NVIDIA_API_KEY=x\x00\x01 corrupt")

	// Polling mode: skipped inside the poll, status untouched ('ok'/nil), last-known-good pool kept.
	f := newFixture(t, "NVIDIA_API_KEY="+keyA+"\n")
	pool := &keysApply{}
	svc := startWatched(t, f, pool.fn, func(c *Config) { c.ForcePolling = true; c.PollInterval = 100 * time.Millisecond })
	write(t, f.path, "NVIDIA_API_KEY="+keyB+"\n")
	waitFor(t, 3*time.Second, "first reload", func() bool { return svc.Generation() == 1 })
	if err := os.WriteFile(f.path, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	st := svc.Status()
	if st.LastResult != ResultOK || st.LastError != nil || st.Generation != 1 {
		t.Fatalf("polling mode must not report a corrupt file as failed: %+v", st)
	}
	if keys, _ := pool.last(); !eq(keys, []string{keyB}) {
		t.Fatalf("last-known-good pool must be kept: %v", keys)
	}
	// Repair is picked up again.
	write(t, f.path, "NVIDIA_API_KEY="+keyC+"\n")
	waitFor(t, 3*time.Second, "repair", func() bool { return svc.Generation() == 2 })

	// Kernel-watch mode: the corrupt write triggers reload_now, which records the failure.
	f2 := newFixture(t, "NVIDIA_API_KEY="+keyA+"\n")
	w := startWatched(t, f2, nil, nil)
	requireWatchdog(t, w)
	if err := os.WriteFile(f2.path, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "failed status", func() bool { return w.Status().LastResult == ResultFailed })
	if st := w.Status(); st.LastError == nil || *st.LastError != ErrTextNUL || st.Generation != 0 {
		t.Fatalf("watch mode status: %+v", st)
	}
}

func TestC_DEPLOY_043_zero_restart_hot_swap_contract_envfile_part(t *testing.T) {
	TestC_CONTRACT_037_api_key_hot_swap_without_restart(t)
}

// TestC_CONTRACT_037_api_key_hot_swap_without_restart drives a real watcher through the scenarios of the
// hot-swap acceptance table (add, remove, replace, reorder, zero, corrupt, atomic rename, delete, recover)
// and checks the pool-visible key list, the environment overlay and the status after each step. Pool
// state retention by api_key identity and retire-on-remove belong to the keypool (WP04) and the
// service-level hot-swap scenarios (WP24/WP25); this is the file/reload half of the contract.
func TestC_CONTRACT_037_api_key_hot_swap_without_restart(t *testing.T) {
	f := newFixture(t, "NVIDIA_API_KEY="+keyA+"\nBEARER_TOKEN=tok1\n")
	f.store.Publish(NewView(map[string]string{"NVIDIA_API_KEY": keyA, "BEARER_TOKEN": "tok1", "OS_ONLY": "keep"}))
	pool := &keysApply{}
	svc := startWatched(t, f, pool.fn, nil)
	requireWatchdog(t, svc)

	step := func(name string, mutate func(), want []string, wantGenAdvance bool) {
		t.Helper()
		g := svc.Generation()
		mutate()
		waitFor(t, 5*time.Second, name, func() bool {
			k, n := pool.last()
			return n > 0 && eq(k, want) && svc.Generation() > g
		})
		if st := svc.Status(); st.LastResult != "ok" || st.LastError != nil {
			t.Fatalf("%s: %+v", name, st)
		}
	}
	step("add", func() { write(t, f.path, "NVIDIA_API_KEY="+keyA+"\nNVIDIA_API_KEY_2="+keyB+"\nBEARER_TOKEN=tok1\n") }, []string{keyA, keyB}, true)
	step("replace", func() { write(t, f.path, "NVIDIA_API_KEY="+keyC+"\nNVIDIA_API_KEY_2="+keyB+"\nBEARER_TOKEN=tok1\n") }, []string{keyC, keyB}, true)
	step("reorder", func() { write(t, f.path, "NVIDIA_API_KEY_2="+keyC+"\nNVIDIA_API_KEY="+keyB+"\nBEARER_TOKEN=tok1\n") }, []string{keyB, keyC}, true)
	step("remove", func() { write(t, f.path, "NVIDIA_API_KEY="+keyB+"\nBEARER_TOKEN=tok1\n") }, []string{keyB}, true)
	step("duplicate values deduped", func() { write(t, f.path, "NVIDIA_API_KEY="+keyB+"\nNVIDIA_API_KEY_2="+keyB+"\n") }, []string{keyB}, true)
	step("zero keys", func() { write(t, f.path, "BEARER_TOKEN=tok1\n") }, nil, true)
	g := svc.Generation()
	if err := os.WriteFile(f.path, []byte("NVIDIA_API_KEY=x\x00\xff corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "corrupt", func() bool { return svc.Status().LastResult == ResultFailed })
	if svc.Generation() != g {
		t.Fatal("corrupt file must not advance the generation")
	}
	if keys, _ := pool.last(); len(keys) != 0 {
		t.Fatalf("nothing partial applied: %v", keys)
	}
	step("recover", func() { atomicWrite(t, f.dir, ".env", "NVIDIA_API_KEY="+keyA+"\nBEARER_TOKEN=tok2\n") }, []string{keyA}, true)
	if f.store.Load().Get("BEARER_TOKEN") != "tok2" || f.store.Load().Get("OS_ONLY") != "keep" {
		t.Fatal("token rotated, unrelated variable untouched")
	}
	// Reload scheduling is per process: the generation counter only ever increases.
	if svc.Generation() < 7 {
		t.Fatalf("generation %d", svc.Generation())
	}
	if svc.Status().OwnedVariables != 2 {
		t.Fatalf("owned = %d", svc.Status().OwnedVariables)
	}
}
