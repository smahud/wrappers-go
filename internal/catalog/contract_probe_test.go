// Parity: common/model/context_probe.py:23-357; tests/test_context_probe.py | MODEL-057, RESPONSES-040, RESPONSES-034
package catalog

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// memStore is the in-memory ProbeStore of test_context_probe.py's FakeStore.
type memStore struct {
	mu       sync.Mutex
	clk      *fakeClock
	recorded map[string]model.ContextLimits
	obs      map[string][]model.ContextObservation
	ttl      map[string]int64
	cred     string
	endpoint string
}

func newMemStore(clk *fakeClock) *memStore {
	return &memStore{clk: clk, recorded: map[string]model.ContextLimits{}, obs: map[string][]model.ContextObservation{}, ttl: map[string]int64{}}
}

func (s *memStore) ContextObservations(id string) ([]model.ContextObservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]model.ContextObservation(nil), s.obs[id]...), nil
}

func (s *memStore) RecordContextLimit(id, cred, endpoint string, l model.ContextLimits, ttl int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recorded[id], s.ttl[id], s.cred, s.endpoint = l, ttl, cred, endpoint
	now := s.clk.Sec()
	s.obs[id] = []model.ContextObservation{{ModelID: id, Limits: l, CheckedAt: now, ExpiresAt: now + float64(ttl)}}
	return nil
}

type probeCall struct {
	Model string
	Chars int
}

// scripted answers by the CHARACTER length of the probe message, like make_service() of the Python tests.
type rule struct {
	upTo int
	out  Outcome
}

type harness struct {
	t     *testing.T
	clk   *fakeClock
	store *memStore
	mu    sync.Mutex
	calls []probeCall
	rules []rule
	svc   *Probe
	// sleeps records Sleep(d) requests; the fake sleep advances the clock instead of waiting.
	sleeps []time.Duration
}

func newHarness(t *testing.T, rules []rule, cfg ProbeConfig, opts ProbeOptions) *harness {
	t.Helper()
	h := &harness{t: t, clk: newClock(), rules: rules}
	h.store = newMemStore(h.clk)
	fn := func(ctx context.Context, payload *jsonedit.Obj) Outcome {
		msgs, _ := payload.Arr("messages")
		var m struct{ Content string }
		_ = json.Unmarshal(msgs[0], &m)
		id, _ := payload.Str("model")
		h.mu.Lock()
		h.calls = append(h.calls, probeCall{id, len(m.Content)})
		h.mu.Unlock()
		for _, r := range h.rules {
			if len(m.Content) <= r.upTo {
				return r.out
			}
		}
		return h.rules[len(h.rules)-1].out
	}
	if cfg.TTLSec == 0 {
		cfg = ProbeConfigFromEnv(nil)
	}
	opts.Now = h.clk.Now
	if opts.Sleep == nil {
		opts.Sleep = func(ctx context.Context, d time.Duration) bool {
			h.mu.Lock()
			h.sleeps = append(h.sleeps, d)
			h.mu.Unlock()
			h.clk.Advance(d)
			return ctx.Err() == nil
		}
	}
	h.svc = NewProbe("test", h.store, fn, cfg, opts)
	return h
}

func (h *harness) nCalls() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.calls) }

// oneRung is the default configuration with a single-rung ladder, so scripted fakes that report a fixed usage never
// make the calibration blow the padding up.
func oneRung() ProbeConfig {
	cfg := ProbeConfigFromEnv(nil)
	cfg.Ladder = []int64{4096}
	return cfg
}

func accepted(tokens int64) Outcome {
	return Outcome{Status: StatusAccepted, HTTPStatus: 200, PromptTokens: tokens}
}

func rejected(window int64) Outcome {
	return Outcome{Status: StatusRejected, HTTPStatus: 400, Evidence: &Evidence{ContextWindow: window, InputTokens: window + 900}}
}

