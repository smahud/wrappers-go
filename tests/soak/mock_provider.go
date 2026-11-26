package soak

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/providers"
	"go.uber.org/zap"
)

// MockProviderConfig configures the mock provider behavior
type MockProviderConfig struct {
	// Latency simulation
	MinLatency    time.Duration
	MaxLatency    time.Duration
	ErrorRate     float64 // 0.0 to 1.0
	TimeoutRate   float64 // 0.0 to 1.0

	// Capacity limits
	MaxConcurrent int
	MaxTokens     int

	// Failure injection
	InjectErrors       bool
	InjectTimeouts     bool
	InjectKeyExhaustion bool
	InjectNetworkPartition bool

	// Streaming behavior
	StreamChunkSize  int
	StreamChunkDelay time.Duration

	// Response content
	ResponsePrefix string
}

// MockProvider implements providers.Provider for testing
type MockProvider struct {
	name       string
	logger     *zap.Logger
	config     MockProviderConfig

	// Metrics
	requestCount     atomic.Int64
	errorCount       atomic.Int64
	timeoutCount     atomic.Int64
	activeRequests   atomic.Int64
	totalLatency     atomic.Int64 // nanoseconds

	// Concurrency control
	semaphore chan struct{}

	// Failure injection state
	failureMu       sync.RWMutex
	currentFailures map[string]bool
	keyExhausted    atomic.Bool
	partitionActive atomic.Bool

	// For tracking discovery calls
	discoveryCalls  atomic.Int64
}

// NewMockProvider creates a new mock provider for testing
func NewMockProvider(name string, logger *zap.Logger, cfg MockProviderConfig) *MockProvider {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 100
	}
	if cfg.MinLatency <= 0 {
		cfg.MinLatency = 10 * time.Millisecond
	}
	if cfg.MaxLatency <= 0 {
		cfg.MaxLatency = 100 * time.Millisecond
	}
	if cfg.StreamChunkSize <= 0 {
		cfg.StreamChunkSize = 10
	}
	if cfg.StreamChunkDelay <= 0 {
		cfg.StreamChunkDelay = 5 * time.Millisecond
	}
	if cfg.ResponsePrefix == "" {
		cfg.ResponsePrefix = "Mock response: "
	}

	return &MockProvider{
		name:            name,
		logger:          logger.Named("mock").Named(name),
		config:          cfg,
		semaphore:       make(chan struct{}, cfg.MaxConcurrent),
		currentFailures: make(map[string]bool),
	}
}

func (p *MockProvider) Name() string { return p.name }

func (p *MockProvider) Capabilities() map[string]interface{} {
	return map[string]interface{}{
		"chat":           true,
		"responses":      true,
		"messages":       true,
		"embeddings":     true,
		"streaming":      true,
		"max_concurrent": p.config.MaxConcurrent,
		"mock":           true,
	}
}

func (p *MockProvider) UpdateConfig(cfg *config.ProviderConfig) error {
	p.failureMu.Lock()
	defer p.failureMu.Unlock()

	// Update concurrency limit if changed
	if cfg.ConcurrencyLimit > 0 && cfg.ConcurrencyLimit != p.config.MaxConcurrent {
		p.config.MaxConcurrent = cfg.ConcurrencyLimit
		newSem := make(chan struct{}, cfg.ConcurrencyLimit)
		// Drain old semaphore
		for {
			select {
			case <-p.semaphore:
			default:
				p.semaphore = newSem
				goto done
			}
		}
	done:
	}
	return nil
}

// acquireSlot acquires a concurrency slot with a timeout to prevent blocking
func (p *MockProvider) acquireSlot(ctx context.Context) error {
	select {
	case p.semaphore <- struct{}{}:
		p.activeRequests.Add(1)
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Second):
		// Fail if can't acquire slot within request timeout
		return fmt.Errorf("semaphore acquire timeout")
	}
}

// releaseSlot releases a concurrency slot
func (p *MockProvider) releaseSlot() {
	<-p.semaphore
	p.activeRequests.Add(-1)
}

