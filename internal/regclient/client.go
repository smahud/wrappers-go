// Parity: common/model/central_client.py:22-237 | MODEL-041, MODEL-042, MODEL-043, MODEL-062, CONTRACT-043
// Package regclient is the wrapper's WRITE-ONLY sink to the central model registry: catalog and observation posts
// (POST /internal/catalog, POST /internal/observations) through one bounded queue, one worker goroutine and a
// circuit breaker. It never blocks or fails an inference request: Schedule* are non-blocking, a full queue drops the
// newest item (counted), an open circuit discards items, and Close drains within a fixed window and counts what is
// left. The wrapper never reads from the registry over HTTP (MODEL-040); it keeps its own local profiles.
package regclient

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// Defaults of ModelRegistryClient.
const (
	DefaultTimeout          = 3 * time.Second
	DefaultQueueLimit       = 1000
	DefaultDrainTimeout     = 5 * time.Second
	DefaultCircuitThreshold = 3
	DefaultCircuitCooldown  = 30 * time.Second

	// RevisionRuntime is the revision label of every catalog refresh push.
	RevisionRuntime = "runtime-catalog"

	pathCatalog      = "/internal/catalog"
	pathObservations = "/internal/observations"
)

// Config configures a Client.
type Config struct {
	// BaseURL is MODEL_REGISTRY_URL; trailing slashes are stripped; empty disables the client (local-only mode).
	BaseURL string
	// Token is MODEL_REGISTRY_ADMIN_TOKEN, sent as "Authorization: Bearer <token>" only when non-empty.
	Token string
	// Timeout is the total timeout of one post (3 s).
	Timeout time.Duration
	// QueueLimit bounds the shared queue (MODEL_REGISTRY_OBSERVATION_QUEUE, 1000); <= 0 means unbounded like
	// asyncio.Queue(maxsize=0).
	QueueLimit int
	// DrainTimeout is MODEL_REGISTRY_DRAIN_TIMEOUT_SEC (5 s, minimum 0).
	DrainTimeout time.Duration
	// CircuitThreshold / CircuitCooldown are MODEL_REGISTRY_CIRCUIT_THRESHOLD (3) / _COOLDOWN_SEC (30).
	CircuitThreshold int
	CircuitCooldown  time.Duration
	// Now is the clock (tests inject a fake); nil means time.Now.
	Now func() time.Time
	// Logf receives diagnostics (optional); it never receives payloads or credentials.
	Logf func(format string, args ...interface{})
}

// ConfigFromEnv reads the MODEL_REGISTRY_* variables through env. A set value that does not parse is a startup
// error (the original raises ValueError while constructing the client); an unset or empty value takes the default.
// Fields can be overridden afterwards: an explicit BaseURL or Token, including the empty string, wins over the
// environment, as constructor arguments do in the original.
// Sentinel value -1 means "unset, use default in New()". Explicit 0 is a valid value (unbounded queue, immediate
// circuit open, zero cooldown, zero drain).
func ConfigFromEnv(env func(string) string) (Config, error) {
	get := func(name string) string {
		if env == nil {
			return ""
		}
		return env(name)
	}
	cfg := Config{
		BaseURL:          get("MODEL_REGISTRY_URL"),
		Token:            get("MODEL_REGISTRY_ADMIN_TOKEN"),
		Timeout:          DefaultTimeout,
		QueueLimit:       -1, // sentinel: unset
		DrainTimeout:     -1, // sentinel: unset
		CircuitThreshold: -1, // sentinel: unset
		CircuitCooldown:  -1, // sentinel: unset
	}
	var firstErr error
	bad := func(name, v string) {
		if firstErr == nil {
			firstErr = fmt.Errorf("regclient: %s=%q is not a number", name, v)
		}
	}
	if v := get("MODEL_REGISTRY_OBSERVATION_QUEUE"); model.PyStrip(v) != "" {
		if n, ok := parseInt(v); ok {
			cfg.QueueLimit = n
		} else {
			bad("MODEL_REGISTRY_OBSERVATION_QUEUE", v)
		}
	}
	if v := get("MODEL_REGISTRY_DRAIN_TIMEOUT_SEC"); model.PyStrip(v) != "" {
		if f, ok := parseFloat(v); ok {
			if f < 0 {
				f = 0
			}
			cfg.DrainTimeout = time.Duration(f * float64(time.Second))
		} else {
			bad("MODEL_REGISTRY_DRAIN_TIMEOUT_SEC", v)
		}
	}
	if v := get("MODEL_REGISTRY_CIRCUIT_THRESHOLD"); model.PyStrip(v) != "" {
		if n, ok := parseInt(v); ok {
			cfg.CircuitThreshold = n
		} else {
			bad("MODEL_REGISTRY_CIRCUIT_THRESHOLD", v)
		}
	}
	if v := get("MODEL_REGISTRY_CIRCUIT_COOLDOWN_SEC"); model.PyStrip(v) != "" {
		if n, ok := parseInt(v); ok {
			cfg.CircuitCooldown = time.Duration(n) * time.Second
			// n <= 0 is a valid explicit value (zero cooldown = immediate retry), not a sentinel.
		} else {
			bad("MODEL_REGISTRY_CIRCUIT_COOLDOWN_SEC", v)
		}
	}
	return cfg, firstErr
}

