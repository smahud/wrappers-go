// Parity: common/model/central_client.py:22-237 | MODEL-041, MODEL-042, MODEL-043, MODEL-062, CONTRACT-043
package regclient

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

type captured struct {
	Method string
	Path   string
	Header http.Header
	Body   string
}

// fakeRegistry is a real loopback HTTP server standing in for the central registry.
type fakeRegistry struct {
	srv    *httptest.Server
	mu     sync.Mutex
	reqs   []captured
	status int
	gate   chan struct{} // when non-nil every request waits on it (or the client going away)
	delay  time.Duration

	cur, max atomic.Int32
}

func newRegistry(t *testing.T) *fakeRegistry {
	t.Helper()
	f := &fakeRegistry{status: 200}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := f.cur.Add(1)
		for {
			m := f.max.Load()
			if n <= m || f.max.CompareAndSwap(m, n) {
				break
			}
		}
		defer f.cur.Add(-1)
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, captured{r.Method, r.URL.Path, r.Header.Clone(), string(body)})
		status, gate, delay := f.status, f.gate, f.delay
		f.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(status)
		io.WriteString(w, "{}")
	}))
	t.Cleanup(func() {
		f.mu.Lock()
		g := f.gate
		f.gate = nil
		f.mu.Unlock()
		_ = g
		f.srv.CloseClientConnections()
		f.srv.Close()
	})
	return f
}

func (f *fakeRegistry) setStatus(s int) { f.mu.Lock(); f.status = s; f.mu.Unlock() }
func (f *fakeRegistry) setGate(g chan struct{}) {
	f.mu.Lock()
	f.gate = g
	f.mu.Unlock()
}
func (f *fakeRegistry) hits() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.reqs) }
func (f *fakeRegistry) all() []captured {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]captured(nil), f.reqs...)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// quiesce registers the goroutine/fd baseline check LAST (cleanups run in reverse order).
func quiesce(t *testing.T) {
	t.Helper()
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })
}

func newClient(t *testing.T, cfg Config) *Client {
	t.Helper()
	c := New(cfg)
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}

func obs(model_ string) model.Observation {
	return model.NewObservation("nous", model_, model.CredentialFingerprint("key-1"), "available", 200, "OK", "", "https://u/v1/chat/completions")
}

func TestC_MODEL_041_config_headers_path_and_timeout(t *testing.T) {
	quiesce(t)
	reg := newRegistry(t)
	// trailing slashes stripped; token sent as Authorization Bearer; Content-Type always JSON
	c := newClient(t, Config{BaseURL: reg.srv.URL + "///", Token: "tok-123"})
	if !c.Enabled() {
		t.Fatal("client with a URL must be enabled")
	}
	if c.base != reg.srv.URL {
		t.Fatalf("base = %q", c.base)
	}
	if c.cfg.Timeout != 3*time.Second || DefaultTimeout != 3*time.Second {
		t.Fatalf("default total timeout = %v, want 3s", c.cfg.Timeout)
	}
	c.ScheduleObservationValue(obs("m1"))
	c.ScheduleCatalog("nous", []interface{}{mustObj(t, `{"id":"m1"}`)}, "runtime-catalog")
	waitFor(t, "two posts", func() bool { return reg.hits() == 2 })
	got := reg.all()
	if got[0].Method != "POST" || got[0].Path != "/internal/observations" || got[1].Method != "POST" || got[1].Path != "/internal/catalog" {
		t.Fatalf("requests = %+v", got)
	}
	for _, r := range got {
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content-type = %q", r.Header.Get("Content-Type"))
		}
		if r.Header.Get("Authorization") != "Bearer tok-123" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
	}

	// no token: no Authorization header at all
	reg2 := newRegistry(t)
	c2 := newClient(t, Config{BaseURL: reg2.srv.URL})
	c2.ScheduleObservationValue(obs("m1"))
	waitFor(t, "post", func() bool { return reg2.hits() == 1 })
	if _, has := reg2.all()[0].Header["Authorization"]; has {
		t.Fatal("Authorization sent without a token")
	}

	// ok iff 200 <= status < 300 (synchronous helpers)
	// (a high circuit threshold keeps the breaker out of this table: failures would otherwise open it)
	c3 := newClient(t, Config{BaseURL: reg2.srv.URL, CircuitThreshold: 1000})
	for _, status := range []int{200, 204, 299, 300, 401, 500, 200} {
		want := status >= 200 && status < 300
		reg2.setStatus(status)
		if got := c3.Observe(context.Background(), obs("m")); got != want {
			t.Errorf("status %d => ok=%v, want %v", status, got, want)
		}
	}
}

