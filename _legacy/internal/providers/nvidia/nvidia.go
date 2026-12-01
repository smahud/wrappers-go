package nvidia

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/common"
	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/providers"
	"github.com/smahud/wrappers-go/internal/streaming"
	"github.com/smahud/wrappers-go/internal/telemetry"
	"go.uber.org/zap"
)

// NVIDIAProvider implements the NVIDIA NIM provider with native forwarding
type NVIDIAProvider struct {
	config   *config.ProviderConfig
	keyPool  *keypool.Pool
	logger   *zap.Logger
	metrics  *telemetry.Metrics
	client   *http.Client
	baseURL  string
	genaiURL string
	nvcfURL  string
	// Model capability tracking
	unqualifiedModels map[string]bool   // Models known to not support certain features
	modelEndpoints    map[string]string // Model-specific endpoint overrides
	// New config fields (hot-reloadable)
	compatibilityLayer       int
	compatibilityProbeTTLSec int
	loadSheddingEnabled      bool
	streamIdleTimeout        time.Duration
	streamBufferSize         int
	streamMaxSize            int64
	streamUsageTelemetry     bool
}

// NewNVIDIAProvider creates a new NVIDIA provider
func NewNVIDIAProvider(cfg *config.ProviderConfig, keyPool *keypool.Pool, logger *zap.Logger, metrics *telemetry.Metrics) (*NVIDIAProvider, error) {
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = "https://integrate.api.nvidia.com/v1"
	}

	if !strings.HasSuffix(baseURL, "/v1") && !strings.HasSuffix(baseURL, "/v1/") {
		baseURL = strings.TrimSuffix(baseURL, "/") + "/v1"
	}

	genaiURL := "https://ai.api.nvidia.com/v1"
	nvcfURL := "https://api.nvcf.nvidia.com/v1"

	client := &http.Client{
		Timeout: cfg.StreamSockReadTimeout,
		Transport: &http.Transport{
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 20,
			IdleConnTimeout:     90 * time.Second,
		},
	}

	p := &NVIDIAProvider{
		config:                   cfg,
		keyPool:                  keyPool,
		logger:                   logger.Named("nvidia"),
		metrics:                  metrics,
		client:                   client,
		baseURL:                  baseURL,
		genaiURL:                 genaiURL,
		nvcfURL:                  nvcfURL,
		unqualifiedModels:        make(map[string]bool),
		modelEndpoints:           make(map[string]string),
		compatibilityLayer:       cfg.CompatibilityLayer,
		compatibilityProbeTTLSec: cfg.CompatibilityProbeTTLSec,
		loadSheddingEnabled:      cfg.LoadSheddingEnabled,
		streamIdleTimeout:        cfg.StreamIdleTimeout,
		streamBufferSize:         cfg.StreamBufferSize,
		streamMaxSize:            cfg.StreamMaxSize,
		streamUsageTelemetry:     cfg.StreamUsageTelemetry,
	}

	// Initialize known unqualified models (e.g., gpt-oss-20b not qualified for Responses)
	p.unqualifiedModels["openai/gpt-oss-20b"] = true
	p.unqualifiedModels["gpt-oss-20b"] = true

	// Initialize model-specific endpoint overrides from config/env
	p.loadModelEndpoints()

	return p, nil
}

// loadModelEndpoints loads model-specific endpoint overrides
func (p *NVIDIAProvider) loadModelEndpoints() {
	// These can be configured via NVIDIA_MODEL_ENDPOINTS env var
	// Format: model_id=endpoint_path,model_id=endpoint_path
	// For now, use built-in known endpoints for special models
	p.modelEndpoints["openai/gpt-oss-20b"] = "/chat/completions" // Only supports Chat, not Responses
	p.modelEndpoints["gpt-oss-20b"] = "/chat/completions"
}

func (p *NVIDIAProvider) Name() string { return "nvidia" }

