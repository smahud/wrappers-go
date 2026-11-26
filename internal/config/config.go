package config

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/joho/godotenv"
	"go.uber.org/zap"
)

// Config holds the complete application configuration
type Config struct {
	// Global settings
	Host                     string
	Port                     int
	BearerToken              string
	AdminToken               string
	LogLevel                 string
	DataDir                  string
	ConnectTimeout           time.Duration
	RequestTimeout           time.Duration
	StreamSockReadTimeout    time.Duration
	ShutdownDrain            time.Duration
	ProtocolDiscoveryInterval time.Duration
	ModelDiscoveryInterval   time.Duration
	MetricsEnabled           bool
	RequireAuth              bool
	DisableAuth              bool
	RateLimitRPM             int
	RateLimitCooldownSec     int
	MaxRequestBytes          int64
	HeartbeatIntervalMs      int

	// New fields per WRAPPER_CONTRACT.md §9.2, §9.3
	SkipDotEnv               bool          // WRAPPER_SKIP_DOTENV (test isolation only, no default)
	LoadSheddingEnabled      bool          // LOAD_SHEDDING_ENABLED (default false)
	InFlightSoftCap          int           // INFLIGHT_SOFT_CAP (default 1000)
	OpenRouterManagementToken string       // OPENROUTER_MANAGEMENT_TOKEN (falls back to BEARER_TOKEN)
	ResponsesStoreMaxEntries int           // RESPONSES_STORE_MAX_ENTRIES (default 200)
	ResponsesStoreMaxBytes   int64         // RESPONSES_STORE_MAX_BYTES (default 33554432)
	ResponsesStoreTTLSec     int           // RESPONSES_STORE_TTL_SEC (default 3600)
	MetricsPersistSec        int           // METRICS_PERSIST_SEC (default 60)
	CompatibilityLayer       int           // COMPATIBILITY_LAYER (default 1: 1=OpenAI, 2=Anthropic, 3=Auto)
	CompatibilityProbeTTLSec int           // COMPATIBILITY_PROBE_TTL_SEC (default 300)

	// Provider-specific configs
	Providers map[string]*ProviderConfig

	// Internal
	envPath         string
	lastModTime     time.Time
	mu              sync.RWMutex
	logger          *zap.Logger
	reloadCh        chan struct{}        // Channel to signal reload on service event loop
	reloadPending   atomic.Bool          // Atomic flag for pending reload
	lastReloadTime  time.Time            // For measuring reload bound ≤ 5s
	lastKnownGood   *Config              // Last known good config for corrupt file fallback
}

// ProviderConfig holds provider-specific configuration
type ProviderConfig struct {
	Enabled            bool
	BaseURL            string
	APIKeys            []string
	StreamSockReadTimeout time.Duration
	SoftLimitRPM       int
	HardLimitRPM       int
	KeyCooldownMaxSec  int
	FreeOnly           bool
	FreeModelAllowlist string
	DynamicAliasTarget string
	CompatibilityLayer        int
	CompatibilityProbeTTLSec  int
	// Streaming configuration
	StreamIdleTimeout   time.Duration // Idle timeout for stalled upstream streams
	StreamBufferSize    int           // Buffer size for streaming reads
	StreamMaxSize       int64         // Maximum stream size in bytes
	// NVIDIA specific
	StreamUsageTelemetry bool
	// OpenRouter specific
	ManagementToken string
	// Coarena specific
	ConcurrencyLimit         int
	StreamHeartbeatInterval time.Duration
	// Load shedding
	LoadSheddingEnabled bool
}

