// Parity: common/catalog_integration.py:182-449 | AUTH-015, NOUS-052, OPENROUTER-046, OPENROUTER-047, MODEL-061, CONTRACT-048
package catalogapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/proxy"
)

// FreeOnlyConfig holds FREE_ONLY configuration.
type FreeOnlyConfig struct {
	Enabled    bool
	Allowlist  map[string]struct{}
	Provider   string
	PolicyName string
}

// FreeOnlyConfigFromEnv returns a FreeOnlyConfig parsed from the environment.
// For OpenRouter: falls back to catalog config (env_config.free_only) for ANY non-truthy value.
// For NOUS and NVIDIA: ONLY checks env var, NO catalog fallback (matches Python behavior).
// This is for request enforcement (used by WP22/WP23). NVIDIA doesn't enforce FREE_ONLY on requests;
// the /health reporting of free_only: true is handled in WP21 (ops).
func FreeOnlyConfigFromEnv(env httpx.EnvFunc, provider string) FreeOnlyConfig {
	enabled := false
	freeOnlyEnv := strings.ToLower(strings.TrimSpace(env("FREE_ONLY")))
	switch freeOnlyEnv {
	case "yes", "true", "1", "on", "y":
		enabled = true
	default:
		// For OpenRouter only: fall back to catalog config for non-truthy values.
		// For NOUS and NVIDIA: do NOT fall back (Python behavior).
		if provider == "openrouter" {
			if catalogFreeOnly(env) {
				enabled = true
			}
		}
	}

	allowlist := map[string]struct{}{}
	if raw := strings.TrimSpace(env("FREE_MODEL_ALLOWLIST")); raw != "" {
		for _, m := range strings.Split(raw, ",") {
			m = strings.TrimSpace(m)
			if m != "" {
				allowlist[m] = struct{}{}
			}
		}
	}

	policyName := "provider_free_suffix_only"
	switch provider {
	case "nvidia":
		policyName = "provider_inherent_free"
	case "nous":
		policyName = "free_suffix_or_allowlist"
	}

	return FreeOnlyConfig{
		Enabled:    enabled,
		Allowlist:  allowlist,
		Provider:   provider,
		PolicyName: policyName,
	}
}

// catalogFreeOnlyCached holds the cached catalog FREE_ONLY value.
// Computed once at Mount time to avoid filesystem I/O on request path.
var catalogFreeOnlyCached atomic.Bool
var catalogFreeOnlyComputed atomic.Bool

// catalogFreeOnly checks the catalog config fallback (env_config.free_only).
// This replicates Python's _catalog_free_only() fallback.
// The result is cached after first computation.
func catalogFreeOnly(env httpx.EnvFunc) bool {
	// Fast path: return cached value if already computed
	if catalogFreeOnlyComputed.Load() {
		return catalogFreeOnlyCached.Load()
	}

	// Compute the value (only runs once)
	result := computeCatalogFreeOnly(env)

	// Store in cache
	catalogFreeOnlyCached.Store(result)
	catalogFreeOnlyComputed.Store(true)

	return result
}

// computeCatalogFreeOnly performs the actual filesystem lookup for FREE_ONLY in catalog .env files.
// This is separated to allow testing and to make the caching logic clear.
func computeCatalogFreeOnly(env httpx.EnvFunc) bool {
	// The catalog config reads from .env files in the model_fetcher directory.
	// We replicate the logic by checking common locations for a .env file with FREE_ONLY.
	// In practice, the Python env_config loads .env from the model_fetcher repo root.
	// We check the same candidate paths that CATALOG_REPO resolution uses.
	candidatePaths := catalogCandidatePaths(env)
	for _, p := range candidatePaths {
		envPath := filepath.Join(p, ".env")
		if _, err := os.Stat(envPath); err == nil {
			// Parse the .env file for FREE_ONLY
			if val := parseEnvFileForFreeOnly(envPath); val != "" {
				switch strings.ToLower(strings.TrimSpace(val)) {
				case "yes", "true", "1", "on", "y":
					return true
				}
			}
		}
		// Also check .env.local
		envLocalPath := filepath.Join(p, ".env.local")
		if _, err := os.Stat(envLocalPath); err == nil {
			if val := parseEnvFileForFreeOnly(envLocalPath); val != "" {
				switch strings.ToLower(strings.TrimSpace(val)) {
				case "yes", "true", "1", "on", "y":
					return true
				}
			}
		}
	}
	return false
}

