// Parity: common/model_catalog.py:20-131 | MODEL-048, MODEL-049, MODEL-050, RESPONSES-047
// Package catalog is the wrapper-side provider catalog: CachedModelCatalog (single-flight refresh,
// stale-while-revalidate, last-good retention), the discovery list builders (limit aliases, alias rows, routing
// metadata, FREE_ONLY filter) and the optional background context probe.
//
// Nothing here talks to the central registry except through the write-only regclient sink, and nothing here ever
// delays an inference request: a stale catalog is served immediately while ONE refresh runs in the background.
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/modelstore"
)

// Fetch downloads the provider's model list: the elements of its "data" array, raw (entries that are not objects
// with an id are ignored by the refresh, exactly like the original). It must honour ctx.
type Fetch func(ctx context.Context) ([]json.RawMessage, error)

// Store is the persistence the catalog needs; *modelstore.StateStore implements it.
type Store interface {
	Provider() string
	GetCatalog(freshOnly bool) ([]*jsonedit.Obj, error)
	UpsertCatalog(entries []model.CatalogEntry, source string, ttlSec int64, retireAbsent bool) ([]string, error)
	RecordCatalogAttempt(source string) error
	RecordCatalogSuccess(source string, count int) error
	RecordCatalogFailure(source, code, detail string) error
	CatalogStatus() (modelstore.CatalogStatus, error)
	CatalogAgeSec() (float64, bool, error)
}

// Registry is the local model registry the catalog feeds; *model.Local implements it.
type Registry interface {
	RegisterCatalog(entries []model.CatalogEntry, revision string) ([]string, error)
}

// Sink is the write-only central registry sink; *regclient.Client implements it. May be nil.
type Sink interface {
	ScheduleCatalog(provider string, models []interface{}, revision string)
}

// Revision labels of the registry registrations.
const (
	RevisionRuntime = "runtime-catalog"
	RevisionCached  = "cached-catalog"
)

// MinTTLSec is the floor of the catalog TTL (max(60, ttl)).
const MinTTLSec = 60

// Refresh failures with the class names the original records as last_error.code.
var (
	ErrNoModels      = &NamedError{Name: "ValueError", Msg: "catalog contains no models"}
	ErrNoValidModels = &NamedError{Name: "ValueError", Msg: "catalog contains no valid model records"}
)

// NamedError is an error that carries the Python exception class name recorded in the catalog status.
type NamedError struct{ Name, Msg string }

func (e *NamedError) Error() string { return e.Msg }

// PyName is the exception class name (type(exc).__name__).
func (e *NamedError) PyName() string { return e.Name }

// ErrorCode is the last_error.code recorded for a failed refresh: the PyName of the error when it has one,
// "TimeoutError" for deadline errors, "OSError" for network/OS errors, else "Exception".
func ErrorCode(err error) string {
	var n interface{ PyName() string }
	if errors.As(err, &n) {
		return n.PyName()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "TimeoutError"
	}
	var ne net.Error
	var ue *url.Error
	var pe *os.PathError
	var se syscall.Errno
	if errors.As(err, &ne) || errors.As(err, &ue) || errors.As(err, &pe) || errors.As(err, &se) {
		return "OSError"
	}
	return "Exception"
}

type lastError struct{ code string }

// Catalog is CachedModelCatalog.
type Catalog struct {
	store  Store
	reg    Registry
	sink   Sink
	source string
	ttlSec float64
	now    func() time.Time
	logf   func(format string, args ...interface{})
	sleep  func(ctx context.Context, d time.Duration) bool

	lock chan struct{} // the asyncio.Lock of the original: one refresh at a time, waiters honour their ctx

	mu          sync.Mutex
	models      []*jsonedit.Obj
	loaded      bool
	lastAttempt time.Time
	hasAttempt  bool
	generation  uint64
	refreshing  bool
	lastErr     *lastError
	closed      bool
	bgRunning   bool
	bgCancel    context.CancelFunc
	bgWG        sync.WaitGroup
}

// Options configures New.
type Options struct {
	// Now is the clock; nil means time.Now. Refresh throttling uses it for "elapsed since the last attempt".
	Now func() time.Time
	// Logf receives warnings (never fetched content).
	Logf func(format string, args ...interface{})
	// Sleep waits d or until ctx ends (false when ctx ended); nil means a real timer. RunLoop uses it, so tests drive
	// the refresh cadence with a fake clock.
	Sleep func(ctx context.Context, d time.Duration) bool
}

// New builds the catalog of one provider. source is the catalog source label ("<base>/v1/models" for Nous,
// "<base>/models" for OpenRouter); ttlSec is floored at 60.
func New(store Store, reg Registry, sink Sink, source string, ttlSec float64, opts Options) *Catalog {
	if ttlSec < MinTTLSec {
		ttlSec = MinTTLSec
	}
	c := &Catalog{store: store, reg: reg, sink: sink, source: source, ttlSec: ttlSec, now: opts.Now, logf: opts.Logf,
		lock: make(chan struct{}, 1)}
	if c.now == nil {
		c.now = time.Now
	}
	if c.logf == nil {
		c.logf = func(string, ...interface{}) {}
	}
	c.sleep = opts.Sleep
	if c.sleep == nil {
		c.sleep = sleepCtx
	}
	return c
}

