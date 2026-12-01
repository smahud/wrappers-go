// Parity: nvidia-python/src/key_pool.py:248-283; openrouter/src/key_pool.py:151-177; nous/src/main.py:263-280; common/env_reload.py:142-160 | KEYPOOL-001, KEYPOOL-002, KEYPOOL-003, KEYPOOL-004, HOT-010, HOT-011, CONTRACT-015
package keypool

import (
	"context"
	"reflect"
	"testing"
)

func raw(keys []KeyDef) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.APIKey.Reveal())
	}
	return out
}

func TestC_KEYPOOL_001_nvidia_boot_discovery(t *testing.T) {
	env := map[string]string{
		"NVIDIA_API_KEY":       "nvapi-0000000000",
		"NVIDIA_API_KEY_2":     "nvapi-2222222222",
		"NVIDIA_API_KEY_10":    "nvapi-1010101010",
		"NVIDIA_API_KEY_1":     "nvapi-1111111111",
		"NVIDIA_API_KEY_SHORT": "nvapi-should-not-match-pattern",
		"NVIDIA_API_KEY_EMPTY": "",
		"NVIDIA_API_KEY_3":     "tooshort",
		"NVIDIA_API_KEY_4":     "",
		"NVIDIA_API_KEY_5":     "nvapi-1111111111", // duplicate raw value: first name in sorted order wins
		"OTHER_API_KEY":        "nvapi-9999999999",
	}
	keys, errs := Scan(env, NvidiaBoot)
	// Sorted by variable NAME: KEY, KEY_1, KEY_10, KEY_2, KEY_3.., KEY_5 (dup skipped).
	want := []string{"nvapi-0000000000", "nvapi-1111111111", "nvapi-1010101010", "nvapi-2222222222"}
	if !reflect.DeepEqual(raw(keys), want) {
		t.Fatalf("keys %v want %v", raw(keys), want)
	}
	wantErrs := []string{"NVIDIA_API_KEY_3: empty or too short, skipped", "NVIDIA_API_KEY_4: empty or too short, skipped"}
	if !reflect.DeepEqual(errs, wantErrs) {
		t.Fatalf("init errors %v want %v", errs, wantErrs)
	}
	// Length is checked BEFORE strip; the stored value is stripped; labels are positional.
	keys, errs = Scan(map[string]string{"NVIDIA_API_KEY": "  short   ", "NVIDIA_API_KEY_1": "  nvapi-padded-key  "}, NvidiaBoot)
	if !reflect.DeepEqual(raw(keys), []string{"short", "nvapi-padded-key"}) || len(errs) != 0 {
		t.Fatalf("unstripped length rule: %v %v", raw(keys), errs)
	}
	// Dedupe compares the RAW value: padded and unpadded copies are two keys.
	keys, _ = Scan(map[string]string{"NVIDIA_API_KEY": "nvapi-0123456789", "NVIDIA_API_KEY_1": " nvapi-0123456789"}, NvidiaBoot)
	if len(keys) != 2 {
		t.Fatalf("raw-value dedupe: %v", raw(keys))
	}
	p := NewNvidia(Config{}, DefaultNvidiaSettings(), Keys("a-valid-key-1", "a-valid-key-2"), nil)
	if p.TotalKeys() != 2 {
		t.Fatal("pool size")
	}
	// Labels key1..keyN by surviving position.
	st := p.Stats()
	if st[0].Label != "key1" || st[1].Label != "key2" {
		t.Fatalf("labels: %v", st)
	}

	// Zero keys is not fatal: discovery-only warning, empty pool, inference rejected via exhaustion.
	var sink logSink
	z := NewNvidia(Config{Logf: sink.log}, DefaultNvidiaSettings(), nil, nil)
	if z.TotalKeys() != 0 || !sink.has("running in discovery-only mode") {
		t.Fatalf("zero-key boot: %d %v", z.TotalKeys(), sink.lines)
	}
	if _, _, err := z.Acquire(context.Background(), AcquireReq{}); err == nil {
		t.Fatal("empty pool must reject inference")
	}

	// Environment-driven limits (names and defaults).
	s, err := NvidiaSettingsFromEnv(envOf(map[string]string{}))
	if err != nil || s != (NvidiaSettings{30, 40, 4, 500, 120}) {
		t.Fatalf("defaults: %+v %v", s, err)
	}
	s, err = NvidiaSettingsFromEnv(envOf(map[string]string{
		"NVIDIA_SOFT_LIMIT_RPM": "10", "SOFT_LIMIT_RPM": "11", "HARD_LIMIT_RPM": "20",
		"QUEUE_LIMIT": "2", "MAX_QUEUE_SIZE": "7", "PACING_MAX_WAIT": "9"}))
	if err != nil || s != (NvidiaSettings{10, 20, 2, 7, 9}) {
		t.Fatalf("env: %+v %v", s, err)
	}
	if got := admitIntervalFor(4); got != 0.25 {
		t.Fatalf("admit interval 1/QUEUE_LIMIT: %v", got)
	}
	if got := admitIntervalFor(0); got != 0 {
		t.Fatalf("QUEUE_LIMIT<=0 disables the interval: %v", got)
	}
	if _, err := NvidiaSettingsFromEnv(envOf(map[string]string{"HARD_LIMIT_RPM": "x"})); err == nil {
		t.Fatal("invalid integer is reported")
	}
}

