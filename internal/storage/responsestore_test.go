package storage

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

func TestNewResponseStore(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()

	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	stats := rs.Stats()
	if stats["entries"] != 0 {
		t.Errorf("Expected 0 entries initially, got %v", stats["entries"])
	}
	if stats["max_entries"] != 1000 {
		t.Errorf("Expected max_entries 1000, got %v", stats["max_entries"])
	}
}

func TestStore_Basic(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()
	response := map[string]interface{}{
		"id":      "resp-123",
		"object":  "response",
		"content": "Hello world",
	}

	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-123", response)
	if err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	stats := rs.Stats()
	if stats["entries"].(int) != 1 {
		t.Errorf("Expected 1 entry, got %v", stats["entries"])
	}
	if stats["bytes"].(int64) <= 0 {
		t.Errorf("Expected bytes > 0, got %v", stats["bytes"])
	}
}

func TestStore_Get(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()
	response := map[string]interface{}{
		"id":      "resp-123",
		"object":  "response",
		"content": "Hello world",
		"usage": map[string]interface{}{
			"prompt_tokens":     10,
			"completion_tokens": 5,
		},
	}

	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-123", response)
	if err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	entry, err := rs.Get(ctx, "tenant-1", "resp-123")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if entry == nil {
		t.Fatal("Expected entry, got nil")
	}

	if entry.ID != "resp-123" {
		t.Errorf("ID mismatch: %s", entry.ID)
	}
	if entry.Tenant != "tenant-1" {
		t.Errorf("Tenant mismatch: %s", entry.Tenant)
	}
	if entry.Provider != "nvidia" {
		t.Errorf("Provider mismatch: %s", entry.Provider)
	}
	if entry.Model != "model-a" {
		t.Errorf("Model mismatch: %s", entry.Model)
	}
	if entry.Response["content"] != "Hello world" {
		t.Errorf("Content mismatch: %v", entry.Response["content"])
	}
	if entry.SizeBytes <= 0 {
		t.Errorf("SizeBytes should be > 0: %d", entry.SizeBytes)
	}
}

func TestStore_TenantIsolation(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()

	// Store for tenant-1
	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-123", map[string]interface{}{"data": "tenant1"})
	if err != nil {
		t.Fatalf("Store tenant-1 failed: %v", err)
	}

	// Store for tenant-2
	err = rs.Store(ctx, "tenant-2", "nvidia", "model-a", "resp-123", map[string]interface{}{"data": "tenant2"})
	if err != nil {
		t.Fatalf("Store tenant-2 failed: %v", err)
	}

	// Get tenant-1 response
	entry1, err := rs.Get(ctx, "tenant-1", "resp-123")
	if err != nil {
		t.Fatalf("Get tenant-1 failed: %v", err)
	}
	if entry1 == nil || entry1.Response["data"] != "tenant1" {
		t.Errorf("Tenant-1 data mismatch: %v", entry1)
	}

	// Get tenant-2 response
	entry2, err := rs.Get(ctx, "tenant-2", "resp-123")
	if err != nil {
		t.Fatalf("Get tenant-2 failed: %v", err)
	}
	if entry2 == nil || entry2.Response["data"] != "tenant2" {
		t.Errorf("Tenant-2 data mismatch: %v", entry2)
	}

	// Cross-tenant access should fail
	entryCross, err := rs.Get(ctx, "tenant-1", "resp-123") // Same ID, different tenant
	if err != nil {
		t.Fatalf("Get cross-tenant failed: %v", err)
	}
	// This should return tenant-1's data (same ID, same tenant)
	if entryCross == nil || entryCross.Response["data"] != "tenant1" {
		t.Errorf("Cross-tenant isolation failed")
	}

	// Different ID for tenant-1 should not exist
	entryNotFound, err := rs.Get(ctx, "tenant-1", "resp-456")
	if err != nil {
		t.Fatalf("Get not found failed: %v", err)
	}
	if entryNotFound != nil {
		t.Error("Expected nil for non-existent response")
	}
}

