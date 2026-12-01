package discovery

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

// PersistenceConfig holds configuration for the persistence layer
type PersistenceConfig struct {
	DataDir           string
	MaxEvidenceEntries int
	MaxPlanEntries     int
	EvidenceTTL        time.Duration
	PlanTTL            time.Duration
	CleanupInterval    time.Duration
	Logger             *zap.Logger
}

// DefaultPersistenceConfig returns sensible defaults
func DefaultPersistenceConfig(dataDir string, logger *zap.Logger) *PersistenceConfig {
	return &PersistenceConfig{
		DataDir:            dataDir,
		MaxEvidenceEntries: 10000,
		MaxPlanEntries:     1000,
		EvidenceTTL:        2 * time.Hour,
		PlanTTL:            24 * time.Hour,
		CleanupInterval:    1 * time.Hour,
		Logger:             logger.Named("persistence"),
	}
}

// CapabilityEvidenceRecord represents a stored capability evidence record
type CapabilityEvidenceRecord struct {
	ID             string                 `json:"id"`
	Provider       string                 `json:"provider"`
	Model          string                 `json:"model,omitempty"`
	CredentialHash string                 `json:"credential_hash,omitempty"`
	Protocol       string                 `json:"protocol"`
	Status         CapabilityStatus       `json:"status"`
	Source         string                 `json:"source"`      // catalog, probe, metadata, config, cache
	Scope          string                 `json:"scope"`       // provider, model, credential
	Timestamp      time.Time              `json:"timestamp"`
	Result         string                 `json:"result"`      // success, failed, timeout, error, not_found, method_not_allowed, not_implemented, no_keys, budget_exhausted
	Reason         string                 `json:"reason,omitempty"`
	Confidence     float64                `json:"confidence"`  // 0.0 - 1.0
	ExpiresAt      time.Time              `json:"expires_at"`
	Generation     int64                  `json:"generation"`
	Metadata       map[string]interface{} `json:"metadata,omitempty"`
}

// RoutePlanRecord represents a stored route plan record
type RoutePlanRecord struct {
	ID               string    `json:"id"`
	Provider         string    `json:"provider"`
	ClientProtocol   string    `json:"client_protocol"`
	Model            string    `json:"model,omitempty"`
	CredentialHash   string    `json:"credential_hash,omitempty"`
	UpstreamProtocol string    `json:"upstream_protocol"`
	Path             string    `json:"path"`
	Mode             string    `json:"mode"`               // native, translate, unavailable, optimistic
	Converter        string    `json:"converter,omitempty"`
	EvidenceFreshness time.Time `json:"evidence_freshness"`
	Generation       int64     `json:"generation"`
	CreatedAt        time.Time `json:"created_at"`
	ExpiresAt        time.Time `json:"expires_at"`
	PlanJSON         string    `json:"plan_json"`          // Full serialized plan for atomic restore
}

// Persistence manages SQLite persistence for capability evidence and route plans
type Persistence struct {
	db           *sql.DB
	config       *PersistenceConfig
	logger       *zap.Logger
	mu           sync.RWMutex
	stopCh       chan struct{}
	wg           sync.WaitGroup
	generation   int64
	planCache    *PlanCache // Reference for atomic cache publication
}

// NewPersistence creates a new persistence layer
func NewPersistence(cfg *PersistenceConfig) (*Persistence, error) {
	dbPath := cfg.DataDir + "/discovery.db"

	db, err := sql.Open("sqlite3", dbPath+"?_foreign_keys=on&_busy_timeout=5000&_journal_mode=WAL")
	if err != nil {
		return nil, fmt.Errorf("failed to open discovery database: %w", err)
	}

	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(time.Hour)

	p := &Persistence{
		db:         db,
		config:     cfg,
		logger:     cfg.Logger,
		stopCh:     make(chan struct{}),
		generation: time.Now().UnixNano(),
	}

	if err := p.initSchema(); err != nil {
		db.Close()
		return nil, err
	}

	// Start cleanup ticker
	p.wg.Add(1)
	go p.cleanupLoop()

	return p, nil
}

// SetPlanCache sets the plan cache reference for atomic publication
func (p *Persistence) SetPlanCache(cache *PlanCache) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.planCache = cache
}

