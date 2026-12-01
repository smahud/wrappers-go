// Parity: nvidia-python/src/main.py:1296-1308; common/auth.py:30-100; nvidia-python/src/key_pool.py:379-460; WRAPPER_CONTRACT.md:290-324 | HOT-033, HOT-034, HOT-035, CONTRACT-038
package envfile

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

func TestC_HOT_033_bearer_token_rotation_is_live(t *testing.T) {
	orig := Current().Map()
	t.Cleanup(func() { Publish(NewView(orig)) })

	f := newFixture(t, "BEARER_TOKEN=token-A\n")
	Publish(NewView(map[string]string{"BEARER_TOKEN": "token-A", "REQUIRE_AUTH": "true"}))
	svc := NewService(Config{Path: f.path, Log: f.log}) // default store: what Current() reads
	svc.Initialize()

	// Per-request reads through Current().Get see a rotation on the next call without restart.
	if Current().Get("BEARER_TOKEN") != "token-A" {
		t.Fatal("precondition")
	}
	write(t, f.path, "BEARER_TOKEN=token-B\n")
	if !svc.ReloadNow("t") {
		t.Fatal("reload")
	}
	if got := Current().Get("BEARER_TOKEN"); got != "token-B" {
		t.Fatalf("after rotation the old token is gone, got %q", got)
	}
	// Removing the line removes the variable (file-owned and unchanged): the service then fails closed.
	write(t, f.path, "# no token\n")
	svc.ReloadNow("t")
	if v, ok := Current().Lookup("BEARER_TOKEN"); ok || v != "" {
		t.Fatalf("a removed token must be absent, got %q ok=%v", v, ok)
	}
	// Adding it back works too; unrelated OS variables (REQUIRE_AUTH) are untouched throughout.
	write(t, f.path, "BEARER_TOKEN=token-C\n")
	svc.ReloadNow("t")
	if Current().Get("BEARER_TOKEN") != "token-C" || Current().Get("REQUIRE_AUTH") != "true" {
		t.Fatal("re-add / untouched")
	}
	// A nil view is an empty environment, never a panic.
	var nilView *View
	if nilView.Get("X") != "" || nilView.Len() != 0 {
		t.Fatal("nil view")
	}
}

func TestC_HOT_034_call_time_variables_follow_the_file(t *testing.T) {
	names := []string{"KEY_429_HINTS", "MODEL_429_HINTS", "CORROBORATION_WINDOW_S", "KEY_LEVEL_RPM_RATIO", "LOAD_SHEDDING_ENABLED",
		"INFLIGHT_SOFT_CAP", "RATE_LIMIT_COOLDOWN_SEC", "AUTH_KEY_COOLDOWN_SEC", "TRANSIENT_KEY_COOLDOWN_SEC", "KEY_COOLDOWN_MAX_SEC",
		"KEY_EXHAUSTED_RETRY_AFTER", "RETRY_BACKOFF_BASE_SEC", "REQUEST_TIMEOUT_SEC", "CONNECT_TIMEOUT_SEC", "STREAM_SOCK_READ_TIMEOUT_SEC",
		"REQUIRE_AUTH", "DISABLE_AUTH", "BEARER_TOKEN"}
	f := newFixture(t, "")
	svc := f.service(nil, nil)
	svc.Initialize()
	body := ""
	for i, n := range names {
		v, ok := LookupVar(n)
		if !ok || v.Reload != ReloadCall {
			t.Errorf("%s must be listed as read at call time (HOT-034)", n)
		}
		body += fmt.Sprintf("%s=%d\n", n, 100+i)
	}
	write(t, f.path, body)
	if !svc.ReloadNow("t") {
		t.Fatal("reload")
	}
	// Each call-time variable is visible through the live view on the very next read.
	for i, n := range names {
		if got := f.store.Load().Get(n); got != strconv.Itoa(100+i) {
			t.Errorf("%s = %q", n, got)
		}
	}
	// The typed accessors honour the table defaults the original uses when the variable is absent.
	empty := NewView(nil)
	if n, err := empty.Int("RATE_LIMIT_COOLDOWN_SEC", 65); err != nil || n != 65 {
		t.Fatal("int default")
	}
	if f64, err := f.store.Load().Float("KEY_LEVEL_RPM_RATIO", 0.8); err != nil || f64 != float64(100+3) {
		t.Fatalf("float override %v %v", f64, err)
	}
}

