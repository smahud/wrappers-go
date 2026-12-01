package registry

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"go.uber.org/zap"
)

// Model represents a model in the registry
type Model struct {
	CanonicalID   string                 `json:"canonical_id"`
	Provider      string                 `json:"provider"`
	UpstreamID    string                 `json:"upstream_id"`
	DisplayName   string                 `json:"display_name,omitempty"`
	Description   string                 `json:"description,omitempty"`
	CreatedAt     time.Time              `json:"created_at"`
	UpdatedAt     time.Time              `json:"updated_at"`
	Metadata      map[string]interface{} `json:"metadata,omitempty"`
	Capabilities  []string               `json:"capabilities,omitempty"`
	Protocols     []string               `json:"protocols,omitempty"`
	Qualified     bool                   `json:"qualified"`
	CredentialHash string                `json:"-"` // For tenant isolation
}

// Registry manages model registry data
type Registry struct {
	db     *sql.DB
	logger *zap.Logger
	mu     sync.RWMutex
	cache  map[string]*Model
}

// New creates a new registry
func New(dataDir string, logger *zap.Logger) *Registry {
	dbPath := dataDir + "/registry.db"

	db, err := sql.Open("sqlite3", dbPath+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		logger.Fatal("Failed to open registry database", zap.Error(err))
	}

	// Configure connection pool
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(time.Hour)

	r := &Registry{
		db:     db,
		logger: logger.Named("registry"),
		cache:  make(map[string]*Model),
	}

	// Initialize schema
	if err := r.initSchema(); err != nil {
		logger.Fatal("Failed to initialize registry schema", zap.Error(err))
	}

	return r
}

// initSchema creates the database schema
func (r *Registry) initSchema() error {
	schema := `
	CREATE TABLE IF NOT EXISTS models (
		canonical_id TEXT PRIMARY KEY,
		provider TEXT NOT NULL,
		upstream_id TEXT NOT NULL,
		display_name TEXT,
		description TEXT,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		metadata TEXT,
		capabilities TEXT,
		protocols TEXT,
		qualified INTEGER DEFAULT 0,
		credential_hash TEXT
	);

	CREATE INDEX IF NOT EXISTS idx_models_provider ON models(provider);
	CREATE INDEX IF NOT EXISTS idx_models_upstream_id ON models(upstream_id);
	CREATE INDEX IF NOT EXISTS idx_models_credential ON models(credential_hash);

	CREATE TABLE IF NOT EXISTS call_plans (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		model_id TEXT NOT NULL,
		provider TEXT NOT NULL,
		client_protocol TEXT NOT NULL,
		upstream_protocol TEXT NOT NULL,
		path TEXT NOT NULL,
		mode TEXT NOT NULL,
		converter TEXT,
		evidence_freshness INTEGER NOT NULL,
		generation INTEGER NOT NULL,
		credential_hash TEXT,
		created_at INTEGER NOT NULL,
		FOREIGN KEY(model_id) REFERENCES models(canonical_id)
	);

	CREATE INDEX IF NOT EXISTS idx_call_plans_model ON call_plans(model_id);

	CREATE TABLE IF NOT EXISTS model_outcomes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		provider TEXT NOT NULL,
		model TEXT NOT NULL,
		credential_hash TEXT NOT NULL,
		outcome TEXT NOT NULL,
		latency_ms INTEGER,
		tokens_in INTEGER,
		tokens_out INTEGER,
		error TEXT,
		created_at INTEGER NOT NULL
	);

	CREATE INDEX IF NOT EXISTS idx_model_outcomes_provider ON model_outcomes(provider);
	CREATE INDEX IF NOT EXISTS idx_model_outcomes_credential ON model_outcomes(credential_hash);
	CREATE INDEX IF NOT EXISTS idx_model_outcomes_created ON model_outcomes(created_at);
	`

	_, err := r.db.Exec(schema)
	return err
}

// ListModels returns all models
func (r *Registry) ListModels(ctx context.Context) []*Model {
	r.mu.RLock()
	defer r.mu.RUnlock()

	models := make([]*Model, 0, len(r.cache))
	for _, m := range r.cache {
		models = append(models, m)
	}
	return models
}

// GetModel returns a model by provider and upstream ID
func (r *Registry) GetModel(ctx context.Context, provider, upstreamID string) *Model {
	canonicalID := fmt.Sprintf("wrapper-%s/%s", provider, upstreamID)
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cache[canonicalID]
}

// GetModelByCanonicalID returns a model by canonical ID
func (r *Registry) GetModelByCanonicalID(ctx context.Context, canonicalID string) *Model {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cache[canonicalID]
}

