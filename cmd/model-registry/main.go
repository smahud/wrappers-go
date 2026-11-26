package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// ModelRegistry provides a centralized model catalog on port 9200
type ModelRegistry struct {
	mu        sync.RWMutex
	models    map[string]*ModelEntry
	providers map[string]*ProviderEntry
	logger    *zap.Logger
	server    *http.Server
}

type ModelEntry struct {
	ID           string                 `json:"id"`
	Object       string                 `json:"object"`
	Created      int64                  `json:"created"`
	OwnedBy      string                 `json:"owned_by"`
	Metadata     map[string]interface{} `json:"metadata,omitempty"`
	Providers    []string               `json:"providers"`    // Which providers serve this model
	Capabilities []string               `json:"capabilities"` // chat, responses, messages, embeddings, etc.
	Qualified    map[string]bool        `json:"qualified"`    // Per-surface qualification
	UpdatedAt    int64                  `json:"updated_at"`
}

type ProviderEntry struct {
	Name      string                 `json:"name"`
	BaseURL   string                 `json:"base_url"`
	Models    []string               `json:"models"`
	Status    string                 `json:"status"` // healthy, degraded, down
	LastProbe int64                  `json:"last_probe"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
}

func main() {
	var (
		port     = flag.Int("port", 9200, "Port to listen on")
		dataDir  = flag.String("data-dir", "/var/lib/wrappers-go/model-registry", "Data directory")
		logLevel = flag.String("log-level", "info", "Log level")
	)
	flag.Parse()

	logger, _ := zap.NewProduction()
	defer logger.Sync()

	logger.Info("Starting Model Registry", zap.Int("port", *port), zap.String("data_dir", *dataDir))

	registry := NewModelRegistry(logger, *dataDir)

	// Setup Gin router
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(requestIDMiddleware())
	router.Use(processTimeMiddleware())

	registry.setupRoutes(router)

	// Create HTTP server
	registry.server = &http.Server{
		Addr:         fmt.Sprintf(":%d", *port),
		Handler:      router,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	// Start server
	go func() {
		logger.Info("Model Registry listening", zap.String("addr", registry.server.Addr))
		if err := registry.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server error: %v", err)
		}
	}()

	// Start background probe
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go registry.probeLoop(ctx)

	// Graceful shutdown
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	logger.Info("Shutdown signal received")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()

	if err := registry.server.Shutdown(shutdownCtx); err != nil {
		logger.Error("Server shutdown error", zap.Error(err))
	}

	logger.Info("Model Registry stopped")
}

func NewModelRegistry(logger *zap.Logger, dataDir string) *ModelRegistry {
	return &ModelRegistry{
		models:    make(map[string]*ModelEntry),
		providers: make(map[string]*ProviderEntry),
		logger:    logger.Named("model-registry"),
	}
}

func (r *ModelRegistry) setupRoutes(router *gin.Engine) {
	// Health & version
	router.GET("/health", r.handleHealth)
	router.GET("/version", r.handleVersion)

	// Model catalog
	router.GET("/v1/models", r.handleListModels)
	router.GET("/v1/models/:id", r.handleGetModel)
	router.POST("/v1/models", r.handleRegisterModel)
	router.DELETE("/v1/models/:id", r.handleDeleteModel)

	// Provider registry
	router.GET("/v1/providers", r.handleListProviders)
	router.GET("/v1/providers/:name", r.handleGetProvider)
	router.POST("/v1/providers", r.handleRegisterProvider)
	router.DELETE("/v1/providers/:name", r.handleDeleteProvider)

	// Capabilities
	router.GET("/v1/capabilities", r.handleCapabilities)
	router.GET("/v1/capabilities/:model", r.handleModelCapabilities)

	// Sync endpoint for gateway
	router.POST("/v1/sync", r.handleSync)
}

// Handlers

func (r *ModelRegistry) handleHealth(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":    "healthy",
		"service":   "model-registry",
		"models":    len(r.models),
		"providers": len(r.providers),
	})
}

func (r *ModelRegistry) handleVersion(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"version": "1.0.0",
		"service": "model-registry",
	})
}

func (r *ModelRegistry) handleListModels(c *gin.Context) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	models := make([]*ModelEntry, 0, len(r.models))
	for _, m := range r.models {
		models = append(models, m)
	}

	c.JSON(http.StatusOK, gin.H{
		"object": "list",
		"data":   models,
	})
}

func (r *ModelRegistry) handleGetModel(c *gin.Context) {
	id := c.Param("id")

	r.mu.RLock()
	model, ok := r.models[id]
	r.mu.RUnlock()

	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "model not found"})
		return
	}

	c.JSON(http.StatusOK, model)
}

func (r *ModelRegistry) handleRegisterModel(c *gin.Context) {
	var req ModelEntry
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if req.ID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "model id required"})
		return
	}

	req.Created = time.Now().Unix()
	req.UpdatedAt = time.Now().Unix()
	if req.Object == "" {
		req.Object = "model"
	}

	r.mu.Lock()
	r.models[req.ID] = &req
	r.mu.Unlock()

	r.logger.Info("Model registered", zap.String("id", req.ID), zap.Strings("providers", req.Providers))
	c.JSON(http.StatusCreated, req)
}

func (r *ModelRegistry) handleDeleteModel(c *gin.Context) {
	id := c.Param("id")

	r.mu.Lock()
	delete(r.models, id)
	r.mu.Unlock()

	c.Status(http.StatusNoContent)
}

func (r *ModelRegistry) handleListProviders(c *gin.Context) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	providers := make([]*ProviderEntry, 0, len(r.providers))
	for _, p := range r.providers {
		providers = append(providers, p)
	}

	c.JSON(http.StatusOK, gin.H{
		"object": "list",
		"data":   providers,
	})
}

func (r *ModelRegistry) handleGetProvider(c *gin.Context) {
	name := c.Param("name")

	r.mu.RLock()
	provider, ok := r.providers[name]
	r.mu.RUnlock()

	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "provider not found"})
		return
	}

	c.JSON(http.StatusOK, provider)
}

func (r *ModelRegistry) handleRegisterProvider(c *gin.Context) {
	var req ProviderEntry
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if req.Name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "provider name required"})
		return
	}

	req.LastProbe = time.Now().Unix()
	if req.Status == "" {
		req.Status = "healthy"
	}

	r.mu.Lock()
	r.providers[req.Name] = &req
	r.mu.Unlock()

	r.logger.Info("Provider registered", zap.String("name", req.Name), zap.Int("models", len(req.Models)))
	c.JSON(http.StatusCreated, req)
}

func (r *ModelRegistry) handleDeleteProvider(c *gin.Context) {
	name := c.Param("name")

	r.mu.Lock()
	delete(r.providers, name)
	r.mu.Unlock()

	c.Status(http.StatusNoContent)
}

func (r *ModelRegistry) handleCapabilities(c *gin.Context) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	capabilities := make(map[string]interface{})
	for id, model := range r.models {
		capabilities[id] = map[string]interface{}{
			"providers":    model.Providers,
			"capabilities": model.Capabilities,
			"qualified":    model.Qualified,
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"object": "capabilities",
		"data":   capabilities,
	})
}

func (r *ModelRegistry) handleModelCapabilities(c *gin.Context) {
	id := c.Param("model")

	r.mu.RLock()
	model, ok := r.models[id]
	r.mu.RUnlock()

	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "model not found"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"model":        id,
		"providers":    model.Providers,
		"capabilities": model.Capabilities,
		"qualified":    model.Qualified,
	})
}

func (r *ModelRegistry) handleSync(c *gin.Context) {
	var req struct {
		Models    []*ModelEntry    `json:"models"`
		Providers []*ProviderEntry `json:"providers"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	r.mu.Lock()
	for _, m := range req.Models {
		m.UpdatedAt = time.Now().Unix()
		r.models[m.ID] = m
	}
	for _, p := range req.Providers {
		p.LastProbe = time.Now().Unix()
		r.providers[p.Name] = p
	}
	r.mu.Unlock()

	c.JSON(http.StatusOK, gin.H{
		"synced_models":    len(req.Models),
		"synced_providers": len(req.Providers),
	})
}

