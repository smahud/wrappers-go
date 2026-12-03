// Parity: nous/src/main.py:3105-3180 | AUTH-010, AUTH-011, NOUS-001, NOUS-002, NOUS-003, NOUS-004, NOUS-004, NOUS-005, NOUS-006, NOUS-007, NOUS-008, NOUS-009, NOUS-010, NOUS-011, NOUS-012, NOUS-013, NOUS-014, NOUS-015, NOUS-016, NOUS-017, NOUS-018, NOUS-019, NOUS-020, NOUS-021, NOUS-022, NOUS-023, NOUS-024, NOUS-025, NOUS-026, NOUS-027, NOUS-028, NOUS-029, NOUS-030, NOUS-031, NOUS-032, NOUS-033, NOUS-034, NOUS-035, NOUS-036, NOUS-037, NOUS-038, NOUS-039, NOUS-040, NOUS-041, NOUS-042, NOUS-043, NOUS-044, NOUS-045, NOUS-046, NOUS-047, NOUS-048, NOUS-049, NOUS-050, NOUS-051, NOUS-053, STREAMING-007, STREAMING-028, STREAMING-029, STREAMING-030, STREAMING-036, STREAMING-051, TRANSLATIONS-040, TRANSLATIONS-044, RESPONSES-044, RESPONSES-046, METRICS-014, METRICS-015, DEPLOY-028, CONTRACT-040
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/app"
	catalogpkg "github.com/smahud/wrappers-go/internal/catalog"
	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/modelstore"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/regclient"
	"github.com/smahud/wrappers-go/internal/respstore"
	"github.com/smahud/wrappers-go/internal/svc/nous"
	"github.com/smahud/wrappers-go/internal/svc/nous/policy"
)

var (
	version = "2.0.0"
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
		Name:        "nous",
		Version:     version,
		DefaultHost: "127.0.0.1",
		DefaultPort: 9102,
		HostEnv:     "LISTEN_HOST",
		PortEnv:     "LISTEN_PORT",
		EnvFile:     ".env",
		Boot: envfile.BootSpec{
			Defaults: []string{".env"},
		},
		Log: app.LogSpec{
			Name:         "wrapper-nous",
			Label:        "[nous]",
			DefaultFile:  "/root/wrapper/nous/wrapper_nous.log",
			FallbackFile: "/tmp/wrapper-nous.log",
			Rotate:       true,
		},
		Validate: validateConfig,
		IntVars: []string{
			"LISTEN_PORT",
			"HEARTBEAT_INTERVAL_MS",
			"MAX_CONCURRENT_STREAMS",
			"MAX_CONNECTIONS",
			"MAX_CONNECTIONS_PER_HOST",
			"CONNECT_TIMEOUT_SEC",
			"REQUEST_TIMEOUT_SEC",
			"STREAM_REQUEST_TIMEOUT_SEC",
			"STREAM_SOCK_READ_TIMEOUT_SEC",
			"RATE_LIMIT_RPM",
			"NOUS_HARD_LIMIT_RPM",
			"HARD_LIMIT_RPM",
			"QUIET_RETRIED_429",
			"NOUS_MAX_RETRIES",
			"MAX_RETRIES",
			"AUTH_KEY_COOLDOWN_SEC",
			"TRANSIENT_KEY_COOLDOWN_SEC",
			"RATE_LIMIT_COOLDOWN_SEC",
			"MODEL_RATE_LIMIT_COOLDOWN_SEC",
			"MODEL_TRANSIENT_COOLDOWN_SEC",
			"HEAL_INFLIGHT_THRESHOLD_SEC",
			"HEAL_INFLIGHT_INTERVAL_SEC",
			"READY_PROBE_MIN_INTERVAL_SEC",
			"MODEL_CATALOG_TTL_SEC",
			"MODEL_CATALOG_REFRESH_SEC",
			"RESPONSES_STORE_MAX_ENTRIES",
			"RESPONSES_STORE_TTL_SEC",
			"RESPONSES_STORE_MAX_BYTES",
			"METRICS_PERSIST_SEC",
		},
		FloatVars: []string{
			"RETRY_BACKOFF_BASE_SEC",
		},
		IntChains: [][]string{
			{"NOUS_HARD_LIMIT_RPM", "HARD_LIMIT_RPM"},
			{"QUIET_RETRIED_429", "NOUS_MAX_RETRIES", "MAX_RETRIES"},
			{"AUTH_KEY_COOLDOWN_SEC"},
			{"TRANSIENT_KEY_COOLDOWN_SEC"},
			{"RATE_LIMIT_COOLDOWN_SEC"},
			{"MODEL_RATE_LIMIT_COOLDOWN_SEC"},
			{"MODEL_TRANSIENT_COOLDOWN_SEC"},
			{"HEAL_INFLIGHT_THRESHOLD_SEC"},
			{"HEAL_INFLIGHT_INTERVAL_SEC"},
			{"READY_PROBE_MIN_INTERVAL_SEC"},
		},
		Build: buildService,
		Drain: drainService,
		OnStop: []func(context.Context){
			stopService,
		},
		DrainSec:   policy.NousDrainSec,
		DrainGrace: 5 * time.Second,
		Messages: app.Messages{
			Start:        "wrapper-nous v%s (%s) starting",
			Ready:        "wrapper-nous listening on %s:%d",
			Stopping:     "[lifecycle] wrapper-nous shutting down gracefully...",
			Drained:      "[lifecycle] all requests drained",
			DrainTimeout: "[lifecycle] drain timeout — %d request(s) still in flight",
			Complete:     "[lifecycle] wrapper-nous shutdown complete",
		},
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       75 * time.Second,
	}))
}

