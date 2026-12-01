package keypool

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/config"
	"go.uber.org/zap"
)

func TestNewPool(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"sk-key1-12345678", "sk-key2-12345678", "sk-key3-12345678"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	stats := pool.Stats()
	if stats.TotalKeys != 3 {
		t.Errorf("Expected 3 keys, got %d", stats.TotalKeys)
	}
	if stats.AvailableKeys != 3 {
		t.Errorf("Expected 3 available keys, got %d", stats.AvailableKeys)
	}
	if stats.BlockedKeys != 0 {
		t.Errorf("Expected 0 blocked keys, got %d", stats.BlockedKeys)
	}

	// Check key hashes are non-secret
	for _, k := range stats.Keys {
		if k.Hash == "" {
			t.Error("Key hash should not be empty")
		}
		if len(k.Hash) < 10 {
			t.Errorf("Key hash too short: %s", k.Hash)
		}
	}
}

func TestAcquire_Basic(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()
	key, release, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	if key == nil {
		t.Fatal("Expected key, got nil")
	}
	if key.Status != KeyStatusInFlight {
		t.Errorf("Key status should be InFlight, got %v", key.Status)
	}

	release(nil)

	// Key should be available again
	key2, release2, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Second acquire failed: %v", err)
	}
	if key2 != key {
		t.Error("Should get same key (only one key in pool)")
	}
	release2(nil)
}

func TestAcquire_Exhaustion(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:             true,
		BaseURL:             "https://api.test.com",
		APIKeys:             []string{"key1"},
		HardLimitRPM:        60,
		KeyCooldownMaxSec:   300,
		LoadSheddingEnabled:  true,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	// Acquire the only key
	_, release1, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("First acquire failed: %v", err)
	}

	// Try to acquire again - should fail (exhaustion) because load shedding is enabled with default soft cap
	key2, _, err := pool.Acquire(ctx)
	if err == nil {
		t.Error("Expected exhaustion error, got nil")
	}
	if key2 != nil {
		t.Error("Expected nil key on exhaustion")
	}

	release1(nil)

	// Now should work
	_, release3, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire after release failed: %v", err)
	}
	release3(nil)
}

func TestAcquire_RPM_Limit(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1"},
		HardLimitRPM:   2, // Very low limit
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	// First request
	_, release1, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("First acquire failed: %v", err)
	}
	release1(nil)

	// Second request
	_, release2, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Second acquire failed: %v", err)
	}
	release2(nil)

	// Third request should be rate limited
	key3, _, err := pool.Acquire(ctx)
	if err == nil {
		t.Error("Expected rate limit error on third request")
		if key3 != nil {
			_ = key3
		}
	}
}

func TestAcquire_Cooldown_OnError(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	_, release, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	// Release with retriable error
	release(errors.New("429 rate limited"))

	// Key should be in cooldown
	key2, _, err := pool.Acquire(ctx)
	if err == nil {
		t.Error("Expected cooldown error after 429")
		if key2 != nil {
			_ = key2
		}
	}

	// Wait for cooldown
	time.Sleep(6 * time.Second)

	// Should work again
	_, release3, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire after cooldown failed: %v", err)
	}
	release3(nil)
}

func TestAcquire_NoCooldown_OnNonRetriableError(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	_, release, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	// Release with non-retriable error (model capacity)
	release(errors.New("model_capacity_exceeded"))

	// Key should be available immediately
	_, release2, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire after model_capacity error failed: %v", err)
	}
	release2(nil)
}

func TestAcquire_NoCooldown_OnSuccess(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	_, release, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	// Release with success
	release(nil)

	// Key should be available immediately
	_, release2, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire after success failed: %v", err)
	}
	release2(nil)
}

func TestAcquire_ExactlyOnceAccounting(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	// Acquire and release multiple times
	for i := 0; i < 10; i++ {
		_, release, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("Acquire %d failed: %v", i, err)
		}
		release(nil)
	}

	stats := pool.Stats()
	if stats.Keys[0].TotalRequests != 10 {
		t.Errorf("Expected 10 total requests, got %d", stats.Keys[0].TotalRequests)
	}
	if stats.Keys[0].TotalErrors != 0 {
		t.Errorf("Expected 0 errors, got %d", stats.Keys[0].TotalErrors)
	}
}

func TestAcquire_DoubleReleaseProtection(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	_, release, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	// Release twice
	release(nil)
	release(nil) // Should be no-op

	// Key should be available
	_, release2, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire after double release failed: %v", err)
	}
	release2(nil)
}