// parseEnvFileForFreeOnly parses a .env file and returns the FREE_ONLY value if found.
func parseEnvFileForFreeOnly(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(line[len("export "):])
		}
		if !strings.Contains(line, "=") {
			continue
		}
		key, val, _ := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if len(val) >= 2 && val[0] == val[len(val)-1] && (val[0] == '"' || val[0] == '\'') {
			val = val[1 : len(val)-1]
		} else {
			if idx := strings.Index(val, " #"); idx >= 0 {
				val = strings.TrimSpace(val[:idx])
			}
		}
		if key == "FREE_ONLY" {
			return val
		}
	}
	return ""
}

// testCatalogCandidatePathsOverride is a test-only hook to override catalog candidate paths.
// If set, this function is used instead of the default catalogCandidatePaths.
var testCatalogCandidatePathsOverride func(httpx.EnvFunc) []string

// catalogCandidatePaths returns the candidate paths for CATALOG_REPO resolution,
// matching Python's _CANDIDATE_PATHS in catalog_integration.py.
// Uses the provided env function to get CATALOG_REPO (for testability).
func catalogCandidatePaths(env httpx.EnvFunc) []string {
	// Test hook: if override is set, use it
	if testCatalogCandidatePathsOverride != nil {
		return testCatalogCandidatePathsOverride(env)
	}
	var paths []string
	// 1. CATALOG_REPO env var (use provided env function, not os.Getenv)
	if envVal := env("CATALOG_REPO"); envVal != "" {
		paths = append(paths, envVal)
	}
	// 2-3. Relative to this file's location (parents[2]/model_fetcher, parents[3]/model_fetcher)
	// In Go, we use the working directory or a known base. Since this is library code,
	// we use common deployment locations.
	// 4. /root/wrapper/model_fetcher
	paths = append(paths, "/root/wrapper/model_fetcher")
	// 5. /root/project/model_fetcher
	paths = append(paths, "/root/project/model_fetcher")
	// 6. /root/model_fetcher
	paths = append(paths, "/root/model_fetcher")
	// 7. /home/user/model_fetcher
	paths = append(paths, "/home/user/model_fetcher")
	return paths
}

// resolveCatalogRepo finds the catalog_queries.py module using Python's resolution logic.
// Returns the path if found, empty string otherwise.
// Uses the provided env function to get CATALOG_REPO (for testability).
func resolveCatalogRepo(env httpx.EnvFunc) string {
	// 1. CATALOG_REPO env var
	if envVal := env("CATALOG_REPO"); envVal != "" {
		if _, err := os.Stat(filepath.Join(envVal, "catalog_queries.py")); err == nil {
			return envVal
		}
		if _, err := os.Stat(filepath.Join(envVal, "src", "catalog_queries.py")); err == nil {
			return envVal
		}
	}
	// 2-7. Other candidate paths
	candidates := catalogCandidatePaths(env)
	if len(candidates) > 1 {
		for _, p := range candidates[1:] { // Skip the first (env var) since we handled it
			if p == "" {
				continue
			}
			// Check for catalog_queries.py in root or src/
			queriesPath := filepath.Join(p, "catalog_queries.py")
			if _, err := os.Stat(queriesPath); err == nil {
				return p
			}
			srcQueriesPath := filepath.Join(p, "src", "catalog_queries.py")
			if _, err := os.Stat(srcQueriesPath); err == nil {
				return p
			}
		}
	}
	return ""
}

