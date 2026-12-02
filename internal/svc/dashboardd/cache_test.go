// Parity: dashboard/app.py:41-63,563-598 | DASHBOARD-023, DASHBOARD-024

package dashboardd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

// healthyEnv is the fixture with both active wrappers answering every probe: one full snapshot is exactly
// 2 wrappers x 8 probes + 11 model-plane probes.
func healthyEnv(t *testing.T, mod func(*Config)) *testEnv {
	t.Helper()
	e := newEnv(t, nil, mod)
	healthyWrapper(e.net, 19811)
	healthyWrapper(e.net, 19812)
	return e
}

const probeSet = 2*8 + 11

func TestC_DASHBOARD_023_auth_scope_is_a_non_secret_hash_of_the_credentials(t *testing.T) {
	if got := authScope(nil); got != "anonymous" {
		t.Fatalf("no credentials: %q", got)
	}
	if got := authScope(map[string]string{}); got != "anonymous" {
		t.Fatalf("empty credentials: %q", got)
	}
	sum := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return hex.EncodeToString(h[:])[:24]
	}
	if got, want := authScope(map[string]string{"authorization": "Bearer abc"}), sum("authorization:Bearer abc"); got != want || len(got) != 24 {
		t.Fatalf("single credential: %q want %q", got, want)
	}
	// Keys are sorted and joined with NUL regardless of map order.
	both := map[string]string{"x-api-key": "k1", "authorization": "Bearer abc"}
	if got, want := authScope(both), sum("authorization:Bearer abc\x00x-api-key:k1"); got != want {
		t.Fatalf("two credentials: %q want %q", got, want)
	}
	if authScope(map[string]string{"authorization": "a"}) == authScope(map[string]string{"x-api-key": "a"}) {
		t.Fatal("the header name is part of the scope")
	}

	// forwardedAuth: only Authorization and X-API-Key, non-empty, keyed lower-case.
	req := httptest.NewRequest("GET", "/api/status?token=q&api_key=q&authorization=q", nil)
	req.Header.Set("Authorization", "Bearer abc")
	req.Header.Set("X-API-Key", "k1")
	req.Header.Set("Cookie", "session=s")
	req.Header.Set("Proxy-Authorization", "p")
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	got := forwardedAuth(req)
	if len(got) != 2 || got["authorization"] != "Bearer abc" || got["x-api-key"] != "k1" {
		t.Fatalf("forwardedAuth = %v", got)
	}
	req = httptest.NewRequest("GET", "/api/status", nil)
	req.Header.Set("Authorization", "")
	req.Header.Set("X-API-Key", "")
	if got := forwardedAuth(req); len(got) != 0 {
		t.Fatalf("empty values are not forwarded: %v", got)
	}
}

