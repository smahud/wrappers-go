package discovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/telemetry"
	"go.uber.org/zap"
)

// CapabilityStatus represents the status of a protocol capability
type CapabilityStatus string

const (
	CapabilitySupported   CapabilityStatus = "supported"
	CapabilityUnsupported CapabilityStatus = "unsupported"
	CapabilityUnknown     CapabilityStatus = "unknown"
	CapabilityUnavailable CapabilityStatus = "unavailable"
)

// ProtocolCapability represents a discovered protocol capability
type ProtocolCapability struct {
	Provider       string           `json:"provider"`
	Model          string           `json:"model,omitempty"`           // Empty = provider-wide
	CredentialHash string           `json:"credential_hash,omitempty"` // Empty = provider-wide
	Protocol       string           `json:"protocol"`                  // chat, responses, messages
	Status         CapabilityStatus `json:"status"`
	Evidence       Evidence         `json:"evidence"`
	ExpiresAt      time.Time        `json:"expires_at"`
	Generation     int64            `json:"generation"`
}

// Evidence represents the evidence for a capability determination
type Evidence struct {
	Source     string    `json:"source"` // catalog, probe, metadata, cache
	Scope      string    `json:"scope"`  // provider, model, credential
	Timestamp  time.Time `json:"timestamp"`
	Result     string    `json:"result"` // success, failed, timeout, error
	Reason     string    `json:"reason,omitempty"`
	Confidence float64   `json:"confidence"` // 0.0 - 1.0
}

// RoutePlan represents a compiled routing plan
type RoutePlan struct {
	Provider          string            `json:"provider"`
	ClientProtocol    string            `json:"client_protocol"`   // chat, responses, messages
	UpstreamProtocol  string            `json:"upstream_protocol"` // chat, responses, messages
	Path              string            `json:"path"`
	Mode              string            `json:"mode"` // native, translate, unavailable, optimistic
	Converter         string            `json:"converter,omitempty"`
	ModelExceptions   map[string]string `json:"model_exceptions,omitempty"`
	EvidenceFreshness time.Time         `json:"evidence_freshness"`
	Generation        int64             `json:"generation"`
	CredentialHash    string            `json:"credential_hash,omitempty"`
}

// DiscoveryConfig holds configuration for the discovery manager
type DiscoveryConfig struct {
	ProtocolDiscoveryInterval time.Duration
	ModelDiscoveryInterval    time.Duration
	ProbeBudget               int
	ProbeTimeout              time.Duration
	ProbeDelay                time.Duration
	EvidenceTTL               time.Duration
	MaxEvidenceEntries        int
	EnableCatalogFetch        bool
	EnableProbing             bool
	RequireAuthForProbes      bool
}

// DefaultDiscoveryConfig returns sensible defaults
func DefaultDiscoveryConfig() *DiscoveryConfig {
	return &DiscoveryConfig{
		ProtocolDiscoveryInterval: 1 * time.Hour,
		ModelDiscoveryInterval:    1 * time.Hour,
		ProbeBudget:               3,
		ProbeTimeout:              10 * time.Second,
		ProbeDelay:                100 * time.Millisecond,
		EvidenceTTL:               2 * time.Hour,
		MaxEvidenceEntries:        10000,
		EnableCatalogFetch:        true,
		EnableProbing:             true,
		RequireAuthForProbes:      true,
	}
}

// Manager handles protocol discovery and routing
type Manager struct {
	config           *config.Config
	discConfig       *DiscoveryConfig
	logger           *zap.Logger
	metrics          *telemetry.Metrics
	keyPools         map[string]*keypool.Pool
	persistence      *Persistence
	catalogFetcher   *CatalogFetcher
	capabilities     map[string]ProtocolCapability
	plans            map[string]RoutePlan
	mu               sync.RWMutex
	stopCh           chan struct{}
	wg               sync.WaitGroup
	generation       int64
	providerProbers  map[string]*Prober
	providerCatalogs map[string]*CatalogResult
	lastCatalogFetch map[string]time.Time
}

