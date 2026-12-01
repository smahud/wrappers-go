// Parity: openrouter/src/key_pool.py:71-137,190-270,319-345; nous/src/main.py:162-217,323-384,411-418 | KEYPOOL-012, KEYPOOL-013, KEYPOOL-035, KEYPOOL-036, KEYPOOL-040, AUTH-039
package keypool

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

func hdrOf(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func TestC_KEYPOOL_012_openrouter_acquire(t *testing.T) {
	c := newClk()
	p := newOR(c, nil, kA, kB, kC)
	// Equal load: shared round-robin counter, key1,key2,key3,key1... (each released before the next).
	var seq []string
	for i := 0; i < 7; i++ {
		l := mustAcquireOR(t, p, AcquireReq{})
		seq = append(seq, l.Label())
		l.Release()
		c.Advance(time.Second)
	}
	// Transcribed from the original: best[_rr % len(best)] with one shared counter and rpm growing per pick
	// (rr=0 -> key1; best=[2,3], rr=1 -> key3; best=[2], rr=2 -> key2; all equal, rr=3 -> key1; ...).
	want := []string{"key1", "key3", "key2", "key1", "key2", "key3", "key1"}
	for i := range want {
		if seq[i] != want[i] {
			t.Fatalf("rotation %v want %v", seq, want)
		}
	}

	// Least effective load beats the round-robin counter (in-flight counts).
	q := newOR(c, nil, kA, kB)
	l1 := mustAcquireOR(t, q, AcquireReq{})
	l2 := mustAcquireOR(t, q, AcquireReq{})
	if l1.Label() == l2.Label() {
		t.Fatalf("second acquire must pick the idle key: %s %s", l1.Label(), l2.Label())
	}
	if q.InFlightTotal() != 2 {
		t.Fatalf("in_flight_total %d", q.InFlightTotal())
	}
	l1.Release()
	l2.Release()

	// Exclusion is by api_key; an empty/absent set excludes nothing; a model block only applies to that model.
	r := newOR(c, nil, kA, kB)
	l := mustAcquireOR(t, r, AcquireReq{Exclude: exclude(kA)})
	if l.Key().Reveal() != kB {
		t.Fatal("exclude kA")
	}
	l.Release()
	if _, err := r.Acquire(context.Background(), AcquireReq{Exclude: exclude(kA, kB)}); !errors.Is(err, ErrNoKey) {
		t.Fatalf("all excluded: %v", err)
	}
	entryOf(&r.core, kA).blockModel("m1", 60, c.Now(), nil)
	entryOf(&r.core, kB).blockModel("m1", 60, c.Now(), nil)
	if _, err := r.Acquire(context.Background(), AcquireReq{Model: "m1"}); !errors.Is(err, ErrNoKey) {
		t.Fatalf("model blocked on every key: %v", err)
	}
	other := mustAcquireOR(t, r, AcquireReq{Model: "m2"})
	other.Release()
	empty := mustAcquireOR(t, r, AcquireReq{}) // an empty model is never model-blocked
	empty.Release()
	// Expired blocks are swept at acquire.
	c.Advance(61 * time.Second)
	again := mustAcquireOR(t, r, AcquireReq{Model: "m1"})
	again.Release()
	if len(entryOf(&r.core, kA).modelBlocks) != 0 {
		t.Fatal("expired model block not swept")
	}

	// Hard RPM: no soft limit and no queueing, all keys at the hard RPM -> immediate exhaustion.
	h := newOR(c, map[string]string{"OPENROUTER_HARD_LIMIT_RPM": "2"}, kA, kB)
	for i := 0; i < 4; i++ {
		x := mustAcquireOR(t, h, AcquireReq{})
		x.Release()
	}
	before := c.Now()
	_, err := h.Acquire(context.Background(), AcquireReq{})
	var nk *NoKeyError
	if !errors.As(err, &nk) || nk.Reason != ReasonNoEligible {
		t.Fatalf("hard rpm exhaustion: %v", err)
	}
	if !c.Now().Equal(before) || c.sleepCount() != 0 {
		t.Fatal("OpenRouter must never wait")
	}
	if h.AvailableKeys() != 0 {
		t.Fatal("available_keys at hard rpm")
	}
	c.Advance(61 * time.Second)
	if h.AvailableKeys() != 2 {
		t.Fatal("rpm window slid")
	}
	// Soft limit is only a number (stats), never a gate: soft=1 still admits many.
	s := newOR(c, map[string]string{"OPENROUTER_SOFT_LIMIT_RPM": "1"}, kA)
	for i := 0; i < 10; i++ {
		x := mustAcquireOR(t, s, AcquireReq{})
		x.Release()
	}
	// Per-entry hard_rpm snapshot wins over a later pool-level change; 0 falls back to the pool limit.
	e := entryOf(&s.core, kA)
	e.hardRPM = 0
	s.hard = 3
	if _, err := s.Acquire(context.Background(), AcquireReq{}); !errors.Is(err, ErrNoKey) {
		t.Fatalf("pool hard limit fallback (rpm already 10): %v", err)
	}

	// Load shedding is opt-in (AUTH-039 / KEYPOOL-012) and counts in-flight over all keys.
	env := map[string]string{"INFLIGHT_SOFT_CAP": "2"}
	ls := newOR(c, env, kA, kB, kC)
	a1 := mustAcquireOR(t, ls, AcquireReq{})
	a2 := mustAcquireOR(t, ls, AcquireReq{})
	a3 := mustAcquireOR(t, ls, AcquireReq{}) // default OFF
	a1.Release()
	a2.Release()
	a3.Release()
	env["LOAD_SHEDDING_ENABLED"] = "yes"
	b1 := mustAcquireOR(t, ls, AcquireReq{})
	b2 := mustAcquireOR(t, ls, AcquireReq{})
	_, err = ls.Acquire(context.Background(), AcquireReq{})
	if !errors.As(err, &nk) || nk.Reason != ReasonLoadShed {
		t.Fatalf("shed: %v", err)
	}
	b1.Release()
	b3 := mustAcquireOR(t, ls, AcquireReq{}) // below the cap again
	b2.Release()
	b3.Release()
	env["LOAD_SHEDDING_ENABLED"] = "y" // 'y' is NOT truthy
	var held []*Lease
	for i := 0; i < 3; i++ {
		held = append(held, mustAcquireOR(t, ls, AcquireReq{}))
	}
	for _, x := range held {
		x.Release()
	}
	// Cancelled context: nothing reserved.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ls.Acquire(ctx, AcquireReq{}); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled ctx")
	}
	if ls.core.InFlight() != 0 {
		t.Fatal("in flight")
	}
}

