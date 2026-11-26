package telemetry

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// persistedCounterTracker tracks base values for counter persistence
// Separate from Prometheus counters to allow full control over persisted values
type persistedCounterTracker struct {
	mu       sync.RWMutex
	values   map[string]float64 // label string -> total persisted value
	counter  *prometheus.CounterVec // reference for metric names
}

// newPersistedCounterTracker creates a new tracker
func newPersistedCounterTracker(counter *prometheus.CounterVec) *persistedCounterTracker {
	return &persistedCounterTracker{
		values:  make(map[string]float64),
		counter: counter,
	}
}

// SetBaseValues sets the base values from snapshot
func (p *persistedCounterTracker) SetBaseValues(values map[string]float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.values = values
}

// Increment increments both the Prometheus counter and the persisted value
func (p *persistedCounterTracker) Increment(labels prometheus.Labels) {
	// Increment Prometheus counter (for rate queries)
	p.counter.With(labels).Inc()

	// Increment persisted value
	key := labelsToString(labels)
	p.mu.Lock()
	p.values[key]++
	p.mu.Unlock()
}

// Add adds a value to both the Prometheus counter and the persisted value
func (p *persistedCounterTracker) Add(labels prometheus.Labels, value float64) {
	// Add to Prometheus counter
	p.counter.With(labels).Add(value)

	// Add to persisted value
	key := labelsToString(labels)
	p.mu.Lock()
	p.values[key] += value
	p.mu.Unlock()
}

// GetPersistedValue gets the current persisted value for labels
func (p *persistedCounterTracker) GetPersistedValue(labels prometheus.Labels) float64 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	key := labelsToString(labels)
	return p.values[key]
}

// GetAllValues returns a copy of all persisted values for snapshot
func (p *persistedCounterTracker) GetAllValues() map[string]float64 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	result := make(map[string]float64, len(p.values))
	for k, v := range p.values {
		result[k] = v
	}
	return result
}

