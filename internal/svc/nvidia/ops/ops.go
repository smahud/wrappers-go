// Parity: nvidia-python/src/main.py:2848-3347,2402-2650; nvidia-python/src/key_pool.py:766-879 | KEYPOOL-031, KEYPOOL-033, KEYPOOL-034, NVIDIA-008, NVIDIA-009, NVIDIA-010, NVIDIA-011, NVIDIA-012, NVIDIA-013, NVIDIA-041, NVIDIA-042, NVIDIA-043, NVIDIA-044, STREAMING-048, RESPONSES-041, METRICS-001, METRICS-002, METRICS-004, METRICS-005, METRICS-006, METRICS-007, METRICS-010, DEPLOY-038, CONTRACT-006, CONTRACT-056
package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/model"
)

// BuildIdentity is the build-time identity injected at compile time.
type BuildIdentity struct {
	Version    string
	GitCommit  string
	GitDirty   bool
	SourceRoot string
}

// Deps holds the dependencies for NVIDIA ops endpoints.
type Deps struct {
	Pool             *keypool.NvidiaPool
	Metrics          *metrics.Recorder
	ModelLocal       *model.Local
	Env              func(string) string
	Logger           *logx.Logger
	Build            BuildIdentity
	StartTime        time.Time
	EventsFile       string
	EventsHook       func(event map[string]interface{})
	CatalogRefresher func() error // returns error if refresh failed
	VerifySweeper    func() error // returns error if sweep failed

	// Registry clients for /health endpoint (NVIDIA-009 fix)
	ModelRegistryClient     interface{ Stats() map[string]interface{} }
	NIMMetadataRegistry     interface{ Status() map[string]interface{} }
	BuildWebCatalogRegistry interface{ Status() map[string]interface{} }

	// Events worker (METRICS-010 fix, STREAMING-048 fix): mutex-protected ring buffer
	// archlint R7 fix: replace channel with context cancellation, sync.Cond with polling
	eventsMu         sync.Mutex
	eventsBuf        []map[string]interface{}
	eventsStopCtx    context.Context
	eventsStopCancel context.CancelFunc
	eventsWorkerWG   sync.WaitGroup
	// StartEventsWorker controls whether the events worker is started in Mount.
	// Set to false in tests (skipBackgroundTasks) to avoid goroutine leaks.
	StartEventsWorker bool

	// SSE client tracking (STREAMING-048 fix)
	sseClientsMu sync.Mutex
	sseClients   map[*httpx.Writer]struct{}
}

// Mount registers the NVIDIA ops endpoints.
func Mount(r *httpx.Router, d *Deps) {
	if d == nil {
		panic("ops.Mount: Deps is nil")
	}
	if d.Pool == nil {
		panic("ops.Mount: Pool is nil")
	}
	if d.Metrics == nil {
		panic("ops.Mount: Metrics is nil")
	}
	if d.ModelLocal == nil {
		panic("ops.Mount: ModelLocal is nil")
	}
	if d.Env == nil {
		d.Env = envfile.Current().Get
	}
	if d.Logger == nil {
		d.Logger = logx.Setup(logx.Config{}).Logger("wrapper-nvidia")
	}
	if d.StartTime.IsZero() {
		d.StartTime = time.Now()
	}
	if d.Build.Version == "" {
		d.Build.Version = "0.0.0"
	}

	// Set metrics callbacks on NvidiaPool for Prometheus (KEYPOOL-033)
	if d.Metrics.SQL() != nil {
		d.Pool.SetMetricsCallbacks(
			func() int { return int(d.Metrics.SQL().AvgLatency24h()) },
			func() int { return int(d.Metrics.SQL().ExhaustionCount24h()) },
		)
	}

	// Provide default no-op registry clients if not supplied (NVIDIA-009 fix)
	if d.ModelRegistryClient == nil {
		d.ModelRegistryClient = &noopRegistryClient{}
	}
	if d.NIMMetadataRegistry == nil {
		d.NIMMetadataRegistry = &noopRegistryClient{}
	}
	if d.BuildWebCatalogRegistry == nil {
		d.BuildWebCatalogRegistry = &noopRegistryClient{}
	}

	// Start events worker if EventsFile is configured and StartEventsWorker is true (METRICS-010 fix, STREAMING-048 fix)
	// Uses mutex-protected ring buffer with context cancellation (archlint R7 fix)
	// StartEventsWorker is false in tests (skipBackgroundTasks) to avoid goroutine leaks
	if d.EventsFile != "" && d.StartEventsWorker {
		d.eventsBuf = make([]map[string]interface{}, 0, 1000)
		d.eventsStopCtx, d.eventsStopCancel = context.WithCancel(context.Background())
		d.eventsWorkerWG.Add(1)
		go d.eventsWorker()
	}

	// Register ops endpoints
	r.Get("/health", d.handleHealth)
	r.Get("/ready", d.handleReady)
	r.Get("/version", d.handleVersion)
	r.Get("/api/version", d.handleAPIVersion)
	r.Get("/", d.handleRoot)
	r.Handle([]string{http.MethodHead}, "/", d.handleRootHead)
	r.Get("/favicon.ico", d.handleFavicon)
	r.Get("/events", d.handleEvents)
	r.Get("/dashboard", d.handleDashboard410)
	r.Get("/dashboard.html", d.handleDashboard410)
	r.Get("/stats", d.handleStats)
	r.Get("/metrics", d.handleMetrics)
	r.Get("/metrics/prom", d.handleMetricsProm)
	r.Get("/metrics/tokens", d.handleMetricsTokens)
	r.Get("/metrics/models", d.handleMetricsModels)
	r.Get("/metrics/models/timeseries", d.handleMetricsModelsTimeseries)
	r.Get("/metrics/keys", d.handleMetricsKeys)
	r.Get("/metrics/activity", d.handleMetricsActivity)
	r.Get("/metrics/rate-limits", d.handleMetricsRateLimits)
	r.Get("/metrics/model-status", d.handleMetricsModelStatus)
	r.Get("/metrics/chart/hourly", d.handleMetricsChartHourly)
	r.Get("/metrics/chart/daily", d.handleMetricsChartDaily)
	r.Post("/metrics/reset", d.handleMetricsReset)
	r.Post("/admin/heal-in-flight", d.handleHealInFlight)
	r.Get("/v1/models", d.handleModels)
	r.Get("/v1/models/{model_id:path}", d.handleModelInfo)
	r.Get("/v1/engines", d.handleEngines)
	r.Get("/v1/engines/{model_id:path}", d.handleEngineInfo)
	r.Get("/v1/capabilities", d.handleCapabilities)
	r.Get("/v1/capabilities/params", d.handleCapabilitiesParams)
	r.Get("/v1/nim/metadata", d.handleNIMMetadata)
	r.Get("/v1/nim/metadata/{model_id:path}", d.handleNIMMetadataModel)
	r.Get("/api/tags", d.handleAPITags)
	r.Get("/props", d.handleProps)
	r.Get("/v1/props", d.handleV1Props)
	r.Post("/api/show", d.handleAPIShow)
}

// noopRegistryClient provides a no-op implementation for registry clients
type noopRegistryClient struct{}

func (n *noopRegistryClient) Stats() map[string]interface{} {
	return map[string]interface{}{"enabled": false}
}
func (n *noopRegistryClient) Status() map[string]interface{} {
	return map[string]interface{}{"enabled": false}
}

// writeJSON is a helper to write a JSON response.
func writeJSON(w *httpx.Writer, status int, v interface{}) error {
	body, _ := json.Marshal(v)
	return httpx.WriteJSON(w, status, body, nil)
}

// ---- Health / Ready / Version / Root ----