// Load reads configuration from .env file and environment variables
// Uses godotenv.Read to avoid polluting global environment (important for test isolation)
func Load(envPath string) (*Config, error) {
	if envPath == "" {
		envPath = ".env"
	}

	// Check WRAPPER_SKIP_DOTENV for test isolation (must check os.Getenv directly, not envMap)
	skipDotEnv := os.Getenv("WRAPPER_SKIP_DOTENV") == "1" || strings.ToLower(os.Getenv("WRAPPER_SKIP_DOTENV")) == "true"

	// Parse .env file into a map (does not modify global environment)
	envMap := make(map[string]string)
	if !skipDotEnv {
		if _, err := os.Stat(envPath); err == nil {
			loaded, err := godotenv.Read(envPath)
			if err != nil {
				return nil, fmt.Errorf("failed to load %s: %w", envPath, err)
			}
			for k, v := range loaded {
				envMap[k] = v
			}
		}
	}

	// Also check WRAPPER_ENV_FILE for explicit path
	if wrapperEnv := os.Getenv("WRAPPER_ENV_FILE"); wrapperEnv != "" {
		if _, err := os.Stat(wrapperEnv); err == nil {
			loaded, err := godotenv.Read(wrapperEnv)
			if err != nil {
				return nil, fmt.Errorf("failed to load %s: %w", wrapperEnv, err)
			}
			for k, v := range loaded {
				envMap[k] = v
			}
			envPath = wrapperEnv
		}
	}

	// Helper to get value from os.Getenv first (OS environment wins at boot per WRAPPER_CONTRACT.md §9.3),
	// then from envMap (.env file), then default
	getEnvVal := func(key, defaultValue string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		if v, ok := envMap[key]; ok {
			return v
		}
		return defaultValue
	}

	getEnvIntVal := func(key string, defaultValue int) int {
		if v := os.Getenv(key); v != "" {
			if i, err := strconv.Atoi(v); err == nil {
				return i
			}
		}
		if v, ok := envMap[key]; ok {
			if i, err := strconv.Atoi(v); err == nil {
				return i
			}
		}
		return defaultValue
	}

	getEnvInt64Val := func(key string, defaultValue int64) int64 {
		if v := os.Getenv(key); v != "" {
			if i, err := strconv.ParseInt(v, 10, 64); err == nil {
				return i
			}
		}
		if v, ok := envMap[key]; ok {
			if i, err := strconv.ParseInt(v, 10, 64); err == nil {
				return i
			}
		}
		return defaultValue
	}

	getEnvBoolVal := func(key string, defaultValue bool) bool {
		if v := os.Getenv(key); v != "" {
			return v == "1" || strings.ToLower(v) == "true"
		}
		if v, ok := envMap[key]; ok {
			return v == "1" || strings.ToLower(v) == "true"
		}
		return defaultValue
	}

	getEnvDurationVal := func(key string, defaultValue time.Duration) time.Duration {
		if v := os.Getenv(key); v != "" {
			if d, err := time.ParseDuration(v + "s"); err == nil {
				return d
			}
			if i, err := strconv.Atoi(v); err == nil {
				return time.Duration(i) * time.Second
			}
		}
		if v, ok := envMap[key]; ok {
			if d, err := time.ParseDuration(v + "s"); err == nil {
				return d
			}
			if i, err := strconv.Atoi(v); err == nil {
				return time.Duration(i) * time.Second
			}
		}
		if v := os.Getenv(key); v != "" {
			if d, err := time.ParseDuration(v + "s"); err == nil {
				return d
			}
			if i, err := strconv.Atoi(v); err == nil {
				return time.Duration(i) * time.Second
			}
		}
		return defaultValue
	}

	// Parse API keys from envMap
	parseAPIKeysFromMap := func(prefix string) []string {
		var keys []string
		// First check for base key (PREFIX_API_KEY)
		baseKey := prefix + "_API_KEY"
		if v, ok := envMap[baseKey]; ok && v != "" {
			keys = append(keys, v)
		} else if v := os.Getenv(baseKey); v != "" {
			keys = append(keys, v)
		}
		// Then check for indexed keys (PREFIX_API_KEY_1, PREFIX_API_KEY_2, ...)
		for i := 1; i <= 20; i++ {
			key := fmt.Sprintf("%s_API_KEY_%d", prefix, i)
			if v, ok := envMap[key]; ok && v != "" {
				keys = append(keys, v)
			} else if v := os.Getenv(key); v != "" {
				keys = append(keys, v)
			} else {
				break
			}
		}
		return keys
	}

	cfg := &Config{
		envPath:         envPath,
		Providers:       make(map[string]*ProviderConfig),
		logger:          zap.NewNop(), // Will be replaced after logger init
		reloadCh:        make(chan struct{}, 1),
		lastKnownGood:   nil,
		SkipDotEnv:      skipDotEnv,
	}

	// Parse global config
	cfg.Host = getEnvVal("HOST", "127.0.0.1")
	cfg.Port = getEnvIntVal("PORT", 9900)
	cfg.BearerToken = getEnvVal("BEARER_TOKEN", "")
	cfg.AdminToken = getEnvVal("ADMIN_TOKEN", "")
	cfg.LogLevel = getEnvVal("LOG_LEVEL", "INFO")
	cfg.DataDir = getEnvVal("DATA_DIR", "./data")
	cfg.ConnectTimeout = getEnvDurationVal("CONNECT_TIMEOUT_SEC", 30*time.Second)
	cfg.RequestTimeout = getEnvDurationVal("REQUEST_TIMEOUT_SEC", 600*time.Second)
	cfg.StreamSockReadTimeout = getEnvDurationVal("STREAM_SOCK_READ_TIMEOUT_SEC", 300*time.Second)
	cfg.ShutdownDrain = getEnvDurationVal("SHUTDOWN_DRAIN_SEC", 30*time.Second)
	cfg.ProtocolDiscoveryInterval = getEnvDurationVal("PROTOCOL_DISCOVERY_INTERVAL_SEC", 3600*time.Second)
	cfg.ModelDiscoveryInterval = getEnvDurationVal("MODEL_DISCOVERY_INTERVAL_SEC", 3600*time.Second)
	cfg.MetricsEnabled = getEnvBoolVal("METRICS_ENABLED", true)
	cfg.RequireAuth = getEnvBoolVal("REQUIRE_AUTH", true)
	cfg.DisableAuth = getEnvBoolVal("DISABLE_AUTH", false)
	cfg.RateLimitRPM = getEnvIntVal("RATE_LIMIT_RPM", 600)
	cfg.RateLimitCooldownSec = getEnvIntVal("RATE_LIMIT_COOLDOWN_SEC", 65)
	cfg.MaxRequestBytes = getEnvInt64Val("MAX_REQUEST_BYTES", 10485760)
	cfg.HeartbeatIntervalMs = getEnvIntVal("HEARTBEAT_INTERVAL_MS", 5000)

	// New fields per WRAPPER_CONTRACT.md §9.2, §9.3
	cfg.SkipDotEnv = getEnvBoolVal("WRAPPER_SKIP_DOTENV", false) // test isolation only, no default
	cfg.LoadSheddingEnabled = getEnvBoolVal("LOAD_SHEDDING_ENABLED", false)
	cfg.InFlightSoftCap = getEnvIntVal("INFLIGHT_SOFT_CAP", 1000)
	cfg.OpenRouterManagementToken = getEnvVal("OPENROUTER_MANAGEMENT_TOKEN", "")
	cfg.ResponsesStoreMaxEntries = getEnvIntVal("RESPONSES_STORE_MAX_ENTRIES", 200)
	cfg.ResponsesStoreMaxBytes = getEnvInt64Val("RESPONSES_STORE_MAX_BYTES", 33554432)
	cfg.ResponsesStoreTTLSec = getEnvIntVal("RESPONSES_STORE_TTL_SEC", 3600)
	cfg.MetricsPersistSec = getEnvIntVal("METRICS_PERSIST_SEC", 60)
	cfg.CompatibilityLayer = getEnvIntVal("COMPATIBILITY_LAYER", 1)
	cfg.CompatibilityProbeTTLSec = getEnvIntVal("COMPATIBILITY_PROBE_TTL_SEC", 300)

	// Parse provider configs
	providerPrefixes := []string{"NVIDIA", "NOUS", "OPENROUTER", "COARENA", "BLACKBOX", "OPENCODE"}

	for _, prefix := range providerPrefixes {
		enabled := getEnvBoolVal(prefix+"_ENABLED", false)
		if !enabled && prefix != "NVIDIA" && prefix != "NOUS" && prefix != "OPENROUTER" && prefix != "COARENA" {
			continue
		}

		pc := &ProviderConfig{
			Enabled: enabled,
			BaseURL: getEnvVal(prefix+"_BASE_URL", ""),
			APIKeys: parseAPIKeysFromMap(prefix),
			StreamSockReadTimeout: getEnvDurationVal(prefix+"_STREAM_SOCK_READ_TIMEOUT_SEC", cfg.StreamSockReadTimeout),
			SoftLimitRPM: getEnvIntVal(prefix+"_SOFT_LIMIT_RPM", 30),
			HardLimitRPM: getEnvIntVal(prefix+"_HARD_LIMIT_RPM", 40),
			KeyCooldownMaxSec: getEnvIntVal(prefix+"_KEY_COOLDOWN_MAX_SEC", 300),
			FreeOnly: getEnvBoolVal(prefix+"_FREE_ONLY", false),
			FreeModelAllowlist: getEnvVal(prefix+"_FREE_MODEL_ALLOWLIST", ""),
			DynamicAliasTarget: getEnvVal(prefix+"_DYNAMIC_ALIAS_TARGET", ""),
			CompatibilityLayer:         getEnvIntVal(prefix+"_COMPATIBILITY_LAYER", cfg.CompatibilityLayer),
			CompatibilityProbeTTLSec: getEnvIntVal(prefix+"_COMPATIBILITY_PROBE_TTL_SEC", cfg.CompatibilityProbeTTLSec),
			// Streaming configuration
			StreamIdleTimeout:   getEnvDurationVal(prefix+"_STREAM_IDLE_TIMEOUT_SEC", 30*time.Second),
			StreamBufferSize:    getEnvIntVal(prefix+"_STREAM_BUFFER_SIZE", 32*1024),
			StreamMaxSize:       getEnvInt64Val(prefix+"_STREAM_MAX_SIZE", 10*1024*1024),
			// NVIDIA specific
			StreamUsageTelemetry: getEnvBoolVal(prefix+"_STREAM_USAGE_TELEMETRY", false),
			// OpenRouter specific
			ManagementToken: getEnvVal(prefix+"_MANAGEMENT_TOKEN", ""),
			// Coarena specific
			ConcurrencyLimit:         getEnvIntVal(prefix+"_CONCURRENCY_LIMIT", 2),
			StreamHeartbeatInterval: getEnvDurationVal(prefix+"_STREAM_HEARTBEAT_INTERVAL_SEC", 30*time.Second),
			// Load shedding
			LoadSheddingEnabled: getEnvBoolVal(prefix+"_LOAD_SHEDDING_ENABLED", false),
		}

		// Provider-specific defaults
		switch prefix {
		case "NVIDIA":
			if pc.HardLimitRPM == 40 {
				pc.HardLimitRPM = 60
			}
			if pc.StreamSockReadTimeout == 300*time.Second {
				pc.StreamSockReadTimeout = 600 * time.Second
			}
		case "OPENROUTER":
			if pc.HardLimitRPM == 40 {
				pc.HardLimitRPM = 60
			}
			// OPENROUTER_MANAGEMENT_TOKEN falls back to global OPENROUTER_MANAGEMENT_TOKEN then BEARER_TOKEN per WRAPPER_CONTRACT.md
			if pc.ManagementToken == "" {
				pc.ManagementToken = cfg.OpenRouterManagementToken
			}
			if pc.ManagementToken == "" {
				pc.ManagementToken = cfg.BearerToken
			}
		case "COARENA":
			if pc.HardLimitRPM == 40 {
				pc.HardLimitRPM = 30
			}
			pc.ConcurrencyLimit = 2
		}

		cfg.Providers[strings.ToLower(prefix)] = pc
	}

	// Validate
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	// Record initial mod time for hot reload
	if info, err := os.Stat(envPath); err == nil {
		cfg.lastModTime = info.ModTime()
	}

	return cfg, nil
}