// NewManager creates a new discovery manager with evidence persistence
func NewManager(cfg *config.Config, logger *zap.Logger, metrics *telemetry.Metrics, keyPools map[string]*keypool.Pool, dataDir string) (*Manager, error) {
	discConfig := DefaultDiscoveryConfig()

	// Override from config if available
	if cfg.ProtocolDiscoveryInterval > 0 {
		discConfig.ProtocolDiscoveryInterval = cfg.ProtocolDiscoveryInterval
	}
	if cfg.ModelDiscoveryInterval > 0 {
		discConfig.ModelDiscoveryInterval = cfg.ModelDiscoveryInterval
	}

	// Create persistence layer
	persistenceConfig := DefaultPersistenceConfig(dataDir, logger)
	persistenceConfig.MaxEvidenceEntries = discConfig.MaxEvidenceEntries
	persistenceConfig.EvidenceTTL = discConfig.EvidenceTTL

	persistence, err := NewPersistence(persistenceConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create persistence: %w", err)
	}

	catalogFetcher := NewCatalogFetcher(discConfig.ProbeTimeout, logger)

	m := &Manager{
		config:           cfg,
		discConfig:       discConfig,
		logger:           logger.Named("discovery"),
		metrics:          metrics,
		keyPools:         keyPools,
		persistence:      persistence,
		catalogFetcher:   catalogFetcher,
		capabilities:     make(map[string]ProtocolCapability),
		plans:            make(map[string]RoutePlan),
		stopCh:           make(chan struct{}),
		providerProbers:  make(map[string]*Prober),
		providerCatalogs: make(map[string]*CatalogResult),
		lastCatalogFetch: make(map[string]time.Time),
	}

	// Initialize probers for each provider
	cfgSnap := cfg.Snapshot()
	for name, pc := range cfgSnap.Providers {
		if !pc.Enabled {
			continue
		}
		if kp, ok := keyPools[name]; ok && kp.Stats().AvailableKeys > 0 {
			key, release, err := kp.Acquire(context.Background())
			if err == nil {
				probeConfig := DefaultProbeConfig(pc.BaseURL, key.APIKey)
				probeConfig.ProbeBudget = discConfig.ProbeBudget
				probeConfig.Timeout = discConfig.ProbeTimeout
				probeConfig.ProbeDelay = discConfig.ProbeDelay
				probeConfig.RequireAuth = discConfig.RequireAuthForProbes
				m.providerProbers[name] = NewProber(probeConfig, logger)
				release(nil)
			}
		}
	}

	// Load persisted evidence and plans on startup
	startupData, err := m.persistence.LoadOnStartup(context.Background())
	if err != nil {
		m.logger.Warn("Failed to load persisted data on startup", zap.Error(err))
	} else {
		// Restore capabilities from evidence
		for _, record := range startupData.EvidenceRecords {
			if record.ExpiresAt.Before(time.Now()) {
				continue
			}
			evidence := Evidence{
				Source:     record.Source,
				Scope:      record.Scope,
				Timestamp:  record.Timestamp,
				Result:     record.Result,
				Reason:     record.Reason,
				Confidence: record.Confidence,
			}
			key := capabilityKey(record.Provider, record.Protocol, record.Model, record.CredentialHash)
			cap := ProtocolCapability{
				Provider:       record.Provider,
				Model:          record.Model,
				CredentialHash: record.CredentialHash,
				Protocol:       record.Protocol,
				Status:         record.Status,
				Evidence:       evidence,
				ExpiresAt:      record.ExpiresAt,
				Generation:     record.Generation,
			}
			m.capabilities[key] = cap
		}
		// Restore plans
		for key, plan := range startupData.Plans {
			m.plans[key] = *plan
		}
		m.generation = startupData.Generation
		m.logger.Info("Loaded persisted discovery data",
			zap.Int("evidence_count", startupData.EvidenceCount),
			zap.Int("plan_count", startupData.PlanCount),
			zap.Int64("generation", startupData.Generation))
	}

	return m, nil
}

// Start starts background discovery
func (m *Manager) Start(ctx context.Context) {
	m.wg.Add(1)
	go m.discoveryLoop(ctx)
}

// Stop stops background discovery
func (m *Manager) Stop() {
	close(m.stopCh)
	m.wg.Wait()
	if m.persistence != nil {
		m.persistence.Close()
	}
}

// UpdateIntervals updates discovery intervals
func (m *Manager) UpdateIntervals(protocolInterval, modelInterval time.Duration) {
	m.config.ProtocolDiscoveryInterval = protocolInterval
	m.config.ModelDiscoveryInterval = modelInterval
	m.discConfig.ProtocolDiscoveryInterval = protocolInterval
	m.discConfig.ModelDiscoveryInterval = modelInterval
}

// RefreshAll triggers immediate refresh for all providers (async)
func (m *Manager) RefreshAll(ctx context.Context) {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.refreshAllProviders(ctx)
	}()
}

// RefreshAllSync triggers immediate refresh for all providers (synchronous)
func (m *Manager) RefreshAllSync(ctx context.Context) {
	m.refreshAllProviders(ctx)
}

