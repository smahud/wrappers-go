package coarena

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/common"
	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/providers"
	"github.com/smahud/wrappers-go/internal/telemetry"
	"go.uber.org/zap"
)

// CoarenaProvider implements the Coarena provider
// NOTE: Coarena scope is unresolved - wrappers.json says production but AGENTS.md doesn't list it
// Implement but mark as NOT RUN for live qualification
const (
	// LiveQualificationStatus indicates the live qualification status for Coarena
	// NOT_RUN: Scope unresolved per AGENTS.md vs wrappers.json conflict
	// wrappers.json lists Coarena as production but AGENTS.md only covers nvidia/nous/openrouter
	LiveQualificationStatus = "NOT_RUN"
	LiveQualificationReason = "Scope unresolved: wrappers.json=production but AGENTS.md production_scope excludes coarena"
)

type CoarenaProvider struct {
	config  *config.ProviderConfig
	keyPool *keypool.Pool
	logger  *zap.Logger
	metrics *telemetry.Metrics
	client  *http.Client
	baseURL string
	// Model capability tracking
	knownModels        map[string]bool
	knownModelsMu      sync.RWMutex
	dynamicAliasTarget string
	// New config fields (hot-reloadable)
	compatibilityLayer       int
	compatibilityProbeTTLSec int
	loadSheddingEnabled      bool
	streamIdleTimeout        time.Duration
	streamBufferSize         int
	streamMaxSize            int64
	concurrencyLimit         int
	streamHeartbeatInterval  time.Duration
}

// NewCoarenaProvider creates a new Coarena provider
func NewCoarenaProvider(cfg *config.ProviderConfig, keyPool *keypool.Pool, logger *zap.Logger, metrics *telemetry.Metrics) (*CoarenaProvider, error) {
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = "https://coarena.ai/api/v1"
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
			DisableCompression:  true,
		},
	}

	p := &CoarenaProvider{
		config:                   cfg,
		keyPool:                  keyPool,
		logger:                   logger.Named("coarena"),
		metrics:                  metrics,
		client:                   client,
		baseURL:                  baseURL,
		knownModels:              make(map[string]bool),
		dynamicAliasTarget:       cfg.DynamicAliasTarget,
		compatibilityLayer:       cfg.CompatibilityLayer,
		compatibilityProbeTTLSec: cfg.CompatibilityProbeTTLSec,
		loadSheddingEnabled:      cfg.LoadSheddingEnabled,
		streamIdleTimeout:        cfg.StreamIdleTimeout,
		streamBufferSize:         cfg.StreamBufferSize,
		streamMaxSize:            cfg.StreamMaxSize,
		concurrencyLimit:         cfg.ConcurrencyLimit,
		streamHeartbeatInterval:  cfg.StreamHeartbeatInterval,
	}

	// Load dynamic alias target
	if p.dynamicAliasTarget != "" {
		p.logger.Info("Dynamic alias target configured", zap.String("target", p.dynamicAliasTarget))
	}

	p.logger.Info("Coarena provider initialized",
		zap.String("base_url", baseURL),
		zap.Int("keys", len(cfg.APIKeys)),
		zap.String("dynamic_alias", p.dynamicAliasTarget),
	)

	return p, nil
}

func (p *CoarenaProvider) Name() string { return "coarena" }

func (p *CoarenaProvider) Capabilities() map[string]interface{} {
	return map[string]interface{}{
		"chat":                      true,
		"responses":                 true,
		"messages":                  true,
		"embeddings":                false,
		"live_qualification":        LiveQualificationStatus,
		"live_qualification_reason": LiveQualificationReason,
	}
}