// labelsToString converts prometheus.Labels to a string key
func labelsToString(labels prometheus.Labels) string {
	var parts []string
	for k, v := range labels {
		parts = append(parts, fmt.Sprintf("%s=%s", k, v))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// MetricsSnapshot represents a serializable snapshot of metrics
type MetricsSnapshot struct {
	Timestamp        int64                  `json:"timestamp"`
	Requests         map[string]float64     `json:"requests_total"`
	Errors           map[string]float64     `json:"errors_total"`
	ModelOuts        map[string]float64     `json:"model_outcomes_total"`
	StreamBytes      map[string]float64     `json:"streaming_bytes_total"`
	StreamDur        map[string]float64     `json:"streaming_duration_seconds_sum"`
	StreamDurCnt     map[string]float64     `json:"streaming_duration_seconds_count"`
	Translations     map[string]float64     `json:"translations_total"`
	ResponseStoreOps map[string]float64     `json:"response_store_ops_total"`
}

// Metrics holds all Prometheus metrics
type Metrics struct {
	enabled      bool
	registry     *prometheus.Registry
	mu           sync.RWMutex
	snapshot     []byte
	lastSnap     time.Time
	dataDir      string
	persistSec   int
	stopPersist  chan struct{}
	persistWG    sync.WaitGroup

	// Persisted counter trackers (for counter values that survive restart)
	requestsTracker        *persistedCounterTracker
	errorsTracker          *persistedCounterTracker
	modelOutsTracker       *persistedCounterTracker
	streamBytesTracker     *persistedCounterTracker
	translationTracker     *persistedCounterTracker
	responseStoreTracker   *persistedCounterTracker

	// Counters
	RequestsTotal         *prometheus.CounterVec
	RequestDuration       *prometheus.HistogramVec
	InFlightStreams       *prometheus.GaugeVec
	KeyPoolSize           *prometheus.GaugeVec
	DiscoveryTotal        *prometheus.CounterVec
	PlanCacheHits         *prometheus.CounterVec
	PlanCacheMisses       *prometheus.CounterVec
	ErrorsTotal           *prometheus.CounterVec
	TranslationTotal      *prometheus.CounterVec
	ResponseStoreOpsTotal *prometheus.CounterVec

	// Custom metrics
	ModelOutcomes        *prometheus.CounterVec
	StreamingBytesTotal  *prometheus.CounterVec
	StreamingDuration    *prometheus.HistogramVec
}

// NewMetrics creates a new metrics collector
func NewMetrics(enabled bool, dataDir string, persistSec int) *Metrics {
	if !enabled {
		return nil
	}

	if persistSec <= 0 {
		persistSec = 60
	}

	registry := prometheus.NewRegistry()

	m := &Metrics{
		enabled:    true,
		registry:   registry,
		dataDir:    dataDir,
		persistSec: persistSec,
		stopPersist: make(chan struct{}),
	}

	// Register metrics
	m.RequestsTotal = promauto.With(registry).NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_requests_total",
		Help: "Total number of requests",
	}, []string{"provider", "surface", "method", "status"})

	m.RequestDuration = promauto.With(registry).NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gateway_request_duration_seconds",
		Help:    "Request duration in seconds",
		Buckets: prometheus.DefBuckets,
	}, []string{"provider", "surface"})

	m.InFlightStreams = promauto.With(registry).NewGaugeVec(prometheus.GaugeOpts{
		Name: "gateway_inflight_streams",
		Help: "Number of in-flight streaming requests",
	}, []string{"provider"})

	m.KeyPoolSize = promauto.With(registry).NewGaugeVec(prometheus.GaugeOpts{
		Name: "gateway_key_pool_size",
		Help: "Number of keys in pool",
	}, []string{"provider", "status"})

	m.DiscoveryTotal = promauto.With(registry).NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_discovery_total",
		Help: "Total number of discovery operations",
	}, []string{"provider", "result"})

	m.PlanCacheHits = promauto.With(registry).NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_plan_cache_hits_total",
		Help: "Number of route plan cache hits",
	}, []string{"provider"})

	m.PlanCacheMisses = promauto.With(registry).NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_plan_cache_misses_total",
		Help: "Number of route plan cache misses",
	}, []string{"provider"})

	m.ErrorsTotal = promauto.With(registry).NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_errors_total",
		Help: "Total number of errors",
	}, []string{"provider", "surface", "type"})

	m.ModelOutcomes = promauto.With(registry).NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_model_outcomes_total",
		Help: "Model outcomes recorded per credential",
	}, []string{"provider", "model", "credential_hash", "outcome"})

	m.StreamingBytesTotal = promauto.With(registry).NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_streaming_bytes_total",
		Help: "Total bytes transferred in streaming responses",
	}, []string{"provider", "path"})

	m.StreamingDuration = promauto.With(registry).NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gateway_streaming_duration_seconds",
		Help:    "Streaming request duration in seconds",
		Buckets: prometheus.DefBuckets,
	}, []string{"provider", "path"})

	m.TranslationTotal = promauto.With(registry).NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_translation_total",
		Help: "Total number of translations performed",
	}, []string{"provider", "from", "to", "status"})

	m.ResponseStoreOpsTotal = promauto.With(registry).NewCounterVec(prometheus.CounterOpts{
		Name: "gateway_response_store_ops_total",
		Help: "Response store operations",
	}, []string{"operation", "status"})

	// Initialize persisted counter trackers (for counter values that survive restart)
	m.requestsTracker = newPersistedCounterTracker(m.RequestsTotal)
	m.errorsTracker = newPersistedCounterTracker(m.ErrorsTotal)
	m.modelOutsTracker = newPersistedCounterTracker(m.ModelOutcomes)
	m.streamBytesTracker = newPersistedCounterTracker(m.StreamingBytesTotal)
	m.translationTracker = newPersistedCounterTracker(m.TranslationTotal)
	m.responseStoreTracker = newPersistedCounterTracker(m.ResponseStoreOpsTotal)

	// Start persistence ticker
	m.startPersistence()

	return m
}