// simulateLatency simulates network/processing latency
func (p *MockProvider) simulateLatency(ctx context.Context) error {
	latency := p.config.MinLatency
	if p.config.MaxLatency > p.config.MinLatency {
		latency += time.Duration(rand.Int63n(int64(p.config.MaxLatency - p.config.MinLatency)))
	}

	start := time.Now()
	select {
	case <-time.After(latency):
		p.totalLatency.Add(int64(time.Since(start)))
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// shouldError returns true if an error should be injected
func (p *MockProvider) shouldError() bool {
	if !p.config.InjectErrors {
		return false
	}
	return rand.Float64() < p.config.ErrorRate
}

// shouldTimeout returns true if a timeout should be injected
func (p *MockProvider) shouldTimeout() bool {
	if !p.config.InjectTimeouts {
		return false
	}
	return rand.Float64() < p.config.TimeoutRate
}

// checkKeyExhaustion checks if key exhaustion is injected
func (p *MockProvider) checkKeyExhaustion() error {
	if !p.config.InjectKeyExhaustion {
		return nil
	}
	if p.keyExhausted.Load() {
		return fmt.Errorf("all keys exhausted")
	}
	// Randomly exhaust keys
	if rand.Float64() < 0.01 { // 1% chance per request
		p.keyExhausted.Store(true)
		return fmt.Errorf("all keys exhausted")
	}
	return nil
}

// checkNetworkPartition checks if network partition is active
func (p *MockProvider) checkNetworkPartition() error {
	if !p.config.InjectNetworkPartition {
		return nil
	}
	if p.partitionActive.Load() {
		return fmt.Errorf("network partition: upstream unreachable")
	}
	// Randomly trigger partition
	if rand.Float64() < 0.005 { // 0.5% chance per request
		p.partitionActive.Store(true)
		// Auto-recover after 10-30 seconds
		go func() {
			time.Sleep(time.Duration(10+rand.Intn(20)) * time.Second)
			p.partitionActive.Store(false)
		}()
		return fmt.Errorf("network partition: upstream unreachable")
	}
	return nil
}

func (p *MockProvider) ChatCompletions(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
		return nil, err
	}
	defer p.releaseSlot()

	if err := p.checkKeyExhaustion(); err != nil {
		p.errorCount.Add(1)
		return nil, err
	}
	if err := p.checkNetworkPartition(); err != nil {
		p.errorCount.Add(1)
		return nil, err
	}
	if p.shouldTimeout() {
		p.timeoutCount.Add(1)
		select {
		case <-time.After(30 * time.Second):
			return nil, fmt.Errorf("request timeout")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if p.shouldError() {
		p.errorCount.Add(1)
		return nil, fmt.Errorf("simulated upstream error")
	}

	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	// Generate response
	content := fmt.Sprintf("%sChat completion for model %s with %d messages",
		p.config.ResponsePrefix, req.Model, len(req.Messages))

	return &providers.ChatCompletionResponse{
		ID:      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   req.Model,
		Choices: []providers.ChatChoice{
			{
				Index: 0,
				Message: providers.ChatMessage{
					Role:    "assistant",
					Content: content,
				},
				FinishReason: "stop",
			},
		},
		Usage: &providers.Usage{
			PromptTokens:     100,
			CompletionTokens: 50,
			TotalTokens:      150,
		},
	}, nil
}

func (p *MockProvider) ChatCompletionsStream(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest, w http.ResponseWriter) error {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
		return err
	}
	defer p.releaseSlot()

	if err := p.checkKeyExhaustion(); err != nil {
		p.errorCount.Add(1)
		return err
	}
	if err := p.checkNetworkPartition(); err != nil {
		p.errorCount.Add(1)
		return err
	}
	if p.shouldTimeout() {
		p.timeoutCount.Add(1)
		select {
		case <-time.After(30 * time.Second):
			return fmt.Errorf("request timeout")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if p.shouldError() {
		p.errorCount.Add(1)
		return fmt.Errorf("simulated upstream error")
	}

	// Set SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming not supported")
	}

	// Stream response in chunks
	responseText := fmt.Sprintf("%sStreaming chat completion for model %s", p.config.ResponsePrefix, req.Model)
	words := strings.Fields(responseText)

	for i, word := range words {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		chunk := fmt.Sprintf(`{"id":"chatcmpl-%d","object":"chat.completion.chunk","created":%d,"model":"%s","choices":[{"index":0,"delta":{"content":"%s "},"finish_reason":null}]}`,
			time.Now().UnixNano(), time.Now().Unix(), req.Model, word)

		if _, err := fmt.Fprintf(w, "data: %s\n\n", chunk); err != nil {
			return err
		}
		flusher.Flush()

		// Delay between chunks
		select {
		case <-time.After(p.config.StreamChunkDelay):
		case <-ctx.Done():
			return ctx.Err()
		}

		// Simulate latency for first chunk
		if i == 0 {
			if err := p.simulateLatency(ctx); err != nil {
				return err
			}
		}
	}

	// Final chunk
	finalChunk := fmt.Sprintf(`{"id":"chatcmpl-%d","object":"chat.completion.chunk","created":%d,"model":"%s","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		time.Now().UnixNano(), time.Now().Unix(), req.Model)
	fmt.Fprintf(w, "data: %s\n\n", finalChunk)
	fmt.Fprintf(w, "data: [DONE]\n\n")
	flusher.Flush()

	return nil
}

func (p *MockProvider) Responses(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest) (*providers.ResponsesResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return nil, err
	}

	if err := p.checkKeyExhaustion(); err != nil {
		p.errorCount.Add(1)
		return nil, err
	}
	if err := p.checkNetworkPartition(); err != nil {
		p.errorCount.Add(1)
		return nil, err
	}
	if p.shouldTimeout() {
		p.timeoutCount.Add(1)
		select {
		case <-time.After(30 * time.Second):
			return nil, fmt.Errorf("request timeout")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if p.shouldError() {
		p.errorCount.Add(1)
		return nil, fmt.Errorf("simulated upstream error")
	}

	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	content := fmt.Sprintf("%sResponse for model %s", p.config.ResponsePrefix, req.Model)

	return &providers.ResponsesResponse{
		ID:        fmt.Sprintf("resp-%d", time.Now().UnixNano()),
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     req.Model,
		Output: []providers.ResponseOutput{
			{
				Type:    "message",
				ID:      fmt.Sprintf("msg-%d", time.Now().UnixNano()),
				Status:  "completed",
				Role:    "assistant",
				Content: content,
			},
		},
		Usage: &providers.Usage{
			PromptTokens:     100,
			CompletionTokens: 50,
			TotalTokens:      150,
		},
		Status: "completed",
	}, nil
}

func (p *MockProvider) ResponsesStream(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest, w http.ResponseWriter) error {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return err
	}

	if err := p.checkKeyExhaustion(); err != nil {
		p.errorCount.Add(1)
		return err
	}
	if err := p.checkNetworkPartition(); err != nil {
		p.errorCount.Add(1)
		return err
	}
	if p.shouldTimeout() {
		p.timeoutCount.Add(1)
		select {
		case <-time.After(30 * time.Second):
			return fmt.Errorf("request timeout")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if p.shouldError() {
		p.errorCount.Add(1)
		return fmt.Errorf("simulated upstream error")
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming not supported")
	}

	// Send response.created event
	createdEvent := fmt.Sprintf(`{"type":"response.created","response":{"id":"resp-%d","object":"response","created_at":%d,"model":"%s","output":[],"status":"in_progress"}}`,
		time.Now().UnixNano(), time.Now().Unix(), req.Model)
	fmt.Fprintf(w, "event: response.created\ndata: %s\n\n", createdEvent)
	flusher.Flush()

	if err := p.simulateLatency(ctx); err != nil {
		return err
	}

	// Stream output
	responseText := fmt.Sprintf("%sStreaming response for model %s", p.config.ResponsePrefix, req.Model)
	words := strings.Fields(responseText)

	for _, word := range words {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		outputEvent := fmt.Sprintf(`{"type":"response.output_text.delta","delta":"%s "}`, word)
		fmt.Fprintf(w, "event: response.output_text.delta\ndata: %s\n\n", outputEvent)
		flusher.Flush()

		select {
		case <-time.After(p.config.StreamChunkDelay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	// Final events
	completedEvent := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp-%d","object":"response","created_at":%d,"model":"%s","status":"completed"}}`,
		time.Now().UnixNano(), time.Now().Unix(), req.Model)
	fmt.Fprintf(w, "event: response.completed\ndata: %s\n\n", completedEvent)
	flusher.Flush()

	return nil
}

func (p *MockProvider) GetResponse(ctx context.Context, key *keypool.Key, responseID string) (*providers.ResponsesResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return nil, err
	}

	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	return &providers.ResponsesResponse{
		ID:        responseID,
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     "mock-model",
		Output: []providers.ResponseOutput{
			{
				Type:    "message",
				Role:    "assistant",
				Content: "Retrieved response",
			},
		},
		Status: "completed",
	}, nil
}

func (p *MockProvider) DeleteResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return err
	}
	return p.simulateLatency(ctx)
}

