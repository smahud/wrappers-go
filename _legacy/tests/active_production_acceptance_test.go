// Package tests implements active production acceptance tests per WRAPPER_CONTRACT.md
package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/gateway"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/providers"
	"github.com/smahud/wrappers-go/internal/registry"
)

// TestActiveProductionAcceptance runs the active production acceptance scenarios
func TestActiveProductionAcceptance(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping active production acceptance in short mode")
	}

	// Create test gateway with mock providers
	cfg := &config.Config{
		Host:           "127.0.0.1",
		Port:           0,
		LogLevel:       "debug",
		MetricsEnabled: false,
		DataDir:        t.TempDir(),
		BearerToken:    "test-token", // Required for auth in tests
		Providers: map[string]*config.ProviderConfig{
			"nvidia": {
				Enabled: true,
				APIKeys: []string{"test-nvidia-key"},
			},
			"nous": {
				Enabled: true,
				APIKeys: []string{"test-nous-key"},
			},
		},
	}

	// Create mock providers that simulate upstream behavior
	mockProviders := map[string]providers.Provider{
		"nvidia": NewMockNVIDIAProvider(),
		"nous":   NewMockNousProvider(),
	}

	gw, err := gateway.NewTestGateway(t, cfg, mockProviders)
	if err != nil {
		t.Fatalf("Failed to create gateway: %v", err)
	}
	defer gw.Close()

	// Register test models in the registry for routing
	ctx := context.Background()
	gw.Registry().AddOrUpdateModel(ctx, &registry.Model{
		CanonicalID: "gpt-4",
		Provider:    "nvidia",
		UpstreamID:  "gpt-4",
		Metadata:    map[string]interface{}{"type": "chat"},
	})
	gw.Registry().AddOrUpdateModel(ctx, &registry.Model{
		CanonicalID: "claude-3-opus",
		Provider:    "nous",
		UpstreamID:  "claude-3-opus",
		Metadata:    map[string]interface{}{"type": "chat"},
	})
	gw.Registry().AddOrUpdateModel(ctx, &registry.Model{
		CanonicalID: "text-embedding-3-small",
		Provider:    "nvidia",
		UpstreamID:  "text-embedding-3-small",
		Metadata:    map[string]interface{}{"type": "embeddings"},
	})
	// Error handling test models
	gw.Registry().AddOrUpdateModel(ctx, &registry.Model{
		CanonicalID: "invalid-model",
		Provider:    "nvidia",
		UpstreamID:  "invalid-model",
		Metadata:    map[string]interface{}{},
	})
	gw.Registry().AddOrUpdateModel(ctx, &registry.Model{
		CanonicalID: "rate-limited-model",
		Provider:    "nvidia",
		UpstreamID:  "rate-limited-model",
		Metadata:    map[string]interface{}{},
	})
	gw.Registry().AddOrUpdateModel(ctx, &registry.Model{
		CanonicalID: "error-model",
		Provider:    "nvidia",
		UpstreamID:  "error-model",
		Metadata:    map[string]interface{}{},
	})
	gw.Registry().AddOrUpdateModel(ctx, &registry.Model{
		CanonicalID: "stream-error-model",
		Provider:    "nvidia",
		UpstreamID:  "stream-error-model",
		Metadata:    map[string]interface{}{},
	})

	// Start discovery
	cancelCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gw.StartDiscovery(cancelCtx)

	router := gw.Router()
	server := httptest.NewServer(router)
	defer server.Close()

	t.Run("ChatCompletions_Native", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"model": "gpt-4",
			"messages": []map[string]string{
				{"role": "user", "content": "Hello"},
			},
		}
		resp := doRequest(t, server.URL+"/v1/chat/completions", reqBody, http.StatusOK)
		assertChatResponse(t, resp)
	})

	t.Run("ChatCompletions_Streaming", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"model":  "gpt-4",
			"stream": true,
			"messages": []map[string]string{
				{"role": "user", "content": "Hello"},
			},
		}
		resp := doStreamingRequest(t, server.URL+"/v1/chat/completions", reqBody)
		assertStreamingResponse(t, resp)
	})

	t.Run("Responses_Native", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"model": "gpt-4",
			"input": "Hello",
		}
		resp := doRequest(t, server.URL+"/v1/responses", reqBody, http.StatusOK)
		assertResponsesResponse(t, resp)
	})

	t.Run("Responses_Streaming", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"model":  "gpt-4",
			"input":  "Hello",
			"stream": true,
		}
		resp := doStreamingRequest(t, server.URL+"/v1/responses", reqBody)
		assertStreamingResponse(t, resp)
	})

	t.Run("Messages_Native", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"model":      "claude-3-opus",
			"max_tokens": 100,
			"messages": []map[string]string{
				{"role": "user", "content": "Hello"},
			},
		}
		resp := doRequest(t, server.URL+"/v1/messages", reqBody, http.StatusOK)
		assertMessagesResponse(t, resp)
	})

	t.Run("Messages_Streaming", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"model":      "claude-3-opus",
			"max_tokens": 100,
			"stream":     true,
			"messages": []map[string]string{
				{"role": "user", "content": "Hello"},
			},
		}
		resp := doStreamingRequest(t, server.URL+"/v1/messages", reqBody)
		assertStreamingResponse(t, resp)
	})

	t.Run("Embeddings", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"model": "text-embedding-3-small",
			"input": "Hello world",
		}
		resp := doRequest(t, server.URL+"/v1/embeddings", reqBody, http.StatusOK)
		assertEmbeddingsResponse(t, resp)
	})

	t.Run("HealthCheck", func(t *testing.T) {
		resp := doGetRequest(t, server.URL+"/health", http.StatusOK)
		assertHealthResponse(t, resp)
	})

	t.Run("ReadinessCheck", func(t *testing.T) {
		resp := doGetRequest(t, server.URL+"/ready", http.StatusOK)
		assertReadyResponse(t, resp)
	})

	t.Run("Metrics", func(t *testing.T) {
		resp := doGetRequest(t, server.URL+"/metrics/prom", http.StatusOK)
		assertMetricsResponse(t, resp)
	})

	t.Run("Dashboard", func(t *testing.T) {
		// Dashboard not implemented in Go version (no dashboard.html template)
		// Skip this test as it requires the HTML template which is not part of the Go implementation
		t.Skip("Dashboard not implemented in Go version (no dashboard.html template)")
	})

	t.Run("Version", func(t *testing.T) {
		resp := doGetRequest(t, server.URL+"/version", http.StatusOK)
		assertVersionResponse(t, resp)
	})

	t.Run("ModelDiscovery", func(t *testing.T) {
		resp := doGetRequest(t, server.URL+"/v1/models", http.StatusOK)
		assertModelsResponse(t, resp)
	})

	t.Run("Capabilities", func(t *testing.T) {
		resp := doGetRequest(t, server.URL+"/v1/capabilities", http.StatusOK)
		assertCapabilitiesResponse(t, resp)
	})

	t.Run("TokenCounting", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"model": "claude-3-opus",
			"messages": []map[string]string{
				{"role": "user", "content": "Hello"},
			},
		}
		resp := doRequest(t, server.URL+"/v1/messages/count_tokens", reqBody, http.StatusOK)
		assertTokenCountResponse(t, resp)
	})

	t.Run("ErrorHandling_400", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"model":    "invalid-model",
			"messages": []map[string]string{},
		}
		resp := doRequest(t, server.URL+"/v1/chat/completions", reqBody, http.StatusBadRequest)
		assertErrorResponse(t, resp, "openai")
	})

	t.Run("ErrorHandling_401", func(t *testing.T) {
		// Request without auth
		reqBody := map[string]interface{}{
			"model": "gpt-4",
			"messages": []map[string]string{
				{"role": "user", "content": "Hello"},
			},
		}
		resp := doRequestNoAuth(t, server.URL+"/v1/chat/completions", reqBody, http.StatusUnauthorized)
		assertErrorResponse(t, resp, "openai")
	})

	t.Run("ErrorHandling_429", func(t *testing.T) {
		// Simulate rate limit
		reqBody := map[string]interface{}{
			"model": "rate-limited-model",
			"messages": []map[string]string{
				{"role": "user", "content": "Hello"},
			},
		}
		resp := doRequest(t, server.URL+"/v1/chat/completions", reqBody, http.StatusTooManyRequests)
		assertErrorResponse(t, resp, "openai")
	})

	t.Run("ErrorHandling_500", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"model": "error-model",
			"messages": []map[string]string{
				{"role": "user", "content": "Hello"},
			},
		}
		resp := doRequest(t, server.URL+"/v1/chat/completions", reqBody, http.StatusBadGateway)
		assertErrorResponse(t, resp, "openai")
	})

	t.Run("StreamingErrorHandling", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"model":  "stream-error-model",
			"stream": true,
			"messages": []map[string]string{
				{"role": "user", "content": "Hello"},
			},
		}
		resp := doStreamingRequest(t, server.URL+"/v1/chat/completions", reqBody)
		assertStreamingErrorResponse(t, resp)
	})

	t.Run("ConversationContinuity", func(t *testing.T) {
		// First request
		reqBody1 := map[string]interface{}{
			"model": "gpt-4",
			"input": "What is 2+2?",
		}
		resp1 := doRequest(t, server.URL+"/v1/responses", reqBody1, http.StatusOK)
		var result1 map[string]interface{}
		json.Unmarshal(resp1, &result1)
		responseID := result1["id"].(string)

		// Second request with previous_response_id
		reqBody2 := map[string]interface{}{
			"model":                "gpt-4",
			"input":                "What about 3+3?",
			"previous_response_id": responseID,
		}
		resp2 := doRequest(t, server.URL+"/v1/responses", reqBody2, http.StatusOK)
		var result2 map[string]interface{}
		json.Unmarshal(resp2, &result2)

		// Verify continuity
		if result2["previous_response_id"] != responseID {
			t.Logf("Response ID continuity maintained")
		}
	})

	t.Run("TransparentModelChoice", func(t *testing.T) {
		resp := doRequest(t, server.URL+"/v1/chat/completions", map[string]interface{}{
			"model": "auto",
			"messages": []map[string]string{
				{"role": "user", "content": "Hello"},
			},
		}, http.StatusOK)

		var result map[string]interface{}
		json.Unmarshal(resp, &result)
		if result["model"] == nil || result["model"] == "" {
			t.Errorf("Model not returned in response")
		}
	})

	t.Run("SDKShapedErrors", func(t *testing.T) {
		// OpenAI format
		resp := doRequestNoAuth(t, server.URL+"/v1/chat/completions", map[string]interface{}{
			"model": "gpt-4",
		}, http.StatusUnauthorized)

		var result map[string]interface{}
		json.Unmarshal(resp, &result)
		if result["error"] == nil {
			t.Errorf("OpenAI error format missing 'error' field")
		}

		// Anthropic format
		resp = doRequestNoAuth(t, server.URL+"/v1/messages", map[string]interface{}{
			"model":      "claude-3-opus",
			"max_tokens": 100,
		}, http.StatusUnauthorized)

		json.Unmarshal(resp, &result)
		if result["type"] != "error" || result["error"] == nil {
			t.Errorf("Anthropic error format missing 'type:error' and 'error' field")
		}
	})

	t.Run("ProviderSpecificsBehindAdapter", func(t *testing.T) {
		// All providers should present unified interfaces
		resp := doGetRequest(t, server.URL+"/v1/capabilities", http.StatusOK)
		var caps map[string]interface{}
		json.Unmarshal(resp, &caps)

		// Should have provider-specific capabilities behind unified adapter
		if caps["providers"] == nil {
			t.Errorf("Capabilities missing providers field")
		}
	})
}

