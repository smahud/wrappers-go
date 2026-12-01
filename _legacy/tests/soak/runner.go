package soak

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/telemetry"
	"go.uber.org/zap"
)

// rateLimiter implements a simple token bucket for request rate limiting
type rateLimiter struct {
	rate       float64 // requests per second
	tokens     float64
	lastUpdate time.Time
	mu         sync.Mutex
}

func newRateLimiter(rate float64) *rateLimiter {
	return &rateLimiter{
		rate:       rate,
		tokens:     rate,
		lastUpdate: time.Now(),
	}
}

func (r *rateLimiter) Take(ctx context.Context) error {
	r.mu.Lock()

	now := time.Now()
	elapsed := now.Sub(r.lastUpdate).Seconds()
	r.tokens += elapsed * r.rate
	if r.tokens > r.rate {
		r.tokens = r.rate
	}
	r.lastUpdate = now

	for r.tokens < 1.0 {
		// Wait for token
		waitTime := (1.0 - r.tokens) / r.rate
		r.mu.Unlock()

		select {
		case <-ctx.Done():
			r.mu.Lock()
			return ctx.Err()
		case <-time.After(time.Duration(waitTime * float64(time.Second))):
		}

		r.mu.Lock()
		now = time.Now()
		elapsed = now.Sub(r.lastUpdate).Seconds()
		r.tokens += elapsed * r.rate
		if r.tokens > r.rate {
			r.tokens = r.rate
		}
		r.lastUpdate = now
	}
	r.tokens--
	r.mu.Unlock()
	return nil
}

// NewSoakTestRunner creates a new soak test runner
func NewSoakTestRunner(t *testing.T, cfg SoakTestConfig) (*SoakTestRunner, error) {
	// Enforce minimum duration
	if cfg.Duration < cfg.MinDuration {
		cfg.Duration = cfg.MinDuration
		t.Logf("Duration increased to minimum: %v", cfg.MinDuration)
	}

	// Create logger
	logger, err := zap.NewDevelopment()
	if err != nil {
		return nil, fmt.Errorf("failed to create logger: %w", err)
	}

	// Create telemetry metrics
	_ = telemetry.NewMetrics(true, "/tmp/soak-test-data", 60)

	// Create mock provider
	mockCfg := MockProviderConfig{
		MinLatency:             5 * time.Millisecond,
		MaxLatency:             50 * time.Millisecond,
		ErrorRate:              cfg.FailureInjectionConfig.ErrorRate,
		TimeoutRate:            cfg.FailureInjectionConfig.TimeoutRate,
		MaxConcurrent:          cfg.Concurrency * 2,
		InjectErrors:           cfg.EnableFailureInjection,
		InjectTimeouts:         cfg.EnableFailureInjection,
		InjectKeyExhaustion:    cfg.EnableFailureInjection,
		InjectNetworkPartition: cfg.EnableFailureInjection,
		StreamChunkSize:        10,
		StreamChunkDelay:       5 * time.Millisecond,
		ResponsePrefix:         "Soak test response: ",
	}
	mockProv := NewMockProvider("mock", logger, mockCfg)

	// Create test server with mock provider
	testServer := NewTestServer(mockProv, logger, "soak-test-token")

	// Create HTTP client with connection pooling
	client := &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        cfg.Concurrency * 2,
			MaxIdleConnsPerHost: cfg.Concurrency * 2,
			MaxConnsPerHost:     cfg.Concurrency * 2,
			IdleConnTimeout:     10 * time.Second,
			TLSHandshakeTimeout: 5 * time.Second,
			// Disable keep-alives to ensure connections close after each request
			DisableKeepAlives: true,
		},
		Timeout: 30 * time.Second,
	}

	ctx, cancel := context.WithCancel(context.Background())

	runner := &SoakTestRunner{
		config:         cfg,
		metrics:        &SoakMetrics{StartTime: time.Now()},
		testServer:     testServer,
		client:         client,
		logger:         logger,
		mockProv:       mockProv,
		ctx:            ctx,
		cancel:         cancel,
		requestRateLimiter: newRateLimiter(float64(cfg.Concurrency) / 2.0), // Approximate rate
	}

	// Initialize endpoint metrics
	runner.metrics.EndpointMetrics = make(map[string]*EndpointMetric)
	runner.metrics.ErrorsByType = make(map[string]int64)

	// Register endpoints
	endpoints := []string{
		"/v1/chat/completions",
		"/v1/responses",
		"/v1/messages",
		"/v1/embeddings",
	}
	for _, ep := range endpoints {
		runner.metrics.EndpointMetrics[ep] = &EndpointMetric{Name: ep}
	}

	return runner, nil
}

// SoakTestRunner orchestrates the soak test
type SoakTestRunner struct {
	config     SoakTestConfig
	metrics    *SoakMetrics
	testServer *TestServer
	client     *http.Client
	logger     *zap.Logger
	mockProv   *MockProvider

	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup

	// For tracking request rates
	requestRateLimiter *rateLimiter
}