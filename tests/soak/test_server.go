package soak

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/providers"
	"go.uber.org/zap"
)

// TestServer creates a simple HTTP server for soak testing that uses the mock provider directly
type TestServer struct {
	server    *httptest.Server
	mockProv  *MockProvider
	logger    *zap.Logger
	router    *gin.Engine

	mu        sync.RWMutex
	authToken string
}

// NewTestServer creates a new test server with mock provider
func NewTestServer(mockProv *MockProvider, logger *zap.Logger, authToken string) *TestServer {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery())

	ts := &TestServer{
		mockProv:  mockProv,
		logger:    logger.Named("test-server"),
		router:    router,
		authToken: authToken,
	}

	ts.setupRoutes()

	server := httptest.NewServer(router)
	// Disable keep-alive on server side
	server.Config.ReadHeaderTimeout = 5 * time.Second
	server.Config.WriteTimeout = 10 * time.Second
	server.Config.IdleTimeout = 5 * time.Second
	ts.server = server

	return ts
}

func (ts *TestServer) setupRoutes() {
	// Public routes
	ts.router.GET("/health", ts.handleHealth)
	ts.router.GET("/ready", ts.handleReady)

	// Authenticated routes
	auth := ts.router.Group("/")
	auth.Use(ts.requireAuth())
	{
		// OpenAI Chat Completions
		auth.POST("/v1/chat/completions", ts.handleChatCompletions)

		// OpenAI Responses
		auth.POST("/v1/responses", ts.handleResponses)
		auth.GET("/v1/responses/:response_id", ts.handleGetResponse)

		// Anthropic Messages
		auth.POST("/v1/messages", ts.handleMessages)

		// Embeddings
		auth.POST("/v1/embeddings", ts.handleEmbeddings)
	}
}

func (ts *TestServer) requireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Skip auth for public paths
		if ts.isPublicPath(c.Request.Method, c.Request.URL.Path) {
			c.Next()
			return
		}

		token := c.GetHeader("Authorization")
		if token == "" {
			token = c.GetHeader("x-api-key")
		}
		token = strings.TrimPrefix(token, "Bearer ")

		if token != ts.authToken {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "Invalid authentication token",
			})
			return
		}

		c.Next()
	}
}

func (ts *TestServer) isPublicPath(method, path string) bool {
	publicPaths := map[string]map[string]bool{
		"GET": {
			"/health": true,
			"/ready":  true,
		},
	}

	if paths, ok := publicPaths[method]; ok {
		if paths[path] {
			return true
		}
	}
	return false
}

func (ts *TestServer) handleHealth(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status": "healthy",
		"mock":   true,
	})
}

func (ts *TestServer) handleReady(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ready"})
}

func (ts *TestServer) handleChatCompletions(c *gin.Context) {
	var req struct {
		Model       string        `json:"model"`
		Messages    []interface{} `json:"messages"`
		Temperature *float64      `json:"temperature,omitempty"`
		MaxTokens   *int          `json:"max_tokens,omitempty"`
		Stream      bool          `json:"stream,omitempty"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request: " + err.Error()})
		return
	}

	// Convert to provider request
	provReq := &providers.ChatCompletionRequest{
		Model:       req.Model,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
		Stream:      req.Stream,
	}

	// Convert messages
	for _, m := range req.Messages {
		if msgMap, ok := m.(map[string]interface{}); ok {
			role, _ := msgMap["role"].(string)
			content := msgMap["content"]
			provReq.Messages = append(provReq.Messages, providers.ChatMessage{
				Role:    role,
				Content: content,
			})
		}
	}

	// Get a key from pool (mock)
	key := &keypool.Key{APIKey: "mock-key"}

	if req.Stream {
		ts.handleChatCompletionsStream(c, provReq, key)
	} else {
		ts.handleChatCompletionsNonStream(c, provReq, key)
	}
}

func (ts *TestServer) handleChatCompletionsNonStream(c *gin.Context, req *providers.ChatCompletionRequest, key *keypool.Key) {
	resp, err := ts.mockProv.ChatCompletions(c.Request.Context(), key, req)
	if err != nil {
		ts.handleProviderError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

func (ts *TestServer) handleChatCompletionsStream(c *gin.Context, req *providers.ChatCompletionRequest, key *keypool.Key) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "streaming not supported"})
		return
	}

	err := ts.mockProv.ChatCompletionsStream(c.Request.Context(), key, req, c.Writer)
	if err != nil {
		ts.logger.Error("Chat completions stream error", zap.Error(err))
	}
	_ = flusher
}

func (ts *TestServer) handleResponses(c *gin.Context) {
	var req struct {
		Model  string      `json:"model"`
		Input  interface{} `json:"input"`
		Stream bool        `json:"stream,omitempty"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request: " + err.Error()})
		return
	}

	provReq := &providers.ResponsesRequest{
		Model:  req.Model,
		Input:  req.Input,
		Stream: req.Stream,
	}

	key := &keypool.Key{APIKey: "mock-key"}

	if req.Stream {
		ts.handleResponsesStream(c, provReq, key)
	} else {
		ts.handleResponsesNonStream(c, provReq, key)
	}
}

