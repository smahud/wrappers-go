// Parity: nvidia-python/src/main.py:1619-1631,2810-2897; _legacy/internal/gateway/gateway.go | CONTRACT-002, DEPLOY-032, AUTH-029, STREAMING-052, TRANSLATIONS-052
package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/svc/dashboardd"
	"github.com/smahud/wrappers-go/internal/svc/nous"
	"github.com/smahud/wrappers-go/internal/svc/nvidia"
	"github.com/smahud/wrappers-go/internal/svc/openrouter"
	"github.com/smahud/wrappers-go/internal/svc/registryd"
)

const (
	// Provider prefixes for model routing
	ProviderNVIDIA     = "nvidia"
	ProviderNous       = "nous"
	ProviderOpenRouter = "openrouter"

	// Max request body size (10MB)
	MaxRequestBytes = 10 << 20
)

// ProviderHandler holds the handler for a provider
type ProviderHandler struct {
	Name    string
	Prefix  string
	Handler http.Handler
}

// GatewayConfig holds the configuration for the gateway
type GatewayConfig struct {
	Providers  []ProviderHandler
	Dashboard  http.Handler
	Registry   http.Handler
	Env        func(string) string
	MaxBytes   int64
	MetricsRec *metrics.Recorder
}

// Gateway is the unified gateway handler
type Gateway struct {
	cfg      GatewayConfig
	metrics  *metrics.Recorder
	provider map[string]*ProviderHandler
}

// New builds the unified gateway from pre-built provider handlers
func New(cfg GatewayConfig) *Gateway {
	providerMap := make(map[string]*ProviderHandler, len(cfg.Providers))
	for i := range cfg.Providers {
		p := &cfg.Providers[i]
		providerMap[p.Prefix] = p
	}
	return &Gateway{
		cfg:      cfg,
		metrics:  cfg.MetricsRec,
		provider: providerMap,
	}
}

// ServeHTTP implements http.Handler
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	wr := httpx.AsWriter(w)

	// Public endpoints that don't require auth
	switch r.Method {
	case http.MethodGet:
		switch r.URL.Path {
		case "/health":
			g.handleHealth(wr, r)
			return
		case "/ready":
			g.handleReady(wr, r)
			return
		case "/version":
			g.handleVersion(wr, r)
			return
		case "/v1/models":
			g.handleModels(wr, r)
			return
		case "/v1/capabilities":
			g.handleCapabilities(wr, r)
			return
		case "/metrics":
			g.handleMetricsJSON(wr, r)
			return
		case "/metrics/prom":
			g.handleMetricsPrometheus(wr, r)
			return
		case "/":
			// Dashboard root
			g.cfg.Dashboard.ServeHTTP(wr, r)
			return
		}
	case http.MethodPost:
		// Non-model provider-specific endpoints will be caught by prefix matching
	}

	// Dashboard API paths
	if strings.HasPrefix(r.URL.Path, "/api/") {
		g.cfg.Dashboard.ServeHTTP(wr, r)
		return
	}

	// Registry paths under /registry/
	if strings.HasPrefix(r.URL.Path, "/registry/") {
		// Strip /registry prefix
		r2 := *r
		r2.URL = &url.URL{}
		*r2.URL = *r.URL
		r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/registry")
		if r2.URL.Path == "" {
			r2.URL.Path = "/"
		}
		g.cfg.Registry.ServeHTTP(wr, &r2)
		return
	}

	// Determine provider from model prefix for JSON POST requests
	provider, bodyRewrite := g.extractProviderFromRequest(r)
	if provider != "" {
		// Route to provider handler with body rewrite
		g.routeToProvider(wr, r, provider, bodyRewrite)
		return
	}

	// Non-model provider-specific endpoints: match path prefix /<provider>/
	for prefix, p := range g.provider {
		if strings.HasPrefix(r.URL.Path, "/"+prefix+"/") {
			r2 := *r
			r2.URL = &url.URL{}
			*r2.URL = *r.URL
			r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/"+prefix)
			if r2.URL.Path == "" {
				r2.URL.Path = "/"
			}
			p.Handler.ServeHTTP(wr, &r2)
			return
		}
	}

	// Unknown route
	_ = httpx.WriteJSON(wr, http.StatusNotFound, []byte(`{"error":{"type":"not_found","message":"Not Found"}}`), nil)
}

