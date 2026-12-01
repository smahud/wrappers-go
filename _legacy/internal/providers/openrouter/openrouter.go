package openrouter

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/common"
	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/providers"
	"github.com/smahud/wrappers-go/internal/streaming"
	"github.com/smahud/wrappers-go/internal/telemetry"
	"go.uber.org/zap"
)

// OpenRouterProvider implements the OpenRouter provider
type OpenRouterProvider struct {
	config          *config.ProviderConfig
	keyPool         *keypool.Pool
	logger          *zap.Logger
	metrics         *telemetry.Metrics
	client          *http.Client
	baseURL         string
	managementToken string

	// Model catalog
	catalogMu       sync.RWMutex
	catalogData     map[string]interface{}
	catalogEnvelope map[string]interface{}
	catalogFetched  time.Time
	catalogTTL      time.Duration

	// Context recovery
	contextRecovery *ContextRecoveryState

	// FREE_ONLY mode
	freeOnly bool

	// Heartbeat interval
	heartbeatInterval time.Duration

	// Model state tracking
	modelStateMu sync.RWMutex
	modelState   map[string]*ModelStateInfo

	// New config fields (hot-reloadable)
	compatibilityLayer       int
	compatibilityProbeTTLSec int
	loadSheddingEnabled      bool
	streamIdleTimeout        time.Duration
	streamBufferSize         int
	streamMaxSize            int64
}

// ModelStateInfo tracks model availability per credential
type ModelStateInfo struct {
	State          string
	ReasonCode     string
	ReasonDetail   string
	CheckedAt      time.Time
	CredentialHash string
}

// ContextRecoveryState manages context window recovery
type ContextRecoveryState struct {
	enabled bool
	mu      sync.Mutex
}

// NewOpenRouterProvider creates a new OpenRouter provider
func NewOpenRouterProvider(cfg *config.ProviderConfig, keyPool *keypool.Pool, logger *zap.Logger, metrics *telemetry.Metrics) (*OpenRouterProvider, error) {
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = "https://openrouter.ai/api/v1"
	}

	if !strings.HasSuffix(baseURL, "/v1") && !strings.HasSuffix(baseURL, "/v1/") {
		baseURL = strings.TrimSuffix(baseURL, "/") + "/v1"
	}

	client := &http.Client{
		Timeout: cfg.StreamSockReadTimeout,
		Transport: &http.Transport{
			MaxIdleConns:        200,
			MaxIdleConnsPerHost: 50,
			IdleConnTimeout:     120 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
			DisableCompression:  true,
		},
	}

	heartbeatMs := 5000
	if v := cfg.StreamSockReadTimeout.Milliseconds(); v > 0 {
		heartbeatMs = int(v / 60) // Rough heuristic, can be overridden via env
	}

	freeOnly := cfg.FreeOnly

	p := &OpenRouterProvider{
		config:                   cfg,
		keyPool:                  keyPool,
		logger:                   logger.Named("openrouter"),
		metrics:                  metrics,
		client:                   client,
		baseURL:                  baseURL,
		managementToken:          cfg.ManagementToken,
		catalogData:              make(map[string]interface{}),
		catalogEnvelope:          make(map[string]interface{}),
		catalogTTL:               6 * time.Hour, // 21600 seconds
		contextRecovery:          &ContextRecoveryState{enabled: true},
		freeOnly:                 freeOnly,
		heartbeatInterval:        time.Duration(heartbeatMs) * time.Millisecond,
		modelState:               make(map[string]*ModelStateInfo),
		compatibilityLayer:       cfg.CompatibilityLayer,
		compatibilityProbeTTLSec: cfg.CompatibilityProbeTTLSec,
		loadSheddingEnabled:      cfg.LoadSheddingEnabled,
		streamIdleTimeout:        cfg.StreamIdleTimeout,
		streamBufferSize:         cfg.StreamBufferSize,
		streamMaxSize:            cfg.StreamMaxSize,
	}

	// Try to load cached catalog envelope
	if data, err := loadCatalogEnvelope(); err == nil {
		p.catalogEnvelope = data
	}

	return p, nil
}

func (p *OpenRouterProvider) Name() string { return "openrouter" }