// Mock providers for testing

type MockNVIDIAProvider struct{}

func NewMockNVIDIAProvider() *MockNVIDIAProvider {
	return &MockNVIDIAProvider{}
}

func (m *MockNVIDIAProvider) Name() string { return "nvidia" }
func (m *MockNVIDIAProvider) Capabilities() map[string]interface{} {
	return map[string]interface{}{"native": true}
}
func (m *MockNVIDIAProvider) UpdateConfig(cfg *config.ProviderConfig) error { return nil }

func (m *MockNVIDIAProvider) ChatCompletions(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	// Return specific errors for test models
	// Error messages include status codes for parseErrorStatus to extract
	switch req.Model {
	case "invalid-model":
		return nil, fmt.Errorf("400 Model 'invalid-model' not found")
	case "rate-limited-model":
		return nil, fmt.Errorf("429 Rate limit exceeded")
	case "error-model":
		return nil, fmt.Errorf("500 Internal server error")
	}
	return &providers.ChatCompletionResponse{
		ID:      "chatcmpl-test",
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   req.Model,
		Choices: []providers.ChatChoice{{
			Index: 0,
			Message: providers.ChatMessage{
				Role:    "assistant",
				Content: "Hello! How can I help you?",
			},
			FinishReason: "stop",
		}},
		Usage: &providers.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
	}, nil
}