func TestC_KEYPOOL_013_nous_acquire_release_peek(t *testing.T) {
	c := newClk()
	p := newNous(c, nil, kA, kB)
	l1 := mustAcquireOR(t, p, AcquireReq{})
	l2 := mustAcquireOR(t, p, AcquireReq{})
	if l1.Label() == l2.Label() {
		t.Fatal("least load must spread over both keys")
	}
	// Nous has neither load shedding nor a soft limit: an in-flight surge is never shed.
	for i := 0; i < 20; i++ {
		x := mustAcquireOR(t, p, AcquireReq{})
		defer x.Release()
	}
	l1.Release()
	l2.Release()
	// Hard limit from NOUS_HARD_LIMIT_RPM|HARD_LIMIT_RPM (60 default): hard-RPM immediate exhaustion.
	set, _ := NousSettingsFromEnv(envOf(map[string]string{"HARD_LIMIT_RPM": "3"}))
	if set.HardLimit != 3 {
		t.Fatal("HARD_LIMIT_RPM fallback")
	}
	set, _ = NousSettingsFromEnv(envOf(map[string]string{"HARD_LIMIT_RPM": "3", "NOUS_HARD_LIMIT_RPM": "5"}))
	if set.HardLimit != 5 {
		t.Fatal("NOUS_HARD_LIMIT_RPM precedence")
	}
	if set, _ = NousSettingsFromEnv(nil); set.HardLimit != 60 {
		t.Fatal("default 60")
	}
	q := NewNous(cfgWith(c, nil), PoolSettings{HardLimit: 2}, Keys(kA))
	for i := 0; i < 2; i++ {
		x := mustAcquireOR(t, q, AcquireReq{})
		x.Release()
	}
	if _, err := q.Acquire(context.Background(), AcquireReq{}); !errors.Is(err, ErrNoKey) {
		t.Fatalf("nous hard rpm: %v", err)
	}
	// Exclusion by api_key and model blocks.
	r := newNous(c, nil, kA, kB)
	x := mustAcquireOR(t, r, AcquireReq{Exclude: exclude(kB)})
	if x.Key().Reveal() != kA {
		t.Fatal("exclude")
	}
	x.Release()
	entryOf(&r.core, kA).blockModel("m", 30, c.Now(), nil)
	y := mustAcquireOR(t, r, AcquireReq{Model: "m"})
	if y.Key().Reveal() != kB {
		t.Fatal("model-blocked key skipped for that model")
	}
	y.Release()

	// peek(): first non-blocked key, else keys[0], else none; never reserves.
	if k, lab, ok := r.Peek(); !ok || k.Reveal() != kA || lab != "key1" {
		t.Fatalf("peek %v %v %v", k, lab, ok)
	}
	entryOf(&r.core, kA).block(60, "rate_limit", c.Now(), nil)
	if k, _, _ := r.Peek(); k.Reveal() != kB {
		t.Fatal("peek skips a blocked key")
	}
	entryOf(&r.core, kB).block(60, "rate_limit", c.Now(), nil)
	if k, _, ok := r.Peek(); !ok || k.Reveal() != kA {
		t.Fatal("all blocked -> keys[0]")
	}
	if r.core.InFlight() != 0 {
		t.Fatal("peek must not reserve")
	}
	if _, _, ok := newNous(c, nil).Peek(); ok {
		t.Fatal("empty pool peek")
	}
	// release floors at 0 and an exhausted/empty pool answers immediately.
	z := newNous(c, nil)
	if _, err := z.Acquire(context.Background(), AcquireReq{}); !errors.Is(err, ErrNoKey) {
		t.Fatal("zero keys")
	}

	// 100 concurrent acquire/release: in_flight 0 and total_requests == 100 (tests/test_concurrency_contracts.py).
	w := newNous(c, nil, kA, kB, kC)
	w.hard = 100000
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := w.Acquire(context.Background(), AcquireReq{})
			if err != nil {
				t.Error(err)
				return
			}
			l.Release()
		}()
	}
	wg.Wait()
	total := 0
	for _, k := range []string{kA, kB, kC} {
		total += entryOf(&w.core, k).totalRequests
	}
	if total != 100 || w.core.InFlight() != 0 {
		t.Fatalf("total=%d inflight=%d", total, w.core.InFlight())
	}
}

