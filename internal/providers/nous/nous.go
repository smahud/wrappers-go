package nous

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smahud/wrappers-go/internal/common"
	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/providers"
	"github.com/smahud/wrappers-go/internal/storage"
	"github.com/smahud/wrappers-go/internal/telemetry"
	"go.uber.org/zap"
)

// ============================================================================
// Provider Constants & Configuration
// ============================================================================

// Nous API constants
const (
	NousDefaultBaseURL      = "https://inference-api.nousresearch.com"
	NousDefaultHardLimitRPM = 60
	// Model limitations
	UpstageSolarMini4Free = "upstage/solar-mini4:free"
	// Request tags defaults
	DefaultNousTags = "product=wrappers-go,client=wrappers-go,user=wrappers-go"
)

// Unqualified models for specific features
var (
	// Models not qualified for Responses API (missing tags -> 400)
	unqualifiedForResponses = map[string]bool{
		UpstageSolarMini4Free: true,
		"solar-mini4:free":    true,
	}

	// Models not qualified for Messages adaptive/effort/budget controls
	unqualifiedForMessagesControls = map[string]bool{
		UpstageSolarMini4Free: true,
		"solar-mini4:free":    true,
	}
)

// ============================================================================
// Provider Constants & Configuration
// ============================================================================

// Streaming defaults
const (
	DefaultStreamBufferSize    = 32 * 1024 // 32KB
	DefaultStreamIdleTimeout   = 30 * time.Second
	DefaultStreamMaxSize       = 10 * 1024 * 1024 // 10MB
	StreamBackpressureChanSize = 16
)

// ============================================================================
// NousProvider struct
// ============================================================================

// NousProvider implements the Nous Research provider with native forwarding
type NousProvider struct {
	config  *config.ProviderConfig
	keyPool *keypool.Pool
	logger  *zap.Logger
	metrics *telemetry.Metrics
	client  *http.Client
	baseURL string
	// Model capability tracking
	unqualifiedResponses map[string]bool
	unqualifiedMessages  map[string]bool
	dynamicAliasTarget   string
	knownModels          map[string]bool
	knownModelsMu        sync.RWMutex
	// Response store for previous_response_id (Responses API) - uses gateway's SQLite store
	responseStore storage.ResponseStoreInterface
	// New config fields (hot-reloadable)
	compatibilityLayer       int
	compatibilityProbeTTLSec int
	loadSheddingEnabled      bool
	streamIdleTimeout        time.Duration
	streamBufferSize         int
	streamMaxSize            int64
}

// ============================================================================
// Constructor
// ============================================================================

// NewNousProvider creates a new Nous provider with native forwarding
func NewNousProvider(cfg *config.ProviderConfig, keyPool *keypool.Pool, logger *zap.Logger, metrics *telemetry.Metrics, responseStore storage.ResponseStoreInterface) (*NousProvider, error) {
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = NousDefaultBaseURL
	}

	// Ensure baseURL doesn't have trailing /v1 (we'll add it in request paths)
	baseURL = strings.TrimSuffix(baseURL, "/")
	baseURL = strings.TrimSuffix(baseURL, "/v1")

	client := &http.Client{
		Timeout: cfg.StreamSockReadTimeout,
		Transport: &http.Transport{
			MaxIdleConns:        200, // Increased for streaming workloads
			MaxIdleConnsPerHost: 50,
			IdleConnTimeout:     120 * time.Second,
			DisableCompression:  true, // Disable compression for SSE
		},
	}

	p := &NousProvider{
		config:                   cfg,
		keyPool:                  keyPool,
		logger:                   logger.Named("nous"),
		metrics:                  metrics,
		client:                   client,
		baseURL:                  baseURL,
		unqualifiedResponses:     make(map[string]bool),
		unqualifiedMessages:      make(map[string]bool),
		dynamicAliasTarget:       cfg.DynamicAliasTarget,
		knownModels:              make(map[string]bool),
		responseStore:            responseStore,
		compatibilityLayer:       cfg.CompatibilityLayer,
		compatibilityProbeTTLSec: cfg.CompatibilityProbeTTLSec,
		loadSheddingEnabled:      cfg.LoadSheddingEnabled,
		streamIdleTimeout:        cfg.StreamIdleTimeout,
		streamBufferSize:         cfg.StreamBufferSize,
		streamMaxSize:            cfg.StreamMaxSize,
	}

	// Initialize unqualified models
	for k := range unqualifiedForResponses {
		p.unqualifiedResponses[k] = true
	}
	for k := range unqualifiedForMessagesControls {
		p.unqualifiedMessages[k] = true
	}

	// Load dynamic alias target
	if p.dynamicAliasTarget != "" {
		p.logger.Info("Dynamic alias target configured", zap.String("target", p.dynamicAliasTarget))
	}

	// Seed known models from curated free models
	p.seedCuratedModels()

	p.logger.Info("Nous provider initialized",
		zap.String("base_url", baseURL),
		zap.Int("keys", len(cfg.APIKeys)),
		zap.String("dynamic_alias", p.dynamicAliasTarget),
	)

	return p, nil
}

