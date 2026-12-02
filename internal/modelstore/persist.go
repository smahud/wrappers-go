// Parity: common/model/profile_store.py:70-167 | MODEL-039, MODEL-034, MODEL-032
package modelstore

import (
	"database/sql"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// DB implements model.Persister: durable storage of model profiles and alias bindings (ModelProfileStore).
var _ model.Persister = (*DB)(nil)

// SaveProfiles upserts every profile in one transaction (save_many): profile_json is
// json.dumps(profile.to_dict(), ensure_ascii=False), updated_at is the write time. Nothing is written for an
// empty list.
func (d *DB) SaveProfiles(provider string, profiles []model.ModelProfile) error {
	if len(profiles) == 0 {
		return nil
	}
	docs := make([][]byte, len(profiles))
	for i, p := range profiles {
		doc, err := p.JSON(jsonedit.SSEData)
		if err != nil {
			return err
		}
		docs[i] = doc
	}
	now := d.nowSec()
	return d.write(func(tx *sql.Tx) error {
		for i, p := range profiles {
			if _, err := tx.Exec(`INSERT INTO model_profiles(provider,canonical_id,profile_json,profile_revision,updated_at)
                           VALUES(?,?,?,?,?)
                           ON CONFLICT(provider,canonical_id) DO UPDATE SET
                             profile_json=excluded.profile_json,
                             profile_revision=excluded.profile_revision,
                             updated_at=excluded.updated_at`,
				p.Provider, p.CanonicalID, string(docs[i]), p.ProfileRevision, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// SaveAlias upserts one alias binding. The primary key uses the RAW alias string, so case variants are distinct
// rows (MODEL-034); the in-memory registry lowercases and keeps the last write.
func (d *DB) SaveAlias(provider string, b model.AliasBinding) error {
	now := d.nowSec()
	return d.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO model_alias_bindings
                       (provider,scope_type,scope_id,alias,canonical_target,revision,source,updated_at)
                       VALUES(?,?,?,?,?,?,?,?)
                       ON CONFLICT(provider,scope_type,scope_id,alias) DO UPDATE SET
                         canonical_target=excluded.canonical_target,
                         revision=excluded.revision,
                         source=excluded.source,
                         updated_at=excluded.updated_at`,
			provider, b.ScopeType, b.ScopeID, b.Alias, b.CanonicalTarget, b.Revision, b.Source, now)
		return err
	})
}

// LoadAliases returns every stored alias binding of provider.
func (d *DB) LoadAliases(provider string) ([]model.AliasBinding, error) {
	rows, err := d.db.Query(`SELECT scope_type,scope_id,alias,canonical_target,revision,source
                   FROM model_alias_bindings WHERE provider=?`, provider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.AliasBinding
	for rows.Next() {
		var b model.AliasBinding
		if err := rows.Scan(&b.ScopeType, &b.ScopeID, &b.Alias, &b.CanonicalTarget, &b.Revision, &b.Source); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// LoadProfiles returns the stored profiles of provider ordered by canonical id. A row whose JSON is not a valid
// profile document is skipped (the original continues on KeyError/TypeError/ValueError/JSONDecodeError).
func (d *DB) LoadProfiles(provider string) ([]model.ModelProfile, error) {
	rows, err := d.db.Query("SELECT profile_json FROM model_profiles WHERE provider=? ORDER BY canonical_id", provider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.ModelProfile
	for rows.Next() {
		var doc string
		if err := rows.Scan(&doc); err != nil {
			return nil, err
		}
		p, perr := model.ParseProfile([]byte(doc))
		if perr != nil {
			d.logf("[model-state] skipping unreadable stored profile: %v", perr)
			continue
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
