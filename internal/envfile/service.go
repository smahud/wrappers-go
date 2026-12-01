// Parity: common/env_reload.py:163-400 (EnvReloadService); nvidia-python/src/main.py:2619-2636,725-747 | HOT-009, HOT-012, HOT-013, HOT-014, HOT-015, HOT-016, HOT-023, HOT-024, HOT-025, HOT-026, HOT-027, HOT-028, HOT-029, HOT-030, HOT-043, DEPLOY-043, CONTRACT-037
package envfile

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/smahud/wrappers-go/internal/logx"
)

// Defaults of EnvReloadService (HOT-012).
const (
	DefaultDebounce     = 250 * time.Millisecond
	DefaultPollInterval = time.Second
	pollTick            = 50 * time.Millisecond
)

// Watcher modes reported in Status.Watcher (HOT-013). "watchdog" is kept as the reported name of the
// kernel-notification mode (fsnotify) so operators and tooling see the same vocabulary as before.
const (
	WatcherWatchdog = "watchdog"
	WatcherPolling  = "polling"
	WatcherDisabled = "disabled"
	WatcherStopped  = "stopped"
)

// Reload results (HOT-013).
const (
	ResultOK     = "ok"
	ResultFailed = "failed"
	ResultNotRun = "not_run"
)

// ApplyFunc is the provider hook run synchronously inside a reload. snapshot is the parsed FILE
// content (pool keys derive from it, never from the OS environment: HOT-008); view is the reconciled
// environment that will be published after the hook returns. A returned error (or panic) fails the
// reload: the generation does not advance (HOT-014).
type ApplyFunc func(snapshot Snapshot, view *View) error

// Config configures a Service.
type Config struct {
	// Path is the watched file (resolve it with ResolvePath).
	Path string
	// Apply is the provider hook; nil means no hook.
	Apply ApplyFunc
	// Store receives the reconciled View (default Default()).
	Store *Store
	// Debounce (default 0.25 s) and PollInterval (default 1 s); non-positive values use the defaults.
	Debounce     time.Duration
	PollInterval time.Duration
	// ForcePolling skips the kernel watcher (the "watchdog unavailable" path).
	ForcePolling bool
	// Log receives the "[env-reload] ..." lines (logger name "wrapper.env_reload"); nil discards.
	Log *logx.Logger
	// SkipDotenv reports WRAPPER_SKIP_DOTENV (stripped truthy set). Default: read from Store.
	SkipDotenv func() bool
	// Now is the wall clock for last_event_at/last_applied_at (default time.Now).
	Now func() time.Time
}

// Status is the introspection shape of status() (HOT-013, HOT-043). Timestamps are wall-clock epoch
// seconds; last_reload_ms covers parse + reconcile + apply only. It is not exposed over HTTP.
type Status struct {
	Source               string   `json:"source"`
	Watcher              string   `json:"watcher"`
	Generation           int      `json:"generation"`
	LastResult           string   `json:"last_result"`
	LastError            *string  `json:"last_error"`
	LastEventAt          *float64 `json:"last_event_at"`
	LastAppliedAt        *float64 `json:"last_applied_at"`
	LastReloadMS         *float64 `json:"last_reload_ms"`
	BootSnapshotRecorded bool     `json:"boot_snapshot_recorded"`
	OwnedVariables       int      `json:"owned_variables"`
}

// Service owns one watched env file: boot snapshot, reload (parse, reconcile, apply, publish),
// the watcher and the status. All reloads are serialised by one mutex.
type Service struct {
	cfg   Config
	path  string
	store *Store

	reloadMu sync.Mutex // serialises ReloadNow (held for the whole reload)

	stateMu      sync.Mutex // guards the fields below
	generation   int
	lastResult   string
	lastError    *string
	lastAppliedS *float64
	lastReloadMS *float64
	mode         string
	previous     Snapshot
	fingerprint  string
	bootRecorded bool

	lastEventNS atomic.Int64 // unix nanoseconds of the last raw relevant event, 0 = never

	lifeMu  sync.Mutex // guards Start/Stop
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	running bool
}

