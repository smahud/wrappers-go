package discovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"go.uber.org/zap"
)

// EvidenceStore manages capability evidence persistence
// Bounded on entries, with TTL-based cleanup
type EvidenceStore struct {
	db         *sql.DB
	logger     *zap.Logger
	mu         sync.RWMutex
	maxEntries int
	ttl        time.Duration
}

// EvidenceRecord represents a stored capability evidence
type EvidenceRecord struct {
	ID             string                 `json:"id"`
	Provider       string                 `json:"provider"`
	Model          string                 `json:"model,omitempty"`
	CredentialHash string                 `json:"credential_hash,omitempty"`
	Protocol       string                 `json:"protocol"`
	Status         CapabilityStatus       `json:"status"`
	Source         string                 `json:"source"`      // catalog, probe, metadata, cache
	Scope          string                 `json:"scope"`       // provider, model, credential
	Timestamp      time.Time              `json:"timestamp"`
	Result         string                 `json:"result"`      // success, failed, timeout, error
	Reason         string                 `json:"reason,omitempty"`
	Confidence     float64                `json:"confidence"`  // 0.0 - 1.0
	ExpiresAt      time.Time              `json:"expires_at"`
	Generation     int64                  `json:"generation"`
	Metadata       map[string]interface{} `json:"metadata,omitempty"`
}

// NewEvidenceStore creates a new evidence store
func NewEvidenceStore(dataDir string, logger *zap.Logger, maxEntries int, ttl time.Duration) (*EvidenceStore, error) {
	dbPath := dataDir + "/capability_evidence.db"

	db, err := sql.Open("sqlite3", dbPath+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		return nil, fmt.Errorf("failed to open evidence store: %w", err)
	}

	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(time.Hour)

	es := &EvidenceStore{
		db:         db,
		logger:     logger.Named("evidence"),
		maxEntries: maxEntries,
		ttl:        ttl,
	}

	if err := es.initSchema(); err != nil {
		return nil, err
	}

	// Start cleanup ticker
	go es.cleanupLoop()

	return es, nil
}

func (es *EvidenceStore) initSchema() error {
	schema := `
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

	CREATE INDEX IF NOT EXISTS idx_evidence_provider ON capability_evidence(provider);
	CREATE INDEX IF NOT EXISTS idx_evidence_model ON capability_evidence(model);
	CREATE INDEX IF NOT EXISTS idx_evidence_credential ON capability_evidence(credential_hash);
	CREATE INDEX IF NOT EXISTS idx_evidence_protocol ON capability_evidence(protocol);
	CREATE INDEX IF NOT EXISTS idx_evidence_expires ON capability_evidence(expires_at);
	CREATE INDEX IF NOT EXISTS idx_evidence_generation ON capability_evidence(generation);
	CREATE INDEX IF NOT EXISTS idx_evidence_composite ON capability_evidence(provider, protocol, model, credential_hash);
	`

	_, err := es.db.Exec(schema)
	return err
}

// Store stores a capability evidence record
func (es *EvidenceStore) Store(ctx context.Context, record *EvidenceRecord) error {
	if record.ID == "" {
		record.ID = fmt.Sprintf("%s:%s:%s:%s:%d", record.Provider, record.Protocol, record.Model, record.CredentialHash, record.Timestamp.UnixNano())
	}

	if record.ExpiresAt.IsZero() {
		record.ExpiresAt = record.Timestamp.Add(es.ttl)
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

	_, err = es.db.ExecContext(ctx, query,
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

// Get retrieves a specific evidence record
func (es *EvidenceStore) Get(ctx context.Context, provider, protocol, model, credentialHash string) (*EvidenceRecord, error) {
	query := `
	SELECT id, provider, model, credential_hash, protocol, status, source, scope, timestamp, result, reason, confidence, expires_at, generation, metadata
	FROM capability_evidence
	WHERE provider = ? AND protocol = ? AND model = ? AND credential_hash = ? AND expires_at > ?
	ORDER BY timestamp DESC
	LIMIT 1
	`

	var record EvidenceRecord
	var metadataJSON string
	var timestamp, expiresAt int64

	err := es.db.QueryRowContext(ctx, query, provider, protocol, model, credentialHash, time.Now().Unix()).Scan(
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

// GetLatestByProviderProtocol retrieves latest evidence for a provider/protocol combination
func (es *EvidenceStore) GetLatestByProviderProtocol(ctx context.Context, provider, protocol string) ([]*EvidenceRecord, error) {
	query := `
	SELECT id, provider, model, credential_hash, protocol, status, source, scope, timestamp, result, reason, confidence, expires_at, generation, metadata
	FROM capability_evidence
	WHERE provider = ? AND protocol = ? AND expires_at > ?
	ORDER BY timestamp DESC
	`

	rows, err := es.db.QueryContext(ctx, query, provider, protocol, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []*EvidenceRecord
	for rows.Next() {
		var record EvidenceRecord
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

// GetByGeneration retrieves all evidence for a specific generation
func (es *EvidenceStore) GetByGeneration(ctx context.Context, generation int64) ([]*EvidenceRecord, error) {
	query := `
	SELECT id, provider, model, credential_hash, protocol, status, source, scope, timestamp, result, reason, confidence, expires_at, generation, metadata
	FROM capability_evidence
	WHERE generation = ? AND expires_at > ?
	ORDER BY provider, protocol, model
	`

	rows, err := es.db.QueryContext(ctx, query, generation, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []*EvidenceRecord
	for rows.Next() {
		var record EvidenceRecord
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

// InvalidateByConfigChange removes evidence affected by config changes
func (es *EvidenceStore) InvalidateByConfigChange(ctx context.Context, provider, model, credentialHash string) error {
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

	_, err := es.db.ExecContext(ctx, query, args...)
	return err
}

// Stats returns store statistics
func (es *EvidenceStore) Stats() map[string]interface{} {
	es.mu.RLock()
	defer es.mu.RUnlock()

	var count int
	err := es.db.QueryRow("SELECT COUNT(*) FROM capability_evidence WHERE expires_at > ?", time.Now().Unix()).Scan(&count)
	if err != nil {
		count = -1
	}

	return map[string]interface{}{
		"entries":      count,
		"max_entries":  es.maxEntries,
		"ttl_seconds":  es.ttl.Seconds(),
	}
}

// cleanupLoop periodically removes expired entries
func (es *EvidenceStore) cleanupLoop() {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	for range ticker.C {
		ctx := context.Background()
		es.cleanup(ctx)
	}
}

func (es *EvidenceStore) cleanup(ctx context.Context) {
	now := time.Now().Unix()
	result, err := es.db.ExecContext(ctx, "DELETE FROM capability_evidence WHERE expires_at <= ?", now)
	if err != nil {
		es.logger.Error("Failed to cleanup expired evidence", zap.Error(err))
		return
	}

	deleted, _ := result.RowsAffected()
	if deleted > 0 {
		es.logger.Info("Cleaned up expired evidence", zap.Int64("deleted", deleted))
	}
}

// Close closes the evidence store
func (es *EvidenceStore) Close() error {
	return es.db.Close()
}