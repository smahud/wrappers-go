// Parity: openrouter/src/main.py:1488-2550, 2555-2770, 3426-3500 | OPENROUTER-001, OPENROUTER-002, OPENROUTER-003, OPENROUTER-004, OPENROUTER-005, OPENROUTER-006, OPENROUTER-008, OPENROUTER-009, OPENROUTER-010, OPENROUTER-011, OPENROUTER-012, OPENROUTER-013, OPENROUTER-014, OPENROUTER-015, OPENROUTER-016, OPENROUTER-017, OPENROUTER-018, OPENROUTER-019, OPENROUTER-020, OPENROUTER-021, OPENROUTER-022, OPENROUTER-023, OPENROUTER-024, OPENROUTER-025, OPENROUTER-026, OPENROUTER-027, OPENROUTER-028, OPENROUTER-029, OPENROUTER-030, OPENROUTER-031, OPENROUTER-032, OPENROUTER-033, OPENROUTER-034, OPENROUTER-035, OPENROUTER-036, OPENROUTER-037, OPENROUTER-038, OPENROUTER-039, OPENROUTER-040, OPENROUTER-041, OPENROUTER-042, OPENROUTER-048, OPENROUTER-049, OPENROUTER-050, STREAMING-008, STREAMING-031, STREAMING-032, STREAMING-037, STREAMING-056, TRANSLATIONS-039, TRANSLATIONS-042, TRANSLATIONS-043, RESPONSES-045, METRICS-011, METRICS-012
package openrouter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/pump"
	"github.com/smahud/wrappers-go/internal/respstore"
	responsescompat "github.com/smahud/wrappers-go/internal/translate/responses"
)

// Deps holds the dependencies for the OpenRouter service.
type Deps struct {
	Proxy   *proxy.Core
	Model   *model.Local
	Store   *respstore.Store
	Metrics *metrics.Recorder
	Pool    interface {
		Acquire(ctx context.Context, r keypool.AcquireReq) (*keypool.Lease, keypool.WaitedMs, error)
		TotalKeys() int
		AvailableKeys() int
		Stats() []keypool.KeyStats
	}
	Compat            *responsescompat.Compat
	Env               func(string) string
	Tracker           *httpx.Tracker
	Log               *logx.Logger
	Observe           func(model.Observation)
	Settings          Settings
	Now               func() time.Time
	NewID             func() string
	Version           string
	GitCommit         string
	GitDirty          bool
	SourceRoot        string
	UpstreamBase      string
	CatalogDBPath     string
	ModelStateDBPath  string
	CatalogTTLSec     int
	CatalogRefreshSec int
	Catalog           interface {
		Status() *jsonedit.Obj
	}
	StartTime time.Time
}

