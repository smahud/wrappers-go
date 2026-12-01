package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/telemetry"
	"go.uber.org/zap"
)

var (
	version   = "dev"
	commit    = "unknown"
	buildTime = "unknown"
)

type ModelRegistry struct {
	db     *sql.DB
	logger *zap.Logger
}

func NewModelRegistry(dataDir string, logger *zap.Logger) (*ModelRegistry, error) {
	dbPath := dataDir + "/model-registry.db"
	db, err := sql.Open("sqlite3", dbPath+"?_foreign_keys=on")
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// Create tables
	schema := `
	CREATE TABLE IF NOT EXISTS models (
		id TEXT PRIMARY KEY,
		canonical_id TEXT UNIQUE NOT NULL,
		provider TEXT NOT NULL,
		upstream_id TEXT NOT NULL,
		object_type TEXT DEFAULT 'model',
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		metadata TEXT,
		capabilities TEXT,
		streaming INTEGER DEFAULT 1,
		endpoints TEXT
	);

	CREATE INDEX IF NOT EXISTS idx_models_provider ON models(provider);
	CREATE INDEX IF NOT EXISTS idx_models_canonical ON models(canonical_id);

	CREATE TABLE IF NOT EXISTS call_plans (
		id TEXT PRIMARY KEY,
		model_id TEXT NOT NULL,
		provider TEXT NOT NULL,
		plan TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		FOREIGN KEY (model_id) REFERENCES models(id)
	);

	CREATE TABLE IF NOT EXISTS model_outcomes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		provider TEXT NOT NULL,
		model TEXT NOT NULL,
		credential_hash TEXT NOT NULL,
		outcome TEXT NOT NULL,
		latency_ms INTEGER,
		tokens_in INTEGER,
		tokens_out INTEGER,
		error_message TEXT,
		created_at INTEGER NOT NULL
	);

	CREATE INDEX IF NOT EXISTS idx_outcomes_provider_model ON model_outcomes(provider, model);
	CREATE INDEX IF NOT EXISTS idx_outcomes_created ON model_outcomes(created_at);
	`

	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("failed to create schema: %w", err)
	}

	return &ModelRegistry{db: db, logger: logger}, nil
}

func (r *ModelRegistry) Close() error {
	return r.db.Close()
}

