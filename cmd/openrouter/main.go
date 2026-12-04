// Parity: openrouter/src/main.py:3787-3810; nvidia-python/cmd/wrapper-nvidia/main.go | DEPLOY-029
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime/debug"
	"time"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/catalog"
	"github.com/smahud/wrappers-go/internal/catalogapi"
	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/modelstore"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/regclient"
	"github.com/smahud/wrappers-go/internal/respstore"
	"github.com/smahud/wrappers-go/internal/svc/openrouter"
	"github.com/smahud/wrappers-go/internal/svc/openrouter/mgmt"
	"github.com/smahud/wrappers-go/internal/translate/responses"
)

var (
	version = "1.0.0"
	commit  = "unknown"
	dirty   = false
)

func init() {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				commit = setting.Value
				if len(commit) > 12 {
					commit = commit[:12]
				}
			}
			if setting.Key == "vcs.modified" {
				dirty = setting.Value == "true"
			}
		}
	}
}

func main() {
	os.Exit(app.Run(app.Spec{
		Name:        "wrapper-openrouter",
		DefaultPort: 9103,
		Validate:    validateConfig,
		Build:       buildHandler,
		Drain:       drain,
		OnStop:      []func(context.Context){},
	}))
}

func validateConfig(env *envfile.View, out io.Writer) error {
	// Validate COMPATIBILITY_LAYER and RESPONSES_UPSTREAM_MODE at startup
	compat := responses.NewCompat(env.Get, 300, nil)
	if _, err := compat.Validate(); err != nil {
		fmt.Fprintf(out, "❌ ERROR: %v\n", err)
		return err
	}

	// Check required env vars
	missing := []string{}
	for _, varName := range []string{"OPENROUTER_API_KEY_1", "BEARER_TOKEN"} {
		if env.Get(varName) == "" && !httpx.AuthDisabledOpenRouter(env.Get("DISABLE_AUTH")) {
			missing = append(missing, varName)
		}
	}
	if len(missing) > 0 && !httpx.AuthDisabledOpenRouter(env.Get("DISABLE_AUTH")) {
		fmt.Fprintf(out, "❌ ERROR: Missing required environment variables: %v\n", missing)
		return fmt.Errorf("missing required environment variables: %v", missing)
	}

	// Validate port
	port := env.Get("LISTEN_PORT")
	if port == "" {
		port = "9103"
	}
	if _, err := fmt.Sscanf(port, "%d", new(int)); err != nil {
		fmt.Fprintf(out, "❌ ERROR: LISTEN_PORT must be an integer\n")
		return fmt.Errorf("LISTEN_PORT must be an integer")
	}
	return nil
}

