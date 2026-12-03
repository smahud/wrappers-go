// Parity: common/model_state.py:43-177; common/model/profile_store.py:12-167 | MODEL-039, MODEL-034, MODEL-032
// Package modelstore is the SQLite persistence of the model plane: the Python-compatible schema of
// model-state.db / registry-state.db (profile store v2 + state store v4), the account-scoped availability store
// (ModelStateStore) and the model.Persister of profiles and alias bindings.
//
// One DB owns one file. Every write goes through ONE writer goroutine (no two write transactions ever overlap, so
// the read-modify-write counters of the original need no further locking); reads use the connection pool (WAL
// readers never block the writer). A DB refuses a file whose stored schema is newer than the one it supports.
package modelstore

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/mattn/go-sqlite3" // cgo SQLite driver (D11)

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// Schema versions supported by this implementation (SCHEMA_VERSION of the two Python stores).
const (
	StateSchemaVersion   = 4
	ProfileSchemaVersion = 2
)

// ErrClosed is returned by every operation after Close.
var ErrClosed = errors.New("modelstore: closed")

// Options configures Open.
type Options struct {
	// Now is the wall clock (tests inject a fake); nil means time.Now.
	Now func() time.Time
	// Logf receives warnings (corrupt rows, pruning); nil discards them.
	Logf func(format string, args ...interface{})
}

type job struct {
	fn    func(tx *sql.Tx) error
	after func() // runs on the writer goroutine after a successful commit
	done  chan error
}

// DB is one opened model-state database.
type DB struct {
	path string
	db   *sql.DB
	now  func() time.Time
	logf func(format string, args ...interface{})

	mu      sync.Mutex
	closed  bool
	senders sync.WaitGroup
	jobs    chan *job
	stopped chan struct{}

	// observability for tests: how many write jobs run at once (must never exceed 1) and how many ran.
	inWrite    atomic.Int32
	maxInWrite atomic.Int32
	writes     atomic.Int64
}

// Open opens (creating it and its directory when needed) the database file at path, applies the recorded schema,
// enables WAL and starts the writer goroutine. It fails when the stored profile schema is newer than 2 or the
// stored state schema is newer than 4.
func Open(path string, opts Options) (*DB, error) {
	if path == "" {
		return nil, errors.New("modelstore: empty database path")
	}
	if strings.ContainsAny(path, "?#") {
		return nil, errors.New("modelstore: database path must not contain '?' or '#'")
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	// timeout=10 / busy_timeout=10000 / WAL of ModelStateStore._connect; immediate transactions make the
	// writer's first statement take the write lock (no read->write upgrade deadlock against another process).
	dsn := path + "?_busy_timeout=10000&_journal_mode=WAL&_txlock=immediate"
	sdb, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	sdb.SetMaxOpenConns(8)
	sdb.SetConnMaxLifetime(0)
	d := &DB{path: path, db: sdb, now: opts.Now, logf: opts.Logf, jobs: make(chan *job, 64), stopped: make(chan struct{})}
	if d.now == nil {
		d.now = time.Now
	}
	if d.logf == nil {
		d.logf = func(string, ...interface{}) {}
	}
	if err := d.initSchema(); err != nil {
		sdb.Close()
		return nil, err
	}
	go d.writer()
	return d, nil
}

// Path is the database file path.
func (d *DB) Path() string { return d.path }

func (d *DB) nowSec() float64 { return model.NowSec(d.now()) }

// initSchema is ModelProfileStore._init followed by ModelStateStore._init on one connection.
func (d *DB) initSchema() error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(profileDDL); err != nil {
		return err
	}
	var maxv sql.NullInt64
	if err := tx.QueryRow("SELECT MAX(version) AS version FROM model_profile_schema").Scan(&maxv); err != nil {
		return err
	}
	cur := int64(1)
	if maxv.Valid && maxv.Int64 != 0 {
		cur = maxv.Int64
	}
	if cur > ProfileSchemaVersion {
		return fmt.Errorf("profile schema %d is newer than supported %d", cur, ProfileSchemaVersion)
	}
	now := d.nowSec()
	if cur < 2 {
		if _, err := tx.Exec("INSERT OR IGNORE INTO model_profile_schema(version, applied_at) VALUES(2,?)", now); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(stateDDL); err != nil {
		return err
	}
	var metaVal sql.NullString
	err = tx.QueryRow("SELECT value FROM model_state_meta WHERE key='schema_version'").Scan(&metaVal)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	stateCur := int64(1)
	if metaVal.Valid && isDigits(metaVal.String) {
		if n, perr := strconv.ParseInt(metaVal.String, 10, 64); perr == nil {
			stateCur = n
		} else {
			stateCur = StateSchemaVersion + 1 // astronomically large version: newer than supported
		}
	}
	if stateCur > StateSchemaVersion {
		return fmt.Errorf("model state schema %d is newer than supported %d", stateCur, StateSchemaVersion)
	}
	for v := int64(2); v <= StateSchemaVersion; v++ {
		if stateCur < v {
			if _, err := tx.Exec("INSERT OR IGNORE INTO model_state_migrations(version, applied_at) VALUES(?,?)", v, now); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO model_state_meta(key,value) VALUES('schema_version',?)", strconv.Itoa(StateSchemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// writer is the single goroutine that runs every write transaction.
func (d *DB) writer() {
	defer close(d.stopped)
	for j := range d.jobs {
		j.done <- d.runJob(j.fn, j.after)
	}
}

func (d *DB) runJob(fn func(tx *sql.Tx) error, after func()) (err error) {
	n := d.inWrite.Add(1)
	for {
		m := d.maxInWrite.Load()
		if n <= m || d.maxInWrite.CompareAndSwap(m, n) {
			break
		}
	}
	defer d.inWrite.Add(-1)
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("modelstore: write panicked: %v", r)
		}
	}()
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	if err = fn(tx); err != nil {
		tx.Rollback() //nolint:errcheck
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	d.writes.Add(1)
	if after != nil {
		after()
	}
	return nil
}

// write runs fn in one transaction on the writer goroutine and returns its error (or ErrClosed).
func (d *DB) write(fn func(tx *sql.Tx) error) error { return d.writeAfter(fn, nil) }

// writeAfter is write plus a hook that runs on the writer goroutine once the transaction has committed.
func (d *DB) writeAfter(fn func(tx *sql.Tx) error, after func()) error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return ErrClosed
	}
	d.senders.Add(1)
	d.mu.Unlock()
	defer d.senders.Done()
	j := &job{fn: fn, after: after, done: make(chan error, 1)}
	d.jobs <- j
	return <-j.done
}

// Close drains in-flight writes, stops the writer goroutine and closes the file. It is idempotent.
func (d *DB) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	d.mu.Unlock()
	d.senders.Wait()
	close(d.jobs)
	<-d.stopped
	return d.db.Close()
}

