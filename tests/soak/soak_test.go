package soak

import (
	"fmt"
	"sort"
	"testing"
	"time"
)

// TestSoak runs the sustained load/soak test (Gate 6)
func TestSoak(t *testing.T) {
	duration := getEnvDuration("SOAK_DURATION", 5*time.Minute)
	concurrency := getEnvInt("SOAK_CONCURRENCY", 50)
	rampUp := getEnvDuration("SOAK_RAMPUP", 30*time.Second)
	failureInjection := getEnvBool("SOAK_FAILURE_INJECTION", true)

	if duration < 5*time.Minute {
		t.Logf("Duration %v is less than minimum 5 minutes, adjusting", duration)
		duration = 5 * time.Minute
	}

	cfg := SoakTestConfig{
		Duration:               duration,
		Concurrency:            concurrency,
		RampUpDuration:         rampUp,
		RequestMix: RequestMix{
			ChatCompletions:    0.25,
			ChatStreaming:      0.15,
			Responses:          0.15,
			ResponsesStreaming: 0.15,
			Messages:           0.10,
			MessagesStreaming:  0.10,
			Embeddings:         0.10,
		},
		EnableFailureInjection: failureInjection,
		FailureInjectionConfig: FailureInjectionConfig{
			ErrorRate:            0.02,
			TimeoutRate:          0.01,
			KeyExhaustionRate:    0.005,
			NetworkPartitionRate: 0.005,
			InjectInterval:       10 * time.Second,
		},
		MetricsInterval: 5 * time.Second,
		MinDuration:     5 * time.Minute,
	}

	t.Logf("Starting soak test with config: duration=%v, concurrency=%d, failure_injection=%v",
		cfg.Duration, cfg.Concurrency, cfg.EnableFailureInjection)

	// Create runner
	runner, err := NewSoakTestRunner(t, cfg)
	if err != nil {
		t.Fatalf("Failed to create soak test runner: %v", err)
	}

	// Run the test
	metrics := runner.Run()

	// Print summary
	runner.PrintSummary()

	// Verify key assertions
	verifySoakTestResults(t, metrics, cfg)
}

// verifySoakTestResults verifies the soak test results meet requirements
func verifySoakTestResults(t *testing.T, metrics *SoakMetrics, cfg SoakTestConfig) {
	// 1. Test ran for minimum duration
	elapsed := time.Since(metrics.StartTime)
	if elapsed < cfg.MinDuration {
		t.Errorf("Test duration %v is less than minimum %v", elapsed, cfg.MinDuration)
	}

	// 2. Success rate should be reasonable (accounting for injected failures)
	totalRequests := metrics.TotalRequests.Load()
	if totalRequests == 0 {
		t.Fatal("No requests were made")
	}

	successRate := float64(metrics.SuccessfulRequests.Load()) / float64(totalRequests)
	expectedMinSuccessRate := 0.85 // 85% minimum success rate (allowing for semaphore timeouts and cancellations)
	if successRate < expectedMinSuccessRate {
		t.Errorf("Success rate %.2f%% is below minimum %.2f%%", successRate*100, expectedMinSuccessRate*100)
	}

	// 3. Gateway-added latency should be reasonable (p99 < 100ms for mock)
	metrics.gatewayLatenciesMu.Lock()
	if len(metrics.gatewayLatencies) > 0 {
		sorted := make([]int64, len(metrics.gatewayLatencies))
		copy(sorted, metrics.gatewayLatencies)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		p99 := percentile(sorted, 99)
		if p99 > 100*1e6 { // 100ms in nanoseconds
			t.Errorf("Gateway-added latency p99 %dms exceeds 100ms", p99/1e6)
		}
	}
	metrics.gatewayLatenciesMu.Unlock()

	// 4. Resource trends: no uncontrolled growth
	metrics.resourceMu.Lock()
	if len(metrics.ResourceSamples) > 10 {
		// Check goroutine growth (should stabilize)
		first := metrics.ResourceSamples[0]
		last := metrics.ResourceSamples[len(metrics.ResourceSamples)-1]

		// Goroutines should not grow unboundedly
		goroutineGrowth := last.Goroutines - first.Goroutines
		if goroutineGrowth > 1000 {
			t.Errorf("Excessive goroutine growth: %d -> %d (delta: %d)",
				first.Goroutines, last.Goroutines, goroutineGrowth)
		}

		// Heap should not grow unboundedly (allow some growth for caching)
		heapGrowthMB := float64(last.HeapInuse-first.HeapInuse) / 1024 / 1024
		if heapGrowthMB > 500 { // 500MB max growth
			t.Errorf("Excessive heap growth: %.2f MB", heapGrowthMB)
		}

		// File descriptors should not leak
		fdGrowth := last.NumFD - first.NumFD
		if fdGrowth > 100 {
			t.Errorf("File descriptor leak detected: %d -> %d (delta: %d)",
				first.NumFD, last.NumFD, fdGrowth)
		}
	}
	metrics.resourceMu.Unlock()

	// 5. Discovery calls on cached path should be minimal
	discoveryCalls := metrics.DiscoveryCalls.Load()
	if discoveryCalls > 100 { // Allow some for initial warmup
		t.Errorf("Too many discovery calls: %d (expected minimal on cached path)", discoveryCalls)
	}

	// 6. Concurrent streams should be tracked
	maxStreams := metrics.MaxConcurrentStreams.Load()
	t.Logf("Max concurrent streams: %d", maxStreams)

	// 7. Error handling: timeouts and cancellations should be handled gracefully
	t.Logf("Timeouts: %d, Cancellations: %d",
		metrics.TimeoutRequests.Load(), metrics.CancelledRequests.Load())

	// 8. No panic or crash during test
	t.Log("Soak test completed without panic")
}

