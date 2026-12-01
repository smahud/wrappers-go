// Parity: nvidia-python/src/key_pool.py:438-670 | KEYPOOL-006, KEYPOOL-007, KEYPOOL-008, KEYPOOL-009, KEYPOOL-010, KEYPOOL-011, AUTH-039
package keypool

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

func noKeyReason(t *testing.T, err error) string {
	t.Helper()
	var nk *NoKeyError
	if !errors.As(err, &nk) || !errors.Is(err, ErrNoKey) {
		t.Fatalf("want *NoKeyError, got %v", err)
	}
	return nk.Reason
}

// assertClean checks the "no leaked ticket, lock released, nothing reserved" postcondition.
func assertClean(t *testing.T, p *NvidiaPool) {
	t.Helper()
	if n := p.waitingLen(); n != 0 {
		t.Fatalf("ghost ticket: %d waiting", n)
	}
	if !lockFree(&p.core) {
		t.Fatal("pool lock still held")
	}
	if p.InFlight() != 0 {
		t.Fatalf("in_flight %d", p.InFlight())
	}
}

func TestC_KEYPOOL_006_nvidia_acquire_guards(t *testing.T) {
	c := newClk()
	ctx := context.Background()

	// Empty pool: guard (a) is skipped and (e) returns None immediately.
	empty := newNvidia(t, c, nil, nil)
	_, _, err := empty.Acquire(ctx, AcquireReq{})
	if r := noKeyReason(t, err); r != ReasonNoEligible {
		t.Fatalf("empty pool: %s", r)
	}
	assertClean(t, empty)

	p := newNvidia(t, c, nil, nil, kA, kB)
	// (a) every key excluded (by api_key).
	_, _, err = p.Acquire(ctx, AcquireReq{Exclude: exclude(kA, kB)})
	if r := noKeyReason(t, err); r != ReasonAllExcluded {
		t.Fatalf("(a): %s", r)
	}
	// (c) abort signal already set.
	ch := make(chan struct{})
	close(ch)
	_, _, err = p.Acquire(ctx, AcquireReq{Abort: ch})
	if r := noKeyReason(t, err); r != ReasonAborted {
		t.Fatalf("(c): %s", r)
	}
	// (e) no eligible key: hard-blocked / model-blocked / partially excluded + blocked.
	p.mu.Lock()
	p.keys[0].hardBlockedUntil = c.Now().Add(time.Minute)
	p.keys[1].modelBlocks["m"] = c.Now().Add(time.Minute)
	p.mu.Unlock()
	start := c.sleepCount()
	_, _, err = p.Acquire(ctx, AcquireReq{Model: "m"})
	if r := noKeyReason(t, err); r != ReasonNoEligible {
		t.Fatalf("(e): %s", r)
	}
	_, _, err = p.Acquire(ctx, AcquireReq{Model: "m", Exclude: exclude(kB)})
	if r := noKeyReason(t, err); r != ReasonNoEligible {
		t.Fatalf("(e) attempted: %s", r)
	}
	if c.sleepCount() != start {
		t.Fatal("guards return quickly without sleeping")
	}
	// A different model is still served by the model-blocked key.
	l, _ := mustAcquireNv(t, p, AcquireReq{Model: "other"})
	if l.Key().Reveal() != kB {
		t.Fatal("model block is per model")
	}
	l.Release()
	assertClean(t, p)

	// (f) every eligible key saturated for the model.
	q := newNvidia(t, c, nil, nil, kA)
	q.mu.Lock()
	q.keyModelLim["key1/m"] = 2
	q.recordModel("m", "key1", c.Now())
	q.mu.Unlock()
	_, _, err = q.Acquire(ctx, AcquireReq{Model: "m"})
	if r := noKeyReason(t, err); r != ReasonModelSaturated {
		t.Fatalf("(f): %s", r)
	}
	if l, _ := mustAcquireNv(t, q, AcquireReq{Model: "other"}); l == nil {
		t.Fatal("other model unaffected")
	} else {
		l.Release()
	}
	assertClean(t, q)

	// (d) queue backpressure at first admission.
	d := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.MaxQueueSize = 0 }, kA)
	_, _, err = d.Acquire(ctx, AcquireReq{})
	if r := noKeyReason(t, err); r != ReasonQueueFull {
		t.Fatalf("(d): %s", r)
	}
	assertClean(t, d)

	// (g) pacing_max_wait elapsed.
	g := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.PacingMaxWait, s.QueueLimit = 2, 40, 12, 0 }, kA)
	for i := 0; i < 3; i++ { // reach rpm 3 >= soft so the key stops being ready
		l, _ := mustAcquireNv(t, g, AcquireReq{})
		l.Release()
	}
	t0 := c.Now()
	_, _, err = g.Acquire(ctx, AcquireReq{})
	if r := noKeyReason(t, err); r != ReasonMaxWait {
		t.Fatalf("(g): %s", r)
	}
	if el := c.Now().Sub(t0); el < 12*time.Second || el > 13*time.Second {
		t.Fatalf("waited %v", el)
	}
	assertClean(t, g)

	// Success returns waitedMs = round(waited*1000); exclusion partially applied.
	s := newNvidia(t, c, nil, nil, kA, kB)
	l2, w := mustAcquireNv(t, s, AcquireReq{Exclude: exclude(kA)})
	if l2.Key().Reveal() != kB || w != 0 {
		t.Fatalf("pick: %s waited %d", l2.Label(), w)
	}
	l2.Release()
}