func (p *OpenRouterProvider) Capabilities() map[string]interface{} {
	return map[string]interface{}{
		"chat":              true,
		"responses":         true,
		"messages":          true,
		"embeddings":        true,
		"images":            true,
		"catalog":           true,
		"key_management":    true,
		"mcp":               true,
		"model_discovery":   true,
		"streaming":         true,
		"function_calling":  true,
		"reasoning":         true,
		"structured_output": true,
	}
}

func (p *OpenRouterProvider) UpdateConfig(cfg *config.ProviderConfig) error {
	p.config = cfg
	if cfg.BaseURL != "" {
		p.baseURL = strings.TrimSuffix(cfg.BaseURL, "/") + "/v1"
	}
	p.keyPool.UpdateKeys(cfg.APIKeys)
	if cfg.ManagementToken != "" {
		p.managementToken = cfg.ManagementToken
	}
	p.freeOnly = cfg.FreeOnly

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

// ============================================================
// Chat Completions (native Chat→Chat)
// ============================================================

func (p *OpenRouterProvider) ChatCompletions(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	// Check FREE_ONLY constraint
	if blocked := p.checkFreeOnly(req.Model); blocked != nil {
		return nil, blocked
	}

	var resp providers.ChatCompletionResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/chat/completions", req, &resp, false)
	return &resp, err
}

func (p *OpenRouterProvider) ChatCompletionsStream(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest, w http.ResponseWriter) error {
	if blocked := p.checkFreeOnly(req.Model); blocked != nil {
		return blocked
	}
	return p.doStreamRequestWithRetry(ctx, key, "POST", "/chat/completions", req, w, false)
}

// ============================================================
// Responses (native Responses→Responses)
// ============================================================

func (p *OpenRouterProvider) Responses(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest) (*providers.ResponsesResponse, error) {
	if blocked := p.checkFreeOnly(req.Model); blocked != nil {
		return nil, blocked
	}
	// Check if model is qualified for Responses API
	if p.isUnqualifiedForResponses(req.Model) {
		return nil, &ProviderError{
			Code:    "model_not_qualified",
			Message: fmt.Sprintf("Model %s is not qualified for Responses API", req.Model),
			Status:  400,
		}
	}

	var resp providers.ResponsesResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/responses", req, &resp, true)
	return &resp, err
}

func (p *OpenRouterProvider) ResponsesStream(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest, w http.ResponseWriter) error {
	if blocked := p.checkFreeOnly(req.Model); blocked != nil {
		return blocked
	}
	// Check if model is qualified for Responses API
	if p.isUnqualifiedForResponses(req.Model) {
		return &ProviderError{
			Code:    "model_not_qualified",
			Message: fmt.Sprintf("Model %s is not qualified for Responses API", req.Model),
			Status:  400,
		}
	}
	return p.doStreamRequestWithRetry(ctx, key, "POST", "/responses", req, w, true)
}

func (p *OpenRouterProvider) GetResponse(ctx context.Context, key *keypool.Key, responseID string) (*providers.ResponsesResponse, error) {
	var resp providers.ResponsesResponse
	err := p.doRequestWithRetry(ctx, key, "GET", "/responses/"+responseID, nil, &resp, false)
	return &resp, err
}

func (p *OpenRouterProvider) DeleteResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return p.doRequestWithRetry(ctx, key, "DELETE", "/responses/"+responseID, nil, nil, false)
}

func (p *OpenRouterProvider) CancelResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return p.doRequestWithRetry(ctx, key, "POST", "/responses/"+responseID+"/cancel", nil, nil, false)
}

// ============================================================
// Messages (native Messages→Messages with token counting)
// ============================================================

func (p *OpenRouterProvider) Messages(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest) (*providers.MessagesResponse, error) {
	if blocked := p.checkFreeOnly(req.Model); blocked != nil {
		return nil, blocked
	}

	var resp providers.MessagesResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/messages", req, &resp, false)
	return &resp, err
}

func (p *OpenRouterProvider) MessagesStream(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest, w http.ResponseWriter) error {
	if blocked := p.checkFreeOnly(req.Model); blocked != nil {
		return blocked
	}
	return p.doStreamRequestWithRetry(ctx, key, "POST", "/messages", req, w, false)
}

func (p *OpenRouterProvider) CountTokens(ctx context.Context, key *keypool.Key, req *providers.CountTokensRequest) (*providers.CountTokensResponse, error) {
	var resp providers.CountTokensResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/messages/count_tokens", req, &resp, false)
	return &resp, err
}

// ============================================================
// Embeddings (native proxy)
// ============================================================

