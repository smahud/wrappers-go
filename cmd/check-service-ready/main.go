// Parity: productions/check_service_ready.py:1-57 | DEPLOY-020
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type config struct {
	baseURL     string
	envFile     string
	isRegistry  bool
	waitSeconds float64
}

func main() {
	cfg := config{}
	flag.StringVar(&cfg.baseURL, "base-url", "", "Base URL of the service (required)")
	flag.StringVar(&cfg.envFile, "env-file", "", "Path to .env file (required)")
	flag.BoolVar(&cfg.isRegistry, "registry", false, "Probe model-registry (health only)")
	flag.Float64Var(&cfg.waitSeconds, "wait-seconds", 20.0, "Maximum wait time in seconds")
	flag.Parse()

	if cfg.baseURL == "" || cfg.envFile == "" {
		fmt.Fprintf(os.Stderr, "Usage: %s --base-url URL --env-file PATH [--registry] [--wait-seconds N]\n", os.Args[0])
		os.Exit(2)
	}

	token := readBearerToken(cfg.envFile)
	// Use time.Now() for deadline. Go's time.Time includes a monotonic clock reading
	// (since Go 1.9) and time arithmetic (Add, After) preserves and uses it when both
	// operands have it. This matches Python's time.monotonic() behavior for timeout
	// calculations and is immune to system clock adjustments.
	deadline := time.Now().Add(time.Duration(cfg.waitSeconds * float64(time.Second)))

	client := &http.Client{
		Timeout: 5 * time.Second,
	}

	for {
		ok, detail := probe(client, cfg.baseURL, token, cfg.isRegistry)
		// time.Now().After(deadline) uses monotonic clock when both have it
		if ok || time.Now().After(deadline) {
			fmt.Println(detail)
			if ok {
				os.Exit(0)
			}
			os.Exit(1)
		}
		time.Sleep(1 * time.Second)
	}
}

func readBearerToken(envFile string) string {
	data, err := os.ReadFile(envFile)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Handle 'export KEY=value' format (strip leading 'export ')
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(line[7:])
		}
		// Handle key=value, stripping quotes
		if idx := strings.Index(line, "="); idx >= 0 {
			key := strings.TrimSpace(line[:idx])
			val := strings.TrimSpace(line[idx+1:])
			if key == "BEARER_TOKEN" {
				// Strip surrounding quotes if present
				val = strings.Trim(val, `"'`)
				return strings.TrimSpace(val)
			}
		}
	}
	return ""
}

func probe(client *http.Client, baseURL, token string, isRegistry bool) (bool, string) {
	// Routes probed: /health then /ready (registry: /health only)
	routes := []string{"health"}
	if !isRegistry {
		routes = append(routes, "ready")
	}

	for _, route := range routes {
		reqURL := baseURL
		if !strings.HasSuffix(reqURL, "/") {
			reqURL += "/"
		}
		reqURL += route

		req, err := http.NewRequestWithContext(context.Background(), "GET", reqURL, nil)
		if err != nil {
			return false, fmt.Sprintf("/%s unavailable", route)
		}

		req.Header.Set("Accept", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}

		resp, err := client.Do(req)
		if err != nil {
			return false, fmt.Sprintf("/%s unavailable", route)
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
		resp.Body.Close()
		if err != nil {
			return false, fmt.Sprintf("/%s unavailable", route)
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return false, fmt.Sprintf("/%s HTTP %d", route, resp.StatusCode)
		}

		var jsonBody map[string]interface{}
		if err := json.Unmarshal(body, &jsonBody); err != nil {
			return false, fmt.Sprintf("/%s invalid JSON", route)
		}

		if route == "ready" {
			ready, ok := jsonBody["ready"].(bool)
			if !ok || !ready {
				return false, "/ready ready=false"
			}
		}

		if route == "health" {
			status, _ := jsonBody["status"].(string)
			okVal, _ := jsonBody["ok"].(bool)
			if status != "ok" && status != "healthy" && !okVal {
				return false, "/health unhealthy"
			}
		}
	}

	if isRegistry {
		return true, "registry health passed"
	}
	return true, "health and readiness passed"
}