func buildHandler(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
	// Load settings from env
	envView := rt.Env.Load()
	settings := openrouter.SettingsFromView(envView)
	settings.ManagementEnabled = mgmt.EnabledAtBoot(envView.Get, true) // moduleAvailable=true

	// Initialize logging
	logFile := envView.Get("LOG_FILE")
	if logFile == "" {
		logFile = "/tmp/wrapper-openrouter.log"
	}
	logger := rt.Logs.Logger("wrapper-openrouter")

	// Initialize key pool
	poolCfg := keypool.Config{
		LookupEnv: func(name string) (string, bool) { v := envView.Get(name); return v, v != "" },
		Logf: func(level, msg string) {
			if level == "warning" {
				logger.Warnf(msg)
			} else {
				logger.Infof(msg)
			}
		},
	}
	poolSettings, err := keypool.OpenRouterSettingsFromEnv(func(name string) (string, bool) { v := envView.Get(name); return v, v != "" })
	if err != nil {
		logger.Errorf("Failed to parse pool settings: %v", err)
		return nil, nil, err
	}
	keys, _ := keypool.Scan(envView.Map(), keypool.OpenRouterBoot)
	pool := keypool.NewOpenRouter(poolCfg, poolSettings, keys)

	// Initialize metrics
	metricsRecorder, err := metrics.New(metrics.Config{
		Profile:         metrics.ProfileOpenRouter,
		SnapshotPath:    envView.Get("METRICS_SNAPSHOT"),
		PersistInterval: time.Duration(httpx.EnvIntOr(envView.Get, "METRICS_PERSIST_SEC", 60)) * time.Second,
		Logf:            func(level, format string, args ...interface{}) { logger.Infof(format, args...) },
	})
	if err != nil {
		logger.Errorf("Failed to initialize metrics: %v", err)
		return nil, nil, err
	}

	// Initialize model store
	modelDB, err := modelstore.Open(envView.Get("MODEL_STATE_DB"), modelstore.Options{
		Logf: func(format string, args ...interface{}) { logger.Infof(format, args...) },
	})
	if err != nil {
		logger.Errorf("Failed to open model store DB: %v", err)
		return nil, nil, err
	}
	modelStoreCfg, err := modelstore.StateConfigFromEnv(envView.Get, int64(httpx.EnvIntOr(envView.Get, "MODEL_CATALOG_TTL_SEC", 21600)))
	if err != nil {
		logger.Errorf("Failed to parse model store config: %v", err)
		return nil, nil, err
	}
	modelStore := modelDB.State("openrouter", modelStoreCfg)

	// Initialize model registry
	modelRegistry, err := model.NewLocal("openrouter", model.Options{
		Persister: modelDB,
		Logf:      func(format string, args ...interface{}) { logger.Infof(format, args...) },
	})
	if err != nil {
		logger.Errorf("Failed to initialize model registry: %v", err)
		return nil, nil, err
	}

	// Initialize response store
	responseStore := respstore.New(respstore.Config{
		MaxEntries: httpx.EnvIntOr(envView.Get, "RESPONSES_STORE_MAX_ENTRIES", 200),
		TTLSec:     float64(httpx.EnvIntOr(envView.Get, "RESPONSES_STORE_TTL_SEC", 3600)),
		MaxBytes:   int64(httpx.EnvIntOr(envView.Get, "RESPONSES_STORE_MAX_BYTES", 32*1024*1024)),
	})

	// Initialize registry client
	regClient := regclient.New(regclient.Config{
		BaseURL:          envView.Get("MODEL_REGISTRY_URL"),
		Token:            envView.Get("MODEL_REGISTRY_ADMIN_TOKEN"),
		Timeout:          regclient.DefaultTimeout,
		QueueLimit:       regclient.DefaultQueueLimit,
		DrainTimeout:     regclient.DefaultDrainTimeout,
		CircuitThreshold: regclient.DefaultCircuitThreshold,
		CircuitCooldown:  regclient.DefaultCircuitCooldown,
		Logf:             func(format string, args ...interface{}) { logger.Infof(format, args...) },
	})

	// Initialize compat layer
	compat := responses.NewCompat(envView.Get, httpx.EnvFloatOr(envView.Get, "COMPATIBILITY_PROBE_TTL_SEC", 300), nil)

	// Initialize catalog
	cat := catalog.New(modelStore, modelRegistry, regClient,
		envView.Get("OPENROUTER_BASE_URL")+"/models",
		httpx.EnvFloatOr(envView.Get, "MODEL_CATALOG_TTL_SEC", 21600),
		catalog.Options{
			Logf: func(format string, args ...interface{}) { logger.Infof(format, args...) },
		})

	// Create tracker for in-flight request tracking
	tracker := httpx.NewTracker()

	// Build OpenRouter stack settings from env (reads RATE_LIMIT_RPM at boot)
	orSettings := httpx.OpenRouterSettingsFrom(envView)

	// Build router with OpenRouter stack preset
	router := httpx.NewRouter()
	stack := httpx.OpenRouterStack(httpx.OpenRouterConfig{
		Settings:        orSettings,
		Env:             envView.Get,
		MaxRequestBytes: httpx.DefaultMaxRequestBytes,
		RecordError:     func(status int) { _ = metricsRecorder.RecordError() },
		Log:             logger,
		Tracker:         tracker,
		Recover:         httpx.RecoverOptions{Log: logger},
		Now:             time.Now,
		NewID:           func() string { return fmt.Sprintf("%d", time.Now().UnixNano()) },
	})

	// Create proxy policy and deps
	policy := openrouter.Policy(settings, compat, responseStore, modelRegistry, pool)
	proxyDeps := &proxy.Deps{
		Pool:    pool,
		Model:   modelRegistry,
		Store:   responseStore,
		Metrics: metricsRecorder,
		Observe: func(obs model.Observation) { regClient.ScheduleObservationValue(obs) },
		Env:     envView.Get,
		Tracker: tracker,
	}

	// Create handler dependencies
	h := &openrouter.Deps{
		Proxy:             proxy.NewCore(&policy, proxyDeps, nil),
		Model:             modelRegistry,
		Store:             responseStore,
		Metrics:           metricsRecorder,
		Pool:              pool,
		Compat:            compat,
		Env:               envView.Get,
		Tracker:           tracker,
		Log:               logger,
		Observe:           func(obs model.Observation) { regClient.ScheduleObservationValue(obs) },
		Settings:          settings,
		Now:               time.Now,
		NewID:             func() string { return fmt.Sprintf("%d", time.Now().UnixNano()) },
		Version:           version,
		GitCommit:         commit,
		GitDirty:          dirty,
		SourceRoot:        ".",
		UpstreamBase:      envView.Get("OPENROUTER_BASE_URL"),
		CatalogDBPath:     envView.Get("CATALOG_DB"),
		ModelStateDBPath:  envView.Get("MODEL_STATE_DB"),
		CatalogTTLSec:     httpx.EnvIntOr(envView.Get, "MODEL_CATALOG_TTL_SEC", 21600),
		CatalogRefreshSec: httpx.EnvIntOr(envView.Get, "MODEL_CATALOG_REFRESH_SEC", 86400),
	}

	// Mount OpenRouter routes
	openrouter.Mount(router, *h)

	// Mount management API (loopback-only)
	mgmt.Mount(router, mgmt.Deps{
		Enabled:          settings.ManagementEnabled,
		Env:              envView.Get,
		RecordError:      func(status int) { _ = metricsRecorder.RecordError() },
		Log:              logger,
		Now:              time.Now,
		BaseURL:          "",
		Client:           nil,
		MaxResponseBytes: 32 << 20,
	})

	// Mount catalog API
	catalogapi.Mount(router, proxyDeps)

	// Wrap the router with the stack to get the final handler
	handler := stack.Wrap(router)

	// Background tasks
	tasks := []app.Task{
		app.Task{Name: "metrics-flusher", Run: func(ctx context.Context) error {
			return metricsRecorder.Run(ctx)
		}},
		app.Task{Name: "model-refresh", Run: func(ctx context.Context) error {
			return runModelRefresh(ctx, cat, logger, envView.Get)
		}},
		app.Task{Name: "pool-healer", Run: func(ctx context.Context) error {
			return runPoolHealer(ctx, pool, logger)
		}},
	}

	return handler, tasks, nil
}