func TestC_HOT_035_restart_required_variables_are_not_hot_reloaded(t *testing.T) {
	restart := []string{"SOFT_LIMIT_RPM", "HARD_LIMIT_RPM", "QUEUE_LIMIT", "MAX_QUEUE_SIZE", "PACING_MAX_WAIT", "RATE_LIMIT_RPM",
		"LISTEN_HOST", "LISTEN_PORT", "NOUS_BASE_URL", "OPENROUTER_BASE_URL", "NVIDIA_BASE_URL", "VERIFY_CONCURRENCY", "VERIFY_INTERVAL",
		"VERIFY_ON_BOOT", "MODEL_REFRESH_SEC", "MAX_STREAM_BUFFER_KB", "LOG_FILE", "COMPATIBILITY_LAYER"}
	for _, n := range restart {
		if v, ok := LookupVar(n); !ok || v.Reload != ReloadRestart {
			t.Errorf("%s must be classed restart-required (HOT-035)", n)
		}
	}
	// No name is in both classes, and the two class lists are disjoint.
	seen := map[string]bool{}
	for _, v := range Vars {
		if seen[v.Name] {
			t.Errorf("duplicate table entry %s", v.Name)
		}
		seen[v.Name] = true
	}
	call, rest := NamesWhere(ReloadCall), NamesWhere(ReloadRestart)
	if !sort.StringsAreSorted(call) || len(call)+len(rest) != len(Vars) {
		t.Fatal("class lists must partition the table")
	}

	// Import-time settings are read once into an immutable view: a later reload changes the live view
	// but never the captured Settings (a running pool keeps its limits).
	f := newFixture(t, "HARD_LIMIT_RPM=40\nQUEUE_LIMIT=4\n")
	f.store.Publish(NewView(map[string]string{"HARD_LIMIT_RPM": "40", "QUEUE_LIMIT": "4"}))
	captured := f.store.Load() // what a per-service Settings holds
	hard, _ := captured.Int("HARD_LIMIT_RPM", 0)
	svc := f.service(nil, nil)
	svc.Initialize()
	write(t, f.path, "HARD_LIMIT_RPM=99\nQUEUE_LIMIT=9\n")
	svc.ReloadNow("t")
	if h, _ := captured.Int("HARD_LIMIT_RPM", 0); h != 40 || hard != 40 {
		t.Fatalf("captured settings changed: %d", h)
	}
	if got := f.store.Load().Get("HARD_LIMIT_RPM"); got != "99" {
		t.Fatal("the live view does follow the file (call-time readers)")
	}
	if captured == f.store.Load() {
		t.Fatal("a reload must publish a NEW view, never mutate the captured one")
	}
}

func TestSnapshotAtomicityUnderRace(t *testing.T) {
	// 64 readers and a 200-reload storm: every view a reader loads is internally consistent (A == B),
	// published atomically. Run with -race.
	f := newFixture(t, "A=0\nB=0\n")
	f.store.Publish(NewView(map[string]string{"A": "0", "B": "0"}))
	svc := f.service(func(Snapshot, *View) error { return nil }, nil)
	svc.Initialize()
	var stop atomic.Bool
	var torn, reads int64
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				v := f.store.Load()
				a, b := v.Get("A"), v.Get("B")
				if a != b {
					atomic.AddInt64(&torn, 1)
				}
				atomic.AddInt64(&reads, 1)
			}
		}()
	}
	for i := 1; i <= 200; i++ {
		write(t, f.path, fmt.Sprintf("A=%d\nB=%d\n", i, i))
		if !svc.ReloadNow("storm") {
			t.Fatal("reload failed")
		}
	}
	stop.Store(true)
	wg.Wait()
	if torn != 0 {
		t.Fatalf("%d torn reads out of %d", torn, reads)
	}
	if svc.Generation() != 200 || f.store.Load().Get("A") != "200" {
		t.Fatalf("gen=%d A=%s", svc.Generation(), f.store.Load().Get("A"))
	}
}