func main() {
	var (
		showVersion = flag.Bool("version", false, "Show version and exit")
		configFile  = flag.String("config", "", "Path to .env file (default: .env)")
		dryRun      = flag.Bool("dry-run", false, "Validate config and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("wrappers-model-registry version %s (commit: %s, built: %s)\n", version, commit, buildTime)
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

	logger.Info("Starting wrappers-model-registry",
		zap.String("version", version),
		zap.String("commit", commit),
		zap.String("host", cfg.Host),
		zap.Int("port", 9200),
	)

	// Create registry
	registry, err := NewModelRegistry(cfg.DataDir, logger)
	if err != nil {
		log.Fatalf("Failed to create model registry: %v", err)
	}
	defer registry.Close()

	// Create HTTP server
	router := http.NewServeMux()

	// Health endpoint
	router.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `{"status":"healthy","service":"model-registry","version":"%s"}`, version)
	})

	// Ready endpoint
	router.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `{"status":"ready"}`)
	})

	// Version endpoint
	router.HandleFunc("/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `{"version":"%s","commit":"%s","buildTime":"%s"}`, version, commit, buildTime)
	})

	// Models endpoint
	router.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		models, err := registry.ListModels(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"object": "list",
			"data":   models,
		})
	})

	// Model by ID
	router.HandleFunc("/v1/models/", func(w http.ResponseWriter, r *http.Request) {
		modelID := r.URL.Path[len("/v1/models/"):]
		if modelID == "" {
			http.Error(w, "model ID required", http.StatusBadRequest)
			return
		}
		model, err := registry.GetModel(r.Context(), modelID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(model)
	})

	// Capabilities endpoint
	router.HandleFunc("/v1/capabilities", func(w http.ResponseWriter, r *http.Request) {
		caps, err := registry.GetCapabilities(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(caps)
	})

	// Record outcome (internal use by gateways)
	router.HandleFunc("/v1/outcomes", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var outcome struct {
			Provider        string `json:"provider"`
			Model           string `json:"model"`
			CredentialHash  string `json:"credential_hash"`
			Outcome         string `json:"outcome"`
			LatencyMs       int    `json:"latency_ms"`
			TokensIn        int    `json:"tokens_in"`
			TokensOut       int    `json:"tokens_out"`
			ErrorMessage    string `json:"error_message"`
		}
		if err := json.NewDecoder(r.Body).Decode(&outcome); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := registry.RecordOutcome(r.Context(), outcome.Provider, outcome.Model, outcome.CredentialHash, outcome.Outcome, outcome.LatencyMs, outcome.TokensIn, outcome.TokensOut, outcome.ErrorMessage); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	// Model registry uses fixed port 9200 per WRAPPER_CONTRACT.md
	server := &http.Server{
		Addr:         fmt.Sprintf("%s:9200", cfg.Host),
		Handler:      router,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	// Graceful shutdown
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh

		logger.Info("Shutdown signal received, draining...")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := server.Shutdown(ctx); err != nil {
			logger.Error("Server shutdown error", zap.Error(err))
		}
		logger.Info("Graceful shutdown complete")
	}()

	logger.Info("Model registry server listening", zap.String("addr", server.Addr))
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("Server error: %v", err)
	}
}

// ModelRegistry methods
func (r *ModelRegistry) ListModels(ctx context.Context) ([]map[string]interface{}, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, canonical_id, provider, upstream_id, object_type, created_at, updated_at, metadata, capabilities, streaming, endpoints
		FROM models
		ORDER BY created_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var models []map[string]interface{}
	for rows.Next() {
		var id, canonicalID, provider, upstreamID, objectType string
		var createdAt, updatedAt int64
		var metadata, capabilities, endpoints sql.NullString
		var streaming int

		if err := rows.Scan(&id, &canonicalID, &provider, &upstreamID, &objectType, &createdAt, &updatedAt, &metadata, &capabilities, &streaming, &endpoints); err != nil {
			return nil, err
		}

		m := map[string]interface{}{
			"id":           id,
			"canonical_id": canonicalID,
			"provider":     provider,
			"upstream_id":  upstreamID,
			"object":       objectType,
			"created":      createdAt,
			"updated_at":   updatedAt,
			"streaming":    streaming == 1,
		}
		if metadata.Valid {
			var meta map[string]interface{}
			json.Unmarshal([]byte(metadata.String), &meta)
			m["metadata"] = meta
		}
		if capabilities.Valid {
			var caps []string
			json.Unmarshal([]byte(capabilities.String), &caps)
			m["capabilities"] = caps
		}
		if endpoints.Valid {
			var eps []string
			json.Unmarshal([]byte(endpoints.String), &eps)
			m["endpoints"] = eps
		}
		models = append(models, m)
	}
	return models, rows.Err()
}

func (r *ModelRegistry) GetModel(ctx context.Context, modelID string) (map[string]interface{}, error) {
	var id, canonicalID, provider, upstreamID, objectType string
	var createdAt, updatedAt int64
	var metadata, capabilities, endpoints sql.NullString
	var streaming int

	err := r.db.QueryRowContext(ctx, `
		SELECT id, canonical_id, provider, upstream_id, object_type, created_at, updated_at, metadata, capabilities, streaming, endpoints
		FROM models WHERE id = ? OR canonical_id = ?
	`, modelID, modelID).Scan(&id, &canonicalID, &provider, &upstreamID, &objectType, &createdAt, &updatedAt, &metadata, &capabilities, &streaming, &endpoints)

	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("model not found")
	}
	if err != nil {
		return nil, err
	}

	m := map[string]interface{}{
		"id":           id,
		"canonical_id": canonicalID,
		"provider":     provider,
		"upstream_id":  upstreamID,
		"object":       objectType,
		"created":      createdAt,
		"updated_at":   updatedAt,
		"streaming":    streaming == 1,
	}
	if metadata.Valid {
		var meta map[string]interface{}
		json.Unmarshal([]byte(metadata.String), &meta)
		m["metadata"] = meta
	}
	if capabilities.Valid {
		var caps []string
		json.Unmarshal([]byte(capabilities.String), &caps)
		m["capabilities"] = caps
	}
	if endpoints.Valid {
		var eps []string
		json.Unmarshal([]byte(endpoints.String), &eps)
		m["endpoints"] = eps
	}
	return m, nil
}

func (r *ModelRegistry) GetCapabilities(ctx context.Context) (map[string]interface{}, error) {
	models, err := r.ListModels(ctx)
	if err != nil {
		return nil, err
	}

	byProvider := make(map[string][]map[string]interface{})
	for _, m := range models {
		provider := m["provider"].(string)
		byProvider[provider] = append(byProvider[provider], m)
	}

	return map[string]interface{}{
		"providers": byProvider,
		"total":     len(models),
	}, nil
}

func (r *ModelRegistry) RecordOutcome(ctx context.Context, provider, model, credentialHash, outcome string, latencyMs, tokensIn, tokensOut int, errorMessage string) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO model_outcomes (provider, model, credential_hash, outcome, latency_ms, tokens_in, tokens_out, error_message, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, provider, model, credentialHash, outcome, latencyMs, tokensIn, tokensOut, errorMessage, time.Now().Unix())
	return err
}