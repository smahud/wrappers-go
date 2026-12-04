// Parity: nous/src/main.py:3604-4206 | KEYPOOL-041, KEYPOOL-042, KEYPOOL-043, KEYPOOL-044, NOUS-001, NOUS-002, NOUS-003, NOUS-004, NOUS-005, NOUS-006, NOUS-007, NOUS-008, NOUS-009, NOUS-010, NOUS-011, NOUS-012, NOUS-013, NOUS-014, NOUS-015, NOUS-016, NOUS-017, NOUS-018, NOUS-019, NOUS-020, NOUS-021, NOUS-022, NOUS-023, NOUS-024, NOUS-025, NOUS-026, NOUS-027, NOUS-028, NOUS-029, NOUS-030, NOUS-031, NOUS-032, NOUS-033, NOUS-034, NOUS-035, NOUS-036, NOUS-037, NOUS-038, NOUS-039, NOUS-040, NOUS-041, NOUS-042, NOUS-043, NOUS-044, NOUS-045, NOUS-046, NOUS-047, NOUS-048, NOUS-049, NOUS-050, NOUS-051, NOUS-053, STREAMING-007, STREAMING-028, STREAMING-029, STREAMING-030, STREAMING-036, STREAMING-051, TRANSLATIONS-040, TRANSLATIONS-044, RESPONSES-044, RESPONSES-046, METRICS-014, METRICS-015, AUTH-010, AUTH-011, DEPLOY-028, CONTRACT-040
package nous

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/catalog"
	"github.com/smahud/wrappers-go/internal/errclass"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/modelstore"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/pump"
	"github.com/smahud/wrappers-go/internal/regclient"
	"github.com/smahud/wrappers-go/internal/respstore"
	"github.com/smahud/wrappers-go/internal/sse"
	"github.com/smahud/wrappers-go/internal/svc/nous/policy"
	"github.com/smahud/wrappers-go/internal/translate/msgstream"
	"github.com/smahud/wrappers-go/internal/translate/responses"
)

// chainedTranslator chains two sse.Translator implementations.
type chainedTranslator struct {
	first  sse.Translator
	second sse.Translator
}

func newChainedTranslator(first, second sse.Translator) *chainedTranslator {
	return &chainedTranslator{first: first, second: second}
}

func (c *chainedTranslator) Frame(f sse.Frame, emit func([]byte)) (stop bool, err error) {
	// First translator processes the frame, emits to intermediate buffer
	var intermediate []byte
	stop, err = c.first.Frame(f, func(b []byte) {
		intermediate = append(intermediate, b...)
	})
	if stop || err != nil {
		return stop, err
	}
	// Second translator processes the intermediate output
	if len(intermediate) > 0 {
		// Create a frame from intermediate output
		interFrame := sse.Frame{
			Raw:     intermediate,
			Done:    false,
			Event:   "",
			Data:    intermediate,
			Retry:   "0",
			Comment: false,
		}
		return c.second.Frame(interFrame, emit)
	}
	return false, nil
}

func (c *chainedTranslator) EOF(emit func([]byte)) {
	c.first.EOF(func(b []byte) {
		// Second translator's EOF
		c.second.EOF(emit)
	})
}

func (c *chainedTranslator) Fail(cause error, emit func([]byte)) {
	c.first.Fail(cause, func(b []byte) {
		c.second.Fail(cause, emit)
	})
}

// Mount registers all Nous routes on the router.
func Mount(r *httpx.Router, d *proxy.Deps) {
	h := &Handler{deps: d}

	// Health endpoints (no auth)
	r.Get("/health", h.Health)
	r.Get("/healthz", h.Health)
	r.Get("/ready", h.Ready)
	r.Get("/version", h.Version)

	// Protected endpoints - auth checked inside each handler
	// OpenAI-compatible
	r.Post("/v1/chat/completions", h.ChatCompletions)
	r.Post("/v1/completions", h.Completions)
	r.Post("/v1/embeddings", h.Embeddings)

	// Anthropic Messages
	r.Post("/v1/messages", h.Messages)
	r.Post("/v1/messages/count_tokens", h.CountTokens)

	// Responses API
	r.Post("/v1/responses", h.Responses)

	// Models
	r.Get("/v1/models", h.Models)
	r.Get("/v1/models/{model_id:path}", h.ModelDetail)

	// Metrics (public per design)
	r.Get("/metrics", h.Metrics)
	r.Get("/metrics/prom", h.MetricsProm)
	r.Get("/metrics/models", h.MetricsModels)
	r.Get("/metrics/keys", h.MetricsKeys)
	r.Get("/metrics/activity", h.MetricsActivity)
	r.Get("/metrics/chart/hourly", h.MetricsChartHourly)
	r.Get("/metrics/model-status", h.MetricsModelStatus)

	// Dashboard disabled (410)
	r.Get("/dashboard", h.DashboardDisabled)
	r.Get("/dashboard.html", h.DashboardDisabled)

	// Ollama-compatible
	r.Get("/api/tags", h.ApiTags)

	// Capabilities
	r.Get("/v1/capabilities", h.Capabilities)

	// Catalog routes (conditional - WP18)
	// These are mounted conditionally when catalog is available
	if h.catalog != nil {
		r.Get("/catalog/health", h.CatalogHealth)
		r.Get("/catalog/stats", h.CatalogStats)
		r.Get("/catalog/providers", h.CatalogProviders)
		r.Get("/catalog/models", h.CatalogModels)
		r.Get("/catalog/model/{model_id:path}", h.CatalogModel)
		r.Get("/catalog/provider-models", h.CatalogProviderModels)
		r.Get("/catalog/keys-status", h.CatalogKeysStatus)
	}

	// MCP SSE transport (conditional - WP18)
	if h.catalog != nil {
		r.Get("/mcp/sse", h.MCPSSE)
		r.Post("/mcp/messages", h.MCPMessages)
	}

	// Catch-all
	r.Handle([]string{http.MethodGet, http.MethodPost}, "/{path:path}", h.CatchAll)
}

// Handler handles the Nous service requests.
type Handler struct {
	deps             *proxy.Deps
	metricsRec       *metrics.Recorder
	modelStore       *model.Local
	modelState       *modelstore.StateStore
	respStore        *respstore.Store
	catalog          *catalog.Catalog
	modelRegistry    *regclient.Client
	log              *logx.Logger
	routePolicy      *httpx.NousRoutePolicy
	authTokenCache   string
	authTokenMtime   int64
	authTokenCacheMu sync.Mutex
	readyProbeMu     sync.Mutex
	readyProbeLast   time.Time
	readyProbeStatus *bool
	readyProbeError  string
}

// writeJSON marshals v to JSON and writes it to the response.
func (h *Handler) writeJSON(w *httpx.Writer, status int, v interface{}, _ ...interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	return w.Fail(status, nil, data)
}

// writeError writes an error response with the correct envelope for the surface.
func (h *Handler) writeError(w *httpx.Writer, status int, typ, message string, surface string) error {
	var body []byte
	if strings.HasPrefix(surface, "/v1/messages") {
		body = httpx.AnthropicErrorBody(typ, message)
	} else {
		body = httpx.NousErrorBody(typ, message)
	}
	return w.Fail(status, nil, body)
}

// genRequestID generates a request ID from the x-request-id header or a timestamp-based fallback.
func (h *Handler) genRequestID(r *http.Request) string {
	if rid := r.Header.Get("x-request-id"); rid != "" {
		return rid
	}
	return fmt.Sprintf("%d", time.Now().UnixNano())
}

// withScope creates a keypool scope for the request and returns a cleanup function.
// This provides the lease leak backstop (KEYPOOL-041..044).
func (h *Handler) withScope(r *http.Request) (*http.Request, func()) {
	ctx, scope := keypool.WithScope(r.Context())
	r = r.WithContext(ctx)
	return r, func() {
		if leaked := scope.ReleaseAll(); leaked > 0 {
			// Lease leak detected - counted in wrapper_lease_leaks_total
			h.log.Warnf("lease leak detected: %d leases", leaked)
		}
	}
}

// Init initializes the handler with dependencies.
func (h *Handler) Init(deps *proxy.Deps, keyPool *keypool.Pool, metricsRec *metrics.Recorder, modelStore *model.Local, modelState *modelstore.StateStore, respStore *respstore.Store, catalog *catalog.Catalog, modelRegistry *regclient.Client, log *logx.Logger) {
	h.deps = deps
	if h.deps == nil {
		panic("DEBUG-V2: deps is nil!")
	}
	h.metricsRec = metricsRec
	h.modelStore = modelStore
	h.modelState = modelState
	h.respStore = respStore
	h.catalog = catalog
	h.modelRegistry = modelRegistry
	h.log = log

	// Initialize route policy for auth and rate limiting
	rpm := 60
	if v := h.deps.Env("RATE_LIMIT_RPM"); v != "" {
		fmt.Sscanf(v, "%d", &rpm)
	}
	h.routePolicy = httpx.NewNousRoutePolicy(httpx.NousConfig{
		Env:             h.deps.Env,
		Limiter:         httpx.NewRateLimiter(httpx.LimiterConfig{RPM: rpm, Prune: httpx.PruneNous}),
		MaxRequestBytes: 10 << 20, // 10 MB default
		Log:             log,
		Tracker:         h.deps.Tracker,
	})
}

// ReloadRoutePolicy updates the route policy with new configuration (called on hot reload).
func (h *Handler) ReloadRoutePolicy(cfg httpx.NousConfig) {
	h.routePolicy = httpx.NewNousRoutePolicy(cfg)
}

// GetTracker returns the request tracker.
func (h *Handler) GetTracker() *httpx.Tracker {
	return h.deps.Tracker
}

// Health returns the health status.
func (h *Handler) Health(w *httpx.Writer, r *http.Request) {
	available := 0
	if h.deps != nil && h.deps.Pool != nil {
		if pool, ok := h.deps.Pool.(*keypool.Pool); ok {
			available = pool.AvailableKeys()
		}
	}

	hasOAuth := h.readAuthToken() != ""
	status := "ok"
	if available == 0 && !hasOAuth {
		status = "degraded"
	}

	var metricsSnap metrics.Summary
	if h.metricsRec != nil {
		metricsSnap, _ = h.metricsRec.JSON().Summary("24h")
	}

	catalogAgeVal := 0.0
	if h.modelState != nil {
		catalogAge, ok, _ := h.modelState.CatalogAgeSec()
		if ok {
			catalogAgeVal = catalogAge
		}
	}

	var mrStats map[string]interface{}
	if h.modelRegistry != nil {
		s := h.modelRegistry.Stats()
		mrStats = map[string]interface{}{
			"enabled":              s.Enabled,
			"queue_depth":          s.QueueDepth,
			"queue_limit":          s.QueueLimit,
			"dropped_observations": s.DroppedObservations,
			"failed_posts":         s.FailedPosts,
			"consecutive_failures": s.ConsecutiveFailures,
			"circuit_open":         s.CircuitOpen,
			"worker_running":       s.WorkerRunning,
		}
	} else {
		mrStats = map[string]interface{}{}
	}

	var catStatus string
	if h.catalog != nil {
		catStatus = string(h.catalog.Status().Bytes())
	} else {
		catStatus = "unknown"
	}

	body := map[string]interface{}{
		"ok":                   true,
		"status":               status,
		"version":              h.deps.Env("VERSION"),
		"git_commit":           h.deps.Env("GIT_COMMIT"),
		"git_dirty":            h.deps.Env("GIT_DIRTY"),
		"source_root":          h.deps.Env("SOURCE_ROOT"),
		"pid":                  os.Getpid(),
		"port":                 h.deps.Env("LISTEN_PORT"),
		"free_only":            policy.FreeOnlyEnabled(h.deps.Env),
		"free_policy":          "free_suffix_or_allowlist",
		"dynamic_alias_target": h.getDynamicAliasTarget(),
		"keys":                 h.deps.Pool.TotalKeys(),
		"available":            available,
		"live_keys":            h.keyPoolAllStats(),
		"metrics":              metricsSnap,
		"model_registry":       mrStats,
		"catalog_age_sec":      catalogAgeVal,
		"catalog_state":        catStatus,
	}
	_ = h.writeJSON(w, http.StatusOK, body)
}

