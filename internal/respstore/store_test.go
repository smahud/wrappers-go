// Parity: nvidia-python/src/responses_compat.py:56-158; tests/test_production_protocol_regressions.py:393-466; nous/src/main.py:1286-1370; openrouter/src/main.py:2572-2640 | RESPONSES-001, RESPONSES-002, RESPONSES-003, RESPONSES-004, RESPONSES-005, RESPONSES-007, RESPONSES-012, TRANSLATIONS-036, CONTRACT-035
package respstore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
)

// clock is a settable fake clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Unix(1000, 0)} }
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func msgs(vals ...string) []json.RawMessage {
	out := make([]json.RawMessage, len(vals))
	for i, v := range vals {
		out[i] = json.RawMessage(v)
	}
	return out
}

func userMsg(content string) []json.RawMessage {
	b, _ := json.Marshal(content)
	return msgs(`{"role": "user", "content": ` + string(b) + `}`)
}

func cfgWith(v Variant, entries int, bytes int64, ttl float64, clk *clock) Config {
	return Config{MaxEntries: entries, MaxBytes: bytes, TTLSec: ttl, Variant: v, Now: clk.Now}
}

func TestC_RESPONSES_001_KeyIsPrincipalNulID(t *testing.T) {
	clk := newClock()
	s := New(cfgWith(VariantNvidia, 10, 1<<20, 3600, clk))
	if got := s.Key("tenant", "resp_1"); got != "tenant\x00resp_1" {
		t.Fatalf("key = %q", got)
	}
	if !s.Put("tenant", "resp_1", userMsg("hi")) {
		t.Fatal("not stored")
	}
	if keys := s.Keys(); !reflect.DeepEqual(keys, []string{"tenant\x00resp_1"}) {
		t.Fatalf("keys = %q", keys)
	}
	// A restart is a fresh process: a new store knows nothing, so the id resolves as not found.
	fresh := New(cfgWith(VariantNvidia, 10, 1<<20, 3600, clk))
	if _, ok := fresh.Get("tenant", "resp_1"); ok {
		t.Fatal("a fresh store must not know a previous process's id")
	}
	// The store is in memory only: its state is reachable solely through the Store value.
	if s.Len() != 1 || fresh.Len() != 0 {
		t.Fatalf("len = %d / %d", s.Len(), fresh.Len())
	}
	// An empty id is a no-op for NVIDIA.
	if s.Put("tenant", "", userMsg("x")) || s.Len() != 1 {
		t.Fatal("empty id must be a no-op")
	}
}

func TestC_RESPONSES_002_DefaultsAndEnvParse(t *testing.T) {
	d := DefaultConfig(VariantNvidia)
	if d.MaxEntries != 200 || d.MaxBytes != 33554432 || d.TTLSec != 3600 {
		t.Fatalf("defaults = %+v", d)
	}
	cfg, err := ConfigFromEnv(envfile.NewView(nil), VariantNvidia)
	if err != nil || cfg.MaxEntries != 200 || cfg.MaxBytes != 33554432 || cfg.TTLSec != 3600 {
		t.Fatalf("unset env: %+v %v", cfg, err)
	}
	cfg, err = ConfigFromEnv(envfile.NewView(map[string]string{
		"RESPONSES_STORE_MAX_ENTRIES": "7", "RESPONSES_STORE_MAX_BYTES": "4096", "RESPONSES_STORE_TTL_SEC": "12.5"}), VariantNvidia)
	if err != nil || cfg.MaxEntries != 7 || cfg.MaxBytes != 4096 || cfg.TTLSec != 12.5 {
		t.Fatalf("set env: %+v %v", cfg, err)
	}
	// Nous and OpenRouter read the TTL with int(): a float string fails startup, NVIDIA's float() accepts it.
	for _, v := range []Variant{VariantNous, VariantOpenRouter} {
		if _, err := ConfigFromEnv(envfile.NewView(map[string]string{"RESPONSES_STORE_TTL_SEC": "12.5"}), v); err == nil {
			t.Fatalf("variant %d: int() of 12.5 must fail", v)
		}
		cfg, err := ConfigFromEnv(envfile.NewView(map[string]string{"RESPONSES_STORE_TTL_SEC": "12"}), v)
		if err != nil || cfg.TTLSec != 12 {
			t.Fatalf("variant %d: %+v %v", v, cfg, err)
		}
	}
	// A non-numeric value of any of the three names is a startup error (the reference raises at import).
	for _, name := range []string{"RESPONSES_STORE_MAX_ENTRIES", "RESPONSES_STORE_MAX_BYTES", "RESPONSES_STORE_TTL_SEC"} {
		for _, v := range []Variant{VariantNvidia, VariantNous, VariantOpenRouter} {
			if _, err := ConfigFromEnv(envfile.NewView(map[string]string{name: "lots"}), v); err == nil {
				t.Fatalf("%s=lots variant %d: expected a startup error", name, v)
			}
			if _, err := ConfigFromEnv(envfile.NewView(map[string]string{name: ""}), v); err == nil {
				t.Fatalf("%s empty variant %d: int()/float() of '' raises", name, v)
			}
		}
	}
}