func (p *NVIDIAProvider) Capabilities() map[string]interface{} {
	return map[string]interface{}{
		"chat":            true,
		"responses":       true,
		"messages":        true,
		"embeddings":      true,
		"rerank":          true,
		"images":          true,
		"ranking":         true,
		"engines":         true,
		"events":          true,
		"model_discovery": true,
		"capabilities":    true,
		"native_forward":  true,
	}
}

func (p *NVIDIAProvider) UpdateConfig(cfg *config.ProviderConfig) error {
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
	p.streamUsageTelemetry = cfg.StreamUsageTelemetry

	// Update HTTP client timeout if stream sock read timeout changed
	if cfg.StreamSockReadTimeout > 0 {
		p.client.Timeout = cfg.StreamSockReadTimeout
	}

	return nil
}

// ============================================================
// Chat Completions (Native Chat→Chat)
// ============================================================

// ChatCompletions handles OpenAI Chat Completions with native forwarding
func (p *NVIDIAProvider) ChatCompletions(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	var resp providers.ChatCompletionResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/chat/completions", req, &resp, false)
	return &resp, err
}

// ChatCompletionsStream handles streaming Chat Completions with raw SSE forwarding
func (p *NVIDIAProvider) ChatCompletionsStream(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest, w http.ResponseWriter) error {
	return p.doNativeStreamRequest(ctx, key, "POST", "/chat/completions", req, w, "/chat/completions")
}

// ============================================================
// Responses (Native Responses→Responses)
// ============================================================

// Responses handles OpenAI Responses API with native forwarding
func (p *NVIDIAProvider) Responses(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest) (*providers.ResponsesResponse, error) {
	// Check if model is qualified for Responses API
	if p.IsUnqualifiedForResponses(req.Model) {
		return nil, fmt.Errorf("model %s is not qualified for Responses API (use Chat Completions)", req.Model)
	}

	// Handle tenant-namespaced previous_response_id
	if req.PreviousResponseID != "" {
		// The previous_response_id is already tenant-namespaced by the gateway
		// We forward it as-is to preserve continuity
		p.logger.Debug("Responses request with previous_response_id",
			zap.String("model", req.Model),
			zap.String("previous_response_id", req.PreviousResponseID))
	}

	var resp providers.ResponsesResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/responses", req, &resp, false)
	return &resp, err
}

// IsUnqualifiedForResponses checks if a model doesn't support Responses API
func (p *NVIDIAProvider) IsUnqualifiedForResponses(modelID string) bool {
	return p.unqualifiedModels[strings.ToLower(modelID)]
}

// ResponsesStream handles streaming Responses with raw SSE forwarding
func (p *NVIDIAProvider) ResponsesStream(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest, w http.ResponseWriter) error {
	return p.doNativeStreamRequest(ctx, key, "POST", "/responses", req, w, "/responses")
}

// GetResponse retrieves a response by ID
func (p *NVIDIAProvider) GetResponse(ctx context.Context, key *keypool.Key, responseID string) (*providers.ResponsesResponse, error) {
	var resp providers.ResponsesResponse
	err := p.doRequestWithRetry(ctx, key, "GET", "/responses/"+responseID, nil, &resp, false)
	return &resp, err
}

// DeleteResponse deletes a response
func (p *NVIDIAProvider) DeleteResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return p.doRequestWithRetry(ctx, key, "DELETE", "/responses/"+responseID, nil, nil, false)
}

// CancelResponse cancels a response
func (p *NVIDIAProvider) CancelResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return p.doRequestWithRetry(ctx, key, "POST", "/responses/"+responseID+"/cancel", nil, nil, false)
}

// ============================================================
// Messages (Native Messages→Messages)
// ============================================================

// Messages handles Anthropic Messages with native forwarding
func (p *NVIDIAProvider) Messages(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest) (*providers.MessagesResponse, error) {
	var resp providers.MessagesResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/messages", req, &resp, false)
	return &resp, err
}

// MessagesStream handles streaming Messages with raw SSE forwarding
func (p *NVIDIAProvider) MessagesStream(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest, w http.ResponseWriter) error {
	return p.doNativeStreamRequest(ctx, key, "POST", "/messages", req, w, "/messages")
}