func TestC_MODEL_057_accepted_ladder_records_floor_only(t *testing.T) {
	h := newHarness(t, []rule{{20000, accepted(4096)}, {200000, accepted(131072)}}, ProbeConfig{}, ProbeOptions{})
	res := h.svc.ProbeModel(context.Background(), "m/known", 0)
	if res == nil || res.VerifiedFloor != 131072 || res.ContextWindow != 0 || res.Outcome != ResultAcceptedFloor {
		t.Fatalf("result = %+v", res)
	}
	h.svc.record("m/known", res)
	got := h.store.recorded["m/known"]
	if got != (model.ContextLimits{InputTokens: 131072}) {
		t.Fatalf("recorded %+v: a floor is stored as input_tokens, never as context_window", got)
	}
}

func TestC_MODEL_057_rejection_with_exact_window_stops_the_ladder(t *testing.T) {
	h := newHarness(t, []rule{{20000, accepted(4096)}, {200000, rejected(8192)}}, ProbeConfig{}, ProbeOptions{})
	res := h.svc.ProbeModel(context.Background(), "m/small", 0)
	if res == nil || res.ContextWindow != 8192 || res.Outcome != ResultRejectedExact {
		t.Fatalf("result = %+v", res)
	}
	h.svc.record("m/small", res)
	got := h.store.recorded["m/small"]
	if got.ContextWindow != 8192 {
		t.Fatalf("recorded %+v", got)
	}
	// the floor of a result with an exact window is NOT stored as input_tokens
	if got.InputTokens != 0 {
		t.Fatalf("input_tokens stored next to an exact window: %+v", got)
	}
}

func TestC_MODEL_057_error_aborts_without_guessing(t *testing.T) {
	h := newHarness(t, []rule{{20000, Outcome{Status: StatusError, HTTPStatus: 500, Detail: "boom"}}}, ProbeConfig{}, ProbeOptions{})
	if res := h.svc.ProbeModel(context.Background(), "m/broken", 0); res != nil {
		t.Fatalf("inconclusive result must be nil, got %+v", res)
	}
	if len(h.store.recorded) != 0 || h.nCalls() != 1 {
		t.Fatalf("recorded=%v calls=%d: an error aborts at the first rung", h.store.recorded, h.nCalls())
	}
}

func TestC_MODEL_057_advertised_window_starts_at_the_highest_rung_at_or_below_it(t *testing.T) {
	// ladder top == advertised: exactly ONE request verifies it
	h := newHarness(t, []rule{{1 << 40, accepted(524288)}}, ProbeConfig{}, ProbeOptions{})
	res := h.svc.ProbeModel(context.Background(), "m/big", 1048576)
	if h.nCalls() != 1 {
		t.Fatalf("calls = %d, want exactly one (verify the advertised rung, nothing above it)", h.nCalls())
	}
	if res.Outcome != ResultAdvertisedVerified || res.VerifiedFloor != 524288 {
		t.Fatalf("result = %+v", res)
	}
	h.svc.record("m/big", res)
	if got := h.store.recorded["m/big"]; got != (model.ContextLimits{InputTokens: 524288}) {
		t.Fatalf("recorded %+v", got)
	}
	// an advertised value below the first rung means the full ladder
	h2 := newHarness(t, []rule{{1 << 40, Outcome{Status: StatusError}}}, ProbeConfig{}, ProbeOptions{})
	h2.svc.ProbeModel(context.Background(), "m/tiny", 100)
	if h2.nCalls() != 1 {
		t.Fatalf("calls = %d", h2.nCalls())
	}
}

func TestC_MODEL_057_verify_mode_keeps_climbing_above_the_advertised_window(t *testing.T) {
	h := newHarness(t, []rule{{2_000_000, accepted(262144)}, {3_000_000, accepted(524288)}, {5_000_000, rejected(1048576)}}, ProbeConfig{}, ProbeOptions{})
	res := h.svc.ProbeModel(context.Background(), "m/under-reported", 262144)
	if h.nCalls() != 3 {
		t.Fatalf("calls = %d, want 3 (262144, 524288, 1048576)", h.nCalls())
	}
	if res.VerifiedFloor != 524288 || res.ContextWindow != 1048576 || res.Outcome != ResultRejectedExact {
		t.Fatalf("result = %+v", res)
	}
	h.svc.record("m/under-reported", res)
	if got := h.store.recorded["m/under-reported"]; got != (model.ContextLimits{ContextWindow: 1048576}) {
		t.Fatalf("recorded %+v", got)
	}
}