func TestC_RESPONSES_002_TTLIsStrictlyGreaterThan(t *testing.T) {
	clk := newClock()
	s := New(cfgWith(VariantNvidia, 10, 1<<20, 60, clk))
	s.Put("t", "id", userMsg("hi"))
	clk.Advance(60 * time.Second)
	if _, ok := s.Get("t", "id"); !ok {
		t.Fatal("an entry exactly TTL seconds old is still valid")
	}
	clk.Advance(time.Second) // age 61 with TTL 60
	if _, ok := s.Get("t", "id"); ok {
		t.Fatal("age 61 with TTL 60 must be expired")
	}
	if s.Len() != 0 || s.Bytes() != 0 {
		t.Fatalf("expired entry must be deleted on read: len=%d bytes=%d", s.Len(), s.Bytes())
	}
	// TTL <= 0 disables expiry.
	for _, ttl := range []float64{0, -5} {
		s := New(cfgWith(VariantNvidia, 10, 1<<20, ttl, clk))
		s.Put("t", "id", userMsg("hi"))
		clk.Advance(100000 * time.Hour)
		if _, ok := s.Get("t", "id"); !ok {
			t.Fatalf("ttl %v disables expiry", ttl)
		}
	}
}

func TestC_RESPONSES_003_FIFOEvictionAndReplacementOrder(t *testing.T) {
	clk := newClock()
	// MAX_ENTRIES=2: one, two, one, three leaves {one, three}.
	s := New(cfgWith(VariantNvidia, 2, 10000, 3600, clk))
	for _, id := range []string{"one", "two", "one", "three"} {
		s.Put("tenant", id, userMsg(id))
	}
	if s.Len() != 2 {
		t.Fatalf("len = %d", s.Len())
	}
	if _, ok := s.Get("tenant", "two"); ok {
		t.Fatal("two must have been evicted")
	}
	got, ok := s.Get("tenant", "one")
	if !ok || string(got[0]) != `{"role": "user", "content": "one"}` {
		t.Fatalf("one = %q %v", got, ok)
	}
	if want := []string{"tenant\x00one", "tenant\x00three"}; !reflect.DeepEqual(s.Keys(), want) {
		t.Fatalf("order = %q", s.Keys())
	}
}

func TestC_RESPONSES_003_ReadsDoNotRefreshRecency(t *testing.T) {
	clk := newClock()
	s := New(cfgWith(VariantNvidia, 2, 10000, 3600, clk))
	s.Put("t", "a", userMsg("a"))
	s.Put("t", "b", userMsg("b"))
	for i := 0; i < 5; i++ {
		if _, ok := s.Get("t", "a"); !ok { // reading a many times must not make it newer
			t.Fatal("a lost")
		}
	}
	s.Put("t", "c", userMsg("c"))
	if s.Has("t", "a") || !s.Has("t", "b") || !s.Has("t", "c") {
		t.Fatalf("FIFO violated: %q", s.Keys())
	}
	// Reads do not extend the TTL either.
	clk.Advance(3000 * time.Second)
	s.Get("t", "b")
	clk.Advance(700 * time.Second)
	if s.Has("t", "b") {
		t.Fatal("a read must not extend the TTL")
	}
}

