package soak

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"
)

// Run executes the soak test
func (r *SoakTestRunner) Run() *SoakMetrics {
	r.logger.Info("Starting soak test",
		zap.Duration("duration", r.config.Duration),
		zap.Int("concurrency", r.config.Concurrency),
		zap.Duration("ramp_up", r.config.RampUpDuration))

	// Start resource monitoring
	r.wg.Add(1)
	go r.monitorResources()

	// Start metrics reporting
	r.wg.Add(1)
	go r.reportMetrics()

	// Start failure injection if enabled
	if r.config.EnableFailureInjection {
		r.wg.Add(1)
		go r.injectFailures()
	}

	// Start request workers
	r.wg.Add(r.config.Concurrency)
	for i := 0; i < r.config.Concurrency; i++ {
		go r.requestWorker(i)
	}

	// Wait for test duration
	time.Sleep(r.config.Duration)

	// Signal shutdown
	r.cancel()

	// Wait for all workers to finish
	r.wg.Wait()

	// Final metrics collection
	r.collectFinalMetrics()

	r.logger.Info("Soak test completed")
	return r.metrics
}

// monitorResources periodically collects resource metrics
func (r *SoakTestRunner) monitorResources() {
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

			// Count file descriptors (approximate)
			numFD := countFDs()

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
				NumFD:           numFD,
				CPUTimeSec:      float64(m.PauseTotalNs) / 1e9, // Approximation
			}

			r.metrics.resourceMu.Lock()
			r.metrics.ResourceSamples = append(r.metrics.ResourceSamples, sample)
			r.metrics.resourceMu.Unlock()
		}
	}
}

// reportMetrics periodically logs metrics
func (r *SoakTestRunner) reportMetrics() {
	defer r.wg.Done()

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			r.logCurrentMetrics()
		}
	}
}

// logCurrentMetrics logs current metrics snapshot
func (r *SoakTestRunner) logCurrentMetrics() {
	total := r.metrics.TotalRequests.Load()
	success := r.metrics.SuccessfulRequests.Load()
	failed := r.metrics.FailedRequests.Load()
	timeouts := r.metrics.TimeoutRequests.Load()
	cancelled := r.metrics.CancelledRequests.Load()
	activeStreams := r.metrics.CurrentStreams.Load()
	maxStreams := r.metrics.MaxConcurrentStreams.Load()
	discoveryCalls := r.metrics.DiscoveryCalls.Load()
	goroutines := runtime.NumGoroutine()

	r.logger.Info("Soak test progress",
		zap.Int64("total_requests", total),
		zap.Int64("successful", success),
		zap.Int64("failed", failed),
		zap.Int64("timeouts", timeouts),
		zap.Int64("cancelled", cancelled),
		zap.Int64("active_streams", activeStreams),
		zap.Int64("max_streams", maxStreams),
		zap.Int64("discovery_calls", discoveryCalls),
		zap.Int("goroutines", goroutines),
	)

	// Log per-endpoint metrics
	r.metrics.endpointMu.Lock()
	for _, ep := range r.metrics.EndpointMetrics {
		p50, p95, p99 := ep.GetPercentiles()
		r.logger.Info("Endpoint metrics",
			zap.String("endpoint", ep.Name),
			zap.Int64("requests", ep.RequestCount),
			zap.Int64("errors", ep.ErrorCount),
			zap.Int64("p50_ms", p50/1e6),
			zap.Int64("p95_ms", p95/1e6),
			zap.Int64("p99_ms", p99/1e6),
		)
	}
	r.metrics.endpointMu.Unlock()
}

// injectFailures periodically injects failures
func (r *SoakTestRunner) injectFailures() {
	defer r.wg.Done()

	ticker := time.NewTicker(r.config.FailureInjectionConfig.InjectInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			// Randomly toggle failure modes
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
			// Adjust error rates dynamically
			newErrorRate := r.config.FailureInjectionConfig.ErrorRate * (0.5 + rand.Float64())
			r.mockProv.config.ErrorRate = newErrorRate
		}
	}
}

