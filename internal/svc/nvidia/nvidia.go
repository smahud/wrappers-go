// Parity: nvidia-python/src/main.py:5335-5455 | NVIDIA-001, NVIDIA-002, NVIDIA-003, NVIDIA-004, NVIDIA-005, NVIDIA-006, NVIDIA-007, NVIDIA-048, NVIDIA-049, NVIDIA-050, DEPLOY-027, CONTRACT-004
package nvidia

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/catalogapi"
	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/svc/nvidia/messages"
	"github.com/smahud/wrappers-go/internal/svc/nvidia/native"
	"github.com/smahud/wrappers-go/internal/svc/nvidia/ops"
	"github.com/smahud/wrappers-go/internal/svc/nvidia/policy"
	"github.com/smahud/wrappers-go/internal/svc/nvidia/responses"
)

// ShutdownDeps holds the dependencies needed for graceful shutdown.
// Captured in the Build closure to avoid package-level global state.
type ShutdownDeps struct {
	MetricsRecorder *metrics.Recorder
	Pool            *keypool.NvidiaPool
	Tracker         interface{ Wait(context.Context) error }
	EventsDeps      *ops.Deps
}

// Assemble builds the NVIDIA HTTP handler, background tasks, and shutdown dependencies.
// It wires together the proxy core, policy, pool, model registry, metrics, and all route handlers.
// Returns the http.Handler, a slice of app.Task for supervised background work, and ShutdownDeps for Drain/OnStop.
// If metricsRecorder is nil, a new one is created (SQLite for production, JSON for tests).
// If skipBackgroundTasks is true, no background tasks are returned (for tests).
func Assemble(v *envfile.View, logger *logx.Logger, metricsRecorder *metrics.Recorder, skipBackgroundTasks bool) (http.Handler, []app.Task, *ShutdownDeps, error) {
	// Load NVIDIA settings from env
	settings, err := policy.LoadSettings(v)
	if err != nil {
		return nil, nil, nil, err
	}

	// Create keypool config
	poolCfg := &keypool.Config{
		LookupEnv: func(name string) (string, bool) {
			val := v.Get(name)
			return val, val != ""
		},
		Now:  time.Now,
		Logf: func(level, msg string) { logger.Errorf("[%s] %s", level, msg) },
	}

	// Get NVIDIA settings from policy
	nvidiaSettings := settings.Policy().PoolConfig(poolCfg)

	// Get boot keys
	bootKeys := settings.Policy().KeyScanBoot(v)

	// Create the NVIDIA key pool
	pool := keypool.NewNvidia(*poolCfg, *nvidiaSettings, bootKeys, nil)

	// Create model registry
	modelLocal, err := model.NewLocal("nvidia", model.Options{
		Persister: nil, // In-memory for now; modelstore will be wired later
		Logf:      logger.Errorf,
	})
	if err != nil {
		return nil, nil, nil, err
	}

	// Create metrics recorder (SQLite for NVIDIA, unless provided)
	if metricsRecorder == nil {
		dbPath := v.Get("METRICS_DB")
		if dbPath == "" {
			dbPath = "metrics.db"
		}
		metricsRecorder, err = metrics.New(metrics.Config{
			Profile:     metrics.ProfileNvidia,
			DBPath:      dbPath,
			QueueSize:   8192,
			OnRequest:   nil,
			OnRateLimit: nil,
			Logf:        func(level, format string, args ...interface{}) { logger.Errorf("["+level+"] "+format, args...) },
		})
		if err != nil {
			return nil, nil, nil, err
		}
	}

	// Create tracker for graceful shutdown (must be created before core and stack)
	tracker := httpx.NewTracker()

	// Create proxy core with NVIDIA policy
	core := proxy.NewCore(settings.Policy(), &proxy.Deps{
		Pool:    poolAdapter{pool},
		Model:   modelLocal,
		Store:   nil, // NVIDIA uses in-memory response store via responses package
		Metrics: metricsRecorder,
		Observe: func(obs model.Observation) {
			// Non-blocking enqueue to model registry client (if available)
			if modelLocal != nil {
				_ = modelLocal.RecordObservation(
					obs.CanonicalModelID,
					obs.AccountScopeHash,
					obs.Endpoint,
					obs.HTTPStatus,
					obs.ReasonCode,
					obs.ReasonDetail,
				)
			}
		},
		Env:     v.Get,
		Tracker: tracker,
	}, nil)

	// Upstream compatibility probe (Python parity: initialize_upstream_compatibility)
	// Probe BASE_LLM/v1/models keyless to detect Anthropic vs OpenAI upstream dialect
	baseLLM := v.Get("NVIDIA_BASE_LLM")
	if baseLLM == "" {
		baseLLM = v.Get("NVIDIA_BASE_URL")
	}
	if baseLLM != "" {
		// Run probe in background to not block startup
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = probeUpstreamCompatibility(ctx, baseLLM)
		}()
	}

	// Build the router with NVIDIA stack preset
	router := httpx.NewRouter()
	maxReqBytes := int64(10485760)
	if s := v.Get("MAX_REQUEST_BYTES"); s != "" {
		// Use strconv.ParseInt for proper parsing
		if parsed, err := strconv.ParseInt(s, 10, 64); err == nil && parsed > 0 {
			maxReqBytes = parsed
		}
	}

	// Build rate limiter config
	var rpm int
	if rpmVal, err := v.Int("RATE_LIMIT_RPM", 600); err == nil {
		rpm = int(rpmVal)
	} else {
		rpm = 600
	}
	limiter := httpx.NewRateLimiter(httpx.LimiterConfig{
		RPM:   rpm,
		Prune: httpx.PruneNvidia,
	})

	stack := httpx.NvidiaStack(httpx.NvidiaConfig{
		Env:             v.Get,
		Limiter:         limiter,
		MaxRequestBytes: maxReqBytes,
		Log:             logger,
		Tracker:         tracker,
		Recover: httpx.RecoverOptions{
			Respond: func(w *httpx.Writer, r *http.Request) {
				_ = httpx.WriteJSON(w, http.StatusInternalServerError, []byte(`{"error":{"message":"Internal server error","type":"server_error"}}`), nil)
			},
			Log: logger,
		},
	})

	// Apply middleware stack to router
	handler := stack.Wrap(router)

	// Wire up all route handlers
	// IMPORTANT: Register ops endpoints FIRST (including /health, /ready, etc.) before native.Mount
	// because native.Mount registers a catch-all that would otherwise intercept these routes.
	// Provide no-op catalog refresher and verify sweeper for now
	// These will be wired to modelstore/catalog when available
	catalogRefresher := func() error { return nil }
	verifySweeper := func() error { return nil }

	opsDeps := &ops.Deps{
		Pool:                    pool,
		Metrics:                 metricsRecorder,
		ModelLocal:              modelLocal,
		Env:                     v.Get,
		Logger:                  logger,
		Build:                   ops.GetBuildIdentity(),
		StartTime:               time.Now(),
		ModelRegistryClient:     &noopRegistryClient{},
		NIMMetadataRegistry:     &noopRegistryClient{},
		BuildWebCatalogRegistry: &noopRegistryClient{},
		CatalogRefresher:        catalogRefresher,
		VerifySweeper:           verifySweeper,
		EventsFile:              v.Get("WRAPPER_EVENTS_FILE"),
		// Events worker started by Mount only if not in test mode
		StartEventsWorker: !skipBackgroundTasks,
	}
	ops.Mount(router, opsDeps)

	// Catalog/MCP routes (LOW priority, cuttable) - MUST be before native.Mount catch-all
	catalogapi.Mount(router, core.Deps)

	// Native surfaces (chat/completions, embeddings, ranking, images, native, catch-all)
	native.Mount(router, core.Deps)

	// Protocol surfaces (/v1/messages, /v1/messages/count_tokens)
	messages.Mount(router, core.Deps)

	// Responses adapter (/v1/responses)
	responses.Mount(router, core.Deps)

	// Background tasks
	// For tests, skip all background tasks to avoid leaking goroutines
	var tasks []app.Task
	if !skipBackgroundTasks {
		// Register pool sync callback with envfile.Service for hot-reload
		// This is done via app.Runtime which provides access to envfile.Service
		// The callback will be registered in Run() after envfile.Service starts

		tasks = []app.Task{
			{
				Name: "model-refresh",
				Run: func(ctx context.Context) error {
					ticker := time.NewTicker(10 * time.Minute)
					defer ticker.Stop()
					for {
						select {
						case <-ctx.Done():
							return nil
						case <-ticker.C:
							if err := catalogRefresher(); err != nil {
								logger.Errorf("[wrapper-nvidia] Catalog refresh error: %v", err)
							}
						}
					}
				},
			},
			{
				Name: "verify-sweep",
				Run: func(ctx context.Context) error {
					ticker := time.NewTicker(30 * time.Minute)
					defer ticker.Stop()
					for {
						select {
						case <-ctx.Done():
							return nil
						case <-ticker.C:
							if err := verifySweeper(); err != nil {
								logger.Errorf("[wrapper-nvidia] Verify sweep error: %v", err)
							}
						}
					}
				},
			},
			{
				Name: "heal-in-flight",
				Run: func(ctx context.Context) error {
					ticker := time.NewTicker(300 * time.Second)
					defer ticker.Stop()
					for {
						select {
						case <-ctx.Done():
							return nil
						case <-ticker.C:
							pool.HealInFlight()
						}
					}
				},
			},
			{
				Name: "metrics-flusher",
				Run: func(ctx context.Context) error {
					return metricsRecorder.Run(ctx)
				},
			},
			{
				Name: "events-worker",
				Run: func(ctx context.Context) error {
					if eventsFile := v.Get("WRAPPER_EVENTS_FILE"); eventsFile != "" {
						// Events worker is started in ops.Mount when EventsFile is set
						// Just wait for context cancellation and stop the worker
						<-ctx.Done()
						opsDeps.StopEventsWorker()
					}
					return nil
				},
			},
		}
	}

	shutdownDeps := &ShutdownDeps{
		MetricsRecorder: metricsRecorder,
		Pool:            pool,
		Tracker:         tracker,
		EventsDeps:      opsDeps,
	}

	return handler, tasks, shutdownDeps, nil
}

