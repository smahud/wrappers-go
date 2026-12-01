package registry

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"go.uber.org/zap"
)

func TestNewRegistry(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()

	r := New(tmpDir, logger)
	defer r.Close()

	// Should have initialized schema
	ctx := context.Background()
	err := r.LoadModels(ctx)
	if err != nil {
		t.Errorf("LoadModels failed: %v", err)
	}
}

func TestAddOrUpdateModel(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	r := New(tmpDir, logger)
	defer r.Close()

	ctx := context.Background()

	model := &Model{
		Provider:     "nvidia",
		UpstreamID:   "nemotron-3-ultra",
		DisplayName:  "Nemotron 3 Ultra",
		Description:  "NVIDIA's flagship model",
		Capabilities: []string{"chat", "completion"},
		Protocols:    []string{"chat", "responses"},
		Qualified:    true,
		Metadata: map[string]interface{}{
			"version": "1.0",
		},
	}

	err := r.AddOrUpdateModel(ctx, model)
	if err != nil {
		t.Fatalf("AddOrUpdateModel failed: %v", err)
	}

	// Canonical ID should be set
	if model.CanonicalID == "" {
		t.Error("CanonicalID should be set")
	}
	expectedCanonical := "wrapper-nvidia/nemotron-3-ultra"
	if model.CanonicalID != expectedCanonical {
		t.Errorf("CanonicalID: expected %s, got %s", expectedCanonical, model.CanonicalID)
	}

	// Should be retrievable
	retrieved := r.GetModel(ctx, "nvidia", "nemotron-3-ultra")
	if retrieved == nil {
		t.Error("Model should be retrievable by provider/upstream")
	}
	if retrieved.CanonicalID != expectedCanonical {
		t.Errorf("Retrieved CanonicalID mismatch: %s", retrieved.CanonicalID)
	}
	if retrieved.DisplayName != "Nemotron 3 Ultra" {
		t.Errorf("DisplayName mismatch: %s", retrieved.DisplayName)
	}
	if retrieved.Description != "NVIDIA's flagship model" {
		t.Errorf("Description mismatch: %s", retrieved.Description)
	}
	if len(retrieved.Capabilities) != 2 {
		t.Errorf("Capabilities count mismatch: %d", len(retrieved.Capabilities))
	}
	if len(retrieved.Protocols) != 2 {
		t.Errorf("Protocols count mismatch: %d", len(retrieved.Protocols))
	}
	if !retrieved.Qualified {
		t.Error("Qualified should be true")
	}
	if retrieved.Metadata["version"] != "1.0" {
		t.Errorf("Metadata not preserved: %v", retrieved.Metadata)
	}
}

func TestAddOrUpdateModel_Update(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	r := New(tmpDir, logger)
	defer r.Close()

	ctx := context.Background()

	// Add initial
	model := &Model{
		Provider:    "nvidia",
		UpstreamID:  "test-model",
		DisplayName: "Original Name",
	}
	err := r.AddOrUpdateModel(ctx, model)
	if err != nil {
		t.Fatalf("Initial add failed: %v", err)
	}

	originalCreated := model.CreatedAt
	originalCanonical := model.CanonicalID

	// Update
	time.Sleep(10 * time.Millisecond)
	model.DisplayName = "Updated Name"
	model.Description = "New description"
	err = r.AddOrUpdateModel(ctx, model)
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}

	// Canonical ID should be same
	if model.CanonicalID != originalCanonical {
		t.Errorf("CanonicalID changed on update: %s -> %s", originalCanonical, model.CanonicalID)
	}

	// CreatedAt should be preserved
	if !model.CreatedAt.Equal(originalCreated) {
		t.Error("CreatedAt should not change on update")
	}

	// UpdatedAt should be newer
	if model.UpdatedAt.Before(originalCreated) {
		t.Error("UpdatedAt should be after CreatedAt")
	}

	// Verify in DB
	retrieved := r.GetModel(ctx, "nvidia", "test-model")
	if retrieved.DisplayName != "Updated Name" {
		t.Errorf("DisplayName not updated: %s", retrieved.DisplayName)
	}
	if retrieved.Description != "New description" {
		t.Errorf("Description not updated: %s", retrieved.Description)
	}
}

