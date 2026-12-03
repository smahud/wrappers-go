// Parity: common/model_state.py:43-60,179-265,269-413,415-476 | MODEL-032, MODEL-050, MODEL-049, RESPONSES-034, RESPONSES-047
package modelstore

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"sync"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// Defaults of ModelStateStore.__init__ (env names in StateConfigFromEnv).
const (
	DefaultCatalogTTLSec          = 21600
	DefaultStatusWriteIntervalSec = 60
	DefaultMaxEvents              = 10000
	DefaultMaxCacheKeys           = 5000
	// maxEnvelopeBytes is the size ceiling of a retained catalog envelope.
	maxEnvelopeBytes = 16 * 1024 * 1024
)

// StateConfig configures a StateStore; zero values take the defaults.
type StateConfig struct {
	CatalogTTLSec          int64
	StatusWriteIntervalSec int64
	MaxEvents              int
	MaxCacheKeys           int
}

// StateConfigFromEnv reads MODEL_CATALOG_TTL_SEC (default 21600, a positive ttlSec argument wins like the
// constructor argument of ModelStateStore), MODEL_STATUS_WRITE_INTERVAL_SEC (60), MODEL_STATE_MAX_EVENTS (10000)
// and MODEL_STATE_MAX_CACHE_KEYS (5000). A set value that is not an integer is a startup error (the original
// raises ValueError while constructing the store); an unset or empty value takes the default.
func StateConfigFromEnv(env func(string) string, ttlSec int64) (StateConfig, error) {
	var firstErr error
	geti := func(name string, def int64) int64 {
		if env == nil {
			return def
		}
		v := trimPy(env(name))
		if v == "" {
			return def
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("modelstore: %s=%q is not an integer", name, v)
			}
			return def
		}
		return n
	}
	cfg := StateConfig{
		CatalogTTLSec:          geti("MODEL_CATALOG_TTL_SEC", DefaultCatalogTTLSec),
		StatusWriteIntervalSec: geti("MODEL_STATUS_WRITE_INTERVAL_SEC", DefaultStatusWriteIntervalSec),
		MaxEvents:              int(geti("MODEL_STATE_MAX_EVENTS", DefaultMaxEvents)),
		MaxCacheKeys:           int(geti("MODEL_STATE_MAX_CACHE_KEYS", DefaultMaxCacheKeys)),
	}
	if ttlSec > 0 {
		cfg.CatalogTTLSec = ttlSec
	}
	return cfg, firstErr
}

func trimPy(s string) string { return model.PyStrip(s) }

type throttleKey struct{ scope, model, endpoint string }

type throttled struct {
	at     float64
	result StatusResult
}

// StateStore is the per-provider catalog and account-scoped availability store (ModelStateStore). All writes run
// on the DB's writer goroutine; the throttle cache and prune counters are therefore only touched serially.
type StateStore struct {
	db       *DB
	provider string
	cfg      StateConfig

	mu           sync.Mutex // guards the throttle cache and prune counter
	lastWrite    map[throttleKey]throttled
	pruneCounter int
}

// State returns the state store of provider on this database.
func (d *DB) State(provider string, cfg StateConfig) *StateStore {
	if cfg.CatalogTTLSec <= 0 {
		cfg.CatalogTTLSec = DefaultCatalogTTLSec
	}
	if cfg.StatusWriteIntervalSec < 0 {
		cfg.StatusWriteIntervalSec = DefaultStatusWriteIntervalSec
	}
	if cfg.MaxEvents <= 0 {
		cfg.MaxEvents = DefaultMaxEvents
	}
	if cfg.MaxCacheKeys <= 0 {
		cfg.MaxCacheKeys = DefaultMaxCacheKeys
	}
	return &StateStore{db: d, provider: provider, cfg: cfg, lastWrite: map[throttleKey]throttled{}}
}

// Provider is the provider this store is scoped to.
func (s *StateStore) Provider() string { return s.provider }

// CatalogTTLSec is the configured catalog freshness window.
func (s *StateStore) CatalogTTLSec() int64 { return s.cfg.CatalogTTLSec }

// entryID is ModelStateStore._model_id: str(entry) stripped for a string, str(id or model or "") stripped for a
// dict, "" for anything else.
func entryID(e model.CatalogEntry) string {
	switch e.Kind {
	case model.EntryString:
		return model.PyStrip(e.ID)
	case model.EntryObject:
		if raw, ok := e.Obj.Get("id"); ok && model.PyTruthy(raw) {
			return model.PyStrip(model.PyStr(raw))
		}
		if raw, ok := e.Obj.Get("model"); ok && model.PyTruthy(raw) {
			return model.PyStrip(model.PyStr(raw))
		}
	}
	return ""
}