func TestC_MODEL_057_verify_mode_stops_at_a_non_context_error_and_records_the_floor(t *testing.T) {
	h := newHarness(t, []rule{{2_000_000, accepted(262144)}, {5_000_000, Outcome{Status: StatusError, HTTPStatus: 500, Detail: "internal error"}}}, ProbeConfig{}, ProbeOptions{})
	res := h.svc.ProbeModel(context.Background(), "m/flaky", 262144)
	if h.nCalls() != 2 || res.VerifiedFloor != 262144 || res.ContextWindow != 0 || res.Outcome != "error" {
		t.Fatalf("calls=%d result=%+v", h.nCalls(), res)
	}
	h.svc.record("m/flaky", res)
	if got := h.store.recorded["m/flaky"]; got != (model.ContextLimits{InputTokens: 262144}) {
		t.Fatalf("recorded %+v", got)
	}
}

func TestC_MODEL_057_unknown_advertised_climbs_the_full_ladder(t *testing.T) {
	h := newHarness(t, []rule{
		{50000, accepted(4096)}, {40000, accepted(32768)}, {150000, accepted(131072)},
		{300000, accepted(262144)}, {600000, accepted(524288)}, {1200000, rejected(1048576)},
	}, ProbeConfig{}, ProbeOptions{})
	// first rule matches everything <= 50000 chars: scripted per call instead, by walking the ladder
	seq := []Outcome{accepted(4096), accepted(32768), accepted(131072), accepted(262144), accepted(524288), rejected(1048576)}
	i := 0
	h.svc.fn = func(ctx context.Context, p *jsonedit.Obj) Outcome {
		h.mu.Lock()
		h.calls = append(h.calls, probeCall{})
		h.mu.Unlock()
		o := seq[i]
		i++
		return o
	}
	res := h.svc.ProbeModel(context.Background(), "m/unknown", 0)
	if h.nCalls() != 6 || res.VerifiedFloor != 524288 || res.ContextWindow != 1048576 || res.Outcome != ResultRejectedExact {
		t.Fatalf("calls=%d result=%+v", h.nCalls(), res)
	}
	if len(res.RungsAccepted) != 5 {
		t.Fatalf("rungs accepted = %v", res.RungsAccepted)
	}
}

func TestC_MODEL_057_dead_timeout_and_inconclusive_outcomes(t *testing.T) {
	h := newHarness(t, []rule{{1 << 40, Outcome{Status: StatusDead, HTTPStatus: 404}}}, ProbeConfig{}, ProbeOptions{})
	if res := h.svc.ProbeModel(context.Background(), "m/dead", 0); res != nil {
		t.Fatalf("dead: %+v", res)
	}
	h.svc.mu.Lock()
	last := h.svc.lastOutcome
	h.svc.mu.Unlock()
	if last != ResultDead {
		t.Fatalf("last outcome = %q", last)
	}
	// accepted without usage: no floor learned -> inconclusive (nil)
	h2 := newHarness(t, []rule{{1 << 40, Outcome{Status: StatusAccepted, HTTPStatus: 200}}}, ProbeConfig{}, ProbeOptions{})
	if res := h2.svc.ProbeModel(context.Background(), "m/nousage", 0); res != nil {
		t.Fatalf("accepted without prompt_tokens must be inconclusive: %+v", res)
	}
	if h2.nCalls() != len(DefaultLadder) {
		t.Fatalf("calls = %d, want the full ladder", h2.nCalls())
	}
	// timeout: the per-request deadline (CONTEXT_PROBE_TIMEOUT_SEC) aborts the probe
	cfg := ProbeConfigFromEnv(nil)
	cfg.TimeoutSec = 10
	h3 := newHarness(t, []rule{{1 << 40, accepted(1)}}, cfg, ProbeOptions{})
	h3.svc.cfg.TimeoutSec = 0 // an already expired deadline
	h3.svc.fn = func(ctx context.Context, p *jsonedit.Obj) Outcome {
		<-ctx.Done()
		return Outcome{Status: StatusError}
	}
	if res := h3.svc.ProbeModel(context.Background(), "m/slow", 0); res != nil {
		t.Fatalf("timeout: %+v", res)
	}
	h3.svc.mu.Lock()
	last = h3.svc.lastOutcome
	h3.svc.mu.Unlock()
	if last != ResultTimeout {
		t.Fatalf("last outcome = %q, want timeout", last)
	}
}