func TestRemoveModel(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	r := New(tmpDir, logger)
	defer r.Close()

	ctx := context.Background()

	model := &Model{
		Provider:   "nvidia",
		UpstreamID: "test-model",
	}
	err := r.AddOrUpdateModel(ctx, model)
	if err != nil {
		t.Fatalf("Add failed: %v", err)
	}

	// Remove
	err = r.RemoveModel(ctx, model.CanonicalID)
	if err != nil {
		t.Fatalf("RemoveModel failed: %v", err)
	}

	// Should not be retrievable
	retrieved := r.GetModel(ctx, "nvidia", "test-model")
	if retrieved != nil {
		t.Error("Model should be removed")
	}

	// Cache should be cleared
	retrieved = r.GetModelByCanonicalID(ctx, model.CanonicalID)
	if retrieved != nil {
		t.Error("Model should be removed from cache")
	}
}

func TestListModels(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	r := New(tmpDir, logger)
	defer r.Close()

	ctx := context.Background()

	// Add multiple models
	models := []*Model{
		{Provider: "nvidia", UpstreamID: "model-a", DisplayName: "Model A"},
		{Provider: "nvidia", UpstreamID: "model-b", DisplayName: "Model B"},
		{Provider: "nous", UpstreamID: "model-c", DisplayName: "Model C"},
	}

	for _, m := range models {
		err := r.AddOrUpdateModel(ctx, m)
		if err != nil {
			t.Fatalf("Add failed: %v", err)
		}
	}

	list := r.ListModels(ctx)
	if len(list) != 3 {
		t.Errorf("Expected 3 models, got %d", len(list))
	}

	// Verify all present
	found := make(map[string]bool)
	for _, m := range list {
		found[m.CanonicalID] = true
	}
	for _, m := range models {
		if !found[m.CanonicalID] {
			t.Errorf("Model %s not found in list", m.CanonicalID)
		}
	}
}

func TestLoadModels(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()

	// Create registry and add models
	r1 := New(tmpDir, logger)
	ctx := context.Background()

	models := []*Model{
		{Provider: "nvidia", UpstreamID: "model-a", DisplayName: "Model A"},
		{Provider: "nvidia", UpstreamID: "model-b", DisplayName: "Model B"},
		{Provider: "nous", UpstreamID: "model-c", DisplayName: "Model C"},
	}

	for _, m := range models {
		err := r1.AddOrUpdateModel(ctx, m)
		if err != nil {
			t.Fatalf("Add failed: %v", err)
		}
	}

	r1.Close()

	// Create new registry with same data dir
	r2 := New(tmpDir, logger)
	defer r2.Close()

	err := r2.LoadModels(ctx)
	if err != nil {
		t.Fatalf("LoadModels failed: %v", err)
	}

	list := r2.ListModels(ctx)
	if len(list) != 3 {
		t.Errorf("Expected 3 models after load, got %d", len(list))
	}
}

func TestRecordOutcome(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	r := New(tmpDir, logger)
	defer r.Close()

	ctx := context.Background()

	err := r.RecordOutcome(ctx, "nvidia", "model-a", "cred-hash", "success", 100, 50, 30, "")
	if err != nil {
		t.Fatalf("RecordOutcome failed: %v", err)
	}

	err = r.RecordOutcome(ctx, "nvidia", "model-a", "cred-hash", "error", 200, 0, 0, "rate limited")
	if err != nil {
		t.Fatalf("RecordOutcome error failed: %v", err)
	}

	// Verify in DB
	dbPath := filepath.Join(tmpDir, "registry.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("Failed to open DB: %v", err)
	}
	defer db.Close()

	var count int
	err = db.QueryRow("SELECT COUNT(*) FROM model_outcomes WHERE provider = ?", "nvidia").Scan(&count)
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if count != 2 {
		t.Errorf("Expected 2 outcomes, got %d", count)
	}
}