func TestC_MODEL_041_total_timeout_applies_to_each_post(t *testing.T) {
	quiesce(t)
	reg := newRegistry(t)
	reg.delay = 2 * time.Second
	c := newClient(t, Config{BaseURL: reg.srv.URL, Timeout: 150 * time.Millisecond, CircuitThreshold: 100})
	start := time.Now()
	ok := c.Observe(context.Background(), obs("m"))
	if ok || time.Since(start) > time.Second {
		t.Fatalf("slow registry: ok=%v after %v, want a failed post within the timeout", ok, time.Since(start))
	}
	if st := c.Stats(); st.FailedPosts != 1 || st.ConsecutiveFailures != 1 {
		t.Fatalf("stats after timeout = %+v", st)
	}
}

func TestC_MODEL_041_empty_url_is_local_only_mode(t *testing.T) {
	quiesce(t)
	c := newClient(t, Config{BaseURL: "", Token: "ignored"})
	if c.Enabled() {
		t.Fatal("empty URL must disable the client")
	}
	for i := 0; i < 5; i++ {
		c.ScheduleObservationValue(obs("m"))
		c.ScheduleObservation("nous", "m", "unknown", "available", 200, "OK", "", "ep")
		c.ScheduleCatalog("nous", nil, "runtime-catalog")
	}
	st := c.Stats()
	if st.Enabled || st.QueueDepth != 0 || st.DroppedObservations != 0 || st.WorkerRunning {
		t.Fatalf("disabled stats = %+v (every schedule_* is a no-op, nothing is even dropped)", st)
	}
	// a synchronous post on a disabled client is simply not ok
	if c.Observe(context.Background(), obs("m")) || c.IngestCatalog(context.Background(), "nous", nil, "r") {
		t.Fatal("disabled client posted")
	}
}