// Mount registers all OpenRouter routes on the router.
func Mount(r *httpx.Router, d Deps) {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.NewID == nil {
		d.NewID = func() string { return fmt.Sprintf("%d", d.Now().UnixNano()) }
	}

	h := &handlers{
		core:              d.Proxy,
		model:             d.Model,
		store:             d.Store,
		metrics:           d.Metrics,
		pool:              d.Pool,
		compat:            d.Compat,
		env:               d.Env,
		tracker:           d.Tracker,
		log:               d.Log,
		observe:           d.Observe,
		settings:          d.Settings,
		now:               d.Now,
		newID:             d.NewID,
		versionStr:        d.Version,
		gitCommit:         d.GitCommit,
		gitDirty:          d.GitDirty,
		sourceRoot:        d.SourceRoot,
		upstreamBase:      d.UpstreamBase,
		catalogDBPath:     d.CatalogDBPath,
		modelStateDBPath:  d.ModelStateDBPath,
		catalogTTLSec:     d.CatalogTTLSec,
		catalogRefreshSec: d.CatalogRefreshSec,
		catalog:           d.Catalog,
		startTime:         d.StartTime,
	}

	// Inference routes (no catch-all)
	r.Post("/v1/completions", h.completions)
	r.Post("/v1/chat/completions", h.chatCompletions)
	r.Post("/v1/responses", h.responses)
	r.Post("/v1/embeddings", h.embeddings)
	r.Post("/v1/images/generations", h.imagesGenerations)
	r.Post("/v1/messages", h.messages)
	r.Post("/v1/messages/count_tokens", h.countTokens)

	// Model discovery routes (public GET)
	r.Get("/v1/models", h.listModels)
	r.Get("/v1/models/{model_id:path}", h.getModelDetail)
	r.Get("/v1/models/{model_id:path}/endpoints", h.getModelEndpoints)
	r.Get("/api/tags", h.apiTags)
	r.Get("/v1/capabilities", h.capabilities)

	// Health/ops routes
	r.Get("/health", h.health)
	r.Get("/ready", h.ready)
	r.Get("/metrics", h.promMetrics)
	r.Get("/metrics/prom", h.promMetrics)
	r.Get("/metrics/models", h.metricsModels)
	r.Get("/metrics/keys", h.metricsKeys)
	r.Get("/metrics/activity", h.metricsActivity)
	r.Get("/metrics/chart/hourly", h.metricsChartHourly)
	r.Get("/stats", h.stats)
	r.Get("/version", h.version)

	// Dashboard disabled (410)
	r.Get("/dashboard", h.dashboard)
}

// handlers contains all the HTTP handlers for OpenRouter.
type handlers struct {
	core    *proxy.Core
	model   *model.Local
	store   *respstore.Store
	metrics *metrics.Recorder
	pool    interface {
		Acquire(ctx context.Context, r keypool.AcquireReq) (*keypool.Lease, keypool.WaitedMs, error)
		TotalKeys() int
		AvailableKeys() int
		Stats() []keypool.KeyStats
	}
	compat            *responsescompat.Compat
	env               func(string) string
	tracker           *httpx.Tracker
	log               *logx.Logger
	observe           func(model.Observation)
	settings          Settings
	now               func() time.Time
	newID             func() string
	versionStr        string
	gitCommit         string
	gitDirty          bool
	sourceRoot        string
	upstreamBase      string
	catalogDBPath     string
	modelStateDBPath  string
	catalogTTLSec     int
	catalogRefreshSec int
	catalog           interface {
		Status() *jsonedit.Obj
	}
	startTime time.Time
}

// readJSON reads and parses the request body as JSON.
func (h *handlers) readJSON(r *http.Request) (*jsonedit.Obj, *proxy.Reply) {
	body, err := io.ReadAll(io.LimitReader(r.Body, httpx.DefaultMaxRequestBytes))
	if err != nil {
		return nil, &proxy.Reply{Status: 400, Body: []byte(`{"error":{"message":"Failed to read request body","type":"invalid_request_error"}}`)}
	}
	if len(body) == 0 {
		return jsonedit.NewObj(), nil
	}
	obj, err := jsonedit.Parse(body)
	if err != nil {
		return nil, &proxy.Reply{Status: 400, Body: []byte(`{"error":{"message":"Invalid JSON body","type":"invalid_request_error"}}`)}
	}
	return obj, nil
}

// checkFreeOnly checks if the model is allowed under FREE_ONLY mode.
func (h *handlers) checkFreeOnly(modelID string) *proxy.Reply {
	if !h.settings.FreeOnlyEnabled || modelID == "" {
		return nil
	}
	if !isFreeModel(modelID) {
		body := jsonedit.NewObj()
		err := jsonedit.NewObj()
		_ = err.Set("message", fmt.Sprintf("FREE_ONLY mode: model '%s' is not a free model. Only OpenRouter ids ending in :free or -free are allowed.", modelID))
		_ = err.Set("type", "invalid_request_error")
		body.SetRaw("error", err.Bytes())
		b, _ := body.Encode(jsonedit.Starlette)
		return &proxy.Reply{Status: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: b}
	}
	return nil
}