func TestC_MODEL_057_first_accepted_usage_recalibrates_chars_per_token(t *testing.T) {
	var contents []int
	cfg := ProbeConfigFromEnv(nil)
	cfg.Ladder = []int64{1000, 2000}
	h := newHarness(t, []rule{{1 << 40, accepted(500)}}, cfg, ProbeOptions{})
	h.svc.fn = func(ctx context.Context, p *jsonedit.Obj) Outcome {
		msgs, _ := p.Arr("messages")
		var m struct{ Content string }
		_ = json.Unmarshal(msgs[0], &m)
		contents = append(contents, len(m.Content))
		return accepted(500)
	}
	h.svc.ProbeModel(context.Background(), "m/x", 0)
	// rung 1: 1000 tokens * 4.0 chars = 4000 chars, whose trailing space is stripped (filler.strip()) = 3999; usage
	// said 500 tokens -> 3999/500 = 7.998 chars/token; rung 2: int(2000 * 7.998) = 15996 chars
	if len(contents) != 2 || contents[0] != 3999 || contents[1] != 15996 {
		t.Fatalf("probe sizes = %v, want [3999 15996]", contents)
	}
	h.svc.mu.Lock()
	cpt := h.svc.cpt
	h.svc.mu.Unlock()
	if cpt != 15996.0/500.0 { // recalibrated again after the second accepted rung
		t.Fatalf("calibrated chars/token = %v", cpt)
	}
}

func TestC_MODEL_057_probe_payload_is_exact_deterministic_and_minimum_64_chars(t *testing.T) {
	a := BuildProbeContent(4096, 4.0)
	if a != BuildProbeContent(4096, 4.0) {
		t.Fatal("padding is not deterministic")
	}
	if len(a) != 16384 {
		t.Fatalf("len = %d, want 4096*4", len(a))
	}
	if !strings.HasPrefix(a, "context verification probe filler text measuring maximum accepted prompt length with stable words context") {
		t.Fatalf("prefix = %q", a[:80])
	}
	if got := len(BuildProbeContent(1, 4.0)); got != 64 {
		t.Fatalf("minimum size = %d, want 64", got)
	}
	// trailing space of the last filler repetition is stripped (filler.strip())
	if b := BuildProbeContent(1, 4.0); strings.HasSuffix(b, " ") {
		t.Fatalf("not stripped: %q", b)
	}
	p := BuildProbePayload("vendor/m", "hello")
	want := `{"model":"vendor/m","messages":[{"role":"user","content":"hello"}],"max_tokens":16,"stream":false}`
	if string(p.Bytes()) != want {
		t.Fatalf("payload = %s", p.Bytes())
	}
}

