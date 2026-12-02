// Parity: common/model_state.py:70-175; common/model/profile_store.py:30-68 | MODEL-039
package modelstore

// The DDL below is the recorded executescript text of the original, byte for byte (including indentation), so
// that sqlite_master of a database created by this package equals the one created by the Python reference.

// stateDDL is ModelStateStore._init (schema_version 4).
const stateDDL = `
            CREATE TABLE IF NOT EXISTS model_catalog (
                provider       TEXT NOT NULL,
                model_id       TEXT NOT NULL,
                metadata_json  TEXT NOT NULL DEFAULT '{}',
                source         TEXT NOT NULL DEFAULT 'upstream',
                catalog_seen_at REAL NOT NULL,
                expires_at     REAL NOT NULL,
                is_listed      INTEGER NOT NULL DEFAULT 1,
                PRIMARY KEY(provider, model_id)
            );
            CREATE INDEX IF NOT EXISTS idx_model_catalog_expiry
                ON model_catalog(provider, expires_at);
            CREATE TABLE IF NOT EXISTS model_account_status (
                provider              TEXT NOT NULL,
                account_scope         TEXT NOT NULL,
                model_id              TEXT NOT NULL,
                endpoint              TEXT NOT NULL DEFAULT '',
                state                 TEXT NOT NULL,
                reason_code           TEXT NOT NULL DEFAULT '',
                reason_detail         TEXT NOT NULL DEFAULT '',
                http_status           INTEGER NOT NULL DEFAULT 0,
                checked_at            REAL NOT NULL,
                consecutive_failures  INTEGER NOT NULL DEFAULT 0,
                consecutive_successes INTEGER NOT NULL DEFAULT 0,
                next_retry_at         REAL NOT NULL DEFAULT 0,
                PRIMARY KEY(provider, account_scope, model_id, endpoint)
            );
            CREATE INDEX IF NOT EXISTS idx_model_status_model
                ON model_account_status(provider, model_id);
            CREATE TABLE IF NOT EXISTS model_state_events (
                id            INTEGER PRIMARY KEY AUTOINCREMENT,
                provider      TEXT NOT NULL,
                account_scope TEXT NOT NULL,
                model_id      TEXT NOT NULL,
                state         TEXT NOT NULL,
                reason_code   TEXT NOT NULL DEFAULT '',
                http_status   INTEGER NOT NULL DEFAULT 0,
                detail        TEXT NOT NULL DEFAULT '',
                created_at    REAL NOT NULL
            );
            CREATE TABLE IF NOT EXISTS model_state_meta (
                key TEXT PRIMARY KEY,
                value TEXT NOT NULL
            );
            CREATE TABLE IF NOT EXISTS model_state_migrations (
                version INTEGER PRIMARY KEY,
                applied_at REAL NOT NULL
            );
            CREATE TABLE IF NOT EXISTS model_catalog_status (
                provider              TEXT PRIMARY KEY,
                source                TEXT NOT NULL DEFAULT '',
                last_attempt          REAL,
                last_success          REAL,
                last_success_count   INTEGER NOT NULL DEFAULT 0,
                last_error_at         REAL,
                last_error_code       TEXT NOT NULL DEFAULT '',
                last_error_detail     TEXT NOT NULL DEFAULT ''
            );
            CREATE TABLE IF NOT EXISTS model_catalog_envelopes (
                provider       TEXT PRIMARY KEY,
                source         TEXT NOT NULL DEFAULT '',
                envelope_json  TEXT NOT NULL DEFAULT '{}',
                fetched_at     REAL NOT NULL
            );
            CREATE TABLE IF NOT EXISTS model_context_observations (
                provider TEXT NOT NULL,
                account_scope TEXT NOT NULL,
                model_id TEXT NOT NULL,
                endpoint TEXT NOT NULL,
                limits_json TEXT NOT NULL,
                checked_at REAL NOT NULL,
                expires_at REAL NOT NULL,
                PRIMARY KEY(provider, account_scope, model_id, endpoint)
            );
`

// profileDDL is ModelProfileStore._init (model_profile_schema version 2).
const profileDDL = `
            CREATE TABLE IF NOT EXISTS model_profiles (
                provider       TEXT NOT NULL,
                canonical_id   TEXT NOT NULL,
                profile_json   TEXT NOT NULL,
                profile_revision TEXT NOT NULL DEFAULT '',
                updated_at     REAL NOT NULL,
                PRIMARY KEY(provider, canonical_id)
            );
            CREATE TABLE IF NOT EXISTS model_profile_schema (
                version INTEGER PRIMARY KEY,
                applied_at REAL NOT NULL
            );
            CREATE TABLE IF NOT EXISTS model_alias_bindings (
                provider TEXT NOT NULL,
                scope_type TEXT NOT NULL,
                scope_id TEXT NOT NULL,
                alias TEXT NOT NULL,
                canonical_target TEXT NOT NULL,
                revision TEXT NOT NULL DEFAULT '',
                source TEXT NOT NULL DEFAULT 'manifest',
                updated_at REAL NOT NULL,
                PRIMARY KEY(provider, scope_type, scope_id, alias)
            );
`