func TestC_AUTH_039_load_shedding(t *testing.T) {
	ctx := context.Background()
	c := newClk()
	// Default OFF (cap irrelevant): never sheds.
	off := newNvidia(t, c, map[string]string{"INFLIGHT_SOFT_CAP": "1"}, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 1000, 2000, 0 }, kA)
	var held []*Lease
	for i := 0; i < 3; i++ {
		l, _ := mustAcquireNv(t, off, AcquireReq{})
		held = append(held, l)
	}
	// Opt in: truthy values 1/true/yes/on (case-insensitive); NOT "y".
	for _, v := range []string{"1", "true", "TRUE", "yes", "On"} {
		p := newNvidia(t, c, map[string]string{"LOAD_SHEDDING_ENABLED": v, "INFLIGHT_SOFT_CAP": "2"}, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 1000, 2000, 0 }, kA, kB)
		l1, _ := mustAcquireNv(t, p, AcquireReq{})
		l2, _ := mustAcquireNv(t, p, AcquireReq{})
		_, _, err := p.Acquire(ctx, AcquireReq{})
		if r := noKeyReason(t, err); r != ReasonLoadShed {
			t.Fatalf("%s: %s", v, r)
		}
		l1.Release()
		if l3, _, err := p.Acquire(ctx, AcquireReq{}); err != nil {
			t.Fatalf("after a release the pool admits again: %v", err)
		} else {
			l3.Release()
		}
		l2.Release()
	}
	y := newNvidia(t, c, map[string]string{"LOAD_SHEDDING_ENABLED": "y", "INFLIGHT_SOFT_CAP": "1"}, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 1000, 2000, 0 }, kA)
	a, _ := mustAcquireNv(t, y, AcquireReq{})
	b, _ := mustAcquireNv(t, y, AcquireReq{})
	a.Release()
	b.Release()
	// Default cap is 500 and the env is re-read per acquire call.
	env := map[string]string{"LOAD_SHEDDING_ENABLED": "true"}
	dyn := newNvidia(t, c, env, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 100000, 200000, 0 }, kA)
	l, _ := mustAcquireNv(t, dyn, AcquireReq{})
	env["INFLIGHT_SOFT_CAP"] = "1"
	if _, _, err := dyn.Acquire(ctx, AcquireReq{}); !errors.Is(err, ErrNoKey) {
		t.Fatalf("env re-read per call: %v", err)
	}
	delete(env, "INFLIGHT_SOFT_CAP")
	l.Release()

	// OpenRouter pool sheds the same way (then the caller answers 429); Nous never sheds.
	or := newOR(c, map[string]string{"LOAD_SHEDDING_ENABLED": "yes", "INFLIGHT_SOFT_CAP": "2"}, kA, kB)
	o1 := mustAcquireOR(t, or, AcquireReq{})
	o2 := mustAcquireOR(t, or, AcquireReq{})
	if _, err := or.Acquire(ctx, AcquireReq{}); noKeyReason(t, err) != ReasonLoadShed {
		t.Fatal("openrouter sheds")
	}
	o1.Release()
	o2.Release()
	ns := newNous(c, map[string]string{"LOAD_SHEDDING_ENABLED": "true", "INFLIGHT_SOFT_CAP": "1"}, kA, kB)
	n1 := mustAcquireOR(t, ns, AcquireReq{})
	n2 := mustAcquireOR(t, ns, AcquireReq{})
	n1.Release()
	n2.Release()
	// NVIDIA queue backpressure: waiting queue >= MAX_QUEUE_SIZE returns None immediately.
	bp := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.MaxQueueSize = 1 }, kA)
	bp.mu.Lock()
	bp.waiting[99] = "m"
	bp.mu.Unlock()
	if _, _, err := bp.Acquire(ctx, AcquireReq{}); noKeyReason(t, err) != ReasonQueueFull {
		t.Fatal("queue backpressure")
	}
	for _, h := range held {
		h.Release()
	}
}