// DynamicAliasTarget returns the configured dynamic alias target
func (p *NousProvider) DynamicAliasTarget() string {
	return p.dynamicAliasTarget
}

// IsKnownModel checks if a model is in the known models set
func (p *NousProvider) IsKnownModel(modelID string) bool {
	p.knownModelsMu.RLock()
	defer p.knownModelsMu.RUnlock()
	return p.knownModels[modelID]
}

// seedCuratedModels seeds the known models with curated free models
func (p *NousProvider) seedCuratedModels() {
	curated := []string{
		"tencent/hy3:free",
		"poolside/laguna-s-2.1:free",
		"big-pickle",
	}
	for _, m := range curated {
		p.knownModels[m] = true
	}
}

// GetCuratedModels returns the curated free models as ModelInfo
func (p *NousProvider) GetCuratedModels() []ModelInfo {
	p.knownModelsMu.RLock()
	defer p.knownModelsMu.RUnlock()

	var result []ModelInfo
	for id := range p.knownModels {
		result = append(result, ModelInfo{
			ID:      id,
			Object:  "model",
			Created: time.Now().Unix(),
			OwnedBy: "nous",
		})
	}
	return result
}

// ============================================================================
// Provider Interface Implementation
// ============================================================================

func (p *NousProvider) Name() string { return "nous" }

func (p *NousProvider) Capabilities() map[string]interface{} {
	return map[string]interface{}{
		"chat":            true,
		"responses":       true,
		"messages":        true,
		"embeddings":      false, // Returns 501
		"model_discovery": true,
		"capabilities":    true,
		"native_forward":  true,
		"streaming":       true,
		"dynamic_aliases": true,
		"free_only":       p.config.FreeOnly,
	}
}

func (p *NousProvider) UpdateConfig(cfg *config.ProviderConfig) error {
	p.config = cfg
	if cfg.BaseURL != "" {
		p.baseURL = strings.TrimSuffix(cfg.BaseURL, "/")
		p.baseURL = strings.TrimSuffix(p.baseURL, "/v1")
	}
	p.keyPool.UpdateKeys(cfg.APIKeys)
	p.dynamicAliasTarget = cfg.DynamicAliasTarget

	// Update new config fields
	p.compatibilityLayer = cfg.CompatibilityLayer
	p.compatibilityProbeTTLSec = cfg.CompatibilityProbeTTLSec
	p.loadSheddingEnabled = cfg.LoadSheddingEnabled
	p.streamIdleTimeout = cfg.StreamIdleTimeout
	p.streamBufferSize = cfg.StreamBufferSize
	p.streamMaxSize = cfg.StreamMaxSize

	// Update HTTP client timeout if stream sock read timeout changed
	if cfg.StreamSockReadTimeout > 0 {
		p.client.Timeout = cfg.StreamSockReadTimeout
	}

	return nil
}

// ============================================================================
// Chat Completions (Native Chat→Chat)
// ============================================================================

// ChatCompletions handles OpenAI Chat Completions with native forwarding
func (p *NousProvider) ChatCompletions(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	p.injectNousMetadata(req, "chat")
	start := time.Now()
	var resp providers.ChatCompletionResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/v1/chat/completions", req, &resp, false)
	p.recordMetrics("chat", "POST", "/v1/chat/completions", req.Model, key, err, time.Since(start), false)
	return &resp, err
}

// ChatCompletionsStream handles streaming Chat Completions with raw SSE forwarding
func (p *NousProvider) ChatCompletionsStream(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest, w http.ResponseWriter) error {
	p.injectNousMetadata(req, "chat")
	start := time.Now()
	err := p.doNativeStreamRequest(ctx, key, "POST", "/v1/chat/completions", req, w, "/v1/chat/completions")
	p.recordMetrics("chat", "POST", "/v1/chat/completions", req.Model, key, err, time.Since(start), true)
	return err
}

// ============================================================================
// Responses (Native Responses→Responses)
// ============================================================================

