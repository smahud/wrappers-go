// Parity: nvidia-python/src/main.py:5441-5455 | NVIDIA-001, NVIDIA-048, NVIDIA-049, DEPLOY-027, CONTRACT-004
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/gateway"
	"github.com/smahud/wrappers-go/internal/metrics"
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
		Name:        "wrappers-go",
		Version:     version,
		DefaultHost: "127.0.0.1",
		DefaultPort: 9900,
		HostEnv:     "LISTEN_HOST",
		PortEnv:     "LISTEN_PORT",
		EnvFile:     ".env",
		Boot: envfile.BootSpec{
			Dialect: envfile.DialectDotenv,
		},
		Log: app.LogSpec{
			Name:         "wrapper-gateway",
			Label:        "[gateway]",
			DefaultFile:  dataDir(nil) + "/gateway.log",
			FallbackFile: "/tmp/wrapper-gateway.log",
			Rotate:       false,
		},
		Validate: validateConfig,
		IntVars: []string{
			"LISTEN_PORT",
			"RATE_LIMIT_RPM",
			"RATE_LIMIT_COOLDOWN_SEC",
			"MAX_REQUEST_BYTES",
			"CONNECT_TIMEOUT_SEC",
			"REQUEST_TIMEOUT_SEC",
			"STREAM_SOCK_READ_TIMEOUT_SEC",
			"SHUTDOWN_DRAIN_SEC",
		},
		Build: buildGateway,
		Drain: drainGateway,
		OnStop: []func(context.Context){
			stopGateway,
		},
		Messages: app.Messages{
			Start:        "wrappers-go v%s (%s) starting",
			Ready:        "wrappers-go listening on %s:%d",
			Stopping:     "[lifecycle] wrappers-go shutting down gracefully...",
			Drained:      "[lifecycle] all requests drained",
			DrainTimeout: "[lifecycle] drain timeout — %d request(s) still in flight",
			Complete:     "[lifecycle] wrappers-go shutdown complete",
		},
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       75 * time.Second,
	}))
}

func dataDir(envFunc func(string) string) string {
	if envFunc == nil {
		return "./data"
	}
	dir := envFunc("DATA_DIR")
	if dir == "" {
		dir = "./data"
	}
	return dir
}

func validateConfig(env *envfile.View, out io.Writer) error {
	// Validate required env vars
	missing := []string{}
	if env.Get("REQUIRE_AUTH") != "false" && env.Get("DISABLE_AUTH") != "true" {
		if env.Get("BEARER_TOKEN") == "" {
			missing = append(missing, "BEARER_TOKEN")
		}
	}
	if env.Get("ADMIN_TOKEN") == "" {
		missing = append(missing, "ADMIN_TOKEN")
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
	gatewayHandler http.Handler
	gatewayMetrics *metrics.Recorder
)

func buildGateway(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
	handler, tasks, err := gateway.Build(ctx, rt)
	if err != nil {
		return nil, nil, err
	}
	gatewayHandler = handler
	return handler, tasks, nil
}

func drainGateway(ctx context.Context) error {
	// The app.Run handles draining via the Tracker in the Spec
	return nil
}

func stopGateway(ctx context.Context) {
	if gatewayMetrics != nil {
		_ = gatewayMetrics.Flush()
		_ = gatewayMetrics.Close()
	}
}