func parseInt(s string) (int, bool) {
	s = model.PyStrip(s)
	if s == "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

func parseFloat(s string) (float64, bool) {
	s = model.PyStrip(s)
	if s == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

type item struct {
	path string
	body []byte
}

// Client is the registry sink. Create it with New; stop it with Close. All methods are safe for concurrent use.
type Client struct {
	cfg  Config
	base string
	now  func() time.Time
	http *http.Client
	tr   *http.Transport

	mu            sync.Mutex
	queue         []item
	pending       int // queued + in-flight (queue.join() accounting)
	stopping      bool
	closed        bool
	workerRunning bool
	wcancel       context.CancelFunc
	wdone         chan struct{}
	progress      chan struct{} // signalled after every finished item (Close waits on it)
	wake          chan struct{} // signalled when an item is queued
	dropped       int64
	failed        int64
	consecutive   int
	openUntil     time.Time
}

// New builds a Client. It starts no goroutine until the first item is accepted.
// Sentinel value -1 (for int and time.Duration) means "unset, use default". Explicit 0 is a valid value.
func New(cfg Config) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.QueueLimit == -1 {
		cfg.QueueLimit = DefaultQueueLimit
	}
	if cfg.CircuitThreshold == -1 {
		cfg.CircuitThreshold = DefaultCircuitThreshold
	}
	if cfg.CircuitCooldown == -1 {
		cfg.CircuitCooldown = DefaultCircuitCooldown
	}
	if cfg.DrainTimeout == -1 {
		cfg.DrainTimeout = DefaultDrainTimeout
	}
	// Negative DrainTimeout (explicit) is clamped to 0 (no wait).
	if cfg.DrainTimeout < 0 {
		cfg.DrainTimeout = 0
	}
	c := &Client{cfg: cfg, now: cfg.Now, progress: make(chan struct{}, 1), wake: make(chan struct{}, 1)}
	if c.now == nil {
		c.now = time.Now
	}
	c.base = strings.TrimRight(cfg.BaseURL, "/")
	// aiohttp ignores the proxy environment by default: neither does the sink.
	c.tr = &http.Transport{Proxy: nil, MaxIdleConns: 2, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}
	c.http = &http.Client{Transport: c.tr, Timeout: cfg.Timeout}
	return c
}

// Enabled reports whether a registry URL is configured (an empty URL is local-only mode: every Schedule* is a
// no-op).
func (c *Client) Enabled() bool { return c.base != "" }

func (c *Client) headers(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
}

// CatalogBody is the JSON body of POST /internal/catalog: {"provider", "models", "revision"}.
func CatalogBody(provider string, models []interface{}, revision string) ([]byte, error) {
	return model.CatalogPayload(provider, models, revision).Encode(jsonedit.PyDefault)
}

// ObservationBody is the JSON body of POST /internal/observations.
func ObservationBody(o model.Observation) ([]byte, error) {
	return o.Payload().Encode(jsonedit.PyDefault)
}

// ScheduleCatalog queues a catalog sync so discovery responses never wait on the control plane. models are the
// full catalog entries (including context_metadata); revision is "runtime-catalog" for every refresh.
func (c *Client) ScheduleCatalog(provider string, models []interface{}, revision string) {
	if !c.Enabled() {
		return
	}
	body, err := CatalogBody(provider, models, revision)
	if err != nil {
		c.countDropped()
		return
	}
	c.schedule(item{path: pathCatalog, body: body})
}

// ScheduleObservation queues a bounded, non-blocking observation. The model id is canonicalised to
// "<provider>/<id>" and the reason detail sanitized before it can leave the process; the account scope is the
// 24-hex credential fingerprint (or "unknown"), never the credential.
func (c *Client) ScheduleObservation(provider, modelID, accountScopeHash, state string, status int, reasonCode, reasonDetail, endpoint string) {
	if !c.Enabled() {
		return
	}
	c.ScheduleObservationValue(model.NewObservation(provider, modelID, accountScopeHash, state, status, reasonCode, reasonDetail, endpoint))
}

// ScheduleObservationValue queues an already built observation (its ReasonDetail must be sanitized, as
// model.NewObservation does).
func (c *Client) ScheduleObservationValue(o model.Observation) {
	if !c.Enabled() {
		return
	}
	body, err := ObservationBody(o)
	if err != nil {
		c.countDropped()
		return
	}
	c.schedule(item{path: pathObservations, body: body})
}

func (c *Client) countDropped() {
	c.mu.Lock()
	c.dropped++
	c.mu.Unlock()
}

// schedule never blocks: stopping/closed -> dropped; full queue -> dropped (newest); else enqueue and make sure
// the single worker runs.
func (c *Client) schedule(it item) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopping || c.closed {
		c.dropped++
		return
	}
	if c.cfg.QueueLimit > 0 && len(c.queue) >= c.cfg.QueueLimit {
		c.dropped++
		return
	}
	c.queue = append(c.queue, it)
	c.pending++
	c.startWorkerLocked()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// startWorkerLocked starts the one worker if it is not running. c.mu must be held.
func (c *Client) startWorkerLocked() {
	if c.workerRunning || c.closed {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.wcancel = cancel
	c.wdone = make(chan struct{})
	c.workerRunning = true
	go c.worker(ctx, c.wdone)
}

func (c *Client) worker(ctx context.Context, done chan struct{}) {
	defer func() {
		c.mu.Lock()
		c.workerRunning = false
		c.mu.Unlock()
		close(done)
	}()
	for {
		it, ok := c.pop(ctx)
		if !ok {
			return
		}
		cancelled := c.process(ctx, it)
		c.mu.Lock()
		c.pending--
		c.mu.Unlock()
		select {
		case c.progress <- struct{}{}:
		default:
		}
		if cancelled {
			return
		}
	}
}

// pop waits for the next item or for ctx to end.
func (c *Client) pop(ctx context.Context) (item, bool) {
	for {
		c.mu.Lock()
		if ctx.Err() != nil {
			c.mu.Unlock()
			return item{}, false
		}
		if len(c.queue) > 0 {
			it := c.queue[0]
			c.queue[0] = item{}
			c.queue = c.queue[1:]
			c.mu.Unlock()
			return it, true
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return item{}, false
		case <-c.wake:
		}
	}
}

// process posts one item; it reports true when the context was cancelled mid-post (the item is then counted as
// dropped, like CancelledError in the original worker).
func (c *Client) process(ctx context.Context, it item) (cancelled bool) {
	ok, cancelled := c.post(ctx, it.path, it.body)
	_ = ok
	if cancelled {
		c.countDropped()
	}
	return cancelled
}

// post is _post: false immediately while the circuit is open (the item is discarded, not counted as a failed
// post); 2xx resets the failure streak and closes the circuit; a non-2xx status or a transport error counts as a
// failed post and opens the circuit for the cooldown once the streak reaches the threshold. After the cooldown the
// streak is still at the threshold, so one further failure re-opens it immediately.
func (c *Client) post(ctx context.Context, path string, body []byte) (ok, cancelled bool) {
	c.mu.Lock()
	if c.now().Before(c.openUntil) {
		c.mu.Unlock()
		return false, false
	}
	closed := c.closed
	c.mu.Unlock()
	if !c.Enabled() || closed {
		return false, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err == nil {
		c.headers(req)
		var resp *http.Response
		resp, err = c.http.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			ok = resp.StatusCode >= 200 && resp.StatusCode < 300
			c.mu.Lock()
			if ok {
				c.consecutive = 0
				c.openUntil = time.Time{}
			} else {
				c.failed++
				c.consecutive++
			}
			c.openIfThresholdLocked()
			c.mu.Unlock()
			return ok, false
		}
	}
	if ctx.Err() != nil {
		return false, true
	}
	c.mu.Lock()
	c.failed++
	c.consecutive++
	c.openIfThresholdLocked()
	c.mu.Unlock()
	return false, false
}

func (c *Client) openIfThresholdLocked() {
	if c.consecutive >= c.cfg.CircuitThreshold {
		c.openUntil = c.now().Add(c.cfg.CircuitCooldown)
	}
}

// IngestCatalog posts a catalog synchronously (awaited, still circuit-broken and bounded by the post timeout).
func (c *Client) IngestCatalog(ctx context.Context, provider string, models []interface{}, revision string) bool {
	body, err := CatalogBody(provider, models, revision)
	if err != nil {
		return false
	}
	ok, _ := c.post(ctx, pathCatalog, body)
	return ok
}

// Observe posts one observation synchronously.
func (c *Client) Observe(ctx context.Context, o model.Observation) bool {
	body, err := ObservationBody(o)
	if err != nil {
		return false
	}
	ok, _ := c.post(ctx, pathObservations, body)
	return ok
}

// Stats is the stats() dict surfaced under "model_registry" in the wrapper /health.
type Stats struct {
	Enabled             bool
	QueueDepth          int
	QueueLimit          int
	DroppedObservations int64
	FailedPosts         int64
	ConsecutiveFailures int
	CircuitOpen         bool
	WorkerRunning       bool
}

// Stats returns a consistent snapshot of the counters.
func (c *Client) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Stats{
		Enabled: c.Enabled(), QueueDepth: len(c.queue), QueueLimit: c.cfg.QueueLimit,
		DroppedObservations: c.dropped, FailedPosts: c.failed, ConsecutiveFailures: c.consecutive,
		CircuitOpen: c.now().Before(c.openUntil), WorkerRunning: c.workerRunning,
	}
}

// Obj renders the stats dict in the original's key order.
func (s Stats) Obj() *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("enabled", s.Enabled)
	_ = o.Set("queue_depth", s.QueueDepth)
	_ = o.Set("queue_limit", s.QueueLimit)
	_ = o.Set("dropped_observations", s.DroppedObservations)
	_ = o.Set("failed_posts", s.FailedPosts)
	_ = o.Set("consecutive_failures", s.ConsecutiveFailures)
	_ = o.Set("circuit_open", s.CircuitOpen)
	_ = o.Set("worker_running", s.WorkerRunning)
	return o
}

