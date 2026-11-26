package soak

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/providers"
	"go.uber.org/zap"
)

// getEnvDuration gets a duration from environment variable
func getEnvDuration(key string, defaultVal time.Duration) time.Duration {
	if val := os.Getenv(key); val != "" {
		if d, err := time.ParseDuration(val); err == nil {
			return d
		}
	}
	return defaultVal
}

// getEnvInt gets an int from environment variable
func getEnvInt(key string, defaultVal int) int {
	if val := os.Getenv(key); val != "" {
		if i, err := strconv.Atoi(val); err == nil {
			return i
		}
	}
	return defaultVal
}

// getEnvBool gets a bool from environment variable
func getEnvBool(key string, defaultVal bool) bool {
	if val := os.Getenv(key); val != "" {
		return val == "1" || val == "true"
	}
	return defaultVal
}

// DirectSoakTestRunner runs soak test directly against mock provider (no HTTP)
type DirectSoakTestRunner struct {
	config  SoakTestConfig
	metrics *SoakMetrics
	mockProv *MockProvider

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewDirectSoakTestRunner creates a new direct soak test runner
func NewDirectSoakTestRunner(t *testing.T, cfg SoakTestConfig) (*DirectSoakTestRunner, error) {
	if cfg.Duration < cfg.MinDuration {
		cfg.Duration = cfg.MinDuration
		t.Logf("Duration increased to minimum: %v", cfg.MinDuration)
	}

	logger, err := zap.NewDevelopment()
	if err != nil {
		return nil, fmt.Errorf("failed to create logger: %w", err)
	}

	mockCfg := MockProviderConfig{
		MinLatency:             5 * time.Millisecond,
		MaxLatency:             50 * time.Millisecond,
		ErrorRate:              0, // Disable error injection for basic test
		TimeoutRate:            0, // Disable timeout injection (30s sleeps block semaphore)
		MaxConcurrent:          cfg.Concurrency * 20, // Very large semaphore
		InjectErrors:           false, // Disable error injection for basic test
		InjectTimeouts:         false, // Disable timeout injection
		InjectKeyExhaustion:    false, // Disable key exhaustion for basic test
		InjectNetworkPartition: false, // Disable network partition for basic test
		StreamChunkSize:        10,
		StreamChunkDelay:       5 * time.Millisecond,
		ResponsePrefix:         "Soak test response: ",
	}
	mockProv := NewMockProvider("mock", logger, mockCfg)

	ctx, cancel := context.WithCancel(context.Background())

	runner := &DirectSoakTestRunner{
		config:   cfg,
		metrics:  &SoakMetrics{StartTime: time.Now()},
		mockProv: mockProv,
		ctx:      ctx,
		cancel:   cancel,
	}

	runner.metrics.EndpointMetrics = make(map[string]*EndpointMetric)
	runner.metrics.ErrorsByType = make(map[string]int64)

	endpoints := []string{
		"chat_completions",
		"chat_streaming",
		"responses",
		"responses_streaming",
		"messages",
		"messages_streaming",
		"embeddings",
	}
	for _, ep := range endpoints {
		runner.metrics.EndpointMetrics[ep] = &EndpointMetric{Name: ep}
	}

	return runner, nil
}

// Run executes the direct soak test
func (r *DirectSoakTestRunner) Run() *SoakMetrics {
	r.mockProv.GetMetrics() // Reset metrics

	r.wg.Add(1)
	go r.monitorResources()

	r.wg.Add(1)
	go r.reportMetrics()

	if r.config.EnableFailureInjection {
		r.wg.Add(1)
		go r.injectFailures()
	}

	r.wg.Add(r.config.Concurrency)
	for i := 0; i < r.config.Concurrency; i++ {
		go r.requestWorker(i)
	}

	time.Sleep(r.config.Duration)

	r.cancel()

	// Wait for workers with timeout
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		// All workers finished
	case <-time.After(10 * time.Second):
		fmt.Println("WARNING: Workers did not finish within timeout")
	}

	r.collectFinalMetrics()
	return r.metrics
}

