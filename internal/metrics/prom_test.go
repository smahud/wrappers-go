// Parity: nvidia-python/src/key_pool.py:833-866 ; nvidia-python/src/main.py:2929-2942 ; openrouter/src/key_pool.py:319-336 ; openrouter/src/metrics.py:327-338 ; nous/src/main.py:4061-4068 | METRICS-008, CONTRACT-042
package metrics

import (
	"strings"
	"testing"
)

const nvidiaPromGolden = `# HELP wrapper_nvidia_keys_total Total API keys loaded
# TYPE wrapper_nvidia_keys_total gauge
wrapper_nvidia_keys_total 3
# HELP wrapper_nvidia_keys_available Keys with soft RPM capacity
# TYPE wrapper_nvidia_keys_available gauge
wrapper_nvidia_keys_available 2
# HELP wrapper_nvidia_keys_blocked Keys blocked (exhausted/cooldown)
# TYPE wrapper_nvidia_keys_blocked gauge
wrapper_nvidia_keys_blocked 1
# HELP wrapper_nvidia_rpm_total Total virtual RPM capacity across all keys
# TYPE wrapper_nvidia_rpm_total gauge
wrapper_nvidia_rpm_total 120
# HELP wrapper_nvidia_in_flight_total Currently processing requests
# TYPE wrapper_nvidia_in_flight_total gauge
wrapper_nvidia_in_flight_total 4
# HELP wrapper_nvidia_avg_latency_ms_24h Average latency last 24h
# TYPE wrapper_nvidia_avg_latency_ms_24h gauge
wrapper_nvidia_avg_latency_ms_24h 812
# HELP wrapper_nvidia_exhaustions_total_24h Key exhaustion events last 24h
# TYPE wrapper_nvidia_exhaustions_total_24h gauge
wrapper_nvidia_exhaustions_total_24h 5
# HELP wrapper_nvidia_models_cached Number of cached model IDs
# TYPE wrapper_nvidia_models_cached gauge
wrapper_nvidia_models_cached 93
wrapper_nvidia_key_rpm{key="key1"} 7
wrapper_nvidia_key_in_flight{key="key1"} 2
wrapper_nvidia_key_hard_blocked{key="key1"} 0
wrapper_nvidia_key_unused_429_total{key="key1"} 0
wrapper_nvidia_key_rpm{key="key2"} 40
wrapper_nvidia_key_in_flight{key="key2"} 0
wrapper_nvidia_key_hard_blocked{key="key2"} 1
wrapper_nvidia_key_unused_429_total{key="key2"} 9

# HELP wrapper_nvidia_requests_total Total requests
# TYPE wrapper_nvidia_requests_total counter
wrapper_nvidia_requests_total 2
# HELP wrapper_nvidia_tokens_total Total tokens
# TYPE wrapper_nvidia_tokens_total counter
wrapper_nvidia_tokens_total 70`

func nvidiaPool() NvidiaPoolGauges {
	return NvidiaPoolGauges{
		KeysTotal: 3, KeysAvailable: 2, KeysBlocked: 1, RPMTotal: 120, InFlight: 4,
		AvgLatencyMs24: 812, Exhaustions24: 5, ModelsCached: 93,
		Keys: []NvidiaKeyGauge{
			{Label: "key1", RPM: 7, InFlight: 2},
			{Label: "key2", RPM: 40, HardBlocked: true, Unused429: 9},
		},
	}
}

func TestC_METRICS_008_nvidia_prom_text_golden(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	r.Record(Request{Model: "m", PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30})
	r.Record(Request{Model: "m", PromptTokens: 10, CompletionTokens: 30})
	got := r.SQL().Prom(nvidiaPool())
	if got != nvidiaPromGolden {
		t.Fatalf("nvidia prom mismatch\n got:\n%s\nwant:\n%s", got, nvidiaPromGolden)
	}
	if strings.HasSuffix(got, "\n") {
		t.Fatal("nvidia body has no trailing newline")
	}
	// values come from the 24h summary window (despite the _total suffix)
	clk.Advance(25 * 3600 * 1e9)
	got = r.SQL().Prom(NvidiaPoolGauges{})
	if !strings.Contains(got, "wrapper_nvidia_requests_total 0\n") || !strings.HasSuffix(got, "wrapper_nvidia_tokens_total 0") {
		t.Fatalf("24h window must age out requests: %s", got[len(got)-160:])
	}
	if ContentTypeNvidiaProm != "text/plain; charset=utf-8" {
		t.Fatalf("content type = %s", ContentTypeNvidiaProm)
	}
	// zero keys: gauges only, then the blank line and the counters
	empty := NvidiaProm(NvidiaPoolGauges{}, 0, 0)
	if !strings.Contains(empty, "wrapper_nvidia_models_cached 0\n\n# HELP wrapper_nvidia_requests_total") {
		t.Fatalf("empty pool text = %q", empty)
	}
}