func (p *OpenRouterProvider) Embeddings(ctx context.Context, key *keypool.Key, req *providers.EmbeddingsRequest) (*providers.EmbeddingsResponse, error) {
	if blocked := p.checkFreeOnly(req.Model); blocked != nil {
		return nil, blocked
	}

	var resp providers.EmbeddingsResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/embeddings", req, &resp, false)
	return &resp, err
}

// ============================================================
// Images (generations, edits, variations)
// ============================================================

func (p *OpenRouterProvider) ImagesGenerations(ctx context.Context, key *keypool.Key, req *providers.ImagesGenerationsRequest) (*providers.ImagesGenerationsResponse, error) {
	if blocked := p.checkFreeOnly(req.Model); blocked != nil {
		return nil, blocked
	}

	var resp providers.ImagesGenerationsResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/images/generations", req, &resp, false)
	return &resp, err
}

func (p *OpenRouterProvider) ImagesEdits(ctx context.Context, key *keypool.Key, req *providers.ImagesEditsRequest) (*providers.ImagesEditsResponse, error) {
	if blocked := p.checkFreeOnly(req.Model); blocked != nil {
		return nil, blocked
	}

	var resp providers.ImagesEditsResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/images/edits", req, &resp, false)
	return &resp, err
}

func (p *OpenRouterProvider) ImagesVariations(ctx context.Context, key *keypool.Key, req *providers.ImagesVariationsRequest) (*providers.ImagesVariationsResponse, error) {
	if blocked := p.checkFreeOnly(req.Model); blocked != nil {
		return nil, blocked
	}

	var resp providers.ImagesVariationsResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/images/variations", req, &resp, false)
	return &resp, err
}

// ============================================================
// Not supported for OpenRouter
// ============================================================

func (p *OpenRouterProvider) Rerank(ctx context.Context, key *keypool.Key, req *providers.RerankRequest) (*providers.RerankResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *OpenRouterProvider) Ranking(ctx context.Context, key *keypool.Key, req *providers.RankingRequest) (*providers.RankingResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *OpenRouterProvider) Engines(ctx context.Context, key *keypool.Key) (*providers.EnginesResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *OpenRouterProvider) Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error {
	return fmt.Errorf("not supported")
}

// ============================================================
// Catalog (/catalog/*)
// ============================================================

func (p *OpenRouterProvider) Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error) {
	fullPath := "/catalog/" + strings.TrimPrefix(path, "/")
	var resp interface{}
	err := p.doRequest(ctx, key, "GET", fullPath, nil, &resp)
	return resp, err
}

// ============================================================
// OpenRouter Key Management (/openrouter/keys/*)
// ============================================================

func (p *OpenRouterProvider) OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *providers.OpenRouterCreateKeyRequest) (*providers.OpenRouterKeyResponse, error) {
	var resp providers.OpenRouterKeyResponse
	err := p.doManagementRequest(ctx, "POST", "/keys", req, &resp)
	return &resp, err
}

func (p *OpenRouterProvider) OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*providers.OpenRouterListKeysResponse, error) {
	var resp providers.OpenRouterListKeysResponse
	err := p.doManagementRequest(ctx, "GET", "/keys", nil, &resp)
	return &resp, err
}

func (p *OpenRouterProvider) OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error {
	return p.doManagementRequest(ctx, "DELETE", "/keys/"+keyID, nil, nil)
}

func (p *OpenRouterProvider) OpenRouterUpdateKey(ctx context.Context, key *keypool.Key, keyID string, req *providers.OpenRouterCreateKeyRequest) (*providers.OpenRouterKeyResponse, error) {
	var resp providers.OpenRouterKeyResponse
	err := p.doManagementRequest(ctx, "PATCH", "/keys/"+keyID, req, &resp)
	return &resp, err
}

func (p *OpenRouterProvider) OpenRouterGetKey(ctx context.Context, key *keypool.Key, keyID string) (*providers.OpenRouterKeyResponse, error) {
	var resp providers.OpenRouterKeyResponse
	err := p.doManagementRequest(ctx, "GET", "/keys/"+keyID, nil, &resp)
	return &resp, err
}