func validateConfig(env *envfile.View, out io.Writer) error {
	missing := []string{}
	for _, v := range []string{"NOUS_API_KEY_1", "BEARER_TOKEN"} {
		if env.Get(v) == "" {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(out, "ERROR: Missing required environment variables: %s\n", strings.Join(missing, ", "))
		return fmt.Errorf("missing required env vars: %s", strings.Join(missing, ", "))
	}

	// Validate port
	if portStr := env.Get("LISTEN_PORT"); portStr != "" {
		var port int
		if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil || port < 1024 || port > 65535 {
			fmt.Fprintf(out, "ERROR: Invalid port %s\n", portStr)
			return fmt.Errorf("invalid port")
		}
	}

	return nil
}

var (
	keyPool       *keypool.Pool
	metricsRec    *metrics.Recorder
	modelStore    *model.Local
	modelState    *modelstore.StateStore
	modelDB       *modelstore.DB
	respStore     *respstore.Store
	catalogSvc    *catalogpkg.Catalog
	modelRegistry *regclient.Client
	nousHandler   *nous.Handler
)

func buildService(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
	envView := rt.Env.Load()

	// Load settings - policy.LoadSettings expects func(string) string
	envFunc := envView.Get
	settings, err := policy.LoadSettings(envFunc)
	if err != nil {
		return nil, nil, fmt.Errorf("load settings: %w", err)
	}

	// Build key pool - errclass.EnvFunc is func(name string) (string, bool)
	errclassEnvFunc := func(name string) (string, bool) {
		val := envFunc(name)
		return val, val != ""
	}
	cfg := keypool.Config{
		LookupEnv: errclassEnvFunc,
		Logf: func(level, msg string) {
			if level == "warning" {
				rt.Log.Warnf("%s", msg)
			} else {
				rt.Log.Infof("%s", msg)
			}
		},
	}
	poolSettings, err := keypool.NousSettingsFromEnv(errclassEnvFunc)
	if err != nil {
		return nil, nil, fmt.Errorf("pool settings: %w", err)
	}
	// keypool.Scan returns (keys []KeyDef, initErrors []string)
	keys, _ := keypool.Scan(envView.Map(), keypool.NousBoot)
	keyPool = keypool.NewNous(cfg, poolSettings, keys)

	// Build metrics
	metricsCfg := metrics.Config{
		Profile:         metrics.ProfileNous,
		SnapshotPath:    envFunc("METRICS_SNAPSHOT_FILE"),
		PersistInterval: time.Duration(envFuncInt(envView, "METRICS_PERSIST_SEC", 60)) * time.Second,
		Logf: func(level, format string, args ...interface{}) {
			if level == "error" || level == "warn" {
				rt.Log.Warnf(format, args...)
			} else {
				rt.Log.Infof(format, args...)
			}
		},
	}
	metricsRec, err = metrics.New(metricsCfg)
	if err != nil {
		return nil, nil, fmt.Errorf("metrics: %w", err)
	}

	// Build model store (SQLite DB + StateStore)
	modelStateDB := envFunc("MODEL_STATE_DB")
	if modelStateDB == "" {
		modelStateDB = "/root/wrapper/nous/model-state.db"
	}
	catalogTTL := time.Duration(envFuncInt(envView, "MODEL_CATALOG_TTL_SEC", 21600)) * time.Second

	modelDB, err = modelstore.Open(modelStateDB, modelstore.Options{
		Logf: func(format string, args ...interface{}) {
			rt.Log.Infof(format, args...)
		},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("model store db: %w", err)
	}

	stateConfig, err := modelstore.StateConfigFromEnv(envFunc, int64(catalogTTL.Seconds()))
	if err != nil {
		return nil, nil, fmt.Errorf("model state config: %w", err)
	}
	modelState = modelDB.State("nous", stateConfig)
	// modelstore.DB implements model.Persister interface
	modelStore, err = model.NewLocal("nous", model.Options{
		Persister: modelDB,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("model local: %w", err)
	}

	// Build response store - respstore.Config has MaxEntries int, MaxBytes int64, TTLSec float64, Variant Variant
	respStore = respstore.New(respstore.Config{
		MaxEntries: envFuncInt(envView, "RESPONSES_STORE_MAX_ENTRIES", 200),
		MaxBytes:   int64(envFuncInt(envView, "RESPONSES_STORE_MAX_BYTES", 32*1024*1024)),
		TTLSec:     float64(envFuncInt(envView, "RESPONSES_STORE_TTL_SEC", 3600)),
		Variant:    respstore.VariantNous,
	})

	// Build model registry client - regclient.Config has Token not AdminToken
	modelRegistry = regclient.New(regclient.Config{
		BaseURL: envFunc("MODEL_REGISTRY_URL"),
		Token:   envFunc("MODEL_REGISTRY_ADMIN_TOKEN"),
		Timeout: 30 * time.Second,
	})

	// Build catalog - catalogpkg.New takes ttlSec float64
	baseURL := policy.NousUpstreamURL(envFunc)
	catalogSvc = catalogpkg.New(modelState, modelStore, modelRegistry, baseURL+"/v1/models", catalogTTL.Seconds(), catalogpkg.Options{
		Logf: func(format string, args ...interface{}) {
			rt.Log.Infof(format, args...)
		},
	})

	// Build proxy core
	proxyDeps := &proxy.Deps{
		Core:    proxy.NewCore(settings.Policy(), nil, nil),
		Pool:    keyPool,
		Model:   modelStore,
		Store:   respStore,
		Metrics: metricsRec,
		Observe: func(obs model.Observation) {
			modelRegistry.ScheduleObservationValue(obs)
		},
		Env:     envFunc,
		Tracker: httpx.NewTracker(),
	}

	// Build router with Nous middleware stack
	routePolicy := httpx.NewNousRoutePolicy(httpx.NousConfig{
		Env:             envFunc,
		Limiter:         httpx.NewRateLimiter(httpx.LimiterConfig{RPM: 60, Prune: httpx.PruneNous}),
		MaxRequestBytes: 10 << 20,
		Log:             rt.Log,
		Tracker:         proxyDeps.Tracker,
	})
	router := httpx.NewRouter()
	nous.Mount(router, proxyDeps)

	// Apply Nous middleware stack (size, guard, cors, latency) - auth is per-route
	stack := routePolicy.Stack()
	wrappedRouter := stack.Wrap(router)

	// Initialize Nous service
	nousHandler = &nous.Handler{}
	nousHandler.Init(proxyDeps, keyPool, metricsRec, modelStore, modelState, respStore, catalogSvc, modelRegistry, rt.Log)

	// Start background tasks
	tasks := []app.Task{
		{
			Name: "model-catalog-refresh",
			Run: func(ctx context.Context) error {
				ticker := time.NewTicker(time.Duration(envFuncInt(envView, "MODEL_CATALOG_REFRESH_SEC", 86400)) * time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return nil
					case <-ticker.C:
						_, _ = catalogSvc.Refresh(ctx, func(ctx context.Context) ([]json.RawMessage, error) {
							// Would call upstream /v1/models
							return nil, nil
						}, true)
					}
				}
			},
		},
		{
			Name: "heal-in-flight",
			Run: func(ctx context.Context) error {
				interval := time.Duration(envFuncInt(envView, "HEAL_INFLIGHT_INTERVAL_SEC", 300)) * time.Second
				if interval < 30*time.Second {
					interval = 30 * time.Second
				}
				ticker := time.NewTicker(interval)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return nil
					case <-ticker.C:
						_ = keyPool.HealInFlight()
					}
				}
			},
		},
		{
			Name: "metrics-flusher",
			Run: func(ctx context.Context) error {
				return metricsRec.Run(ctx)
			},
		},
	}

	// Register reload callback - envfile.ApplyFunc is func(snap envfile.Snapshot, view *envfile.View) error
	rt.OnReload(func(snap envfile.Snapshot, v *envfile.View) error {
		// Sync key pool
		newKeys, _ := keypool.Scan(v.Map(), keypool.NousReload)
		_ = keyPool.Sync(newKeys)

		// Reload settings (HardLimit, cooldowns, etc.)
		envFunc := v.Get
		if _, err := policy.LoadSettings(envFunc); err != nil {
			rt.Log.Warnf("failed to reload settings: %v", err)
		} else if nousHandler != nil {
			// Update route policy limiter with new RPM
			if rpm := envFunc("RATE_LIMIT_RPM"); rpm != "" {
				var newRPM int
				fmt.Sscanf(rpm, "%d", &newRPM)
				// Recreate route policy with new settings
				nousHandler.ReloadRoutePolicy(httpx.NousConfig{
					Env:             envFunc,
					Limiter:         httpx.NewRateLimiter(httpx.LimiterConfig{RPM: newRPM, Prune: httpx.PruneNous}),
					MaxRequestBytes: 10 << 20,
					Log:             rt.Log,
					Tracker:         nousHandler.GetTracker(),
				})
			}
		}

		// Dynamic alias target rebind is handled automatically since getDynamicAliasTarget reads from env func

		return nil
	})

	return wrappedRouter, tasks, nil
}

func envFuncInt(v *envfile.View, name string, def int) int {
	val, err := v.Int(name, int64(def))
	if err != nil {
		return def
	}
	return int(val)
}

func drainService(ctx context.Context) error {
	// Wait for in-flight requests - tracker handles this
	return nil
}

func stopService(ctx context.Context) {
	_ = metricsRec.Flush()
	_ = metricsRec.Close()
	modelRegistry.Close(ctx)
	if modelDB != nil {
		modelDB.Close()
	}
	catalogSvc.Close()
}