func TestC_MODEL_062_environment_contract_for_the_registry_link(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	// isolated/offline runs: both empty -> local-only mode
	env["MODEL_REGISTRY_URL"] = ""
	env["MODEL_REGISTRY_ADMIN_TOKEN"] = ""
	cfg, err := ConfigFromEnv(get)
	if err != nil {
		t.Fatal(err)
	}
	if New(cfg).Enabled() {
		t.Fatal("MODEL_REGISTRY_URL='' must keep the wrapper local-only")
	}
	// production: URL + shared token with the same env names as the registry
	env["MODEL_REGISTRY_URL"] = "http://127.0.0.1:9200/"
	env["MODEL_REGISTRY_ADMIN_TOKEN"] = "shared-token"
	cfg, _ = ConfigFromEnv(get)
	cl := New(cfg)
	defer cl.Close(context.Background())
	if !cl.Enabled() || cl.base != "http://127.0.0.1:9200" || cfg.Token != "shared-token" {
		t.Fatalf("production config = %+v base=%q", cfg, cl.base)
	}
	// an explicit constructor value wins over the environment, including the explicit empty string
	cfg.BaseURL = ""
	if New(cfg).Enabled() {
		t.Fatal("explicit empty BaseURL must win over the environment")
	}
	// defaults and env names of the queue, drain, breaker: ConfigFromEnv returns -1 sentinels,
	// New() applies defaults. Check the client after New().
	defCfg, _ := ConfigFromEnv(func(string) string { return "" })
	defClient := New(defCfg)
	defer defClient.Close(context.Background())
	st := defClient.Stats()
	if st.QueueLimit != 1000 || defClient.cfg.DrainTimeout != 5*time.Second || defClient.cfg.CircuitThreshold != 3 || defClient.cfg.CircuitCooldown != 30*time.Second {
		t.Fatalf("defaults after New = %+v", defClient.cfg)
	}
	env2 := map[string]string{"MODEL_REGISTRY_OBSERVATION_QUEUE": "7", "MODEL_REGISTRY_DRAIN_TIMEOUT_SEC": "0.5",
		"MODEL_REGISTRY_CIRCUIT_THRESHOLD": "9", "MODEL_REGISTRY_CIRCUIT_COOLDOWN_SEC": "11"}
	cfg2, err := ConfigFromEnv(func(k string) string { return env2[k] })
	if err != nil || cfg2.QueueLimit != 7 || cfg2.DrainTimeout != 500*time.Millisecond || cfg2.CircuitThreshold != 9 || cfg2.CircuitCooldown != 11*time.Second {
		t.Fatalf("env config = %+v, %v", cfg2, err)
	}
	// MODEL_REGISTRY_DRAIN_TIMEOUT_SEC has a minimum of 0
	cfg3, _ := ConfigFromEnv(func(k string) string {
		if k == "MODEL_REGISTRY_DRAIN_TIMEOUT_SEC" {
			return "-4"
		}
		return ""
	})
	if cfg3.DrainTimeout != 0 {
		t.Fatalf("negative drain = %v", cfg3.DrainTimeout)
	}
	// a set but non-numeric value is a startup error
	if _, err := ConfigFromEnv(func(k string) string {
		if k == "MODEL_REGISTRY_CIRCUIT_THRESHOLD" {
			return "three"
		}
		return ""
	}); err == nil {
		t.Fatal("non-numeric threshold accepted")
	}
	// token wiring between processes: the wrapper's header is exactly what the registry's auth compares against
	quiesce(t)
	reg := newRegistry(t)
	env3 := map[string]string{"MODEL_REGISTRY_URL": reg.srv.URL, "MODEL_REGISTRY_ADMIN_TOKEN": "shared-token"}
	cfg4, _ := ConfigFromEnv(func(k string) string { return env3[k] })
	c4 := newClient(t, cfg4)
	c4.ScheduleObservationValue(obs("m"))
	waitFor(t, "post", func() bool { return reg.hits() == 1 })
	if reg.all()[0].Header.Get("Authorization") != "Bearer shared-token" {
		t.Fatalf("auth header = %q", reg.all()[0].Header.Get("Authorization"))
	}
}

func TestC_MODEL_042_bounded_queue_drops_newest_and_counts(t *testing.T) {
	quiesce(t)
	reg := newRegistry(t)
	gate := make(chan struct{})
	reg.setGate(gate)
	c := newClient(t, Config{BaseURL: reg.srv.URL, QueueLimit: 5, Timeout: 30 * time.Second})
	c.ScheduleObservationValue(obs("m0"))
	waitFor(t, "worker busy with the first post", func() bool { return reg.hits() == 1 })
	for i := 1; i <= 8; i++ {
		c.ScheduleObservationValue(obs("m" + string(rune('0'+i))))
	}
	st := c.Stats()
	if st.QueueDepth != 5 || st.QueueLimit != 5 || st.DroppedObservations != 3 || !st.WorkerRunning || !st.Enabled {
		t.Fatalf("stats = %+v, want depth 5/5, 3 dropped (newest), worker running", st)
	}
	close(gate)
	waitFor(t, "queue delivered", func() bool { return reg.hits() == 6 })
	var order []string
	for _, r := range reg.all() {
		o, _ := jsonedit.Parse([]byte(r.Body))
		id, _ := o.Str("canonical_model_id")
		order = append(order, id)
	}
	want := []string{"nous/m0", "nous/m1", "nous/m2", "nous/m3", "nous/m4", "nous/m5"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("delivered %v, want FIFO %v (the newest m6..m8 dropped)", order, want)
	}
	if st := c.Stats(); st.DroppedObservations != 3 || st.FailedPosts != 0 {
		t.Fatalf("final stats = %+v", st)
	}
	// the stats dict keys and order surfaced under "model_registry" in /health
	if got := string(c.Stats().Obj().Bytes()); !strings.HasPrefix(got, `{"enabled":true,"queue_depth":`) ||
		!strings.Contains(got, `"queue_limit":5,"dropped_observations":3,"failed_posts":0,"consecutive_failures":0,"circuit_open":false,"worker_running":true}`) {
		t.Fatalf("stats dict = %s", got)
	}
}