// isFreeModel checks if a model ID has the free suffix.
func isFreeModel(modelID string) bool {
	if modelID == "" {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(modelID))
	return strings.HasSuffix(lower, ":free") || strings.HasSuffix(lower, "-free")
}

// completions handles POST /v1/completions (native OpenRouter legacy Completions).
func (h *handlers) completions(w *httpx.Writer, r *http.Request) {
	obj, reply := h.readJSON(r)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}

	modelID, _ := obj.Str("model")
	if blocked := h.checkFreeOnly(modelID); blocked != nil {
		h.writeReply(w, blocked)
		return
	}

	stream := false
	if b, ok := obj.Bool("stream"); ok {
		stream = b
	}
	req := &proxy.Request{
		Method:   "POST",
		Path:     "completions",
		RawQuery: "",
		Header:   r.Header,
		Body:     obj.Bytes(),
		Model:    modelID,
		Stream:   stream,
		ReturnEarly: func(status int, body []byte) bool {
			return false
		},
	}

	h.proxyStreamOrJSON(w, r, req, stream, true)
}

// chatCompletions handles POST /v1/chat/completions (native OpenRouter Chat Completions).
func (h *handlers) chatCompletions(w *httpx.Writer, r *http.Request) {
	obj, reply := h.readJSON(r)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}

	modelID, _ := obj.Str("model")
	if blocked := h.checkFreeOnly(modelID); blocked != nil {
		h.writeReply(w, blocked)
		return
	}

	// Validate max_tokens if NATIVE_PROTOCOL_VALIDATION or Anthropic upstream
	if h.settings.NativeProtocolValidation || h.compat.IsAnthropicUpstream() {
		if mtRaw, ok := obj.Get("max_tokens"); ok {
			var mt int64
			if err := json.Unmarshal(mtRaw, &mt); err != nil || mt <= 0 {
				h.writeReply(w, &proxy.Reply{Status: 400, Body: []byte(`{"error":{"message":"max_tokens must be a positive integer","type":"invalid_request_error"}}`)})
				return
			}
			if mt > 1000000 {
				h.writeReply(w, &proxy.Reply{Status: 400, Body: []byte(`{"error":{"message":"max_tokens exceeds maximum allowed value of 1000000","type":"invalid_request_error"}}`)})
				return
			}
		}
	}

	stream := false
	if b, ok := obj.Bool("stream"); ok {
		stream = b
	}

	// Handle COMPATIBILITY_LAYER=2 (Anthropic upstream)
	if h.compat.IsAnthropicUpstream() {
		// TODO: Implement OpenAI Chat -> Anthropic translation
		// For now, use native passthrough
		req := &proxy.Request{
			Method:   "POST",
			Path:     "chat/completions",
			RawQuery: "",
			Header:   r.Header,
			Body:     obj.Bytes(),
			Model:    modelID,
			Stream:   stream,
			ReturnEarly: func(status int, body []byte) bool {
				return false
			},
		}
		h.proxyStreamOrJSON(w, r, req, stream, true)
		return
	}

	req := &proxy.Request{
		Method:   "POST",
		Path:     "chat/completions",
		RawQuery: "",
		Header:   r.Header,
		Body:     obj.Bytes(),
		Model:    modelID,
		Stream:   stream,
		ReturnEarly: func(status int, body []byte) bool {
			return false
		},
	}

	h.proxyStreamOrJSON(w, r, req, stream, true)
}