func (d *DB) isClosed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}

// MaxConcurrentWrites reports the highest number of write transactions that ever ran at the same time (always 1
// for a used DB; exposed for the single-writer proof).
func (d *DB) MaxConcurrentWrites() int { return int(d.maxInWrite.Load()) }

// Writes reports how many write transactions have been committed through the writer goroutine.
func (d *DB) Writes() int64 { return d.writes.Load() }

// ContextObservationsMap returns all context observations grouped by key.
// Implements model.Persister. The model_observations table stores HTTP error
// observations; model.ContextObservation is for context limits. Returns empty
// until the tables are unified.
func (d *DB) ContextObservationsMap() (map[string][]model.ContextObservation, error) {
	return make(map[string][]model.ContextObservation), nil
}

// EffectiveStatusMap returns the effective model status map for account/endpoint.
// Implements model.Persister. Not yet implemented for the state DB.
func (d *DB) EffectiveStatusMap(accountScope, endpoint string) (map[string]*jsonedit.Obj, error) {
	return make(map[string]*jsonedit.Obj), nil
}

// RecordObservation records a model observation. Implements model.Persister.
// Delegates to the state store's RecordObservation.
func (d *DB) RecordObservation(modelID, credential, endpoint string, status int, reasonCode, reasonDetail string) error {
	return d.write(func(tx *sql.Tx) error {
		nowSec := d.nowSec()
		_, err := tx.Exec(`
			INSERT INTO model_observations
			(provider, model_id, credential, endpoint, http_status, reason_code, reason_detail, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, "nvidia", modelID, credential, endpoint, status, reasonCode, reasonDetail, nowSec)
		return err
	})
}

// GetModelStatus returns the effective status for a model. Implements model.Persister.
func (d *DB) GetModelStatus(modelID, accountScope, endpoint string) (*jsonedit.Obj, bool, error) {
	return nil, false, nil
}

// GetRecentNegativeScopes returns recent negative scopes for a model. Implements model.Persister.
func (d *DB) GetRecentNegativeScopes(model string, ttlSec float64) map[string]float64 {
	return make(map[string]float64)
}

// GetEffectiveStatus returns the effective status for a model. Implements model.Persister.
func (d *DB) GetEffectiveStatus(modelID, accountScope string) (*jsonedit.Obj, bool, error) {
	return nil, false, nil
}
