// Parity: common/model_state.py:269-413,415-476,478-558,614-838 | MODEL-036, MODEL-050, RESPONSES-034, RESPONSES-047, MODEL-049, CONTRACT-043
package modelstore

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/model"
)

func newState(t *testing.T, cfg StateConfig) (*StateStore, *DB, *fakeClock, string) {
	t.Helper()
	clk := newClock()
	path := tempDBPath(t)
	d := openDB(t, path, clk)
	return d.State("nous", cfg), d, clk, path
}

func TestC_MODEL_036_counters_throttle_and_result_shape(t *testing.T) {
	st, _, clk, path := newState(t, StateConfig{StatusWriteIntervalSec: 60})
	raw := rawDB(t, path)

	r1, err := st.RecordStatus("m1", "scopeA", "key_rate_limited", 429, "RATE", "slow down", "ep", 30)
	if err != nil {
		t.Fatal(err)
	}
	if r1.ConsecutiveFailures != 1 || r1.ConsecutiveSuccesses != 0 || r1.LastStatus != 429 || r1.AccountScope != "scopeA" {
		t.Fatalf("first result = %+v", r1)
	}
	// exact result dict keys, in order
	if got := string(r1.Obj().Bytes()); !strings.HasPrefix(got, `{"state":"key_rate_limited","reason_code":"RATE","reason_detail":`) ||
		!strings.Contains(got, `"last_status":429,"checked_at":`) || !strings.HasSuffix(got, `"consecutive_failures":1,"consecutive_successes":0,"account_scope":"scopeA"}`) {
		t.Fatalf("result dict = %s", got)
	}
	var next, checked float64
	raw.QueryRow("SELECT next_retry_at, checked_at FROM model_account_status").Scan(&next, &checked)
	if next-checked != 30 {
		t.Fatalf("next_retry_at - checked_at = %v, want 30 (retry_after_sec)", next-checked)
	}

	// same state inside the write interval: the previous result is returned with NO write, even if http_status and
	// reason differ
	clk.Advance(10 * time.Second)
	r2, err := st.RecordStatus("m1", "scopeA", "key_rate_limited", 500, "OTHER", "different", "ep", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r1, r2) {
		t.Fatalf("throttled result = %+v, want the previous %+v", r2, r1)
	}
	if n := countRows(t, raw, "SELECT COUNT(*) FROM model_state_events"); n != 1 {
		t.Fatalf("events after throttled write = %d, want 1", n)
	}

	// a different state is written and increments (failures count any state != available)
	r3, _ := st.RecordStatus("m1", "scopeA", "account_unavailable", 404, "NF", "nope", "ep", 0)
	if r3.ConsecutiveFailures != 2 || r3.State != "account_unavailable" {
		t.Fatalf("different state result = %+v", r3)
	}
	// success resets the failure streak and starts the success streak
	r4, _ := st.RecordStatus("m1", "scopeA", "available", 200, "OK", "", "ep", 0)
	if r4.ConsecutiveFailures != 0 || r4.ConsecutiveSuccesses != 1 {
		t.Fatalf("success result = %+v", r4)
	}
	// after the interval, the same state writes again and the streak grows
	clk.Advance(61 * time.Second)
	r5, _ := st.RecordStatus("m1", "scopeA", "available", 200, "OK", "", "ep", 0)
	if r5.ConsecutiveSuccesses != 2 {
		t.Fatalf("second success = %+v", r5)
	}
	clk.Advance(61 * time.Second)
	r6, _ := st.RecordStatus("m1", "scopeA", "key_rate_limited", 429, "RATE", "", "ep", 0)
	if r6.ConsecutiveFailures != 1 || r6.ConsecutiveSuccesses != 0 {
		t.Fatalf("failure after success = %+v", r6)
	}
	if n := countRows(t, raw, "SELECT COUNT(*) FROM model_account_status"); n != 1 {
		t.Fatalf("one row per (provider, scope, model, endpoint): %d", n)
	}
	if n := countRows(t, raw, "SELECT COUNT(*) FROM model_state_events"); n != 5 {
		t.Fatalf("events = %d, want 5 (one per real write)", n)
	}
	// the throttle key is (scope, model, endpoint): another scope or endpoint is never throttled
	if _, err := st.RecordStatus("m1", "scopeB", "key_rate_limited", 429, "RATE", "", "ep", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordStatus("m1", "scopeA", "key_rate_limited", 429, "RATE", "", "ep2", 0); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, raw, "SELECT COUNT(*) FROM model_account_status"); n != 3 {
		t.Fatalf("rows after other scope/endpoint = %d, want 3", n)
	}
}