func TestC_RESPONSES_003_ByteCapBeforeEntryCapAndCrossTenantEviction(t *testing.T) {
	clk := newClock()
	one := userMsg(strings.Repeat("界", 20)) // 3 bytes per CJK char
	size := int64(len(`[{"role": "user", "content": "` + strings.Repeat("界", 20) + `"}]`))
	if size != 93 || 2*size <= 180 || size > 180 {
		t.Fatalf("test size arithmetic: %d", size)
	}
	s := New(cfgWith(VariantNvidia, 20, 180, 3600, clk)) // two entries do not fit
	s.Put("tenant-a", "one", one)
	s.Put("tenant-b", "two", one) // another tenant evicts the first: eviction is global
	if s.Has("tenant-a", "one") {
		t.Fatal("the byte cap must evict the oldest entry even though the entry cap is not reached")
	}
	got, ok := s.Get("tenant-b", "two")
	if !ok || !reflect.DeepEqual(got, one) {
		t.Fatalf("two = %q %v", got, ok)
	}
	if s.Bytes() != size || s.Bytes() > 180 {
		t.Fatalf("bytes = %d want %d", s.Bytes(), size)
	}
}

func TestC_RESPONSES_004_Utf8ByteAccountingAndOversize(t *testing.T) {
	clk := newClock()
	s := New(cfgWith(VariantNvidia, 20, 180, 3600, clk))
	long := userMsg(strings.Repeat("界", 20))
	if !s.Put("tenant", "one", long) {
		t.Fatal("one must fit")
	}
	if want := int64(len(`[{"role": "user", "content": "` + strings.Repeat("界", 20) + `"}]`)); s.Bytes() != want {
		t.Fatalf("size = %d want UTF-8 json.dumps size %d", s.Bytes(), want)
	}
	// A single entry larger than the cap is silently not stored AND removes any prior same-key entry (NVIDIA).
	huge := userMsg(strings.Repeat("界", 100))
	if s.Put("tenant", "one", huge) {
		t.Fatal("oversized entry must not be stored")
	}
	if s.Has("tenant", "one") || s.Len() != 0 || s.Bytes() != 0 {
		t.Fatalf("the previous same-key entry must be removed: len=%d", s.Len())
	}
	// Other keys are untouched by an oversized write.
	s.Put("tenant", "keep", long)
	if s.Put("tenant", "huge", huge) || !s.Has("tenant", "keep") {
		t.Fatal("an oversized entry must not evict others")
	}
	// ensure_ascii=False: non-ASCII is counted as UTF-8, escapes as written in the snapshot.
	s2 := New(cfgWith(VariantNvidia, 20, 1<<20, 3600, clk))
	s2.Put("t", "id", msgs(`{"content":"éé😀"}`))
	if want := int64(len(`[{"content": "éé😀"}]`)); s2.Bytes() != want {
		t.Fatalf("size = %d want %d", s2.Bytes(), want)
	}
}

func TestC_RESPONSES_004_UnserialisableLeavesExistingEntryAndEmptyIDIsNoop(t *testing.T) {
	clk := newClock()
	s := New(cfgWith(VariantNvidia, 20, 1<<20, 3600, clk))
	s.Put("t", "id", userMsg("first"))
	before := s.Bytes()
	for _, bad := range [][]json.RawMessage{msgs(`{"role": `), msgs(`not json`), msgs(``), msgs(`{"a":1} {"b":2}`)} {
		if s.Put("t", "id", bad) {
			t.Fatalf("%q must not be stored", bad)
		}
	}
	got, ok := s.Get("t", "id")
	if !ok || string(got[0]) != `{"role": "user", "content": "first"}` || s.Bytes() != before {
		t.Fatalf("existing entry must be left untouched: %q %v", got, ok)
	}
	if s.Put("t", "", userMsg("x")) {
		t.Fatal("empty id is a no-op")
	}
	if s.Len() != 1 {
		t.Fatalf("len = %d", s.Len())
	}
}

