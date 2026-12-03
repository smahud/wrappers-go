// Parity: nvidia-python/src/key_pool.py:766-879 | KEYPOOL-031, KEYPOOL-033, KEYPOOL-034
package keypool

import (
	"fmt"
	"time"

	"github.com/smahud/wrappers-go/internal/errclass"
)

// HealInFlight corrects stuck in_flight counters.
// If in_flight > 0 and last_used > threshold (default 600s), or in_flight > 0 and last_used == 0,
// the in_flight counter is reset to 0.
func (p *NvidiaPool) HealInFlight() {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.cfg.now()
	threshold := time.Duration(errclass.EnvInt(p.cfg.LookupEnv, "HEAL_INFLIGHT_THRESHOLD_SEC", 600)) * time.Second
	totalFixed := 0

	for _, e := range p.keys {
		if e.inFlight > 0 && !e.lastUsed.IsZero() && now.Sub(e.lastUsed) > threshold {
			p.cfg.log("warning", fmt.Sprintf("[wrapper-nvidia] heal_in_flight: %s in_flight %d stuck since lastUsed %ds ago -> 0", e.label, e.inFlight, int(now.Sub(e.lastUsed).Seconds())))
			e.inFlight = 0
			totalFixed++
		} else if e.inFlight > 0 && e.lastUsed.IsZero() {
			p.cfg.log("warning", fmt.Sprintf("[wrapper-nvidia] heal_in_flight: %s in_flight %d with no lastUsed -> 0", e.label, e.inFlight))
			e.inFlight = 0
			totalFixed++
		}
	}
	if totalFixed > 0 {
		p.cfg.log("info", fmt.Sprintf("[wrapper-nvidia] heal_in_flight: %d key(s) corrected", totalFixed))
	}
}

// PromMetrics returns the Prometheus metrics text for the pool.
func (p *NvidiaPool) PromMetrics() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.cfg.now()
	stats := p.allStatsLocked(now)

	lines := []string{
		"# HELP wrapper_nvidia_keys_total Total API keys loaded",
		"# TYPE wrapper_nvidia_keys_total gauge",
		fmt.Sprintf("wrapper_nvidia_keys_total %d", p.totalKeysLocked()),
		"# HELP wrapper_nvidia_keys_available Keys with soft RPM capacity",
		"# TYPE wrapper_nvidia_keys_available gauge",
		fmt.Sprintf("wrapper_nvidia_keys_available %d", p.availableLocked(now)),
		"# HELP wrapper_nvidia_keys_blocked Keys blocked (exhausted/cooldown)",
		"# TYPE wrapper_nvidia_keys_blocked gauge",
		fmt.Sprintf("wrapper_nvidia_keys_blocked %d", p.blockedKeysLocked(now)),
		"# HELP wrapper_nvidia_rpm_total Total virtual RPM capacity across all keys",
		"# TYPE wrapper_nvidia_rpm_total gauge",
		fmt.Sprintf("wrapper_nvidia_rpm_total %d", p.totalSoftCapacityLocked(now)),
		"# HELP wrapper_nvidia_in_flight_total Currently processing requests",
		"# TYPE wrapper_nvidia_in_flight_total gauge",
		fmt.Sprintf("wrapper_nvidia_in_flight_total %d", p.inFlightLocked()),
		"# HELP wrapper_nvidia_avg_latency_ms_24h Average latency last 24h",
		"# TYPE wrapper_nvidia_avg_latency_ms_24h gauge",
		fmt.Sprintf("wrapper_nvidia_avg_latency_ms_24h %d", p.avgLatency24hLocked()),
		"# HELP wrapper_nvidia_exhaustions_total_24h Key exhaustion events last 24h",
		"# TYPE wrapper_nvidia_exhaustions_total_24h gauge",
		fmt.Sprintf("wrapper_nvidia_exhaustions_total_24h %d", p.exhaust24hLocked()),
		"# HELP wrapper_nvidia_models_cached Number of cached model IDs",
		"# TYPE wrapper_nvidia_models_cached gauge",
		fmt.Sprintf("wrapper_nvidia_models_cached %d", len(p.modelsCachedLocked())),
	}

	for _, s := range stats {
		label := s.Label
		lines = append(lines,
			fmt.Sprintf("wrapper_nvidia_key_rpm{key=\"%s\"} %d", label, s.CurrentRPM),
			fmt.Sprintf("wrapper_nvidia_key_in_flight{key=\"%s\"} %d", label, s.InFlight),
			fmt.Sprintf("wrapper_nvidia_key_hard_blocked{key=\"%s\"} %d", label, boolToInt(s.HardBlocked)),
			fmt.Sprintf("wrapper_nvidia_key_unused_429_total{key=\"%s\"} %d", label, s.Total429s),
		)
	}

	return lines
}