// AddOrUpdateModel adds or updates a model
func (r *Registry) AddOrUpdateModel(ctx context.Context, model *Model) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now()
	if model.CreatedAt.IsZero() {
		model.CreatedAt = now
	}
	model.UpdatedAt = now

	canonicalID := model.CanonicalID
	if canonicalID == "" {
		// Include credential hash in canonical ID for tenant isolation
		if model.CredentialHash != "" {
			canonicalID = fmt.Sprintf("wrapper-%s/%s@%s", model.Provider, model.UpstreamID, model.CredentialHash)
		} else {
			canonicalID = fmt.Sprintf("wrapper-%s/%s", model.Provider, model.UpstreamID)
		}
		model.CanonicalID = canonicalID
	}

	metadataJSON, _ := json.Marshal(model.Metadata)
	capabilitiesJSON, _ := json.Marshal(model.Capabilities)
	protocolsJSON, _ := json.Marshal(model.Protocols)

	query := `
	INSERT INTO models (canonical_id, provider, upstream_id, display_name, description, created_at, updated_at, metadata, capabilities, protocols, qualified, credential_hash)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(canonical_id) DO UPDATE SET
		display_name = excluded.display_name,
		description = excluded.description,
		updated_at = excluded.updated_at,
		metadata = excluded.metadata,
		capabilities = excluded.capabilities,
		protocols = excluded.protocols,
		qualified = excluded.qualified,
		credential_hash = excluded.credential_hash
	`

	_, err := r.db.ExecContext(ctx, query,
		canonicalID,
		model.Provider,
		model.UpstreamID,
		model.DisplayName,
		model.Description,
		model.CreatedAt.Unix(),
		model.UpdatedAt.Unix(),
		string(metadataJSON),
		string(capabilitiesJSON),
		string(protocolsJSON),
		boolToInt(model.Qualified),
		model.CredentialHash,
	)

	if err == nil {
		r.cache[canonicalID] = model
	}

	return err
}

// RemoveModel removes a model
func (r *Registry) RemoveModel(ctx context.Context, canonicalID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	_, err := r.db.ExecContext(ctx, "DELETE FROM models WHERE canonical_id = ?", canonicalID)
	if err == nil {
		delete(r.cache, canonicalID)
	}
	return err
}

// LoadModels loads all models from database into cache
func (r *Registry) LoadModels(ctx context.Context) error {
	rows, err := r.db.QueryContext(ctx, "SELECT canonical_id, provider, upstream_id, display_name, description, created_at, updated_at, metadata, capabilities, protocols, qualified, credential_hash FROM models")
	if err != nil {
		return err
	}
	defer rows.Close()

	r.mu.Lock()
	defer r.mu.Unlock()

	r.cache = make(map[string]*Model)

	for rows.Next() {
		var m Model
		var createdAt, updatedAt int64
		var metadataJSON, capabilitiesJSON, protocolsJSON string
		var qualified int

		err := rows.Scan(
			&m.CanonicalID,
			&m.Provider,
			&m.UpstreamID,
			&m.DisplayName,
			&m.Description,
			&createdAt,
			&updatedAt,
			&metadataJSON,
			&capabilitiesJSON,
			&protocolsJSON,
			&qualified,
			&m.CredentialHash,
		)
		if err != nil {
			return err
		}

		m.CreatedAt = time.Unix(createdAt, 0)
		m.UpdatedAt = time.Unix(updatedAt, 0)
		m.Qualified = qualified != 0

		json.Unmarshal([]byte(metadataJSON), &m.Metadata)
		json.Unmarshal([]byte(capabilitiesJSON), &m.Capabilities)
		json.Unmarshal([]byte(protocolsJSON), &m.Protocols)

		r.cache[m.CanonicalID] = &m
	}

	return rows.Err()
}