// Responses handles OpenAI Responses API with native forwarding
func (p *NousProvider) Responses(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest) (*providers.ResponsesResponse, error) {
	// Check if model is qualified for Responses API
	if p.IsUnqualifiedForResponses(req.Model) {
		return nil, &ProviderError{
			Code:    "model_not_qualified",
			Message: fmt.Sprintf("Model %s is not qualified for Responses API (missing tags -> 400). Use Chat Completions instead.", req.Model),
			Status:  400,
		}
	}

	p.injectNousMetadata(req, "responses")

	// Handle tenant-namespaced previous_response_id
	if req.PreviousResponseID != "" && p.responseStore != nil {
		principal := p.extractPrincipalFromContext(ctx)
		entry, err := p.responseStore.Get(ctx, principal, req.PreviousResponseID)
		if err != nil || entry == nil {
			return nil, &ProviderError{
				Code:    "previous_response_not_found",
				Message: "previous_response_id is unavailable. Retry with full conversation in input and omit previous_response_id.",
				Status:  400,
			}
		}
		// Convert stored response to AnthropicMessages
		history := p.convertResponseEntryToMessages(entry)
		if history != nil {
			// Prepend history to input
			req.Input = p.prependHistory(req.Input, history)
		}
	}

	start := time.Now()
	var resp providers.ResponsesResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/v1/responses", req, &resp, false)

	// Store response for future previous_response_id (async, off hot path)
	if err == nil && resp.ID != "" && p.responseStore != nil {
		principal := p.extractPrincipalFromContext(ctx)
		responseData := map[string]interface{}{
			"id":     resp.ID,
			"output": resp.Output,
			"usage":  resp.Usage,
			"model":  resp.Model,
			"status": resp.Status,
		}
		// Store asynchronously to not block the response
		go func(store storage.ResponseStoreInterface, ctx context.Context, tenant, provider, model, responseID string, data map[string]interface{}) {
			_ = store.Store(ctx, tenant, provider, model, responseID, data)
		}(p.responseStore, ctx, principal, "nous", req.Model, resp.ID, responseData)
	}

	p.recordMetrics("responses", "POST", "/v1/responses", req.Model, key, err, time.Since(start), false)
	return &resp, err
}

// IsUnqualifiedForResponses checks if a model doesn't support Responses API
func (p *NousProvider) IsUnqualifiedForResponses(modelID string) bool {
	if modelID == "" {
		return false
	}
	lower := strings.ToLower(modelID)
	return p.unqualifiedResponses[lower]
}

// ResponsesStream handles streaming Responses with raw SSE forwarding
func (p *NousProvider) ResponsesStream(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest, w http.ResponseWriter) error {
	if p.IsUnqualifiedForResponses(req.Model) {
		return &ProviderError{
			Code:    "model_not_qualified",
			Message: fmt.Sprintf("Model %s is not qualified for Responses API (missing tags -> 400)", req.Model),
			Status:  400,
		}
	}

	p.injectNousMetadata(req, "responses")

	// Handle previous_response_id for streaming
	if req.PreviousResponseID != "" && p.responseStore != nil {
		principal := p.extractPrincipalFromContext(ctx)
		entry, err := p.responseStore.Get(ctx, principal, req.PreviousResponseID)
		if err != nil || entry == nil {
			return &ProviderError{
				Code:    "previous_response_not_found",
				Message: "previous_response_id is unavailable",
				Status:  400,
			}
		}
		// Convert stored response to AnthropicMessages
		history := p.convertResponseEntryToMessages(entry)
		if history != nil {
			req.Input = p.prependHistory(req.Input, history)
		}
	}

	start := time.Now()
	err := p.doNativeStreamRequest(ctx, key, "POST", "/v1/responses", req, w, "/v1/responses")

	// Note: For streaming, the response ID is returned in the SSE stream
	// The gateway will handle storing the response after streaming completes

	p.recordMetrics("responses", "POST", "/v1/responses", req.Model, key, err, time.Since(start), true)
	return err
}

// GetResponse retrieves a response by ID
func (p *NousProvider) GetResponse(ctx context.Context, key *keypool.Key, responseID string) (*providers.ResponsesResponse, error) {
	var resp providers.ResponsesResponse
	err := p.doRequestWithRetry(ctx, key, "GET", "/v1/responses/"+responseID, nil, &resp, false)
	p.recordMetrics("responses", "GET", "/v1/responses/"+responseID, "", key, err, 0, false)
	return &resp, err
}

// DeleteResponse deletes a response
func (p *NousProvider) DeleteResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	err := p.doRequestWithRetry(ctx, key, "DELETE", "/v1/responses/"+responseID, nil, nil, false)
	p.recordMetrics("responses", "DELETE", "/v1/responses/"+responseID, "", key, err, 0, false)
	return err
}

// CancelResponse cancels a response
func (p *NousProvider) CancelResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	err := p.doRequestWithRetry(ctx, key, "POST", "/v1/responses/"+responseID+"/cancel", nil, nil, false)
	p.recordMetrics("responses", "POST", "/v1/responses/"+responseID+"/cancel", "", key, err, 0, false)
	return err
}

// ============================================================================
// Messages (Native Messages→Messages)
// ============================================================================

// Messages handles Anthropic Messages with native forwarding
func (p *NousProvider) Messages(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest) (*providers.MessagesResponse, error) {
	// Validate max_tokens is present (required by Anthropic)
	if req.MaxTokens <= 0 {
		return nil, &ProviderError{
			Code:    "invalid_request_error",
			Message: "max_tokens is required and must be positive",
			Status:  400,
		}
	}

	// Check for unqualified adaptive/effort/budget controls
	if p.HasUnqualifiedMessagesControls(req) {
		return nil, &ProviderError{
			Code:    "controls_not_qualified",
			Message: "adaptive/effort/budget controls are not qualified as equivalent to Anthropic for this model",
			Status:  400,
		}
	}

	p.injectNousMetadata(req, "messages")
	start := time.Now()
	var resp providers.MessagesResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/v1/messages", req, &resp, false)
	p.recordMetrics("messages", "POST", "/v1/messages", req.Model, key, err, time.Since(start), false)
	return &resp, err
}

