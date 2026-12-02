// Parity: nvidia-python/src/loki_push.py:207-217 | LOKI-003
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/ops"
)

func main() {
	args := os.Args[1:]
	mode := "daemon"
	// Python: mode = sys.argv[1] if len(sys.argv) > 1 else 'daemon'
	// Support explicit 'daemon' mode argument
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		mode = args[0]
	}

	// Read environment variables in main (LOKI-001 fix)
	labels := map[string]string{"job": "wrapper-nvidia"}
	labelsJSON := os.Getenv("LOKI_LABELS_JSON")
	if labelsJSON != "" {
		if err := json.Unmarshal([]byte(labelsJSON), &labels); err != nil {
			fmt.Fprintf(os.Stderr, "[loki_push] invalid LOKI_LABELS_JSON: %v\n", err)
			os.Exit(1)
		}
	}

	cfg := ops.LokiConfig{
		PushURL:          getEnv("LOKI_PUSH_URL", "http://127.0.0.1:3100/loki/api/v1/push"),
		SourceFile:       getEnv("LOKI_SOURCE_FILE", "metrics_data/wrapper-events.jsonl"),
		BatchSize:        getEnvInt("LOKI_BATCH_SIZE", 50),
		FlushInterval:    time.Duration(getEnvFloat("LOKI_FLUSH_INTERVAL", 5.0)) * time.Second,
		Labels:           labels,
		TenantID:         os.Getenv("LOKI_TENANT_ID"),
		TLSVerify:        os.Getenv("LOKI_TLS_VERIFY") == "1",
		MaxBuffer:        getEnvInt("LOKI_MAX_BUFFER", 1000),
		AuthFailureLimit: getEnvInt("LOKI_AUTH_FAILURE_LIMIT", 3),
	}
	pusher := ops.NewLokiPusher(cfg)
	ctx := context.Background()

	switch mode {
	case "once":
		if err := pusher.Tail(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "[loki_push] once error: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("[loki_push] once mode done")

	case "daemon":
		if err := pusher.Daemon(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "[loki_push] daemon error: %v\n", err)
			os.Exit(1)
		}

	default:
		fmt.Fprintf(os.Stderr, "[loki_push] unknown mode: %s\n", mode)
		os.Exit(1)
	}
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getEnvInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		var n int
		fmt.Sscanf(v, "%d", &n)
		return n
	}
	return def
}

func getEnvFloat(key string, def float64) float64 {
	if v := os.Getenv(key); v != "" {
		var f float64
		fmt.Sscanf(v, "%f", &f)
		return f
	}
	return def
}