func (r *DirectSoakTestRunner) monitorResources() {
	defer r.wg.Done()

	ticker := time.NewTicker(r.config.MetricsInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			var m runtime.MemStats
			runtime.ReadMemStats(&m)

			sample := ResourceSample{
				Timestamp:       time.Now(),
				Goroutines:      runtime.NumGoroutine(),
				HeapAlloc:       m.HeapAlloc,
				HeapSys:         m.HeapSys,
				HeapIdle:        m.HeapIdle,
				HeapInuse:       m.HeapInuse,
				StackInuse:      m.StackInuse,
				StackSys:        m.StackSys,
				Mallocs:         m.Mallocs,
				Frees:           m.Frees,
				GCCount:         m.NumGC,
				GCPauseTotalNs:  m.PauseTotalNs,
				NumFD:           countFDs(),
				CPUTimeSec:      float64(m.PauseTotalNs) / 1e9,
			}

			r.metrics.resourceMu.Lock()
			r.metrics.ResourceSamples = append(r.metrics.ResourceSamples, sample)
			r.metrics.resourceMu.Unlock()
		}
	}
}

func (r *DirectSoakTestRunner) reportMetrics() {
	defer r.wg.Done()

	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			total := r.metrics.TotalRequests.Load()
			success := r.metrics.SuccessfulRequests.Load()
			failed := r.metrics.FailedRequests.Load()
			goroutines := runtime.NumGoroutine()

			r.mockProv.GetMetrics() // Log provider metrics
			_ = goroutines
			_ = success
			_ = failed
			_ = total
		}
	}
}

func (r *DirectSoakTestRunner) injectFailures() {
	defer r.wg.Done()

	ticker := time.NewTicker(r.config.FailureInjectionConfig.InjectInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			if rand.Float64() < 0.3 {
				r.mockProv.SetKeyExhausted(true)
				time.Sleep(time.Duration(5+rand.Intn(10)) * time.Second)
				r.mockProv.SetKeyExhausted(false)
			}
			if rand.Float64() < 0.2 {
				r.mockProv.SetNetworkPartition(true)
				time.Sleep(time.Duration(5+rand.Intn(15)) * time.Second)
				r.mockProv.SetNetworkPartition(false)
			}
			newErrorRate := r.config.FailureInjectionConfig.ErrorRate * (0.5 + rand.Float64())
			r.mockProv.config.ErrorRate = newErrorRate
		}
	}
}

func (r *DirectSoakTestRunner) requestWorker(workerID int) {
	defer r.wg.Done()

	rampDelay := time.Duration(workerID) * r.config.RampUpDuration / time.Duration(r.config.Concurrency)
	select {
	case <-r.ctx.Done():
		return
	case <-time.After(rampDelay):
	}

	requestTicker := time.NewTicker(200 * time.Millisecond) // Conservative rate
	defer requestTicker.Stop()

	for {
		select {
		case <-r.ctx.Done():
			return
		case <-requestTicker.C:
			r.executeRandomRequest()
		}
	}
}

func (r *DirectSoakTestRunner) executeRandomRequest() {
	rnd := rand.Float64()
	cumulative := 0.0

	endpoints := []struct {
		name string
		fn   func() error
	}{
		{"chat_completions", r.executeChatCompletion},
		{"chat_streaming", r.executeChatStreaming},
		{"responses", r.executeResponse},
		{"responses_streaming", r.executeResponseStreaming},
		{"messages", r.executeMessage},
		{"messages_streaming", r.executeMessageStreaming},
		{"embeddings", r.executeEmbedding},
	}

	weights := []float64{
		r.config.RequestMix.ChatCompletions,
		r.config.RequestMix.ChatStreaming,
		r.config.RequestMix.Responses,
		r.config.RequestMix.ResponsesStreaming,
		r.config.RequestMix.Messages,
		r.config.RequestMix.MessagesStreaming,
		r.config.RequestMix.Embeddings,
	}

	for i, w := range weights {
		cumulative += w
		if rnd <= cumulative {
			start := time.Now()
			err := endpoints[i].fn()
			latency := time.Since(start).Nanoseconds()

			r.metrics.TotalRequests.Add(1)
			r.metrics.latenciesMu.Lock()
			r.metrics.latencies = append(r.metrics.latencies, latency)
			r.metrics.latenciesMu.Unlock()

			r.metrics.endpointMu.Lock()
			if ep, ok := r.metrics.EndpointMetrics[endpoints[i].name]; ok {
				ep.Record(latency, err != nil)
			}
			r.metrics.endpointMu.Unlock()

			if err != nil {
				r.metrics.FailedRequests.Add(1)
				r.recordError(err)
			} else {
				r.metrics.SuccessfulRequests.Add(1)
			}

			if err != nil && isTimeoutError(err) {
				r.metrics.TimeoutRequests.Add(1)
			}
			if err != nil && isCancellationError(err) {
				r.metrics.CancelledRequests.Add(1)
			}
			return
		}
	}

	r.executeChatCompletion()
}