// initSchema creates the database schema with both tables and indexes
func (p *Persistence) initSchema() error {
	schema := `
	-- Capability Evidence Table
	CREATE TABLE IF NOT EXISTS capability_evidence (
		id TEXT PRIMARY KEY,
		provider TEXT NOT NULL,
		model TEXT DEFAULT '',
		credential_hash TEXT DEFAULT '',
		protocol TEXT NOT NULL,
		status TEXT NOT NULL,
		source TEXT NOT NULL,
		scope TEXT NOT NULL,
		timestamp INTEGER NOT NULL,
		result TEXT NOT NULL,
		reason TEXT DEFAULT '',
		confidence REAL NOT NULL,
		expires_at INTEGER NOT NULL,
		generation INTEGER NOT NULL,
		metadata TEXT DEFAULT '{}'
	);

	-- Route Plans Table
	CREATE TABLE IF NOT EXISTS route_plans (
		id TEXT PRIMARY KEY,
		provider TEXT NOT NULL,
		client_protocol TEXT NOT NULL,
		model TEXT DEFAULT '',
		credential_hash TEXT DEFAULT '',
		upstream_protocol TEXT NOT NULL,
		path TEXT NOT NULL,
		mode TEXT NOT NULL,
		converter TEXT DEFAULT '',
		evidence_freshness INTEGER NOT NULL,
		generation INTEGER NOT NULL,
		created_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		plan_json TEXT NOT NULL
	);

	-- Indexes for capability_evidence
	CREATE INDEX IF NOT EXISTS idx_evidence_provider ON capability_evidence(provider);
	CREATE INDEX IF NOT EXISTS idx_evidence_model ON capability_evidence(model);
	CREATE INDEX IF NOT EXISTS idx_evidence_credential ON capability_evidence(credential_hash);
	CREATE INDEX IF NOT EXISTS idx_evidence_protocol ON capability_evidence(protocol);
	CREATE INDEX IF NOT EXISTS idx_evidence_status ON capability_evidence(status);
	CREATE INDEX IF NOT EXISTS idx_evidence_expires ON capability_evidence(expires_at);
	CREATE INDEX IF NOT EXISTS idx_evidence_generation ON capability_evidence(generation);
	CREATE INDEX IF NOT EXISTS idx_evidence_composite ON capability_evidence(provider, protocol, model, credential_hash);
	CREATE INDEX IF NOT EXISTS idx_evidence_provider_protocol ON capability_evidence(provider, protocol);

	-- Indexes for route_plans
	CREATE INDEX IF NOT EXISTS idx_plans_provider ON route_plans(provider);
	CREATE INDEX IF NOT EXISTS idx_plans_client_protocol ON route_plans(client_protocol);
	CREATE INDEX IF NOT EXISTS idx_plans_model ON route_plans(model);
	CREATE INDEX IF NOT EXISTS idx_plans_credential ON route_plans(credential_hash);
	CREATE INDEX IF NOT EXISTS idx_plans_upstream ON route_plans(upstream_protocol);
	CREATE INDEX IF NOT EXISTS idx_plans_expires ON route_plans(expires_at);
	CREATE INDEX IF NOT EXISTS idx_plans_generation ON route_plans(generation);
	CREATE INDEX IF NOT EXISTS idx_plans_composite ON route_plans(provider, client_protocol, model, credential_hash);
	CREATE INDEX IF NOT EXISTS idx_plans_provider_client ON route_plans(provider, client_protocol);

	-- Generation tracking table
	CREATE TABLE IF NOT EXISTS discovery_generation (
		generation INTEGER PRIMARY KEY,
		created_at INTEGER NOT NULL,
		evidence_count INTEGER NOT NULL DEFAULT 0,
		plan_count INTEGER NOT NULL DEFAULT 0,
		completed BOOLEAN NOT NULL DEFAULT 0
	);
	`

	_, err := p.db.Exec(schema)
	if err != nil {
		return fmt.Errorf("failed to initialize schema: %w", err)
	}

	// Load current generation from DB
	var gen int64
	err = p.db.QueryRow("SELECT COALESCE(MAX(generation), 0) FROM discovery_generation WHERE completed = 1").Scan(&gen)
	if err == nil && gen > 0 {
		p.generation = gen
	} else {
		// No completed generation found, start fresh
		p.generation = time.Now().UnixNano()
	}

	p.logger.Info("Persistence schema initialized", zap.Int64("generation", p.generation))
	return nil
}

// Generation returns the current generation
func (p *Persistence) Generation() int64 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.generation
}

// NextGeneration increments and returns the next generation
func (p *Persistence) NextGeneration() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.generation = time.Now().UnixNano()
	return p.generation
}

// ============================================================
// Capability Evidence Operations
// ============================================================

// StoreEvidence stores a capability evidence record
func (p *Persistence) StoreEvidence(ctx context.Context, record *CapabilityEvidenceRecord) error {
	if record.ID == "" {
		record.ID = fmt.Sprintf("%s:%s:%s:%s:%d",
			record.Provider, record.Protocol, record.Model, record.CredentialHash, record.Timestamp.UnixNano())
	}

	if record.ExpiresAt.IsZero() {
		record.ExpiresAt = record.Timestamp.Add(p.config.EvidenceTTL)
	}

	metadataJSON, err := json.Marshal(record.Metadata)
	if err != nil {
		metadataJSON = []byte("{}")
	}

	query := `
	INSERT INTO capability_evidence (id, provider, model, credential_hash, protocol, status, source, scope, timestamp, result, reason, confidence, expires_at, generation, metadata)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(id) DO UPDATE SET
		status = excluded.status,
		source = excluded.source,
		scope = excluded.scope,
		timestamp = excluded.timestamp,
		result = excluded.result,
		reason = excluded.reason,
		confidence = excluded.confidence,
		expires_at = excluded.expires_at,
		generation = excluded.generation,
		metadata = excluded.metadata
	`

	_, err = p.db.ExecContext(ctx, query,
		record.ID,
		record.Provider,
		record.Model,
		record.CredentialHash,
		record.Protocol,
		record.Status,
		record.Source,
		record.Scope,
		record.Timestamp.Unix(),
		record.Result,
		record.Reason,
		record.Confidence,
		record.ExpiresAt.Unix(),
		record.Generation,
		string(metadataJSON),
	)

	return err
}