func TestAcquire_ClosedPool(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	pool.Close()

	ctx := context.Background()
	key, _, err := pool.Acquire(ctx)
	if err == nil {
		t.Error("Expected error on closed pool")
	}
	if key != nil {
		t.Error("Expected nil key on closed pool")
	}
}

func TestUpdateKeys_HotSwap_Add(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	// Add new key
	pool.UpdateKeys([]string{"key1", "key2"})

	stats := pool.Stats()
	if stats.TotalKeys != 2 {
		t.Errorf("Expected 2 keys after add, got %d", stats.TotalKeys)
	}
	if stats.AvailableKeys != 2 {
		t.Errorf("Expected 2 available keys after add, got %d", stats.AvailableKeys)
	}
}

func TestUpdateKeys_HotSwap_Remove(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1", "key2"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	// Remove key2
	pool.UpdateKeys([]string{"key1"})

	stats := pool.Stats()
	if stats.TotalKeys != 1 {
		t.Errorf("Expected 1 key after remove, got %d", stats.TotalKeys)
	}
	if stats.AvailableKeys != 1 {
		t.Errorf("Expected 1 available key after remove, got %d", stats.AvailableKeys)
	}
}

func TestUpdateKeys_HotSwap_Replace(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"sk-key1-12345678"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	// Replace key1 with key2
	pool.UpdateKeys([]string{"sk-key2-12345678"})

	stats := pool.Stats()
	if stats.TotalKeys != 1 {
		t.Errorf("Expected 1 key after replace, got %d", stats.TotalKeys)
	}
	// Hash should be different
	if stats.Keys[0].Hash == hashKey("sk-key1-12345678") {
		t.Error("Key should have been replaced")
	}
}

func TestUpdateKeys_HotSwap_Reorder(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1", "key2", "key3"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	// Reorder
	pool.UpdateKeys([]string{"key3", "key1", "key2"})

	stats := pool.Stats()
	if stats.TotalKeys != 3 {
		t.Errorf("Expected 3 keys after reorder, got %d", stats.TotalKeys)
	}
	// All should be available
	if stats.AvailableKeys != 3 {
		t.Errorf("Expected 3 available keys after reorder, got %d", stats.AvailableKeys)
	}
}

func TestUpdateKeys_HotSwap_Zero(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	// Zero keys
	pool.UpdateKeys([]string{})

	stats := pool.Stats()
	if stats.TotalKeys != 0 {
		t.Errorf("Expected 0 keys after zero, got %d", stats.TotalKeys)
	}
	if stats.AvailableKeys != 0 {
		t.Errorf("Expected 0 available keys after zero, got %d", stats.AvailableKeys)
	}

	// Should fail to acquire
	ctx := context.Background()
	key, _, err := pool.Acquire(ctx)
	if err == nil {
		t.Error("Expected exhaustion error with zero keys")
	}
	if key != nil {
		t.Error("Expected nil key with zero keys")
	}
}

func TestUpdateKeys_PreservesState(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	// Use key to build stats
	_, release, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	release(nil)

	initialRequests := pool.Stats().Keys[0].TotalRequests

	// Update with same key (should preserve state)
	pool.UpdateKeys([]string{"key1"})

	stats := pool.Stats()
	if stats.Keys[0].TotalRequests != initialRequests {
		t.Errorf("State not preserved: expected %d requests, got %d", initialRequests, stats.Keys[0].TotalRequests)
	}
}

func TestUpdateKeys_DuplicateKeys(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"sk-key1-12345678", "sk-key1-12345678", "sk-key2-12345678"}, // Duplicate key1
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	stats := pool.Stats()
	// Should deduplicate
	if stats.TotalKeys != 2 {
		t.Errorf("Expected 2 unique keys, got %d", stats.TotalKeys)
	}
}

func TestUpdateKeys_NoSecretsInLogs(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"sk-secret-key-12345"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	stats := pool.Stats()
	for _, k := range stats.Keys {
		if k.Hash == "sk-secret-key-12345" {
			t.Error("Actual key found in stats hash")
		}
		if k.Hash == "****" {
			t.Error("Hash is just **** for long key")
		}
	}
}

func TestSelector_LeastEffectiveLoad(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"sk-key1-12345678", "sk-key2-12345678", "sk-key3-12345678"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	// Put key1 under load (2 in-flight)
	k1, r1, _ := pool.Acquire(ctx)
	_, r1b, _ := pool.Acquire(ctx)

	// key2 has 0 in-flight
	// key3 has 0 in-flight

	// Release key1b to leave key1 with 1 in-flight
	r1b(nil)

	// Next acquire should prefer key2 or key3 (0 in-flight)
	k2, r2, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	// Should be key2 or key3 (least loaded)
	if k2 == k1 {
		t.Error("Should select least loaded key, not key1 with 1 in-flight")
	}

	r1(nil)
	r2(nil)
}