// secs reports the remaining cooldown of an entry in whole seconds.
func remainingKey(e *entry, now time.Time) int {
	return int(e.hardBlockedUntil.Sub(now).Seconds() + 0.5)
}

func remainingModel(e *entry, model string, now time.Time) int {
	u, ok := e.modelBlocks[model]
	if !ok {
		return -1
	}
	return int(u.Sub(now).Seconds() + 0.5)
}

func orFailure(status int, h http.Header, body, model string, now time.Time) errclass.Failure {
	return errclass.Classify(errclass.ProviderOpenRouter, status, h, []byte(body), model, now)
}

func TestC_KEYPOOL_035_openrouter_cooldown_by_class(t *testing.T) {
	const capacity = `{"error":{"message":"No deployments available for selected model"}}`
	htmlBlock := "<!DOCTYPE html><html>Just a moment... cf-ray 123</html>"
	cases := []struct {
		name      string
		status    int
		hdr       http.Header
		body      string
		model     string
		env       map[string]string
		wantKey   int // remaining seconds of the whole-key block, 0 = none
		wantModel int // remaining seconds of the model block, 0 = none
		reason    string
		total429s int
		failures  int
	}{
		{"429 header retry-after, no model -> key block", 429, hdrOf("Retry-After", "7"), `{}`, "", nil, 7, 0, "rate_limit", 1, 1},
		{"429 default 65 (RATE_LIMIT_COOLDOWN_SEC is dead)", 429, nil, `{}`, "", map[string]string{"RATE_LIMIT_COOLDOWN_SEC": "5"}, 65, 0, "rate_limit", 1, 1},
		{"429 with model -> model block, total_429s NOT counted", 429, hdrOf("Retry-After", "9"), `{}`, "m", nil, 0, 9, "", 0, 1},
		{"429 clamped to KEY_COOLDOWN_MAX_SEC 300", 429, hdrOf("Retry-After", "9999"), `{}`, "", nil, 300, 0, "rate_limit", 1, 1},
		{"429 clamped by env max", 429, hdrOf("Retry-After", "9999"), `{}`, "", map[string]string{"KEY_COOLDOWN_MAX_SEC": "20"}, 20, 0, "rate_limit", 1, 1},
		{"429 model-capacity marker is not cooled", 429, nil, capacity, "m", nil, 0, 0, "", 0, 0},
		{"401 -> 300 auth_or_quota", 401, hdrOf("Retry-After", "5"), `{}`, "m", nil, 300, 0, "auth_or_quota", 0, 1},
		{"402 -> AUTH_KEY_COOLDOWN_SEC env", 402, nil, `{}`, "", map[string]string{"AUTH_KEY_COOLDOWN_SEC": "40"}, 40, 0, "auth_or_quota", 0, 1},
		{"403 -> 300", 403, nil, `{"error":"banned"}`, "", nil, 300, 0, "auth_or_quota", 0, 1},
		{"403 anti-bot HTML is not cooled", 403, nil, htmlBlock, "", nil, 0, 0, "", 0, 0},
		{"402 anti-bot HTML is not cooled", 402, nil, htmlBlock, "", nil, 0, 0, "", 0, 0},
		{"403 model-scoped is not cooled", 403, nil, `{"error":{"message":"model is only available on paid tier"}}`, "m", nil, 0, 0, "", 0, 0},
		{"500 -> 15 transient key block, upstream Retry-After ignored", 500, hdrOf("Retry-After", "99"), `{}`, "", nil, 15, 0, "transient", 0, 1},
		{"503 with model -> model block 15", 503, nil, `{}`, "m", nil, 0, 15, "", 0, 1},
		{"408 -> TRANSIENT_KEY_COOLDOWN_SEC env", 408, nil, `{}`, "", map[string]string{"TRANSIENT_KEY_COOLDOWN_SEC": "11"}, 11, 0, "transient", 0, 1},
		{"409 -> transient", 409, nil, `{}`, "", nil, 15, 0, "transient", 0, 1},
		{"400 with rate-limit text does nothing", 400, nil, `{"error":{"message":"rate limit"}}`, "", nil, 0, 0, "", 0, 0},
		{"404 does nothing", 404, nil, `{}`, "m", nil, 0, 0, "", 0, 0},
		{"422 does nothing", 422, nil, `{}`, "", nil, 0, 0, "", 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newClk()
			p := newOR(c, tc.env, kA, kB)
			l := mustAcquireOR(t, p, AcquireReq{Model: tc.model})
			e := entryOf(&p.core, l.Key().Reveal())
			l.Fail(orFailure(tc.status, tc.hdr, tc.body, tc.model, c.Now()))
			l.Release()
			p.mu.Lock()
			defer p.mu.Unlock()
			if got := remainingKey(e, c.Now()); tc.wantKey == 0 && !e.hardBlockedUntil.IsZero() || tc.wantKey != 0 && got != tc.wantKey {
				t.Fatalf("whole-key block %d want %d", got, tc.wantKey)
			}
			if tc.wantModel == 0 && len(e.modelBlocks) != 0 {
				t.Fatalf("unexpected model block %v", e.modelBlocks)
			}
			if tc.wantModel != 0 && remainingModel(e, tc.model, c.Now()) != tc.wantModel {
				t.Fatalf("model block %d want %d", remainingModel(e, tc.model, c.Now()), tc.wantModel)
			}
			if e.blockReason != tc.reason || e.total429s != tc.total429s || e.totalFailures != tc.failures {
				t.Fatalf("reason=%q total_429s=%d failures=%d", e.blockReason, e.total429s, e.totalFailures)
			}
		})
	}

	t.Run("transport failure is always a whole-key block labelled with the reason, even when the request had a model", func(t *testing.T) {
		// main.py:1442,1449 call mark_failure(reason=...) WITHOUT model=.
		c := newClk()
		p := newOR(c, nil, kA, kB)
		l := mustAcquireOR(t, p, AcquireReq{Model: "m"})
		e := entryOf(&p.core, l.Key().Reveal())
		l.Fail(errclass.Transport(errclass.ProviderOpenRouter, "timeout", "m"))
		l.Release()
		if remainingKey(e, c.Now()) != 15 || e.blockReason != "timeout" || len(e.modelBlocks) != 0 || e.totalFailures != 1 {
			t.Fatalf("whole key 15 s 'timeout': %d %q %v", remainingKey(e, c.Now()), e.blockReason, e.modelBlocks)
		}
		l2 := mustAcquireOR(t, p, AcquireReq{})
		e2 := entryOf(&p.core, l2.Key().Reveal())
		l2.Fail(errclass.Transport(errclass.ProviderOpenRouter, strings.Repeat("x", 300), ""))
		l2.Release()
		if remainingKey(e2, c.Now()) != 15 || len(e2.blockReason) != 100 {
			t.Fatalf("whole key 15 s, reason clipped to 100 chars: %d %q", remainingKey(e2, c.Now()), e2.blockReason)
		}
	})

	t.Run("html 403 page without markers cools 300 s as auth (error envelope hides the html prefix)", func(t *testing.T) {
		c := newClk()
		p := newOR(c, nil, kA)
		l := mustAcquireOR(t, p, AcquireReq{Model: "m"})
		l.Fail(orFailure(403, nil, "<html>403 Forbidden</html>", "m", c.Now()))
		l.Release()
		e := entryOf(&p.core, kA)
		if remainingKey(e, c.Now()) != 300 || e.blockReason != "auth_or_quota" {
			t.Fatalf("auth cooldown 300 s: %d %q", remainingKey(e, c.Now()), e.blockReason)
		}
	})

	t.Run("no available key left clamps a transient cooldown to 1 s", func(t *testing.T) {
		c := newClk()
		p := newOR(c, map[string]string{"HARD_LIMIT_RPM": "1"}, kA) // after this acquire the only key is at its hard rpm
		l := mustAcquireOR(t, p, AcquireReq{})
		e := entryOf(&p.core, kA)
		l.Fail(orFailure(503, nil, `{}`, "", c.Now()))
		l.Release()
		if remainingKey(e, c.Now()) != 1 {
			t.Fatalf("clamped to 1 s, got %d", remainingKey(e, c.Now()))
		}
	})

	t.Run("blocks only lengthen", func(t *testing.T) {
		c := newClk()
		p := newOR(c, nil, kA)
		l := mustAcquireOR(t, p, AcquireReq{})
		e := entryOf(&p.core, kA)
		l.Fail(orFailure(429, hdrOf("Retry-After", "100"), `{}`, "", c.Now()))
		l.Fail(orFailure(429, hdrOf("Retry-After", "5"), `{}`, "", c.Now()))
		l.Release()
		if remainingKey(e, c.Now()) != 100 || e.totalFailures != 2 || e.total429s != 2 {
			t.Fatalf("block %d failures %d", remainingKey(e, c.Now()), e.totalFailures)
		}
	})

	t.Run("a cooled key is skipped, then restored when the block expires", func(t *testing.T) {
		c := newClk()
		p := newOR(c, nil, kA, kB)
		l := mustAcquireOR(t, p, AcquireReq{})
		first := l.Key().Reveal()
		l.Fail(orFailure(401, nil, `{}`, "", c.Now()))
		l.Release()
		for i := 0; i < 3; i++ {
			x := mustAcquireOR(t, p, AcquireReq{})
			if x.Key().Reveal() == first {
				t.Fatal("cooled key selected")
			}
			x.Release()
		}
		c.Advance(301 * time.Second)
		if p.AvailableKeys() != 2 {
			t.Fatal("block must expire")
		}
	})
}

