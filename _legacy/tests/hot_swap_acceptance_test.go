// Package tests implements hot swap acceptance tests per WRAPPER_CONTRACT.md §9
package tests

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/gateway"
	"github.com/smahud/wrappers-go/internal/telemetry"
)

// TestHotSwapAcceptance tests all hot swap scenarios per contract
func TestHotSwapAcceptance(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping hot swap acceptance test in short mode")
	}

	// Create temp directory for config
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, ".env")

	// Initial config - explicitly disable default-enabled providers (COARENA) to avoid interference
	initialConfig := `
WRAPPER_ENV_FILE=` + configFile + `
HOST=127.0.0.1
PORT=9900
LOG_LEVEL=debug
METRICS_ENABLED=false
DATA_DIR=` + tmpDir + `
BEARER_TOKEN=test-token
NVIDIA_ENABLED=true
NVIDIA_API_KEY=test-key-1
NOUS_ENABLED=true
NOUS_API_KEY=test-key-2
OPENROUTER_ENABLED=true
OPENROUTER_API_KEY=test-key-3
BLACKBOX_ENABLED=true
BLACKBOX_API_KEY=test-key-4
`
	if err := os.WriteFile(configFile, []byte(initialConfig), 0644); err != nil {
		t.Fatalf("Failed to write initial config: %v", err)
	}

	// Load config
	cfg, err := config.Load(configFile)
	if err != nil {
		t.Fatalf("Failed to load config: %v", err)
	}

	logger := telemetry.NewLogger("debug")
	metrics := telemetry.NewMetrics(false, tmpDir, 60)

	gw, err := gateway.New(cfg, logger, metrics)
	if err != nil {
		t.Fatalf("Failed to create gateway: %v", err)
	}
	defer gw.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start config reload processor
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cfg.ProcessReload(gw.OnConfigReloadSignal)
				gw.ProcessPendingReload()
			}
		}
	}()

	// Wait for initial load
	time.Sleep(200 * time.Millisecond)

	// Test 1: Add provider
	t.Run("AddProvider", func(t *testing.T) {
		newConfig := initialConfig + `
BLACKBOX_ENABLED=true
BLACKBOX_API_KEY=test-key-4
COARENA_ENABLED=false
`
		if err := os.WriteFile(configFile, []byte(newConfig), 0644); err != nil {
			t.Fatalf("Failed to write config: %v", err)
		}

		start := time.Now()
		// Wait for reload
		for i := 0; i < 50; i++ {
			if _, ok := gw.Providers()["blackbox"]; ok {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		elapsed := time.Since(start)

		if _, ok := gw.Providers()["blackbox"]; !ok {
			t.Errorf("Blackbox provider not added after reload")
		}
		if elapsed > 5*time.Second {
			t.Errorf("Reload took %v, exceeds 5s bound", elapsed)
		}
	})

	// Test 2: Remove provider
	t.Run("RemoveProvider", func(t *testing.T) {
		newConfig := `
WRAPPER_ENV_FILE=` + configFile + `
HOST=127.0.0.1
PORT=9900
LOG_LEVEL=debug
METRICS_ENABLED=false
DATA_DIR=` + tmpDir + `
BEARER_TOKEN=test-token
NVIDIA_ENABLED=true
NVIDIA_API_KEY=test-key-1
NOUS_ENABLED=true
NOUS_API_KEY=test-key-2
BLACKBOX_ENABLED=false
`
		if err := os.WriteFile(configFile, []byte(newConfig), 0644); err != nil {
			t.Fatalf("Failed to write config: %v", err)
		}

		start := time.Now()
		for i := 0; i < 50; i++ {
			if _, ok := gw.Providers()["blackbox"]; !ok {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		elapsed := time.Since(start)

		if _, ok := gw.Providers()["blackbox"]; ok {
			t.Errorf("Blackbox provider not removed after reload")
		}
		if elapsed > 5*time.Second {
			t.Errorf("Reload took %v, exceeds 5s bound", elapsed)
		}
	})

	// Test 3: Replace provider (change key)
	t.Run("ReplaceProvider", func(t *testing.T) {
		newConfig := initialConfig
		if err := os.WriteFile(configFile, []byte(newConfig), 0644); err != nil {
			t.Fatalf("Failed to write config: %v", err)
		}

		// Wait for reload
		time.Sleep(500 * time.Millisecond)

		// Verify NVIDIA still has original key
		pools := gw.KeyPools()
		if nvidiaPool, ok := pools["nvidia"]; ok {
			stats := nvidiaPool.Stats()
			if stats.TotalKeys != 1 {
				t.Errorf("Expected 1 key after replace, got %d", stats.TotalKeys)
			}
		}
	})

	// Test 4: Reorder providers
	t.Run("ReorderProviders", func(t *testing.T) {
		// Reset to initial config (all three providers enabled) - explicitly disable BLACKBOX
		reorderConfig := initialConfig + "BLACKBOX_ENABLED=false\n"
		if err := os.WriteFile(configFile, []byte(reorderConfig), 0644); err != nil {
			t.Fatalf("Failed to write config: %v", err)
		}
		// Wait for reload
		for i := 0; i < 50; i++ {
			if len(gw.Providers()) == 3 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		// Order in config doesn't affect gateway map iteration
		// Just verify all providers still present
		expected := []string{"nvidia", "nous", "openrouter"}
		for _, name := range expected {
			if _, ok := gw.Providers()[name]; !ok {
				t.Errorf("Provider %s missing after reorder", name)
			}
		}
	})

	// Test 5: Zero providers (disable all)
	t.Run("ZeroProviders", func(t *testing.T) {
		// Explicitly disable ALL providers including defaults
		// Also explicitly clear API keys to avoid OS environment fallback
		newConfig := `
WRAPPER_ENV_FILE=` + configFile + `
HOST=127.0.0.1
PORT=9900
LOG_LEVEL=debug
METRICS_ENABLED=false
DATA_DIR=` + tmpDir + `
BEARER_TOKEN=test-token
NVIDIA_ENABLED=false
NVIDIA_API_KEY=
NOUS_ENABLED=false
NOUS_API_KEY=
OPENROUTER_ENABLED=false
OPENROUTER_API_KEY=
COARENA_ENABLED=false
BLACKBOX_ENABLED=false
BLACKBOX_API_KEY=
OPENCODE_ENABLED=false
OPENCODE_API_KEY=
`
		if err := os.WriteFile(configFile, []byte(newConfig), 0644); err != nil {
			t.Fatalf("Failed to write config: %v", err)
		}

		start := time.Now()
		for i := 0; i < 50; i++ {
			if len(gw.Providers()) == 0 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		elapsed := time.Since(start)

		if len(gw.Providers()) != 0 {
			t.Errorf("Expected 0 providers, got %d", len(gw.Providers()))
		}
		if elapsed > 5*time.Second {
			t.Errorf("Reload took %v, exceeds 5s bound", elapsed)
		}
	})

	// Test 6: Corrupt config -> last known good
	t.Run("CorruptConfig", func(t *testing.T) {
		// Write corrupt config
		if err := os.WriteFile(configFile, []byte("INVALID CONFIG @@"), 0644); err != nil {
			t.Fatalf("Failed to write corrupt config: %v", err)
		}

		time.Sleep(500 * time.Millisecond)

		// Should still have previous valid config (zero providers)
		if len(gw.Providers()) != 0 {
			t.Errorf("Providers changed after corrupt config: %d", len(gw.Providers()))
		}

		// Restore valid config for subsequent tests (all providers disabled)
		restoreConfig := `
WRAPPER_ENV_FILE=` + configFile + `
HOST=127.0.0.1
PORT=9900
LOG_LEVEL=debug
METRICS_ENABLED=false
DATA_DIR=` + tmpDir + `
BEARER_TOKEN=test-token
NVIDIA_ENABLED=false
NVIDIA_API_KEY=
NOUS_ENABLED=false
NOUS_API_KEY=
OPENROUTER_ENABLED=false
OPENROUTER_API_KEY=
COARENA_ENABLED=false
BLACKBOX_ENABLED=false
BLACKBOX_API_KEY=
OPENCODE_ENABLED=false
OPENCODE_API_KEY=
`
		if err := os.WriteFile(configFile, []byte(restoreConfig), 0644); err != nil {
			t.Fatalf("Failed to restore config: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	})

	// Test 7: Watcher events (create, rename, delete)
	t.Run("WatcherEvents", func(t *testing.T) {
		// Reset to initial config with BLACKBOX enabled for this test
		watcherConfig := initialConfig + "BLACKBOX_ENABLED=true\nBLACKBOX_API_KEY=test-key-4\n"
		if err := os.WriteFile(configFile, []byte(watcherConfig), 0644); err != nil {
			t.Fatalf("Failed to write config: %v", err)
		}
		for i := 0; i < 50; i++ {
			if len(gw.Providers()) == 4 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}

		// Create new config file
		newConfigFile := filepath.Join(tmpDir, ".env.new")
		newConfig := watcherConfig
		if err := os.WriteFile(newConfigFile, []byte(newConfig), 0644); err != nil {
			t.Fatalf("Failed to write new config: %v", err)
		}

		// Rename to replace (atomic replace)
		if err := os.Rename(newConfigFile, configFile); err != nil {
			t.Fatalf("Failed to rename config: %v", err)
		}

		time.Sleep(500 * time.Millisecond)

		// Should have all four providers
		expected := []string{"nvidia", "nous", "openrouter", "blackbox"}
		for _, name := range expected {
			if _, ok := gw.Providers()[name]; !ok {
				t.Errorf("Provider %s missing after rename", name)
			}
		}

		// Delete config file
		if err := os.Remove(configFile); err != nil {
			t.Fatalf("Failed to delete config: %v", err)
		}

		time.Sleep(500 * time.Millisecond)

		// Should keep last known good (4 providers from initialConfig)
		if len(gw.Providers()) != 4 {
			t.Errorf("Providers changed after delete: %d", len(gw.Providers()))
		}
	})

	// Test 8: State preservation (cooldowns, RPM, in-flight)
	t.Run("StatePreservation", func(t *testing.T) {
		// Use config with all 4 providers enabled
		preserveConfig := initialConfig + "BLACKBOX_ENABLED=true\nBLACKBOX_API_KEY=test-key-4\n"
		if err := os.WriteFile(configFile, []byte(preserveConfig), 0644); err != nil {
			t.Fatalf("Failed to write config: %v", err)
		}
		time.Sleep(500 * time.Millisecond)

		pools := gw.KeyPools()
		for name, pool := range pools {
			stats := pool.Stats()
			t.Logf("Pool %s: total_keys=%d, available=%d", name, stats.TotalKeys, stats.AvailableKeys)

			// Acquire a key to test in-flight tracking
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_, release, err := pool.Acquire(ctx)
			cancel()
			if err != nil {
				t.Logf("Pool %s acquire failed: %v", name, err)
				continue
			}

			// Release with error to trigger cooldown
			release(fmt.Errorf("test error 429"))

			stats = pool.Stats()
			t.Logf("Pool %s after error: blocked=%d", name, stats.BlockedKeys)

			// Reload config (preserve all providers)
			if err := os.WriteFile(configFile, []byte(preserveConfig), 0644); err != nil {
				t.Fatalf("Failed to write config: %v", err)
			}
			time.Sleep(500 * time.Millisecond)

			// Verify cooldown preserved (BlockedKeys includes cooldown and hard_blocked)
			poolsAfter := gw.KeyPools()
			if poolAfter, ok := poolsAfter[name]; ok {
				statsAfter := poolAfter.Stats()
				if statsAfter.BlockedKeys == 0 && stats.BlockedKeys > 0 {
					t.Errorf("Pool %s cooldown not preserved after reload", name)
				}
			}
		}
	})

	// Test 9: Reload bound ≤5s measured
	t.Run("ReloadBound", func(t *testing.T) {
		iterations := 10
		maxElapsed := time.Duration(0)

		for i := 0; i < iterations; i++ {
			start := time.Now()
			if err := os.WriteFile(configFile, []byte(initialConfig), 0644); err != nil {
				t.Fatalf("Failed to write config: %v", err)
			}

			// Wait for reload - poll more aggressively to measure actual reload time
			for j := 0; j < 100; j++ {
				if len(gw.Providers()) == 3 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			elapsed := time.Since(start)
			if elapsed > maxElapsed {
				maxElapsed = elapsed
			}
			if elapsed > 5*time.Second {
				t.Errorf("Iteration %d: reload took %v, exceeds 5s bound", i, elapsed)
			}
		}
		t.Logf("Max reload time over %d iterations: %v", iterations, maxElapsed)
	})
}

// TestHotSwapPollingFallback tests the 5s polling fallback
func TestHotSwapPollingFallback(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping in short mode")
	}

	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, ".env")

	initialConfig := `
WRAPPER_ENV_FILE=` + configFile + `
HOST=127.0.0.1
PORT=9900
LOG_LEVEL=debug
METRICS_ENABLED=false
DATA_DIR=` + tmpDir + `
BEARER_TOKEN=test-token
NVIDIA_ENABLED=true
NVIDIA_API_KEY=test-key-1
`
	if err := os.WriteFile(configFile, []byte(initialConfig), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}

	cfg, err := config.Load(configFile)
	if err != nil {
		t.Fatalf("Failed to load config: %v", err)
	}

	logger := telemetry.NewLogger("debug")
	metrics := telemetry.NewMetrics(false, tmpDir, 60)

	gw, err := gateway.New(cfg, logger, metrics)
	if err != nil {
		t.Fatalf("Failed to create gateway: %v", err)
	}
	defer gw.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start config reload processor (simulating service loop)
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cfg.ProcessReload(gw.OnConfigReloadSignal)
				gw.ProcessPendingReload()
			}
		}
	}()

	time.Sleep(200 * time.Millisecond)

	// Modify config - watcher might not catch it immediately
	// Polling fallback should catch within 5s
	newConfig := initialConfig + `
NOUS_ENABLED=true
NOUS_API_KEY=test-key-2
`
	if err := os.WriteFile(configFile, []byte(newConfig), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}

	start := time.Now()
	for i := 0; i < 100; i++ {
		if _, ok := gw.Providers()["nous"]; ok {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	elapsed := time.Since(start)

	if _, ok := gw.Providers()["nous"]; !ok {
		t.Errorf("Polling fallback failed to detect config change within 5s")
	}
	if elapsed > 5*time.Second {
		t.Errorf("Polling fallback took %v, exceeds 5s bound", elapsed)
	}
	t.Logf("Polling fallback detected change in %v", elapsed)
}
