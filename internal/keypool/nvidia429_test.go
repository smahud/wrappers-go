// Parity: nvidia-python/src/key_pool.py:152-204,374-435,801-860; nvidia-python/src/main.py:1983-2007,4429-4466 | KEYPOOL-015, KEYPOOL-016, KEYPOOL-017, KEYPOOL-032, HOT-018
package keypool

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

func nvFailure(status int, h http.Header, body, model string, now time.Time) errclass.Failure {
	return errclass.Classify(errclass.ProviderNvidia, status, h, []byte(body), model, now)
}

const keyHintBody = `{"detail":"Account rate limit reached"}`
const modelHintBody = `{"detail":"Rate limit exceeded for model"}`

func TestC_KEYPOOL_015_nvidia_429_intake_and_cooldown_durations(t *testing.T) {
	c0 := newClk()
	httpDate := func(d time.Duration) string { return c0.Now().Add(d).UTC().Format(http.TimeFormat) }
	cases := []struct {
		name       string
		hdr        http.Header
		wantRA     int
		wantKeyS   int // key scope: min(raw, 30), raw = ra or 8
		wantModelS int // model scope: min(raw, 10)
	}{
		{"missing header -> default 65", nil, 65, 30, 10},
		{"blank header -> default 65", hdrOf("Retry-After", "   "), 65, 30, 10},
		{"0 -> 0 -> 8 s", hdrOf("Retry-After", "0"), 0, 8, 8},
		{"5", hdrOf("Retry-After", "5"), 5, 5, 5},
		{"7", hdrOf("Retry-After", "7"), 7, 7, 7},
		{"65", hdrOf("Retry-After", "65"), 65, 30, 10},
		{"3600 is clamped", hdrOf("Retry-After", "3600"), 3600, 30, 10},
		{"negative -> max(0) -> 8", hdrOf("Retry-After", "-5"), 0, 8, 8},
		{"HTTP date 20 s ahead", hdrOf("Retry-After", httpDate(20*time.Second)), 20, 20, 10},
		{"HTTP date in the past -> 0 -> 8", hdrOf("Retry-After", httpDate(-time.Hour)), 0, 8, 8},
		{"garbage -> 65", hdrOf("Retry-After", "soon"), 65, 30, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, scope := range []Scope429{Scope429Key, Scope429Model} {
				c := newClk()
				p := newNvidia(t, c, nil, nil, kA, kB)
				l, _ := mustAcquireNv(t, p, AcquireReq{Model: "meta/llama"})
				e := entryOf(&p.core, l.Key().Reveal())
				body := keyHintBody
				if scope == Scope429Model {
					body = modelHintBody
				}
				f := nvFailure(429, tc.hdr, body, "meta/llama", c.Now())
				if f.RetryAfter != tc.wantRA || !f.Retry {
					t.Fatalf("parsed retry-after %d retry=%v want %d", f.RetryAfter, f.Retry, tc.wantRA)
				}
				l.Fail(f)
				l.Release()
				p.mu.Lock()
				if scope == Scope429Key {
					if got := remainingKey(e, c.Now()); got != tc.wantKeyS || e.totalKey429s != 1 || e.totalModel429s != 0 {
						t.Fatalf("key scope: %d s want %d, key429s=%d", got, tc.wantKeyS, e.totalKey429s)
					}
					if len(e.modelBlocks) != 0 {
						t.Fatal("key scope must not model-block")
					}
				} else {
					if got := remainingModel(e, "meta/llama", c.Now()); got != tc.wantModelS || e.totalModel429s != 1 || e.totalKey429s != 0 {
						t.Fatalf("model scope: %d s want %d", got, tc.wantModelS)
					}
					if !e.hardBlockedUntil.IsZero() {
						t.Fatal("model scope must not block the key")
					}
				}
				if e.total429s != 1 || e.totalRotations != 1 || len(e.ts) != 2 {
					t.Fatalf("counters: total_429s=%d rotations=%d window=%d", e.total429s, e.totalRotations, len(e.ts))
				}
				p.mu.Unlock()
			}
		})
	}

	t.Run("the failed key is excluded for the rest of the request and the loop moves on", func(t *testing.T) {
		c := newClk()
		p := newNvidia(t, c, nil, nil, kA, kB)
		tried := map[string]struct{}{}
		l1, _ := mustAcquireNv(t, p, AcquireReq{Model: "m", Exclude: tried})
		tried[l1.Key().Reveal()] = struct{}{}
		l1.Fail(nvFailure(429, nil, keyHintBody, "m", c.Now()))
		l1.Release()
		l2, _ := mustAcquireNv(t, p, AcquireReq{Model: "m", Exclude: tried})
		if l2.Key().Reveal() == l1.Key().Reveal() {
			t.Fatal("rotation")
		}
		l2.Release()
		tried[l2.Key().Reveal()] = struct{}{}
		if _, _, err := p.Acquire(context.Background(), AcquireReq{Model: "m", Exclude: tried}); !errors.Is(err, ErrNoKey) {
			t.Fatal("all tried -> exhausted")
		}
		// Next request: the 429ed key is still cooling (30 s) and the pool never waits on it.
		l3, _ := mustAcquireNv(t, p, AcquireReq{Model: "m"})
		if l3.Key().Reveal() == l1.Key().Reveal() {
			t.Fatal("cooling key reselected")
		}
		l3.Release()
		c.Advance(31 * time.Second)
		if p.AvailableKeys() != 2 {
			t.Fatal("cooldown expired")
		}
	})

	t.Run("a model-scope 429 learns the per-key-per-model limit", func(t *testing.T) {
		c := newClk()
		p := newNvidia(t, c, nil, nil, kA)
		for i := 0; i < 5; i++ {
			l, _ := mustAcquireNv(t, p, AcquireReq{Model: "m"})
			l.Release()
		}
		l, _ := mustAcquireNv(t, p, AcquireReq{Model: "m"})
		l.Fail(nvFailure(429, nil, modelHintBody, "m", c.Now()))
		l.Release()
		lm, lkm := p.LearnedLimits()
		if lm["m"] != 6 || lkm["key1/m"] != 6 {
			t.Fatalf("learned %v %v", lm, lkm)
		}
	})
}

