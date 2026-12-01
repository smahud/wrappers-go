// Parity: nvidia-python/src/metrics.py:29-136,152-208,352-361,605-633 ; nvidia-python/src/main.py:2593-2616 | METRICS-009, CONTRACT-042
package metrics

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/mattn/go-sqlite3" // cgo SQLite driver (D11)
)

const (
	commitEvery     = 50               // _maybe_save: commit on every 50th write
	commitInterval  = 30 * time.Second // _periodic_save
	pruneInterval   = 24 * time.Hour   // _metrics_prune_loop
	pruneDays       = 30               // prune(days=30)
	summaryTTL      = 5 * time.Second  // V-23 short-TTL summary cache
	summaryCacheMax = 64               // bound on distinct window strings cached (caller-controlled key)
	defaultQueue    = 8192             // bounded write queue
	flushPoll       = 200 * time.Millisecond
	maxBuckets      = 100000 // chart bucket guard (Python would loop for minutes)
)

// schemaDDL is the recorded executescript of the original (METRICS-009). The
// statements are kept byte-identical so sqlite_master matches the Python-made
// file.
var schemaDDL = []string{
	`CREATE TABLE IF NOT EXISTS requests (
                id                INTEGER PRIMARY KEY AUTOINCREMENT,
                ts                REAL    NOT NULL,
                method            TEXT,
                path              TEXT,
                model             TEXT,
                key_label         TEXT,
                streaming         INTEGER DEFAULT 0,
                status_code       INTEGER,
                latency_ms        REAL    DEFAULT 0,
                prompt_tokens     INTEGER DEFAULT 0,
                completion_tokens INTEGER DEFAULT 0,
                cached_tokens     INTEGER DEFAULT 0,
                total_tokens      INTEGER DEFAULT 0,
                was_rate_limited  INTEGER DEFAULT 0,
                retries           INTEGER DEFAULT 0,
                request_bytes     INTEGER DEFAULT 0,
                pacing_ms         REAL    DEFAULT 0,
                ttft_ms           REAL    DEFAULT 0
            )`,
	`CREATE INDEX IF NOT EXISTS idx_req_ts    ON requests(ts)`,
	`CREATE INDEX IF NOT EXISTS idx_req_model ON requests(model)`,
	`CREATE INDEX IF NOT EXISTS idx_req_key   ON requests(key_label)`,
	`CREATE INDEX IF NOT EXISTS idx_req_status ON requests(status_code)`,
	`CREATE INDEX IF NOT EXISTS idx_req_ts_model ON requests(ts, model)`,
	`CREATE INDEX IF NOT EXISTS idx_req_ts_key ON requests(ts, key_label)`,
	`CREATE INDEX IF NOT EXISTS idx_req_ts_latency ON requests(ts, latency_ms)`,
	`CREATE TABLE IF NOT EXISTS model_status (
                model       TEXT PRIMARY KEY,
                ok          INTEGER,
                last_status INTEGER,
                reason      TEXT,
                endpoint    TEXT,
                checked_at  REAL
            )`,
	`CREATE TABLE IF NOT EXISTS rate_limit_events (
                id             INTEGER PRIMARY KEY AUTOINCREMENT,
                ts             REAL NOT NULL,
                key_label      TEXT,
                model          TEXT,
                retry_after_s  INTEGER,
                detected_limit INTEGER,
                rotated_to     TEXT,
                scope          TEXT DEFAULT 'key',
                observed_rpm   INTEGER
            )`,
	`CREATE INDEX IF NOT EXISTS idx_rl_ts     ON rate_limit_events(ts)`,
	`CREATE INDEX IF NOT EXISTS idx_rl_key    ON rate_limit_events(key_label)`,
	`CREATE INDEX IF NOT EXISTS idx_rl_model  ON rate_limit_events(model)`,
}

// SchemaDDL returns the schema statements (for goldens and fixture builders).
func SchemaDDL() []string { return append([]string(nil), schemaDDL...) }