func TestC_DASHBOARD_023_credentials_reach_every_probe_and_never_the_response(t *testing.T) {
	chk := inv.Start()
	e := healthyEnv(t, nil)
	scan := inv.NewScanner("Bearer s3cret-token-value", "s3cret-api-key-value")
	r := e.get("/api/status?token=qtoken&api_key=qkey&Authorization=qauth",
		"Authorization", "Bearer s3cret-token-value", "X-API-Key", "s3cret-api-key-value", "Cookie", "sid=cookie-secret",
		"X-Forwarded-For", "9.9.9.9", "User-Agent", "agent-x")
	if r.Status != 200 {
		t.Fatalf("status %d %s", r.Status, r.Body)
	}
	scan.AssertClean(t, "/api/status body", r.Body)
	scan.AssertHeaderClean(t, "/api/status headers", r.Header)
	if bytes.Contains(r.Body, []byte("cookie-secret")) {
		t.Fatal("cookie leaked")
	}
	calls := e.net.snapshot()
	if len(calls) != probeSet {
		t.Fatalf("%d probes, want %d", len(calls), probeSet)
	}
	for _, c := range calls {
		// Credentials travel under their lower-case names on every wrapper, fetcher, MCP and registry probe.
		if c.Header["authorization"] == nil || c.Header["authorization"][0] != "Bearer s3cret-token-value" ||
			c.Header["x-api-key"] == nil || c.Header["x-api-key"][0] != "s3cret-api-key-value" {
			t.Fatalf("probe %d %s lacks the forwarded credentials: %v", c.Port, c.Path, c.Header)
		}
		for k := range c.Header {
			switch k {
			case "authorization", "x-api-key", "Accept", "X-Wrapper-Dashboard", "User-Agent":
			default:
				t.Fatalf("probe %d %s carries an unexpected header %q", c.Port, c.Path, k)
			}
		}
		if strings.Contains(c.Query, "qtoken") || strings.Contains(c.Query, "qkey") {
			t.Fatalf("query credential reached a probe: %q", c.Query)
		}
	}
	if st := r.json(t); st["stream"].(map[string]any)["authenticated"] != true {
		t.Fatalf("stream.authenticated = %v", st["stream"])
	}

	// Query-string credentials are not accepted: they authenticate nothing and select the anonymous scope.
	e.net.reset()
	e.clk.Advance(6 * time.Second)
	r = e.get("/api/status?token=qtoken&api_key=qkey&authorization=Bearer+zzz")
	if r.Status != 200 {
		t.Fatalf("status %d", r.Status)
	}
	for _, c := range e.net.snapshot() {
		if c.Header["authorization"] != nil || c.Header["x-api-key"] != nil {
			t.Fatalf("a query credential became a header on %d %s: %v", c.Port, c.Path, c.Header)
		}
	}
	if st := r.json(t); st["stream"].(map[string]any)["authenticated"] != false {
		t.Fatalf("anonymous request reported authenticated: %v", st["stream"])
	}
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_024_cache_ttl_scope_and_signature(t *testing.T) {
	chk := inv.Start()
	e := healthyEnv(t, nil)
	first := e.get("/api/status")
	if first.Status != 200 || e.net.count() != probeSet {
		t.Fatalf("first: %d with %d probes", first.Status, e.net.count())
	}
	// Same signature, same scope, age < 5 s: served from the slot (byte-identical, no probe).
	e.clk.Advance(4*time.Second + 900*time.Millisecond)
	if again := e.get("/api/status"); !bytes.Equal(again.Body, first.Body) || e.net.count() != probeSet {
		t.Fatalf("hit at 4.9 s re-probed or changed the body (%d probes)", e.net.count())
	}
	// Age 5 s exactly is a miss.
	e.clk.Advance(100 * time.Millisecond)
	if r := e.get("/api/status"); r.Status != 200 || e.net.count() != 2*probeSet {
		t.Fatalf("miss at 5 s: %d probes", e.net.count())
	}

	// One slot, keyed by (signature, scope): another credential misses and replaces the slot, so the anonymous
	// caller misses again.
	before := e.net.count()
	e.get("/api/status", "Authorization", "Bearer one")
	if e.net.count() != before+probeSet {
		t.Fatalf("a new credential scope must probe: %d", e.net.count()-before)
	}
	e.get("/api/status", "Authorization", "Bearer one")
	if e.net.count() != before+probeSet {
		t.Fatal("same credential within TTL must hit")
	}
	e.get("/api/status")
	if e.net.count() != before+2*probeSet {
		t.Fatalf("the single slot was replaced by the credentialed snapshot; anonymous must miss (%d)", e.net.count()-before)
	}

	// Editing wrappers.json (any content change) invalidates the slot immediately.
	e.get("/api/status")
	hit := e.net.count()
	w := fixtureWrappers()
	w["alpha"].(map[string]any)["upstream"] = "Alpha renamed"
	writeWrappers(t, e.dir, w, nil)
	r := e.get("/api/status")
	if e.net.count() != hit+probeSet {
		t.Fatalf("edit did not invalidate the cache (%d new probes)", e.net.count()-hit)
	}
	if c := findCard(t, r.json(t), "alpha"); c["upstream"] != "Alpha renamed" {
		t.Fatalf("stale snapshot after edit: %v", c["upstream"])
	}

	// Reordering wrappers.json entries without content change must NOT invalidate the cache
	// (Python uses json.dumps(entries, sort_keys=True), so key order doesn't affect signature).
	e.get("/api/status")
	hit = e.net.count()
	// Read current content (with the "Alpha renamed" edit) and reorder it.
	raw, err := os.ReadFile(filepath.Join(e.dir, "wrappers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var current map[string]any
	if err := json.Unmarshal(raw, &current); err != nil {
		t.Fatal(err)
	}
	wrappers := current["wrappers"].(map[string]any)
	reordered := map[string]any{
		"beta":     wrappers["beta"],
		"alpha":    wrappers["alpha"],
		"opencode": wrappers["opencode"],
		"blackbox": wrappers["blackbox"],
	}
	writeWrappers(t, e.dir, reordered, nil)
	r = e.get("/api/status")
	if e.net.count() != hit {
		t.Fatalf("reordering entries invalidated cache unexpectedly (%d new probes)", e.net.count()-hit)
	}
	if c := findCard(t, r.json(t), "alpha"); c["upstream"] != "Alpha renamed" {
		t.Fatalf("stale snapshot after reorder: %v", c["upstream"])
	}
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_024_concurrent_callers_share_one_probe_set(t *testing.T) {
	chk := inv.Start()
	e := healthyEnv(t, nil)
	hold := make(chan struct{})
	e.net.gate = func(call) { <-hold }

	const callers = 12
	var wg sync.WaitGroup
	replies := make([]reply, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			replies[i] = e.get("/api/status")
		}(i)
	}
	waitUntil(t, 3*time.Second, "refresh in flight", func() bool { return e.net.count() > 0 })
	time.Sleep(100 * time.Millisecond) // let the other callers reach the flight
	close(hold)
	wg.Wait()
	// The fake clock does not move, so a caller that arrived after the refresh finished is a cache hit: either way
	// there is exactly one probe set, never callers x probeSet.
	if n := e.net.count(); n != probeSet {
		t.Fatalf("%d callers produced %d probes, want one set of %d", callers, n, probeSet)
	}
	for i, r := range replies {
		if r.Status != 200 || !bytes.Equal(r.Body, replies[0].Body) {
			t.Fatalf("caller %d: %d (body differs from caller 0: %v)", i, r.Status, !bytes.Equal(r.Body, replies[0].Body))
		}
	}
	e.srv.cache.mu.Lock()
	n := len(e.srv.cache.flights)
	e.srv.cache.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d flights left registered", n)
	}
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_024_probe_io_runs_outside_the_cache_mutex(t *testing.T) {
	chk := inv.Start()
	e := healthyEnv(t, nil)
	hold := make(chan struct{})
	var blocked int32
	e.net.gate = func(c call) {
		// Only one probe of the anonymous refresh is stuck (the poll pool is shared by every refresh, so a
		// refresh that parked all eight poll slots would starve the others exactly as in the original).
		if c.Header["authorization"] == nil && c.Port == 19811 && c.Path == "/health" {
			atomic.StoreInt32(&blocked, 1)
			<-hold
		}
	}
	done := make(chan reply, 1)
	go func() { done <- e.get("/api/status") }()
	waitUntil(t, 3*time.Second, "anonymous refresh blocked in probe I/O", func() bool { return atomic.LoadInt32(&blocked) == 1 })

	// The mutex is free while a refresh is blocked: TryLock must succeed...
	if !e.srv.cache.mu.TryLock() {
		t.Fatal("the cache mutex is held during probe I/O")
	}
	e.srv.cache.mu.Unlock()
	// ... and an unrelated scope completes its own refresh meanwhile.
	other := make(chan reply, 1)
	go func() { other <- e.get("/api/status", "Authorization", "Bearer other") }()
	select {
	case r := <-other:
		if r.Status != 200 {
			t.Fatalf("other scope: %d %s", r.Status, r.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a slow refresh serialised an unrelated caller")
	}
	close(hold)
	if r := <-done; r.Status != 200 {
		t.Fatalf("blocked refresh: %d %s", r.Status, r.Body)
	}
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_024_caller_cancellation_does_not_cancel_the_shared_refresh(t *testing.T) {
	chk := inv.Start()
	e := healthyEnv(t, nil)
	hold := make(chan struct{})
	e.net.gate = func(call) { <-hold }

	ctx1, cancel1 := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := e.srv.collect(ctx1, nil); first <- err }()
	waitUntil(t, 3*time.Second, "refresh started", func() bool { return e.net.count() > 0 })
	second := make(chan struct {
		b   []byte
		err error
	}, 1)
	go func() {
		b, err := e.srv.collect(context.Background(), nil)
		second <- struct {
			b   []byte
			err error
		}{b, err}
	}()
	time.Sleep(50 * time.Millisecond)
	cancel1()
	if err := <-first; err != context.Canceled {
		t.Fatalf("cancelled caller got %v", err)
	}
	close(hold)
	res := <-second
	if res.err != nil || !bytes.Contains(res.b, []byte(`"read_only":true`)) {
		t.Fatalf("surviving caller: %v %.100s", res.err, res.b)
	}
	if e.net.count() != probeSet {
		t.Fatalf("%d probes: the cancelled caller's departure restarted or split the refresh", e.net.count())
	}
	// The finished refresh populated the slot even though its first caller left.
	if _, err := e.srv.collect(context.Background(), nil); err != nil || e.net.count() != probeSet {
		t.Fatalf("slot not populated: %v (%d probes)", err, e.net.count())
	}
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_024_a_failed_refresh_is_not_cached_and_its_flight_is_removed(t *testing.T) {
	chk := inv.Start()
	w := fixtureWrappers()
	// A frozen registry entry with a port that is not an integer makes the model-plane snapshot raise (int()).
	w["model-registry"] = map[string]any{"status": "pending", "port": "abc"}
	e := newEnv(t, w, nil)
	healthyWrapper(e.net, 19811)
	healthyWrapper(e.net, 19812)
	r := e.get("/api/status")
	if r.Status != 500 {
		t.Fatalf("failing refresh = %d %s, want 500", r.Status, r.Body)
	}
	e.srv.cache.mu.Lock()
	flights, cached := len(e.srv.cache.flights), e.srv.cache.cached
	e.srv.cache.mu.Unlock()
	if flights != 0 || cached != nil {
		t.Fatalf("failed refresh left %d flights, cached=%v", flights, cached != nil)
	}
	// The error does not poison the key: once the file is fixed the very next call succeeds.
	delete(w, "model-registry")
	writeWrappers(t, e.dir, w, nil)
	if r := e.get("/api/status"); r.Status != 200 {
		t.Fatalf("after fix: %d %s", r.Status, r.Body)
	}
	chk.AssertQuiescent(t)
}
