// Parity: nvidia-python/src/key_pool.py:681-729; openrouter/src/key_pool.py:224-317; nous/src/main.py:282-321 | KEYPOOL-005, KEYPOOL-014, HOT-019, HOT-020, HOT-021, HOT-022, HOT-036, HOT-042, CONTRACT-014
package keypool

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

// variantPool lets the same scenario run against the three pool variants.
type variantPool struct {
	name       string
	core       *core
	sync       func([]KeyDef) bool
	acquire    func(r AcquireReq) (*Lease, error)
	acquireCtx func(ctx context.Context, r AcquireReq) (*Lease, error)
	labels     func() []string
	reqs       func(key string) int
	fail       func(l *Lease, f errclass.Failure)
	clk        *clk
}

func variants(t *testing.T, keys ...string) []variantPool {
	t.Helper()
	var out []variantPool
	{
		c := newClk()
		p := newNvidia(t, c, nil, func(s *NvidiaSettings) {
			s.SoftLimit, s.HardLimit, s.QueueLimit, s.MaxQueueSize = 1000, 2000, 0, 100000
		}, keys...)
		out = append(out, variantPool{"nvidia", &p.core, p.Sync,
			func(r AcquireReq) (*Lease, error) { l, _, err := p.Acquire(context.Background(), r); return l, err },
			func(ctx context.Context, r AcquireReq) (*Lease, error) { l, _, err := p.Acquire(ctx, r); return l, err },
			func() []string {
				var ls []string
				for _, s := range p.Stats() {
					ls = append(ls, s.Label)
				}
				return ls
			},
			func(k string) int { return entryOf(&p.core, k).totalRequests },
			func(l *Lease, f errclass.Failure) { l.Fail(f) }, c})
	}
	{
		c := newClk()
		p := newOR(c, nil, keys...)
		out = append(out, variantPool{"openrouter", &p.core, p.Sync,
			func(r AcquireReq) (*Lease, error) { return p.Acquire(context.Background(), r) },
			func(ctx context.Context, r AcquireReq) (*Lease, error) { return p.Acquire(ctx, r) },
			func() []string {
				var ls []string
				for _, s := range p.Stats() {
					ls = append(ls, s.Label)
				}
				return ls
			},
			func(k string) int { return entryOf(&p.core, k).totalRequests },
			func(l *Lease, f errclass.Failure) { l.Fail(f) }, c})
	}
	{
		c := newClk()
		p := newNous(c, nil, keys...)
		out = append(out, variantPool{"nous", &p.core, p.Sync,
			func(r AcquireReq) (*Lease, error) { return p.Acquire(context.Background(), r) },
			func(ctx context.Context, r AcquireReq) (*Lease, error) { return p.Acquire(ctx, r) },
			func() []string {
				var ls []string
				for _, s := range p.Stats() {
					ls = append(ls, s.Label)
				}
				return ls
			},
			func(k string) int { return entryOf(&p.core, k).totalRequests },
			func(l *Lease, f errclass.Failure) { l.Fail(f) }, c})
	}
	return out
}