const openrouterPromGolden = `# HELP openrouter_keys_total Total keys
# TYPE openrouter_keys_total gauge
openrouter_keys_total 2
# HELP openrouter_keys_available Available keys
# TYPE openrouter_keys_available gauge
openrouter_keys_available 1
# HELP openrouter_in_flight_total In flight
# TYPE openrouter_in_flight_total gauge
openrouter_in_flight_total 3
openrouter_key_rpm{key="key1"} 5
openrouter_key_blocked{key="key1"} 0
openrouter_key_failures_total{key="key1"} 2
openrouter_key_rpm{key="key2"} 0
openrouter_key_blocked{key="key2"} 1
openrouter_key_failures_total{key="key2"} 11

# HELP openrouter_requests_total Total requests
# TYPE openrouter_requests_total counter
openrouter_requests_total 3
# HELP openrouter_tokens_total Total tokens
# TYPE openrouter_tokens_total counter
openrouter_tokens_total 17
# HELP openrouter_errors_total Total errors
# TYPE openrouter_errors_total counter
openrouter_errors_total 1
`

func TestC_METRICS_008_openrouter_prom_text_golden(t *testing.T) {
	clk := newFakeClock()
	r := newJS(t, ProfileOpenRouter, clk, "", 0)
	r.Record(Request{Model: "m", Status: 200, PromptTokens: 10, CompletionTokens: 5})
	r.Record(Request{Model: "m", Status: 500, PromptTokens: 1, CompletionTokens: 1})
	r.Record(Request{Model: "m", Status: 200})
	got := r.JSON().Prom(OpenRouterPoolGauges{
		KeysTotal: 2, KeysAvailable: 1, InFlight: 3,
		Keys: []OpenRouterKeyGauge{{Label: "key1", RPM: 5, Failures: 2}, {Label: "key2", Blocked: true, Failures: 11}},
	})
	if got != openrouterPromGolden {
		t.Fatalf("openrouter prom mismatch\n got:\n%s\nwant:\n%s", got, openrouterPromGolden)
	}
	if !strings.HasSuffix(got, "\n") {
		t.Fatal("openrouter body ends with a newline")
	}
	if ContentTypeOpenRouterProm != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("content type = %s", ContentTypeOpenRouterProm)
	}
	// the request metrics text stands alone with three counters, HELP then TYPE
	if got := OpenRouterRequestText(1, 2, 3); !strings.HasPrefix(got, "# HELP openrouter_requests_total Total requests\n# TYPE openrouter_requests_total counter\nopenrouter_requests_total 1\n") {
		t.Fatalf("request text = %q", got)
	}
}

func TestC_METRICS_008_nous_prom_text_golden(t *testing.T) {
	clk := newFakeClock()
	r := newJS(t, ProfileNous, clk, "", 0)
	r.Record(Request{Model: "m", Status: 200, PromptTokens: 10, CompletionTokens: 5})
	r.Record(Request{Model: "m", Status: 500, Error: true, PromptTokens: 1, CompletionTokens: 1})
	const want = "# HELP wrapper_nous_requests_total Total requests\nwrapper_nous_requests_total 2\nwrapper_nous_tokens_total 17"
	if got := r.JSON().NousProm(); got != want {
		t.Fatalf("nous prom = %q, want %q", got, want)
	}
	if strings.Contains(r.JSON().NousProm(), "# TYPE") || strings.HasSuffix(r.JSON().NousProm(), "\n") {
		t.Fatal("nous text has no TYPE lines and no trailing newline")
	}
	if ContentTypeNousProm != "text/plain; charset=utf-8" {
		t.Fatalf("content type = %s", ContentTypeNousProm)
	}
}

func TestC_CONTRACT_042_prom_text_exposes_no_key_material_only_labels(t *testing.T) {
	// Prom builders accept labels only (never Secret values), so the secret
	// cannot be rendered; the fake key is not part of any input type.
	got := NvidiaPoolText(NvidiaPoolGauges{Keys: []NvidiaKeyGauge{{Label: "key1"}}})
	if strings.Contains(got, "nvapi") || !strings.Contains(got, `{key="key1"}`) {
		t.Fatalf("prom text = %s", got)
	}
}