func (d *Deps) handleHealth(w *httpx.Writer, r *http.Request) {
	snap := d.metricsSummary("24h")

	pool := d.Pool
	poolStats := pool.Stats()

	// NVIDIA-009: Check pool availability for status
	status := "ok"
	if pool.AvailableKeys() == 0 {
		status = "degraded"
	}

	// Use registry clients for actual stats (NVIDIA-009 fix)
	modelRegStats := d.ModelRegistryClient.Stats()
	nimStatus := d.NIMMetadataRegistry.Status()
	buildWebStatus := d.BuildWebCatalogRegistry.Status()

	resp := map[string]interface{}{
		"status":            status,
		"version":           d.Build.Version,
		"git_commit":        d.Build.GitCommit,
		"git_dirty":         d.Build.GitDirty,
		"source_root":       d.Build.SourceRoot,
		"pid":               os.Getpid(),
		"keys":              pool.TotalKeys(),
		"available":         pool.AvailableKeys(),
		"live_keys":         poolStats,
		"models_cached":     len(d.Pool.ModelsCached()),
		"free_only":         true,
		"free_policy":       "provider_inherent_free",
		"model_registry":    modelRegStats,
		"nim_metadata":      nimStatus,
		"build_web_catalog": buildWebStatus,
		"uptime":            int(time.Since(d.StartTime).Seconds()),
	}

	// Merge summary
	for k, v := range snap {
		resp[k] = v
	}

	_ = writeJSON(w, http.StatusOK, resp)
}

func (d *Deps) handleReady(w *httpx.Writer, r *http.Request) {
	pool := d.Pool
	cachedModels := pool.ModelsCached()
	modelStatus := d.metricsModelStatus()
	unavailableCount := 0
	for _, st := range modelStatus {
		if ok, _ := st["ok"].(bool); !ok {
			unavailableCount++
		}
	}
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"ready":              pool.AvailableKeys() > 0,
		"upstream_ok":        len(cachedModels) > 0,
		"keys":               pool.TotalKeys(),
		"available":          pool.AvailableKeys(),
		"models_cached":      len(cachedModels),
		"unavailable_models": unavailableCount,
	})
}

func (d *Deps) handleVersion(w *httpx.Writer, r *http.Request) {
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"version":     d.Build.Version,
		"git_commit":  d.Build.GitCommit,
		"git_dirty":   d.Build.GitDirty,
		"source_root": d.Build.SourceRoot,
		"pid":         os.Getpid(),
	})
}

func (d *Deps) handleAPIVersion(w *httpx.Writer, r *http.Request) {
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"version": d.Build.Version,
	})
}

func (d *Deps) handleRoot(w *httpx.Writer, r *http.Request) {
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "ok",
		"service": "wrapper-nvidia",
	})
}

func (d *Deps) handleRootHead(w *httpx.Writer, r *http.Request) {
	// Python returns empty body for HEAD /
	w.Finish() // commits 200 with no body
}

func (d *Deps) handleFavicon(w *httpx.Writer, r *http.Request) {
	_ = httpx.WriteJSON(w, http.StatusNoContent, []byte(""), nil)
}

// ---- Events SSE ----

func (d *Deps) handleEvents(w *httpx.Writer, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// Python yields first frame directly, no JSON response before stream
	// Status 200 will be committed on first Flush() via httpx.Writer commit()

	flusher, ok := interface{}(w).(http.Flusher)
	if !ok {
		return
	}

	// Track client for cleanup on disconnect (STREAMING-048)
	d.sseClientsMu.Lock()
	if d.sseClients == nil {
		d.sseClients = make(map[*httpx.Writer]struct{})
	}
	d.sseClients[w] = struct{}{}
	d.sseClientsMu.Unlock()

	// Ensure cleanup on disconnect
	defer func() {
		d.sseClientsMu.Lock()
		delete(d.sseClients, w)
		d.sseClientsMu.Unlock()
	}()

	// First frame: connected
	fmt.Fprintf(w, "event: connected\ndata: {\"status\":\"ok\"}\n\n")
	flusher.Flush()

	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fmt.Fprintf(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

// ---- Dashboard 410 ----

func (d *Deps) handleDashboard410(w *httpx.Writer, r *http.Request) {
	_ = writeJSON(w, http.StatusGone, map[string]string{
		"error": "Per-wrapper dashboards are disabled; use unified dashboard on port 9106",
	})
}

// ---- Stats / Metrics ----

func (d *Deps) handleStats(w *httpx.Writer, r *http.Request) {
	snap := d.metricsSummary("24h")
	totals := d.metricsTotals()
	liveKeys := d.Pool.Stats()
	merged := make(map[string]interface{}, len(snap)+len(totals)+1)
	for k, v := range snap {
		merged[k] = v
	}
	for k, v := range totals {
		merged[k] = v
	}
	merged["live_keys"] = liveKeys
	_ = writeJSON(w, http.StatusOK, merged)
}

func (d *Deps) handleMetrics(w *httpx.Writer, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "24h"
	}
	snap := d.metricsSummary(window)
	totals := d.metricsTotals()
	liveKeys := d.Pool.Stats()
	merged := make(map[string]interface{}, len(snap)+len(totals)+1)
	for k, v := range snap {
		merged[k] = v
	}
	for k, v := range totals {
		merged[k] = v
	}
	merged["live_keys"] = liveKeys
	merged["window"] = window
	_ = writeJSON(w, http.StatusOK, merged)
}

func (d *Deps) handleMetricsProm(w *httpx.Writer, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")

	// Python: pool.prom_metrics() returns string with trailing newline
	// When appended to lines and joined with \n, it creates a blank line between sections
	poolPromStr := d.Pool.PromMetricsString()
	snap := d.metricsSummary("24h")

	var lines []string
	// Split poolPromStr by newline, preserving the trailing empty line
	poolLines := strings.Split(strings.TrimSuffix(poolPromStr, "\n"), "\n")
	lines = append(lines, poolLines...)
	// Add blank line to match Python's output (pool.prom_metrics() ends with \n)
	lines = append(lines, "")

	// Handle both int64 and float64 from metrics (JSON profile uses int64, SQLite uses float64)
	getInt := func(m map[string]interface{}, key string) int64 {
		switch v := m[key].(type) {
		case float64:
			return int64(v)
		case int64:
			return v
		case int:
			return int64(v)
		default:
			return 0
		}
	}

	lines = append(lines,
		"# HELP wrapper_nvidia_requests_total Total requests",
		"# TYPE wrapper_nvidia_requests_total counter",
		fmt.Sprintf("wrapper_nvidia_requests_total %d", getInt(snap, "total_requests")),
		"# HELP wrapper_nvidia_tokens_total Total tokens",
		"# TYPE wrapper_nvidia_tokens_total counter",
		fmt.Sprintf("wrapper_nvidia_tokens_total %d", getInt(snap, "total_tokens")),
	)

	body := []byte(strings.Join(lines, "\n") + "\n")
	_ = httpx.WriteJSON(w, http.StatusOK, body, nil)
}

func (d *Deps) handleMetricsTokens(w *httpx.Writer, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "24h"
	}
	snap := d.metricsSummary(window)
	getInt := func(m map[string]interface{}, key string) int64 {
		switch v := m[key].(type) {
		case float64:
			return int64(v)
		case int64:
			return v
		case int:
			return int64(v)
		default:
			return 0
		}
	}
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"window":            window,
		"prompt_tokens":     getInt(snap, "prompt_tokens"),
		"completion_tokens": getInt(snap, "completion_tokens"),
		"cached_tokens":     getInt(snap, "cached_tokens"),
		"total_tokens":      getInt(snap, "total_tokens"),
		"cache_hit_pct":     snap["cache_hit_pct"],
	})
}

func (d *Deps) handleMetricsModels(w *httpx.Writer, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "24h"
	}
	perModel := d.metricsPerModel(window)
	blockedModels := d.Pool.BlockedModels()
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"window":         window,
		"models":         perModel,
		"blocked_models": blockedModels,
	})
}

func (d *Deps) handleMetricsModelsTimeseries(w *httpx.Writer, r *http.Request) {
	model := r.URL.Query().Get("model")
	hoursStr := r.URL.Query().Get("hours")
	hours := 24
	if hoursStr != "" {
		_, err := fmt.Sscanf(hoursStr, "%d", &hours)
		if err != nil || hours <= 0 {
			_ = writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"error": map[string]interface{}{
					"message": "Invalid hours parameter",
					"type":    "invalid_request_error",
				},
			})
			return
		}
	}
	data := d.metricsModelTimeseries(model, hours)
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"model": model,
		"hours": hours,
		"data":  data,
	})
}