// PromMetricsString returns the Prometheus metrics as a single string.
func (p *NvidiaPool) PromMetricsString() string {
	lines := p.PromMetrics()
	result := ""
	for _, line := range lines {
		result += line + "\n"
	}
	return result
}

// boolToInt converts bool to int for Prometheus.
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ModelsCached returns the cached model IDs.
func (p *NvidiaPool) ModelsCached() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.modelsCachedLocked()...)
}

func (p *NvidiaPool) modelsCachedLocked() []string {
	return p.modelCache
}

// ModelsMetadata returns the cached model metadata.
func (p *NvidiaPool) ModelsMetadata() map[string]map[string]interface{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := make(map[string]map[string]interface{}, len(p.modelMetadata))
	for k, v := range p.modelMetadata {
		m[k] = v
	}
	return m
}

// SetModelsCache sets the cached models and metadata (called from model refresh).
func (p *NvidiaPool) SetModelsCache(models []string, metadata map[string]map[string]interface{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.modelCache = append([]string(nil), models...)
	p.modelMetadata = metadata
}

// OnModelsRefresh sets the callback invoked after a successful model refresh.
func (p *NvidiaPool) SetOnModelsRefresh(fn func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onModelsRefresh = fn
}

// callOnModelsRefresh invokes the callback if set.
func (p *NvidiaPool) callOnModelsRefresh() {
	p.mu.Lock()
	fn := p.onModelsRefresh
	p.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// SetMetricsCallbacks sets the callbacks for Prometheus metrics (avg latency and exhaustion count).
func (p *NvidiaPool) SetMetricsCallbacks(avgLatency24h func() int, exhaust24h func() int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.metricsAvgLatency24h = avgLatency24h
	p.metricsExhaust24h = exhaust24h
}

// RefreshModels forces a model catalog refresh.
// This is a stub - the actual refresh logic lives in the service layer.
func (p *NvidiaPool) RefreshModels() []string {
	// The actual fetch is done by the service; this just returns current cache.
	return p.ModelsCached()
}

// totalKeysLocked returns total key count (mu must be held).
func (p *NvidiaPool) totalKeysLocked() int {
	return len(p.keys)
}

// TotalKeys returns total key count.
func (p *NvidiaPool) TotalKeys() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.totalKeysLocked()
}

// blockedKeysLocked returns blocked key count (mu must be held).
func (p *NvidiaPool) blockedKeysLocked(now time.Time) int {
	n := 0
	for _, e := range p.keys {
		if e.isHardBlocked(now) {
			n++
		}
	}
	return n
}

// inFlightLocked returns total in-flight count (mu must be held).
func (p *NvidiaPool) inFlightLocked() int {
	n := 0
	for _, e := range p.keys {
		n += e.inFlight
	}
	return n
}

// avgLatency24hLocked returns the 24h average latency (mu must be held).
func (p *NvidiaPool) avgLatency24hLocked() int {
	if p.metricsAvgLatency24h != nil {
		return p.metricsAvgLatency24h()
	}
	return 0
}

// exhaust24hLocked returns the 24h exhaustion count (mu must be held).
func (p *NvidiaPool) exhaust24hLocked() int {
	if p.metricsExhaust24h != nil {
		return p.metricsExhaust24h()
	}
	return 0
}

// totalSoftCapacityLocked returns total soft capacity (mu must be held).
func (p *NvidiaPool) totalSoftCapacityLocked(now time.Time) int {
	n := 0
	for _, e := range p.keys {
		if v := p.effSoft(e) - e.currentRPM(now); v > 0 {
			n += v
		}
	}
	return n
}

// allStatsLocked returns all key stats (mu must be held).
func (p *NvidiaPool) allStatsLocked(now time.Time) []NvidiaKeyStats {
	out := make([]NvidiaKeyStats, 0, len(p.keys))
	for _, e := range p.keys {
		out = append(out, p.statsLocked(e, now))
	}
	return out
}

// SetModelCache sets the model cache directly (for testing).
func (p *NvidiaPool) SetModelCache(models []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.modelCache = append([]string(nil), models...)
}

// ModelCache returns the current model cache.
func (p *NvidiaPool) ModelCache() []string {
	return p.ModelsCached()
}

// Add internal fields to NvidiaPool for model cache and metadata.
// This is done by embedding the fields in the struct.