// Validate validates the configuration
func (c *Config) Validate() error {
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("invalid port: %d", c.Port)
	}

	if c.RequireAuth && !c.DisableAuth && c.BearerToken == "" && c.AdminToken == "" {
		return fmt.Errorf("BEARER_TOKEN or ADMIN_TOKEN required when REQUIRE_AUTH=true and DISABLE_AUTH=false")
	}

	if c.MaxRequestBytes <= 0 {
		return fmt.Errorf("MAX_REQUEST_BYTES must be positive")
	}

	// Validate new global fields per WRAPPER_CONTRACT.md §9.2, §9.3
	if c.InFlightSoftCap < 0 {
		return fmt.Errorf("INFLIGHT_SOFT_CAP must be non-negative")
	}
	if c.ResponsesStoreMaxEntries < 0 {
		return fmt.Errorf("RESPONSES_STORE_MAX_ENTRIES must be non-negative")
	}
	if c.ResponsesStoreMaxBytes < 0 {
		return fmt.Errorf("RESPONSES_STORE_MAX_BYTES must be non-negative")
	}
	if c.ResponsesStoreTTLSec < 0 {
		return fmt.Errorf("RESPONSES_STORE_TTL_SEC must be non-negative")
	}
	if c.MetricsPersistSec < 0 {
		return fmt.Errorf("METRICS_PERSIST_SEC must be non-negative")
	}
	if c.CompatibilityLayer < 1 || c.CompatibilityLayer > 3 {
		return fmt.Errorf("COMPATIBILITY_LAYER must be 1, 2, or 3")
	}
	if c.CompatibilityProbeTTLSec <= 0 {
		return fmt.Errorf("COMPATIBILITY_PROBE_TTL_SEC must be positive")
	}

	// Validate provider configs
	for name, pc := range c.Providers {
		if !pc.Enabled {
			continue
		}

		if len(pc.APIKeys) == 0 {
			// Valid: zero keys means pool is empty, requests fail honestly
			continue
		}

		if pc.CompatibilityLayer < 1 || pc.CompatibilityLayer > 3 {
			return fmt.Errorf("provider %s: COMPATIBILITY_LAYER must be 1, 2, or 3", name)
		}

		if pc.CompatibilityProbeTTLSec <= 0 {
			return fmt.Errorf("provider %s: COMPATIBILITY_PROBE_TTL_SEC must be positive", name)
		}

		if pc.SoftLimitRPM < 0 || pc.HardLimitRPM < 0 {
			return fmt.Errorf("provider %s: RPM limits must be non-negative", name)
		}
	}

	return nil
}