// Handler returns the Prometheus HTTP handler
func (m *Metrics) Handler() http.Handler {
	if !m.enabled {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("Metrics disabled"))
		})
	}
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// RecordRequest records a request metric
// Uses persisted counter tracker for values that survive restart (per WRAPPER_CONTRACT.md §10)
func (m *Metrics) RecordRequest(provider, surface, method string, status int, duration time.Duration) {
	if !m.enabled {
		return
	}
	labels := prometheus.Labels{
		"provider": provider,
		"surface":  surface,
		"method":   method,
		"status":   fmt.Sprintf("%d", status),
	}
	// Increment both Prometheus counter and persisted tracker
	if m.requestsTracker != nil {
		m.requestsTracker.Increment(labels)
	} else {
		m.RequestsTotal.With(labels).Inc()
	}
	m.RequestDuration.WithLabelValues(provider, surface).Observe(duration.Seconds())
}

// RecordError records an error metric
// Uses persisted counter tracker for values that survive restart (per WRAPPER_CONTRACT.md §10)
func (m *Metrics) RecordError(provider, surface, errType string) {
	if !m.enabled {
		return
	}
	labels := prometheus.Labels{
		"provider": provider,
		"surface":  surface,
		"type":     errType,
	}
	// Increment both Prometheus counter and persisted tracker
	if m.errorsTracker != nil {
		m.errorsTracker.Increment(labels)
	} else {
		m.ErrorsTotal.With(labels).Inc()
	}
}

// RecordModelOutcome records a model outcome per credential
// Uses persisted counter tracker for values that survive restart (per WRAPPER_CONTRACT.md §10)
func (m *Metrics) RecordModelOutcome(provider, model, credentialHash, outcome string) {
	if !m.enabled {
		return
	}
	labels := prometheus.Labels{
		"provider":       provider,
		"model":          model,
		"credential_hash": credentialHash,
		"outcome":        outcome,
	}
	// Increment both Prometheus counter and persisted tracker
	if m.modelOutsTracker != nil {
		m.modelOutsTracker.Increment(labels)
	} else {
		m.ModelOutcomes.With(labels).Inc()
	}
}

// RecordStreaming records streaming metrics
// Uses persisted counter tracker for values that survive restart (per WRAPPER_CONTRACT.md §10)
func (m *Metrics) RecordStreaming(provider, path string, duration time.Duration, bytesTransferred int64) {
	if !m.enabled {
		return
	}
	m.StreamingDuration.WithLabelValues(provider, path).Observe(duration.Seconds())
	if bytesTransferred > 0 {
		labels := prometheus.Labels{
			"provider": provider,
			"path":     path,
		}
		// Increment both Prometheus counter and persisted tracker
		if m.streamBytesTracker != nil {
			m.streamBytesTracker.Add(labels, float64(bytesTransferred))
		} else {
			m.StreamingBytesTotal.With(labels).Add(float64(bytesTransferred))
		}
	}
}

// RecordTranslation records a translation metric
// Uses persisted counter tracker for values that survive restart (per WRAPPER_CONTRACT.md §10)
func (m *Metrics) RecordTranslation(provider, from, to, status string) {
	if !m.enabled {
		return
	}
	labels := prometheus.Labels{
		"provider": provider,
		"from":     from,
		"to":       to,
		"status":   status,
	}
	// Increment both Prometheus counter and persisted tracker
	if m.translationTracker != nil {
		m.translationTracker.Increment(labels)
	} else {
		m.TranslationTotal.With(labels).Inc()
	}
}

// RecordResponseStoreOp records a response store operation metric
// Uses persisted counter tracker for values that survive restart (per WRAPPER_CONTRACT.md §10)
func (m *Metrics) RecordResponseStoreOp(operation, status string) {
	if !m.enabled {
		return
	}
	labels := prometheus.Labels{
		"operation": operation,
		"status":    status,
	}
	// Increment both Prometheus counter and persisted tracker
	if m.responseStoreTracker != nil {
		m.responseStoreTracker.Increment(labels)
	} else {
		m.ResponseStoreOpsTotal.With(labels).Inc()
	}
}