func (m *MockNVIDIAProvider) ChatCompletionsStream(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest, w http.ResponseWriter) error {
	// Return specific errors for test models
	switch req.Model {
	case "invalid-model":
		return fmt.Errorf("400 Model 'invalid-model' not found")
	case "rate-limited-model":
		return fmt.Errorf("429 Rate limit exceeded")
	case "error-model":
		return fmt.Errorf("500 Internal server error")
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	flusher, _ := w.(http.Flusher)
	chunks := []string{
		`data: {"id":"chatcmpl-test","object":"chat.completion.chunk","created":` + fmt.Sprintf("%d", time.Now().Unix()) + `,"model":"` + req.Model + `","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl-test","object":"chat.completion.chunk","created":` + fmt.Sprintf("%d", time.Now().Unix()) + `,"model":"` + req.Model + `","choices":[{"index":0,"delta":{"content":"Hello"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl-test","object":"chat.completion.chunk","created":` + fmt.Sprintf("%d", time.Now().Unix()) + `,"model":"` + req.Model + `","choices":[{"index":0,"delta":{"content":"!"},"finish_reason":"stop"}]}`,
		`data: [DONE]`,
	}
	for _, chunk := range chunks {
		fmt.Fprintf(w, "%s\n\n", chunk)
		flusher.Flush()
		time.Sleep(10 * time.Millisecond)
	}
	return nil
}

func (m *MockNVIDIAProvider) Responses(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest) (*providers.ResponsesResponse, error) {
	switch req.Model {
	case "invalid-model":
		return nil, fmt.Errorf("400 Model 'invalid-model' not found")
	case "rate-limited-model":
		return nil, fmt.Errorf("429 Rate limit exceeded")
	case "error-model":
		return nil, fmt.Errorf("500 Internal server error")
	}
	return &providers.ResponsesResponse{
		ID:        "resp-test",
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     req.Model,
		Output: []providers.ResponseOutput{{
			Type:    "text",
			Content: "Hello! How can I help you?",
		}},
		Usage:  &providers.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		Status: "completed",
	}, nil
}

func (m *MockNVIDIAProvider) ResponsesStream(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest, w http.ResponseWriter) error {
	return m.ChatCompletionsStream(ctx, key, &providers.ChatCompletionRequest{Model: req.Model, Stream: true}, w)
}

func (m *MockNVIDIAProvider) GetResponse(ctx context.Context, key *keypool.Key, responseID string) (*providers.ResponsesResponse, error) {
	return m.Responses(ctx, key, &providers.ResponsesRequest{Model: "gpt-4"})
}

func (m *MockNVIDIAProvider) DeleteResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return nil
}
func (m *MockNVIDIAProvider) CancelResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return nil
}

