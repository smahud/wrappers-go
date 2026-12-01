// Parity: WRAPPER_CONTRACT.md:279-288; nvidia-python/src/main.py:1165-1203,1251-1262,5390-5430; nous/src/main.py:564-579,688-700,3135-3180; openrouter/src/main.py:261-280,775-822; model-registry/service.py:454-461 | CONTRACT-002, DEPLOY-032, AUTH-042, LOG-003, CONTRACT-036
package app

import "github.com/smahud/wrappers-go/internal/envfile"

// NvidiaIntVars are the module-level int(os.environ.get(NAME, default)) reads of the nvidia wrapper and
// the modules it imports (a malformed value raises ValueError and aborts startup, CONTRACT-038):
// nvidia-python/src/main.py:757,1251,1261-1291 (REQUEST_TIMEOUT_SEC is the or-chain in IntChains),
// registry.py:20, loki_push.py:23-31 and responses_compat.py:70-71.
var NvidiaIntVars = []string{
	"RATE_LIMIT_RPM", "QUIET_RETRIED_429", "MAX_CONNECTIONS", "HEADERS_TIMEOUT_MS", "PRE_RESPONSE_TIMEOUT_MS",
	"TTFT_TIMEOUT_MS", "STREAM_REQUEST_TIMEOUT_SEC", "STREAM_SOCK_READ_TIMEOUT_SEC", "GEN_TIMEOUT_SEC",
	"ANTI_SILENCE_TIMEOUT_MS", "INFLIGHT_SOFT_CAP", "VERIFY_CONCURRENCY", "VERIFY_INTERVAL", "MODEL_REFRESH_SEC",
	"MAX_STREAM_BUFFER_KB", "REGISTRY_REFRESH_SEC", "LOKI_BATCH_SIZE", "LOKI_MAX_BUFFER", "LOKI_AUTH_FAILURE_LIMIT",
	"RESPONSES_STORE_MAX_BYTES", "RESPONSES_STORE_MAX_ENTRIES",
}

// NvidiaFloatVars are the module-level float(os.environ.get(NAME, default)) reads (responses_compat.py:72,
// loki_push.py:24, alert_history.py:21).
var NvidiaFloatVars = []string{"RESPONSES_STORE_TTL_SEC", "LOKI_FLUSH_INTERVAL", "ALERT_DEDUPE_WINDOW"}

// Nvidia is the base Spec of the NVIDIA wrapper: 127.0.0.1:9101, python-dotenv boot grammar (DialectDotenv), plain (non-rotating) log file,
// validate_config on the startup path, drain window from SHUTDOWN_DRAIN_SEC.
func Nvidia() Spec {
	return Spec{
		Name:        NameNvidia,
		DefaultHost: "127.0.0.1",
		DefaultPort: Ports[NameNvidia],
		HostEnv:     "LISTEN_HOST",
		PortEnv:     "LISTEN_PORT",
		EnvFile:     ".env",
		Boot:        envfile.BootSpec{Dialect: envfile.DialectDotenv},
		Log: LogSpec{
			Name:         "wrapper-nvidia",
			DefaultFile:  "/root/wrapper/nvidia-python/nvidia_py.log",
			FallbackFile: "/tmp/wrapper-nvidia-python.log",
		},
		Validate:  ValidateNvidia,
		IntVars:   NvidiaIntVars,
		IntChains: [][]string{{"REQUEST_TIMEOUT_SEC", "REQUEST_TIMEOUT"}},
		FloatVars: NvidiaFloatVars,
		Messages: Messages{
			Start:        "[lifecycle] wrapper-nvidia starting (v%s, commit=%s)",
			Stopping:     "[lifecycle] wrapper-nvidia shutting down gracefully...",
			Drained:      "[lifecycle] all requests drained",
			DrainTimeout: "[lifecycle] drain timeout — %d request(s) still in flight",
		},
	}
}