func TestC_RESPONSES_004_OpenRouterRejectsOversizeBeforeTouchingOldEntry(t *testing.T) {
	clk := newClock()
	var warned []string
	cfg := cfgWith(VariantOpenRouter, 20, 180, 3600, clk)
	cfg.OnOversize = func(id string, size int64) { warned = append(warned, fmt.Sprintf("%s:%d", id, size)) }
	s := New(cfg)
	long := userMsg(strings.Repeat("界", 20))
	s.Put("p", "one", long)
	if s.Put("p", "one", userMsg(strings.Repeat("界", 100))) {
		t.Fatal("oversized must be rejected")
	}
	if !s.Has("p", "one") {
		t.Fatal("OpenRouter rejects BEFORE the old entry is popped, so the old entry survives")
	}
	if len(warned) != 1 || !strings.HasPrefix(warned[0], "one:") {
		t.Fatalf("OpenRouter logs a warning: %v", warned)
	}
	if s.Put("", "id", long) || s.Put("p", "", long) {
		t.Fatal("OpenRouter: empty principal or id is a no-op")
	}
	// NVIDIA stays silent.
	nv := cfgWith(VariantNvidia, 20, 180, 3600, clk)
	nv.OnOversize = func(string, int64) { t.Fatal("NVIDIA must not report an oversize") }
	New(nv).Put("p", "one", userMsg(strings.Repeat("界", 100)))
}

func TestC_RESPONSES_005_SnapshotImmutability(t *testing.T) {
	clk := newClock()
	s := New(cfgWith(VariantNvidia, 20, 10000, 60, clk))
	orig := msgs(`{"role": "system", "content": "original instructions"}`,
		`{"role": "assistant", "content": null, "tool_calls": [{"id": "call_a", "type": "function", "function": {"name": "alpha", "arguments": "{}"}}]}`)
	keep := [][]byte{append([]byte(nil), orig[0]...), append([]byte(nil), orig[1]...)}
	s.Put("tenant-a", "id", orig)
	// Later mutation of the caller's slice and bytes cannot reach the store.
	orig[0][len(orig[0])-3] = 'X'
	orig[1] = json.RawMessage(`{"role":"user"}`)
	if _, ok := s.Get("tenant-b", "id"); ok {
		t.Fatal("foreign tenant must miss")
	}
	replay, ok := s.Get("tenant-a", "id")
	if !ok || string(replay[0]) != string(keep[0]) || string(replay[1]) != string(keep[1]) {
		t.Fatalf("replay = %q", replay)
	}
	// Mutating the replay never changes the stored data.
	replay[0][5] = 'Z'
	replay[1] = json.RawMessage(`[]`)
	again, _ := s.Get("tenant-a", "id")
	if string(again[0]) != string(keep[0]) || string(again[1]) != string(keep[1]) {
		t.Fatalf("store mutated through a replay: %q", again)
	}
	// Reads prune: after the TTL every internal structure is empty.
	clk.Advance(61 * time.Second)
	if _, ok := s.Get("tenant-a", "id"); ok {
		t.Fatal("expired")
	}
	if s.Len() != 0 || s.Bytes() != 0 || len(s.Keys()) != 0 {
		t.Fatalf("not empty after expiry: len=%d bytes=%d", s.Len(), s.Bytes())
	}
}

func TestC_RESPONSES_005_EmptyHistoryIsKnownAndDistinctFromMissing(t *testing.T) {
	clk := newClock()
	for _, v := range []Variant{VariantNvidia, VariantNous, VariantOpenRouter} {
		s := New(cfgWith(v, 20, 10000, 60, clk))
		if !s.Put("p", "empty", nil) {
			t.Fatalf("variant %d: an empty history is a valid entry", v)
		}
		got, ok := s.Get("p", "empty")
		if !ok || got == nil || len(got) != 0 {
			t.Fatalf("variant %d: [] must be a non-nil empty slice with ok: %v %v", v, got, ok)
		}
		if !s.Has("p", "empty") {
			t.Fatalf("variant %d: an empty history counts as known", v)
		}
		if _, ok := s.Get("p", "missing"); ok || s.Has("p", "missing") {
			t.Fatalf("variant %d: missing", v)
		}
		if s.Bytes() != 2 { // json.dumps([]) == "[]"
			t.Fatalf("variant %d: bytes = %d", v, s.Bytes())
		}
	}
}

