package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/smahud/wrappers-go/internal/common"
	"github.com/smahud/wrappers-go/internal/compatibility"
	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/discovery"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/providers"
	"github.com/smahud/wrappers-go/internal/providers/coarena"
	"github.com/smahud/wrappers-go/internal/providers/frozen"
	"github.com/smahud/wrappers-go/internal/providers/nous"
	"github.com/smahud/wrappers-go/internal/providers/nvidia"
	"github.com/smahud/wrappers-go/internal/providers/openrouter"
	"github.com/smahud/wrappers-go/internal/registry"
	"github.com/smahud/wrappers-go/internal/storage"
	"github.com/smahud/wrappers-go/internal/streaming"
	"github.com/smahud/wrappers-go/internal/telemetry"
	"go.uber.org/zap"
)

var (
	requestCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_requests_total",
		Help: "Total number of requests",
	}, []string{"provider", "surface", "method", "status"})

	requestDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gateway_request_duration_seconds",
		Help:    "Request duration in seconds",
		Buckets: prometheus.DefBuckets,
	}, []string{"provider", "surface"})

	inFlightStreams = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gateway_inflight_streams",
		Help: "Number of in-flight streaming requests",
	}, []string{"provider"})

	keyPoolSize = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gateway_key_pool_size",
		Help: "Number of keys in pool",
	}, []string{"provider", "status"})

	discoveryCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_discovery_total",
		Help: "Total number of discovery operations",
	}, []string{"provider", "result"})

	planCacheHits = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_plan_cache_hits_total",
		Help: "Number of route plan cache hits",
	}, []string{"provider"})

	planCacheMisses = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_plan_cache_misses_total",
		Help: "Number of route plan cache misses",
	}, []string{"provider"})

	translationCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_translation_total",
		Help: "Total number of translations performed",
	}, []string{"provider", "from", "to", "status"})

	responseStoreOps = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_response_store_ops_total",
		Help: "Response store operations",
	}, []string{"operation", "status"})
)

// Gateway is the main HTTP gateway
type Gateway struct {
	config        *config.Config
	logger        *zap.Logger
	metrics       *telemetry.Metrics
	router        *gin.Engine
	providers     map[string]providers.Provider
	keyPools      map[string]*keypool.Pool
	discovery     *discovery.Manager
	registry      *registry.Registry
	planCache     *discovery.PlanCache
	translator    *compatibility.Translator
	responseStore *storage.ResponseStore
	shutdownCh    chan struct{}
	drainWG       sync.WaitGroup
	inFlight      atomic.Int64

	// Task registry for background goroutines
	taskRegistry sync.WaitGroup
	taskCtx      context.Context
	taskCancel   context.CancelFunc

	// Rate limiting
	rateLimitMu  sync.Mutex
	rateLimiters map[string]*rateLimiter

	// Reload coordination
	reloadCh       chan struct{} // Channel to signal reload on service event loop
	reloadPending  atomic.Bool   // Atomic flag for pending reload
	lastReloadTime time.Time     // For measuring reload bound ≤ 5s

	// Response store config (for detecting changes)
	responseStoreMaxEntries int
	responseStoreMaxBytes   int64
	responseStoreTTL        time.Duration

	// Load shedding config
	loadSheddingEnabled bool
	inFlightSoftCap     int

	// Compatibility config
	compatibilityLayer       int
	compatibilityProbeTTLSec int
}

// rateLimiter implements a token bucket rate limiter with cooldown
type rateLimiter struct {
	mu            sync.Mutex
	tokens        float64
	maxTokens     float64
	refillRate    float64 // tokens per second
	lastRefill    time.Time
	cooldownUntil time.Time
	cooldownSec   int
}

func newRateLimiter(rpm, cooldownSec int) *rateLimiter {
	return &rateLimiter{
		tokens:      float64(rpm),
		maxTokens:   float64(rpm),
		refillRate:  float64(rpm) / 60.0,
		lastRefill:  time.Now(),
		cooldownSec: cooldownSec,
	}
}

func (rl *rateLimiter) Allow() bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()

	// Check if in cooldown
	if !rl.cooldownUntil.IsZero() && now.Before(rl.cooldownUntil) {
		return false
	}

	// Refill tokens
	elapsed := now.Sub(rl.lastRefill).Seconds()
	rl.tokens = math.Min(rl.maxTokens, rl.tokens+elapsed*rl.refillRate)
	rl.lastRefill = now

	if rl.tokens >= 1.0 {
		rl.tokens -= 1.0
		return true
	}

	// Trigger cooldown
	rl.cooldownUntil = now.Add(time.Duration(rl.cooldownSec) * time.Second)
	return false
}

func (rl *rateLimiter) Remaining() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	elapsed := now.Sub(rl.lastRefill).Seconds()
	tokens := math.Min(rl.maxTokens, rl.tokens+elapsed*rl.refillRate)
	return int(tokens)
}

// New creates a new Gateway
func New(cfg *config.Config, logger *zap.Logger, metrics *telemetry.Metrics) (*Gateway, error) {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(cors.Default())
	router.Use(requestIDMiddleware())
	router.Use(processTimeMiddleware())
	router.Use(metricsMiddleware())

	// Initialize response store config from config
	respStoreMaxEntries := cfg.ResponsesStoreMaxEntries
	if respStoreMaxEntries <= 0 {
		respStoreMaxEntries = 200 // default per WRAPPER_CONTRACT.md
	}
	respStoreMaxBytes := cfg.ResponsesStoreMaxBytes
	if respStoreMaxBytes <= 0 {
		respStoreMaxBytes = 32 * 1024 * 1024 // 32MB default
	}
	respStoreTTL := time.Duration(cfg.ResponsesStoreTTLSec) * time.Second
	if respStoreTTL <= 0 {
		respStoreTTL = 3600 * time.Second // 1 hour default
	}

	// Load shedding config
	loadSheddingEnabled := cfg.LoadSheddingEnabled
	inFlightSoftCap := cfg.InFlightSoftCap
	if inFlightSoftCap <= 0 {
		inFlightSoftCap = 1000 // default per WRAPPER_CONTRACT.md
	}

	// Compatibility config (global defaults, can be overridden per-provider)
	compatibilityLayer := cfg.CompatibilityLayer
	if compatibilityLayer <= 0 {
		compatibilityLayer = 1 // default: OpenAI
	}
	compatibilityProbeTTLSec := cfg.CompatibilityProbeTTLSec
	if compatibilityProbeTTLSec <= 0 {
		compatibilityProbeTTLSec = 300 // 5 min default (seconds)
	}

	gw := &Gateway{
		config:                   cfg,
		logger:                   logger,
		metrics:                  metrics,
		router:                   router,
		providers:                make(map[string]providers.Provider),
		keyPools:                 make(map[string]*keypool.Pool),
		shutdownCh:               make(chan struct{}),
		rateLimiters:             make(map[string]*rateLimiter),
		reloadCh:                 make(chan struct{}, 1), // buffered to avoid blocking
		responseStoreMaxEntries:  respStoreMaxEntries,
		responseStoreMaxBytes:    respStoreMaxBytes,
		responseStoreTTL:         respStoreTTL,
		loadSheddingEnabled:      loadSheddingEnabled,
		inFlightSoftCap:          inFlightSoftCap,
		compatibilityLayer:       compatibilityLayer,
		compatibilityProbeTTLSec: compatibilityProbeTTLSec,
	}

	// Initialize providers
	if err := gw.initProviders(); err != nil {
		return nil, fmt.Errorf("failed to init providers: %w", err)
	}

	// Initialize discovery manager with evidence persistence
	var err error
	gw.discovery, err = discovery.NewManager(cfg, logger, metrics, gw.keyPools, cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to create discovery manager: %w", err)
	}

	// Initialize plan cache
	gw.planCache = discovery.NewPlanCache(logger)

	// Initialize registry
	gw.registry = registry.New(cfg.DataDir, logger)

	// Initialize translator
	gw.translator = compatibility.NewTranslator(logger)

	// Initialize response store
	rs, err := storage.NewResponseStore(cfg.DataDir, logger, respStoreMaxEntries, respStoreMaxBytes, respStoreTTL)
	if err != nil {
		gw.logger.Warn("Failed to init response store, previous_response_id will not work", zap.Error(err))
	} else {
		gw.responseStore = rs
		gw.logger.Info("Response store initialized",
			zap.String("path", cfg.DataDir+"/responses.db"),
			zap.Int("max_entries", respStoreMaxEntries),
			zap.Int64("max_bytes", respStoreMaxBytes),
			zap.Duration("ttl", respStoreTTL))
	}

	// Initialize task registry for background goroutines
	gw.taskCtx, gw.taskCancel = context.WithCancel(context.Background())

	// Setup routes
	gw.setupRoutes()

	// Start hot reload watcher - pass a wrapper that signals via channel for service loop processing
	if err := cfg.WatchForChanges(gw.OnConfigReloadSignal); err != nil {
		gw.logger.Warn("Failed to start config watcher", zap.Error(err))
	}

	return gw, nil
}

// NewTestGateway creates a gateway for testing with mock providers
func NewTestGateway(t *testing.T, cfg *config.Config, mockProviders map[string]providers.Provider) (*Gateway, error) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(cors.Default())
	router.Use(requestIDMiddleware())
	router.Use(processTimeMiddleware())
	router.Use(metricsMiddleware())

	logger := telemetry.NewLogger("DEBUG")
	metrics := telemetry.NewMetrics(false, cfg.DataDir, cfg.MetricsPersistSec)

	// Set logger on config for hot reload watcher
	cfg.SetLogger(logger)

	respStoreMaxEntries := cfg.ResponsesStoreMaxEntries
	if respStoreMaxEntries <= 0 {
		respStoreMaxEntries = 200
	}
	respStoreMaxBytes := cfg.ResponsesStoreMaxBytes
	if respStoreMaxBytes <= 0 {
		respStoreMaxBytes = 32 * 1024 * 1024
	}
	respStoreTTL := time.Duration(cfg.ResponsesStoreTTLSec) * time.Second
	if respStoreTTL <= 0 {
		respStoreTTL = 3600 * time.Second
	}

	gw := &Gateway{
		config:                   cfg,
		logger:                   logger,
		metrics:                  metrics,
		router:                   router,
		providers:                make(map[string]providers.Provider),
		keyPools:                 make(map[string]*keypool.Pool),
		shutdownCh:               make(chan struct{}),
		rateLimiters:             make(map[string]*rateLimiter),
		reloadCh:                 make(chan struct{}, 1),
		responseStoreMaxEntries:  respStoreMaxEntries,
		responseStoreMaxBytes:    respStoreMaxBytes,
		responseStoreTTL:         respStoreTTL,
		loadSheddingEnabled:      cfg.LoadSheddingEnabled,
		inFlightSoftCap:          cfg.InFlightSoftCap,
		compatibilityLayer:       cfg.CompatibilityLayer,
		compatibilityProbeTTLSec: cfg.CompatibilityProbeTTLSec,
	}

	// Initialize key pools (needed for auth and rate limiting)
	for name, pc := range cfg.Providers {
		if !pc.Enabled {
			continue
		}
		kp := keypool.New(name, pc, logger)
		gw.keyPools[name] = kp
	}

	// Initialize discovery manager
	var err error
	gw.discovery, err = discovery.NewManager(cfg, logger, metrics, gw.keyPools, cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to create discovery manager: %w", err)
	}

	// Initialize plan cache
	gw.planCache = discovery.NewPlanCache(logger)

	// Initialize registry
	gw.registry = registry.New(cfg.DataDir, logger)

	// Initialize translator
	gw.translator = compatibility.NewTranslator(logger)

	// Initialize response store
	rs, err := storage.NewResponseStore(cfg.DataDir, logger, respStoreMaxEntries, respStoreMaxBytes, respStoreTTL)
	if err != nil {
		gw.logger.Warn("Failed to init response store", zap.Error(err))
	} else {
		gw.responseStore = rs
	}

	// Use mock providers if provided, otherwise create real ones
	if mockProviders != nil && len(mockProviders) > 0 {
		for name, prov := range mockProviders {
			gw.providers[name] = prov
			gw.logger.Info("Mock provider registered", zap.String("provider", name))
		}
	} else {
		if err := gw.initProviders(); err != nil {
			return nil, fmt.Errorf("failed to init providers: %w", err)
		}
	}

	// Setup routes
	gw.setupRoutes()

	// Start hot reload watcher
	if err := cfg.WatchForChanges(gw.OnConfigReloadSignal); err != nil {
		gw.logger.Warn("Failed to start config watcher", zap.Error(err))
	}

	return gw, nil
}

// initProviders initializes all enabled providers
func (g *Gateway) initProviders() error {
	cfgSnap := g.config.Snapshot()

	for name, pc := range cfgSnap.Providers {
		if !pc.Enabled {
			g.logger.Info("Provider disabled", zap.String("provider", name))
			continue
		}

		// Create key pool
		kp := keypool.New(name, pc, g.logger)
		g.keyPools[name] = kp

		// Create provider instance
		var prov providers.Provider
		var err error

		switch name {
		case "nvidia":
			prov, err = nvidia.NewNVIDIAProvider(pc, kp, g.logger, g.metrics)
		case "nous":
			prov, err = nous.NewNousProvider(pc, kp, g.logger, g.metrics, g.responseStore)
		case "openrouter":
			prov, err = openrouter.NewOpenRouterProvider(pc, kp, g.logger, g.metrics)
		case "coarena":
			prov, err = coarena.NewCoarenaProvider(pc, kp, g.logger, g.metrics)
		case "blackbox":
			prov = frozen.NewFrozenProvider("blackbox", g.logger)
		case "opencode":
			prov = frozen.NewFrozenProvider("opencode", g.logger)
		default:
			return fmt.Errorf("unknown provider: %s", name)
		}

		if err != nil {
			return fmt.Errorf("failed to create provider %s: %w", name, err)
		}

		g.providers[name] = prov
		g.logger.Info("Provider initialized", zap.String("provider", name), zap.Int("keys", len(pc.APIKeys)))
	}

	return nil
}

// setupRoutes configures all HTTP routes
func (g *Gateway) setupRoutes() {
	// Public routes (no auth, but rate limited)
	public := g.router.Group("/")
	public.Use(g.optionalAuth())
	public.Use(g.rateLimitMiddleware())
	{
		public.GET("/health", g.handleHealth)
		public.GET("/ready", g.handleReady)
		public.GET("/version", g.handleVersion)
		public.GET("/v1/models", g.handleListModels)
		public.GET("/v1/models/:model", g.handleGetModel)
		public.GET("/api/tags", g.handleAPITags)
		public.GET("/v1/capabilities", g.handleCapabilities)
		public.OPTIONS("/*path", func(c *gin.Context) { c.Status(http.StatusOK) })
	}

	// Body guard middleware for JSON body validation (per WRAPPER_CONTRACT.md §4, R-01)
	bodyGuard := g.bodyGuardMiddleware()

	// Authenticated routes (rate limited)
	auth := g.router.Group("/")
	auth.Use(g.requireAuth())
	auth.Use(g.rateLimitMiddleware())
	auth.Use(bodyGuard)
	{
		// OpenAI Chat Completions
		auth.POST("/v1/chat/completions", g.handleChatCompletions)

		// OpenAI Responses
		auth.POST("/v1/responses", g.handleResponses)
		auth.GET("/v1/responses/:response_id", g.handleGetResponse)
		auth.DELETE("/v1/responses/:response_id", g.handleDeleteResponse)
		auth.POST("/v1/responses/:response_id/cancel", g.handleCancelResponse)

		// Anthropic Messages
		auth.POST("/v1/messages", g.handleMessages)
		auth.POST("/v1/messages/count_tokens", g.handleCountTokens)

		// Embeddings
		auth.POST("/v1/embeddings", g.handleEmbeddings)

		// Rerank (NVIDIA)
		auth.POST("/v1/rerank", g.handleRerank)

		// Images
		auth.POST("/v1/images/generations", g.handleImagesGenerations)
		auth.POST("/v1/images/edits", g.handleImagesEdits)
		auth.POST("/v1/images/variations", g.handleImagesVariations)

		// NVIDIA specific
		auth.POST("/v1/ranking", g.handleRanking)
		auth.GET("/v1/engines", g.handleEngines)
		auth.GET("/events", g.handleEvents)

		// OpenRouter specific (catalog and MCP use regular auth)
		auth.GET("/catalog/*path", g.handleCatalog)
		auth.GET("/mcp/*path", g.handleMCP)

		// Metrics
		auth.GET("/metrics", g.handleMetrics)
		auth.GET("/metrics/prom", g.handleMetricsProm)
		auth.GET("/metrics/model-status", g.handleModelStatus)
	}

	// OpenRouter Key Management routes (require ManagementToken)
	orMgmt := g.router.Group("/openrouter/keys")
	orMgmt.Use(g.requireOpenRouterManagementAuth())
	orMgmt.Use(g.rateLimitMiddleware())
	orMgmt.Use(bodyGuard)
	{
		orMgmt.POST("", g.handleOpenRouterCreateKey)
		orMgmt.GET("", g.handleOpenRouterListKeys)
		orMgmt.GET("/:key_id", g.handleOpenRouterKeyManagement)
		orMgmt.PATCH("/:key_id", g.handleOpenRouterKeyManagement)
		orMgmt.DELETE("/:key_id", g.handleOpenRouterDeleteKey)
		orMgmt.POST("/rotate", g.handleOpenRouterKeyManagement)
		orMgmt.GET("/usage", g.handleOpenRouterKeyManagement)
	}

	// Admin routes (require admin token, rate limited)
	admin := g.router.Group("/admin")
	admin.Use(g.requireAdminAuth())
	admin.Use(g.rateLimitMiddleware())
	admin.Use(bodyGuard)
	{
		admin.GET("/config", g.handleAdminConfig)
		admin.POST("/config/reload", g.handleAdminReload)
		admin.GET("/providers", g.handleAdminProviders)
		admin.POST("/providers/:name/keys", g.handleAdminAddKey)
		admin.DELETE("/providers/:name/keys", g.handleAdminRemoveKey)
		admin.GET("/discovery", g.handleAdminDiscovery)
		admin.POST("/discovery/refresh", g.handleAdminRefreshDiscovery)
	}

	// Dashboard (public, rate limited)
	dashboard := g.router.Group("/dashboard")
	dashboard.Use(g.optionalAuth())
	dashboard.Use(g.rateLimitMiddleware())
	{
		dashboard.GET("", g.handleDashboard)
		dashboard.GET("/*path", g.handleDashboardAssets)
	}
}

// Router returns the HTTP router
func (g *Gateway) Router() http.Handler {
	return g.router
}

// StartDiscovery starts background protocol discovery
func (g *Gateway) StartDiscovery(ctx context.Context) {
	g.discovery.Start(ctx)
}

// WaitForDrain waits for in-flight requests to complete with timeout
func (g *Gateway) WaitForDrain(ctx context.Context) error {
	// Signal all background tasks to stop
	if g.taskCancel != nil {
		g.taskCancel()
	}

	done := make(chan struct{})
	go func() {
		// Wait for in-flight requests
		g.drainWG.Wait()
		// Wait for background tasks
		g.taskRegistry.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		g.logger.Warn("Shutdown drain timeout exceeded, forcing close",
			zap.Int64("in_flight", g.inFlight.Load()),
			zap.Error(ctx.Err()))
		return ctx.Err()
	}
}

// StartBackgroundTask starts a background goroutine tracked by the task registry
func (g *Gateway) StartBackgroundTask(fn func(ctx context.Context)) {
	g.taskRegistry.Add(1)
	go func() {
		defer g.taskRegistry.Done()
		fn(g.taskCtx)
	}()
}