func drain(ctx context.Context) error {
	// Drain is handled by app.Run's shutdown logic
	return nil
}

func runModelRefresh(ctx context.Context, cat *catalog.Catalog, logger *logx.Logger, envGet func(string) string) error {
	// Create a fetch function that uses the HTTP client to get models from upstream
	fetch := func(ctx context.Context) ([]json.RawMessage, error) {
		base := envGet("OPENROUTER_BASE_URL")
		if base == "" {
			base = "https://openrouter.ai/api/v1"
		}
		url := base + "/models"

		// Get an API key for the request
		key := envGet("OPENROUTER_API_KEY")
		if key == "" {
			key = envGet("OPENROUTER_API_KEY_1")
		}

		req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Accept", "application/json")

		client := &http.Client{Timeout: 30 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("catalog fetch failed with status %d", resp.StatusCode)
		}

		var data map[string]interface{}
		if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
			return nil, err
		}

		models, ok := data["data"].([]interface{})
		if !ok {
			return nil, fmt.Errorf("catalog response missing 'data' array")
		}

		result := make([]json.RawMessage, 0, len(models))
		for _, m := range models {
			b, err := json.Marshal(m)
			if err != nil {
				continue
			}
			result = append(result, b)
		}
		return result, nil
	}

	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	// Initial refresh
	if _, err := cat.Refresh(ctx, fetch, true); err != nil {
		logger.Warnf("[openrouter] Initial model catalog refresh failed: %v", err)
	} else {
		logger.Infof("[openrouter] Initial model catalog loaded")
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if _, err := cat.Refresh(ctx, fetch, false); err != nil {
				logger.Warnf("[openrouter] Model catalog refresh failed: %v", err)
			} else {
				logger.Infof("[openrouter] Model catalog refreshed")
			}
		}
	}
}

func runPoolHealer(ctx context.Context, pool interface {
	HealInFlight() int
}, logger *logx.Logger) error {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if fixed := pool.HealInFlight(); fixed > 0 {
				logger.Infof("[openrouter] Healed %d stuck in-flight key(s)", fixed)
			}
		}
	}
}
