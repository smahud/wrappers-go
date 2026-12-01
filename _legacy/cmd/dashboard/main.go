package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/telemetry"
	"go.uber.org/zap"
)

var (
	version   = "dev"
	commit    = "unknown"
	buildTime = "unknown"
)

func main() {
	var (
		showVersion = flag.Bool("version", false, "Show version and exit")
		configFile  = flag.String("config", "", "Path to .env file (default: .env)")
		dryRun      = flag.Bool("dry-run", false, "Validate config and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("wrappers-dashboard version %s (commit: %s, built: %s)\n", version, commit, buildTime)
		os.Exit(0)
	}

	// Load configuration
	cfg, err := config.Load(*configFile)
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	if *dryRun {
		fmt.Println("Configuration validation passed")
		os.Exit(0)
	}

	// Initialize telemetry
	logger := telemetry.NewLogger(cfg.LogLevel)
	metrics := telemetry.NewMetrics(cfg.MetricsEnabled, cfg.DataDir, cfg.MetricsPersistSec)

	// Load persisted metrics snapshot on startup
	if metrics != nil {
		if err := metrics.LoadSnapshotFromFile(); err != nil {
			logger.Warn("Failed to load metrics snapshot", zap.Error(err))
		} else {
			logger.Info("Metrics snapshot loaded from disk")
		}
	}

	logger.Info("Starting wrappers-dashboard",
		zap.String("version", version),
		zap.String("commit", commit),
		zap.String("host", cfg.Host),
		zap.Int("port", 9106),
	)

	// Create dashboard HTTP server
	mux := http.NewServeMux()

	// Dashboard HTML
	mux.HandleFunc("/dashboard", handleDashboard)

	// Dashboard API endpoints (for SSE streaming)
	mux.HandleFunc("/api/dashboard/metrics", handleMetricsStream)
	mux.HandleFunc("/api/dashboard/providers", handleProvidersStatus)
	mux.HandleFunc("/api/dashboard/keys", handleKeyPoolStatus)
	mux.HandleFunc("/api/dashboard/streams", handleStreamsStatus)

	// Health endpoints
	mux.HandleFunc("/health", handleHealth)
	mux.HandleFunc("/ready", handleReady)
	mux.HandleFunc("/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"version":"%s","commit":"%s","buildTime":"%s"}`, version, commit, buildTime)
	})

	// Create HTTP server
	server := &http.Server{
		Addr:         fmt.Sprintf("%s:9106", cfg.Host),
		Handler:      mux,
		ReadTimeout:  cfg.RequestTimeout,
		WriteTimeout: cfg.RequestTimeout,
		IdleTimeout:  120 * time.Second,
	}

	// Graceful shutdown
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh

		logger.Info("Shutdown signal received, draining...")
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.ShutdownDrain)
		defer shutdownCancel()

		if err := server.Shutdown(shutdownCtx); err != nil {
			logger.Error("Server shutdown error", zap.Error(err))
		}
		logger.Info("Graceful shutdown complete")
	}()

	// Start server
	logger.Info("Dashboard server listening", zap.String("addr", server.Addr))
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("Server error: %v", err)
	}
}

func handleDashboard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, dashboardHTML)
}

func handleMetricsStream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	// Send initial metrics
	// In production, this would connect to the gateway's metrics
	// For now, send a heartbeat
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			fmt.Fprintf(w, "data: %s\n\n", `{"timestamp":`+fmt.Sprintf("%d", time.Now().UnixMilli())+`}`)
			flusher.Flush()
		}
	}
}

func handleProvidersStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"providers":{}}`)
}

func handleKeyPoolStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"key_pools":{}}`)
}

func handleStreamsStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"in_flight":0,"by_provider":{}}`)
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"status":"healthy","service":"dashboard"}`)
}