func (p *CoarenaProvider) UpdateConfig(cfg *config.ProviderConfig) error {
	p.config = cfg
	if cfg.BaseURL != "" {
		p.baseURL = strings.TrimSuffix(cfg.BaseURL, "/") + "/v1"
	}
	p.keyPool.UpdateKeys(cfg.APIKeys)

	// Update new config fields
	p.compatibilityLayer = cfg.CompatibilityLayer
	p.compatibilityProbeTTLSec = cfg.CompatibilityProbeTTLSec
	p.loadSheddingEnabled = cfg.LoadSheddingEnabled
	p.streamIdleTimeout = cfg.StreamIdleTimeout
	p.streamBufferSize = cfg.StreamBufferSize
	p.streamMaxSize = cfg.StreamMaxSize
	p.concurrencyLimit = cfg.ConcurrencyLimit
	p.streamHeartbeatInterval = cfg.StreamHeartbeatInterval

	// Update HTTP client timeout if stream sock read timeout changed
	if cfg.StreamSockReadTimeout > 0 {
		p.client.Timeout = cfg.StreamSockReadTimeout
	}

	return nil
}

// ============================================================
// Chat Completions
// ============================================================

func (p *CoarenaProvider) ChatCompletions(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	var resp providers.ChatCompletionResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/chat/completions", req, &resp)
	return &resp, err
}

func (p *CoarenaProvider) ChatCompletionsStream(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest, w http.ResponseWriter) error {
	return p.doNativeStreamRequest(ctx, key, "POST", "/chat/completions", req, w, "/chat/completions")
}

// ============================================================
// Responses
// ============================================================

func (p *CoarenaProvider) Responses(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest) (*providers.ResponsesResponse, error) {
	var resp providers.ResponsesResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/responses", req, &resp)
	return &resp, err
}

func (p *CoarenaProvider) ResponsesStream(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest, w http.ResponseWriter) error {
	return p.doNativeStreamRequest(ctx, key, "POST", "/responses", req, w, "/responses")
}

func (p *CoarenaProvider) GetResponse(ctx context.Context, key *keypool.Key, responseID string) (*providers.ResponsesResponse, error) {
	var resp providers.ResponsesResponse
	err := p.doRequestWithRetry(ctx, key, "GET", "/responses/"+responseID, nil, &resp)
	return &resp, err
}

func (p *CoarenaProvider) DeleteResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return p.doRequestWithRetry(ctx, key, "DELETE", "/responses/"+responseID, nil, nil)
}

func (p *CoarenaProvider) CancelResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return p.doRequestWithRetry(ctx, key, "POST", "/responses/"+responseID+"/cancel", nil, nil)
}

// ============================================================
// Messages
// ============================================================

func (p *CoarenaProvider) Messages(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest) (*providers.MessagesResponse, error) {
	var resp providers.MessagesResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/messages", req, &resp)
	return &resp, err
}

func (p *CoarenaProvider) MessagesStream(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest, w http.ResponseWriter) error {
	return p.doNativeStreamRequest(ctx, key, "POST", "/messages", req, w, "/messages")
}

func (p *CoarenaProvider) CountTokens(ctx context.Context, key *keypool.Key, req *providers.CountTokensRequest) (*providers.CountTokensResponse, error) {
	var resp providers.CountTokensResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/messages/count_tokens", req, &resp)
	return &resp, err
}

// ============================================================
// Embeddings - MUST return 501
// ============================================================

func (p *CoarenaProvider) Embeddings(ctx context.Context, key *keypool.Key, req *providers.EmbeddingsRequest) (*providers.EmbeddingsResponse, error) {
	return nil, &ProviderError{
		Code:    "not_implemented_error",
		Message: "Embeddings not supported by Coarena. Use wrapper-nvidia or wrapper-openrouter for embeddings.",
		Status:  501,
	}
}

// ============================================================
// Not supported
// ============================================================

func (p *CoarenaProvider) Rerank(ctx context.Context, key *keypool.Key, req *providers.RerankRequest) (*providers.RerankResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *CoarenaProvider) ImagesGenerations(ctx context.Context, key *keypool.Key, req *providers.ImagesGenerationsRequest) (*providers.ImagesGenerationsResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *CoarenaProvider) ImagesEdits(ctx context.Context, key *keypool.Key, req *providers.ImagesEditsRequest) (*providers.ImagesEditsResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *CoarenaProvider) ImagesVariations(ctx context.Context, key *keypool.Key, req *providers.ImagesVariationsRequest) (*providers.ImagesVariationsResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *CoarenaProvider) Ranking(ctx context.Context, key *keypool.Key, req *providers.RankingRequest) (*providers.RankingResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *CoarenaProvider) Engines(ctx context.Context, key *keypool.Key) (*providers.EnginesResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *CoarenaProvider) Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error {
	return fmt.Errorf("not supported")
}