func (d *Deps) handleMetricsKeys(w *httpx.Writer, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "24h"
	}

	hist := d.metricsPerKey(window)
	live := d.Pool.Stats()
	liveMap := make(map[string]keypool.NvidiaKeyStats, len(live))
	for _, k := range live {
		liveMap[k.Label] = k
	}

	// Build merged keys without struct tags (R2 violation fix)
	type mergedKey struct {
		Hist keypool.NvidiaKeyStats
		Live keypool.NvidiaKeyStats
	}

	var merged []mergedKey
	seen := make(map[string]bool)
	for _, h := range hist {
		label := h.Label
		merged = append(merged, mergedKey{
			Hist: h,
			Live: liveMap[label],
		})
		seen[label] = true
	}
	for label, liveData := range liveMap {
		if !seen[label] {
			merged = append(merged, mergedKey{
				Hist: keypool.NvidiaKeyStats{
					Label:                label,
					CurrentRPM:           0,
					InFlight:             0,
					EffectiveLoad:        0,
					ConfiguredSoft:       0,
					ConfiguredHard:       0,
					EffectiveSoft:        0,
					EffectiveHard:        0,
					UtilizationPct:       keypool.Num{V: 0, IsInt: true},
					HardBlocked:          false,
					HardBlockedRemaining: keypool.Num{V: 0, IsInt: true},
					ModelBlocks:          map[string]keypool.Num{},
					TotalRequests:        0,
					Total429s:            0,
					TotalKey429s:         0,
					TotalModel429s:       0,
					TotalRotations:       0,
				},
				Live: liveData,
			})
		}
	}

	// Manual JSON construction for ordered output without struct tags
	keysJSON := make([]map[string]interface{}, len(merged))
	for i, mk := range merged {
		keysJSON[i] = map[string]interface{}{
			"label":                  mk.Hist.Label,
			"current_rpm":            mk.Hist.CurrentRPM,
			"in_flight":              mk.Hist.InFlight,
			"effective_load":         mk.Hist.EffectiveLoad,
			"configured_soft":        mk.Hist.ConfiguredSoft,
			"configured_hard":        mk.Hist.ConfiguredHard,
			"effective_soft":         mk.Hist.EffectiveSoft,
			"effective_hard":         mk.Hist.EffectiveHard,
			"utilization_pct":        mk.Hist.UtilizationPct,
			"hard_blocked":           mk.Hist.HardBlocked,
			"hard_blocked_remaining": mk.Hist.HardBlockedRemaining,
			"model_blocks":           mk.Hist.ModelBlocks,
			"total_requests":         mk.Hist.TotalRequests,
			"total_429s":             mk.Hist.Total429s,
			"total_key_429s":         mk.Hist.TotalKey429s,
			"total_model_429s":       mk.Hist.TotalModel429s,
			"total_rotations":        mk.Hist.TotalRotations,
			"live": map[string]interface{}{
				"label":                  mk.Live.Label,
				"current_rpm":            mk.Live.CurrentRPM,
				"in_flight":              mk.Live.InFlight,
				"effective_load":         mk.Live.EffectiveLoad,
				"configured_soft":        mk.Live.ConfiguredSoft,
				"configured_hard":        mk.Live.ConfiguredHard,
				"effective_soft":         mk.Live.EffectiveSoft,
				"effective_hard":         mk.Live.EffectiveHard,
				"utilization_pct":        mk.Live.UtilizationPct,
				"hard_blocked":           mk.Live.HardBlocked,
				"hard_blocked_remaining": mk.Live.HardBlockedRemaining,
				"model_blocks":           mk.Live.ModelBlocks,
				"total_requests":         mk.Live.TotalRequests,
				"total_429s":             mk.Live.Total429s,
				"total_key_429s":         mk.Live.TotalKey429s,
				"total_model_429s":       mk.Live.TotalModel429s,
				"total_rotations":        mk.Live.TotalRotations,
			},
		}
	}

	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"window": window,
		"keys":   keysJSON,
	})
}

func (d *Deps) handleMetricsActivity(w *httpx.Writer, r *http.Request) {
	limit := 50
	offset := 0
	if l := r.URL.Query().Get("limit"); l != "" {
		fmt.Sscanf(l, "%d", &limit)
	}
	if o := r.URL.Query().Get("offset"); o != "" {
		fmt.Sscanf(o, "%d", &offset)
	}
	rows := d.metricsRecentRequests(limit, offset)
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"limit":  limit,
		"offset": offset,
		"count":  len(rows),
		"rows":   rows,
	})
}

func (d *Deps) handleMetricsRateLimits(w *httpx.Writer, r *http.Request) {
	limit := 100
	if l := r.URL.Query().Get("limit"); l != "" {
		fmt.Sscanf(l, "%d", &limit)
	}
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "24h"
	}
	events := d.metricsRateLimitEvents(limit)
	summary := d.metricsRateLimitSummary(window)
	fullSnap := d.metricsSummary(window)
	poolSummary := d.Pool.Summary()

	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"events":               events,
		"summary":              summary,
		"blocked_models":       d.Pool.BlockedModels(),
		"learned_model_limits": poolSummary.LearnedModelLimit,
		"pacing": map[string]interface{}{
			"paced_requests":  int(fullSnap["paced_requests"].(float64)),
			"total_pacing_ms": int(fullSnap["total_pacing_ms"].(float64)),
		},
		"live_keys": d.Pool.Stats(),
	})
}

func (d *Deps) handleMetricsModelStatus(w *httpx.Writer, r *http.Request) {
	// Python's _model_status_view merges metrics model_status with pool summary learned_model_limits
	metricsStatus := d.metricsModelStatus()
	poolSummary := d.Pool.Summary()

	// Merge: start with metrics status, then add/override with pool learned_model_limits
	status := make(map[string]map[string]interface{}, len(metricsStatus))
	for mid, st := range metricsStatus {
		status[mid] = make(map[string]interface{}, len(st)+1)
		for k, v := range st {
			status[mid][k] = v
		}
		// Add learned_model_limit from pool summary if available
		if limit, ok := poolSummary.LearnedModelLimit[mid]; ok {
			status[mid]["learned_model_limit"] = limit
		}
	}
	// Add any models in pool summary that aren't in metrics status
	for mid, limit := range poolSummary.LearnedModelLimit {
		if _, exists := status[mid]; !exists {
			status[mid] = map[string]interface{}{
				"learned_model_limit": limit,
				"ok":                  true,
			}
		}
	}

	// Python: unavailable if availability_state not in (None, 'available') OR ok is False
	unavailable := []string{}
	verifiedCount := 0
	for mid, st := range status {
		avail, hasAvail := st["availability_state"].(string)
		okVal, hasOk := st["ok"].(bool)

		isUnavailable := false
		if !hasAvail || avail != "available" {
			isUnavailable = true
		}
		if hasOk && !okVal {
			isUnavailable = true
		}

		if isUnavailable {
			unavailable = append(unavailable, mid)
		}
		if hasOk && okVal {
			verifiedCount++
		}
	}
	sort.Strings(unavailable)
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"states":               status,
		"unavailable":          unavailable,
		"unavailable_count":    len(unavailable),
		"verified_count":       verifiedCount,
		"checked":              len(status),
		"learned_model_limits": poolSummary.LearnedModelLimit,
	})
}

func (d *Deps) handleMetricsChartHourly(w *httpx.Writer, r *http.Request) {
	hours := 24
	if h := r.URL.Query().Get("hours"); h != "" {
		fmt.Sscanf(h, "%d", &hours)
	}
	data := d.metricsHourlyChart(hours)
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"hours": hours,
		"data":  data,
	})
}

func (d *Deps) handleMetricsChartDaily(w *httpx.Writer, r *http.Request) {
	days := 30
	if dStr := r.URL.Query().Get("days"); dStr != "" {
		fmt.Sscanf(dStr, "%d", &days)
	}
	data := d.metricsDailyChart(days)
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"days": days,
		"data": data,
	})
}

func (d *Deps) handleMetricsReset(w *httpx.Writer, r *http.Request) {
	// Python returns only metrics reset result, not pool reset counts (NVIDIA-012 fix)
	removed := d.metricsResetAll()
	d.Pool.ResetCounters() // Still call to reset pool counters, but don't include in response
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "ok",
		"reset":  removed,
	})
}

// ---- Admin ----

func (d *Deps) handleHealInFlight(w *httpx.Writer, r *http.Request) {
	d.Pool.HealInFlight()
	_ = writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": "in_flight counters healed",
	})
}

// ---- Model Discovery / Capabilities ----