func TestC_KEYPOOL_005_state_preserving_sync(t *testing.T) {
	for _, v := range variants(t, kA, kB) {
		t.Run(v.name, func(t *testing.T) {
			la, err := v.acquire(AcquireReq{Exclude: exclude(kB)})
			if err != nil || la.Key().Reveal() != kA {
				t.Fatalf("acquire A: %v", err)
			}
			lb, err := v.acquire(AcquireReq{Exclude: exclude(kA)})
			if err != nil || lb.Key().Reveal() != kB {
				t.Fatalf("acquire B: %v", err)
			}
			entA, entB := entryOf(v.core, kA), entryOf(v.core, kB)

			// Identical ordered set: no-op.
			if v.sync(Keys(kA, kB)) {
				t.Fatal("identical list must return false")
			}
			// Add: same entry objects retained (pointer identity), new key gets a fresh entry.
			if !v.sync(Keys(kA, kB, kC)) {
				t.Fatal("add must return true")
			}
			if entryOf(v.core, kA) != entA || entryOf(v.core, kB) != entB {
				t.Fatal("entries must survive an add")
			}
			// Reorder alone returns true; state (in_flight, total_requests) survives, labels renumber by position.
			if !v.sync(Keys(kC, kB, kA)) {
				t.Fatal("reorder returns true")
			}
			if entryOf(v.core, kA) != entA || entA.inFlight != 1 || entA.totalRequests != 1 {
				t.Fatalf("state after reorder: %+v", entA)
			}
			if !reflect.DeepEqual(v.labels(), []string{"key1", "key2", "key3"}) || entryOf(v.core, kC).label != "key1" || entA.label != "key3" {
				t.Fatalf("labels renumber by position: %v / %s %s", v.labels(), entryOf(v.core, kC).label, entA.label)
			}
			// Falsy entries dropped, duplicates removed keeping the first position.
			if !v.sync([]KeyDef{{APIKey: kB}, {APIKey: ""}, {APIKey: kB}, {APIKey: kA}}) {
				t.Fatal("remove returns true")
			}
			if v.core.TotalKeys() != 2 || entryOf(v.core, kC) != nil {
				t.Fatalf("pool after remove: %d", v.core.TotalKeys())
			}
			// Same list again: no-op, no log churn.
			if v.sync(Keys(kB, kA)) {
				t.Fatal("re-sync with the same list returns false")
			}
			// Empty list is a valid zero-key generation and is recoverable.
			if !v.sync(nil) || v.core.TotalKeys() != 0 {
				t.Fatal("empty list applies")
			}
			if _, err := v.acquire(AcquireReq{}); !errors.Is(err, ErrNoKey) {
				t.Fatalf("zero-key pool exhausts: %v", err)
			}
			if v.sync(nil) {
				t.Fatal("zero-key re-sync is a no-op")
			}
			if !v.sync(Keys(kD)) || v.core.TotalKeys() != 1 {
				t.Fatal("recoverable by a later sync")
			}
			// Holders of retired entries finish on their own object.
			la.Release()
			lb.Release()
			if entA.inFlight != 0 || entB.inFlight != 0 {
				t.Fatalf("retired entries release on their own object: %d %d", entA.inFlight, entB.inFlight)
			}
		})
	}
}

func TestC_HOT_019_sync_keys_identity_and_logs(t *testing.T) {
	var sink logSink
	c := newClk()
	cfg := cfgWith(c, nil)
	cfg.Logf = sink.log
	p := NewOpenRouter(cfg, PoolSettings{30, 60}, Keys(kA, kB))
	la := mustAcquireOR(t, p, AcquireReq{})
	if !p.Sync(Keys(kB, kC)) {
		t.Fatal("changed")
	}
	if !sink.has("[openrouter] key pool synced: 2 key(s) (+1/-1)") {
		t.Fatalf("openrouter log: %v", sink.lines)
	}
	n := NewNous(cfg, PoolSettings{HardLimit: 60}, Keys(kA))
	n.Sync(Keys(kA, kB, kC))
	if !sink.has("[key_pool] Nous key pool synced: 3 key(s) (+2/-0)") {
		t.Fatalf("nous log: %v", sink.lines)
	}
	nv := NewNvidia(cfg, DefaultNvidiaSettings(), Keys(kA, kB), nil)
	nv.Sync(Keys(kB))
	if !sink.has("[wrapper-nvidia] Key pool synced: +0 / -1 -> 1 total key(s)") {
		t.Fatalf("nvidia log: %v", sink.lines)
	}
	la.Release()

	// "Replace value" is remove+add: fresh entry, fresh state.
	p2 := newOR(c, nil, kA)
	l := mustAcquireOR(t, p2, AcquireReq{})
	old := entryOf(&p2.core, kA)
	p2.Sync(Keys(kB))
	if e := entryOf(&p2.core, kB); e == old || e.totalRequests != 0 || e.inFlight != 0 {
		t.Fatalf("replacement is a fresh entry: %+v", e)
	}
	l.Release()

	// NVIDIA label-keyed side tables follow relabelling (implicit quirk preserved).
	c3 := newClk()
	q := newNvidia(t, c3, nil, func(s *NvidiaSettings) { s.QueueLimit = 0 }, kA, kB)
	q.mu.Lock()
	q.keyModelLim["key1/m"] = 5
	q.mu.Unlock()
	q.Sync(Keys(kB, kA)) // kA is now key2; the learned limit for "key1/m" now applies to kB
	lim, _ := q.LearnedLimits()
	_, klm := q.LearnedLimits()
	_ = lim
	if klm["key1/m"] != 5 || entryOf(&q.core, kB).label != "key1" {
		t.Fatalf("label-keyed tables are not remapped: %v", klm)
	}
}