// IncInFlightStreams increments the in-flight streams gauge
func (m *Metrics) IncInFlightStreams(provider string) {
	if !m.enabled {
		return
	}
	m.InFlightStreams.WithLabelValues(provider).Inc()
}

// DecInFlightStreams decrements the in-flight streams gauge
func (m *Metrics) DecInFlightStreams(provider string) {
	if !m.enabled {
		return
	}
	m.InFlightStreams.WithLabelValues(provider).Dec()
}

// SetKeyPoolSize sets the key pool size gauge
func (m *Metrics) SetKeyPoolSize(provider, status string, value float64) {
	if !m.enabled {
		return
	}
	m.KeyPoolSize.WithLabelValues(provider, status).Set(value)
}

// IncKeyPoolSize increments the key pool size gauge
func (m *Metrics) IncKeyPoolSize(provider, status string) {
	if !m.enabled {
		return
	}
	m.KeyPoolSize.WithLabelValues(provider, status).Inc()
}

// DecKeyPoolSize decrements the key pool size gauge
func (m *Metrics) DecKeyPoolSize(provider, status string) {
	if !m.enabled {
		return
	}
	m.KeyPoolSize.WithLabelValues(provider, status).Dec()
}

// startPersistence starts the background ticker for metrics persistence
func (m *Metrics) startPersistence() {
	m.persistWG.Add(1)
	go func() {
		defer m.persistWG.Done()
		ticker := time.NewTicker(time.Duration(m.persistSec) * time.Second)
		defer ticker.Stop()

		// Initial snapshot on startup
		m.persistSnapshot()

		for {
			select {
			case <-m.stopPersist:
				// Final snapshot on shutdown
				m.persistSnapshot()
				return
			case <-ticker.C:
				m.persistSnapshot()
			}
		}
	}()
}

// persistSnapshot writes metrics snapshot to disk
func (m *Metrics) persistSnapshot() {
	data := m.Snapshot()
	if data == nil {
		return
	}

	// Ensure data directory exists
	if err := os.MkdirAll(m.dataDir, 0755); err != nil {
		// Log error but don't fail
		return
	}

	filePath := m.dataDir + "/metrics.prom.json"
	// Write atomically using temp file + rename
	tmpPath := filePath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0644); err != nil {
		return
	}
	os.Rename(tmpPath, filePath)
}

// StopPersistence stops the background persistence ticker
func (m *Metrics) StopPersistence() {
	if m.stopPersist != nil {
		close(m.stopPersist)
		m.persistWG.Wait()
	}
}

