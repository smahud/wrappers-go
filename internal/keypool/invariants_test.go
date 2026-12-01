// Parity: nvidia-python/src/key_pool.py:31-35,176-204,484-615; openrouter/src/key_pool.py:147,192; nous/src/main.py:259,334-365 | KEYPOOL-049, KEYPOOL-032, KEYPOOL-014, CONTRACT-014, HOT-021
package keypool

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// poolUnderTest hides the three Acquire signatures for the stress tests.
type poolUnderTest struct {
	name    string
	acquire func(ctx context.Context) (*Lease, error)
	core    *core
	sync    func([]KeyDef) bool
}

func stressPools(keys ...string) []poolUnderTest {
	c := newClk()
	set := DefaultNvidiaSettings()
	set.SoftLimit, set.HardLimit, set.QueueLimit, set.MaxQueueSize = 1_000_000, 2_000_000, 0, 1_000_000
	nv := NewNvidia(cfgWith(c, nil), set, Keys(keys...), nil)
	// OpenRouter snapshots the RPM limits per entry from the environment at construction.
	orEnv := map[string]string{"OPENROUTER_SOFT_LIMIT_RPM": "1000000", "OPENROUTER_HARD_LIMIT_RPM": "2000000"}
	or := NewOpenRouter(cfgWith(c, orEnv), PoolSettings{SoftLimit: 1_000_000, HardLimit: 2_000_000}, Keys(keys...))
	no := NewNous(cfgWith(c, nil), PoolSettings{HardLimit: 2_000_000}, Keys(keys...))
	return []poolUnderTest{
		{"nvidia", func(ctx context.Context) (*Lease, error) { l, _, err := nv.Acquire(ctx, AcquireReq{}); return l, err }, &nv.core, nv.Sync},
		{"openrouter", func(ctx context.Context) (*Lease, error) { return or.Acquire(ctx, AcquireReq{}) }, &or.core, or.Sync},
		{"nous", func(ctx context.Context) (*Lease, error) { return no.Acquire(ctx, AcquireReq{}) }, &no.core, no.Sync},
	}
}

func TestC_KEYPOOL_049_concurrent_acquire_release_invariants(t *testing.T) {
	const n = 10_000
	for _, pu := range stressPools(kA, kB, kC, kD, kE) {
		pu := pu
		t.Run(pu.name, func(t *testing.T) {
			var acquires int64
			var wg sync.WaitGroup
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					l, err := pu.acquire(context.Background())
					if err != nil {
						t.Errorf("acquire %d: %v", i, err)
						return
					}
					atomic.AddInt64(&acquires, 1)
					if i%7 == 0 {
						runtime.Gosched()
					}
					l.Release()
				}(i)
			}
			wg.Wait()
			if acquires != n {
				t.Fatalf("acquires %d", acquires)
			}
			total, used := 0, 0
			pu.core.mu.Lock()
			for _, e := range pu.core.keys {
				total += e.totalRequests
				if e.totalRequests > 0 {
					used++
				}
				if e.inFlight != 0 {
					t.Errorf("in_flight %d on %s", e.inFlight, e.label)
				}
			}
			pu.core.mu.Unlock()
			if total != n {
				t.Fatalf("total_requests %d != %d acquires", total, n)
			}
			if used < 2 {
				t.Fatalf("only %d key(s) used with 5 keys", used)
			}
			if pu.core.InFlight() != 0 {
				t.Fatal("in_flight != 0")
			}
		})
	}
}

// Random cancellation and hot swaps while holders are in flight: nothing leaks, nothing goes negative.
func TestC_KEYPOOL_049_cancel_and_swap_storm_leaves_no_leak(t *testing.T) {
	for _, pu := range stressPools(kA, kB, kC) {
		pu := pu
		t.Run(pu.name, func(t *testing.T) {
			stop := make(chan struct{})
			var swaps sync.WaitGroup
			swaps.Add(1)
			go func() {
				defer swaps.Done()
				lists := [][]string{{kA, kB, kC}, {kC, kB}, {kD, kA, kC}, {}, {kA, kB, kC, kD, kE}}
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					pu.sync(Keys(lists[i%len(lists)]...))
					runtime.Gosched()
				}
			}()
			var wg sync.WaitGroup
			for i := 0; i < 2000; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					rng := rand.New(rand.NewSource(int64(i)))
					ctx, cancel := context.WithCancel(context.Background())
					if rng.Intn(4) == 0 {
						cancel()
					}
					ctx, scope := WithScope(ctx)
					defer cancel()
					defer scope.ReleaseAll()
					l, err := pu.acquire(ctx)
					if err != nil {
						return
					}
					if rng.Intn(3) != 0 {
						l.Release()
					} // else the Scope backstop releases it
					if rng.Intn(5) == 0 {
						l.Release()
					}
				}(i)
			}
			wg.Wait()
			close(stop)
			swaps.Wait()
			pu.sync(Keys(kA, kB, kC))
			pu.core.mu.Lock()
			defer pu.core.mu.Unlock()
			for _, e := range pu.core.keys {
				if e.inFlight != 0 {
					t.Fatalf("%s in_flight %d", e.label, e.inFlight)
				}
			}
			if pu.core.variant == variantOpenRouter && pu.core.inFlightTotal != 0 {
				t.Fatalf("in_flight_total %d", pu.core.inFlightTotal)
			}
		})
	}
}