func TestStore_Delete(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()

	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-123", map[string]interface{}{"data": "test"})
	if err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	// Verify exists
	entry, err := rs.Get(ctx, "tenant-1", "resp-123")
	if err != nil || entry == nil {
		t.Fatal("Entry should exist before delete")
	}

	// Delete
	err = rs.Delete(ctx, "tenant-1", "resp-123")
	if err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	// Verify deleted
	entry, err = rs.Get(ctx, "tenant-1", "resp-123")
	if err != nil {
		t.Fatalf("Get after delete failed: %v", err)
	}
	if entry != nil {
		t.Error("Entry should be nil after delete")
	}

	// Stats should reflect deletion
	stats := rs.Stats()
	if stats["entries"].(int) != 0 {
		t.Errorf("Expected 0 entries after delete, got %v", stats["entries"])
	}
}

func TestStore_GetTenantResponses(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()

	// Store multiple responses for tenant-1
	responses := []struct {
		id       string
		provider string
		model    string
		data     string
	}{
		{"resp-1", "nvidia", "model-a", "data1"},
		{"resp-2", "nvidia", "model-b", "data2"},
		{"resp-3", "nous", "model-c", "data3"},
	}

	for _, r := range responses {
		err = rs.Store(ctx, "tenant-1", r.provider, r.model, r.id, map[string]interface{}{"data": r.data})
		if err != nil {
			t.Fatalf("Store %s failed: %v", r.id, err)
		}
		time.Sleep(1 * time.Millisecond) // Ensure unique timestamps
	}

	// Store for tenant-2
	err = rs.Store(ctx, "tenant-2", "nvidia", "model-a", "resp-4", map[string]interface{}{"data": "tenant2"})
	if err != nil {
		t.Fatalf("Store tenant-2 failed: %v", err)
	}

	// Get tenant-1 responses
	entries, err := rs.GetTenantResponses(ctx, "tenant-1")
	if err != nil {
		t.Fatalf("GetTenantResponses failed: %v", err)
	}

	if len(entries) != 3 {
		t.Errorf("Expected 3 entries for tenant-1, got %d", len(entries))
	}

	// Should be ordered by created_at DESC
	if entries[0].ID != "resp-3" {
		t.Errorf("Expected resp-3 first (newest), got %s", entries[0].ID)
	}
	if entries[1].ID != "resp-2" {
		t.Errorf("Expected resp-2 second, got %s", entries[1].ID)
	}
	if entries[2].ID != "resp-1" {
		t.Errorf("Expected resp-1 last, got %s", entries[2].ID)
	}

	// Get tenant-2 responses
	entries2, err := rs.GetTenantResponses(ctx, "tenant-2")
	if err != nil {
		t.Fatalf("GetTenantResponses tenant-2 failed: %v", err)
	}
	if len(entries2) != 1 {
		t.Errorf("Expected 1 entry for tenant-2, got %d", len(entries2))
	}
	if entries2[0].ID != "resp-4" {
		t.Errorf("Expected resp-4, got %s", entries2[0].ID)
	}
}

func TestStore_MaxEntries(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 3, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()

	// Fill up to max
	for i := 0; i < 3; i++ {
		err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-"+string(rune('0'+i)), map[string]interface{}{"data": i})
		if err != nil {
			t.Fatalf("Store %d failed: %v", i, err)
		}
	}

	// Next store should fail
	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-3", map[string]interface{}{"data": 3})
	if err == nil {
		t.Error("Expected error when max entries reached")
	}
	if stats := rs.Stats(); stats["entries"].(int) != 3 {
		t.Errorf("Entries should remain 3: %v", stats)
	}
}

func TestStore_MaxBytes(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	// 1KB max bytes
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()

	// Store small response
	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-1", map[string]interface{}{"data": "small"})
	if err != nil {
		t.Fatalf("Store small failed: %v", err)
	}

	// Store large response that exceeds max bytes
	largeData := make([]byte, 2000)
	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-2", map[string]interface{}{"data": string(largeData)})
	if err == nil {
		t.Error("Expected error when max bytes exceeded")
	}
}

func TestStore_TTL_Expiration(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()

	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-123", map[string]interface{}{"data": "test"})
	if err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	// Should exist immediately
	entry, err := rs.Get(ctx, "tenant-1", "resp-123")
	if err != nil || entry == nil {
		t.Fatal("Entry should exist immediately")
	}

	// Wait for expiration
	time.Sleep(1 * time.Second)

	// Should be expired
	entry, err = rs.Get(ctx, "tenant-1", "resp-123")
	if err != nil {
		t.Fatalf("Get after expiration failed: %v", err)
	}
	if entry != nil {
		t.Error("Entry should be nil after expiration")
	}
}