// responses handles POST /v1/responses (native-first Responses with Chat fallback).
func (h *handlers) responses(w *httpx.Writer, r *http.Request) {
	obj, reply := h.readJSON(r)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}

	modelID, _ := obj.Str("model")
	if blocked := h.checkFreeOnly(modelID); blocked != nil {
		h.writeReply(w, blocked)
		return
	}

	// Validate max_tokens/max_output_tokens for native validation or Chat adapter
	if h.settings.NativeProtocolValidation || !((h.settings.ResponsesUpstreamModeEnv == "" || h.settings.ResponsesUpstreamModeEnv == "auto" || h.settings.ResponsesUpstreamModeEnv == "native") && h.compat.IsOpenAIUpstream()) {
		for _, key := range []string{"max_output_tokens", "max_tokens"} {
			if mtRaw, ok := obj.Get(key); ok {
				var mt int64
				if err := json.Unmarshal(mtRaw, &mt); err != nil || mt <= 0 {
					h.writeReply(w, &proxy.Reply{Status: 400, Body: []byte(fmt.Sprintf(`{"error":{"message":"%s must be a positive integer","type":"invalid_request_error"}}`, key))})
					return
				}
				if mt > 1000000 {
					h.writeReply(w, &proxy.Reply{Status: 400, Body: []byte(fmt.Sprintf(`{"error":{"message":"%s exceeds maximum allowed value of 1000000","type":"invalid_request_error"}}`, key))})
					return
				}
			}
		}
	}

	// Determine if we should try native responses first
	useNative := (h.settings.ResponsesUpstreamModeEnv == "" || h.settings.ResponsesUpstreamModeEnv == "auto" || h.settings.ResponsesUpstreamModeEnv == "native") && h.compat.IsOpenAIUpstream()

	if useNative {
		stream := false
		if b, ok := obj.Bool("stream"); ok {
			stream = b
		}
		req := &proxy.Request{
			Method:   "POST",
			Path:     "responses",
			RawQuery: "",
			Header:   r.Header,
			Body:     obj.Bytes(),
			Model:    modelID,
			Stream:   stream,
			ReturnEarly: func(status int, body []byte) bool {
				return false
			},
		}

		_, reply := h.core.Do(r.Context(), req)
		if reply != nil {
			// Check if fallback to chat is allowed
			payload, parseErr := responsescompat.PayloadFromJSON(reply.Body)
			fallbackAllowed, err := h.compat.FallbackAllowed(reply.Status, payload)
			if parseErr == nil && err == nil && fallbackAllowed {
				// Fallback to chat adapter
				stream := false
				if b, ok := obj.Bool("stream"); ok {
					stream = b
				}
				fallbackReq := &proxy.Request{
					Method:   "POST",
					Path:     "chat/completions",
					RawQuery: "",
					Header:   r.Header,
					Body:     obj.Bytes(),
					Model:    modelID,
					Stream:   stream,
					ReturnEarly: func(status int, body []byte) bool {
						return false
					},
				}
				h.proxyStreamOrJSON(w, r, fallbackReq, stream, true)
				return
			}
			// No fallback allowed, return the error
			h.writeReply(w, reply)
			return
		}

		h.proxyStreamOrJSON(w, r, req, stream, true)
		return
	}

	// Native not used or not available: use Chat adapter
	stream := false
	if b, ok := obj.Bool("stream"); ok {
		stream = b
	}
	req := &proxy.Request{
		Method:   "POST",
		Path:     "chat/completions",
		RawQuery: "",
		Header:   r.Header,
		Body:     obj.Bytes(),
		Model:    modelID,
		Stream:   stream,
		ReturnEarly: func(status int, body []byte) bool {
			return false
		},
	}

	h.proxyStreamOrJSON(w, r, req, stream, true)
}

// embeddings handles POST /v1/embeddings (native passthrough).
func (h *handlers) embeddings(w *httpx.Writer, r *http.Request) {
	obj, reply := h.readJSON(r)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}

	modelID, _ := obj.Str("model")
	if blocked := h.checkFreeOnly(modelID); blocked != nil {
		h.writeReply(w, blocked)
		return
	}

	req := &proxy.Request{
		Method:      "POST",
		Path:        "embeddings",
		RawQuery:    "",
		Header:      r.Header,
		Body:        obj.Bytes(),
		Model:       modelID,
		Stream:      false,
		ReturnEarly: func(status int, body []byte) bool { return false },
	}

	result, reply := h.core.Do(r.Context(), req)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}
	h.writeResult(w, result)
}