func (d *Deps) handleModels(w *httpx.Writer, r *http.Request) {
	catalog := d.buildCatalog()
	statusList := d.modelStatusView()
	enriched := make([]map[string]interface{}, len(catalog))
	for i, entry := range catalog {
		enriched[i] = d.enrichModelMetadata(entry["id"].(string), entry, statusList)
	}

	// Apply MODELS_MARK_UNAVAILABLE - Python's _env_flag defaults to '1' (truthy)
	modelsMarkUnavailable := d.Env("MODELS_MARK_UNAVAILABLE")
	if modelsMarkUnavailable == "" {
		modelsMarkUnavailable = "1" // default truthy like Python's _env_flag
	}
	if envfile.Truthy(modelsMarkUnavailable) {
		for _, e := range enriched {
			mid := e["id"].(string)
			state := e["availability_state"]
			var hardReason string
			if mid != "" && (state == nil || state == "unknown") && !d.isBuildContract(mid) {
				if hr := d.fastfailDeadModelReason(mid); hr != "" {
					hardReason = hr
				} else if hr := d.advertDeadModelReason(mid); hr != "" {
					hardReason = hr
				}
			}
			if hardReason != "" {
				e["available"] = false
				e["unavailable_reason"] = "not_deployed_on_any_configured_account"
			} else if state == "available" {
				e["available"] = true
			} else if state == "account_unavailable" || state == "globally_retired" || state == "wrong_route" {
				e["available"] = false
				if reasonCode, ok := e["reason_code"].(string); ok {
					e["unavailable_reason"] = reasonCode
				} else {
					e["unavailable_reason"] = state
				}
			} else {
				delete(e, "available")
			}
		}
	}

	// Build catalog entries for response
	catalogEntries := make([]map[string]interface{}, 0, len(enriched))
	for _, e := range enriched {
		if buildListed, _ := e["build_catalog_listed"].(bool); buildListed {
			catalogEntries = append(catalogEntries, e)
		}
		if providerListed, _ := e["provider_catalog_listed"].(bool); providerListed {
			catalogEntries = append(catalogEntries, e)
		}
	}

	// Deduplicate by ID
	seen := make(map[string]bool)
	uniqueEntries := make([]map[string]interface{}, 0, len(catalogEntries))
	for _, e := range catalogEntries {
		id := e["id"].(string)
		if !seen[id] {
			seen[id] = true
			uniqueEntries = append(uniqueEntries, e)
		}
	}
	catalogEntries = uniqueEntries

	availableEntries := make([]map[string]interface{}, 0)
	for _, e := range catalogEntries {
		if state, ok := e["availability_state"].(string); ok && state == "available" {
			if avail, ok := e["available"].(bool); ok && avail {
				availableEntries = append(availableEntries, e)
			}
		}
	}

	websiteEntries := make([]map[string]interface{}, 0)
	for _, e := range catalogEntries {
		if listed, ok := e["website_listed"].(bool); ok && listed {
			websiteEntries = append(websiteEntries, e)
		}
	}

	backendOnlyAvailable := make([]map[string]interface{}, 0)
	for _, e := range catalogEntries {
		if buildListed, _ := e["build_catalog_listed"].(bool); !buildListed {
			if state, ok := e["availability_state"].(string); ok && state == "available" {
				if avail, ok := e["available"].(bool); ok && !avail {
					continue
				}
				backendOnlyAvailable = append(backendOnlyAvailable, e)
			}
		}
	}

	websiteAccessCounts := map[string]int{
		"free_endpoint":      0,
		"partner_endpoint":   0,
		"download_available": 0,
	}
	for _, e := range websiteEntries {
		if free, ok := e["free_endpoint"].(bool); ok && free {
			websiteAccessCounts["free_endpoint"]++
		}
		if partner, ok := e["partner_endpoint"].(bool); ok && partner {
			websiteAccessCounts["partner_endpoint"]++
		}
		if download, ok := e["download_available"].(bool); ok && download {
			websiteAccessCounts["download_available"]++
		}
	}

	// Visibility filtering
	visibility := d.requestedModelVisibility(r)
	accessFilter := d.requestedAccessFilter(r)

	var visible []map[string]interface{}
	effectiveVisibility := visibility
	if accessFilter != nil {
		visible = d.filterAccessModels(catalogEntries, *accessFilter)
		effectiveVisibility = "catalog"
	} else {
		if visibility == "all" || visibility == "catalog" {
			visible = catalogEntries
		} else {
			visible = availableEntries
		}
	}

	// Dynamic aliases
	dynamicAliasTarget := d.getDynamicAliasTarget()
	if accessFilter == nil && dynamicAliasTarget != "" {
		if visibility == "all" || visibility == "catalog" || containsID(visible, dynamicAliasTarget) {
			seenIDs := make(map[string]bool)
			for _, e := range visible {
				seenIDs[e["id"].(string)] = true
			}
			for _, alias := range []string{"haiku", "sonnet", "opus"} {
				if !seenIDs[alias] {
					visible = append(visible, map[string]interface{}{
						"id":                 alias,
						"object":             "model",
						"owned_by":           "alias",
						"rooted_model":       dynamicAliasTarget,
						"dynamic_alias":      true,
						"availability_state": "available",
						"available":          true,
					})
				}
			}
		}
	}

	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"object":                       "list",
		"data":                         visible,
		"catalog_count":                len(catalogEntries),
		"available_count":              len(availableEntries),
		"runtime_available_count":      len(availableEntries),
		"catalog_usable_count":         len(availableEntries),
		"website_catalog_count":        len(websiteEntries),
		"website_access_counts":        websiteAccessCounts,
		"backend_only_available_count": len(backendOnlyAvailable),
		"visible_count":                len(visible),
		"availability_filter":          effectiveVisibility,
		"access_filter":                accessFilter,
		"dynamic_alias_target":         dynamicAliasTarget,
		"free_only":                    true,
		"free_policy":                  "provider_inherent_free",
	})
}

func containsID(models []map[string]interface{}, id string) bool {
	for _, m := range models {
		if m["id"] == id {
			return true
		}
	}
	return false
}

func (d *Deps) handleModelInfo(w *httpx.Writer, r *http.Request) {
	modelID := strings.TrimPrefix(r.URL.Path, "/v1/models/")
	modelID = strings.ReplaceAll(modelID, "%2F", "/")
	modelID = strings.ReplaceAll(modelID, "%2f", "/")
	desc := d.describe(modelID)
	statusCap := d.modelStatusView()
	enriched := d.enrichModelMetadata(modelID, desc, statusCap)
	_ = writeJSON(w, http.StatusOK, enriched)
}

func (d *Deps) handleEngines(w *httpx.Writer, r *http.Request) {
	catalog := d.buildCatalog()
	statusList := d.modelStatusView()
	enriched := make([]map[string]interface{}, len(catalog))
	for i, entry := range catalog {
		enriched[i] = d.enrichModelMetadata(entry["id"].(string), entry, statusList)
	}
	visible := d.filterAvailableModels(enriched, d.requestedModelVisibility(r))
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"object": "list",
		"data":   visible,
	})
}

func (d *Deps) handleEngineInfo(w *httpx.Writer, r *http.Request) {
	modelID := strings.TrimPrefix(r.URL.Path, "/v1/engines/")
	modelID = strings.ReplaceAll(modelID, "%2F", "/")
	modelID = strings.ReplaceAll(modelID, "%2f", "/")
	desc := d.describe(modelID)
	statusCap := d.modelStatusView()
	enriched := d.enrichModelMetadata(modelID, desc, statusCap)
	_ = writeJSON(w, http.StatusOK, enriched)
}

func (d *Deps) handleCapabilities(w *httpx.Writer, r *http.Request) {
	modelID := r.URL.Query().Get("model")
	if modelID != "" {
		adHoc := !d.isCachedModel(modelID) && !d.isCuratedGenAI(modelID)
		desc := d.describe(modelID)
		if adHoc {
			desc["source"] = "heuristic-adhoc"
		}
		statusCap := d.modelStatusView()
		enriched := d.enrichModelMetadata(modelID, desc, statusCap)
		_ = writeJSON(w, http.StatusOK, enriched)
		return
	}

	catalog := d.buildCatalog()
	statusList := d.modelStatusView()
	enriched := make([]map[string]interface{}, len(catalog))
	for i, entry := range catalog {
		enriched[i] = d.enrichModelMetadata(entry["id"].(string), entry, statusList)
	}
	visibility := d.requestedModelVisibility(r)
	visible := d.filterAvailableModels(enriched, visibility)
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"object":              "list",
		"models":              visible,
		"summary":             d.summarizeCatalog(visible),
		"catalog_count":       len(enriched),
		"available_count":     len(d.filterAvailableModels(enriched, "available")),
		"availability_filter": visibility,
		"hosts": map[string]string{
			"llm":   d.Env("NVIDIA_BASE_URL"),
			"genai": d.Env("NVIDIA_GENAI_URL"),
			"nvcf":  d.Env("NVIDIA_NVCF_URL"),
		},
	})
}