// requestWorker runs requests for a single worker
func (r *SoakTestRunner) requestWorker(workerID int) {
	defer r.wg.Done()

	// Ramp up: stagger worker starts
	rampDelay := time.Duration(workerID) * r.config.RampUpDuration / time.Duration(r.config.Concurrency)
	select {
	case <-r.ctx.Done():
		return
	case <-time.After(rampDelay):
	}

	// Track request timing for rate limiting
	requestTicker := time.NewTicker(100 * time.Millisecond) // Base interval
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

// executeRandomRequest executes a random request based on the configured mix
func (r *SoakTestRunner) executeRandomRequest() {
	// Select request type based on mix
	rnd := rand.Float64()
	cumulative := 0.0

	endpoints := []struct {
		name string
		fn   func() error
	}{
		{"/v1/chat/completions", r.executeChatCompletion},
		{"/v1/chat/completions", r.executeChatCompletionStream},
		{"/v1/responses", r.executeResponse},
		{"/v1/responses", r.executeResponseStream},
		{"/v1/messages", r.executeMessage},
		{"/v1/messages", r.executeMessageStream},
		{"/v1/embeddings", r.executeEmbedding},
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

			// Record per-endpoint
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

			// Check if it was a timeout
			if err != nil && isTimeoutError(err) {
				r.metrics.TimeoutRequests.Add(1)
			}
			// Check if it was a cancellation
			if err != nil && isCancellationError(err) {
				r.metrics.CancelledRequests.Add(1)
			}
			return
		}
	}

	// Fallback
	r.executeChatCompletion()
}

// executeChatCompletion executes a non-streaming chat completion request
func (r *SoakTestRunner) executeChatCompletion() error {
	reqBody := map[string]interface{}{
		"model": "wrapper-mock/gpt-4",
		"messages": []map[string]string{
			{"role": "user", "content": "Hello, this is a soak test request"},
		},
		"temperature": 0.7,
		"max_tokens":  100,
		"stream":      false,
	}

	return r.makeRequest("POST", "/v1/chat/completions", reqBody, false)
}

// executeChatCompletionStream executes a streaming chat completion request
func (r *SoakTestRunner) executeChatCompletionStream() error {
	reqBody := map[string]interface{}{
		"model":       "wrapper-mock/gpt-4",
		"messages":    []map[string]string{{"role": "user", "content": "Stream test"}},
		"temperature": 0.7,
		"max_tokens":  100,
		"stream":      true,
	}

	return r.makeRequest("POST", "/v1/chat/completions", reqBody, true)
}

// executeResponse executes a non-streaming responses request
func (r *SoakTestRunner) executeResponse() error {
	reqBody := map[string]interface{}{
		"model":  "wrapper-mock/gpt-4",
		"input":  "Hello, this is a soak test",
		"stream": false,
	}

	return r.makeRequest("POST", "/v1/responses", reqBody, false)
}

// executeResponseStream executes a streaming responses request
func (r *SoakTestRunner) executeResponseStream() error {
	reqBody := map[string]interface{}{
		"model":  "wrapper-mock/gpt-4",
		"input":  "Stream test for responses",
		"stream": true,
	}

	return r.makeRequest("POST", "/v1/responses", reqBody, true)
}

// executeMessage executes a non-streaming messages request
func (r *SoakTestRunner) executeMessage() error {
	reqBody := map[string]interface{}{
		"model":      "wrapper-mock/claude-3",
		"max_tokens": 100,
		"messages":   []map[string]string{{"role": "user", "content": "Hello"}},
		"stream":     false,
	}

	return r.makeRequest("POST", "/v1/messages", reqBody, false)
}

// executeMessageStream executes a streaming messages request
func (r *SoakTestRunner) executeMessageStream() error {
	reqBody := map[string]interface{}{
		"model":      "wrapper-mock/claude-3",
		"max_tokens": 100,
		"messages":   []map[string]string{{"role": "user", "content": "Stream test"}},
		"stream":     true,
	}

	return r.makeRequest("POST", "/v1/messages", reqBody, true)
}

// executeEmbedding executes an embeddings request
func (r *SoakTestRunner) executeEmbedding() error {
	reqBody := map[string]interface{}{
		"model": "wrapper-mock/text-embedding-3-small",
		"input": "Soak test embedding",
	}

	return r.makeRequest("POST", "/v1/embeddings", reqBody, false)
}