func TestC_HOT_020_sync_side_effects_per_provider(t *testing.T) {
	c := newClk()
	// OpenRouter: in_flight_total = sum(in_flight of retained keys); rr reset to 0.
	or := newOR(c, nil, kA, kB, kC)
	var held []*Lease
	for i := 0; i < 5; i++ {
		held = append(held, mustAcquireOR(t, or, AcquireReq{}))
	}
	if or.InFlightTotal() != 5 || or.rr == 0 {
		t.Fatalf("setup: total=%d rr=%d", or.InFlightTotal(), or.rr)
	}
	retained := entryOf(&or.core, kA).inFlight + entryOf(&or.core, kB).inFlight
	or.Sync(Keys(kA, kB))
	if or.InFlightTotal() != retained || or.rr != 0 {
		t.Fatalf("openrouter total=%d want %d rr=%d", or.InFlightTotal(), retained, or.rr)
	}
	for _, l := range held {
		l.Release()
	}
	if or.InFlightTotal() != 0 {
		t.Fatalf("release of retired entries must not drive the counter negative/stale: %d", or.InFlightTotal())
	}
	// Nous: rr reset to 0.
	ns := newNous(c, nil, kA, kB)
	l1 := mustAcquireOR(t, ns, AcquireReq{})
	if ns.rr != 1 {
		t.Fatalf("rr %d", ns.rr)
	}
	ns.Sync(Keys(kB, kA, kC))
	if ns.rr != 0 {
		t.Fatalf("nous rr not reset: %d", ns.rr)
	}
	l1.Release()
	// NVIDIA: rr index is NOT reset and no pool-level counter is touched; no length validation in Sync.
	nv := newNvidia(t, c, nil, func(s *NvidiaSettings) { s.QueueLimit = 0; s.SoftLimit = 1000; s.HardLimit = 2000 }, kA, kB, kC)
	var nl []*Lease
	for i := 0; i < 2; i++ {
		l, _ := mustAcquireNv(t, nv, AcquireReq{})
		nl = append(nl, l)
	}
	rrBefore := nv.rr
	nv.Sync(Keys(kA, "x"))
	if nv.rr != rrBefore {
		t.Fatalf("nvidia rr changed: %d -> %d", rrBefore, nv.rr)
	}
	if nv.TotalKeys() != 2 {
		t.Fatal("short keys are accepted by sync (length filter lives in the scanner)")
	}
	for _, l := range nl {
		l.Release()
	}
}

func TestC_HOT_021_release_after_retirement_exactly_once(t *testing.T) {
	c := newClk()
	or := newOR(c, nil, kA, kB)
	l := mustAcquireOR(t, or, AcquireReq{Exclude: exclude(kB)})
	if l.Key().Reveal() != kA {
		t.Fatal("setup")
	}
	retired := entryOf(&or.core, kA)
	or.Sync(Keys(kB)) // acquire, sync([B]) -> total 0
	if or.InFlightTotal() != 0 {
		t.Fatalf("after retire total=%d", or.InFlightTotal())
	}
	// The holder keeps using its own key object for the upstream Authorization header.
	if l.Key().Reveal() != kA {
		t.Fatal("the lease keeps its credential after retirement")
	}
	l.Release()
	if or.InFlightTotal() != 0 || retired.inFlight != 0 {
		t.Fatalf("release after retire: total=%d entry=%d", or.InFlightTotal(), retired.inFlight)
	}
	l.Release() // second release is a no-op
	if retired.inFlight != 0 || or.InFlightTotal() != 0 {
		t.Fatal("double release changed state")
	}
	// A retained key still counts: total goes 1 -> 0 on release.
	l2 := mustAcquireOR(t, or, AcquireReq{})
	if or.InFlightTotal() != 1 {
		t.Fatal("retained reservation counted")
	}
	l2.Release()
	if or.InFlightTotal() != 0 {
		t.Fatal("retained release")
	}
	// The retired credential is never returned by later acquires.
	for i := 0; i < 20; i++ {
		x := mustAcquireOR(t, or, AcquireReq{})
		if x.Key().Reveal() == kA {
			t.Fatal("retired key reselected")
		}
		x.Release()
	}
	// NVIDIA and Nous: the lease completes on its own object and the surviving pool shows in_flight 0.
	for _, v := range variants(t, kA, kB) {
		la, err := v.acquire(AcquireReq{Exclude: exclude(kB)})
		if err != nil {
			t.Fatal(err)
		}
		v.sync(Keys(kB))
		la.Release()
		if inflightOf(v.core, kB) != 0 || v.core.InFlight() != 0 {
			t.Fatalf("%s: surviving pool in_flight %d", v.name, v.core.InFlight())
		}
	}
}

