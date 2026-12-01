package soak

import (
	"sync"
	"sync/atomic"
	"time"
)

// SoakTestConfig holds configuration for the soak test
type SoakTestConfig struct {
	Duration           time.Duration
	Concurrency        int
	RampUpDuration     time.Duration
	RequestMix         RequestMix
	EnableFailureInjection bool
	FailureInjectionConfig FailureInjectionConfig
	MetricsInterval    time.Duration
	MinDuration        time.Duration // Minimum test duration (5 minutes)
}

// RequestMix defines the mix of request types
type RequestMix struct {
	ChatCompletions    float64 // 0.0 to 1.0
	ChatStreaming      float64
	Responses          float64
	ResponsesStreaming float64
	Messages           float64
	MessagesStreaming  float64
	Embeddings         float64
}

// FailureInjectionConfig configures failure injection
type FailureInjectionConfig struct {
	ErrorRate           float64
	TimeoutRate         float64
	KeyExhaustionRate   float64
	NetworkPartitionRate float64
	InjectInterval      time.Duration
}

// SoakMetrics holds all metrics collected during the soak test
type SoakMetrics struct {
	mu sync.RWMutex

	// Request metrics
	TotalRequests       atomic.Int64
	SuccessfulRequests  atomic.Int64
	FailedRequests      atomic.Int64
	TimeoutRequests     atomic.Int64
	CancelledRequests   atomic.Int64

	// Latency metrics (nanoseconds)
	latencies           []int64
	latenciesMu         sync.Mutex

	// Gateway-added latency (excluding upstream)
	gatewayLatencies    []int64
	gatewayLatenciesMu  sync.Mutex

	// Resource metrics over time
	ResourceSamples     []ResourceSample
	resourceMu          sync.Mutex

	// Concurrent streams
	MaxConcurrentStreams atomic.Int64
	CurrentStreams       atomic.Int64

	// Discovery calls (should be 0 on cached path)
	DiscoveryCalls      atomic.Int64

	// Errors by type
	ErrorsByType        map[string]int64
	errorsMu            sync.Mutex

	// Per-endpoint metrics
	EndpointMetrics     map[string]*EndpointMetric
	endpointMu          sync.Mutex

	// Start time
	StartTime           time.Time
}

// ResourceSample captures resource usage at a point in time
type ResourceSample struct {
	Timestamp       time.Time
	Goroutines      int
	HeapAlloc       uint64
	HeapSys         uint64
	HeapIdle        uint64
	HeapInuse       uint64
	StackInuse      uint64
	StackSys        uint64
	Mallocs         uint64
	Frees           uint64
	GCCount         uint32
	GCPauseTotalNs  uint64
	NumFD           int // Approximate file descriptors
	CPUTimeSec      float64
}

// EndpointMetric tracks metrics per endpoint
type EndpointMetric struct {
	Name           string
	RequestCount   int64
	ErrorCount     int64
	TotalLatencyNs int64
	MinLatencyNs   int64
	MaxLatencyNs   int64
	latencies      []int64
	mu             sync.Mutex
}

func (e *EndpointMetric) Record(latencyNs int64, isError bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.RequestCount++
	if isError {
		e.ErrorCount++
	}
	e.TotalLatencyNs += latencyNs
	if latencyNs < e.MinLatencyNs || e.MinLatencyNs == 0 {
		e.MinLatencyNs = latencyNs
	}
	if latencyNs > e.MaxLatencyNs {
		e.MaxLatencyNs = latencyNs
	}
	e.latencies = append(e.latencies, latencyNs)
}

func (e *EndpointMetric) GetPercentiles() (p50, p95, p99 int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.latencies) == 0 {
		return 0, 0, 0
	}
	sorted := make([]int64, len(e.latencies))
	copy(sorted, e.latencies)
	// Sort inline to avoid importing sort
	for i := 0; i < len(sorted)-1; i++ {
		for j := i + 1; j < len(sorted); j++ {
			if sorted[i] > sorted[j] {
				sorted[i], sorted[j] = sorted[j], sorted[i]
			}
		}
	}

	p50 = percentile(sorted, 50)
	p95 = percentile(sorted, 95)
	p99 = percentile(sorted, 99)
	return
}

func percentile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p / 100.0)
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

