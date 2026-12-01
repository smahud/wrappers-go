// Parity: tests/test_env_reload_hot_swap.py:64-110,150-158,175-196 | HOT-007, HOT-008, HOT-037, HOT-038
package envfile

import (
	"reflect"
	"testing"
)

func TestC_HOT_007_reconcile_ownership_rules(t *testing.T) {
	// Port of test_reconcile_snapshot_sets_changes_and_removes_owned_only.
	env := map[string]string{"PROVIDER_API_KEY": "old", "FOREIGN_VAR": "keepme", "OTHER_FILE_VAR": "fileval"}
	previous := Snapshot{"PROVIDER_API_KEY": "old", "OTHER_FILE_VAR": "fileval"}
	snapshot := Snapshot{"PROVIDER_API_KEY": "new", "PROVIDER_API_KEY_2": "added"}
	ch := Reconcile(env, snapshot, previous)
	if env["PROVIDER_API_KEY"] != "new" || env["PROVIDER_API_KEY_2"] != "added" {
		t.Fatalf("set failed: %v", env)
	}
	if _, ok := env["OTHER_FILE_VAR"]; ok {
		t.Fatal("OTHER_FILE_VAR was file-owned and is gone from the file: it must be removed")
	}
	if !reflect.DeepEqual(ch.Set, map[string]string{"PROVIDER_API_KEY": "new", "PROVIDER_API_KEY_2": "added"}) ||
		!reflect.DeepEqual(ch.Removed, []string{"OTHER_FILE_VAR"}) {
		t.Fatalf("changes = %+v", ch)
	}
	if env["FOREIGN_VAR"] != "keepme" {
		t.Fatal("foreign variables are never touched")
	}

	// A variable taken over by another source keeps the foreign value.
	env["PROVIDER_API_KEY"] = "operator-override"
	ch = Reconcile(env, Snapshot{}, snapshot)
	if env["PROVIDER_API_KEY"] != "operator-override" {
		t.Fatal("foreign-changed variable must be left alone")
	}
	if _, ok := env["PROVIDER_API_KEY_2"]; ok {
		t.Fatal("PROVIDER_API_KEY_2 still equals the applied value and must be removed")
	}
	if !reflect.DeepEqual(ch.Removed, []string{"PROVIDER_API_KEY_2"}) || len(ch.Set) != 0 {
		t.Fatalf("changes = %+v", ch)
	}

	// 'set' lists only variables whose value actually differed from the environment.
	env = map[string]string{"A": "1", "B": "old"}
	ch = Reconcile(env, Snapshot{"A": "1", "B": "new", "C": "3"}, Snapshot{"A": "1"})
	if !reflect.DeepEqual(ch.Set, map[string]string{"B": "new", "C": "3"}) {
		t.Fatalf("set = %v", ch.Set)
	}
	// Names in neither snapshot are never touched, and an already-deleted variable is not "removed".
	env = map[string]string{"ONLY_OS": "x"}
	ch = Reconcile(env, Snapshot{}, Snapshot{"GONE": "v"})
	if env["ONLY_OS"] != "x" || len(ch.Removed) != 0 {
		t.Fatalf("env=%v changes=%+v", env, ch)
	}
	// An empty value is a real value: set when the environment lacks the name.
	env = map[string]string{}
	ch = Reconcile(env, Snapshot{"E": ""}, Snapshot{})
	if v, ok := env["E"]; !ok || v != "" || ch.Set["E"] != "" {
		t.Fatalf("empty value must be set: %v %+v", env, ch)
	}
}

func TestC_HOT_008_first_reload_overrides_boot_values_and_ignores_os_only_credentials(t *testing.T) {
	// Boot: the OS provides key X and an OS-only credential; the file provides key Y. At boot the OS wins.
	osEnviron := []string{"NVIDIA_API_KEY=" + keyA, "NVIDIA_API_KEY_9=" + keyC, "BEARER_TOKEN=os-token"}
	f := newFixture(t, "NVIDIA_API_KEY="+keyB+"\nBEARER_TOKEN=file-token\n")
	boot := Boot(osEnviron, BootSpec{Defaults: []string{f.path}})
	f.store.Publish(boot.View)
	if got := boot.View.Get("NVIDIA_API_KEY"); got != keyA {
		t.Fatalf("boot: OS value must win, got %q", got)
	}

	pool := &keysApply{}
	svc := f.service(pool.fn, nil)
	if !svc.Initialize() {
		t.Fatal("Initialize failed")
	}
	// initialize() records the boot snapshot WITHOUT applying it.
	if got := f.store.Load().Get("NVIDIA_API_KEY"); got != keyA {
		t.Fatalf("Initialize must not apply the file: %q", got)
	}
	if _, n := pool.last(); n != 0 {
		t.Fatal("Initialize must not call apply")
	}

	// Touch the file: the first real reload overrides the OS values with the file values ...
	if !svc.ReloadNow("test") {
		t.Fatal("reload failed")
	}
	v := f.store.Load()
	if v.Get("NVIDIA_API_KEY") != keyB || v.Get("BEARER_TOKEN") != "file-token" {
		t.Fatalf("first reload must override boot OS values: %q %q", v.Get("NVIDIA_API_KEY"), v.Get("BEARER_TOKEN"))
	}
	// ... and the pool derives from the FILE snapshot, so the OS-only credential is not part of it.
	if keys, _ := pool.last(); !eq(keys, []string{keyB}) {
		t.Fatalf("pool keys = %v, want only the file key", keys)
	}
	// The OS-only variable itself stays in the environment (neither snapshot owns it).
	if v.Get("NVIDIA_API_KEY_9") != keyC {
		t.Fatal("OS-only variable must not be touched")
	}

	// A file without any credential syncs the pool to zero keys on the next reload.
	write(t, f.path, "# empty\n")
	if !svc.ReloadNow("test") {
		t.Fatal("reload failed")
	}
	if keys, _ := pool.last(); len(keys) != 0 {
		t.Fatalf("pool must be empty, got %v", keys)
	}
	if f.store.Load().Get("NVIDIA_API_KEY") != "" || f.store.Load().Get("NVIDIA_API_KEY_9") != keyC {
		t.Fatal("file-owned variable removed, OS-only variable kept")
	}
}