func TestC_MODEL_042_one_worker_posts_serially(t *testing.T) {
	quiesce(t)
	reg := newRegistry(t)
	reg.delay = 5 * time.Millisecond
	c := newClient(t, Config{BaseURL: reg.srv.URL})
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				c.ScheduleObservationValue(obs("m"))
			} else {
				c.ScheduleCatalog("nous", []interface{}{}, "runtime-catalog")
			}
		}(i)
	}
	wg.Wait()
	waitFor(t, "all posts", func() bool { return reg.hits() == 40 })
	if m := reg.max.Load(); m != 1 {
		t.Fatalf("max concurrent posts at the registry = %d, want 1 (one worker, one shared queue)", m)
	}
}

func TestC_MODEL_042_circuit_breaker_open_halfopen_close(t *testing.T) {
	quiesce(t)
	reg := newRegistry(t)
	reg.setStatus(500)
	clk := newClock()
	c := newClient(t, Config{BaseURL: reg.srv.URL, Now: clk.Now, CircuitThreshold: 3, CircuitCooldown: 30 * time.Second})
	for i := 0; i < 3; i++ {
		c.ScheduleObservationValue(obs("m"))
	}
	waitFor(t, "3 failed posts", func() bool { return c.Stats().FailedPosts == 3 })
	st := c.Stats()
	if !st.CircuitOpen || st.ConsecutiveFailures != 3 {
		t.Fatalf("after 3 failures: %+v", st)
	}
	// while open the post returns False immediately: the item is discarded and NOT counted as a failed post
	c.ScheduleObservationValue(obs("m"))
	c.ScheduleObservationValue(obs("m"))
	waitFor(t, "discarded", func() bool { return c.Stats().QueueDepth == 0 })
	time.Sleep(50 * time.Millisecond)
	if reg.hits() != 3 {
		t.Fatalf("registry hits while open = %d, want 3 (no request)", reg.hits())
	}
	if st := c.Stats(); st.FailedPosts != 3 || st.DroppedObservations != 0 {
		t.Fatalf("discarded items must not count: %+v", st)
	}
	// still inside the cooldown
	clk.Advance(29 * time.Second)
	if !c.Stats().CircuitOpen {
		t.Fatal("circuit closed before the 30 s cooldown")
	}
	// after the cooldown a single further failure re-opens it (consecutive_failures is still >= threshold)
	clk.Advance(2 * time.Second)
	if c.Stats().CircuitOpen {
		t.Fatal("circuit still open after the cooldown")
	}
	c.ScheduleObservationValue(obs("m"))
	waitFor(t, "half-open probe", func() bool { return reg.hits() == 4 })
	waitFor(t, "re-open", func() bool { return c.Stats().CircuitOpen })
	if st := c.Stats(); st.FailedPosts != 4 || st.ConsecutiveFailures != 4 {
		t.Fatalf("after half-open failure: %+v", st)
	}
	// a success after the next cooldown resets the streak and closes the circuit
	clk.Advance(31 * time.Second)
	reg.setStatus(200)
	c.ScheduleObservationValue(obs("m"))
	waitFor(t, "success post", func() bool { return reg.hits() == 5 })
	waitFor(t, "closed", func() bool { st := c.Stats(); return !st.CircuitOpen && st.ConsecutiveFailures == 0 })
}