// GetEvidence retrieves the latest evidence for a specific scope
func (p *Persistence) GetEvidence(ctx context.Context, provider, protocol, model, credentialHash string) (*CapabilityEvidenceRecord, error) {
	query := `
	SELECT id, provider, model, credential_hash, protocol, status, source, scope, timestamp, result, reason, confidence, expires_at, generation, metadata
	FROM capability_evidence
	WHERE provider = ? AND protocol = ? AND model = ? AND credential_hash = ? AND expires_at > ?
	ORDER BY timestamp DESC
	LIMIT 1
	`

	var record CapabilityEvidenceRecord
	var metadataJSON string
	var timestamp, expiresAt int64

	err := p.db.QueryRowContext(ctx, query, provider, protocol, model, credentialHash, time.Now().Unix()).Scan(
		&record.ID,
		&record.Provider,
		&record.Model,
		&record.CredentialHash,
		&record.Protocol,
		&record.Status,
		&record.Source,
		&record.Scope,
		&timestamp,
		&record.Result,
		&record.Reason,
		&record.Confidence,
		&expiresAt,
		&record.Generation,
		&metadataJSON,
	)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	record.Timestamp = time.Unix(timestamp, 0)
	record.ExpiresAt = time.Unix(expiresAt, 0)
	json.Unmarshal([]byte(metadataJSON), &record.Metadata)

	return &record, nil
}