// Source is the catalog source label.
func (c *Catalog) Source() string { return c.source }

// TTLSec is the effective freshness window.
func (c *Catalog) TTLSec() float64 { return c.ttlSec }

// sourceOf is entry["context_metadata"]["source"] for an object entry.
func sourceOf(o *jsonedit.Obj) (string, bool) {
	cm, ok := o.Obj("context_metadata")
	if !ok {
		return "", false
	}
	return cm.Str("source")
}

func hasID(o *jsonedit.Obj) bool {
	raw, ok := o.Get("id")
	return ok && model.PyTruthy(raw)
}

func cloneAll(in []*jsonedit.Obj) []*jsonedit.Obj {
	out := make([]*jsonedit.Obj, len(in))
	for i, o := range in {
		out[i] = o.Clone()
	}
	return out
}

func entriesOf(models []*jsonedit.Obj) []model.CatalogEntry {
	out := make([]model.CatalogEntry, len(models))
	for i, m := range models {
		out[i] = model.ObjectEntry(m)
	}
	return out
}

// Snapshot returns a deep copy of the cached catalog (a caller can never corrupt the cache). The first call loads
// ONLY the rows of the store that are objects with an id whose context_metadata.source equals this catalog's
// source (legacy and other-endpoint rows are ignored, so an empty result forces a refetch) and registers them in
// the local registry with revision "cached-catalog". Once loaded, an empty cache stays empty until a refresh.
func (c *Catalog) Snapshot() ([]*jsonedit.Obj, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded {
		rows, err := c.store.GetCatalog(false)
		if err != nil {
			return nil, err
		}
		var models []*jsonedit.Obj
		for _, r := range rows {
			if src, ok := sourceOf(r); ok && src == c.source && hasID(r) {
				models = append(models, r)
			}
		}
		if len(models) > 0 {
			if _, err := c.reg.RegisterCatalog(entriesOf(models), RevisionCached); err != nil {
				return nil, err
			}
		}
		c.models = models
		c.loaded = true
	}
	return cloneAll(c.models), nil
}

// Status is the catalog status dict: the store's status (or {"state": "unknown", "stale": true} when it cannot be
// read) plus "refreshing", plus the in-memory last error only when the store status has no "last_error" key.
func (c *Catalog) Status() *jsonedit.Obj {
	var obj *jsonedit.Obj
	if st, err := c.store.CatalogStatus(); err == nil {
		obj = st.Obj()
	} else {
		obj = jsonedit.NewObj()
		_ = obj.Set("state", "unknown")
		_ = obj.Set("stale", true)
	}
	c.mu.Lock()
	refreshing, le := c.refreshing, c.lastErr
	c.mu.Unlock()
	_ = obj.Set("refreshing", refreshing)
	if le != nil && !obj.Has("last_error") {
		e := jsonedit.NewObj()
		_ = e.Set("code", le.code)
		_ = e.Set("detail", nil)
		_ = obj.Set("last_error", e)
	}
	return obj
}