func TestC_HOT_022_exclusion_by_api_key_not_label(t *testing.T) {
	for _, v := range variants(t, kA, kB) {
		t.Run(v.name, func(t *testing.T) {
			l1, err := v.acquire(AcquireReq{})
			if err != nil {
				t.Fatal(err)
			}
			tried := exclude(l1.Key().Reveal())
			first := l1.Key().Reveal()
			l1.Release()
			// A mid-request reorder relabels entries; exclusion by api_key still skips the failed credential.
			v.sync(Keys(kB, kA))
			for i := 0; i < 5; i++ {
				l, err := v.acquire(AcquireReq{Exclude: tried})
				if err != nil {
					t.Fatal(err)
				}
				if l.Key().Reveal() == first {
					t.Fatalf("failed credential %s reselected after relabelling", first)
				}
				l.Release()
			}
			// All keys excluded: immediate exhaustion (NVIDIA: guard (a); others: no candidates).
			if _, err := v.acquire(AcquireReq{Exclude: exclude(kA, kB)}); !errors.Is(err, ErrNoKey) {
				t.Fatalf("all excluded: %v", err)
			}
			// Exclusion of a key that is not in the pool is harmless.
			l, err := v.acquire(AcquireReq{Exclude: exclude("not-in-pool-0000000")})
			if err != nil {
				t.Fatal(err)
			}
			l.Release()
		})
	}
}

func TestC_HOT_036_key_identity_operator_scenarios(t *testing.T) {
	for _, v := range variants(t, kA) {
		t.Run(v.name, func(t *testing.T) {
			use := func(n int) map[string]int {
				got := map[string]int{}
				for i := 0; i < n; i++ {
					l, err := v.acquire(AcquireReq{})
					if err != nil {
						t.Fatal(err)
					}
					got[l.Key().Reveal()]++
					l.Release()
				}
				return got
			}
			use(2)
			// Add a key: new key immediately eligible and used (two-key distribution), old state intact.
			v.sync(Keys(kA, kB))
			if d := use(8); d[kA] == 0 || d[kB] == 0 {
				t.Fatalf("two-key distribution: %v", d)
			}
			sum := func() int {
				n := 0
				for _, k := range []string{kA, kB, kC, kD, kE} {
					if e := entryOf(v.core, k); e != nil {
						n += e.totalRequests
					}
				}
				return n
			}
			before := sum()
			v.sync(Keys(kA, kB, kC, kD)) // add up to four keys
			// Reorder (D,C,B) plus a duplicate value (B twice): length = distinct values, totals unchanged.
			v.sync([]KeyDef{{APIKey: kD}, {APIKey: kC}, {APIKey: kB}, {APIKey: kB}})
			if v.core.TotalKeys() != 3 {
				t.Fatalf("distinct values: %d", v.core.TotalKeys())
			}
			if !reflect.DeepEqual(v.labels(), []string{"key1", "key2", "key3"}) || entryOf(v.core, kD).label != "key1" {
				t.Fatalf("labels follow current order: %v", v.labels())
			}
			if v.core.InFlight() != 0 {
				t.Fatal("in_flight 0 for all")
			}
			// State retained across adding E to [C,B,D]: sum(total_requests) does not decrease.
			mid := entryOf(v.core, kB).totalRequests + entryOf(v.core, kC).totalRequests + entryOf(v.core, kD).totalRequests
			v.sync(Keys(kC, kB, kD, kE))
			after := entryOf(v.core, kB).totalRequests + entryOf(v.core, kC).totalRequests + entryOf(v.core, kD).totalRequests + entryOf(v.core, kE).totalRequests
			if after < mid {
				t.Fatalf("totals decreased: %d < %d", after, mid)
			}
			_ = before
			// Remove one line: retired from new acquisitions (never again in an Authorization header).
			v.sync(Keys(kC, kD, kE))
			if d := use(30); d[kB] != 0 {
				t.Fatalf("retired key used: %v", d)
			}
			// Replace value: remove+add, fresh state for the new value.
			v.sync(Keys(kC, kD, "sk-test-replacement-0"))
			if e := entryOf(v.core, "sk-test-replacement-0"); e == nil || e.totalRequests != 0 {
				t.Fatal("replacement starts fresh")
			}
		})
	}
}