func (r *ModelRegistry) probeLoop(ctx context.Context) {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.probeProviders()
		}
	}
}

func (r *ModelRegistry) probeProviders() {
	r.mu.RLock()
	providers := make([]*ProviderEntry, 0, len(r.providers))
	for _, p := range r.providers {
		providers = append(providers, p)
	}
	r.mu.RUnlock()

	for _, p := range providers {
		// Probe provider health
		client := &http.Client{Timeout: 10 * time.Second}
		resp, err := client.Get(p.BaseURL + "/health")
		status := "healthy"
		if err != nil || resp == nil || resp.StatusCode >= 500 {
			status = "down"
		} else if resp.StatusCode >= 400 {
			status = "degraded"
		}
		if resp != nil {
			resp.Body.Close()
		}

		r.mu.Lock()
		if provider, ok := r.providers[p.Name]; ok {
			provider.Status = status
			provider.LastProbe = time.Now().Unix()
		}
		r.mu.Unlock()
	}
}

// Middleware

func requestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		requestID := c.GetHeader("X-Request-ID")
		if requestID == "" {
			requestID = fmt.Sprintf("req-%d", time.Now().UnixNano())
		}
		c.Header("X-Request-ID", requestID)
		c.Next()
	}
}

func processTimeMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		c.Header("X-Process-Time", fmt.Sprintf("%d", time.Since(start).Microseconds()))
	}
}