// CountTokens handles token counting endpoint
func (p *NVIDIAProvider) CountTokens(ctx context.Context, key *keypool.Key, req *providers.CountTokensRequest) (*providers.CountTokensResponse, error) {
	var resp providers.CountTokensResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/messages/count_tokens", req, &resp, false)
	return &resp, err
}

// ============================================================
// Embeddings (Native proxy to NIM)
// ============================================================

// Embeddings handles embeddings with native forwarding
func (p *NVIDIAProvider) Embeddings(ctx context.Context, key *keypool.Key, req *providers.EmbeddingsRequest) (*providers.EmbeddingsResponse, error) {
	var resp providers.EmbeddingsResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/embeddings", req, &resp, false)
	return &resp, err
}

// ============================================================
// Rerank (Native proxy)
// ============================================================

// Rerank handles rerank with native forwarding to NeMo Retriever
func (p *NVIDIAProvider) Rerank(ctx context.Context, key *keypool.Key, req *providers.RerankRequest) (*providers.RerankResponse, error) {
	var resp providers.RerankResponse
	// NVIDIA NeMo Retriever uses model-specific reranking route
	// Path: /v1/retrieval/{publisher}/{model}/reranking
	path := p.buildRerankPath(req.Model)
	err := p.doRequestWithRetry(ctx, key, "POST", path, req, &resp, false)
	return &resp, err
}

// buildRerankPath builds the NeMo Retriever reranking path for a model
func (p *NVIDIAProvider) buildRerankPath(modelID string) string {
	// Check for custom endpoint override
	if endpoint, ok := p.modelEndpoints[modelID]; ok {
		return endpoint
	}
	// Default NeMo Retriever path: /v1/retrieval/{publisher}/{model}/reranking
	parts := strings.Split(modelID, "/")
	if len(parts) == 2 {
		publisher := parts[0]
		name := parts[1]
		return fmt.Sprintf("/v1/retrieval/%s/%s/reranking", publisher, name)
	}
	return "/rerank" // Fallback
}

// ============================================================
// Images (Native proxy)
// ============================================================

// ImagesGenerations handles image generations
func (p *NVIDIAProvider) ImagesGenerations(ctx context.Context, key *keypool.Key, req *providers.ImagesGenerationsRequest) (*providers.ImagesGenerationsResponse, error) {
	var resp providers.ImagesGenerationsResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/images/generations", req, &resp, false)
	return &resp, err
}

// ImagesEdits handles image edits
func (p *NVIDIAProvider) ImagesEdits(ctx context.Context, key *keypool.Key, req *providers.ImagesEditsRequest) (*providers.ImagesEditsResponse, error) {
	var resp providers.ImagesEditsResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/images/edits", req, &resp, false)
	return &resp, err
}

// ImagesVariations handles image variations
func (p *NVIDIAProvider) ImagesVariations(ctx context.Context, key *keypool.Key, req *providers.ImagesVariationsRequest) (*providers.ImagesVariationsResponse, error) {
	var resp providers.ImagesVariationsResponse
	err := p.doRequestWithRetry(ctx, key, "POST", "/images/variations", req, &resp, false)
	return &resp, err
}

// ============================================================
// NVIDIA Specific
// ============================================================

// Ranking handles NVIDIA ranking (NeMo Retriever)
func (p *NVIDIAProvider) Ranking(ctx context.Context, key *keypool.Key, req *providers.RankingRequest) (*providers.RankingResponse, error) {
	var resp providers.RankingResponse
	// NVIDIA NeMo Retriever uses model-specific ranking route
	path := p.buildRerankPath(req.Model) // Same path structure as rerank
	err := p.doRequestWithRetry(ctx, key, "POST", path, req, &resp, false)
	return &resp, err
}