// Status returns discovery status
func (m *Manager) Status() map[string]interface{} {
	m.mu.RLock()
	defer m.mu.RUnlock()

	status := make(map[string]interface{})
	for name, caps := range m.capabilities {
		status[name] = caps
	}

	// Add persistence stats
	if m.persistence != nil {
		status["persistence"] = m.persistence.Stats()
	}

	// Add probe budget status
	probeStatus := make(map[string]interface{})
	for name, prober := range m.providerProbers {
		used, budget := prober.GetBudgetStatus()
		probeStatus[name] = map[string]int{"used": used, "budget": budget}
	}
	status["probe_budget"] = probeStatus

	// Add generation
	status["generation"] = m.generation

	return status
}

// Generation returns the current discovery generation
func (m *Manager) Generation() int64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.generation
}

// GetPlan returns a route plan for the given scope
func (m *Manager) GetPlan(provider, clientProtocol, model, credentialHash string) *RoutePlan {
	m.mu.RLock()
	defer m.mu.RUnlock()

	// Try exact match first
	key := planKey(provider, clientProtocol, model, credentialHash)
	if plan, ok := m.plans[key]; ok {
		if m.metrics != nil {
			m.metrics.PlanCacheHits.WithLabelValues(provider).Inc()
		}
		return &plan
	}

	// Try model-specific default
	if model != "" {
		key = planKey(provider, clientProtocol, model, "")
		if plan, ok := m.plans[key]; ok {
			if m.metrics != nil {
				m.metrics.PlanCacheHits.WithLabelValues(provider).Inc()
			}
			return &plan
		}
	}

	// Try provider default
	defaultKey := planKey(provider, clientProtocol, "", "")
	if plan, ok := m.plans[defaultKey]; ok {
		if m.metrics != nil {
			m.metrics.PlanCacheHits.WithLabelValues(provider).Inc()
		}
		return &plan
	}

	if m.metrics != nil {
		m.metrics.PlanCacheMisses.WithLabelValues(provider).Inc()
	}
	return nil
}

// GetCapability returns a capability status
func (m *Manager) GetCapability(provider, protocol, model, credentialHash string) *ProtocolCapability {
	m.mu.RLock()
	defer m.mu.RUnlock()

	key := capabilityKey(provider, protocol, model, credentialHash)
	if cap, ok := m.capabilities[key]; ok {
		return &cap
	}

	// Try model-specific
	if model != "" {
		key = capabilityKey(provider, protocol, model, "")
		if cap, ok := m.capabilities[key]; ok {
			return &cap
		}
	}

	// Try provider-wide
	defaultKey := capabilityKey(provider, protocol, "", "")
	if cap, ok := m.capabilities[defaultKey]; ok {
		return &cap
	}

	return nil
}

// GetAllCapabilities returns all capabilities for a provider
func (m *Manager) GetAllCapabilities(provider string) map[string]*ProtocolCapability {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make(map[string]*ProtocolCapability)
	for key, cap := range m.capabilities {
		if cap.Provider == provider {
			result[key] = &cap
		}
	}
	return result
}

// ============================================================
// Discovery Loop
// ============================================================

func (m *Manager) discoveryLoop(ctx context.Context) {
	defer m.wg.Done()

	// Initial discovery
	m.refreshAllProviders(ctx)

	// Periodic discovery
	protocolTicker := time.NewTicker(m.discConfig.ProtocolDiscoveryInterval)
	modelTicker := time.NewTicker(m.discConfig.ModelDiscoveryInterval)
	defer protocolTicker.Stop()
	defer modelTicker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case <-protocolTicker.C:
			m.refreshAllProviders(ctx)
		case <-modelTicker.C:
			m.refreshModelCatalogs(ctx)
		}
	}
}

func (m *Manager) refreshAllProviders(ctx context.Context) {
	m.logger.Info("Starting protocol discovery refresh")

	// Reset probe budgets for new cycle
	for _, prober := range m.providerProbers {
		prober.ResetBudget()
	}

	cfg := m.config.Snapshot()
	for name, pc := range cfg.Providers {
		if !pc.Enabled {
			continue
		}

		select {
		case <-m.stopCh:
			return
		case <-ctx.Done():
			return
		default:
			m.refreshProvider(ctx, name, pc)
		}
	}

	m.compilePlans()
	m.generation++
	m.logger.Info("Protocol discovery refresh complete", zap.Int64("generation", m.generation))
}

func (m *Manager) refreshModelCatalogs(ctx context.Context) {
	m.logger.Info("Starting model catalog refresh")

	cfg := m.config.Snapshot()
	for name, pc := range cfg.Providers {
		if !pc.Enabled {
			continue
		}

		select {
		case <-m.stopCh:
			return
		case <-ctx.Done():
			return
		default:
			m.refreshModelCatalog(ctx, name, pc)
		}
	}

	m.logger.Info("Model catalog refresh complete")
}