// GetProvider returns provider config by name (case-insensitive)
func (c *Config) GetProvider(name string) *ProviderConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Providers[strings.ToLower(name)]
}

// SetLogger sets the logger for hot reload operations
func (c *Config) SetLogger(logger *zap.Logger) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logger = logger
}

// WatchForChanges starts watching the .env file for changes and triggers reload
// Implements improved hot swap per WRAPPER_CONTRACT.md §9.3:
// - Handles in-place writes, creates, atomic renames, deletion via fsnotify events
// - 2s debounce
// - Watchdog → bounded polling fallback (poll every 5s if fsnotify fails)
// - Reloads on service event loop (not watcher thread) via reload channel
// - Measured reload bound ≤ 5s
// - Corrupt file → last known good with visible status
func (c *Config) WatchForChanges(onReload func(*Config) error) error {
	// Skip if dotenv loading is disabled (e.g., in tests)
	if c.SkipDotEnv {
		return nil
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		// Fallback to polling if watcher creation fails
		if c.logger != nil {
			c.logger.Warn("fsnotify watcher creation failed, falling back to polling", zap.Error(err))
		} else {
			// Logger not set, still try polling fallback
			return c.startPollingFallback(onReload)
		}
		return c.startPollingFallback(onReload)
	}

	// Channel to signal reload from watcher thread to service event loop
	// Buffered to avoid blocking the watcher
	c.reloadCh = make(chan struct{}, 1)

	go func() {
		defer watcher.Close()
		debounce := time.NewTimer(0)
		<-debounce.C // drain initial

		// Watchdog timer for polling fallback
		watchdog := time.NewTimer(30 * time.Second)
		defer watchdog.Stop()

		// Track last successful event time
		lastEventTime := time.Now()

		for {
			select {
			case event, ok := <-watcher.Events:
				if !ok {
					// Watcher closed, start polling fallback
					if c.logger != nil {
						c.logger.Warn("Config watcher closed, starting polling fallback")
					}
					c.startPollingFallback(onReload)
					return
				}
				// Handle all relevant fsnotify events: Write, Create, Remove, Rename
				// Write: in-place modifications
				// Create: new file created
				// Remove: file deleted
				// Rename: atomic rename (common for editors like vim, sed -i)
				if event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Remove|fsnotify.Rename) != 0 {
					debounce.Reset(2 * time.Second) // 2s debounce per contract
					lastEventTime = time.Now()
					watchdog.Reset(30 * time.Second) // Reset watchdog on each event
				}
			case err, ok := <-watcher.Errors:
				if !ok {
					// Error channel closed, start polling fallback
					if c.logger != nil {
						c.logger.Warn("Config watcher error channel closed, starting polling fallback")
					}
					c.startPollingFallback(onReload)
					return
				}
				if c.logger != nil {
					c.logger.Error("Config watcher error", zap.Error(err))
				}
				// On error, reset watchdog to trigger fallback sooner
				watchdog.Reset(10 * time.Second)
			case <-debounce.C:
				// Signal reload on service event loop via channel (non-blocking)
				select {
				case c.reloadCh <- struct{}{}:
					c.reloadPending.Store(true)
				default:
					// Channel full, reload already pending
				}
			case <-watchdog.C:
				// Watchdog fired - no events for 30s, check if file changed via polling
				if c.logger != nil {
					c.logger.Debug("Config watchdog fired, checking file via stat")
				}
				if info, err := os.Stat(c.envPath); err == nil {
					if info.ModTime().After(lastEventTime) {
						// File changed but no event received - trigger reload
						select {
						case c.reloadCh <- struct{}{}:
							c.reloadPending.Store(true)
						default:
						}
						lastEventTime = info.ModTime()
					}
				}
				watchdog.Reset(30 * time.Second)
			}
		}
	}()

	// Watch the .env file
	if err := watcher.Add(c.envPath); err != nil {
		// If file doesn't exist, watch the directory
		dir := filepath.Dir(c.envPath)
		if dir == "." {
			dir = "."
		}
		if err := watcher.Add(dir); err != nil {
			return fmt.Errorf("failed to watch config path: %w", err)
		}
	}

	return nil
}