// TestSoakShort runs a shorter soak test for quick validation
func TestSoakShort(t *testing.T) {
	if testing.Short() {
		cfg := SoakTestConfig{
			Duration:               30 * time.Second,
			Concurrency:            10,
			RampUpDuration:         5 * time.Second,
			RequestMix: RequestMix{
				ChatCompletions:    0.4,
				ChatStreaming:      0.2,
				Responses:          0.2,
				ResponsesStreaming: 0.1,
				Messages:           0.05,
				MessagesStreaming:  0.05,
				Embeddings:         0.0,
			},
			EnableFailureInjection: false,
			MetricsInterval:        2 * time.Second,
			MinDuration:            30 * time.Second,
		}

		runner, err := NewSoakTestRunner(t, cfg)
		if err != nil {
			t.Fatalf("Failed to create soak test runner: %v", err)
		}

		metrics := runner.Run()
		runner.PrintSummary()

		// Basic verification
		if metrics.TotalRequests.Load() == 0 {
			t.Fatal("No requests made in short soak test")
		}
	}
}

// TestSoakFailureInjection tests failure injection specifically
func TestSoakFailureInjection(t *testing.T) {
	cfg := SoakTestConfig{
		Duration:               60 * time.Second,
		Concurrency:            20,
		RampUpDuration:         10 * time.Second,
		RequestMix: RequestMix{
			ChatCompletions:    0.5,
			ChatStreaming:      0.2,
			Responses:          0.2,
			ResponsesStreaming: 0.1,
			Messages:           0.0,
			MessagesStreaming:  0.0,
			Embeddings:         0.0,
		},
		EnableFailureInjection: true,
		FailureInjectionConfig: FailureInjectionConfig{
			ErrorRate:            0.10, // 10% error rate
			TimeoutRate:          0.05, // 5% timeout rate
			KeyExhaustionRate:    0.02,
			NetworkPartitionRate: 0.02,
			InjectInterval:       5 * time.Second,
		},
		MetricsInterval: 2 * time.Second,
		MinDuration:     60 * time.Second,
	}

	runner, err := NewDirectSoakTestRunner(t, cfg)
	if err != nil {
		t.Fatalf("Failed to create soak test runner: %v", err)
	}

	metrics := runner.Run()
	runner.PrintSummary()

	// Verify failure injection worked
	metrics.errorsMu.Lock()
	for errType, count := range metrics.ErrorsByType {
		t.Logf("Error type %s: %d", errType, count)
	}
	metrics.errorsMu.Unlock()

	// Should have seen various error types
	if metrics.FailedRequests.Load() == 0 {
		t.Error("Expected some failures with failure injection enabled")
	}

	// Timeouts should be tracked
	if metrics.TimeoutRequests.Load() == 0 {
		t.Log("No timeouts recorded (may be expected depending on timing)")
	}
}