func (p *OpenRouterProvider) OpenRouterRotateKey(ctx context.Context, key *keypool.Key, oldKeyHash, newName string, newLimit *int) (*providers.OpenRouterKeyResponse, error) {
	// Step 1: Create new key
	createReq := &providers.OpenRouterCreateKeyRequest{
		Name:  newName,
		Limit: newLimit,
	}
	newKey, err := p.OpenRouterCreateKey(ctx, key, createReq)
	if err != nil {
		return nil, fmt.Errorf("failed to create new key: %w", err)
	}

	// Return new key info; caller should verify then delete old key
	return newKey, nil
}

func (p *OpenRouterProvider) OpenRouterKeyUsage(ctx context.Context, key *keypool.Key) (interface{}, error) {
	var resp interface{}
	err := p.doManagementRequest(ctx, "GET", "/keys/usage", nil, &resp)
	return resp, err
}

// ============================================================
// MCP (/mcp/*)
// ============================================================

func (p *OpenRouterProvider) MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error {
	fullPath := "/mcp/" + strings.TrimPrefix(path, "/")
	return p.doStreamRequest(ctx, key, "GET", fullPath, nil, w)
}

// ============================================================
// Model Discovery: /v1/models from OpenRouter catalog
// ============================================================

func (p *OpenRouterProvider) DiscoverModels(ctx context.Context) ([]ModelInfo, error) {
	// Check cache first
	p.catalogMu.RLock()
	if time.Since(p.catalogFetched) < p.catalogTTL && len(p.catalogData) > 0 {
		data := p.catalogData
		p.catalogMu.RUnlock()
		return p.parseModels(data), nil
	}
	p.catalogMu.RUnlock()

	// Fetch fresh catalog
	return p.refreshModels(ctx)
}

func (p *OpenRouterProvider) refreshModels(ctx context.Context) ([]ModelInfo, error) {
	p.catalogMu.Lock()
	defer p.catalogMu.Unlock()

	// Double-check after acquiring lock
	if time.Since(p.catalogFetched) < p.catalogTTL && len(p.catalogData) > 0 {
		return p.parseModels(p.catalogData), nil
	}

	// Use a key from pool for authenticated request
	key, release, err := p.keyPool.Acquire(ctx)
	if err != nil {
		// If no keys, return cached data if available
		if len(p.catalogData) > 0 {
			return p.parseModels(p.catalogData), nil
		}
		return nil, fmt.Errorf("no available keys for model discovery: %w", err)
	}
	defer release(nil)

	var result struct {
		Data       []ModelInfo       `json:"data"`
		Links      map[string]string `json:"links,omitempty"`
		TotalCount int               `json:"total_count,omitempty"`
	}

	fullURL := p.baseURL + "/models"
	httpReq, err := http.NewRequestWithContext(ctx, "GET", fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	httpReq.Header.Set("Authorization", "Bearer "+key.APIKey)
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("HTTP-Referer", "https://wrappers-go")
	httpReq.Header.Set("X-Title", "wrappers-go")

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respData, _ := io.ReadAll(resp.Body)
		return nil, &ProviderError{
			Code:    "upstream_error",
			Message: string(respData),
			Status:  resp.StatusCode,
		}
	}

	respData, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if err := json.Unmarshal(respData, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal response: %w", err)
	}

	// Update catalog cache
	p.catalogData = map[string]interface{}{
		"data": result.Data,
	}
	if result.Links != nil {
		p.catalogEnvelope["links"] = result.Links
	}
	if result.TotalCount > 0 {
		p.catalogEnvelope["total_count"] = result.TotalCount
	}
	p.catalogFetched = time.Now()

	// Persist envelope
	if err := saveCatalogEnvelope(p.catalogEnvelope); err != nil {
		p.logger.Warn("failed to persist catalog envelope", zap.Error(err))
	}

	return result.Data, nil
}

func (p *OpenRouterProvider) parseModels(data map[string]interface{}) []ModelInfo {
	models := []ModelInfo{}
	if dataList, ok := data["data"].([]interface{}); ok {
		for _, item := range dataList {
			if m, ok := item.(map[string]interface{}); ok {
				model := ModelInfo{
					ID:      getString(m, "id"),
					Object:  getString(m, "object"),
					Created: getInt64(m, "created"),
					OwnedBy: getString(m, "owned_by"),
				}
				if meta, ok := m["metadata"].(map[string]interface{}); ok {
					model.Metadata = meta
				}
				models = append(models, model)
			}
		}
	}
	return models
}