func (p *CoarenaProvider) Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *CoarenaProvider) OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *providers.OpenRouterCreateKeyRequest) (*providers.OpenRouterKeyResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *CoarenaProvider) OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*providers.OpenRouterListKeysResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *CoarenaProvider) OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error {
	return fmt.Errorf("not supported")
}

func (p *CoarenaProvider) MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error {
	return fmt.Errorf("not supported")
}

// ============================================================
// Internal helpers
// ============================================================

func (p *CoarenaProvider) doRequest(ctx context.Context, key *keypool.Key, method, path string, reqBody, respBody interface{}) error {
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

	httpReq.Header.Set("Authorization", "Bearer "+key.APIKey)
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

// doRequestWithRetry executes a request with all-key retry logic.
// Per contract: try all available keys before returning error to client.
func (p *CoarenaProvider) doRequestWithRetry(ctx context.Context, key *keypool.Key, method, path string, reqBody, respBody interface{}) error {
	maxAttempts := p.keyPool.Stats().TotalKeys
	if maxAttempts == 0 {
		maxAttempts = 1
	}

	var lastErr error
	attemptedKeys := make(map[string]bool)
	attemptedKeys[key.APIKey] = true

	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := p.doRequest(ctx, key, method, path, reqBody, respBody)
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
}

func newContextReader(ctx context.Context, reader io.ReadCloser, idleTimeout time.Duration) *contextReader {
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
	return cr.reader.Close()
}

// doNativeStreamRequest performs a native streaming request with raw SSE forwarding
// This matches the Python reference implementation's native streaming path
// Heartbeats are handled at the gateway level, not here
func (p *CoarenaProvider) doNativeStreamRequest(ctx context.Context, key *keypool.Key, method, path string, reqBody interface{}, w http.ResponseWriter, metricPath string) error {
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

	requestID := generateRequestID()
	httpReq.Header.Set("Authorization", "Bearer "+key.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("Cache-Control", "no-cache")
	httpReq.Header.Set("Connection", "keep-alive")
	httpReq.Header.Set("X-Request-ID", requestID)

	// Track streaming metrics
	startTime := time.Now()
	var bytesTransferred int64
	defer func() {
		if p.metrics != nil {
			p.metrics.RecordStreaming("coarena", metricPath, time.Since(startTime), bytesTransferred)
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

	contentType := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(contentType, "text/event-stream") {
		return fmt.Errorf("unexpected upstream content-type: %s", contentType)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Request-ID", requestID)
	w.Header().Set("X-Wrapper-Provider", "coarena")
	w.Header().Set("X-Wrapper-Path", path)
	if model := extractModelFromRequest(reqBody); model != "" {
		w.Header().Set("X-Wrapper-Model", model)
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming not supported")
	}

	// Get configurable settings
	idleTimeout := p.config.StreamIdleTimeout
	if idleTimeout == 0 {
		idleTimeout = 30 * time.Second
	}
	bufSize := p.config.StreamBufferSize
	if bufSize == 0 {
		bufSize = 32 * 1024
	}
	maxStreamSize := p.config.StreamMaxSize
	if maxStreamSize == 0 {
		maxStreamSize = 10 * 1024 * 1024
	}

	// Context-aware reader with idle timeout
	reader := newContextReader(ctx, resp.Body, idleTimeout)
	defer reader.Close()

	// Backpressure buffer
	dataChan := make(chan []byte, 16)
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
				bytesTransferred += int64(n)
			}
			flusher.Flush()
			// Re-verify flusher periodically
			if _, ok := w.(http.Flusher); !ok {
				return fmt.Errorf("flusher lost")
			}
		}
	}
}

// formatUpstreamError formats upstream errors preserving structure
func (p *CoarenaProvider) formatUpstreamError(statusCode int, body []byte, path string) error {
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
	return fmt.Errorf("upstream error %d: %s", statusCode, string(body))
}

// extractModelFromRequest extracts model ID from request body for headers
func extractModelFromRequest(reqBody interface{}) string {
	if reqBody == nil {
		return ""
	}
	data, err := json.Marshal(reqBody)
	if err != nil {
		return ""
	}
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		return ""
	}
	if model, ok := m["model"].(string); ok {
		return model
	}
	return ""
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

// ============================================================
// Model Discovery
// ============================================================

func (p *CoarenaProvider) DiscoverModels(ctx context.Context) ([]ModelInfo, error) {
	var result struct {
		Data []ModelInfo `json:"data"`
	}

	err := p.doRequest(ctx, nil, "GET", "/models", nil, &result)
	if err != nil {
		return nil, err
	}

	// Update known models
	p.updateKnownModels(result.Data)

	return result.Data, nil
}

// GetModelMetadata returns enriched model metadata for a specific model
func (p *CoarenaProvider) GetModelMetadata(ctx context.Context, modelID string) (*ModelMetadata, error) {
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
					Endpoints:    []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/messages/count_tokens"},
				}, nil
			}
		}
	}

	// Check known models (fallback when upstream discovery fails or model not in upstream)
	if p.isKnownModel(modelID) {
		return &ModelMetadata{
			ID:           modelID,
			Object:       "model",
			Created:      time.Now().Unix(),
			OwnedBy:      "coarena",
			Capabilities: []string{"chat", "tools", "reasoning"},
			Streaming:    true,
			Endpoints:    []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/messages/count_tokens"},
		}, nil
	}

	return nil, fmt.Errorf("model not found")
}