func (ts *TestServer) handleResponsesNonStream(c *gin.Context, req *providers.ResponsesRequest, key *keypool.Key) {
	resp, err := ts.mockProv.Responses(c.Request.Context(), key, req)
	if err != nil {
		ts.handleProviderError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

func (ts *TestServer) handleResponsesStream(c *gin.Context, req *providers.ResponsesRequest, key *keypool.Key) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	err := ts.mockProv.ResponsesStream(c.Request.Context(), key, req, c.Writer)
	if err != nil {
		ts.logger.Error("Responses stream error", zap.Error(err))
	}
}

func (ts *TestServer) handleGetResponse(c *gin.Context) {
	responseID := c.Param("response_id")
	key := &keypool.Key{APIKey: "mock-key"}

	resp, err := ts.mockProv.GetResponse(c.Request.Context(), key, responseID)
	if err != nil {
		ts.handleProviderError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

func (ts *TestServer) handleMessages(c *gin.Context) {
	var req struct {
		Model      string        `json:"model"`
		Messages   []interface{} `json:"messages"`
		MaxTokens  int           `json:"max_tokens"`
		Temperature *float64     `json:"temperature,omitempty"`
		Stream     bool          `json:"stream,omitempty"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request: " + err.Error()})
		return
	}

	provReq := &providers.MessagesRequest{
		Model:       req.Model,
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
		Stream:      req.Stream,
	}

	for _, m := range req.Messages {
		if msgMap, ok := m.(map[string]interface{}); ok {
			role, _ := msgMap["role"].(string)
			content := msgMap["content"]
			provReq.Messages = append(provReq.Messages, providers.AnthropicMessage{
				Role:    role,
				Content: content,
			})
		}
	}

	key := &keypool.Key{APIKey: "mock-key"}

	if req.Stream {
		ts.handleMessagesStream(c, provReq, key)
	} else {
		ts.handleMessagesNonStream(c, provReq, key)
	}
}

func (ts *TestServer) handleMessagesNonStream(c *gin.Context, req *providers.MessagesRequest, key *keypool.Key) {
	resp, err := ts.mockProv.Messages(c.Request.Context(), key, req)
	if err != nil {
		ts.handleProviderError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

func (ts *TestServer) handleMessagesStream(c *gin.Context, req *providers.MessagesRequest, key *keypool.Key) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	err := ts.mockProv.MessagesStream(c.Request.Context(), key, req, c.Writer)
	if err != nil {
		ts.logger.Error("Messages stream error", zap.Error(err))
	}
}

func (ts *TestServer) handleEmbeddings(c *gin.Context) {
	var req struct {
		Model string      `json:"model"`
		Input interface{} `json:"input"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request: " + err.Error()})
		return
	}

	provReq := &providers.EmbeddingsRequest{
		Model: req.Model,
		Input: req.Input,
	}

	key := &keypool.Key{APIKey: "mock-key"}

	resp, err := ts.mockProv.Embeddings(c.Request.Context(), key, provReq)
	if err != nil {
		ts.handleProviderError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

func (ts *TestServer) handleProviderError(c *gin.Context, err error) {
	errMsg := err.Error()
	status := http.StatusInternalServerError

	if strings.Contains(errMsg, "timeout") || strings.Contains(errMsg, "context deadline") {
		status = http.StatusGatewayTimeout
	} else if strings.Contains(errMsg, "exhausted") {
		status = http.StatusServiceUnavailable
	} else if strings.Contains(errMsg, "partition") {
		status = http.StatusBadGateway
	}

	c.JSON(status, gin.H{"error": errMsg})
}

// URL returns the server URL
func (ts *TestServer) URL() string {
	return ts.server.URL
}

// Close closes the test server
func (ts *TestServer) Close() {
	ts.server.Close()
}