func TestC_MODEL_036_validation_and_sanitization_before_storage(t *testing.T) {
	st, _, _, path := newState(t, StateConfig{})
	raw := rawDB(t, path)
	secret := "nvapi-SECRETSECRETSECRET123"
	detail := `{"detail": "bad key ` + secret + ` for account acct-12345", "messages": [{"content": "my prompt"}], "status": 401}`
	res, err := st.RecordStatus("m1", "scopeA", "account_unavailable", 401, "AUTH", detail, "https://u/v1/chat", 0)
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	raw.QueryRow("SELECT reason_detail FROM model_account_status").Scan(&stored)
	for _, banned := range []string{secret, "acct-12345", "my prompt"} {
		if strings.Contains(stored, banned) || strings.Contains(res.ReasonDetail, banned) {
			t.Fatalf("stored detail leaks %q: %s", banned, stored)
		}
	}
	if stored != res.ReasonDetail || !strings.Contains(stored, "[REDACTED]") {
		t.Fatalf("stored = %s result = %s", stored, res.ReasonDetail)
	}
	var evDetail string
	raw.QueryRow("SELECT detail FROM model_state_events").Scan(&evDetail)
	if evDetail != stored {
		t.Fatalf("event detail %q != status detail %q", evDetail, stored)
	}
	// detail bounded to 4000 chars
	long := strings.Repeat("x", 10000)
	r2, _ := st.RecordStatus("m2", "scopeA", "key_rate_limited", 429, "R", long, "", 0)
	if len([]rune(r2.ReasonDetail)) > 4000 {
		t.Fatalf("detail len = %d", len([]rune(r2.ReasonDetail)))
	}
	// invalid inputs are rejected before any write
	for _, tc := range []struct{ id, state string }{{"", "available"}, {"a/../b", "available"}, {"m", "bogus_state"}, {"a\x01b", "available"}} {
		if _, err := st.RecordStatus(tc.id, "s", tc.state, 0, "", "", "", 0); err == nil {
			t.Errorf("RecordStatus(%q,%q) accepted", tc.id, tc.state)
		}
	}
	// empty scope becomes "unknown"; "mixed" is an allowed state
	r3, err := st.RecordStatus("m3", "  ", "mixed", 0, "", "", "", 0)
	if err != nil || r3.AccountScope != "unknown" {
		t.Fatalf("empty scope result = %+v, %v", r3, err)
	}
}

func TestC_MODEL_036_housekeeping_bounds_events_and_throttle_cache(t *testing.T) {
	st, _, _, path := newState(t, StateConfig{MaxEvents: 150, MaxCacheKeys: 20, StatusWriteIntervalSec: 60})
	raw := rawDB(t, path)
	for i := 0; i < 230; i++ {
		id := "model-" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26))
		if _, err := st.RecordStatus(id, "s", "available", 200, "OK", "", "", 0); err != nil {
			t.Fatal(err)
		}
	}
	if got := st.ThrottleCacheSize(); got > 20 {
		t.Fatalf("throttle cache = %d keys, want <= MODEL_STATE_MAX_CACHE_KEYS=20", got)
	}
	// pruned every 100 writes: at write 200 the table (200 rows) was cut back to 150, 30 more rows were added
	if n := countRows(t, raw, "SELECT COUNT(*) FROM model_state_events"); n != 180 {
		t.Fatalf("events = %d, want 180 (150 kept at the 200th write + 30)", n)
	}
	removed, err := st.PruneEvents(0)
	if err != nil || removed != 30 {
		t.Fatalf("PruneEvents = %d, %v; want 30 removed", removed, err)
	}
	if n, _ := st.EventCount(); n != 150 {
		t.Fatalf("events after prune = %d, want 150", n)
	}
	// oldest first by created_at: the oldest surviving event is newer than anything pruned
	removed, _ = st.PruneEvents(10)
	if removed != 140 {
		t.Fatalf("PruneEvents(10) = %d, want 140", removed)
	}
}