func TestC_CONTRACT_038_shared_variable_names_and_defaults(t *testing.T) {
	type d struct {
		name, def string
		kind      Kind
	}
	want := []d{
		{"REQUIRE_AUTH", "true", KindBool}, {"SOFT_LIMIT_RPM", "30", KindInt}, {"RATE_LIMIT_RPM", "600", KindInt},
		{"RATE_LIMIT_COOLDOWN_SEC", "65", KindInt}, {"AUTH_KEY_COOLDOWN_SEC", "300", KindInt}, {"TRANSIENT_KEY_COOLDOWN_SEC", "15", KindInt},
		{"KEY_COOLDOWN_MAX_SEC", "300", KindInt}, {"HEAL_INFLIGHT_THRESHOLD_SEC", "600", KindInt}, {"RETRY_BACKOFF_BASE_SEC", "0.25", KindFloat},
		{"HEARTBEAT_INTERVAL_MS", "5000", KindInt}, {"STREAM_SOCK_READ_TIMEOUT_SEC", "300", KindInt}, {"CONNECT_TIMEOUT_SEC", "30", KindInt},
		{"REQUEST_TIMEOUT_SEC", "600", KindInt}, {"MAX_CONNECTIONS", "200", KindInt}, {"MAX_REQUEST_BYTES", "10485760", KindInt},
		{"SHUTDOWN_DRAIN_SEC", "30", KindInt}, {"RESPONSES_STORE_MAX_ENTRIES", "200", KindInt}, {"RESPONSES_STORE_MAX_BYTES", "33554432", KindInt},
		{"RESPONSES_STORE_TTL_SEC", "3600", KindFloat}, {"FREE_ONLY", "no", KindBool}, {"COMPATIBILITY_LAYER", "1", KindString},
		{"COMPATIBILITY_PROBE_TTL_SEC", "300", KindFloat}, {"RESPONSES_UPSTREAM_MODE", "auto", KindString}, {"NATIVE_PROTOCOL_VALIDATION", "false", KindBool},
		{"NATIVE_MESSAGES_MODE", "native", KindString}, {"LOAD_SHEDDING_ENABLED", "false", KindBool}, {"INFLIGHT_SOFT_CAP", "500", KindInt},
		{"READY_PROBE_MIN_INTERVAL_SEC", "60", KindInt}, {"UVICORN_WORKERS", "1", KindInt}, {"KEY_EXHAUSTED_RETRY_AFTER", "30", KindInt},
		{"NOUS_BASE_URL", "https://inference-api.nousresearch.com", KindString}, {"OPENROUTER_BASE_URL", "https://openrouter.ai/api/v1", KindString},
		{"NVIDIA_BASE_URL", "https://integrate.api.nvidia.com", KindString}, {"NVIDIA_GENAI_URL", "https://ai.api.nvidia.com", KindString},
		{"NVIDIA_NVCF_URL", "https://api.nvcf.nvidia.com", KindString}, {"LOG_MAX_BYTES", "52428800", KindInt}, {"LOG_BACKUP_COUNT", "3", KindInt},
	}
	for _, w := range want {
		v, ok := LookupVar(w.name)
		if !ok {
			t.Errorf("%s missing from the table", w.name)
			continue
		}
		if def, has := v.DefaultFor("nvidia-python"); !has || def != w.def || v.Kind != w.kind {
			t.Errorf("%s: default=%q has=%v kind=%v, want %q kind %v", w.name, def, has, v.Kind, w.def, w.kind)
		}
	}
	// Names without a default in the original.
	for _, n := range []string{"BEARER_TOKEN", "DISABLE_AUTH", "METRICS_SNAPSHOT_FILE", "METRICS_DB", "MODEL_STATE_DB", "FREE_MODEL_ALLOWLIST",
		"DYNAMIC_ALIAS_TARGET", "OPENROUTER_MANAGEMENT_TOKEN", "MANAGEMENT_TOKEN", "ALLOWED_ORIGINS", "WRAPPER_ENV_FILE", "WRAPPER_SKIP_DOTENV",
		"NVIDIA_STREAM_USAGE_TELEMETRY", "NOUS_REQUEST_TAGS", "AUTH_PATH"} {
		v, ok := LookupVar(n)
		if !ok {
			t.Errorf("%s missing", n)
			continue
		}
		if _, has := v.DefaultFor("nous"); has {
			t.Errorf("%s must have no default", n)
		}
	}
	// Per-service differences: HARD_LIMIT_RPM 40 on nvidia, 60 elsewhere; nous STREAM_REQUEST_TIMEOUT_SEC 900;
	// METRICS_PERSIST_SEC 60 for nous/openrouter only.
	hard, _ := LookupVar("HARD_LIMIT_RPM")
	for svc, w := range map[string]string{"nvidia-python": "40", "nous": "60", "openrouter": "60"} {
		if d, _ := hard.DefaultFor(svc); d != w {
			t.Errorf("HARD_LIMIT_RPM for %s = %s, want %s", svc, d, w)
		}
	}
	if d, ok := mustVar(t, "STREAM_REQUEST_TIMEOUT_SEC").DefaultFor("nous"); !ok || d != "900" {
		t.Error("nous STREAM_REQUEST_TIMEOUT_SEC default")
	}
	if _, ok := mustVar(t, "METRICS_PERSIST_SEC").DefaultFor("nvidia-python"); ok {
		t.Error("METRICS_PERSIST_SEC applies to nous/openrouter only")
	}

	// Integer env parse like int(): invalid values are errors (they fail startup).
	good := map[string]int64{"5": 5, " 7 ": 7, "+8": 8, "-3": -3, "1_000": 1000, "007": 7}
	for in, w := range good {
		if n, err := PyInt(in); err != nil || n != w {
			t.Errorf("PyInt(%q) = %d, %v", in, n, err)
		}
	}
	for _, in := range []string{"", " ", "abc", "1.5", "1e3", "0x10", "1__0", "_1", "1_", "--1", "+", "9223372036854775808"} {
		if _, err := PyInt(in); err == nil {
			t.Errorf("PyInt(%q) must fail", in)
		}
	}
	if _, err := PyInt("12x"); err == nil || err.Error() != "invalid literal for int() with base 10: '12x'" {
		t.Errorf("ValueError text: %v", err)
	}
	for in, w := range map[string]float64{"0.25": 0.25, " 3 ": 3, "1e2": 100, ".5": 0.5, "5.": 5, "1_0.5": 10.5, "-2": -2} {
		if f, err := PyFloat(in); err != nil || f != w {
			t.Errorf("PyFloat(%q) = %v, %v", in, f, err)
		}
	}
	if f, err := PyFloat("inf"); err != nil || !math.IsInf(f, 1) {
		t.Error("inf")
	}
	if f, err := PyFloat("-Infinity"); err != nil || !math.IsInf(f, -1) {
		t.Error("-Infinity")
	}
	if f, err := PyFloat("NaN"); err != nil || !math.IsNaN(f) {
		t.Error("NaN")
	}
	for _, in := range []string{"", "abc", "0x1p-2", "1.2.3", "e5", "--1", "++inf", "1_"} {
		if _, err := PyFloat(in); err == nil {
			t.Errorf("PyFloat(%q) must fail", in)
		}
	}
	// View accessors: absent uses the default; present-but-empty or malformed is an error (ValueError).
	v := NewView(map[string]string{"A": "12", "EMPTY": "", "BAD": "x1", "F": "0.5"})
	if n, err := v.Int("A", 1); err != nil || n != 12 {
		t.Error("A")
	}
	if n, err := v.Int("MISSING", 7); err != nil || n != 7 {
		t.Error("MISSING")
	}
	if _, err := v.Int("EMPTY", 7); err == nil {
		t.Error("a variable set to the empty string is not 'unset': int('') raises")
	}
	if _, err := v.Int("BAD", 7); err == nil || err.Error() != "BAD: invalid literal for int() with base 10: 'x1'" {
		t.Errorf("BAD: %v", err)
	}
	if f, err := v.Float("F", 1); err != nil || f != 0.5 {
		t.Error("F")
	}
	if err := ValidateNumbers(v, []string{"A", "MISSING"}, []string{"F"}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateNumbers(v, []string{"A", "BAD"}, nil); err == nil {
		t.Fatal("a malformed integer env must fail validation")
	}
	if PyRepr("it's") != `"it's"` || PyRepr("a'b\"c") != `'a\'b"c'` || PyRepr("x\n") != `'x\n'` || PyRepr("9") != `'9'` {
		t.Fatalf("PyRepr: %s %s %s", PyRepr("it's"), PyRepr("a'b\"c"), PyRepr("x\n"))
	}
	if !Truthy("YES") || !Truthy(" on ") || Truthy("y") || Truthy("") {
		t.Fatal("Truthy")
	}
	// The process environment is untouched by any of this.
	if _, ok := os.LookupEnv("RATE_LIMIT_COOLDOWN_SEC_TEST_ONLY"); ok {
		t.Fatal("unexpected process variable")
	}
}

func mustVar(t *testing.T, n string) VarSpec {
	t.Helper()
	v, ok := LookupVar(n)
	if !ok {
		t.Fatalf("%s missing", n)
	}
	return v
}
