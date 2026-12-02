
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
        