func (p *OpenRouterProvider) GetModelMetadata(ctx context.Context, modelID string) (*ModelInfo, error) {
	models, err := p.DiscoverModels(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range models {
		if m.ID == modelID {
			return &m, nil
		}
	}
	return nil, fmt.Errorf("model not found: %s", modelID)
}

func (p *OpenRouterProvider) IsFreeModel(modelID string) bool {
	return isFreeModel(modelID)
}

func isFreeModel(modelID string) bool {
	if modelID == "" {
		return false
	}
	mid := strings.ToLower(strings.TrimSpace(modelID))
	return strings.HasSuffix(mid, ":free") || strings.HasSuffix(mid, "-free")
}

// ============================================================
// Internal helpers
// ============================================================

// checkFreeOnly returns error if FREE_ONLY mode is enabled and model is not free
func (p *OpenRouterProvider) checkFreeOnly(model string) error {
	if !p.freeOnly || model == "" {
		return nil
	}
	if !isFreeModel(model) {
		return &ProviderError{
			Code:    "free_only_violation",
			Message: fmt.Sprintf("FREE_ONLY mode: model '%s' is not a free model. Only OpenRouter ids ending in :free or -free are allowed.", model),
			Status:  400,
		}
	}
	return nil
}

// isUnqualifiedForResponses checks if a model is not qualified for Responses API
func (p *OpenRouterProvider) isUnqualifiedForResponses(model string) bool {
	if model == "" {
		return false
	}
	lower := strings.ToLower(model)
	unqualified := map[string]bool{
		"gpt-oss-20b":         true,
		"openai/gpt-oss-20b":  true,
		"gpt-oss-120b":        true,
		"openai/gpt-oss-120b": true,
	}
	return unqualified[lower]
}

// doRequestWithRetry executes a request with automatic key retry on retriable errors
func (p *OpenRouterProvider) doRequestWithRetry(ctx context.Context, key *keypool.Key, method, path string, reqBody, respBody interface{}, isResponses bool) error {
	maxAttempts := p.keyPool.Stats().TotalKeys
	if maxAttempts == 0 {
		maxAttempts = 1
	}

	var lastErr error
	var lastStatus int
	var lastData []byte

	attemptedKeys := make(map[string]bool)
	attemptedKeys[key.APIKey] = true

	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := p.doRequest(ctx, key, method, path, reqBody, respBody)
		if err == nil {
			p.recordModelResult(key, method, path, 200, nil)
			return nil
		}

		lastErr = err

		// Check if retriable
		if pe, ok := err.(*ProviderError); ok {
			lastStatus = pe.Status
			lastData = []byte(pe.Message)

			// Check if we should retry with another key
			if p.shouldRetryWithKey(pe.Status, pe.Message, isResponses) {
				// Mark key as failed
				p.markKeyFailure(key, pe.Status)

				// Try to acquire another key
				newKey, _, newErr := p.keyPool.Acquire(ctx)
				if newErr != nil {
					break
				}
				key = newKey
				attemptedKeys[key.APIKey] = true
				continue
			}
		}

		// Non-retriable error
		p.recordModelResult(key, method, path, lastStatus, lastData)
		return err
	}

	// All keys exhausted
	return &ProviderError{
		Code:    "all_keys_exhausted",
		Message: fmt.Sprintf("All %d keys exhausted or rate-limited: %v", maxAttempts, lastErr),
		Status:  429,
	}
}

// doStreamRequestWithRetry executes a streaming request with retry
func (p *OpenRouterProvider) doStreamRequestWithRetry(ctx context.Context, key *keypool.Key, method, path string, reqBody interface{}, w http.ResponseWriter, isResponses bool) error {
	maxAttempts := p.keyPool.Stats().TotalKeys
	if maxAttempts == 0 {
		maxAttempts = 1
	}

	attemptedKeys := make(map[string]bool)
	attemptedKeys[key.APIKey] = true

	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := p.doStreamRequest(ctx, key, method, path, reqBody, w)
		if err == nil {
			p.recordModelResult(key, method, path, 200, nil)
			return nil
		}

		// Check if retriable
		if pe, ok := err.(*ProviderError); ok {
			if p.shouldRetryWithKey(pe.Status, pe.Message, isResponses) {
				p.markKeyFailure(key, pe.Status)

				newKey, _, newErr := p.keyPool.Acquire(ctx)
				if newErr != nil {
					break
				}
				key = newKey
				attemptedKeys[key.APIKey] = true
				continue
			}
		}

		return err
	}

	return &ProviderError{
		Code:    "all_keys_exhausted",
		Message: "All keys exhausted for streaming request",
		Status:  429,
	}
}