func (d *Deps) handleCapabilitiesParams(w *httpx.Writer, r *http.Request) {
	modelID := r.URL.Query().Get("model")
	capability := r.URL.Query().Get("capability")
	if modelID != "" {
		classified := d.classify(modelID)
		_ = writeJSON(w, http.StatusOK, map[string]interface{}{
			"model":            modelID,
			"type":             classified["type"],
			"supported_params": classified["supported_params"],
		})
		return
	}
	if capability != "" {
		_ = writeJSON(w, http.StatusOK, map[string]interface{}{
			"type":             capability,
			"supported_params": d.getCapabilityParams(capability),
		})
		return
	}
	_ = writeJSON(w, http.StatusOK, d.allCapabilityParams())
}

func (d *Deps) handleNIMMetadata(w *httpx.Writer, r *http.Request) {
	modelID := r.URL.Query().Get("model")
	includeProfiles := strings.ToLower(r.URL.Query().Get("profiles")) == "true" ||
		strings.ToLower(r.URL.Query().Get("include_profiles")) == "true"
	if modelID != "" {
		modelID = strings.ReplaceAll(modelID, "%2F", "/")
		modelID = strings.ReplaceAll(modelID, "%2f", "/")
		if !d.isBuildContract(modelID) {
			_ = writeJSON(w, http.StatusNotFound, map[string]interface{}{
				"error": map[string]string{
					"message": fmt.Sprintf("Model %s is not in the NVIDIA Build catalog", modelID),
					"type":    "invalid_request_error",
					"code":    "MODEL_NOT_IN_BUILD_CATALOG",
				},
			})
			return
		}
		var data map[string]interface{}
		if includeProfiles {
			data = d.nimFullMetadata(modelID)
		} else {
			data = d.nimDescriptorMetadata(modelID)
		}
		_ = writeJSON(w, http.StatusOK, data)
		return
	}

	data := make([]map[string]interface{}, 0)
	for _, mid := range d.getBuildModelIDs() {
		var entry map[string]interface{}
		if includeProfiles {
			entry = d.nimFullMetadata(mid)
		} else {
			entry = d.nimDescriptorMetadata(mid)
		}
		data = append(data, entry)
	}

	accessFilter := d.requestedAccessFilter(r)
	if accessFilter != nil {
		data = d.filterAccessModels(data, *accessFilter)
	}

	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"object":          "list",
		"data":            data,
		"catalog_count":   len(d.getBuildModelIDs()),
		"visible_count":   len(data),
		"access_filter":   accessFilter,
		"source":          "nvidia_build_and_ngc_nim_metadata",
		"website_catalog": d.websiteCatalogStatus(),
		"sync":            d.nimMetadataRegistryStatus(),
	})
}

func (d *Deps) handleNIMMetadataModel(w *httpx.Writer, r *http.Request) {
	modelID := strings.TrimPrefix(r.URL.Path, "/v1/nim/metadata/")
	modelID = strings.ReplaceAll(modelID, "%2F", "/")
	modelID = strings.ReplaceAll(modelID, "%2f", "/")
	includeProfiles := strings.ToLower(r.URL.Query().Get("profiles")) == "true"
	if !d.isBuildContract(modelID) {
		_ = writeJSON(w, http.StatusNotFound, map[string]interface{}{
			"error": map[string]string{
				"message": fmt.Sprintf("Model %s is not in the NVIDIA Build catalog", modelID),
				"type":    "invalid_request_error",
				"code":    "MODEL_NOT_IN_BUILD_CATALOG",
			},
		})
		return
	}
	var data map[string]interface{}
	if includeProfiles {
		data = d.nimFullMetadata(modelID)
	} else {
		data = d.nimDescriptorMetadata(modelID)
	}
	_ = writeJSON(w, http.StatusOK, data)
}

// ---- Ollama-compatible ----

func (d *Deps) handleAPITags(w *httpx.Writer, r *http.Request) {
	catalog := d.buildCatalog()
	statusList := d.modelStatusView()
	enriched := make([]map[string]interface{}, len(catalog))
	for i, entry := range catalog {
		enriched[i] = d.enrichModelMetadata(entry["id"].(string), entry, statusList)
	}
	visible := d.filterAvailableModels(enriched, d.requestedModelVisibility(r))

	models := make([]map[string]interface{}, len(visible))
	for i, m := range visible {
		mid := m["id"].(string)
		family := mid
		if idx := strings.Index(mid, "/"); idx >= 0 {
			family = mid[:idx]
		}
		models[i] = map[string]interface{}{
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
		}
	}
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"models": models,
	})
}

func (d *Deps) handleProps(w *httpx.Writer, r *http.Request) {
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"system_prompt":               "",
		"default_generation_settings": map[string]interface{}{},
		"total_slots":                 1,
	})
}

func (d *Deps) handleV1Props(w *httpx.Writer, r *http.Request) {
	d.handleProps(w, r)
}

func (d *Deps) handleAPIShow(w *httpx.Writer, r *http.Request) {
	_ = writeJSON(w, http.StatusOK, map[string]interface{}{
		"license":    "",
		"modelfile":  "",
		"parameters": "",
		"template":   "",
		"details":    map[string]interface{}{},
	})
}

// ---- Metrics helpers (delegate to metrics.Recorder) ----

func (d *Deps) metricsSummary(window string) map[string]interface{} {
	if d.Metrics.SQL() != nil {
		sum, err := d.Metrics.SQL().Summary(window)
		if err != nil {
			return map[string]interface{}{}
		}
		return map[string]interface{}{
			"window":             sum.Window,
			"total_requests":     sum.TotalRequests,
			"prompt_tokens":      sum.PromptTokens,
			"completion_tokens":  sum.CompletionTokens,
			"cached_tokens":      sum.CachedTokens,
			"total_tokens":       sum.TotalTokens,
			"cache_hit_pct":      sum.CacheHitPct,
			"avg_latency_ms":     sum.AvgLatencyMs,
			"p95_latency_ms":     sum.P95LatencyMs,
			"p99_latency_ms":     sum.P99LatencyMs,
			"rate_limited_count": sum.RateLimitedCount,
			"total_retries":      sum.TotalRetries,
			"total_pacing_ms":    sum.TotalPacingMs,
			"paced_requests":     sum.PacedRequests,
			"streaming_count":    sum.StreamingCount,
			"avg_ttft_ms":        sum.AvgTtftMs,
			"req_per_min":        sum.ReqPerMin,
			"req_per_5min":       sum.ReqPer5Min,
			"req_per_hour":       sum.ReqPerHour,
			"req_per_day":        sum.ReqPerDay,
			"errors":             sum.Errors,
			"error_rate":         sum.ErrorRate,
		}
	}
	// JSON store fallback
	sum, err := d.Metrics.JSON().Summary(window)
	if err != nil {
		sum = metrics.Summary{}
	}
	return map[string]interface{}{
		"window":             sum.Window,
		"total_requests":     sum.TotalRequests,
		"prompt_tokens":      sum.PromptTokens,
		"completion_tokens":  sum.CompletionTokens,
		"cached_tokens":      sum.CachedTokens,
		"total_tokens":       sum.TotalTokens,
		"cache_hit_pct":      sum.CacheHitPct,
		"avg_latency_ms":     sum.AvgLatencyMs,
		"p95_latency_ms":     sum.P95LatencyMs,
		"p99_latency_ms":     sum.P99LatencyMs,
		"rate_limited_count": sum.RateLimitedCount,
		"total_retries":      sum.TotalRetries,
		"total_pacing_ms":    sum.TotalPacingMs,
		"paced_requests":     sum.PacedRequests,
		"streaming_count":    sum.StreamingCount,
		"avg_ttft_ms":        sum.AvgTtftMs,
		"req_per_min":        sum.ReqPerMin,
		"req_per_5min":       sum.ReqPer5Min,
		"req_per_hour":       sum.ReqPerHour,
		"req_per_day":        sum.ReqPerDay,
		"errors":             sum.Errors,
		"error_rate":         sum.ErrorRate,
	}
}