func (r *DirectSoakTestRunner) executeChatCompletion() error {
	key := &keypool.Key{APIKey: "mock-key"}
	req := &providers.ChatCompletionRequest{
		Model:       "mock-model",
		Messages:    []providers.ChatMessage{{Role: "user", Content: "test"}},
		Temperature: ptrFloat64(0.7),
		MaxTokens:   ptrInt(100),
		Stream:      false,
	}

	// Add timeout to each request
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()

	_, err := r.mockProv.ChatCompletions(ctx, key, req)
	return err
}

func (r *DirectSoakTestRunner) executeChatStreaming() error {
	key := &keypool.Key{APIKey: "mock-key"}
	req := &providers.ChatCompletionRequest{
		Model:       "mock-model",
		Messages:    []providers.ChatMessage{{Role: "user", Content: "test"}},
		Temperature: ptrFloat64(0.7),
		MaxTokens:   ptrInt(100),
		Stream:      true,
	}

	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()

	// For streaming, we use a discard writer
	return r.mockProv.ChatCompletionsStream(ctx, key, req, &discardWriter{})
}

func (r *DirectSoakTestRunner) executeResponse() error {
	key := &keypool.Key{APIKey: "mock-key"}
	req := &providers.ResponsesRequest{
		Model:  "mock-model",
		Input:  "test input",
		Stream: false,
	}

	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()

	_, err := r.mockProv.Responses(ctx, key, req)
	return err
}

func (r *DirectSoakTestRunner) executeResponseStreaming() error {
	key := &keypool.Key{APIKey: "mock-key"}
	req := &providers.ResponsesRequest{
		Model:  "mock-model",
		Input:  "test input",
		Stream: true,
	}

	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()

	return r.mockProv.ResponsesStream(ctx, key, req, &discardWriter{})
}

func (r *DirectSoakTestRunner) executeMessage() error {
	key := &keypool.Key{APIKey: "mock-key"}
	req := &providers.MessagesRequest{
		Model:       "mock-model",
		MaxTokens:   100,
		Messages:    []providers.AnthropicMessage{{Role: "user", Content: "test"}},
		Temperature: ptrFloat64(0.7),
		Stream:      false,
	}

	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()

	_, err := r.mockProv.Messages(ctx, key, req)
	return err
}

func (r *DirectSoakTestRunner) executeMessageStreaming() error {
	key := &keypool.Key{APIKey: "mock-key"}
	req := &providers.MessagesRequest{
		Model:       "mock-model",
		MaxTokens:   100,
		Messages:    []providers.AnthropicMessage{{Role: "user", Content: "test"}},
		Temperature: ptrFloat64(0.7),
		Stream:      true,
	}

	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()

	return r.mockProv.MessagesStream(ctx, key, req, &discardWriter{})
}

func (r *DirectSoakTestRunner) executeEmbedding() error {
	key := &keypool.Key{APIKey: "mock-key"}
	req := &providers.EmbeddingsRequest{
		Model: "mock-model",
		Input: "test input",
	}

	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()

	_, err := r.mockProv.Embeddings(ctx, key, req)
	return err
}

func (r *DirectSoakTestRunner) recordError(err error) {
	errMsg := err.Error()
	errType := classifyError(errMsg)

	r.metrics.errorsMu.Lock()
	r.metrics.ErrorsByType[errType]++
	r.metrics.errorsMu.Unlock()
}

func (r *DirectSoakTestRunner) collectFinalMetrics() {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	r.metrics.resourceMu.Lock()
	r.metrics.ResourceSamples = append(r.metrics.ResourceSamples, ResourceSample{
		Timestamp:       time.Now(),
		Goroutines:      runtime.NumGoroutine(),
		HeapAlloc:       m.HeapAlloc,
		HeapSys:         m.HeapSys,
		HeapIdle:        m.HeapIdle,
		HeapInuse:       m.HeapInuse,
		StackInuse:      m.StackInuse,
		StackSys:        m.StackSys,
		Mallocs:         m.Mallocs,
		Frees:           m.Frees,
		GCCount:         m.NumGC,
		GCPauseTotalNs:  m.PauseTotalNs,
		NumFD:           countFDs(),
	})
	r.metrics.resourceMu.Unlock()

	mockMetrics := r.mockProv.GetMetrics()
	_ = mockMetrics
}

type discardWriter struct{}

func (d *discardWriter) Write(p []byte) (int, error) {
	return len(p), nil
}

func (d *discardWriter) Header() http.Header {
	return http.Header{}
}