func TestC_RESPONSES_007_CrossTenantIsolation(t *testing.T) {
	clk := newClock()
	s := New(cfgWith(VariantNvidia, 20, 10000, 3600, clk))
	s.Put("tenant-a", "resp_1", userMsg("secret of A"))
	for _, other := range []string{"tenant-b", "", "tenant-a ", "TENANT-A"} {
		if _, ok := s.Get(other, "resp_1"); ok || s.Has(other, "resp_1") {
			t.Fatalf("principal %q must not see A's history", other)
		}
	}
	// Identical to an unknown id.
	_, foreign := s.Get("tenant-b", "resp_1")
	_, unknown := s.Get("tenant-a", "resp_unknown")
	if foreign != unknown {
		t.Fatal("a foreign tenant's id must behave exactly like an unknown id")
	}
	// A principal and id that concatenate to the same string do not collide thanks to the NUL separator.
	s.Put("ab", "c", userMsg("x"))
	if s.Has("a", "bc") {
		t.Fatal("key collision")
	}
	// Behind a proxy without a token every client shares the same principal and therefore the same history.
	if !s.Has("tenant-a", "resp_1") {
		t.Fatal("same principal must see its own history")
	}
}

func TestC_RESPONSES_012_ExpiredAndForeignHistoryAreUnknown(t *testing.T) {
	clk := newClock()
	s := New(cfgWith(VariantNvidia, 20, 10000, 60, clk))
	s.Put("tenant-a", "id", userMsg("x"))
	clk.Advance(61 * time.Second)
	if s.Has("tenant-a", "id") {
		t.Fatal("age 61 vs TTL 60 is unknown")
	}
	s.Put("tenant-a", "id2", userMsg("x"))
	if s.Has("tenant-b", "id2") {
		t.Fatal("foreign tenant is unknown")
	}
}

func TestC_TRANSLATIONS_036_VariantsKeysAndBounds(t *testing.T) {
	clk := newClock()
	// NVIDIA and Nous key: principal NUL id. OpenRouter key: sha256("<principal>|<id>").
	nv := New(cfgWith(VariantNous, 5, 1000, 60, clk))
	if nv.Key("p", "i") != "p\x00i" {
		t.Fatal("nous key")
	}
	or := New(cfgWith(VariantOpenRouter, 5, 1000, 60, clk))
	sum := sha256.Sum256([]byte("p|i"))
	if or.Key("p", "i") != hex.EncodeToString(sum[:]) {
		t.Fatalf("openrouter key = %s", or.Key("p", "i"))
	}
	// Nous stores an empty id like any other, NVIDIA and OpenRouter do not.
	if !nv.Put("p", "", userMsg("x")) || !nv.Has("p", "") {
		t.Fatal("Nous stores an empty id")
	}
	// Replacement re-inserts at the tail in every variant (Nous/NVIDIA pop first, OpenRouter move_to_end).
	for _, v := range []Variant{VariantNvidia, VariantNous, VariantOpenRouter} {
		s := New(cfgWith(v, 2, 10000, 3600, clk))
		for _, id := range []string{"one", "two", "one", "three"} {
			s.Put("p", id, userMsg(id))
		}
		if !s.Has("p", "one") || !s.Has("p", "three") || s.Has("p", "two") {
			t.Fatalf("variant %d: want {one, three}", v)
		}
	}
	// Nous: an oversized replacement still removes the previous same-key entry.
	n := New(cfgWith(VariantNous, 5, 100, 60, clk))
	n.Put("p", "id", userMsg("small"))
	if n.Put("p", "id", userMsg(strings.Repeat("x", 200))) || n.Has("p", "id") {
		t.Fatal("Nous: oversized replacement removes the old entry")
	}
	// Stored history includes the assistant turn with tool_calls and reasoning_content, byte-exact as JSON.
	assistant := `{"role": "assistant", "content": null, "reasoning_content": "think", "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "f", "arguments": "{\"a\": 1}"}}]}`
	s := New(cfgWith(VariantNvidia, 5, 10000, 60, clk))
	s.Put("p", "id", msgs(`{"role":"user","content":"hi"}`, assistant))
	got, _ := s.Get("p", "id")
	if len(got) != 2 || string(got[1]) != assistant {
		t.Fatalf("assistant turn = %q", got)
	}
	// Big integers and floats round-trip as json.loads/dumps would (value preserved).
	s.Put("p", "n", msgs(`{"x": 1.0, "y": 12345678901234567890, "z": 1e5}`))
	nums, _ := s.Get("p", "n")
	if string(nums[0]) != `{"x": 1.0, "y": 12345678901234567890, "z": 100000.0}` {
		t.Fatalf("numbers = %s", nums[0])
	}
}