func TestC_MODEL_042_transport_errors_count_like_non_2xx(t *testing.T) {
	quiesce(t)
	// a port that nothing listens on
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	clk := newClock()
	c := newClient(t, Config{BaseURL: "http://" + addr, Now: clk.Now, CircuitThreshold: 3, CircuitCooldown: 30 * time.Second})
	for i := 0; i < 4; i++ {
		c.ScheduleObservationValue(obs("m"))
	}
	waitFor(t, "3 transport failures open the circuit", func() bool { st := c.Stats(); return st.FailedPosts >= 3 && st.CircuitOpen })
	waitFor(t, "queue empty", func() bool { return c.Stats().QueueDepth == 0 })
	if st := c.Stats(); st.FailedPosts != 3 {
		t.Fatalf("4th item must be discarded by the open circuit, failed_posts = %d", st.FailedPosts)
	}
}

func TestC_MODEL_042_close_drains_within_window_and_counts_leftovers(t *testing.T) {
	quiesce(t)
	// a) healthy registry: everything queued is delivered before Close returns
	reg := newRegistry(t)
	c := New(Config{BaseURL: reg.srv.URL, DrainTimeout: 5 * time.Second})
	for i := 0; i < 20; i++ {
		c.ScheduleObservationValue(obs("m"))
	}
	c.Close(context.Background())
	if reg.hits() != 20 || c.Stats().DroppedObservations != 0 || c.Stats().WorkerRunning {
		t.Fatalf("drain: hits=%d stats=%+v", reg.hits(), c.Stats())
	}

	// b) hung registry: Close waits only DrainTimeout, cancels the worker, counts the in-flight and queued leftovers
	reg2 := newRegistry(t)
	reg2.setGate(make(chan struct{}))
	c2 := New(Config{BaseURL: reg2.srv.URL, DrainTimeout: 200 * time.Millisecond, Timeout: 30 * time.Second})
	c2.ScheduleObservationValue(obs("m0"))
	waitFor(t, "first post in flight", func() bool { return reg2.hits() == 1 })
	for i := 0; i < 4; i++ {
		c2.ScheduleObservationValue(obs("m"))
	}
	start := time.Now()
	c2.Close(context.Background())
	el := time.Since(start)
	if el < 150*time.Millisecond || el > 3*time.Second {
		t.Fatalf("Close took %v, want ~DrainTimeout (200ms)", el)
	}
	st := c2.Stats()
	if st.DroppedObservations != 5 || st.QueueDepth != 0 || st.WorkerRunning {
		t.Fatalf("leftovers must be counted as dropped (1 in flight + 4 queued): %+v", st)
	}
	c2.Close(context.Background()) // idempotent

	// c) DrainTimeout 0: no waiting at all
	reg3 := newRegistry(t)
	reg3.setGate(make(chan struct{}))
	c3 := New(Config{BaseURL: reg3.srv.URL, DrainTimeout: 0, Timeout: 30 * time.Second})
	c3.ScheduleObservationValue(obs("m0"))
	waitFor(t, "in flight", func() bool { return reg3.hits() == 1 })
	c3.ScheduleObservationValue(obs("m"))
	start = time.Now()
	c3.Close(context.Background())
	if time.Since(start) > time.Second {
		t.Fatalf("Close with zero drain took %v", time.Since(start))
	}
	if c3.Stats().DroppedObservations != 2 {
		t.Fatalf("dropped = %d, want 2", c3.Stats().DroppedObservations)
	}

	// d) a cancelled caller context cuts the wait short
	reg4 := newRegistry(t)
	reg4.setGate(make(chan struct{}))
	c4 := New(Config{BaseURL: reg4.srv.URL, DrainTimeout: time.Minute, Timeout: 30 * time.Second})
	c4.ScheduleObservationValue(obs("m0"))
	waitFor(t, "in flight", func() bool { return reg4.hits() == 1 })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start = time.Now()
	c4.Close(ctx)
	if time.Since(start) > 3*time.Second {
		t.Fatalf("Close ignored its context: %v", time.Since(start))
	}
}