// UpsertCatalog persists a catalog snapshot (upsert_catalog). The batch is validated first
// (model.ValidateCatalogEntries; the whole batch is rejected on the first failure). Each entry becomes one row
// (provider, model_id, metadata_json = json.dumps(entry, ensure_ascii=False), source, catalog_seen_at = now,
// expires_at = now + ttl, is_listed = 1); a bare id stores {"id": id}. retireAbsent soft-retires (is_listed = 0)
// every listed row missing from the batch; it is opt-in and the central registry never uses it, so ids absent
// from a later ingest stay listed (additive, MODEL-032). It returns the sorted unique ids. An empty batch writes
// nothing.
func (s *StateStore) UpsertCatalog(entries []model.CatalogEntry, source string, ttlSec int64, retireAbsent bool) ([]string, error) {
	if source == "" {
		source = "upstream"
	}
	ttl := ttlSec
	if ttl <= 0 {
		ttl = s.cfg.CatalogTTLSec
	}
	if err := model.ValidateCatalogEntries(entries); err != nil {
		return nil, err
	}
	type row struct{ id, doc string }
	var rows []row
	for _, e := range entries {
		id := entryID(e)
		if id == "" {
			continue
		}
		var doc []byte
		var err error
		if e.Kind == model.EntryObject {
			doc, err = e.Obj.Encode(jsonedit.SSEData)
		} else {
			o := jsonedit.NewObj()
			if err = o.Set("id", id); err == nil {
				doc, err = o.Encode(jsonedit.SSEData)
			}
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows, row{id, string(doc)})
	}
	set := map[string]struct{}{}
	for _, r := range rows {
		set[r.id] = struct{}{}
	}
	unique := make([]string, 0, len(set))
	for id := range set {
		unique = append(unique, id)
	}
	sort.Strings(unique)
	if len(unique) == 0 {
		return []string{}, nil
	}
	now := s.db.nowSec()
	err := s.db.write(func(tx *sql.Tx) error {
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO model_catalog
                       (provider,model_id,metadata_json,source,catalog_seen_at,expires_at,is_listed)
                       VALUES(?,?,?,?,?,?,1)
                       ON CONFLICT(provider,model_id) DO UPDATE SET
                         metadata_json=excluded.metadata_json,
                         source=excluded.source,
                         catalog_seen_at=excluded.catalog_seen_at,
                         expires_at=excluded.expires_at,
                         is_listed=1`, s.provider, r.id, r.doc, source, now, now+float64(ttl)); err != nil {
				return err
			}
		}
		if retireAbsent {
			args := make([]interface{}, 0, len(unique)+1)
			args = append(args, s.provider)
			ph := make([]byte, 0, len(unique)*2)
			for i, id := range unique {
				if i > 0 {
					ph = append(ph, ',')
				}
				ph = append(ph, '?')
				args = append(args, id)
			}
			if _, err := tx.Exec("UPDATE model_catalog SET is_listed=0 "+
				"WHERE provider=? AND is_listed=1 AND model_id NOT IN ("+string(ph)+")", args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return unique, nil
}

// GetCatalog returns the listed catalog rows ordered by model id (get_catalog). freshOnly keeps only rows whose
// expires_at has not passed. The metadata documents come back as parsed objects with unknown fields and key order
// intact; a corrupt document or one that is not an object is replaced by {"id": <row id>} (never failing), and a
// missing "id" is added (setdefault). Internal timestamps stay in SQLite.
func (s *StateStore) GetCatalog(freshOnly bool) ([]*jsonedit.Obj, error) {
	q := "SELECT model_id, metadata_json FROM model_catalog WHERE provider=? AND is_listed=1"
	args := []interface{}{s.provider}
	if freshOnly {
		q += " AND expires_at >= ?"
		args = append(args, s.db.nowSec())
	}
	q += " ORDER BY model_id"
	rows, err := s.db.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*jsonedit.Obj{}
	for rows.Next() {
		var id, doc string
		if err := rows.Scan(&id, &doc); err != nil {
			return nil, err
		}
		if doc == "" {
			doc = "{}"
		}
		obj, perr := jsonedit.Parse([]byte(doc))
		if perr != nil {
			if errors.Is(perr, jsonedit.ErrNotObject) {
				s.db.logf("catalog metadata is not an object for %s", id)
			} else {
				s.db.logf("catalog metadata corrupt for %s", id)
			}
			obj = jsonedit.NewObj()
			_ = obj.Set("id", id)
		}
		if !obj.Has("id") {
			_ = obj.Set("id", id)
		}
		out = append(out, obj)
	}
	return out, rows.Err()
}

// GetIDs returns the ids of GetCatalog (rows that carry an id).
func (s *StateStore) GetIDs(freshOnly bool) ([]string, error) {
	items, err := s.GetCatalog(freshOnly)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(items))
	for _, o := range items {
		if raw, ok := o.Get("id"); ok && model.PyTruthy(raw) {
			ids = append(ids, model.PyStr(raw))
		}
	}
	return ids, nil
}

// CatalogAgeSec is max(0, now - MAX(catalog_seen_at)) over the listed rows; ok is false when there is none.
func (s *StateStore) CatalogAgeSec() (age float64, ok bool, err error) {
	var seen sql.NullFloat64
	if err = s.db.db.QueryRow("SELECT MAX(catalog_seen_at) AS seen FROM model_catalog WHERE provider=? AND is_listed=1",
		s.provider).Scan(&seen); err != nil {
		return 0, false, err
	}
	if !seen.Valid {
		return 0, false, nil
	}
	a := s.db.nowSec() - seen.Float64
	if a < 0 {
		a = 0
	}
	return a, true, nil
}

// truncate cuts s to n characters (Python slicing).
func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// RecordCatalogAttempt records a refresh attempt (last_attempt = now; source cut to 512 characters).
func (s *StateStore) RecordCatalogAttempt(source string) error {
	now := s.db.nowSec()
	return s.db.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO model_catalog_status(provider,source,last_attempt,
                       last_success,last_success_count,last_error_at,last_error_code,last_error_detail)
                       VALUES(?,?,?,NULL,0,NULL,'','')
                       ON CONFLICT(provider) DO UPDATE SET source=excluded.source,
                       last_attempt=excluded.last_attempt`, s.provider, truncate(source, 512), now)
		return err
	})
}