// shouldRetryWithKey determines if we should retry with another key
func (p *OpenRouterProvider) shouldRetryWithKey(status int, message string, isResponses bool) bool {
	// Use shared cooldown helper to determine if error is retriable
	// Create a synthetic error for the shared helper
	err := &ProviderError{Code: "", Message: message, Status: status}
	return common.ShouldCooldownKey(err)
}

func (p *OpenRouterProvider) markKeyFailure(key *keypool.Key, status int) {
	// The keypool handles this internally via release function with error
	// We just need to ensure the error is passed to release
}

func (p *OpenRouterProvider) recordModelResult(key *keypool.Key, method, path string, status int, data []byte) {
	if p.metrics == nil {
		return
	}

	credentialHash := hashKey(key.APIKey)
	outcome := "success"
	if status >= 400 {
		outcome = "error"
	}

	// Extract model from path or use generic
	model := "unknown"
	if strings.Contains(path, "chat/completions") {
		model = "chat"
	} else if strings.Contains(path, "responses") {
		model = "responses"
	} else if strings.Contains(path, "messages") {
		model = "messages"
	} else if strings.Contains(path, "embeddings") {
		model = "embeddings"
	} else if strings.Contains(path, "images") {
		model = "images"
	}

	p.metrics.RecordModelOutcome("openrouter", model, credentialHash, outcome)
}

// doRequest executes a single HTTP request
func (p *OpenRouterProvider) doRequest(ctx context.Context, key *keypool.Key, method, path string, reqBody, respBody interface{}) error {
	fullURL := p.baseURL + path

	var body io.Reader
	if reqBody != nil {
		jsonData, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("failed to marshal request: %w", err)
		}
		body = bytes.NewReader(jsonData)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers
	p.setRequestHeaders(httpReq, key.APIKey, false)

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
		return &ProviderError{
			Code:    "upstream_error",
			Message: string(respData),
			Status:  resp.StatusCode,
		}
	}

	if respBody != nil {
		if err := json.Unmarshal(respData, respBody); err != nil {
			return fmt.Errorf("failed to unmarshal response: %w", err)
		}
	}

	return nil
}

// doStreamRequest executes a streaming HTTP request with SSE parsing
func (p *OpenRouterProvider) doStreamRequest(ctx context.Context, key *keypool.Key, method, path string, reqBody interface{}, w http.ResponseWriter) error {
	fullURL := p.baseURL + path

	var body io.Reader
	if reqBody != nil {
		jsonData, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("failed to marshal request: %w", err)
		}
		body = bytes.NewReader(jsonData)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers for streaming
	p.setRequestHeaders(httpReq, key.APIKey, true)

	// Check if ResponseWriter supports flushing BEFORE setting headers
	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming not supported")
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respData, _ := io.ReadAll(resp.Body)
		return &ProviderError{
			Code:    "upstream_error",
			Message: string(respData),
			Status:  resp.StatusCode,
		}
	}

	// Verify upstream returns SSE
	contentType := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(contentType, "text/event-stream") {
		respData, _ := io.ReadAll(resp.Body)
		return &ProviderError{
			Code:    "invalid_content_type",
			Message: fmt.Sprintf("expected text/event-stream, got %s: %s", contentType, string(respData)),
			Status:  502,
		}
	}

	// Set SSE headers on response (only after successful upstream response)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	// Stream with SSE parsing and context cancellation
	return p.streamSSEWithContext(ctx, resp.Body, w, flusher)
}

// setRequestHeaders sets common headers for OpenRouter requests
func (p *OpenRouterProvider) setRequestHeaders(req *http.Request, apiKey string, isStream bool) {
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	if isStream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("HTTP-Referer", "https://wrappers-go")
	req.Header.Set("X-Title", "wrappers-go")

	// Forward relevant headers from original request if available
	// (In a real implementation, these would come from the gateway context)
}