func TestC_KEYPOOL_036_openrouter_block_semantics_and_stats(t *testing.T) {
	c := newClk()
	env := map[string]string{"OPENROUTER_SOFT_LIMIT_RPM": "11", "OPENROUTER_HARD_LIMIT_RPM": "22"}
	p := newOR(c, env, kA, kB)
	e := entryOf(&p.core, kA)
	e.block(10, "rate_limit", c.Now(), nil)
	e.block(3, "auth_or_quota", c.Now(), nil)
	if remainingKey(e, c.Now()) != 10 {
		t.Fatal("max(existing, new)")
	}
	if e.blockReason != "auth_or_quota" || e.totalFailures != 2 || e.total429s != 1 {
		t.Fatalf("reason=%q failures=%d 429s=%d", e.blockReason, e.totalFailures, e.total429s)
	}
	e.blockModel("", 10, c.Now(), nil) // no-op without a model
	if e.totalFailures != 2 || len(e.modelBlocks) != 0 {
		t.Fatal("block_model without model is a no-op")
	}
	e.blockModel("m", 5, c.Now(), nil)
	e.blockModel("m", 2, c.Now(), nil)
	if remainingModel(e, "m", c.Now()) != 5 || e.totalFailures != 4 || e.total429s != 1 {
		t.Fatal("block_model lengthens only and counts failures, not 429s")
	}
	// Predicates are side-effect free: nothing is swept by reading stats after expiry.
	c.Advance(30 * time.Second)
	if e.isHardBlocked(c.Now()) || e.isModelBlocked("m", c.Now()) {
		t.Fatal("blocks expired")
	}
	if len(e.modelBlocks) != 1 {
		t.Fatal("expiry is an explicit sweep at acquire, not a side effect of the predicates")
	}
	_ = p.Stats()
	if len(e.modelBlocks) != 1 || e.blockReason == "" {
		t.Fatal("stats() must not sweep")
	}
	l := mustAcquireOR(t, p, AcquireReq{})
	l.Release()
	if len(e.modelBlocks) != 0 || e.blockReason != "" || !e.hardBlockedUntil.IsZero() {
		t.Fatal("acquire sweeps expired blocks")
	}

	// stats() JSON shape: exact key set, numeric rendering, soft/hard per OpenRouter.
	e.block(30, "rate_limit", c.Now(), nil)
	e.blockModel("m/x", 20, c.Now(), nil)
	raw, err := json.Marshal(p.Stats())
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 2 {
		t.Fatalf("stats rows: %v %s", err, raw)
	}
	keys := sortedKeys(rows[0])
	wantKeys := "block_reason,current_rpm,effective_load,hard_blocked,hard_blocked_remaining_s,hard_rpm,in_flight,label,model_blocks,soft_rpm,total_429s,total_failures,total_requests"
	if strings.Join(keys, ",") != wantKeys {
		t.Fatalf("OpenRouter stats keys:\n got %s\nwant %s", strings.Join(keys, ","), wantKeys)
	}
	if string(rows[0]["soft_rpm"]) != "11" || string(rows[0]["hard_rpm"]) != "22" || string(rows[0]["block_reason"]) != `"rate_limit"` {
		t.Fatalf("row %v", rows[0])
	}
	if string(rows[0]["hard_blocked_remaining_s"]) != "30.0" || string(rows[0]["model_blocks"]) != `{"m/x":20.0}` || string(rows[0]["hard_blocked"]) != "true" {
		t.Fatalf("remaining/model_blocks: %s %s", rows[0]["hard_blocked_remaining_s"], rows[0]["model_blocks"])
	}
	if string(rows[1]["hard_blocked_remaining_s"]) != "0" || string(rows[1]["block_reason"]) != "null" || string(rows[1]["model_blocks"]) != "{}" {
		t.Fatalf("idle row %v", rows[1])
	}
	if strings.Contains(string(raw), kA) || strings.Contains(string(raw), kB) {
		t.Fatal("stats leaked key material")
	}
	// health_json: ok while at least one key is available, degraded otherwise; zero keys is degraded.
	h := p.Health()
	if h.Status != "ok" || h.TotalKeys != 2 || h.AvailableKeys != 1 {
		t.Fatalf("health %+v", h)
	}
	entryOf(&p.core, kB).block(30, "rate_limit", c.Now(), nil)
	if p.Health().Status != "degraded" {
		t.Fatal("degraded")
	}
	if z := newOR(c, nil).Health(); z.Status != "degraded" || z.TotalKeys != 0 || z.Keys == nil {
		t.Fatalf("zero keys: %+v", z)
	}

	// Nous stats shape ends at total_failures (no soft/hard).
	n := newNous(c, nil, kA)
	raw, _ = json.Marshal(n.Stats())
	var nrows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &nrows); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sortedKeys(nrows[0]), ","); got != "block_reason,current_rpm,effective_load,hard_blocked,hard_blocked_remaining_s,in_flight,label,model_blocks,total_429s,total_failures,total_requests" {
		t.Fatalf("Nous stats keys: %s", got)
	}
}