func TestC_KEYPOOL_002_openrouter_boot_discovery(t *testing.T) {
	env := map[string]string{
		"OPENROUTER_API_KEY":           "or-key-0000000000",
		"OPENROUTER_API_KEY_B":         "or-key-bbbbbbbbbb", // non-digit suffix accepted at boot
		"OPENROUTER_API_KEY_2":         "  or-key-2222222222  ",
		"OPENROUTER_API_KEY_DUP":       "or-key-2222222222", // dedupe on the STRIPPED value
		"OPENROUTER_API_KEY_SHORT":     "   short    ",      // 5 chars after strip
		"OPENROUTER_API_KEY_EMPTY":     "",
		"OPENROUTER_API_KEYX":          "or-key-xxxxxxxxxx", // no underscore: not a key name
		"UNRELATED_OPENROUTER_API_KEY": "or-key-uuuuuuuuuu",
	}
	keys, errs := Scan(env, OpenRouterBoot)
	want := []string{"or-key-0000000000", "or-key-2222222222", "or-key-bbbbbbbbbb"}
	if !reflect.DeepEqual(raw(keys), want) || errs != nil {
		t.Fatalf("keys %v want %v", raw(keys), want)
	}
	s, err := OpenRouterSettingsFromEnv(envOf(nil))
	if err != nil || s != (PoolSettings{30, 60}) {
		t.Fatalf("defaults %+v", s)
	}
	s, _ = OpenRouterSettingsFromEnv(envOf(map[string]string{"SOFT_LIMIT_RPM": "5", "OPENROUTER_HARD_LIMIT_RPM": "9"}))
	if s != (PoolSettings{5, 9}) {
		t.Fatalf("env %+v", s)
	}
	// Each entry snapshots soft/hard RPM from the environment at construction.
	p := NewOpenRouter(Config{LookupEnv: envOf(map[string]string{"OPENROUTER_HARD_LIMIT_RPM": "7"})}, PoolSettings{30, 60}, Keys(kA))
	st := p.Stats()
	if st[0].HardRPM == nil || *st[0].HardRPM != 7 || *st[0].SoftRPM != 30 {
		t.Fatalf("entry snapshot: %+v", st[0])
	}
	var sink logSink
	_ = NewOpenRouter(Config{Logf: sink.log}, PoolSettings{30, 60}, nil)
	z := NewOpenRouter(Config{}, PoolSettings{30, 60}, nil)
	if z.TotalKeys() != 0 {
		t.Fatal("zero keys")
	}
}