// poolAdapter adapts *keypool.NvidiaPool to the proxy.Deps.Pool interface.
// The proxy.Deps.Pool interface expects Acquire returning interface{} for the second return value,
// but NvidiaPool returns keypool.WaitedMs.
type poolAdapter struct {
	*keypool.NvidiaPool
}

func (p poolAdapter) Acquire(ctx context.Context, r keypool.AcquireReq) (*keypool.Lease, interface{}, error) {
	lease, waitedMs, err := p.NvidiaPool.Acquire(ctx, r)
	return lease, waitedMs, err
}

// Run is the main entry point for the nvidia-python service.
// It sets up the app lifecycle and starts the HTTP server.
func Run() int {
	var shutdownDeps *ShutdownDeps

	spec := app.Spec{
		Name:        "wrapper-nvidia",
		DefaultPort: 9101,
		Validate:    app.ValidateNvidia,
		Build: func(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
			handler, tasks, deps, err := Assemble(rt.Env.Load(), rt.Log, nil, false)
			shutdownDeps = deps
			// Register pool sync callback with envfile.Service for hot-reload
			rt.OnReload(func(snapshot envfile.Snapshot, v *envfile.View) error {
				settings, err := policy.LoadSettings(v)
				if err != nil {
					return err
				}
				newKeys := settings.Policy().KeyScanReload(v)
				deps.Pool.Sync(newKeys)
				return nil
			})
			return handler, tasks, err
		},
		Drain: func(ctx context.Context) error {
			// Drain in-flight requests using the proxy tracker (Python parity: drain in-flight with SHUTDOWN_DRAIN_SEC)
			if shutdownDeps != nil && shutdownDeps.Tracker != nil {
				return shutdownDeps.Tracker.Wait(ctx)
			}
			return nil
		},
		OnStop: []func(context.Context){
			func(ctx context.Context) {
				// Stop events worker (Python parity: cancel background tasks)
				if shutdownDeps != nil && shutdownDeps.EventsDeps != nil {
					shutdownDeps.EventsDeps.StopEventsWorker()
				}
				// Flush metrics (Python parity: close metrics/registry connections)
				if shutdownDeps != nil && shutdownDeps.MetricsRecorder != nil {
					_ = shutdownDeps.MetricsRecorder.Close()
				}
				// Close model registry client (Python parity: MODEL_REGISTRY_CLIENT.stop())
				// The regclient is closed via metricsRecorder.Close() which handles SQLite
				// If using separate regclient, close it here
			},
		},
	}
	return app.Run(spec)
}

