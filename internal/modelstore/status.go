// Parity: common/model_state.py:478-558,560-600,614-838 | MODEL-036, MODEL-043, CONTRACT-043
package modelstore

import (
	"database/sql"
	"sort"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// StatusResult is the dict returned by record_status.
type StatusResult struct {
	State                string
	ReasonCode           string
	ReasonDetail         string
	LastStatus           int
	CheckedAt            float64
	ConsecutiveFailures  int64
	ConsecutiveSuccesses int64
	AccountScope         string
}

// Obj renders the result dict in the original's key order.
func (r StatusResult) Obj() *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("state", r.State)
	_ = o.Set("reason_code", r.ReasonCode)
	_ = o.Set("reason_detail", r.ReasonDetail)
	_ = o.Set("last_status", r.LastStatus)
	_ = o.Set("checked_at", r.CheckedAt)
	_ = o.Set("consecutive_failures", r.ConsecutiveFailures)
	_ = o.Set("consecutive_successes", r.ConsecutiveSuccesses)
	_ = o.Set("account_scope", r.AccountScope)
	return o
}

// RecordStatus stores/updates the one row of (provider, account_scope, model_id, endpoint) in
// model_account_status and appends a model_state_events row (record_status).
//
// The observation is validated first (model.ValidateObservation) and the reason detail is run through
// SanitizeErrorDetail. consecutive_failures is previous+1 for every state other than "available" and 0 for it;
// consecutive_successes is the mirror; next_retry_at = now + max(0, retryAfterSec). In-process write throttle: when
// the same (account_scope, model_id, endpoint) was written less than MODEL_STATUS_WRITE_INTERVAL_SEC ago with the
// SAME state, the previous result is returned without any write (even when http status or reason differ).
// Housekeeping after every real write: the throttle cache keeps the MaxCacheKeys most recent keys and the events
// table is pruned to MaxEvents rows every 100 writes (oldest first).
func (s *StateStore) RecordStatus(modelID, accountScope, state string, statusCode int, reasonCode, reasonDetail, endpoint string, retryAfterSec int) (StatusResult, error) {
	v, err := model.ValidateObservation(modelID, accountScope, state, reasonCode, reasonDetail, endpoint)
	if err != nil {
		return StatusResult{}, err
	}
	detail := model.SanitizeErrorDetail(v.ReasonDetail, model.DefaultDetailChars)
	key := throttleKey{v.AccountScope, v.ModelID, v.Endpoint}
	var result StatusResult
	werr := s.db.writeAfter(func(tx *sql.Tx) error {
		now := s.db.nowSec()
		s.mu.Lock()
		if c, ok := s.lastWrite[key]; ok && c.result.State == v.State && now-c.at < float64(s.cfg.StatusWriteIntervalSec) {
			result = c.result
			s.mu.Unlock()
			return errThrottled
		}
		s.mu.Unlock()
		var oldFail, oldSucc int64
		haveOld := true
		err := tx.QueryRow(`SELECT consecutive_failures, consecutive_successes FROM model_account_status
                   WHERE provider=? AND account_scope=? AND model_id=? AND endpoint=?`,
			s.provider, v.AccountScope, v.ModelID, v.Endpoint).Scan(&oldFail, &oldSucc)
		if err == sql.ErrNoRows {
			haveOld = false
		} else if err != nil {
			return err
		}
		good := v.State == "available"
		var failures, successes int64
		if !good {
			failures = 1
			if haveOld {
				failures = oldFail + 1
			}
		} else {
			successes = 1
			if haveOld {
				successes = oldSucc + 1
			}
		}
		retry := retryAfterSec
		if retry < 0 {
			retry = 0
		}
		next := now + float64(retry)
		stored := truncate(detail, 4000)
		if _, err := tx.Exec(`INSERT INTO model_account_status
                   (provider,account_scope,model_id,endpoint,state,reason_code,reason_detail,
                    http_status,checked_at,consecutive_failures,consecutive_successes,next_retry_at)
                   VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
                   ON CONFLICT(provider,account_scope,model_id,endpoint) DO UPDATE SET
                    state=excluded.state,reason_code=excluded.reason_code,
                    reason_detail=excluded.reason_detail,http_status=excluded.http_status,
                    checked_at=excluded.checked_at,consecutive_failures=excluded.consecutive_failures,
                    consecutive_successes=excluded.consecutive_successes,next_retry_at=excluded.next_retry_at`,
			s.provider, v.AccountScope, v.ModelID, v.Endpoint, v.State, v.ReasonCode, stored,
			statusCode, now, failures, successes, next); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO model_state_events
                   (provider,account_scope,model_id,state,reason_code,http_status,detail,created_at)
                   VALUES(?,?,?,?,?,?,?,?)`,
			s.provider, v.AccountScope, v.ModelID, v.State, v.ReasonCode, statusCode, stored, now); err != nil {
			return err
		}
		result = StatusResult{
			State: v.State, ReasonCode: v.ReasonCode, ReasonDetail: stored, LastStatus: statusCode, CheckedAt: now,
			ConsecutiveFailures: failures, ConsecutiveSuccesses: successes, AccountScope: v.AccountScope,
		}
		return nil
	}, func() {
		s.mu.Lock()
		s.lastWrite[key] = throttled{at: result.CheckedAt, result: result}
		s.mu.Unlock()
	})
	if werr == errThrottled {
		return result, nil
	}
	if werr != nil {
		return StatusResult{}, werr
	}
	s.maybePrune()
	return result, nil
}

type throttleSignal struct{}

func (throttleSignal) Error() string { return "modelstore: write throttled" }

var errThrottled error = throttleSignal{}

// RecordError records the account-scoped outcome of a failed upstream call (record_error): the caller supplies the
// state and reason code of its error classification (errclass), the payload text is sanitized for storage and
// scopes the observation to the provider's account hint when the payload carries one, else to the credential
// fingerprint. The credential itself is never stored.
func (s *StateStore) RecordError(modelID, credential string, statusCode int, state, reasonCode, payload, endpoint string) (StatusResult, error) {
	detail := payload
	scope := model.ErrorAccountScope(credential, model.ErrorText(payload))
	return s.RecordStatus(modelID, scope, state, statusCode, reasonCode, detail, endpoint, 0)
}

// maybePrune is _maybe_prune: bound the throttle cache, prune the events table every 100 writes.
func (s *StateStore) maybePrune() {
	s.mu.Lock()
	if len(s.lastWrite) > s.cfg.MaxCacheKeys {
		type kv struct {
			k throttleKey
			v throttled
		}
		items := make([]kv, 0, len(s.lastWrite))
		for k, v := range s.lastWrite {
			items = append(items, kv{k, v})
		}
		sort.Slice(items, func(i, j int) bool { return items[i].v.at > items[j].v.at })
		keep := make(map[throttleKey]throttled, s.cfg.MaxCacheKeys)
		for _, it := range items[:s.cfg.MaxCacheKeys] {
			keep[it.k] = it.v
		}
		s.lastWrite = keep
	}
	s.pruneCounter++
	run := false
	if s.pruneCounter >= 100 {
		s.pruneCounter = 0
		run = true
	}
	s.mu.Unlock()
	if run {
		_, _ = s.PruneEvents(0)
	}
}

// ThrottleCacheSize is the number of keys in the in-memory write-throttle cache (bounded by MaxCacheKeys).
func (s *StateStore) ThrottleCacheSize() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.lastWrite)
}

// PruneEvents removes the oldest model_state_events beyond maxRows (0 = MODEL_STATE_MAX_EVENTS) and returns the
// number removed. A failure is logged and reported as 0 removed, as in the original.
func (s *StateStore) PruneEvents(maxRows int) (int, error) {
	limit := maxRows
	if limit <= 0 {
		limit = s.cfg.MaxEvents
	}
	removed := 0
	err := s.db.write(func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRow("SELECT COUNT(*) FROM model_state_events").Scan(&count); err != nil {
			return err
		}
		if count <= limit {
			return nil
		}
		del := count - limit
		if _, err := tx.Exec("DELETE FROM model_state_events WHERE id IN "+
			"(SELECT id FROM model_state_events ORDER BY created_at ASC LIMIT ?)", del); err != nil {
			return err
		}
		removed = del
		return nil
	})
	if err != nil {
		s.db.logf("[model-state] prune_events failed: %v", err)
		return 0, nil
	}
	if removed > 0 {
		s.db.logf("[model-state] pruned %d old events (kept %d)", removed, limit)
	}
	return removed, nil
}

// EventCount is the number of rows in model_state_events (all providers).
func (s *StateStore) EventCount() (int, error) {
	var n int
	err := s.db.db.QueryRow("SELECT COUNT(*) FROM model_state_events").Scan(&n)
	return n, err
}

// RecentNegativeScopes is the R-DEAD1 hard-negative coverage per account scope: {scope: age_sec} for scopes whose
// LATEST observation of the model is a 404/410 with state account_unavailable/globally_retired recorded within
// ttlSec. Anything fresher (a success, a 429) drops the scope, which makes the fast-fail self-healing. ttlSec <= 0
// disables it.
func (s *StateStore) RecentNegativeScopes(modelID string, ttlSec float64) (map[string]float64, error) {
	out := map[string]float64{}
	if ttlSec <= 0 {
		return out, nil
	}
	now := s.db.nowSec()
	rows, err := s.db.db.Query(`SELECT account_scope,
                              MAX(CASE WHEN http_status IN (404, 410)
                                        AND state IN ('account_unavailable','globally_retired')
                                   THEN checked_at END) AS neg_at,
                              MAX(checked_at) AS newest_any
                   FROM model_account_status
                   WHERE provider=? AND model_id=? AND checked_at > ?
                   GROUP BY account_scope`, s.provider, modelID, now-ttlSec)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var scope string
		var neg, newest sql.NullFloat64
		if err := rows.Scan(&scope, &neg, &newest); err != nil {
			return nil, err
		}
		if !neg.Valid {
			continue
		}
		n := neg.Float64
		if newest.Valid && newest.Float64 != 0 {
			n2 := newest.Float64
			if n2 > n+1e-6 {
				continue
			}
		}
		age := now - n
		if age < 0 {
			age = 0
		}
		out[scope] = age
	}
	return out, rows.Err()
}

// StatusRow is one raw model_account_status row.
type StatusRow struct {
	Provider             string
	AccountScope         string
	ModelID              string
	Endpoint             string
	State                string
	ReasonCode           string
	ReasonDetail         string
	HTTPStatus           int64
	CheckedAt            float64
	ConsecutiveFailures  int64
	ConsecutiveSuccesses int64
	NextRetryAt          float64
}

// Obj renders the row as dict(row): table column order.
func (r StatusRow) Obj() *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("provider", r.Provider)
	_ = o.Set("account_scope", r.AccountScope)
	_ = o.Set("model_id", r.ModelID)
	_ = o.Set("endpoint", r.Endpoint)
	_ = o.Set("state", r.State)
	_ = o.Set("reason_code", r.ReasonCode)
	_ = o.Set("reason_detail", r.ReasonDetail)
	_ = o.Set("http_status", r.HTTPStatus)
	_ = o.Set("checked_at", r.CheckedAt)
	_ = o.Set("consecutive_failures", r.ConsecutiveFailures)
	_ = o.Set("consecutive_successes", r.ConsecutiveSuccesses)
	_ = o.Set("next_retry_at", r.NextRetryAt)
	return o
}

func (s *StateStore) statusRows(where string, args ...interface{}) ([]StatusRow, error) {
	q := `SELECT provider,account_scope,model_id,endpoint,state,reason_code,reason_detail,http_status,checked_at,
                consecutive_failures,consecutive_successes,next_retry_at FROM model_account_status WHERE provider=?` + where +
		" ORDER BY checked_at DESC"
	rows, err := s.db.db.Query(q, append([]interface{}{s.provider}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StatusRow
	for rows.Next() {
		var r StatusRow
		if err := rows.Scan(&r.Provider, &r.AccountScope, &r.ModelID, &r.Endpoint, &r.State, &r.ReasonCode, &r.ReasonDetail,
			&r.HTTPStatus, &r.CheckedAt, &r.ConsecutiveFailures, &r.ConsecutiveSuccesses, &r.NextRetryAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// StatusRowsSince returns the raw observations checked at or after since, grouped by model, newest first.
func (s *StateStore) StatusRowsSince(since float64) (map[string][]StatusRow, error) {
	rows, err := s.statusRows(" AND checked_at>=?", since)
	if err != nil {
		return nil, err
	}
	out := map[string][]StatusRow{}
	for _, r := range rows {
		out[r.ModelID] = append(out[r.ModelID], r)
	}
	return out, nil
}

// StatusRowsFor returns the raw observations of one model, newest first.
func (s *StateStore) StatusRowsFor(modelID string, since float64) ([]StatusRow, error) {
	m, err := s.StatusRowsSince(since)
	if err != nil {
		return nil, err
	}
	return m[modelID], nil
}

type statusGroup struct {
	id      string
	entries []StatusRow // newest first
}

func (s *StateStore) statusGroups(accountScope, endpoint string) ([]statusGroup, error) {
	var where []string
	var args []interface{}
	if accountScope != "" {
		where = append(where, " AND account_scope=?")
		args = append(args, accountScope)
	}
	if endpoint != "" {
		where = append(where, " AND endpoint=?")
		args = append(args, endpoint)
	}
	rows, err := s.statusRows(strings.Join(where, ""), args...)
	if err != nil {
		return nil, err
	}
	var groups []statusGroup
	idx := map[string]int{}
	for _, r := range rows {
		i, ok := idx[r.ModelID]
		if !ok {
			i = len(groups)
			idx[r.ModelID] = i
			groups = append(groups, statusGroup{id: r.ModelID})
		}
		groups[i].entries = append(groups[i].entries, r)
	}
	return groups, nil
}

// newest is max(entries, key=checked_at): the first maximum wins.
func newest(rows []StatusRow) StatusRow {
	best := rows[0]
	for _, e := range rows[1:] {
		if e.CheckedAt > best.CheckedAt {
			best = e
		}
	}
	return best
}

func (g statusGroup) distinct() (states, scopes, endpoints int) {
	st, sc, en := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}
	for _, e := range g.entries {
		st[e.State] = struct{}{}
		sc[e.AccountScope] = struct{}{}
		en[e.Endpoint] = struct{}{}
	}
	return len(st), len(sc), len(en)
}

func (g statusGroup) mixedObj() *jsonedit.Obj {
	_, scopes, endpoints := g.distinct()
	o := jsonedit.NewObj()
	_ = o.Set("model_id", g.id)
	_ = o.Set("state", "mixed")
	_ = o.Set("reason_code", "MULTIPLE_ACCOUNT_OR_ENDPOINT_STATES")
	_ = o.Set("reason_detail", "Availability differs by account or endpoint")
	_ = o.Set("http_status", 0)
	_ = o.Set("checked_at", newest(g.entries).CheckedAt)
	_ = o.Set("scope_count", scopes)
	_ = o.Set("endpoint_count", endpoints)
	scoped := make([]interface{}, 0, len(g.entries))
	for _, e := range g.entries {
		so := jsonedit.NewObj()
		_ = so.Set("account_scope", e.AccountScope)
		_ = so.Set("endpoint", e.Endpoint)
		_ = so.Set("state", e.State)
		_ = so.Set("reason_code", e.ReasonCode)
		_ = so.Set("reason_detail", e.ReasonDetail)
		_ = so.Set("http_status", e.HTTPStatus)
		_ = so.Set("checked_at", e.CheckedAt)
		scoped = append(scoped, so)
	}
	_ = o.Set("scoped_states", scoped)
	return o
}

func (g statusGroup) detailed() *jsonedit.Obj {
	states, scopes, endpoints := g.distinct()
	if states > 1 {
		return g.mixedObj()
	}
	o := newest(g.entries).Obj()
	if scopes > 1 {
		_ = o.Set("account_scope", "multiple")
	}
	if endpoints > 1 {
		_ = o.Set("endpoint", "multiple")
	}
	return o
}

// StatusMap returns the diagnostic scoped status per model without collapsing conflicting accounts: a model
// observed in more than one state is "mixed" (reason_code MULTIPLE_ACCOUNT_OR_ENDPOINT_STATES) with the scoped
// states attached; otherwise the newest row, with account_scope/endpoint "multiple" when several differ.
func (s *StateStore) StatusMap(accountScope, endpoint string) (map[string]*jsonedit.Obj, error) {
	groups, err := s.statusGroups(accountScope, endpoint)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*jsonedit.Obj, len(groups))
	for _, g := range groups {
		out[g.id] = g.detailed()
	}
	return out, nil
}

// StatusFor is StatusMap(scope)[modelID].
func (s *StateStore) StatusFor(modelID, accountScope string) (*jsonedit.Obj, bool, error) {
	m, err := s.StatusMap(accountScope, "")
	if err != nil {
		return nil, false, err
	}
	o, ok := m[modelID]
	return o, ok, nil
}

// EffectiveStatusMap is the request-usable availability: a "mixed" model is "available" when at least one
// account/endpoint accepted it (the router can rotate to that credential), else the newest concrete failure;
// observed_state keeps "mixed" and effective_state the verdict. The scoped_states stay attached.
func (s *StateStore) EffectiveStatusMap(accountScope, endpoint string) (map[string]*jsonedit.Obj, error) {
	groups, err := s.statusGroups(accountScope, endpoint)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*jsonedit.Obj, len(groups))
	for _, g := range groups {
		states, _, _ := g.distinct()
		if states <= 1 {
			out[g.id] = g.detailed()
			continue
		}
		merged := g.mixedObj()
		var avail []StatusRow
		for _, e := range g.entries {
			if e.State == "available" {
				avail = append(avail, e)
			}
		}
		if len(avail) > 0 {
			w := newest(avail)
			_ = merged.Set("state", "available")
			_ = merged.Set("reason_code", "OK")
			_ = merged.Set("reason_detail", "At least one configured account/endpoint accepted the model")
			_ = merged.Set("http_status", 200)
			_ = merged.Set("endpoint", w.Endpoint)
			_ = merged.Set("checked_at", w.CheckedAt)
			_ = merged.Set("effective_state", "available")
		} else {
			w := newest(g.entries)
			_ = merged.Set("state", w.State)
			// winner.get("reason_code") or the aggregate's: an empty winner value falls back to the aggregate text.
			if w.ReasonCode != "" {
				_ = merged.Set("reason_code", w.ReasonCode)
			}
			if w.ReasonDetail != "" {
				_ = merged.Set("reason_detail", w.ReasonDetail)
			}
			_ = merged.Set("http_status", w.HTTPStatus)
			_ = merged.Set("endpoint", w.Endpoint)
			_ = merged.Set("checked_at", w.CheckedAt)
			_ = merged.Set("effective_state", w.State)
		}
		_ = merged.Set("observed_state", "mixed")
		out[g.id] = merged
	}
	return out, nil
}

// EffectiveStatusFor is EffectiveStatusMap(scope)[modelID].
func (s *StateStore) EffectiveStatusFor(modelID, accountScope string) (*jsonedit.Obj, bool, error) {
	m, err := s.EffectiveStatusMap(accountScope, "")
	if err != nil {
		return nil, false, err
	}
	o, ok := m[modelID]
	return o, ok, nil
}