func TestC_KEYPOOL_016_nvidia_429_scope_classification(t *testing.T) {
	type step struct {
		key   string
		model string
		body  string
	}
	cases := []struct {
		name   string
		env    map[string]string
		rpm    int // pre-existing request timestamps on the key under test
		pre    []step
		step   step
		scope  Scope429
		reason string
	}{
		{"key hint", nil, 0, nil, step{kA, "m", "your Account Rate Limit hit"}, Scope429Key, "key-hint-in-body"},
		{"key hint beats model hint and model name", nil, 0, nil, step{kA, "m", "model rate limit exceeded for model m; api key rate limit"}, Scope429Key, "key-hint-in-body"},
		{"model hint", nil, 0, nil, step{kA, "m", "per-model rate limit"}, Scope429Model, "model-hint-in-body"},
		{"model name in body (case-insensitive)", nil, 0, nil, step{kA, "Meta/Llama-3", "failure for meta/LLAMA-3 deployment"}, Scope429Model, "model-name-in-body"},
		{"empty model never matches the model-name test", nil, 40, nil, step{kA, "", "anything"}, Scope429Key, "rpm-near-cap(40/40)"},
		{"multi-model-on-key (checked first)", nil, 0, []step{{kA, "m2", ""}, {kB, "m1", ""}}, step{kA, "m1", ""}, Scope429Key, "multi-model-on-key"},
		{"multi-key-for-model", nil, 0, []step{{kB, "m1", ""}}, step{kA, "m1", ""}, Scope429Model, "multi-key-for-model"},
		{"rpm near cap", nil, 32, nil, step{kA, "m", ""}, Scope429Key, "rpm-near-cap(32/40)"},
		{"rpm just below the ratio", nil, 31, nil, step{kA, "m", ""}, Scope429Model, "rpm-low(31/40)"},
		{"nil body (compat2 path) is treated as empty", nil, 0, nil, step{kA, "m", ""}, Scope429Model, "rpm-low(0/40)"},
		{"KEY_429_HINTS env replaces the defaults (trim, lower, empties dropped)", map[string]string{"KEY_429_HINTS": " Foo ,, BAR "}, 0, nil, step{kA, "m", "xx bar xx"}, Scope429Key, "key-hint-in-body"},
		{"default hints are gone when the env list is set", map[string]string{"KEY_429_HINTS": "foo"}, 0, nil, step{kA, "q9x", "account rate limit"}, Scope429Model, "rpm-low(0/40)"},
		{"MODEL_429_HINTS env", map[string]string{"MODEL_429_HINTS": "zzz"}, 0, nil, step{kA, "m", "ZZZ!"}, Scope429Model, "model-hint-in-body"},
		{"KEY_LEVEL_RPM_RATIO env", map[string]string{"KEY_LEVEL_RPM_RATIO": "0.1"}, 4, nil, step{kA, "m", ""}, Scope429Key, "rpm-near-cap(4/40)"},
		{"set but empty hint env yields no hints", map[string]string{"KEY_429_HINTS": ""}, 0, nil, step{kA, "q9x", "account rate limit"}, Scope429Model, "rpm-low(0/40)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newClk()
			p := newNvidia(t, c, tc.env, nil, kA, kB)
			reg := func(s step) (Scope429, string) {
				l, _ := mustAcquireNv(t, p, AcquireReq{Model: s.model, Exclude: exclude(otherKey(s.key))})
				defer l.Release()
				return p.Register429(l, s.model, 1, s.body)
			}
			for _, s := range tc.pre {
				reg(s)
				c.Advance(time.Second)
			}
			// Inject the rpm window after the pre-steps, then Register429 on a fresh lease.
			l, _ := mustAcquireNv(t, p, AcquireReq{Model: tc.step.model, Exclude: exclude(otherKey(tc.step.key))})
			e := entryOf(&p.core, tc.step.key)
			p.mu.Lock()
			e.ts = nil
			for i := 0; i < tc.rpm; i++ {
				e.ts = append(e.ts, c.Now())
			}
			p.mu.Unlock()
			scope, reason := p.Register429(l, tc.step.model, 1, tc.step.body)
			l.Release()
			if scope != tc.scope || reason != tc.reason {
				t.Fatalf("got (%s, %s) want (%s, %s)", scope, reason, tc.scope, tc.reason)
			}
		})
	}

	t.Run("CORROBORATION_WINDOW_S bounds the recent-429 memory", func(t *testing.T) {
		c := newClk()
		p := newNvidia(t, c, map[string]string{"CORROBORATION_WINDOW_S": "5"}, nil, kA, kB)
		l, _ := mustAcquireNv(t, p, AcquireReq{Model: "m", Exclude: exclude(kA)})
		p.Register429(l, "m", 1, "")
		l.Release()
		c.Advance(10 * time.Second)
		l2, _ := mustAcquireNv(t, p, AcquireReq{Model: "m", Exclude: exclude(kB)})
		_, reason := p.Register429(l2, "m", 1, "")
		l2.Release()
		if !strings.HasPrefix(reason, "rpm-low") {
			t.Fatalf("expired corroboration must not count: %s", reason)
		}
	})
	t.Run("detected limit lowers the effective hard limit used in the ratio", func(t *testing.T) {
		c := newClk()
		p := newNvidia(t, c, nil, nil, kA)
		e := entryOf(&p.core, kA)
		p.mu.Lock()
		e.detectedLimit = 10
		for i := 0; i < 8; i++ {
			e.ts = append(e.ts, c.Now())
		}
		p.mu.Unlock()
		l, _ := mustAcquireNv(t, p, AcquireReq{Model: "m"})
		_, reason := p.Register429(l, "m", 1, "")
		l.Release()
		if reason != "rpm-near-cap(9/10)" {
			t.Fatalf("reason %s", reason)
		}
	})
}