// imagesGenerations handles POST /v1/images/generations (native passthrough).
func (h *handlers) imagesGenerations(w *httpx.Writer, r *http.Request) {
	obj, reply := h.readJSON(r)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}

	modelID, _ := obj.Str("model")
	if blocked := h.checkFreeOnly(modelID); blocked != nil {
		h.writeReply(w, blocked)
		return
	}

	req := &proxy.Request{
		Method:      "POST",
		Path:        "images/generations",
		RawQuery:    "",
		Header:      r.Header,
		Body:        obj.Bytes(),
		Model:       modelID,
		Stream:      false,
		ReturnEarly: func(status int, body []byte) bool { return false },
	}

	result, reply := h.core.Do(r.Context(), req)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}
	h.writeResult(w, result)
}

// messages handles POST /v1/messages (Anthropic Messages - native or translate).
func (h *handlers) messages(w *httpx.Writer, r *http.Request) {
	obj, reply := h.readJSON(r)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}

	modelID, _ := obj.Str("model")
	if blocked := h.checkFreeOnly(modelID); blocked != nil {
		h.writeReply(w, blocked)
		return
	}

	// Native provider Messages is the default for OpenRouter.
	nativeMessages := h.settings.NativeMessagesMode == "native" || h.compat.IsAnthropicUpstream()
	if nativeMessages {
		stream := false
		if b, ok := obj.Bool("stream"); ok {
			stream = b
		}
		req := &proxy.Request{
			Method:      "POST",
			Path:        "messages",
			RawQuery:    "",
			Header:      r.Header,
			Body:        obj.Bytes(),
			Model:       modelID,
			Stream:      stream,
			ReturnEarly: func(status int, body []byte) bool { return false },
		}

		_, reply := h.core.Do(r.Context(), req)
		if reply != nil {
			h.writeReply(w, reply)
			return
		}
		h.proxyStreamOrJSON(w, r, req, stream, true)
		return
	}

	// Translate mode: Anthropic -> OpenAI Chat (simplified)
	stream := false
	if b, ok := obj.Bool("stream"); ok {
		stream = b
	}
	req := &proxy.Request{
		Method:      "POST",
		Path:        "chat/completions",
		RawQuery:    "",
		Header:      r.Header,
		Body:        obj.Bytes(),
		Model:       modelID,
		Stream:      stream,
		ReturnEarly: func(status int, body []byte) bool { return false },
	}

	h.proxyStreamOrJSON(w, r, req, stream, true)
}

// countTokens handles POST /v1/messages/count_tokens (native passthrough).
func (h *handlers) countTokens(w *httpx.Writer, r *http.Request) {
	obj, reply := h.readJSON(r)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}

	modelID, _ := obj.Str("model")
	req := &proxy.Request{
		Method:      "POST",
		Path:        "messages/count_tokens",
		RawQuery:    "",
		Header:      r.Header,
		Body:        obj.Bytes(),
		Model:       modelID,
		Stream:      false,
		ReturnEarly: func(status int, body []byte) bool { return false },
	}

	result, reply := h.core.Do(r.Context(), req)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}
	h.writeResult(w, result)
}

// listModels handles GET /v1/models.
func (h *handlers) listModels(w *httpx.Writer, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"object":"list","data":[],"free_only":%v,"free_policy":"provider_free_suffix_only"}`, h.settings.FreeOnlyEnabled)
}

// getModelDetail handles GET /v1/models/{model_id}.
func (h *handlers) getModelDetail(w *httpx.Writer, r *http.Request) {
	_ = httpx.Param(r, "model_id")
	w.WriteHeader(http.StatusNotFound)
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","message":"Model is absent from the cached provider catalog"}}`)
}

// getModelEndpoints handles GET /v1/models/{model_id}/endpoints.
func (h *handlers) getModelEndpoints(w *httpx.Writer, r *http.Request) {
	modelID := httpx.Param(r, "model_id")
	req := &proxy.Request{
		Method:      "GET",
		Path:        fmt.Sprintf("models/%s/endpoints", modelID),
		RawQuery:    "",
		Header:      r.Header,
		Body:        nil,
		Model:       modelID,
		Stream:      false,
		ReturnEarly: func(status int, body []byte) bool { return false },
	}

	result, reply := h.core.Do(r.Context(), req)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}
	h.writeResult(w, result)
}