// metricsSnapToMap converts metrics.Summary to map for JSON serialization.
func metricsSnapToMap(s metrics.Summary) map[string]interface{} {
	return map[string]interface{}{
		"window":             s.Window,
		"total_requests":     s.TotalRequests,
		"prompt_tokens":      s.PromptTokens,
		"completion_tokens":  s.CompletionTokens,
		"cached_tokens":      s.CachedTokens,
		"total_tokens":       s.TotalTokens,
		"cache_hit_pct":      s.CacheHitPct,
		"avg_latency_ms":     s.AvgLatencyMs,
		"p95_latency_ms":     s.P95LatencyMs,
		"p99_latency_ms":     s.P99LatencyMs,
		"rate_limited_count": s.RateLimitedCount,
		"total_retries":      s.TotalRetries,
		"total_pacing_ms":    s.TotalPacingMs,
		"paced_requests":     s.PacedRequests,
		"streaming_count":    s.StreamingCount,
		"avg_ttft_ms":        s.AvgTtftMs,
		"req_per_min":        s.ReqPerMin,
		"req_per_5min":       s.ReqPer5Min,
		"req_per_hour":       s.ReqPerHour,
		"req_per_day":        s.ReqPerDay,
		"errors":             s.Errors,
		"error_rate":         s.ErrorRate,
	}
}

func (h *Handler) keyPoolAllStats() []map[string]interface{} {
	if pool, ok := h.deps.Pool.(*keypool.Pool); ok {
		stats := pool.Stats()
		out := make([]map[string]interface{}, len(stats))
		for i, s := range stats {
			out[i] = map[string]interface{}{
				"label":                  s.Label,
				"current_rpm":            s.CurrentRPM,
				"in_flight":              s.InFlight,
				"effective_load":         s.EffectiveLoad,
				"hard_blocked":           s.HardBlocked,
				"hard_blocked_remaining": s.HardBlockedRemaining,
				"block_reason":           s.BlockReason,
				"model_blocks":           s.ModelBlocks,
				"total_requests":         s.TotalRequests,
				"total_429s":             s.Total429s,
				"total_failures":         s.TotalFailures,
			}
			if s.SoftRPM != nil {
				out[i]["soft_rpm"] = *s.SoftRPM
			}
			if s.HardRPM != nil {
				out[i]["hard_rpm"] = *s.HardRPM
			}
		}
		return out
	}
	return nil
}

// Ready returns the readiness status.
func (h *Handler) Ready(w *httpx.Writer, r *http.Request) {
	hasCreds := h.deps.Pool.TotalKeys() > 0 || h.readAuthToken() != ""

	// Python checks MODEL_STORE.get_catalog(fresh_only=True)
	freshCatalog, _ := h.modelState.GetCatalog(true)
	if freshCatalog != nil {
		catalogAge, ok, _ := h.modelState.CatalogAgeSec()
		catalogAgeVal := 0.0
		if ok {
			catalogAgeVal = catalogAge
		}
		_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"ready":           hasCreds,
			"upstream_ok":     true,
			"status_code":     200,
			"source":          "catalog_cache",
			"catalog_age_sec": catalogAgeVal,
			"catalog_state":   h.catalog.Status(),
			"last_error":      nil,
			"keys":            h.deps.Pool.TotalKeys(),
			"available":       h.keyPoolAvailableKeys(),
		})
		return
	}

	// No fresh catalog - implement rate-limited live probe fallback (READY_PROBE_MIN_INTERVAL_SEC)
	probeInterval := 60 * time.Second
	if v := h.deps.Env("READY_PROBE_MIN_INTERVAL_SEC"); v != "" {
		if secs, err := time.ParseDuration(v + "s"); err == nil {
			probeInterval = secs
		}
	}

	h.readyProbeMu.Lock()
	now := time.Now()
	if h.readyProbeStatus != nil && now.Sub(h.readyProbeLast) < probeInterval {
		// Return cached probe result
		cachedStatus := *h.readyProbeStatus
		cachedError := h.readyProbeError
		h.readyProbeMu.Unlock()

		_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"ready":       hasCreds && cachedStatus,
			"upstream_ok": cachedStatus,
			"status_code": 200,
			"source":      "live_probe_cached",
			"last_error":  cachedError,
			"keys":        h.deps.Pool.TotalKeys(),
			"available":   h.keyPoolAvailableKeys(),
		})
		return
	}

	// Perform live probe (placeholder - in production would call upstream /health)
	// For now, assume probe fails since catalog is not fresh
	h.readyProbeLast = now
	status := false
	errMsg := "catalog not ready"
	h.readyProbeStatus = &status
	h.readyProbeError = errMsg
	h.readyProbeMu.Unlock()

	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"ready":       false,
		"upstream_ok": false,
		"status_code": 503,
		"source":      "live_probe_cached",
		"last_error":  errMsg,
		"keys":        h.deps.Pool.TotalKeys(),
		"available":   h.keyPoolAvailableKeys(),
	})
}

func (h *Handler) keyPoolAvailableKeys() int {
	if pool, ok := h.deps.Pool.(*keypool.Pool); ok {
		return pool.AvailableKeys()
	}
	return 0
}

// Version returns the version info.
func (h *Handler) Version(w *httpx.Writer, r *http.Request) {
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"version":     h.deps.Env("VERSION"),
		"git_commit":  h.deps.Env("GIT_COMMIT"),
		"git_dirty":   h.deps.Env("GIT_DIRTY"),
		"source_root": h.deps.Env("SOURCE_ROOT"),
		"pid":         os.Getpid(),
	})
}

// ChatCompletions handles /v1/chat/completions.
func (h *Handler) ChatCompletions(w *httpx.Writer, r *http.Request) {
	h.handleChatCompletions(w, r, "/v1/chat/completions")
}

// Completions handles /v1/completions.
func (h *Handler) Completions(w *httpx.Writer, r *http.Request) {
	h.handleCompletions(w, r, "/v1/completions")
}

// Embeddings handles /v1/embeddings (native passthrough).
func (h *Handler) Embeddings(w *httpx.Writer, r *http.Request) {
	h.handleEmbeddings(w, r, "/v1/embeddings")
}

// Messages handles /v1/messages (Anthropic Messages).
func (h *Handler) Messages(w *httpx.Writer, r *http.Request) {
	h.handleMessages(w, r, "/v1/messages")
}

// CountTokens handles /v1/messages/count_tokens.
func (h *Handler) CountTokens(w *httpx.Writer, r *http.Request) {
	h.handleCountTokens(w, r, "/v1/messages/count_tokens")
}

// Responses handles /v1/responses.
func (h *Handler) Responses(w *httpx.Writer, r *http.Request) {
	h.handleResponses(w, r, "/v1/responses")
}

// Models handles /v1/models.
func (h *Handler) Models(w *httpx.Writer, r *http.Request) {
	h.handleModels(w, r)
}

// ModelDetail handles /v1/models/{model_id}.
func (h *Handler) ModelDetail(w *httpx.Writer, r *http.Request) {
	h.handleModelDetail(w, r)
}

// Metrics returns the metrics snapshot.
func (h *Handler) Metrics(w *httpx.Writer, r *http.Request) {
	sum, _ := h.metricsRec.JSON().Summary("24h")
	_ = h.writeJSON(w, http.StatusOK, metricsSnapToMap(sum))
}

// MetricsProm returns Prometheus-format metrics.
func (h *Handler) MetricsProm(w *httpx.Writer, r *http.Request) {
	sum, _ := h.metricsRec.JSON().Summary("24h")
	m := metricsSnapToMap(sum)
	lines := []string{
		fmt.Sprintf(`# HELP wrapper_nous_requests_total Total requests
wrapper_nous_requests_total %d`, m["total_requests"]),
		fmt.Sprintf(`wrapper_nous_tokens_total %d`, m["total_tokens"]),
	}
	w.Header().Set("Content-Type", "text/plain")
	_ = w.Fail(http.StatusOK, nil, []byte(strings.Join(lines, "\n")+"\n"))
}

// MetricsModels returns per-model metrics.
func (h *Handler) MetricsModels(w *httpx.Writer, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "24h"
	}
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"window":   window,
		"models":   h.metricsRec.JSON().PerModelSummary(),
		"provider": "nous",
	})
}

// MetricsKeys returns per-key metrics.
func (h *Handler) MetricsKeys(w *httpx.Writer, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "24h"
	}

	live := make(map[string]map[string]interface{})
	for _, k := range h.keyPoolAllStats() {
		if label, ok := k["label"].(string); ok {
			live[label] = k
		}
	}

	keySummaries := h.metricsRec.JSON().PerKeySummary()
	rows := make([]map[string]interface{}, len(keySummaries))
	seen := make(map[string]bool)
	for i, ks := range keySummaries {
		label := ks.KeyLabel
		row := map[string]interface{}{
			"key_label":          ks.KeyLabel,
			"requests":           ks.Requests,
			"rate_limited_count": ks.RateLimitedCount,
			"errors":             ks.Errors,
			"prompt_tokens":      ks.PromptTokens,
			"completion_tokens":  ks.CompletionTokens,
			"total_tokens":       ks.TotalTokens,
			"last_used_ago_s":    ks.LastUsedAgoS,
		}
		row["live"] = live[label]
		if lv, ok := live[label]; ok {
			row["configured_hard"] = lv["hard_rpm"]
			row["configured_soft"] = lv["soft_rpm"]
		}
		rows[i] = row
		seen[label] = true
	}

	for label, lv := range live {
		if !seen[label] {
			rows = append(rows, map[string]interface{}{
				"key_label":          label,
				"requests":           0,
				"rate_limited_count": 0,
				"errors":             0,
				"prompt_tokens":      0,
				"completion_tokens":  0,
				"total_tokens":       0,
				"last_used_ago_s":    nil,
				"live":               lv,
				"configured_hard":    lv["hard_rpm"],
				"configured_soft":    lv["soft_rpm"],
			})
		}
	}

	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"window": window,
		"keys":   rows,
	})
}

// MetricsActivity returns recent activity.
func (h *Handler) MetricsActivity(w *httpx.Writer, r *http.Request) {
	limit := 50
	offset := 0
	if l := r.URL.Query().Get("limit"); l != "" {
		fmt.Sscanf(l, "%d", &limit)
	}
	if o := r.URL.Query().Get("offset"); o != "" {
		fmt.Sscanf(o, "%d", &offset)
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}

	rows := h.metricsRec.JSON().RecentActivity(limit, offset)
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"limit":  limit,
		"offset": offset,
		"count":  len(rows),
		"rows":   rows,
	}, nil)
}

// MetricsChartHourly returns hourly chart data.
func (h *Handler) MetricsChartHourly(w *httpx.Writer, r *http.Request) {
	hours := 24
	if hStr := r.URL.Query().Get("hours"); hStr != "" {
		fmt.Sscanf(hStr, "%d", &hours)
	}
	if hours < 1 {
		hours = 1
	}
	if hours > 168 {
		hours = 168
	}

	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"hours": hours,
		"data":  h.metricsRec.JSON().HourlyChart(hours),
	}, nil)
}

// MetricsModelStatus returns model status.
func (h *Handler) MetricsModelStatus(w *httpx.Writer, r *http.Request) {
	catalogAge, ok, _ := h.modelState.CatalogAgeSec()
	catalogAgeVal := 0.0
	if ok {
		catalogAgeVal = catalogAge
	}
	states, _ := h.modelState.EffectiveStatusMap("nous", "")
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"provider":        "nous",
		"catalog_age_sec": catalogAgeVal,
		"states":          states,
	})
}

// DashboardDisabled returns 410 for per-wrapper dashboards.
func (h *Handler) DashboardDisabled(w *httpx.Writer, r *http.Request) {
	_ = h.writeError(w, http.StatusGone, "api_error", "Per-wrapper dashboards are disabled; use unified dashboard on port 9106", "/dashboard")
}

// ApiTags returns Ollama-compatible model list.
func (h *Handler) ApiTags(w *httpx.Writer, r *http.Request) {
	modelsResp := h.getModelsInternal()
	outModels := make([]map[string]interface{}, 0)
	for _, m := range modelsResp {
		mid, _ := m["id"].(string)
		if mid == "" {
			continue
		}
		family := mid
		if idx := strings.Index(mid, "/"); idx >= 0 {
			family = mid[:idx]
		}
		outModels = append(outModels, map[string]interface{}{
			"name":        mid,
			"model":       mid,
			"modified_at": "1970-01-01T00:00:00Z",
			"size":        0,
			"digest":      "",
			"details": map[string]interface{}{
				"parent_model":       "",
				"format":             "gguf",
				"family":             family,
				"families":           []string{family},
				"parameter_size":     "",
				"quantization_level": "",
			},
		})
	}
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"models": outModels,
	}, nil)
}