func otherKey(k string) string {
	if k == kA {
		return kB
	}
	return kA
}

func TestC_KEYPOOL_017_nvidia_non_429_failures_never_cool(t *testing.T) {
	statuses := []int{401, 402, 403, 404, 408, 425, 500, 502, 503, 504}
	for _, st := range statuses {
		c := newClk()
		p := newNvidia(t, c, nil, nil, kA, kB)
		tried := map[string]struct{}{}
		l, _ := mustAcquireNv(t, p, AcquireReq{Model: "m", Exclude: tried})
		first := l.Key().Reveal()
		f := nvFailure(st, hdrOf("Retry-After", "30"), `{"error":"boom"}`, "m", c.Now())
		l.Fail(f)
		l.Release()
		tried[first] = struct{}{}
		e := entryOf(&p.core, first)
		p.mu.Lock()
		cooled := !e.hardBlockedUntil.IsZero() || len(e.modelBlocks) != 0 || e.total429s != 0 || e.totalKey429s != 0 || e.totalRotations != 0
		p.mu.Unlock()
		if cooled {
			t.Fatalf("status %d cooled the key", st)
		}
		// Rotation is by exclusion only: the next attempt of the same request skips it,
		// and the next request may use it again with no pool-level block.
		l2, _ := mustAcquireNv(t, p, AcquireReq{Model: "m", Exclude: tried})
		if l2.Key().Reveal() == first {
			t.Fatalf("status %d: excluded key reselected", st)
		}
		l2.Release()
		if p.AvailableKeys() != 2 || p.BlockedKeys() != 0 {
			t.Fatalf("status %d: pool state", st)
		}
	}
	// Timeouts and transport errors (status 0) also leave the key untouched.
	c := newClk()
	p := newNvidia(t, c, nil, nil, kA)
	l, _ := mustAcquireNv(t, p, AcquireReq{Model: "m"})
	l.Fail(errclass.Transport(errclass.ProviderNvidia, "timeout", "m"))
	l.Release()
	l2, _ := mustAcquireNv(t, p, AcquireReq{Model: "m"})
	l2.Release()
	if p.BlockedKeys() != 0 || entryOf(&p.core, kA).totalRotations != 0 {
		t.Fatal("transport failure must not cool")
	}
	// A 429 is the only status that creates a cooldown.
	m, _ := mustAcquireNv(t, p, AcquireReq{Model: "m"})
	m.Fail(nvFailure(429, nil, keyHintBody, "m", c.Now()))
	m.Release()
	if p.BlockedKeys() != 1 {
		t.Fatal("429 cools")
	}
}