func (m *Manager) refreshProvider(ctx context.Context, provider string, pc *config.ProviderConfig) {
	m.logger.Info("Refreshing provider after invalidation", zap.String("provider", provider))
	// Check if we have keys to use for discovery
	kp, ok := m.keyPools[provider]
	if !ok || kp.Stats().AvailableKeys == 0 {
		m.logger.Warn("No keys available for provider", zap.String("provider", provider))
		m.recordCapability(provider, "chat", "", "", CapabilityUnavailable, Evidence{
			Source:     "cache",
			Scope:      "provider",
			Timestamp:  time.Now(),
			Result:     "no_keys",
			Reason:     "No available keys for discovery",
			Confidence: 1.0,
		}, m.generation)
		return
	}
	m.logger.Info("Keys available for provider", zap.String("provider", provider), zap.Int("available", kp.Stats().AvailableKeys))

	// Acquire a key for discovery
	key, release, err := kp.Acquire(ctx)
	if err != nil {
		m.logger.Warn("Failed to acquire key for discovery", zap.String("provider", provider), zap.Error(err))
		return
	}
	defer release(nil)

	// Update prober with fresh key
	if m.logger.Debug("discoverProtocol called", zap.String("provider", provider), zap.String("protocol", protocol))
	prober, ok := m.providerProbers[provider]; ok {
		prober.config.APIKey = key.APIKey
	}

	// 1. Fetch catalog if enabled
	if m.discConfig.EnableCatalogFetch {
		m.fetchAndProcessCatalog(ctx, provider, key)
	}

	// 2. Probe protocols if enabled
	m.logger.Debug("EnableProbing check", zap.Bool("enabled", m.discConfig.EnableProbing))
	if m.discConfig.EnableProbing {
		protocols := []string{"chat", "responses", "messages"}
		for _, protocol := range protocols {
			m.discoverProtocol(ctx, provider, protocol, key)
		}
	}
}

func (m *Manager) fetchAndProcessCatalog(ctx context.Context, provider string, key *keypool.Key) {
	// Check if we should fetch catalog (rate limit)
	if lastFetch, ok := m.lastCatalogFetch[provider]; ok {
		if time.Since(lastFetch) < 5*time.Minute {
			return // Too recent
		}
	}

	cfg := m.config.Snapshot()
	pc, ok := cfg.Providers[provider]
	if !ok {
		return
	}

	result := m.catalogFetcher.FetchCatalog(ctx, pc.BaseURL, key.APIKey)
	if result.Error != nil {
		m.logger.Debug("Catalog fetch failed", zap.String("provider", provider), zap.Error(result.Error))
		return
	}

	result.Provider = provider
	m.providerCatalogs[provider] = result
	m.lastCatalogFetch[provider] = time.Now()

	// Process catalog models into capabilities
	for _, model := range result.Models {
		// Record capability for each protocol based on catalog metadata
		if model.SupportsChat {
			m.recordCapabilityFromCatalog(provider, "chat", model.ID, key.Hash, result)
		}
		if model.SupportsResponses {
			m.recordCapabilityFromCatalog(provider, "responses", model.ID, key.Hash, result)
		}
		if model.SupportsMessages {
			m.recordCapabilityFromCatalog(provider, "messages", model.ID, key.Hash, result)
		}
	}

	// Also record provider-wide capability if any model supports it
	hasChat := false
	hasResponses := false
	hasMessages := false
	for _, model := range result.Models {
		if model.SupportsChat {
			hasChat = true
		}
		if model.SupportsResponses {
			hasResponses = true
		}
		if model.SupportsMessages {
			hasMessages = true
		}
	}

	if hasChat {
		m.recordCapabilityFromCatalog(provider, "chat", "", "", result)
	}
	if hasResponses {
		m.recordCapabilityFromCatalog(provider, "responses", "", "", result)
	}
	if hasMessages {
		m.recordCapabilityFromCatalog(provider, "messages", "", "", result)
	}
}

func (m *Manager) recordCapabilityFromCatalog(provider, protocol, model, credentialHash string, catalog *CatalogResult) {
	evidence := Evidence{
		Source:     "catalog",
		Scope:      scopeForModel(model),
		Timestamp:  catalog.Timestamp,
		Result:     "success",
		Reason:     "Provider catalog indicates support",
		Confidence: 0.85,
	}

	status := CapabilitySupported
	m.recordCapability(provider, protocol, model, credentialHash, status, evidence, m.generation)
}