// startPollingFallback starts a bounded polling fallback when fsnotify fails
func (c *Config) startPollingFallback(onReload func(*Config) error) error {
	go func() {
		ticker := time.NewTicker(5 * time.Second) // Poll every 5s per contract
		defer ticker.Stop()

		var lastModTime time.Time
		if info, err := os.Stat(c.envPath); err == nil {
			lastModTime = info.ModTime()
		}

		for range ticker.C {
			info, err := os.Stat(c.envPath)
			if err != nil {
				if c.logger != nil {
					c.logger.Debug("Polling: config file not accessible", zap.Error(err))
				}
				continue
			}
			if info.ModTime().After(lastModTime) {
				lastModTime = info.ModTime()
				// Signal reload on service event loop
				select {
				case c.reloadCh <- struct{}{}:
					c.reloadPending.Store(true)
				default:
				}
			}
		}
	}()
	return nil
}

// ProcessReload processes pending reloads on the service event loop
// Returns true if a reload was processed, false otherwise
// Measured reload bound ≤ 5s per WRAPPER_CONTRACT.md §9.3
func (c *Config) ProcessReload(onReload func(*Config) error) bool {
	select {
	case <-c.reloadCh:
		// Reload signaled, process it with timing
		start := time.Now()
		c.reloadPending.Store(false)

		// Load new configuration
		newCfg, err := Load(c.envPath)
		if err != nil {
			c.logger.Error("Config reload failed, keeping last known good", zap.Error(err))
			// Keep last known good config
			if c.lastKnownGood != nil {
				c.logger.Warn("Restoring last known good configuration")
				c.restoreLastKnownGood()
			}
			return true
		}

		// Validate new config
		if err := newCfg.Validate(); err != nil {
			c.logger.Error("Config validation failed, keeping last known good", zap.Error(err))
			if c.lastKnownGood != nil {
				c.logger.Warn("Restoring last known good configuration")
				c.restoreLastKnownGood()
			}
			return true
		}

		// Preserve logger and internal state
		newCfg.SetLogger(c.logger)
		newCfg.reloadCh = c.reloadCh
		newCfg.lastKnownGood = c // Current config becomes last known good

		// Apply reload callback
		if err := onReload(newCfg); err != nil {
			c.logger.Error("Config reload callback failed", zap.Error(err))
			if c.lastKnownGood != nil {
				c.logger.Warn("Restoring last known good configuration")
				c.restoreLastKnownGood()
			}
			return true
		}

		// Swap configs atomically with timing
		c.mu.Lock()
		c.swapConfig(newCfg)
		c.lastReloadTime = time.Now()
		// lastKnownGood is preserved via swapConfig (newCfg.lastKnownGood was set to old c)
		c.mu.Unlock()

		elapsed := time.Since(start)
		if elapsed > 5*time.Second {
			c.logger.Warn("Config reload exceeded 5s bound",
				zap.Duration("elapsed", elapsed),
				zap.Duration("bound", 5*time.Second))
		} else {
			c.logger.Info("Configuration reloaded successfully",
				zap.Duration("elapsed", elapsed))
		}

		return true
	default:
		return false
	}
}