// Close closes the gateway and releases all resources
func (g *Gateway) Close() error {
	var errs []error

	// Close registry
	if g.registry != nil {
		if err := g.registry.Close(); err != nil {
			errs = append(errs, fmt.Errorf("registry close: %w", err))
		}
	}

	// Close discovery
	if g.discovery != nil {
		g.discovery.Stop()
	}

	// Close response store
	if g.responseStore != nil {
		if err := g.responseStore.Close(); err != nil {
			errs = append(errs, fmt.Errorf("response store close: %w", err))
		}
	}

	// Close key pools
	for name, kp := range g.keyPools {
		if err := kp.Close(); err != nil {
			errs = append(errs, fmt.Errorf("key pool %s close: %w", name, err))
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("gateway close errors: %v", errs)
	}
	return nil
}

// ProcessPendingReload processes any pending configuration reload.
// Should be called periodically from the service event loop.
func (g *Gateway) ProcessPendingReload() {
	if !g.reloadPending.Load() {
		return
	}

	select {
	case <-g.reloadCh:
		// Process the reload
		if err := g.onConfigReload(g.config); err != nil {
			g.logger.Error("Failed to process config reload", zap.Error(err))
		}
	default:
		// No signal in channel, but flag is set - process anyway
		if err := g.onConfigReload(g.config); err != nil {
			g.logger.Error("Failed to process config reload", zap.Error(err))
		}
	}
}

// ReloadPending returns true if a config reload is pending
func (g *Gateway) ReloadPending() bool {
	return g.reloadPending.Load()
}

// OnConfigReloadSignal is called from the config.ProcessReload on the service event loop.
// It signals the gateway to process the reload asynchronously.
func (g *Gateway) OnConfigReloadSignal(newCfg *config.Config) error {
	// Measure reload start time
	reloadStart := time.Now()

	// Store the new config for the service loop to process
	g.config = newCfg

	// Set reload pending flag
	g.reloadPending.Store(true)
	g.lastReloadTime = reloadStart

	// Signal the service loop (non-blocking)
	select {
	case g.reloadCh <- struct{}{}:
	default:
		// Channel full, reload already pending
	}

	// Log timing (bound check)
	elapsed := time.Since(reloadStart)
	if elapsed > 5*time.Second {
		g.logger.Warn("Config reload signal exceeded 5s bound",
			zap.Duration("elapsed", elapsed))
	} else {
		g.logger.Debug("Config reload signaled",
			zap.Duration("elapsed", elapsed))
	}

	return nil
}

// onConfigReload applies the configuration reload (called from service event loop)
func (g *Gateway) onConfigReload(newCfg *config.Config) error {
	reloadStart := time.Now()
	g.logger.Info("Applying configuration reload")

	// Debug: log providers in new config
	var newProviderNames []string
	for name, pc := range newCfg.Providers {
		newProviderNames = append(newProviderNames, fmt.Sprintf("%s(enabled=%v,keys=%d)", name, pc.Enabled, len(pc.APIKeys)))
	}
	g.logger.Info("New config providers", zap.Strings("providers", newProviderNames))

	oldCfg := g.config.Snapshot()

	// Update global config fields that affect gateway behavior
	g.updateGlobalConfig(newCfg, oldCfg)

	// Handle provider additions, removals, and updates
	// First, handle providers in new config
	for name, pc := range newCfg.Providers {
		keyPoolExisted := false
		if kp, ok := g.keyPools[name]; ok {
			// Existing key pool - update keys
			keyPoolExisted = true
			kp.UpdateKeys(pc.APIKeys)
		} else if pc.Enabled && len(pc.APIKeys) > 0 {
			// New enabled provider with keys - create key pool
			kp := keypool.New(name, pc, g.logger)
			g.keyPools[name] = kp
			keyPoolExisted = true
			g.logger.Info("Key pool created on reload", zap.String("provider", name), zap.Int("keys", len(pc.APIKeys)))
		}

		// Ensure provider exists if enabled and has key pool
		if pc.Enabled && keyPoolExisted {
			if _, ok := g.providers[name]; !ok {
				// Provider missing - create it
				kp := g.keyPools[name]
				var prov providers.Provider
				var err error
				switch name {
				case "nvidia":
					prov, err = nvidia.NewNVIDIAProvider(pc, kp, g.logger, g.metrics)
				case "nous":
					prov, err = nous.NewNousProvider(pc, kp, g.logger, g.metrics, g.responseStore)
				case "openrouter":
					prov, err = openrouter.NewOpenRouterProvider(pc, kp, g.logger, g.metrics)
				case "coarena":
					prov, err = coarena.NewCoarenaProvider(pc, kp, g.logger, g.metrics)
				case "blackbox":
					prov = frozen.NewFrozenProvider("blackbox", g.logger)
				case "opencode":
					prov = frozen.NewFrozenProvider("opencode", g.logger)
				default:
					g.logger.Warn("Unknown provider in config", zap.String("provider", name))
					continue
				}
				if err != nil {
					g.logger.Error("Failed to create provider", zap.String("provider", name), zap.Error(err))
					continue
				}
				g.providers[name] = prov
				g.logger.Info("Provider created on reload", zap.String("provider", name))
			}

			// Update provider config
			if prov, ok := g.providers[name]; ok {
				if err := prov.UpdateConfig(pc); err != nil {
					g.logger.Error("Failed to update provider config", zap.String("provider", name), zap.Error(err))
				}
			}
		}
	}

	// Handle disabled providers - remove from active providers but keep key pools for in-flight
	for name, pc := range newCfg.Providers {
		if !pc.Enabled {
			if _, ok := g.providers[name]; ok {
				g.logger.Info("Provider disabled on reload", zap.String("provider", name))
				delete(g.providers, name)
			}
		}
	}

	// Handle providers completely removed from config
	for name := range oldCfg.Providers {
		if _, ok := newCfg.Providers[name]; !ok {
			g.logger.Info("Provider removed on reload", zap.String("provider", name))
			delete(g.providers, name)
			delete(g.keyPools, name)
		}
	}

	// Check for provider config changes and invalidate discovery
	for name, pc := range newCfg.Providers {
		oldPC := oldCfg.Providers[name]
		if oldPC == nil {
			continue // New provider, no invalidation needed
		}

		// Check if base URL changed
		if pc.BaseURL != oldPC.BaseURL {
			g.logger.Info("Provider base URL changed, invalidating discovery", zap.String("provider", name))
			g.discovery.InvalidateProvider(name)
			continue
		}

		// Check if API keys changed
		if len(pc.APIKeys) != len(oldPC.APIKeys) {
			keysChanged := false
			for i := range pc.APIKeys {
				if i >= len(oldPC.APIKeys) || pc.APIKeys[i] != oldPC.APIKeys[i] {
					keysChanged = true
					break
				}
			}
			if keysChanged {
				g.logger.Info("Provider API keys changed, invalidating discovery", zap.String("provider", name))
				// Invalidate credential-specific capabilities
				for _, key := range pc.APIKeys {
					hash := config.HashKey(key)
					g.discovery.InvalidateCredential(name, hash)
				}
				continue
			}
		}

		// Check if enabled status changed
		if pc.Enabled != oldPC.Enabled {
			g.logger.Info("Provider enabled status changed, invalidating discovery", zap.String("provider", name), zap.Bool("enabled", pc.Enabled))
			g.discovery.InvalidateProvider(name)
			continue
		}

		// Check if CompatibilityLayer changed
		if pc.CompatibilityLayer != oldPC.CompatibilityLayer {
			g.logger.Info("Provider compatibility layer changed, invalidating discovery",
				zap.String("provider", name),
				zap.Int("old", oldPC.CompatibilityLayer),
				zap.Int("new", pc.CompatibilityLayer))
			g.discovery.InvalidateProvider(name)
			continue
		}

		// Check if CompatibilityProbeTTLSec changed
		if pc.CompatibilityProbeTTLSec != oldPC.CompatibilityProbeTTLSec {
			g.logger.Info("Provider compatibility probe TTL changed, invalidating discovery",
				zap.String("provider", name),
				zap.Int("old_sec", oldPC.CompatibilityProbeTTLSec),
				zap.Int("new_sec", pc.CompatibilityProbeTTLSec))
			g.discovery.InvalidateProvider(name)
			continue
		}
	}

	// Check for removed providers
	for name := range oldCfg.Providers {
		if _, ok := newCfg.Providers[name]; !ok {
			g.logger.Info("Provider removed, invalidating discovery", zap.String("provider", name))
			g.discovery.InvalidateProvider(name)
		}
	}

	// Update discovery intervals
	g.discovery.UpdateIntervals(
		newCfg.ProtocolDiscoveryInterval,
		newCfg.ModelDiscoveryInterval,
	)

	// Update internal config reference
	g.config = newCfg

	// Clear reload pending flag
	g.reloadPending.Store(false)

	// Log reload timing
	elapsed := time.Since(reloadStart)
	if elapsed > 5*time.Second {
		g.logger.Warn("Config reload exceeded 5s bound",
			zap.Duration("elapsed", elapsed))
	} else {
		g.logger.Info("Configuration reload completed",
			zap.Duration("elapsed", elapsed))
	}

	return nil
}

// updateGlobalConfig handles global configuration changes that require gateway-level updates
func (g *Gateway) updateGlobalConfig(newCfg, oldCfg *config.Config) {
	// Response store configuration
	newMaxEntries := newCfg.ResponsesStoreMaxEntries
	if newMaxEntries <= 0 {
		newMaxEntries = 200
	}
	newMaxBytes := newCfg.ResponsesStoreMaxBytes
	if newMaxBytes <= 0 {
		newMaxBytes = 32 * 1024 * 1024
	}
	newTTL := time.Duration(newCfg.ResponsesStoreTTLSec) * time.Second
	if newTTL <= 0 {
		newTTL = 3600 * time.Second
	}

	if newMaxEntries != g.responseStoreMaxEntries ||
		newMaxBytes != g.responseStoreMaxBytes ||
		newTTL != g.responseStoreTTL {
		g.logger.Info("Response store configuration changed, recreating store",
			zap.Int("old_max_entries", g.responseStoreMaxEntries),
			zap.Int("new_max_entries", newMaxEntries),
			zap.Int64("old_max_bytes", g.responseStoreMaxBytes),
			zap.Int64("new_max_bytes", newMaxBytes),
			zap.Duration("old_ttl", g.responseStoreTTL),
			zap.Duration("new_ttl", newTTL))

		// Close old store if exists
		if g.responseStore != nil {
			g.responseStore.Close()
		}

		// Create new store with updated config (preserves existing data in SQLite)
		rs, err := storage.NewResponseStore(newCfg.DataDir, g.logger, newMaxEntries, newMaxBytes, newTTL)
		if err != nil {
			g.logger.Error("Failed to recreate response store", zap.Error(err))
			g.responseStore = nil
		} else {
			g.responseStore = rs
			g.logger.Info("Response store recreated successfully",
				zap.String("path", newCfg.DataDir+"/responses.db"))
		}

		g.responseStoreMaxEntries = newMaxEntries
		g.responseStoreMaxBytes = newMaxBytes
		g.responseStoreTTL = newTTL
	}

	// Load shedding configuration
	newLoadShedding := newCfg.LoadSheddingEnabled
	newInFlightCap := newCfg.InFlightSoftCap
	if newInFlightCap <= 0 {
		newInFlightCap = 1000
	}

	if newLoadShedding != g.loadSheddingEnabled || newInFlightCap != g.inFlightSoftCap {
		g.logger.Info("Load shedding configuration changed",
			zap.Bool("old_enabled", g.loadSheddingEnabled),
			zap.Bool("new_enabled", newLoadShedding),
			zap.Int("old_soft_cap", g.inFlightSoftCap),
			zap.Int("new_soft_cap", newInFlightCap))
		g.loadSheddingEnabled = newLoadShedding
		g.inFlightSoftCap = newInFlightCap
	}

	// Compatibility configuration (global defaults)
	newCompatLayer := newCfg.CompatibilityLayer
	if newCompatLayer <= 0 {
		newCompatLayer = 1
	}
	newCompatProbeTTLSec := newCfg.CompatibilityProbeTTLSec
	if newCompatProbeTTLSec <= 0 {
		newCompatProbeTTLSec = 300
	}

	if newCompatLayer != g.compatibilityLayer || newCompatProbeTTLSec != g.compatibilityProbeTTLSec {
		g.logger.Info("Global compatibility configuration changed",
			zap.Int("old_layer", g.compatibilityLayer),
			zap.Int("new_layer", newCompatLayer),
			zap.Int("old_probe_ttl_sec", g.compatibilityProbeTTLSec),
			zap.Int("new_probe_ttl_sec", newCompatProbeTTLSec))
		g.compatibilityLayer = newCompatLayer
		g.compatibilityProbeTTLSec = newCompatProbeTTLSec
	}

	// Metrics persistence interval - just log for now (telemetry package handles persistence)
	if newCfg.MetricsPersistSec != 0 && newCfg.MetricsPersistSec != 60 { // 60 is default
		g.logger.Info("Metrics persistence interval changed",
			zap.Int("persist_sec", newCfg.MetricsPersistSec))
		// The telemetry package would need to be updated to use this value
	}
}

// ============================================================
// Middleware
// ============================================================

func requestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		reqID := c.GetHeader("X-Request-ID")
		if reqID == "" {
			reqID = generateRequestID()
		}
		c.Set("request_id", reqID)
		c.Header("X-Request-ID", reqID)
		c.Next()
	}
}

func processTimeMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		c.Header("X-Process-Time", fmt.Sprintf("%.3fms", float64(time.Since(start).Microseconds())/1000))
	}
}

func metricsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		status := c.Writer.Status()
		provider := c.GetString("provider")
		surface := c.GetString("surface")

		if provider != "" && surface != "" {
			requestCounter.WithLabelValues(provider, surface, c.Request.Method, fmt.Sprintf("%d", status)).Inc()
			requestDuration.WithLabelValues(provider, surface).Observe(time.Since(start).Seconds())
		}
	}
}

// bodyGuardMiddleware validates JSON body per WRAPPER_CONTRACT.md §4 (R-01)
// Rejects non-object JSON bodies (arrays, strings, numbers, null) with shaped 4xx
func (g *Gateway) bodyGuardMiddleware() gin.HandlerFunc {
	cfg := g.config.Snapshot()
	bodyGuardCfg := &common.BodyGuardConfig{
		MaxBodySize:     cfg.MaxRequestBytes,
		AllowedTypes:    []string{"application/json"},
		RequireJSON:     true,
		PreserveRawBody: true,
	}
	return common.BodyGuardMiddleware(bodyGuardCfg)
}

// optionalAuth allows requests without auth (for public endpoints)
func (g *Gateway) optionalAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		g.authCheck(c, false)
		c.Next()
	}
}

// rateLimitMiddleware implements per-IP rate limiting
func (g *Gateway) rateLimitMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Skip rate limiting for OPTIONS (CORS preflight)
		if c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}

		cfg := g.config.Snapshot()
		if cfg.RateLimitRPM <= 0 {
			c.Next()
			return
		}

		clientIP := c.ClientIP()
		if clientIP == "" {
			clientIP = "unknown"
		}

		// Use a simple in-memory rate limiter with sliding window
		// Key format: "ratelimit:<ip>"
		key := "ratelimit:" + clientIP

		// We'll use a simple token bucket approach with the key pool's internal mechanism
		// For now, use a basic implementation with sync.Map
		g.rateLimitMu.Lock()
		if g.rateLimiters == nil {
			g.rateLimiters = make(map[string]*rateLimiter)
		}
		rl, ok := g.rateLimiters[key]
		if !ok {
			rl = newRateLimiter(cfg.RateLimitRPM, cfg.RateLimitCooldownSec)
			g.rateLimiters[key] = rl
		}
		g.rateLimitMu.Unlock()

		if !rl.Allow() {
			c.Header("X-RateLimit-Limit", fmt.Sprintf("%d", cfg.RateLimitRPM))
			c.Header("X-RateLimit-Remaining", "0")
			c.Header("Retry-After", fmt.Sprintf("%d", cfg.RateLimitCooldownSec))
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error": gin.H{
					"type":    "rate_limit_exceeded",
					"message": fmt.Sprintf("Rate limit exceeded. Limit: %d requests per minute", cfg.RateLimitRPM),
				},
			})
			return
		}

		c.Header("X-RateLimit-Limit", fmt.Sprintf("%d", cfg.RateLimitRPM))
		c.Header("X-RateLimit-Remaining", fmt.Sprintf("%d", rl.Remaining()))
		c.Next()
	}
}

// requireAuth requires valid authentication
func (g *Gateway) requireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !g.authCheck(c, true) {
			c.Abort()
		}
	}
}

// requireAdminAuth requires admin token
func (g *Gateway) requireAdminAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		cfg := g.config.Snapshot()
		if cfg.AdminToken == "" {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Admin access not configured"})
			return
		}

		token := c.GetHeader("Authorization")
		if token == "" {
			token = c.GetHeader("x-api-key")
		}
		token = strings.TrimPrefix(token, "Bearer ")

		if !config.ConstantTimeCompare(token, cfg.AdminToken) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Invalid admin token"})
			return
		}

		c.Next()
	}
}

// requireOpenRouterManagementAuth requires OpenRouter management token
func (g *Gateway) requireOpenRouterManagementAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		cfg := g.config.Snapshot()
		orCfg := cfg.GetProvider("openrouter")
		if orCfg == nil || orCfg.ManagementToken == "" {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "OpenRouter management access not configured"})
			return
		}

		token := c.GetHeader("Authorization")
		if token == "" {
			token = c.GetHeader("x-api-key")
		}
		token = strings.TrimPrefix(token, "Bearer ")

		if !config.ConstantTimeCompare(token, orCfg.ManagementToken) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Invalid management token"})
			return
		}

		c.Next()
	}
}

// authCheck performs authentication check
// Returns true if request should continue, false if aborted
func (g *Gateway) authCheck(c *gin.Context, required bool) bool {
	// Check if path is public
	if g.isPublicPath(c.Request.Method, c.Request.URL.Path) {
		return true
	}

	cfg := g.config.Snapshot()

	if cfg.DisableAuth {
		return true
	}

	if cfg.RequireAuth && cfg.BearerToken == "" {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
			"error": "Service unavailable: authentication not configured",
		})
		return false
	}

	token := c.GetHeader("Authorization")
	if token == "" {
		token = c.GetHeader("x-api-key")
	}
	token = strings.TrimPrefix(token, "Bearer ")

	if token == "" {
		if required {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "Missing authentication token",
			})
			return false
		}
		return true
	}

	// Validate token
	if !config.ConstantTimeCompare(token, cfg.BearerToken) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
			"error": "Invalid authentication token",
		})
		return false
	}

	// Extract tenant from token (Bearer token -> tenant namespace)
	tenant := g.extractTenantFromToken(token)
	c.Set("tenant", tenant)

	return true
}

// extractTenantFromToken derives tenant namespace from Bearer token
func (g *Gateway) extractTenantFromToken(token string) string {
	// Use HMAC of token as tenant identifier (stable, non-reversible)
	hash := hmac.New(sha256.New, []byte("wrappers-go-tenant-salt"))
	hash.Write([]byte(token))
	fullHash := hex.EncodeToString(hash.Sum(nil))
	return "tenant_" + fullHash[:16]
}

// isPublicPath checks if a path is public (no auth required)
// Uses exact matching only - no prefix matching
func (g *Gateway) isPublicPath(method, path string) bool {
	publicPaths := map[string]map[string]bool{
		"GET": {
			"/health":          true,
			"/ready":           true,
			"/version":         true,
			"/v1/models":       true,
			"/api/tags":        true,
			"/v1/capabilities": true,
			"/metrics":         true,
			"/metrics/prom":    true,
		},
		"OPTIONS": {
			"/*": true,
		},
	}

	// Exact match only
	if paths, ok := publicPaths[method]; ok {
		if paths[path] {
			return true
		}
		// Check wildcard for OPTIONS
		if paths["/*"] {
			return true
		}
	}

	return false
}

// ============================================================
// Request Handlers
// ============================================================

func (g *Gateway) handleHealth(c *gin.Context) {
	providers := make(map[string]gin.H)
	for name, kp := range g.keyPools {
		stats := kp.Stats()
		providers[name] = gin.H{
			"keys_total":     stats.TotalKeys,
			"keys_available": stats.AvailableKeys,
			"keys_blocked":   stats.BlockedKeys,
			"in_flight":      stats.InFlight,
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"status":    "healthy",
		"version":   "dev",
		"providers": providers,
		"in_flight": g.inFlight.Load(),
	})
}

func (g *Gateway) handleReady(c *gin.Context) {
	// Check if at least one provider has available keys
	cfg := g.config.Snapshot()
	ready := false

	for name, pc := range cfg.Providers {
		if !pc.Enabled {
			continue
		}
		if kp, ok := g.keyPools[name]; ok {
			if kp.Stats().AvailableKeys > 0 {
				ready = true
				break
			}
		}
	}

	if ready {
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	} else {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "not ready", "reason": "no available keys"})
	}
}

func (g *Gateway) handleVersion(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"version":   "dev",
		"commit":    "unknown",
		"buildTime": "unknown",
	})
}