// RecordCatalogSuccess commits the successful-refresh watermark and clears the error fields.
func (s *StateStore) RecordCatalogSuccess(source string, count int) error {
	now := s.db.nowSec()
	return s.db.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO model_catalog_status(provider,source,last_attempt,
                       last_success,last_success_count,last_error_at,last_error_code,last_error_detail)
                       VALUES(?,?,?,?,?,NULL,'','')
                       ON CONFLICT(provider) DO UPDATE SET source=excluded.source,
                       last_success=excluded.last_success,last_success_count=excluded.last_success_count,
                       last_error_at=NULL,last_error_code='',last_error_detail=''`,
			s.provider, truncate(source, 512), now, now, count)
		return err
	})
}

// RecordCatalogFailure persists a sanitized refresh failure while the last-good rows stay untouched. The code
// defaults to "refresh_failed" (cut to 128 characters); the detail is sanitize_error_detail(detail) cut to 512
// characters (an empty detail therefore stores the JSON string "\"\"", exactly like the original).
func (s *StateStore) RecordCatalogFailure(source, code, detail string) error {
	now := s.db.nowSec()
	if code == "" {
		code = "refresh_failed"
	}
	code = truncate(code, 128)
	det := truncate(model.SanitizeErrorDetail(detail, model.DefaultDetailChars), 512)
	return s.db.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO model_catalog_status(provider,source,last_attempt,
                       last_success,last_success_count,last_error_at,last_error_code,last_error_detail)
                       VALUES(?,?,?,NULL,0,?,?,?)
                       ON CONFLICT(provider) DO UPDATE SET source=excluded.source,
                       last_error_at=excluded.last_error_at,last_error_code=excluded.last_error_code,
                       last_error_detail=excluded.last_error_detail`,
			s.provider, truncate(source, 512), now, now, code, det)
		return err
	})
}

// CatalogError is the last_error object of a catalog status.
type CatalogError struct {
	Code   string
	Detail string // "" renders as null
	At     *float64
}

// CatalogStatus is the freshness/error state of the provider catalog (catalog_status()).
type CatalogStatus struct {
	Provider         string
	State            string // "fresh" | "stale" | "unavailable"
	Stale            bool
	AgeSec           *float64
	LastAttempt      *float64
	LastSuccess      *float64
	LastSuccessCount int64
	LastError        *CatalogError
}

func nullF(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Float64
	return &v
}