func TestC_MODEL_057_env_defaults_minimums_and_ladder_parsing(t *testing.T) {
	d := ProbeConfigFromEnv(nil)
	if d.TTLSec != 21600 || d.MaxPerCycle != 16 || d.CycleSec != 240 || d.GapSec != 3 || d.TimeoutSec != 240 ||
		d.FailureBackoffSec != 3600 || d.DeadBackoffSec != 86400 || d.DrainIntervalSec != 300 || d.InitialCharsPerTok != 4.0 {
		t.Fatalf("defaults = %+v", d)
	}
	if got := d.Ladder; len(got) != 6 || got[0] != 4096 || got[5] != 1048576 {
		t.Fatalf("default ladder = %v", got)
	}
	// floors
	low := ProbeConfigFromEnv(envMap(map[string]string{
		"CONTEXT_PROBE_TTL_SEC": "1", "CONTEXT_PROBE_MAX_PER_CYCLE": "0", "CONTEXT_PROBE_CYCLE_SEC": "5", "CONTEXT_PROBE_GAP_SEC": "-3",
		"CONTEXT_PROBE_TIMEOUT_SEC": "2", "CONTEXT_PROBE_FAILURE_BACKOFF_SEC": "1", "CONTEXT_PROBE_DEAD_BACKOFF_SEC": "10", "CONTEXT_PROBE_DRAIN_INTERVAL_SEC": "1",
	}))
	if low.TTLSec != 600 || low.MaxPerCycle != 1 || low.CycleSec != 30 || low.GapSec != 0 || low.TimeoutSec != 10 || low.FailureBackoffSec != 60 || low.DeadBackoffSec != 3600 || low.DrainIntervalSec != 30 {
		t.Fatalf("floors = %+v", low)
	}
	// valid overrides; an unparsable value falls back to the default
	hi := ProbeConfigFromEnv(envMap(map[string]string{"CONTEXT_PROBE_TTL_SEC": "7200", "CONTEXT_PROBE_GAP_SEC": "x", "CONTEXT_PROBE_CYCLE_SEC": " 60 "}))
	if hi.TTLSec != 7200 || hi.GapSec != 3 || hi.CycleSec != 60 {
		t.Fatalf("overrides = %+v", hi)
	}
	// ladder: comma ints in (0, 16_000_000], sorted unique; invalid or empty falls back to the default
	for raw_, want := range map[string]string{
		"8192, 4096,4096,16000000": "4096,8192,16000000",
		"0,-5,16000001,abc,1.5":    "4096,32768,131072,262144,524288,1048576",
		"":                         "4096,32768,131072,262144,524288,1048576",
		",,":                       "4096,32768,131072,262144,524288,1048576",
		"1,2":                      "1,2",
	} {
		var parts []string
		for _, n := range ParseLadder(raw_) {
			parts = append(parts, itoa(n))
		}
		if strings.Join(parts, ",") != want {
			t.Errorf("ParseLadder(%q) = %v, want %s", raw_, parts, want)
		}
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// envLookupMap returns a lookup function for a map that distinguishes unset (ok=false) from set-but-empty (v="", ok=true).
func envLookupMap(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		if m == nil {
			return "", false
		}
		v, ok := m[k]
		return v, ok
	}
}

func TestC_RESPONSES_040_context_probe_is_enabled_by_default_and_gated_by_the_flag(t *testing.T) {
	// default (unset) must be enabled
	if !ProbeEnabledLookup(nil) || !ProbeEnabledLookup(func(string) (string, bool) { return "", false }) {
		t.Fatal("default must be enabled")
	}
	for _, v := range []string{"1", "true", "YES", " on "} {
		if !ProbeEnabledLookup(envLookupMap(map[string]string{"CONTEXT_PROBE_ENABLED": v})) {
			t.Errorf("%q must enable", v)
		}
	}
	for _, v := range []string{"0", "false", "no", "off", "enabled", "2"} {
		if ProbeEnabledLookup(envLookupMap(map[string]string{"CONTEXT_PROBE_ENABLED": v})) {
			t.Errorf("%q must disable", v)
		}
	}
	// a variable that is set but empty is falsy in the original (os.environ.get returns "")
	if ProbeEnabledLookup(func(string) (string, bool) { return "", true }) {
		t.Fatal("set-but-empty CONTEXT_PROBE_ENABLED must disable")
	}
	if !ProbeEnabledLookup(func(string) (string, bool) { return "", false }) {
		t.Fatal("unset CONTEXT_PROBE_ENABLED must enable")
	}
	env := map[string]string{"CONTEXT_PROBE_ENABLED": "0"}
	h := newHarness(t, []rule{{1 << 40, accepted(1)}}, ProbeConfig{}, ProbeOptions{EnvLookup: envLookupMap(env)})
	if n := h.svc.NotifyCatalog([]*jsonedit.Obj{mustObj(t, `{"id":"a"}`)}); n != 0 || h.svc.QueueLen() != 0 {
		t.Fatalf("disabled probe queued %d", n)
	}
	// the flag is read live, like os.environ in the original
	env["CONTEXT_PROBE_ENABLED"] = "1"
	if n := h.svc.NotifyCatalog([]*jsonedit.Obj{mustObj(t, `{"id":"a"}`)}); n != 1 {
		t.Fatalf("enabled probe queued %d", n)
	}
	if h.nCalls() != 0 {
		t.Fatal("NotifyCatalog must never probe by itself (no upstream spend before Run)")
	}
}

func TestC_RESPONSES_040_notify_catalog_enqueues_every_non_fresh_model_once(t *testing.T) {
	h := newHarness(t, []rule{{1 << 40, Outcome{Status: StatusError}}}, ProbeConfig{}, ProbeOptions{})
	entries := []*jsonedit.Obj{
		mustObj(t, `{"id":"a/unknown","context_metadata":{"status":"unknown"}}`),
		mustObj(t, `{"id":"b/known","context_metadata":{"status":"known","context_window":65536}}`),
		mustObj(t, `{"id":"  "}`), mustObj(t, `{"nope":1}`), nil,
	}
	if n := h.svc.NotifyCatalog(entries); n != 2 {
		t.Fatalf("added %d, want 2 (every valid model is verified once per TTL)", n)
	}
	h.svc.mu.Lock()
	q := append([]queued(nil), h.svc.queue...)
	h.svc.mu.Unlock()
	if len(q) != 2 || q[0] != (queued{"a/unknown", 0}) || q[1] != (queued{"b/known", 65536}) {
		t.Fatalf("queue = %+v (entries carry the advertised window or none)", q)
	}
	// already queued: not added again
	if n := h.svc.NotifyCatalog(entries); n != 0 {
		t.Fatalf("re-notify added %d", n)
	}
	// a fresh observation (unexpired, with a window or a floor) short-circuits the enqueue
	h.svc.mu.Lock()
	h.svc.queue, h.svc.queuedSet = nil, map[string]struct{}{}
	h.svc.mu.Unlock()
	now := h.clk.Sec()
	h.store.obs["a/unknown"] = []model.ContextObservation{{Limits: model.ContextLimits{InputTokens: 1000}, CheckedAt: now, ExpiresAt: now + 3600}}
	if n := h.svc.NotifyCatalog(entries); n != 1 {
		t.Fatalf("added %d, want only b/known", n)
	}
	h.svc.mu.Lock()
	only := h.svc.queue[0].id
	h.svc.mu.Unlock()
	if only != "b/known" {
		t.Fatalf("queued %s", only)
	}
	// an expired observation or one without window/floor is not fresh
	h.svc.mu.Lock()
	h.svc.queue, h.svc.queuedSet = nil, map[string]struct{}{}
	h.svc.mu.Unlock()
	h.store.obs["a/unknown"] = []model.ContextObservation{{Limits: model.ContextLimits{InputTokens: 1000}, CheckedAt: now - 7200, ExpiresAt: now - 3600}}
	h.store.obs["b/known"] = []model.ContextObservation{{Limits: model.ContextLimits{MaxOutputTokens: 4}, CheckedAt: now, ExpiresAt: now + 3600}}
	if n := h.svc.NotifyCatalog(entries); n != 2 {
		t.Fatalf("added %d, want 2", n)
	}
}

func TestC_RESPONSES_040_drain_cycle_caps_gaps_and_backoffs(t *testing.T) {
	cfg := ProbeConfigFromEnv(nil)
	cfg.MaxPerCycle = 2
	cfg.GapSec = 3
	cfg.DrainIntervalSec = 300
	cfg.Ladder = []int64{4096}
	h := newHarness(t, []rule{{1 << 40, accepted(4096)}}, cfg, ProbeOptions{})
	var entries []*jsonedit.Obj
	for _, id := range []string{"m/a", "m/b", "m/c"} {
		entries = append(entries, mustObj(t, `{"id":"`+id+`","context_metadata":{"context_window":4096}}`))
	}
	h.svc.NotifyCatalog(entries)
	h.svc.Drain(context.Background())
	// 3 models, 2 per cycle: probe a, gap, probe b, (cycle ends) drain interval, probe c (one rung ladder)
	byModel := map[string]int{}
	for _, c := range h.calls {
		byModel[c.Model]++
	}
	if byModel["m/a"] == 0 || byModel["m/b"] == 0 || byModel["m/c"] == 0 || h.svc.QueueLen() != 0 {
		t.Fatalf("calls per model = %v queue=%d", byModel, h.svc.QueueLen())
	}
	var gaps, intervals int
	for _, d := range h.sleeps {
		switch d {
		case 3 * time.Second:
			gaps++
		case 300 * time.Second:
			intervals++
		}
	}
	if gaps != 1 || intervals != 1 {
		t.Fatalf("sleeps = %v: want one 3 s gap (between a and b) and one 300 s drain interval (between cycles)", h.sleeps)
	}
	// results were recorded with the probe TTL, the credential default (the provider) and never a raw key
	for _, id := range []string{"m/a", "m/b", "m/c"} {
		if h.store.recorded[id].InputTokens == 0 || h.store.ttl[id] != 21600 {
			t.Fatalf("%s: recorded=%+v ttl=%d", id, h.store.recorded[id], h.store.ttl[id])
		}
	}
	if h.store.cred != "test" {
		t.Fatalf("credential scope source = %q, want the provider name", h.store.cred)
	}
}

func TestC_RESPONSES_040_backoff_after_failure_and_dead_models(t *testing.T) {
	h := newHarness(t, []rule{{1 << 40, Outcome{Status: StatusError, HTTPStatus: 500}}}, ProbeConfig{}, ProbeOptions{})
	e := []*jsonedit.Obj{mustObj(t, `{"id":"m/err"}`)}
	h.svc.NotifyCatalog(e)
	h.svc.Drain(context.Background())
	now := h.clk.Sec()
	if until := h.svc.SkipUntil("m/err"); until < now+3500 || until > now+3700 {
		t.Fatalf("failure backoff until %v (now %v), want ~3600 s", until, now)
	}
	if n := h.svc.NotifyCatalog(e); n != 0 {
		t.Fatal("a model in its failure backoff must not be re-queued")
	}
	h.clk.Advance(3601 * time.Second)
	if n := h.svc.NotifyCatalog(e); n != 1 {
		t.Fatal("after the backoff the model is queued again")
	}

	hd := newHarness(t, []rule{{1 << 40, Outcome{Status: StatusDead, HTTPStatus: 404}}}, ProbeConfig{}, ProbeOptions{})
	d := []*jsonedit.Obj{mustObj(t, `{"id":"m/gone"}`)}
	hd.svc.NotifyCatalog(d)
	hd.svc.Drain(context.Background())
	nowd := hd.clk.Sec()
	if until := hd.svc.SkipUntil("m/gone"); until < nowd+86300 || until > nowd+86500 {
		t.Fatalf("dead backoff until %v (now %v), want ~86400 s", until, nowd)
	}
	if hd.nCalls() != 1 {
		t.Fatalf("a dead (404/410) model stops at the first rung, calls = %d", hd.nCalls())
	}
	// a successful probe clears the skip window
	scfg := ProbeConfigFromEnv(nil)
	scfg.Ladder = []int64{4096}
	hs := newHarness(t, []rule{{1 << 40, accepted(10)}}, scfg, ProbeOptions{})
	hs.svc.skipUntil["m/ok"] = hs.clk.Sec() - 1
	hs.svc.NotifyCatalog([]*jsonedit.Obj{mustObj(t, `{"id":"m/ok"}`)})
	hs.svc.Drain(context.Background())
	if hs.svc.SkipUntil("m/ok") != 0 {
		t.Fatal("skip window not cleared by a successful probe")
	}
}

func TestC_RESPONSES_040_probe_never_competes_with_live_traffic(t *testing.T) {
	busy := true
	var mu sync.Mutex
	h := newHarness(t, []rule{{1 << 40, accepted(10)}}, oneRung(), ProbeOptions{Busy: func() bool { mu.Lock(); defer mu.Unlock(); return busy }})
	h.svc.NotifyCatalog([]*jsonedit.Obj{mustObj(t, `{"id":"m/a"}`)})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// busy: the cycle returns at once, the model stays queued; the drain loop waits a drain interval and retries
	n := 0
	h.svc.sleep = func(c context.Context, d time.Duration) bool {
		n++
		if n == 3 {
			mu.Lock()
			busy = false
			mu.Unlock()
		}
		h.clk.Advance(d)
		return c.Err() == nil
	}
	h.svc.Drain(ctx)
	if n < 3 || h.nCalls() == 0 || h.svc.QueueLen() != 0 {
		t.Fatalf("sleeps=%d calls=%d queue=%d", n, h.nCalls(), h.svc.QueueLen())
	}
	// while busy no probe request was made
	mu.Lock()
	busy = true
	mu.Unlock()
	before := h.nCalls()
	h.svc.NotifyCatalog([]*jsonedit.Obj{mustObj(t, `{"id":"m/b"}`)})
	c2, cancel2 := context.WithCancel(context.Background())
	h.svc.sleep = func(c context.Context, d time.Duration) bool { cancel2(); return false }
	h.svc.Drain(c2)
	if h.nCalls() != before {
		t.Fatal("a probe request was sent while live traffic was waiting")
	}
}

func TestC_RESPONSES_040_run_loop_drains_on_notify_and_stops_with_its_context(t *testing.T) {
	quiesce(t)
	h := newHarness(t, []rule{{1 << 40, accepted(10)}}, oneRung(), ProbeOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.svc.Run(ctx); close(done) }()
	h.svc.NotifyCatalog([]*jsonedit.Obj{mustObj(t, `{"id":"m/a"}`)})
	waitFor(t, "background probe", func() bool { return h.store.obsCount("m/a") > 0 })
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func (s *memStore) obsCount(id string) int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.obs[id]) }