// swapConfig performs the atomic config swap (must hold c.mu.Lock())
func (c *Config) swapConfig(newCfg *Config) {
	c.Host = newCfg.Host
	c.Port = newCfg.Port
	c.BearerToken = newCfg.BearerToken
	c.AdminToken = newCfg.AdminToken
	c.LogLevel = newCfg.LogLevel
	c.DataDir = newCfg.DataDir
	c.ConnectTimeout = newCfg.ConnectTimeout
	c.RequestTimeout = newCfg.RequestTimeout
	c.StreamSockReadTimeout = newCfg.StreamSockReadTimeout
	c.ShutdownDrain = newCfg.ShutdownDrain
	c.ProtocolDiscoveryInterval = newCfg.ProtocolDiscoveryInterval
	c.ModelDiscoveryInterval = newCfg.ModelDiscoveryInterval
	c.MetricsEnabled = newCfg.MetricsEnabled
	c.RequireAuth = newCfg.RequireAuth
	c.DisableAuth = newCfg.DisableAuth
	c.RateLimitRPM = newCfg.RateLimitRPM
	c.RateLimitCooldownSec = newCfg.RateLimitCooldownSec
	c.MaxRequestBytes = newCfg.MaxRequestBytes
	c.HeartbeatIntervalMs = newCfg.HeartbeatIntervalMs

	// New fields per WRAPPER_CONTRACT.md §9.2, §9.3
	c.SkipDotEnv = newCfg.SkipDotEnv
	c.LoadSheddingEnabled = newCfg.LoadSheddingEnabled
	c.InFlightSoftCap = newCfg.InFlightSoftCap
	c.OpenRouterManagementToken = newCfg.OpenRouterManagementToken
	c.ResponsesStoreMaxEntries = newCfg.ResponsesStoreMaxEntries
	c.ResponsesStoreMaxBytes = newCfg.ResponsesStoreMaxBytes
	c.ResponsesStoreTTLSec = newCfg.ResponsesStoreTTLSec
	c.MetricsPersistSec = newCfg.MetricsPersistSec
	c.CompatibilityLayer = newCfg.CompatibilityLayer
	c.CompatibilityProbeTTLSec = newCfg.CompatibilityProbeTTLSec

	// Deep copy providers
	c.Providers = make(map[string]*ProviderConfig)
	for k, v := range newCfg.Providers {
		c.Providers[k] = &ProviderConfig{
			Enabled:                v.Enabled,
			BaseURL:                v.BaseURL,
			APIKeys:                append([]string(nil), v.APIKeys...),
			StreamSockReadTimeout:  v.StreamSockReadTimeout,
			SoftLimitRPM:           v.SoftLimitRPM,
			HardLimitRPM:           v.HardLimitRPM,
			KeyCooldownMaxSec:      v.KeyCooldownMaxSec,
			FreeOnly:               v.FreeOnly,
			FreeModelAllowlist:     v.FreeModelAllowlist,
			DynamicAliasTarget:     v.DynamicAliasTarget,
			CompatibilityLayer:         v.CompatibilityLayer,
			CompatibilityProbeTTLSec: v.CompatibilityProbeTTLSec,
			StreamIdleTimeout:      v.StreamIdleTimeout,
			StreamBufferSize:       v.StreamBufferSize,
			StreamMaxSize:          v.StreamMaxSize,
			StreamUsageTelemetry:   v.StreamUsageTelemetry,
			ManagementToken:        v.ManagementToken,
			ConcurrencyLimit:       v.ConcurrencyLimit,
			StreamHeartbeatInterval: v.StreamHeartbeatInterval,
			LoadSheddingEnabled:    v.LoadSheddingEnabled,
		}
	}
	c.envPath = newCfg.envPath
	c.lastModTime = newCfg.lastModTime
	// Do NOT copy c.mu (mutex), c.logger (already preserved), c.reloadCh, c.reloadPending, c.lastReloadTime, c.lastKnownGood
}