func TestC_MODEL_042_send_after_close_cannot_panic_and_is_counted(t *testing.T) {
	quiesce(t)
	reg := newRegistry(t)
	c := New(Config{BaseURL: reg.srv.URL, DrainTimeout: time.Second})
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				c.ScheduleObservationValue(obs("m"))
				c.ScheduleCatalog("nous", nil, "runtime-catalog")
				_ = c.Stats()
			}
		}()
	}
	time.Sleep(30 * time.Millisecond)
	c.Close(context.Background())
	before := c.Stats().DroppedObservations
	time.Sleep(20 * time.Millisecond)
	close(stop)
	wg.Wait()
	after := c.Stats()
	if after.DroppedObservations <= before {
		t.Fatalf("schedules after Close must be counted as dropped: %d -> %d", before, after.DroppedObservations)
	}
	if after.QueueDepth != 0 || after.WorkerRunning {
		t.Fatalf("closed client has residue: %+v", after)
	}
	// and a sync post after Close does nothing
	if c.Observe(context.Background(), obs("m")) {
		t.Fatal("post after Close succeeded")
	}
}

func mustObj(t *testing.T, doc string) *jsonedit.Obj {
	t.Helper()
	o, err := jsonedit.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestC_MODEL_043_observation_and_catalog_payload_shapes(t *testing.T) {
	quiesce(t)
	reg := newRegistry(t)
	c := newClient(t, Config{BaseURL: reg.srv.URL})
	rawKey := "nvapi-RAWKEYMATERIAL1234567890"
	scope := model.CredentialFingerprint(rawKey)
	// the prefix is added only when missing (case-sensitive startswith)
	c.ScheduleObservation("nvidia", "meta/llama-3", scope, "available", 200, "OK",
		"upstream said: Bearer abcDEF123 and "+rawKey, "https://integrate.api.nvidia.com/v1/chat/completions")
	c.ScheduleObservation("nvidia", "nvidia/already-prefixed", "unknown", "key_rate_limited", 429, "RATE", `{"detail":"slow","messages":[{"content":"SECRET PROMPT"}]}`, "/v1/chat/completions")
	c.ScheduleObservation("nvidia", "NVIDIA/upper", scope, "available", 200, "OK", "", "ep")
	models := []interface{}{
		mustObj(t, `{"id":"a/b","owned_by":"x","vendor_field":{"k":[1,2,3]},"context_metadata":{"source":"https://u/v1/models","status":"known","context_window":8192}}`),
	}
	c.ScheduleCatalog("nvidia", models, RevisionRuntime)
	waitFor(t, "4 posts", func() bool { return reg.hits() == 4 })
	reqs := reg.all()

	if want := `{"provider": "nvidia", "canonical_model_id": "nvidia/meta/llama-3", "account_scope_hash": "` + scope +
		`", "state": "available", "http_status": 200, "reason_code": "OK", "reason_detail": `; !strings.HasPrefix(reqs[0].Body, want) {
		t.Fatalf("observation body = %s", reqs[0].Body)
	}
	if !strings.HasSuffix(reqs[0].Body, `, "endpoint": "https://integrate.api.nvidia.com/v1/chat/completions"}`) {
		t.Fatalf("observation tail = %s", reqs[0].Body)
	}
	for _, r := range reqs[:3] {
		if strings.Contains(r.Body, rawKey) || strings.Contains(r.Body, "abcDEF123") || strings.Contains(r.Body, "SECRET PROMPT") {
			t.Fatalf("credential or prompt leaked in %s", r.Body)
		}
	}
	// reason_detail is sanitize_error_detail(detail), i.e. a JSON-encoded string
	o0, _ := jsonedit.Parse([]byte(reqs[0].Body))
	detail, _ := o0.Str("reason_detail")
	if detail != model.SanitizeErrorDetail("upstream said: Bearer abcDEF123 and "+rawKey, 4000) || !strings.Contains(detail, "[REDACTED]") {
		t.Fatalf("reason_detail = %q", detail)
	}
	if got, _ := o0.Str("account_scope_hash"); got != scope || len(got) != 24 {
		t.Fatalf("account_scope_hash = %q", got)
	}
	if keys := strings.Join(o0.Keys(), ","); keys != "provider,canonical_model_id,account_scope_hash,state,http_status,reason_code,reason_detail,endpoint" {
		t.Fatalf("keys = %s", keys)
	}
	o1, _ := jsonedit.Parse([]byte(reqs[1].Body))
	if id, _ := o1.Str("canonical_model_id"); id != "nvidia/already-prefixed" {
		t.Fatalf("canonical id = %q (must not be double-prefixed)", id)
	}
	if st, _ := o1.Str("reason_detail"); !strings.Contains(st, "[REDACTED]") {
		t.Fatalf("prompt content must be redacted: %s", st)
	}
	o2, _ := jsonedit.Parse([]byte(reqs[2].Body))
	if id, _ := o2.Str("canonical_model_id"); id != "nvidia/NVIDIA/upper" {
		t.Fatalf("startswith is case-sensitive: %q", id)
	}

	// catalog body: {provider, models: [full entries incl. context_metadata, unknown fields intact], revision}
	want := `{"provider": "nvidia", "models": [{"id": "a/b", "owned_by": "x", "vendor_field": {"k": [1, 2, 3]}, ` +
		`"context_metadata": {"source": "https://u/v1/models", "status": "known", "context_window": 8192}}], "revision": "runtime-catalog"}`
	if reqs[3].Path != "/internal/catalog" || reqs[3].Body != want {
		t.Fatalf("catalog body = %s\nwant %s", reqs[3].Body, want)
	}
	if RevisionRuntime != "runtime-catalog" {
		t.Fatal("revision label")
	}
	// the helpers used by the wrapper to build bodies agree with what went over the wire
	b, err := CatalogBody("nvidia", models, RevisionRuntime)
	if err != nil || string(b) != want {
		t.Fatalf("CatalogBody = %s, %v", b, err)
	}
}

func TestC_CONTRACT_043_registry_outage_never_delays_the_caller(t *testing.T) {
	quiesce(t)
	// (a) a registry that accepts and then hangs forever
	reg := newRegistry(t)
	reg.setGate(make(chan struct{}))
	c := newClient(t, Config{BaseURL: reg.srv.URL, Timeout: 30 * time.Second, QueueLimit: 50, DrainTimeout: 50 * time.Millisecond})
	start := time.Now()
	for i := 0; i < 5000; i++ {
		c.ScheduleObservation("nous", "m", "unknown", "available", 200, "OK", "d", "ep")
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("5000 schedules against a hung registry took %v; recording must never be awaited", el)
	}
	if st := c.Stats(); st.QueueDepth > 50 || st.DroppedObservations < 4000 {
		t.Fatalf("bounded queue: %+v", st)
	}

	// (b) an unavailable registry (closed port): the breaker opens, schedules stay O(1)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	c2 := newClient(t, Config{BaseURL: "http://" + addr, CircuitThreshold: 3, CircuitCooldown: 30 * time.Second})
	var worst time.Duration
	for i := 0; i < 2000; i++ {
		s := time.Now()
		c2.ScheduleObservation("nous", "m", "unknown", "available", 200, "OK", "d", "ep")
		if d := time.Since(s); d > worst {
			worst = d
		}
	}
	if worst > 200*time.Millisecond {
		t.Fatalf("slowest schedule call = %v", worst)
	}
	waitFor(t, "breaker opened", func() bool { return c2.Stats().CircuitOpen })
}