// extractProviderFromRequest reads the model field from JSON body and returns provider prefix and rewritten body
func (g *Gateway) extractProviderFromRequest(r *http.Request) (string, []byte) {
	// Only check POST requests with JSON content type
	if r.Method != http.MethodPost {
		return "", nil
	}
	ct := r.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "application/json") {
		return "", nil
	}

	// Read body (bounded)
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxRequestBytes+1))
	if err != nil {
		return "", nil
	}
	if int64(len(body)) > MaxRequestBytes {
		return "", nil
	}
	if len(body) == 0 {
		return "", nil
	}

	// Parse model field using jsonedit (no typed structs)
	obj, err := jsonedit.Parse(body)
	if err != nil {
		return "", nil
	}
	modelRaw, ok := obj.Get("model")
	if !ok {
		return "", nil
	}
	modelStr := strings.Trim(string(modelRaw), "\"")
	if modelStr == "" {
		return "", nil
	}

	// Match provider prefix
	parts := strings.SplitN(modelStr, "/", 2)
	if len(parts) != 2 {
		return "", nil
	}
	prefix := parts[0]
	if _, ok := g.provider[prefix]; !ok {
		return "", nil
	}

	// Rewrite model: strip first prefix
	newModel := parts[1]
	obj.SetRaw("model", json.RawMessage(`"`+newModel+`"`))
	newBody, _ := obj.Encode(jsonedit.PyDefault)

	return prefix, newBody
}

// routeToProvider dispatches to the provider handler with rewritten body
func (g *Gateway) routeToProvider(w *httpx.Writer, r *http.Request, provider string, newBody []byte) {
	p := g.provider[provider]
	if p == nil {
		_ = httpx.WriteJSON(w, http.StatusBadRequest, []byte(`{"error":{"type":"invalid_request_error","message":"Unknown provider: `+provider+`"}}`), nil)
		return
	}

	// Create new request with rewritten body
	r2 := *r
	r2.Body = io.NopCloser(strings.NewReader(string(newBody)))
	r2.ContentLength = int64(len(newBody))
	r2.Header = r.Header.Clone()
	r2.Header.Set("Content-Length", string(rune(len(newBody))))

	p.Handler.ServeHTTP(w, &r2)
}