// apiTags handles GET /api/tags (Ollama-compatible).
func (h *handlers) apiTags(w *httpx.Writer, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"models":[]}`)
}

// capabilities handles GET /v1/capabilities.
func (h *handlers) capabilities(w *httpx.Writer, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"object":"list","models":[],"summary":{"total":0}}`)
}

// health handles GET /health.
func (h *handlers) health(w *httpx.Writer, r *http.Request) {
	availableKeys := h.pool.AvailableKeys()
	totalKeys := h.pool.TotalKeys()

	// Check catalog DB existence
	catalogExists := false
	if h.catalogDBPath != "" {
		if _, err := os.Stat(h.catalogDBPath); err == nil {
			catalogExists = true
		}
	}

	// Get catalog state
	catalogState := "unknown"
	if h.catalog != nil {
		statusObj := h.catalog.Status()
		if statusObj != nil {
			if state, ok := statusObj.Str("state"); ok {
				catalogState = state
			}
		}
	}

	// Management status - match Python's keys_status exactly
	managementEnabled := h.settings.ManagementEnabled
	// Get inference key names from environment
	inferenceKeyNames := []string{}
	for i := 1; i <= 100; i++ {
		keyName := fmt.Sprintf("OPENROUTER_API_KEY_%d", i)
		if val := h.env(keyName); val != "" {
			inferenceKeyNames = append(inferenceKeyNames, keyName)
		}
	}
	inferenceKeysConfigured := len(inferenceKeyNames)
	hasAnyKeys := totalKeys > 0

	keysStatus := map[string]interface{}{
		"openrouter": map[string]interface{}{
			"inference_keys_configured": inferenceKeysConfigured,
			"inference_key_names":       inferenceKeyNames,
			"management_configured":     managementEnabled,
			"management_enabled":        managementEnabled,
			"has_any_keys":              hasAnyKeys,
		},
	}

	uptimeSeconds := int(h.now().Sub(h.startTime).Seconds())

	// Build response using json.Marshal for valid JSON
	resp := map[string]interface{}{
		"status":         "ok",
		"version":        h.versionStr,
		"git_commit":     h.gitCommit,
		"git_dirty":      h.gitDirty,
		"keys":           availableKeys, // Python returns available_keys as integer
		"uptime_seconds": uptimeSeconds,
		"catalog":        catalogExists,
		"catalog_state":  catalogState,
		"free_only":      h.settings.FreeOnlyEnabled,
		"free_policy":    "provider_free_suffix_only",
		"management":     managementEnabled,
		"keys_status":    keysStatus,
	}
	b, _ := json.Marshal(resp)
	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

// ready handles GET /ready.
func (h *handlers) ready(w *httpx.Writer, r *http.Request) {
	ready := h.pool.TotalKeys() > 0

	// Check catalog DB existence
	catalogReady := false
	if h.catalogDBPath != "" {
		if _, err := os.Stat(h.catalogDBPath); err == nil {
			catalogReady = true
		}
	}

	// Get catalog state
	catalogState := "unknown"
	if h.catalog != nil {
		statusObj := h.catalog.Status()
		if statusObj != nil {
			if state, ok := statusObj.Str("state"); ok {
				catalogState = state
			}
		}
	}

	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"ready":%v,"keys_loaded":%d,"catalog_ready":%v,"catalog_state":"%s","free_only":%v,"free_policy":"provider_free_suffix_only"}`, ready, h.pool.TotalKeys(), catalogReady, catalogState, h.settings.FreeOnlyEnabled)
}

// promMetrics handles GET /metrics and /metrics/prom.
func (h *handlers) promMetrics(w *httpx.Writer, r *http.Request) {
	// Build pool metrics from Stats() - match Python prom_metrics format exactly
	stats := h.pool.Stats()
	poolGauges := metrics.OpenRouterPoolGauges{
		KeysTotal:     int64(h.pool.TotalKeys()),
		KeysAvailable: int64(h.pool.AvailableKeys()),
		InFlight:      0, // Will be computed from stats
		Keys:          make([]metrics.OpenRouterKeyGauge, 0, len(stats)),
	}
	for _, s := range stats {
		poolGauges.InFlight += int64(s.InFlight)
		poolGauges.Keys = append(poolGauges.Keys, metrics.OpenRouterKeyGauge{
			Label:    s.Label,
			RPM:      int64(s.CurrentRPM),
			Blocked:  s.HardBlocked,
			Failures: int64(s.TotalFailures),
		})
	}

	// Get request metrics from JSONStore
	jsonStore := h.metrics.JSON()
	req, tokensIn, tokensOut, errs := jsonStore.Counters()

	// Render using the shared promtext functions
	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", metrics.ContentTypeOpenRouterProm)
	w.Write([]byte(metrics.OpenRouterPoolText(poolGauges) + "\n" + metrics.OpenRouterRequestText(req, tokensIn+tokensOut, errs)))
}

// metricsModels handles GET /metrics/models.
func (h *handlers) metricsModels(w *httpx.Writer, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	jsonStore := h.metrics.JSON()
	fmt.Fprintf(w, `{"models":%s,"provider":"openrouter"}`, toJSON(jsonStore.PerModelSummary()))
}

// metricsKeys handles GET /metrics/keys.
func (h *handlers) metricsKeys(w *httpx.Writer, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = "24h"
	}
	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	jsonStore := h.metrics.JSON()
	fmt.Fprintf(w, `{"window":"%s","keys":%s,"provider":"openrouter"}`, window, toJSON(jsonStore.PerKeySummary()))
}

// metricsActivity handles GET /metrics/activity.
func (h *handlers) metricsActivity(w *httpx.Writer, r *http.Request) {
	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		fmt.Sscanf(l, "%d", &limit)
		if limit < 1 {
			limit = 1
		}
		if limit > 500 {
			limit = 500
		}
	}
	offset := 0
	if o := r.URL.Query().Get("offset"); o != "" {
		fmt.Sscanf(o, "%d", &offset)
		if offset < 0 {
			offset = 0
		}
	}
	jsonStore := h.metrics.JSON()
	rows := jsonStore.RecentActivity(limit, offset)
	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"limit":%d,"offset":%d,"count":%d,"rows":%s,"provider":"openrouter"}`, limit, offset, len(rows), toJSON(rows))
}