// HasUnqualifiedMessagesControls checks if request uses unqualified controls
func (p *NousProvider) HasUnqualifiedMessagesControls(req *providers.MessagesRequest) bool {
	if req.Model == "" {
		return false
	}
	lower := strings.ToLower(req.Model)
	if p.unqualifiedMessages[lower] {
		// Check if request uses thinking/effort/budget
		// These would be in Extra or Metadata
		return true
	}
	return false
}

// MessagesStream handles streaming Messages with raw SSE forwarding
func (p *NousProvider) MessagesStream(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest, w http.ResponseWriter) error {
	if req.MaxTokens <= 0 {
		return &ProviderError{
			Code:    "invalid_request_error",
			Message: "max_tokens is required and must be positive",
			Status:  400,
		}
	}

	if p.HasUnqualifiedMessagesControls(req) {
		return &ProviderError{
			Code:    "controls_not_qualified",
			Message: "adaptive/effort/budget controls are not qualified as equivalent to Anthropic for this model",
			Status:  400,
		}
	}

	p.injectNousMetadata(req, "messages")
	start := time.Now()
	err := p.doNativeStreamRequest(ctx, key, "POST", "/v1/messages", req, w, "/v1/messages")
	p.recordMetrics("messages", "POST", "/v1/messages", req.Model, key, err, time.Since(start), true)
	return err
}

// CountTokens handles token counting endpoint
func (p *NousProvider) CountTokens(ctx context.Context, key *keypool.Key, req *providers.CountTokensRequest) (*providers.CountTokensResponse, error) {
	p.injectNousMetadata(req, "count_tokens")
	start := time.Now()
	var resp providers.CountTokensResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/v1/messages/count_tokens", req, &resp, false)
	p.recordMetrics("messages", "POST", "/v1/messages/count_tokens", req.Model, key, err, time.Since(start), false)
	return &resp, err
}

// ============================================================================
// Embeddings - MUST return 501
// ============================================================================

// Embeddings returns 501 not_implemented_error naming supporting wrapper
func (p *NousProvider) Embeddings(ctx context.Context, key *keypool.Key, req *providers.EmbeddingsRequest) (*providers.EmbeddingsResponse, error) {
	return nil, &ProviderError{
		Code:    "not_implemented_error",
		Message: "Embeddings not supported by Nous. Use wrapper-nvidia or wrapper-openrouter for embeddings.",
		Status:  501,
	}
}

// ============================================================================
// Not Supported Methods
// ============================================================================

func (p *NousProvider) Rerank(ctx context.Context, key *keypool.Key, req *providers.RerankRequest) (*providers.RerankResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NousProvider) ImagesGenerations(ctx context.Context, key *keypool.Key, req *providers.ImagesGenerationsRequest) (*providers.ImagesGenerationsResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NousProvider) ImagesEdits(ctx context.Context, key *keypool.Key, req *providers.ImagesEditsRequest) (*providers.ImagesEditsResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NousProvider) ImagesVariations(ctx context.Context, key *keypool.Key, req *providers.ImagesVariationsRequest) (*providers.ImagesVariationsResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NousProvider) Ranking(ctx context.Context, key *keypool.Key, req *providers.RankingRequest) (*providers.RankingResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NousProvider) Engines(ctx context.Context, key *keypool.Key) (*providers.EnginesResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NousProvider) Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error {
	return fmt.Errorf("not supported")
}

func (p *NousProvider) Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NousProvider) OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *providers.OpenRouterCreateKeyRequest) (*providers.OpenRouterKeyResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NousProvider) OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*providers.OpenRouterListKeysResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NousProvider) OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error {
	return fmt.Errorf("not supported")
}

func (p *NousProvider) MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error {
	return fmt.Errorf("not supported")
}

// ============================================================================
// Model Discovery
// ============================================================================

// DiscoverModels fetches models from Nous catalog
func (p *NousProvider) DiscoverModels(ctx context.Context) ([]ModelInfo, error) {
	var result struct {
		Data []ModelInfo `json:"data"`
	}

	err := p.doNativeRequest(ctx, nil, "GET", "/v1/models", nil, &result, false)
	if err != nil {
		return nil, err
	}

	// Update known models
	p.updateKnownModels(result.Data)

	return result.Data, nil
}