func TestSelector_RoundRobinTieBreak(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"sk-key1-12345678", "sk-key2-12345678"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	// Both keys have 0 in-flight, should round-robin
	selections := make(map[string]int)
	for i := 0; i < 10; i++ {
		key, release, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("Acquire %d failed: %v", i, err)
		}
		selections[key.Hash]++
		release(nil)
	}

	// Should be roughly balanced
	if selections[pool.Stats().Keys[0].Hash] < 3 || selections[pool.Stats().Keys[1].Hash] < 3 {
		t.Errorf("Round-robin not balanced: %v", selections)
	}
}

func TestSelector_RespectsStatus(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"sk-key1-12345678", "sk-key2-12345678"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	// Put key1 in cooldown
	k1, r1, _ := pool.Acquire(ctx)
	r1(errors.New("429 rate limited"))

	// Should select key2
	k2, r2, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	if k2 == k1 {
		t.Error("Should not select key in cooldown")
	}
	r2(nil)
}

func TestSelector_ZeroKeys(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()
	key, _, err := pool.Acquire(ctx)
	if err == nil {
		t.Error("Expected error with zero keys")
	}
	if key != nil {
		t.Error("Expected nil key with zero keys")
	}
}

func TestStats_Concurrency(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"key1", "key2", "key3"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()
	var wg sync.WaitGroup

	// Concurrent acquires
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key, release, err := pool.Acquire(ctx)
			if err == nil && key != nil {
				time.Sleep(10 * time.Millisecond)
				release(nil)
			}
		}()
	}

	wg.Wait()

	// Stats should be consistent
	stats := pool.Stats()
	totalInFlight := stats.InFlight
	if totalInFlight != 0 {
		t.Errorf("Expected 0 in-flight after all releases, got %d", totalInFlight)
	}
}

func TestRPMWindow_SlidingWindow(t *testing.T) {
	w := &RPMWindow{limit: 2}

	// First request
	if !w.TryAcquire() {
		t.Error("First request should succeed")
	}

	// Second request
	if !w.TryAcquire() {
		t.Error("Second request should succeed")
	}

	// Third request should fail
	if w.TryAcquire() {
		t.Error("Third request should fail (limit exceeded)")
	}

	// Wait for window to slide
	time.Sleep(61 * time.Second)

	// Should succeed again
	if !w.TryAcquire() {
		t.Error("Request after window expiry should succeed")
	}
}

func TestRPMWindow_CurrentRPM(t *testing.T) {
	w := &RPMWindow{limit: 10}

	if w.CurrentRPM() != 0 {
		t.Errorf("Expected 0 RPM initially, got %.1f", w.CurrentRPM())
	}

	w.TryAcquire()
	w.TryAcquire()

	if w.CurrentRPM() != 2 {
		t.Errorf("Expected 2 RPM, got %.1f", w.CurrentRPM())
	}
}

func TestShouldCooldownKey(t *testing.T) {
	tests := []struct {
		err            error
		shouldCooldown bool
	}{
		{nil, false},
		{errors.New("401 unauthorized"), true},
		{errors.New("402 payment required"), true},
		{errors.New("403 forbidden"), true},
		{errors.New("408 request timeout"), true},
		{errors.New("409 conflict"), true},
		{errors.New("429 too many requests"), true},
		{errors.New("500 internal server error"), true},
		{errors.New("501 not implemented"), true},
		{errors.New("502 bad gateway"), true},
		{errors.New("503 service unavailable"), true},
		{errors.New("504 gateway timeout"), true},
		{errors.New("model_capacity_exceeded"), false},
		{errors.New("capacity_exceeded"), false},
		{errors.New("model_overloaded"), false},
		{errors.New("insufficient_capacity"), false},
		{errors.New("model_unavailable"), false},
		{errors.New("400 bad request"), false},
		{errors.New("404 not found"), false},
		{errors.New("405 method not allowed"), false},
	}

	for _, tt := range tests {
		result := shouldCooldownKey(tt.err)
		if result != tt.shouldCooldown {
			t.Errorf("Error %q: expected cooldown=%v, got %v", tt.err, tt.shouldCooldown, result)
		}
	}
}