func TestC_KEYPOOL_003_nous_boot_discovery(t *testing.T) {
	env := map[string]string{
		"NOUS_API_KEY":       "n-first",            // taken first regardless of length
		"NOUS_API_KEY_1":     "0123456789",         // 10 chars: rejected at boot (strictly greater than 10)
		"NOUS_API_KEY_2":     "0123456789a",        // 11 chars: accepted
		"NOUS_API_KEY_A":     "  nous-key-alpha  ", // any suffix
		"NOUS_API_KEY_DUP":   "0123456789a",
		"NOUS_API_KEY_EMPTY": "   ",
	}
	keys, _ := Scan(env, NousBoot)
	want := []string{"n-first", "0123456789a", "nous-key-alpha"}
	if !reflect.DeepEqual(raw(keys), want) {
		t.Fatalf("keys %v want %v", raw(keys), want)
	}
	// NOUS_API_KEY first even when it would sort after.
	keys, _ = Scan(map[string]string{"NOUS_API_KEY": "zzz", "NOUS_API_KEY_0": "aaaaaaaaaaaa"}, NousBoot)
	if !reflect.DeepEqual(raw(keys), []string{"zzz", "aaaaaaaaaaaa"}) {
		t.Fatalf("first-key rule: %v", raw(keys))
	}
	s, _ := NousSettingsFromEnv(envOf(nil))
	if s.HardLimit != 60 {
		t.Fatalf("hard limit %d", s.HardLimit)
	}
	s, _ = NousSettingsFromEnv(envOf(map[string]string{"HARD_LIMIT_RPM": "12"}))
	if s.HardLimit != 12 {
		t.Fatalf("fallback hard limit %d", s.HardLimit)
	}
	// Nous has no minimum-key requirement and no soft limit.
	p := NewNous(Config{}, s, nil)
	if p.TotalKeys() != 0 {
		t.Fatal("zero keys")
	}
}