// NewService builds a stopped service (generation 0, last_result not_run, watcher stopped; HOT-012).
func NewService(cfg Config) *Service {
	if cfg.Debounce <= 0 {
		cfg.Debounce = DefaultDebounce
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultPollInterval
	}
	if cfg.Store == nil {
		cfg.Store = Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	s := &Service{
		cfg:        cfg,
		path:       filepath.Clean(cfg.Path),
		store:      cfg.Store,
		lastResult: ResultNotRun,
		mode:       WatcherStopped,
		previous:   Snapshot{},
	}
	return s
}

// Path is the watched file.
func (s *Service) Path() string { return s.path }

func (s *Service) skip() bool {
	if s.cfg.SkipDotenv != nil {
		return s.cfg.SkipDotenv()
	}
	return SkipDotenvTruthy(s.store.Load().Get(VarSkipDotenv))
}

// Initialize records the boot snapshot as the ownership baseline WITHOUT applying it (boot semantics
// win until the first real reload; HOT-008/HOT-009). On a parse failure it reports last_result failed
// with last_error "boot parse: <error>", keeps an empty baseline and returns false.
func (s *Service) Initialize() bool {
	snap, err := ParseFile(s.path)
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if err != nil {
		s.lastResult = ResultFailed
		e := "boot parse: " + err.Error()
		s.lastError = &e
		s.cfg.Log.Warnf("[env-reload] %s: %s", s.path, err.Error())
		return false
	}
	s.previous = snap
	s.fingerprint = Fingerprint(snap)
	s.bootRecorded = true
	return true
}

// ReloadNow parses the current file, reconciles ownership against the published View, runs the apply
// hook synchronously and publishes the new View (HOT-014). It returns true only when the whole
// reload succeeded. Concurrent calls run one after another, each re-parsing the file.
//
// A corrupt/unreadable file applies nothing (last-known-good stays; last_result failed). If the apply
// hook fails the reconciled View is still published, exactly as the original (reconcile mutated
// os.environ before apply ran), but previous/fingerprint/generation are NOT updated.
func (s *Service) ReloadNow(trigger string) bool {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	started := time.Now()

	snap, perr := ParseFile(s.path)
	if perr != nil {
		msg := perr.Error()
		s.stateMu.Lock()
		s.lastResult = ResultFailed
		s.lastError = &msg
		s.stateMu.Unlock()
		s.cfg.Log.Warnf("[env-reload] keeping last-known-good (%s): %s", trigger, msg)
		return false
	}

	s.stateMu.Lock()
	previous := s.previous
	s.stateMu.Unlock()

	env := s.store.Load().Map()
	changes := Reconcile(env, snap, previous)
	view := &View{vars: env}
	aerr := s.runApply(snap, view)
	s.store.Publish(view)
	if aerr != nil {
		msg := "apply failed: " + aerr.Error()
		s.stateMu.Lock()
		s.lastResult = ResultFailed
		s.lastError = &msg
		s.stateMu.Unlock()
		s.cfg.Log.Warnf("[env-reload] apply failed (%s): %s", trigger, aerr.Error())
		return false
	}

	nowS := float64(s.cfg.Now().UnixNano()) / 1e9
	ms := float64(time.Since(started).Nanoseconds()) / 1e6
	s.stateMu.Lock()
	s.previous = snap
	s.fingerprint = Fingerprint(snap)
	s.generation++
	gen := s.generation
	s.lastResult = ResultOK
	s.lastError = nil
	s.lastAppliedS = &nowS
	s.lastReloadMS = &ms
	s.stateMu.Unlock()
	s.cfg.Log.Infof("[env-reload] generation %d applied (%s): set=%d removed=%d keys_in_file=%d",
		gen, trigger, len(changes.Set), len(changes.Removed), len(snap))
	return true
}

func (s *Service) runApply(snap Snapshot, view *View) (err error) {
	if s.cfg.Apply == nil {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	return s.cfg.Apply(snap, view)
}

// Start picks the best available watcher: kernel notifications on the parent directory (non-recursive),
// falling back to content polling when the watcher cannot start (HOT-024). It returns false when
// WRAPPER_SKIP_DOTENV disables the service. Start after the credential pool exists (HOT-032).
func (s *Service) Start() bool {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.skip() {
		s.setMode(WatcherDisabled)
		s.cfg.Log.Infof("[env-reload] WRAPPER_SKIP_DOTENV set; hot reload disabled")
		return false
	}
	if s.running {
		return true
	}
	ctx, cancel := context.WithCancel(context.Background())
	if !s.cfg.ForcePolling {
		w, err := fsnotify.NewWatcher()
		if err == nil {
			err = w.Add(filepath.Dir(s.path))
			if err != nil {
				_ = w.Close()
			}
		}
		if err == nil {
			s.cancel, s.running = cancel, true
			s.setMode(WatcherWatchdog)
			s.wg.Add(1)
			go s.watchLoop(ctx, w)
			s.cfg.Log.Infof("[env-reload] watching %s (watchdog, debounce=%.2fs)", s.path, s.cfg.Debounce.Seconds())
			return true
		}
		s.cfg.Log.Warnf("[env-reload] watchdog start failed (%v); falling back to polling", err)
	}
	s.cancel, s.running = cancel, true
	s.setMode(WatcherPolling)
	s.wg.Add(1)
	go s.pollLoop(ctx)
	s.cfg.Log.Infof("[env-reload] watching %s (polling every %.1fs; watchdog unavailable)", s.path, s.cfg.PollInterval.Seconds())
	return true
}

// Stop idempotently stops the watcher and joins its goroutine; the mode becomes "stopped" (or
// "disabled" when WRAPPER_SKIP_DOTENV is truthy). It must not be called from inside the Apply hook.
func (s *Service) Stop() {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
	s.cancel, s.running = nil, false
	if s.skip() {
		s.setMode(WatcherDisabled)
	} else {
		s.setMode(WatcherStopped)
	}
}

func (s *Service) setMode(m string) {
	s.stateMu.Lock()
	s.mode = m
	s.stateMu.Unlock()
}

// Status returns the introspection snapshot (HOT-013).
func (s *Service) Status() Status {
	s.stateMu.Lock()
	st := Status{
		Source:               s.path,
		Watcher:              s.mode,
		Generation:           s.generation,
		LastResult:           s.lastResult,
		LastError:            s.lastError,
		LastAppliedAt:        s.lastAppliedS,
		LastReloadMS:         s.lastReloadMS,
		BootSnapshotRecorded: s.bootRecorded,
		OwnedVariables:       len(s.previous),
	}
	s.stateMu.Unlock()
	if ns := s.lastEventNS.Load(); ns != 0 {
		v := float64(ns) / 1e9
		st.LastEventAt = &v
	}
	return st
}

// Generation is the number of successful reloads (HOT-014: it also advances on an unchanged file).
func (s *Service) Generation() int {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.generation
}

// watchLoop is the single debounce goroutine of the kernel-notification mode. A relevant event arms
// a one-shot timer of Debounce; events arriving while it is armed are coalesced; events after it
// fired re-arm and cause another reload (HOT-026).
func (s *Service) watchLoop(ctx context.Context, w *fsnotify.Watcher) {
	defer s.wg.Done()
	defer w.Close()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	armed := false
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			if ev.Op == fsnotify.Rename || !s.relevant(ev.Name) {
				// A pure rename event names the OLD path: moving the watched file away does not trigger
				// (HOT-025: on_moved checks dest_path only). The destination of an atomic rename onto
				// the watched path arrives as a create event for that path.
				continue
			}
			s.lastEventNS.Store(s.cfg.Now().UnixNano())
			s.cfg.Log.Debugf("[env-reload] event %s on %s", ev.Op.String(), s.path)
			if !armed {
				timer.Reset(s.cfg.Debounce)
				armed = true
			}
		case err, ok := <-w.Errors:
			if !ok {
				return
			}
			s.cfg.Log.Warnf("[env-reload] watcher error: %v", err)
		case <-timer.C:
			armed = false
			s.scheduleReload(ctx)
		}
	}
}