func TestC_CONTRACT_035_BoundsAndTenancyProperty(t *testing.T) {
	clk := newClock()
	const maxEntries, maxBytes = 5, 400
	s := New(cfgWith(VariantNvidia, maxEntries, maxBytes, 50, clk))
	seed := uint32(12345)
	next := func() uint32 { seed = seed*1664525 + 1013904223; return seed >> 8 }
	for i := 0; i < 2000; i++ {
		principal := fmt.Sprintf("tenant-%d", next()%3)
		id := fmt.Sprintf("id-%d", next()%12)
		s.Put(principal, id, userMsg(strings.Repeat("a", int(next()%120))))
		if next()%4 == 0 {
			clk.Advance(time.Duration(next()%20) * time.Second)
		}
		if next()%3 == 0 {
			s.Get(principal, id)
		}
		if s.Len() > maxEntries || s.Bytes() > maxBytes {
			t.Fatalf("iter %d: bounds violated: len=%d bytes=%d", i, s.Len(), s.Bytes())
		}
		if s.Bytes() < 0 {
			t.Fatalf("negative total")
		}
	}
	// The recorded total equals the sum of the live entry sizes.
	var sum int64
	for _, k := range s.Keys() {
		p, id := splitKey(k)
		got, ok := s.Get(p, id)
		if !ok {
			t.Fatalf("listed key %q not readable", k)
		}
		sum += int64(len(got[0])) + 2
	}
	if sum != s.Bytes() {
		t.Fatalf("sum of entries %d != total %d", sum, s.Bytes())
	}
	// Zero-entry cap keeps nothing (literal reading of the reference).
	z := New(cfgWith(VariantNvidia, 0, 1000, 60, clk))
	if z.Put("p", "i", userMsg("x")) || z.Len() != 0 {
		t.Fatal("MAX_ENTRIES=0 keeps nothing")
	}
}

func splitKey(k string) (string, string) {
	i := strings.IndexByte(k, 0)
	return k[:i], k[i+1:]
}

func TestC_CONTRACT_035_Concurrent100WritersReaders(t *testing.T) {
	s := New(Config{MaxEntries: 50, MaxBytes: 1 << 20, TTLSec: 3600, Variant: VariantNvidia})
	var wg sync.WaitGroup
	for w := 0; w < 100; w++ {
		wg.Add(2)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				s.Put(fmt.Sprintf("t%d", w%7), fmt.Sprintf("id%d", i%30), userMsg(fmt.Sprintf("writer %d turn %d", w, i)))
			}
		}(w)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if got, ok := s.Get(fmt.Sprintf("t%d", w%7), fmt.Sprintf("id%d", i%30)); ok {
					got[0][0] = '!' // mutating a replay must not race with the store
				}
				s.Has("t0", "id0")
				s.Len()
				s.Bytes()
				s.Keys()
			}
		}(w)
	}
	wg.Wait()
	if s.Len() > 50 {
		t.Fatalf("len = %d", s.Len())
	}
	for _, k := range s.Keys() {
		p, id := splitKey(k)
		got, _ := s.Get(p, id)
		if len(got) != 1 || got[0][0] != '{' {
			t.Fatalf("corrupt entry %q: %q", k, got)
		}
	}
}