// Nous is the base Spec of the Nous wrapper: 127.0.0.1:9102, rotating log with the fixed "[nous]" label,
// a hard-coded 30 s drain window, and no validate_config on the startup path (it boots with zero keys);
// only the compatibility-layer check remains.
func Nous() Spec {
	return Spec{
		Name:        NameNous,
		DefaultHost: "127.0.0.1",
		DefaultPort: Ports[NameNous],
		HostEnv:     "LISTEN_HOST",
		PortEnv:     "LISTEN_PORT",
		EnvFile:     ".env",
		Boot:        envfile.BootSpec{Defaults: []string{".env", "~/.env"}, Dialect: envfile.DialectNousBoot},
		Log: LogSpec{
			Name:         "wrapper-nous",
			Label:        "nous",
			DefaultFile:  "/root/wrapper/nous/wrapper_nous.log",
			FallbackFile: "/tmp/wrapper-nous.log",
			Rotate:       true,
		},
		Validate: ValidateCompatOnly,
		IntVars: []string{"HEARTBEAT_INTERVAL_MS", "MAX_CONCURRENT_STREAMS", "MAX_CONNECTIONS", "MAX_CONNECTIONS_PER_HOST",
			"CONNECT_TIMEOUT_SEC", "REQUEST_TIMEOUT_SEC", "STREAM_REQUEST_TIMEOUT_SEC", "STREAM_SOCK_READ_TIMEOUT_SEC",
			"RATE_LIMIT_RPM", "MODEL_CATALOG_TTL_SEC", "MODEL_CATALOG_REFRESH_SEC", "READY_PROBE_MIN_INTERVAL_SEC",
			"RESPONSES_STORE_MAX_ENTRIES", "RESPONSES_STORE_TTL_SEC", "RESPONSES_STORE_MAX_BYTES"},
		DrainSec: 30,
		Messages: Messages{
			Stopping: "[wrapper-nous] Starting graceful shutdown...",
			Drained:  "[nous] All requests drained",
			Complete: "Shutdown complete",
		},
	}
}

// OpenRouter is the base Spec of the OpenRouter wrapper: binds 0.0.0.0:9103 by default (the documented
// loopback default is not what the code does), rotating log with the "[openrouter]" label. Its
// validate_config runs only from main() in the original (not on the systemd uvicorn path), so the base
// Spec keeps the compatibility check; the service may set Validate to ValidateOpenRouter.
func OpenRouter() Spec {
	return Spec{
		Name:        NameOpenRouter,
		DefaultHost: "0.0.0.0",
		DefaultPort: Ports[NameOpenRouter],
		HostEnv:     "LISTEN_HOST",
		PortEnv:     "LISTEN_PORT",
		EnvFile:     ".env",
		Boot:        envfile.BootSpec{Dialect: envfile.DialectDotenv},
		Log: LogSpec{
			Name:         "wrapper-openrouter",
			Label:        "openrouter",
			DefaultFile:  "/root/wrapper/openrouter/openrouter.log",
			FallbackFile: "/tmp/wrapper-openrouter.log",
			Rotate:       true,
		},
		Validate: ValidateCompatOnly,
		IntVars: []string{"MODEL_CATALOG_TTL_SEC", "MODEL_CATALOG_REFRESH_SEC", "HEARTBEAT_INTERVAL_MS", "RATE_LIMIT_RPM",
			"RESPONSES_STORE_MAX_ENTRIES", "RESPONSES_STORE_TTL_SEC", "RESPONSES_STORE_MAX_BYTES"},
		Messages: Messages{
			Ready:        "[openrouter] Ready on %s:%d",
			Stopping:     "[openrouter] Starting graceful shutdown...",
			Drained:      "[openrouter] All requests drained",
			DrainTimeout: "[openrouter] Drain timeout — %d request(s) still in flight",
			Complete:     "[openrouter] Shutdown complete",
		},
	}
}

// Registry is the base Spec of the internal model-registry: env-driven bind (MODEL_REGISTRY_HOST /
// MODEL_REGISTRY_PORT, 127.0.0.1:9200), stdout-only logging.
func Registry() Spec {
	return Spec{
		Name:        NameRegistry,
		DefaultHost: "127.0.0.1",
		DefaultPort: Ports[NameRegistry],
		HostEnv:     "MODEL_REGISTRY_HOST",
		PortEnv:     "MODEL_REGISTRY_PORT",
		EnvFile:     ".env",
		Boot:        envfile.BootSpec{Dialect: envfile.DialectShared},
		Log:         LogSpec{Name: "model-registry"},
		Messages:    lifecycleDefaults(NameRegistry),
	}
}

// Dashboard is the base Spec of the unified dashboard: 127.0.0.1:9106 (the unit passes --host/--port),
// stdout-only logging.
func Dashboard() Spec {
	return Spec{
		Name:        NameDashboard,
		DefaultHost: "127.0.0.1",
		DefaultPort: Ports[NameDashboard],
		HostEnv:     "LISTEN_HOST",
		PortEnv:     "LISTEN_PORT",
		EnvFile:     ".env",
		Boot:        envfile.BootSpec{Dialect: envfile.DialectShared},
		Log:         LogSpec{Name: "wrapper-dashboard"},
		Messages:    lifecycleDefaults(NameDashboard),
	}
}