// IsFreeModel reports whether modelID is considered free under FREE_ONLY.
// Behavior depends on PolicyName:
// - provider_inherent_free (NVIDIA): all models are free
// - free_suffix_or_allowlist (NOUS): suffix :free/-free OR allowlist
// - provider_free_suffix_only (OpenRouter): suffix :free/-free ONLY (no allowlist)
func IsFreeModel(cfg FreeOnlyConfig, modelID string) bool {
	if !cfg.Enabled {
		return true // FREE_ONLY not enabled, all models allowed
	}
	if modelID == "" {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(modelID))

	// Check suffix first (common to all policies)
	isFreeSuffix := strings.HasSuffix(lower, ":free") || strings.HasSuffix(lower, "-free")

	switch cfg.PolicyName {
	case "provider_inherent_free":
		// NVIDIA: all NIM models are inherently free
		return true
	case "free_suffix_or_allowlist":
		// NOUS: free suffix OR allowlist
		if isFreeSuffix {
			return true
		}
		if _, ok := cfg.Allowlist[modelID]; ok {
			return true
		}
		if _, ok := cfg.Allowlist[lower]; ok {
			return true
		}
		return false
	case "provider_free_suffix_only":
		// OpenRouter: ONLY free suffix, no allowlist
		return isFreeSuffix
	default:
		// Default to suffix-only for unknown providers
		return isFreeSuffix
	}
}

// FreeOnlyError returns an Anthropic-shaped error for a blocked model.
// Matches Python NOUS free_only_error: code "free_only_restricted", param "model".
func FreeOnlyError(modelID string) *jsonedit.Obj {
	err := jsonedit.NewObj()
	err.Set("type", "invalid_request_error")
	err.Set("code", "free_only_restricted")
	err.Set("param", "model")
	err.Set("message", fmt.Sprintf(`Model "%s" is blocked by FREE_ONLY=yes. Only model ids containing "free" are allowed. Set FREE_ONLY=no to allow paid models, or request a free model id.`, modelID))
	return err
}

// CatalogBackend is the optional catalog data source.
// When nil, all catalog routes return "Catalog not available".
type CatalogBackend interface {
	Health() (ok bool, dbPresent bool)
	Stats() (data map[string]interface{}, err error)
	Providers() (providers []string, err error)
	Models(query string, modality string, tier string, workingOnly bool, freeOnly bool, publisher string, limit int) (count int, models []interface{}, err error)
	Model(id string) (data map[string]interface{}, err error)
	ProviderModels(provider string, query string, freeOnly bool, limit int) (count int, models []interface{}, err error)
	KeysStatus() (data map[string]interface{}, err error)
	HasManagement() (has bool)
}

// mcpToolsBackend defines the MCP tools interface.
type mcpToolsBackend interface {
	SearchModels(query, modality, tier string, workingOnly, freeOnly bool, publisher string, limit int) (string, error)
	GetModel(catalogID string) (string, error)
	ListProviders() (string, error)
	SearchProviderModels(provider, query string, freeOnly bool, limit int) (string, error)
}

