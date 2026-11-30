package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/gateway"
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

	// Enforce memory limit (NFR-05: Memory <100MB idle)
	// GOMEMLIMIT env var takes precedence; fallback to 100MiB default
	if err := enforceMemoryLimit(); err != nil {
		log.Printf("Warning: failed to set memory limit: %v", err)
	}

	if *showVersion {
		fmt.Printf("wrappers-go version %s (commit: %s, built: %s)\n", version, commit, buildTime)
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

	// Load persisted metrics snapshot on startup (per WRAPPER_CONTRACT.md §10)
	if metrics != nil {
		if err := metrics.LoadSnapshotFromFile(); err != nil {
			logger.Warn("Failed to load metrics snapshot", zap.Error(err))
		} else {
			logger.Info("Metrics snapshot loaded from disk")
		}
	}

	logger.Info("Starting wrappers-go",
		zap.String("version", version),
		zap.String("commit", commit),
		zap.String("host", cfg.Host),
		zap.Int("port", cfg.Port),
	)

	// Create gateway
	gw, err := gateway.New(cfg, logger, metrics)
	if err != nil {
		log.Fatalf("Failed to create gateway: %v", err)
	}

	// Start background discovery
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gw.StartDiscovery(ctx)

	// Create HTTP server
	server := &http.Server{
		Addr:         fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Handler:      gw.Router(),
		ReadTimeout:  cfg.RequestTimeout,
		WriteTimeout: cfg.RequestTimeout,
		IdleTimeout:  120 * time.Second,
	}

	// Start config reload processor (service event loop)
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// Process config reloads from watcher (loads new config, validates, signals gateway)
				cfg.ProcessReload(gw.OnConfigReloadSignal)
				// Apply any pending reload (updates providers, discovery, etc.)
				gw.ProcessPendingReload()
			}
		}
	}()

	// Graceful shutdown
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh

		logger.Info("Shutdown signal received, draining...")
		cancel()

		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.ShutdownDrain)
		defer shutdownCancel()

		if err := server.Shutdown(shutdownCtx); err != nil {
			logger.Error("Server shutdown error", zap.Error(err))
		}

		if err := gw.WaitForDrain(shutdownCtx); err != nil {
			logger.Error("Drain timeout exceeded", zap.Error(err))
		}
		logger.Info("Graceful shutdown complete")
	}()

	// Start server
	logger.Info("Server listening", zap.String("addr", server.Addr))
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("Server error: %v", err)
	}
}

// enforceMemoryLimit sets GOMEMLIMIT to prevent unbounded memory growth.
// Priority: GOMEMLIMIT env var > 100MiB default (NFR-05)
func enforceMemoryLimit() error {
	// Check if GOMEMLIMIT is already set via env
	if os.Getenv("GOMEMLIMIT") != "" {
		// GOMEMLIMIT is set externally, respect it
		return nil
	}

	// Set default memory limit to 100MiB per NFR-05
	const defaultLimit = 100 << 20 // 100 MiB
	debug.SetMemoryLimit(defaultLimit)
	return nil
}