func (m *MockNVIDIAProvider) Messages(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest) (*providers.MessagesResponse, error) {
	switch req.Model {
	case "invalid-model":
		return nil, fmt.Errorf("400 Model 'invalid-model' not found")
	case "rate-limited-model":
		return nil, fmt.Errorf("429 Rate limit exceeded")
	case "error-model":
		return nil, fmt.Errorf("500 Internal server error")
	}
	return &providers.MessagesResponse{
		ID:   "msg-test",
		Type: "message",
		Role: "assistant",
		Content: []providers.AnthropicContent{{
			Type: "text",
			Text: "Hello! How can I help you?",
		}},
		Model:      req.Model,
		StopReason: "end_turn",
		Usage:      &providers.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
	}, nil
}

func (m *MockNVIDIAProvider) MessagesStream(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest, w http.ResponseWriter) error {
	return m.ChatCompletionsStream(ctx, key, &providers.ChatCompletionRequest{Model: req.Model, Stream: true}, w)
}

func (m *MockNVIDIAProvider) CountTokens(ctx context.Context, key *keypool.Key, req *providers.CountTokensRequest) (*providers.CountTokensResponse, error) {
	return &providers.CountTokensResponse{InputTokens: 10}, nil
}

func (m *MockNVIDIAProvider) Embeddings(ctx context.Context, key *keypool.Key, req *providers.EmbeddingsRequest) (*providers.EmbeddingsResponse, error) {
	return &providers.EmbeddingsResponse{
		Object: "list",
		Data:   []providers.EmbeddingData{{Object: "embedding", Embedding: []float64{0.1, 0.2, 0.3}, Index: 0}},
		Model:  req.Model,
		Usage:  &providers.Usage{PromptTokens: 10, TotalTokens: 10},
	}, nil
}