func TestC_MODEL_036_state_config_env_names_and_defaults(t *testing.T) {
	cfg, err := StateConfigFromEnv(func(string) string { return "" }, 0)
	if err != nil || cfg.CatalogTTLSec != 21600 || cfg.StatusWriteIntervalSec != 60 || cfg.MaxEvents != 10000 || cfg.MaxCacheKeys != 5000 {
		t.Fatalf("defaults = %+v, %v", cfg, err)
	}
	env := map[string]string{"MODEL_CATALOG_TTL_SEC": "120", "MODEL_STATUS_WRITE_INTERVAL_SEC": "5", "MODEL_STATE_MAX_EVENTS": "7", "MODEL_STATE_MAX_CACHE_KEYS": "3"}
	cfg, err = StateConfigFromEnv(func(k string) string { return env[k] }, 0)
	if err != nil || cfg.CatalogTTLSec != 120 || cfg.StatusWriteIntervalSec != 5 || cfg.MaxEvents != 7 || cfg.MaxCacheKeys != 3 {
		t.Fatalf("env config = %+v, %v", cfg, err)
	}
	// the constructor argument wins over MODEL_CATALOG_TTL_SEC
	cfg, _ = StateConfigFromEnv(func(k string) string { return env[k] }, 999)
	if cfg.CatalogTTLSec != 999 {
		t.Fatalf("ttl arg = %d", cfg.CatalogTTLSec)
	}
	// a set value that is not an integer is a startup error (the original raises at construction)
	if _, err := StateConfigFromEnv(func(k string) string {
		if k == "MODEL_STATE_MAX_EVENTS" {
			return "lots"
		}
		return ""
	}, 0); err == nil {
		t.Fatal("non-numeric MODEL_STATE_MAX_EVENTS accepted")
	}
}