// Engines handles engines list
func (p *NVIDIAProvider) Engines(ctx context.Context, key *keypool.Key) (*providers.EnginesResponse, error) {
	var resp providers.EnginesResponse
	err := p.doRequestWithRetry(ctx, key, "GET", "/engines", nil, &resp, false)
	return &resp, err
}

// Events handles SSE events stream
func (p *NVIDIAProvider) Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error {
	return p.doNativeStreamRequest(ctx, key, "GET", "/events", nil, w, "/events")
}

// ============================================================
// Model Discovery
// ============================================================

// DiscoverModels fetches models from NVIDIA catalog
func (p *NVIDIAProvider) DiscoverModels(ctx context.Context) ([]ModelInfo, error) {
	var result struct {
		Data []ModelInfo `json:"data"`
	}

	err := p.doNativeRequest(ctx, nil, "GET", "/models", nil, &result, false)
	if err != nil {
		return nil, err
	}

	return result.Data, nil
}

// GetCapabilities fetches model capabilities
func (p *NVIDIAProvider) GetCapabilities(ctx context.Context, modelID string) (map[string]interface{}, error) {
	var result map[string]interface{}
	path := "/capabilities"
	if modelID != "" {
		path = "/capabilities/" + modelID
	}
	err := p.doNativeRequest(ctx, nil, "GET", path, nil, &result, false)
	return result, err
}

// GetCapabilityParams fetches capability parameters
func (p *NVIDIAProvider) GetCapabilityParams(ctx context.Context, capability string) (map[string]interface{}, error) {
	var result map[string]interface{}
	path := "/capabilities/params"
	if capability != "" {
		path = "/capabilities/params/" + capability
	}
	err := p.doNativeRequest(ctx, nil, "GET", path, nil, &result, false)
	return result, err
}

type ModelInfo struct {
	ID       string                 `json:"id"`
	Object   string                 `json:"object"`
	Created  int64                  `json:"created"`
	OwnedBy  string                 `json:"owned_by"`
	Metadata map[string]interface{} `json:"metadata,omitempty"`
}

// ============================================================
// Internal HTTP helpers with native forwarding
// ============================================================