func (d *Deps) metricsTotals() map[string]interface{} {
	if d.Metrics.SQL() != nil {
		tc := d.Metrics.SQL().TotalCounts()
		return map[string]interface{}{
			"all_time_requests":    tc.AllTimeRequests,
			"all_time_tokens":      tc.AllTimeTokens,
			"all_time_rl_requests": tc.AllTimeRLRequests,
			"all_time_rl_events":   tc.AllTimeRLEvents,
		}
	}
	// JSON store Totals() returns Totals struct
	totals := d.Metrics.JSON().Totals()
	return map[string]interface{}{
		"all_time_requests":    totals.TotalRequests,
		"all_time_tokens":      totals.TotalTokens,
		"all_time_rl_requests": 0,
		"all_time_rl_events":   0,
	}
}

func (d *Deps) metricsPerModel(window string) []map[string]interface{} {
	if d.Metrics.SQL() != nil {
		rows, err := d.Metrics.SQL().PerModel(window)
		if err != nil {
			return nil
		}
		result := make([]map[string]interface{}, len(rows))
		for i, row := range rows {
			result[i] = map[string]interface{}{
				"model":               row.Model,
				"requests":            row.Requests,
				"total_tokens":        row.TotalTokens,
				"prompt_tokens":       row.PromptTokens,
				"completion_tokens":   row.CompletionTokens,
				"cached_tokens":       row.CachedTokens,
				"avg_latency_ms":      row.AvgLatencyMs,
				"max_latency_ms":      row.MaxLatencyMs,
				"rate_limited":        row.RateLimited,
				"total_retries":       row.TotalRetries,
				"success_count":       row.SuccessCount,
				"error_count":         row.ErrorCount,
				"streaming_count":     row.StreamingCount,
				"keys_used":           row.KeysUsed,
				"last_ts":             row.LastTs,
				"first_ts":            row.FirstTs,
				"avg_ttft_ms":         row.AvgTtftMs,
				"non_streaming_count": row.NonStreamingCount,
				"success_rate":        row.SuccessRate,
				"avg_total_tokens":    row.AvgTotalTokens,
				"avg_output_tokens":   row.AvgOutputTokens,
				"cache_hit_pct":       row.CacheHitPct,
			}
		}
		return result
	}
	// JSON store PerModelSummary() returns []ModelSummary
	summaries := d.Metrics.JSON().PerModelSummary()
	result := make([]map[string]interface{}, len(summaries))
	for i, s := range summaries {
		result[i] = map[string]interface{}{
			"model":             s.Model,
			"requests":          s.Requests,
			"error_count":       s.ErrorCount,
			"success_count":     s.SuccessCount,
			"success_rate":      s.SuccessRate,
			"prompt_tokens":     s.PromptTokens,
			"completion_tokens": s.CompletionTokens,
			"total_tokens":      s.TotalTokens,
			"avg_latency_ms":    s.AvgLatencyMs,
			"max_latency_ms":    s.MaxLatencyMs,
			"last_latency_ms":   s.LastLatencyMs,
			"first_ts":          s.FirstTs,
			"last_ts":           s.LastTs,
			"last_status":       s.LastStatus,
		}
	}
	return result
}

func (d *Deps) metricsModelTimeseries(model string, hours int) []map[string]interface{} {
	if d.Metrics.SQL() != nil {
		rows, err := d.Metrics.SQL().ModelTimeseries(model, hours)
		if err != nil {
			return nil
		}
		result := make([]map[string]interface{}, len(rows))
		for i, row := range rows {
			result[i] = map[string]interface{}{
				"hour_ago":     row.HourAgo,
				"requests":     row.Requests,
				"total_tokens": row.TotalTokens,
				"rate_limited": row.RateLimited,
			}
		}
		return result
	}
	// JSON store doesn't have model timeseries, return empty
	return []map[string]interface{}{}
}

func (d *Deps) metricsPerKey(window string) []keypool.NvidiaKeyStats {
	if d.Metrics.SQL() != nil {
		rows, err := d.Metrics.SQL().PerKey(window)
		if err != nil {
			return nil
		}
		result := make([]keypool.NvidiaKeyStats, len(rows))
		for i, row := range rows {
			result[i] = keypool.NvidiaKeyStats{
				Label:                row.KeyLabel,
				CurrentRPM:           0,
				InFlight:             0,
				EffectiveLoad:        0,
				ConfiguredSoft:       0,
				ConfiguredHard:       0,
				EffectiveSoft:        0,
				EffectiveHard:        0,
				UtilizationPct:       keypool.Num{V: 0, IsInt: true},
				HardBlocked:          false,
				HardBlockedRemaining: keypool.Num{V: 0, IsInt: true},
				ModelBlocks:          map[string]keypool.Num{},
				TotalRequests:        int(row.Requests),
				Total429s:            int(row.RateLimitedCount),
				TotalKey429s:         0,
				TotalModel429s:       0,
				TotalRotations:       0,
			}
		}
		return result
	}
	// JSON store PerKeySummary() returns []KeySummary
	summaries := d.Metrics.JSON().PerKeySummary()
	result := make([]keypool.NvidiaKeyStats, len(summaries))
	for i, s := range summaries {
		result[i] = keypool.NvidiaKeyStats{
			Label:                s.KeyLabel,
			CurrentRPM:           0,
			InFlight:             0,
			EffectiveLoad:        0,
			ConfiguredSoft:       0,
			ConfiguredHard:       0,
			EffectiveSoft:        0,
			EffectiveHard:        0,
			UtilizationPct:       keypool.Num{V: 0, IsInt: true},
			HardBlocked:          false,
			HardBlockedRemaining: keypool.Num{V: 0, IsInt: true},
			ModelBlocks:          map[string]keypool.Num{},
			TotalRequests:        int(s.Requests),
			Total429s:            int(s.RateLimitedCount),
			TotalKey429s:         0,
			TotalModel429s:       0,
			TotalRotations:       0,
		}
	}
	return result
}

func (d *Deps) metricsRecentRequests(limit, offset int) []map[string]interface{} {
	if d.Metrics.SQL() != nil {
		rows := d.Metrics.SQL().RecentRequests(limit, offset)
		result := make([]map[string]interface{}, len(rows))
		for i, row := range rows {
			vals := make(map[string]interface{}, len(row.Cols))
			for j, col := range row.Cols {
				vals[col] = row.Vals[j]
			}
			result[i] = vals
		}
		return result
	}
	// JSON store RecentActivity() returns []ActivityRow
	rows := d.Metrics.JSON().RecentActivity(limit, offset)
	result := make([]map[string]interface{}, len(rows))
	for i, row := range rows {
		result[i] = map[string]interface{}{
			"ts":                row.Ts,
			"id":                row.ID,
			"model":             row.Model,
			"key_label":         row.KeyLabel,
			"status_code":       row.StatusCode,
			"prompt_tokens":     row.PromptTokens,
			"completion_tokens": row.CompletionTokens,
			"latency_ms":        row.LatencyMs,
			"streaming":         row.Streaming,
			"path":              row.Path,
		}
	}
	return result
}

func (d *Deps) metricsRateLimitEvents(limit int) []map[string]interface{} {
	if d.Metrics.SQL() != nil {
		rows := d.Metrics.SQL().RateLimitEvents(limit)
		result := make([]map[string]interface{}, len(rows))
		for i, row := range rows {
			vals := make(map[string]interface{}, len(row.Cols))
			for j, col := range row.Cols {
				vals[col] = row.Vals[j]
			}
			result[i] = vals
		}
		return result
	}
	// JSON store doesn't have rate limit events, return empty
	return []map[string]interface{}{}
}

func (d *Deps) metricsRateLimitSummary(window string) map[string]interface{} {
	if d.Metrics.SQL() != nil {
		summary := d.Metrics.SQL().RateLimitSummary(window)
		return map[string]interface{}{
			"key_events":   summary.KeyEvents,
			"model_events": summary.ModelEvents,
			"total":        summary.Total,
		}
	}
	// JSON store doesn't have rate limit summary, return empty
	return map[string]interface{}{
		"key_events":   0,
		"model_events": 0,
		"total":        0,
	}
}