// pollLoop is the polling fallback: at most once per PollInterval it parses the file and reloads when
// the fingerprint of the PARSED snapshot differs from the last applied one. A corrupt/unreadable file
// is skipped silently (HOT-028) and retried on the next tick; last_event_at is never set.
func (s *Service) pollLoop(ctx context.Context) {
	defer s.wg.Done()
	tick := pollTick
	if s.cfg.PollInterval < tick {
		tick = s.cfg.PollInterval
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		if !last.IsZero() && now.Sub(last) < s.cfg.PollInterval {
			continue
		}
		last = now
		if !s.pollChanged() {
			continue
		}
		s.scheduleReload(ctx)
	}
}

func (s *Service) pollChanged() bool {
	snap, err := ParseFile(s.path)
	if err != nil {
		return false
	}
	s.stateMu.Lock()
	fp := s.fingerprint
	s.stateMu.Unlock()
	return Fingerprint(snap) != fp
}

// scheduleReload runs a watcher-triggered reload unless the service is already stopping, in which
// case the trigger is dropped with the original warning (HOT-029). Reloads only ever run on the
// service goroutine or an explicit ReloadNow caller, serialised by reloadMu.
func (s *Service) scheduleReload(ctx context.Context) {
	if ctx.Err() != nil {
		s.cfg.Log.Warnf("[env-reload] service loop unavailable; reload dropped")
		return
	}
	s.ReloadNow("file-event")
}