func TestC_KEYPOOL_032_nvidia_stats_shape(t *testing.T) {
	c := newClk()
	env := map[string]string{}
	p := newNvidia(t, c, env, func(s *NvidiaSettings) { s.SoftLimit, s.HardLimit, s.QueueLimit = 30, 40, 4 }, kA, kB)
	// Idle pool: exact JSON, ints where Python produces ints and floats where it produces floats.
	raw, _ := json.Marshal(p.Stats()[0])
	wantIdle := `{"label":"key1","key_prefix":"sk-tes...","current_rpm":0,"in_flight":0,"effective_load":0,` +
		`"configured_soft":30,"configured_hard":40,"effective_soft":30,"effective_hard":40,"detected_limit":null,` +
		`"utilization_pct":0.0,"hard_blocked":false,"hard_blocked_remaining_s":0,"model_blocks":{},` +
		`"total_requests":0,"total_429s":0,"total_key_429s":0,"total_model_429s":0,"total_rotations_caused":0,` +
		`"last_used_ago_s":null,"last_admit_ago_s":null}`
	if string(raw) != wantIdle {
		t.Fatalf("idle stats:\n got %s\nwant %s", raw, wantIdle)
	}
	// Scripted traffic.
	l, _ := mustAcquireNv(t, p, AcquireReq{Model: "m/x"})
	c.Advance(1500 * time.Millisecond)
	l.Fail(nvFailure(429, hdrOf("Retry-After", "20"), modelHintBody, "m/x", c.Now()))
	e := entryOf(&p.core, l.Key().Reveal())
	p.mu.Lock()
	e.detectedLimit = 20
	p.mu.Unlock()
	st := p.Stats()
	var s0 NvidiaKeyStats
	for _, s := range st {
		if s.Label == l.Label() {
			s0 = s
		}
	}
	raw, _ = json.Marshal(s0)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	if got := strings.Join(sortedKeys(m), ","); got != "configured_hard,configured_soft,current_rpm,detected_limit,effective_hard,effective_load,effective_soft,hard_blocked,hard_blocked_remaining_s,in_flight,key_prefix,label,last_admit_ago_s,last_used_ago_s,model_blocks,total_429s,total_key_429s,total_model_429s,total_requests,total_rotations_caused,utilization_pct" {
		t.Fatalf("keys: %s", got)
	}
	checks := map[string]string{
		"current_rpm": "2", "in_flight": "1", "effective_load": "3", "effective_hard": "20", "effective_soft": "19",
		"detected_limit": "20", "utilization_pct": "10.0", "hard_blocked": "false", "model_blocks": `{"m/x":10.0}`,
		"total_requests": "1", "total_429s": "1", "total_key_429s": "0", "total_model_429s": "1", "total_rotations_caused": "1",
		"last_used_ago_s": "1.5", "last_admit_ago_s": "1.5",
	}
	for k, want := range checks {
		if string(m[k]) != want {
			t.Errorf("%s = %s want %s", k, m[k], want)
		}
	}
	l.Release()
	if strings.Contains(string(raw), kA) || strings.Contains(string(raw), kB) {
		t.Fatal("key material in stats")
	}
	// key_prefix is at most 6 characters of the key.
	if ks := Secret("ab").Prefix(); ks != "ab..." || Secret("").Prefix() != "unknown" {
		t.Fatalf("prefix %q", ks)
	}
	// Key-level block: hard_blocked_remaining_s rounded to one decimal; summary/blocked/details shapes.
	k2, _ := mustAcquireNv(t, p, AcquireReq{Model: "q", Exclude: exclude(l.Key().Reveal())})
	k2.Fail(nvFailure(429, hdrOf("Retry-After", "12"), keyHintBody, "q", c.Now()))
	k2.Release()
	c.Advance(250 * time.Millisecond)
	for _, s := range p.Stats() {
		if s.Label == k2.Label() {
			if !s.HardBlocked {
				t.Fatal("blocked")
			}
			b, _ := json.Marshal(s.HardBlockedRemaining)
			if string(b) != "11.8" {
				t.Fatalf("remaining %s", b)
			}
		}
	}
	bm := p.BlockedModels()
	if len(bm) != 1 || bm["m/x"].Keys[0] != l.Label() {
		t.Fatalf("blocked_models %+v", bm)
	}
	bb, _ := json.Marshal(bm)
	// 10 s block set at t=1.5 s, read at t=1.75 s: round(9.75*10)/10 = 9.8 (half to even on 97.5).
	if string(bb) != `{"m/x":{"keys":["`+l.Label()+`"],"retry_s":9.8}}` {
		t.Fatalf("blocked_models json %s", bb)
	}
	sum := p.Summary()
	sb, _ := json.Marshal(sum)
	var sm map[string]json.RawMessage
	_ = json.Unmarshal(sb, &sm)
	if got := strings.Join(sortedKeys(sm), ","); got != "available_keys,blocked_models,learned_key_model_limits,learned_model_limits,total_keys" {
		t.Fatalf("summary keys %s", got)
	}
	if sum.TotalKeys != 2 || sum.AvailableKeys != 0 { // key1 detected limit 20 with rpm 2 stays available; key2 hard-blocked
		if sum.AvailableKeys != 1 {
			t.Fatalf("summary %+v", sum)
		}
	}
	det := p.KeyDetails()
	db, _ := json.Marshal(det[0])
	var dm map[string]json.RawMessage
	_ = json.Unmarshal(db, &dm)
	if got := strings.Join(sortedKeys(dm), ","); got != "cooldown_until,exhaustions,hard_available,hard_rpm,hard_used,label,pacing_ready,ready,soft_available,soft_rpm,soft_used,total_requests" {
		t.Fatalf("key_details keys %s", got)
	}
	for _, d := range det {
		if d.Label == k2.Label() {
			if d.CooldownUntil == nil || !strings.HasSuffix(*d.CooldownUntil, "Z") || len(*d.CooldownUntil) != 20 || d.Ready || d.Exhaustions != 1 {
				t.Fatalf("cooldown details %+v", d)
			}
		}
	}
	if det[0].SoftRPM != 30 || det[0].HardRPM != 40 {
		t.Fatalf("per-key limits %+v", det[0])
	}
	if p.TotalSoftCapacity() <= 0 {
		t.Fatal("soft capacity")
	}
}