func (m *Manager) discoverProtocol(ctx context.Context, provider, protocol string, key *keypool.Key) {
	m.logger.Debug("discoverProtocol called", zap.String("provider", provider), zap.String("protocol", protocol))
	prober, ok := m.providerProbers[provider]
	if !ok {
		// No prober available, fall back to config-based
		m.discoverProtocolFromConfig(provider, protocol, key)
		return
	}

	// Probe at provider level first (record with empty credential hash for provider-wide capability)
	result := prober.ProbeProtocol(ctx, provider, protocol, "", key.Hash)
	m.recordProbeResult(provider, protocol, "", "", result)

	// If provider level is supported, we're done for this protocol
	if result.Status == CapabilitySupported && result.IsDefinitive {
		return
	}

	// If provider level is definitive unsupported, record and return
	if result.Status == CapabilityUnsupported && result.IsDefinitive {
		return
	}

	// Otherwise, check model-specific from catalog
	catalog, ok := m.providerCatalogs[provider]
	if ok && catalog != nil {
		for _, model := range catalog.Models {
			// Check if model explicitly supports this protocol
			modelSupports := false
			switch protocol {
			case "chat":
				modelSupports = model.SupportsChat
			case "responses":
				modelSupports = model.SupportsResponses
			case "messages":
				modelSupports = model.SupportsMessages
			}

			if !modelSupports {
				continue // Skip models that don't claim support
			}

			// Probe model-specific endpoint if different
			modelResult := prober.ProbeProtocol(ctx, provider, protocol, model.ID, key.Hash)
			m.recordProbeResult(provider, protocol, model.ID, key.Hash, modelResult)
		}
	}
}

func (m *Manager) discoverProtocolFromConfig(provider, protocol string, key *keypool.Key) {
	// Fallback to config-based discovery
	cfg := m.config.Snapshot()
	if _, ok := cfg.Providers[provider]; !ok {
		return
	}

	// Determine capability based on provider config and known capabilities
	supported := false
	switch provider {
	case "nvidia":
		supported = true
	case "nous":
		supported = true
	case "openrouter":
		supported = true
		supported = true
	}

	status := CapabilityUnknown
	if supported {
		status = CapabilitySupported
	}

	evidence := Evidence{
		Source:     "config",
		Scope:      "provider",
		Timestamp:  time.Now(),
		Result:     "success",
		Confidence: 0.7,
	}

	m.recordCapability(provider, protocol, "", key.Hash, status, evidence, m.generation)
}

func (m *Manager) recordProbeResult(provider, protocol, model, credentialHash string, result *ProbeResult) {
	evidence := Evidence{
		Source:     "probe",
		Scope:      result.Scope,
		Timestamp:  time.Now(),
		Result:     result.Result,
		Reason:     result.Reason,
		Confidence: result.Confidence,
	}

	m.recordCapability(provider, protocol, model, credentialHash, result.Status, evidence, m.generation)

	// Persist to persistence layer
	record := &CapabilityEvidenceRecord{
		Provider:       provider,
		Model:          model,
		CredentialHash: credentialHash,
		Protocol:       protocol,
		Status:         result.Status,
		Source:         "probe",
		Scope:          result.Scope,
		Timestamp:      time.Now(),
		Result:         result.Result,
		Reason:         result.Reason,
		Confidence:     result.Confidence,
		ExpiresAt:      time.Now().Add(m.discConfig.EvidenceTTL),
		Generation:     m.generation,
		Metadata: map[string]interface{}{
			"http_status":   result.HTTPStatus,
			"response_time": result.ResponseTime.String(),
			"endpoint":      result.Endpoint,
			"is_definitive": result.IsDefinitive,
			"headers":       result.Headers,
		},
	}
	if m.persistence != nil {
		m.persistence.StoreEvidence(context.Background(), record)
	}
}

func (m *Manager) refreshModelCatalog(ctx context.Context, provider string, pc *config.ProviderConfig) {
	// Fetch catalog
	kp, ok := m.keyPools[provider]
	if !ok || kp.Stats().AvailableKeys == 0 {
		return
	}

	key, release, err := kp.Acquire(ctx)
	if err != nil {
		return
	}
	defer release(nil)

	m.fetchAndProcessCatalog(ctx, provider, key)
}

// ============================================================
// Capability Recording
// ============================================================

