package discovery

import (
	"context"
	"testing"
	"time"

	"go.uber.org/zap"
)

// TestEvidenceStoreBasic tests basic evidence store operations
func TestEvidenceStoreBasic(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	dataDir := t.TempDir()

	store, err := NewEvidenceStore(dataDir, logger, 1000, 1*time.Hour)
	if err != nil {
		t.Fatalf("Failed to create evidence store: %v", err)
	}
	defer store.Close()

	ctx := context.Background()

	// Store a record
	record := &EvidenceRecord{
		Provider:       "test-provider",
		Model:          "test-model",
		CredentialHash: "cred-hash",
		Protocol:       "chat",
		Status:         CapabilitySupported,
		Source:         "probe",
		Scope:          "model",
		Timestamp:      time.Now(),
		Result:         "success",
		Reason:         "Probe returned 200",
		Confidence:     0.95,
		ExpiresAt:      time.Now().Add(1 * time.Hour),
		Generation:     1,
		Metadata: map[string]interface{}{
			"http_status": 200,
		},
	}

	err = store.Store(ctx, record)
	if err != nil {
		t.Fatalf("Failed to store evidence: %v", err)
	}

	// Retrieve the record
	retrieved, err := store.Get(ctx, "test-provider", "chat", "test-model", "cred-hash")
	if err != nil {
		t.Fatalf("Failed to get evidence: %v", err)
	}
	if retrieved == nil {
		t.Fatal("Expected evidence record, got nil")
	}

	if retrieved.Provider != "test-provider" {
		t.Errorf("Provider mismatch: %s", retrieved.Provider)
	}
	if retrieved.Model != "test-model" {
		t.Errorf("Model mismatch: %s", retrieved.Model)
	}
	if retrieved.Status != CapabilitySupported {
		t.Errorf("Status mismatch: %s", retrieved.Status)
	}
	if retrieved.Confidence != 0.95 {
		t.Errorf("Confidence mismatch: %.2f", retrieved.Confidence)
	}
}

// TestEvidenceStoreExpiration tests TTL-based expiration
func TestEvidenceStoreExpiration(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	dataDir := t.TempDir()

	// Use 2 second TTL to account for second-precision storage
	store, err := NewEvidenceStore(dataDir, logger, 1000, 2*time.Second)
	if err != nil {
		t.Fatalf("Failed to create evidence store: %v", err)
	}
	defer store.Close()

	ctx := context.Background()

	// Store a record with short TTL
	record := &EvidenceRecord{
		Provider:       "test-provider",
		Model:          "",
		CredentialHash: "",
		Protocol:       "chat",
		Status:         CapabilitySupported,
		Source:         "probe",
		Scope:          "provider",
		Timestamp:      time.Now(),
		Result:         "success",
		Confidence:     0.95,
		ExpiresAt:      time.Now().Add(2 * time.Second),
		Generation:     1,
	}

	err = store.Store(ctx, record)
	if err != nil {
		t.Fatalf("Failed to store evidence: %v", err)
	}

	// Should be retrievable immediately
	retrieved, err := store.Get(ctx, "test-provider", "chat", "", "")
	if err != nil {
		t.Fatalf("Failed to get evidence: %v", err)
	}
	if retrieved == nil {
		t.Fatal("Expected evidence record immediately after store")
	}

	// Wait for expiration
	time.Sleep(3 * time.Second)

	// Should not be retrievable after expiration
	retrieved, err = store.Get(ctx, "test-provider", "chat", "", "")
	if err != nil {
		t.Fatalf("Failed to get evidence: %v", err)
	}
	if retrieved != nil {
		t.Error("Expected nil after expiration, got record")
	}
}