func TestC_RESPONSES_040_rejection_parser_is_the_configured_context_error_parser(t *testing.T) {
	p := NewProbe("test", newMemStore(newClock()), nil, ProbeConfig{}, ProbeOptions{Parser: func(status int, body string) *Evidence {
		if status == 400 && strings.Contains(body, "maximum context length is 8192") {
			return &Evidence{ContextWindow: 8192, InputTokens: 9000}
		}
		return nil
	}})
	if ev := p.ParseRejection(400, "This model's maximum context length is 8192 tokens"); ev == nil || ev.ContextWindow != 8192 {
		t.Fatalf("evidence = %+v", ev)
	}
	if p.ParseRejection(500, "x") != nil {
		t.Fatal("non-context body must yield no evidence")
	}
	if NewProbe("t", newMemStore(newClock()), nil, ProbeConfig{}, ProbeOptions{}).ParseRejection(400, "x") != nil {
		t.Fatal("no parser configured must yield no evidence")
	}
}

// RESPONSES-034 at the probe layer: probe results are stored as scoped, expiring observations (the credential is the
// provider name or fingerprint source, never a key) and surfaced by the real SQLite store.
func TestC_RESPONSES_034_probe_evidence_round_trips_through_the_sqlite_store(t *testing.T) {
	quiesce(t)
	e := newEnv(t, "", nil, testSource, 3600)
	fn := func(ctx context.Context, p *jsonedit.Obj) Outcome { return accepted(131072) }
	cfg := ProbeConfigFromEnv(nil)
	cfg.Ladder = []int64{4096}
	p := NewProbe("nous", e.store, fn, cfg, ProbeOptions{Now: e.clk.Now, Credential: "probe-credential-material", Endpoint: "https://u.test/v1/chat/completions?key=secret",
		Sleep: func(ctx context.Context, d time.Duration) bool { return true }})
	p.NotifyCatalog([]*jsonedit.Obj{mustObj(t, `{"id":"vendor/a"}`)})
	p.Drain(context.Background())
	obs, err := e.store.ContextObservations("vendor/a")
	if err != nil || len(obs) != 1 {
		t.Fatalf("observations = %+v %v", obs, err)
	}
	o := obs[0]
	if o.Limits != (model.ContextLimits{InputTokens: 131072}) {
		t.Fatalf("limits = %+v", o.Limits)
	}
	if strings.Contains(o.AccountScope, "probe-credential-material") || len(o.AccountScope) != 24 {
		t.Fatalf("account scope = %q, want the 24-hex fingerprint", o.AccountScope)
	}
	if strings.Contains(o.Endpoint, "secret") || strings.Contains(o.Endpoint, "?") {
		t.Fatalf("endpoint = %q: the query must be removed", o.Endpoint)
	}
	if o.ExpiresAt-o.CheckedAt < 3599 || o.ExpiresAt-o.CheckedAt > 21601 {
		t.Fatalf("expiry window = %v", o.ExpiresAt-o.CheckedAt)
	}
	// fresh evidence: the next catalog notification does not re-queue it
	if n := p.NotifyCatalog([]*jsonedit.Obj{mustObj(t, `{"id":"vendor/a"}`)}); n != 0 {
		t.Fatalf("fresh model re-queued: %d", n)
	}
}