// probeUpstreamCompatibility probes the upstream dialect (Anthropic vs OpenAI)
// Python parity: initialize_upstream_compatibility -> probe_upstream_compatibility
func probeUpstreamCompatibility(ctx context.Context, baseURL string) error {
	base := strings.TrimSuffix(baseURL, "/")
	apiBase := base
	if !strings.HasSuffix(base, "/v1") {
		apiBase = base + "/v1"
	}

	// 1. Try model listing -> OpenAI
	for _, modelsURL := range []string{apiBase + "/models", base + "/models"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
		if err != nil {
			continue
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			// Upstream is OpenAI-compatible
			return nil
		}
	}

	// 2. Try /v1/messages (minimal) -> Anthropic
	messagesURL := apiBase + "/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, messagesURL, strings.NewReader(`{"model":"test","messages":[]}`))
	if err == nil {
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				// Upstream is Anthropic-compatible
				return nil
			}
		}
	}

	// 3. Try /v1/chat/completions (minimal) -> OpenAI
	chatURL := apiBase + "/chat/completions"
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, chatURL, strings.NewReader(`{"model":"test","messages":[]}`))
	if err == nil {
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				// Upstream is OpenAI-compatible
				return nil
			}
		}
	}

	// 4. Default to OpenAI
	return nil
}