// streamSSEWithContext streams response with SSE parsing and context cancellation
func (p *OpenRouterProvider) streamSSEWithContext(ctx context.Context, src io.Reader, w http.ResponseWriter, flusher http.Flusher) error {
	// Track streaming metrics
	startTime := time.Now()
	var bytesTransferred int64
	defer func() {
		if p.metrics != nil {
			p.metrics.RecordStreaming("openrouter", "stream", time.Since(startTime), bytesTransferred)
		}
	}()

	// Configure parser for SSE streaming with heartbeats
	parserConfig := &streaming.ParserConfig{
		MaxFrameSize:      1024 * 1024,      // 1MB
		MaxBufferSize:     10 * 1024 * 1024, // 10MB
		IdleTimeout:       30 * time.Second,
		HeartbeatInterval: p.heartbeatInterval,
		Logger:            p.logger.Named("sse_stream"),
		EnableHeartbeats:  true,
		NativeMode:        false,
	}

	parser := streaming.NewSSEParser(parserConfig)

	// Context-aware reader
	reader := newContextReader(ctx, src, 30*time.Second)
	defer reader.Close()

	buf := make([]byte, 32*1024)
	heartbeatTicker := time.NewTicker(p.heartbeatInterval)
	defer heartbeatTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			p.logger.Debug("Stream cancelled by client context",
				zap.String("provider", "openrouter"))
			return ctx.Err()

		case <-heartbeatTicker.C:
			// Emit heartbeat as SSE comment
			heartbeatBytes := []byte(": heartbeat\n\n")
			if _, err := w.Write(heartbeatBytes); err != nil {
				return err
			}
			bytesTransferred += int64(len(heartbeatBytes))
			flusher.Flush()

		default:
			// Read from upstream
			n, err := reader.Read(buf)
			if n > 0 {
				if _, werr := parser.Write(buf[:n]); werr != nil {
					p.logger.Error("Parser write error", zap.Error(werr))
					return werr
				}

				// Process parsed frames
				for frame := range parser.Frames() {
					if frame.IsDone {
						// Forward [DONE] as-is
						doneBytes := []byte("data: [DONE]\n\n")
						if _, err := w.Write(doneBytes); err != nil {
							return err
						}
						bytesTransferred += int64(len(doneBytes))
						flusher.Flush()
						parser.Close()
						return nil
					}

					// Check for mid-stream error in data payload
					if frame.Data != "" {
						var data map[string]interface{}
						if json.Unmarshal([]byte(frame.Data), &data) == nil {
							if errObj, ok := data["error"]; ok {
								return &ProviderError{
									Code:    "upstream_stream_error",
									Message: fmt.Sprintf("%v", errObj),
									Status:  502,
								}
							}
						}

						// Re-emit frame as SSE
						eventBuf := &bytes.Buffer{}
						if frame.ID != "" {
							fmt.Fprintf(eventBuf, "id: %s\n", frame.ID)
						}
						if frame.Event != "" {
							fmt.Fprintf(eventBuf, "event: %s\n", frame.Event)
						}
						if frame.Retry > 0 {
							fmt.Fprintf(eventBuf, "retry: %d\n", frame.Retry)
						}
						for _, line := range strings.Split(frame.Data, "\n") {
							fmt.Fprintf(eventBuf, "data: %s\n", line)
						}
						eventBuf.WriteString("\n")

						eventBytes := eventBuf.Bytes()
						if _, err := w.Write(eventBytes); err != nil {
							return err
						}
						bytesTransferred += int64(len(eventBytes))
						flusher.Flush()
					}
				}
			}

			if err == io.EOF {
				parser.Close()
				return nil
			}
			if err != nil {
				// Check if it's a timeout - if so, continue rather than error
				if netErr, ok := err.(interface{ Timeout() bool }); ok && netErr.Timeout() {
					continue
				}
				p.logger.Error("Upstream read error",
					zap.String("provider", "openrouter"),
					zap.Error(err))
				return err
			}
		}
	}
}

// doManagementRequest executes a management API request
func (p *OpenRouterProvider) doManagementRequest(ctx context.Context, method, path string, reqBody, respBody interface{}) error {
	if p.managementToken == "" {
		return &ProviderError{
			Code:    "unauthorized",
			Message: "Management token not configured (OPENROUTER_MANAGEMENT_TOKEN required)",
			Status:  401,
		}
	}

	fullURL := "https://openrouter.ai/api/v1" + path

	var body io.Reader
	if reqBody != nil {
		jsonData, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("failed to marshal request: %w", err)
		}
		body = bytes.NewReader(jsonData)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	httpReq.Header.Set("Authorization", "Bearer "+p.managementToken)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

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
		return &ProviderError{
			Code:    "upstream_error",
			Message: string(respData),
			Status:  resp.StatusCode,
		}
	}

	if respBody != nil {
		if err := json.Unmarshal(respData, respBody); err != nil {
			return fmt.Errorf("failed to unmarshal response: %w", err)
		}
	}

	return nil
}