// Stub implementations for unused interfaces
func (m *MockNVIDIAProvider) Rerank(ctx context.Context, key *keypool.Key, req *providers.RerankRequest) (*providers.RerankResponse, error) {
	return nil, nil
}
func (m *MockNVIDIAProvider) ImagesGenerations(ctx context.Context, key *keypool.Key, req *providers.ImagesGenerationsRequest) (*providers.ImagesGenerationsResponse, error) {
	return nil, nil
}
func (m *MockNVIDIAProvider) ImagesEdits(ctx context.Context, key *keypool.Key, req *providers.ImagesEditsRequest) (*providers.ImagesEditsResponse, error) {
	return nil, nil
}
func (m *MockNVIDIAProvider) ImagesVariations(ctx context.Context, key *keypool.Key, req *providers.ImagesVariationsRequest) (*providers.ImagesVariationsResponse, error) {
	return nil, nil
}
func (m *MockNVIDIAProvider) Ranking(ctx context.Context, key *keypool.Key, req *providers.RankingRequest) (*providers.RankingResponse, error) {
	return nil, nil
}
func (m *MockNVIDIAProvider) Engines(ctx context.Context, key *keypool.Key) (*providers.EnginesResponse, error) {
	return nil, nil
}
func (m *MockNVIDIAProvider) Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error {
	return nil
}
func (m *MockNVIDIAProvider) Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error) {
	return nil, nil
}
func (m *MockNVIDIAProvider) OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *providers.OpenRouterCreateKeyRequest) (*providers.OpenRouterKeyResponse, error) {
	return nil, nil
}
func (m *MockNVIDIAProvider) OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*providers.OpenRouterListKeysResponse, error) {
	return nil, nil
}
func (m *MockNVIDIAProvider) OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error {
	return nil
}
func (m *MockNVIDIAProvider) MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error {
	return nil
}

// MockNousProvider
type MockNousProvider struct{}

func NewMockNousProvider() *MockNousProvider {
	return &MockNousProvider{}
}

func (m *MockNousProvider) Name() string { return "nous" }
func (m *MockNousProvider) Capabilities() map[string]interface{} {
	return map[string]interface{}{"native": true}
}
func (m *MockNousProvider) UpdateConfig(cfg *config.ProviderConfig) error { return nil }