func handleReady(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"status":"ready"}`)
}

const dashboardHTML = `<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>Wrappers Go - Unified Dashboard</title>
    <style>
        * { box-sizing: border-box; margin: 0; padding: 0; }
        body { font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif; background: #f5f5f5; color: #333; }
        .header { background: #1a1a2e; color: white; padding: 1rem 2rem; display: flex; justify-content: space-between; align-items: center; }
        .header h1 { font-size: 1.5rem; }
        .header .status { display: flex; gap: 1rem; align-items: center; }
        .status-dot { width: 10px; height: 10px; border-radius: 50%; background: #4caf50; }
        .status-dot.down { background: #f44336; }
        .container { max-width: 1400px; margin: 0 auto; padding: 2rem; }
        .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(400px, 1fr)); gap: 1.5rem; }
        .card { background: white; border-radius: 8px; box-shadow: 0 2px 4px rgba(0,0,0,0.1); padding: 1.5rem; }
        .card h2 { font-size: 1.1rem; margin-bottom: 1rem; color: #1a1a2e; border-bottom: 2px solid #1a1a2e; padding-bottom: 0.5rem; }
        .provider-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 1rem; }
        .provider-card { background: #fafafa; border-radius: 6px; padding: 1rem; border: 1px solid #eee; }
        .provider-card h3 { font-size: 0.9rem; color: #666; margin-bottom: 0.5rem; }
        .provider-card .stat { display: flex; justify-content: space-between; margin: 0.25rem 0; font-size: 0.85rem; }
        .provider-card .stat .value { font-weight: 600; color: #333; }
        .key-pool-table { width: 100%; border-collapse: collapse; font-size: 0.85rem; }
        .key-pool-table th, .key-pool-table td { padding: 0.5rem; text-align: left; border-bottom: 1px solid #eee; }
        .key-pool-table th { background: #f5f5f5; font-weight: 600; color: #666; }
        .badge { display: inline-block; padding: 0.15rem 0.5rem; border-radius: 9999px; font-size: 0.7rem; font-weight: 600; }
        .badge.green { background: #e8f5e9; color: #2e7d32; }
        .badge.yellow { background: #fff8e1; color: #f57f17; }
        .badge.red { background: #fce4ec; color: #c62828; }
        .badge.gray { background: #f5f5f5; color: #757575; }
        .stream-list { display: flex; flex-direction: column; gap: 0.5rem; }
        .stream-item { background: #fafafa; border-radius: 6px; padding: 0.75rem; border: 1px solid #eee; font-size: 0.85rem; }
        .stream-item .meta { display: flex; gap: 1rem; color: #666; font-size: 0.75rem; }
        .refresh-btn { background: #1a1a2e; color: white; border: none; padding: 0.5rem 1rem; border-radius: 4px; cursor: pointer; font-size: 0.85rem; }
        .refresh-btn:hover { background: #333; }
        .metrics-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 1rem; }
        .metric-box { background: #fafafa; border-radius: 6px; padding: 1rem; text-align: center; border: 1px solid #eee; }
        .metric-box .value { font-size: 2rem; font-weight: 700; color: #1a1a2e; }
        .metric-box .label { font-size: 0.75rem; color: #666; margin-top: 0.25rem; }
        .loading { text-align: center; padding: 2rem; color: #666; }
        .error { color: #f44336; padding: 1rem; background: #fce4ec; border-radius: 4px; margin: 1rem 0; }
    </style>
</head>
<body>
    <div class="header">
        <h1>📊 Wrappers Go - Unified Dashboard</h1>
        <div class="status">
            <span id="gateway-status" class="badge gray">Gateway: Unknown</span>
            <span class="status-dot" id="status-dot"></span>
            <span>v1.0.0</span>
        </div>
    </div>
    <div class="container">
        <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 1rem;">
            <h2>System Overview</h2>
            <button class="refresh-btn" onclick="loadAll()">🔄 Refresh</button>
        </div>
        <div id="error" class="error" style="display: none;"></div>

        <div class="grid">
            <!-- Providers -->
            <div class="card">
                <h2>🔌 Providers</h2>
                <div id="providers" class="provider-grid">
                    <div class="loading">Loading providers...</div>
                </div>
            </div>

            <!-- Key Pools -->
            <div class="card">
                <h2>🔑 Key Pools</h2>
                <div id="key-pools">
                    <div class="loading">Loading key pools...</div>
                </div>
            </div>

            <!-- Active Streams -->
            <div class="card">
                <h2>📡 Active Streams</h2>
                <div id="streams" class="stream-list">
                    <div class="loading">Loading streams...</div>
                </div>
            </div>

            <!-- Metrics -->
            <div class="card">
                <h2>📈 Metrics</h2>
                <div id="metrics" class="metrics-grid">
                    <div class="loading">Loading metrics...</div>
                </div>
            </div>
        </div>
    </div>

    <script>
        async function fetchJSON(url) {
            try {
                const resp = await fetch(url);
                if (!resp.ok) throw new Error('HTTP ' + resp.status);
                return await resp.json();
            } catch (e) {
                console.error('Fetch error:', e);
                return null;
            }
        }

        function showError(msg) {
            const el = document.getElementById('error');
            el.textContent = msg;
            el.style.display = 'block';
        }

        function hideError() {
            document.getElementById('error').style.display = 'none';
        }

        async function loadProviders() {
            const data = await fetchJSON('/api/dashboard/providers');
            const container = document.getElementById('providers');
            if (!data || !data.providers) {
                container.innerHTML = '<div class="error">Failed to load providers</div>';
                return;
            }

            const providers = data.providers;
            if (Object.keys(providers).length === 0) {
                container.innerHTML = '<div class="loading">No providers configured</div>';
                return;
            }

            container.innerHTML = '';
            for (const [name, info] of Object.entries(providers)) {
                const card = document.createElement('div');
                card.className = 'provider-card';
                const enabled = info.enabled ? 'green' : 'gray';
                const healthy = info.healthy ? 'green' : 'red';
                card.innerHTML = '' +
                    '<h3>' + name + ' <span class="badge ' + enabled + '">' + (info.enabled ? 'Enabled' : 'Disabled') + '</span> <span class="badge ' + healthy + '">' + (info.healthy ? 'Healthy' : 'Down') + '</span></h3>' +
                    '<div class="stat"><span>Keys Total</span><span class="value">' + (info.keys_total || 0) + '</span></div>' +
                    '<div class="stat"><span>Available</span><span class="value">' + (info.keys_available || 0) + '</span></div>' +
                    '<div class="stat"><span>Blocked</span><span class="value">' + (info.keys_blocked || 0) + '</span></div>' +
                    '<div class="stat"><span>In Flight</span><span class="value">' + (info.in_flight || 0) + '</span></div>';
                container.appendChild(card);
            }
        }

        async function loadKeyPools() {
            const data = await fetchJSON('/api/dashboard/keys');
            const container = document.getElementById('key-pools');
            if (!data || !data.key_pools) {
                container.innerHTML = '<div class="error">Failed to load key pools</div>';
                return;
            }

            const pools = data.key_pools;
            if (Object.keys(pools).length === 0) {
                container.innerHTML = '<div class="loading">No key pools</div>';
                return;
            }

            let html = '<table class="key-pool-table"><thead><tr><th>Provider</th><th>Total</th><th>Available</th><th>Blocked</th><th>In Flight</th></tr></thead><tbody>';
            for (const [name, info] of Object.entries(pools)) {
                html += '<tr>' +
                    '<td>' + name + '</td>' +
                    '<td>' + (info.total || 0) + '</td>' +
                    '<td>' + (info.available || 0) + '</td>' +
                    '<td>' + (info.blocked || 0) + '</td>' +
                    '<td>' + (info.in_flight || 0) + '</td>' +
                '</tr>';
            }
            html += '</tbody></table>';
            container.innerHTML = html;
        }

        async function loadStreams() {
            const data = await fetchJSON('/api/dashboard/streams');
            const container = document.getElementById('streams');
            if (!data) {
                container.innerHTML = '<div class="error">Failed to load streams</div>';
                return;
            }

            const total = data.in_flight || 0;
            if (total === 0) {
                container.innerHTML = '<div class="loading">No active streams</div>';
                return;
            }

            container.innerHTML = '<div class="stat"><strong>Total In-Flight: ' + total + '</strong></div>';
            for (const [provider, count] of Object.entries(data.by_provider || {})) {
                const item = document.createElement('div');
                item.className = 'stream-item';
                item.innerHTML = '<div class="meta"><span>Provider: ' + provider + '</span><span>Streams: ' + count + '</span></div>';
                container.appendChild(item);
            }
        }

        async function loadMetrics() {
            const data = await fetchJSON('/api/dashboard/metrics');
            const container = document.getElementById('metrics');
            if (!data) {
                container.innerHTML = '<div class="error">Failed to load metrics</div>';
                return;
            }

            // This would connect to gateway metrics in production
            container.innerHTML = '' +
                '<div class="metric-box"><div class="value">--</div><div class="label">Requests/min</div></div>' +
                '<div class="metric-box"><div class="value">--</div><div class="label">p99 Latency (ms)</div></div>' +
                '<div class="metric-box"><div class="value">--</div><div class="label">Error Rate</div></div>' +
                '<div class="metric-box"><div class="value">--</div><div class="label">Active Keys</div></div>';
        }

        async function loadAll() {
            hideError();
            await Promise.all([
                loadProviders(),
                loadKeyPools(),
                loadStreams(),
                loadMetrics()
            ]);
        }

        // Auto-refresh every 10 seconds
        setInterval(loadAll, 10000);
        loadAll();
    </script>
</body>
</html>`