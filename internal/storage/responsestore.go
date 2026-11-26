package storage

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

// ResponseStoreInterface defines the interface for response storage
// This allows providers to use the gateway's store without depending on the concrete implementation
type ResponseStoreInterface interface {
	Store(ctx context.Context, tenant, provider, model, responseID string, response map[string]interface{}) error
	Get(ctx context.Context, tenant, responseID string) (*ResponseEntry, error)
	Delete(ctx context.Context, tenant, responseID string) error
	Close() error
}

// ResponseStore manages the previous_response_id store
// Bounded on entries, bytes, and TTL per tenant
type ResponseStore struct {
	db           *sql.DB
	logger       *zap.Logger
	mu           sync.RWMutex
	maxEntries   int
	maxBytes     int64
	ttl          time.Duration
	currentBytes int64
	currentEntries int
}

// ResponseEntry represents a stored response
type ResponseEntry struct {
	ID            string                 `json:"id"`
	Tenant        string                 `json:"tenant"`
	Provider      string                 `json:"provider"`
	Model         string                 `json:"model"`
	Response      map[string]interface{} `json:"response"`
	CreatedAt     time.Time              `json:"created_at"`
	ExpiresAt     time.Time              `json:"expires_at"`
	SizeBytes     int64                  `json:"size_bytes"`
}

// NewResponseStore creates a new response store
func NewResponseStore(dataDir string, logger *zap.Logger, maxEntries int, maxBytes int64, ttl time.Duration) (*ResponseStore, error) {
	dbPath := dataDir + "/responses.db"

	db, err := sql.Open("sqlite3", dbPath+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		return nil, fmt.Errorf("failed to open response store: %w", err)
	}

	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(time.Hour)

	rs := &ResponseStore{
		db:         db,
		logger:     logger.Named("responsestore"),
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		ttl:        ttl,
	}

	if err := rs.initSchema(); err != nil {
		return nil, err
	}

	// Load current stats
	if err := rs.loadStats(); err != nil {
		return nil, err
	}

	// Start cleanup ticker
	go rs.cleanupLoop()

	return rs, nil
}

func (rs *ResponseStore) initSchema() error {
	schema := `
	CREATE TABLE IF NOT EXISTS responses (
		id TEXT NOT NULL,
		tenant TEXT NOT NULL,
		provider TEXT NOT NULL,
		model TEXT NOT NULL,
		response TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		size_bytes INTEGER NOT NULL,
		PRIMARY KEY (id, tenant)
	);

	CREATE INDEX IF NOT EXISTS idx_responses_tenant ON responses(tenant);
	CREATE INDEX IF NOT EXISTS idx_responses_expires ON responses(expires_at);
	CREATE INDEX IF NOT EXISTS idx_responses_provider ON responses(provider);
	`

	_, err := rs.db.Exec(schema)
	return err
}

func (rs *ResponseStore) loadStats() error {
	var count int
	var totalBytes int64

	err := rs.db.QueryRow("SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM responses").Scan(&count, &totalBytes)
	if err != nil {
		return err
	}

	rs.currentEntries = count
	rs.currentBytes = totalBytes
	return nil
}

// Store stores a response
func (rs *ResponseStore) Store(ctx context.Context, tenant, provider, model, responseID string, response map[string]interface{}) error {
	responseJSON, err := json.Marshal(response)
	if err != nil {
		return fmt.Errorf("failed to marshal response: %w", err)
	}

	size := int64(len(responseJSON))
	now := time.Now()
	expiresAt := now.Add(rs.ttl)
	nowNano := now.UnixNano()
	expiresAtNano := expiresAt.UnixNano()

	// Check bounds before storing
	rs.mu.Lock()
	if rs.currentEntries >= rs.maxEntries {
		rs.mu.Unlock()
		return fmt.Errorf("response store full (max entries: %d)", rs.maxEntries)
	}
	if rs.currentBytes+size > rs.maxBytes {
		rs.mu.Unlock()
		return fmt.Errorf("response store full (max bytes: %d)", rs.maxBytes)
	}

	// Check if this is an update (row already exists) to handle counter correctly
	var exists int
	err = rs.db.QueryRowContext(ctx, "SELECT 1 FROM responses WHERE id = ? AND tenant = ?", responseID, tenant).Scan(&exists)
	isUpdate := err == nil

	if !isUpdate {
		rs.currentEntries++
	}
	rs.currentBytes += size
	rs.mu.Unlock()

	query := `
	INSERT INTO responses (id, tenant, provider, model, response, created_at, expires_at, size_bytes)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(id, tenant) DO UPDATE SET
		response = excluded.response,
		expires_at = excluded.expires_at,
		size_bytes = excluded.size_bytes
	`

	_, err = rs.db.ExecContext(ctx, query,
		responseID,
		tenant,
		provider,
		model,
		string(responseJSON),
		nowNano,
		expiresAtNano,
		size,
	)

	if err != nil {
		rs.mu.Lock()
		if !isUpdate {
			rs.currentEntries--
		}
		rs.currentBytes -= size
		rs.mu.Unlock()
		return err
	}

	return nil
}