func TestC_KEYPOOL_007_eligibility_no_waiting_on_blocked_keys(t *testing.T) {
	c := newClk()
	p := newNvidia(t, c, nil, nil, kA, kB)
	// A key-scope 429 hard-blocks A; a model-scope 429 blocks (B, m).
	l1, _ := mustAcquireNv(t, p, AcquireReq{Exclude: exclude(kB)})
	l2, _ := mustAcquireNv(t, p, AcquireReq{Exclude: exclude(kA)})
	p.Register429(l1, "m", 30, "your key rate limit")
	p.Register429(l2, "m", 5, "model rate limit exceeded")
	l1.Release()
	l2.Release()
	before := c.sleepCount()
	if _, _, err := p.Acquire(context.Background(), AcquireReq{Model: "m"}); noKeyReason(t, err) != ReasonNoEligible {
		t.Fatal("blocked keys return None immediately")
	}
	if c.sleepCount() != before {
		t.Fatal("never waits on blocked keys")
	}
	// Another model is served by B (only A is hard-blocked).
	l, _ := mustAcquireNv(t, p, AcquireReq{Model: "other"})
	if l.Key().Reveal() != kB {
		t.Fatal("B serves other models")
	}
	l.Release()
	// Predicates are side-effect free; expiry is an explicit sweep under the lock.
	p.mu.Lock()
	eB := p.keys[1]
	if len(eB.modelBlocks) != 1 {
		p.mu.Unlock()
		t.Fatal("model block recorded")
	}
	c.Advance(6 * time.Second)
	if eB.isModelBlocked("m", c.Now()) || len(eB.modelBlocks) != 1 {
		p.mu.Unlock()
		t.Fatal("predicate must not sweep")
	}
	p.mu.Unlock()
	l3, _ := mustAcquireNv(t, p, AcquireReq{Model: "m"}) // sweep happens in acquire; B (model block 5s) is free again
	if l3.Key().Reveal() != kB {
		t.Fatal("expired model block")
	}
	p.mu.Lock()
	n := len(eB.modelBlocks)
	p.mu.Unlock()
	if n != 0 {
		t.Fatal("sweep cleared the expired model block")
	}
	l3.Release()
	// The key-scope block lasts min(30,30)=30 s: A is still blocked at +6 s and eligible after +30 s.
	if _, _, err := p.Acquire(context.Background(), AcquireReq{Exclude: exclude(kB)}); noKeyReason(t, err) != ReasonNoEligible {
		t.Fatal("A is still hard-blocked")
	}
	c.Advance(30 * time.Second)
	l4, _ := mustAcquireNv(t, p, AcquireReq{Exclude: exclude(kB)})
	l4.Release()
	assertClean(t, p)
}