// relevant reports whether an event path is the watched file. Both sides are resolved (symlinks) like
// Path.resolve(); events for siblings (.env.incoming, .env.tmp, editor swap files) are ignored.
// Write, create (also the destination of an atomic rename onto the file), remove and attribute changes
// (touch) on the watched path count; a pure rename-away does not (see watchLoop).
func (s *Service) relevant(name string) bool {
	return resolvePath(name) == resolvePath(s.path)
}

func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	dir, base := filepath.Split(abs)
	if r, err := filepath.EvalSymlinks(filepath.Clean(dir)); err == nil {
		return filepath.Join(r, base)
	}
	return abs
}

// CallbackSet is the _ENV_RELOAD_CALLBACKS fan-out of the nvidia wrapper: callbacks are invoked in
// registration order; one that returns an error or panics is logged "[env] reload callback failed: ..."
// and never fails the reload nor stops the others (HOT-023 error isolation).
type CallbackSet struct {
	mu  sync.Mutex
	fns []ApplyFunc
	log *logx.Logger
}

// NewCallbackSet returns an empty set logging to log (nil discards).
func NewCallbackSet(log *logx.Logger) *CallbackSet { return &CallbackSet{log: log} }

// Register appends a callback (the pool sync is registered before the watcher starts).
func (c *CallbackSet) Register(fn ApplyFunc) {
	c.mu.Lock()
	c.fns = append(c.fns, fn)
	c.mu.Unlock()
}

// Apply is an ApplyFunc running every registered callback synchronously; it always returns nil.
func (c *CallbackSet) Apply(snap Snapshot, view *View) error {
	c.mu.Lock()
	fns := append([]ApplyFunc(nil), c.fns...)
	c.mu.Unlock()
	for _, fn := range fns {
		c.invoke(fn, snap, view)
	}
	return nil
}

func (c *CallbackSet) invoke(fn ApplyFunc, snap Snapshot, view *View) {
	defer func() {
		if r := recover(); r != nil {
			c.log.Warnf("[env] reload callback failed: %v", r)
		}
	}()
	if err := fn(snap, view); err != nil {
		c.log.Warnf("[env] reload callback failed: %v", err)
	}
}