// CatalogStatus computes the status. With no status row the success watermark is MAX(catalog_seen_at) of the
// listed rows and the count their number. stale = no success, or age >= ttl, or the last error is not older than
// the last success; state is "unavailable" (no success and no rows), else "stale"/"fresh".
func (s *StateStore) CatalogStatus() (CatalogStatus, error) {
	now := s.db.nowSec()
	var (
		lastAttempt, lastSuccess, lastErrAt sql.NullFloat64
		count                               int64
		code, detail                        string
	)
	err := s.db.db.QueryRow(`SELECT last_attempt,last_success,last_success_count,last_error_at,last_error_code,last_error_detail
                FROM model_catalog_status WHERE provider=?`, s.provider).
		Scan(&lastAttempt, &lastSuccess, &count, &lastErrAt, &code, &detail)
	switch {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		lastAttempt, lastErrAt, code, detail = sql.NullFloat64{}, sql.NullFloat64{}, "", ""
		if err := s.db.db.QueryRow("SELECT MAX(catalog_seen_at), COUNT(*) FROM model_catalog WHERE provider=? AND is_listed=1",
			s.provider).Scan(&lastSuccess, &count); err != nil {
			return CatalogStatus{}, err
		}
	default:
		return CatalogStatus{}, err
	}
	st := CatalogStatus{Provider: s.provider, LastAttempt: nullF(lastAttempt), LastSuccess: nullF(lastSuccess), LastSuccessCount: count}
	if lastSuccess.Valid {
		age := now - lastSuccess.Float64
		if age < 0 {
			age = 0
		}
		st.AgeSec = &age
	}
	stale := !lastSuccess.Valid ||
		(st.AgeSec != nil && *st.AgeSec >= float64(s.cfg.CatalogTTLSec)) ||
		(lastErrAt.Valid && (!lastSuccess.Valid || lastErrAt.Float64 >= lastSuccess.Float64))
	st.Stale = stale
	switch {
	case !lastSuccess.Valid && count == 0:
		st.State = "unavailable"
	case stale:
		st.State = "stale"
	default:
		st.State = "fresh"
	}
	if code != "" {
		st.LastError = &CatalogError{Code: code, Detail: detail, At: nullF(lastErrAt)}
	}
	return st, nil
}

// Obj renders the status dict in the original's key order.
func (c CatalogStatus) Obj() *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("provider", c.Provider)
	_ = o.Set("state", c.State)
	_ = o.Set("stale", c.Stale)
	setF := func(k string, v *float64) {
		if v == nil {
			_ = o.Set(k, nil)
		} else {
			_ = o.Set(k, *v)
		}
	}
	setF("age_sec", c.AgeSec)
	setF("last_attempt", c.LastAttempt)
	setF("last_success", c.LastSuccess)
	_ = o.Set("last_success_count", c.LastSuccessCount)
	if c.LastError == nil {
		_ = o.Set("last_error", nil)
	} else {
		e := jsonedit.NewObj()
		_ = e.Set("code", c.LastError.Code)
		if c.LastError.Detail == "" {
			_ = e.Set("detail", nil)
		} else {
			_ = e.Set("detail", c.LastError.Detail)
		}
		setE := func(v *float64) {
			if v == nil {
				_ = e.Set("at", nil)
			} else {
				_ = e.Set("at", *v)
			}
		}
		setE(c.LastError.At)
		_ = o.Set("last_error", e)
	}
	return o
}

// SaveCatalogEnvelope retains the provider's list envelope (OpenRouter links/total_count) for cached views. The
// source is cut to 512 characters; an envelope above 16 MiB is rejected.
func (s *StateStore) SaveCatalogEnvelope(envelope *jsonedit.Obj, source string) error {
	if envelope == nil {
		return errors.New("catalog envelope must be an object")
	}
	enc, err := envelope.Encode(jsonedit.SSEData)
	if err != nil {
		return err
	}
	if len(enc) > maxEnvelopeBytes {
		return errors.New("catalog envelope is too large")
	}
	now := s.db.nowSec()
	return s.db.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO model_catalog_envelopes(provider,source,envelope_json,fetched_at)
                       VALUES(?,?,?,?) ON CONFLICT(provider) DO UPDATE SET source=excluded.source,
                       envelope_json=excluded.envelope_json,fetched_at=excluded.fetched_at`,
			s.provider, truncate(source, 512), string(enc), now)
		return err
	})
}

// GetCatalogEnvelope returns the retained envelope; ok is false when none is stored or it is unreadable.
func (s *StateStore) GetCatalogEnvelope() (*jsonedit.Obj, bool) {
	var doc string
	if err := s.db.db.QueryRow("SELECT envelope_json FROM model_catalog_envelopes WHERE provider=?", s.provider).Scan(&doc); err != nil {
		return nil, false
	}
	if doc == "" {
		doc = "{}"
	}
	o, err := jsonedit.Parse([]byte(doc))
	if err != nil {
		return nil, false
	}
	return o, true
}

// RecordContextLimit stores numeric rejection/probe evidence scoped to credential fingerprint + endpoint
// (record_context_limit). The model id is validated, the endpoint loses userinfo and query, only positive limits
// are kept and nothing is written when none is present. Expired rows are deleted on every write, the row expires at
// now + max(60, ttlSec). Raw credentials, prompts and error text are never stored.
func (s *StateStore) RecordContextLimit(modelID, credential, endpoint string, limits model.ContextLimits, ttlSec int64) error {
	now := s.db.nowSec()
	obs, ok, err := model.BuildContextObservation(modelID, credential, endpoint, limits, ttlSec, now)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return s.db.write(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM model_context_observations WHERE expires_at < ?", now); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO model_context_observations
                    (provider,account_scope,model_id,endpoint,limits_json,checked_at,expires_at)
                    VALUES(?,?,?,?,?,?,?)`, s.provider, obs.AccountScope, obs.ModelID, obs.Endpoint,
			obs.Limits.JSON(), obs.CheckedAt, obs.ExpiresAt)
		return err
	})
}