func TestC_KEYPOOL_008_learned_saturation_shed_and_prune(t *testing.T) {
	c := newClk()
	p := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 1000, 2000, 0 }, kA, kB)
	const model = "meta/llama-3.1-8b-instruct"
	// Learned only on a model-scope 429: min(existing, max(1, observed_rpm)).
	for i := 0; i < 3; i++ {
		l, _ := mustAcquireNv(t, p, AcquireReq{Model: model})
		l.Release()
	}
	l, _ := mustAcquireNv(t, p, AcquireReq{Model: model, Exclude: exclude(kB)})
	p.mu.Lock()
	p.noteModel429(model, 0, "key1")
	p.mu.Unlock()
	mlim, kmlim := p.LearnedLimits()
	if mlim[model] != 1 || kmlim["key1/"+model] != 1 {
		t.Fatalf("learned limits (floor 1): %v %v", mlim, kmlim)
	}
	p.mu.Lock()
	p.noteModel429(model, 7, "key1") // min(existing, observed) keeps 1
	p.mu.Unlock()
	if _, k := p.LearnedLimits(); k["key1/"+model] != 1 {
		t.Fatal("min keeps the smaller")
	}
	l.Release()
	// key1 is saturated (limit 1 -> threshold max(1,int(0.9))=1, key-model rpm >= 1); key2 still serves.
	l2, _ := mustAcquireNv(t, p, AcquireReq{Model: model})
	if l2.Key().Reveal() != kB {
		t.Fatalf("saturated key is removed from the ready list: %s", l2.Label())
	}
	// Saturate key2 too: all eligible keys saturated returns None at once.
	p.mu.Lock()
	p.keyModelLim["key2/"+model] = 1
	p.mu.Unlock()
	l2.Release()
	if _, _, err := p.Acquire(context.Background(), AcquireReq{Model: model}); noKeyReason(t, err) != ReasonModelSaturated {
		t.Fatal("all saturated sheds immediately")
	}
	// Prune splits on the FIRST '/' only (model ids contain '/'): no panic, limits with no traffic drop.
	c.Advance(30 * time.Second)
	p.PruneStaleEntries()
	if _, k := p.LearnedLimits(); k["key1/"+model] != 1 {
		t.Fatal("limit with recent traffic survives pruning")
	}
	c.Advance(90 * time.Second)
	p.PruneStaleEntries()
	m2, k2 := p.LearnedLimits()
	if len(m2) != 0 || len(k2) != 0 {
		t.Fatalf("limits with no traffic are dropped: %v %v", m2, k2)
	}
	// Threshold arithmetic: int(limit*0.9), minimum 1.
	q := newNvidia(t, c, nil, nil, kA)
	q.mu.Lock()
	q.keyModelLim["key1/m"] = 10
	for i := 0; i < 8; i++ {
		q.recordModel("m", "key1", c.Now())
	}
	if q.keyModelSaturated("key1", "m", c.Now()) {
		t.Fatal("8 < int(10*0.9)=9")
	}
	q.recordModel("m", "key1", c.Now())
	if !q.keyModelSaturated("key1", "m", c.Now()) {
		t.Fatal("9 >= 9")
	}
	q.mu.Unlock()
}