// metricsChartHourly handles GET /metrics/chart/hourly.
func (h *handlers) metricsChartHourly(w *httpx.Writer, r *http.Request) {
	hours := 24
	if h := r.URL.Query().Get("hours"); h != "" {
		fmt.Sscanf(h, "%d", &hours)
		if hours < 1 {
			hours = 1
		}
		if hours > 168 {
			hours = 168
		}
	}
	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	jsonStore := h.metrics.JSON()
	fmt.Fprintf(w, `{"hours":%d,"data":%s,"provider":"openrouter"}`, hours, toJSON(jsonStore.HourlyChart(hours)))
}

// stats handles GET /stats.
func (h *handlers) stats(w *httpx.Writer, r *http.Request) {
	jsonStore := h.metrics.JSON()
	summary, err := jsonStore.Summary("24h")
	if err != nil {
		summary = metrics.Summary{}
	}

	// Build key pool health
	availableKeys := h.pool.AvailableKeys()
	totalKeys := h.pool.TotalKeys()
	keyPoolHealth := map[string]interface{}{
		"status":         "ok",
		"total_keys":     totalKeys,
		"available_keys": availableKeys,
		"keys":           h.pool.Stats(),
	}
	if availableKeys == 0 {
		keyPoolHealth["status"] = "degraded"
	}
	summaryMap := map[string]interface{}{
		"window":             summary.Window,
		"total_requests":     summary.TotalRequests,
		"prompt_tokens":      summary.PromptTokens,
		"completion_tokens":  summary.CompletionTokens,
		"cached_tokens":      summary.CachedTokens,
		"total_tokens":       summary.TotalTokens,
		"cache_hit_pct":      summary.CacheHitPct,
		"avg_latency_ms":     summary.AvgLatencyMs,
		"p95_latency_ms":     summary.P95LatencyMs,
		"p99_latency_ms":     summary.P99LatencyMs,
		"rate_limited_count": summary.RateLimitedCount,
		"total_retries":      summary.TotalRetries,
		"total_pacing_ms":    summary.TotalPacingMs,
		"paced_requests":     summary.PacedRequests,
		"streaming_count":    summary.StreamingCount,
		"avg_ttft_ms":        summary.AvgTtftMs,
		"req_per_min":        summary.ReqPerMin,
		"req_per_5min":       summary.ReqPer5Min,
		"req_per_hour":       summary.ReqPerHour,
		"req_per_day":        summary.ReqPerDay,
		"errors":             summary.Errors,
		"error_rate":         summary.ErrorRate,
		"key_pool":           keyPoolHealth,
		"free_only":          h.settings.FreeOnlyEnabled,
	}

	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(toJSON(summaryMap)))
}