// handleListModels returns models from all providers
func (g *Gateway) handleListModels(c *gin.Context) {
	// Try to get from Nous provider first (native discovery)
	if nousProv, ok := g.providers["nous"].(*nous.NousProvider); ok {
		models, err := nousProv.DiscoverModels(c.Request.Context())
		if err == nil && len(models) > 0 {
			data := make([]gin.H, 0, len(models))
			for _, m := range models {
				data = append(data, gin.H{
					"id":       m.ID,
					"object":   m.Object,
					"created":  m.Created,
					"owned_by": m.OwnedBy,
					"metadata": m.Metadata,
				})
			}
			// Add dynamic aliases if configured
			if nousProv.DynamicAliasTarget() != "" {
				for _, alias := range []string{"sonnet", "opus", "haiku"} {
					data = append(data, gin.H{
						"id":            alias,
						"object":        "model",
						"created":       0,
						"owned_by":      "alias",
						"dynamic_alias": true,
						"rooted_model":  nousProv.DynamicAliasTarget(),
					})
				}
			}
			c.JSON(http.StatusOK, gin.H{"object": "list", "data": data})
			return
		}

		// Fallback to curated models from Nous provider
		curatedModels := nousProv.GetCuratedModels()
		if len(curatedModels) > 0 {
			data := make([]gin.H, 0, len(curatedModels))
			for _, m := range curatedModels {
				data = append(data, gin.H{
					"id":       m.ID,
					"object":   m.Object,
					"created":  m.Created,
					"owned_by": m.OwnedBy,
					"metadata": m.Metadata,
				})
			}
			// Add dynamic aliases if configured
			if nousProv.DynamicAliasTarget() != "" {
				for _, alias := range []string{"sonnet", "opus", "haiku"} {
					data = append(data, gin.H{
						"id":            alias,
						"object":        "model",
						"created":       0,
						"owned_by":      "alias",
						"dynamic_alias": true,
						"rooted_model":  nousProv.DynamicAliasTarget(),
					})
				}
			}
			c.JSON(http.StatusOK, gin.H{"object": "list", "data": data})
			return
		}
	}

	// Try Coarena provider (native discovery)
	if coarenaProv, ok := g.providers["coarena"].(*coarena.CoarenaProvider); ok {
		models, err := coarenaProv.DiscoverModels(c.Request.Context())
		if err == nil && len(models) > 0 {
			data := make([]gin.H, 0, len(models))
			for _, m := range models {
				data = append(data, gin.H{
					"id":       m.ID,
					"object":   m.Object,
					"created":  m.Created,
					"owned_by": m.OwnedBy,
					"metadata": m.Metadata,
				})
			}
			// Add dynamic aliases if configured
			if coarenaProv.DynamicAliasTarget() != "" {
				for _, alias := range []string{"sonnet", "opus", "haiku"} {
					data = append(data, gin.H{
						"id":            alias,
						"object":        "model",
						"created":       0,
						"owned_by":      "alias",
						"dynamic_alias": true,
						"rooted_model":  coarenaProv.DynamicAliasTarget(),
					})
				}
			}
			c.JSON(http.StatusOK, gin.H{"object": "list", "data": data})
			return
		}
	}

	// Fallback to registry
	models := g.registry.ListModels(c.Request.Context())
	cfg := g.config.Snapshot()
	filtered := make([]gin.H, 0, len(models))

	for _, m := range models {
		provName := m.Provider
		if pc, ok := cfg.Providers[provName]; ok && pc.Enabled {
			if kp, ok := g.keyPools[provName]; ok && kp.Stats().AvailableKeys > 0 {
				filtered = append(filtered, gin.H{
					"id":       m.CanonicalID,
					"object":   "model",
					"created":  m.CreatedAt.Unix(),
					"owned_by": m.Provider,
					"metadata": m.Metadata,
				})
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"object": "list",
		"data":   filtered,
	})
}

func (g *Gateway) handleGetModel(c *gin.Context) {
	modelID := c.Param("model")

	// Parse canonical ID: wrapper-<provider>/<model>
	provider, upstreamID, ok := parseCanonicalModel(modelID)
	if !ok {
		// Try direct model ID (might be Nous or Coarena model without wrapper prefix)
		if nousProv, ok := g.providers["nous"].(*nous.NousProvider); ok {
			meta, err := nousProv.GetModelMetadata(c.Request.Context(), modelID)
			if err == nil {
				c.JSON(http.StatusOK, gin.H{
					"id":           meta.ID,
					"object":       meta.Object,
					"created":      meta.Created,
					"owned_by":     meta.OwnedBy,
					"metadata":     meta.Metadata,
					"capabilities": meta.Capabilities,
					"streaming":    meta.Streaming,
					"endpoints":    meta.Endpoints,
				})
				return
			}
		}
		if coarenaProv, ok := g.providers["coarena"].(*coarena.CoarenaProvider); ok {
			meta, err := coarenaProv.GetModelMetadata(c.Request.Context(), modelID)
			if err == nil {
				c.JSON(http.StatusOK, gin.H{
					"id":           meta.ID,
					"object":       meta.Object,
					"created":      meta.Created,
					"owned_by":     meta.OwnedBy,
					"metadata":     meta.Metadata,
					"capabilities": meta.Capabilities,
					"streaming":    meta.Streaming,
					"endpoints":    meta.Endpoints,
				})
				return
			}
		}
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "Invalid model ID format. Expected: wrapper-<provider>/<model-id> or direct model ID",
		})
		return
	}

	cfg := g.config.Snapshot()
	pc, ok := cfg.Providers[provider]
	if !ok || !pc.Enabled {
		c.JSON(http.StatusNotFound, gin.H{"error": "Provider not found or disabled"})
		return
	}

	model := g.registry.GetModel(c.Request.Context(), provider, upstreamID)
	if model == nil {
		// Try Nous native metadata
		if provider == "nous" {
			if nousProv, ok := g.providers["nous"].(*nous.NousProvider); ok {
				meta, err := nousProv.GetModelMetadata(c.Request.Context(), upstreamID)
				if err == nil {
					c.JSON(http.StatusOK, gin.H{
						"id":           meta.ID,
						"object":       meta.Object,
						"created":      meta.Created,
						"owned_by":     meta.OwnedBy,
						"metadata":     meta.Metadata,
						"capabilities": meta.Capabilities,
						"streaming":    meta.Streaming,
						"endpoints":    meta.Endpoints,
					})
					return
				}
			}
		}
		// Try Coarena native metadata
		if provider == "coarena" {
			if coarenaProv, ok := g.providers["coarena"].(*coarena.CoarenaProvider); ok {
				meta, err := coarenaProv.GetModelMetadata(c.Request.Context(), upstreamID)
				if err == nil {
					c.JSON(http.StatusOK, gin.H{
						"id":           meta.ID,
						"object":       meta.Object,
						"created":      meta.Created,
						"owned_by":     meta.OwnedBy,
						"metadata":     meta.Metadata,
						"capabilities": meta.Capabilities,
						"streaming":    meta.Streaming,
						"endpoints":    meta.Endpoints,
					})
					return
				}
			}
		}
		c.JSON(http.StatusNotFound, gin.H{"error": "Model not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"id":       model.CanonicalID,
		"object":   "model",
		"created":  model.CreatedAt.Unix(),
		"owned_by": model.Provider,
		"metadata": model.Metadata,
	})
}

func (g *Gateway) handleAPITags(c *gin.Context) {
	// Try Nous provider first for Ollama-compatible tags
	if nousProv, ok := g.providers["nous"].(*nous.NousProvider); ok {
		tags, err := nousProv.GetOllamaTags(c.Request.Context())
		if err == nil {
			c.JSON(http.StatusOK, tags)
			return
		}
	}

	// Try Coarena provider for Ollama-compatible tags
	if coarenaProv, ok := g.providers["coarena"].(*coarena.CoarenaProvider); ok {
		tags, err := coarenaProv.GetOllamaTags(c.Request.Context())
		if err == nil {
			c.JSON(http.StatusOK, tags)
			return
		}
	}

	// Fallback to registry
	models := g.registry.ListModels(c.Request.Context())
	tags := make([]gin.H, 0, len(models))
	for _, m := range models {
		tags = append(tags, gin.H{
			"name":        m.UpstreamID,
			"model":       m.UpstreamID,
			"modified_at": m.UpdatedAt.Format(time.RFC3339),
			"size":        m.Metadata["size"],
			"digest":      m.Metadata["digest"],
		})
	}
	c.JSON(http.StatusOK, gin.H{"models": tags})
}

func (g *Gateway) handleCapabilities(c *gin.Context) {
	cfg := g.config.Snapshot()
	caps := make(map[string]gin.H)

	// Try Nous provider for detailed capabilities
	if nousProv, ok := g.providers["nous"].(*nous.NousProvider); ok {
		nousCaps, err := nousProv.GetCapabilities(c.Request.Context())
		if err == nil {
			caps["nous"] = nousCaps
		}
	}

	// Try Coarena provider for detailed capabilities
	if coarenaProv, ok := g.providers["coarena"].(*coarena.CoarenaProvider); ok {
		coarenaCaps, err := coarenaProv.GetCapabilities(c.Request.Context())
		if err == nil {
			caps["coarena"] = coarenaCaps
		}
	}

	for name, pc := range cfg.Providers {
		if !pc.Enabled {
			continue
		}
		if _, ok := caps[name]; !ok {
			prov := g.providers[name]
			caps[name] = prov.Capabilities()
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"providers": caps,
	})
}