func (d *Deps) metricsModelStatus() map[string]map[string]interface{} {
	if d.Metrics.SQL() != nil {
		rows := d.Metrics.SQL().ModelStatus()
		result := make(map[string]map[string]interface{})
		for _, row := range rows {
			st := make(map[string]interface{})
			if row.OK != nil {
				st["ok"] = *row.OK == 1
			}
			if row.LastStatus != nil {
				st["last_status"] = *row.LastStatus
			}
			if row.Reason != nil {
				st["reason"] = *row.Reason
			}
			if row.Endpoint != nil {
				st["endpoint"] = *row.Endpoint
			}
			if row.CheckedAt != nil {
				st["checked_at"] = *row.CheckedAt
			}
			result[row.Model] = st
		}
		return result
	}
	// JSON store doesn't have model status, return empty
	return map[string]map[string]interface{}{}
}

func (d *Deps) metricsHourlyChart(hours int) []map[string]interface{} {
	if d.Metrics.SQL() != nil {
		rows, err := d.Metrics.SQL().HourlyChart(hours)
		if err != nil {
			return nil
		}
		result := make([]map[string]interface{}, len(rows))
		for i, row := range rows {
			result[i] = map[string]interface{}{
				"requests":     row.Requests,
				"total_tokens": row.TotalTokens,
				"rate_limited": row.RateLimited,
				"hour_ago":     row.HourAgo,
			}
		}
		return result
	}
	// JSON store HourlyChart() returns []HourlyPoint
	rows := d.Metrics.JSON().HourlyChart(hours)
	result := make([]map[string]interface{}, len(rows))
	for i, row := range rows {
		result[i] = map[string]interface{}{
			"ts":           row.Ts,
			"hour_ago":     row.HourAgo,
			"requests":     row.Requests,
			"tokens":       row.Tokens,
			"total_tokens": row.TotalTokens,
			"rate_limited": row.RateLimited,
			"errors":       row.Errors,
		}
	}
	return result
}

func (d *Deps) metricsDailyChart(days int) []map[string]interface{} {
	if d.Metrics.SQL() != nil {
		rows, err := d.Metrics.SQL().DailyChart(days)
		if err != nil {
			return nil
		}
		result := make([]map[string]interface{}, len(rows))
		for i, row := range rows {
			result[i] = map[string]interface{}{
				"requests":     row.Requests,
				"total_tokens": row.TotalTokens,
				"rate_limited": row.RateLimited,
				"day_ago":      row.DayAgo,
			}
		}
		return result
	}
	// JSON store doesn't have daily chart, return empty
	return []map[string]interface{}{}
}

func (d *Deps) metricsResetAll() map[string]int {
	if d.Metrics.SQL() != nil {
		// SQLStore doesn't have ResetAll method, return empty
		return map[string]int{"requests_removed": 0, "rate_limit_events_removed": 0}
	}
	// JSON store doesn't have ResetAll, return empty
	return map[string]int{}
}

// ---- Model catalog and capability helpers ----

func (d *Deps) buildCatalog() []map[string]interface{} {
	// Get cached model IDs from pool
	cached := d.Pool.ModelsCached()
	return d.ModelLocal.BuildCatalog(cached)
}

func (d *Deps) describe(modelID string) map[string]interface{} {
	return d.ModelLocal.Describe(modelID)
}

func (d *Deps) classify(modelID string) map[string]interface{} {
	return d.ModelLocal.Classify(modelID)
}

func (d *Deps) getCapabilityParams(capType string) map[string]interface{} {
	return d.ModelLocal.GetCapabilityParams(capType)
}

func (d *Deps) allCapabilityParams() map[string]interface{} {
	return d.ModelLocal.AllCapabilityParams()
}

func (d *Deps) isCachedModel(modelID string) bool {
	cached := d.Pool.ModelsCached()
	for _, m := range cached {
		if m == modelID {
			return true
		}
	}
	return false
}

func (d *Deps) isCuratedGenAI(modelID string) bool {
	curated := []string{
		"nvidia/ai-synthetic-video-detector",
		"black-forest-labs/flux.1-dev",
		"black-forest-labs/flux.1-schnell",
		"black-forest-labs/flux.1-kontext-dev",
		"black-forest-labs/flux.1-canny-dev",
		"black-forest-labs/flux.1-depth-dev",
		"black-forest-labs/flux-3-image-klein",
		"black-forest-labs/flux.2-klein",
		"stabilityai/stable-diffusion-3.5-large",
		"qwen/qwen-image",
		"qwen/qwen-image-edit",
		"playgroundai/playground-v2.5-1024px-aesthetic",
		"consistory/consistory",
		"kandinsky-community/kandinsky-3",
		"nvidia/fugatto",
	}
	for _, m := range curated {
		if m == modelID {
			return true
		}
	}
	return false
}

func (d *Deps) isBuildContract(modelID string) bool {
	return d.ModelLocal.IsBuildContract(modelID)
}

func (d *Deps) getBuildModelIDs() []string {
	return d.ModelLocal.GetBuildModelIDs()
}

func (d *Deps) enrichModelMetadata(modelID string, desc map[string]interface{}, statusList map[string]map[string]interface{}) map[string]interface{} {
	// Merge status into descriptor
	if st, ok := statusList[modelID]; ok {
		for k, v := range st {
			desc[k] = v
		}
	}
	// Add availability_state if not present
	if _, ok := desc["availability_state"]; !ok {
		desc["availability_state"] = "unknown"
	}
	return desc
}

func (d *Deps) modelStatusView() map[string]map[string]interface{} {
	// Python's _model_status_view merges metrics model_status with pool summary learned_model_limits
	metricsStatus := d.metricsModelStatus()
	poolSummary := d.Pool.Summary()

	// Merge: start with metrics status, then add/override with pool learned_model_limits
	status := make(map[string]map[string]interface{}, len(metricsStatus))
	for mid, st := range metricsStatus {
		status[mid] = make(map[string]interface{}, len(st)+1)
		for k, v := range st {
			status[mid][k] = v
		}
		// Add learned_model_limit from pool summary if available
		if limit, ok := poolSummary.LearnedModelLimit[mid]; ok {
			status[mid]["learned_model_limit"] = limit
		}
	}
	// Add any models in pool summary that aren't in metrics status
	for mid, limit := range poolSummary.LearnedModelLimit {
		if _, exists := status[mid]; !exists {
			status[mid] = map[string]interface{}{
				"learned_model_limit": limit,
				"ok":                  true,
			}
		}
	}
	return status
}

func (d *Deps) filterAvailableModels(models []map[string]interface{}, visibility string) []map[string]interface{} {
	if visibility == "all" || visibility == "catalog" {
		return models
	}
	filtered := make([]map[string]interface{}, 0)
	for _, m := range models {
		if state, ok := m["availability_state"].(string); ok && state == "available" {
			if avail, ok := m["available"].(bool); !ok || avail {
				filtered = append(filtered, m)
			}
		}
	}
	return filtered
}

func (d *Deps) requestedModelVisibility(r *http.Request) string {
	vis := r.URL.Query().Get("availability")
	if vis == "" {
		vis = "catalog"
	}
	return vis
}

func (d *Deps) requestedAccessFilter(r *http.Request) *string {
	filter := r.URL.Query().Get("access")
	if filter == "" {
		return nil
	}
	return &filter
}

func (d *Deps) filterAccessModels(models []map[string]interface{}, filter string) []map[string]interface{} {
	// NVIDIA Build-style access filters
	filtered := make([]map[string]interface{}, 0)
	for _, m := range models {
		badges := m["badges"]
		var badgeList []string
		if b, ok := badges.([]interface{}); ok {
			for _, badge := range b {
				if s, ok := badge.(string); ok {
					badgeList = append(badgeList, s)
				}
			}
		}
		match := false
		switch filter {
		case "free_endpoint":
			for _, b := range badgeList {
				if b == "Free Endpoint" {
					match = true
					break
				}
			}
		case "partner_endpoint":
			for _, b := range badgeList {
				if b == "Partner Endpoint" {
					match = true
					break
				}
			}
		case "download_available":
			for _, b := range badgeList {
				if b == "Download Available" {
					match = true
					break
				}
			}
		}
		if match {
			filtered = append(filtered, m)
		}
	}
	return filtered
}

func (d *Deps) getDynamicAliasTarget() string {
	// Check for dynamic alias target
	if target := d.Env("NVIDIA_DYNAMIC_ALIAS_TARGET"); target != "" {
		return target
	}
	return ""
}

