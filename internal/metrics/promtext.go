// Parity: nvidia-python/src/key_pool.py:833-866 ; nvidia-python/src/main.py:2929-2942 ; openrouter/src/key_pool.py:319-336 ; openrouter/src/metrics.py:327-338 ; openrouter/src/main.py:3714-3722 ; nous/src/main.py:4061-4068 | METRICS-008
package metrics

import (
	"strconv"
	"strings"
)

// Content types of the three Prometheus text endpoints (Starlette appends the
// charset to media types that do not carry one).
const (
	ContentTypeNvidiaProm     = "text/plain; charset=utf-8"
	ContentTypeOpenRouterProm = "text/plain; version=0.0.4; charset=utf-8"
	ContentTypeNousProm       = "text/plain; charset=utf-8"
)

// NvidiaKeyGauge is the per-key data of wrapper_nvidia_key_* lines.
type NvidiaKeyGauge struct {
	Label       string
	RPM         int64
	InFlight    int64
	HardBlocked bool
	Unused429   int64
}

// NvidiaPoolGauges is the pool state rendered by NvidiaKeyPool.prom_metrics.
type NvidiaPoolGauges struct {
	KeysTotal      int64
	KeysAvailable  int64
	KeysBlocked    int64
	RPMTotal       int64
	InFlight       int64
	AvgLatencyMs24 int64
	Exhaustions24  int64
	ModelsCached   int64
	Keys           []NvidiaKeyGauge
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

func gauge(b *strings.Builder, name, help string, v int64) {
	b.WriteString("# HELP " + name + " " + help + "\n")
	b.WriteString("# TYPE " + name + " gauge\n")
	b.WriteString(name + " " + itoa(v) + "\n")
}

// NvidiaPoolText renders the pool gauges (ends with a newline).
func NvidiaPoolText(p NvidiaPoolGauges) string {
	var b strings.Builder
	gauge(&b, "wrapper_nvidia_keys_total", "Total API keys loaded", p.KeysTotal)
	gauge(&b, "wrapper_nvidia_keys_available", "Keys with soft RPM capacity", p.KeysAvailable)
	gauge(&b, "wrapper_nvidia_keys_blocked", "Keys blocked (exhausted/cooldown)", p.KeysBlocked)
	gauge(&b, "wrapper_nvidia_rpm_total", "Total virtual RPM capacity across all keys", p.RPMTotal)
	gauge(&b, "wrapper_nvidia_in_flight_total", "Currently processing requests", p.InFlight)
	gauge(&b, "wrapper_nvidia_avg_latency_ms_24h", "Average latency last 24h", p.AvgLatencyMs24)
	gauge(&b, "wrapper_nvidia_exhaustions_total_24h", "Key exhaustion events last 24h", p.Exhaustions24)
	gauge(&b, "wrapper_nvidia_models_cached", "Number of cached model IDs", p.ModelsCached)
	for _, k := range p.Keys {
		blocked := int64(0)
		if k.HardBlocked {
			blocked = 1
		}
		b.WriteString(`wrapper_nvidia_key_rpm{key="` + k.Label + `"} ` + itoa(k.RPM) + "\n")
		b.WriteString(`wrapper_nvidia_key_in_flight{key="` + k.Label + `"} ` + itoa(k.InFlight) + "\n")
		b.WriteString(`wrapper_nvidia_key_hard_blocked{key="` + k.Label + `"} ` + itoa(blocked) + "\n")
		b.WriteString(`wrapper_nvidia_key_unused_429_total{key="` + k.Label + `"} ` + itoa(k.Unused429) + "\n")
	}
	return b.String()
}

// NvidiaProm is the full GET /metrics/prom body: the pool text, a blank line
// (the pool text already ends with "\n" and the lines are joined with "\n"),
// then the two counters whose values come from the 24h summary window. There
// is no trailing newline.
func NvidiaProm(p NvidiaPoolGauges, requests24h, tokens24h int64) string {
	return NvidiaPoolText(p) + "\n" +
		"# HELP wrapper_nvidia_requests_total Total requests\n" +
		"# TYPE wrapper_nvidia_requests_total counter\n" +
		"wrapper_nvidia_requests_total " + itoa(requests24h) + "\n" +
		"# HELP wrapper_nvidia_tokens_total Total tokens\n" +
		"# TYPE wrapper_nvidia_tokens_total counter\n" +
		"wrapper_nvidia_tokens_total " + itoa(tokens24h)
}

// Prom renders the nvidia /metrics/prom body, reading the 24h summary (zeros
// when it fails, like summary.get(..., 0) on {}).
func (s *SQLStore) Prom(p NvidiaPoolGauges) string {
	sum, err := s.Summary("24h")
	if err != nil {
		sum = Summary{}
	}
	return NvidiaProm(p, sum.TotalRequests, sum.TotalTokens)
}

// OpenRouterKeyGauge is the per-key data of openrouter_key_* lines.
type OpenRouterKeyGauge struct {
	Label    string
	RPM      int64
	Blocked  bool
	Failures int64
}

// OpenRouterPoolGauges is the pool state rendered by OpenRouterPool.prom_metrics.
type OpenRouterPoolGauges struct {
	KeysTotal     int64
	KeysAvailable int64
	InFlight      int64
	Keys          []OpenRouterKeyGauge
}

// OpenRouterPoolText renders the pool lines (ends with a newline).
func OpenRouterPoolText(p OpenRouterPoolGauges) string {
	var b strings.Builder
	gauge(&b, "openrouter_keys_total", "Total keys", p.KeysTotal)
	gauge(&b, "openrouter_keys_available", "Available keys", p.KeysAvailable)
	gauge(&b, "openrouter_in_flight_total", "In flight", p.InFlight)
	for _, k := range p.Keys {
		blocked := int64(0)
		if k.Blocked {
			blocked = 1
		}
		b.WriteString(`openrouter_key_rpm{key="` + k.Label + `"} ` + itoa(k.RPM) + "\n")
		b.WriteString(`openrouter_key_blocked{key="` + k.Label + `"} ` + itoa(blocked) + "\n")
		b.WriteString(`openrouter_key_failures_total{key="` + k.Label + `"} ` + itoa(k.Failures) + "\n")
	}
	return b.String()
}

// OpenRouterRequestText is Metrics.prom_metrics (ends with a newline).
func OpenRouterRequestText(requests, tokens, errors int64) string {
	return "# HELP openrouter_requests_total Total requests\n" +
		"# TYPE openrouter_requests_total counter\n" +
		"openrouter_requests_total " + itoa(requests) + "\n" +
		"# HELP openrouter_tokens_total Total tokens\n" +
		"# TYPE openrouter_tokens_total counter\n" +
		"openrouter_tokens_total " + itoa(tokens) + "\n" +
		"# HELP openrouter_errors_total Total errors\n" +
		"# TYPE openrouter_errors_total counter\n" +
		"openrouter_errors_total " + itoa(errors) + "\n"
}

// Prom renders the openrouter body served on BOTH /metrics and /metrics/prom:
// pool text + "\n" + request text.
func (j *JSONStore) Prom(p OpenRouterPoolGauges) string {
	req, tin, tout, errs := j.Counters()
	return OpenRouterPoolText(p) + "\n" + OpenRouterRequestText(req, tin+tout, errs)
}

// NousProm is the nous /metrics/prom body: a single HELP line, no TYPE lines
// and no trailing newline.
func NousProm(requests, tokens int64) string {
	return "# HELP wrapper_nous_requests_total Total requests\n" +
		"wrapper_nous_requests_total " + itoa(requests) + "\n" +
		"wrapper_nous_tokens_total " + itoa(tokens)
}

// NousProm renders the nous body from the live counters.
func (j *JSONStore) NousProm() string {
	t := j.Totals()
	return NousProm(t.TotalRequests, t.TotalTokens)
}