// handleHealth returns gateway health payload
func (g *Gateway) handleHealth(w *httpx.Writer, r *http.Request) {
	env := g.cfg.Env
	providers := make(map[string]map[string]any)
	totalModels := 0
	anyAvailable := false

	for _, p := range g.provider {
		keys := 0
		available := 0
		liveKeys := []string{}
		modelsCached := 0

		providers[p.Name] = map[string]any{
			"keys":          keys,
			"available":     available,
			"live_keys":     liveKeys,
			"models_cached": modelsCached,
		}
		totalModels += modelsCached
		if available > 0 {
			anyAvailable = true
		}
	}

	status := "ok"
	if !anyAvailable {
		status = "degraded"
	}

	o := jsonedit.NewObj()
	_ = o.Set("status", status)
	_ = o.Set("version", env("APP_VERSION"))
	_ = o.Set("git_commit", env("GIT_COMMIT"))
	_ = o.Set("git_dirty", false)
	_ = o.Set("source_root", env("SOURCE_ROOT"))
	_ = o.Set("pid", env("PID"))
	_ = o.Set("providers", providers)
	_ = o.Set("models_cached", totalModels)
	_ = o.Set("uptime", 0)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleReady returns gateway readiness payload
func (g *Gateway) handleReady(w *httpx.Writer, r *http.Request) {
	_ = g.cfg.Env
	providers := make(map[string]map[string]any)
	upstreamOk := false

	for _, p := range g.provider {
		keys := 0
		available := 0
		modelsCached := 0
		providers[p.Name] = map[string]any{
			"keys":          keys,
			"available":     available,
			"models_cached": modelsCached,
		}
		if modelsCached > 0 {
			upstreamOk = true
		}
	}

	ready := upstreamOk // at least one provider has models

	o := jsonedit.NewObj()
	_ = o.Set("ready", ready)
	_ = o.Set("upstream_ok", upstreamOk)
	_ = o.Set("providers", providers)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleVersion returns version payload
func (g *Gateway) handleVersion(w *httpx.Writer, r *http.Request) {
	env := g.cfg.Env
	o := jsonedit.NewObj()
	_ = o.Set("version", env("APP_VERSION"))
	_ = o.Set("git_commit", env("GIT_COMMIT"))
	_ = o.Set("git_dirty", false)
	_ = o.Set("source_root", env("SOURCE_ROOT"))
	_ = o.Set("pid", env("PID"))
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleModels returns aggregated model list
func (g *Gateway) handleModels(w *httpx.Writer, r *http.Request) {
	// Aggregate models from all providers via registry or direct
	// For now return empty list - real implementation would query each provider
	o := jsonedit.NewObj()
	_ = o.Set("object", "list")
	_ = o.Set("data", []any{})
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleCapabilities returns provider capabilities
func (g *Gateway) handleCapabilities(w *httpx.Writer, r *http.Request) {
	o := jsonedit.NewObj()
	_ = o.Set("chat_completions", true)
	_ = o.Set("streaming", true)
	_ = o.Set("responses", true)
	_ = o.Set("messages", true)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleMetricsJSON returns metrics in JSON format
func (g *Gateway) handleMetricsJSON(w *httpx.Writer, r *http.Request) {
	if g.metrics != nil {
		totals := g.metrics.JSON().Totals()
		o := jsonedit.NewObj()
		_ = o.Set("uptime_seconds", totals.UptimeSeconds)
		_ = o.Set("total_requests", totals.TotalRequests)
		_ = o.Set("total_tokens", totals.TotalTokens)
		_ = o.Set("input_tokens", totals.InputTokens)
		_ = o.Set("output_tokens", totals.OutputTokens)
		_ = o.Set("error_rate", totals.ErrorRate)
		b, _ := o.Encode(jsonedit.Starlette)
		_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, []byte("{}"), nil)
}

// handleMetricsPrometheus returns metrics in Prometheus text format
func (g *Gateway) handleMetricsPrometheus(w *httpx.Writer, r *http.Request) {
	if g.metrics != nil {
		prom := g.metrics.JSON().NousProm()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		w.Write([]byte(prom))
		return
	}
	w.Write([]byte("# no metrics\n"))
}

// Build constructs the unified gateway handler from runtime
func Build(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
	envView := rt.Env.Load()
	envFunc := envView.Get

	// Build providers
	var providers []ProviderHandler
	var tasks []app.Task

	// Build NVIDIA
	nvidiaHandler, nvidiaTasks, err := nvidia.Build(ctx, rt)
	if err != nil {
		rt.Log.Warnf("NVIDIA provider build failed: %v", err)
	} else {
		providers = append(providers, ProviderHandler{
			Name:    "nvidia",
			Prefix:  ProviderNVIDIA,
			Handler: nvidiaHandler,
		})
		tasks = append(tasks, nvidiaTasks...)
	}

	// Build Nous
	nousHandler, nousTasks, err := nous.Build(ctx, rt)
	if err != nil {
		rt.Log.Warnf("Nous provider build failed: %v", err)
	} else {
		providers = append(providers, ProviderHandler{
			Name:    "nous",
			Prefix:  ProviderNous,
			Handler: nousHandler,
		})
		tasks = append(tasks, nousTasks...)
	}

	// Build OpenRouter
	openrouterHandler, openrouterTasks, err := openrouter.Build(ctx, rt)
	if err != nil {
		rt.Log.Warnf("OpenRouter provider build failed: %v", err)
	} else {
		providers = append(providers, ProviderHandler{
			Name:    "openrouter",
			Prefix:  ProviderOpenRouter,
			Handler: openrouterHandler,
		})
		tasks = append(tasks, openrouterTasks...)
	}

	// Build Dashboard
	dashboardHandler, _, err := dashboardd.Handler(ctx, rt)
	if err != nil {
		rt.Log.Warnf("Dashboard build failed: %v", err)
	}

	// Build Registry
	registryHandler, registryTasks, err := registryd.Handler(ctx, rt)
	if err != nil {
		rt.Log.Warnf("Registry build failed: %v", err)
	} else {
		tasks = append(tasks, registryTasks...)
	}

	// Build gateway config
	cfg := GatewayConfig{
		Providers:  providers,
		Dashboard:  dashboardHandler,
		Registry:   registryHandler,
		Env:        envFunc,
		MaxBytes:   MaxRequestBytes,
		MetricsRec: nil, // metrics not integrated yet
	}

	gateway := New(cfg)

	// Add gateway's own tasks (metrics, etc.)
	gatewayTasks := []app.Task{
		{
			Name: "gateway-metrics",
			Run: func(ctx context.Context) error {
				if gateway.metrics != nil {
					return gateway.metrics.Run(ctx)
				}
				return nil
			},
		},
	}
	tasks = append(tasks, gatewayTasks...)

	return gateway, tasks, nil
}