// GetEvidenceByProviderProtocol retrieves all evidence for a provider/protocol combination
func (p *Persistence) GetEvidenceByProviderProtocol(ctx context.Context, provider, protocol string) ([]*CapabilityEvidenceRecord, error) {
	query := `
	SELECT id, provider, model, credential_hash, protocol, status, source, scope, timestamp, result, reason, confidence, expires_at, generation, metadata
	FROM capability_evidence
	WHERE provider = ? AND protocol = ? AND expires_at > ?
	ORDER BY timestamp DESC
	`

	rows, err := p.db.QueryContext(ctx, query, provider, protocol, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []*CapabilityEvidenceRecord
	for rows.Next() {
		var record CapabilityEvidenceRecord
		var metadataJSON string
		var timestamp, expiresAt int64

		err := rows.Scan(
			&record.ID,
			&record.Provider,
			&record.Model,
			&record.CredentialHash,
			&record.Protocol,
			&record.Status,
			&record.Source,
			&record.Scope,
			&timestamp,
			&record.Result,
			&record.Reason,
			&record.Confidence,
			&expiresAt,
			&record.Generation,
			&metadataJSON,
		)
		if err != nil {
			continue
		}

		record.Timestamp = time.Unix(timestamp, 0)
		record.ExpiresAt = time.Unix(expiresAt, 0)
		json.Unmarshal([]byte(metadataJSON), &record.Metadata)

		records = append(records, &record)
	}

	return records, rows.Err()
}

// GetAllValidEvidence retrieves all non-expired evidence records
func (p *Persistence) GetAllValidEvidence(ctx context.Context) ([]*CapabilityEvidenceRecord, error) {
	query := `
	SELECT id, provider, model, credential_hash, protocol, status, source, scope, timestamp, result, reason, confidence, expires_at, generation, metadata
	FROM capability_evidence
	WHERE expires_at > ?
	ORDER BY provider, protocol, model, timestamp DESC
	`

	rows, err := p.db.QueryContext(ctx, query, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []*CapabilityEvidenceRecord
	for rows.Next() {
		var record CapabilityEvidenceRecord
		var metadataJSON string
		var timestamp, expiresAt int64

		err := rows.Scan(
			&record.ID,
			&record.Provider,
			&record.Model,
			&record.CredentialHash,
			&record.Protocol,
			&record.Status,
			&record.Source,
			&record.Scope,
			&timestamp,
			&record.Result,
			&record.Reason,
			&record.Confidence,
			&expiresAt,
			&record.Generation,
			&metadataJSON,
		)
		if err != nil {
			continue
		}

		record.Timestamp = time.Unix(timestamp, 0)
		record.ExpiresAt = time.Unix(expiresAt, 0)
		json.Unmarshal([]byte(metadataJSON), &record.Metadata)

		records = append(records, &record)
	}

	return records, rows.Err()
}

// GetEvidenceByGeneration retrieves all evidence for a specific generation
func (p *Persistence) GetEvidenceByGeneration(ctx context.Context, generation int64) ([]*CapabilityEvidenceRecord, error) {
	query := `
	SELECT id, provider, model, credential_hash, protocol, status, source, scope, timestamp, result, reason, confidence, expires_at, generation, metadata
	FROM capability_evidence
	WHERE generation = ? AND expires_at > ?
	ORDER BY provider, protocol, model
	`

	rows, err := p.db.QueryContext(ctx, query, generation, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []*CapabilityEvidenceRecord
	for rows.Next() {
		var record CapabilityEvidenceRecord
		var metadataJSON string
		var timestamp, expiresAt int64

		err := rows.Scan(
			&record.ID,
			&record.Provider,
			&record.Model,
			&record.CredentialHash,
			&record.Protocol,
			&record.Status,
			&record.Source,
			&record.Scope,
			&timestamp,
			&record.Result,
			&record.Reason,
			&record.Confidence,
			&expiresAt,
			&record.Generation,
			&metadataJSON,
		)
		if err != nil {
			continue
		}

		record.Timestamp = time.Unix(timestamp, 0)
		record.ExpiresAt = time.Unix(expiresAt, 0)
		json.Unmarshal([]byte(metadataJSON), &record.Metadata)

		records = append(records, &record)
	}

	return records, rows.Err()
}

// InvalidateEvidenceByConfigChange removes evidence affected by config changes
func (p *Persistence) InvalidateEvidenceByConfigChange(ctx context.Context, provider, model, credentialHash string) error {
	query := `DELETE FROM capability_evidence WHERE provider = ?`
	args := []interface{}{provider}

	if model != "" {
		query += ` AND model = ?`
		args = append(args, model)
	}
	if credentialHash != "" {
		query += ` AND credential_hash = ?`
		args = append(args, credentialHash)
	}

	_, err := p.db.ExecContext(ctx, query, args...)
	return err
}

// ============================================================
// Route Plan Operations
// ============================================================

// StorePlan stores a route plan record atomically
func (p *Persistence) StorePlan(ctx context.Context, record *RoutePlanRecord) error {
	if record.ID == "" {
		record.ID = fmt.Sprintf("%s:%s:%s:%s:%d",
			record.Provider, record.ClientProtocol, record.Model, record.CredentialHash, record.CreatedAt.UnixNano())
	}

	if record.ExpiresAt.IsZero() {
		record.ExpiresAt = record.CreatedAt.Add(p.config.PlanTTL)
	}

	query := `
	INSERT INTO route_plans (id, provider, client_protocol, model, credential_hash, upstream_protocol, path, mode, converter, evidence_freshness, generation, created_at, expires_at, plan_json)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(id) DO UPDATE SET
		upstream_protocol = excluded.upstream_protocol,
		path = excluded.path,
		mode = excluded.mode,
		converter = excluded.converter,
		evidence_freshness = excluded.evidence_freshness,
		generation = excluded.generation,
		created_at = excluded.created_at,
		expires_at = excluded.expires_at,
		plan_json = excluded.plan_json
	`

	_, err := p.db.ExecContext(ctx, query,
		record.ID,
		record.Provider,
		record.ClientProtocol,
		record.Model,
		record.CredentialHash,
		record.UpstreamProtocol,
		record.Path,
		record.Mode,
		record.Converter,
		record.EvidenceFreshness.Unix(),
		record.Generation,
		record.CreatedAt.Unix(),
		record.ExpiresAt.Unix(),
		record.PlanJSON,
	)

	return err
}

// GetPlan retrieves a plan by composite key
func (p *Persistence) GetPlan(ctx context.Context, provider, clientProtocol, model, credentialHash string) (*RoutePlanRecord, error) {
	query := `
	SELECT id, provider, client_protocol, model, credential_hash, upstream_protocol, path, mode, converter, evidence_freshness, generation, created_at, expires_at, plan_json
	FROM route_plans
	WHERE provider = ? AND client_protocol = ? AND model = ? AND credential_hash = ? AND expires_at > ?
	ORDER BY created_at DESC
	LIMIT 1
	`

	var record RoutePlanRecord
	var evidenceFreshness, createdAt, expiresAt int64

	err := p.db.QueryRowContext(ctx, query, provider, clientProtocol, model, credentialHash, time.Now().Unix()).Scan(
		&record.ID,
		&record.Provider,
		&record.ClientProtocol,
		&record.Model,
		&record.CredentialHash,
		&record.UpstreamProtocol,
		&record.Path,
		&record.Mode,
		&record.Converter,
		&evidenceFreshness,
		&record.Generation,
		&createdAt,
		&expiresAt,
		&record.PlanJSON,
	)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	record.EvidenceFreshness = time.Unix(evidenceFreshness, 0)
	record.CreatedAt = time.Unix(createdAt, 0)
	record.ExpiresAt = time.Unix(expiresAt, 0)

	return &record, nil
}

// GetPlanByProviderClient retrieves all plans for a provider/client protocol
func (p *Persistence) GetPlanByProviderClient(ctx context.Context, provider, clientProtocol string) ([]*RoutePlanRecord, error) {
	query := `
	SELECT id, provider, client_protocol, model, credential_hash, upstream_protocol, path, mode, converter, evidence_freshness, generation, created_at, expires_at, plan_json
	FROM route_plans
	WHERE provider = ? AND client_protocol = ? AND expires_at > ?
	ORDER BY created_at DESC
	`

	rows, err := p.db.QueryContext(ctx, query, provider, clientProtocol, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []*RoutePlanRecord
	for rows.Next() {
		var record RoutePlanRecord
		var evidenceFreshness, createdAt, expiresAt int64

		err := rows.Scan(
			&record.ID,
			&record.Provider,
			&record.ClientProtocol,
			&record.Model,
			&record.CredentialHash,
			&record.UpstreamProtocol,
			&record.Path,
			&record.Mode,
			&record.Converter,
			&evidenceFreshness,
			&record.Generation,
			&createdAt,
			&expiresAt,
			&record.PlanJSON,
		)
		if err != nil {
			continue
		}

		record.EvidenceFreshness = time.Unix(evidenceFreshness, 0)
		record.CreatedAt = time.Unix(createdAt, 0)
		record.ExpiresAt = time.Unix(expiresAt, 0)

		records = append(records, &record)
	}

	return records, rows.Err()
}

// GetAllValidPlans retrieves all non-expired plan records
func (p *Persistence) GetAllValidPlans(ctx context.Context) ([]*RoutePlanRecord, error) {
	query := `
	SELECT id, provider, client_protocol, model, credential_hash, upstream_protocol, path, mode, converter, evidence_freshness, generation, created_at, expires_at, plan_json
	FROM route_plans
	WHERE expires_at > ?
	ORDER BY provider, client_protocol, model, created_at DESC
	`

	rows, err := p.db.QueryContext(ctx, query, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []*RoutePlanRecord
	for rows.Next() {
		var record RoutePlanRecord
		var evidenceFreshness, createdAt, expiresAt int64

		err := rows.Scan(
			&record.ID,
			&record.Provider,
			&record.ClientProtocol,
			&record.Model,
			&record.CredentialHash,
			&record.UpstreamProtocol,
			&record.Path,
			&record.Mode,
			&record.Converter,
			&evidenceFreshness,
			&record.Generation,
			&createdAt,
			&expiresAt,
			&record.PlanJSON,
		)
		if err != nil {
			continue
		}

		record.EvidenceFreshness = time.Unix(evidenceFreshness, 0)
		record.CreatedAt = time.Unix(createdAt, 0)
		record.ExpiresAt = time.Unix(expiresAt, 0)

		records = append(records, &record)
	}

	return records, rows.Err()
}

// GetPlansByGeneration retrieves all plans for a specific generation
func (p *Persistence) GetPlansByGeneration(ctx context.Context, generation int64) ([]*RoutePlanRecord, error) {
	query := `
	SELECT id, provider, client_protocol, model, credential_hash, upstream_protocol, path, mode, converter, evidence_freshness, generation, created_at, expires_at, plan_json
	FROM route_plans
	WHERE generation = ? AND expires_at > ?
	ORDER BY provider, client_protocol, model
	`

	rows, err := p.db.QueryContext(ctx, query, generation, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []*RoutePlanRecord
	for rows.Next() {
		var record RoutePlanRecord
		var evidenceFreshness, createdAt, expiresAt int64

		err := rows.Scan(
			&record.ID,
			&record.Provider,
			&record.ClientProtocol,
			&record.Model,
			&record.CredentialHash,
			&record.UpstreamProtocol,
			&record.Path,
			&record.Mode,
			&record.Converter,
			&evidenceFreshness,
			&record.Generation,
			&createdAt,
			&expiresAt,
			&record.PlanJSON,
		)
		if err != nil {
			continue
		}

		record.EvidenceFreshness = time.Unix(evidenceFreshness, 0)
		record.CreatedAt = time.Unix(createdAt, 0)
		record.ExpiresAt = time.Unix(expiresAt, 0)

		records = append(records, &record)
	}

	return records, rows.Err()
}

// InvalidatePlansByConfigChange removes plans affected by config changes
func (p *Persistence) InvalidatePlansByConfigChange(ctx context.Context, provider, model, credentialHash string) error {
	query := `DELETE FROM route_plans WHERE provider = ?`
	args := []interface{}{provider}

	if model != "" {
		query += ` AND model = ?`
		args = append(args, model)
	}
	if credentialHash != "" {
		query += ` AND credential_hash = ?`
		args = append(args, credentialHash)
	}

	_, err := p.db.ExecContext(ctx, query, args...)
	return err
}

// ============================================================
// Atomic Plan Cache Publication
// ============================================================

// PublishPlans atomically publishes a complete set of plans for a generation
// This uses a transaction to ensure atomicity
func (p *Persistence) PublishPlans(ctx context.Context, generation int64, plans map[string]*RoutePlan) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	now := time.Now()
	expiresAt := now.Add(p.config.PlanTTL)

	// Delete old plans for this generation (if any)
	_, err = tx.ExecContext(ctx, "DELETE FROM route_plans WHERE generation = ?", generation)
	if err != nil {
		return fmt.Errorf("failed to clear old plans: %w", err)
	}

	// Insert new plans
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO route_plans (id, provider, client_protocol, model, credential_hash, upstream_protocol, path, mode, converter, evidence_freshness, generation, created_at, expires_at, plan_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("failed to prepare statement: %w", err)
	}
	defer stmt.Close()

	for key, plan := range plans {
		planJSON, err := json.Marshal(plan)
		if err != nil {
			p.logger.Warn("Failed to marshal plan", zap.String("key", key), zap.Error(err))
			continue
		}

		// Extract model from key if present (key format: provider:clientProtocol:model:credentialHash)
		model := ""
		if parts := strings.Split(key, ":"); len(parts) >= 3 {
			model = parts[2]
			if model == "*" {
				model = ""
			}
		}

		id := fmt.Sprintf("%s:%d", key, generation)

		_, err = stmt.ExecContext(ctx,
			id,
			plan.Provider,
			plan.ClientProtocol,
			model,
			plan.CredentialHash,
			plan.UpstreamProtocol,
			plan.Path,
			plan.Mode,
			plan.Converter,
			plan.EvidenceFreshness.Unix(),
			generation,
			now.Unix(),
			expiresAt.Unix(),
			string(planJSON),
		)
		if err != nil {
			p.logger.Warn("Failed to insert plan", zap.String("key", key), zap.Error(err))
			continue
		}
	}

	// Record generation completion
	_, err = tx.ExecContext(ctx, `
		INSERT INTO discovery_generation (generation, created_at, evidence_count, plan_count, completed)
		VALUES (?, ?, 0, ?, 1)
		ON CONFLICT(generation) DO UPDATE SET
			plan_count = excluded.plan_count,
			completed = 1
	`, generation, now.Unix(), len(plans))
	if err != nil {
		return fmt.Errorf("failed to record generation: %w", err)
	}

	// Commit transaction
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	// Atomically update in-memory cache if reference exists
	p.mu.RLock()
	cache := p.planCache
	p.mu.RUnlock()

	if cache != nil {
		cache.Update(plans, generation)
	}

	p.logger.Info("Published plans atomically", zap.Int64("generation", generation), zap.Int("count", len(plans)))
	return nil
}

// LoadPlansForGeneration loads all plans for a generation into the cache
func (p *Persistence) LoadPlansForGeneration(ctx context.Context, generation int64) (map[string]*RoutePlan, error) {
	records, err := p.GetPlansByGeneration(ctx, generation)
	if err != nil {
		return nil, err
	}

	plans := make(map[string]*RoutePlan, len(records))
	for _, record := range records {
		var plan RoutePlan
		if err := json.Unmarshal([]byte(record.PlanJSON), &plan); err != nil {
			p.logger.Warn("Failed to unmarshal plan", zap.String("id", record.ID), zap.Error(err))
			continue
		}
		key := planKey(plan.Provider, plan.ClientProtocol, record.Model, record.CredentialHash)
		plans[key] = &plan
	}

	return plans, nil
}

// ============================================================
// Generation Management
// ============================================================

// MarkGenerationComplete marks a generation as complete with evidence count
func (p *Persistence) MarkGenerationComplete(ctx context.Context, generation int64, evidenceCount int) error {
	_, err := p.db.ExecContext(ctx, `
		INSERT INTO discovery_generation (generation, created_at, evidence_count, plan_count, completed)
		VALUES (?, ?, ?, 0, 1)
		ON CONFLICT(generation) DO UPDATE SET
			evidence_count = excluded.evidence_count,
			completed = 1
	`, generation, time.Now().Unix(), evidenceCount)
	return err
}

// GetLatestCompletedGeneration returns the latest completed generation
func (p *Persistence) GetLatestCompletedGeneration(ctx context.Context) (int64, error) {
	var gen int64
	err := p.db.QueryRowContext(ctx, `
		SELECT generation FROM discovery_generation
		WHERE completed = 1
		ORDER BY generation DESC
		LIMIT 1
	`).Scan(&gen)

	if err == sql.ErrNoRows {
		return 0, nil
	}
	return gen, err
}

// GetGenerationStats returns statistics for a generation
func (p *Persistence) GetGenerationStats(ctx context.Context, generation int64) (map[string]interface{}, error) {
	var evidenceCount, planCount int
	var createdAt int64
	var completed bool

	err := p.db.QueryRowContext(ctx, `
		SELECT evidence_count, plan_count, created_at, completed
		FROM discovery_generation
		WHERE generation = ?
	`, generation).Scan(&evidenceCount, &planCount, &createdAt, &completed)

	if err == sql.ErrNoRows {
		return map[string]interface{}{
			"generation":      generation,
			"evidence_count":  0,
			"plan_count":      0,
			"created_at":      nil,
			"completed":       false,
			"exists":          false,
		}, nil
	}
	if err != nil {
		return nil, err
	}

	return map[string]interface{}{
		"generation":      generation,
		"evidence_count":  evidenceCount,
		"plan_count":      planCount,
		"created_at":      time.Unix(createdAt, 0),
		"completed":       completed,
		"exists":          true,
	}, nil
}

// ============================================================
// Startup Loading
// ============================================================

// LoadOnStartup loads all valid evidence and the latest completed plans on startup
func (p *Persistence) LoadOnStartup(ctx context.Context) (*StartupData, error) {
	p.logger.Info("Loading persisted discovery data on startup")

	// Load all valid evidence
	evidenceRecords, err := p.GetAllValidEvidence(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to load evidence: %w", err)
	}

	// Find latest completed generation
	latestGen, err := p.GetLatestCompletedGeneration(ctx)
	if err != nil {
		p.logger.Warn("Failed to get latest generation", zap.Error(err))
		latestGen = 0
	}

	// Load plans for latest generation
	var planRecords []*RoutePlanRecord
	if latestGen > 0 {
		planRecords, err = p.GetPlansByGeneration(ctx, latestGen)
		if err != nil {
			p.logger.Warn("Failed to load plans for generation", zap.Int64("generation", latestGen), zap.Error(err))
			planRecords = nil
		}
	}

	// Convert plan records to RoutePlan map
	plans := make(map[string]*RoutePlan)
	for _, record := range planRecords {
		var plan RoutePlan
		if err := json.Unmarshal([]byte(record.PlanJSON), &plan); err != nil {
			p.logger.Warn("Failed to unmarshal plan on startup", zap.String("id", record.ID), zap.Error(err))
			continue
		}
		key := planKey(plan.Provider, plan.ClientProtocol, record.Model, record.CredentialHash)
		plans[key] = &plan
	}

	p.mu.Lock()
	if latestGen > p.generation {
		p.generation = latestGen
	}
	p.mu.Unlock()

	data := &StartupData{
		EvidenceRecords: evidenceRecords,
		PlanRecords:     planRecords,
		Plans:           plans,
		Generation:      latestGen,
		EvidenceCount:   len(evidenceRecords),
		PlanCount:       len(plans),
	}

	p.logger.Info("Startup load complete",
		zap.Int("evidence_count", data.EvidenceCount),
		zap.Int("plan_count", data.PlanCount),
		zap.Int64("generation", data.Generation))

	return data, nil
}

// StartupData holds data loaded on startup
type StartupData struct {
	EvidenceRecords []*CapabilityEvidenceRecord
	PlanRecords     []*RoutePlanRecord
	Plans           map[string]*RoutePlan
	Generation      int64
	EvidenceCount   int
	PlanCount       int
}

// ============================================================
// Statistics and Maintenance
// ============================================================

// Stats returns persistence statistics
func (p *Persistence) Stats() map[string]interface{} {
	p.mu.RLock()
	defer p.mu.RUnlock()

	var evidenceCount, planCount int
	now := time.Now().Unix()

	p.db.QueryRow("SELECT COUNT(*) FROM capability_evidence WHERE expires_at > ?", now).Scan(&evidenceCount)
	p.db.QueryRow("SELECT COUNT(*) FROM route_plans WHERE expires_at > ?", now).Scan(&planCount)

	return map[string]interface{}{
		"generation":          p.generation,
		"evidence_entries":    evidenceCount,
		"max_evidence_entries": p.config.MaxEvidenceEntries,
		"evidence_ttl_seconds": p.config.EvidenceTTL.Seconds(),
		"plan_entries":        planCount,
		"max_plan_entries":    p.config.MaxPlanEntries,
		"plan_ttl_seconds":    p.config.PlanTTL.Seconds(),
		"cleanup_interval_sec": p.config.CleanupInterval.Seconds(),
	}
}

// Close closes the persistence layer
func (p *Persistence) Close() error {
	close(p.stopCh)
	p.wg.Wait()
	return p.db.Close()
}

// ============================================================
// Cleanup Loop
// ============================================================

func (p *Persistence) cleanupLoop() {
	defer p.wg.Done()

	// Create a context that's cancelled when stopCh is closed
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-p.stopCh
		cancel()
	}()

	ticker := time.NewTicker(p.config.CleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Use a timeout context for each cleanup operation
			cleanupCtx, cleanupCancel := context.WithTimeout(ctx, 10*time.Second)
			p.cleanup(cleanupCtx)
			cleanupCancel()
		}
	}
}

func (p *Persistence) cleanup(ctx context.Context) {
	now := time.Now().Unix()

	// Cleanup expired evidence
	result, err := p.db.ExecContext(ctx, "DELETE FROM capability_evidence WHERE expires_at <= ?", now)
	if err != nil {
		p.logger.Error("Failed to cleanup expired evidence", zap.Error(err))
	} else {
		deleted, _ := result.RowsAffected()
		if deleted > 0 {
			p.logger.Debug("Cleaned up expired evidence", zap.Int64("deleted", deleted))
		}
	}

	// Cleanup expired plans
	result, err = p.db.ExecContext(ctx, "DELETE FROM route_plans WHERE expires_at <= ?", now)
	if err != nil {
		p.logger.Error("Failed to cleanup expired plans", zap.Error(err))
	} else {
		deleted, _ := result.RowsAffected()
		if deleted > 0 {
			p.logger.Debug("Cleaned up expired plans", zap.Int64("deleted", deleted))
		}
	}

	// Enforce max entries for evidence (delete oldest if over limit)
	var evidenceCount int
	p.db.QueryRow("SELECT COUNT(*) FROM capability_evidence").Scan(&evidenceCount)
	if evidenceCount > p.config.MaxEvidenceEntries {
		excess := evidenceCount - p.config.MaxEvidenceEntries
		_, err = p.db.ExecContext(ctx, `
			DELETE FROM capability_evidence
			WHERE id IN (
				SELECT id FROM capability_evidence
				ORDER BY timestamp ASC
				LIMIT ?
			)
		`, excess)
		if err != nil {
			p.logger.Error("Failed to enforce evidence max entries", zap.Error(err))
		} else {
			p.logger.Info("Enforced evidence max entries", zap.Int("removed", excess))
		}
	}

	// Enforce max entries for plans
	var planCount int
	p.db.QueryRow("SELECT COUNT(*) FROM route_plans").Scan(&planCount)
	if planCount > p.config.MaxPlanEntries {
		excess := planCount - p.config.MaxPlanEntries
		_, err = p.db.ExecContext(ctx, `
			DELETE FROM route_plans
			WHERE id IN (
				SELECT id FROM route_plans
				ORDER BY created_at ASC
				LIMIT ?
			)
		`, excess)
		if err != nil {
			p.logger.Error("Failed to enforce plan max entries", zap.Error(err))
		} else {
			p.logger.Info("Enforced plan max entries", zap.Int("removed", excess))
		}
	}

	// Cleanup old completed generations (keep last 10)
	_, err = p.db.ExecContext(ctx, `
		DELETE FROM discovery_generation
		WHERE completed = 1 AND generation NOT IN (
			SELECT generation FROM discovery_generation
			WHERE completed = 1
			ORDER BY generation DESC
			LIMIT 10
		)
	`)
	if err != nil {
		p.logger.Error("Failed to cleanup old generations", zap.Error(err))
	}
}

// ============================================================
// Integration Helpers
// ============================================================

// ConvertEvidenceToRecord converts a ProtocolCapability to CapabilityEvidenceRecord
func ConvertEvidenceToRecord(cap *ProtocolCapability, generation int64) *CapabilityEvidenceRecord {
	return &CapabilityEvidenceRecord{
		Provider:       cap.Provider,
		Model:          cap.Model,
		CredentialHash: cap.CredentialHash,
		Protocol:       cap.Protocol,
		Status:         cap.Status,
		Source:         cap.Evidence.Source,
		Scope:          cap.Evidence.Scope,
		Timestamp:      cap.Evidence.Timestamp,
		Result:         cap.Evidence.Result,
		Reason:         cap.Evidence.Reason,
		Confidence:     cap.Evidence.Confidence,
		ExpiresAt:      cap.ExpiresAt,
		Generation:     generation,
		Metadata:       map[string]interface{}{},
	}
}

// ConvertPlanToRecord converts a RoutePlan to RoutePlanRecord
func ConvertPlanToRecord(plan *RoutePlan, generation int64, model, credentialHash string) *RoutePlanRecord {
	planJSON, _ := json.Marshal(plan)
	now := time.Now()

	return &RoutePlanRecord{
		Provider:          plan.Provider,
		ClientProtocol:    plan.ClientProtocol,
		Model:             model,
		CredentialHash:    credentialHash,
		UpstreamProtocol:  plan.UpstreamProtocol,
		Path:              plan.Path,
		Mode:              plan.Mode,
		Converter:         plan.Converter,
		EvidenceFreshness: plan.EvidenceFreshness,
		Generation:        generation,
		CreatedAt:         now,
		ExpiresAt:         now.Add(24 * time.Hour), // Will be set by StorePlan
		PlanJSON:          string(planJSON),
	}
}