func (p *MockProvider) CancelResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return err
	}
	return p.simulateLatency(ctx)
}

func (p *MockProvider) Messages(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest) (*providers.MessagesResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return nil, err
	}

	if err := p.checkKeyExhaustion(); err != nil {
		p.errorCount.Add(1)
		return nil, err
	}
	if err := p.checkNetworkPartition(); err != nil {
		p.errorCount.Add(1)
		return nil, err
	}
	if p.shouldTimeout() {
		p.timeoutCount.Add(1)
		select {
		case <-time.After(30 * time.Second):
			return nil, fmt.Errorf("request timeout")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if p.shouldError() {
		p.errorCount.Add(1)
		return nil, fmt.Errorf("simulated upstream error")
	}

	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	content := fmt.Sprintf("%sAnthropic message for model %s", p.config.ResponsePrefix, req.Model)

	return &providers.MessagesResponse{
		ID:      fmt.Sprintf("msg-%d", time.Now().UnixNano()),
		Type:    "message",
		Role:    "assistant",
		Content: []providers.AnthropicContent{{Type: "text", Text: content}},
		Model:   req.Model,
		StopReason: "end_turn",
		Usage: &providers.Usage{
			PromptTokens:     100,
			CompletionTokens: 50,
			TotalTokens:      150,
		},
	}, nil
}

func (p *MockProvider) MessagesStream(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest, w http.ResponseWriter) error {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return err
	}

	if err := p.checkKeyExhaustion(); err != nil {
		p.errorCount.Add(1)
		return err
	}
	if err := p.checkNetworkPartition(); err != nil {
		p.errorCount.Add(1)
		return err
	}
	if p.shouldTimeout() {
		p.timeoutCount.Add(1)
		select {
		case <-time.After(30 * time.Second):
			return fmt.Errorf("request timeout")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if p.shouldError() {
		p.errorCount.Add(1)
		return fmt.Errorf("simulated upstream error")
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming not supported")
	}

	// Send message_start
	startEvent := fmt.Sprintf(`{"type":"message_start","message":{"id":"msg-%d","type":"message","role":"assistant","content":[],"model":"%s","stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":100,"output_tokens":0}}}`,
		time.Now().UnixNano(), req.Model)
	fmt.Fprintf(w, "event: message_start\ndata: %s\n\n", startEvent)
	flusher.Flush()

	if err := p.simulateLatency(ctx); err != nil {
		return err
	}

	// Stream content
	responseText := fmt.Sprintf("%sStreaming Anthropic message for model %s", p.config.ResponsePrefix, req.Model)
	words := strings.Fields(responseText)

	for _, word := range words {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		deltaEvent := fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"%s "}}`, word)
		fmt.Fprintf(w, "event: content_block_delta\ndata: %s\n\n", deltaEvent)
		flusher.Flush()

		select {
		case <-time.After(p.config.StreamChunkDelay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	// Final events
	stopEvent := `{"type":"content_block_stop","index":0}`
	fmt.Fprintf(w, "event: content_block_stop\ndata: %s\n\n", stopEvent)
	flusher.Flush()

	messageDelta := fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":%d}}`, len(words))
	fmt.Fprintf(w, "event: message_delta\ndata: %s\n\n", messageDelta)
	flusher.Flush()

	fmt.Fprintf(w, "event: message_stop\ndata: {}\n\n")
	flusher.Flush()

	return nil
}