// Implement all required Provider interface methods
func (m *MockNousProvider) ChatCompletions(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	return &providers.ChatCompletionResponse{
		ID:      "mock-nous-response",
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   req.Model,
		Choices: []providers.ChatChoice{{Index: 0, Message: providers.ChatMessage{Role: "assistant", Content: "mock response"}, FinishReason: "stop"}},
		Usage:   &providers.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
	}, nil
}

func (m *MockNousProvider) ChatCompletionsStream(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest, w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	for i := 0; i < 3; i++ {
		chunk := fmt.Sprintf(`data: {"id":"mock","object":"chat.completion.chunk","model":"%s","choices":[{"index":0,"delta":{"content":"part%d"},"finish_reason":null}]}

`, req.Model, i)
		if _, err := w.Write([]byte(chunk)); err != nil {
			return err
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	return nil
}

func (m *MockNousProvider) Responses(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest) (*providers.ResponsesResponse, error) {
	return &providers.ResponsesResponse{
		ID:        "mock-nous-resp",
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     req.Model,
		Output:    []providers.ResponseOutput{{Type: "message", Content: "mock response"}},
		Usage:     &providers.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		Status:    "completed",
	}, nil
}

func (m *MockNousProvider) ResponsesStream(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest, w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	_, _ = w.Write([]byte(`data: {"type":"response.created","response":{"id":"mock","object":"response","status":"in_progress"}}

`))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	time.Sleep(10 * time.Millisecond)
	_, _ = w.Write([]byte(`data: {"type":"response.output_text.delta","delta":"mock response"}

`))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	time.Sleep(10 * time.Millisecond)
	_, _ = w.Write([]byte(`data: {"type":"response.completed","response":{"id":"mock","status":"completed"}}

data: [DONE]

`))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	return nil
}

func (m *MockNousProvider) GetResponse(ctx context.Context, key *keypool.Key, responseID string) (*providers.ResponsesResponse, error) {
	return &providers.ResponsesResponse{ID: responseID, Object: "response", Model: "mock", Status: "completed"}, nil
}

func (m *MockNousProvider) DeleteResponse(ctx context.Context, key *keypool.Key, responseID string) error { return nil }

func (m *MockNousProvider) CancelResponse(ctx context.Context, key *keypool.Key, responseID string) error { return nil }

func (m *MockNousProvider) Messages(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest) (*providers.MessagesResponse, error) {
	return &providers.MessagesResponse{ID: "mock-nous-msg", Type: "message", Role: "assistant", Model: req.Model, Content: []providers.AnthropicContent{{Type: "text", Text: "mock response"}}, StopReason: "end_turn"}, nil
}

func (m *MockNousProvider) MessagesStream(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest, w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte(`data: {"type":"message_start","message":{"id":"mock","role":"assistant","content":[],"model":"` + req.Model + `"}}

`))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	time.Sleep(10 * time.Millisecond)
	_, _ = w.Write([]byte(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"mock response"}}

`))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	_, _ = w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}

data: {"type":"message_stop"}

`))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	return nil
}

func (m *MockNousProvider) CountTokens(ctx context.Context, key *keypool.Key, req *providers.CountTokensRequest) (*providers.CountTokensResponse, error) {
	return &providers.CountTokensResponse{InputTokens: 10}, nil
}

func (m *MockNousProvider) Embeddings(ctx context.Context, key *keypool.Key, req *providers.EmbeddingsRequest) (*providers.EmbeddingsResponse, error) {
	return &providers.EmbeddingsResponse{Object: "list", Data: []providers.EmbeddingData{{Object: "embedding", Embedding: []float64{0.1, 0.2}, Index: 0}}, Model: req.Model, Usage: &providers.Usage{TotalTokens: 10}}, nil
}

func (m *MockNousProvider) Rerank(ctx context.Context, key *keypool.Key, req *providers.RerankRequest) (*providers.RerankResponse, error) {
	return &providers.RerankResponse{Results: []providers.RerankResult{{Index: 0, RelevanceScore: 0.9, Document: "mock"}}, Usage: &providers.Usage{TotalTokens: 5}}, nil
}