type opKind int

const (
	opRequest opKind = iota
	opRateLimit
)

type sqlOp struct {
	kind opKind
	ts   float64
	req  Request
	rl   RateLimit
}

// storeSummaryLocked caches res under window, keeping the cache bounded: when
// a new key would exceed summaryCacheMax, expired entries are swept first and,
// if it is still full, the result is simply not cached. Caller holds dbMu.
func (s *SQLStore) storeSummaryLocked(window string, res Summary) {
	now := s.clock.Now()
	if _, exists := s.cache[window]; !exists && len(s.cache) >= summaryCacheMax {
		for k, c := range s.cache {
			if now.Sub(c.at) >= summaryTTL {
				delete(s.cache, k)
			}
		}
		if len(s.cache) >= summaryCacheMax {
			return
		}
	}
	s.cache[window] = cachedSummary{at: now, val: res}
}

type cachedSummary struct {
	at  time.Time
	val Summary
}

// SQLStore is the SQLite metrics backend. One *sql.Conn (so reads see
// uncommitted rows exactly like the Python single connection), one mutex for
// the database (dbMu) and a separate tiny mutex for the write queue (qMu):
// recording never waits for the database.
type SQLStore struct {
	clock     Clock
	logf      func(level, format string, args ...interface{})
	onRequest func(RequestEvent)
	onRate    func(RateLimitEvent)

	// dbMu guards everything below it up to qMu. Lock order: dbMu then qMu.
	dbMu         sync.Mutex
	db           *sql.DB
	conn         *sql.Conn
	inTx         bool
	closed       bool
	writeCounter int64
	lastTick     time.Time
	lastPrune    time.Time
	cache        map[string]cachedSummary

	qMu      sync.Mutex
	queue    []sqlOp
	queueMax int
	qClosed  bool

	dropped     atomic.Int64
	writeErrors atomic.Int64
	commits     atomic.Int64
}

func openSQLStore(cfg Config) (*SQLStore, error) {
	if cfg.DBPath == "" {
		return nil, errors.New("metrics: DBPath is required for the nvidia profile")
	}
	if strings.Contains(cfg.DBPath, "?") {
		return nil, errors.New("metrics: DBPath must not contain '?'")
	}
	db, err := sql.Open("sqlite3", cfg.DBPath+"?_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &SQLStore{
		clock:     cfg.Clock,
		logf:      cfg.Logf,
		onRequest: cfg.OnRequest,
		onRate:    cfg.OnRateLimit,
		db:        db,
		conn:      conn,
		cache:     make(map[string]cachedSummary),
		queueMax:  cfg.QueueSize,
	}
	if s.queueMax <= 0 {
		s.queueMax = defaultQueue
	}
	if err := s.init(ctx); err != nil {
		conn.Close()
		db.Close()
		return nil, err
	}
	now := s.clock.Now()
	s.lastTick = now
	s.lastPrune = now
	return s, nil
}

func (s *SQLStore) init(ctx context.Context) error {
	var mode string
	if err := s.conn.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return fmt.Errorf("metrics: enable WAL: %w", err)
	}
	// Schema migration of old databases (ADD COLUMN total_tokens / ttft_ms).
	if err := s.migrate(ctx); err != nil {
		s.logf("warn", "[metrics] Schema check failed: %v", err)
	}
	for _, stmt := range schemaDDL {
		if _, err := s.conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("metrics: schema: %w", err)
		}
	}
	return nil
}