func (p *MockProvider) CountTokens(ctx context.Context, key *keypool.Key, req *providers.CountTokensRequest) (*providers.CountTokensResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return nil, err
	}

	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	return &providers.CountTokensResponse{InputTokens: 100}, nil
}

func (p *MockProvider) Embeddings(ctx context.Context, key *keypool.Key, req *providers.EmbeddingsRequest) (*providers.EmbeddingsResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return nil, err
	}

	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	// Generate mock embeddings
	var inputs []string
	if s, ok := req.Input.(string); ok {
		inputs = []string{s}
	} else if arr, ok := req.Input.([]interface{}); ok {
		for _, v := range arr {
			if s, ok := v.(string); ok {
				inputs = append(inputs, s)
			}
		}
	}

	data := make([]providers.EmbeddingData, len(inputs))
	for i := range inputs {
		embedding := make([]float64, 1536)
		for j := range embedding {
			embedding[j] = rand.Float64() * 2 - 1 // -1 to 1
		}
		data[i] = providers.EmbeddingData{
			Object:    "embedding",
			Embedding: embedding,
			Index:     i,
		}
	}

	return &providers.EmbeddingsResponse{
		Object: "list",
		Data:   data,
		Model:  req.Model,
		Usage:  &providers.Usage{PromptTokens: len(inputs) * 10, TotalTokens: len(inputs) * 10},
	}, nil
}