func TestC_MODEL_050_catalog_status_fresh_stale_unavailable_with_fake_clock(t *testing.T) {
	st, _, clk, _ := newState(t, StateConfig{CatalogTTLSec: 1000})
	// nothing recorded and no rows
	s0, err := st.CatalogStatus()
	if err != nil || s0.State != "unavailable" || !s0.Stale || s0.AgeSec != nil || s0.LastError != nil || s0.LastSuccessCount != 0 {
		t.Fatalf("empty status = %+v, %v", s0, err)
	}
	if _, ok, _ := st.CatalogAgeSec(); ok {
		t.Fatal("catalog_age_sec of an empty catalog must be null")
	}
	// rows but no status row: success = MAX(catalog_seen_at), count = listed rows
	st.UpsertCatalog(objEntries(t, `{"id":"a"}`, `{"id":"b"}`), "src", 0, false)
	s1, _ := st.CatalogStatus()
	if s1.State != "fresh" || s1.Stale || s1.LastSuccessCount != 2 || s1.LastSuccess == nil || *s1.LastSuccess != clk.Sec() || s1.LastAttempt != nil {
		t.Fatalf("rows-only status = %+v", s1)
	}
	// TTL boundary: age < ttl fresh, age >= ttl stale
	clk.Advance(999 * time.Second)
	if s, _ := st.CatalogStatus(); s.State != "fresh" || s.Stale {
		t.Fatalf("age 999 < ttl: %+v", s)
	}
	clk.Advance(1 * time.Second)
	s2, _ := st.CatalogStatus()
	if s2.State != "stale" || !s2.Stale || *s2.AgeSec != 1000 {
		t.Fatalf("age == ttl must be stale: %+v", s2)
	}
	age, ok, _ := st.CatalogAgeSec()
	if !ok || age != 1000 {
		t.Fatalf("catalog_age_sec = %v %v", age, ok)
	}
	// attempt + success rows
	if err := st.RecordCatalogAttempt("src"); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordCatalogSuccess("src", 2); err != nil {
		t.Fatal(err)
	}
	s3, _ := st.CatalogStatus()
	if s3.State != "fresh" || s3.Stale || s3.LastError != nil || *s3.AgeSec != 0 {
		t.Fatalf("after success = %+v", s3)
	}
	// a failure after the success makes it stale even inside the TTL; code/detail recorded, last-good rows kept
	clk.Advance(5 * time.Second)
	if err := st.RecordCatalogFailure("src", "OSError", "dial tcp 10.0.0.1: nvapi-abcdef123456 refused"); err != nil {
		t.Fatal(err)
	}
	s4, _ := st.CatalogStatus()
	if s4.State != "stale" || !s4.Stale || s4.LastError == nil || s4.LastError.Code != "OSError" {
		t.Fatalf("after failure = %+v", s4)
	}
	if strings.Contains(s4.LastError.Detail, "nvapi-abcdef123456") {
		t.Fatalf("failure detail not sanitized: %s", s4.LastError.Detail)
	}
	if ids, _ := st.GetIDs(false); len(ids) != 2 {
		t.Fatalf("last-good rows lost: %v", ids)
	}
	if s4.AgeSec == nil || *s4.AgeSec != 5 {
		t.Fatalf("original age must be preserved: %+v", s4.AgeSec)
	}
	// dict shape and key order
	if got := string(s4.Obj().Bytes()); !strings.HasPrefix(got, `{"provider":"nous","state":"stale","stale":true,"age_sec":5.0,"last_attempt":`) ||
		!strings.Contains(got, `"last_success_count":2,"last_error":{"code":"OSError","detail":"`) {
		t.Fatalf("status dict = %s", got)
	}
	// success clears the error fields
	st.RecordCatalogSuccess("src", 2)
	if s, _ := st.CatalogStatus(); s.State != "fresh" || s.LastError != nil {
		t.Fatalf("success must clear the error: %+v", s)
	}
	// default failure code, 128-char cap, 512-char source cap
	st.RecordCatalogFailure(strings.Repeat("s", 600), "", "")
	if s, _ := st.CatalogStatus(); s.LastError == nil || s.LastError.Code != "refresh_failed" {
		t.Fatalf("default code: %+v", s.LastError)
	}
	st.RecordCatalogFailure("src", strings.Repeat("C", 300), "x")
	if s, _ := st.CatalogStatus(); len(s.LastError.Code) != 128 {
		t.Fatalf("code len = %d, want 128", len(s.LastError.Code))
	}
	// failed attempt before any success: unavailable (no success, no rows)
	other := st.db.State("other", StateConfig{})
	other.RecordCatalogFailure("src", "OSError", "")
	if s, _ := other.CatalogStatus(); s.State != "unavailable" || !s.Stale || s.LastError == nil {
		t.Fatalf("failure-only status = %+v", s)
	}
}