// Mount mounts the catalog and MCP routes on the router.
// For NOUS provider (NOUS-052): if catalog repo is absent, routes are NOT mounted (catch-all 404 applies).
// For NVIDIA: same as NOUS - don't mount MCP routes when catalog unavailable (Python behavior).
// For OpenRouter: mount routes but return appropriate "not available" responses.
func Mount(r *httpx.Router, d *proxy.Deps) {
	if r == nil || d == nil {
		return
	}

	// Get provider name from model registry
	provider := "unknown"
	if d.Model != nil {
		provider = d.Model.Provider()
	}

	// Check for catalog availability via Python's resolution logic
	env := httpx.EnvFunc(d.Env)
	catalogRepo := resolveCatalogRepo(env)
	var backend CatalogBackend
	if catalogRepo != "" {
		// Catalog repo found but backend loading is deferred to WP13 (internal/catalog).
		// For now, backend remains nil so routes return "Catalog not available".
		// This avoids creating an unavailableBackend that would incorrectly affect MCP availability.
		backend = nil
	} else {
		backend = nil
	}

	// Prime the catalog FREE_ONLY cache at startup to avoid I/O on request path.
	// This matches Python's module-level evaluation of _catalog_free_only().
	_ = catalogFreeOnly(env)

	// For NOUS provider (NOUS-052): always mount health endpoint; full catalog routes only when catalog repo found
	// For NVIDIA: same behavior as NOUS for MCP routes (Python doesn't mount MCP when catalog unavailable).
	// For OpenRouter: always mount catalog routes.
	if provider == "nous" || provider == "nvidia" {
		// Always mount health endpoint for NOUS/NVIDIA
		mountHealthEndpoint(r, d, backend, provider)
		if catalogRepo != "" {
			mountCatalogRoutesFull(r, d, backend, provider)
		}
		// MCP routes for NOUS/NVIDIA: only mount when catalog repo found
		if catalogRepo != "" {
			mountMCPRoutes(r, d, backend, provider)
		}
	} else {
		// For other providers (OpenRouter): always mount catalog routes
		mountCatalogRoutes(r, d, backend, provider)
		mountMCPRoutes(r, d, backend, provider)
	}
}

func mountCatalogRoutes(r *httpx.Router, d *proxy.Deps, backend CatalogBackend, provider string) {
	// /catalog/health
	r.Get("/catalog/health", func(w *httpx.Writer, req *http.Request) {
		if backend == nil {
			// Provider-specific response when backend not available
			if provider == "openrouter" {
				// Python OpenRouter: {"ok": false, "catalog": "not_available"}
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"ok":      false,
					"catalog": "not_available",
				})
			} else {
				// Python catalog_integration.py (NOUS/NVIDIA): {"ok": false, "reason": "not_loaded"}
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"ok":     false,
					"reason": "not_loaded",
				})
			}
			return
		}
		ok, dbPresent := backend.Health()
		if !ok {
			if provider == "openrouter" {
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"ok":      false,
					"catalog": "not_available",
				})
			} else {
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"ok":     false,
					"reason": "not_loaded",
				})
			}
			return
		}
		// Provider-specific response when backend available
		if provider == "openrouter" {
			// Python OpenRouter: {"ok": <bool>, "catalog": "available"|"db_missing"}
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"ok":      dbPresent,
				"catalog": map[bool]string{true: "available", false: "db_missing"}[dbPresent],
			})
		} else {
			// Python catalog_integration.py: {"ok": <bool>, "db": "present"|"missing"}
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"ok": dbPresent,
				"db": map[bool]string{true: "present", false: "missing"}[dbPresent],
			})
		}
	})

	// /catalog/stats
	r.Get("/catalog/stats", func(w *httpx.Writer, req *http.Request) {
		if backend == nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		stats, err := backend.Stats()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		writeJSON(w, http.StatusOK, stats)
	})

	// /catalog/providers
	r.Get("/catalog/providers", func(w *httpx.Writer, req *http.Request) {
		if backend == nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		providers, err := backend.Providers()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"providers": providers})
	})

	// /catalog/models
	r.Get("/catalog/models", func(w *httpx.Writer, req *http.Request) {
		if backend == nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		q := req.URL.Query()

		// Validate query parameters (FastAPI behavior: 422 for invalid types)
		limit, err := parseLimitParam(q.Get("limit"))
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
				"detail": []map[string]string{{"msg": "Input should be a valid integer", "type": "type_error.integer"}},
			})
			return
		}

		workingOnly, err := parseBoolParam(q.Get("working_only"), "working_only")
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
				"detail": []map[string]string{{"msg": "Input should be a valid boolean", "type": "type_error.bool"}},
			})
			return
		}

		freeOnly, err := parseBoolParam(q.Get("free_only"), "free_only")
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
				"detail": []map[string]string{{"msg": "Input should be a valid boolean", "type": "type_error.bool"}},
			})
			return
		}

		query := q.Get("q")
		modality := q.Get("modality")
		tier := q.Get("tier")
		publisher := q.Get("publisher")

		count, models, err := backend.Models(query, modality, tier, workingOnly, freeOnly, publisher, limit)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"count":  count,
			"models": models,
		})
	})

	// /catalog/model
	r.Get("/catalog/model", func(w *httpx.Writer, req *http.Request) {
		id := req.URL.Query().Get("id")
		if id == "" {
			// Python OpenRouter returns exactly: {"error": "Missing 'id' parameter (use catalog_id format: publisher/slug)"}
			// Python catalog_integration.py returns: {"error": "Missing 'id' parameter"}
			// Check for missing id BEFORE checking backend (matches Python behavior)
			var errMsg string
			if provider == "openrouter" {
				errMsg = "Missing 'id' parameter (use catalog_id format: publisher/slug)"
			} else {
				errMsg = "Missing 'id' parameter"
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": errMsg,
			})
			return
		}
		if backend == nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		model, err := backend.Model(id)
		if err != nil {
			// Python returns "Catalog not available" when DB missing
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		if model == nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Model not found"})
			return
		}
		writeJSON(w, http.StatusOK, model)
	})

	// /catalog/provider-models
	r.Get("/catalog/provider-models", func(w *httpx.Writer, req *http.Request) {
		if backend == nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		q := req.URL.Query()
		providerParam := q.Get("provider")
		query := q.Get("q")

		freeOnly, err := parseBoolParam(q.Get("free_only"), "free_only")
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
				"detail": []map[string]string{{"msg": "Input should be a valid boolean", "type": "type_error.bool"}},
			})
			return
		}

		limit, err := parseLimitParam(q.Get("limit"))
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
				"detail": []map[string]string{{"msg": "Input should be a valid integer", "type": "type_error.integer"}},
			})
			return
		}

		count, models, err := backend.ProviderModels(providerParam, query, freeOnly, limit)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"count":  count,
			"models": models,
		})
	})

	// /catalog/keys-status (only if management available)
	if backend != nil && backend.HasManagement() {
		r.Get("/catalog/keys-status", func(w *httpx.Writer, req *http.Request) {
			status, err := backend.KeysStatus()
			if err != nil {
				writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
				return
			}
			writeJSON(w, http.StatusOK, status)
		})
	}
}