func TestC_KEYPOOL_009_pacing_soft_limit_admit_interval_fifo(t *testing.T) {
	ctx := context.Background()
	// Idle keys (rpm < 3) are never paced, even with a tiny soft limit.
	{
		c := newClk()
		p := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 1, 2, 4 }, kA)
		for i := 0; i < 3; i++ {
			l, w := mustAcquireNv(t, p, AcquireReq{})
			if w != 0 {
				t.Fatalf("idle admit waited %d", w)
			}
			l.Release()
		}
		if c.sleepCount() != 0 {
			t.Fatal("idle keys do not sleep")
		}
	}
	// Near-cap keys (rpm >= 3 and >= int(soft*0.8)) are gated by the admit interval 1/QUEUE_LIMIT.
	{
		c := newClk()
		p := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 10, 40, 4 }, kA)
		for i := 0; i < 7; i++ { // rpm 7 < 8 = int(10*0.8): not near cap, no gating
			l, w := mustAcquireNv(t, p, AcquireReq{})
			if w != 0 {
				t.Fatalf("below 80%%: waited %d at %d", w, i)
			}
			l.Release()
		}
		l, w := mustAcquireNv(t, p, AcquireReq{}) // rpm 7 -> 8 admitted (7 < 8)
		l.Release()
		if w != 0 {
			t.Fatalf("waited %d", w)
		}
		// Now rpm 8 >= int(10*0.8) and last_admit == now: admission waits 0.25 s.
		l, w = mustAcquireNv(t, p, AcquireReq{})
		l.Release()
		if w != 250 {
			t.Fatalf("near-cap admit interval 1/QUEUE_LIMIT = 250 ms, waited %d", w)
		}
		if len(c.sleeps) != 1 || c.sleeps[0] != 250*time.Millisecond {
			t.Fatalf("sleeps %v", c.sleeps)
		}
	}
	// Over the soft limit the request is QUEUED (not rejected) until rpm falls below it.
	{
		c := newClk()
		p := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 5, 40, 0 }, kA)
		for i := 0; i < 5; i++ {
			l, _ := mustAcquireNv(t, p, AcquireReq{})
			l.Release()
		}
		l, w, err := p.Acquire(ctx, AcquireReq{})
		if err != nil {
			t.Fatalf("queued, not rejected: %v", err)
		}
		l.Release()
		if w < 55000 || w > 70000 {
			t.Fatalf("expected to wait for the 60 s window to slide: %d ms", w)
		}
		assertClean(t, p)
	}
	// Effective limits: detected limit lowers the hard limit; soft = max(1, min(soft, hard-1)).
	{
		p := newNvidia(t, newClk(), nil, nil, kA)
		e := p.keys[0]
		if p.effHard(e) != 40 || p.effSoft(e) != 30 {
			t.Fatal("defaults 40/30")
		}
		e.detectedLimit = 10
		if p.effHard(e) != 10 || p.effSoft(e) != 9 {
			t.Fatalf("detected 10: %d/%d", p.effHard(e), p.effSoft(e))
		}
		e.detectedLimit = 1
		if p.effHard(e) != 1 || p.effSoft(e) != 1 {
			t.Fatalf("detected 1: %d/%d", p.effHard(e), p.effSoft(e))
		}
		e.detectedLimit = 99 // larger than configured: ignored
		if p.effHard(e) != 40 {
			t.Fatal("detected above configured is ignored")
		}
		p.set.HardLimit = 0
		p.set.SoftLimit = 0
		e.detectedLimit = 0
		if p.effHard(e) != 40 || p.effSoft(e) != 30 {
			t.Fatal("zero means default")
		}
	}
	// FIFO rank: only the oldest ticket of the same model is admitted per ready key.
	{
		c := newClk()
		p := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 1000, 2000, 4 }, kA)
		p.mu.Lock()
		p.waiting[0], p.waiting[1] = "m", "m"
		p.mu.Unlock()
		ticket := 1
		sleep, lease, reason := p.admitOnce(AcquireReq{Model: "m"}, "m", c.Now(), &ticket)
		if lease != nil || reason != "" || sleep <= 0 {
			t.Fatalf("rank 1 with 1 ready key must wait: lease=%v reason=%q", lease, reason)
		}
		ticket = 0
		_, lease, _ = p.admitOnce(AcquireReq{Model: "m"}, "m", c.Now(), &ticket)
		if lease == nil {
			t.Fatal("rank 0 is admitted")
		}
		lease.Release()
		// Tickets of another model do not count; an empty model always has rank 0 (the True==str quirk).
		p.mu.Lock()
		p.waiting = map[int]string{0: "other", 1: ""}
		p.mu.Unlock()
		ticket = 2
		p.mu.Lock()
		p.waiting[2] = "m"
		p.mu.Unlock()
		_, lease, _ = p.admitOnce(AcquireReq{Model: "m"}, "m", c.Now(), &ticket)
		if lease == nil {
			t.Fatal("other-model tickets are not ahead")
		}
		lease.Release()
		p.mu.Lock()
		p.waiting = map[int]string{0: "", 1: "", 2: ""}
		p.mu.Unlock()
		ticket = 2
		_, lease, _ = p.admitOnce(AcquireReq{}, "", c.Now(), &ticket)
		if lease == nil {
			t.Fatal("empty model rank is always 0")
		}
		lease.Release()
	}
}

