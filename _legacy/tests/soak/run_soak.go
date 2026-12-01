package soak

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"testing"
	"time"
)

// RunSoakTest is a standalone runner for the soak test
// Usage: go run run_soak.go [flags]
func RunSoakTest() {
	var (
		preset       = flag.String("preset", "production", "Test preset: production, stress, failure-heavy, streaming, quick")
		duration     = flag.Duration("duration", 0, "Test duration (overrides preset)")
		concurrency  = flag.Int("concurrency", 0, "Concurrency level (overrides preset)")
		failureInj   = flag.Bool("failure-injection", true, "Enable failure injection")
		rampUp       = flag.Duration("rampup", 0, "Ramp-up duration")
		outputJSON   = flag.Bool("json", false, "Output results as JSON")
		help         = flag.Bool("help", false, "Show help")
	)

	flag.Parse()

	if *help {
		printUsage()
		os.Exit(0)
	}

	// Get preset configuration
	cfg, ok := GetPreset(*preset)
	if !ok {
		fmt.Fprintf(os.Stderr, "Unknown preset: %s\n", *preset)
		printUsage()
		os.Exit(1)
	}

	// Override with flags
	if *duration > 0 {
		cfg.Duration = *duration
	}
	if *concurrency > 0 {
		cfg.Concurrency = *concurrency
	}
	if *rampUp > 0 {
		cfg.RampUpDuration = *rampUp
	}
	cfg.EnableFailureInjection = *failureInj

	fmt.Printf("Running soak test with preset: %s\n", *preset)
	fmt.Printf("Duration: %v, Concurrency: %d, Failure Injection: %v\n", cfg.Duration, cfg.Concurrency, cfg.EnableFailureInjection)

	// Create a testing.T wrapper
	t := &testing.T{}

	// Run the test
	runner, err := NewSoakTestRunner(t, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to create runner: %v\n", err)
		os.Exit(1)
	}

	metrics := runner.Run()

	if *outputJSON {
		outputJSONResults(metrics)
	} else {
		runner.PrintSummary()
	}

	// Exit with appropriate code
	if verifyResults(metrics, cfg) {
		os.Exit(0)
	} else {
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println("Soak Test Runner")
	fmt.Println("Usage: go run run_soak.go [flags]")
	fmt.Println()
	fmt.Println("Flags:")
	flag.PrintDefaults()
	fmt.Println()
	fmt.Println("Presets:")
	fmt.Println("  production     - 30 min, 100 concurrency, production-like load")
	fmt.Println("  stress         - 10 min, 200 concurrency, high stress")
	fmt.Println("  failure-heavy  - 10 min, 50 concurrency, heavy failure injection")
	fmt.Println("  streaming      - 10 min, 100 concurrency, streaming-focused")
	fmt.Println("  quick          - 1 min, 20 concurrency, quick validation")
}

func outputJSONResults(metrics *SoakMetrics) {
	// Collect all metrics for JSON output
	type JSONOutput struct {
		Duration              string             `json:"duration"`
		TotalRequests         int64              `json:"total_requests"`
		Successful            int64              `json:"successful"`
		Failed                int64              `json:"failed"`
		Timeouts              int64              `json:"timeouts"`
		Cancelled             int64              `json:"cancelled"`
		SuccessRate           float64            `json:"success_rate"`
		LatencyP50Ms          int64              `json:"latency_p50_ms"`
		LatencyP95Ms          int64              `json:"latency_p95_ms"`
		LatencyP99Ms          int64              `json:"latency_p99_ms"`
		GatewayP50Ms          int64              `json:"gateway_p50_ms"`
		GatewayP95Ms          int64              `json:"gateway_p95_ms"`
		GatewayP99Ms          int64              `json:"gateway_p99_ms"`
		MaxConcurrentStreams  int64              `json:"max_concurrent_streams"`
		DiscoveryCalls        int64              `json:"discovery_calls"`
		ErrorsByType          map[string]int64   `json:"errors_by_type"`
		EndpointMetrics       map[string]interface{} `json:"endpoint_metrics"`
		ResourceTrend         interface{}        `json:"resource_trend"`
	}

	// Calculate percentiles
	metrics.latenciesMu.Lock()
	var latencyP50, latencyP95, latencyP99 int64
	if len(metrics.latencies) > 0 {
		sorted := make([]int64, len(metrics.latencies))
		copy(sorted, metrics.latencies)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		latencyP50 = percentile(sorted, 50) / 1e6
		latencyP95 = percentile(sorted, 95) / 1e6
		latencyP99 = percentile(sorted, 99) / 1e6
	}
	metrics.latenciesMu.Unlock()

	metrics.gatewayLatenciesMu.Lock()
	var gatewayP50, gatewayP95, gatewayP99 int64
	if len(metrics.gatewayLatencies) > 0 {
		sorted := make([]int64, len(metrics.gatewayLatencies))
		copy(sorted, metrics.gatewayLatencies)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		gatewayP50 = percentile(sorted, 50) / 1e6
		gatewayP95 = percentile(sorted, 95) / 1e6
		gatewayP99 = percentile(sorted, 99) / 1e6
	}
	metrics.gatewayLatenciesMu.Unlock()

	metrics.endpointMu.Lock()
	endpointMetrics := make(map[string]interface{})
	for name, ep := range metrics.EndpointMetrics {
		p50, p95, p99 := ep.GetPercentiles()
		errorRate := float64(0)
		if ep.RequestCount > 0 {
			errorRate = float64(ep.ErrorCount) / float64(ep.RequestCount) * 100
		}
		endpointMetrics[name] = map[string]interface{}{
			"requests":     ep.RequestCount,
			"errors":       ep.ErrorCount,
			"error_rate":   errorRate,
			"p50_ms":       p50 / 1e6,
			"p95_ms":       p95 / 1e6,
			"p99_ms":       p99 / 1e6,
		}
	}
	metrics.endpointMu.Unlock()

	metrics.errorsMu.Lock()
	errorsByType := make(map[string]int64)
	for k, v := range metrics.ErrorsByType {
		errorsByType[k] = v
	}
	metrics.errorsMu.Unlock()

	metrics.resourceMu.Lock()
	var resourceTrend interface{}
	if len(metrics.ResourceSamples) > 1 {
		first := metrics.ResourceSamples[0]
		last := metrics.ResourceSamples[len(metrics.ResourceSamples)-1]
		resourceTrend = map[string]interface{}{
			"goroutine_delta": last.Goroutines - first.Goroutines,
			"heap_delta_mb":   float64(last.HeapInuse-first.HeapInuse) / 1024 / 1024,
			"fd_delta":        last.NumFD - first.NumFD,
			"gc_count_delta":  last.GCCount - first.GCCount,
		}
	}
	metrics.resourceMu.Unlock()

	total := metrics.TotalRequests.Load()
	successRate := float64(0)
	if total > 0 {
		successRate = float64(metrics.SuccessfulRequests.Load()) / float64(total) * 100
	}

	output := JSONOutput{
		Duration:              time.Since(metrics.StartTime).String(),
		TotalRequests:         total,
		Successful:            metrics.SuccessfulRequests.Load(),
		Failed:                metrics.FailedRequests.Load(),
		Timeouts:              metrics.TimeoutRequests.Load(),
		Cancelled:             metrics.CancelledRequests.Load(),
		SuccessRate:           successRate,
		LatencyP50Ms:          latencyP50,
		LatencyP95Ms:          latencyP95,
		LatencyP99Ms:          latencyP99,
		GatewayP50Ms:          gatewayP50,
		GatewayP95Ms:          gatewayP95,
		GatewayP99Ms:          gatewayP99,
		MaxConcurrentStreams:  metrics.MaxConcurrentStreams.Load(),
		DiscoveryCalls:        metrics.DiscoveryCalls.Load(),
		ErrorsByType:          errorsByType,
		EndpointMetrics:       endpointMetrics,
		ResourceTrend:         resourceTrend,
	}

	jsonData, _ := json.MarshalIndent(output, "", "  ")
	fmt.Println(string(jsonData))
}

func verifyResults(metrics *SoakMetrics, cfg SoakTestConfig) bool {
	passed := true

	// Check minimum duration
	elapsed := time.Since(metrics.StartTime)
	if elapsed < cfg.MinDuration {
		fmt.Printf("FAIL: Duration %v < minimum %v\n", elapsed, cfg.MinDuration)
		passed = false
	}

	// Check success rate
	total := metrics.TotalRequests.Load()
	if total == 0 {
		fmt.Println("FAIL: No requests made")
		return false
	}

	successRate := float64(metrics.SuccessfulRequests.Load()) / float64(total)
	expectedMinSuccessRate := 0.90
	if successRate < expectedMinSuccessRate {
		fmt.Printf("FAIL: Success rate %.2f%% < %.2f%%\n", successRate*100, expectedMinSuccessRate*100)
		passed = false
	}

	// Check gateway latency
	metrics.gatewayLatenciesMu.Lock()
	if len(metrics.gatewayLatencies) > 0 {
		sorted := make([]int64, len(metrics.gatewayLatencies))
		copy(sorted, metrics.gatewayLatencies)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		p99 := percentile(sorted, 99)
		if p99 > 100*1e6 {
			fmt.Printf("FAIL: Gateway p99 latency %dms > 100ms\n", p99/1e6)
			passed = false
		}
	}
	metrics.gatewayLatenciesMu.Unlock()

	// Check resource growth
	metrics.resourceMu.Lock()
	if len(metrics.ResourceSamples) > 10 {
		first := metrics.ResourceSamples[0]
		last := metrics.ResourceSamples[len(metrics.ResourceSamples)-1]

		goroutineGrowth := last.Goroutines - first.Goroutines
		if goroutineGrowth > 1000 {
			fmt.Printf("FAIL: Excessive goroutine growth: %d\n", goroutineGrowth)
			passed = false
		}

		heapGrowthMB := float64(last.HeapInuse-first.HeapInuse) / 1024 / 1024
		if heapGrowthMB > 500 {
			fmt.Printf("FAIL: Excessive heap growth: %.2f MB\n", heapGrowthMB)
			passed = false
		}

		fdGrowth := last.NumFD - first.NumFD
		if fdGrowth > 100 {
			fmt.Printf("FAIL: FD leak: %d\n", fdGrowth)
			passed = false
		}
	}
	metrics.resourceMu.Unlock()

	// Check discovery calls
	if metrics.DiscoveryCalls.Load() > 100 {
		fmt.Printf("FAIL: Too many discovery calls: %d\n", metrics.DiscoveryCalls.Load())
		passed = false
	}

	if passed {
		fmt.Println("PASS: All checks passed")
	}

	return passed
}