func TestHashKey(t *testing.T) {
	// Short key
	hash := hashKey("short")
	if hash != "****" {
		t.Errorf("Short key hash: expected ****, got %s", hash)
	}

	// Long key
	key := "sk-1234567890abcdef"
	hash = hashKey(key)
	if len(hash) < 20 {
		t.Errorf("Hash too short: %s", hash)
	}
	// Format: prefix...suffix (hash)
	// prefix = first 4 chars = "sk-1"
	// suffix = last 4 chars = "cdef"
	if !strings.HasPrefix(hash, "sk-1...") {
		t.Errorf("Hash prefix wrong: %s", hash)
	}
	if !strings.Contains(hash, "...cdef (") {
		t.Errorf("Hash suffix wrong: %s", hash)
	}
	if !strings.HasSuffix(hash, ")") {
		t.Errorf("Hash should end with ): %s", hash)
	}

	// Deterministic
	hash2 := hashKey(key)
	if hash != hash2 {
		t.Error("Hash not deterministic")
	}
}

func TestKey_AtomicCounters(t *testing.T) {
	key := &Key{
		ID:       "test-key",
		Hash:     "hash",
		APIKey:   "key",
		Status:   KeyStatusAvailable,
		RPMWindow: &RPMWindow{limit: 60},
	}

	// Test InFlight atomic
	if key.InFlight.Load() != 0 {
		t.Errorf("Initial InFlight should be 0, got %d", key.InFlight.Load())
	}

	key.InFlight.Add(1)
	if key.InFlight.Load() != 1 {
		t.Errorf("InFlight should be 1, got %d", key.InFlight.Load())
	}

	key.InFlight.Add(-1)
	if key.InFlight.Load() != 0 {
		t.Errorf("InFlight should be 0, got %d", key.InFlight.Load())
	}

	// Test TotalRequests atomic
	key.TotalRequests.Add(5)
	if key.TotalRequests.Load() != 5 {
		t.Errorf("TotalRequests should be 5, got %d", key.TotalRequests.Load())
	}

	// Test TotalErrors atomic
	key.TotalErrors.Add(2)
	if key.TotalErrors.Load() != 2 {
		t.Errorf("TotalErrors should be 2, got %d", key.TotalErrors.Load())
	}

	// Test LastUsed atomic
	now := time.Now().UnixNano()
	key.LastUsed.Store(now)
	if key.LastUsed.Load() != now {
		t.Errorf("LastUsed mismatch: expected %d, got %d", now, key.LastUsed.Load())
	}
}

func TestPool_ConcurrentAcquireRelease(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	// Create 50 keys to handle 50 concurrent workers
	keys := make([]string, 50)
	for i := 0; i < 50; i++ {
		keys[i] = fmt.Sprintf("sk-key-%d-12345678", i)
	}
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        keys,
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()
	var wg sync.WaitGroup
	errors := make(chan error, 100)

	// 50 concurrent workers
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, release, err := pool.Acquire(ctx)
			if err != nil {
				errors <- err
				return
			}
			time.Sleep(time.Duration(1) * time.Millisecond)
			release(nil)
		}()
	}

	wg.Wait()
	close(errors)

	for err := range errors {
		t.Errorf("Worker error: %v", err)
	}
}

func TestPool_StatsAccuracy(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	cfg := &config.ProviderConfig{
		Enabled:        true,
		BaseURL:        "https://api.test.com",
		APIKeys:        []string{"sk-key1-12345678"},
		HardLimitRPM:   60,
		KeyCooldownMaxSec: 300,
	}

	pool := New("test", cfg, logger)
	defer pool.Close()

	ctx := context.Background()

	// Initial stats
	stats := pool.Stats()
	if stats.TotalKeys != 1 {
		t.Errorf("Initial total keys: expected 1, got %d", stats.TotalKeys)
	}
	if stats.AvailableKeys != 1 {
		t.Errorf("Initial available keys: expected 1, got %d", stats.AvailableKeys)
	}
	if stats.InFlight != 0 {
		t.Errorf("Initial in-flight: expected 0, got %d", stats.InFlight)
	}

	// Acquire
	_, release, _ := pool.Acquire(ctx)

	stats = pool.Stats()
	if stats.InFlight != 1 {
		t.Errorf("After acquire in-flight: expected 1, got %d", stats.InFlight)
	}
	if stats.AvailableKeys != 0 {
		t.Errorf("After acquire available: expected 0, got %d", stats.AvailableKeys)
	}

	// Release
	release(nil)

	stats = pool.Stats()
	if stats.InFlight != 0 {
		t.Errorf("After release in-flight: expected 0, got %d", stats.InFlight)
	}
	if stats.AvailableKeys != 1 {
		t.Errorf("After release available: expected 1, got %d", stats.AvailableKeys)
	}
	if stats.Keys[0].TotalRequests != 1 {
		t.Errorf("TotalRequests: expected 1, got %d", stats.Keys[0].TotalRequests)
	}
}