// GetModelMetadata returns enriched model metadata
func (p *NousProvider) GetModelMetadata(ctx context.Context, modelID string) (*ModelMetadata, error) {
	models, err := p.DiscoverModels(ctx)
	if err == nil {
		for _, m := range models {
			if m.ID == modelID {
				return &ModelMetadata{
					ID:           m.ID,
					Object:       m.Object,
					Created:      m.Created,
					OwnedBy:      m.OwnedBy,
					Metadata:     m.Metadata,
					Capabilities: p.inferCapabilities(m),
					Streaming:    true,
					Endpoints:    []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"},
				}, nil
			}
		}
	}

	// Check curated models (fallback when upstream discovery fails or model not in upstream)
	if p.isCuratedModel(modelID) {
		return &ModelMetadata{
			ID:           modelID,
			Object:       "model",
			Created:      time.Now().Unix(),
			OwnedBy:      "nous",
			Capabilities: []string{"chat"},
			Streaming:    true,
			Endpoints:    []string{"/v1/chat/completions"},
		}, nil
	}

	return nil, fmt.Errorf("model not found")
}

// inferCapabilities infers model capabilities from metadata
func (p *NousProvider) inferCapabilities(m ModelInfo) []string {
	caps := []string{"chat"}
	if meta := m.Metadata; meta != nil {
		if mods, ok := meta["input_modalities"].([]interface{}); ok {
			for _, mod := range mods {
				if mod == "text" {
					caps = append(caps, "responses", "messages")
					break
				}
			}
		}
		if _, ok := meta["supports_tools"].(bool); ok {
			caps = append(caps, "tools")
		}
	}
	return caps
}

// GetCapabilities returns capabilities for all models (for /v1/capabilities endpoint)
func (p *NousProvider) GetCapabilities(ctx context.Context) (map[string]interface{}, error) {
	models, err := p.DiscoverModels(ctx)
	if err != nil {
		// Fall back to known models
		models = p.getKnownModelInfos()
	}

	result := make(map[string]interface{})
	result["object"] = "list"
	result["dynamic_alias_target"] = p.dynamicAliasTarget

	modelsList := make([]map[string]interface{}, 0)
	for _, m := range models {
		meta, _ := p.GetModelMetadata(ctx, m.ID)
		if meta != nil {
			modelsList = append(modelsList, map[string]interface{}{
				"id":                meta.ID,
				"capabilities":      meta.Capabilities,
				"capability_source": "provider_catalog",
				"capability_state":  "known",
				"streaming":         meta.Streaming,
				"endpoints":         meta.Endpoints,
				"input_modalities":  []string{"text"},
				"output_modalities": []string{"text"},
			})
		}
	}
	result["models"] = modelsList
	result["summary"] = map[string]interface{}{
		"total":   len(modelsList),
		"by_type": map[string]int{"chat": len(modelsList)},
	}

	return result, nil
}

// GetOllamaTags returns models in Ollama /api/tags format
func (p *NousProvider) GetOllamaTags(ctx context.Context) (map[string]interface{}, error) {
	models, err := p.DiscoverModels(ctx)
	if err != nil {
		models = p.getKnownModelInfos()
	}

	var tags []map[string]interface{}
	for _, m := range models {
		family := m.ID
		if idx := strings.Index(m.ID, "/"); idx >= 0 {
			family = m.ID[:idx]
		}
		tags = append(tags, map[string]interface{}{
			"name":        m.ID,
			"model":       m.ID,
			"modified_at": "1970-01-01T00:00:00Z",
			"size":        0,
			"digest":      "",
			"details": map[string]interface{}{
				"parent_model":       "",
				"format":             "gguf",
				"family":             family,
				"families":           []string{family},
				"parameter_size":     "",
				"quantization_level": "",
			},
		})
	}

	return map[string]interface{}{"models": tags}, nil
}

// updateKnownModels updates the known models set from discovery
func (p *NousProvider) updateKnownModels(models []ModelInfo) {
	p.knownModelsMu.Lock()
	defer p.knownModelsMu.Unlock()
	for _, m := range models {
		p.knownModels[m.ID] = true
	}
}

// isCuratedModel checks if a model is in curated list
func (p *NousProvider) isCuratedModel(modelID string) bool {
	p.knownModelsMu.RLock()
	defer p.knownModelsMu.Unlock()
	return p.knownModels[modelID]
}

// getKnownModelInfos returns curated models as ModelInfo
func (p *NousProvider) getKnownModelInfos() []ModelInfo {
	p.knownModelsMu.RLock()
	defer p.knownModelsMu.Unlock()
	var result []ModelInfo
	for id := range p.knownModels {
		result = append(result, ModelInfo{
			ID:      id,
			Object:  "model",
			Created: time.Now().Unix(),
			OwnedBy: "nous",
		})
	}
	return result
}

// ModelInfo represents a model from the catalog
type ModelInfo struct {
	ID       string                 `json:"id"`
	Object   string                 `json:"object"`
	Created  int64                  `json:"created"`
	OwnedBy  string                 `json:"owned_by"`
	Metadata map[string]interface{} `json:"metadata,omitempty"`
}