func (d *discardWriter) WriteHeader(statusCode int) {}

func (d *discardWriter) Flush() {}

func ptrFloat64(f float64) *float64 { return &f }
func ptrInt(i int) *int { return &i }

// PrintSummary prints a summary of the direct soak test metrics
func (r *DirectSoakTestRunner) PrintSummary() {
	m := r.metrics

	fmt.Println("\n============================================================")
	fmt.Println("DIRECT SOAK TEST SUMMARY")
	fmt.Println("============================================================")
	fmt.Printf("Duration:           %v\n", time.Since(m.StartTime))
	fmt.Printf("Total Requests:     %d\n", m.TotalRequests.Load())
	fmt.Printf("Successful:         %d\n", m.SuccessfulRequests.Load())
	fmt.Printf("Failed:             %d\n", m.FailedRequests.Load())
	fmt.Printf("Timeouts:           %d\n", m.TimeoutRequests.Load())
	fmt.Printf("Cancelled:          %d\n", m.CancelledRequests.Load())

	if m.TotalRequests.Load() > 0 {
		successRate := float64(m.SuccessfulRequests.Load()) / float64(m.TotalRequests.Load()) * 100
		fmt.Printf("Success Rate:       %.2f%%\n", successRate)
	}

	// Latency percentiles
	m.latenciesMu.Lock()
	if len(m.latencies) > 0 {
		sorted := make([]int64, len(m.latencies))
		copy(sorted, m.latencies)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

		fmt.Printf("\nOverall Latency (ms):\n")
		fmt.Printf("  p50:  %d\n", percentile(sorted, 50)/1e6)
		fmt.Printf("  p95:  %d\n", percentile(sorted, 95)/1e6)
		fmt.Printf("  p99:  %d\n", percentile(sorted, 99)/1e6)
		fmt.Printf("  max:  %d\n", sorted[len(sorted)-1]/1e6)
	}
	m.latenciesMu.Unlock()

	// Per-endpoint metrics
	fmt.Printf("\nPer-Endpoint Metrics:\n")
	m.endpointMu.Lock()
	for _, ep := range m.EndpointMetrics {
		p50, p95, p99 := ep.GetPercentiles()
		errorRate := float64(0)
		if ep.RequestCount > 0 {
			errorRate = float64(ep.ErrorCount) / float64(ep.RequestCount) * 100
		}
		fmt.Printf("  %s: req=%d err=%d (%.2f%%) p50=%dms p95=%dms p99=%dms\n",
			ep.Name, ep.RequestCount, ep.ErrorCount, errorRate,
			p50/1e6, p95/1e6, p99/1e6)
	}
	m.endpointMu.Unlock()

	// Error breakdown
	fmt.Printf("\nError Breakdown:\n")
	m.errorsMu.Lock()
	for errType, count := range m.ErrorsByType {
		fmt.Printf("  %s: %d\n", errType, count)
	}
	m.errorsMu.Unlock()

	// Resource trends
	fmt.Printf("\nResource Trends:\n")
	m.resourceMu.Lock()
	if len(m.ResourceSamples) > 1 {
		first := m.ResourceSamples[0]
		last := m.ResourceSamples[len(m.ResourceSamples)-1]

		goroutineGrowth := last.Goroutines - first.Goroutines
		heapGrowthMB := float64(last.HeapInuse-first.HeapInuse) / 1024 / 1024
		fdGrowth := last.NumFD - first.NumFD

		fmt.Printf("  Goroutines: %d -> %d (delta: %+d)\n", first.Goroutines, last.Goroutines, goroutineGrowth)
		fmt.Printf("  Heap In-use: %.2f -> %.2f MB (delta: %+.2f MB)\n",
			float64(first.HeapInuse)/1024/1024, float64(last.HeapInuse)/1024/1024, heapGrowthMB)
		fmt.Printf("  File Descriptors: %d -> %d (delta: %+d)\n", first.NumFD, last.NumFD, fdGrowth)
		fmt.Printf("  GC Count: %d -> %d (delta: %d)\n", first.GCCount, last.GCCount, last.GCCount-first.GCCount)
		fmt.Printf("  GC Pause Total: %.2f -> %.2f ms\n",
			float64(first.GCPauseTotalNs)/1e6, float64(last.GCPauseTotalNs)/1e6)
	}
	m.resourceMu.Unlock()

	// Discovery calls
	fmt.Printf("\nDiscovery Calls (should be minimal on cached path): %d\n", m.DiscoveryCalls.Load())

	fmt.Println("============================================================")
}