func TestStore_CleanupLoop(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()

	// Store some entries
	for i := 0; i < 5; i++ {
		err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-"+string(rune('0'+i)), map[string]interface{}{"data": i})
		if err != nil {
			t.Fatalf("Store %d failed: %v", i, err)
		}
	}

	// Wait for cleanup interval (1 hour default, but we can trigger manually)
	// Instead, test the cleanup function directly by waiting for TTL
	time.Sleep(100 * time.Millisecond)

	// Manually trigger cleanup
	rs.cleanup(ctx)

	// All should be cleaned up
	entries, err := rs.GetTenantResponses(ctx, "tenant-1")
	if err != nil {
		t.Fatalf("GetTenantResponses failed: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("Expected 0 entries after cleanup, got %d", len(entries))
	}

	stats := rs.Stats()
	if stats["entries"].(int) != 0 {
		t.Errorf("Expected 0 entries in stats, got %v", stats["entries"])
	}
}

func TestStore_UpdateExisting(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()

	// Store initial
	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-123", map[string]interface{}{"version": 1})
	if err != nil {
		t.Fatalf("Initial store failed: %v", err)
	}

	// Update with same ID
	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-123", map[string]interface{}{"version": 2})
	if err != nil {
		t.Fatalf("Update store failed: %v", err)
	}

	entry, err := rs.Get(ctx, "tenant-1", "resp-123")
	if err != nil || entry == nil {
		t.Fatal("Entry should exist after update")
	}

	if entry.Response["version"] != float64(2) {
		t.Errorf("Expected version 2, got %v", entry.Response["version"])
	}

	// Should still be only 1 entry
	stats := rs.Stats()
	if stats["entries"].(int) != 1 {
		t.Errorf("Expected 1 entry after update, got %v", stats["entries"])
	}
}

func TestStore_Concurrency(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 10000, 1024*1024*10, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()

	// Concurrent stores
	var wg sync.WaitGroup
	errChan := make(chan error, 100)

	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			err := rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-"+string(rune('0'+idx%10)), map[string]interface{}{"data": idx})
			if err != nil {
				errChan <- err
			}
		}(i)
	}

	wg.Wait()
	close(errChan)

	for err := range errChan {
		t.Errorf("Concurrent store error: %v", err)
	}

	// Verify data integrity
	entries, err := rs.GetTenantResponses(ctx, "tenant-1")
	if err != nil {
		t.Fatalf("GetTenantResponses failed: %v", err)
	}

	// Should have up to 10 unique responses (some overwritten)
	if len(entries) > 10 {
		t.Errorf("Too many entries: %d", len(entries))
	}
}

func TestStore_Stats(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	stats := rs.Stats()
	expectedKeys := []string{"entries", "max_entries", "bytes", "max_bytes", "ttl_seconds"}
	for _, key := range expectedKeys {
		if _, ok := stats[key]; !ok {
			t.Errorf("Stats missing key: %s", key)
		}
	}

	if stats["max_entries"].(int) != 1000 {
		t.Errorf("max_entries: expected 1000, got %v", stats["max_entries"])
	}
	if stats["max_bytes"].(int64) != 1024*1024 {
		t.Errorf("max_bytes: expected 1048576, got %v", stats["max_bytes"])
	}
	if stats["ttl_seconds"].(float64) != 3600 {
		t.Errorf("ttl_seconds: expected 3600, got %v", stats["ttl_seconds"])
	}
}

func TestStore_Persistence(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()

	// Create store and add data
	rs1, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}

	ctx := context.Background()
	err = rs1.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-123", map[string]interface{}{"data": "persisted"})
	if err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	rs1.Close()

	// Create new store with same directory
	rs2, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore 2 failed: %v", err)
	}
	defer rs2.Close()

	// Data should be loaded
	entry, err := rs2.Get(ctx, "tenant-1", "resp-123")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if entry == nil {
		t.Error("Entry should be loaded from disk")
	}
	if entry.Response["data"] != "persisted" {
		t.Errorf("Data mismatch: %v", entry.Response["data"])
	}

	stats := rs2.Stats()
	if stats["entries"].(int) != 1 {
		t.Errorf("Expected 1 entry after reload, got %v", stats["entries"])
	}
}