// ContextObservationsMap returns every non-expired observation of the provider grouped by model id.
func (s *StateStore) ContextObservationsMap() (map[string][]model.ContextObservation, error) {
	return s.contextObservations("", false)
}

// ContextObservations returns the non-expired observations of one model.
func (s *StateStore) ContextObservations(modelID string) ([]model.ContextObservation, error) {
	m, err := s.contextObservations(modelID, true)
	if err != nil {
		return nil, err
	}
	return m[modelID], nil
}

func (s *StateStore) contextObservations(modelID string, one bool) (map[string][]model.ContextObservation, error) {
	q := `SELECT model_id,account_scope,endpoint,limits_json,checked_at,expires_at
                FROM model_context_observations WHERE provider=? AND expires_at>?`
	args := []interface{}{s.provider, s.db.nowSec()}
	if one {
		q += " AND model_id=?"
		args = append(args, modelID)
	}
	rows, err := s.db.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]model.ContextObservation{}
	for rows.Next() {
		var o model.ContextObservation
		var limits string
		if err := rows.Scan(&o.ModelID, &o.AccountScope, &o.Endpoint, &limits, &o.CheckedAt, &o.ExpiresAt); err != nil {
			return nil, err
		}
		lim, perr := parseLimits(limits)
		if perr != nil {
			return nil, perr
		}
		o.Limits = lim
		o.Source = model.ObservationSourceError
		o.Scope = model.ObservationScope
		out[o.ModelID] = append(out[o.ModelID], o)
	}
	return out, rows.Err()
}

// RecordObservation records a model observation for the central registry.
// This implements the Persister.RecordObservation method.
func (s *StateStore) RecordObservation(modelID, credential, endpoint string, status int, reasonCode, reasonDetail string) error {
	return s.db.write(func(tx *sql.Tx) error {
		nowSec := s.db.nowSec()
		_, err := tx.Exec(`
			INSERT INTO model_observations
			(provider, model_id, credential, endpoint, http_status, reason_code, reason_detail, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, s.provider, modelID, credential, endpoint, status, reasonCode, reasonDetail, nowSec)
		return err
	})
}

// GetModelStatus returns the effective status for a model (for the FastFail check).
func (s *StateStore) GetModelStatus(modelID, accountScope, endpoint string) (*jsonedit.Obj, bool, error) {
	return s.EffectiveStatusFor(modelID, accountScope)
}

// GetRecentNegativeScopes returns recent negative scopes for a model (for the FastFail check).
func (s *StateStore) GetRecentNegativeScopes(model string, ttlSec float64) map[string]float64 {
	// TODO: Implement based on Python reference behavior
	return map[string]float64{}
}

// GetEffectiveStatus returns the effective status for a model.
func (s *StateStore) GetEffectiveStatus(modelID, accountScope string) (*jsonedit.Obj, bool, error) {
	return s.EffectiveStatusFor(modelID, accountScope)
}

// parseLimits decodes limits_json; non-positive/non-int values count as absent, like positive_int().
func parseLimits(doc string) (model.ContextLimits, error) {
	o, err := jsonedit.Parse([]byte(doc))
	if err != nil {
		return model.ContextLimits{}, err
	}
	var l model.ContextLimits
	get := func(k string) int64 {
		if raw, ok := o.Get(k); ok {
			if n, ok := model.PositiveInt(raw); ok {
				return n
			}
		}
		return 0
	}
	l.ContextWindow = get("context_window")
	l.InputTokens = get("input_tokens")
	l.MaxOutputTokens = get("max_output_tokens")
	return l, nil
}