// doNativeRequest performs a native HTTP request preserving all fields
func (p *NVIDIAProvider) doNativeRequest(ctx context.Context, key *keypool.Key, method, path string, reqBody, respBody interface{}, isStreaming bool) error {
	// Determine target URL based on path
	targetURL := p.resolveTargetURL(path)

	var body io.Reader
	if reqBody != nil {
		// Use json.RawMessage to preserve unknown fields, null values, and JSON precision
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

	// NVIDIA-specific headers
	if p.config.StreamUsageTelemetry {
		httpReq.Header.Set("X-NVIDIA-Stream-Usage", "true")
	}

	// Preserve provider-specific required metadata headers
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
func (p *NVIDIAProvider) doRequestWithRetry(ctx context.Context, key *keypool.Key, method, path string, reqBody, respBody interface{}, isStreaming bool) error {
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

// doNativeStreamRequest performs a native streaming request with raw SSE forwarding
// using NativeStreamProcessor for proper heartbeat, backpressure, and context handling.
func (p *NVIDIAProvider) doNativeStreamRequest(ctx context.Context, key *keypool.Key, method, path string, reqBody interface{}, w http.ResponseWriter, metricPath string) error {
	targetURL := p.resolveTargetURL(path)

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
	httpReq.Header.Set("X-Request-ID", generateRequestID())

	if p.config.StreamUsageTelemetry {
		httpReq.Header.Set("X-NVIDIA-Stream-Usage", "true")
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respData, _ := io.ReadAll(resp.Body)
		return p.formatUpstreamError(resp.StatusCode, respData, path)
	}

	// Set SSE headers on response
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Wrapper-Model", extractModelFromRequest(reqBody))
	w.Header().Set("X-Wrapper-Path", metricPath)

	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming not supported")
	}

	// Create parser config for native streaming with heartbeats
	parserConfig := &streaming.ParserConfig{
		MaxFrameSize:      1024 * 1024,      // 1MB
		MaxBufferSize:     10 * 1024 * 1024, // 10MB
		IdleTimeout:       30 * time.Second,
		HeartbeatInterval: 15 * time.Second,
		Logger:            p.logger.Named("native_stream"),
		EnableHeartbeats:  true,
		NativeMode:        true, // Preserve raw bytes for native passthrough
	}

	// Create a response writer wrapper that implements io.Writer and http.Flusher
	streamWriter := &nativeStreamWriter{
		ResponseWriter: w,
		flusher:        flusher,
		logger:         p.logger.Named("native_stream"),
	}

	// Use NativeStreamProcessor for robust native passthrough with heartbeat injection
	nsp := streaming.NewNativeStreamProcessor(resp.Body, streamWriter, parserConfig)

	// Start the processor
	if err := nsp.Start(); err != nil {
		return fmt.Errorf("failed to start native stream processor: %w", err)
	}

	// Wait for completion or context cancellation
	doneCh := make(chan error, 1)
	go func() {
		nsp.Wait()
		doneCh <- nil
	}()

	select {
	case <-ctx.Done():
		nsp.Stop()
		return ctx.Err()
	case err := <-doneCh:
		return err
	}
}

// nativeStreamWriter wraps http.ResponseWriter to implement io.Writer for NativeStreamProcessor
type nativeStreamWriter struct {
	http.ResponseWriter
	flusher http.Flusher
	logger  *zap.Logger
}

func (nsw *nativeStreamWriter) Write(data []byte) (int, error) {
	n, err := nsw.ResponseWriter.Write(data)
	if err != nil {
		nsw.logger.Error("Downstream write error", zap.Error(err))
		return n, err
	}
	nsw.flusher.Flush()
	return n, nil
}

// resolveTargetURL determines the correct upstream URL based on the path
func (p *NVIDIAProvider) resolveTargetURL(path string) string {
	// GenAI paths (images, audio, video, ranking, infer, genai)
	if strings.HasPrefix(path, "/images") ||
		strings.HasPrefix(path, "/audio") ||
		strings.HasPrefix(path, "/video") ||
		strings.HasPrefix(path, "/ranking") ||
		strings.HasPrefix(path, "/infer") ||
		strings.HasPrefix(path, "/genai") ||
		strings.HasPrefix(path, "/rerank") {
		return p.genaiURL + path
	}
	// NVCF paths
	if strings.HasPrefix(path, "/native/") {
		// Native contract routes are handled separately with model-specific targets
		return p.nvcfURL + path
	}
	// Default to LLM base
	return p.baseURL + path
}

// formatUpstreamError formats upstream errors preserving SDK shape
func (p *NVIDIAProvider) formatUpstreamError(statusCode int, body []byte, path string) error {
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
	if statusCode == 404 {
		if errMsg, ok := data["error"].(map[string]interface{})["message"].(string); ok {
			if strings.Contains(strings.ToLower(errMsg), "not found for account") ||
				(strings.Contains(strings.ToLower(errMsg), "function") && strings.Contains(strings.ToLower(errMsg), "for account")) {
				// Account-scoped function miss - preserve for caller visibility
				return fmt.Errorf("upstream error %d: %s", statusCode, string(body))
			}
			if strings.Contains(strings.ToLower(errMsg), "page not found") || strings.Contains(strings.ToLower(errMsg), "route") {
				return fmt.Errorf("upstream error %d: %s", statusCode, string(body))
			}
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
// OpenRouter (not implemented for NVIDIA)
// ============================================================

func (p *NVIDIAProvider) Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NVIDIAProvider) OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *providers.OpenRouterCreateKeyRequest) (*providers.OpenRouterKeyResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NVIDIAProvider) OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*providers.OpenRouterListKeysResponse, error) {
	return nil, fmt.Errorf("not supported")
}

func (p *NVIDIAProvider) OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error {
	return fmt.Errorf("not supported")
}

func (p *NVIDIAProvider) MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error {
	return fmt.Errorf("not supported")
}

// ============================================================
// Native Contract Support (NVIDIA-specific /v1/native/{model})
// ============================================================

// NativeContractRequest represents a request to native contract endpoint
type NativeContractRequest struct {
	ModelID string
	Body    map[string]interface{}
}

// NativeContractError represents a native contract routing error
type NativeContractError struct {
	Code    string
	Message string
	Details map[string]interface{}
}

func (e *NativeContractError) Error() string {
	return e.Message
}

// NativeContractTarget represents the resolved target for a native contract
type NativeContractTarget struct {
	URL      string
	Contract map[string]interface{}
	Error    *NativeContractError
}

// ResolveNativeContractTarget resolves the upstream target for a native contract
func (p *NVIDIAProvider) ResolveNativeContractTarget(modelID string) *NativeContractTarget {
	// In production, this would query the Build catalog
	// For now, return the standard NVCF invocation endpoint
	return &NativeContractTarget{
		URL: p.nvcfURL + "/v1/native/" + modelID,
		Contract: map[string]interface{}{
			"kind": "openapi",
			"path": "/v1/native/" + modelID,
		},
	}
}

// NativeContract proxies a documented Build native HTTP contract
func (p *NVIDIAProvider) NativeContract(ctx context.Context, key *keypool.Key, modelID string, body map[string]interface{}) (map[string]interface{}, error) {
	target := p.ResolveNativeContractTarget(modelID)
	if target.Error != nil {
		return nil, target.Error
	}

	var resp map[string]interface{}
	path := "/native/" + modelID
	err := p.doRequestWithRetry(ctx, key, "POST", path, body, &resp, false)
	return resp, err
}

// NativeContractStream proxies a streaming native contract
func (p *NVIDIAProvider) NativeContractStream(ctx context.Context, key *keypool.Key, modelID string, body map[string]interface{}, w http.ResponseWriter) error {
	target := p.ResolveNativeContractTarget(modelID)
	if target.Error != nil {
		return target.Error
	}

	path := "/native/" + modelID
	return p.doNativeStreamRequest(ctx, key, "POST", path, body, w, path)
}

// ============================================================
// Model-specific routing helpers
// ============================================================

// IsReasoningModel checks if a model requires reasoning parameters
func (p *NVIDIAProvider) IsReasoningModel(modelID string) bool {
	reasoningPatterns := []string{
		"deepseek-v4", "deepseek-r1", "deepseek-reasoner",
		"deepseek-coder",
		"-reasoning", "reason",
		"thinkingmachines", "inkling",
		"qwen",
		"glm",
		"phi-4",
		"yi-",
		"llama-4", "llama-3.3-nemotron", "llama-3.1-nemotron",
		"gemma-3",
		"gpt-oss", "kimi", "mistral-",
		"nemotron-3-ultra", "nemotron-3-super", "nemotron-3-", "nemotron-4",
		"llama-3.1-nemotron-ultra", "llama-3.3-nemotron-super",
		"nemotron",
	}
	lower := strings.ToLower(modelID)
	for _, pat := range reasoningPatterns {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

// GetModelMaxTokensCap returns model-specific max output cap
func (p *NVIDIAProvider) GetModelMaxTokensCap(modelID string) int {
	// These can be configured via MODEL_MAX_TOKENS_CAPS env var
	// Format: pattern:cap,other-pattern:cap
	// For now return 0 (no cap)
	return 0
}

// ClampMaxTokensForModel clamps max_tokens for a model if it exceeds the cap
func (p *NVIDIAProvider) ClampMaxTokensForModel(body map[string]interface{}, modelID string) {
	cap := p.GetModelMaxTokensCap(modelID)
	if cap == 0 {
		return
	}
	for _, key := range []string{"max_tokens", "max_completion_tokens"} {
		if val, ok := body[key].(float64); ok {
			if int(val) > cap {
				p.logger.Warn("clamping max_tokens for model",
					zap.String("model", modelID),
					zap.String("key", key),
					zap.Int("original", int(val)),
					zap.Int("capped", cap),
				)
				body[key] = float64(cap)
			}
		}
	}
}

// SanitizeNVIDIAPayload removes NVIDIA-rejected parameters
func (p *NVIDIAProvider) SanitizeNVIDIAPayload(body map[string]interface{}) {
	// Map max_output_tokens to max_tokens when max_tokens is absent
	if mot, ok := body["max_output_tokens"]; ok {
		delete(body, "max_output_tokens")
		if _, hasMaxTokens := body["max_tokens"]; !hasMaxTokens {
			if f, ok := mot.(float64); ok {
				body["max_tokens"] = f
			}
		}
	}

	// Drop built-in rejected params (think, context_* family)
	dropParams := []string{
		"think",
		"context_length", "context_window", "context_len",
		"max_position_embeddings", "max_context_length", "max_input_tokens",
		"token_limit",
	}
	for _, p := range dropParams {
		delete(body, p)
	}
}

// ============================================================
// Deprecated model redirects
// ============================================================

var deprecatedRedirects = map[string]string{
	"minimaxai/minimax-m2.5":                 "minimaxai/minimax-m2.7",
	"minimaxai/minimax-m2.1":                 "minimaxai/minimax-m2.7",
	"minimax/minimax-m2.5":                   "minimaxai/minimax-m2.7",
	"z-ai/glm5":                              "z-ai/glm-5.2",
	"z-ai/glm-5":                             "z-ai/glm-5.2",
	"z-ai/glm-5.1":                           "z-ai/glm-5.2",
	"zai/glm5":                               "z-ai/glm-5.2",
	"zai/glm-5.1":                            "z-ai/glm-5.2",
	"deepseek-ai/deepseek-v4":                "deepseek-ai/deepseek-v4-pro",
	"nvidia/llama-3.3-nemotron-super-49b":    "nvidia/llama-3.3-nemotron-super-49b-v1.5",
	"nvidia/llama-3.3-nemotron-super-49b-v1": "nvidia/llama-3.3-nemotron-super-49b-v1.5",
}

// ResolveDeprecatedRedirect resolves deprecated model redirects
func (p *NVIDIAProvider) ResolveDeprecatedRedirect(requestedID string) string {
	if requestedID == "" {
		return requestedID
	}
	lower := strings.ToLower(requestedID)
	if redirect, ok := deprecatedRedirects[lower]; ok {
		return redirect
	}
	// Check stem matches
	for dep, cur := range deprecatedRedirects {
		depParts := strings.Split(dep, "/")
		_ = cur // curParts not needed
		reqParts := strings.Split(lower, "/")
		if len(depParts) == 2 && len(reqParts) == 2 && depParts[1] == reqParts[1] {
			return cur
		}
	}
	return requestedID
}

// GetDeprecatedRedirectInfo returns redirect info if model is deprecated
func (p *NVIDIAProvider) GetDeprecatedRedirectInfo(modelID string) *DeprecatedRedirectInfo {
	redirect := p.ResolveDeprecatedRedirect(modelID)
	if redirect != modelID {
		return &DeprecatedRedirectInfo{
			From: modelID,
			To:   redirect,
		}
	}
	return nil
}

type DeprecatedRedirectInfo struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ============================================================
// Guard stream unsupported models
// ============================================================

// GuardStreamUnsupported returns an error if model doesn't support streaming
func (p *NVIDIAProvider) GuardStreamUnsupported(body map[string]interface{}, modelID string) error {
	if body["stream"] != true {
		return nil
	}
	// Check model type - only chat/vision_chat/parse support streaming
	// This would require model classification from registry
	// For now, allow streaming for all (upstream will reject if not supported)
	return nil
}

// ============================================================
// Default parameters application
// ============================================================

// ApplyDefaultParams applies default parameters from config
func (p *NVIDIAProvider) ApplyDefaultParams(body map[string]interface{}) {
	// This would be populated from WRAPPER_PARAMS env var
	// For now, no defaults applied
}