func (m *Manager) recordCapability(provider, protocol, model, credentialHash string, status CapabilityStatus, evidence Evidence, generation int64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := capabilityKey(provider, protocol, model, credentialHash)
	cap := ProtocolCapability{
		Provider:       provider,
		Model:          model,
		CredentialHash: credentialHash,
		Protocol:       protocol,
		Status:         status,
		Evidence:       evidence,
		ExpiresAt:      time.Now().Add(m.discConfig.EvidenceTTL),
		Generation:     generation,
	}

	// Only update if new evidence is more recent or higher confidence
	if existing, ok := m.capabilities[key]; ok {
		if evidence.Timestamp.Before(existing.Evidence.Timestamp) && evidence.Confidence <= existing.Evidence.Confidence {
			return // Keep existing better evidence
		}
	}

	m.capabilities[key] = cap

	if m.metrics != nil {
		m.metrics.DiscoveryTotal.WithLabelValues(provider, string(status)).Inc()
	}

	// Persist to persistence layer (outside lock to avoid deadlock)
	if m.persistence != nil {
		go func() {
			record := &CapabilityEvidenceRecord{
				Provider:       provider,
				Model:          model,
				CredentialHash: credentialHash,
				Protocol:       protocol,
				Status:         status,
				Source:         evidence.Source,
				Scope:          evidence.Scope,
				Timestamp:      evidence.Timestamp,
				Result:         evidence.Result,
				Reason:         evidence.Reason,
				Confidence:     evidence.Confidence,
				ExpiresAt:      cap.ExpiresAt,
				Generation:     generation,
				Metadata:       map[string]interface{}{},
			}
			m.persistence.StoreEvidence(context.Background(), record)
		}()
	}
}

// loadPersistedEvidence is deprecated - use persistence.LoadOnStartup instead
func (m *Manager) loadPersistedEvidence(ctx context.Context) {
	// Deprecated - loading is now done in NewManager via persistence.LoadOnStartup
	m.logger.Debug("loadPersistedEvidence called but loading is handled in NewManager")
}

// InvalidateProvider invalidates all capabilities for a provider (config change)
func (m *Manager) InvalidateProvider(provider string) {
	// Phase 1: Remove from memory (with lock)
	m.mu.Lock()
	for key := range m.capabilities {
		cap := m.capabilities[key]
		if cap.Provider == provider {
			delete(m.capabilities, key)
		}
	}

	// Remove plans
	for key := range m.plans {
		plan := m.plans[key]
		if plan.Provider == provider {
			delete(m.plans, key)
		}
	}

	m.generation++
	gen := m.generation
	m.mu.Unlock()

	// Phase 2: Invalidate in persistence layer (without lock)
	if m.persistence != nil {
		ctx := context.Background()
		m.persistence.InvalidateEvidenceByConfigChange(ctx, provider, "", "")
		m.persistence.InvalidatePlansByConfigChange(ctx, provider, "", "")
	}

	// Phase 3: Re-discover the invalidated provider to repopulate capabilities
	ctx := context.Background()
	cfg := m.config.Snapshot()
	if pc, ok := cfg.Providers[provider]; ok && pc.Enabled {
		m.refreshProvider(ctx, provider, pc)
	}

	// Phase 4: Recompile plans (without lock - compilePlans acquires its own)
	m.compilePlans()

	m.logger.Info("Invalidated provider capabilities", zap.String("provider", provider), zap.Int64("generation", gen))
}

// InvalidateModel invalidates capabilities for a specific model
func (m *Manager) InvalidateModel(provider, model string) {
	// Phase 1: Remove from memory (with lock)
	m.mu.Lock()
	for key := range m.capabilities {
		cap := m.capabilities[key]
		if cap.Provider == provider && cap.Model == model {
			delete(m.capabilities, key)
		}
	}

	for key := range m.plans {
		plan := m.plans[key]
		if plan.Provider == provider && (plan.CredentialHash == "" || plan.CredentialHash == model) {
			delete(m.plans, key)
		}
	}

	m.generation++
	gen := m.generation
	m.mu.Unlock()

	// Phase 2: Invalidate in persistence layer (without lock)
	if m.persistence != nil {
		ctx := context.Background()
		m.persistence.InvalidateEvidenceByConfigChange(ctx, provider, model, "")
		m.persistence.InvalidatePlansByConfigChange(ctx, provider, model, "")
	}

	// Phase 3: Recompile plans (without lock - compilePlans acquires its own)
	m.compilePlans()

	m.logger.Info("Invalidated model capabilities", zap.String("provider", provider), zap.String("model", model), zap.Int64("generation", gen))
}