// RecordOutcome records a model outcome
func (r *Registry) RecordOutcome(ctx context.Context, provider, model, credentialHash, outcome string, latencyMs, tokensIn, tokensOut int, errMsg string) error {
	defer func() {
		if r := recover(); r != nil {
			// Database is closed or corrupted, silently ignore
		}
	}()

	if r.db == nil {
		return fmt.Errorf("registry database is closed")
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO model_outcomes (provider, model, credential_hash, outcome, latency_ms, tokens_in, tokens_out, error, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, provider, model, credentialHash, outcome, latencyMs, tokensIn, tokensOut, errMsg, time.Now().Unix())
	return err
}

// CleanupOldOutcomes removes old outcomes beyond retention
func (r *Registry) CleanupOldOutcomes(ctx context.Context, retention time.Duration) error {
	cutoff := time.Now().Add(-retention).Unix()
	_, err := r.db.ExecContext(ctx, "DELETE FROM model_outcomes WHERE created_at < ?", cutoff)
	return err
}

// Close closes the registry
func (r *Registry) Close() error {
	return r.db.Close()
}

// boolToInt converts bool to int for SQLite
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ============================================================
// Migration from Python SQLite
// ============================================================

// MigrateFromPython migrates data from Python registry database
func (r *Registry) MigrateFromPython(ctx context.Context, pythonDBPath string) error {
	pyDB, err := sql.Open("sqlite3", pythonDBPath+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		return fmt.Errorf("failed to open Python database: %w", err)
	}
	defer pyDB.Close()

	// Get column names from Python table
	cols, err := getPythonTableColumns(ctx, pyDB)
	if err != nil {
		return fmt.Errorf("failed to get Python table columns: %w", err)
	}

	// Build dynamic query based on available columns
	query := buildPythonMigrationQuery(cols)
	rows, err := pyDB.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("failed to query Python models: %w", err)
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		var m Model
		var createdAt, updatedAt sql.NullInt64
		var displayName, description, metadataJSON, capabilitiesJSON, protocolsJSON sql.NullString
		var qualified sql.NullInt64

		// The query always returns columns in this fixed order:
		// model_id, provider, upstream_id, display_name, description, created_at, updated_at, metadata, capabilities, protocols, qualified
		if err := rows.Scan(
			&m.CanonicalID,
			&m.Provider,
			&m.UpstreamID,
			&displayName,
			&description,
			&createdAt,
			&updatedAt,
			&metadataJSON,
			&capabilitiesJSON,
			&protocolsJSON,
			&qualified,
		); err != nil {
			return err
		}

		// Assign nullable fields
		if displayName.Valid {
			m.DisplayName = displayName.String
		}
		if description.Valid {
			m.Description = description.String
		}
		if createdAt.Valid {
			m.CreatedAt = time.Unix(createdAt.Int64, 0)
		}
		if updatedAt.Valid {
			m.UpdatedAt = time.Unix(updatedAt.Int64, 0)
		}
		if metadataJSON.Valid {
			json.Unmarshal([]byte(metadataJSON.String), &m.Metadata)
		}
		if capabilitiesJSON.Valid {
			json.Unmarshal([]byte(capabilitiesJSON.String), &m.Capabilities)
		}
		if protocolsJSON.Valid {
			json.Unmarshal([]byte(protocolsJSON.String), &m.Protocols)
		}
		if qualified.Valid {
			m.Qualified = qualified.Int64 != 0
		}

		if err := r.AddOrUpdateModel(ctx, &m); err != nil {
			r.logger.Warn("Failed to migrate model", zap.String("model", m.CanonicalID), zap.Error(err))
			continue
		}
		count++
	}

	r.logger.Info("Migration complete", zap.Int("models_migrated", count))
	return rows.Err()
}

// getPythonTableColumns returns the column names of the Python models table
func getPythonTableColumns(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info(models)")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var cols []string
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dfltValue sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

// buildPythonMigrationQuery builds a SELECT query for the Python models table
func buildPythonMigrationQuery(cols []string) string {
	colSet := make(map[string]bool)
	for _, c := range cols {
		colSet[c] = true
	}

	selectCols := []string{"model_id", "provider", "upstream_id"}
	if colSet["display_name"] {
		selectCols = append(selectCols, "display_name")
	} else {
		selectCols = append(selectCols, "'' as display_name")
	}
	if colSet["description"] {
		selectCols = append(selectCols, "description")
	} else {
		selectCols = append(selectCols, "'' as description")
	}
	if colSet["created_at"] {
		selectCols = append(selectCols, "created_at")
	} else {
		selectCols = append(selectCols, "0 as created_at")
	}
	if colSet["updated_at"] {
		selectCols = append(selectCols, "updated_at")
	} else {
		selectCols = append(selectCols, "0 as updated_at")
	}
	if colSet["metadata"] {
		selectCols = append(selectCols, "metadata")
	} else {
		selectCols = append(selectCols, "'{}' as metadata")
	}
	if colSet["capabilities"] {
		selectCols = append(selectCols, "capabilities")
	} else {
		selectCols = append(selectCols, "'[]' as capabilities")
	}
	if colSet["protocols"] {
		selectCols = append(selectCols, "protocols")
	} else {
		selectCols = append(selectCols, "'[]' as protocols")
	}
	if colSet["qualified"] {
		selectCols = append(selectCols, "qualified")
	} else {
		selectCols = append(selectCols, "0 as qualified")
	}

	return fmt.Sprintf("SELECT %s FROM models", strings.Join(selectCols, ", "))
}