// Close stops the client: new items are dropped (counted), the queue is drained for at most DrainTimeout (and ctx),
// the worker is cancelled and joined, whatever is still queued (and the cancelled in-flight post) is counted as
// dropped and idle connections are closed. It never panics for a Schedule* racing with it, and is idempotent.
func (c *Client) Close(ctx context.Context) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.stopping = true
	// schedule_* can run right before shutdown; still process whatever is queued.
	if len(c.queue) > 0 && !c.workerRunning {
		c.startWorkerLocked()
	}
	haveWorker := c.workerRunning
	c.mu.Unlock()

	if haveWorker && c.cfg.DrainTimeout > 0 {
		timer := time.NewTimer(c.cfg.DrainTimeout)
		defer timer.Stop()
	wait:
		for {
			c.mu.Lock()
			pending := c.pending
			c.mu.Unlock()
			if pending == 0 {
				break
			}
			select {
			case <-c.progress:
			case <-timer.C:
				break wait
			case <-ctx.Done():
				break wait
			case <-time.After(20 * time.Millisecond):
			}
		}
	}

	c.mu.Lock()
	cancel, done := c.wcancel, c.wdone
	running := c.workerRunning
	c.mu.Unlock()
	if running && cancel != nil {
		cancel()
		<-done
	}
	c.mu.Lock()
	c.dropped += int64(len(c.queue))
	c.pending -= len(c.queue)
	c.queue = nil
	c.closed = true
	c.mu.Unlock()
	c.tr.CloseIdleConnections()
}