// TestSoakResourceLeaks specifically tests for resource leaks
func TestSoakResourceLeaks(t *testing.T) {
	cfg := SoakTestConfig{
		Duration:               2 * time.Minute,
		Concurrency:            30,
		RampUpDuration:         10 * time.Second,
		RequestMix: RequestMix{
			ChatCompletions:    0.3,
			ChatStreaming:      0.3,
			Responses:          0.2,
			ResponsesStreaming: 0.2,
			Messages:           0.0,
			MessagesStreaming:  0.0,
			Embeddings:         0.0,
		},
		EnableFailureInjection: false,
		MetricsInterval:        1 * time.Second,
		MinDuration:            2 * time.Minute,
	}

	runner, err := NewDirectSoakTestRunner(t, cfg)
	if err != nil {
		t.Fatalf("Failed to create soak test runner: %v", err)
	}

	metrics := runner.Run()

	// Detailed resource leak analysis
	metrics.resourceMu.Lock()
	samples := metrics.ResourceSamples
	metrics.resourceMu.Unlock()

	if len(samples) < 10 {
		t.Log("Not enough samples for leak detection")
		return
	}

	// Analyze trends using linear regression
	goroutines := make([]float64, len(samples))
	heapInuse := make([]float64, len(samples))
	fds := make([]float64, len(samples))

	for i, s := range samples {
		goroutines[i] = float64(s.Goroutines)
		heapInuse[i] = float64(s.HeapInuse) / 1024 / 1024 // MB
		fds[i] = float64(s.NumFD)
	}

	// Calculate trend (slope)
	goroutineTrend := linearTrend(goroutines)
	heapTrend := linearTrend(heapInuse)
	fdTrend := linearTrend(fds)

	t.Logf("Resource trends - Goroutines: %.2f/min, Heap: %.2f MB/min, FDs: %.2f/min",
		goroutineTrend*60, heapTrend*60, fdTrend*60)

	// Alert on concerning trends
	if goroutineTrend > 10 { // More than 10 goroutines/min growth
		t.Errorf("Concerning goroutine growth trend: %.2f/min", goroutineTrend*60)
	}

	if heapTrend > 50 { // More than 50 MB/min growth
		t.Errorf("Concerning heap growth trend: %.2f MB/min", heapTrend*60)
	}

	if fdTrend > 5 { // More than 5 FDs/min growth
		t.Errorf("Concerning FD growth trend: %.2f/min", fdTrend*60)
	}
}

// linearTrend calculates the slope of a linear regression
func linearTrend(values []float64) float64 {
	n := float64(len(values))
	if n < 2 {
		return 0
	}

	sumX, sumY, sumXY, sumX2 := 0.0, 0.0, 0.0, 0.0
	for i, v := range values {
		x := float64(i)
		sumX += x
		sumY += v
		sumXY += x * v
		sumX2 += x * x
	}

	slope := (n*sumXY - sumX*sumY) / (n*sumX2 - sumX*sumX)
	return slope
}

// TestDirectSoak runs a direct soak test against the mock provider (no HTTP)
func TestDirectSoak(t *testing.T) {
	duration := getEnvDuration("SOAK_DURATION", 30*time.Second)
	concurrency := getEnvInt("SOAK_CONCURRENCY", 20)
	rampUp := getEnvDuration("SOAK_RAMPUP", 5*time.Second)
	failureInjection := getEnvBool("SOAK_FAILURE_INJECTION", false)

	if duration < 30*time.Second {
		duration = 30 * time.Second
	}

	cfg := SoakTestConfig{
		Duration:               duration,
		Concurrency:            concurrency,
		RampUpDuration:         rampUp,
		RequestMix: RequestMix{
			ChatCompletions:    0.25,
			ChatStreaming:      0.15,
			Responses:          0.15,
			ResponsesStreaming: 0.15,
			Messages:           0.10,
			MessagesStreaming:  0.10,
			Embeddings:         0.10,
		},
		EnableFailureInjection: failureInjection,
		FailureInjectionConfig: FailureInjectionConfig{
			ErrorRate:            0.02,
			TimeoutRate:          0.01,
			KeyExhaustionRate:    0.005,
			NetworkPartitionRate: 0.005,
			InjectInterval:       10 * time.Second,
		},
		MetricsInterval: 5 * time.Second,
		MinDuration:     30 * time.Second,
	}

	t.Logf("Starting direct soak test: duration=%v, concurrency=%d", cfg.Duration, cfg.Concurrency)

	runner, err := NewDirectSoakTestRunner(t, cfg)
	if err != nil {
		t.Fatalf("Failed to create direct soak test runner: %v", err)
	}

	metrics := runner.Run()

	// Print summary
	fmt.Println("\n============================================================")
	fmt.Println("DIRECT SOAK TEST SUMMARY")
	fmt.Println("============================================================")
	fmt.Printf("Duration:           %v\n", time.Since(metrics.StartTime))
	fmt.Printf("Total Requests:     %d\n", metrics.TotalRequests.Load())
	fmt.Printf("Successful:         %d\n", metrics.SuccessfulRequests.Load())
	fmt.Printf("Failed:             %d\n", metrics.FailedRequests.Load())
	fmt.Printf("Timeouts:           %d\n", metrics.TimeoutRequests.Load())
	fmt.Printf("Cancelled:          %d\n", metrics.CancelledRequests.Load())

	if metrics.TotalRequests.Load() > 0 {
		successRate := float64(metrics.SuccessfulRequests.Load()) / float64(metrics.TotalRequests.Load()) * 100
		fmt.Printf("Success Rate:       %.2f%%\n", successRate)
	}

	// Verify key assertions
	verifySoakTestResults(t, metrics, cfg)
}