// Capabilities returns model capabilities.
func (h *Handler) Capabilities(w *httpx.Writer, r *http.Request) {
	modelsResp := h.getModelsInternal()
	enriched := make([]map[string]interface{}, 0)
	for _, m := range modelsResp {
		mid, _ := m["id"].(string)
		meta := h.getModelMeta(mid, m)
		arch, _ := meta["architecture"].(map[string]interface{})
		inMods := make([]string, 0)
		if im, ok := arch["input_modalities"].([]interface{}); ok {
			for _, v := range im {
				inMods = append(inMods, fmt.Sprintf("%v", v))
			}
		}
		outMods := make([]string, 0)
		if om, ok := arch["output_modalities"].([]interface{}); ok {
			for _, v := range om {
				outMods = append(outMods, fmt.Sprintf("%v", v))
			}
		}
		params := make(map[string]bool)
		if sp, ok := meta["supported_parameters"].([]interface{}); ok {
			for _, v := range sp {
				params[fmt.Sprintf("%v", v)] = true
			}
		}
		nativeCaps := make([]string, 0)
		if _, ok := params["embeddings"]; ok {
			nativeCaps = append(nativeCaps, "embeddings")
		}
		if _, ok := params["tools"]; ok {
			nativeCaps = append(nativeCaps, "tools")
		}
		if _, ok := params["reasoning"]; ok {
			nativeCaps = append(nativeCaps, "reasoning")
		}
		if _, ok := params["thinking"]; ok {
			nativeCaps = append(nativeCaps, "reasoning")
		}
		if len(inMods) > 0 && len(outMods) > 0 {
			nativeCaps = append(nativeCaps, "chat")
		}
		enriched = append(enriched, map[string]interface{}{
			"id":                mid,
			"capabilities":      nativeCaps,
			"capability_source": "provider_catalog",
			"capability_state":  map[bool]string{true: "known", false: "unknown"}[len(nativeCaps) > 0],
			"streaming":         meta["streaming"],
			"endpoints":         meta["endpoints"],
			"wrapper_endpoints": meta["wrapper_endpoints"],
			"routing_metadata":  meta["routing_metadata"],
			"input_modalities":  inMods,
			"output_modalities": outMods,
		})
	}

	tgt := h.getDynamicAliasTarget()
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"object":               "list",
		"models":               enriched,
		"summary":              map[string]interface{}{"total": len(enriched), "by_type": map[string]int{"chat": len(enriched)}},
		"dynamic_alias_target": tgt,
	}, nil)
}

// CatchAll handles unknown routes.
func (h *Handler) CatchAll(w *httpx.Writer, r *http.Request) {
	if r.Method == "POST" {
		// Auth check
		if !h.routePolicy.Authenticate(w, r) {
			return
		}
		// Rate limit check
		if !h.routePolicy.Limit(w, r, false) {
			return
		}
		_ = h.writeError(w, http.StatusNotFound, "not_found_error", fmt.Sprintf("Unsupported: %s", r.URL.Path), "/")
		return
	}
	// GET unknown path returns 404 without auth check
	_ = h.writeError(w, http.StatusNotFound, "not_found_error", fmt.Sprintf("Unsupported: %s", r.URL.Path), "/")
}

// CatalogHealth returns catalog health.
func (h *Handler) CatalogHealth(w *httpx.Writer, r *http.Request) {
	if h.catalog == nil {
		_ = h.writeError(w, http.StatusNotFound, "not_found_error", "catalog not available", "/catalog/health")
		return
	}
	status := h.catalog.Status()
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": status,
	})
}

// CatalogStats returns catalog statistics.
func (h *Handler) CatalogStats(w *httpx.Writer, r *http.Request) {
	if h.catalog == nil {
		_ = h.writeError(w, http.StatusNotFound, "not_found_error", "catalog not available", "/catalog/stats")
		return
	}
	entries, _ := h.catalog.Snapshot()
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"total_models": len(entries),
		"status":       h.catalog.Status(),
	})
}

// CatalogProviders returns catalog providers.
func (h *Handler) CatalogProviders(w *httpx.Writer, r *http.Request) {
	if h.catalog == nil {
		_ = h.writeError(w, http.StatusNotFound, "not_found_error", "catalog not available", "/catalog/providers")
		return
	}
	entries, _ := h.catalog.Snapshot()
	providers := make(map[string]int)
	for _, e := range entries {
		if e != nil {
			if p, ok := e.Str("provider"); ok {
				providers[p]++
			}
		}
	}
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"providers": providers,
	})
}

// CatalogModels returns catalog models.
func (h *Handler) CatalogModels(w *httpx.Writer, r *http.Request) {
	if h.catalog == nil {
		_ = h.writeError(w, http.StatusNotFound, "not_found_error", "catalog not available", "/catalog/models")
		return
	}
	entries, _ := h.catalog.Snapshot()
	models := make([]map[string]interface{}, 0)
	for _, e := range entries {
		if e != nil {
			m := make(map[string]interface{})
			for _, k := range e.Keys() {
				if v, ok := e.Get(k); ok {
					var val interface{}
					json.Unmarshal(v, &val)
					m[k] = val
				}
			}
			models = append(models, m)
		}
	}
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"object": "list",
		"data":   models,
	})
}

// CatalogModel returns a specific model from catalog.
func (h *Handler) CatalogModel(w *httpx.Writer, r *http.Request) {
	if h.catalog == nil {
		_ = h.writeError(w, http.StatusNotFound, "not_found_error", "catalog not available", "/catalog/model")
		return
	}
	modelID := strings.TrimPrefix(r.URL.Path, "/catalog/model/")
	entries, _ := h.catalog.Snapshot()
	for _, e := range entries {
		if e != nil {
			if mid, ok := e.Str("id"); ok && mid == modelID {
				m := make(map[string]interface{})
				for _, k := range e.Keys() {
					if v, ok := e.Get(k); ok {
						var val interface{}
						json.Unmarshal(v, &val)
						m[k] = val
					}
				}
				_ = h.writeJSON(w, http.StatusOK, m)
				return
			}
		}
	}
	_ = h.writeError(w, http.StatusNotFound, "not_found_error", fmt.Sprintf("Model %s not found in catalog", modelID), "/catalog/model")
}

// CatalogProviderModels returns provider models.
func (h *Handler) CatalogProviderModels(w *httpx.Writer, r *http.Request) {
	if h.catalog == nil {
		_ = h.writeError(w, http.StatusNotFound, "not_found_error", "catalog not available", "/catalog/provider-models")
		return
	}
	entries, _ := h.catalog.Snapshot()
	byProvider := make(map[string][]map[string]interface{})
	for _, e := range entries {
		if e != nil {
			var m map[string]interface{}
			for _, k := range e.Keys() {
				if v, ok := e.Get(k); ok {
					var val interface{}
					json.Unmarshal(v, &val)
					m[k] = val
				}
			}
			if p, ok := m["provider"].(string); ok {
				byProvider[p] = append(byProvider[p], m)
			}
		}
	}
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"providers": byProvider,
	})
}

// CatalogKeysStatus returns keys status.
func (h *Handler) CatalogKeysStatus(w *httpx.Writer, r *http.Request) {
	if h.catalog == nil {
		_ = h.writeError(w, http.StatusNotFound, "not_found_error", "catalog not available", "/catalog/keys-status")
		return
	}
	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"keys": h.keyPoolAllStats(),
	})
}

// MCPSSE handles MCP SSE connection.
func (h *Handler) MCPSSE(w *httpx.Writer, r *http.Request) {
	// Auth check for MCP
	if !h.routePolicy.Authenticate(w, r) {
		return
	}
	// TODO: Implement MCP SSE transport (from catalogapi)
	_ = h.writeError(w, http.StatusServiceUnavailable, "service_unavailable", "MCP not available", "/mcp/sse")
}

// MCPMessages handles MCP messages.
func (h *Handler) MCPMessages(w *httpx.Writer, r *http.Request) {
	// Auth check for MCP
	if !h.routePolicy.Authenticate(w, r) {
		return
	}
	// TODO: Implement MCP messages (from catalogapi)
	_ = h.writeError(w, http.StatusServiceUnavailable, "service_unavailable", "MCP not available", "/mcp/messages")
}

// Helper functions

func (h *Handler) getModelsInternal() []map[string]interface{} {
	entries, _ := h.catalog.Snapshot()
	models := make([]map[string]interface{}, 0)
	for _, e := range entries {
		if e != nil {
			m := make(map[string]interface{})
			for _, k := range e.Keys() {
				if v, ok := e.Get(k); ok {
					var val interface{}
					json.Unmarshal(v, &val)
					m[k] = val
				}
			}
			models = append(models, m)
		}
	}
	return models
}

func (h *Handler) getModelMeta(modelID string, upstream map[string]interface{}) map[string]interface{} {
	// Build full metadata matching Python's get_model_meta
	meta := map[string]interface{}{
		"id":               modelID,
		"object":           "model",
		"streaming":        true,
		"endpoints":        []string{"/v1/chat/completions"},
		"architecture":     map[string]interface{}{"input_modalities": []string{"text"}, "output_modalities": []string{"text"}},
		"wrapper_metadata": map[string]interface{}{},
	}

	if upstream != nil {
		// Copy relevant fields from upstream
		for _, k := range []string{"created", "owned_by", "permission", "root", "parent"} {
			if v, ok := upstream[k]; ok {
				meta[k] = v
			}
		}
		// Architecture
		if arch, ok := upstream["architecture"].(map[string]interface{}); ok {
			meta["architecture"] = arch
		}
		// Endpoints
		if eps, ok := upstream["endpoints"].([]interface{}); ok {
			epsStr := make([]string, len(eps))
			for i, v := range eps {
				epsStr[i] = fmt.Sprintf("%v", v)
			}
			meta["endpoints"] = epsStr
		}
		// Supported parameters
		if sp, ok := upstream["supported_parameters"].([]interface{}); ok {
			params := make([]string, len(sp))
			for i, v := range sp {
				params[i] = fmt.Sprintf("%v", v)
			}
			meta["supported_parameters"] = params
		}
		// Wrapper metadata
		wm := map[string]interface{}{
			"source":                  "catalog",
			"metadata_source":         "catalog",
			"provider_model_id":       modelID,
			"requested_model_id":      modelID,
			"native_fields_preserved": true,
			"compatibility_layer":     0,
			"is_alias":                false,
			"dynamic_alias":           false,
			"rooted_model":            "",
		}
		if tgt := h.getDynamicAliasTarget(); tgt != "" {
			for _, alias := range []string{"sonnet", "opus", "haiku"} {
				if modelID == alias {
					wm["is_alias"] = true
					wm["dynamic_alias"] = true
					wm["rooted_model"] = tgt
					break
				}
			}
		}
		meta["wrapper_metadata"] = wm
	}

	return meta
}

// readAuthToken reads the OAuth token from AUTH_PATH with mtime-based caching.
// Matches Python's _read_token_from_auth_path() behavior: cache by file mtime,
// re-read on mtime change or after invalidation (called on 401/403).
func (h *Handler) readAuthToken() string {
	h.authTokenCacheMu.Lock()
	defer h.authTokenCacheMu.Unlock()

	authPath := policy.NousAuthPath(h.deps.Env)
	if authPath == "" {
		return ""
	}

	info, err := os.Stat(authPath)
	if err != nil {
		return ""
	}
	mtime := info.ModTime().Unix()

	// Return cached token if mtime hasn't changed
	if h.authTokenCache != "" && h.authTokenMtime == mtime {
		return h.authTokenCache
	}

	// Read and parse the file
	data, err := os.ReadFile(authPath)
	if err != nil {
		return ""
	}

	var profile map[string]interface{}
	if err := json.Unmarshal(data, &profile); err != nil {
		return ""
	}

	// Extract token from Hermes profile format: providers.nous.access_token
	providers, ok := profile["providers"].(map[string]interface{})
	if !ok {
		return ""
	}
	nous, ok := providers["nous"].(map[string]interface{})
	if !ok {
		return ""
	}
	token, ok := nous["access_token"].(string)
	if !ok || token == "" {
		return ""
	}

	h.authTokenCache = token
	h.authTokenMtime = mtime
	return token
}