// parseLimitParam parses and validates the limit query parameter.
// Returns (limit, error). On error, returns 0 and an error.
// Valid range: 1-500. Empty string defaults to 50.
func parseLimitParam(s string) (int, error) {
	if s == "" {
		return 50, nil
	}
	val, err := strconv.ParseInt(s, 10, 32)
	if err != nil {
		return 0, err
	}
	if val < 1 {
		return 0, fmt.Errorf("limit must be >= 1")
	}
	if val > 500 {
		return 500, nil
	}
	return int(val), nil
}

// parseBoolParam parses and validates a boolean query parameter.
// Only "true" and "false" (case-insensitive) are valid.
// Empty string defaults to false.
func parseBoolParam(s, paramName string) (bool, error) {
	if s == "" {
		return false, nil
	}
	lower := strings.ToLower(s)
	if lower == "true" {
		return true, nil
	}
	if lower == "false" {
		return false, nil
	}
	return false, fmt.Errorf("invalid boolean value for %s: %s", paramName, s)
}

// mountHealthEndpoint mounts only the /catalog/health endpoint for NOUS/NVIDIA
func mountHealthEndpoint(r *httpx.Router, d *proxy.Deps, backend CatalogBackend, provider string) {
	// /catalog/health
	r.Get("/catalog/health", func(w *httpx.Writer, req *http.Request) {
		if backend == nil {
			// Provider-specific response when backend not available
			if provider == "openrouter" {
				// Python OpenRouter: {"ok": false, "catalog": "not_available"}
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"ok":      false,
					"catalog": "not_available",
				})
			} else {
				// Python catalog_integration.py (NOUS/NVIDIA): {"ok": false, "reason": "not_loaded"}
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"ok":     false,
					"reason": "not_loaded",
				})
			}
			return
		}
		ok, dbPresent := backend.Health()
		if !ok {
			if provider == "openrouter" {
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"ok":      false,
					"catalog": "not_available",
				})
			} else {
				writeJSON(w, http.StatusOK, map[string]interface{}{
					"ok":     false,
					"reason": "not_loaded",
				})
			}
			return
		}
		// Provider-specific response when backend available
		if provider == "openrouter" {
			// Python OpenRouter: {"ok": <bool>, "catalog": "available"|"db_missing"}
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"ok":      dbPresent,
				"catalog": map[bool]string{true: "available", false: "db_missing"}[dbPresent],
			})
		} else {
			// Python catalog_integration.py: {"ok": <bool>, "db": "present"|"missing"}
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"ok": dbPresent,
				"db": map[bool]string{true: "present", false: "missing"}[dbPresent],
			})
		}
	})
}