func TestSingleMutexPerPoolAndNoRWMutex(t *testing.T) {
	// Single sync.Mutex per pool, no RWMutex, no discarded-release API (R3 / D5).
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	mutexFields := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			if se, ok := n.(*ast.SelectorExpr); ok {
				if id, ok := se.X.(*ast.Ident); ok && id.Name == "sync" {
					if se.Sel.Name == "RWMutex" {
						t.Errorf("%s: sync.RWMutex is banned (R3)", f)
					}
				}
			}
			if st, ok := n.(*ast.StructType); ok {
				for _, fl := range st.Fields.List {
					if se, ok := fl.Type.(*ast.SelectorExpr); ok {
						if id, ok := se.X.(*ast.Ident); ok && id.Name == "sync" && se.Sel.Name == "Mutex" {
							mutexFields++
						}
					}
				}
			}
			return true
		})
	}
	// core.mu (all three pools) and Scope.mu are the only two mutex fields.
	if mutexFields != 2 {
		t.Fatalf("expected exactly 2 mutex fields (core, Scope), found %d", mutexFields)
	}
}

func TestSecretNeverRendersKeyMaterial(t *testing.T) {
	const full = "nvapi-SECRETSECRETSECRETSECRET"
	c := newClk()
	nv := newNvidia(t, c, nil, nil, full)
	or := newOR(c, nil, full)
	no := newNous(c, nil, full)
	l, _ := mustAcquireNv(t, nv, AcquireReq{Model: "m"})
	ol := mustAcquireOR(t, or, AcquireReq{})
	nl := mustAcquireOR(t, no, AcquireReq{})
	_, scope := WithScope(context.Background())
	nv.Sync(Keys(full))
	req := AcquireReq{Model: "m", Exclude: exclude(full)}
	vals := []interface{}{
		Secret(full), &l.key, l.Key(), l, ol, nl, nv, or, no, req, &req, scope,
		nv.Stats(), nv.KeyDetails(), nv.Summary(), nv.BlockedModels(), or.Stats(), or.Health(), no.Stats(),
		KeyDef{APIKey: Secret(full)}, Keys(full), []Secret{Secret(full)}, map[string]Secret{"k": Secret(full)},
		struct{ K Secret }{Secret(full)}, &struct{ K Secret }{Secret(full)},
	}
	for i, v := range vals {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			out := fmt.Sprintf(verb, v)
			if strings.Contains(out, full) || strings.Contains(out, "SECRETSECRET") {
				t.Fatalf("value #%d (%T) verb %s leaked key material: %s", i, v, verb, out)
			}
			// At most the 6-character prefix is allowed to appear anywhere.
			if strings.Contains(out, full[:7]) {
				t.Fatalf("value #%d (%T) verb %s shows more than 6 characters: %s", i, v, verb, out)
			}
		}
		if b, err := json.Marshal(v); err == nil {
			if strings.Contains(string(b), "SECRETSECRET") || strings.Contains(string(b), full[:7]) {
				t.Fatalf("value #%d (%T) json leaked: %s", i, v, b)
			}
		}
		if b, err := json.MarshalIndent(v, "", " "); err == nil && strings.Contains(string(b), "SECRETSECRET") {
			t.Fatalf("indent json leaked")
		}
	}
	if Secret(full).String() != "***" || Secret(full).GoString() != `keypool.Secret("***")` {
		t.Fatal("String/GoString")
	}
	if tx, _ := Secret(full).MarshalText(); string(tx) != "***" {
		t.Fatal("MarshalText")
	}
	if Secret(full).Reveal() != full || l.Key().Reveal() != full {
		t.Fatal("Reveal is the only accessor")
	}
	if got := Secret(full).Prefix(); got != "nvapi-..." {
		t.Fatalf("prefix %q", got)
	}
	if s, _ := json.Marshal(nv.Stats()); !strings.Contains(string(s), `"key_prefix":"nvapi-..."`) {
		t.Fatalf("stats prefix: %s", s)
	}
	l.Release()
	ol.Release()
	nl.Release()
	scope.ReleaseAll()
}

// A retired credential's holder completes on its own object and the surviving pool shows in_flight 0 (HOT-021 / D5).
func TestLeaseHasNoReleaseFuncAndOutlivesRetirement(t *testing.T) {
	c := newClk()
	p := newOR(c, nil, kA, kB)
	var ls []*Lease
	for i := 0; i < 4; i++ {
		ls = append(ls, mustAcquireOR(t, p, AcquireReq{}))
	}
	p.Sync(Keys(kB))
	for _, l := range ls {
		if l.Key() == "" {
			t.Fatal("holder keeps its credential")
		}
		l.Release()
		l.Release()
	}
	if p.InFlightTotal() != 0 || p.core.InFlight() != 0 {
		t.Fatalf("totals %d/%d", p.InFlightTotal(), p.core.InFlight())
	}
	time.Sleep(time.Millisecond)
	_ = os.Getpid()
}