func (p *MockProvider) Rerank(ctx context.Context, key *keypool.Key, req *providers.RerankRequest) (*providers.RerankResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return nil, err
	}
	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	results := make([]providers.RerankResult, len(req.Documents))
	for i := range req.Documents {
		results[i] = providers.RerankResult{
			Index:          i,
			RelevanceScore: rand.Float64(),
			Document:       req.Documents[i],
		}
	}

	return &providers.RerankResponse{Results: results}, nil
}

func (p *MockProvider) ImagesGenerations(ctx context.Context, key *keypool.Key, req *providers.ImagesGenerationsRequest) (*providers.ImagesGenerationsResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return nil, err
	}
	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	n := 1
	if req.N != nil {
		n = *req.N
	}

	data := make([]providers.ImageData, n)
	for i := range data {
		data[i] = providers.ImageData{
			URL: fmt.Sprintf("https://mock.example.com/image-%d.png", time.Now().UnixNano()+int64(i)),
		}
	}

	return &providers.ImagesGenerationsResponse{
		Created: time.Now().Unix(),
		Data:    data,
	}, nil
}

func (p *MockProvider) ImagesEdits(ctx context.Context, key *keypool.Key, req *providers.ImagesEditsRequest) (*providers.ImagesEditsResponse, error) {
	return p.ImagesGenerations(ctx, key, &providers.ImagesGenerationsRequest{Prompt: req.Prompt, N: req.N, Size: req.Size, ResponseFormat: req.ResponseFormat, User: req.User})
}

func (p *MockProvider) ImagesVariations(ctx context.Context, key *keypool.Key, req *providers.ImagesVariationsRequest) (*providers.ImagesVariationsResponse, error) {
	return p.ImagesGenerations(ctx, key, &providers.ImagesGenerationsRequest{N: req.N, Size: req.Size, ResponseFormat: req.ResponseFormat, User: req.User})
}

func (p *MockProvider) Ranking(ctx context.Context, key *keypool.Key, req *providers.RankingRequest) (*providers.RankingResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return nil, err
	}
	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	results := make([]providers.RankingResult, len(req.Passages))
	for i := range req.Passages {
		results[i] = providers.RankingResult{
			Index:          i,
			RelevanceScore: rand.Float64(),
			Passage:        req.Passages[i],
		}
	}

	return &providers.RankingResponse{Results: results}, nil
}

func (p *MockProvider) Engines(ctx context.Context, key *keypool.Key) (*providers.EnginesResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return nil, err
	}
	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	return &providers.EnginesResponse{
		Data: []providers.EngineInfo{
			{ID: "mock-engine-1", Object: "engine", OwnedBy: "mock", Ready: true},
		},
	}, nil
}