// mountCatalogRoutesFull mounts the full catalog routes (stats, providers, models, model) for NOUS/NVIDIA when catalog repo is found
func mountCatalogRoutesFull(r *httpx.Router, d *proxy.Deps, backend CatalogBackend, provider string) {
	// /catalog/stats
	r.Get("/catalog/stats", func(w *httpx.Writer, req *http.Request) {
		if backend == nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		stats, err := backend.Stats()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		writeJSON(w, http.StatusOK, stats)
	})

	// /catalog/providers
	r.Get("/catalog/providers", func(w *httpx.Writer, req *http.Request) {
		if backend == nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		providers, err := backend.Providers()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"providers": providers})
	})

	// /catalog/models
	r.Get("/catalog/models", func(w *httpx.Writer, req *http.Request) {
		if backend == nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		q := req.URL.Query()

		// Validate query parameters (FastAPI behavior: 422 for invalid types)
		limit, err := parseLimitParam(q.Get("limit"))
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
				"detail": []map[string]string{{"msg": "Input should be a valid integer", "type": "type_error.integer"}},
			})
			return
		}

		workingOnly, err := parseBoolParam(q.Get("working_only"), "working_only")
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
				"detail": []map[string]string{{"msg": "Input should be a valid boolean", "type": "type_error.bool"}},
			})
			return
		}

		freeOnly, err := parseBoolParam(q.Get("free_only"), "free_only")
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{
				"detail": []map[string]string{{"msg": "Input should be a valid boolean", "type": "type_error.bool"}},
			})
			return
		}

		query := q.Get("q")
		modality := q.Get("modality")
		tier := q.Get("tier")
		publisher := q.Get("publisher")

		count, models, err := backend.Models(query, modality, tier, workingOnly, freeOnly, publisher, limit)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"count":  count,
			"models": models,
		})
	})

	// /catalog/model
	r.Get("/catalog/model", func(w *httpx.Writer, req *http.Request) {
		id := req.URL.Query().Get("id")
		if id == "" {
			// Python OpenRouter returns exactly: {"error": "Missing 'id' parameter (use catalog_id format: publisher/slug)"}
			// Python catalog_integration.py returns: {"error": "Missing 'id' parameter"}
			// Check for missing id BEFORE checking backend (matches Python behavior)
			var errMsg string
			if provider == "openrouter" {
				errMsg = "Missing 'id' parameter (use catalog_id format: publisher/slug)"
			} else {
				errMsg = "Missing 'id' parameter"
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": errMsg,
			})
			return
		}
		if backend == nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		model, err := backend.Model(id)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		if model == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Model not found"})
			return
		}
		writeJSON(w, http.StatusOK, model)
	})

	// /catalog/provider-models
	r.Get("/catalog/provider-models", func(w *httpx.Writer, req *http.Request) {
		providerParam := req.URL.Query().Get("provider")
		if providerParam == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing 'provider' parameter"})
			return
		}
		if backend == nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		// ProviderModels requires (provider, query, freeOnly, limit)
		// This endpoint only filters by provider, so pass defaults for others
		count, models, err := backend.ProviderModels(providerParam, "", false, 1000)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]string{"error": "Catalog not available"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"count":  count,
			"models": models,
		})
	})
}