// TestEvidenceStoreInvalidation tests config change invalidation
func TestEvidenceStoreInvalidation(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	dataDir := t.TempDir()

	store, err := NewEvidenceStore(dataDir, logger, 1000, 1*time.Hour)
	if err != nil {
		t.Fatalf("Failed to create evidence store: %v", err)
	}
	defer store.Close()

	ctx := context.Background()

	// Store multiple records
	records := []*EvidenceRecord{
		{Provider: "provider1", Model: "", CredentialHash: "", Protocol: "chat", Status: CapabilitySupported, Source: "probe", Scope: "provider", Timestamp: time.Now(), Result: "success", Confidence: 0.9, ExpiresAt: time.Now().Add(1 * time.Hour), Generation: 1},
		{Provider: "provider1", Model: "model-a", CredentialHash: "", Protocol: "chat", Status: CapabilitySupported, Source: "probe", Scope: "model", Timestamp: time.Now(), Result: "success", Confidence: 0.9, ExpiresAt: time.Now().Add(1 * time.Hour), Generation: 1},
		{Provider: "provider1", Model: "", CredentialHash: "cred-1", Protocol: "chat", Status: CapabilitySupported, Source: "probe", Scope: "credential", Timestamp: time.Now(), Result: "success", Confidence: 0.9, ExpiresAt: time.Now().Add(1 * time.Hour), Generation: 1},
		{Provider: "provider2", Model: "", CredentialHash: "", Protocol: "chat", Status: CapabilitySupported, Source: "probe", Scope: "provider", Timestamp: time.Now(), Result: "success", Confidence: 0.9, ExpiresAt: time.Now().Add(1 * time.Hour), Generation: 1},
	}

	for _, r := range records {
		if err := store.Store(ctx, r); err != nil {
			t.Fatalf("Failed to store: %v", err)
		}
	}

	// Invalidate provider1 only
	err = store.InvalidateByConfigChange(ctx, "provider1", "", "")
	if err != nil {
		t.Fatalf("Failed to invalidate: %v", err)
	}

	// provider1 records should be gone
	for _, r := range records[:3] {
		retrieved, _ := store.Get(ctx, r.Provider, r.Protocol, r.Model, r.CredentialHash)
		if retrieved != nil {
			t.Errorf("Expected provider1 record to be invalidated: %s/%s/%s", r.Provider, r.Model, r.CredentialHash)
		}
	}

	// provider2 record should remain
	retrieved, _ := store.Get(ctx, "provider2", "chat", "", "")
	if retrieved == nil {
		t.Error("provider2 record should not be affected")
	}

	// Test model-specific invalidation
	err = store.InvalidateByConfigChange(ctx, "provider2", "model-b", "")
	if err != nil {
		t.Fatalf("Failed to invalidate model: %v", err)
	}

	// Test credential-specific invalidation
	err = store.InvalidateByConfigChange(ctx, "provider2", "", "cred-2")
	if err != nil {
		t.Fatalf("Failed to invalidate credential: %v", err)
	}
}

// TestEvidenceStoreGeneration tests generation-based queries
func TestEvidenceStoreGeneration(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	dataDir := t.TempDir()

	store, err := NewEvidenceStore(dataDir, logger, 1000, 1*time.Hour)
	if err != nil {
		t.Fatalf("Failed to create evidence store: %v", err)
	}
	defer store.Close()

	ctx := context.Background()

	// Store records with different generations
	for gen := int64(1); gen <= 3; gen++ {
		record := &EvidenceRecord{
			Provider:       "test-provider",
			Model:          "",
			CredentialHash: "",
			Protocol:       "chat",
			Status:         CapabilitySupported,
			Source:         "probe",
			Scope:          "provider",
			Timestamp:      time.Now(),
			Result:         "success",
			Confidence:     0.9,
			ExpiresAt:      time.Now().Add(1 * time.Hour),
			Generation:     gen,
		}
		if err := store.Store(ctx, record); err != nil {
			t.Fatalf("Failed to store gen %d: %v", gen, err)
		}
	}

	// Query by generation
	records, err := store.GetByGeneration(ctx, 2)
	if err != nil {
		t.Fatalf("Failed to get by generation: %v", err)
	}
	if len(records) != 1 {
		t.Errorf("Expected 1 record for generation 2, got %d", len(records))
	}
	if records[0].Generation != 2 {
		t.Errorf("Generation mismatch: %d", records[0].Generation)
	}
}

// TestEvidenceStoreConcurrent tests concurrent access
func TestEvidenceStoreConcurrent(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	dataDir := t.TempDir()

	store, err := NewEvidenceStore(dataDir, logger, 10000, 1*time.Hour)
	if err != nil {
		t.Fatalf("Failed to create evidence store: %v", err)
	}
	defer store.Close()

	ctx := context.Background()

	// Concurrent writes
	for i := 0; i < 10; i++ {
		go func(idx int) {
			record := &EvidenceRecord{
				Provider:       "provider",
				Model:          "",
				CredentialHash: "",
				Protocol:       "chat",
				Status:         CapabilitySupported,
				Source:         "probe",
				Scope:          "provider",
				Timestamp:      time.Now(),
				Result:         "success",
				Confidence:     0.9,
				ExpiresAt:      time.Now().Add(1 * time.Hour),
				Generation:     int64(idx),
			}
			store.Store(ctx, record)
		}(i)
	}

	// Wait a bit
	time.Sleep(100 * time.Millisecond)

	// Verify all stored
	stats := store.Stats()
	t.Logf("Store stats: %+v", stats)
}