func TestC_HOT_010_scan_pool_keys(t *testing.T) {
	snap := map[string]string{
		"NVIDIA_API_KEY":       "nvapi-aaaaaaaaaa",
		"NVIDIA_API_KEY_10":    "nvapi-ten-xxxxxxx",
		"NVIDIA_API_KEY_2":     "nvapi-two-xxxxxxx",
		"NVIDIA_API_KEY_3":     "  exactly-10 ", // 10 chars after strip: accepted
		"NVIDIA_API_KEY_4":     "abc",
		"NVIDIA_API_KEY_5":     "          ",       // whitespace only
		"NVIDIA_API_KEY_6":     "nvapi-aaaaaaaaaa", // duplicate value: first occurrence wins
		"NVIDIA_API_KEY_SHORT": "nvapi-never-matched",
		"NVIDIA_API_KEY_EMPTY": "",
		"NVIDIA_API_KEY_":      "nvapi-trailing-us",
		"XNVIDIA_API_KEY_7":    "nvapi-prefixxxxx",
	}
	got := raw(ScanPoolKeys(snap, "NVIDIA_API_KEY", 10))
	want := []string{"nvapi-aaaaaaaaaa", "nvapi-ten-xxxxxxx", "nvapi-two-xxxxxxx", "exactly-10"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if got := ScanPoolKeys(nil, "NVIDIA_API_KEY", 10); len(got) != 0 {
		t.Fatalf("empty snapshot: %v", got)
	}
	// _10 sorts before _2 (plain lexicographic).
	two := raw(ScanPoolKeys(map[string]string{"NOUS_API_KEY_2": "bbbbbbbbbbbb", "NOUS_API_KEY_10": "aaaaaaaaaaaa"}, "NOUS_API_KEY", 10))
	if !reflect.DeepEqual(two, []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"}) {
		t.Fatalf("_10 vs _2: %v", two)
	}
	// Unicode decimal digits match \d like the Python regex.
	if got := ScanPoolKeys(map[string]string{"NVIDIA_API_KEY_٣": "nvapi-arabic-digit"}, "NVIDIA_API_KEY", 10); len(got) != 1 {
		t.Fatalf("unicode digit suffix: %v", got)
	}
}

func TestC_KEYPOOL_004_reload_scan_differs_from_boot(t *testing.T) {
	// Reload uses digit-suffix patterns, min length 10 on the stripped value, plain sort order.
	env := map[string]string{
		"OPENROUTER_API_KEY":   "or-key-0000000000",
		"OPENROUTER_API_KEY_B": "or-key-bbbbbbbbbb", // boot accepts, reload ignores
		"OPENROUTER_API_KEY_1": "or-key-1111111111",
		"NOUS_API_KEY":         "tiny",             // boot accepts any length, reload drops (<10)
		"NOUS_API_KEY_1":       "0123456789",       // boot rejects (10 chars), reload accepts
		"NOUS_API_KEY_A":       "nous-alpha-xxxxx", // boot accepts, reload ignores
		"NVIDIA_API_KEY_3":     "  nvapi-three-xx  ",
	}
	if got := raw(mustScanReload(env, OpenRouterReload)); !reflect.DeepEqual(got, []string{"or-key-0000000000", "or-key-1111111111"}) {
		t.Fatalf("openrouter reload %v", got)
	}
	if got := raw(mustScanReload(env, NousReload)); !reflect.DeepEqual(got, []string{"0123456789"}) {
		t.Fatalf("nous reload %v", got)
	}
	if got := raw(mustScanReload(env, NvidiaReload)); !reflect.DeepEqual(got, []string{"nvapi-three-xx"}) {
		t.Fatalf("nvidia reload %v", got)
	}
	// Nous ordering: boot puts NOUS_API_KEY first explicitly; reload uses plain sorted order,
	// under which the bare name still sorts before every NOUS_API_KEY_<n>.
	env2 := map[string]string{"NOUS_API_KEY": "zzzzzzzzzzzz", "NOUS_API_KEY_0": "aaaaaaaaaaaa", "NOUS_API_KEY_10": "bbbbbbbbbbbb", "NOUS_API_KEY_2": "cccccccccccc"}
	boot, _ := Scan(env2, NousBoot)
	rel, _ := Scan(env2, NousReload)
	if !reflect.DeepEqual(raw(boot), []string{"zzzzzzzzzzzz", "aaaaaaaaaaaa", "bbbbbbbbbbbb", "cccccccccccc"}) || !reflect.DeepEqual(raw(rel), raw(boot)) {
		t.Fatalf("ordering boot=%v reload=%v", raw(boot), raw(rel))
	}
	// A valid file with zero keys yields an empty list, which Sync applies as a zero-key generation.
	if got, _ := Scan(map[string]string{"OTHER": "x"}, NvidiaReload); len(got) != 0 {
		t.Fatalf("zero keys: %v", got)
	}
}

func mustScanReload(env map[string]string, spec ScanSpec) []KeyDef {
	k, _ := Scan(env, spec)
	return k
}

func TestC_HOT_011_boot_vs_reload_provider_mismatches(t *testing.T) {
	// After the first reload an openrouter/nous key under a non-numeric suffix, or a Nous
	// NOUS_API_KEY shorter than 10 characters, is dropped from the pool.
	env := map[string]string{
		"OPENROUTER_API_KEY_MAIN": "or-main-key-12345",
		"NOUS_API_KEY":            "short-key",
		"NOUS_API_KEY_9":          "nous-numeric-key",
	}
	var cfg Config
	orBoot, _ := Scan(env, OpenRouterBoot)
	or := NewOpenRouter(cfg, PoolSettings{30, 60}, orBoot)
	if or.TotalKeys() != 1 {
		t.Fatalf("boot openrouter: %d", or.TotalKeys())
	}
	orRel, _ := Scan(env, OpenRouterReload)
	if !or.Sync(orRel) || or.TotalKeys() != 0 {
		t.Fatalf("reload drops the non-numeric suffix: %d", or.TotalKeys())
	}
	nBoot, _ := Scan(env, NousBoot)
	ns := NewNous(cfg, PoolSettings{HardLimit: 60}, nBoot)
	if ns.TotalKeys() != 2 {
		t.Fatalf("boot nous: %d", ns.TotalKeys())
	}
	nRel, _ := Scan(env, NousReload)
	if !ns.Sync(nRel) || ns.TotalKeys() != 1 {
		t.Fatalf("reload drops the short NOUS_API_KEY: %d", ns.TotalKeys())
	}
	// NVIDIA boot checks the length on the UNstripped value, reload on the stripped one.
	nv := map[string]string{"NVIDIA_API_KEY": "  short   ", "NVIDIA_API_KEY_1": "nvapi-longenough"}
	bootK, _ := Scan(nv, NvidiaBoot)
	relK, _ := Scan(nv, NvidiaReload)
	if len(bootK) != 2 || len(relK) != 1 {
		t.Fatalf("nvidia boot=%d reload=%d", len(bootK), len(relK))
	}
	// Labels are key1..keyN by position.
	p := NewNvidia(cfg, DefaultNvidiaSettings(), bootK, nil)
	if st := p.Stats(); st[0].Label != "key1" || st[1].Label != "key2" {
		t.Fatalf("labels %v", st)
	}

}

func TestC_CONTRACT_015_selection_limits_and_discovery(t *testing.T) {
	// Hard RPM defaults: nvidia 40, openrouter 60, nous 60; soft default 30; <PREFIX> name wins over the bare name.
	n, _ := NvidiaSettingsFromEnv(envOf(nil))
	o, _ := OpenRouterSettingsFromEnv(envOf(nil))
	s, _ := NousSettingsFromEnv(envOf(nil))
	if n.HardLimit != 40 || o.HardLimit != 60 || s.HardLimit != 60 || n.SoftLimit != 30 || o.SoftLimit != 30 {
		t.Fatalf("defaults %+v %+v %+v", n, o, s)
	}
	n, _ = NvidiaSettingsFromEnv(envOf(map[string]string{"NVIDIA_HARD_LIMIT_RPM": "11", "HARD_LIMIT_RPM": "22"}))
	if n.HardLimit != 11 {
		t.Fatalf("prefixed name wins: %d", n.HardLimit)
	}
	// Names order lexicographically (_10 before _2), duplicates dropped, values shorter than 10 ignored.
	env := map[string]string{"NOUS_API_KEY_2": "bbbbbbbbbbbb", "NOUS_API_KEY_10": "aaaaaaaaaaaa", "NOUS_API_KEY_3": "bbbbbbbbbbbb", "NOUS_API_KEY_4": "tiny"}
	if got := raw(mustScanReload(env, NousReload)); !reflect.DeepEqual(got, []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"}) {
		t.Fatalf("name order/dedupe/min length: %v", got)
	}
	// Selection: least effective load, round-robin tie-break (counter reset on sync),
	// candidates must be unblocked, below the hard RPM, not excluded and not model-blocked.
	c := newClk()
	p := newOR(c, nil, kA, kB, kC)
	l1 := mustAcquireOR(t, p, AcquireReq{})
	l2 := mustAcquireOR(t, p, AcquireReq{})
	l3 := mustAcquireOR(t, p, AcquireReq{})
	// Shared round-robin counter: best[rr % len(best)] over the tied least-loaded keys.
	if l1.Key().Reveal() != kA || l2.Key().Reveal() != kC || l3.Key().Reveal() != kB {
		t.Fatalf("fairness: equal-load keys rotate: %s %s %s", l1.Label(), l2.Label(), l3.Label())
	}
	p.Sync(Keys(kC, kB, kA))
	if p.rr != 0 {
		t.Fatal("round-robin counter reset on sync")
	}
	for _, l := range []*Lease{l1, l2, l3} {
		l.Release()
	}
}