func (p *MockProvider) Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return err
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming not supported")
	}

	// Send periodic events
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for i := 0; i < 10; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			event := fmt.Sprintf(`{"type":"mock.event","data":{"index":%d,"timestamp":%d}}`, i, time.Now().Unix())
			fmt.Fprintf(w, "event: mock.event\ndata: %s\n\n", event)
			flusher.Flush()
		}
	}

	return nil
}

func (p *MockProvider) Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error) {
	p.requestCount.Add(1)
	p.discoveryCalls.Add(1)
	defer p.releaseSlot()

	if err := p.acquireSlot(ctx); err != nil {
		return nil, err
	}
	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	return map[string]interface{}{
		"data": []map[string]interface{}{
			{"id": "mock-model-1", "name": "Mock Model 1"},
			{"id": "mock-model-2", "name": "Mock Model 2"},
		},
	}, nil
}

func (p *MockProvider) OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *providers.OpenRouterCreateKeyRequest) (*providers.OpenRouterKeyResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return nil, err
	}
	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	return &providers.OpenRouterKeyResponse{
		Key:       fmt.Sprintf("sk-mock-%d", time.Now().UnixNano()),
		Name:      req.Name,
		Label:     req.Label,
		Limit:     1000,
		RateLimit: 100,
		Models:    req.Models,
		CreatedAt: time.Now().Format(time.RFC3339),
		Hash:      fmt.Sprintf("hash-%d", time.Now().UnixNano()),
	}, nil
}

func (p *MockProvider) OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*providers.OpenRouterListKeysResponse, error) {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return nil, err
	}
	if err := p.simulateLatency(ctx); err != nil {
		return nil, err
	}

	return &providers.OpenRouterListKeysResponse{
		Data: []providers.OpenRouterKeyResponse{
			{Key: "sk-mock-1", Name: "Test Key 1", Limit: 1000, RateLimit: 100},
		},
	}, nil
}

func (p *MockProvider) OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return err
	}
	return p.simulateLatency(ctx)
}

func (p *MockProvider) MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error {
	p.requestCount.Add(1)

	if err := p.acquireSlot(ctx); err != nil {
	defer p.releaseSlot()
		return err
	}
	if err := p.simulateLatency(ctx); err != nil {
		return err
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"jsonrpc":"2.0","result":{}}`))
	return nil
}

// GetMetrics returns current provider metrics
func (p *MockProvider) GetMetrics() MockProviderMetrics {
	return MockProviderMetrics{
		RequestCount:   p.requestCount.Load(),
		ErrorCount:     p.errorCount.Load(),
		TimeoutCount:   p.timeoutCount.Load(),
		ActiveRequests: p.activeRequests.Load(),
		AvgLatencyNs:   p.getAvgLatency(),
		DiscoveryCalls: p.discoveryCalls.Load(),
	}
}

func (p *MockProvider) getAvgLatency() int64 {
	count := p.requestCount.Load()
	if count == 0 {
		return 0
	}
	return p.totalLatency.Load() / count
}

// MockProviderMetrics holds metrics for the mock provider
type MockProviderMetrics struct {
	RequestCount   int64
	ErrorCount     int64
	TimeoutCount   int64
	ActiveRequests int64
	AvgLatencyNs   int64
	DiscoveryCalls int64
}

// ResetMetrics resets all metrics counters
func (p *MockProvider) ResetMetrics() {
	p.requestCount.Store(0)
	p.errorCount.Store(0)
	p.timeoutCount.Store(0)
	p.totalLatency.Store(0)
	p.discoveryCalls.Store(0)
}

// SetKeyExhausted sets the key exhaustion state
func (p *MockProvider) SetKeyExhausted(exhausted bool) {
	p.keyExhausted.Store(exhausted)
}

// SetNetworkPartition sets the network partition state
func (p *MockProvider) SetNetworkPartition(active bool) {
	p.partitionActive.Store(active)
}

// InjectFailure injects a specific failure type
func (p *MockProvider) InjectFailure(failureType string, enabled bool) {
	p.failureMu.Lock()
	defer p.failureMu.Unlock()
	p.currentFailures[failureType] = enabled
}