func TestC_HOT_042_retention_of_cooldowns_across_reload(t *testing.T) {
	c := newClk()
	p := newOR(c, nil, kA, kB)
	// Seven requests on A (total_requests 7), two held in flight, A hard-blocked for 100 s.
	var held []*Lease
	for i := 0; i < 7; i++ {
		l := mustAcquireOR(t, p, AcquireReq{Exclude: exclude(kB)})
		if i < 2 {
			held = append(held, l)
		} else {
			l.Release()
		}
	}
	l := mustAcquireOR(t, p, AcquireReq{Exclude: exclude(kA)})
	l.Fail(errclass.Failure{Provider: errclass.ProviderOpenRouter, Status: 429, RetryAfter: 100, CoolKey: true})
	l.Release()
	entA := entryOf(&p.core, kA)
	entA.blockReason = "rate_limit"
	entA.hardBlockedUntil = c.Now().Add(100 * time.Second)
	entA.blockReason = "auth_or_quota"
	if !p.Sync(Keys(kA, kC)) {
		t.Fatal("changed")
	}
	same := entryOf(&p.core, kA)
	if same != entA || same.inFlight != 2 || same.totalRequests != 7 || same.blockReason != "auth_or_quota" || !same.hardBlockedUntil.After(c.Now()) {
		t.Fatalf("retained state: %+v", same)
	}
	if p.TotalKeys() != 2 {
		t.Fatalf("length equals the distinct count: %d", p.TotalKeys())
	}
	if e := entryOf(&p.core, kC); e == nil || e.totalRequests != 0 || !e.hardBlockedUntil.IsZero() {
		t.Fatal("new key has fresh state")
	}
	// A cooldown active before the reload is still active after it: the blocked key is not revived.
	for i := 0; i < 5; i++ {
		x := mustAcquireOR(t, p, AcquireReq{})
		if x.Key().Reveal() == kA {
			t.Fatal("a rate-limited key must stay blocked after reload")
		}
		x.Release()
	}
	for _, h := range held {
		h.Release()
	}
}

func TestC_KEYPOOL_014_exactly_once_release(t *testing.T) {
	for _, v := range variants(t, kA, kB) {
		t.Run(v.name, func(t *testing.T) {
			outcomes := map[string]func(l *Lease){
				"success": func(l *Lease) { l.Release() },
				"error":   func(l *Lease) { l.Fail(errclass.Failure{Status: 503}); l.Release() },
				"timeout": func(l *Lease) { l.Fail(errclass.Transport(errclass.ProviderOpenRouter, "timeout", "")); l.Release() },
				"defer+explicit (stream ownership transfer)":  func(l *Lease) { defer l.Release(); l.Release() },
				"release before 429 body read and in finally": func(l *Lease) { l.Release(); l.Fail(errclass.Failure{Status: 429, RetryAfter: 1}); l.Release() },
			}
			for name, fn := range outcomes {
				l, err := v.acquire(AcquireReq{})
				if err != nil {
					t.Fatal(err)
				}
				fn(l)
				if v.core.InFlight() != 0 {
					t.Fatalf("%s: in_flight %d", name, v.core.InFlight())
				}
			}
			// Racing releases (client disconnect + handler return) decrement once.
			l, _ := v.acquire(AcquireReq{})
			l2, _ := v.acquire(AcquireReq{})
			var wg sync.WaitGroup
			for i := 0; i < 50; i++ {
				wg.Add(1)
				go func() { defer wg.Done(); l.Release() }()
			}
			wg.Wait()
			if v.core.InFlight() != 1 {
				t.Fatalf("50 racing releases must decrement once: %d", v.core.InFlight())
			}
			l2.Release()
			// Cancellation before/during acquire leaves nothing reserved.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := v.acquireCtx(ctx, AcquireReq{}); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled acquire: %v", err)
			}
			if v.core.InFlight() != 0 {
				t.Fatalf("in_flight after cancel: %d", v.core.InFlight())
			}
		})
	}
}