func TestCleanupOldOutcomes(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	r := New(tmpDir, logger)
	defer r.Close()

	ctx := context.Background()

	// Add old outcome (manually insert with old timestamp)
	dbPath := filepath.Join(tmpDir, "registry.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("Failed to open DB: %v", err)
	}
	defer db.Close()

	oldTime := time.Now().Add(-48 * time.Hour).Unix()
	_, err = db.Exec(`
		INSERT INTO model_outcomes (provider, model, credential_hash, outcome, latency_ms, tokens_in, tokens_out, error, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, "nvidia", "model-a", "cred-hash", "success", 100, 50, 30, "", oldTime)
	if err != nil {
		t.Fatalf("Insert old outcome failed: %v", err)
	}

	// Add recent outcome
	err = r.RecordOutcome(ctx, "nvidia", "model-b", "cred-hash", "success", 100, 50, 30, "")
	if err != nil {
		t.Fatalf("RecordOutcome failed: %v", err)
	}

	// Cleanup with 24h retention
	err = r.CleanupOldOutcomes(ctx, 24*time.Hour)
	if err != nil {
		t.Fatalf("CleanupOldOutcomes failed: %v", err)
	}

	// Old outcome should be gone, recent should remain
	var count int
	err = db.QueryRow("SELECT COUNT(*) FROM model_outcomes").Scan(&count)
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if count != 1 {
		t.Errorf("Expected 1 outcome after cleanup, got %d", count)
	}
}

func TestTenantIsolation_CredentialHash(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	r := New(tmpDir, logger)
	defer r.Close()

	ctx := context.Background()

	// Add model with credential hash
	model := &Model{
		Provider:       "nvidia",
		UpstreamID:     "model-a",
		CredentialHash: "cred-hash-1",
		Qualified:      true,
	}
	err := r.AddOrUpdateModel(ctx, model)
	if err != nil {
		t.Fatalf("Add failed: %v", err)
	}

	// Add same model with different credential hash
	model2 := &Model{
		Provider:       "nvidia",
		UpstreamID:     "model-a",
		CredentialHash: "cred-hash-2",
		Qualified:      false,
	}
	err = r.AddOrUpdateModel(ctx, model2)
	if err != nil {
		t.Fatalf("Add second failed: %v", err)
	}

	// They should have different canonical IDs due to credential hash
	if model.CanonicalID == model2.CanonicalID {
		t.Error("Models with different credential hashes should have different canonical IDs")
	}

	// Verify both retrievable
	r1 := r.GetModelByCanonicalID(ctx, model.CanonicalID)
	r2 := r.GetModelByCanonicalID(ctx, model2.CanonicalID)

	if r1 == nil || r2 == nil {
		t.Error("Both models should be retrievable")
	}
	if r1.Qualified == r2.Qualified {
		t.Error("Qualified status should differ")
	}
}

func TestTenantIsolation_Outcomes(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	r := New(tmpDir, logger)
	defer r.Close()

	ctx := context.Background()

	// Record outcomes for different credentials
	r.RecordOutcome(ctx, "nvidia", "model-a", "cred-1", "success", 100, 50, 30, "")
	r.RecordOutcome(ctx, "nvidia", "model-a", "cred-2", "error", 200, 0, 0, "rate limited")

	dbPath := filepath.Join(tmpDir, "registry.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("Failed to open DB: %v", err)
	}
	defer db.Close()

	// Query by credential
	var count1, count2 int
	err = db.QueryRow("SELECT COUNT(*) FROM model_outcomes WHERE credential_hash = ?", "cred-1").Scan(&count1)
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	err = db.QueryRow("SELECT COUNT(*) FROM model_outcomes WHERE credential_hash = ?", "cred-2").Scan(&count2)
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}

	if count1 != 1 || count2 != 1 {
		t.Errorf("Credential isolation failed: cred-1=%d, cred-2=%d", count1, count2)
	}
}

func TestMigrateFromPython(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()

	// Create Python-style database
	pyDBPath := filepath.Join(tmpDir, "python_registry.db")
	pyDB, err := sql.Open("sqlite3", pyDBPath)
	if err != nil {
		t.Fatalf("Failed to create Python DB: %v", err)
	}
	defer pyDB.Close()

	// Python schema (similar but may have differences)
	_, err = pyDB.Exec(`
		CREATE TABLE models (
			model_id TEXT PRIMARY KEY,
			provider TEXT NOT NULL,
			upstream_id TEXT NOT NULL,
			display_name TEXT,
			description TEXT,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			metadata TEXT,
			capabilities TEXT,
			protocols TEXT,
			qualified INTEGER DEFAULT 0
		)
	`)
	if err != nil {
		t.Fatalf("Python schema failed: %v", err)
	}

	// Insert test data
	now := time.Now().Unix()
	_, err = pyDB.Exec(
		"INSERT INTO models (model_id, provider, upstream_id, display_name, description, created_at, updated_at, metadata, capabilities, protocols, qualified) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		"wrapper-nvidia/nemotron-3-ultra", "nvidia", "nemotron-3-ultra", "Nemotron 3 Ultra", "NVIDIA's flagship", now, now, `{"version": "1.0"}`, `["chat"]`, `["chat"]`, 1)
	if err != nil {
		t.Fatalf("Python insert failed: %v", err)
	}

	// Now migrate
	r := New(tmpDir, logger)
	defer r.Close()

	ctx := context.Background()
	err = r.MigrateFromPython(ctx, pyDBPath)
	if err != nil {
		t.Fatalf("MigrateFromPython failed: %v", err)
	}

	// Verify migrated
	model := r.GetModel(ctx, "nvidia", "nemotron-3-ultra")
	if model == nil {
		t.Error("Model should be migrated")
	}
	if model.DisplayName != "Nemotron 3 Ultra" {
		t.Errorf("DisplayName not migrated: %s", model.DisplayName)
	}
	if !model.Qualified {
		t.Error("Qualified not migrated")
	}

	var caps []string
	json.Unmarshal([]byte(model.Capabilities[0]), &caps) // This won't work, capabilities is already unmarshaled
	if len(model.Capabilities) == 0 {
		t.Error("Capabilities not migrated")
	}
}

func TestMigrateFromPython_MissingColumns(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()

	// Create Python-style database with minimal columns
	pyDBPath := filepath.Join(tmpDir, "python_registry.db")
	pyDB, err := sql.Open("sqlite3", pyDBPath)
	if err != nil {
		t.Fatalf("Failed to create Python DB: %v", err)
	}
	defer pyDB.Close()

	// Minimal schema
	_, err = pyDB.Exec(`
		CREATE TABLE models (
			model_id TEXT PRIMARY KEY,
			provider TEXT NOT NULL,
			upstream_id TEXT NOT NULL
		)
	`)
	if err != nil {
		t.Fatalf("Python schema failed: %v", err)
	}

	_, err = pyDB.Exec(`
		INSERT INTO models (model_id, provider, upstream_id)
		VALUES (?, ?, ?)
	`, "wrapper-nvidia/test-model", "nvidia", "test-model")
	if err != nil {
		t.Fatalf("Python insert failed: %v", err)
	}

	// Migrate
	r := New(tmpDir, logger)
	defer r.Close()

	ctx := context.Background()
	err = r.MigrateFromPython(ctx, pyDBPath)
	if err != nil {
		t.Fatalf("MigrateFromPython failed: %v", err)
	}

	model := r.GetModel(ctx, "nvidia", "test-model")
	if model == nil {
		t.Error("Model should be migrated even with minimal columns")
	}
}

func TestRegistry_Concurrency(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	r := New(tmpDir, logger)
	defer r.Close()

	ctx := context.Background()

	// Pre-populate
	for i := 0; i < 10; i++ {
		m := &Model{Provider: "nvidia", UpstreamID: "model-" + string(rune('a'+i))}
		r.AddOrUpdateModel(ctx, m)
	}

	// Concurrent reads
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.ListModels(ctx)
			r.GetModel(ctx, "nvidia", "model-a")
		}()
	}

	wg.Wait()

	// Concurrent writes
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			m := &Model{Provider: "nvidia", UpstreamID: "concurrent-" + string(rune('0'+idx))}
			r.AddOrUpdateModel(ctx, m)
		}(i)
	}

	wg.Wait()

	list := r.ListModels(ctx)
	if len(list) < 20 {
		t.Errorf("Expected at least 20 models after concurrent writes, got %d", len(list))
	}
}

func TestModel_JSONSerialization(t *testing.T) {
	model := &Model{
		CanonicalID:  "test-id",
		Provider:     "nvidia",
		UpstreamID:   "test-model",
		DisplayName:  "Test Model",
		Capabilities: []string{"chat", "completion"},
		Protocols:    []string{"chat", "responses"},
		Qualified:    true,
		Metadata: map[string]interface{}{
			"version": 1,
			"tags":    []string{"test", "nvidia"},
		},
	}

	// Marshal
	data, err := json.Marshal(model)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}

	// Unmarshal
	var model2 Model
	err = json.Unmarshal(data, &model2)
	if err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}

	if model2.CanonicalID != model.CanonicalID {
		t.Errorf("CanonicalID mismatch: %s vs %s", model2.CanonicalID, model.CanonicalID)
	}
	if model2.Provider != model.Provider {
		t.Errorf("Provider mismatch: %s vs %s", model2.Provider, model.Provider)
	}
	if len(model2.Capabilities) != len(model.Capabilities) {
		t.Errorf("Capabilities length mismatch: %d vs %d", len(model2.Capabilities), len(model.Capabilities))
	}
	if len(model2.Protocols) != len(model.Protocols) {
		t.Errorf("Protocols length mismatch: %d vs %d", len(model2.Protocols), len(model.Protocols))
	}
	if model2.Qualified != model.Qualified {
		t.Errorf("Qualified mismatch: %v vs %v", model2.Qualified, model.Qualified)
	}
}

func TestRegistry_Close(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	r := New(tmpDir, logger)

	// Close should not error
	err := r.Close()
	if err != nil {
		t.Errorf("Close failed: %v", err)
	}

	// Double close should not error
	err = r.Close()
	if err != nil {
		t.Errorf("Double close failed: %v", err)
	}
}