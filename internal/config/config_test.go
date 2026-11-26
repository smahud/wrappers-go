package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestLoad_Defaults(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	// Create .env file with minimal valid config (provide token for auth)
	os.WriteFile(envPath, []byte("BEARER_TOKEN=test-token\n"), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	// Check defaults
	if cfg.Host != "127.0.0.1" {
		t.Errorf("Host: expected 127.0.0.1, got %s", cfg.Host)
	}
	if cfg.Port != 9900 {
		t.Errorf("Port: expected 9900, got %d", cfg.Port)
	}
	if cfg.LogLevel != "INFO" {
		t.Errorf("LogLevel: expected INFO, got %s", cfg.LogLevel)
	}
	if cfg.DataDir != "./data" {
		t.Errorf("DataDir: expected ./data, got %s", cfg.DataDir)
	}
	if cfg.ConnectTimeout != 30*time.Second {
		t.Errorf("ConnectTimeout: expected 30s, got %v", cfg.ConnectTimeout)
	}
	if cfg.RequestTimeout != 600*time.Second {
		t.Errorf("RequestTimeout: expected 600s, got %v", cfg.RequestTimeout)
	}
	if cfg.MetricsEnabled != true {
		t.Errorf("MetricsEnabled: expected true, got %v", cfg.MetricsEnabled)
	}
	if cfg.RequireAuth != true {
		t.Errorf("RequireAuth: expected true, got %v", cfg.RequireAuth)
	}
	if cfg.DisableAuth != false {
		t.Errorf("DisableAuth: expected false, got %v", cfg.DisableAuth)
	}
	if cfg.BearerToken != "test-token" {
		t.Errorf("BearerToken: expected test-token, got %s", cfg.BearerToken)
	}
	if cfg.RateLimitRPM != 600 {
		t.Errorf("RateLimitRPM: expected 600, got %d", cfg.RateLimitRPM)
	}
}

func TestLoad_EnvVarsParsed(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	envContent := `
HOST=0.0.0.0
PORT=8080
LOG_LEVEL=DEBUG
DATA_DIR=/custom/data
CONNECT_TIMEOUT_SEC=45
REQUEST_TIMEOUT_SEC=120
METRICS_ENABLED=false
REQUIRE_AUTH=false
DISABLE_AUTH=true
RATE_LIMIT_RPM=1000
RATE_LIMIT_COOLDOWN_SEC=120
MAX_REQUEST_BYTES=20971520
HEARTBEAT_INTERVAL_MS=10000
BEARER_TOKEN=test-bearer
ADMIN_TOKEN=test-admin
`
	os.WriteFile(envPath, []byte(envContent), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if cfg.Host != "0.0.0.0" {
		t.Errorf("Host: expected 0.0.0.0, got %s", cfg.Host)
	}
	if cfg.Port != 8080 {
		t.Errorf("Port: expected 8080, got %d", cfg.Port)
	}
	if cfg.LogLevel != "DEBUG" {
		t.Errorf("LogLevel: expected DEBUG, got %s", cfg.LogLevel)
	}
	if cfg.DataDir != "/custom/data" {
		t.Errorf("DataDir: expected /custom/data, got %s", cfg.DataDir)
	}
	if cfg.ConnectTimeout != 45*time.Second {
		t.Errorf("ConnectTimeout: expected 45s, got %v", cfg.ConnectTimeout)
	}
	if cfg.RequestTimeout != 120*time.Second {
		t.Errorf("RequestTimeout: expected 120s, got %v", cfg.RequestTimeout)
	}
	if cfg.MetricsEnabled != false {
		t.Errorf("MetricsEnabled: expected false, got %v", cfg.MetricsEnabled)
	}
	if cfg.RequireAuth != false {
		t.Errorf("RequireAuth: expected false, got %v", cfg.RequireAuth)
	}
	if cfg.DisableAuth != true {
		t.Errorf("DisableAuth: expected true, got %v", cfg.DisableAuth)
	}
	if cfg.RateLimitRPM != 1000 {
		t.Errorf("RateLimitRPM: expected 1000, got %d", cfg.RateLimitRPM)
	}
	if cfg.RateLimitCooldownSec != 120 {
		t.Errorf("RateLimitCooldownSec: expected 120, got %d", cfg.RateLimitCooldownSec)
	}
	if cfg.MaxRequestBytes != 20971520 {
		t.Errorf("MaxRequestBytes: expected 20971520, got %d", cfg.MaxRequestBytes)
	}
	if cfg.HeartbeatIntervalMs != 10000 {
		t.Errorf("HeartbeatIntervalMs: expected 10000, got %d", cfg.HeartbeatIntervalMs)
	}
	if cfg.BearerToken != "test-bearer" {
		t.Errorf("BearerToken: expected test-bearer, got %s", cfg.BearerToken)
	}
	if cfg.AdminToken != "test-admin" {
		t.Errorf("AdminToken: expected test-admin, got %s", cfg.AdminToken)
	}
}

func TestLoad_ProviderConfigs(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	envContent := `
BEARER_TOKEN=test-token
NVIDIA_ENABLED=true
NVIDIA_BASE_URL=https://integrate.api.nvidia.com/v1
NVIDIA_API_KEY_1=nvidia-key-1
NVIDIA_API_KEY_2=nvidia-key-2
NVIDIA_SOFT_LIMIT_RPM=50
NVIDIA_HARD_LIMIT_RPM=60
NVIDIA_KEY_COOLDOWN_MAX_SEC=600
NVIDIA_FREE_ONLY=false
NVIDIA_COMPATIBILITY_LAYER=2
NVIDIA_COMPATIBILITY_PROBE_TTL_SEC=600
NVIDIA_STREAM_USAGE_TELEMETRY=true

NOUS_ENABLED=true
NOUS_BASE_URL=https://inference-api.nousresearch.com/v1
NOUS_API_KEY_1=nous-key-1

OPENROUTER_ENABLED=true
OPENROUTER_BASE_URL=https://openrouter.ai/api/v1
OPENROUTER_API_KEY_1=or-key-1
OPENROUTER_MANAGEMENT_TOKEN=or-mgmt-token

COARENA_ENABLED=false
COARENA_BASE_URL=https://api.coarena.ai/v1
COARENA_API_KEY_1=coarena-key-1
COARENA_CONCURRENCY_LIMIT=10

BLACKBOX_ENABLED=true
BLACKBOX_BASE_URL=https://api.blackbox.ai/v1
BLACKBOX_API_KEY_1=blackbox-key-1
`
	os.WriteFile(envPath, []byte(envContent), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	// NVIDIA
	nvidia := cfg.GetProvider("nvidia")
	if nvidia == nil {
		t.Fatal("NVIDIA provider not found")
	}
	if !nvidia.Enabled {
		t.Error("NVIDIA should be enabled")
	}
	if nvidia.BaseURL != "https://integrate.api.nvidia.com/v1" {
		t.Errorf("NVIDIA BaseURL: got %s", nvidia.BaseURL)
	}
	if len(nvidia.APIKeys) != 2 {
		t.Errorf("NVIDIA APIKeys: expected 2, got %d", len(nvidia.APIKeys))
	}
	if nvidia.APIKeys[0] != "nvidia-key-1" || nvidia.APIKeys[1] != "nvidia-key-2" {
		t.Errorf("NVIDIA APIKeys mismatch: %v", nvidia.APIKeys)
	}
	if nvidia.SoftLimitRPM != 50 {
		t.Errorf("NVIDIA SoftLimitRPM: expected 50, got %d", nvidia.SoftLimitRPM)
	}
	if nvidia.HardLimitRPM != 60 {
		t.Errorf("NVIDIA HardLimitRPM: expected 60, got %d", nvidia.HardLimitRPM)
	}
	if nvidia.KeyCooldownMaxSec != 600 {
		t.Errorf("NVIDIA KeyCooldownMaxSec: expected 600, got %d", nvidia.KeyCooldownMaxSec)
	}
	if nvidia.CompatibilityLayer != 2 {
		t.Errorf("NVIDIA CompatibilityLayer: expected 2, got %d", nvidia.CompatibilityLayer)
	}
	if nvidia.StreamUsageTelemetry != true {
		t.Errorf("NVIDIA StreamUsageTelemetry: expected true, got %v", nvidia.StreamUsageTelemetry)
	}

	// NOUS
	nous := cfg.GetProvider("nous")
	if nous == nil {
		t.Fatal("NOUS provider not found")
	}
	if !nous.Enabled {
		t.Error("NOUS should be enabled")
	}
	if len(nous.APIKeys) != 1 {
		t.Errorf("NOUS APIKeys: expected 1, got %d", len(nous.APIKeys))
	}

	// OpenRouter
	openrouter := cfg.GetProvider("openrouter")
	if openrouter == nil {
		t.Fatal("OpenRouter provider not found")
	}
	if !openrouter.Enabled {
		t.Error("OpenRouter should be enabled")
	}
	if openrouter.ManagementToken != "or-mgmt-token" {
		t.Errorf("OpenRouter ManagementToken: expected or-mgmt-token, got %s", openrouter.ManagementToken)
	}

	// Coarena (disabled)
	coarena := cfg.GetProvider("coarena")
	if coarena != nil && coarena.Enabled {
		t.Error("Coarena should be disabled")
	}

	// Blackbox (enabled in test env)
	blackbox := cfg.GetProvider("blackbox")
	if blackbox == nil {
		t.Error("Blackbox should be created when enabled")
	}
	if !blackbox.Enabled {
		t.Error("Blackbox should be enabled")
	}
	if len(blackbox.APIKeys) != 1 {
		t.Errorf("Blackbox APIKeys: expected 1, got %d", len(blackbox.APIKeys))
	}
	if blackbox.BaseURL != "https://api.blackbox.ai/v1" {
		t.Errorf("Blackbox BaseURL: got %s", blackbox.BaseURL)
	}
}

func TestLoad_ProviderDefaults(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	// Only enable, no other settings
	envContent := `
BEARER_TOKEN=test-token
NVIDIA_ENABLED=true
NVIDIA_API_KEY_1=key1
`
	os.WriteFile(envPath, []byte(envContent), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	nvidia := cfg.GetProvider("nvidia")
	if nvidia == nil {
		t.Fatal("NVIDIA provider not found")
	}

	// Check NVIDIA-specific defaults
	if nvidia.HardLimitRPM != 60 {
		t.Errorf("NVIDIA default HardLimitRPM: expected 60, got %d", nvidia.HardLimitRPM)
	}
	if nvidia.StreamSockReadTimeout != 600*time.Second {
		t.Errorf("NVIDIA default StreamSockReadTimeout: expected 600s, got %v", nvidia.StreamSockReadTimeout)
	}
}

func TestValidate_Valid(t *testing.T) {
	cfg := &Config{
		Port:                      9900,
		RequireAuth:               false,
		DisableAuth:               true,
		MaxRequestBytes:           10485760,
		CompatibilityLayer:        1,
		CompatibilityProbeTTLSec:  300,
		InFlightSoftCap:           1000,
		ResponsesStoreMaxEntries:  200,
		ResponsesStoreMaxBytes:    33554432,
		ResponsesStoreTTLSec:      3600,
		MetricsPersistSec:         60,
		Providers: map[string]*ProviderConfig{
			"nvidia": {
				Enabled:                true,
				APIKeys:                []string{"key1"},
				CompatibilityLayer:     1,
				CompatibilityProbeTTLSec: 300,
				SoftLimitRPM:           30,
				HardLimitRPM:           40,
			},
		},
	}

	err := cfg.Validate()
	if err != nil {
		t.Errorf("Validate failed unexpectedly: %v", err)
	}
}

func TestValidate_InvalidPort(t *testing.T) {
	cfg := &Config{
		Port:         0,
		RequireAuth:  false,
		DisableAuth:  true,
		MaxRequestBytes: 10485760,
		Providers:    map[string]*ProviderConfig{},
	}

	err := cfg.Validate()
	if err == nil {
		t.Error("Expected error for invalid port")
	}
}

func TestValidate_InvalidPortHigh(t *testing.T) {
	cfg := &Config{
		Port:         70000,
		RequireAuth:  false,
		DisableAuth:  true,
		MaxRequestBytes: 10485760,
		Providers:    map[string]*ProviderConfig{},
	}

	err := cfg.Validate()
	if err == nil {
		t.Error("Expected error for port > 65535")
	}
}

func TestValidate_AuthRequiredNoToken(t *testing.T) {
	cfg := &Config{
		Port:          9900,
		RequireAuth:   true,
		DisableAuth:   false,
		BearerToken:   "",
		AdminToken:    "",
		MaxRequestBytes: 10485760,
		Providers:     map[string]*ProviderConfig{},
	}

	err := cfg.Validate()
	if err == nil {
		t.Error("Expected error when auth required but no tokens")
	}
}

func TestValidate_MaxRequestBytesZero(t *testing.T) {
	cfg := &Config{
		Port:            9900,
		RequireAuth:     false,
		DisableAuth:     true,
		MaxRequestBytes: 0,
		Providers:       map[string]*ProviderConfig{},
	}

	err := cfg.Validate()
	if err == nil {
		t.Error("Expected error for MaxRequestBytes <= 0")
	}
}

func TestValidate_ProviderCompatibilityLayer(t *testing.T) {
	cfg := &Config{
		Port:            9900,
		RequireAuth:     false,
		DisableAuth:     true,
		MaxRequestBytes: 10485760,
		Providers: map[string]*ProviderConfig{
			"nvidia": {
				Enabled:            true,
				APIKeys:            []string{"key1"},
				CompatibilityLayer: 0, // Invalid
				SoftLimitRPM:       30,
				HardLimitRPM:       40,
			},
		},
	}

	err := cfg.Validate()
	if err == nil {
		t.Error("Expected error for CompatibilityLayer < 1")
	}

	cfg.Providers["nvidia"].CompatibilityLayer = 4 // Invalid
	err = cfg.Validate()
	if err == nil {
		t.Error("Expected error for CompatibilityLayer > 3")
	}
}

func TestValidate_ProviderNegativeRPM(t *testing.T) {
	cfg := &Config{
		Port:            9900,
		RequireAuth:     false,
		DisableAuth:     true,
		MaxRequestBytes: 10485760,
		Providers: map[string]*ProviderConfig{
			"nvidia": {
				Enabled:       true,
				APIKeys:       []string{"key1"},
				SoftLimitRPM:  -1,
				HardLimitRPM:  40,
			},
		},
	}

	err := cfg.Validate()
	if err == nil {
		t.Error("Expected error for negative SoftLimitRPM")
	}

	cfg.Providers["nvidia"].SoftLimitRPM = 30
	cfg.Providers["nvidia"].HardLimitRPM = -1
	err = cfg.Validate()
	if err == nil {
		t.Error("Expected error for negative HardLimitRPM")
	}
}

func TestValidate_ZeroKeysAllowed(t *testing.T) {
	cfg := &Config{
		Port:                      9900,
		RequireAuth:               false,
		DisableAuth:               true,
		MaxRequestBytes:           10485760,
		CompatibilityLayer:        1,
		CompatibilityProbeTTLSec:  300,
		InFlightSoftCap:           1000,
		ResponsesStoreMaxEntries:  200,
		ResponsesStoreMaxBytes:    33554432,
		ResponsesStoreTTLSec:      3600,
		MetricsPersistSec:         60,
		Providers: map[string]*ProviderConfig{
			"nvidia": {
				Enabled:                true,
				APIKeys:                []string{}, // Zero keys is valid
				CompatibilityLayer:     1,
				CompatibilityProbeTTLSec: 300,
				SoftLimitRPM:           30,
				HardLimitRPM:           40,
			},
		},
	}

	err := cfg.Validate()
	if err != nil {
		t.Errorf("Validate failed with zero keys: %v", err)
	}
}

func TestHotReload_FileChange(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	// Initial config
	os.WriteFile(envPath, []byte("BEARER_TOKEN=test-token\nPORT=9900\n"), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Initial load failed: %v", err)
	}

	logger, _ := zap.NewDevelopment()
	cfg.SetLogger(logger)

	reloaded := false
	var newCfg *Config

	onReload := func(c *Config) error {
		reloaded = true
		newCfg = c
		return nil
	}

	err = cfg.WatchForChanges(onReload)
	if err != nil {
		t.Fatalf("WatchForChanges failed: %v", err)
	}

	// Modify .env file (preserve BEARER_TOKEN)
	time.Sleep(100 * time.Millisecond)
	os.WriteFile(envPath, []byte("BEARER_TOKEN=test-token\nPORT=8080\n"), 0644)

	// Wait for debounce + process reload on service event loop
	time.Sleep(3 * time.Second)

	// Process reload on service event loop (required by new implementation)
	for i := 0; i < 10; i++ {
		if cfg.ProcessReload(onReload) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	if !reloaded {
		t.Error("Config should have been reloaded")
	}
	if newCfg != nil && newCfg.Port != 8080 {
		t.Errorf("New config port: expected 8080, got %d", newCfg.Port)
	}
}

func TestHotReload_CorruptFile(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	os.WriteFile(envPath, []byte("BEARER_TOKEN=test-token\nPORT=9900\n"), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Initial load failed: %v", err)
	}

	logger, _ := zap.NewDevelopment()
	cfg.SetLogger(logger)

	reloaded := false
	onReload := func(c *Config) error {
		reloaded = true
		return nil
	}
	err = cfg.WatchForChanges(onReload)
	if err != nil {
		t.Fatalf("WatchForChanges failed: %v", err)
	}

	// Write corrupt content
	time.Sleep(100 * time.Millisecond)
	os.WriteFile(envPath, []byte("INVALID CONTENT @@##\n"), 0644)

	time.Sleep(3 * time.Second)

	// Process reload on service event loop (should fail validation and keep last known good)
	for i := 0; i < 10; i++ {
		if cfg.ProcessReload(onReload) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Should not reload on corrupt file (callback not called due to validation failure)
	if reloaded {
		t.Error("Should not reload on corrupt config")
	}

	// Original config should be preserved
	if cfg.Port != 9900 {
		t.Errorf("Original config corrupted: port=%d", cfg.Port)
	}
}

func TestHotReload_AtomicRename(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	os.WriteFile(envPath, []byte("BEARER_TOKEN=test-token\nPORT=9900\n"), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Initial load failed: %v", err)
	}

	logger, _ := zap.NewDevelopment()
	cfg.SetLogger(logger)

	reloaded := false
	onReload := func(c *Config) error {
		reloaded = true
		return nil
	}
	err = cfg.WatchForChanges(onReload)
	if err != nil {
		t.Fatalf("WatchForChanges failed: %v", err)
	}

	// Atomic rename: write to temp, then rename
	time.Sleep(100 * time.Millisecond)
	tmpFile := filepath.Join(tmpDir, ".env.tmp")
	os.WriteFile(tmpFile, []byte("BEARER_TOKEN=test-token\nPORT=8080\n"), 0644)
	os.Rename(tmpFile, envPath)

	time.Sleep(3 * time.Second)

	// Process reload on service event loop
	for i := 0; i < 10; i++ {
		if cfg.ProcessReload(onReload) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	if !reloaded {
		t.Error("Config should have been reloaded after atomic rename")
	}
}

func TestHotReload_ZeroKeys(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	os.WriteFile(envPath, []byte("BEARER_TOKEN=test-token\nNVIDIA_ENABLED=true\nNVIDIA_API_KEY_1=key1\n"), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Initial load failed: %v", err)
	}

	logger, _ := zap.NewDevelopment()
	cfg.SetLogger(logger)

	reloaded := false
	onReload := func(c *Config) error {
		reloaded = true
		return nil
	}
	err = cfg.WatchForChanges(onReload)
	if err != nil {
		t.Fatalf("WatchForChanges failed: %v", err)
	}

	// Remove all keys (but keep BEARER_TOKEN)
	time.Sleep(100 * time.Millisecond)
	os.WriteFile(envPath, []byte("BEARER_TOKEN=test-token\nNVIDIA_ENABLED=true\n"), 0644)

	time.Sleep(3 * time.Second)

	// Process reload on service event loop
	for i := 0; i < 10; i++ {
		if cfg.ProcessReload(onReload) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	if !reloaded {
		t.Error("Config should have been reloaded with zero keys")
	}
}

func TestProviderIsolation(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	envContent := `
BEARER_TOKEN=test-token
NVIDIA_ENABLED=true
NVIDIA_API_KEY_1=nvidia-key
NVIDIA_SOFT_LIMIT_RPM=30
NVIDIA_HARD_LIMIT_RPM=40

NOUS_ENABLED=true
NOUS_API_KEY_1=nous-key
NOUS_SOFT_LIMIT_RPM=50
NOUS_HARD_LIMIT_RPM=60

OPENROUTER_ENABLED=true
OPENROUTER_API_KEY_1=or-key
OPENROUTER_SOFT_LIMIT_RPM=100
OPENROUTER_HARD_LIMIT_RPM=120
`
	os.WriteFile(envPath, []byte(envContent), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	nvidia := cfg.GetProvider("nvidia")
	nous := cfg.GetProvider("nous")
	openrouter := cfg.GetProvider("openrouter")

	if nvidia.SoftLimitRPM != 30 || nvidia.HardLimitRPM != 60 {
		t.Errorf("NVIDIA limits not isolated: %d/%d", nvidia.SoftLimitRPM, nvidia.HardLimitRPM)
	}
	if nous.SoftLimitRPM != 50 || nous.HardLimitRPM != 60 {
		t.Errorf("NOUS limits not isolated: %d/%d", nous.SoftLimitRPM, nous.HardLimitRPM)
	}
	if openrouter.SoftLimitRPM != 100 || openrouter.HardLimitRPM != 120 {
		t.Errorf("OpenRouter limits not isolated: %d/%d", openrouter.SoftLimitRPM, openrouter.HardLimitRPM)
	}
}

func TestRestartOnlyFields(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	// These fields require restart (not hot-reloadable)
	// We test they are parsed correctly
	envContent := `
HOST=0.0.0.0
PORT=8080
DATA_DIR=/data
CONNECT_TIMEOUT_SEC=30
REQUEST_TIMEOUT_SEC=600
BEARER_TOKEN=secret
ADMIN_TOKEN=admin-secret
`
	os.WriteFile(envPath, []byte(envContent), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if cfg.Host != "0.0.0.0" {
		t.Errorf("HOST not parsed: %s", cfg.Host)
	}
	if cfg.Port != 8080 {
		t.Errorf("PORT not parsed: %d", cfg.Port)
	}
	if cfg.DataDir != "/data" {
		t.Errorf("DATA_DIR not parsed: %s", cfg.DataDir)
	}
	if cfg.ConnectTimeout != 30*time.Second {
		t.Errorf("CONNECT_TIMEOUT_SEC not parsed: %v", cfg.ConnectTimeout)
	}
	if cfg.RequestTimeout != 600*time.Second {
		t.Errorf("REQUEST_TIMEOUT_SEC not parsed: %v", cfg.RequestTimeout)
	}
	if cfg.BearerToken != "secret" {
		t.Errorf("BEARER_TOKEN not parsed: %s", cfg.BearerToken)
	}
	if cfg.AdminToken != "admin-secret" {
		t.Errorf("ADMIN_TOKEN not parsed: %s", cfg.AdminToken)
	}
}

func TestSnapshot_ImmutableCopy(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	os.WriteFile(envPath, []byte("BEARER_TOKEN=test-token\nPORT=9900\nNVIDIA_ENABLED=true\nNVIDIA_API_KEY_1=key1\n"), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	snap1 := cfg.Snapshot()
	snap2 := cfg.Snapshot()

	// Snapshots should be independent
	if snap1 == snap2 {
		t.Error("Snapshots should be different objects")
	}
	if snap1.Port != 9900 || snap2.Port != 9900 {
		t.Error("Snapshot port mismatch")
	}

	// Modify snapshot should not affect original
	snap1.Port = 8080
	if cfg.Port != 9900 {
		t.Error("Original config modified via snapshot")
	}

	// Provider configs should be deep copied
	snap1.Providers["nvidia"].SoftLimitRPM = 999
	if cfg.GetProvider("nvidia").SoftLimitRPM != 30 {
		t.Error("Original provider config modified via snapshot")
	}
}

func TestConstantTimeCompare(t *testing.T) {
	if !ConstantTimeCompare("test", "test") {
		t.Error("Equal strings should return true")
	}
	if ConstantTimeCompare("test", "wrong") {
		t.Error("Different strings should return false")
	}
	// Empty strings are equal (hmac.Equal returns true for two empty slices)
	if !ConstantTimeCompare("", "") {
		t.Error("Empty strings should be equal")
	}
	// Timing attack resistance: same length different content
	if ConstantTimeCompare("aaaa", "bbbb") {
		t.Error("Same length different content should return false")
	}
}

func TestHashKey(t *testing.T) {
	// Short key
	hash := HashKey("short")
	if hash != "****" {
		t.Errorf("Short key hash: expected ****, got %s", hash)
	}

	// Long key
	key := "sk-1234567890abcdef"
	hash = HashKey(key)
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

	// Same key should produce same hash
	hash2 := HashKey(key)
	if hash != hash2 {
		t.Error("Hash not deterministic")
	}

	// Different key should produce different hash
	hash3 := HashKey("sk-abcdef1234567890")
	if hash == hash3 {
		t.Error("Different keys produced same hash")
	}
	// Verify different key has different suffix
	if strings.Contains(hash3, "...cdef (") {
		t.Error("Different key should have different suffix")
	}
}

func TestGetEnvDuration(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")

	// Test duration parsing via Load
	os.WriteFile(envPath, []byte("BEARER_TOKEN=test-token\nCONNECT_TIMEOUT_SEC=30\nREQUEST_TIMEOUT_SEC=45\n"), 0644)

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if cfg.ConnectTimeout != 30*time.Second {
		t.Errorf("Expected ConnectTimeout 30s, got %v", cfg.ConnectTimeout)
	}
	if cfg.RequestTimeout != 45*time.Second {
		t.Errorf("Expected RequestTimeout 45s, got %v", cfg.RequestTimeout)
	}

	// Test integer seconds (no 's' suffix)
	os.WriteFile(envPath, []byte("BEARER_TOKEN=test-token\nCONNECT_TIMEOUT_SEC=60\n"), 0644)
	cfg, err = Load(envPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.ConnectTimeout != 60*time.Second {
		t.Errorf("Expected ConnectTimeout 60s (from integer), got %v", cfg.ConnectTimeout)
	}

	// Test default
	os.WriteFile(envPath, []byte("BEARER_TOKEN=test-token\n"), 0644)
	cfg, err = Load(envPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.ConnectTimeout != 30*time.Second {
		t.Errorf("Expected default ConnectTimeout 30s, got %v", cfg.ConnectTimeout)
	}
}

func TestWRAPPER_ENV_FILE(t *testing.T) {
	tmpDir := t.TempDir()
	envPath1 := filepath.Join(tmpDir, ".env")
	envPath2 := filepath.Join(tmpDir, ".env.override")

	os.WriteFile(envPath1, []byte("BEARER_TOKEN=test-token\nPORT=9900\n"), 0644)
	os.WriteFile(envPath2, []byte("BEARER_TOKEN=test-token\nPORT=8080\n"), 0644)

	os.Setenv("WRAPPER_ENV_FILE", envPath2)
	defer os.Unsetenv("WRAPPER_ENV_FILE")

	cfg, err := Load(envPath1)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if cfg.Port != 8080 {
		t.Errorf("WRAPPER_ENV_FILE not respected: expected 8080, got %d", cfg.Port)
	}
	if cfg.envPath != envPath2 {
		t.Errorf("envPath not updated to WRAPPER_ENV_FILE: %s", cfg.envPath)
	}
}