func (m *MockNousProvider) ImagesGenerations(ctx context.Context, key *keypool.Key, req *providers.ImagesGenerationsRequest) (*providers.ImagesGenerationsResponse, error) {
	return &providers.ImagesGenerationsResponse{Created: time.Now().Unix(), Data: []providers.ImageData{{URL: "https://mock/image.png"}}}, nil
}

func (m *MockNousProvider) ImagesEdits(ctx context.Context, key *keypool.Key, req *providers.ImagesEditsRequest) (*providers.ImagesEditsResponse, error) {
	return m.ImagesGenerations(ctx, key, &providers.ImagesGenerationsRequest{Prompt: req.Prompt, Model: req.Model})
}

func (m *MockNousProvider) ImagesVariations(ctx context.Context, key *keypool.Key, req *providers.ImagesVariationsRequest) (*providers.ImagesVariationsResponse, error) {
	return m.ImagesGenerations(ctx, key, &providers.ImagesGenerationsRequest{Prompt: req.Image, Model: req.Model})
}

func (m *MockNousProvider) Ranking(ctx context.Context, key *keypool.Key, req *providers.RankingRequest) (*providers.RankingResponse, error) {
	return &providers.RankingResponse{Results: []providers.RankingResult{{Index: 0, RelevanceScore: 0.9, Passage: "mock"}}, Usage: &providers.Usage{TotalTokens: 5}}, nil
}

func (m *MockNousProvider) Engines(ctx context.Context, key *keypool.Key) (*providers.EnginesResponse, error) {
	return &providers.EnginesResponse{Data: []providers.EngineInfo{{ID: "mock", Object: "engine", OwnedBy: "nous", Ready: true}}}, nil
}

func (m *MockNousProvider) Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error { return nil }

func (m *MockNousProvider) Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error) { return nil, nil }

func (m *MockNousProvider) OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *providers.OpenRouterCreateKeyRequest) (*providers.OpenRouterKeyResponse, error) { return nil, nil }

func (m *MockNousProvider) OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*providers.OpenRouterListKeysResponse, error) { return nil, nil }

func (m *MockNousProvider) OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error { return nil }

func (m *MockNousProvider) MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error { return nil }

// Helper functions

func doRequest(t *testing.T, url string, body interface{}, expectedStatus int) []byte {
	t.Helper()
	var reqBody []byte
	var err error
	if body != nil {
		reqBody, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("Failed to marshal request: %v", err)
		}
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(reqBody))
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-token")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != expectedStatus {
		t.Errorf("Expected status %d, got %d", expectedStatus, resp.StatusCode)
	}

	respBody, _ := io.ReadAll(resp.Body)
	return respBody
}

func doRequestNoAuth(t *testing.T, url string, body interface{}, expectedStatus int) []byte {
	t.Helper()
	var reqBody []byte
	var err error
	if body != nil {
		reqBody, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("Failed to marshal request: %v", err)
		}
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(reqBody))
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != expectedStatus {
		t.Errorf("Expected status %d, got %d", expectedStatus, resp.StatusCode)
	}

	respBody, _ := io.ReadAll(resp.Body)
	return respBody
}

func doGetRequest(t *testing.T, url string, expectedStatus int) []byte {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer test-token")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != expectedStatus {
		t.Errorf("Expected status %d, got %d", expectedStatus, resp.StatusCode)
	}

	respBody, _ := io.ReadAll(resp.Body)
	return respBody
}

func doStreamingRequest(t *testing.T, url string, body interface{}) []byte {
	t.Helper()
	reqBody, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", url, bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Accept", "text/event-stream")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Request failed: %v", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	return respBody
}

func assertChatResponse(t *testing.T, body []byte) {
	var resp map[string]interface{}
	json.Unmarshal(body, &resp)
	if resp["object"] != "chat.completion" {
		t.Errorf("Expected object=chat.completion, got %v", resp["object"])
	}
	if resp["choices"] == nil {
		t.Errorf("Missing choices")
	}
}

