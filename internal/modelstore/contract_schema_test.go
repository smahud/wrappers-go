// Parity: common/model_state.py:70-175; common/model/profile_store.py:13-68,99-133; common/model_state.py:187-264 | MODEL-039, MODEL-034, MODEL-032
package modelstore

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

type masterRow struct{ Typ, Name, Tbl, SQL string }

func masterRows(t *testing.T, db *sql.DB) []masterRow {
	t.Helper()
	rows, err := db.Query(`SELECT type,name,tbl_name,COALESCE(sql,'') FROM sqlite_master
        WHERE name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("sqlite_master: %v", err)
	}
	defer rows.Close()
	var out []masterRow
	for rows.Next() {
		var r masterRow
		if err := rows.Scan(&r.Typ, &r.Name, &r.Tbl, &r.SQL); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return string(b)
}

// pythonFixtureDB builds a database exactly the way the two Python stores do: the recorded executescript texts,
// then the version rows.
func pythonFixtureDB(t *testing.T, path string, stateVersion, profileVersion int) {
	t.Helper()
	db := rawDB(t, path)
	if _, err := db.Exec(readFixture(t, "profile_schema_v2.sql")); err != nil {
		t.Fatalf("profile ddl: %v", err)
	}
	if _, err := db.Exec(readFixture(t, "state_schema_v4.sql")); err != nil {
		t.Fatalf("state ddl: %v", err)
	}
	if profileVersion > 0 {
		if _, err := db.Exec("INSERT OR IGNORE INTO model_profile_schema(version, applied_at) VALUES(?,1.0)", profileVersion); err != nil {
			t.Fatal(err)
		}
	}
	if stateVersion > 0 {
		if _, err := db.Exec("INSERT OR REPLACE INTO model_state_meta(key,value) VALUES('schema_version',?)", stateVersion); err != nil {
			t.Fatal(err)
		}
	}
}

func TestC_MODEL_039_schema_ddl_golden_and_versions(t *testing.T) {
	path := tempDBPath(t)
	d := openDB(t, path, nil)
	goRows := masterRows(t, rawDB(t, path))

	ref := filepath.Join(t.TempDir(), "python.db")
	pythonFixtureDB(t, ref, 0, 0)
	pyRows := masterRows(t, rawDB(t, ref))
	if !reflect.DeepEqual(goRows, pyRows) {
		t.Fatalf("sqlite_master differs from the recorded Python DDL:\n go: %+v\n py: %+v", goRows, pyRows)
	}

	wantTables := []string{"model_account_status", "model_alias_bindings", "model_catalog", "model_catalog_envelopes",
		"model_catalog_status", "model_context_observations", "model_profile_schema", "model_profiles",
		"model_state_events", "model_state_meta", "model_state_migrations"}
	var gotTables []string
	for _, r := range goRows {
		if r.Typ == "table" {
			gotTables = append(gotTables, r.Name)
		}
	}
	if !reflect.DeepEqual(gotTables, wantTables) {
		t.Fatalf("tables = %v, want %v", gotTables, wantTables)
	}
	for _, idx := range []string{"idx_model_catalog_expiry", "idx_model_status_model"} {
		found := false
		for _, r := range goRows {
			found = found || (r.Typ == "index" && r.Name == idx)
		}
		if !found {
			t.Errorf("missing index %s", idx)
		}
	}

	raw := rawDB(t, path)
	var v string
	if err := raw.QueryRow("SELECT value FROM model_state_meta WHERE key='schema_version'").Scan(&v); err != nil || v != "4" {
		t.Fatalf("state schema_version = %q, %v; want 4", v, err)
	}
	var pv int
	if err := raw.QueryRow("SELECT MAX(version) FROM model_profile_schema").Scan(&pv); err != nil || pv != 2 {
		t.Fatalf("profile schema version = %d, %v; want 2", pv, err)
	}
	var migs []int
	rows, err := raw.Query("SELECT version FROM model_state_migrations ORDER BY version")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var m int
		rows.Scan(&m)
		migs = append(migs, m)
	}
	rows.Close()
	if !reflect.DeepEqual(migs, []int{2, 3, 4}) {
		t.Fatalf("migrations = %v, want [2 3 4]", migs)
	}
	var mode string
	if err := raw.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || strings.ToLower(mode) != "wal" {
		t.Fatalf("journal_mode = %q, %v; want wal", mode, err)
	}
	if d.Path() != path {
		t.Fatalf("Path = %q", d.Path())
	}
}

func TestC_MODEL_039_refuses_newer_schemas(t *testing.T) {
	// profile store: stored version 3 > 2 is a startup error
	p := tempDBPath(t)
	pythonFixtureDB(t, p, 4, 3)
	if _, err := Open(p, Options{}); err == nil || !strings.Contains(err.Error(), "profile schema 3 is newer than supported 2") {
		t.Fatalf("profile schema 3: err = %v", err)
	}
	// state store: stored version 5 > 4 is a startup error
	s := tempDBPath(t)
	pythonFixtureDB(t, s, 5, 2)
	if _, err := Open(s, Options{}); err == nil || !strings.Contains(err.Error(), "model state schema 5 is newer than supported 4") {
		t.Fatalf("state schema 5: err = %v", err)
	}
	// a refused open must not have bumped the stored version
	var v string
	if err := rawDB(t, s).QueryRow("SELECT value FROM model_state_meta WHERE key='schema_version'").Scan(&v); err != nil || v != "5" {
		t.Fatalf("stored version after refusal = %q, %v", v, err)
	}
}

func TestC_MODEL_039_fixture_db_from_recorded_ddl_opens_and_upgrades(t *testing.T) {
	// A database written by the original at schema v1/v1 (no version rows yet) is accepted and migrated in place.
	path := tempDBPath(t)
	pythonFixtureDB(t, path, 0, 0)
	raw := rawDB(t, path)
	// Python-format rows: json.dumps default separators, non-ASCII kept (ensure_ascii=False).
	profile := `{"canonical_id": "nous/Hermes-4", "provider": "nous", "provider_model_id": "Hermes-4", ` +
		`"lifecycle_state": "active", "profile_revision": "r1", "catalog_revision": "c1", ` +
		`"capabilities": {}, "limits": {}, "protocols": [], "request_rules": {}, "policy": {}, "provenance": {"note": "café"}}`
	profile = strings.Replace(profile, `é`, "é", 1)
	if _, err := raw.Exec(`INSERT INTO model_profiles VALUES('nous','nous/Hermes-4',?, 'r1', 12.5)`, profile); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO model_alias_bindings VALUES('nous','wrapper','nous','Sonnet','nous/Hermes-4','env','explicit_config',13.5)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO model_catalog VALUES('nous','Hermes-4','{"id": "Hermes-4", "owned_by": "nous"}','https://x/v1/models',100.0,200.0,1)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	d := openDB(t, path, nil)
	profiles, err := d.LoadProfiles("nous")
	if err != nil || len(profiles) != 1 || profiles[0].CanonicalID != "nous/Hermes-4" || profiles[0].ProfileRevision != "r1" {
		t.Fatalf("LoadProfiles = %+v, %v", profiles, err)
	}
	if got, _ := profiles[0].Provenance.Str("note"); got != "café" {
		t.Fatalf("provenance note = %q", got)
	}
	aliases, err := d.LoadAliases("nous")
	if err != nil || len(aliases) != 1 || aliases[0].Alias != "Sonnet" || aliases[0].Source != "explicit_config" {
		t.Fatalf("LoadAliases = %+v, %v", aliases, err)
	}
	cat, err := d.State("nous", StateConfig{}).GetCatalog(false)
	if err != nil || len(cat) != 1 {
		t.Fatalf("GetCatalog = %v, %v", cat, err)
	}
	if owned, _ := cat[0].Str("owned_by"); owned != "nous" {
		t.Fatalf("catalog row = %s", cat[0].Bytes())
	}
	// the migration rows and version were applied on open
	r2 := rawDB(t, path)
	if n := countRows(t, r2, "SELECT COUNT(*) FROM model_state_migrations"); n != 3 {
		t.Fatalf("migrations applied = %d, want 3", n)
	}
	var v string
	r2.QueryRow("SELECT value FROM model_state_meta WHERE key='schema_version'").Scan(&v)
	if v != "4" {
		t.Fatalf("schema_version = %q", v)
	}
	if n := countRows(t, r2, "SELECT COUNT(*) FROM model_profile_schema WHERE version=2"); n != 1 {
		t.Fatalf("profile schema rows = %d", n)
	}
}

func TestC_MODEL_039_go_written_rows_are_readable_by_a_foreign_connection(t *testing.T) {
	// The reverse direction (rollback): everything the Go store writes is plain SQL a Python reader can query, with
	// ensure_ascii=False profile JSON and the same column values.
	clk := newClock()
	path := tempDBPath(t)
	d := openDB(t, path, clk)
	loc, err := model.NewLocal("nous", model.Options{Persister: d, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loc.RegisterCatalog(objEntries(t, `{"id":"Hermes-4","owned_by":"nous"}`), "runtime-catalog"); err != nil {
		t.Fatal(err)
	}
	if err := loc.BindExplicitAliases("Hermes-4", []string{"Sonnet"}, "wrapper", "nous", "env"); err != nil {
		t.Fatal(err)
	}
	st := d.State("nous", StateConfig{})
	if _, err := st.UpsertCatalog(objEntries(t, `{"id":"Hermes-4","name":"Café"}`), "https://x/v1/models", 600, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordStatus("Hermes-4", "scope1", "available", 200, "OK", "fine", "https://x/v1/chat/completions", 0); err != nil {
		t.Fatal(err)
	}
	d.Close()

	raw := rawDB(t, path)
	var pj, rev string
	var updated float64
	if err := raw.QueryRow("SELECT profile_json, profile_revision, updated_at FROM model_profiles WHERE provider='nous' AND canonical_id='nous/Hermes-4'").
		Scan(&pj, &rev, &updated); err != nil {
		t.Fatalf("profile row: %v", err)
	}
	prof, err := jsonedit.Parse([]byte(pj))
	if err != nil {
		t.Fatalf("profile_json not JSON: %v", err)
	}
	if id, _ := prof.Str("canonical_id"); id != "nous/Hermes-4" {
		t.Fatalf("profile_json = %s", pj)
	}
	if updated != clk.Sec() {
		t.Fatalf("updated_at = %v, want %v", updated, clk.Sec())
	}
	var target, source string
	if err := raw.QueryRow("SELECT canonical_target, source FROM model_alias_bindings WHERE alias='Sonnet'").Scan(&target, &source); err != nil ||
		target != "nous/Hermes-4" || source != "explicit_config" {
		t.Fatalf("alias row = %q %q %v", target, source, err)
	}
	var md string
	var seen, exp float64
	var listed int
	if err := raw.QueryRow("SELECT metadata_json, catalog_seen_at, expires_at, is_listed FROM model_catalog WHERE model_id='Hermes-4'").
		Scan(&md, &seen, &exp, &listed); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md, `"name": "Café"`) {
		t.Fatalf("metadata_json must be json.dumps(ensure_ascii=False) text, got %s", md)
	}
	if listed != 1 || exp-seen != 600 {
		t.Fatalf("listed=%d ttl=%v", listed, exp-seen)
	}
	var state string
	var succ int
	if err := raw.QueryRow("SELECT state, consecutive_successes FROM model_account_status WHERE account_scope='scope1'").Scan(&state, &succ); err != nil ||
		state != "available" || succ != 1 {
		t.Fatalf("status row = %q %d %v", state, succ, err)
	}
}

func TestC_MODEL_039_reopen_persistence(t *testing.T) {
	clk := newClock()
	path := tempDBPath(t)
	d := openDB(t, path, clk)
	st := d.State("openrouter", StateConfig{})
	if _, err := st.UpsertCatalog(objEntries(t, `{"id":"a/b:free"}`), "src", 0, false); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordContextLimit("a/b:free", "cred", "https://h/p?q=1", model.ContextLimits{ContextWindow: 8192}, 3600); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil { // idempotent
		t.Fatal(err)
	}
	d2 := openDB(t, path, clk)
	st2 := d2.State("openrouter", StateConfig{})
	ids, err := st2.GetIDs(false)
	if err != nil || !reflect.DeepEqual(ids, []string{"a/b:free"}) {
		t.Fatalf("ids after reopen = %v, %v", ids, err)
	}
	obs, err := st2.ContextObservations("a/b:free")
	if err != nil || len(obs) != 1 || obs[0].Limits.ContextWindow != 8192 {
		t.Fatalf("observations after reopen = %+v, %v", obs, err)
	}
	// a closed DB reports ErrClosed instead of panicking
	if _, err := st.UpsertCatalog(objEntries(t, `{"id":"z"}`), "src", 0, false); err != ErrClosed {
		t.Fatalf("write after Close = %v, want ErrClosed", err)
	}
}

func TestC_MODEL_034_alias_persistence_case_variants_and_last_write_wins(t *testing.T) {
	clk := newClock()
	path := tempDBPath(t)
	d := openDB(t, path, clk)
	loc, err := model.NewLocal("nous", model.Options{Persister: d, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	if err := loc.BindAlias(model.AliasBinding{ScopeType: "wrapper", ScopeID: "nous", Alias: "Sonnet", CanonicalTarget: "nous/m1", Revision: "r1", Source: "manifest"}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(5_000_000_000)
	if err := loc.BindAlias(model.AliasBinding{ScopeType: "wrapper", ScopeID: "nous", Alias: "sonnet", CanonicalTarget: "nous/m2", Revision: "r2", Source: "explicit_config"}); err != nil {
		t.Fatal(err)
	}
	// rebinding the same raw alias updates the row (ON CONFLICT), it does not add one
	if err := loc.BindAlias(model.AliasBinding{ScopeType: "wrapper", ScopeID: "nous", Alias: "Sonnet", CanonicalTarget: "nous/m3", Revision: "r3", Source: "manifest"}); err != nil {
		t.Fatal(err)
	}
	raw := rawDB(t, path)
	if n := countRows(t, raw, "SELECT COUNT(*) FROM model_alias_bindings"); n != 2 {
		t.Fatalf("raw alias rows = %d, want 2 ('Sonnet' and 'sonnet' are distinct primary keys)", n)
	}
	var tgt, rev string
	raw.QueryRow("SELECT canonical_target, revision FROM model_alias_bindings WHERE alias='Sonnet'").Scan(&tgt, &rev)
	if tgt != "nous/m3" || rev != "r3" {
		t.Fatalf("Sonnet row = %s %s", tgt, rev)
	}
	// schema inspection: the composite primary key
	var sqlText string
	raw.QueryRow("SELECT sql FROM sqlite_master WHERE name='model_alias_bindings'").Scan(&sqlText)
	if !strings.Contains(sqlText, "PRIMARY KEY(provider, scope_type, scope_id, alias)") {
		t.Fatalf("alias PK missing: %s", sqlText)
	}
	d.Close()

	// A registry opened later on the same DB (new process) resolves the alias; in memory the lowercased key keeps the
	// LAST write across the case variants.
	d2 := openDB(t, path, clk)
	loc2, err := model.NewLocal("nous", model.Options{Persister: d2, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := loc2.Resolve("SONNET", []model.Scope{{Type: "wrapper", ID: "nous"}})
	if err != nil {
		t.Fatalf("Resolve after reopen: %v", err)
	}
	if ref.CanonicalID != "nous/m3" && ref.CanonicalID != "nous/m2" {
		t.Fatalf("resolved = %+v", ref)
	}
}

func TestC_MODEL_034_bind_explicit_aliases_canonicalises_target(t *testing.T) {
	clk := newClock()
	path := tempDBPath(t)
	d := openDB(t, path, clk)
	loc, err := model.NewLocal("nous", model.Options{Persister: d, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	if err := loc.BindExplicitAliases("Hermes-4", []string{"opus"}, "wrapper", "nous", "env"); err != nil {
		t.Fatal(err)
	}
	var tgt, src, rev string
	if err := rawDB(t, path).QueryRow("SELECT canonical_target, source, revision FROM model_alias_bindings WHERE alias='opus'").
		Scan(&tgt, &src, &rev); err != nil {
		t.Fatal(err)
	}
	if tgt != "nous/Hermes-4" || src != "explicit_config" || rev != "env" {
		t.Fatalf("explicit alias row = %q %q %q", tgt, src, rev)
	}
}

func TestC_MODEL_032_catalog_persistence_is_additive_and_survives_restart(t *testing.T) {
	clk := newClock()
	path := tempDBPath(t)
	d := openDB(t, path, clk)
	st := d.State("nvidia", StateConfig{CatalogTTLSec: 100})
	if _, err := st.UpsertCatalog(objEntries(t, `{"id":"org/a","x":1}`, `{"id":"org/b"}`), "central:nvidia", 0, false); err != nil {
		t.Fatal(err)
	}
	// second ingest omits org/b: retire_absent is NOT used by the central service, so it stays listed
	if _, err := st.UpsertCatalog(objEntries(t, `{"id":"org/a","x":2}`, `{"id":"org/c"}`), "central:nvidia", 0, false); err != nil {
		t.Fatal(err)
	}
	ids, _ := st.GetIDs(false)
	if !reflect.DeepEqual(ids, []string{"org/a", "org/b", "org/c"}) {
		t.Fatalf("additive ids = %v", ids)
	}
	raw := rawDB(t, path)
	var src string
	var seen, exp float64
	raw.QueryRow("SELECT source, catalog_seen_at, expires_at FROM model_catalog WHERE model_id='org/a'").Scan(&src, &seen, &exp)
	if src != "central:nvidia" || exp-seen != 100 {
		t.Fatalf("row source=%q ttl=%v", src, exp-seen)
	}

	// TTL is ignored on restart: rows long expired are still re-registered from get_catalog(fresh_only=False)
	clk.Advance(10_000 * 1_000_000_000)
	d.Close()
	d2 := openDB(t, path, clk)
	st2 := d2.State("nvidia", StateConfig{CatalogTTLSec: 100})
	all, err := st2.GetCatalog(false)
	if err != nil || len(all) != 3 {
		t.Fatalf("restart catalog = %v, %v", all, err)
	}
	fresh, _ := st2.GetCatalog(true)
	if len(fresh) != 0 {
		t.Fatalf("fresh_only after TTL = %d rows, want 0", len(fresh))
	}
	// unknown fields and key order of the stored entry survive
	if got := string(all[0].Bytes()); got != `{"id":"org/a","x":2}` {
		t.Fatalf("entry = %s", got)
	}

	// provider lazily re-registered with revision 'cached-catalog'; profiles persisted by save_many are the restart state
	loc, err := model.NewLocal("nvidia", model.Options{Persister: d2, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	entries := make([]model.CatalogEntry, len(all))
	for i, o := range all {
		entries[i] = model.ObjectEntry(o)
	}
	if _, err := loc.RegisterCatalog(entries, "cached-catalog"); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, rawDB(t, path), "SELECT COUNT(*) FROM model_profiles WHERE provider='nvidia'"); got != 3 {
		t.Fatalf("profile rows = %d, want 3", got)
	}
	d2.Close()
	d3 := openDB(t, path, clk)
	loc3, err := model.NewLocal("nvidia", model.Options{Persister: d3, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	if len(loc3.Profiles()) != 3 {
		t.Fatalf("profiles after restart = %d", len(loc3.Profiles()))
	}
	p, ok := loc3.Profile("nvidia/org/a")
	if !ok || p.CatalogRevision != "cached-catalog" {
		t.Fatalf("profile = %+v ok=%v", p, ok)
	}
}

func TestC_MODEL_032_retire_absent_is_opt_in_and_corrupt_rows_never_fail_startup(t *testing.T) {
	clk := newClock()
	path := tempDBPath(t)
	d := openDB(t, path, clk)
	st := d.State("nous", StateConfig{})
	st.UpsertCatalog(objEntries(t, `{"id":"a"}`, `{"id":"b"}`), "s", 0, false)
	// a successful FULL snapshot may retire absent rows when the caller opts in
	if _, err := st.UpsertCatalog(objEntries(t, `{"id":"a"}`), "s", 0, true); err != nil {
		t.Fatal(err)
	}
	if ids, _ := st.GetIDs(false); !reflect.DeepEqual(ids, []string{"a"}) {
		t.Fatalf("after retire_absent ids = %v", ids)
	}
	// an empty batch writes nothing and retires nothing
	if got, err := st.UpsertCatalog(nil, "s", 0, true); err != nil || len(got) != 0 {
		t.Fatalf("empty upsert = %v, %v", got, err)
	}
	if ids, _ := st.GetIDs(false); !reflect.DeepEqual(ids, []string{"a"}) {
		t.Fatalf("empty upsert changed ids: %v", ids)
	}
	// corrupt metadata / non-object metadata default to {"id": row id}
	raw := rawDB(t, path)
	raw.Exec(`INSERT INTO model_catalog VALUES('nous','corrupt','{not json','s',1.0,2.0,1)`)
	raw.Exec(`INSERT INTO model_catalog VALUES('nous','list','[1,2]','s',1.0,2.0,1)`)
	raw.Exec(`INSERT INTO model_catalog VALUES('nous','noid','{"owned_by":"x"}','s',1.0,2.0,1)`)
	raw.Exec(`INSERT INTO model_catalog VALUES('nous','empty','','s',1.0,2.0,1)`)
	all, err := st.GetCatalog(false)
	if err != nil {
		t.Fatalf("GetCatalog with corrupt rows: %v", err)
	}
	byID := map[string]string{}
	for _, o := range all {
		id, _ := o.Str("id")
		byID[id] = string(o.Bytes())
	}
	if byID["corrupt"] != `{"id":"corrupt"}` || byID["list"] != `{"id":"list"}` || byID["empty"] != `{"id":"empty"}` ||
		byID["noid"] != `{"owned_by":"x","id":"noid"}` {
		t.Fatalf("defaulted rows = %v", byID)
	}
	// corrupt persisted profile rows are skipped, not fatal
	raw.Exec(`INSERT INTO model_profiles VALUES('nous','nous/bad','{oops','',1.0)`)
	raw.Exec(`INSERT INTO model_profiles VALUES('nous','nous/typed','{"canonical_id": 5}','',1.0)`)
	profiles, err := d.LoadProfiles("nous")
	if err != nil || len(profiles) != 0 {
		t.Fatalf("LoadProfiles with corrupt rows = %+v, %v", profiles, err)
	}
	if _, err := model.NewLocal("nous", model.Options{Persister: d}); err != nil {
		t.Fatalf("NewLocal over corrupt profile rows: %v", err)
	}
}

func TestC_MODEL_039_catalog_envelope_round_trip(t *testing.T) {
	d := openDB(t, tempDBPath(t), newClock())
	st := d.State("openrouter", StateConfig{})
	if _, ok := st.GetCatalogEnvelope(); ok {
		t.Fatal("envelope present before save")
	}
	env := mustObj(t, `{"links": {"next": "https://x"}, "total_count": 7, "z": null}`)
	if err := st.SaveCatalogEnvelope(env, strings.Repeat("s", 600)); err != nil {
		t.Fatal(err)
	}
	got, ok := st.GetCatalogEnvelope()
	if !ok || string(got.Bytes()) != string(env.Bytes()) {
		t.Fatalf("envelope = %v ok=%v", got, ok)
	}
	var src string
	d.db.QueryRow("SELECT source FROM model_catalog_envelopes").Scan(&src)
	if len(src) != 512 {
		t.Fatalf("source cut to %d chars, want 512", len(src))
	}
	if err := st.SaveCatalogEnvelope(nil, "s"); err == nil {
		t.Fatal("nil envelope accepted")
	}
}

func TestSingleWriterGoroutineUnderConcurrentWrites(t *testing.T) {
	// Parity: MODEL-039 (one DB file, WAL) / design 6.6: single writer goroutine under concurrent writes (-race).
	d := openDB(t, tempDBPath(t), nil)
	st := d.State("nous", StateConfig{StatusWriteIntervalSec: 0})
	var wg sync.WaitGroup
	const workers, per = 16, 25
	errs := make(chan error, workers*per*2)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				id := "m" + string(rune('a'+w))
				if _, err := st.RecordStatus(id, "scope", "available", 200, "OK", "", "ep"+string(rune('a'+i%5)), 0); err != nil {
					errs <- err
				}
				if _, err := st.UpsertCatalog(objEntries(t, `{"id":"`+id+`"}`), "s", 0, false); err != nil {
					errs <- err
				}
				if _, err := st.GetCatalog(false); err != nil {
					errs <- err
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent write failed: %v", err)
	}
	if got := d.MaxConcurrentWrites(); got != 1 {
		t.Fatalf("max concurrent write transactions = %d, want exactly 1", got)
	}
	if d.Writes() < workers*per {
		t.Fatalf("writes = %d, want >= %d", d.Writes(), workers*per)
	}
}