// Get retrieves a response
func (rs *ResponseStore) Get(ctx context.Context, tenant, responseID string) (*ResponseEntry, error) {
	query := `
	SELECT id, tenant, provider, model, response, created_at, expires_at, size_bytes
	FROM responses
	WHERE id = ? AND tenant = ? AND expires_at > ?
	`

	var entry ResponseEntry
	var responseJSON string
	var createdAt, expiresAt int64

	err := rs.db.QueryRowContext(ctx, query, responseID, tenant, time.Now().UnixNano()).Scan(
		&entry.ID,
		&entry.Tenant,
		&entry.Provider,
		&entry.Model,
		&responseJSON,
		&createdAt,
		&expiresAt,
		&entry.SizeBytes,
	)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	entry.CreatedAt = time.Unix(0, createdAt)
	entry.ExpiresAt = time.Unix(0, expiresAt)
	json.Unmarshal([]byte(responseJSON), &entry.Response)

	return &entry, nil
}

// Delete deletes a response
func (rs *ResponseStore) Delete(ctx context.Context, tenant, responseID string) error {
	query := `DELETE FROM responses WHERE id = ? AND tenant = ?`

	result, err := rs.db.ExecContext(ctx, query, responseID, tenant)
	if err != nil {
		return err
	}

	rowsAffected, _ := result.RowsAffected()
	if rowsAffected > 0 {
		rs.mu.Lock()
		rs.currentEntries--
		// Note: we don't track exact bytes on delete for simplicity
		rs.mu.Unlock()
	}

	return nil
}

// GetTenantResponses returns all responses for a tenant
func (rs *ResponseStore) GetTenantResponses(ctx context.Context, tenant string) ([]*ResponseEntry, error) {
	query := `
	SELECT id, tenant, provider, model, response, created_at, expires_at, size_bytes
	FROM responses
	WHERE tenant = ? AND expires_at > ?
	ORDER BY created_at DESC
	`

	rows, err := rs.db.QueryContext(ctx, query, tenant, time.Now().UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []*ResponseEntry
	for rows.Next() {
		var entry ResponseEntry
		var responseJSON string
		var createdAt, expiresAt int64

		err := rows.Scan(
			&entry.ID,
			&entry.Tenant,
			&entry.Provider,
			&entry.Model,
			&responseJSON,
			&createdAt,
			&expiresAt,
			&entry.SizeBytes,
		)
		if err != nil {
			continue
		}

		entry.CreatedAt = time.Unix(0, createdAt)
		entry.ExpiresAt = time.Unix(0, expiresAt)
		json.Unmarshal([]byte(responseJSON), &entry.Response)

		entries = append(entries, &entry)
	}

	return entries, rows.Err()
}

// Stats returns store statistics
func (rs *ResponseStore) Stats() map[string]interface{} {
	rs.mu.RLock()
	defer rs.mu.RUnlock()

	return map[string]interface{}{
		"entries":      rs.currentEntries,
		"max_entries":  rs.maxEntries,
		"bytes":        rs.currentBytes,
		"max_bytes":    rs.maxBytes,
		"ttl_seconds":  rs.ttl.Seconds(),
	}
}

// cleanupLoop periodically removes expired entries
func (rs *ResponseStore) cleanupLoop() {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	for range ticker.C {
		ctx := context.Background()
		rs.cleanup(ctx)
	}
}

func (rs *ResponseStore) cleanup(ctx context.Context) {
	// Delete expired entries
	now := time.Now().UnixNano()
	result, err := rs.db.ExecContext(ctx, "DELETE FROM responses WHERE expires_at <= ?", now)
	if err != nil {
		rs.logger.Error("Failed to cleanup expired responses", zap.Error(err))
		return
	}

	deleted, _ := result.RowsAffected()
	if deleted > 0 {
		// Recalculate stats
		rs.loadStats()
		rs.logger.Info("Cleaned up expired responses", zap.Int64("deleted", deleted))
	}
}

// Close closes the response store
func (rs *ResponseStore) Close() error {
	return rs.db.Close()
}