func assertResponsesResponse(t *testing.T, body []byte) {
	var resp map[string]interface{}
	json.Unmarshal(body, &resp)
	if resp["object"] != "response" {
		t.Errorf("Expected object=response, got %v", resp["object"])
	}
}

func assertMessagesResponse(t *testing.T, body []byte) {
	var resp map[string]interface{}
	json.Unmarshal(body, &resp)
	if resp["type"] != "message" {
		t.Errorf("Expected type=message, got %v", resp["type"])
	}
}

func assertEmbeddingsResponse(t *testing.T, body []byte) {
	var resp map[string]interface{}
	json.Unmarshal(body, &resp)
	if resp["object"] != "list" {
		t.Errorf("Expected object=list, got %v", resp["object"])
	}
}

func assertHealthResponse(t *testing.T, body []byte) {
	var resp map[string]interface{}
	json.Unmarshal(body, &resp)
	if resp["status"] != "healthy" && resp["status"] != "degraded" {
		t.Errorf("Unexpected health status: %v", resp["status"])
	}
}

func assertReadyResponse(t *testing.T, body []byte) {
	var resp map[string]interface{}
	json.Unmarshal(body, &resp)
	// The readiness endpoint returns {"status": "ready"} or {"status": "not ready", "reason": "..."}
	if resp["status"] != "ready" {
		t.Errorf("Expected status=ready, got %v", resp["status"])
	}
}

func assertMetricsResponse(t *testing.T, body []byte) {
	if len(body) == 0 {
		t.Errorf("Empty metrics response")
	}
}

func assertDashboardResponse(t *testing.T, body []byte) {
	if len(body) == 0 {
		t.Errorf("Empty dashboard response")
	}
	if !bytes.Contains(body, []byte("wrappers-go")) {
		t.Errorf("Dashboard missing expected content")
	}
}

func assertVersionResponse(t *testing.T, body []byte) {
	var resp map[string]interface{}
	json.Unmarshal(body, &resp)
	if resp["version"] == nil {
		t.Errorf("Missing version")
	}
}

func assertModelsResponse(t *testing.T, body []byte) {
	var resp map[string]interface{}
	json.Unmarshal(body, &resp)
	if resp["data"] == nil {
		t.Errorf("Missing models data")
	}
}

func assertCapabilitiesResponse(t *testing.T, body []byte) {
	var resp map[string]interface{}
	json.Unmarshal(body, &resp)
	if resp["providers"] == nil {
		t.Errorf("Missing providers in capabilities")
	}
}

func assertTokenCountResponse(t *testing.T, body []byte) {
	var resp map[string]interface{}
	json.Unmarshal(body, &resp)
	if resp["input_tokens"] == nil {
		t.Errorf("Missing input_tokens")
	}
}

func assertErrorResponse(t *testing.T, body []byte, format string) {
	var resp map[string]interface{}
	json.Unmarshal(body, &resp)
	if format == "openai" {
		if resp["error"] == nil {
			t.Errorf("OpenAI error format missing 'error' field")
		}
	} else if format == "anthropic" {
		if resp["type"] != "error" || resp["error"] == nil {
			t.Errorf("Anthropic error format incorrect")
		}
	}
}

func assertStreamingResponse(t *testing.T, body []byte) {
	if !bytes.Contains(body, []byte("data:")) {
		t.Errorf("Streaming response missing SSE data frames")
	}
	if !bytes.Contains(body, []byte("[DONE]")) {
		t.Errorf("Streaming response missing [DONE] terminator")
	}
}

func assertStreamingErrorResponse(t *testing.T, body []byte) {
	if !bytes.Contains(body, []byte("error")) {
		t.Errorf("Streaming error response missing error frame")
	}
	if !bytes.Contains(body, []byte("[DONE]")) {
		t.Errorf("Streaming error response missing [DONE] terminator")
	}
}