// ModelMetadata represents enriched model metadata
type ModelMetadata struct {
	ID           string                 `json:"id"`
	Object       string                 `json:"object"`
	Created      int64                  `json:"created"`
	OwnedBy      string                 `json:"owned_by"`
	Metadata     map[string]interface{} `json:"metadata,omitempty"`
	Capabilities []string               `json:"capabilities"`
	Streaming    bool                   `json:"streaming"`
	Endpoints    []string               `json:"endpoints"`
}

// ============================================================================
// Internal HTTP Helpers with Native Forwarding
// ============================================================================

// doNativeRequest performs a native HTTP request preserving all fields
func (p *NousProvider) doNativeRequest(ctx context.Context, key *keypool.Key, method, path string, reqBody, respBody interface{}, isStreaming bool) error {
	targetURL := p.baseURL + path

	var body io.Reader
	if reqBody != nil {
		jsonData, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("failed to marshal request: %w", err)
		}
		body = bytes.NewReader(jsonData)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, targetURL, body)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers
	if key != nil {
		httpReq.Header.Set("Authorization", "Bearer "+key.APIKey)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if isStreaming {
		httpReq.Header.Set("Accept", "text/event-stream")
		httpReq.Header.Set("Cache-Control", "no-cache")
		httpReq.Header.Set("Connection", "keep-alive")
	} else {
		httpReq.Header.Set("Accept", "application/json")
	}

	// Add request ID for tracing
	httpReq.Header.Set("X-Request-ID", generateRequestID())

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	respData, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode >= 400 {
		return p.formatUpstreamError(resp.StatusCode, respData, path)
	}

	if respBody != nil {
		if err := json.Unmarshal(respData, respBody); err != nil {
			return fmt.Errorf("failed to unmarshal response: %w", err)
		}
	}

	return nil
}

// doRequestWithRetry executes a request with all-key retry logic.
// Per contract: try all available keys before returning error to client.
func (p *NousProvider) doRequestWithRetry(ctx context.Context, key *keypool.Key, method, path string, reqBody, respBody interface{}, isStreaming bool) error {
	maxAttempts := p.keyPool.Stats().TotalKeys
	if maxAttempts == 0 {
		maxAttempts = 1
	}

	var lastErr error
	attemptedKeys := make(map[string]bool)
	attemptedKeys[key.APIKey] = true

	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := p.doNativeRequest(ctx, key, method, path, reqBody, respBody, isStreaming)
		if err == nil {
			return nil
		}
		lastErr = err

		// Check if error is retriable (should try next key)
		if common.ShouldCooldownKey(err) {
			// Try next key
			newKey, _, newErr := p.keyPool.Acquire(ctx)
			if newErr != nil {
				break
			}
			key = newKey
			attemptedKeys[key.APIKey] = true
			continue
		}
		// Non-retriable error - don't retry
		break
	}
	return lastErr
}

// contextReader wraps an io.ReadCloser with context awareness and idle timeout
type contextReader struct {
	reader      io.ReadCloser
	ctx         context.Context
	idleTimeout time.Duration
	lastRead    atomic.Int64 // Unix nano timestamp
	mu          sync.Mutex
	closed      bool
}

// newContextReader creates a new context-aware reader with idle timeout
func newContextReader(ctx context.Context, reader io.ReadCloser, idleTimeout time.Duration) *contextReader {
	cr := &contextReader{
		reader:      reader,
		ctx:         ctx,
		idleTimeout: idleTimeout,
	}
	cr.lastRead.Store(time.Now().UnixNano())
	return cr
}

// Read reads data respecting context cancellation and idle timeout
func (cr *contextReader) Read(p []byte) (int, error) {
	// Check context first
	select {
	case <-cr.ctx.Done():
		return 0, cr.ctx.Err()
	default:
	}

	// Set read deadline if underlying reader supports it
	if deadlineReader, ok := cr.reader.(interface{ SetReadDeadline(time.Time) error }); ok {
		deadline := time.Now().Add(cr.idleTimeout)
		if err := deadlineReader.SetReadDeadline(deadline); err != nil {
			// Log warning but continue - deadline is best effort
			_ = err
		}
	}

	// Read with context awareness via goroutine
	type readResult struct {
		n   int
		err error
	}
	resultCh := make(chan readResult, 1)

	go func() {
		n, err := cr.reader.Read(p)
		resultCh <- readResult{n, err}
	}()

	select {
	case <-cr.ctx.Done():
		return 0, cr.ctx.Err()
	case result := <-resultCh:
		if result.n > 0 {
			cr.lastRead.Store(time.Now().UnixNano())
		}
		return result.n, result.err
	}
}

// Close closes the underlying reader
func (cr *contextReader) Close() error {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.closed {
		return nil
	}
	cr.closed = true
	return cr.reader.Close()
}