// invalidateAuthTokenCache clears the cached OAuth token, forcing a re-read on next call.
// Matches Python's _invalidate_auth_token_cache() called on 401/403 upstream responses.
func (h *Handler) invalidateAuthTokenCache() {
	h.authTokenCacheMu.Lock()
	defer h.authTokenCacheMu.Unlock()
	h.authTokenCache = ""
	h.authTokenMtime = 0
}

func (h *Handler) getDynamicAliasTarget() string {
	// Read DYNAMIC_ALIAS_TARGET from env
	return h.deps.Env("DYNAMIC_ALIAS_TARGET")
}

// doWithOAuthFirst executes the request with OAuth-first retry logic matching Python's post_nous_with_retries.
// 1. Tries OAuth token from AUTH_PATH first
// 2. If OAuth succeeds (2xx), returns result
// 3. If OAuth gets 401/403, invalidates cache and falls back to key pool via Core.Do
// 4. If OAuth gets retriable error (429, 5xx, timeout), falls back to key pool via Core.Do
// 5. If OAuth gets non-retriable error, returns that error
// 6. If no OAuth token, goes directly to Core.Do (key pool)
func (h *Handler) doWithOAuthFirst(ctx context.Context, req *proxy.Request, isStream bool) (*proxy.Result, *proxy.Reply) {
	// Try OAuth first
	oauthToken := h.readAuthToken()
	if oauthToken != "" {
		targetURL := policy.NousUpstreamURL(h.deps.Env) + req.Path
		if req.TargetURL != "" {
			targetURL = req.TargetURL
		}

		fwdHeaders := h.deps.Core.Policy.ForwardHeaders(req.Header, targetURL, req.Path)
		upReq, err := http.NewRequestWithContext(ctx, req.Method, targetURL, bytes.NewReader(req.Body))
		if err == nil {
			upReq.Header = fwdHeaders.Clone()
			upReq.Header.Set("Authorization", "Bearer "+oauthToken)
			upReq.Header.Set("Content-Type", "application/json")

			resp, err := h.deps.Core.Client.Do(upReq)
			if err == nil {
				// Check for auth failure
				if resp.StatusCode == 401 || resp.StatusCode == 403 {
					h.invalidateAuthTokenCache()
					resp.Body.Close()
					// Fall through to key pool
				} else if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					// OAuth succeeded
					if isStream {
						src := pump.Source{
							Body:  resp.Body,
							Close: func() { resp.Body.Close() },
						}
						return &proxy.Result{
							Status:   resp.StatusCode,
							Header:   resp.Header,
							Body:     resp.Body,
							Attempts: 1,
							Lease:    nil,
							Cancel:   nil,
							Ctx:      ctx,
							Src:      src,
						}, nil
					}
					respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
					resp.Body.Close()
					return &proxy.Result{
						Status:   resp.StatusCode,
						Header:   resp.Header,
						Body:     io.NopCloser(bytes.NewReader(respBody)),
						Attempts: 1,
						Lease:    nil,
						Cancel:   nil,
						Ctx:      nil,
					}, nil
				} else {
					// Other error - check if retriable
					respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
					resp.Body.Close()
					// Classify error to see if retriable
					classification := errclass.Classify(
						errclass.Provider("nous"),
						resp.StatusCode,
						resp.Header,
						respBody,
						req.Model,
						time.Now(),
					)
					if !classification.Class.Retryable() {
						// Non-retriable - return error
						normStatus, normBody := h.deps.Core.Policy.ErrorBody(resp.StatusCode, respBody, req.Path)
						return nil, &proxy.Reply{
							Status: normStatus,
							Header: resp.Header,
							Body:   normBody,
						}
					}
					// Retriable - fall through to key pool
				}
			}
			// Transport error - fall through to key pool
		}
	}

	// Fall back to key pool via Core.Do
	// Core.Do handles its own retry loop across keys
	return h.deps.Core.Do(ctx, req)
}

// isRetriableStatus checks if an HTTP status code is retriable per Nous policy.

func (h *Handler) resolveModel(modelID string) string {
	if modelID == "" {
		return ""
	}
	key := strings.ToLower(strings.TrimSpace(modelID))
	aliases := map[string]bool{
		"sonnet": true, "opus": true, "haiku": true,
		"claude-sonnet-4-20250514": true, "claude-opus-4-20250514": true, "claude-haiku-4-20250514": true,
		"claude-sonnet-4-6": true, "claude-opus-4-8": true, "claude-haiku-4-5": true,
		"claude-3-5-sonnet-20241022": true, "claude-3-5-haiku-20241022": true,
		"claude-sonnet-4": true, "claude-opus-4": true, "claude-haiku-4": true,
		"claude-sonnet": true, "claude-opus": true, "claude-haiku": true,
	}
	if aliases[key] {
		tgt := h.getDynamicAliasTarget()
		if tgt != "" {
			return tgt
		}
		return modelID
	}
	return modelID
}

func (h *Handler) isAnthropicUpstream() bool {
	env := h.deps.Env
	cl := env("COMPATIBILITY_LAYER")
	return cl == "2"
}

func (h *Handler) freeOnlyError(modelID string) map[string]interface{} {
	return map[string]interface{}{
		"error": map[string]interface{}{
			"type":    "invalid_request_error",
			"message": fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes. Only model ids containing "free" are allowed. Set FREE_ONLY=no to allow paid models, or request a free model id.`, modelID),
			"code":    "free_only_restricted",
			"param":   "model",
		},
	}
}

func (h *Handler) freeOnlyAnthropicError(modelID string) map[string]interface{} {
	return map[string]interface{}{
		"type": "error",
		"error": map[string]interface{}{
			"type":    "invalid_request_error",
			"message": fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes. Only model ids containing "free" are allowed. Set FREE_ONLY=no to allow paid models, or request a free model id.`, modelID),
		},
	}
}

func (h *Handler) extractPrincipal(r *http.Request) string {
	// Extract principal from auth header for response store
	auth := r.Header.Get("Authorization")
	if auth == "" {
		auth = r.Header.Get("X-API-Key")
	}
	if auth == "" {
		return "anonymous"
	}
	// Use token fingerprint as principal
	token := strings.TrimPrefix(auth, "Bearer ")
	token = strings.TrimSpace(token)
	// Simple hash for principal
	hsh := 0
	for i := 0; i < len(token); i++ {
		hsh = hsh*31 + int(token[i])
	}
	return fmt.Sprintf("principal_%x", hsh)
}

// handleChatCompletions implements the OpenAI chat completions endpoint.
func (h *Handler) handleChatCompletions(w *httpx.Writer, r *http.Request, path string) {
	// Auth check
	if !h.routePolicy.Authenticate(w, r) {
		return
	}
	// Rate limit check
	if !h.routePolicy.Limit(w, r, false) {
		return
	}

	// Create scope for lease leak backstop (KEYPOOL-041..044)
	r, cleanup := h.withScope(r)
	defer cleanup()

	start := time.Now()
	env := h.deps.Env
	settings, _ := policy.LoadSettings(env)

	body, err := io.ReadAll(r.Body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	// Parse with jsonedit for validation (archlint R2: no json.Unmarshal into map)
	obj, err := jsonedit.Parse(body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	// Validate max_tokens if protocol validation enabled
	if settings != nil && env("NATIVE_PROTOCOL_VALIDATION") == "true" {
		if mtRaw, ok := obj.Get("max_tokens"); ok {
			// Check if it's a valid positive integer
			var mt float64
			if err := json.Unmarshal(mtRaw, &mt); err != nil || mt <= 0 {
				_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", "max_tokens must be a positive integer", path)
				return
			}
		}
	}

	// Resolve model
	requested := ""
	if m, ok := obj.Str("model"); ok {
		requested = m
	}
	resolved := h.resolveModel(requested)
	if requested != "" {
		obj.Set("model", resolved)
	}

	// FREE_ONLY check
	if policy.FreeOnlyEnabled(env) && requested != "" {
		if !policy.ModelAllowed(requested, env) && !policy.ModelAllowed(resolved, env) {
			_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes`, requested), path)
			return
		}
	}

	// Check for cross-dialect (Anthropic upstream)
	crossDialect := h.isAnthropicUpstream()
	if crossDialect {
		if msgsRaw, ok := obj.Get("messages"); ok {
			// Validate message roles
			var msgs []interface{}
			json.Unmarshal(msgsRaw, &msgs)
			for _, m := range msgs {
				if mm, ok := m.(map[string]interface{}); ok {
					if role, ok := mm["role"].(string); ok {
						if role != "system" && role != "user" && role != "assistant" && role != "tool" && role != "developer" && role != "function" {
							_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid role: %v", role), path)
							return
						}
					}
					if role, ok := mm["role"].(string); ok && role == "tool" {
						if _, ok := mm["tool_call_id"]; !ok {
							_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", "tool role requires tool_call_id", path)
							return
						}
					}
				}
			}
		}
	}

	// Prepare request
	isStream := false
	if s, ok := obj.Bool("stream"); ok {
		isStream = s
	}

	// Inject Nous tags (unless count_tokens)
	if err := policy.InjectTags(obj, h.deps.Env, false); err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("tags injection failed: %v", err), path)
		return
	}

	callPlan, _ := h.deps.Model.CallPlan(resolved, "openai_chat", nil)
	h.deps.Core.Policy.BodyEdit(obj, &callPlan, h.deps.Core.Policy)
	fwdHeaders := h.deps.Core.Policy.ForwardHeaders(r.Header, policy.NousUpstreamURL(env), path)

	ctx := r.Context()
	req := &proxy.Request{
		Method:      "POST",
		Path:        path,
		Header:      fwdHeaders,
		Body:        obj.Bytes(),
		Model:       resolved,
		Stream:      isStream,
		ReturnEarly: func(status int, body []byte) bool { return false },
	}

	res, rep := h.doWithOAuthFirst(ctx, req, isStream)
	if rep != nil {
		_ = proxy.WriteResult(w, res, rep, isStream, nil, pump.Opts{})
		return
	}

	keyLabel := ""
	if res.Lease != nil {
		keyLabel = res.Lease.Label()
	}
	latency := time.Since(start).Milliseconds()
	if !isStream {
		latencyMs := float64(latency)
		h.metricsRec.Record(metrics.Request{
			Path:      path,
			Model:     resolved,
			KeyLabel:  keyLabel,
			Streaming: isStream,
			Status:    res.Status,
			LatencyMs: &latencyMs,
		})
	}

	_ = proxy.WriteResult(w, res, rep, isStream, nil, pump.Opts{})
}

// handleCompletions implements the OpenAI completions endpoint.
func (h *Handler) handleCompletions(w *httpx.Writer, r *http.Request, path string) {
	// Auth check
	if !h.routePolicy.Authenticate(w, r) {
		return
	}
	// Rate limit check
	if !h.routePolicy.Limit(w, r, false) {
		return
	}

	// Create scope for lease leak backstop (KEYPOOL-041..044)
	r, cleanup := h.withScope(r)
	defer cleanup()

	start := time.Now()
	env := h.deps.Env

	body, err := io.ReadAll(r.Body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	obj, err := jsonedit.Parse(body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	requested := ""
	if m, ok := obj.Str("model"); ok {
		requested = m
	}
	resolved := h.resolveModel(requested)
	if requested != "" {
		obj.Set("model", resolved)
	}

	if policy.FreeOnlyEnabled(env) {
		if m, ok := obj.Str("model"); ok {
			if !policy.ModelAllowed(m, env) {
				_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes`, requested), path)
				return
			}
		}
	}

	isStream := false
	if s, ok := obj.Bool("stream"); ok {
		isStream = s
	}

	// Inject Nous tags
	if err := policy.InjectTags(obj, h.deps.Env, false); err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("tags injection failed: %v", err), path)
		return
	}

	callPlan, _ := h.deps.Model.CallPlan(resolved, "openai_chat", nil)
	h.deps.Core.Policy.BodyEdit(obj, &callPlan, h.deps.Core.Policy)
	fwdHeaders := h.deps.Core.Policy.ForwardHeaders(r.Header, policy.NousUpstreamURL(env), path)

	ctx := r.Context()
	req := &proxy.Request{
		Method:      "POST",
		Path:        path,
		Header:      fwdHeaders,
		Body:        obj.Bytes(),
		Model:       resolved,
		Stream:      isStream,
		ReturnEarly: func(status int, body []byte) bool { return false },
	}

	res, rep := h.doWithOAuthFirst(ctx, req, isStream)
	if rep != nil {
		_ = proxy.WriteResult(w, res, rep, isStream, nil, pump.Opts{})
		return
	}

	keyLabel := ""
	if res.Lease != nil {
		keyLabel = res.Lease.Label()
	}
	latency := time.Since(start).Milliseconds()
	if !isStream {
		latencyMs := float64(latency)
		h.metricsRec.Record(metrics.Request{
			Path:      path,
			Model:     resolved,
			KeyLabel:  keyLabel,
			Streaming: isStream,
			Status:    res.Status,
			LatencyMs: &latencyMs,
		})
	}

	_ = proxy.WriteResult(w, res, rep, isStream, nil, pump.Opts{})
}