func TestC_RESPONSES_034_scoped_rejection_evidence(t *testing.T) {
	st, _, clk, path := newState(t, StateConfig{})
	raw := rawDB(t, path)
	secret := "sk-SUPERSECRETCREDENTIAL999"

	// invalid model ids are rejected (the transport swallows the error with a warning)
	for _, bad := range []string{"", "a/../b", "a/./b", "x\x00y", strings.Repeat("m", 513)} {
		if err := st.RecordContextLimit(bad, secret, "https://h/p", model.ContextLimits{ContextWindow: 4096}, 3600); err == nil {
			t.Errorf("model id %q accepted", bad)
		}
	}
	// no positive limit at all: nothing is stored
	if err := st.RecordContextLimit("m1", secret, "https://h/p", model.ContextLimits{}, 3600); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, raw, "SELECT COUNT(*) FROM model_context_observations"); n != 0 {
		t.Fatalf("rows for empty limits = %d", n)
	}
	// endpoint keeps scheme://host[:port]/path; userinfo and query removed; credential -> sha256[:24]
	if err := st.RecordContextLimit("m1", secret, "https://user:pw@Route.test:8443/v1/responses?api_key=xyz#frag",
		model.ContextLimits{ContextWindow: 8192, MaxOutputTokens: 1024}, 3600); err != nil {
		t.Fatal(err)
	}
	var scope, ep, limits string
	var checked, expires float64
	if err := raw.QueryRow("SELECT account_scope, endpoint, limits_json, checked_at, expires_at FROM model_context_observations").
		Scan(&scope, &ep, &limits, &checked, &expires); err != nil {
		t.Fatal(err)
	}
	if ep != "https://route.test:8443/v1/responses" {
		t.Fatalf("endpoint = %q", ep)
	}
	if scope != model.CredentialFingerprint(secret) || len(scope) != 24 {
		t.Fatalf("account_scope = %q", scope)
	}
	if limits != `{"context_window": 8192, "input_tokens": null, "max_output_tokens": 1024}` {
		t.Fatalf("limits_json = %s", limits)
	}
	if expires-checked != 3600 || checked != clk.Sec() {
		t.Fatalf("checked=%v expires-checked=%v", checked, expires-checked)
	}
	// the TTL floor is 60 s; an empty credential is the "unknown" scope
	if err := st.RecordContextLimit("m2", "", "/relative/path?x=1", model.ContextLimits{InputTokens: 1000}, 5); err != nil {
		t.Fatal(err)
	}
	var s2, e2 string
	var c2, x2 float64
	raw.QueryRow("SELECT account_scope, endpoint, checked_at, expires_at FROM model_context_observations WHERE model_id='m2'").Scan(&s2, &e2, &c2, &x2)
	if s2 != "unknown" || e2 != "/relative/path" || x2-c2 != 60 {
		t.Fatalf("m2 row = %q %q ttl=%v", s2, e2, x2-c2)
	}

	// reads surface source/scope labels and only unexpired rows
	obs, err := st.ContextObservations("m1")
	if err != nil || len(obs) != 1 {
		t.Fatalf("observations = %+v, %v", obs, err)
	}
	if obs[0].Source != "upstream_context_error" || obs[0].Scope != "account_endpoint" || obs[0].Limits.ContextWindow != 8192 ||
		obs[0].Limits.MaxOutputTokens != 1024 || obs[0].Limits.InputTokens != 0 {
		t.Fatalf("observation = %+v", obs[0])
	}
	all, _ := st.ContextObservationsMap()
	if len(all) != 2 || len(all["m2"]) != 1 {
		t.Fatalf("map = %+v", all)
	}
	// expired rows are not returned, and are deleted on the next write
	clk.Advance(3601 * time.Second)
	if obs, _ := st.ContextObservations("m1"); len(obs) != 0 {
		t.Fatalf("expired observation returned: %+v", obs)
	}
	if n := countRows(t, raw, "SELECT COUNT(*) FROM model_context_observations"); n != 2 {
		t.Fatalf("rows before the delete-on-write = %d", n)
	}
	if err := st.RecordContextLimit("m3", "c", "https://h/p", model.ContextLimits{ContextWindow: 1}, 3600); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, raw, "SELECT COUNT(*) FROM model_context_observations"); n != 1 {
		t.Fatalf("expired rows must be deleted on every write; rows = %d", n)
	}
	// upsert on the primary key (INSERT OR REPLACE)
	st.RecordContextLimit("m3", "c", "https://h/p", model.ContextLimits{ContextWindow: 2}, 3600)
	if n := countRows(t, raw, "SELECT COUNT(*) FROM model_context_observations"); n != 1 {
		t.Fatalf("replace created a second row: %d", n)
	}
	// raw credentials, prompts and error text are never stored: scan the whole database file set
	for _, f := range []string{path, path + "-wal"} {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if bytes.Contains(b, []byte(secret)) || bytes.Contains(b, []byte("api_key=xyz")) || bytes.Contains(b, []byte("user:pw")) {
			t.Fatalf("%s contains secret material", f)
		}
	}
}