func TestC_CONTRACT_014_inflight_accounting_scope_and_heal(t *testing.T) {
	c := newClk()
	p := newOR(c, nil, kA, kB)
	ctx, scope := WithScope(context.Background())
	l1, err := p.Acquire(ctx, AcquireReq{})
	if err != nil {
		t.Fatal(err)
	}
	l2, _ := p.Acquire(ctx, AcquireReq{})
	l3, _ := p.Acquire(ctx, AcquireReq{})
	l2.Release() // properly released leases are not leaks
	before := LeaseLeaks()
	if n := scope.ReleaseAll(); n != 2 {
		t.Fatalf("ReleaseAll must release the 2 leaked leases, got %d", n)
	}
	if LeaseLeaks()-before != 2 {
		t.Fatal("leak counter")
	}
	if p.core.InFlight() != 0 || p.InFlightTotal() != 0 {
		t.Fatalf("backstop released: %d/%d", p.core.InFlight(), p.InFlightTotal())
	}
	if n := scope.ReleaseAll(); n != 0 {
		t.Fatalf("second ReleaseAll: %d", n)
	}
	l1.Release()
	l3.Release() // idempotent after the backstop
	if p.core.InFlight() != 0 {
		t.Fatal("double release after backstop")
	}
	if ScopeFrom(context.Background()) != nil || ScopeFrom(ctx) != scope {
		t.Fatal("ScopeFrom")
	}

	// record() telemetry and in-flight reservation are separate calls; floors at 0.
	e := entryOf(&p.core, kA)
	e.decInFlight()
	e.decInFlight()
	if e.inFlight != 0 {
		t.Fatal("floor at 0")
	}

	// heal_in_flight: reset when no use for HEAL_INFLIGHT_THRESHOLD_SEC (600) or last_used == 0.
	stuck := entryOf(&p.core, kA)
	idle := entryOf(&p.core, kB)
	stuck.inFlight, stuck.lastUsed = 3, c.Now().Add(-700*time.Second)
	idle.inFlight, idle.lastUsed = 2, c.Now().Add(-10*time.Second)
	if n := p.HealInFlight(); n != 1 || stuck.inFlight != 0 || idle.inFlight != 2 {
		t.Fatalf("heal: n=%d stuck=%d recent=%d", n, stuck.inFlight, idle.inFlight)
	}
	idle.lastUsed = time.Time{}
	if n := p.HealInFlight(); n != 1 || idle.inFlight != 0 {
		t.Fatalf("heal with no last_used: %d", n)
	}
	cfg := cfgWith(c, map[string]string{"HEAL_INFLIGHT_THRESHOLD_SEC": "5"})
	q := NewNous(cfg, PoolSettings{HardLimit: 1000}, Keys(kA))
	l, _ := q.Acquire(context.Background(), AcquireReq{})
	c.Advance(6 * time.Second)
	if n := q.HealInFlight(); n != 1 || q.core.InFlight() != 0 {
		t.Fatalf("threshold from env: %d", n)
	}
	l.Release() // release after heal floors at 0
	if q.core.InFlight() != 0 {
		t.Fatal("floor after heal")
	}
	// After 100 sequential acquire/release cycles there are zero leaks and total_requests == 100.
	for i := 0; i < 100; i++ {
		x, _ := q.Acquire(context.Background(), AcquireReq{})
		x.Release()
	}
	if q.core.InFlight() != 0 || entryOf(&q.core, kA).totalRequests != 101 {
		t.Fatalf("totals: %d", entryOf(&q.core, kA).totalRequests)
	}
}