// InvalidateCredential invalidates capabilities for a specific credential
func (m *Manager) InvalidateCredential(provider, credentialHash string) {
	// Phase 1: Remove from memory (with lock)
	m.mu.Lock()
	for key := range m.capabilities {
		cap := m.capabilities[key]
		if cap.Provider == provider && cap.CredentialHash == credentialHash {
			delete(m.capabilities, key)
		}
	}

	for key := range m.plans {
		plan := m.plans[key]
		if plan.Provider == provider && plan.CredentialHash == credentialHash {
			delete(m.plans, key)
		}
	}

	m.generation++
	gen := m.generation
	m.mu.Unlock()

	// Phase 2: Invalidate in persistence layer (without lock)
	if m.persistence != nil {
		ctx := context.Background()
		m.persistence.InvalidateEvidenceByConfigChange(ctx, provider, "", credentialHash)
		m.persistence.InvalidatePlansByConfigChange(ctx, provider, "", credentialHash)
	}

	// Phase 3: Recompile plans (without lock - compilePlans acquires its own)
	m.compilePlans()

	// Safe hash display: handle short hashes (e.g., "****" from HashCredential for short keys)
	credDisplay := credentialHash
	if len(credentialHash) > 8 {
		credDisplay = credentialHash[:8] + "..."
	}
	m.logger.Info("Invalidated credential capabilities", zap.String("provider", provider), zap.String("credential", credDisplay), zap.Int64("generation", gen))
}

// ============================================================
// Plan Compilation
// ============================================================

func (m *Manager) compilePlans() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.plans = make(map[string]RoutePlan)

	cfg := m.config.Snapshot()
	for provider, pc := range cfg.Providers {
		if !pc.Enabled {
			continue
		}

		// Compile plans for each client protocol
		clientProtocols := []string{"chat", "responses", "messages"}
		for _, clientProto := range clientProtocols {
			m.compileProviderPlans(provider, clientProto, pc)
		}
	}

	// Atomically publish plans to persistence
	if m.persistence != nil && len(m.plans) > 0 {
		go func(plans map[string]*RoutePlan, generation int64) {
			ctx := context.Background()
			if err := m.persistence.PublishPlans(ctx, generation, plans); err != nil {
				m.logger.Error("Failed to publish plans to persistence", zap.Error(err))
			} else {
				m.persistence.MarkGenerationComplete(ctx, generation, len(m.capabilities))
			}
		}(m.copyPlans(), m.generation)
	}
}

func (m *Manager) copyPlans() map[string]*RoutePlan {
	// Create a copy of plans for async publication
	copied := make(map[string]*RoutePlan, len(m.plans))
	for k, v := range m.plans {
		planCopy := v
		copied[k] = &planCopy
	}
	return copied
}