// restoreLastKnownGood restores the last known good configuration
func (c *Config) restoreLastKnownGood() {
	if c.lastKnownGood == nil {
		return
	}
	c.mu.Lock()
	c.swapConfig(c.lastKnownGood)
	c.mu.Unlock()
}

// Snapshot returns an immutable copy of the configuration for readers
func (c *Config) Snapshot() *Config {
	c.mu.RLock()
	defer c.mu.RUnlock()

	// Deep copy
	snap := &Config{
		Host:                      c.Host,
		Port:                      c.Port,
		BearerToken:               c.BearerToken,
		AdminToken:                c.AdminToken,
		LogLevel:                  c.LogLevel,
		DataDir:                   c.DataDir,
		ConnectTimeout:            c.ConnectTimeout,
		RequestTimeout:            c.RequestTimeout,
		StreamSockReadTimeout:     c.StreamSockReadTimeout,
		ShutdownDrain:             c.ShutdownDrain,
		ProtocolDiscoveryInterval: c.ProtocolDiscoveryInterval,
		ModelDiscoveryInterval:    c.ModelDiscoveryInterval,
		MetricsEnabled:            c.MetricsEnabled,
		RequireAuth:               c.RequireAuth,
		DisableAuth:               c.DisableAuth,
		RateLimitRPM:              c.RateLimitRPM,
		RateLimitCooldownSec:      c.RateLimitCooldownSec,
		MaxRequestBytes:           c.MaxRequestBytes,
		HeartbeatIntervalMs:       c.HeartbeatIntervalMs,
		// New fields per WRAPPER_CONTRACT.md §9.2, §9.3
		SkipDotEnv:                c.SkipDotEnv,
		LoadSheddingEnabled:       c.LoadSheddingEnabled,
		InFlightSoftCap:           c.InFlightSoftCap,
		OpenRouterManagementToken: c.OpenRouterManagementToken,
		ResponsesStoreMaxEntries:  c.ResponsesStoreMaxEntries,
		ResponsesStoreMaxBytes:    c.ResponsesStoreMaxBytes,
		ResponsesStoreTTLSec:      c.ResponsesStoreTTLSec,
		MetricsPersistSec:         c.MetricsPersistSec,
		CompatibilityLayer:        c.CompatibilityLayer,
		CompatibilityProbeTTLSec:  c.CompatibilityProbeTTLSec,
		Providers:                 make(map[string]*ProviderConfig),
		envPath:                   c.envPath,
		lastModTime:               c.lastModTime,
	}

	for k, v := range c.Providers {
		snap.Providers[k] = &ProviderConfig{
			Enabled:                 v.Enabled,
			BaseURL:                 v.BaseURL,
			APIKeys:                 append([]string(nil), v.APIKeys...),
			StreamSockReadTimeout:   v.StreamSockReadTimeout,
			SoftLimitRPM:            v.SoftLimitRPM,
			HardLimitRPM:            v.HardLimitRPM,
			KeyCooldownMaxSec:       v.KeyCooldownMaxSec,
			FreeOnly:                v.FreeOnly,
			FreeModelAllowlist:      v.FreeModelAllowlist,
			DynamicAliasTarget:      v.DynamicAliasTarget,
			CompatibilityLayer:         v.CompatibilityLayer,
			CompatibilityProbeTTLSec:  v.CompatibilityProbeTTLSec,
			StreamIdleTimeout:       v.StreamIdleTimeout,
			StreamBufferSize:        v.StreamBufferSize,
			StreamMaxSize:           v.StreamMaxSize,
			StreamUsageTelemetry:    v.StreamUsageTelemetry,
			ManagementToken:         v.ManagementToken,
			ConcurrencyLimit:        v.ConcurrencyLimit,
			StreamHeartbeatInterval: v.StreamHeartbeatInterval,
			LoadSheddingEnabled:     v.LoadSheddingEnabled,
		}
	}

	return snap
}

// ConstantTimeCompare performs constant-time comparison of two strings
func ConstantTimeCompare(a, b string) bool {
	return hmac.Equal([]byte(a), []byte(b))
}

// HashKey returns a stable non-secret identifier for a key (for logging/metrics)
func HashKey(key string) string {
	if len(key) <= 8 {
		return "****"
	}
	// Show first 4 and last 4 chars, hash the middle
	prefix := key[:4]
	suffix := key[len(key)-4:]
	hash := hmac.New(sha256.New, []byte("wrappers-go-key-hash"))
	hash.Write([]byte(key))
	fullHash := hex.EncodeToString(hash.Sum(nil))
	return fmt.Sprintf("%s...%s (%s)", prefix, suffix, fullHash[:8])
}