// Snapshot creates a snapshot of metrics for persistence
// Uses persisted counter trackers for accurate counter values that survive restart
func (m *Metrics) Snapshot() []byte {
	if !m.enabled {
		return nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	snap := MetricsSnapshot{
		Timestamp:        time.Now().Unix(),
		Requests:         make(map[string]float64),
		Errors:           make(map[string]float64),
		ModelOuts:        make(map[string]float64),
		StreamBytes:      make(map[string]float64),
		StreamDur:        make(map[string]float64),
		StreamDurCnt:     make(map[string]float64),
		Translations:     make(map[string]float64),
		ResponseStoreOps: make(map[string]float64),
	}

	// Get persisted counter values from trackers (these include all historical values)
	if m.requestsTracker != nil {
		snap.Requests = m.requestsTracker.GetAllValues()
	}
	if m.errorsTracker != nil {
		snap.Errors = m.errorsTracker.GetAllValues()
	}
	if m.modelOutsTracker != nil {
		snap.ModelOuts = m.modelOutsTracker.GetAllValues()
	}
	if m.streamBytesTracker != nil {
		snap.StreamBytes = m.streamBytesTracker.GetAllValues()
	}
	if m.translationTracker != nil {
		snap.Translations = m.translationTracker.GetAllValues()
	}
	if m.responseStoreTracker != nil {
		snap.ResponseStoreOps = m.responseStoreTracker.GetAllValues()
	}

	// Gather histogram metrics from Prometheus registry (for durations)
	metricFamilies, err := m.registry.Gather()
	if err == nil {
		for _, mf := range metricFamilies {
			name := mf.GetName()
			for _, metric := range mf.GetMetric() {
				// Build label key
				labelParts := []string{}
				for _, lp := range metric.GetLabel() {
					labelParts = append(labelParts, lp.GetName()+"="+lp.GetValue())
				}
				labelKey := name
				if len(labelParts) > 0 {
					labelKey += "{" + joinLabels(labelParts) + "}"
				}

				if metric.Histogram != nil {
					val := metric.Histogram.GetSampleSum()
					cnt := metric.Histogram.GetSampleCount()
					if cnt > 0 {
						snap.StreamDurCnt[labelKey] = float64(cnt)
					}
					switch {
					case name == "gateway_streaming_duration_seconds":
						snap.StreamDur[labelKey] = val
					}
				}
			}
		}
	}

	data, _ := json.Marshal(snap)
	m.lastSnap = time.Now()
	m.snapshot = data
	return data
}

func joinLabels(parts []string) string {
	result := ""
	for i, p := range parts {
		if i > 0 {
			result += ","
		}
		result += p
	}
	return result
}

// LoadSnapshot loads a metrics snapshot from disk
// Restores persisted counter values to trackers for continuity across restarts
func (m *Metrics) LoadSnapshot(data []byte) error {
	if !m.enabled {
		return nil
	}

	var snap MetricsSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return fmt.Errorf("failed to unmarshal snapshot: %w", err)
	}

	// Restore base values to trackers so they continue from persisted values
	if m.requestsTracker != nil && snap.Requests != nil {
		m.requestsTracker.SetBaseValues(snap.Requests)
	}
	if m.errorsTracker != nil && snap.Errors != nil {
		m.errorsTracker.SetBaseValues(snap.Errors)
	}
	if m.modelOutsTracker != nil && snap.ModelOuts != nil {
		m.modelOutsTracker.SetBaseValues(snap.ModelOuts)
	}
	if m.streamBytesTracker != nil && snap.StreamBytes != nil {
		m.streamBytesTracker.SetBaseValues(snap.StreamBytes)
	}
	if m.translationTracker != nil && snap.Translations != nil {
		m.translationTracker.SetBaseValues(snap.Translations)
	}
	if m.responseStoreTracker != nil && snap.ResponseStoreOps != nil {
		m.responseStoreTracker.SetBaseValues(snap.ResponseStoreOps)
	}

	m.mu.Lock()
	m.lastSnap = time.Unix(snap.Timestamp, 0)
	m.mu.Unlock()

	return nil
}

// LoadSnapshotFromFile loads a metrics snapshot from the default file location
func (m *Metrics) LoadSnapshotFromFile() error {
	if !m.enabled {
		return nil
	}

	filePath := m.dataDir + "/metrics.prom.json"
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // No snapshot file, that's fine
		}
		return err
	}

	return m.LoadSnapshot(data)
}

// NewLogger creates a new zap logger
func NewLogger(level string) *zap.Logger {
	var zapLevel zapcore.Level
	switch level {
	case "DEBUG":
		zapLevel = zapcore.DebugLevel
	case "INFO":
		zapLevel = zapcore.InfoLevel
	case "WARN":
		zapLevel = zapcore.WarnLevel
	case "ERROR":
		zapLevel = zapcore.ErrorLevel
	default:
		zapLevel = zapcore.InfoLevel
	}

	config := zap.NewProductionConfig()
	config.Level = zap.NewAtomicLevelAt(zapLevel)
	config.DisableStacktrace = true

	logger, _ := config.Build()
	return logger
}