func sortedKeys(m map[string]json.RawMessage) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func nousFailure(status int, h http.Header, body, model string, now time.Time) errclass.Failure {
	return errclass.Classify(errclass.ProviderNous, status, h, []byte(body), model, now)
}

func TestC_KEYPOOL_040_nous_cooldown_by_class(t *testing.T) {
	const capacity = `{"error":{"message":"No deployments available for selected model"}}`
	cases := []struct {
		name      string
		status    int
		hdr       http.Header
		body      string
		model     string
		env       map[string]string
		wantKey   int
		wantModel int
		reason    string
		total429s int
		failures  int
	}{
		{"429 header -> whole key", 429, hdrOf("Retry-After", "7"), `{"error":"x"}`, "", nil, 7, 0, "rate_limit", 1, 1},
		{"429 default 65 and env fallbacks unused", 429, nil, `{}`, "", map[string]string{"RATE_LIMIT_COOLDOWN_SEC": "3"}, 65, 0, "rate_limit", 1, 1},
		{"429 body retry_after_seconds", 429, nil, `{"error":{"retry_after_seconds":12}}`, "", nil, 12, 0, "rate_limit", 1, 1},
		{"429 clamps at 300", 429, hdrOf("Retry-After", "86400"), `{}`, "", nil, 300, 0, "rate_limit", 1, 1},
		{"401 -> 65 not 300", 401, nil, `{}`, "m", nil, 65, 0, "auth_or_quota", 0, 1},
		{"402 -> 65", 402, nil, `{}`, "", map[string]string{"AUTH_KEY_COOLDOWN_SEC": "300"}, 65, 0, "auth_or_quota", 0, 1},
		{"403 -> header", 403, hdrOf("Retry-After", "20"), `{"error":"forbidden"}`, "", nil, 20, 0, "auth_or_quota", 0, 1},
		{"403 anti-bot is not cooled", 403, nil, "<html>cf-ray</html>", "", nil, 0, 0, "", 0, 0},
		{"5xx with a model -> model block", 503, nil, `{}`, "m", nil, 0, 65, "", 0, 1},
		{"5xx without a model -> whole key", 502, nil, `{}`, "", nil, 65, 0, "transient", 0, 1},
		{"408 -> whole key even with a model", 408, nil, `{}`, "m", nil, 65, 0, "transient", 0, 1},
		{"409 is not retriable -> nothing", 409, nil, `{}`, "", nil, 0, 0, "", 0, 0},
		{"429 model capacity -> key+model only, default 15", 429, nil, capacity, "m", nil, 0, 15, "", 0, 1},
		{"429 model capacity honours Retry-After", 429, hdrOf("Retry-After", "30"), capacity, "m", nil, 0, 30, "", 0, 1},
		{"429 model capacity without a model -> nothing", 429, nil, capacity, "", nil, 0, 0, "", 0, 0},
		{"400/422 not retriable", 400, nil, `{}`, "m", nil, 0, 0, "", 0, 0},
		{"404 not retriable", 404, nil, `{}`, "m", nil, 0, 0, "", 0, 0},
		{"404 not found for account is retriable but never cooled", 404, nil, `{"error":"not found for account"}`, "m", nil, 0, 0, "", 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newClk()
			p := newNous(c, tc.env, kA, kB)
			l := mustAcquireOR(t, p, AcquireReq{Model: tc.model})
			e := entryOf(&p.core, l.Key().Reveal())
			l.Fail(nousFailure(tc.status, tc.hdr, tc.body, tc.model, c.Now()))
			l.Release()
			p.mu.Lock()
			defer p.mu.Unlock()
			if got := remainingKey(e, c.Now()); tc.wantKey == 0 && !e.hardBlockedUntil.IsZero() || tc.wantKey != 0 && got != tc.wantKey {
				t.Fatalf("whole-key block %d want %d", got, tc.wantKey)
			}
			if tc.wantModel == 0 && len(e.modelBlocks) != 0 {
				t.Fatalf("unexpected model block %v", e.modelBlocks)
			}
			if tc.wantModel != 0 && remainingModel(e, tc.model, c.Now()) != tc.wantModel {
				t.Fatalf("model block %d want %d", remainingModel(e, tc.model, c.Now()), tc.wantModel)
			}
			if e.blockReason != tc.reason || e.total429s != tc.total429s || e.totalFailures != tc.failures {
				t.Fatalf("reason=%q total_429s=%d failures=%d", e.blockReason, e.total429s, e.totalFailures)
			}
		})
	}
	t.Run("timeouts and connection errors cool a Nous key like the synthetic 502 post_nous returns", func(t *testing.T) {
		// post_nous maps every transport error to 502 upstream_connection_error;
		// post_nous_with_retries then calls mark_failure(entry, 502, 65, model_id=...).
		// (The matrix text "no cooldown on the main path" is contradicted by the source.)
		c := newClk()
		p := newNous(c, nil, kA, kB)
		l := mustAcquireOR(t, p, AcquireReq{Model: "m"})
		e := entryOf(&p.core, l.Key().Reveal())
		l.Fail(errclass.Transport(errclass.ProviderNous, "timeout", "m"))
		l.Release()
		if !e.hardBlockedUntil.IsZero() || remainingModel(e, "m", c.Now()) != 65 || e.totalFailures != 1 {
			t.Fatalf("model_transient 65 s: hard=%v model=%d failures=%d", e.hardBlockedUntil, remainingModel(e, "m", c.Now()), e.totalFailures)
		}
		l2 := mustAcquireOR(t, p, AcquireReq{})
		e2 := entryOf(&p.core, l2.Key().Reveal())
		l2.Fail(errclass.Transport(errclass.ProviderNous, "connection refused", ""))
		l2.Release()
		if remainingKey(e2, c.Now()) != 65 || e2.blockReason != "transient" || len(e2.modelBlocks) != 0 {
			t.Fatalf("whole key transient 65 s: %d %q", remainingKey(e2, c.Now()), e2.blockReason)
		}
	})
	t.Run("a model-blocked key serves other models and is skipped for the blocked one", func(t *testing.T) {
		c := newClk()
		p := newNous(c, nil, kA)
		l := mustAcquireOR(t, p, AcquireReq{Model: "m"})
		l.Fail(nousFailure(503, nil, `{}`, "m", c.Now()))
		l.Release()
		if _, err := p.Acquire(context.Background(), AcquireReq{Model: "m"}); !errors.Is(err, ErrNoKey) {
			t.Fatal("blocked for m")
		}
		o := mustAcquireOR(t, p, AcquireReq{Model: "other"})
		o.Release()
	})
}