// inferCapabilities infers model capabilities from metadata
func (p *CoarenaProvider) inferCapabilities(m ModelInfo) []string {
	// Coarena models support chat, tools, and reasoning by default
	caps := []string{"chat", "tools", "reasoning"}
	return caps
}

// GetCapabilities returns capabilities for all models (for /v1/capabilities endpoint)
func (p *CoarenaProvider) GetCapabilities(ctx context.Context) (map[string]interface{}, error) {
	models, err := p.DiscoverModels(ctx)
	if err != nil {
		// Fall back to known models
		models = p.getKnownModelInfos()
	}

	result := make(map[string]interface{})
	result["object"] = "list"
	result["dynamic_alias_target"] = p.DynamicAliasTarget()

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
				"wrapper_endpoints": []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/messages/count_tokens"},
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
func (p *CoarenaProvider) GetOllamaTags(ctx context.Context) (map[string]interface{}, error) {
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

// IsKnownModel checks if a model is in the known models set
func (p *CoarenaProvider) IsKnownModel(modelID string) bool {
	p.knownModelsMu.RLock()
	defer p.knownModelsMu.RUnlock()
	return p.knownModels[modelID]
}

// DynamicAliasTarget returns the configured dynamic alias target
func (p *CoarenaProvider) DynamicAliasTarget() string {
	return p.dynamicAliasTarget
}

// updateKnownModels updates the known models set from discovery
func (p *CoarenaProvider) updateKnownModels(models []ModelInfo) {
	p.knownModelsMu.Lock()
	defer p.knownModelsMu.Unlock()
	for _, m := range models {
		p.knownModels[m.ID] = true
	}
}

// isKnownModel checks if a model is in known list (thread-safe)
func (p *CoarenaProvider) isKnownModel(modelID string) bool {
	p.knownModelsMu.RLock()
	defer p.knownModelsMu.RUnlock()
	return p.knownModels[modelID]
}

// getKnownModelInfos returns known models as ModelInfo
func (p *CoarenaProvider) getKnownModelInfos() []ModelInfo {
	p.knownModelsMu.RLock()
	defer p.knownModelsMu.RUnlock()
	var result []ModelInfo
	for id := range p.knownModels {
		result = append(result, ModelInfo{
			ID:      id,
			Object:  "model",
			Created: time.Now().Unix(),
			OwnedBy: "coarena",
		})
	}
	return result
}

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

// ProviderError represents a provider-specific error
type ProviderError struct {
	Code    string
	Message string
	Status  int
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}