func TestC_RESPONSES_034_evidence_persists_across_restart_and_is_provider_scoped(t *testing.T) {
	clk := newClock()
	path := tempDBPath(t)
	d := openDB(t, path, clk)
	a := d.State("nous", StateConfig{})
	b := d.State("openrouter", StateConfig{})
	a.RecordContextLimit("m", "cred", "https://h/p", model.ContextLimits{ContextWindow: 1000}, 3600)
	b.RecordContextLimit("m", "cred", "https://h/p", model.ContextLimits{ContextWindow: 2000}, 3600)
	d.Close()
	d2 := openDB(t, path, clk)
	oa, _ := d2.State("nous", StateConfig{}).ContextObservations("m")
	ob, _ := d2.State("openrouter", StateConfig{}).ContextObservations("m")
	if len(oa) != 1 || oa[0].Limits.ContextWindow != 1000 || len(ob) != 1 || ob[0].Limits.ContextWindow != 2000 {
		t.Fatalf("provider scoping/restart: %+v %+v", oa, ob)
	}
	// an observation never lowers or overwrites the advertised catalog entry context
	st := d2.State("nous", StateConfig{})
	st.UpsertCatalog(objEntries(t, `{"id":"m","context_length":131072}`), "src", 0, false)
	st.RecordContextLimit("m", "cred", "https://h/p", model.ContextLimits{ContextWindow: 4096}, 3600)
	cat, _ := st.GetCatalog(false)
	if got := string(cat[0].Bytes()); got != `{"id":"m","context_length":131072}` {
		t.Fatalf("catalog entry changed by an observation: %s", got)
	}
}

func TestC_RESPONSES_047_shared_catalog_env_and_state_db(t *testing.T) {
	// MODEL_STATE_DB selects the shared SQLite path (catalog plus scoped observations in ONE file).
	st, d, _, path := newState(t, StateConfig{})
	st.UpsertCatalog(objEntries(t, `{"id":"a"}`), "src", 0, false)
	st.RecordContextLimit("a", "c", "https://h/p", model.ContextLimits{ContextWindow: 100}, 3600)
	if d.Path() != path {
		t.Fatalf("Path = %q", d.Path())
	}
	raw := rawDB(t, path)
	if countRows(t, raw, "SELECT COUNT(*) FROM model_catalog") != 1 || countRows(t, raw, "SELECT COUNT(*) FROM model_context_observations") != 1 {
		t.Fatal("catalog and observations must share the one state db")
	}
	// the catalog TTL of the store defaults to 21600
	if st.CatalogTTLSec() != 21600 {
		t.Fatalf("ttl = %d", st.CatalogTTLSec())
	}
	// a path with URI metacharacters is refused instead of silently opening something else
	if _, err := Open("/tmp/x?mode=ro.db", Options{}); err == nil {
		t.Fatal("path with '?' accepted")
	}
	if _, err := Open("", Options{}); err == nil {
		t.Fatal("empty path accepted")
	}
}