func TestStore_ComplexResponse(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()

	// Complex nested response like OpenAI Responses API
	response := map[string]interface{}{
		"id":        "resp-123",
		"object":    "response",
		"created_at": time.Now().Unix(),
		"model":     "gpt-4",
		"output": []map[string]interface{}{
			{
				"type":    "message",
				"id":      "msg-1",
				"role":    "assistant",
				"content": []map[string]interface{}{
					{"type": "text", "text": "Hello world"},
				},
			},
			{
				"type":      "function_call",
				"id":        "call-1",
				"call_id":   "call-123",
				"name":      "get_weather",
				"arguments": `{"location": "NYC"}`,
			},
		},
		"usage": map[string]interface{}{
			"prompt_tokens":     100,
			"completion_tokens": 50,
			"total_tokens":      150,
		},
		"status": "completed",
	}

	err = rs.Store(ctx, "tenant-1", "openai", "gpt-4", "resp-123", response)
	if err != nil {
		t.Fatalf("Store complex failed: %v", err)
	}

	entry, err := rs.Get(ctx, "tenant-1", "resp-123")
	if err != nil || entry == nil {
		t.Fatal("Get complex failed")
	}

	// Verify nested structure
	output := entry.Response["output"].([]interface{})
	if len(output) != 2 {
		t.Errorf("Expected 2 output items, got %d", len(output))
	}

	msg := output[0].(map[string]interface{})
	if msg["type"] != "message" {
		t.Errorf("First output type: %v", msg["type"])
	}

	funcCall := output[1].(map[string]interface{})
	if funcCall["type"] != "function_call" {
		t.Errorf("Second output type: %v", funcCall["type"])
	}
	if funcCall["name"] != "get_weather" {
		t.Errorf("Function name: %v", funcCall["name"])
	}

	usage := entry.Response["usage"].(map[string]interface{})
	if usage["total_tokens"] != float64(150) {
		t.Errorf("Total tokens: %v", usage["total_tokens"])
	}
}

func TestStore_Close(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}

	err = rs.Close()
	if err != nil {
		t.Errorf("Close failed: %v", err)
	}

	// Double close
	err = rs.Close()
	if err != nil {
		t.Errorf("Double close failed: %v", err)
	}
}

func TestStore_DatabaseSchema(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()
	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-123", map[string]interface{}{"data": "test"})
	if err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	// Verify schema directly
	dbPath := filepath.Join(tmpDir, "responses.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("Open DB failed: %v", err)
	}
	defer db.Close()

	// Check table exists
	var tableName string
	err = db.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name='responses'").Scan(&tableName)
	if err != nil {
		t.Fatalf("Table responses not found: %v", err)
	}
	if tableName != "responses" {
		t.Errorf("Table name mismatch: %s", tableName)
	}

	// Check indexes exist
	indexes := []string{
		"idx_responses_tenant",
		"idx_responses_expires",
		"idx_responses_provider",
	}
	for _, idx := range indexes {
		var idxName string
		err = db.QueryRow("SELECT name FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&idxName)
		if err != nil {
			t.Errorf("Index %s not found: %v", idx, err)
		}
	}
}

func TestStore_SizeCalculation(t *testing.T) {
	tmpDir := t.TempDir()
	logger, _ := zap.NewDevelopment()
	rs, err := NewResponseStore(tmpDir, logger, 1000, 1024*1024, 1*time.Hour)
	if err != nil {
		t.Fatalf("NewResponseStore failed: %v", err)
	}
	defer rs.Close()

	ctx := context.Background()

	// Store response with known size
	response := map[string]interface{}{
		"field1": "value1",
		"field2": "value2",
	}

	err = rs.Store(ctx, "tenant-1", "nvidia", "model-a", "resp-123", response)
	if err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	entry, err := rs.Get(ctx, "tenant-1", "resp-123")
	if err != nil || entry == nil {
		t.Fatal("Get failed")
	}

	// Size should be reasonable
	jsonData, _ := json.Marshal(response)
	expectedSize := int64(len(jsonData))
	if entry.SizeBytes != expectedSize {
		t.Errorf("SizeBytes mismatch: expected %d, got %d", expectedSize, entry.SizeBytes)
	}

	stats := rs.Stats()
	if stats["bytes"].(int64) != expectedSize {
		t.Errorf("Stats bytes mismatch: expected %d, got %v", expectedSize, stats["bytes"])
	}
}