func (m *Manager) compileProviderPlans(provider, clientProtocol string, pc *config.ProviderConfig) {
	// Get supported upstream protocols for this provider
	supportedProtocols := m.getSupportedProtocols(provider)

	// Find the best upstream protocol for this client protocol
	// Priority:
	// 1. Native (same protocol) if supported
	// 2. Special fallback: Responses/Messages -> Chat ONLY for definitive 404/405/501
	// 3. Translation to another supported protocol
	var bestUpstream string
	var bestMode string
	var bestConverter string
	var bestPath string

	// Check for native support first
	nativeCap := m.getCapabilityLocked(provider, clientProtocol, "", "")
	if nativeCap != nil && nativeCap.Status == CapabilitySupported {
		bestUpstream = clientProtocol
		bestMode = "native"
		bestConverter = ""
		bestPath = "/" + clientProtocol
	} else if nativeCap == nil && m.isKnownProvider(provider) {
		// No evidence yet, but provider is known to support this protocol natively
		// Check if clientProtocol is in the hardcoded supported list
		for _, proto := range supportedProtocols {
			if proto == clientProtocol {
				bestUpstream = clientProtocol
				bestMode = "native"
				bestConverter = ""
				bestPath = "/" + clientProtocol
				break
			}
		}
	} else {
		// Native not supported - check special fallbacks FIRST (before other translations)

		// Special case: Responses -> Chat fallback ONLY for 404/405/501
		if clientProtocol == "responses" {
			cap := m.getCapabilityLocked(provider, "responses", "", "")
			if cap != nil && cap.Status == CapabilityUnsupported && cap.Evidence.Source == "probe" {
				if cap.Evidence.Result == "not_found" || cap.Evidence.Result == "method_not_allowed" || cap.Evidence.Result == "not_implemented" {
					// Responses definitively unsupported, try chat
					chatCap := m.getCapabilityLocked(provider, "chat", "", "")
					if chatCap != nil && chatCap.Status == CapabilitySupported {
						bestUpstream = "chat"
						bestMode = "translate"
						bestConverter = "responses_to_chat"
						bestPath = "/chat/completions"
					}
				}
			}
		}

		// Special case: Messages -> Chat fallback ONLY for 404/405/501
		if clientProtocol == "messages" && bestUpstream == "" {
			cap := m.getCapabilityLocked(provider, "messages", "", "")
			if cap != nil && cap.Status == CapabilityUnsupported && cap.Evidence.Source == "probe" {
				if cap.Evidence.Result == "not_found" || cap.Evidence.Result == "method_not_allowed" || cap.Evidence.Result == "not_implemented" {
					// Messages definitively unsupported, try chat
					chatCap := m.getCapabilityLocked(provider, "chat", "", "")
					if chatCap != nil && chatCap.Status == CapabilitySupported {
						bestUpstream = "chat"
						bestMode = "translate"
						bestConverter = "messages_to_chat"
						bestPath = "/chat/completions"
					}
				}
			}
		}

		// If no special fallback, find another supported upstream to translate to
		if bestUpstream == "" {
			for _, upstreamProto := range supportedProtocols {
				if upstreamProto == clientProtocol {
					continue // Already checked
				}
				upstreamCap := m.getCapabilityLocked(provider, upstreamProto, "", "")
				if upstreamCap != nil && upstreamCap.Status == CapabilitySupported {
					bestUpstream = upstreamProto
					bestMode = "translate"
					bestConverter = fmt.Sprintf("%s_to_%s", clientProtocol, upstreamProto)
					bestPath = "/" + upstreamProto
					break // Use first supported upstream
				}
			}
		}
	}

	// If no suitable upstream found, don't create a plan
	if bestUpstream == "" {
		return
	}

	plan := RoutePlan{
		Provider:          provider,
		ClientProtocol:    clientProtocol,
		UpstreamProtocol:  bestUpstream,
		Path:              bestPath,
		Mode:              bestMode,
		Converter:         bestConverter,
		EvidenceFreshness: time.Now(),
		Generation:        m.generation,
	}

	key := planKey(provider, clientProtocol, "", "")
	m.plans[key] = plan
}

func (m *Manager) getSupportedProtocols(provider string) []string {
	// First check hardcoded known providers
	switch provider {
	case "nvidia", "nous", "openrouter", "blackbox", "frozen", "opencode":
		return []string{"chat", "responses", "messages"}
	default:
		// For other providers, infer from discovered capabilities
		// Note: caller must hold m.mu lock
		protocolSet := make(map[string]bool)
		for _, cap := range m.capabilities {
			if cap.Provider == provider {
				protocolSet[cap.Protocol] = true
			}
		}

		protocols := make([]string, 0, len(protocolSet))
		for proto := range protocolSet {
			protocols = append(protocols, proto)
		}

		// If no capabilities discovered yet, default to all three
		if len(protocols) == 0 {
			return []string{"chat", "responses", "messages"}
		}

		return protocols
	}
}
func (m *Manager) isKnownProvider(provider string) bool {
	switch provider {
	case "nvidia", "nous", "openrouter", "blackbox", "frozen", "opencode":
		return true
	default:
		return false
	}
}

func (m *Manager) getCapabilityLocked(provider, protocol, model, credentialHash string) *ProtocolCapability {
	key := capabilityKey(provider, protocol, model, credentialHash)
	if cap, ok := m.capabilities[key]; ok {
		return &cap
	}
	return nil
}

// ============================================================
// Key Helpers
// ============================================================

func capabilityKey(provider, protocol, model, credentialHash string) string {
	if model == "" && credentialHash == "" {
		return fmt.Sprintf("%s:%s:*", provider, protocol)
	}
	if credentialHash == "" {
		return fmt.Sprintf("%s:%s:%s:*", provider, protocol, model)
	}
	return fmt.Sprintf("%s:%s:%s:%s", provider, protocol, model, credentialHash)
}

func planKey(provider, clientProtocol, model, credentialHash string) string {
	if model == "" && credentialHash == "" {
		return fmt.Sprintf("%s:%s:*", provider, clientProtocol)
	}
	if credentialHash == "" {
		return fmt.Sprintf("%s:%s:%s:*", provider, clientProtocol, model)
	}
	return fmt.Sprintf("%s:%s:%s:%s", provider, clientProtocol, model, credentialHash)
}

func scopeForModel(model string) string {
	if model == "" {
		return "provider"
	}
	return "model"
}

// HashCredential creates a stable hash for a credential
func HashCredential(credential string) string {
	if len(credential) <= 8 {
		return "****"
	}
	hash := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(hash[:])[:16]
}