func (s *SQLStore) migrate(ctx context.Context) error {
	var name string
	err := s.conn.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name='requests'").Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := s.conn.QueryContext(ctx, "PRAGMA table_info(requests)")
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var cname, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &cname, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		have[cname] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if !have["total_tokens"] {
		s.logf("info", "[metrics] Migrating schema: adding total_tokens column...")
		if _, err := s.conn.ExecContext(ctx, "ALTER TABLE requests ADD COLUMN total_tokens INTEGER DEFAULT 0"); err != nil {
			return err
		}
	}
	if !have["ttft_ms"] {
		s.logf("info", "[metrics] Migrating schema: adding ttft_ms column...")
		if _, err := s.conn.ExecContext(ctx, "ALTER TABLE requests ADD COLUMN ttft_ms REAL DEFAULT 0"); err != nil {
			return err
		}
	}
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Record enqueues one request row. It returns false when the queue is full or
// the store is closed (the write is dropped and counted, never blocked on).
func (s *SQLStore) Record(req Request) bool {
	ts := unixSeconds(s.clock.Now())
	ok := s.enqueue(sqlOp{kind: opRequest, ts: ts, req: req})
	if s.onRequest != nil {
		s.onRequest(requestEvent(ts, req))
	}
	return ok
}

// RecordRateLimit enqueues one rate_limit_events row.
func (s *SQLStore) RecordRateLimit(rl RateLimit) bool {
	ts := unixSeconds(s.clock.Now())
	ok := s.enqueue(sqlOp{kind: opRateLimit, ts: ts, rl: rl})
	if s.onRate != nil {
		scope := rl.Scope
		if scope == "" {
			scope = "key"
		}
		s.onRate(RateLimitEvent{
			Ts: ts, KeyLabel: rl.KeyLabel, Model: rl.Model, RetryAfterS: rl.RetryAfterS,
			DetectedLimit: rl.DetectedLimit, RotatedTo: rl.RotatedTo, Scope: scope, ObservedRPM: rl.ObservedRPM,
		})
	}
	return ok
}

func (s *SQLStore) enqueue(op sqlOp) bool {
	s.qMu.Lock()
	defer s.qMu.Unlock()
	if s.qClosed || len(s.queue) >= s.queueMax {
		s.dropped.Add(1)
		return false
	}
	s.queue = append(s.queue, op)
	return true
}

// Dropped is the number of writes discarded because the queue was full or the
// store was closed.
func (s *SQLStore) Dropped() int64 { return s.dropped.Load() }

// WriteErrors is the number of failed SQLite statements (logged, swallowed).
func (s *SQLStore) WriteErrors() int64 { return s.writeErrors.Load() }

// Commits is the number of COMMITs executed (cadence observability).
func (s *SQLStore) Commits() int64 { return s.commits.Load() }

// Pending is the number of queued writes not yet applied.
func (s *SQLStore) Pending() int {
	s.qMu.Lock()
	defer s.qMu.Unlock()
	return len(s.queue)
}

func requestFields(req Request) (method string, status int, prompt, completion, total int64) {
	method = req.Method
	if method == "" {
		method = "POST"
	}
	status = req.Status
	if status == 0 {
		status = 200
	}
	prompt, completion = req.PromptTokens, req.CompletionTokens
	total = req.TotalTokens
	if total == 0 {
		total = prompt + completion
	}
	return
}

func latencyOrZero(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func requestEvent(ts float64, req Request) RequestEvent {
	method, status, prompt, completion, total := requestFields(req)
	return RequestEvent{
		Ts: ts, Method: method, Path: req.Path, Model: req.Model, KeyLabel: req.KeyLabel,
		Streaming: b2i(req.Streaming), StatusCode: status, LatencyMs: latencyOrZero(req.LatencyMs),
		TtftMs: req.TtftMs, PromptTokens: prompt, CompletionTokens: completion,
		CachedTokens: req.CachedTokens, TotalTokens: total, WasRateLimited: b2i(req.WasRateLimited),
		Retries: req.Retries, RequestBytes: req.RequestBytes, PacingMs: req.PacingMs,
	}
}

// ---- writer side (all *Locked methods require dbMu) ----

// Step applies the queued writes and the time-driven duties: commit every
// 30 s and the daily 30-day prune. The flusher calls it every few hundred
// milliseconds; tests drive it directly with a fake clock.
func (s *SQLStore) Step() {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	s.stepLocked()
}

func (s *SQLStore) stepLocked() {
	if s.closed {
		return
	}
	s.drainLocked()
	now := s.clock.Now()
	if !now.Before(s.lastTick.Add(commitInterval)) {
		s.lastTick = now
		s.commitLocked()
	}
	if !now.Before(s.lastPrune.Add(pruneInterval)) {
		s.lastPrune = now
		s.pruneLocked(pruneDays)
	}
}

func (s *SQLStore) takeQueue() []sqlOp {
	s.qMu.Lock()
	defer s.qMu.Unlock()
	q := s.queue
	s.queue = nil
	return q
}

func (s *SQLStore) drainLocked() {
	for _, op := range s.takeQueue() {
		var err error
		switch op.kind {
		case opRequest:
			err = s.insertRequestLocked(op.ts, op.req)
		case opRateLimit:
			err = s.insertRateLimitLocked(op.ts, op.rl)
		}
		if err != nil {
			s.writeErrors.Add(1)
			s.logf("error", "[metrics] write error: %v", err)
			continue
		}
		s.maybeSaveLocked()
	}
}

func (s *SQLStore) maybeSaveLocked() {
	s.writeCounter++
	if s.writeCounter%commitEvery == 0 {
		s.commitLocked()
	}
}

func (s *SQLStore) beginLocked() error {
	if s.inTx {
		return nil
	}
	if _, err := s.conn.ExecContext(context.Background(), "BEGIN"); err != nil {
		return err
	}
	s.inTx = true
	return nil
}

func (s *SQLStore) execLocked(query string, args ...interface{}) (sql.Result, error) {
	if err := s.beginLocked(); err != nil {
		return nil, err
	}
	return s.conn.ExecContext(context.Background(), query, args...)
}

func (s *SQLStore) commitLocked() {
	if !s.inTx {
		return
	}
	if _, err := s.conn.ExecContext(context.Background(), "COMMIT"); err != nil {
		s.writeErrors.Add(1)
		s.logf("error", "[metrics] commit error: %v", err)
		return
	}
	s.inTx = false
	s.commits.Add(1)
}

const insertRequestSQL = `INSERT INTO requests
                   (ts, method, path, model, key_label, streaming, status_code,
                    latency_ms, prompt_tokens, completion_tokens, cached_tokens,
                    total_tokens, was_rate_limited, retries, request_bytes, pacing_ms, ttft_ms)
                   VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

func (s *SQLStore) insertRequestLocked(ts float64, req Request) error {
	method, status, prompt, completion, total := requestFields(req)
	_, err := s.execLocked(insertRequestSQL,
		ts, method, req.Path, req.Model, req.KeyLabel, b2i(req.Streaming), status,
		latencyOrZero(req.LatencyMs), prompt, completion, req.CachedTokens, total,
		b2i(req.WasRateLimited), req.Retries, req.RequestBytes, req.PacingMs, req.TtftMs)
	return err
}

const insertRateLimitSQL = `INSERT INTO rate_limit_events
                   (ts, key_label, model, retry_after_s, detected_limit, rotated_to, scope, observed_rpm)
                   VALUES (?,?,?,?,?,?,?,?)`

func (s *SQLStore) insertRateLimitLocked(ts float64, rl RateLimit) error {
	scope := rl.Scope
	if scope == "" {
		scope = "key"
	}
	var detected, observed interface{}
	if rl.DetectedLimit != nil {
		detected = *rl.DetectedLimit
	}
	if rl.ObservedRPM != nil {
		observed = *rl.ObservedRPM
	}
	var rotated interface{}
	if rl.RotatedTo != nil {
		rotated = *rl.RotatedTo
	}
	_, err := s.execLocked(insertRateLimitSQL, ts, rl.KeyLabel, rl.Model, rl.RetryAfterS, detected, rotated, scope, observed)
	return err
}

// SetModelStatus upserts model_status (set_model_status). It is rare (model
// verification sweeps), so it runs synchronously on the caller.
func (s *SQLStore) SetModelStatus(model string, ok bool, lastStatus *int64, reason, endpoint *string) error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.closed {
		return ErrClosed
	}
	var ls, rs, ep interface{}
	if lastStatus != nil {
		ls = *lastStatus
	}
	if reason != nil {
		rs = *reason
	}
	if endpoint != nil {
		ep = *endpoint
	}
	_, err := s.execLocked(`INSERT INTO model_status (model, ok, last_status, reason, endpoint, checked_at)
                   VALUES (?,?,?,?,?,?)
                   ON CONFLICT(model) DO UPDATE SET
                     ok=excluded.ok, last_status=excluded.last_status, reason=excluded.reason,
                     endpoint=excluded.endpoint, checked_at=excluded.checked_at`,
		model, b2i(ok), ls, rs, ep, unixSeconds(s.clock.Now()))
	if err != nil {
		s.writeErrors.Add(1)
		s.logf("error", "[metrics] setModelStatus error: %v", err)
		return err
	}
	s.maybeSaveLocked()
	return nil
}

// Prune deletes rows older than days (requests, rate_limit_events, model_status).
func (s *SQLStore) Prune(days int) error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.closed {
		return ErrClosed
	}
	s.drainLocked()
	return s.pruneLocked(days)
}

func (s *SQLStore) pruneLocked(days int) error {
	cutoff := unixSeconds(s.clock.Now()) - float64(days)*86400
	for _, q := range []string{
		"DELETE FROM requests WHERE ts < ?",
		"DELETE FROM rate_limit_events WHERE ts < ?",
		"DELETE FROM model_status WHERE checked_at < ?",
	} {
		if _, err := s.execLocked(q, cutoff); err != nil {
			s.logf("warn", "[metrics] prune failed: %v", err)
			return err
		}
	}
	s.commitLocked()
	return nil
}

// ResetAll clears requests and rate_limit_events (reset_all) and reports the
// removed row counts.
func (s *SQLStore) ResetAll() (requests, rateLimitEvents int64, err error) {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.closed {
		return 0, 0, ErrClosed
	}
	s.drainLocked()
	ctx := context.Background()
	if err = s.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM requests").Scan(&requests); err != nil {
		return 0, 0, err
	}
	if err = s.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM rate_limit_events").Scan(&rateLimitEvents); err != nil {
		return 0, 0, err
	}
	if _, err = s.execLocked("DELETE FROM requests"); err != nil {
		return 0, 0, err
	}
	if _, err = s.execLocked("DELETE FROM rate_limit_events"); err != nil {
		return 0, 0, err
	}
	s.commitLocked()
	s.cache = make(map[string]cachedSummary)
	s.logf("info", "[metrics] Reset: removed %d requests, %d rate-limit events", requests, rateLimitEvents)
	return requests, rateLimitEvents, nil
}

// Flush applies queued writes and commits.
func (s *SQLStore) Flush() error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.closed {
		return ErrClosed
	}
	s.drainLocked()
	s.commitLocked()
	return nil
}

// Run is the flusher goroutine body (one per store, owned by the supervisor).
// It returns after ctx is cancelled and the final flush is done.
func (s *SQLStore) Run(ctx context.Context) error {
	t := time.NewTimer(flushPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			err := s.Flush()
			if errors.Is(err, ErrClosed) {
				return nil
			}
			return err
		case <-t.C:
			s.Step()
			t.Reset(flushPoll)
		}
	}
}

// Close drains the queue, commits and closes the database. Idempotent; later
// Record calls are dropped.
func (s *SQLStore) Close() error {
	s.qMu.Lock()
	s.qClosed = true
	s.qMu.Unlock()
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.closed {
		return nil
	}
	s.drainLocked()
	s.commitLocked()
	s.closed = true
	err1 := s.conn.Close()
	err2 := s.db.Close()
	if err1 != nil {
		return err1
	}
	return err2
}