func mountMCPRoutes(r *httpx.Router, d *proxy.Deps, backend CatalogBackend, provider string) {
	// MCP is available only when catalog backend is available and reports MCP as available
	mcpAvailable := backend != nil && isMCPAvailable(backend)
	log := logx.Discard()

	// Provider-specific MCP auth behavior (AUTH-015):
	// - NVIDIA: GET /mcp/sse public at middleware, endpoint enforces auth; POST /mcp/messages auth at both
	// - NOUS: both endpoints enforce endpoint auth
	// - OpenRouter: GET /mcp/sse public (no endpoint auth), POST /mcp/messages auth at middleware (no endpoint auth)
	//
	// Since catalogapi is shared and mounted after provider middleware, we implement
	// the ENDPOINT-LEVEL auth behavior here. Middleware behavior is handled by each
	// provider's httpx stack preset.

	// GET /mcp/sse - SSE endpoint
	r.Get("/mcp/sse", func(w *httpx.Writer, req *http.Request) {
		if !mcpAvailable {
			// MCP not available because catalog backend is not loaded.
			// This matches Python behavior: setup_mcp_server returns early if not _HAS_CATALOG.
			writeMCPUnavailable(w)
			return
		}

		// Provider-specific endpoint auth
		needsEndpointAuth := false
		switch provider {
		case "nvidia":
			// NVIDIA: endpoint enforces auth for GET /mcp/sse
			needsEndpointAuth = true
		case "nous":
			// NOUS: endpoint enforces auth for GET /mcp/sse
			needsEndpointAuth = true
		case "openrouter":
			// OpenRouter: GET /mcp/sse is public, NO endpoint auth
			needsEndpointAuth = false
		default:
			// Default to requiring auth for unknown providers
			needsEndpointAuth = true
		}

		if needsEndpointAuth {
			authResult := checkMCPAuth(req, d, log, "/mcp/sse")
			if !authResult.OK {
				writeMCPAuthError(w, authResult)
				return
			}
		}
		// MCP SSE transport implementation is deferred (LOW priority per design Q6).
		// When catalog backend is available but MCP not implemented, return 501 Not Implemented
		// to distinguish from "catalog not available" (503).
		writeMCPNotImplemented(w)
	})

	// POST /mcp/messages - JSON-RPC endpoint
	r.Post("/mcp/messages", func(w *httpx.Writer, req *http.Request) {
		if !mcpAvailable {
			writeMCPUnavailable(w)
			return
		}

		// Provider-specific endpoint auth
		needsEndpointAuth := false
		switch provider {
		case "nvidia":
			// NVIDIA: endpoint enforces auth for POST /mcp/messages
			needsEndpointAuth = true
		case "nous":
			// NOUS: endpoint enforces auth for POST /mcp/messages
			needsEndpointAuth = true
		case "openrouter":
			// OpenRouter: POST /mcp/messages auth at middleware, NO endpoint auth
			needsEndpointAuth = false
		default:
			needsEndpointAuth = true
		}

		if needsEndpointAuth {
			authResult := checkMCPAuth(req, d, log, "/mcp/messages")
			if !authResult.OK {
				writeMCPAuthError(w, authResult)
				return
			}
		}
		// MCP JSON-RPC implementation is deferred (LOW priority per design Q6).
		writeMCPNotImplemented(w)
	})
}