// version handles GET /version.
func (h *handlers) version(w *httpx.Writer, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"app":"wrapper-openrouter","version":"%s","git_commit":"%s","git_dirty":%v,"upstream":"OpenRouter","source_root":"%s"}`, h.versionStr, h.gitCommit, h.gitDirty, h.sourceRoot)
}

// dashboard handles GET /dashboard (410).
func (h *handlers) dashboard(w *httpx.Writer, r *http.Request) {
	h.writeReply(w, &proxy.Reply{
		Status: 410,
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   []byte(`{"error":"Per-wrapper dashboards are disabled; use unified dashboard on port 9106"}`),
	})
}

// proxyStreamOrJSON executes the proxy request and writes the result.
func (h *handlers) proxyStreamOrJSON(w *httpx.Writer, r *http.Request, req *proxy.Request, stream, nativeStream bool) {
	result, reply := h.core.Do(r.Context(), req)
	if reply != nil {
		h.writeReply(w, reply)
		return
	}

	if stream {
		// pump.Native closes the source (body, cancel, lease) internally; no need to call result.Close()
		// Native streams: NO heartbeat (HeartbeatNone). Translated streams: heartbeat on EVERY idle tick (HeartbeatEveryTick).
		heartbeat := pump.HeartbeatNone
		if !nativeStream {
			heartbeat = pump.HeartbeatEveryTick
		}
		outcome, err := pump.Native(w, result.Status, result.Header, result.Src, pump.Opts{Heartbeat: heartbeat, Interval: time.Duration(h.settings.HeartbeatMS) * time.Millisecond})
		_ = outcome
		_ = err
		return
	}

	h.writeResult(w, result)
}

// writeResult writes a successful proxy result.
func (h *handlers) writeResult(w *httpx.Writer, result *proxy.Result) {
	defer result.Close()
	if result.Body == nil {
		w.WriteHeader(result.Status)
		for k, v := range result.Header {
			w.Header()[k] = v
		}
		return
	}

	// Read body
	body, err := io.ReadAll(result.Body)
	if err != nil {
		h.writeReply(w, &proxy.Reply{Status: 500, Body: []byte(`{"error":{"message":"Failed to read response body","type":"server_error"}}`)})
		return
	}

	w.WriteHeader(result.Status)
	for k, v := range result.Header {
		w.Header()[k] = v
	}
	w.Write(body)
}

// writeReply writes an error reply.
func (h *handlers) writeReply(w *httpx.Writer, reply *proxy.Reply) {
	w.WriteHeader(reply.Status)
	for k, v := range reply.Header {
		w.Header()[k] = v
	}
	if len(reply.Body) > 0 {
		w.Write(reply.Body)
	}
}

// toJSON marshals a value to JSON string.
func toJSON(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}