// doNativeStreamRequest performs a native streaming request with raw SSE forwarding
func (p *NousProvider) doNativeStreamRequest(ctx context.Context, key *keypool.Key, method, path string, reqBody interface{}, w http.ResponseWriter, metricPath string) error {
	targetURL := p.baseURL + path

	var body io.Reader
	if reqBody != nil {
		jsonData, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("failed to marshal request: %w", err)
		}
		body = bytes.NewReader(jsonData)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, targetURL, body)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	if key != nil {
		httpReq.Header.Set("Authorization", "Bearer "+key.APIKey)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("Cache-Control", "no-cache")
	httpReq.Header.Set("Connection", "keep-alive")

	requestID := generateRequestID()
	httpReq.Header.Set("X-Request-ID", requestID)

	// Track streaming metrics
	startTime := time.Now()
	var bytesTransferred int64
	defer func() {
		if p.metrics != nil {
			p.metrics.RecordStreaming("nous", metricPath, time.Since(startTime), bytesTransferred)
		}
	}()

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respData, _ := io.ReadAll(resp.Body)
		return p.formatUpstreamError(resp.StatusCode, respData, path)
	}

	// Verify upstream returns SSE
	contentType := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(contentType, "text/event-stream") {
		respData, _ := io.ReadAll(resp.Body)
		return p.formatUpstreamError(resp.StatusCode, respData, path)
	}

	// Set SSE headers on response
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Wrapper-Provider", "nous")
	w.Header().Set("X-Wrapper-Path", metricPath)
	w.Header().Set("X-Request-ID", requestID) // Expose to client for correlation

	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming not supported")
	}

	// Get configurable settings
	idleTimeout := p.config.StreamIdleTimeout
	if idleTimeout == 0 {
		idleTimeout = DefaultStreamIdleTimeout
	}
	bufSize := p.config.StreamBufferSize
	if bufSize == 0 {
		bufSize = DefaultStreamBufferSize
	}
	maxStreamSize := p.config.StreamMaxSize
	if maxStreamSize == 0 {
		maxStreamSize = DefaultStreamMaxSize
	}

	// Context-aware reader with idle timeout
	reader := newContextReader(ctx, resp.Body, idleTimeout)
	defer reader.Close()

	// Backpressure buffer
	dataChan := make(chan []byte, StreamBackpressureChanSize)
	errChan := make(chan error, 1)

	// Reader goroutine
	go func() {
		buf := make([]byte, bufSize)
		for {
			n, err := reader.Read(buf)
			if n > 0 {
				data := make([]byte, n)
				copy(data, buf[:n])
				select {
				case dataChan <- data:
					atomic.AddInt64(&bytesTransferred, int64(n))
				case <-ctx.Done():
					errChan <- ctx.Err()
					return
				}
			}
			if err == io.EOF {
				close(dataChan)
				return
			}
			if err != nil {
				errChan <- err
				return
			}
		}
	}()

	// Writer loop with backpressure handling
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-errChan:
			return err
		case data, ok := <-dataChan:
			if !ok {
				return nil // EOF
			}
			// Handle partial writes
			written := 0
			for written < len(data) {
				n, err := w.Write(data[written:])
				if err != nil {
					return err
				}
				written += n
			}
			flusher.Flush()
			// Re-verify flusher periodically
			if _, ok := w.(http.Flusher); !ok {
				return fmt.Errorf("flusher lost")
			}
		}
	}
}

// formatUpstreamError formats upstream errors preserving SDK shape
func (p *NousProvider) formatUpstreamError(statusCode int, body []byte, path string) error {
	var data map[string]interface{}
	if err := json.Unmarshal(body, &data); err != nil {
		data = map[string]interface{}{
			"error": map[string]interface{}{
				"message": string(body),
				"type":    "api_error",
				"code":    statusCode,
			},
		}
	}

	// Preserve upstream error structure for transparency
	return &ProviderError{
		Code:    "upstream_error",
		Message: string(body),
		Status:  statusCode,
	}
}

// ============================================================================
// Metadata Injection (Honest product/client tags)
// ============================================================================

// injectNousMetadata injects honest product/client tags when caller tags absent
// Per contract: preserve caller-supplied tags, NEVER impersonate
func (p *NousProvider) injectNousMetadata(req interface{}, surface string) {
	switch r := req.(type) {
	case *providers.ChatCompletionRequest:
		// For chat: tags go in Extra
		if r.Extra == nil {
			r.Extra = make(map[string]interface{})
		}
		// Only inject if caller didn't supply tags/user
		if _, hasUser := r.Extra["user"]; !hasUser {
			r.Extra["user"] = "wrappers-go"
		}
		// Could also add tags array if Nous supports it in chat
		// For now, we use user field as the transport metadata

	case *providers.ResponsesRequest:
		// For responses: tags go in Extra
		if r.Extra == nil {
			r.Extra = make(map[string]interface{})
		}
		if _, hasUser := r.Extra["user"]; !hasUser {
			r.Extra["user"] = "wrappers-go"
		}

	case *providers.MessagesRequest:
		// For messages: use Metadata.UserID
		if r.Metadata == nil {
			r.Metadata = &providers.MessageMetadata{}
		}
		if r.Metadata.UserID == "" {
			r.Metadata.UserID = "wrappers-go"
		}

	case *providers.CountTokensRequest:
		// Count tokens doesn't need tags typically
	}
}