// makeRequest makes an HTTP request to the test server
func (r *SoakTestRunner) makeRequest(method, path string, body map[string]interface{}, streaming bool) error {
	url := r.testServer.URL() + path

	jsonBody, err := json.Marshal(body)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(r.ctx, method, url, nil)
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer soak-test-token")
	req.Header.Set("Accept", "text/event-stream")

	if body != nil {
		req.Body = io.NopCloser(bytes.NewReader(jsonBody))
		req.ContentLength = int64(len(jsonBody))
	}

	start := time.Now()
	resp, err := r.client.Do(req)
	gatewayLatency := time.Since(start).Nanoseconds()

	if err != nil {
		return err
	}
	defer resp.Body.Close()

	// Record gateway-added latency
	r.metrics.gatewayLatenciesMu.Lock()
	r.metrics.gatewayLatencies = append(r.metrics.gatewayLatencies, gatewayLatency)
	r.metrics.gatewayLatenciesMu.Unlock()

	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, resp.Status)
	}

	// For streaming, read the response body
	if streaming {
		_, err = io.Copy(io.Discard, resp.Body)
		if err != nil {
			return err
		}
	} else {
		_, err = io.Copy(io.Discard, resp.Body)
	}

	return err
}

// recordError records an error by type
func (r *SoakTestRunner) recordError(err error) {
	errMsg := err.Error()
	errType := classifyError(errMsg)

	r.metrics.errorsMu.Lock()
	r.metrics.ErrorsByType[errType]++
	r.metrics.errorsMu.Unlock()
}

// classifyError classifies an error into a type
func classifyError(errMsg string) string {
	errMsg = strings.ToLower(errMsg)
	switch {
	case strings.Contains(errMsg, "timeout"):
		return "timeout"
	case strings.Contains(errMsg, "context deadline"):
		return "timeout"
	case strings.Contains(errMsg, "context canceled"):
		return "cancellation"
	case strings.Contains(errMsg, "exhausted"):
		return "key_exhaustion"
	case strings.Contains(errMsg, "partition"):
		return "network_partition"
	case strings.Contains(errMsg, "simulated upstream"):
		return "upstream_error"
	case strings.Contains(errMsg, "connection refused"):
		return "connection_refused"
	case strings.Contains(errMsg, "tls"):
		return "tls_error"
	default:
		return "other"
	}
}

// isTimeoutError checks if an error is a timeout
func isTimeoutError(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "timeout") ||
		strings.Contains(strings.ToLower(err.Error()), "context deadline")
}

// isCancellationError checks if an error is a cancellation
func isCancellationError(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "context canceled") ||
		strings.Contains(strings.ToLower(err.Error()), "context cancelled")
}

// collectFinalMetrics collects final metrics after test completion
func (r *SoakTestRunner) collectFinalMetrics() {
	// Collect gateway metrics
	r.metrics.resourceMu.Lock()
	// Final resource sample
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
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

	// Get mock provider metrics
	mockMetrics := r.mockProv.GetMetrics()
	r.logger.Info("Mock provider metrics",
		zap.Int64("requests", mockMetrics.RequestCount),
		zap.Int64("errors", mockMetrics.ErrorCount),
		zap.Int64("timeouts", mockMetrics.TimeoutCount),
		zap.Int64("avg_latency_ms", mockMetrics.AvgLatencyNs/1e6),
		zap.Int64("discovery_calls", mockMetrics.DiscoveryCalls),
	)

	// Verify discovery calls on cached path should be minimal
	if mockMetrics.DiscoveryCalls > 10 {
		r.logger.Warn("High discovery call count - cache may not be working",
			zap.Int64("discovery_calls", mockMetrics.DiscoveryCalls))
	}
}

// PrintSummary prints a comprehensive test summary
func (r *SoakTestRunner) PrintSummary() {
	m := r.metrics

	fmt.Println("\n============================================================")
	fmt.Println("SOAK TEST SUMMARY")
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

	// Gateway-added latency
	m.gatewayLatenciesMu.Lock()
	if len(m.gatewayLatencies) > 0 {
		sorted := make([]int64, len(m.gatewayLatencies))
		copy(sorted, m.gatewayLatencies)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

		fmt.Printf("\nGateway-Added Latency (ms):\n")
		fmt.Printf("  p50:  %d\n", percentile(sorted, 50)/1e6)
		fmt.Printf("  p95:  %d\n", percentile(sorted, 95)/1e6)
		fmt.Printf("  p99:  %d\n", percentile(sorted, 99)/1e6)
	}
	m.gatewayLatenciesMu.Unlock()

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

	// Concurrent streams
	fmt.Printf("\nConcurrent Streams:\n")
	fmt.Printf("  Max: %d\n", m.MaxConcurrentStreams.Load())
	fmt.Printf("  Final: %d\n", m.CurrentStreams.Load())

	// Discovery calls
	fmt.Printf("\nDiscovery Calls (should be minimal on cached path): %d\n", m.DiscoveryCalls.Load())

	fmt.Println("============================================================")
}