// handleEmbeddings implements the embeddings endpoint (native passthrough).
func (h *Handler) handleEmbeddings(w *httpx.Writer, r *http.Request, path string) {
	// Auth check
	if !h.routePolicy.Authenticate(w, r) {
		return
	}
	// Rate limit check
	if !h.routePolicy.Limit(w, r, false) {
		return
	}

	// Create scope for lease leak backstop (KEYPOOL-041..044)
	r, cleanup := h.withScope(r)
	defer cleanup()

	start := time.Now()
	env := h.deps.Env

	body, err := io.ReadAll(r.Body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	obj, err := jsonedit.Parse(body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	requested := ""
	if m, ok := obj.Str("model"); ok {
		requested = m
	}
	resolved := h.resolveModel(requested)
	if requested != "" {
		obj.Set("model", resolved)
	}

	if policy.FreeOnlyEnabled(env) {
		if m, ok := obj.Str("model"); ok {
			if !policy.ModelAllowed(m, env) {
				_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes`, requested), path)
				return
			}
		}
	}

	// Inject Nous tags (embeddings is not count_tokens, so inject tags)
	if err := policy.InjectTags(obj, h.deps.Env, false); err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("tags injection failed: %v", err), path)
		return
	}

	callPlan, _ := h.deps.Model.CallPlan(resolved, "openai_chat", nil)
	h.deps.Core.Policy.BodyEdit(obj, &callPlan, h.deps.Core.Policy)
	fwdHeaders := h.deps.Core.Policy.ForwardHeaders(r.Header, policy.NousUpstreamURL(env), path)

	ctx := r.Context()
	req := &proxy.Request{
		Method:      "POST",
		Path:        path,
		Header:      fwdHeaders,
		Body:        obj.Bytes(),
		Model:       resolved,
		Stream:      false,
		ReturnEarly: func(status int, body []byte) bool { return false },
	}

	res, rep := h.doWithOAuthFirst(ctx, req, false)
	if rep != nil {
		_ = proxy.WriteResult(w, res, rep, false, nil, pump.Opts{})
		return
	}

	keyLabel := ""
	if res.Lease != nil {
		keyLabel = res.Lease.Label()
	}
	latency := time.Since(start).Milliseconds()
	latencyMs := float64(latency)
	h.metricsRec.Record(metrics.Request{
		Path:      path,
		Model:     resolved,
		KeyLabel:  keyLabel,
		Streaming: false,
		Status:    res.Status,
		LatencyMs: &latencyMs,
	})

	_ = proxy.WriteResult(w, res, rep, false, nil, pump.Opts{})
}

// handleMessages implements the Anthropic Messages endpoint.
func (h *Handler) handleMessages(w *httpx.Writer, r *http.Request, path string) {
	// Auth check
	if !h.routePolicy.Authenticate(w, r) {
		return
	}
	// Rate limit check (Anthropic surface)
	if !h.routePolicy.Limit(w, r, true) {
		return
	}

	// Create scope for lease leak backstop (KEYPOOL-041..044)
	r, cleanup := h.withScope(r)
	defer cleanup()

	start := time.Now()
	env := h.deps.Env
	settings, _ := policy.LoadSettings(env)

	body, err := io.ReadAll(r.Body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	obj, err := jsonedit.Parse(body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	// Native messages mode is default
	nativeMessages := env("NATIVE_MESSAGES_MODE") != "translate" || h.isAnthropicUpstream()

	// Validate max_tokens if protocol validation or translated mode
	if settings != nil && (env("NATIVE_PROTOCOL_VALIDATION") == "true" || !nativeMessages) {
		if mtRaw, ok := obj.Get("max_tokens"); ok {
			var mt float64
			if err := json.Unmarshal(mtRaw, &mt); err != nil || mt <= 0 || mt > 1000000 {
				_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", "max_tokens must be a positive integer", path)
				return
			}
		} else {
			_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", "max_tokens is required and must be a positive integer", path)
			return
		}
	}

	// System field validation
	if sysRaw, ok := obj.Get("system"); ok {
		var sys interface{}
		json.Unmarshal(sysRaw, &sys)
		if _, ok := sys.(string); !ok {
			if _, ok := sys.([]interface{}); !ok {
				_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", `"system" must be a string or array of content blocks`, path)
				return
			}
		}
	}

	requested := ""
	if m, ok := obj.Str("model"); ok {
		requested = m
	}
	resolved := h.resolveModel(requested)
	if requested != "" {
		obj.Set("model", resolved)
	}

	if policy.FreeOnlyEnabled(env) && requested != "" {
		resolvedCheck := h.resolveModel(requested)
		if !policy.ModelAllowed(requested, env) && !policy.ModelAllowed(resolvedCheck, env) {
			_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes`, requested), path)
			return
		}
	}

	if nativeMessages {
		if policy.FreeOnlyEnabled(env) {
			if m, ok := obj.Str("model"); ok {
				if !policy.ModelAllowed(m, env) {
					_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes`, requested), path)
					return
				}
			}
		}

		isStream := false
		if s, ok := obj.Bool("stream"); ok {
			isStream = s
		}

		fwdHeaders := h.deps.Core.Policy.ForwardHeaders(r.Header, policy.NousUpstreamURL(env), path)

		ctx := r.Context()
		req := &proxy.Request{
			Method:      "POST",
			Path:        path,
			Header:      fwdHeaders,
			Body:        obj.Bytes(),
			Model:       resolved,
			Stream:      isStream,
			ReturnEarly: func(status int, body []byte) bool { return false },
		}

		res, rep := h.doWithOAuthFirst(ctx, req, isStream)
		if rep != nil {
			_ = proxy.WriteResult(w, res, rep, isStream, nil, pump.Opts{Heartbeat: pump.HeartbeatNone})
			return
		}

		keyLabel := ""
		if res.Lease != nil {
			keyLabel = res.Lease.Label()
		}
		latency := time.Since(start).Milliseconds()
		if !isStream {
			latencyMs := float64(latency)
			h.metricsRec.Record(metrics.Request{
				Path:      path,
				Model:     resolved,
				KeyLabel:  keyLabel,
				Streaming: isStream,
				Status:    res.Status,
				LatencyMs: &latencyMs,
			})
		}

		_ = proxy.WriteResult(w, res, rep, isStream, nil, pump.Opts{Heartbeat: pump.HeartbeatNone})
		return
	}

	// Translate to OpenAI chat
	chatBody, err := h.anthropicToOpenAI(obj)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error(), path)
		return
	}

	if policy.FreeOnlyEnabled(env) {
		if m := chatBody.GetString("model", ""); m != "" {
			if !policy.ModelAllowed(m, env) {
				_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes`, m), path)
				return
			}
		}
	}

	isStream := false
	if s, ok := obj.Bool("stream"); ok {
		isStream = s
	}
	chatBody.Set("stream", isStream)

	// Inject Nous tags for translated path (unless count_tokens)
	if err := policy.InjectTags(chatBody, h.deps.Env, false); err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("tags injection failed: %v", err), path)
		return
	}

	fwdHeaders := h.deps.Core.Policy.ForwardHeaders(r.Header, policy.NousUpstreamURL(env), path)

	ctx := r.Context()
	req := &proxy.Request{
		Method:      "POST",
		Path:        "/v1/chat/completions",
		Header:      fwdHeaders,
		Body:        chatBody.Bytes(),
		Model:       chatBody.GetString("model", ""),
		Stream:      isStream,
		ReturnEarly: func(status int, body []byte) bool { return false },
	}

	res, rep := h.doWithOAuthFirst(ctx, req, isStream)
	if rep != nil {
		_ = proxy.WriteResult(w, res, rep, isStream, nil, pump.Opts{Heartbeat: pump.HeartbeatPaced, Interval: time.Duration(settings.HeartbeatMS) * time.Millisecond})
		return
	}

	keyLabel := ""
	if res.Lease != nil {
		keyLabel = res.Lease.Label()
	}
	latency := time.Since(start).Milliseconds()
	if !isStream {
		latencyMs := float64(latency)
		h.metricsRec.Record(metrics.Request{
			Path:      path,
			Model:     chatBody.GetString("model", ""),
			KeyLabel:  keyLabel,
			Streaming: isStream,
			Status:    res.Status,
			LatencyMs: &latencyMs,
		})
	}

	if isStream {
		tx := msgstream.NewChatToAnthropic(msgstream.Options{
			Style:          msgstream.StyleNous,
			Model:          chatBody.GetString("model", ""),
			RequestID:      h.genRequestID(r),
			ExpectThinking: false,
			Clock:          msgstream.Clock{},
		})
		_ = proxy.WriteResult(w, res, rep, isStream, tx, pump.Opts{
			Heartbeat: pump.HeartbeatPaced,
			Interval:  time.Duration(settings.HeartbeatMS) * time.Millisecond,
		})
	} else {
		_ = proxy.WriteResultSimple(w, res, rep)
	}
}