func (d *Deps) summarizeCatalog(models []map[string]interface{}) map[string]interface{} {
	byType := make(map[string]int)
	for _, m := range models {
		if t, ok := m["type"].(string); ok {
			byType[t]++
		}
	}
	return map[string]interface{}{
		"total":   len(models),
		"by_type": byType,
	}
}

func (d *Deps) websiteCatalogStatus() map[string]interface{} {
	return map[string]interface{}{
		"enabled": false,
		"source":  "https://build.nvidia.com/models",
		"entries": 0,
	}
}

func (d *Deps) nimMetadataRegistryStatus() map[string]interface{} {
	return map[string]interface{}{
		"enabled": false,
		"source":  "ngc_nim_metadata_api",
		"entries": 0,
	}
}

func (d *Deps) nimFullMetadata(modelID string) map[string]interface{} {
	desc := d.describe(modelID)
	desc["profiles"] = map[string]interface{}{}
	return desc
}

func (d *Deps) nimDescriptorMetadata(modelID string) map[string]interface{} {
	return d.describe(modelID)
}

func (d *Deps) fastfailDeadModelReason(modelID string) string {
	// Python's _fastfail_dead_model_reason: check recent negative scopes from model_status with TTL
	// Negative scopes are rate-limit events with scope != 'key' (i.e., model-scoped) within TTL
	if d.ModelLocal != nil {
		negatives, err := d.ModelLocal.RecentNegativeScopes(modelID, 300)
		if err == nil && len(negatives) > 0 {
			return "fastfail"
		}
	}
	return ""
}

func (d *Deps) advertDeadModelReason(modelID string) string {
	// Python's _advert_dead_model_reason: check if model is known to be unavailable from model_status
	// Uses recent negative scopes from model_status with TTL (same as fastfail but broader)
	if d.ModelLocal != nil {
		negatives, err := d.ModelLocal.RecentNegativeScopes(modelID, 600)
		if err == nil && len(negatives) > 0 {
			return "advertised"
		}
	}
	// Fallback to metrics model_status ok=false
	status := d.metricsModelStatus()
	if st, ok := status[modelID]; ok {
		if okVal, _ := st["ok"].(bool); !okVal {
			return "advertised"
		}
	}
	return ""
}

// ---- Events hook ----

func (d *Deps) recordEvent(event map[string]interface{}) {
	if d.EventsHook != nil {
		d.EventsHook(event)
	}
	// Also write to events file if configured (via ring buffer worker)
	if d.EventsFile != "" && d.eventsStopCancel != nil {
		d.eventsMu.Lock()
		// Ring buffer: drop oldest if full (cap at 1000)
		if len(d.eventsBuf) >= 1000 {
			d.eventsBuf = d.eventsBuf[1:]
		}
		d.eventsBuf = append(d.eventsBuf, event)
		d.eventsMu.Unlock()
	}
}

// eventsWorker processes events from the ring buffer with file rotation (METRICS-010 fix, STREAMING-048 fix)
// Uses mutex-protected ring buffer with context cancellation and polling (archlint R7 fix)
func (d *Deps) eventsWorker() {
	defer d.eventsWorkerWG.Done()
	maxMB := 64 // default 64 MiB per METRICS-010 contract
	if v := d.Env("WRAPPER_EVENTS_MAX_MB"); v != "" {
		fmt.Sscanf(v, "%d", &maxMB)
	}
	maxBytes := int64(maxMB) * 1024 * 1024

	dir := filepath.Dir(d.EventsFile)
	os.MkdirAll(dir, 0755)

	var f *os.File
	var err error
	openFile := func() error {
		if f != nil {
			f.Close()
		}
		f, err = os.OpenFile(d.EventsFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		return err
	}
	if err := openFile(); err != nil {
		// Log error and continue - write errors are swallowed per contract
		if d.Logger != nil {
			d.Logger.Errorf("[wrapper-nvidia] eventsWorker openFile error: %v", err)
		}
		// Drain ring buffer on exit
		d.eventsMu.Lock()
		d.eventsBuf = nil
		d.eventsMu.Unlock()
		return
	}
	defer f.Close()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-d.eventsStopCtx.Done():
			return
		case <-ticker.C:
			// Check for events to write
			d.eventsMu.Lock()
			if len(d.eventsBuf) == 0 {
				d.eventsMu.Unlock()
				continue
			}
			// Take a snapshot of events to write
			events := d.eventsBuf
			d.eventsBuf = make([]map[string]interface{}, 0, 1000)
			d.eventsMu.Unlock()

			// Write events
			for _, event := range events {
				data, _ := json.Marshal(event)
				line := append(data, '\n')

				// Check file size and rotate if needed
				if info, err := f.Stat(); err == nil && info.Size()+int64(len(line)) > maxBytes {
					f.Close()
					rotated := d.EventsFile + ".1"
					os.Remove(rotated)
					if err := os.Rename(d.EventsFile, rotated); err != nil {
						if d.Logger != nil {
							d.Logger.Errorf("[wrapper-nvidia] eventsWorker rotation error: %v", err)
						}
						// Write errors are swallowed per contract - try to reopen
						if err := openFile(); err != nil {
							if d.Logger != nil {
								d.Logger.Errorf("[wrapper-nvidia] eventsWorker reopen after rotation error: %v", err)
							}
							continue
						}
					} else if err := openFile(); err != nil {
						if d.Logger != nil {
							d.Logger.Errorf("[wrapper-nvidia] eventsWorker reopen error: %v", err)
						}
						continue
					}
				}

				if _, err := f.Write(line); err != nil {
					if d.Logger != nil {
						d.Logger.Errorf("[wrapper-nvidia] eventsWorker write error: %v", err)
					}
					// Write errors are swallowed per contract - try to reopen
					if err := openFile(); err != nil {
						if d.Logger != nil {
							d.Logger.Errorf("[wrapper-nvidia] eventsWorker reopen after write error: %v", err)
						}
						continue
					}
				}
			}
		}
	}
}

// StopEventsWorker stops the events worker gracefully.
func (d *Deps) StopEventsWorker() {
	if d.eventsStopCancel != nil {
		d.eventsStopCancel()
		d.eventsWorkerWG.Wait()
	}
}

// ---- Background tasks ----

// StartBackgroundTasks starts the model catalog refresh, verify sweep, and heal_in_flight tasks.
func (d *Deps) StartBackgroundTasks(ctx context.Context) {
	// Model refresh
	go d.modelRefreshLoop(ctx)
	// Verify sweep
	go d.verifySweepLoop(ctx)
	// Heal in-flight (KEYPOOL-031: runs every 300s hard-coded)
	go d.healInFlightLoop(ctx)
}

func (d *Deps) modelRefreshLoop(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if d.CatalogRefresher != nil {
				if err := d.CatalogRefresher(); err != nil {
					d.Logger.Errorf("[wrapper-nvidia] Catalog refresh error: %v", err)
				}
			}
		}
	}
}

func (d *Deps) verifySweepLoop(ctx context.Context) {
	// Python VERIFY_INTERVAL=1800 (30min) - NVIDIA-044 fix
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if d.VerifySweeper != nil {
				if err := d.VerifySweeper(); err != nil {
					d.Logger.Errorf("[wrapper-nvidia] Verify sweep error: %v", err)
				}
			}
		}
	}
}

func (d *Deps) healInFlightLoop(ctx context.Context) {
	// KEYPOOL-031: hard-coded 300s interval
	ticker := time.NewTicker(300 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.Pool.HealInFlight()
		}
	}
}

// Version information (injected at build time)
var (
	BuildVersion    = "0.0.0"
	BuildGitCommit  = "unknown"
	BuildGitDirty   = false
	BuildSourceRoot = ""
)

// GetBuildIdentity returns the build identity.
func GetBuildIdentity() BuildIdentity {
	return BuildIdentity{
		Version:    BuildVersion,
		GitCommit:  BuildGitCommit,
		GitDirty:   BuildGitDirty,
		SourceRoot: BuildSourceRoot,
	}
}

// Runtime returns runtime information.
func Runtime() map[string]interface{} {
	return map[string]interface{}{
		"go_version":    runtime.Version(),
		"go_os":         runtime.GOOS,
		"go_arch":       runtime.GOARCH,
		"num_cpu":       runtime.NumCPU(),
		"num_goroutine": runtime.NumGoroutine(),
	}
}