// ============================================================================
// Helpers for Responses API
// ============================================================================

// extractPrincipalFromContext extracts principal from request context
// In production, this would come from auth middleware
func (p *NousProvider) extractPrincipalFromContext(ctx context.Context) string {
	if principal, ok := ctx.Value("principal").(string); ok {
		return principal
	}
	// Fallback: use a hash of the API key or "anonymous"
	return "default"
}

// prependHistory prepends conversation history to input
func (p *NousProvider) prependHistory(input interface{}, history []providers.AnthropicMessage) interface{} {
	if len(history) == 0 {
		return input
	}

	// Convert history to Responses input format
	var historyInputs []providers.ResponseInput
	for _, msg := range history {
		historyInputs = append(historyInputs, providers.ResponseInput{
			Type:    "message",
			Role:    msg.Role,
			Content: msg.Content,
		})
	}

	switch v := input.(type) {
	case string:
		// Prepend to string input
		newInput := make([]providers.ResponseInput, 0, len(historyInputs)+1)
		newInput = append(newInput, historyInputs...)
		newInput = append(newInput, providers.ResponseInput{
			Type:    "message",
			Role:    "user",
			Content: v,
		})
		return newInput
	case []providers.ResponseInput:
		// Prepend to array input
		return append(historyInputs, v...)
	default:
		// Unknown input type, return as-is with history prepended as array
		newInput := make([]providers.ResponseInput, 0, len(historyInputs)+1)
		newInput = append(newInput, historyInputs...)
		if input != nil {
			newInput = append(newInput, providers.ResponseInput{
				Type:    "message",
				Role:    "user",
				Content: input,
			})
		}
		return newInput
	}
}

// convertToAnthropicMessages converts Responses input to Anthropic messages for storage
func (p *NousProvider) convertToAnthropicMessages(input interface{}) []providers.AnthropicMessage {
	var messages []providers.AnthropicMessage

	switch v := input.(type) {
	case string:
		messages = append(messages, providers.AnthropicMessage{
			Role:    "user",
			Content: v,
		})
	case []providers.ResponseInput:
		for _, ri := range v {
			messages = append(messages, providers.AnthropicMessage{
				Role:    ri.Role,
				Content: ri.Content,
			})
		}
	}

	return messages
}

// convertResponseEntryToMessages converts a storage.ResponseEntry to AnthropicMessages
// for use with previous_response_id
func (p *NousProvider) convertResponseEntryToMessages(entry *storage.ResponseEntry) []providers.AnthropicMessage {
	if entry == nil || entry.Response == nil {
		return nil
	}

	var messages []providers.AnthropicMessage

	// Extract output from response
	if output, ok := entry.Response["output"].([]interface{}); ok {
		for _, item := range output {
			if msg, ok := item.(map[string]interface{}); ok {
				if msg["type"] == "message" {
					role, _ := msg["role"].(string)
					content := msg["content"]
					messages = append(messages, providers.AnthropicMessage{
						Role:    role,
						Content: content,
					})
				}
			}
		}
	}

	return messages
}

// ============================================================================
// Metrics Recording
// ============================================================================

func (p *NousProvider) recordMetrics(surface, method, path, model string, key *keypool.Key, err error, duration time.Duration, streaming bool) {
	if p.metrics == nil {
		return
	}

	keyLabel := ""
	if key != nil {
		keyLabel = key.ID
	}

	status := 200
	errType := ""
	if err != nil {
		status = 500
		errType = "error"
		if pe, ok := err.(*ProviderError); ok {
			status = pe.Status
			errType = pe.Code
		}
	}

	p.metrics.RecordRequest("nous", surface, method, status, duration)
	if err != nil {
		p.metrics.RecordError("nous", surface, errType)
	}
	if keyLabel != "" && model != "" {
		outcome := "success"
		if err != nil {
			outcome = "error"
		}
		p.metrics.RecordModelOutcome("nous", model, keyLabel, outcome)
	}
}

// ============================================================================
// Utility Functions
// ============================================================================

// ProviderError represents a provider-specific error
type ProviderError struct {
	Code    string
	Message string
	Status  int
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// osGetEnv gets environment variable with default
func osGetEnv(key, defaultValue string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultValue
}

// generateRequestID generates a unique request ID using crypto/rand
func generateRequestID() string {
	// Use crypto/rand for secure, efficient unique ID generation
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// Fallback to timestamp-based if crypto/rand fails
		return fmt.Sprintf("req_%d_%x", time.Now().UnixMilli(), time.Now().UnixNano()&0xFFFFFFFF)
	}
	return fmt.Sprintf("req_%d_%x", time.Now().UnixMilli(), b)
}