func TestC_CONTRACT_043_account_scoped_state_not_global(t *testing.T) {
	// "a failure on one key does not mark a model globally dead": observations are keyed by account scope, so a
	// 404 on scope A leaves scope B untouched, and the hard-negative coverage is reported per scope.
	st, _, clk, _ := newState(t, StateConfig{})
	scopeA := model.CredentialFingerprint("key-A")
	scopeB := model.CredentialFingerprint("key-B")
	if _, err := st.RecordStatus("m", scopeA, "account_unavailable", 404, "NOT_FOUND_FOR_ACCOUNT", "not found for account", "ep", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordStatus("m", scopeB, "available", 200, "OK", "", "ep", 0); err != nil {
		t.Fatal(err)
	}
	neg, err := st.RecentNegativeScopes("m", 3600)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := neg[scopeA]; !ok || len(neg) != 1 {
		t.Fatalf("negative scopes = %v, want only scope A", neg)
	}
	// diagnostic status is "mixed", the effective (request-usable) verdict is "available" through the other key
	m, _ := st.StatusMap("", "")
	if m["m"] == nil || func() string { s, _ := m["m"].Str("state"); return s }() != "mixed" {
		t.Fatalf("status map = %v", m["m"])
	}
	eff, _ := st.EffectiveStatusMap("", "")
	if s, _ := eff["m"].Str("state"); s != "available" {
		t.Fatalf("effective state = %s", s)
	}
	if o, _ := eff["m"].Str("observed_state"); o != "mixed" {
		t.Fatalf("observed_state = %s", o)
	}
	// a fresher non-negative observation on scope A makes it drop out (self-healing fast-fail)
	clk.Advance(2 * time.Second)
	st.RecordStatus("m", scopeA, "key_rate_limited", 429, "RATE", "", "ep", 0)
	if neg, _ := st.RecentNegativeScopes("m", 3600); len(neg) != 0 {
		t.Fatalf("scope A must drop out after a fresher observation: %v", neg)
	}
	// ttl <= 0 disables the fast-fail coverage; 429/5xx are never hard negatives
	if neg, _ := st.RecentNegativeScopes("m", 0); len(neg) != 0 {
		t.Fatal("ttl 0 must be empty")
	}
	st.RecordStatus("m5", scopeA, "key_rate_limited", 429, "RATE", "", "ep", 0)
	st.RecordStatus("m6", scopeA, "transient_failure", 503, "5XX", "", "ep", 0)
	if neg, _ := st.RecentNegativeScopes("m5", 3600); len(neg) != 0 {
		t.Fatal("429 is not a hard negative")
	}
	if neg, _ := st.RecentNegativeScopes("m6", 3600); len(neg) != 0 {
		t.Fatal("503 is not a hard negative")
	}
	// record_error scopes by the credential fingerprint, or by the provider's account hint when the payload has one
	r1, _ := st.RecordError("e1", "key-A", 404, "account_unavailable", "NF", "model not found", "ep")
	if r1.AccountScope != scopeA {
		t.Fatalf("scope = %s, want fingerprint of the credential", r1.AccountScope)
	}
	r2, _ := st.RecordError("e2", "key-A", 404, "account_unavailable", "NF", "Function 'x': Not found for account acct-hint-777", "ep")
	if r2.AccountScope != model.CredentialFingerprint("acct-hint-777") {
		t.Fatalf("hint scope = %s", r2.AccountScope)
	}
	if strings.Contains(r2.ReasonDetail, "acct-hint-777") {
		t.Fatalf("account hint leaked into stored detail: %s", r2.ReasonDetail)
	}
}

func TestC_MODEL_036_status_views_mixed_and_effective(t *testing.T) {
	st, _, clk, _ := newState(t, StateConfig{})
	st.RecordStatus("m", "a", "account_unavailable", 404, "NF", "gone", "e1", 0)
	clk.Advance(time.Second)
	st.RecordStatus("m", "b", "key_rate_limited", 429, "RATE", "slow", "e1", 0)
	// no available row: the effective verdict is the newest concrete failure, observed_state stays mixed
	eff, _ := st.EffectiveStatusMap("", "")
	o := eff["m"]
	if s, _ := o.Str("state"); s != "key_rate_limited" {
		t.Fatalf("effective state = %s", s)
	}
	if s, _ := o.Str("effective_state"); s != "key_rate_limited" {
		t.Fatalf("effective_state = %s", s)
	}
	if h, _ := o.Int("http_status"); h != 429 {
		t.Fatalf("http_status = %d", h)
	}
	// scoped filter returns the single-scope row without aggregation
	single, ok, _ := st.StatusFor("m", "a")
	if !ok {
		t.Fatal("StatusFor missing")
	}
	if s, _ := single.Str("state"); s != "account_unavailable" {
		t.Fatalf("single scope = %s", single.Bytes())
	}
	// same state across scopes/endpoints -> newest row with "multiple" markers
	st.RecordStatus("n", "a", "available", 200, "OK", "", "e1", 0)
	clk.Advance(time.Second)
	st.RecordStatus("n", "b", "available", 200, "OK", "", "e2", 0)
	m, _ := st.StatusMap("", "")
	if sc, _ := m["n"].Str("account_scope"); sc != "multiple" {
		t.Fatalf("n = %s", m["n"].Bytes())
	}
	if ep, _ := m["n"].Str("endpoint"); ep != "multiple" {
		t.Fatalf("n = %s", m["n"].Bytes())
	}
	rows, _ := st.StatusRowsSince(0)
	if len(rows["m"]) != 2 || rows["m"][0].AccountScope != "b" {
		t.Fatalf("rows newest first: %+v", rows["m"])
	}
}