// ============================================================
// Model State Tracking
// ============================================================

func (p *OpenRouterProvider) RecordModelState(modelID, credentialHash, state, reasonCode, reasonDetail string) {
	p.modelStateMu.Lock()
	defer p.modelStateMu.Unlock()

	p.modelState[modelID+"|"+credentialHash] = &ModelStateInfo{
		State:          state,
		ReasonCode:     reasonCode,
		ReasonDetail:   reasonDetail,
		CheckedAt:      time.Now(),
		CredentialHash: credentialHash,
	}
}

func (p *OpenRouterProvider) GetModelState(modelID, credentialHash string) (*ModelStateInfo, bool) {
	p.modelStateMu.RLock()
	defer p.modelStateMu.RUnlock()

	key := modelID + "|" + credentialHash
	info, ok := p.modelState[key]
	return info, ok
}

func (p *OpenRouterProvider) GetAllModelStates() map[string]*ModelStateInfo {
	p.modelStateMu.RLock()
	defer p.modelStateMu.RUnlock()

	result := make(map[string]*ModelStateInfo, len(p.modelState))
	for k, v := range p.modelState {
		result[k] = v
	}
	return result
}

// ============================================================
// Context Recovery
// ============================================================

func (crs *ContextRecoveryState) Enabled() bool {
	crs.mu.Lock()
	defer crs.mu.Unlock()
	return crs.enabled
}

func (crs *ContextRecoveryState) SetEnabled(enabled bool) {
	crs.mu.Lock()
	defer crs.mu.Unlock()
	crs.enabled = enabled
}

func (p *OpenRouterProvider) ContextRecovery() *ContextRecoveryState {
	return p.contextRecovery
}

// ============================================================
// Catalog Persistence
// ============================================================

const catalogEnvelopeFile = "/tmp/wrappers-go-openrouter-catalog-envelope.json"

func saveCatalogEnvelope(envelope map[string]interface{}) error {
	data, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	return os.WriteFile(catalogEnvelopeFile, data, 0644)
}

func loadCatalogEnvelope() (map[string]interface{}, error) {
	data, err := os.ReadFile(catalogEnvelopeFile)
	if err != nil {
		return nil, err
	}
	var envelope map[string]interface{}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}
	return envelope, nil
}

// ============================================================
// ModelInfo and ProviderError
// ============================================================

type ModelInfo struct {
	ID       string                 `json:"id"`
	Object   string                 `json:"object"`
	Created  int64                  `json:"created"`
	OwnedBy  string                 `json:"owned_by"`
	Metadata map[string]interface{} `json:"metadata,omitempty"`
}

type ProviderError struct {
	Code    string
	Message string
	Status  int
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// ============================================================
// Helper functions
// ============================================================

func getString(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func getInt64(m map[string]interface{}, key string) int64 {
	if v, ok := m[key]; ok {
		switch val := v.(type) {
		case float64:
			return int64(val)
		case int64:
			return val
		case int:
			return int64(val)
		case json.Number:
			if i, err := val.Int64(); err == nil {
				return i
			}
		}
	}
	return 0
}

func hashKey(key string) string {
	if len(key) <= 8 {
		return "****"
	}
	hash := hmac.New(sha256.New, []byte("wrappers-go-key-hash"))
	hash.Write([]byte(key))
	fullHash := hex.EncodeToString(hash.Sum(nil))
	return fmt.Sprintf("%s...%s (%s)", key[:4], key[len(key)-4:], fullHash[:8])
}

// contextReader wraps an io.Reader with context awareness and idle timeout
type contextReader struct {
	reader      io.Reader
	ctx         context.Context
	idleTimeout time.Duration
}

func newContextReader(ctx context.Context, reader io.Reader, idleTimeout time.Duration) *contextReader {
	return &contextReader{
		reader:      reader,
		ctx:         ctx,
		idleTimeout: idleTimeout,
	}
}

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
		return result.n, result.err
	}
}

func (cr *contextReader) Close() error {
	if closer, ok := cr.reader.(io.Closer); ok {
		return closer.Close()
	}
	return nil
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