func TestC_HOT_018_live_keys_under_churn_and_zero_keys(t *testing.T) {
	c := newClk()
	p := newNvidia(t, c, nil, nil, kA, kB)
	labels := func() string {
		var out []string
		for _, s := range p.Stats() {
			out = append(out, s.Label+":"+s.KeyPrefix)
		}
		return strings.Join(out, ",")
	}
	if labels() != "key1:sk-tes...,key2:sk-tes..." || p.TotalKeys() != 2 {
		t.Fatalf("initial %s", labels())
	}
	// After a reload the live key list and counters reflect the new pool at once.
	l, _ := mustAcquireNv(t, p, AcquireReq{})
	l.Release()
	p.Sync(Keys(kC, kB, kA, kD))
	got := p.Stats()
	if len(got) != 4 || got[0].Label != "key1" || p.TotalKeys() != 4 {
		t.Fatalf("after reload %+v", got)
	}
	total := 0
	for _, s := range got {
		total += s.TotalRequests
	}
	if total != 1 {
		t.Fatalf("state retained: %d", total)
	}
	// Zero-key generation: valid, health degrades, stats is an empty (non-nil) list, recoverable.
	if !p.Sync(nil) || p.TotalKeys() != 0 || p.AvailableKeys() != 0 {
		t.Fatal("zero-key generation")
	}
	b, _ := json.Marshal(p.Stats())
	if string(b) != "[]" {
		t.Fatalf("empty live_keys must be [] not null: %s", b)
	}
	if _, _, err := p.Acquire(context.Background(), AcquireReq{}); !errors.Is(err, ErrNoKey) {
		t.Fatal("zero keys -> exhaustion path")
	}
	if !p.Sync(Keys(kA)) || p.TotalKeys() != 1 {
		t.Fatal("recoverable")
	}
	// Pool-level readiness inputs: total/available/blocked.
	e := entryOf(&p.core, kA)
	p.mu.Lock()
	e.hardBlockedUntil = c.Now().Add(time.Minute)
	p.mu.Unlock()
	if p.AvailableKeys() != 0 || p.BlockedKeys() != 1 || p.TotalKeys() != 1 {
		t.Fatal("degraded inputs")
	}
	// OpenRouter and Nous expose the same live list through Stats/Health.
	or := newOR(c, nil, kA)
	if h := or.Health(); h.Status != "ok" || len(h.Keys) != 1 || h.Keys[0].Label != "key1" {
		t.Fatalf("openrouter health %+v", h)
	}
	or.Sync(nil)
	if h := or.Health(); h.Status != "degraded" || h.TotalKeys != 0 || len(h.Keys) != 0 {
		t.Fatalf("openrouter zero keys %+v", h)
	}
}
