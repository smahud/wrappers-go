// Parity: nvidia-python/src/alert_history.py:199-232 | ALERT-004
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/smahud/wrappers-go/internal/ops"
)

func main() {
	// Parse flags manually to match Python's argument handling exactly
	// Python: checks --mode flag first, then positional arg[0] if not starting with '-'
	args := os.Args[1:]
	mode := "daemon"
	n := 20

	// Python precedence: check --mode flag first
	modeIdx := -1
	for i, a := range args {
		if a == "--mode" {
			modeIdx = i
			break
		}
	}
	if modeIdx != -1 && modeIdx+1 < len(args) {
		mode = args[modeIdx+1]
	} else if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		// Then check positional arg[0] if not starting with '-'
		mode = args[0]
	}

	// Check for -n flag
	for i, a := range args {
		if a == "-n" && i+1 < len(args) {
			if val, err := strconv.Atoi(args[i+1]); err == nil {
				n = val
			}
			break
		}
	}
	if n <= 0 {
		n = 20
	}

	// Environment variables
	source := getEnv("ALERT_SOURCE", "/root/wrapper/nvidia/metrics_data/wrapper-events.jsonl")
	output := getEnv("ALERT_OUTPUT", "/root/wrapper/nvidia/metrics_data/alert-history.jsonl")
	dedupeWindow := getEnvFloat("ALERT_DEDUPE_WINDOW", 30.0) * 1000 // ms

	processor := ops.NewAlertProcessor(source, output, dedupeWindow/1000.0)

	ctx := context.Background()

	switch mode {
	case "once":
		count, err := processor.ModeOnce()
		if err != nil {
			if os.IsNotExist(err) {
				fmt.Fprintf(os.Stderr, "[alert_history] source missing: %s\n", source)
				os.Exit(2)
			}
			fmt.Fprintf(os.Stderr, "[alert_history] error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("[alert_history] once: processed %d lines\n", count)

	case "top":
		if err := processor.ModeTop(n); err != nil {
			fmt.Fprintf(os.Stderr, "[alert_history] top error: %v\n", err)
			os.Exit(1)
		}

	case "tail":
		if err := processor.ModeTail(); err != nil {
			fmt.Fprintf(os.Stderr, "[alert_history] tail error: %v\n", err)
			os.Exit(1)
		}

	case "daemon":
		if err := processor.ModeDaemon(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "[alert_history] daemon error: %v\n", err)
			os.Exit(1)
		}

	default:
		fmt.Fprintf(os.Stderr, "[alert_history] unknown mode: %s\n", mode)
		os.Exit(1)
	}
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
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