func isMCPAvailable(backend CatalogBackend) bool {
	// For now, MCP is only available if the backend is not an unavailableBackend
	// In a real implementation, this would check if the catalog has MCP tools
	_, isUnavailable := backend.(*unavailableBackend)
	return !isUnavailable
}

func checkMCPAuth(req *http.Request, d *proxy.Deps, log *logx.Logger, surface string) httpx.AuthResult {
	// Use the common auth check with the correct surface parameter
	env := httpx.EnvFunc(d.Env)
	return httpx.CheckAuth(req.Header, env, "BEARER_TOKEN", surface, log)
}

func writeMCPUnavailable(w *httpx.Writer) {
	body := map[string]interface{}{
		"error": map[string]string{
			"message": "MCP not available",
			"type":    "api_error",
		},
	}
	bodyBytes, _ := json.Marshal(body)
	_ = httpx.WriteJSON(w, http.StatusServiceUnavailable, bodyBytes, nil)
}

// writeMCPNotImplemented returns 501 when catalog is available but MCP transport is not implemented.
// This distinguishes "catalog not loaded" (503) from "MCP not implemented" (501).
// Design Q6: MCP is LOW priority and cuttable.
func writeMCPNotImplemented(w *httpx.Writer) {
	body := map[string]interface{}{
		"error": map[string]string{
			"message": "MCP transport not implemented",
			"type":    "api_error",
		},
	}
	bodyBytes, _ := json.Marshal(body)
	_ = httpx.WriteJSON(w, http.StatusNotImplemented, bodyBytes, nil)
}

func writeMCPAuthError(w *httpx.Writer, authResult httpx.AuthResult) {
	body := map[string]interface{}{
		"error": map[string]string{
			"message": authResult.Message,
			"type":    "authentication_error",
		},
	}
	bodyBytes, _ := json.Marshal(body)
	_ = httpx.WriteJSON(w, authResult.Status, bodyBytes, nil)
}

func writeJSON(w *httpx.Writer, status int, v interface{}) {
	bodyBytes, _ := json.Marshal(v)
	_ = httpx.WriteJSON(w, status, bodyBytes, nil)
}

// unavailableBackend is a CatalogBackend that reports "not available" for all operations.
// Kept for potential future use or testing, but not used in Mount() currently.
type unavailableBackend struct {
	provider string
}

func (b *unavailableBackend) Health() (bool, bool) { return false, false }
func (b *unavailableBackend) Stats() (map[string]interface{}, error) {
	return nil, fmt.Errorf("not available")
}
func (b *unavailableBackend) Providers() ([]string, error) { return nil, fmt.Errorf("not available") }
func (b *unavailableBackend) Models(query, modality, tier string, workingOnly, freeOnly bool, publisher string, limit int) (int, []interface{}, error) {
	return 0, nil, fmt.Errorf("not available")
}
func (b *unavailableBackend) Model(id string) (map[string]interface{}, error) {
	return nil, fmt.Errorf("not available")
}
func (b *unavailableBackend) ProviderModels(provider, query string, freeOnly bool, limit int) (int, []interface{}, error) {
	return 0, nil, fmt.Errorf("not available")
}
func (b *unavailableBackend) KeysStatus() (map[string]interface{}, error) {
	return nil, fmt.Errorf("not available")
}
func (b *unavailableBackend) HasManagement() bool { return false }

// MountWithBackend is a test helper that allows injecting a mock backend.
func MountWithBackend(r *httpx.Router, d *proxy.Deps, backend CatalogBackend) {
	if r == nil || d == nil {
		return
	}
	provider := "test"
	if d.Model != nil {
		provider = d.Model.Provider()
	}
	mountCatalogRoutes(r, d, backend, provider)
	mountMCPRoutes(r, d, backend, provider)
}

// ResetCatalogFreeOnlyCache resets the catalog FREE_ONLY cache for testing purposes.
// This should only be called from tests.
func ResetCatalogFreeOnlyCache() {
	catalogFreeOnlyComputed.Store(false)
	catalogFreeOnlyCached.Store(false)
}