// parseCanonicalModel parses wrapper-<provider>/<model-id>
func parseCanonicalModel(modelID string) (provider, upstreamID string, ok bool) {
	if !strings.HasPrefix(modelID, "wrapper-") {
		return "", "", false
	}
	rest := strings.TrimPrefix(modelID, "wrapper-")
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// generateRequestID generates a unique request ID
func generateRequestID() string {
	return fmt.Sprintf("%x-%x", time.Now().UnixNano(), uint64(time.Now().Nanosecond()))
}

// ============================================================
// Chat Completions Handlers
// ============================================================

func (g *Gateway) handleChatCompletions(c *gin.Context) {
	g.handleChatCompletionsUnified(c, false)
}

func (g *Gateway) handleChatCompletionsStream(c *gin.Context) {
	g.handleChatCompletionsUnified(c, true)
}

// handleChatCompletionsUnified handles both streaming and non-streaming chat completions
func (g *Gateway) handleChatCompletionsUnified(c *gin.Context, forceStream bool) {
	var req providers.ChatCompletionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
		return
	}

	// Determine if streaming
	isStream := req.Stream || forceStream

	// Get tenant from context (set by auth middleware)
	tenant := c.GetString("tenant")
	if tenant == "" {
		tenant = "default"
	}

	// Resolve provider and routing plan
	provider, modelID, plan, err := g.resolveRouteForRequest(c.Request.Context(), "chat", req.Model, tenant)
	if err != nil {
		g.writeError(c, http.StatusBadRequest, "model_not_found", err.Error())
		return
	}

	// Update model in request to upstream ID
	req.Model = modelID

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	if isStream {
		inFlightStreams.WithLabelValues(provider).Inc()
		defer inFlightStreams.WithLabelValues(provider).Dec()
	}

	start := time.Now()
	var respErr error
	defer func() {
		if g.metrics != nil {
			g.metrics.RecordRequest(provider, "chat", "POST", c.Writer.Status(), time.Since(start))
		}
		// Record model outcome to registry (async, off hot path)
		credentialHash := key.Hash
		outcome := "success"
		errMsg := ""
		if respErr != nil {
			outcome = "error"
			errMsg = respErr.Error()
		}
		latencyMs := int(time.Since(start).Milliseconds())
		g.recordModelOutcomeAsync(provider, modelID, credentialHash, outcome, latencyMs, 0, 0, errMsg)
	}()

	// Handle translation if needed
	if plan != nil && plan.Mode == "translate" && plan.Converter != "" {
		g.handleTranslatedChatCompletions(c, prov, key, &req, plan, isStream, start)
		return
	}

	// Native path
	if isStream {
		// Accept header negotiation
		accept := c.GetHeader("Accept")
		if accept != "" && !strings.Contains(accept, "text/event-stream") && !strings.Contains(accept, "*/*") {
			// Client doesn't accept SSE, fall back to non-streaming
			req.Stream = false
			resp, err := prov.ChatCompletions(c.Request.Context(), key, &req)
			if err != nil {
				respErr = err
				g.handleProviderError(c, provider, err)
				return
			}
			c.JSON(http.StatusOK, resp)
			return
		}

		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")

		// Store model for streaming helpers
		c.Set("model", req.Model)

		respErr = g.streamNativeWithDisconnectHandling(c, key, &req, prov, provider, "chat", start)
		if respErr != nil {
			g.logger.Error("Chat completions stream error", zap.String("provider", provider), zap.Error(respErr))
		}
	} else {
		resp, err := prov.ChatCompletions(c.Request.Context(), key, &req)
		if err != nil {
			respErr = err
			g.handleProviderError(c, provider, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

// ============================================================
// Responses Handlers
// ============================================================

func (g *Gateway) handleResponses(c *gin.Context) {
	g.handleResponsesUnified(c, false)
}

func (g *Gateway) handleResponsesStream(c *gin.Context) {
	g.handleResponsesUnified(c, true)
}

// handleResponsesUnified handles both streaming and non-streaming responses
func (g *Gateway) handleResponsesUnified(c *gin.Context, forceStream bool) {
	var req providers.ResponsesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
		return
	}

	isStream := req.Stream || forceStream

	// Get tenant from context
	tenant := c.GetString("tenant")
	if tenant == "" {
		tenant = "default"
	}

	// Resolve provider and routing plan
	provider, modelID, plan, err := g.resolveRouteForRequest(c.Request.Context(), "responses", req.Model, tenant)
	if err != nil {
		g.writeError(c, http.StatusBadRequest, "model_not_found", err.Error())
		return
	}

	req.Model = modelID

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	if isStream {
		inFlightStreams.WithLabelValues(provider).Inc()
		defer inFlightStreams.WithLabelValues(provider).Dec()
	}

	start := time.Now()
	var respErr error
	defer func() {
		if g.metrics != nil {
			g.metrics.RecordRequest(provider, "responses", "POST", c.Writer.Status(), time.Since(start))
		}
		// Record model outcome to registry (async, off hot path)
		credentialHash := key.Hash
		outcome := "success"
		errMsg := ""
		if respErr != nil {
			outcome = "error"
			errMsg = respErr.Error()
		}
		latencyMs := int(time.Since(start).Milliseconds())
		g.recordModelOutcomeAsync(provider, modelID, credentialHash, outcome, latencyMs, 0, 0, errMsg)
	}()

	// Handle translation if needed
	if plan != nil && plan.Mode == "translate" && plan.Converter != "" {
		g.handleTranslatedResponses(c, prov, key, &req, plan, isStream, start)
		return
	}

	// Native path - check for previous_response_id and use response store
	if req.PreviousResponseID != "" && g.responseStore != nil {
		// Response store lookup is done by the provider (Nous) internally
		// but we can also do it here for providers that don't have built-in store
	}

	if isStream {
		// Accept header negotiation
		accept := c.GetHeader("Accept")
		if accept != "" && !strings.Contains(accept, "text/event-stream") && !strings.Contains(accept, "*/*") {
			// Client doesn't accept SSE, fall back to non-streaming
			req.Stream = false
			resp, err := prov.Responses(c.Request.Context(), key, &req)
			if err != nil {
				respErr = err
				g.handleProviderError(c, provider, err)
				return
			}

			// Store response for future previous_response_id continuation (async, off hot path)
			if g.responseStore != nil && resp != nil && resp.ID != "" {
				go func(ctx context.Context, store *storage.ResponseStore, tenant, provider, model, responseID string, respData map[string]interface{}) {
					if err := store.Store(ctx, tenant, provider, model, responseID, respData); err != nil {
						g.logger.Error("Async response store failed", zap.Error(err))
						responseStoreOps.WithLabelValues("store", "error").Inc()
					} else {
						responseStoreOps.WithLabelValues("store", "success").Inc()
					}
				}(c.Request.Context(), g.responseStore, tenant, provider, modelID, resp.ID, map[string]interface{}{
					"id":     resp.ID,
					"output": resp.Output,
					"usage":  resp.Usage,
					"model":  resp.Model,
					"status": resp.Status,
				})
			}

			c.JSON(http.StatusOK, resp)
			return
		}

		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")

		// Store model for streaming helpers
		c.Set("model", req.Model)

		respErr = g.streamNativeWithDisconnectHandling(c, key, &req, prov, provider, "responses", start)
		if respErr != nil {
			g.logger.Error("Responses stream error", zap.String("provider", provider), zap.Error(respErr))
		}
	} else {
		resp, err := prov.Responses(c.Request.Context(), key, &req)
		if err != nil {
			respErr = err
			g.handleProviderError(c, provider, err)
			return
		}

		// Store response for future previous_response_id continuation (async, off hot path)
		if g.responseStore != nil && resp != nil && resp.ID != "" {
			go func(ctx context.Context, store *storage.ResponseStore, tenant, provider, model, responseID string, respData map[string]interface{}) {
				if err := store.Store(ctx, tenant, provider, model, responseID, respData); err != nil {
					g.logger.Error("Async response store failed", zap.Error(err))
					responseStoreOps.WithLabelValues("store", "error").Inc()
				} else {
					responseStoreOps.WithLabelValues("store", "success").Inc()
				}
			}(c.Request.Context(), g.responseStore, tenant, provider, modelID, resp.ID, map[string]interface{}{
				"id":     resp.ID,
				"output": resp.Output,
				"usage":  resp.Usage,
				"model":  resp.Model,
				"status": resp.Status,
			})
		}

		c.JSON(http.StatusOK, resp)
	}
}

func (g *Gateway) handleGetResponse(c *gin.Context) {
	responseID := c.Param("response_id")
	tenant := c.GetString("tenant")
	if tenant == "" {
		tenant = "default"
	}

	// Try to get from response store first
	if g.responseStore != nil {
		entry, err := g.responseStore.Get(c.Request.Context(), tenant, responseID)
		if err == nil && entry != nil {
			c.JSON(http.StatusOK, entry.Response)
			responseStoreOps.WithLabelValues("get", "success").Inc()
			return
		}
		responseStoreOps.WithLabelValues("get", "miss").Inc()
	}

	// Fallback to provider
	provider := g.selectDefaultProviderForSurface("responses")
	if provider == "" {
		g.writeError(c, http.StatusServiceUnavailable, "no_provider", "No provider available for responses")
		return
	}

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	resp, err := prov.GetResponse(c.Request.Context(), key, responseID)
	if err != nil {
		g.handleProviderError(c, provider, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

func (g *Gateway) handleDeleteResponse(c *gin.Context) {
	responseID := c.Param("response_id")
	tenant := c.GetString("tenant")
	if tenant == "" {
		tenant = "default"
	}

	// Delete from response store
	if g.responseStore != nil {
		if err := g.responseStore.Delete(c.Request.Context(), tenant, responseID); err == nil {
			responseStoreOps.WithLabelValues("delete", "success").Inc()
		}
	}

	provider := g.selectDefaultProviderForSurface("responses")
	if provider == "" {
		g.writeError(c, http.StatusServiceUnavailable, "no_provider", "No provider available for responses")
		return
	}

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	err = prov.DeleteResponse(c.Request.Context(), key, responseID)
	if err != nil {
		g.handleProviderError(c, provider, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (g *Gateway) handleCancelResponse(c *gin.Context) {
	responseID := c.Param("response_id")

	provider := g.selectDefaultProviderForSurface("responses")
	if provider == "" {
		g.writeError(c, http.StatusServiceUnavailable, "no_provider", "No provider available for responses")
		return
	}

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	err = prov.CancelResponse(c.Request.Context(), key, responseID)
	if err != nil {
		g.handleProviderError(c, provider, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// ============================================================
// Messages Handlers
// ============================================================

func (g *Gateway) handleMessages(c *gin.Context) {
	g.handleMessagesUnified(c, false)
}

func (g *Gateway) handleMessagesStream(c *gin.Context) {
	g.handleMessagesUnified(c, true)
}

// handleMessagesUnified handles both streaming and non-streaming messages
func (g *Gateway) handleMessagesUnified(c *gin.Context, forceStream bool) {
	var req providers.MessagesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
		return
	}

	isStream := req.Stream || forceStream

	// Get tenant from context
	tenant := c.GetString("tenant")
	if tenant == "" {
		tenant = "default"
	}

	// Resolve provider and routing plan
	provider, modelID, plan, err := g.resolveRouteForRequest(c.Request.Context(), "messages", req.Model, tenant)
	if err != nil {
		g.writeError(c, http.StatusBadRequest, "model_not_found", err.Error())
		return
	}

	req.Model = modelID

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	if isStream {
		inFlightStreams.WithLabelValues(provider).Inc()
		defer inFlightStreams.WithLabelValues(provider).Dec()
	}

	start := time.Now()
	var respErr error
	defer func() {
		if g.metrics != nil {
			g.metrics.RecordRequest(provider, "messages", "POST", c.Writer.Status(), time.Since(start))
		}
		// Record model outcome to registry (async, off hot path)
		credentialHash := key.Hash
		outcome := "success"
		errMsg := ""
		if respErr != nil {
			outcome = "error"
			errMsg = respErr.Error()
		}
		latencyMs := int(time.Since(start).Milliseconds())
		g.recordModelOutcomeAsync(provider, modelID, credentialHash, outcome, latencyMs, 0, 0, errMsg)
	}()

	// Handle translation if needed
	if plan != nil && plan.Mode == "translate" && plan.Converter != "" {
		g.handleTranslatedMessages(c, prov, key, &req, plan, isStream, start)
		return
	}

	// Native path
	if isStream {
		// Accept header negotiation
		accept := c.GetHeader("Accept")
		if accept != "" && !strings.Contains(accept, "text/event-stream") && !strings.Contains(accept, "*/*") {
			// Client doesn't accept SSE, fall back to non-streaming
			req.Stream = false
			resp, err := prov.Messages(c.Request.Context(), key, &req)
			if err != nil {
				respErr = err
				g.handleProviderError(c, provider, err)
				return
			}
			c.JSON(http.StatusOK, resp)
			return
		}

		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")

		// Store model for streaming helpers
		c.Set("model", req.Model)

		respErr = g.streamNativeWithDisconnectHandling(c, key, &req, prov, provider, "messages", start)
		if respErr != nil {
			g.logger.Error("Messages stream error", zap.String("provider", provider), zap.Error(respErr))
		}
	} else {
		resp, err := prov.Messages(c.Request.Context(), key, &req)
		if err != nil {
			respErr = err
			g.handleProviderError(c, provider, err)
			return
		}
		c.JSON(http.StatusOK, resp)
	}
}

func (g *Gateway) handleCountTokens(c *gin.Context) {
	var req providers.CountTokensRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
		return
	}

	tenant := c.GetString("tenant")
	if tenant == "" {
		tenant = "default"
	}

	provider, modelID, _, err := g.resolveRouteForRequest(c.Request.Context(), "messages", req.Model, tenant)
	if err != nil {
		g.writeError(c, http.StatusBadRequest, "model_not_found", err.Error())
		return
	}

	req.Model = modelID

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	start := time.Now()
	resp, err := prov.CountTokens(c.Request.Context(), key, &req)
	if err != nil {
		g.handleProviderError(c, provider, err)
		return
	}

	if g.metrics != nil {
		g.metrics.RecordRequest(provider, "messages", "POST", c.Writer.Status(), time.Since(start))
	}

	c.JSON(http.StatusOK, resp)
}

// ============================================================
// Embeddings Handler
// ============================================================

func (g *Gateway) handleEmbeddings(c *gin.Context) {
	var req providers.EmbeddingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
		return
	}

	tenant := c.GetString("tenant")
	if tenant == "" {
		tenant = "default"
	}

	// Embeddings are typically only supported by NVIDIA and OpenRouter
	provider, modelID, _, err := g.resolveRouteForRequest(c.Request.Context(), "embeddings", req.Model, tenant)
	if err != nil {
		g.writeError(c, http.StatusBadRequest, "model_not_found", err.Error())
		return
	}

	req.Model = modelID

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	start := time.Now()
	resp, err := prov.Embeddings(c.Request.Context(), key, &req)
	if err != nil {
		// Record model outcome to registry (async, off hot path)
		credentialHash := key.Hash
		g.recordModelOutcomeAsync(provider, modelID, credentialHash, "error", int(time.Since(start).Milliseconds()), 0, 0, err.Error())
		g.handleProviderError(c, provider, err)
		return
	}

	if g.metrics != nil {
		g.metrics.RecordRequest(provider, "embeddings", "POST", c.Writer.Status(), time.Since(start))
	}
	// Record model outcome to registry (async, off hot path)
	credentialHash := key.Hash
	g.recordModelOutcomeAsync(provider, modelID, credentialHash, "success", int(time.Since(start).Milliseconds()), 0, 0, "")

	c.JSON(http.StatusOK, resp)
}

// ============================================================
// Rerank Handler (NVIDIA)
// ============================================================

func (g *Gateway) handleRerank(c *gin.Context) {
	var req providers.RerankRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
		return
	}

	tenant := c.GetString("tenant")
	if tenant == "" {
		tenant = "default"
	}

	// Rerank is NVIDIA-specific (NeMo Retriever)
	provider := "nvidia"
	if _, ok := g.providers[provider]; !ok {
		g.writeError(c, http.StatusNotImplemented, "not_supported", "Rerank requires NVIDIA provider")
		return
	}

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	start := time.Now()
	resp, err := prov.Rerank(c.Request.Context(), key, &req)
	if err != nil {
		// Record model outcome to registry (async, off hot path)
		credentialHash := key.Hash
		g.recordModelOutcomeAsync(provider, req.Model, credentialHash, "error", int(time.Since(start).Milliseconds()), 0, 0, err.Error())
		g.handleProviderError(c, provider, err)
		return
	}

	if g.metrics != nil {
		g.metrics.RecordRequest(provider, "rerank", "POST", c.Writer.Status(), time.Since(start))
	}
	// Record model outcome to registry (async, off hot path)
	credentialHash := key.Hash
	g.recordModelOutcomeAsync(provider, req.Model, credentialHash, "success", int(time.Since(start).Milliseconds()), 0, 0, "")

	c.JSON(http.StatusOK, resp)
}

// ============================================================
// Images Handlers (NVIDIA, OpenRouter)
// ============================================================

func (g *Gateway) handleImagesGenerations(c *gin.Context) {
	var req providers.ImagesGenerationsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
		return
	}
	g.handleImages(c, "generations", &req)
}

func (g *Gateway) handleImagesEdits(c *gin.Context) {
	var req providers.ImagesEditsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
		return
	}
	g.handleImages(c, "edits", &req)
}

func (g *Gateway) handleImagesVariations(c *gin.Context) {
	var req providers.ImagesVariationsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
		return
	}
	g.handleImages(c, "variations", &req)
}

func (g *Gateway) handleImages(c *gin.Context, operation string, req interface{}) {
	tenant := c.GetString("tenant")
	if tenant == "" {
		tenant = "default"
	}

	// Images supported by NVIDIA and OpenRouter
	provider := g.selectProviderForSurface("images")
	if provider == "" {
		g.writeError(c, http.StatusNotImplemented, "not_supported", "No provider supports images")
		return
	}

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	start := time.Now()
	var resp interface{}

	switch operation {
	case "generations":
		if r, ok := req.(*providers.ImagesGenerationsRequest); ok {
			resp, err = prov.ImagesGenerations(c.Request.Context(), key, r)
		}
	case "edits":
		if r, ok := req.(*providers.ImagesEditsRequest); ok {
			resp, err = prov.ImagesEdits(c.Request.Context(), key, r)
		}
	case "variations":
		if r, ok := req.(*providers.ImagesVariationsRequest); ok {
			resp, err = prov.ImagesVariations(c.Request.Context(), key, r)
		}
	default:
		err = fmt.Errorf("unknown images operation: %s", operation)
	}

	if err != nil {
		// Record model outcome to registry (async, off hot path)
		credentialHash := key.Hash
		modelID := ""
		switch r := req.(type) {
		case *providers.ImagesGenerationsRequest:
			modelID = r.Model
		case *providers.ImagesEditsRequest:
			modelID = r.Model
		case *providers.ImagesVariationsRequest:
			modelID = r.Model
		}
		g.recordModelOutcomeAsync(provider, modelID, credentialHash, "error", int(time.Since(start).Milliseconds()), 0, 0, err.Error())
		g.handleProviderError(c, provider, err)
		return
	}

	if g.metrics != nil {
		g.metrics.RecordRequest(provider, "images", "POST", c.Writer.Status(), time.Since(start))
	}
	// Record model outcome to registry (async, off hot path)
	credentialHash := key.Hash
	modelID := ""
	switch r := req.(type) {
	case *providers.ImagesGenerationsRequest:
		modelID = r.Model
	case *providers.ImagesEditsRequest:
		modelID = r.Model
	case *providers.ImagesVariationsRequest:
		modelID = r.Model
	}
	g.recordModelOutcomeAsync(provider, modelID, credentialHash, "success", int(time.Since(start).Milliseconds()), 0, 0, "")

	c.JSON(http.StatusOK, resp)
}

// ============================================================
// NVIDIA Specific Handlers
// ============================================================

func (g *Gateway) handleRanking(c *gin.Context) {
	var req providers.RankingRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
		return
	}

	provider := "nvidia"
	if _, ok := g.providers[provider]; !ok {
		g.writeError(c, http.StatusNotImplemented, "not_supported", "Ranking requires NVIDIA provider")
		return
	}

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	start := time.Now()
	resp, err := prov.Ranking(c.Request.Context(), key, &req)
	if err != nil {
		// Record model outcome to registry (async, off hot path)
		credentialHash := key.Hash
		g.recordModelOutcomeAsync(provider, req.Model, credentialHash, "error", int(time.Since(start).Milliseconds()), 0, 0, err.Error())
		g.handleProviderError(c, provider, err)
		return
	}

	if g.metrics != nil {
		g.metrics.RecordRequest(provider, "ranking", "POST", c.Writer.Status(), time.Since(start))
	}
	// Record model outcome to registry (async, off hot path)
	credentialHash := key.Hash
	g.recordModelOutcomeAsync(provider, req.Model, credentialHash, "success", int(time.Since(start).Milliseconds()), 0, 0, "")

	c.JSON(http.StatusOK, resp)
}

func (g *Gateway) handleEngines(c *gin.Context) {
	provider := "nvidia"
	if _, ok := g.providers[provider]; !ok {
		g.writeError(c, http.StatusNotImplemented, "not_supported", "Engines requires NVIDIA provider")
		return
	}

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	start := time.Now()
	resp, err := prov.Engines(c.Request.Context(), key)
	if err != nil {
		// Record model outcome to registry (async, off hot path)
		credentialHash := key.Hash
		g.recordModelOutcomeAsync(provider, "engines", credentialHash, "error", int(time.Since(start).Milliseconds()), 0, 0, err.Error())
		g.handleProviderError(c, provider, err)
		return
	}

	if g.metrics != nil {
		g.metrics.RecordRequest(provider, "engines", "GET", c.Writer.Status(), time.Since(start))
	}
	// Record model outcome to registry (async, off hot path)
	credentialHash := key.Hash
	g.recordModelOutcomeAsync(provider, "engines", credentialHash, "success", int(time.Since(start).Milliseconds()), 0, 0, "")

	c.JSON(http.StatusOK, resp)
}

func (g *Gateway) handleEvents(c *gin.Context) {
	provider := "nvidia"
	if _, ok := g.providers[provider]; !ok {
		g.writeError(c, http.StatusNotImplemented, "not_supported", "Events requires NVIDIA provider")
		return
	}

	prov := g.providers[provider]
	key, release, err := g.keyPools[provider].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	inFlightStreams.WithLabelValues(provider).Inc()
	defer inFlightStreams.WithLabelValues(provider).Dec()

	start := time.Now()
	var respErr error

	defer func() {
		if g.metrics != nil {
			g.metrics.RecordRequest(provider, "events", "GET", c.Writer.Status(), time.Since(start))
		}
		// Record model outcome to registry (async, off hot path)
		credentialHash := key.Hash
		outcome := "success"
		errMsg := ""
		if respErr != nil {
			outcome = "error"
			errMsg = respErr.Error()
		}
		latencyMs := int(time.Since(start).Milliseconds())
		g.recordModelOutcomeAsync(provider, "events", credentialHash, outcome, latencyMs, 0, 0, errMsg)
	}()

	// Accept header negotiation
	accept := c.GetHeader("Accept")
	if accept != "" && !strings.Contains(accept, "text/event-stream") && !strings.Contains(accept, "*/*") {
		g.writeError(c, http.StatusNotAcceptable, "not_acceptable", "Events endpoint requires Accept: text/event-stream")
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	// Use native streaming with disconnect handling
	respErr = g.streamNativeWithDisconnectHandling(c, key, nil, prov, provider, "events", start)
	if respErr != nil {
		g.logger.Error("Events stream error", zap.String("provider", provider), zap.Error(respErr))
	}
}

// ============================================================
// OpenRouter Specific Handlers
// ============================================================

func (g *Gateway) handleCatalog(c *gin.Context) {
	prov, ok := g.providers["openrouter"]
	if !ok {
		g.writeError(c, http.StatusNotImplemented, "not_supported", "OpenRouter provider not enabled")
		return
	}
	orProv, ok := prov.(*openrouter.OpenRouterProvider)
	if !ok {
		g.writeError(c, http.StatusInternalServerError, "internal_error", "Invalid provider type")
		return
	}

	path := c.Param("path")
	key, release, err := g.keyPools["openrouter"].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	start := time.Now()
	result, err := orProv.Catalog(c.Request.Context(), key, path)
	if err != nil {
		g.handleProviderError(c, "openrouter", err)
		return
	}

	if g.metrics != nil {
		g.metrics.RecordRequest("openrouter", "catalog", "GET", c.Writer.Status(), time.Since(start))
	}

	c.JSON(http.StatusOK, result)
}

// OpenRouter Key Management
func (g *Gateway) handleOpenRouterCreateKey(c *gin.Context) {
	g.handleOpenRouterKeyManagementAction(c, "create")
}

func (g *Gateway) handleOpenRouterListKeys(c *gin.Context) {
	g.handleOpenRouterKeyManagementAction(c, "list")
}

func (g *Gateway) handleOpenRouterDeleteKey(c *gin.Context) {
	g.handleOpenRouterKeyManagementAction(c, "delete")
}

func (g *Gateway) handleOpenRouterKeyManagement(c *gin.Context) {
	// Determine action from HTTP method and path
	method := c.Request.Method
	path := c.Request.URL.Path
	action := ""

	if strings.HasSuffix(path, "/keys/rotate") {
		action = "rotate"
	} else if strings.HasSuffix(path, "/keys/usage") {
		action = "usage"
	} else if strings.HasSuffix(path, "/keys") {
		if method == "POST" {
			action = "create"
		} else if method == "GET" {
			action = "list"
		}
	} else if strings.Contains(path, "/keys/") {
		if method == "GET" {
			action = "get"
		} else if method == "PATCH" {
			action = "update"
		} else if method == "DELETE" {
			action = "delete"
		}
	}

	if action == "" {
		g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid key management request")
		return
	}

	g.handleOpenRouterKeyManagementAction(c, action)
}

func (g *Gateway) handleOpenRouterKeyManagementAction(c *gin.Context, action string) {
	prov, ok := g.providers["openrouter"]
	if !ok {
		g.writeError(c, http.StatusNotImplemented, "not_supported", "OpenRouter provider not enabled")
		return
	}
	orProv, ok := prov.(*openrouter.OpenRouterProvider)
	if !ok {
		g.writeError(c, http.StatusInternalServerError, "internal_error", "Invalid provider type")
		return
	}

	key, release, err := g.keyPools["openrouter"].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	var result interface{}
	var httpErr error

	switch action {
	case "create":
		var req providers.OpenRouterCreateKeyRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
			return
		}
		result, httpErr = orProv.OpenRouterCreateKey(c.Request.Context(), key, &req)
	case "list":
		result, httpErr = orProv.OpenRouterListKeys(c.Request.Context(), key)
	case "delete":
		keyID := c.Param("key_id")
		if keyID == "" {
			g.writeError(c, http.StatusBadRequest, "invalid_request", "key_id parameter required")
			return
		}
		httpErr = orProv.OpenRouterDeleteKey(c.Request.Context(), key, keyID)
	case "get":
		keyID := c.Param("key_id")
		if keyID == "" {
			g.writeError(c, http.StatusBadRequest, "invalid_request", "key_id parameter required")
			return
		}
		result, httpErr = orProv.OpenRouterGetKey(c.Request.Context(), key, keyID)
	case "update":
		keyID := c.Param("key_id")
		if keyID == "" {
			g.writeError(c, http.StatusBadRequest, "invalid_request", "key_id parameter required")
			return
		}
		var req providers.OpenRouterCreateKeyRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
			return
		}
		result, httpErr = orProv.OpenRouterUpdateKey(c.Request.Context(), key, keyID, &req)
	case "rotate":
		var req struct {
			OldKeyHash string `json:"old_key_hash"`
			NewName    string `json:"new_name"`
			NewLimit   *int   `json:"new_limit"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			g.writeError(c, http.StatusBadRequest, "invalid_request", "Invalid request: "+err.Error())
			return
		}
		if req.OldKeyHash == "" {
			g.writeError(c, http.StatusBadRequest, "invalid_request", "old_key_hash required")
			return
		}
		result, httpErr = orProv.OpenRouterRotateKey(c.Request.Context(), key, req.OldKeyHash, req.NewName, req.NewLimit)
	case "usage":
		result, httpErr = orProv.OpenRouterKeyUsage(c.Request.Context(), key)
	}

	if httpErr != nil {
		g.handleProviderError(c, "openrouter", httpErr)
		return
	}
	if result != nil {
		c.JSON(http.StatusOK, result)
	} else {
		c.Status(http.StatusNoContent)
	}
}

// MCP
func (g *Gateway) handleMCP(c *gin.Context) {
	prov, ok := g.providers["openrouter"]
	if !ok {
		g.writeError(c, http.StatusNotImplemented, "not_supported", "OpenRouter provider not enabled")
		return
	}
	orProv, ok := prov.(*openrouter.OpenRouterProvider)
	if !ok {
		g.writeError(c, http.StatusInternalServerError, "internal_error", "Invalid provider type")
		return
	}

	path := c.Param("path")
	key, release, err := g.keyPools["openrouter"].Acquire(c.Request.Context())
	if err != nil {
		g.writeError(c, http.StatusTooManyRequests, "no_keys_available", "No available keys: "+err.Error())
		return
	}
	defer release(nil)

	g.inFlight.Add(1)
	g.drainWG.Add(1)
	defer func() {
		g.inFlight.Add(-1)
		g.drainWG.Done()
	}()

	start := time.Now()
	if err := orProv.MCP(c.Request.Context(), key, path, c.Writer); err != nil {
		g.logger.Error("MCP error", zap.String("provider", "openrouter"), zap.Error(err))
	}

	if g.metrics != nil {
		g.metrics.RecordRequest("openrouter", "mcp", "GET", c.Writer.Status(), time.Since(start))
	}
}

// ============================================================
// Routing and Translation Logic
// ============================================================

// resolveRouteForRequest determines the provider, upstream model ID, and routing plan
func (g *Gateway) resolveRouteForRequest(ctx context.Context, clientProtocol, modelID, tenant string) (provider, upstreamID string, plan *discovery.RoutePlan, err error) {
	if modelID == "" {
		return "", "", nil, fmt.Errorf("model is required")
	}

	// Check if it's a canonical wrapper model: wrapper-<provider>/<model>
	if strings.HasPrefix(modelID, "wrapper-") {
		parts := strings.SplitN(strings.TrimPrefix(modelID, "wrapper-"), "/", 2)
		if len(parts) == 2 {
			provider = parts[0]
			upstreamID = parts[1]
			// Verify provider exists and is enabled
			cfg := g.config.Snapshot()
			if pc, ok := cfg.Providers[provider]; ok && pc.Enabled {
				// Check plan cache for routing info
				if g.planCache != nil {
					plan = g.planCache.GetOrDefault(provider, clientProtocol, upstreamID, "")
					if plan != nil {
						planCacheHits.WithLabelValues(provider).Inc()
					} else {
						planCacheMisses.WithLabelValues(provider).Inc()
					}
				}
				return provider, upstreamID, plan, nil
			}
			return "", "", nil, fmt.Errorf("provider %s not found or disabled", provider)
		}
		return "", "", nil, fmt.Errorf("invalid canonical model format")
	}

	// Check registry for model
	model := g.registry.GetModelByCanonicalID(ctx, modelID)
	if model != nil {
		provider = model.Provider
		upstreamID = model.UpstreamID
		if g.planCache != nil {
			plan = g.planCache.GetOrDefault(provider, clientProtocol, upstreamID, "")
			if plan != nil {
				planCacheHits.WithLabelValues(provider).Inc()
			} else {
				planCacheMisses.WithLabelValues(provider).Inc()
			}
		}
		return provider, upstreamID, plan, nil
	}

	// Try to find provider that has this model - use deterministic priority order
	cfg := g.config.Snapshot()
	// Priority order per surface
	var priority []string
	switch clientProtocol {
	case "responses", "messages":
		priority = []string{"nous", "nvidia", "openrouter", "coarena"}
	case "chat":
		priority = []string{"nvidia", "openrouter", "nous", "coarena"}
	case "embeddings":
		priority = []string{"nvidia", "openrouter"}
	case "images":
		priority = []string{"nvidia", "openrouter"}
	case "rerank", "ranking", "engines", "events":
		priority = []string{"nvidia"}
	default:
		priority = []string{"nvidia", "openrouter", "nous", "coarena"}
	}
	for _, name := range priority {
		pc, ok := cfg.Providers[name]
		if !ok || !pc.Enabled {
			continue
		}
		if prov, ok := g.providers[name]; ok {
			// For Nous, check native discovery
			if name == "nous" {
				if nousProv, ok := prov.(*nous.NousProvider); ok {
					if nousProv.IsKnownModel(modelID) {
						if g.planCache != nil {
							plan = g.planCache.GetOrDefault("nous", clientProtocol, modelID, "")
						}
						return "nous", modelID, plan, nil
					}
				}
			}
			// For Coarena, check native discovery
			if name == "coarena" {
				if coarenaProv, ok := prov.(*coarena.CoarenaProvider); ok {
					if coarenaProv.IsKnownModel(modelID) {
						if g.planCache != nil {
							plan = g.planCache.GetOrDefault("coarena", clientProtocol, modelID, "")
						}
						return "coarena", modelID, plan, nil
					}
				}
			}
			// For NVIDIA and OpenRouter, check if they support the model
			if name == "nvidia" || name == "openrouter" {
				// Could check model catalog, for now assume they support it
				if g.planCache != nil {
					plan = g.planCache.GetOrDefault(name, clientProtocol, modelID, "")
				}
				return name, modelID, plan, nil
			}
		}
	}

	// Default to first available provider with keys
	for name, kp := range g.keyPools {
		if kp.Stats().AvailableKeys > 0 {
			if g.planCache != nil {
				plan = g.planCache.GetOrDefault(name, clientProtocol, modelID, "")
			}
			return name, modelID, plan, nil
		}
	}

	return "", "", nil, fmt.Errorf("no available provider for model %s", modelID)
}

// selectDefaultProviderForSurface selects a default provider for a given surface
func (g *Gateway) selectDefaultProviderForSurface(surface string) string {
	cfg := g.config.Snapshot()
	// Priority order based on surface
	var priority []string
	switch surface {
	case "responses", "messages":
		priority = []string{"nous", "nvidia", "openrouter", "coarena"}
	case "chat":
		priority = []string{"nvidia", "openrouter", "nous", "coarena"}
	case "embeddings":
		priority = []string{"nvidia", "openrouter"}
	case "images":
		priority = []string{"nvidia", "openrouter"}
	case "rerank", "ranking", "engines", "events":
		priority = []string{"nvidia"}
	default:
		priority = []string{"nvidia", "openrouter", "nous", "coarena"}
	}

	for _, name := range priority {
		if pc, ok := cfg.Providers[name]; ok && pc.Enabled {
			if kp, ok := g.keyPools[name]; ok && kp.Stats().AvailableKeys > 0 {
				return name
			}
		}
	}
	return ""
}

// selectProviderForSurface selects any provider that supports the surface
func (g *Gateway) selectProviderForSurface(surface string) string {
	return g.selectDefaultProviderForSurface(surface)
}

// ============================================================
// Translation Handlers
// ============================================================

func (g *Gateway) handleTranslatedChatCompletions(c *gin.Context, prov providers.Provider, key *keypool.Key, req *providers.ChatCompletionRequest, plan *discovery.RoutePlan, isStream bool, start time.Time) {
	translationCounter.WithLabelValues(prov.Name(), "chat", plan.UpstreamProtocol, "attempt").Inc()

	if isStream {
		g.handleTranslatedChatCompletionsStream(c, prov, key, req, plan, start)
		return
	}

	// Non-streaming translation
	switch plan.Converter {
	case "chat_to_responses":
		// Translate Chat -> Responses
		responsesReq, terr := g.translator.ChatToResponses(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "chat", "responses", "error").Inc()
			return
		}
		responsesReq.Model = req.Model

		resp, terr := prov.Responses(c.Request.Context(), key, responsesReq)
		if terr != nil {
			g.handleProviderError(c, prov.Name(), terr)
			translationCounter.WithLabelValues(prov.Name(), "chat", "responses", "upstream_error").Inc()
			return
		}

		// Translate response back
		chatResp, terr := g.translator.ResponsesToChatResponse(resp)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate response: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "chat", "responses", "response_error").Inc()
			return
		}

		translationCounter.WithLabelValues(prov.Name(), "chat", "responses", "success").Inc()
		c.JSON(http.StatusOK, chatResp)

	case "chat_to_messages":
		// Translate Chat -> Messages
		messagesReq, terr := g.translator.ChatToMessages(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "chat", "messages", "error").Inc()
			return
		}
		messagesReq.Model = req.Model

		resp, terr := prov.Messages(c.Request.Context(), key, messagesReq)
		if terr != nil {
			g.handleProviderError(c, prov.Name(), terr)
			translationCounter.WithLabelValues(prov.Name(), "chat", "messages", "upstream_error").Inc()
			return
		}

		// Translate response back
		chatResp, terr := g.translator.MessagesResponseToChat(resp)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate response: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "chat", "messages", "response_error").Inc()
			return
		}

		translationCounter.WithLabelValues(prov.Name(), "chat", "messages", "success").Inc()
		c.JSON(http.StatusOK, chatResp)

	default:
		g.writeError(c, http.StatusNotImplemented, "translation_not_supported", fmt.Sprintf("Converter %s not implemented", plan.Converter))
		translationCounter.WithLabelValues(prov.Name(), "chat", plan.UpstreamProtocol, "unknown_converter").Inc()
	}
}

func (g *Gateway) handleTranslatedChatCompletionsStream(c *gin.Context, prov providers.Provider, key *keypool.Key, req *providers.ChatCompletionRequest, plan *discovery.RoutePlan, start time.Time) {
	translationCounter.WithLabelValues(prov.Name(), "chat", plan.UpstreamProtocol, "streaming_attempt").Inc()

	// Set SSE headers
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		g.writeError(c, http.StatusInternalServerError, "streaming_not_supported", "Streaming not supported")
		return
	}

	// Check Accept header for streaming negotiation
	accept := c.GetHeader("Accept")
	if accept != "" && !strings.Contains(accept, "text/event-stream") && !strings.Contains(accept, "*/*") {
		// Client doesn't accept SSE, fall back to non-streaming
		c.Header("Content-Type", "application/json")
		req.Stream = false
		g.handleTranslatedChatCompletions(c, prov, key, req, plan, false, start)
		return
	}

	// Translate request based on converter
	var upstreamReq interface{}
	var upstreamStreamFunc func(context.Context, *keypool.Key, interface{}, http.ResponseWriter) error

	switch plan.Converter {
	case "chat_to_responses":
		responsesReq, terr := g.translator.ChatToResponses(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "chat", "responses", "error").Inc()
			return
		}
		responsesReq.Model = req.Model
		responsesReq.Stream = true
		responsesReq.StreamOptions = req.StreamOptions
		upstreamReq = responsesReq
		upstreamStreamFunc = func(ctx context.Context, k *keypool.Key, r interface{}, w http.ResponseWriter) error {
			return prov.ResponsesStream(ctx, k, r.(*providers.ResponsesRequest), w)
		}

	case "chat_to_messages":
		messagesReq, terr := g.translator.ChatToMessages(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "chat", "messages", "error").Inc()
			return
		}
		messagesReq.Model = req.Model
		messagesReq.Stream = true
		upstreamReq = messagesReq
		upstreamStreamFunc = func(ctx context.Context, k *keypool.Key, r interface{}, w http.ResponseWriter) error {
			return prov.MessagesStream(ctx, k, r.(*providers.MessagesRequest), w)
		}

	default:
		g.writeError(c, http.StatusNotImplemented, "translation_not_supported", fmt.Sprintf("Converter %s not implemented for streaming", plan.Converter))
		translationCounter.WithLabelValues(prov.Name(), "chat", plan.UpstreamProtocol, "unknown_converter_streaming").Inc()
		return
	}

	// Create a pipe for upstream response
	pr, pw := io.Pipe()
	upstreamErrCh := make(chan error, 1)
	pipeWriter := newPipeResponseWriter(pw)

	// Start upstream streaming in background
	go func() {
		defer pw.Close()
		upstreamErrCh <- upstreamStreamFunc(c.Request.Context(), key, upstreamReq, pipeWriter)
	}()

	// Handle client disconnect
	clientGone := c.Request.Context().Done()

	// Use appropriate streaming state for translation
	switch plan.Converter {
	case "chat_to_messages":
		g.streamChatToMessages(c, pr, flusher, clientGone, upstreamErrCh, start, prov.Name())
	case "chat_to_responses":
		g.streamChatToResponses(c, pr, flusher, clientGone, upstreamErrCh, start, prov.Name())
	}

	translationCounter.WithLabelValues(prov.Name(), "chat", plan.UpstreamProtocol, "streaming_success").Inc()
}

func (g *Gateway) handleTranslatedResponses(c *gin.Context, prov providers.Provider, key *keypool.Key, req *providers.ResponsesRequest, plan *discovery.RoutePlan, isStream bool, start time.Time) {
	translationCounter.WithLabelValues(prov.Name(), "responses", plan.UpstreamProtocol, "attempt").Inc()

	if isStream {
		g.handleTranslatedResponsesStream(c, prov, key, req, plan, start)
		return
	}

	switch plan.Converter {
	case "responses_to_chat":
		// Translate Responses -> Chat
		chatReq, terr := g.translator.ResponsesToChat(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "responses", "chat", "error").Inc()
			return
		}
		chatReq.Model = req.Model

		resp, terr := prov.ChatCompletions(c.Request.Context(), key, chatReq)
		if terr != nil {
			g.handleProviderError(c, prov.Name(), terr)
			translationCounter.WithLabelValues(prov.Name(), "responses", "chat", "upstream_error").Inc()
			return
		}

		// Translate response back
		responsesResp, terr := g.translator.ChatToResponsesResponse(resp)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate response: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "responses", "chat", "response_error").Inc()
			return
		}

		translationCounter.WithLabelValues(prov.Name(), "responses", "chat", "success").Inc()
		c.JSON(http.StatusOK, responsesResp)

	case "responses_to_messages":
		// Translate Responses -> Messages
		messagesReq, terr := g.translator.ResponsesToMessages(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "responses", "messages", "error").Inc()
			return
		}
		messagesReq.Model = req.Model

		resp, terr := prov.Messages(c.Request.Context(), key, messagesReq)
		if terr != nil {
			g.handleProviderError(c, prov.Name(), terr)
			translationCounter.WithLabelValues(prov.Name(), "responses", "messages", "upstream_error").Inc()
			return
		}

		// Translate response back (via Chat as intermediate)
		chatResp, terr := g.translator.MessagesResponseToChat(resp)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate response: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "responses", "messages", "response_error").Inc()
			return
		}
		responsesResp, terr := g.translator.ChatToResponsesResponse(chatResp)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate response: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "responses", "messages", "response_error").Inc()
			return
		}

		translationCounter.WithLabelValues(prov.Name(), "responses", "messages", "success").Inc()
		c.JSON(http.StatusOK, responsesResp)

	default:
		g.writeError(c, http.StatusNotImplemented, "translation_not_supported", fmt.Sprintf("Converter %s not implemented", plan.Converter))
		translationCounter.WithLabelValues(prov.Name(), "responses", plan.UpstreamProtocol, "unknown_converter").Inc()
	}
}

func (g *Gateway) handleTranslatedResponsesStream(c *gin.Context, prov providers.Provider, key *keypool.Key, req *providers.ResponsesRequest, plan *discovery.RoutePlan, start time.Time) {
	translationCounter.WithLabelValues(prov.Name(), "responses", plan.UpstreamProtocol, "streaming_attempt").Inc()

	// Set SSE headers
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		g.writeError(c, http.StatusInternalServerError, "streaming_not_supported", "Streaming not supported")
		return
	}

	// Check Accept header
	accept := c.GetHeader("Accept")
	if accept != "" && !strings.Contains(accept, "text/event-stream") && !strings.Contains(accept, "*/*") {
		c.Header("Content-Type", "application/json")
		req.Stream = false
		g.handleTranslatedResponses(c, prov, key, req, plan, false, start)
		return
	}

	var upstreamReq interface{}
	var upstreamStreamFunc func(context.Context, *keypool.Key, interface{}, http.ResponseWriter) error

	switch plan.Converter {
	case "responses_to_chat":
		chatReq, terr := g.translator.ResponsesToChat(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "responses", "chat", "error").Inc()
			return
		}
		chatReq.Model = req.Model
		chatReq.Stream = true
		chatReq.StreamOptions = req.StreamOptions
		upstreamReq = chatReq
		upstreamStreamFunc = func(ctx context.Context, k *keypool.Key, r interface{}, w http.ResponseWriter) error {
			return prov.ChatCompletionsStream(ctx, k, r.(*providers.ChatCompletionRequest), w)
		}

	case "responses_to_messages":
		messagesReq, terr := g.translator.ResponsesToMessages(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "responses", "messages", "error").Inc()
			return
		}
		messagesReq.Model = req.Model
		messagesReq.Stream = true
		upstreamReq = messagesReq
		upstreamStreamFunc = func(ctx context.Context, k *keypool.Key, r interface{}, w http.ResponseWriter) error {
			return prov.MessagesStream(ctx, k, r.(*providers.MessagesRequest), w)
		}

	default:
		g.writeError(c, http.StatusNotImplemented, "translation_not_supported", fmt.Sprintf("Converter %s not implemented for streaming", plan.Converter))
		translationCounter.WithLabelValues(prov.Name(), "responses", plan.UpstreamProtocol, "unknown_converter_streaming").Inc()
		return
	}

	// Create a pipe for upstream response
	pr, pw := io.Pipe()
	upstreamErrCh := make(chan error, 1)
	pipeWriter := newPipeResponseWriter(pw)

	// Start upstream streaming in background
	go func() {
		defer pw.Close()
		upstreamErrCh <- upstreamStreamFunc(c.Request.Context(), key, upstreamReq, pipeWriter)
	}()

	// Handle client disconnect
	clientGone := c.Request.Context().Done()

	// Use appropriate streaming state for translation
	switch plan.Converter {
	case "responses_to_chat":
		g.streamResponsesToChat(c, pr, flusher, clientGone, upstreamErrCh, start, prov.Name())
	case "responses_to_messages":
		g.streamResponsesToMessages(c, pr, flusher, clientGone, upstreamErrCh, start, prov.Name())
	}

	translationCounter.WithLabelValues(prov.Name(), "responses", plan.UpstreamProtocol, "streaming_success").Inc()
}

func (g *Gateway) handleTranslatedMessages(c *gin.Context, prov providers.Provider, key *keypool.Key, req *providers.MessagesRequest, plan *discovery.RoutePlan, isStream bool, start time.Time) {
	translationCounter.WithLabelValues(prov.Name(), "messages", plan.UpstreamProtocol, "attempt").Inc()

	if isStream {
		g.handleTranslatedMessagesStream(c, prov, key, req, plan, start)
		return
	}

	switch plan.Converter {
	case "messages_to_chat":
		// Translate Messages -> Chat
		chatReq, terr := g.translator.MessagesToChat(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "messages", "chat", "error").Inc()
			return
		}
		chatReq.Model = req.Model

		resp, terr := prov.ChatCompletions(c.Request.Context(), key, chatReq)
		if terr != nil {
			g.handleProviderError(c, prov.Name(), terr)
			translationCounter.WithLabelValues(prov.Name(), "messages", "chat", "upstream_error").Inc()
			return
		}

		// Translate response back
		messagesResp, terr := g.translator.ChatResponseToMessages(resp)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate response: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "messages", "chat", "response_error").Inc()
			return
		}

		translationCounter.WithLabelValues(prov.Name(), "messages", "chat", "success").Inc()
		c.JSON(http.StatusOK, messagesResp)

	case "messages_to_responses":
		// Translate Messages -> Responses
		responsesReq, terr := g.translator.MessagesToResponses(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "messages", "responses", "error").Inc()
			return
		}
		responsesReq.Model = req.Model

		resp, terr := prov.Responses(c.Request.Context(), key, responsesReq)
		if terr != nil {
			g.handleProviderError(c, prov.Name(), terr)
			translationCounter.WithLabelValues(prov.Name(), "messages", "responses", "upstream_error").Inc()
			return
		}

		// Translate response back (via Chat as intermediate)
		chatResp, terr := g.translator.ResponsesToChatResponse(resp)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate response: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "messages", "responses", "response_error").Inc()
			return
		}
		messagesResp, terr := g.translator.ChatResponseToMessages(chatResp)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate response: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "messages", "responses", "response_error").Inc()
			return
		}

		translationCounter.WithLabelValues(prov.Name(), "messages", "responses", "success").Inc()
		c.JSON(http.StatusOK, messagesResp)

	default:
		g.writeError(c, http.StatusNotImplemented, "translation_not_supported", fmt.Sprintf("Converter %s not implemented", plan.Converter))
		translationCounter.WithLabelValues(prov.Name(), "messages", plan.UpstreamProtocol, "unknown_converter").Inc()
	}
}

func (g *Gateway) handleTranslatedMessagesStream(c *gin.Context, prov providers.Provider, key *keypool.Key, req *providers.MessagesRequest, plan *discovery.RoutePlan, start time.Time) {
	translationCounter.WithLabelValues(prov.Name(), "messages", plan.UpstreamProtocol, "streaming_attempt").Inc()

	// Set SSE headers
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		g.writeError(c, http.StatusInternalServerError, "streaming_not_supported", "Streaming not supported")
		return
	}

	// Check Accept header
	accept := c.GetHeader("Accept")
	if accept != "" && !strings.Contains(accept, "text/event-stream") && !strings.Contains(accept, "*/*") {
		c.Header("Content-Type", "application/json")
		req.Stream = false
		g.handleTranslatedMessages(c, prov, key, req, plan, false, start)
		return
	}

	var upstreamReq interface{}
	var upstreamStreamFunc func(context.Context, *keypool.Key, interface{}, http.ResponseWriter) error

	switch plan.Converter {
	case "messages_to_chat":
		chatReq, terr := g.translator.MessagesToChat(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "messages", "chat", "error").Inc()
			return
		}
		chatReq.Model = req.Model
		chatReq.Stream = true
		chatReq.StreamOptions = req.StreamOptions
		upstreamReq = chatReq
		upstreamStreamFunc = func(ctx context.Context, k *keypool.Key, r interface{}, w http.ResponseWriter) error {
			return prov.ChatCompletionsStream(ctx, k, r.(*providers.ChatCompletionRequest), w)
		}

	case "messages_to_responses":
		responsesReq, terr := g.translator.MessagesToResponses(req)
		if terr != nil {
			g.writeError(c, http.StatusInternalServerError, "translation_error", "Failed to translate request: "+terr.Error())
			translationCounter.WithLabelValues(prov.Name(), "messages", "responses", "error").Inc()
			return
		}
		responsesReq.Model = req.Model
		responsesReq.Stream = true
		responsesReq.StreamOptions = req.StreamOptions
		upstreamReq = responsesReq
		upstreamStreamFunc = func(ctx context.Context, k *keypool.Key, r interface{}, w http.ResponseWriter) error {
			return prov.ResponsesStream(ctx, k, r.(*providers.ResponsesRequest), w)
		}

	default:
		g.writeError(c, http.StatusNotImplemented, "translation_not_supported", fmt.Sprintf("Converter %s not implemented for streaming", plan.Converter))
		translationCounter.WithLabelValues(prov.Name(), "messages", plan.UpstreamProtocol, "unknown_converter_streaming").Inc()
		return
	}

	// Create a pipe for upstream response
	pr, pw := io.Pipe()
	upstreamErrCh := make(chan error, 1)
	pipeWriter := newPipeResponseWriter(pw)

	// Start upstream streaming in background
	go func() {
		defer pw.Close()
		upstreamErrCh <- upstreamStreamFunc(c.Request.Context(), key, upstreamReq, pipeWriter)
	}()

	// Handle client disconnect
	clientGone := c.Request.Context().Done()

	// Use appropriate streaming state for translation
	switch plan.Converter {
	case "messages_to_chat":
		g.streamMessagesToChat(c, pr, flusher, clientGone, upstreamErrCh, start, prov.Name())
	case "messages_to_responses":
		g.streamMessagesToResponses(c, pr, flusher, clientGone, upstreamErrCh, start, prov.Name())
	}

	translationCounter.WithLabelValues(prov.Name(), "messages", plan.UpstreamProtocol, "streaming_success").Inc()
}

// ============================================================
// Streaming Translation Helpers
// ============================================================

// streamChatToMessages translates Chat Completions stream to Anthropic Messages stream
func (g *Gateway) streamChatToMessages(c *gin.Context, upstream io.Reader, flusher http.Flusher, clientGone <-chan struct{}, upstreamErrCh <-chan error, start time.Time, providerName string) {
	logger := g.logger.Named("stream_chat_to_messages")

	// Create Anthropic streaming state with heartbeat
	state := compatibility.NewAnthropicStreamState(logger, 15*time.Second)
	defer state.Close()

	// Create SSE parser for upstream
	parserConfig := streaming.DefaultParserConfig()
	parserConfig.Logger = logger
	parser := streaming.NewSSEParser(parserConfig)

	// Buffer for reading
	buf := make([]byte, 32*1024)

	// Emit function for Anthropic events
	emit := func(eventType string, data interface{}) {
		if eventType == "[DONE]" {
			c.Writer.Write([]byte("data: [DONE]\n\n"))
		} else if eventType == "heartbeat" {
			c.Writer.Write([]byte(": heartbeat\n\n"))
		} else {
			jsonData, _ := json.Marshal(data)
			if eventType != "" {
				c.Writer.Write([]byte("event: " + eventType + "\n"))
			}
			c.Writer.Write([]byte("data: " + string(jsonData) + "\n\n"))
		}
		flusher.Flush()
	}

	// Heartbeat ticker
	heartbeatTicker := time.NewTicker(15 * time.Second)
	defer heartbeatTicker.Stop()

	for {
		select {
		case <-clientGone:
			logger.Info("Client disconnected, canceling upstream")
			return
		case err := <-upstreamErrCh:
			if err != nil && err != io.EOF {
				logger.Error("Upstream error", zap.Error(err))
				emit("error", map[string]interface{}{
					"type": "error",
					"error": map[string]interface{}{
						"type":    "api_error",
						"message": err.Error(),
					},
				})
				c.Writer.Write([]byte("data: [DONE]\n\n"))
				flusher.Flush()
			}
			return
		case <-heartbeatTicker.C:
			// Emit heartbeat at clean boundary
			c.Writer.Write([]byte(": heartbeat\n\n"))
			flusher.Flush()
		default:
			// Read from upstream with timeout
			n, err := upstream.Read(buf)
			if n > 0 {
				if _, werr := parser.Write(buf[:n]); werr != nil {
					logger.Error("Parser write error", zap.Error(werr))
					return
				}

				// Process parsed frames
				for frame := range parser.Frames() {
					if frame.IsDone {
						// Upstream done - finalize
						state.Close()
						return
					}
					if frame.Data != "" {
						var chunk compatibility.ChatCompletionChunk
						if err := json.Unmarshal([]byte(frame.Data), &chunk); err == nil {
							if err := state.ProcessChatChunk(&chunk, func(event string, data interface{}) {
								if event == "heartbeat" {
									emit("heartbeat", nil)
								} else if event == "[DONE]" {
									emit("[DONE]", nil)
								} else {
									emit(event, data)
								}
							}); err != nil {
								logger.Error("ProcessChatChunk error", zap.Error(err))
							}
						}
					}
				}
			}
			if err == io.EOF {
				parser.Close()
				state.Close()
				return
			}
			if err != nil {
				logger.Error("Upstream read error", zap.Error(err))
				return
			}
		}
	}
}

// streamChatToResponses translates Chat Completions stream to Responses API stream
func (g *Gateway) streamChatToResponses(c *gin.Context, upstream io.Reader, flusher http.Flusher, clientGone <-chan struct{}, upstreamErrCh <-chan error, start time.Time, providerName string) {
	logger := g.logger.Named("stream_chat_to_responses")

	responseID := fmt.Sprintf("resp_%d", time.Now().UnixNano())
	model := c.GetString("model")
	if model == "" {
		model = "unknown"
	}

	state := compatibility.NewResponsesStreamState(logger, responseID, model, true, 15*time.Second)
	defer state.Close()

	parserConfig := streaming.DefaultParserConfig()
	parserConfig.Logger = logger
	parser := streaming.NewSSEParser(parserConfig)

	buf := make([]byte, 32*1024)
	heartbeatTicker := time.NewTicker(15 * time.Second)
	defer heartbeatTicker.Stop()

	// Track tool call state to avoid duplicate emissions
	toolCallArgsEmitted := make(map[int]bool) // Track if args delta was emitted for this fragment

	emit := func(eventType string, data interface{}) {
		if eventType == "[DONE]" {
			c.Writer.Write([]byte("data: [DONE]\n\n"))
		} else if eventType == "heartbeat" {
			c.Writer.Write([]byte(": heartbeat\n\n"))
		} else {
			jsonData, _ := json.Marshal(data)
			c.Writer.Write([]byte("event: " + eventType + "\n"))
			c.Writer.Write([]byte("data: " + string(jsonData) + "\n\n"))
		}
		flusher.Flush()
	}

	for {
		select {
		case <-clientGone:
			logger.Info("Client disconnected, canceling upstream")
			return
		case err := <-upstreamErrCh:
			if err != nil && err != io.EOF {
				logger.Error("Upstream error", zap.Error(err))
				emit("response.failed", compatibility.ResponseFailedEvent{
					Type: "response.failed",
					Error: map[string]interface{}{
						"type":    "api_error",
						"message": err.Error(),
					},
				})
				c.Writer.Write([]byte("data: [DONE]\n\n"))
				flusher.Flush()
			}
			return
		case <-heartbeatTicker.C:
			c.Writer.Write([]byte(": heartbeat\n\n"))
			flusher.Flush()
		default:
			n, err := upstream.Read(buf)
			if n > 0 {
				if _, werr := parser.Write(buf[:n]); werr != nil {
					logger.Error("Parser write error", zap.Error(werr))
					return
				}

				for frame := range parser.Frames() {
					if frame.IsDone {
						state.Close()
						return
					}
					if frame.Data != "" {
						var chunk compatibility.ChatCompletionChunk
						if err := json.Unmarshal([]byte(frame.Data), &chunk); err == nil {
							// Convert Chat chunk to Responses events
							for _, choice := range chunk.Choices {
								if contentStr, ok := choice.Delta.Content.(string); ok && contentStr != "" {
									emit("response.output_text.delta", compatibility.ResponseOutputTextDeltaEvent{
										Type:        "response.output_text.delta",
										Delta:       contentStr,
										ItemID:      "msg_0",
										OutputIndex: 0,
									})
								}
								// Handle reasoning/thinking content
								if contentArr, ok := choice.Delta.Content.([]interface{}); ok {
									for _, part := range contentArr {
										if partMap, ok := part.(map[string]interface{}); ok {
											if partType, ok := partMap["type"].(string); ok && partType == "reasoning" {
												if reasoningText, ok := partMap["reasoning"].(string); ok && reasoningText != "" {
													emit("response.reasoning.delta", compatibility.ResponseReasoningDeltaEvent{
														Type:        "response.reasoning.delta",
														Delta:       reasoningText,
														ItemID:      "reasoning_0",
														OutputIndex: 0,
													})
												}
											}
										}
									}
								}
								// Handle thinking field directly
								if choice.Delta.Thinking != "" {
									emit("response.reasoning.delta", compatibility.ResponseReasoningDeltaEvent{
										Type:        "response.reasoning.delta",
										Delta:       choice.Delta.Thinking,
										ItemID:      "reasoning_0",
										OutputIndex: 0,
									})
								}
								for toolIdx, tc := range choice.Delta.ToolCalls {
									itemID := fmt.Sprintf("fc_%d", toolIdx)
									outputIndex := toolIdx

									// Emit name only once per tool call (first delta with name)
									if tc.Function.Name != "" && !toolCallArgsEmitted[toolIdx] {
										emit("response.function_call_arguments.delta", compatibility.ResponseFunctionCallArgumentsDeltaEvent{
											Type:        "response.function_call_arguments.delta",
											Delta:       tc.Function.Arguments, // Emit args with name in first emission
											ItemID:      itemID,
											OutputIndex: outputIndex,
											CallID:      tc.ID,
											Name:        tc.Function.Name,
										})
										toolCallArgsEmitted[toolIdx] = true
									} else if tc.Function.Arguments != "" && toolCallArgsEmitted[toolIdx] {
										// Subsequent fragments: emit only arguments delta (no name)
										emit("response.function_call_arguments.delta", compatibility.ResponseFunctionCallArgumentsDeltaEvent{
											Type:        "response.function_call_arguments.delta",
											Delta:       tc.Function.Arguments,
											ItemID:      itemID,
											OutputIndex: outputIndex,
											CallID:      tc.ID,
											Name:        "", // No name in subsequent deltas
										})
									}
								}
								finishReason := choice.FinishReason
								if finishReason != "" {
									// Build completed response
									resp := &compatibility.ResponsesResponse{
										ID:        responseID,
										Object:    "response",
										CreatedAt: time.Now().Unix(),
										Model:     model,
										Status:    "completed",
									}
									emit("response.completed", compatibility.ResponseCompletedEvent{
										Type:     "response.completed",
										Response: *resp,
									})
									c.Writer.Write([]byte("data: [DONE]\n\n"))
									flusher.Flush()
									return
								}
							}
						}
					}
				}
			}
			if err == io.EOF {
				parser.Close()
				state.Close()
				return
			}
			if err != nil {
				logger.Error("Upstream read error", zap.Error(err))
				return
			}
		}
	}
}

// streamResponsesToChat translates Responses stream to Chat Completions stream
func (g *Gateway) streamResponsesToChat(c *gin.Context, upstream io.Reader, flusher http.Flusher, clientGone <-chan struct{}, upstreamErrCh <-chan error, start time.Time, providerName string) {
	logger := g.logger.Named("stream_responses_to_chat")

	parserConfig := streaming.DefaultParserConfig()
	parserConfig.Logger = logger
	parser := streaming.NewSSEParser(parserConfig)

	buf := make([]byte, 32*1024)
	heartbeatTicker := time.NewTicker(15 * time.Second)
	defer heartbeatTicker.Stop()

	chunkID := fmt.Sprintf("chatcmpl_%d", time.Now().UnixNano())
	model := c.GetString("model")
	if model == "" {
		model = "unknown"
	}
	started := false

	_ = chunkID // Used in emitChunk closure
	_ = model   // Used in emitChunk closure

	emit := func(eventType string, data interface{}) {
		if eventType == "[DONE]" {
			c.Writer.Write([]byte("data: [DONE]\n\n"))
		} else if eventType == "heartbeat" {
			c.Writer.Write([]byte(": heartbeat\n\n"))
		} else {
			jsonData, _ := json.Marshal(data)
			if eventType != "" {
				c.Writer.Write([]byte("event: " + eventType + "\n"))
			}
			c.Writer.Write([]byte("data: " + string(jsonData) + "\n\n"))
		}
		flusher.Flush()
	}

	emitChunk := func(chunk streaming.ChatCompletionChunk) {
		jsonData, _ := json.Marshal(chunk)
		c.Writer.Write([]byte("data: " + string(jsonData) + "\n\n"))
		flusher.Flush()
	}

	for {
		select {
		case <-clientGone:
			logger.Info("Client disconnected, canceling upstream")
			return
		case err := <-upstreamErrCh:
			if err != nil && err != io.EOF {
				logger.Error("Upstream error", zap.Error(err))
				emit("error", map[string]interface{}{
					"type": "error",
					"error": map[string]interface{}{
						"type":    "api_error",
						"message": err.Error(),
					},
				})
				c.Writer.Write([]byte("data: [DONE]\n\n"))
				flusher.Flush()
			}
			return
		case <-heartbeatTicker.C:
			c.Writer.Write([]byte(": heartbeat\n\n"))
			flusher.Flush()
		default:
			n, err := upstream.Read(buf)
			if n > 0 {
				if _, werr := parser.Write(buf[:n]); werr != nil {
					logger.Error("Parser write error", zap.Error(werr))
					return
				}

				for frame := range parser.Frames() {
					if frame.IsDone {
						if !started {
							// Never started, emit empty completion
							emitChunk(streaming.ChatCompletionChunk{
								ID:      chunkID,
								Object:  "chat.completion.chunk",
								Created: time.Now().Unix(),
								Model:   model,
								Choices: []streaming.ChatCompletionChoiceDelta{
									{Index: 0, Delta: streaming.ChatMessageDelta{}, FinishReason: ptrString("stop")},
								},
							})
						}
						c.Writer.Write([]byte("data: [DONE]\n\n"))
						flusher.Flush()
						return
					}
					if frame.Data != "" {
						var event map[string]interface{}
						if err := json.Unmarshal([]byte(frame.Data), &event); err == nil {
							eventType, _ := event["type"].(string)
							switch eventType {
							case "response.output_text.delta":
								delta, _ := event["delta"].(string)
								if delta != "" {
									if !started {
										emitChunk(streaming.ChatCompletionChunk{
											ID:      chunkID,
											Object:  "chat.completion.chunk",
											Created: time.Now().Unix(),
											Model:   model,
											Choices: []streaming.ChatCompletionChoiceDelta{
												{Index: 0, Delta: streaming.ChatMessageDelta{Role: "assistant", Content: delta}},
											},
										})
										started = true
									} else {
										emitChunk(streaming.ChatCompletionChunk{
											ID:      chunkID,
											Object:  "chat.completion.chunk",
											Created: time.Now().Unix(),
											Model:   model,
											Choices: []streaming.ChatCompletionChoiceDelta{
												{Index: 0, Delta: streaming.ChatMessageDelta{Content: delta}},
											},
										})
									}
								}
							case "response.function_call_arguments.delta":
								delta, _ := event["delta"].(string)
								callID, _ := event["call_id"].(string)
								name, _ := event["name"].(string)
								outputIndex, _ := event["output_index"].(float64)
								toolIdx := int(outputIndex)
								if delta != "" || name != "" {
									if !started {
										emitChunk(streaming.ChatCompletionChunk{
											ID:      chunkID,
											Object:  "chat.completion.chunk",
											Created: time.Now().Unix(),
											Model:   model,
											Choices: []streaming.ChatCompletionChoiceDelta{
												{Index: 0, Delta: streaming.ChatMessageDelta{Role: "assistant", ToolCalls: []streaming.ChatToolCallDelta{{Index: toolIdx, ID: callID, Type: "function", Function: streaming.ChatFunctionDelta{Name: name, Arguments: delta}}}}},
											},
										})
										started = true
									} else {
										emitChunk(streaming.ChatCompletionChunk{
											ID:      chunkID,
											Object:  "chat.completion.chunk",
											Created: time.Now().Unix(),
											Model:   model,
											Choices: []streaming.ChatCompletionChoiceDelta{
												{Index: 0, Delta: streaming.ChatMessageDelta{ToolCalls: []streaming.ChatToolCallDelta{{Index: toolIdx, ID: callID, Function: streaming.ChatFunctionDelta{Arguments: delta}}}}},
											},
										})
									}
								}
							case "response.reasoning.delta":
								// Handle reasoning delta - include as special content part in Chat Completions
								delta, _ := event["delta"].(string)
								if delta != "" {
									if !started {
										emitChunk(streaming.ChatCompletionChunk{
											ID:      chunkID,
											Object:  "chat.completion.chunk",
											Created: time.Now().Unix(),
											Model:   model,
											Choices: []streaming.ChatCompletionChoiceDelta{
												{Index: 0, Delta: streaming.ChatMessageDelta{Role: "assistant", Content: []interface{}{map[string]interface{}{"type": "reasoning", "reasoning": delta}}}},
											},
										})
										started = true
									} else {
										emitChunk(streaming.ChatCompletionChunk{
											ID:      chunkID,
											Object:  "chat.completion.chunk",
											Created: time.Now().Unix(),
											Model:   model,
											Choices: []streaming.ChatCompletionChoiceDelta{
												{Index: 0, Delta: streaming.ChatMessageDelta{Content: []interface{}{map[string]interface{}{"type": "reasoning", "reasoning": delta}}}},
											},
										})
									}
								}
							case "response.completed":
								emitChunk(streaming.ChatCompletionChunk{
									ID:      chunkID,
									Object:  "chat.completion.chunk",
									Created: time.Now().Unix(),
									Model:   model,
									Choices: []streaming.ChatCompletionChoiceDelta{
										{Index: 0, Delta: streaming.ChatMessageDelta{}, FinishReason: ptrString("stop")},
									},
								})
								c.Writer.Write([]byte("data: [DONE]\n\n"))
								flusher.Flush()
								return
							case "response.failed":
								errData, _ := event["error"].(map[string]interface{})
								errMsg := "upstream error"
								if errData != nil {
									if msg, ok := errData["message"].(string); ok {
										errMsg = msg
									}
								}
								emit("error", map[string]interface{}{
									"type": "error",
									"error": map[string]interface{}{
										"type":    "api_error",
										"message": errMsg,
									},
								})
								c.Writer.Write([]byte("data: [DONE]\n\n"))
								flusher.Flush()
								return
							}
						}
					}
				}
			}
			if err == io.EOF {
				parser.Close()
				if !started {
					emitChunk(streaming.ChatCompletionChunk{
						ID:      chunkID,
						Object:  "chat.completion.chunk",
						Created: time.Now().Unix(),
						Model:   model,
						Choices: []streaming.ChatCompletionChoiceDelta{
							{Index: 0, Delta: streaming.ChatMessageDelta{}, FinishReason: ptrString("stop")},
						},
					})
				}
				c.Writer.Write([]byte("data: [DONE]\n\n"))
				flusher.Flush()
				return
			}
			if err != nil {
				logger.Error("Upstream read error", zap.Error(err))
				return
			}
		}
	}
}

// streamResponsesToMessages translates Responses stream to Anthropic Messages stream
func (g *Gateway) streamResponsesToMessages(c *gin.Context, upstream io.Reader, flusher http.Flusher, clientGone <-chan struct{}, upstreamErrCh <-chan error, start time.Time, providerName string) {
	logger := g.logger.Named("stream_responses_to_messages")

	state := compatibility.NewAnthropicStreamState(logger, 15*time.Second)
	defer state.Close()

	parserConfig := streaming.DefaultParserConfig()
	parserConfig.Logger = logger
	parser := streaming.NewSSEParser(parserConfig)

	buf := make([]byte, 32*1024)
	heartbeatTicker := time.NewTicker(15 * time.Second)
	defer heartbeatTicker.Stop()

	emit := func(eventType string, data interface{}) {
		if eventType == "[DONE]" {
			c.Writer.Write([]byte("data: [DONE]\n\n"))
		} else if eventType == "heartbeat" {
			c.Writer.Write([]byte(": heartbeat\n\n"))
		} else {
			jsonData, _ := json.Marshal(data)
			if eventType != "" {
				c.Writer.Write([]byte("event: " + eventType + "\n"))
			}
			c.Writer.Write([]byte("data: " + string(jsonData) + "\n\n"))
		}
		flusher.Flush()
	}

	for {
		select {
		case <-clientGone:
			logger.Info("Client disconnected, canceling upstream")
			return
		case err := <-upstreamErrCh:
			if err != nil && err != io.EOF {
				logger.Error("Upstream error", zap.Error(err))
				state.ProcessChatChunk(&compatibility.ChatCompletionChunk{
					Error: err,
				}, func(event string, data interface{}) {
					if event == "[DONE]" {
						emit("[DONE]", nil)
					} else {
						emit(event, data)
					}
				})
			}
			return
		case <-heartbeatTicker.C:
			c.Writer.Write([]byte(": heartbeat\n\n"))
			flusher.Flush()
		default:
			n, err := upstream.Read(buf)
			if n > 0 {
				if _, werr := parser.Write(buf[:n]); werr != nil {
					logger.Error("Parser write error", zap.Error(werr))
					return
				}

				for frame := range parser.Frames() {
					if frame.IsDone {
						state.Close()
						return
					}
					if frame.Data != "" {
						var event map[string]interface{}
						if err := json.Unmarshal([]byte(frame.Data), &event); err == nil {
							// Directly convert Responses events to Anthropic format without Chat intermediate
							eventType, _ := event["type"].(string)
							switch eventType {
							case "response.output_text.delta":
								delta, _ := event["delta"].(string)
								if delta != "" {
									var chunk compatibility.ChatCompletionChunk
									chunk.Choices = []compatibility.ChatCompletionChoiceDelta{
										{Index: 0, Delta: compatibility.ChatMessageDelta{Content: delta}},
									}
									state.ProcessChatChunk(&chunk, func(event string, data interface{}) {
										if event == "heartbeat" {
											emit("heartbeat", nil)
										} else if event == "[DONE]" {
											emit("[DONE]", nil)
										} else {
											emit(event, data)
										}
									})
								}
							case "response.function_call_arguments.delta":
								delta, _ := event["delta"].(string)
								callID, _ := event["call_id"].(string)
								name, _ := event["name"].(string)
								outputIndex, _ := event["output_index"].(float64)
								if delta != "" || name != "" {
									var chunk compatibility.ChatCompletionChunk
									chunk.Choices = []compatibility.ChatCompletionChoiceDelta{
										{Index: 0, Delta: compatibility.ChatMessageDelta{ToolCalls: []compatibility.ChatToolCallDelta{{Index: int(outputIndex), ID: callID, Type: "function", Function: compatibility.ChatFunctionDelta{Name: name, Arguments: delta}}}}},
									}
									state.ProcessChatChunk(&chunk, func(event string, data interface{}) {
										if event == "heartbeat" {
											emit("heartbeat", nil)
										} else if event == "[DONE]" {
											emit("[DONE]", nil)
										} else {
											emit(event, data)
										}
									})
								}
							case "response.reasoning.delta":
								// Handle reasoning delta - emit as thinking block in Anthropic format
								// Anthropic uses thinking blocks for reasoning
								delta, _ := event["delta"].(string)
								if delta != "" {
									// For reasoning, we emit a special thinking content block
									// The AnthropicStreamState doesn't directly support thinking, so we emit manually
									emit("content_block_start", map[string]interface{}{
										"type":  "content_block_start",
										"index": 0,
										"content_block": map[string]interface{}{
											"type":      "thinking",
											"thinking":  delta,
											"signature": "",
										},
									})
									emit("content_block_delta", map[string]interface{}{
										"type":  "content_block_delta",
										"index": 0,
										"delta": map[string]interface{}{"type": "thinking_delta", "thinking": delta},
									})
								}
							case "response.completed":
								state.ProcessChatChunk(&compatibility.ChatCompletionChunk{
									Choices: []compatibility.ChatCompletionChoiceDelta{
										{Index: 0, Delta: compatibility.ChatMessageDelta{}, FinishReason: "stop"},
									},
								}, func(event string, data interface{}) {
									if event == "heartbeat" {
										emit("heartbeat", nil)
									} else if event == "[DONE]" {
										emit("[DONE]", nil)
									} else {
										emit(event, data)
									}
								})
								return
							case "response.failed":
								errData, _ := event["error"].(map[string]interface{})
								errMsg := "upstream error"
								if errData != nil {
									if msg, ok := errData["message"].(string); ok {
										errMsg = msg
									}
								}
								state.ProcessChatChunk(&compatibility.ChatCompletionChunk{
									Error: fmt.Errorf(errMsg),
								}, func(event string, data interface{}) {
									if event == "heartbeat" {
										emit("heartbeat", nil)
									} else if event == "[DONE]" {
										emit("[DONE]", nil)
									} else {
										emit(event, data)
									}
								})
								return
							}
						}
					}
				}
			}
			if err == io.EOF {
				parser.Close()
				state.Close()
				return
			}
			if err != nil {
				logger.Error("Upstream read error", zap.Error(err))
				return
			}
		}
	}
}

// streamMessagesToChat translates Anthropic Messages stream to Chat Completions stream
func (g *Gateway) streamMessagesToChat(c *gin.Context, upstream io.Reader, flusher http.Flusher, clientGone <-chan struct{}, upstreamErrCh <-chan error, start time.Time, providerName string) {
	logger := g.logger.Named("stream_messages_to_chat")

	parserConfig := streaming.DefaultParserConfig()
	parserConfig.Logger = logger
	parser := streaming.NewSSEParser(parserConfig)

	buf := make([]byte, 32*1024)
	heartbeatTicker := time.NewTicker(15 * time.Second)
	defer heartbeatTicker.Stop()

	chunkID := fmt.Sprintf("chatcmpl_%d", time.Now().UnixNano())
	responseID := fmt.Sprintf("resp_%d", time.Now().UnixNano())
	model := c.GetString("model")
	if model == "" {
		model = "unknown"
	}
	started := false

	emit := func(eventType string, data interface{}) {
		if eventType == "[DONE]" {
			c.Writer.Write([]byte("data: [DONE]\n\n"))
		} else if eventType == "heartbeat" {
			c.Writer.Write([]byte(": heartbeat\n\n"))
		} else {
			jsonData, _ := json.Marshal(data)
			if eventType != "" {
				c.Writer.Write([]byte("event: " + eventType + "\n"))
			}
			c.Writer.Write([]byte("data: " + string(jsonData) + "\n\n"))
		}
		flusher.Flush()
	}

	emitChunk := func(chunk streaming.ChatCompletionChunk) {
		jsonData, _ := json.Marshal(chunk)
		c.Writer.Write([]byte("data: " + string(jsonData) + "\n\n"))
		flusher.Flush()
	}

	for {
		select {
		case <-clientGone:
			logger.Info("Client disconnected, canceling upstream")
			return
		case err := <-upstreamErrCh:
			if err != nil && err != io.EOF {
				logger.Error("Upstream error", zap.Error(err))
				emit("error", map[string]interface{}{
					"type": "error",
					"error": map[string]interface{}{
						"type":    "api_error",
						"message": err.Error(),
					},
				})
				c.Writer.Write([]byte("data: [DONE]\n\n"))
				flusher.Flush()
			}
			return
		case <-heartbeatTicker.C:
			c.Writer.Write([]byte(": heartbeat\n\n"))
			flusher.Flush()
		default:
			n, err := upstream.Read(buf)
			if n > 0 {
				if _, werr := parser.Write(buf[:n]); werr != nil {
					logger.Error("Parser write error", zap.Error(werr))
					return
				}

				for frame := range parser.Frames() {
					if frame.IsDone {
						if !started {
							emitChunk(streaming.ChatCompletionChunk{
								ID:      chunkID,
								Object:  "chat.completion.chunk",
								Created: time.Now().Unix(),
								Model:   model,
								Choices: []streaming.ChatCompletionChoiceDelta{
									{Index: 0, Delta: streaming.ChatMessageDelta{}, FinishReason: ptrString("stop")},
								},
							})
						}
						c.Writer.Write([]byte("data: [DONE]\n\n"))
						flusher.Flush()
						return
					}
					if frame.Data != "" {
						var event map[string]interface{}
						if err := json.Unmarshal([]byte(frame.Data), &event); err == nil {
							eventType, _ := event["type"].(string)
							switch eventType {
							case "content_block_delta":
								deltaData, _ := event["delta"].(map[string]interface{})
								deltaType, _ := deltaData["type"].(string)
								if deltaType == "text_delta" {
									text, _ := deltaData["text"].(string)
									if text != "" {
										if !started {
											emitChunk(streaming.ChatCompletionChunk{
												ID:      chunkID,
												Object:  "chat.completion.chunk",
												Created: time.Now().Unix(),
												Model:   model,
												Choices: []streaming.ChatCompletionChoiceDelta{
													{Index: 0, Delta: streaming.ChatMessageDelta{Role: "assistant", Content: text}},
												},
											})
											started = true
										} else {
											emitChunk(streaming.ChatCompletionChunk{
												ID:      chunkID,
												Object:  "chat.completion.chunk",
												Created: time.Now().Unix(),
												Model:   model,
												Choices: []streaming.ChatCompletionChoiceDelta{
													{Index: 0, Delta: streaming.ChatMessageDelta{Content: text}},
												},
											})
										}
									}
								} else if deltaType == "input_json_delta" {
									partialJSON, _ := deltaData["partial_json"].(string)
									index, _ := event["index"].(float64)
									if partialJSON != "" {
										if !started {
											emitChunk(streaming.ChatCompletionChunk{
												ID:      chunkID,
												Object:  "chat.completion.chunk",
												Created: time.Now().Unix(),
												Model:   model,
												Choices: []streaming.ChatCompletionChoiceDelta{
													{Index: 0, Delta: streaming.ChatMessageDelta{Role: "assistant", ToolCalls: []streaming.ChatToolCallDelta{{Index: int(index), Function: streaming.ChatFunctionDelta{Arguments: partialJSON}}}}},
												},
											})
											started = true
										} else {
											emitChunk(streaming.ChatCompletionChunk{
												ID:      chunkID,
												Object:  "chat.completion.chunk",
												Created: time.Now().Unix(),
												Model:   model,
												Choices: []streaming.ChatCompletionChoiceDelta{
													{Index: 0, Delta: streaming.ChatMessageDelta{ToolCalls: []streaming.ChatToolCallDelta{{Index: int(index), Function: streaming.ChatFunctionDelta{Arguments: partialJSON}}}}},
												},
											})
										}
									}
								} else if deltaType == "thinking_delta" {
									// Handle thinking/reasoning delta - emit as reasoning item in Responses API
									thinking, _ := deltaData["thinking"].(string)
									index, _ := event["index"].(float64)
									if thinking != "" {
										if !started {
											emit("response.created", map[string]interface{}{
												"type": "response.created",
												"response": map[string]interface{}{
													"id":         responseID,
													"object":     "response",
													"created_at": time.Now().Unix(),
													"model":      model,
													"output":     []interface{}{},
													"status":     "in_progress",
												},
											})
											started = true
										}
										emit("response.reasoning.delta", compatibility.ResponseReasoningDeltaEvent{
											Type:        "response.reasoning.delta",
											Delta:       thinking,
											ItemID:      fmt.Sprintf("reasoning_%d", int(index)),
											OutputIndex: int(index),
										})
									}
								}
							case "content_block_start":
								block, _ := event["content_block"].(map[string]interface{})
								blockType, _ := block["type"].(string)
								if blockType == "tool_use" {
									id, _ := block["id"].(string)
									name, _ := block["name"].(string)
									index, _ := event["index"].(float64)
									if !started {
										emitChunk(streaming.ChatCompletionChunk{
											ID:      chunkID,
											Object:  "chat.completion.chunk",
											Created: time.Now().Unix(),
											Model:   model,
											Choices: []streaming.ChatCompletionChoiceDelta{
												{Index: 0, Delta: streaming.ChatMessageDelta{Role: "assistant", ToolCalls: []streaming.ChatToolCallDelta{{Index: int(index), ID: id, Type: "function", Function: streaming.ChatFunctionDelta{Name: name}}}}},
											},
										})
										started = true
									} else {
										emitChunk(streaming.ChatCompletionChunk{
											ID:      chunkID,
											Object:  "chat.completion.chunk",
											Created: time.Now().Unix(),
											Model:   model,
											Choices: []streaming.ChatCompletionChoiceDelta{
												{Index: 0, Delta: streaming.ChatMessageDelta{ToolCalls: []streaming.ChatToolCallDelta{{Index: int(index), ID: id, Type: "function", Function: streaming.ChatFunctionDelta{Name: name}}}}},
											},
										})
									}
								} else if blockType == "thinking" {
									// Handle thinking block start
									index, _ := event["index"].(float64)
									_ = index
									thinking, _ := block["thinking"].(string)
									signature, _ := block["signature"].(string)
									if thinking != "" || signature != "" {
										reasoningContent := []interface{}{map[string]interface{}{"type": "reasoning", "reasoning": thinking, "signature": signature}}
										if !started {
											emitChunk(streaming.ChatCompletionChunk{
												ID:      chunkID,
												Object:  "chat.completion.chunk",
												Created: time.Now().Unix(),
												Model:   model,
												Choices: []streaming.ChatCompletionChoiceDelta{
													{Index: 0, Delta: streaming.ChatMessageDelta{Role: "assistant", Content: reasoningContent}},
												},
											})
											started = true
										} else {
											emitChunk(streaming.ChatCompletionChunk{
												ID:      chunkID,
												Object:  "chat.completion.chunk",
												Created: time.Now().Unix(),
												Model:   model,
												Choices: []streaming.ChatCompletionChoiceDelta{
													{Index: 0, Delta: streaming.ChatMessageDelta{Content: reasoningContent}},
												},
											})
										}
									}
								}
							case "message_delta":
								deltaData, _ := event["delta"].(map[string]interface{})
								stopReason, _ := deltaData["stop_reason"].(string)
								finishReason := "stop"
								switch stopReason {
								case "end_turn":
									finishReason = "stop"
								case "max_tokens":
									finishReason = "length"
								case "tool_use":
									finishReason = "tool_calls"
								case "refusal":
									finishReason = "content_filter"
								}
								emitChunk(streaming.ChatCompletionChunk{
									ID:      chunkID,
									Object:  "chat.completion.chunk",
									Created: time.Now().Unix(),
									Model:   model,
									Choices: []streaming.ChatCompletionChoiceDelta{
										{Index: 0, Delta: streaming.ChatMessageDelta{}, FinishReason: ptrString(finishReason)},
									},
								})
								c.Writer.Write([]byte("data: [DONE]\n\n"))
								flusher.Flush()
								return
							case "message_stop":
								emitChunk(streaming.ChatCompletionChunk{
									ID:      chunkID,
									Object:  "chat.completion.chunk",
									Created: time.Now().Unix(),
									Model:   model,
									Choices: []streaming.ChatCompletionChoiceDelta{
										{Index: 0, Delta: streaming.ChatMessageDelta{}, FinishReason: ptrString("stop")},
									},
								})
								c.Writer.Write([]byte("data: [DONE]\n\n"))
								flusher.Flush()
								return
							case "error":
								errData, _ := event["error"].(map[string]interface{})
								errMsg := "upstream error"
								if errData != nil {
									if msg, ok := errData["message"].(string); ok {
										errMsg = msg
									}
								}
								emit("error", map[string]interface{}{
									"type": "error",
									"error": map[string]interface{}{
										"type":    "api_error",
										"message": errMsg,
									},
								})
								c.Writer.Write([]byte("data: [DONE]\n\n"))
								flusher.Flush()
								return
							}
						}
					}
				}
			}
			if err == io.EOF {
				parser.Close()
				if !started {
					emitChunk(streaming.ChatCompletionChunk{
						ID:      chunkID,
						Object:  "chat.completion.chunk",
						Created: time.Now().Unix(),
						Model:   model,
						Choices: []streaming.ChatCompletionChoiceDelta{
							{Index: 0, Delta: streaming.ChatMessageDelta{}, FinishReason: ptrString("stop")},
						},
					})
				}
				c.Writer.Write([]byte("data: [DONE]\n\n"))
				flusher.Flush()
				return
			}
			if err != nil {
				logger.Error("Upstream read error", zap.Error(err))
				return
			}
		}
	}
}

// streamMessagesToResponses translates Anthropic Messages stream to Responses API stream
func (g *Gateway) streamMessagesToResponses(c *gin.Context, upstream io.Reader, flusher http.Flusher, clientGone <-chan struct{}, upstreamErrCh <-chan error, start time.Time, providerName string) {
	logger := g.logger.Named("stream_messages_to_responses")

	parserConfig := streaming.DefaultParserConfig()
	parserConfig.Logger = logger
	parser := streaming.NewSSEParser(parserConfig)

	buf := make([]byte, 32*1024)
	heartbeatTicker := time.NewTicker(15 * time.Second)
	defer heartbeatTicker.Stop()

	responseID := fmt.Sprintf("resp_%d", time.Now().UnixNano())
	model := c.GetString("model")
	if model == "" {
		model = "unknown"
	}
	started := false
	// Track tool call name emissions to avoid duplicates
	toolCallNameEmitted := make(map[int]bool)
	// Track tool call args emissions to avoid duplicate fragments
	toolCallArgsEmitted := make(map[int]bool)

	emit := func(eventType string, data interface{}) {
		if eventType == "[DONE]" {
			c.Writer.Write([]byte("data: [DONE]\n\n"))
		} else if eventType == "heartbeat" {
			c.Writer.Write([]byte(": heartbeat\n\n"))
		} else {
			jsonData, _ := json.Marshal(data)
			c.Writer.Write([]byte("event: " + eventType + "\n"))
			c.Writer.Write([]byte("data: " + string(jsonData) + "\n\n"))
		}
		flusher.Flush()
	}

	for {
		select {
		case <-clientGone:
			logger.Info("Client disconnected, canceling upstream")
			return
		case err := <-upstreamErrCh:
			if err != nil && err != io.EOF {
				logger.Error("Upstream error", zap.Error(err))
				emit("response.failed", compatibility.ResponseFailedEvent{
					Type: "response.failed",
					Error: map[string]interface{}{
						"type":    "api_error",
						"message": err.Error(),
					},
				})
				c.Writer.Write([]byte("data: [DONE]\n\n"))
				flusher.Flush()
			}
			return
		case <-heartbeatTicker.C:
			c.Writer.Write([]byte(": heartbeat\n\n"))
			flusher.Flush()
		default:
			n, err := upstream.Read(buf)
			if n > 0 {
				if _, werr := parser.Write(buf[:n]); werr != nil {
					logger.Error("Parser write error", zap.Error(werr))
					return
				}

				for frame := range parser.Frames() {
					if frame.IsDone {
						if !started {
							emit("response.completed", compatibility.ResponseCompletedEvent{
								Type: "response.completed",
								Response: compatibility.ResponsesResponse{
									ID:        responseID,
									Object:    "response",
									CreatedAt: time.Now().Unix(),
									Model:     model,
									Output:    []compatibility.ResponseOutput{},
									Status:    "completed",
								},
							})
						}
						c.Writer.Write([]byte("data: [DONE]\n\n"))
						flusher.Flush()
						return
					}
					if frame.Data != "" {
						var event map[string]interface{}
						if err := json.Unmarshal([]byte(frame.Data), &event); err == nil {
							eventType, _ := event["type"].(string)
							switch eventType {
							case "content_block_delta":
								deltaData, _ := event["delta"].(map[string]interface{})
								deltaType, _ := deltaData["type"].(string)
								if deltaType == "text_delta" {
									text, _ := deltaData["text"].(string)
									if text != "" {
										if !started {
											emit("response.created", map[string]interface{}{
												"type": "response.created",
												"response": map[string]interface{}{
													"id":         responseID,
													"object":     "response",
													"created_at": time.Now().Unix(),
													"model":      model,
													"output":     []interface{}{},
													"status":     "in_progress",
												},
											})
											started = true
										}
										emit("response.output_text.delta", compatibility.ResponseOutputTextDeltaEvent{
											Type:        "response.output_text.delta",
											Delta:       text,
											ItemID:      "msg_0",
											OutputIndex: 0,
										})
									}
								} else if deltaType == "input_json_delta" {
									partialJSON, _ := deltaData["partial_json"].(string)
									index, _ := event["index"].(float64)
									idx := int(index)
									if partialJSON != "" {
										if !started {
											emit("response.created", map[string]interface{}{
												"type": "response.created",
												"response": map[string]interface{}{
													"id":         responseID,
													"object":     "response",
													"created_at": time.Now().Unix(),
													"model":      model,
													"output":     []interface{}{},
													"status":     "in_progress",
												},
											})
											started = true
										}
										// Only emit arguments delta once per fragment (avoid duplicates)
										if !toolCallArgsEmitted[idx] {
											toolCallArgsEmitted[idx] = true
											emit("response.function_call_arguments.delta", compatibility.ResponseFunctionCallArgumentsDeltaEvent{
												Type:        "response.function_call_arguments.delta",
												Delta:       partialJSON,
												ItemID:      fmt.Sprintf("fc_%d", idx),
												OutputIndex: idx,
												CallID:      fmt.Sprintf("call_%d", idx),
												Name:        "",
											})
										}
									}
								} else if deltaType == "thinking_delta" {
									// Handle thinking/reasoning delta - emit as reasoning item in Responses API
									thinking, _ := deltaData["thinking"].(string)
									index, _ := event["index"].(float64)
									if thinking != "" {
										if !started {
											emit("response.created", map[string]interface{}{
												"type": "response.created",
												"response": map[string]interface{}{
													"id":         responseID,
													"object":     "response",
													"created_at": time.Now().Unix(),
													"model":      model,
													"output":     []interface{}{},
													"status":     "in_progress",
												},
											})
											started = true
										}
										emit("response.reasoning.delta", compatibility.ResponseReasoningDeltaEvent{
											Type:        "response.reasoning.delta",
											Delta:       thinking,
											ItemID:      fmt.Sprintf("reasoning_%d", int(index)),
											OutputIndex: int(index),
										})
									}
								}
							case "content_block_start":
								block, _ := event["content_block"].(map[string]interface{})
								blockType, _ := block["type"].(string)
								index, _ := event["index"].(float64)
								if blockType == "tool_use" {
									id, _ := block["id"].(string)
									name, _ := block["name"].(string)
									if !started {
										emit("response.created", map[string]interface{}{
											"type": "response.created",
											"response": map[string]interface{}{
												"id":         responseID,
												"object":     "response",
												"created_at": time.Now().Unix(),
												"model":      model,
												"output":     []interface{}{},
												"status":     "in_progress",
											},
										})
										started = true
									}
									// Only emit name once per tool call
									if !toolCallNameEmitted[int(index)] {
										emit("response.function_call_arguments.delta", compatibility.ResponseFunctionCallArgumentsDeltaEvent{
											Type:        "response.function_call_arguments.delta",
											Delta:       "",
											ItemID:      fmt.Sprintf("fc_%d", int(index)),
											OutputIndex: int(index),
											CallID:      id,
											Name:        name,
										})
										toolCallNameEmitted[int(index)] = true
									}
								} else if blockType == "thinking" {
									// Handle thinking block start
									thinking, _ := block["thinking"].(string)
									signature, _ := block["signature"].(string)
									if thinking != "" || signature != "" {
										if !started {
											emit("response.created", map[string]interface{}{
												"type": "response.created",
												"response": map[string]interface{}{
													"id":         responseID,
													"object":     "response",
													"created_at": time.Now().Unix(),
													"model":      model,
													"output":     []interface{}{},
													"status":     "in_progress",
												},
											})
											started = true
										}
										emit("response.reasoning.delta", compatibility.ResponseReasoningDeltaEvent{
											Type:        "response.reasoning.delta",
											Delta:       thinking,
											ItemID:      fmt.Sprintf("reasoning_%d", int(index)),
											OutputIndex: int(index),
										})
									}
								}
							case "message_delta":
								deltaData, _ := event["delta"].(map[string]interface{})
								_ = deltaData["stop_reason"] // stopReason available if needed
								resp := &compatibility.ResponsesResponse{
									ID:        responseID,
									Object:    "response",
									CreatedAt: time.Now().Unix(),
									Model:     model,
									Status:    "completed",
								}
								emit("response.completed", compatibility.ResponseCompletedEvent{
									Type:     "response.completed",
									Response: *resp,
								})
								c.Writer.Write([]byte("data: [DONE]\n\n"))
								flusher.Flush()
								return
							case "message_stop":
								resp := &compatibility.ResponsesResponse{
									ID:        responseID,
									Object:    "response",
									CreatedAt: time.Now().Unix(),
									Model:     model,
									Status:    "completed",
								}
								emit("response.completed", compatibility.ResponseCompletedEvent{
									Type:     "response.completed",
									Response: *resp,
								})
								c.Writer.Write([]byte("data: [DONE]\n\n"))
								flusher.Flush()
								return
							case "error":
								errData, _ := event["error"].(map[string]interface{})
								errMsg := "upstream error"
								if errData != nil {
									if msg, ok := errData["message"].(string); ok {
										errMsg = msg
									}
								}
								emit("response.failed", compatibility.ResponseFailedEvent{
									Type: "response.failed",
									Error: map[string]interface{}{
										"type":    "api_error",
										"message": errMsg,
									},
								})
								c.Writer.Write([]byte("data: [DONE]\n\n"))
								flusher.Flush()
								return
							}
						}
					}
				}
			}
			if err == io.EOF {
				parser.Close()
				if !started {
					emit("response.completed", compatibility.ResponseCompletedEvent{
						Type: "response.completed",
						Response: compatibility.ResponsesResponse{
							ID:        responseID,
							Object:    "response",
							CreatedAt: time.Now().Unix(),
							Model:     model,
							Output:    []compatibility.ResponseOutput{},
							Status:    "completed",
						},
					})
				}
				c.Writer.Write([]byte("data: [DONE]\n\n"))
				flusher.Flush()
				return
			}
			if err != nil {
				logger.Error("Upstream read error", zap.Error(err))
				return
			}
		}
	}
}

// pipeResponseWriter wraps an io.PipeWriter to implement http.ResponseWriter
// for streaming to a pipe
type pipeResponseWriter struct {
	writer *io.PipeWriter
	header http.Header
}

func newPipeResponseWriter(w *io.PipeWriter) *pipeResponseWriter {
	return &pipeResponseWriter{
		writer: w,
		header: make(http.Header),
	}
}

func (p *pipeResponseWriter) Header() http.Header {
	return p.header
}

func (p *pipeResponseWriter) Write(data []byte) (int, error) {
	return p.writer.Write(data)
}

func (p *pipeResponseWriter) WriteHeader(statusCode int) {
	// No-op for pipe writer
}

func (p *pipeResponseWriter) Flush() {
	// No-op, caller handles flushing
}

// streamNativeWithDisconnectHandling handles native streaming with proper client disconnect handling
// and backpressure management. Enforces streaming contract per §3.1-3.6:
// - Ensures [DONE] terminator at most once (deduplicates upstream duplicates)
// - Ensures [DONE] emitted even if upstream omits it (nofinish mode)
// - Properly handles mid-stream errors without fabricating success
func (g *Gateway) streamNativeWithDisconnectHandling(c *gin.Context, key *keypool.Key, req interface{}, prov providers.Provider, providerName, surface string, start time.Time) error {
	logger := g.logger.Named("stream_native_" + surface)

	// Create a pipe for upstream response
	pr, pw := io.Pipe()
	upstreamErrCh := make(chan error, 1)

	// Determine the upstream streaming function
	var upstreamStreamFunc func(context.Context, *keypool.Key, interface{}, http.ResponseWriter) error
	switch surface {
	case "chat":
		upstreamStreamFunc = func(ctx context.Context, k *keypool.Key, r interface{}, w http.ResponseWriter) error {
			return prov.ChatCompletionsStream(ctx, k, r.(*providers.ChatCompletionRequest), w)
		}
	case "responses":
		upstreamStreamFunc = func(ctx context.Context, k *keypool.Key, r interface{}, w http.ResponseWriter) error {
			return prov.ResponsesStream(ctx, k, r.(*providers.ResponsesRequest), w)
		}
	case "messages":
		upstreamStreamFunc = func(ctx context.Context, k *keypool.Key, r interface{}, w http.ResponseWriter) error {
			return prov.MessagesStream(ctx, k, r.(*providers.MessagesRequest), w)
		}
	case "events":
		upstreamStreamFunc = func(ctx context.Context, k *keypool.Key, r interface{}, w http.ResponseWriter) error {
			return prov.Events(ctx, k, w)
		}
	default:
		return fmt.Errorf("unknown surface: %s", surface)
	}

	// Start upstream streaming in background
	pipeWriter := newPipeResponseWriter(pw)
	go func() {
		defer pw.Close()
		upstreamErrCh <- upstreamStreamFunc(c.Request.Context(), key, req, pipeWriter)
	}()

	// Handle client disconnect
	clientGone := c.Request.Context().Done()

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming not supported")
	}

	// Stream with bounded buffer and backpressure handling
	buf := make([]byte, 32*1024) // 32KB buffer
	heartbeatTicker := time.NewTicker(15 * time.Second)
	defer heartbeatTicker.Stop()

	// Streaming contract enforcement state
	doneEmitted := false

	bytesWritten := int64(0)
	maxBufferSize := int64(10 * 1024 * 1024) // 10MB max buffered

	// Helper to write data downstream and check for [DONE]
	writeDownstream := func(data []byte) error {
		// Check if this chunk contains [DONE]
		dataStr := string(data)
		if strings.Contains(dataStr, "[DONE]") {
			// Count occurrences
			doneCount := strings.Count(dataStr, "[DONE]")
			if !doneEmitted {
				// First [DONE] - allow it through
				doneEmitted = true
			} else if doneCount > 0 {
				// Duplicate [DONE] - strip it out per contract (§3.5: at most once)
				// Remove all [DONE] occurrences from this chunk
				data = []byte(strings.ReplaceAll(dataStr, "data: [DONE]\n\n", ""))
				data = []byte(strings.ReplaceAll(string(data), "data: [DONE]\n", ""))
				data = []byte(strings.ReplaceAll(string(data), "[DONE]\n\n", ""))
				data = []byte(strings.ReplaceAll(string(data), "[DONE]\n", ""))
				data = []byte(strings.ReplaceAll(string(data), "[DONE]", ""))
				// If after stripping there's nothing left, skip write
				if len(bytes.TrimSpace(data)) == 0 {
					return nil
				}
			}
		}
		if len(data) > 0 {
			if _, werr := c.Writer.Write(data); werr != nil {
				logger.Error("Downstream write error",
					zap.String("provider", providerName),
					zap.String("surface", surface),
					zap.Error(werr))
				return werr
			}
			flusher.Flush()
			bytesWritten += int64(len(data))
		}
		return nil
	}

	for {
		select {
		case <-clientGone:
			logger.Info("Client disconnected, canceling upstream",
				zap.String("provider", providerName),
				zap.String("surface", surface),
				zap.Int64("bytes_written", bytesWritten))
			// Key will be released by defer in caller
			return nil // Don't return error for client disconnect
		case err := <-upstreamErrCh:
			if err != nil && err != io.EOF {
				logger.Error("Upstream error",
					zap.String("provider", providerName),
					zap.String("surface", surface),
					zap.Error(err))
				// Record streaming error to metrics
				if g.metrics != nil {
					g.metrics.RecordError(providerName, surface, "upstream_stream_error")
				}
			}
			// Upstream closed - if we haven't emitted [DONE], emit it now (nofinish handling)
			if !doneEmitted {
				if _, err := c.Writer.Write([]byte("data: [DONE]\n\n")); err != nil {
					logger.Error("Final [DONE] write error", zap.Error(err))
					return err
				}
				flusher.Flush()
				doneEmitted = true
			}
			return err
		case <-heartbeatTicker.C:
			// Emit heartbeat at clean frame boundary
			if _, err := c.Writer.Write([]byte(": heartbeat\n\n")); err != nil {
				logger.Error("Heartbeat write error", zap.Error(err))
				return err
			}
			flusher.Flush()
		default:
			// Check backpressure - don't read if buffer is full
			if bytesWritten > maxBufferSize {
				logger.Warn("Backpressure: buffer full, pausing read",
					zap.String("provider", providerName),
					zap.String("surface", surface),
					zap.Int64("bytes_written", bytesWritten))
				time.Sleep(100 * time.Millisecond)
				continue
			}

			// Set read deadline for upstream (only works for net.Conn, not PipeReader)
			if deadlineReader, ok := interface{}(pr).(interface{ SetReadDeadline(time.Time) error }); ok {
				deadlineReader.SetReadDeadline(time.Now().Add(5 * time.Second))
			}

			n, err := pr.Read(buf)
			if n > 0 {
				if err := writeDownstream(buf[:n]); err != nil {
					return err
				}
			}
			if err == io.EOF {
				// Upstream closed - if we haven't emitted [DONE], emit it now (nofinish handling per §3.5)
				if !doneEmitted {
					if _, err := c.Writer.Write([]byte("data: [DONE]\n\n")); err != nil {
						logger.Error("Final [DONE] write error on EOF", zap.Error(err))
						return err
					}
					flusher.Flush()
					doneEmitted = true
				}
				return nil
			}
			if err != nil {
				logger.Error("Upstream read error",
					zap.String("provider", providerName),
					zap.String("surface", surface),
					zap.Error(err))
				// Record streaming error to metrics
				if g.metrics != nil {
					g.metrics.RecordError(providerName, surface, "upstream_read_error")
				}
				// On error, ensure [DONE] is emitted if not already (mid-stream error handling)
				if !doneEmitted {
					if _, err := c.Writer.Write([]byte("data: [DONE]\n\n")); err != nil {
						logger.Error("Error [DONE] write error", zap.Error(err))
					} else {
						flusher.Flush()
						doneEmitted = true
					}
				}
				return err
			}
		}
	}
}

// ptrString returns a pointer to a string
func ptrString(s string) *string {
	return &s
}

// ============================================================
// Error Handling
// ============================================================

func (g *Gateway) handleProviderError(c *gin.Context, provider string, err error) {
	// Check for provider-specific error types
	if pe, ok := err.(*nous.ProviderError); ok {
		c.JSON(pe.Status, gin.H{"error": gin.H{"type": pe.Code, "message": pe.Message}})
		return
	}
	if pe, ok := err.(*nvidia.NativeContractError); ok {
		c.JSON(400, gin.H{"error": gin.H{"type": pe.Code, "message": pe.Message}})
		return
	}
	if pe, ok := err.(*openrouter.ProviderError); ok {
		c.JSON(pe.Status, gin.H{"error": gin.H{"type": pe.Code, "message": pe.Message}})
		return
	}
	if pe, ok := err.(*coarena.ProviderError); ok {
		c.JSON(pe.Status, gin.H{"error": gin.H{"type": pe.Code, "message": pe.Message}})
		return
	}

	// Parse generic error for status code preservation
	// Errors like "400 bad request", "504 gateway timeout", etc.
	status := parseErrorStatus(err)
	errType := "upstream_error"

	// Determine error type based on surface (from Accept header or path)
	isMessages := strings.Contains(c.GetHeader("Accept"), "anthropic") ||
		strings.Contains(c.Request.URL.Path, "/messages")

	if isMessages {
		// Anthropic error format
		errType = "api_error"
	}

	g.writeError(c, status, errType, err.Error())
}

func parseErrorStatus(err error) int {
	errStr := err.Error()

	// Check for common HTTP status codes in error message
	if strings.HasPrefix(errStr, "400 ") || strings.Contains(errStr, " 400 ") {
		return http.StatusBadRequest
	}
	if strings.HasPrefix(errStr, "401 ") || strings.Contains(errStr, " 401 ") {
		return http.StatusUnauthorized
	}
	if strings.HasPrefix(errStr, "403 ") || strings.Contains(errStr, " 403 ") {
		return http.StatusForbidden
	}
	if strings.HasPrefix(errStr, "404 ") || strings.Contains(errStr, " 404 ") {
		return http.StatusNotFound
	}
	if strings.HasPrefix(errStr, "408 ") || strings.Contains(errStr, " 408 ") {
		return http.StatusRequestTimeout
	}
	if strings.HasPrefix(errStr, "429 ") || strings.Contains(errStr, " 429 ") {
		return http.StatusTooManyRequests
	}
	if strings.HasPrefix(errStr, "500 ") || strings.Contains(errStr, " 500 ") {
		return http.StatusBadGateway
	}
	if strings.HasPrefix(errStr, "502 ") || strings.Contains(errStr, " 502 ") {
		return http.StatusBadGateway
	}
	if strings.HasPrefix(errStr, "503 ") || strings.Contains(errStr, " 503 ") {
		return http.StatusBadGateway
	}
	if strings.HasPrefix(errStr, "504 ") || strings.Contains(errStr, " 504 ") {
		return http.StatusGatewayTimeout
	}

	// Check for specific error types
	if strings.Contains(errStr, "rate limit") || strings.Contains(errStr, "rate_limit") {
		return http.StatusTooManyRequests
	}
	if strings.Contains(errStr, "timeout") {
		return http.StatusGatewayTimeout
	}
	if strings.Contains(errStr, "model_capacity") || strings.Contains(errStr, "capacity_exceeded") {
		return http.StatusServiceUnavailable
	}
	if strings.Contains(errStr, "model_not_found") || strings.Contains(errStr, "not qualified") {
		return http.StatusBadRequest
	}

	// Default to 502 for unknown upstream errors
	return http.StatusBadGateway
}

func (g *Gateway) writeError(c *gin.Context, status int, errType, message string) {
	// Check if this is Messages surface (Anthropic format)
	isMessages := strings.Contains(c.GetHeader("Accept"), "anthropic") ||
		strings.Contains(c.Request.URL.Path, "/messages")

	if isMessages {
		// Anthropic error format: { "type": "error", "error": { "type": "...", "message": "..." } }
		c.JSON(status, gin.H{
			"type": "error",
			"error": gin.H{
				"type":    errType,
				"message": message,
			},
		})
		return
	}

	// OpenAI error format: { "error": { "type": "...", "message": "..." } }
	c.JSON(status, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}

// ============================================================
// Metrics and Admin Handlers
// ============================================================

func (g *Gateway) handleMetrics(c *gin.Context) {
	c.Data(http.StatusOK, "text/plain", []byte("metrics endpoint - use /metrics/prom for Prometheus format"))
}

func (g *Gateway) handleMetricsProm(c *gin.Context) {
	g.metrics.Handler().ServeHTTP(c.Writer, c.Request)
}

func (g *Gateway) handleModelStatus(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (g *Gateway) handleDashboard(c *gin.Context) {
	c.HTML(http.StatusOK, "dashboard.html", nil)
}

func (g *Gateway) handleDashboardAssets(c *gin.Context) {
	c.Status(http.StatusNotFound)
}

// Admin handlers
func (g *Gateway) handleAdminConfig(c *gin.Context) {
	c.JSON(http.StatusOK, g.config.Snapshot())
}

func (g *Gateway) handleAdminReload(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "reloaded"})
}

func (g *Gateway) handleAdminProviders(c *gin.Context) {
	c.JSON(http.StatusOK, g.listProviders())
}

func (g *Gateway) handleAdminAddKey(c *gin.Context) {
	c.Status(http.StatusNotImplemented)
}

func (g *Gateway) handleAdminRemoveKey(c *gin.Context) {
	c.Status(http.StatusNotImplemented)
}

func (g *Gateway) handleAdminDiscovery(c *gin.Context) {
	c.JSON(http.StatusOK, g.discovery.Status())
}

func (g *Gateway) handleAdminRefreshDiscovery(c *gin.Context) {
	g.discovery.RefreshAll(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{"status": "refreshing"})
}

func (g *Gateway) listProviders() []gin.H {
	cfg := g.config.Snapshot()
	result := make([]gin.H, 0, len(cfg.Providers))
	for name, pc := range cfg.Providers {
		var stats gin.H
		if kp, ok := g.keyPools[name]; ok {
			kpStats := kp.Stats()
			stats = gin.H{
				"total_keys":     kpStats.TotalKeys,
				"available_keys": kpStats.AvailableKeys,
				"blocked_keys":   kpStats.BlockedKeys,
				"in_flight":      kpStats.InFlight,
				"keys":           kpStats.Keys,
			}
		}
		result = append(result, gin.H{
			"name":    name,
			"enabled": pc.Enabled,
			"config":  pc,
			"stats":   stats,
		})
	}
	return result
}

// recordModelOutcomeAsync records a model outcome to the registry asynchronously (off hot path)
// Uses goroutine + channel pattern to avoid blocking the request
func (g *Gateway) recordModelOutcomeAsync(provider, model, credentialHash, outcome string, latencyMs, tokensIn, tokensOut int, errMsg string) {
	if g.registry == nil {
		return
	}
	g.StartBackgroundTask(func(ctx context.Context) {
		if err := g.registry.RecordOutcome(ctx, provider, model, credentialHash, outcome, latencyMs, tokensIn, tokensOut, errMsg); err != nil {
			g.logger.Error("Failed to record model outcome", zap.Error(err))
		}
	})
}

// ============================================================
// Accessor methods for dashboard
// ============================================================

// KeyPools returns the key pools map
func (g *Gateway) KeyPools() map[string]*keypool.Pool {
	return g.keyPools
}

// Providers returns the providers map
func (g *Gateway) Providers() map[string]providers.Provider {
	return g.providers
}

// Discovery returns the discovery manager
func (g *Gateway) Discovery() *discovery.Manager {
	return g.discovery
}

// Registry returns the model registry
func (g *Gateway) Registry() *registry.Registry {
	return g.registry
}

// Metrics returns the telemetry metrics
func (g *Gateway) Metrics() *telemetry.Metrics {
	return g.metrics
}

// ResponseStore returns the response store
func (g *Gateway) ResponseStore() *storage.ResponseStore {
	return g.responseStore
}

// InFlight returns the in-flight request count
func (g *Gateway) InFlight() int64 {
	return g.inFlight.Load()
}

// Config returns the current configuration snapshot
func (g *Gateway) Config() *config.Config {
	return g.config
}