func TestC_KEYPOOL_010_wait_schedule_max_wait_and_abort(t *testing.T) {
	// Sleep is clamped to [0.02, 5.0] s and min(wait, max-elapsed+0.01).
	{
		c := newClk()
		p := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 1000, 2000, 4 }, kA)
		p.mu.Lock()
		e := p.keys[0]
		for i := 0; i < 900; i++ { // rpm 900 >= int(30*0.8)? soft here is 1000 -> near cap at 800
			e.ts = append(e.ts, c.Now())
		}
		e.lastAdmit = c.Now().Add(-240 * time.Millisecond) // admit wait 0.25-0.24 = 0.01 -> clamped to 0.02
		p.mu.Unlock()
		l, _ := mustAcquireNv(t, p, AcquireReq{})
		l.Release()
		if len(c.sleeps) == 0 || c.sleeps[0] != 20*time.Millisecond {
			t.Fatalf("lower clamp 20 ms: %v", c.sleeps)
		}
	}
	{
		c := newClk()
		p := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit, s.PacingMaxWait = 2, 40, 0, 120 }, kA)
		for i := 0; i < 3; i++ {
			l, _ := mustAcquireNv(t, p, AcquireReq{})
			l.Release()
		}
		l, _ := mustAcquireNv(t, p, AcquireReq{})
		l.Release()
		if c.sleeps[0] != 5*time.Second {
			t.Fatalf("upper clamp 5 s: %v", c.sleeps[0])
		}
	}
	{
		// max wait: final sleep is min(wait, max-elapsed+0.01).
		c := newClk()
		p := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit, s.PacingMaxWait = 2, 40, 0, 7 }, kA)
		for i := 0; i < 3; i++ {
			l, _ := mustAcquireNv(t, p, AcquireReq{})
			l.Release()
		}
		_, _, err := p.Acquire(context.Background(), AcquireReq{})
		if noKeyReason(t, err) != ReasonMaxWait {
			t.Fatal("max wait")
		}
		if len(c.sleeps) != 2 || c.sleeps[0] != 5*time.Second || c.sleeps[1] != 2010*time.Millisecond {
			t.Fatalf("sleep schedule %v", c.sleeps)
		}
		assertClean(t, p)
	}
	// Cancellation while sleeping leaves no ticket and no held lock (real timer, real sleep).
	{
		c := newClk()
		cfg := Config{Now: c.Now} // real sleeper
		set := DefaultNvidiaSettings()
		set.SoftLimit, set.QueueLimit = 2, 0
		p := NewNvidia(cfg, set, Keys(kA), nil)
		for i := 0; i < 3; i++ {
			l, _, _ := p.Acquire(context.Background(), AcquireReq{})
			l.Release()
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { _, _, err := p.Acquire(ctx, AcquireReq{}); done <- err }()
		deadline := time.Now().Add(2 * time.Second)
		for p.waitingLen() == 0 {
			if time.Now().After(deadline) {
				t.Fatal("waiter never queued")
			}
			time.Sleep(time.Millisecond)
		}
		if !lockFree(&p.core) {
			t.Fatal("lock must be released before sleeping")
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled wait: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("cancelled waiter did not return")
		}
		assertClean(t, p)
		// wait_for 0.2 s: a context that expires while sleeping returns promptly with no ticket.
		ctx2, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel2()
		t0 := time.Now()
		_, _, err := p.Acquire(ctx2, AcquireReq{})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(t0) > 2*time.Second {
			t.Fatalf("deadline: %v after %v", err, time.Since(t0))
		}
		assertClean(t, p)
		// An abort signal fired while waiting returns None and removes the ticket.
		abort := make(chan struct{})
		res := make(chan error, 1)
		go func() { _, _, err := p.Acquire(context.Background(), AcquireReq{Abort: abort}); res <- err }()
		for p.waitingLen() == 0 {
			time.Sleep(time.Millisecond)
		}
		close(abort)
		select {
		case err := <-res:
			if noKeyReason(t, err) != ReasonAborted {
				t.Fatal("abort reason")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("abort did not wake the waiter")
		}
		assertClean(t, p)
	}
	// 200 racing waiters cancelled at random points leave nothing behind.
	{
		c := newClk()
		p := NewNvidia(Config{Now: c.Now}, func() NvidiaSettings {
			s := DefaultNvidiaSettings()
			s.SoftLimit, s.QueueLimit = 2, 0
			return s
		}(), Keys(kA, kB), nil)
		for i := 0; i < 6; i++ { // 3 each: both keys are now at rpm 3 >= soft 2
			l, _, _ := p.Acquire(context.Background(), AcquireReq{})
			l.Release()
		}
		var wg sync.WaitGroup
		for i := 0; i < 200; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i%7)*time.Millisecond)
				defer cancel()
				if l, _, err := p.Acquire(ctx, AcquireReq{}); err == nil {
					l.Release()
				}
			}(i)
		}
		wg.Wait()
		assertClean(t, p)
	}
}