func TestC_HOT_037_key_variable_names_and_minimum_length(t *testing.T) {
	const pat = `^NVIDIA_API_KEY(_\d+)?$`
	snap := Snapshot{
		"NVIDIA_API_KEY_2":     "keyvalue-bbbbbbbbbbbb",
		"NVIDIA_API_KEY":       "keyvalue-aaaaaaaaaaaa",
		"NVIDIA_API_KEY_1":     "keyvalue-aaaaaaaaaaaa", // duplicate value
		"NVIDIA_API_KEY_SHORT": "abc",                   // not digits and too short
		"NVIDIA_API_KEY_3":     "short",                 // below the minimum length
		"NVIDIA_API_KEY_4":     "  ",                    // blank
		"UNRELATED_API_KEY":    "unrelated-key-value",
	}
	got, err := ScanKeys(snap, pat, DefaultMinKeyLength)
	if err != nil {
		t.Fatal(err)
	}
	// Order follows sorted variable names; duplicates removed (first by sorted name wins).
	if !eq(got, []string{"keyvalue-aaaaaaaaaaaa", "keyvalue-bbbbbbbbbbbb"}) {
		t.Fatalf("keys = %v", got)
	}
	if keys, _ := ScanKeys(Snapshot{}, pat, DefaultMinKeyLength); len(keys) != 0 {
		t.Fatal("empty snapshot -> zero keys")
	}
	if keys, _ := ScanKeys(Snapshot{"NVIDIA_API_KEY": "abcdefghij"}, pat, DefaultMinKeyLength); !eq(keys, []string{"abcdefghij"}) {
		t.Fatalf("exactly 10 characters is accepted: %v", keys)
	}
	if keys, _ := ScanKeys(Snapshot{"NVIDIA_API_KEY": "abcdefghi"}, pat, DefaultMinKeyLength); len(keys) != 0 {
		t.Fatal("9 characters must be ignored (truncated partial write)")
	}
	// Values are stripped before the length check.
	if keys, _ := ScanKeys(Snapshot{"NVIDIA_API_KEY": "  abcdefghi  "}, pat, DefaultMinKeyLength); len(keys) != 0 {
		t.Fatal("length is measured after strip")
	}
	// Python re.match anchors at the start of the name only.
	if keys, _ := ScanKeys(Snapshot{"XNVIDIA_API_KEY": "abcdefghijk"}, `NVIDIA_API_KEY`, 10); len(keys) != 0 {
		t.Fatal("pattern must match from the start of the name")
	}
	// Every provider prefix of the naming scheme.
	for _, p := range []string{"NVIDIA", "NOUS", "OPENROUTER"} {
		s := Snapshot{p + "_API_KEY": "first-key-0123456789", p + "_API_KEY_2": "second-key-0123456789", p + "_API_KEY_3": "third-key-0123456789"}
		keys, _ := ScanKeys(s, `^`+p+`_API_KEY(_\d+)?$`, DefaultMinKeyLength)
		if len(keys) != 3 || keys[0] != "first-key-0123456789" {
			t.Fatalf("%s: %v", p, keys)
		}
	}
	if _, err := ScanKeys(snap, `(`, 10); err == nil {
		t.Fatal("a bad pattern must be an error")
	}
}

func TestC_HOT_038_atomic_replace_and_in_place_write(t *testing.T) {
	// Replacing line NOUS_API_KEY=a... with NOUS_API_KEY_2=b... removes the old (file-owned, unchanged)
	// variable and sets the new one; verified through ReloadNow without any watcher.
	f := newFixture(t, "NOUS_API_KEY=fake-nous-aaaaaaaaaaaaaaaaa\n")
	f.store.Publish(NewView(map[string]string{"NOUS_API_KEY": "fake-nous-aaaaaaaaaaaaaaaaa"}))
	svc := f.service(nil, nil)
	svc.Initialize()
	write(t, f.path, "NOUS_API_KEY_2=fake-nous-bbbbbbbbbbbbbbbbbb\n")
	if !svc.ReloadNow("test") {
		t.Fatal("reload failed")
	}
	v := f.store.Load()
	if _, ok := v.Lookup("NOUS_API_KEY"); ok {
		t.Fatal("the old file-owned variable must be removed")
	}
	if v.Get("NOUS_API_KEY_2") != "fake-nous-bbbbbbbbbbbbbbbbbb" {
		t.Fatal("new variable missing")
	}
	// An atomic replace (tmp file renamed over the target) is read like an in-place write.
	atomicWrite(t, f.dir, ".env", "NOUS_API_KEY_2=fake-nous-cccccccccccccccccc\n")
	if !svc.ReloadNow("test") || f.store.Load().Get("NOUS_API_KEY_2") != "fake-nous-cccccccccccccccccc" {
		t.Fatal("atomic replace not applied")
	}
	write(t, f.path, "NOUS_API_KEY_2=fake-nous-dddddddddddddddddd\n")
	if !svc.ReloadNow("test") || f.store.Load().Get("NOUS_API_KEY_2") != "fake-nous-dddddddddddddddddd" {
		t.Fatal("in-place write not applied")
	}
	if svc.Generation() != 3 {
		t.Fatalf("generation = %d", svc.Generation())
	}
}