func (c *Catalog) acquire(ctx context.Context) error {
	select {
	case c.lock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Catalog) release() { <-c.lock }

// Refresh fetches and publishes the catalog, coalescing concurrent callers: N concurrent cold or forced calls make
// exactly ONE fetch (callers that waited on the lock see the advanced generation and return the snapshot). A
// non-forced attempt within min(60 s, ttl) of the last attempt returns the snapshot without fetching, which
// throttles cold failures (5 failed Gets, 1 fetch).
//
// Success needs a non-empty list holding at least one object with an id. The entries are annotated with
// context_metadata, upserted with retire_absent (a successful FULL snapshot soft-retires absent rows), the success
// watermark is committed, the local registry registered with revision "runtime-catalog" and the central sink
// scheduled. Failure (any error except a cancelled ctx) leaves the last-good rows untouched with their original
// age, records the error class name in the store status and clears nothing else. Refresh returns the snapshot in
// both cases; it returns an error only when ctx ends or the snapshot itself cannot be loaded.
func (c *Catalog) Refresh(ctx context.Context, fetch Fetch, force bool) ([]*jsonedit.Obj, error) {
	started := c.now()
	c.mu.Lock()
	gen := c.generation
	c.mu.Unlock()
	if err := c.acquire(ctx); err != nil {
		return nil, err
	}
	defer c.release()

	c.mu.Lock()
	if gen != c.generation || (c.hasAttempt && (!c.lastAttempt.Before(started) ||
		(!force && started.Sub(c.lastAttempt) < c.throttle()))) {
		c.mu.Unlock()
		return c.Snapshot()
	}
	c.lastAttempt = c.now()
	c.hasAttempt = true
	c.refreshing = true
	c.mu.Unlock()

	cancelled := false
	defer func() {
		c.mu.Lock()
		c.refreshing = false
		c.generation++
		c.mu.Unlock()
	}()
	if err := c.refreshOnce(ctx, fetch); err != nil {
		if ctx.Err() != nil {
			cancelled = true
		} else {
			code := ErrorCode(err)
			c.mu.Lock()
			c.lastErr = &lastError{code: code}
			c.mu.Unlock()
			if ferr := c.store.RecordCatalogFailure(c.source, code, ""); ferr != nil {
				c.logf("catalog failure state write failed")
			}
			c.logf("Catalog refresh failed (%s)", code)
		}
	}
	if cancelled {
		return nil, ctx.Err()
	}
	return c.Snapshot()
}

func (c *Catalog) throttle() time.Duration {
	t := c.ttlSec
	if t > MinTTLSec {
		t = MinTTLSec
	}
	return time.Duration(t * float64(time.Second))
}

func (c *Catalog) refreshOnce(ctx context.Context, fetch Fetch) error {
	if err := c.store.RecordCatalogAttempt(c.source); err != nil {
		return err
	}
	raw, err := fetch(ctx)
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return ErrNoModels
	}
	now := model.NowSec(c.now())
	var models []*jsonedit.Obj
	for _, r := range raw {
		if len(r) == 0 || r[0] != '{' {
			continue
		}
		o, perr := jsonedit.Parse(r)
		if perr != nil || !hasID(o) {
			continue
		}
		models = append(models, model.AnnotateCatalog(o, c.source, now, c.ttlSec, model.ScopeProviderCatalog))
	}
	if len(models) == 0 {
		return ErrNoValidModels
	}
	// A complete provider snapshot (unlike NVIDIA's merged sources): rows absent from it are retired, but only
	// after validation succeeded.
	if _, err := c.store.UpsertCatalog(entriesOf(models), c.source, int64(c.ttlSec), true); err != nil {
		return err
	}
	if err := c.store.RecordCatalogSuccess(c.source, len(models)); err != nil {
		return err
	}
	if _, err := c.reg.RegisterCatalog(entriesOf(models), RevisionRuntime); err != nil {
		return err
	}
	c.mu.Lock()
	c.models = models
	c.loaded = true
	c.mu.Unlock()
	if c.sink != nil {
		payload := make([]interface{}, len(models))
		for i, m := range models {
			payload[i] = m
		}
		c.sink.ScheduleCatalog(c.store.Provider(), payload, RevisionRuntime)
	}
	c.mu.Lock()
	c.lastErr = nil
	c.mu.Unlock()
	return nil
}

// Get is the discovery read: an empty snapshot blocks on a refresh (a cold discovery request waits for the first
// fetch); otherwise, when the store's catalog age is unknown or >= ttl, ONE background refresh is started and the
// stale snapshot is returned immediately (stale-while-revalidate).
func (c *Catalog) Get(ctx context.Context, fetch Fetch) ([]*jsonedit.Obj, error) {
	models, err := c.Snapshot()
	if err != nil {
		return nil, err
	}
	if len(models) == 0 {
		return c.Refresh(ctx, fetch, false)
	}
	age, ok, aerr := c.store.CatalogAgeSec()
	if aerr != nil {
		return nil, aerr
	}
	if !ok || age >= c.ttlSec {
		c.spawnBackground(fetch)
	}
	return models, nil
}

// spawnBackground starts the single background refresh task (none while one is running or after Close).
func (c *Catalog) spawnBackground(fetch Fetch) {
	c.mu.Lock()
	if c.closed || c.bgRunning {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.bgCancel = cancel
	c.bgRunning = true
	c.bgWG.Add(1)
	c.mu.Unlock()
	go func() {
		defer c.bgWG.Done()
		defer cancel()
		_, _ = c.Refresh(ctx, fetch, false)
		c.mu.Lock()
		c.bgRunning = false
		c.mu.Unlock()
	}()
}

// Close cancels and joins the background refresh. It is idempotent; after Close no refresh task is started.
func (c *Catalog) Close() {
	c.mu.Lock()
	c.closed = true
	cancel := c.bgCancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.bgWG.Wait()
}

// RefreshInterval is the sleep between catalog refreshes of the refresh loops: max(60, min(refreshSec, ttlSec))
// seconds (MODEL_CATALOG_REFRESH_SEC and MODEL_CATALOG_TTL_SEC).
func RefreshInterval(refreshSec, ttlSec int64) time.Duration {
	m := refreshSec
	if ttlSec < m {
		m = ttlSec
	}
	if m < 60 {
		m = 60
	}
	return time.Duration(m) * time.Second
}

// RunLoop is the supervised refresh loop of Nous/OpenRouter: a forced refresh, the onRefresh hook (context probe
// enqueue), then a sleep of RefreshInterval; it returns when ctx ends. A cancelled refresh ends the loop.
func (c *Catalog) RunLoop(ctx context.Context, fetch Fetch, refreshSec, ttlSec int64, onRefresh func(models []*jsonedit.Obj)) error {
	for {
		models, err := c.Refresh(ctx, fetch, true)
		if err != nil && ctx.Err() != nil {
			return nil
		}
		if onRefresh != nil && err == nil {
			onRefresh(models)
		}
		if !c.sleep(ctx, RefreshInterval(refreshSec, ttlSec)) {
			return nil
		}
	}
}