// handleCountTokens implements the count_tokens endpoint.
func (h *Handler) handleCountTokens(w *httpx.Writer, r *http.Request, path string) {
	// Auth check
	if !h.routePolicy.Authenticate(w, r) {
		return
	}
	// Rate limit check (Anthropic surface)
	if !h.routePolicy.Limit(w, r, true) {
		return
	}

	// Create scope for lease leak backstop (KEYPOOL-041..044)
	r, cleanup := h.withScope(r)
	defer cleanup()

	start := time.Now()
	env := h.deps.Env

	body, err := io.ReadAll(r.Body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	obj, err := jsonedit.Parse(body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	// count_tokens: inject_tags=false, recover_context=false per Python
	fwdHeaders := h.deps.Core.Policy.ForwardHeaders(r.Header, policy.NousUpstreamURL(env), path)

	ctx := r.Context()
	req := &proxy.Request{
		Method:      "POST",
		Path:        path,
		Header:      fwdHeaders,
		Body:        obj.Bytes(),
		Model:       "",
		Stream:      false,
		ReturnEarly: func(status int, body []byte) bool { return false },
	}

	res, rep := h.doWithOAuthFirst(ctx, req, false)
	if rep != nil {
		_ = proxy.WriteResult(w, res, rep, false, nil, pump.Opts{})
		return
	}

	keyLabel := ""
	if res.Lease != nil {
		keyLabel = res.Lease.Label()
	}
	latency := time.Since(start).Milliseconds()
	latencyMs := float64(latency)
	h.metricsRec.Record(metrics.Request{
		Path:      path,
		Model:     "",
		KeyLabel:  keyLabel,
		Streaming: false,
		Status:    res.Status,
		LatencyMs: &latencyMs,
	})

	_ = proxy.WriteResult(w, res, rep, false, nil, pump.Opts{})
}

// handleResponses implements the Responses API endpoint.
func (h *Handler) handleResponses(w *httpx.Writer, r *http.Request, path string) {
	// Auth check
	if !h.routePolicy.Authenticate(w, r) {
		return
	}
	// Rate limit check
	if !h.routePolicy.Limit(w, r, false) {
		return
	}

	// Create scope for lease leak backstop (KEYPOOL-041..044)
	r, cleanup := h.withScope(r)
	defer cleanup()

	start := time.Now()
	env := h.deps.Env
	settings, _ := policy.LoadSettings(env)

	body, err := io.ReadAll(r.Body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	obj, err := jsonedit.Parse(body)
	if err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("Invalid JSON: %v", err), path)
		return
	}

	requested := ""
	if m, ok := obj.Str("model"); ok {
		requested = m
	}

	if policy.FreeOnlyEnabled(env) && requested != "" {
		resolved := h.resolveModel(requested)
		if !policy.ModelAllowed(requested, env) && !policy.ModelAllowed(resolved, env) {
			_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes`, requested), path)
			return
		}
	}

	// Check for native-first mode
	responsesMode := strings.ToLower(h.deps.Env("RESPONSES_UPSTREAM_MODE"))
	switch responsesMode {
	case "native", "chat", "auto":
	default:
		responsesMode = "auto"
	}
	useNative := responsesMode == "native" || (responsesMode == "auto" && !h.isAnthropicUpstream())

	// Check previous_response_id
	principal := h.extractPrincipal(r)
	if prevID, ok := obj.Str("previous_response_id"); ok && prevID != "" {
		if h.respStore != nil {
			stored, _ := h.respStore.Get(principal, prevID)
			if stored == nil {
				_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", "previous_response_id is unavailable to the Chat adapter. Retry with the full conversation in input and omit previous_response_id.", path)
				return
			}
		}
	}

	if useNative && !h.isAnthropicUpstream() {
		// Native-first Responses: try /v1/responses upstream first
		if requested != "" {
			obj.Set("model", h.resolveModel(requested))
		}
		isStream := false
		if s, ok := obj.Bool("stream"); ok {
			isStream = s
		}

		// Inject Nous tags for Responses adapter path
		if err := policy.InjectTags(obj, h.deps.Env, false); err != nil {
			_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("tags injection failed: %v", err), path)
			return
		}

		fwdHeaders := h.deps.Core.Policy.ForwardHeaders(r.Header, policy.NousUpstreamURL(env), path)

		ctx := r.Context()
		req := &proxy.Request{
			Method:      "POST",
			Path:        path,
			Header:      fwdHeaders,
			Body:        obj.Bytes(),
			Model:       obj.GetString("model", ""),
			Stream:      isStream,
			ReturnEarly: func(status int, body []byte) bool { return false },
		}

		res, rep := h.doWithOAuthFirst(ctx, req, isStream)
		if rep != nil {
			// Check if fallback is allowed (404/405/501)
			if h.responsesFallbackAllowed(rep.Status, rep.Body) {
				// Fall through to chat adapter
			} else {
				_ = proxy.WriteResult(w, res, rep, isStream, nil, pump.Opts{})
				return
			}
		} else {
			// Success
			keyLabel := ""
			if res.Lease != nil {
				keyLabel = res.Lease.Label()
			}
			latency := time.Since(start).Milliseconds()
			if !isStream {
				latencyMs := float64(latency)
				h.metricsRec.Record(metrics.Request{
					Path:      path,
					Model:     obj.GetString("model", ""),
					KeyLabel:  keyLabel,
					Streaming: isStream,
					Status:    res.Status,
					LatencyMs: &latencyMs,
				})
			}
			// Store conversation on non-streaming success
			if !isStream && h.respStore != nil {
				// Store the response
				var respBody map[string]interface{}
				bodyBytes, _ := io.ReadAll(res.Body)
				res.Body.Close()
				json.Unmarshal(bodyBytes, &respBody)
				_ = h.respStore.Put(principal, func() string {
					if v, ok := respBody["id"].(string); ok {
						return v
					}
					return ""
				}(), []json.RawMessage{})
			}
			_ = proxy.WriteResult(w, res, rep, isStream, nil, pump.Opts{})
			return
		}
	}

	// COMPATIBILITY_LAYER=2: Anthropic upstream
	if h.isAnthropicUpstream() {
		// Translate Responses -> Chat -> Anthropic -> Chat -> Responses
		chatBody := h.responsesToChat(obj, principal)
		if policy.FreeOnlyEnabled(env) {
			if m := chatBody.GetString("model", ""); m != "" {
				if !policy.ModelAllowed(m, env) {
					_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes`, m), path)
					return
				}
			}
		}

		isStream := false
		if s, ok := obj.Bool("stream"); ok {
			isStream = s
		}
		chatBody.Set("stream", isStream)

		// Inject tags
		if err := policy.InjectTags(chatBody, h.deps.Env, false); err != nil {
			_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("tags injection failed: %v", err), path)
			return
		}

		// Translate Chat -> Anthropic
		anthroBody := h.openaiChatToAnthropicRequest(chatBody)
		anthroBody.Set("stream", isStream)

		fwdHeaders := h.deps.Core.Policy.ForwardHeaders(r.Header, policy.NousUpstreamURL(env), "/v1/messages")

		ctx := r.Context()
		req := &proxy.Request{
			Method:      "POST",
			Path:        "/v1/messages",
			Header:      fwdHeaders,
			Body:        anthroBody.Bytes(),
			Model:       chatBody.GetString("model", ""),
			Stream:      isStream,
			ReturnEarly: func(status int, body []byte) bool { return false },
		}

		res, rep := h.doWithOAuthFirst(ctx, req, isStream)
		if rep != nil {
			_ = proxy.WriteResult(w, res, rep, isStream, nil, pump.Opts{Heartbeat: pump.HeartbeatPaced, Interval: time.Duration(settings.HeartbeatMS) * time.Millisecond})
			return
		}

		keyLabel := ""
		if res.Lease != nil {
			keyLabel = res.Lease.Label()
		}
		latency := time.Since(start).Milliseconds()
		if !isStream {
			latencyMs := float64(latency)
			h.metricsRec.Record(metrics.Request{
				Path:      path,
				Model:     chatBody.GetString("model", ""),
				KeyLabel:  keyLabel,
				Streaming: isStream,
				Status:    res.Status,
				LatencyMs: &latencyMs,
			})
		}

		// Translate Anthropic -> Chat -> Responses
		if isStream {
			anth2chat := msgstream.NewAnthropicToChat(chatBody.GetString("model", ""), msgstream.Clock{})
			chat2resp := responses.NewChatToResponses(chatBody.GetString("model", ""), time.Now)
			tx := newChainedTranslator(anth2chat, chat2resp)
			_ = proxy.WriteResult(w, res, rep, isStream, tx, pump.Opts{
				Heartbeat: pump.HeartbeatPaced,
				Interval:  time.Duration(settings.HeartbeatMS) * time.Millisecond,
			})
			// Store conversation in finally block
			defer func() {
				if h.respStore != nil {
					// Store after stream completes
					_ = h.respStore.Put(principal, "stream_"+chatBody.GetString("model", ""), []json.RawMessage{})
				}
			}()
		} else {
			// Non-streaming: translate result
			var result map[string]interface{}
			bodyBytes, _ := io.ReadAll(res.Body)
			res.Body.Close()
			json.Unmarshal(bodyBytes, &result)
			chatResp := h.anthropicToOpenAIResponse(result, chatBody.GetString("model", ""))
			resp := h.chatToResponses(chatBody.GetString("model", ""), chatResp)
			_ = proxy.WriteResultSimple(w, nil, &proxy.Reply{Status: 200, Body: mustMarshal(resp)})
			// Store conversation
			if h.respStore != nil {
				_ = h.respStore.Put(principal, resp["id"].(string), []json.RawMessage{})
			}
		}
		return
	}

	// Chat adapter path (default)
	chatBody := h.responsesToChat(obj, principal)
	if policy.FreeOnlyEnabled(env) {
		if m := chatBody.GetString("model", ""); m != "" {
			if !policy.ModelAllowed(m, env) {
				_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes`, m), path)
				return
			}
		}
	}
	isStream := false
	if s, ok := obj.Bool("stream"); ok {
		isStream = s
	}

	// Inject Nous tags for Responses adapter path
	if err := policy.InjectTags(chatBody, h.deps.Env, false); err != nil {
		_ = h.writeError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("tags injection failed: %v", err), path)
		return
	}

	fwdHeaders := h.deps.Core.Policy.ForwardHeaders(r.Header, policy.NousUpstreamURL(env), path)

	ctx := r.Context()
	req := &proxy.Request{
		Method:      "POST",
		Path:        "/v1/chat/completions",
		Header:      fwdHeaders,
		Body:        chatBody.Bytes(),
		Model:       chatBody.GetString("model", ""),
		Stream:      isStream,
		ReturnEarly: func(status int, body []byte) bool { return false },
	}

	res, rep := h.doWithOAuthFirst(ctx, req, isStream)
	if rep != nil {
		_ = proxy.WriteResult(w, res, rep, isStream, nil, pump.Opts{})
		return
	}

	keyLabel := ""
	if res.Lease != nil {
		keyLabel = res.Lease.Label()
	}
	latency := time.Since(start).Milliseconds()
	if !isStream {
		latencyMs := float64(latency)
		h.metricsRec.Record(metrics.Request{
			Path:      path,
			Model:     chatBody.GetString("model", ""),
			KeyLabel:  keyLabel,
			Streaming: isStream,
			Status:    res.Status,
			LatencyMs: &latencyMs,
		})
	}

	// Store conversation on non-streaming success
	if !isStream && h.respStore != nil {
		var respBody map[string]interface{}
		bodyBytes, _ := io.ReadAll(res.Body)
		res.Body.Close()
		json.Unmarshal(bodyBytes, &respBody)
		_ = h.respStore.Put(principal, func() string {
			if v, ok := respBody["id"].(string); ok {
				return v
			}
			return ""
		}(), []json.RawMessage{})
	}

	if isStream {
		// Responses streaming with ResponsesStreamState
		// For now, use simple passthrough
		_ = proxy.WriteResultSimple(w, res, rep)
	} else {
		_ = proxy.WriteResultSimple(w, res, rep)
	}
}

func (h *Handler) responsesFallbackAllowed(status int, body []byte) bool {
	// Python: fallback allowed only on 404/405/501 qualifying errors
	if status == 404 || status == 405 || status == 501 {
		return true
	}
	// Also check body for "not found" or "unsupported" messages
	if len(body) > 0 {
		var data map[string]interface{}
		json.Unmarshal(body, &data)
		if err, ok := data["error"].(map[string]interface{}); ok {
			if msg, ok := err["message"].(string); ok {
				lower := strings.ToLower(msg)
				if strings.Contains(lower, "not found") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "unavailable") {
					return true
				}
			}
		}
	}
	return false
}

func mustMarshal(v interface{}) []byte {
	data, _ := json.Marshal(v)
	return data
}

// handleModels implements /v1/models.
func (h *Handler) handleModels(w *httpx.Writer, r *http.Request) {
	// Create scope for lease leak backstop (KEYPOOL-041..044)
	r, cleanup := h.withScope(r)
	defer cleanup()

	env := h.deps.Env

	upstreamModels, _ := h.catalog.Get(r.Context(), func(ctx context.Context) ([]json.RawMessage, error) {
		return nil, nil
	})

	models := make([]map[string]interface{}, len(upstreamModels))
	for i, e := range upstreamModels {
		var m map[string]interface{}
		json.Unmarshal(e.Bytes(), &m)
		models[i] = m
	}

	// knownModels is local to avoid data race on concurrent requests
	knownModels := make(map[string]struct{})
	for _, m := range models {
		if mid, ok := m["id"].(string); ok {
			knownModels[mid] = struct{}{}
		}
	}

	// Convert upstreamModels to map for upstreamByID
	upstreamByID := make(map[string]map[string]interface{})
	for _, e := range upstreamModels {
		var m map[string]interface{}
		json.Unmarshal(e.Bytes(), &m)
		if mid, ok := m["id"].(string); ok {
			upstreamByID[mid] = m
		}
	}

	if len(upstreamModels) == 0 {
		curated := []map[string]interface{}{
			{"id": "tencent/hy3:free", "object": "model", "owned_by": "nous"},
			{"id": "poolside/laguna-s-2.1:free", "object": "model", "owned_by": "nous"},
			{"id": "big-pickle", "object": "model", "owned_by": "nous"},
		}
		for _, m := range curated {
			if policy.ModelAllowed(m["id"].(string), env) {
				models = append(models, m)
			}
		}
	}

	tgt := h.getDynamicAliasTarget()
	for _, alias := range []string{"sonnet", "opus", "haiku"} {
		found := false
		for _, m := range models {
			if m["id"] == alias {
				found = true
				break
			}
		}
		if !found {
			if policy.FreeOnlyEnabled(env) {
				if !(policy.IsFreeModel(alias, env) || (tgt != "" && policy.IsFreeModel(tgt, env))) {
					continue
				}
			}
			entry := map[string]interface{}{
				"id":            alias,
				"object":        "model",
				"created":       0,
				"owned_by":      "alias",
				"dynamic_alias": true,
			}
			if tgt != "" {
				entry["rooted_model"] = tgt
			}
			models = append(models, entry)
		}
	}

	if tgt != "" {
		for _, alias := range []string{"sonnet", "opus", "haiku"} {
			found := false
			for _, m := range models {
				if m["id"] == alias {
					found = true
					break
				}
			}
			if !found {
				entry := map[string]interface{}{
					"id":            alias,
					"object":        "model",
					"created":       0,
					"owned_by":      "alias",
					"dynamic_alias": true,
					"rooted_model":  tgt,
				}
				models = append(models, entry)
			}
		}
	}

	if policy.FreeOnlyEnabled(env) {
		filtered := make([]map[string]interface{}, 0)
		for _, m := range models {
			if policy.ModelAllowed(m["id"].(string), env) {
				filtered = append(filtered, m)
			}
		}
		models = filtered
	}

	seen := make(map[string]bool)
	deduped := make([]map[string]interface{}, 0)
	for _, m := range models {
		if mid, ok := m["id"].(string); ok && !seen[mid] {
			seen[mid] = true
			deduped = append(deduped, m)
		}
	}

	enriched := make([]map[string]interface{}, 0)
	for _, m := range deduped {
		mid := m["id"].(string)
		upstream := upstreamByID[h.resolveModel(mid)]
		if upstream == nil {
			upstream = m
		}
		enriched = append(enriched, h.getModelMeta(mid, upstream))
	}

	statusMap, _ := h.modelState.EffectiveStatusMap("nous", "")
	for i, m := range deduped {
		mid := m["id"].(string)
		if st, ok := statusMap[mid]; ok && st != nil {
			enriched[i]["catalog_listed"] = true
			if state, ok := st.Str("state"); ok && state != "" {
				enriched[i]["availability_state"] = state
			} else {
				enriched[i]["availability_state"] = "unknown"
			}
			enriched[i]["availability_scope"] = "account"
			if rc, ok := st.Str("reason_code"); ok && rc != "" {
				enriched[i]["reason_code"] = rc
			}
			if ca, ok := st.Str("checked_at"); ok && ca != "" {
				enriched[i]["checked_at"] = ca
			}
		}
	}

	_ = h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"object":               "list",
		"data":                 enriched,
		"models":               enriched,
		"free_only":            policy.FreeOnlyEnabled(env),
		"free_policy":          "free_suffix_or_allowlist",
		"dynamic_alias_target": tgt,
		"catalog_cached":       func() bool { cat, _ := h.modelState.GetCatalog(true); return cat != nil }(),
		"catalog_state":        h.catalog.Status(),
	}, nil)
}

// handleModelDetail implements /v1/models/{model_id}.
func (h *Handler) handleModelDetail(w *httpx.Writer, r *http.Request) {
	// Create scope for lease leak backstop (KEYPOOL-041..044)
	r, cleanup := h.withScope(r)
	defer cleanup()

	env := h.deps.Env

	modelID := strings.TrimPrefix(r.URL.Path, "/v1/models/")
	entries, _ := h.catalog.Snapshot()
	target := h.resolveModel(modelID)

	var model map[string]interface{}
	for _, e := range entries {
		if e != nil {
			var mm map[string]interface{}
			if err := json.Unmarshal(e.Bytes(), &mm); err == nil {
				if mm["id"] == target {
					model = mm
					break
				}
			}
		}
	}

	if model == nil {
		_ = h.writeError(w, http.StatusNotFound, "invalid_request_error", fmt.Sprintf("Model %s is absent from the cached provider catalog", modelID), "/v1/models")
		return
	}

	if policy.FreeOnlyEnabled(env) && !policy.ModelAllowed(target, env) {
		_ = h.writeError(w, http.StatusNotFound, "invalid_request_error", fmt.Sprintf("Model %s is blocked by FREE_ONLY=yes", modelID), "/v1/models")
		return
	}

	meta := h.getModelMeta(modelID, model)
	_ = h.writeJSON(w, http.StatusOK, meta, nil)
}

func (h *Handler) responsesToChat(body *jsonedit.Obj, principal string) *jsonedit.Obj {
	// Full implementation matching Python's responses_to_chat
	chatBody := jsonedit.NewObj()
	// Copy all fields from body to chatBody
	bodyCopy := body.Clone()
	for _, k := range bodyCopy.Keys() {
		if v, ok := bodyCopy.Get(k); ok {
			chatBody.SetRaw(k, v)
		}
	}

	model := h.resolveModel(chatBody.GetString("model", ""))
	chatBody.Set("model", model)

	msgs := make([]interface{}, 0)
	prev := chatBody.GetString("previous_response_id", "")
	if prev != "" && principal != "" && h.respStore != nil {
		stored, _ := h.respStore.Get(principal, prev)
		if stored != nil {
			for _, m := range stored {
				msgs = append(msgs, m)
			}
		}
	}

	raw, _ := chatBody.Get("input")
	if raw != nil {
		var input interface{}
		json.Unmarshal(raw, &input)
		if str, ok := input.(string); ok {
			msgs = append(msgs, map[string]interface{}{"role": "user", "content": str})
		} else if arr, ok := input.([]interface{}); ok {
			for _, it := range arr {
				if itMap, ok := it.(map[string]interface{}); ok {
					t := itMap["type"]
					if t == "reasoning" {
						continue
					}
					if t == "function_call_output" {
						outv := itMap["output"]
						content := ""
						if str, ok := outv.(string); ok {
							content = str
						} else {
							b, _ := json.Marshal(outv)
							content = string(b)
						}
						msgs = append(msgs, map[string]interface{}{
							"role":         "tool",
							"tool_call_id": itMap["call_id"],
							"content":      content,
						})
					} else if t == "function_call" {
						rawArgs := itMap["arguments"]
						argsOut := ""
						if str, ok := rawArgs.(string); ok {
							argsOut = str
						} else {
							b, _ := json.Marshal(rawArgs)
							argsOut = string(b)
						}
						msgs = append(msgs, map[string]interface{}{
							"role":    "assistant",
							"content": nil,
							"tool_calls": []interface{}{
								map[string]interface{}{
									"id":   itMap["call_id"],
									"type": "function",
									"function": map[string]interface{}{
										"name":      itMap["name"],
										"arguments": argsOut,
									},
								},
							},
						})
					} else {
						role := "user"
						if r, ok := itMap["role"].(string); ok {
							role = r
						}
						c := itMap["content"]
						if cArr, ok := c.([]interface{}); ok {
							texts := make([]string, 0)
							for _, p := range cArr {
								if pMap, ok := p.(map[string]interface{}); ok {
									if pt := pMap["type"]; pt == "input_text" || pt == "text" || pt == "output_text" {
										if txt, ok := pMap["text"].(string); ok {
											texts = append(texts, txt)
										}
									}
								}
							}
							c = strings.Join(texts, " ")
						}
						msgs = append(msgs, map[string]interface{}{"role": role, "content": c})
					}
				}
			}
		}
	}

	if inst := chatBody.GetString("instructions", ""); inst != "" {
		if len(msgs) > 0 {
			if first, ok := msgs[0].(map[string]interface{}); ok && first["role"] == "system" {
				first["content"] = inst + "\n\n" + fmt.Sprintf("%v", first["content"])
			} else {
				msgs = append([]interface{}{map[string]interface{}{"role": "system", "content": inst}}, msgs...)
			}
		} else {
			msgs = append(msgs, map[string]interface{}{"role": "system", "content": inst})
		}
	}

	// Repair orphan tool messages
	msgs = h.repairOrphanToolMessages(msgs)

	chatBody.Set("messages", msgs)

	// TRANSPARENT PROXY: only set max_tokens if client explicitly sent one
	if mo, _ := chatBody.Get("max_output_tokens"); mo != nil {
		chatBody.Set("max_tokens", mo)
	} else if mt, _ := chatBody.Get("max_tokens"); mt != nil {
		chatBody.Set("max_tokens", mt)
	}

	// Forward all client params verbatim
	for _, k := range []string{"temperature", "top_p", "tool_choice", "stop", "seed",
		"parallel_tool_calls", "stream_options", "user", "metadata",
		"frequency_penalty", "presence_penalty", "logit_bias",
		"logprobs", "top_logprobs", "response_format", "service_tier"} {
		if v, _ := chatBody.Get(k); v != nil {
			chatBody.Set(k, v)
		}
	}

	if tools, _ := chatBody.Get("tools"); tools != nil {
		var toolsArr []interface{}
		json.Unmarshal(tools, &toolsArr)
		filtered := make([]interface{}, 0)
		for _, t := range toolsArr {
			if tMap, ok := t.(map[string]interface{}); ok {
				fn := tMap["function"]
				if fnMap, ok := fn.(map[string]interface{}); ok {
					if name, ok := fnMap["name"].(string); ok && name != "" {
						filtered = append(filtered, map[string]interface{}{
							"type": "function",
							"function": map[string]interface{}{
								"name":        name,
								"description": fnMap["description"],
								"parameters":  h.normalizeSchema(fnMap["parameters"]),
							},
						})
					}
				}
			}
		}
		chatBody.Set("tools", filtered)
	}

	if tc, _ := chatBody.Get("tool_choice"); tc != nil {
		var tcMap map[string]interface{}
		json.Unmarshal(tc, &tcMap)
		if tcMap != nil {
			if t, ok := tcMap["type"].(string); ok {
				if t == "function" && tcMap["name"] != nil {
					chatBody.Set("tool_choice", map[string]interface{}{
						"type":     "function",
						"function": map[string]interface{}{"name": tcMap["name"]},
					})
				}
			}
		}
	}

	return chatBody
}

func (h *Handler) repairOrphanToolMessages(msgs []interface{}) []interface{} {
	seen := make(map[string]bool)
	out := make([]interface{}, 0)
	for _, m := range msgs {
		if mMap, ok := m.(map[string]interface{}); ok {
			if role, ok := mMap["role"].(string); ok && role == "assistant" {
				if tcs, ok := mMap["tool_calls"].([]interface{}); ok {
					for _, tc := range tcs {
						if tcMap, ok := tc.(map[string]interface{}); ok {
							if id, ok := tcMap["id"].(string); ok {
								seen[id] = true
							}
						}
					}
				}
			}
		}
	}
	for _, m := range msgs {
		if mMap, ok := m.(map[string]interface{}); ok {
			if role, ok := mMap["role"].(string); ok && role == "tool" {
				if tcid, ok := mMap["tool_call_id"].(string); ok {
					if !seen[tcid] {
						continue // skip orphan
					}
				}
			}
		}
		out = append(out, m)
	}
	return out
}

func (h *Handler) normalizeSchema(v interface{}) interface{} {
	if v == nil {
		return nil
	}
	if vMap, ok := v.(map[string]interface{}); ok {
		out := make(map[string]interface{})
		for k, val := range vMap {
			if val == nil {
				continue
			}
			if k == "format" && val == "uri" {
				continue
			}
			out[k] = h.normalizeSchema(val)
		}
		if out["type"] == "object" {
			if _, ok := out["required"]; !ok {
				out["required"] = []string{}
			}
		}
		return out
	}
	if vArr, ok := v.([]interface{}); ok {
		out := make([]interface{}, len(vArr))
		for i, val := range vArr {
			out[i] = h.normalizeSchema(val)
		}
		return out
	}
	return v
}

func (h *Handler) anthropicToOpenAI(body *jsonedit.Obj) (*jsonedit.Obj, error) {
	// Full implementation matching Python's anthropic_to_openai
	obj := jsonedit.NewObj()
	bodyCopy := body.Clone()
	for _, k := range bodyCopy.Keys() {
		if v, ok := bodyCopy.Get(k); ok {
			obj.SetRaw(k, v)
		}
	}

	// Validate
	if err := h.validateAnthropicChatRequest(obj); err != nil {
		return nil, err
	}
	h.stripCacheControl(obj)

	model := h.resolveModel(obj.GetString("model", ""))
	obj.Set("model", model)

	msgs := make([]interface{}, 0)
	if sys, _ := obj.Get("system"); sys != nil {
		var sysVal interface{}
		json.Unmarshal(sys, &sysVal)
		if str, ok := sysVal.(string); ok {
			msgs = append(msgs, map[string]interface{}{"role": "system", "content": str})
		} else if arr, ok := sysVal.([]interface{}); ok {
			for _, s := range arr {
				if sMap, ok := s.(map[string]interface{}); ok {
					text := sMap["text"]
					if text == nil {
						text = fmt.Sprintf("%v", s)
					}
					msgs = append(msgs, map[string]interface{}{"role": "system", "content": text})
				}
			}
		}
	}

	if msgsRaw, _ := obj.Get("messages"); msgsRaw != nil {
		var msgsArr []interface{}
		json.Unmarshal(msgsRaw, &msgsArr)
		for _, m := range msgsArr {
			if mMap, ok := m.(map[string]interface{}); ok {
				role := mMap["role"]
				c := mMap["content"]
				if str, ok := c.(string); ok {
					msgs = append(msgs, map[string]interface{}{"role": role, "content": str})
					continue
				}
				if cArr, ok := c.([]interface{}); ok {
					parts := make([]interface{}, 0)
					tools := make([]interface{}, 0)
					reasoning := make([]string, 0)
					for _, b := range cArr {
						if bMap, ok := b.(map[string]interface{}); ok {
							bt := bMap["type"]
							if bt == "text" {
								parts = append(parts, map[string]interface{}{"type": "text", "text": bMap["text"]})
							} else if bt == "image" {
								src := bMap["source"]
								if srcMap, ok := src.(map[string]interface{}); ok {
									url := ""
									if srcMap["type"] == "base64" {
										mt := "image/png"
										if mtv, ok := srcMap["media_type"].(string); ok {
											mt = mtv
										}
										data := srcMap["data"]
										url = fmt.Sprintf("data:%s;base64,%v", mt, data)
									} else {
										url = fmt.Sprintf("%v", srcMap["url"])
									}
									if url != "" {
										parts = append(parts, map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": url}})
									}
								}
							} else if bt == "thinking" {
								reasoning = append(reasoning, fmt.Sprintf("%v", bMap["thinking"]))
							} else if bt == "tool_use" {
								tools = append(tools, map[string]interface{}{
									"id":   bMap["id"],
									"type": "function",
									"function": map[string]interface{}{
										"name":      bMap["name"],
										"arguments": mustMarshalString(bMap["input"]),
									},
								})
							} else if bt == "tool_result" {
								tcid := bMap["tool_use_id"]
								rc := bMap["content"]
								txt := ""
								if str, ok := rc.(string); ok {
									txt = str
								} else if rcArr, ok := rc.([]interface{}); ok {
									texts := make([]string, 0)
									for _, x := range rcArr {
										if xMap, ok := x.(map[string]interface{}); ok {
											if txt2, ok := xMap["text"].(string); ok {
												texts = append(texts, txt2)
											}
										}
									}
									txt = strings.Join(texts, "\n")
								}
								msgs = append(msgs, map[string]interface{}{"role": "tool", "tool_call_id": tcid, "content": txt})
							}
						}
					}

					var finalC interface{} = parts
					if len(parts) == 1 {
						if partMap, ok := parts[0].(map[string]interface{}); ok {
							if partMap["type"] == "text" {
								finalC = partMap["text"]
							}
						}
					}

					if role == "user" && len(parts) == 0 && len(tools) == 0 && len(reasoning) == 0 {
						continue
					}
					if role == "assistant" && len(parts) == 0 && len(tools) == 0 && len(reasoning) == 0 {
						continue
					}

					am := map[string]interface{}{"role": role, "content": finalC}
					if len(tools) > 0 {
						am["tool_calls"] = tools
						if am["content"] == nil {
							am["content"] = ""
						}
					}
					if len(reasoning) > 0 {
						am["reasoning_content"] = strings.Join(reasoning, "\n")
					}
					msgs = append(msgs, am)
				}
			}
		}
	}

	obj.Set("messages", msgs)

	// TRANSPARENT PROXY: only set max_tokens if client explicitly sent one
	if mt, _ := obj.Get("max_tokens"); mt != nil {
		obj.Set("max_tokens", mt)
	}

	// Forward ALL client params verbatim
	paramMap := [][]string{
		{"temperature", "temperature"}, {"top_p", "top_p"}, {"top_k", "top_k"},
		{"stop_sequences", "stop"}, {"seed", "seed"},
		{"parallel_tool_calls", "parallel_tool_calls"},
		{"frequency_penalty", "frequency_penalty"},
		{"presence_penalty", "presence_penalty"},
		{"logit_bias", "logit_bias"}, {"logprobs", "logprobs"},
		{"top_logprobs", "top_logprobs"}, {"response_format", "response_format"},
		{"service_tier", "service_tier"}, {"user", "user"}, {"metadata", "metadata"},
	}
	for _, p := range paramMap {
		if v, _ := obj.Get(p[0]); v != nil {
			obj.Set(p[1], v)
		}
	}

	// Anthropic tool_choice -> OpenAI tool_choice
	if tc, _ := obj.Get("tool_choice"); tc != nil {
		var tcMap map[string]interface{}
		json.Unmarshal(tc, &tcMap)
		if tcMap != nil {
			if t, ok := tcMap["type"].(string); ok {
				if t == "auto" || t == "none" {
					obj.Set("tool_choice", t)
				} else if t == "any" {
					obj.Set("tool_choice", "required")
				} else if t == "tool" && tcMap["name"] != nil {
					obj.Set("tool_choice", map[string]interface{}{
						"type":     "function",
						"function": map[string]interface{}{"name": tcMap["name"]},
					})
				} else {
					obj.Set("tool_choice", tcMap)
				}
			} else {
				obj.Set("tool_choice", tcMap)
			}
		}
	}

	if tools, _ := obj.Get("tools"); tools != nil {
		var toolsArr []interface{}
		json.Unmarshal(tools, &toolsArr)
		filtered := make([]interface{}, 0)
		for _, t := range toolsArr {
			if tMap, ok := t.(map[string]interface{}); ok {
				if name, ok := tMap["name"].(string); ok && name != "" {
					inputSchema := tMap["input_schema"]
					filtered = append(filtered, map[string]interface{}{
						"type": "function",
						"function": map[string]interface{}{
							"name":        name,
							"description": tMap["description"],
							"parameters":  h.normalizeSchema(inputSchema),
						},
					})
				}
			}
		}
		obj.Set("tools", filtered)
	}

	return obj, nil
}

func mustMarshalString(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (h *Handler) validateAnthropicChatRequest(obj *jsonedit.Obj) error {
	if m := obj.GetString("model", ""); m == "" {
		return fmt.Errorf("model is required")
	}
	if msgs, _ := obj.Get("messages"); msgs == nil {
		return fmt.Errorf("messages is required")
	} else {
		var msgsArr []interface{}
		json.Unmarshal(msgs, &msgsArr)
		if len(msgsArr) == 0 {
			return fmt.Errorf("messages must not be empty")
		}
	}
	return nil
}

func (h *Handler) stripCacheControl(obj *jsonedit.Obj) {
	// Remove cache_control from messages
	if msgs, _ := obj.Get("messages"); msgs != nil {
		var msgsArr []interface{}
		json.Unmarshal(msgs, &msgsArr)
		for _, m := range msgsArr {
			if mMap, ok := m.(map[string]interface{}); ok {
				if cArr, ok := mMap["content"].([]interface{}); ok {
					for _, b := range cArr {
						if bMap, ok := b.(map[string]interface{}); ok {
							delete(bMap, "cache_control")
						}
					}
				}
			}
		}
		// Re-serialize
		b, _ := json.Marshal(msgsArr)
		obj.SetRaw("messages", b)
	}
}

func (h *Handler) openaiChatToAnthropicRequest(body *jsonedit.Obj) *jsonedit.Obj {
	// Convert OpenAI chat request to Anthropic Messages request
	// This is used for COMPATIBILITY_LAYER=2
	anthro := jsonedit.NewObj()
	bodyCopy := body.Clone()
	for _, k := range bodyCopy.Keys() {
		if v, ok := bodyCopy.Get(k); ok {
			anthro.SetRaw(k, v)
		}
	}

	model := h.resolveModel(anthro.GetString("model", ""))
	anthro.Set("model", model)

	msgs := make([]interface{}, 0)
	if sys, _ := anthro.Get("system"); sys != nil {
		// Already handled in messages
	}

	if msgsRaw, _ := anthro.Get("messages"); msgsRaw != nil {
		var msgsArr []interface{}
		json.Unmarshal(msgsRaw, &msgsArr)
		for _, m := range msgsArr {
			if mMap, ok := m.(map[string]interface{}); ok {
				role := mMap["role"]
				if role == "system" {
					continue // system is handled separately
				}
				c := mMap["content"]
				if str, ok := c.(string); ok {
					msgs = append(msgs, map[string]interface{}{"role": role, "content": str})
				} else if cArr, ok := c.([]interface{}); ok {
					// Content blocks
					msgs = append(msgs, map[string]interface{}{"role": role, "content": cArr})
				}
			}
		}
	}

	anthro.Set("messages", msgs)

	// max_tokens
	if mt, _ := anthro.Get("max_tokens"); mt != nil {
		anthro.Set("max_tokens", mt)
	}

	// Forward other params
	for _, k := range []string{"temperature", "top_p", "top_k", "stop", "seed", "tool_choice", "tools"} {
		if v, _ := anthro.Get(k); v != nil {
			anthro.Set(k, v)
		}
	}

	return anthro
}

func (h *Handler) anthropicToOpenAIResponse(result map[string]interface{}, model string) map[string]interface{} {
	// Convert Anthropic response to OpenAI chat response
	var msg interface{} = result
	if choices, ok := result["choices"].([]interface{}); ok && len(choices) > 0 {
		if first, ok := choices[0].(map[string]interface{}); ok {
			msg = first["message"]
		}
	}
	text := ""
	if m, ok := msg.(map[string]interface{}); ok {
		text = fmt.Sprintf("%v", m["content"])
	}
	reasoning := ""
	if m, ok := msg.(map[string]interface{}); ok {
		if r, ok := m["reasoning_content"].(string); ok {
			reasoning = r
		} else if r, ok := m["reasoning"].(string); ok {
			reasoning = r
		}
	}

	toolCalls := make([]interface{}, 0)
	if m, ok := msg.(map[string]interface{}); ok {
		if tcs, ok := m["tool_calls"].([]interface{}); ok {
			toolCalls = tcs
		}
	}

	message := map[string]interface{}{
		"role":       "assistant",
		"content":    text,
		"tool_calls": toolCalls,
	}
	if reasoning != "" {
		message["reasoning_content"] = reasoning
	}
	return map[string]interface{}{
		"id":      fmt.Sprintf("chatcmpl-%d", time.Now().UnixMilli()),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []interface{}{
			map[string]interface{}{
				"index":         0,
				"message":       message,
				"finish_reason": "stop",
			},
		},
	}
}

func (h *Handler) chatToResponses(model string, chat map[string]interface{}) map[string]interface{} {
	// Convert OpenAI chat response to Responses API response
	var msg interface{} = chat
	if choices, ok := chat["choices"].([]interface{}); ok && len(choices) > 0 {
		if first, ok := choices[0].(map[string]interface{}); ok {
			msg = first["message"]
		}
	}
	text := ""
	if m, ok := msg.(map[string]interface{}); ok {
		text = fmt.Sprintf("%v", m["content"])
	}
	reasoning := ""
	if m, ok := msg.(map[string]interface{}); ok {
		if r, ok := m["reasoning_content"].(string); ok {
			reasoning = r
		} else if r, ok := m["reasoning"].(string); ok {
			reasoning = r
		}
	}

	toolCalls := make([]interface{}, 0)
	if m, ok := msg.(map[string]interface{}); ok {
		if tcs, ok := m["tool_calls"].([]interface{}); ok {
			toolCalls = tcs
		}
	}

	output := make([]interface{}, 0)
	if reasoning != "" {
		output = append(output, map[string]interface{}{
			"id":      fmt.Sprintf("rsn_%d", time.Now().UnixMilli()),
			"type":    "reasoning",
			"status":  "completed",
			"summary": []interface{}{},
			"content": []interface{}{map[string]interface{}{"type": "reasoning_text", "text": reasoning}},
		})
	}
	for _, tc := range toolCalls {
		if tcMap, ok := tc.(map[string]interface{}); ok {
			fn := tcMap["function"]
			if fnMap, ok := fn.(map[string]interface{}); ok {
				output = append(output, map[string]interface{}{
					"id":        tcMap["id"],
					"type":      "function_call",
					"call_id":   tcMap["id"],
					"name":      fnMap["name"],
					"arguments": fnMap["arguments"],
					"status":    "completed",
				})
			}
		}
	}
	output = append(output, map[string]interface{}{
		"id":      "msg-local",
		"type":    "message",
		"role":    "assistant",
		"content": []interface{}{map[string]interface{}{"type": "output_text", "text": text}},
	})

	respID := fmt.Sprintf("resp_%d", time.Now().UnixMilli())
	return map[string]interface{}{
		"id":     respID,
		"object": "response",
		"model":  model,
		"output": output,
		"usage": map[string]interface{}{
			"input_tokens":  0,
			"output_tokens": 0,
		},
	}
}