func TestC_KEYPOOL_011_least_load_round_robin_tie_break(t *testing.T) {
	c := newClk()
	// Pure rotation among equal-load keys when each request completes before the next.
	p := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 1000, 2000, 0 }, kA, kB, kC, kD, kE)
	var seq []string
	for i := 0; i < 6; i++ {
		l, _ := mustAcquireNv(t, p, AcquireReq{})
		seq = append(seq, l.Label())
		l.Release()
	}
	// The single-candidate early return does not advance the rr index (5th pick), so the 6th pick is key5 again.
	want := []string{"key1", "key2", "key3", "key4", "key5", "key5"}
	for i := range want {
		if seq[i] != want[i] {
			t.Fatalf("rotation %v want %v", seq, want)
		}
	}
	// Index arithmetic: candidates sorted by (idx - rr) mod n; rr = (chosen+1) mod n.
	p.mu.Lock()
	now := c.Now()
	for _, e := range p.keys {
		e.ts, e.inFlight = nil, 0
	}
	p.rr = 3
	got := p.pickKey(p.keys, now)
	if got != p.keys[3] || p.rr != 4 {
		t.Fatalf("rr=3 picks index 3: %s rr=%d", got.label, p.rr)
	}
	got = p.pickKey([]*entry{p.keys[0], p.keys[1]}, now) // distance (0-4+5)%5=1, (1-4+5)%5=2
	if got != p.keys[0] || p.rr != 1 {
		t.Fatalf("subset: %s rr=%d", got.label, p.rr)
	}
	p.rr = 9 // out-of-range rr (after a shrink) uses a non-negative modulus
	got = p.pickKey(p.keys, now)
	if got != p.keys[4] || p.rr != 0 {
		t.Fatalf("out-of-range rr: %s rr=%d", got.label, p.rr)
	}
	// A lower-load key wins regardless of rr.
	p.keys[2].inFlight = 0
	for i, e := range p.keys {
		if i != 2 {
			e.inFlight = 1
		}
	}
	p.rr = 0
	// A single least-load candidate returns early and leaves the round-robin index alone.
	if got = p.pickKey(p.keys, now); got != p.keys[2] || p.rr != 0 {
		t.Fatalf("least load: %s rr=%d", got.label, p.rr)
	}
	p.mu.Unlock()

	// Admission bookkeeping: record(), in_flight, last_admit, per-model windows.
	q := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 1000, 2000, 0 }, kA)
	l, _ := mustAcquireNv(t, q, AcquireReq{Model: "m"})
	e := entryOf(&q.core, kA)
	q.mu.Lock()
	ok := e.totalRequests == 1 && e.inFlight == 1 && e.lastAdmit.Equal(c.Now()) && e.lastUsed.Equal(c.Now()) &&
		len(e.ts) == 1 && len(q.modelTS["m"]) == 1 && len(q.modelTSByKey["key1/m"]) == 1 && len(q.waiting) == 0
	q.mu.Unlock()
	if !ok {
		t.Fatal("admission bookkeeping")
	}
	l.Release()

	// 100 concurrent acquire+release on 5 keys: in_flight 0, sum(total_requests)==N, >=2 keys used.
	r := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 100000, 200000, 0 }, kA, kB, kC, kD, kE)
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, _, err := r.Acquire(context.Background(), AcquireReq{})
			if err == nil {
				l.Release()
			}
		}()
	}
	wg.Wait()
	total, used := 0, 0
	for _, k := range []string{kA, kB, kC, kD, kE} {
		n := entryOf(&r.core, k).totalRequests
		total += n
		if n > 0 {
			used++
		}
	}
	if total != 100 || used < 2 || r.InFlight() != 0 {
		t.Fatalf("total=%d used=%d inflight=%d", total, used, r.InFlight())
	}
	_ = errclass.ProviderNvidia
}
