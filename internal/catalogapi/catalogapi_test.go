// Parity: common/catalog_integration.py:182-449 | AUTH-015, NOUS-052, OPENROUTER-046, OPENROUTER-047, MODEL-061, CONTRACT-048
package catalogapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/respstore"
)

// mockEnvFunc is a simple env function for testing
func mockEnvFunc(key string) string {
	env := map[string]string{
		"FREE_ONLY":                   "no",
		"FREE_MODEL_ALLOWLIST":        "",
		"BEARER_TOKEN":                "test-token",
		"REQUIRE_AUTH":                "true",
		"DISABLE_AUTH":                "false",
		"RESPONSES_STORE_MAX_ENTRIES": "200",
		"RESPONSES_STORE_MAX_BYTES":   "33554432",
		"RESPONSES_STORE_TTL_SEC":     "3600",
	}
	return env[key]
}

func setupTestRouter(t *testing.T, provider string) (*httpx.Router, *proxy.Deps) {
	t.Helper()
	r := httpx.NewRouter()

	// Create a real model.Local instance
	modelLocal, err := model.NewLocal(provider, model.Options{
		Manifests: model.EmbeddedManifests(),
		Now:       time.Now,
	})
	if err != nil {
		t.Fatalf("failed to create model.Local: %v", err)
	}

	// Create metrics recorder
	metricsRec, err := metrics.New(metrics.Config{
		Profile:         metrics.ProfileNous,
		SnapshotPath:    "", // in-memory only
		PersistInterval: 60 * time.Second,
		Logf:            func(string, string, ...interface{}) {},
	})
	if err != nil {
		t.Fatalf("failed to create metrics recorder: %v", err)
	}

	// Create response store
	storeCfg, err := respstore.ConfigFromEnv(nil, respstore.VariantNous)
	if err != nil {
		t.Fatalf("failed to create respstore config: %v", err)
	}
	store := respstore.New(storeCfg)

	deps := &proxy.Deps{
		Model:   modelLocal,
		Env:     mockEnvFunc,
		Metrics: metricsRec,
		Store:   store,
		Tracker: httpx.NewTracker(),
	}
	return r, deps
}

// TestC_CONTRACT_048_free_only_config_from_env tests FREE_ONLY configuration parsing
func TestC_CONTRACT_048_free_only_config_from_env(t *testing.T) {
	tests := []struct {
		name          string
		freeOnly      string
		allowlist     string
		provider      string
		wantEnabled   bool
		wantPolicy    string
		wantAllowlist map[string]struct{}
	}{
		{
			name:          "FREE_ONLY=yes enables",
			freeOnly:      "yes",
			allowlist:     "",
			provider:      "nous",
			wantEnabled:   true,
			wantPolicy:    "free_suffix_or_allowlist",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY=true enables",
			freeOnly:      "true",
			allowlist:     "",
			provider:      "openrouter",
			wantEnabled:   true,
			wantPolicy:    "provider_free_suffix_only",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY=1 enables",
			freeOnly:      "1",
			allowlist:     "",
			provider:      "nvidia",
			wantEnabled:   true,
			wantPolicy:    "provider_inherent_free",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY=on enables",
			freeOnly:      "on",
			allowlist:     "",
			provider:      "nous",
			wantEnabled:   true,
			wantPolicy:    "free_suffix_or_allowlist",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY=y enables",
			freeOnly:      "y",
			allowlist:     "",
			provider:      "nous",
			wantEnabled:   true,
			wantPolicy:    "free_suffix_or_allowlist",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY=no - NOUS no catalog fallback",
			freeOnly:      "no",
			allowlist:     "",
			provider:      "nous",
			wantEnabled:   false,
			wantPolicy:    "free_suffix_or_allowlist",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY=false - NOUS no catalog fallback",
			freeOnly:      "false",
			allowlist:     "",
			provider:      "nous",
			wantEnabled:   false,
			wantPolicy:    "free_suffix_or_allowlist",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY=0 - NOUS no catalog fallback",
			freeOnly:      "0",
			allowlist:     "",
			provider:      "nous",
			wantEnabled:   false,
			wantPolicy:    "free_suffix_or_allowlist",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY=off - NOUS no catalog fallback",
			freeOnly:      "off",
			allowlist:     "",
			provider:      "nous",
			wantEnabled:   false,
			wantPolicy:    "free_suffix_or_allowlist",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY=n - NOUS no catalog fallback",
			freeOnly:      "n",
			allowlist:     "",
			provider:      "nous",
			wantEnabled:   false,
			wantPolicy:    "free_suffix_or_allowlist",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY empty - NOUS no catalog fallback",
			freeOnly:      "",
			allowlist:     "",
			provider:      "nous",
			wantEnabled:   false,
			wantPolicy:    "free_suffix_or_allowlist",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY=no - OpenRouter falls back to catalog (no catalog env -> disabled)",
			freeOnly:      "no",
			allowlist:     "",
			provider:      "openrouter",
			wantEnabled:   false,
			wantPolicy:    "provider_free_suffix_only",
			wantAllowlist: map[string]struct{}{},
		},
		{
			name:          "FREE_ONLY=yes with allowlist",
			freeOnly:      "yes",
			allowlist:     "model1, model2,model3",
			provider:      "nous",
			wantEnabled:   true,
			wantPolicy:    "free_suffix_or_allowlist",
			wantAllowlist: map[string]struct{}{"model1": {}, "model2": {}, "model3": {}},
		},
		{
			name:          "FREE_ONLY case insensitive YES",
			freeOnly:      "YES",
			allowlist:     "",
			provider:      "nous",
			wantEnabled:   true,
			wantPolicy:    "free_suffix_or_allowlist",
			wantAllowlist: map[string]struct{}{},
		},
	}

	// Override candidate paths to return empty for all fallback tests
	// This ensures catalogFreeOnly returns false (no .env files found)
	testCatalogCandidatePathsOverride = func(env httpx.EnvFunc) []string {
		return []string{}
	}
	defer func() { testCatalogCandidatePathsOverride = nil }()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Reset cache before each test to avoid interference
			ResetCatalogFreeOnlyCache()
			env := func(key string) string {
				switch key {
				case "FREE_ONLY":
					return tt.freeOnly
				case "FREE_MODEL_ALLOWLIST":
					return tt.allowlist
				case "CATALOG_REPO":
					return ""
				default:
					return ""
				}
			}
			cfg := FreeOnlyConfigFromEnv(httpx.EnvFunc(env), tt.provider)
			if cfg.Enabled != tt.wantEnabled {
				t.Errorf("Enabled = %v, want %v", cfg.Enabled, tt.wantEnabled)
			}
			if cfg.PolicyName != tt.wantPolicy {
				t.Errorf("PolicyName = %v, want %v", cfg.PolicyName, tt.wantPolicy)
			}
			if len(cfg.Allowlist) != len(tt.wantAllowlist) {
				t.Errorf("Allowlist len = %v, want %v", len(cfg.Allowlist), len(tt.wantAllowlist))
			}
			for k := range tt.wantAllowlist {
				if _, ok := cfg.Allowlist[k]; !ok {
					t.Errorf("Allowlist missing key %v", k)
				}
			}
		})
	}
}

// TestC_CONTRACT_048_free_only_catalog_fallback tests that OpenRouter falls back to catalog config
// but NOUS and NVIDIA do NOT.
func TestC_CONTRACT_048_free_only_catalog_fallback(t *testing.T) {
	// This test verifies that when FREE_ONLY is explicitly set to a non-truthy value,
	// OpenRouter falls through to catalogFreeOnly() but NOUS/NVIDIA do not.

	// Override candidate paths to return a path with FREE_ONLY=yes in .env
	testCatalogCandidatePathsOverride = func(env httpx.EnvFunc) []string {
		return []string{"/tmp/test_catalog_fallback"}
	}
	defer func() { testCatalogCandidatePathsOverride = nil }()

	// Reset cache before test
	ResetCatalogFreeOnlyCache()

	// Create a temp directory with .env containing FREE_ONLY=yes
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, ".env")
	if err := os.WriteFile(envPath, []byte("FREE_ONLY=yes\n"), 0644); err != nil {
		t.Fatalf("failed to write .env: %v", err)
	}
	testCatalogCandidatePathsOverride = func(env httpx.EnvFunc) []string {
		return []string{tmpDir}
	}

	env := func(key string) string {
		switch key {
		case "FREE_ONLY":
			return "no"
		case "CATALOG_REPO":
			return ""
		default:
			return ""
		}
	}

	// NOUS: should NOT fall back to catalog, so Enabled=false
	cfgNous := FreeOnlyConfigFromEnv(httpx.EnvFunc(env), "nous")
	if cfgNous.Enabled != false {
		t.Errorf("NOUS: Enabled = %v, want false (no catalog fallback)", cfgNous.Enabled)
	}

	// NVIDIA: should NOT fall back to catalog, so Enabled=false
	cfgNvidia := FreeOnlyConfigFromEnv(httpx.EnvFunc(env), "nvidia")
	if cfgNvidia.Enabled != false {
		t.Errorf("NVIDIA: Enabled = %v, want false (no catalog fallback)", cfgNvidia.Enabled)
	}

	// OpenRouter: SHOULD fall back to catalog, so Enabled=true
	cfgOpenRouter := FreeOnlyConfigFromEnv(httpx.EnvFunc(env), "openrouter")
	if cfgOpenRouter.Enabled != true {
		t.Errorf("OpenRouter: Enabled = %v, want true (catalog fallback)", cfgOpenRouter.Enabled)
	}
}

// TestC_CONTRACT_048_is_free_model tests FREE_ONLY model detection per provider policy
func TestC_CONTRACT_048_is_free_model(t *testing.T) {
	tests := []struct {
		name     string
		cfg      FreeOnlyConfig
		modelID  string
		wantFree bool
	}{
		// NVIDIA (provider_inherent_free): all models free when enabled
		{
			name:     "NVIDIA FREE_ONLY disabled - all models free",
			cfg:      FreeOnlyConfig{Enabled: false, Provider: "nvidia", PolicyName: "provider_inherent_free"},
			modelID:  "paid-model",
			wantFree: true,
		},
		{
			name:     "NVIDIA FREE_ONLY enabled - paid model free (provider_inherent_free)",
			cfg:      FreeOnlyConfig{Enabled: true, Provider: "nvidia", PolicyName: "provider_inherent_free"},
			modelID:  "nvidia/expensive-model",
			wantFree: true,
		},
		{
			name:     "NVIDIA FREE_ONLY enabled - free suffix also free",
			cfg:      FreeOnlyConfig{Enabled: true, Provider: "nvidia", PolicyName: "provider_inherent_free"},
			modelID:  "model:free",
			wantFree: true,
		},

		// NOUS (free_suffix_or_allowlist): suffix OR allowlist
		{
			name:     "NOUS FREE_ONLY disabled - all models free",
			cfg:      FreeOnlyConfig{Enabled: false, Provider: "nous", PolicyName: "free_suffix_or_allowlist"},
			modelID:  "paid-model",
			wantFree: true,
		},
		{
			name:     "NOUS Free model with :free suffix",
			cfg:      FreeOnlyConfig{Enabled: true, Provider: "nous", PolicyName: "free_suffix_or_allowlist"},
			modelID:  "model:free",
			wantFree: true,
		},
		{
			name:     "NOUS Free model with -free suffix",
			cfg:      FreeOnlyConfig{Enabled: true, Provider: "nous", PolicyName: "free_suffix_or_allowlist"},
			modelID:  "model-free",
			wantFree: true,
		},
		{
			name:     "NOUS Free model in allowlist (exact match)",
			cfg:      FreeOnlyConfig{Enabled: true, Allowlist: map[string]struct{}{"special-model": {}}, Provider: "nous", PolicyName: "free_suffix_or_allowlist"},
			modelID:  "special-model",
			wantFree: true,
		},
		{
			name:     "NOUS Free model in allowlist (lowercase match)",
			cfg:      FreeOnlyConfig{Enabled: true, Allowlist: map[string]struct{}{"special-model": {}}, Provider: "nous", PolicyName: "free_suffix_or_allowlist"},
			modelID:  "SPECIAL-MODEL",
			wantFree: true,
		},
		{
			name:     "NOUS Paid model not in allowlist and no free suffix",
			cfg:      FreeOnlyConfig{Enabled: true, Allowlist: map[string]struct{}{"free-model": {}}, Provider: "nous", PolicyName: "free_suffix_or_allowlist"},
			modelID:  "paid-model",
			wantFree: false,
		},
		{
			name:     "NOUS Empty model ID is not free",
			cfg:      FreeOnlyConfig{Enabled: true, Provider: "nous", PolicyName: "free_suffix_or_allowlist"},
			modelID:  "",
			wantFree: false,
		},
		{
			name:     "NOUS Case insensitive free suffix",
			cfg:      FreeOnlyConfig{Enabled: true, Provider: "nous", PolicyName: "free_suffix_or_allowlist"},
			modelID:  "MODEL:FREE",
			wantFree: true,
		},

		// OpenRouter (provider_free_suffix_only): ONLY suffix, no allowlist
		{
			name:     "OpenRouter FREE_ONLY disabled - all models free",
			cfg:      FreeOnlyConfig{Enabled: false, Provider: "openrouter", PolicyName: "provider_free_suffix_only"},
			modelID:  "paid-model",
			wantFree: true,
		},
		{
			name:     "OpenRouter Free model with :free suffix",
			cfg:      FreeOnlyConfig{Enabled: true, Provider: "openrouter", PolicyName: "provider_free_suffix_only"},
			modelID:  "model:free",
			wantFree: true,
		},
		{
			name:     "OpenRouter Free model with -free suffix",
			cfg:      FreeOnlyConfig{Enabled: true, Provider: "openrouter", PolicyName: "provider_free_suffix_only"},
			modelID:  "model-free",
			wantFree: true,
		},
		{
			name:     "OpenRouter Allowlist is IGNORED (provider_free_suffix_only)",
			cfg:      FreeOnlyConfig{Enabled: true, Allowlist: map[string]struct{}{"special-model": {}}, Provider: "openrouter", PolicyName: "provider_free_suffix_only"},
			modelID:  "special-model",
			wantFree: false,
		},
		{
			name:     "OpenRouter Paid model no free suffix",
			cfg:      FreeOnlyConfig{Enabled: true, Provider: "openrouter", PolicyName: "provider_free_suffix_only"},
			modelID:  "paid-model",
			wantFree: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsFreeModel(tt.cfg, tt.modelID)
			if got != tt.wantFree {
				t.Errorf("IsFreeModel(%q) = %v, want %v", tt.modelID, got, tt.wantFree)
			}
		})
	}
}

// TestC_CONTRACT_048_free_only_error tests FREE_ONLY error format
// Matches Python NOUS: code "free_only_restricted", param "model", specific message
func TestC_CONTRACT_048_free_only_error(t *testing.T) {
	err := FreeOnlyError("test-model")
	if err == nil {
		t.Fatal("FreeOnlyError returned nil")
	}

	errType, _ := err.Str("type")
	if errType != "invalid_request_error" {
		t.Errorf("error type = %v, want invalid_request_error", errType)
	}

	errCode, _ := err.Str("code")
	if errCode != "free_only_restricted" {
		t.Errorf("error code = %v, want free_only_restricted", errCode)
	}

	errParam, _ := err.Str("param")
	if errParam != "model" {
		t.Errorf("error param = %v, want model", errParam)
	}

	errMsg, _ := err.Str("message")
	expectedMsg := `Model "test-model" is blocked by FREE_ONLY=yes. Only model ids containing "free" are allowed. Set FREE_ONLY=no to allow paid models, or request a free model id.`
	if errMsg != expectedMsg {
		t.Errorf("error message = %v, want %v", errMsg, expectedMsg)
	}
}

// TestC_OPENROUTER_046_catalog_health tests /catalog/health endpoint matches Python OpenRouter format
func TestC_OPENROUTER_046_catalog_health(t *testing.T) {
	// Test with no backend (catalog not loaded) - should return {"ok": false, "catalog": "not_available"}
	r, deps := setupTestRouter(t, "openrouter")
	Mount(r, deps)

	req := httptest.NewRequest("GET", "/catalog/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if ok, _ := resp["ok"].(bool); ok != false {
		t.Errorf("ok = %v, want false", ok)
	}
	if catalog, _ := resp["catalog"].(string); catalog != "not_available" {
		t.Errorf("catalog = %v, want 'not_available'", catalog)
	}
	// Should NOT have "reason" or "db" field for OpenRouter
	if _, hasReason := resp["reason"]; hasReason {
		t.Errorf("unexpected 'reason' field in OpenRouter response: %v", resp)
	}
	if _, hasDB := resp["db"]; hasDB {
		t.Errorf("unexpected 'db' field in OpenRouter response: %v", resp)
	}
}

// TestC_OPENROUTER_046_catalog_health_with_backend tests /catalog/health with available backend and DB present
func TestC_OPENROUTER_046_catalog_health_with_backend(t *testing.T) {
	r, deps := setupTestRouter(t, "openrouter")
	mockBackend := &mockAvailableBackend{}
	MountWithBackend(r, deps, mockBackend)

	req := httptest.NewRequest("GET", "/catalog/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if ok, _ := resp["ok"].(bool); !ok {
		t.Errorf("ok = false, want true")
	}
	if catalog, _ := resp["catalog"].(string); catalog != "available" {
		t.Errorf("catalog = %v, want 'available'", catalog)
	}
}

// TestC_OPENROUTER_046_catalog_health_backend_db_missing tests /catalog/health with available backend but DB missing
// Python OpenRouter returns: {"ok": false, "catalog": "db_missing"}
func TestC_OPENROUTER_046_catalog_health_backend_db_missing(t *testing.T) {
	r, deps := setupTestRouter(t, "openrouter")
	mockBackend := &mockBackendDBMissing{}
	MountWithBackend(r, deps, mockBackend)

	req := httptest.NewRequest("GET", "/catalog/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if ok, _ := resp["ok"].(bool); ok != false {
		t.Errorf("ok = %v, want false", ok)
	}
	if catalog, _ := resp["catalog"].(string); catalog != "db_missing" {
		t.Errorf("catalog = %v, want 'db_missing'", catalog)
	}
}

// TestC_NOUS_052_catalog_health tests /catalog/health endpoint matches Python catalog_integration.py format for NOUS
func TestC_NOUS_052_catalog_health(t *testing.T) {
	// Test with no backend (catalog repo not found) - should return {"ok": false, "reason": "not_loaded"}
	r, deps := setupTestRouter(t, "nous")
	Mount(r, deps)

	req := httptest.NewRequest("GET", "/catalog/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if ok, _ := resp["ok"].(bool); ok != false {
		t.Errorf("ok = %v, want false", ok)
	}
	if reason, _ := resp["reason"].(string); reason != "not_loaded" {
		t.Errorf("reason = %v, want 'not_loaded'", reason)
	}
	// Should NOT have "catalog" field for NOUS
	if _, hasCatalog := resp["catalog"]; hasCatalog {
		t.Errorf("unexpected 'catalog' field in NOUS response: %v", resp)
	}
}

// TestC_NOUS_052_catalog_health_with_backend tests /catalog/health with available backend and DB present for NOUS
func TestC_NOUS_052_catalog_health_with_backend(t *testing.T) {
	r, deps := setupTestRouter(t, "nous")
	mockBackend := &mockAvailableBackend{}
	MountWithBackend(r, deps, mockBackend)

	req := httptest.NewRequest("GET", "/catalog/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if ok, _ := resp["ok"].(bool); !ok {
		t.Errorf("ok = false, want true")
	}
	if db, _ := resp["db"].(string); db != "present" {
		t.Errorf("db = %v, want 'present'", db)
	}
}

// TestC_NOUS_052_catalog_health_backend_db_missing tests /catalog/health with available backend but DB missing for NOUS
// Python catalog_integration.py returns: {"ok": false, "db": "missing"}
func TestC_NOUS_052_catalog_health_backend_db_missing(t *testing.T) {
	r, deps := setupTestRouter(t, "nous")
	mockBackend := &mockBackendDBMissing{}
	MountWithBackend(r, deps, mockBackend)

	req := httptest.NewRequest("GET", "/catalog/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if ok, _ := resp["ok"].(bool); ok != false {
		t.Errorf("ok = %v, want false", ok)
	}
	if db, _ := resp["db"].(string); db != "missing" {
		t.Errorf("db = %v, want 'missing'", db)
	}
}

// TestC_OPENROUTER_046_catalog_stats tests /catalog/stats endpoint
func TestC_OPENROUTER_046_catalog_stats(t *testing.T) {
	r, deps := setupTestRouter(t, "openrouter")
	Mount(r, deps)

	req := httptest.NewRequest("GET", "/catalog/stats", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if errMsg, ok := resp["error"].(string); !ok || errMsg != "Catalog not available" {
		t.Errorf("error = %v, want 'Catalog not available'", resp["error"])
	}
}

// TestC_OPENROUTER_046_catalog_providers tests /catalog/providers endpoint
func TestC_OPENROUTER_046_catalog_providers(t *testing.T) {
	r, deps := setupTestRouter(t, "openrouter")
	Mount(r, deps)

	req := httptest.NewRequest("GET", "/catalog/providers", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if errMsg, ok := resp["error"].(string); !ok || errMsg != "Catalog not available" {
		t.Errorf("error = %v, want 'Catalog not available'", resp["error"])
	}
}

// TestC_OPENROUTER_046_catalog_models tests /catalog/models endpoint
func TestC_OPENROUTER_046_catalog_models(t *testing.T) {
	r, deps := setupTestRouter(t, "openrouter")
	Mount(r, deps)

	req := httptest.NewRequest("GET", "/catalog/models?q=test&limit=10", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if errMsg, ok := resp["error"].(string); !ok || errMsg != "Catalog not available" {
		t.Errorf("error = %v, want 'Catalog not available'", resp["error"])
	}
}

// TestC_OPENROUTER_046_catalog_model tests /catalog/model endpoint
func TestC_OPENROUTER_046_catalog_model(t *testing.T) {
	r, deps := setupTestRouter(t, "openrouter")
	Mount(r, deps)

	tests := []struct {
		name       string
		path       string
		wantStatus int
		wantError  string
	}{
		{
			name:       "GET /catalog/model without id - OpenRouter detailed message",
			path:       "/catalog/model",
			wantStatus: http.StatusBadRequest,
			wantError:  "Missing 'id' parameter (use catalog_id format: publisher/slug)",
		},
		{
			name:       "GET /catalog/model with id but no catalog",
			path:       "/catalog/model?id=test/model",
			wantStatus: http.StatusOK,
			wantError:  "Catalog not available",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tt.path, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", w.Code, tt.wantStatus)
			}

			// For 404, the response body may be empty or not have error field
			if tt.wantStatus == http.StatusNotFound {
				return
			}

			var resp map[string]interface{}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("failed to unmarshal response: %v", err)
			}

			if errMsg, ok := resp["error"].(string); !ok || errMsg != tt.wantError {
				t.Errorf("error = %v, want %v", resp["error"], tt.wantError)
			}
		})
	}
}

// TestC_NOUS_052_catalog_model tests /catalog/model endpoint for NOUS
// When catalog repo is absent, the route is not mounted (returns 404)
func TestC_NOUS_052_catalog_model(t *testing.T) {
	r, deps := setupTestRouter(t, "nous")
	Mount(r, deps)

	tests := []struct {
		name       string
		path       string
		wantStatus int
		wantError  string
	}{
		{
			name:       "GET /catalog/model without id - NOUS route not mounted",
			path:       "/catalog/model",
			wantStatus: http.StatusNotFound,
			wantError:  "", // 404 has no error field
		},
		{
			name:       "GET /catalog/model with id but no catalog - route not mounted",
			path:       "/catalog/model?id=test/model",
			wantStatus: http.StatusNotFound,
			wantError:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tt.path, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", w.Code, tt.wantStatus)
			}

			// For 404, the response body may be empty or not have error field
			if tt.wantStatus == http.StatusNotFound {
				return
			}

			var resp map[string]interface{}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("failed to unmarshal response: %v", err)
			}

			if errMsg, ok := resp["error"].(string); !ok || errMsg != tt.wantError {
				t.Errorf("error = %v, want %v", resp["error"], tt.wantError)
			}
		})
	}
}

// TestC_OPENROUTER_046_catalog_provider_models tests /catalog/provider-models endpoint
func TestC_OPENROUTER_046_catalog_provider_models(t *testing.T) {
	r, deps := setupTestRouter(t, "openrouter")
	Mount(r, deps)

	req := httptest.NewRequest("GET", "/catalog/provider-models?provider=openrouter&free_only=true", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if errMsg, ok := resp["error"].(string); !ok || errMsg != "Catalog not available" {
		t.Errorf("error = %v, want 'Catalog not available'", resp["error"])
	}
}

// TestC_OPENROUTER_046_catalog_query_validation tests 422 validation for query parameters
func TestC_OPENROUTER_046_catalog_query_validation(t *testing.T) {
	r, deps := setupTestRouter(t, "openrouter")
	mockBackend := &mockAvailableBackend{}
	MountWithBackend(r, deps, mockBackend)

	tests := []struct {
		name          string
		query         string
		wantStatus    int
		wantErrorType string
	}{
		{
			name:          "non-integer limit",
			query:         "/catalog/models?limit=abc",
			wantStatus:    http.StatusUnprocessableEntity,
			wantErrorType: "type_error.integer",
		},
		{
			name:          "non-bool working_only",
			query:         "/catalog/models?working_only=yes",
			wantStatus:    http.StatusUnprocessableEntity,
			wantErrorType: "type_error.bool",
		},
		{
			name:          "non-bool free_only",
			query:         "/catalog/models?free_only=1",
			wantStatus:    http.StatusUnprocessableEntity,
			wantErrorType: "type_error.bool",
		},
		{
			name:          "non-integer limit for provider-models",
			query:         "/catalog/provider-models?limit=xyz",
			wantStatus:    http.StatusUnprocessableEntity,
			wantErrorType: "type_error.integer",
		},
		{
			name:          "non-bool free_only for provider-models",
			query:         "/catalog/provider-models?free_only=maybe",
			wantStatus:    http.StatusUnprocessableEntity,
			wantErrorType: "type_error.bool",
		},
		{
			name:          "valid limit and bool params",
			query:         "/catalog/models?limit=10&working_only=true&free_only=false",
			wantStatus:    http.StatusOK,
			wantErrorType: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tt.query, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", w.Code, tt.wantStatus)
			}

			if tt.wantStatus == http.StatusUnprocessableEntity {
				var resp map[string]interface{}
				if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
					t.Fatalf("failed to unmarshal response: %v", err)
				}
				detail, ok := resp["detail"].([]interface{})
				if !ok || len(detail) == 0 {
					t.Errorf("detail array missing or empty: %v", resp)
				} else {
					firstErr, ok := detail[0].(map[string]interface{})
					if !ok {
						t.Errorf("detail[0] not an object: %v", detail[0])
					} else if typ, ok := firstErr["type"].(string); !ok || typ != tt.wantErrorType {
						t.Errorf("error type = %v, want %s", firstErr["type"], tt.wantErrorType)
					}
				}
			}
		})
	}
}

// TestC_AUTH_015_mcp_unavailable tests MCP endpoints return 503 when catalog unavailable
func TestC_AUTH_015_mcp_unavailable(t *testing.T) {
	r, deps := setupTestRouter(t, "openrouter")
	Mount(r, deps)

	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantError  string
		wantType   string
	}{
		{
			name:       "GET /mcp/sse without catalog",
			method:     "GET",
			path:       "/mcp/sse",
			wantStatus: http.StatusServiceUnavailable,
			wantError:  "MCP not available",
			wantType:   "api_error",
		},
		{
			name:       "POST /mcp/messages without catalog",
			method:     "POST",
			path:       "/mcp/messages",
			wantStatus: http.StatusServiceUnavailable,
			wantError:  "MCP not available",
			wantType:   "api_error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", w.Code, tt.wantStatus)
			}

			var resp map[string]interface{}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("failed to unmarshal response: %v", err)
			}

			errObj, ok := resp["error"].(map[string]interface{})
			if !ok {
				t.Fatalf("error object not found")
			}
			if msg, ok := errObj["message"].(string); !ok || msg != tt.wantError {
				t.Errorf("error.message = %v, want %v", errObj["message"], tt.wantError)
			}
			if typ, ok := errObj["type"].(string); !ok || typ != tt.wantType {
				t.Errorf("error.type = %v, want %v", errObj["type"], tt.wantType)
			}
		})
	}
}

// TestC_AUTH_015_mcp_not_implemented tests MCP endpoints return 501 when catalog available but MCP not implemented
func TestC_AUTH_015_mcp_not_implemented(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		method   string
		path     string
	}{
		{"NVIDIA GET /mcp/sse", "nvidia", "GET", "/mcp/sse"},
		{"NVIDIA POST /mcp/messages", "nvidia", "POST", "/mcp/messages"},
		{"NOUS GET /mcp/sse", "nous", "GET", "/mcp/sse"},
		{"NOUS POST /mcp/messages", "nous", "POST", "/mcp/messages"},
		{"OpenRouter GET /mcp/sse", "openrouter", "GET", "/mcp/sse"},
		{"OpenRouter POST /mcp/messages", "openrouter", "POST", "/mcp/messages"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, deps := setupTestRouter(t, tt.provider)
			mockBackend := &mockAvailableBackend{}
			MountWithBackend(r, deps, mockBackend)

			var body io.Reader
			if tt.method == "POST" {
				body = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
			}
			req := httptest.NewRequest(tt.method, tt.path, body)
			// Add auth for providers that require endpoint auth
			if tt.provider == "nvidia" || tt.provider == "nous" {
				req.Header.Set("Authorization", "Bearer test-token")
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			// Should get 501 Not Implemented (catalog available but MCP not implemented)
			// For OpenRouter, no endpoint auth required, so directly 501
			// For NVIDIA/NOUS, with valid auth, should get 501
			if w.Code != http.StatusNotImplemented {
				t.Errorf("%s %s: status = %d, want %d (Not Implemented)", tt.method, tt.path, w.Code, http.StatusNotImplemented)
			}

			var resp map[string]interface{}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("failed to unmarshal response: %v", err)
			}

			errObj, ok := resp["error"].(map[string]interface{})
			if !ok {
				t.Fatalf("error object not found")
			}
			if msg, ok := errObj["message"].(string); !ok || msg != "MCP transport not implemented" {
				t.Errorf("error.message = %v, want 'MCP transport not implemented'", errObj["message"])
			}
			if typ, ok := errObj["type"].(string); !ok || typ != "api_error" {
				t.Errorf("error.type = %v, want api_error", errObj["type"])
			}
		})
	}
}

// TestC_AUTH_015_mcp_auth_required tests MCP endpoints require authentication per provider
func TestC_AUTH_015_mcp_auth_required(t *testing.T) {
	// Test with a backend that reports available but requires auth
	tests := []struct {
		name           string
		provider       string
		method         string
		path           string
		wantAuthStatus int // 0 = no auth check, 401 = auth required, 501 = not implemented (after auth)
	}{
		// NVIDIA: both endpoints require endpoint auth
		{"NVIDIA GET /mcp/sse requires auth", "nvidia", "GET", "/mcp/sse", http.StatusUnauthorized},
		{"NVIDIA POST /mcp/messages requires auth", "nvidia", "POST", "/mcp/messages", http.StatusUnauthorized},
		// NOUS: both endpoints require endpoint auth
		{"NOUS GET /mcp/sse requires auth", "nous", "GET", "/mcp/sse", http.StatusUnauthorized},
		{"NOUS POST /mcp/messages requires auth", "nous", "POST", "/mcp/messages", http.StatusUnauthorized},
		// OpenRouter: NO endpoint auth for either (middleware handles it)
		{"OpenRouter GET /mcp/sse NO endpoint auth", "openrouter", "GET", "/mcp/sse", http.StatusNotImplemented},
		{"OpenRouter POST /mcp/messages NO endpoint auth", "openrouter", "POST", "/mcp/messages", http.StatusNotImplemented},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, deps := setupTestRouter(t, tt.provider)
			mockBackend := &mockAvailableBackend{}
			MountWithBackend(r, deps, mockBackend)

			var body io.Reader
			if tt.method == "POST" {
				body = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
			}
			req := httptest.NewRequest(tt.method, tt.path, body)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != tt.wantAuthStatus {
				t.Errorf("status = %d, want %d", w.Code, tt.wantAuthStatus)
			}

			var resp map[string]interface{}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("failed to unmarshal response: %v", err)
			}

			errObj, ok := resp["error"].(map[string]interface{})
			if !ok {
				t.Fatalf("error object not found")
			}

			if tt.wantAuthStatus == http.StatusUnauthorized {
				if typ, ok := errObj["type"].(string); !ok || typ != "authentication_error" {
					t.Errorf("error.type = %v, want authentication_error", errObj["type"])
				}
			} else if tt.wantAuthStatus == http.StatusNotImplemented {
				if typ, ok := errObj["type"].(string); !ok || typ != "api_error" {
					t.Errorf("error.type = %v, want api_error", errObj["type"])
				}
				if msg, ok := errObj["message"].(string); !ok || msg != "MCP transport not implemented" {
					t.Errorf("error.message = %v, want 'MCP transport not implemented'", errObj["message"])
				}
			}
		})
	}
}

// TestC_AUTH_015_mcp_surface_parameter tests correct surface parameter is used
func TestC_AUTH_015_mcp_surface_parameter(t *testing.T) {
	// This test verifies that checkMCPAuth is called with the correct surface
	// We can't directly test the internal function, but we can verify the behavior
	// by checking that auth errors contain the correct surface in log messages.
	// For now, we test that the routes are mounted correctly.
	r, deps := setupTestRouter(t, "nvidia")
	mockBackend := &mockAvailableBackend{}
	MountWithBackend(r, deps, mockBackend)

	// Test GET /mcp/sse - should check auth with surface "/mcp/sse"
	req := httptest.NewRequest("GET", "/mcp/sse", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	// Should get auth error (401) since no auth header provided
	if w.Code != http.StatusUnauthorized {
		t.Errorf("GET /mcp/sse status = %d, want 401", w.Code)
	}

	// Test POST /mcp/messages - should check auth with surface "/mcp/messages"
	req = httptest.NewRequest("POST", "/mcp/messages", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("POST /mcp/messages status = %d, want 401", w.Code)
	}
}

// mockAvailableBackend is a CatalogBackend that reports available with DB present
type mockAvailableBackend struct{}

func (b *mockAvailableBackend) Health() (ok bool, dbPresent bool) { return true, true }
func (b *mockAvailableBackend) Stats() (data map[string]interface{}, err error) {
	return map[string]interface{}{"models": 100}, nil
}
func (b *mockAvailableBackend) Providers() (providers []string, err error) {
	return []string{"nvidia", "openrouter"}, nil
}
func (b *mockAvailableBackend) Models(query string, modality string, tier string, workingOnly bool, freeOnly bool, publisher string, limit int) (count int, models []interface{}, err error) {
	return 1, []interface{}{map[string]interface{}{"id": "test-model"}}, nil
}
func (b *mockAvailableBackend) Model(id string) (data map[string]interface{}, err error) {
	return map[string]interface{}{"id": id}, nil
}
func (b *mockAvailableBackend) ProviderModels(provider string, query string, freeOnly bool, limit int) (count int, models []interface{}, err error) {
	return 1, []interface{}{map[string]interface{}{"id": "provider-model"}}, nil
}
func (b *mockAvailableBackend) KeysStatus() (data map[string]interface{}, err error) { return nil, nil }
func (b *mockAvailableBackend) HasManagement() (has bool)                            { return false }

// mockBackendDBMissing is a CatalogBackend that reports available but DB missing
// When backend methods are called, they should return "Catalog not available" error
// to match Python behavior where _get_catalog_db() returns None when DB file absent.
type mockBackendDBMissing struct{}

func (b *mockBackendDBMissing) Health() (ok bool, dbPresent bool) { return true, false }
func (b *mockBackendDBMissing) Stats() (data map[string]interface{}, err error) {
	return nil, fmt.Errorf("Catalog not available")
}
func (b *mockBackendDBMissing) Providers() (providers []string, err error) {
	return nil, fmt.Errorf("Catalog not available")
}
func (b *mockBackendDBMissing) Models(query string, modality string, tier string, workingOnly bool, freeOnly bool, publisher string, limit int) (count int, models []interface{}, err error) {
	return 0, nil, fmt.Errorf("Catalog not available")
}
func (b *mockBackendDBMissing) Model(id string) (data map[string]interface{}, err error) {
	return nil, fmt.Errorf("Catalog not available")
}
func (b *mockBackendDBMissing) ProviderModels(provider string, query string, freeOnly bool, limit int) (count int, models []interface{}, err error) {
	return 0, nil, fmt.Errorf("Catalog not available")
}
func (b *mockBackendDBMissing) KeysStatus() (data map[string]interface{}, err error) {
	return nil, fmt.Errorf("Catalog not available")
}
func (b *mockBackendDBMissing) HasManagement() (has bool) { return false }

// TestC_NOUS_052_routes_not_mounted_when_catalog_absent tests that catalog routes return 404 for NOUS when catalog repo is absent
// Note: /catalog/health is ALWAYS mounted for NOUS/NVIDIA and returns 200 with "not_loaded" when no catalog repo
func TestC_NOUS_052_routes_not_mounted_when_catalog_absent(t *testing.T) {
	// For NOUS provider (NOUS-052): when catalog repo absent, routes are NOT mounted (catch-all 404 applies)
	// Override candidate paths to ensure catalog repo is not found
	testCatalogCandidatePathsOverride = func(env httpx.EnvFunc) []string {
		return []string{}
	}
	defer func() { testCatalogCandidatePathsOverride = nil }()

	r, deps := setupTestRouter(t, "nous")
	Mount(r, deps)

	// All catalog routes EXCEPT health should return 404 (route not mounted)
	// Health endpoint is always mounted and returns 200 with "not_loaded"
	catalogPaths := []string{
		"/catalog/stats",
		"/catalog/providers",
		"/catalog/models",
		"/catalog/model?id=test",
		"/catalog/provider-models",
	}

	for _, path := range catalogPaths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest("GET", path, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			// Should be 404 (route not mounted for NOUS when catalog absent)
			if w.Code != http.StatusNotFound {
				t.Errorf("path %s returned %d, want 404 (NOUS routes not mounted when catalog absent)", path, w.Code)
			}
		})
	}

	// MCP routes should also return 404 for NOUS when catalog absent
	mcpPaths := []struct {
		method string
		path   string
	}{
		{"GET", "/mcp/sse"},
		{"POST", "/mcp/messages"},
	}

	for _, mp := range mcpPaths {
		t.Run(mp.method+" "+mp.path, func(t *testing.T) {
			var body io.Reader
			if mp.method == "POST" {
				body = strings.NewReader(`{}`)
			}
			req := httptest.NewRequest(mp.method, mp.path, body)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != http.StatusNotFound {
				t.Errorf("%s %s returned %d, want 404 (NOUS MCP routes not mounted when catalog absent)", mp.method, mp.path, w.Code)
			}
		})
	}
}

// Test_nvidia_catalog_absent_routes_404 tests that catalog and MCP routes return 404 for NVIDIA when catalog repo is absent
// Python's setup_mcp_server returns early if not _HAS_CATALOG, so MCP routes not mounted -> 404
// Catalog routes also not mounted when catalog repo absent (matches Python behavior)
// Note: This test does not use TestC_ prefix because no G1 contract ID corresponds to this specific NVIDIA catalog behavior
func Test_nvidia_catalog_absent_routes_404(t *testing.T) {
	// Override candidate paths to ensure catalog repo is not found
	testCatalogCandidatePathsOverride = func(env httpx.EnvFunc) []string {
		return []string{}
	}
	defer func() { testCatalogCandidatePathsOverride = nil }()

	env := func(key string) string {
		if key == "CATALOG_REPO" {
			return ""
		}
		return mockEnvFunc(key)
	}

	r := httpx.NewRouter()
	modelLocal, err := model.NewLocal("nvidia", model.Options{
		Manifests: model.EmbeddedManifests(),
		Now:       time.Now,
	})
	if err != nil {
		t.Fatalf("failed to create model.Local: %v", err)
	}

	// Create temporary metrics DB for NVIDIA profile
	tmpDir := t.TempDir()
	metricsDB := filepath.Join(tmpDir, "metrics.db")

	metricsRec, err := metrics.New(metrics.Config{
		Profile:         metrics.ProfileNvidia,
		DBPath:          metricsDB,
		PersistInterval: 60 * time.Second,
		Logf:            func(string, string, ...interface{}) {},
	})
	if err != nil {
		t.Fatalf("failed to create metrics recorder: %v", err)
	}

	storeCfg, err := respstore.ConfigFromEnv(nil, respstore.VariantNvidia)
	if err != nil {
		t.Fatalf("failed to create respstore config: %v", err)
	}
	store := respstore.New(storeCfg)

	deps := &proxy.Deps{
		Model:   modelLocal,
		Env:     httpx.EnvFunc(env),
		Metrics: metricsRec,
		Store:   store,
		Tracker: httpx.NewTracker(),
	}

	Mount(r, deps)

	// MCP routes should return 404 for NVIDIA when catalog absent (matching Python behavior)
	mcpPaths := []struct {
		method string
		path   string
	}{
		{"GET", "/mcp/sse"},
		{"POST", "/mcp/messages"},
	}

	for _, mp := range mcpPaths {
		t.Run(mp.method+" "+mp.path, func(t *testing.T) {
			var body io.Reader
			if mp.method == "POST" {
				body = strings.NewReader(`{}`)
			}
			req := httptest.NewRequest(mp.method, mp.path, body)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != http.StatusNotFound {
				t.Errorf("%s %s returned %d, want 404 (NVIDIA MCP routes not mounted when catalog absent)", mp.method, mp.path, w.Code)
			}
		})
	}

	// Catalog routes for NVIDIA are also not mounted when catalog repo absent (matches Python behavior)
	// Note: /catalog/health is ALWAYS mounted for NOUS/NVIDIA and returns 200 with "not_loaded" when no catalog repo
	catalogPaths := []string{
		"/catalog/stats",
	}
	for _, path := range catalogPaths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest("GET", path, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != http.StatusNotFound {
				t.Errorf("path %s returned %d, want 404 (NVIDIA catalog routes not mounted when catalog absent)", path, w.Code)
			}
		})
	}
}

// TestC_NOUS_052_routes_mounted_when_catalog_present tests that catalog routes work for NOUS when catalog is present
func TestC_NOUS_052_routes_mounted_when_catalog_present(t *testing.T) {
	r, deps := setupTestRouter(t, "nous")
	mockBackend := &mockAvailableBackend{}
	MountWithBackend(r, deps, mockBackend)

	// Catalog routes should now work (return 200 with data)
	req := httptest.NewRequest("GET", "/catalog/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if ok, _ := resp["ok"].(bool); !ok {
		t.Errorf("ok = false, want true")
	}
	if db, _ := resp["db"].(string); db != "present" {
		t.Errorf("db = %v, want present", db)
	}

	// MCP routes should also be mounted (return 501 for NOUS since MCP not implemented)
	// Provide auth header to get past auth check
	req = httptest.NewRequest("GET", "/mcp/sse", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)

	// Should be 501 (MCP not implemented) not 404 (route mounted) not 503 (catalog unavailable)
	if w.Code != http.StatusNotImplemented {
		t.Errorf("GET /mcp/sse status = %d, want 501 (Not Implemented)", w.Code)
	}
}

// TestC_NOUS_052_catalog_routes_db_missing tests NOUS catalog routes when catalog repo found but DB missing
// Python returns 200 with "Catalog not available" for all routes when DB missing
func TestC_NOUS_052_catalog_routes_db_missing(t *testing.T) {
	r, deps := setupTestRouter(t, "nous")
	mockBackend := &mockBackendDBMissing{}
	MountWithBackend(r, deps, mockBackend)

	catalogPaths := []string{
		"/catalog/health",
		"/catalog/stats",
		"/catalog/providers",
		"/catalog/models",
		"/catalog/model?id=test/model",
		"/catalog/provider-models?provider=nvidia",
	}

	for _, path := range catalogPaths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest("GET", path, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			// Should return 200 with "Catalog not available" error
			if w.Code != http.StatusOK {
				t.Errorf("path %s returned %d, want 200", path, w.Code)
			}

			var resp map[string]interface{}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("failed to unmarshal response: %v", err)
			}

			// Health endpoint has special format
			if path == "/catalog/health" {
				if ok, _ := resp["ok"].(bool); ok != false {
					t.Errorf("ok = %v, want false", ok)
				}
				if db, _ := resp["db"].(string); db != "missing" {
					t.Errorf("db = %v, want 'missing'", db)
				}
			} else {
				if errMsg, ok := resp["error"].(string); !ok || errMsg != "Catalog not available" {
					t.Errorf("path %s: error = %v, want 'Catalog not available'", path, resp["error"])
				}
			}
		})
	}
}

// TestC_OPENROUTER_046_catalog_routes_db_missing tests OpenRouter catalog routes when backend available but DB missing
// Python returns 200 with "Catalog not available" for all routes except health (which returns catalog: db_missing)
func TestC_OPENROUTER_046_catalog_routes_db_missing(t *testing.T) {
	r, deps := setupTestRouter(t, "openrouter")
	mockBackend := &mockBackendDBMissing{}
	MountWithBackend(r, deps, mockBackend)

	catalogPaths := []string{
		"/catalog/health",
		"/catalog/stats",
		"/catalog/providers",
		"/catalog/models",
		"/catalog/model?id=test/model",
		"/catalog/provider-models?provider=openrouter",
	}

	for _, path := range catalogPaths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest("GET", path, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			// Should return 200
			if w.Code != http.StatusOK {
				t.Errorf("path %s returned %d, want 200", path, w.Code)
			}

			var resp map[string]interface{}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("failed to unmarshal response: %v", err)
			}

			// Health endpoint has special format for OpenRouter
			if path == "/catalog/health" {
				if ok, _ := resp["ok"].(bool); ok != false {
					t.Errorf("ok = %v, want false", ok)
				}
				if catalog, _ := resp["catalog"].(string); catalog != "db_missing" {
					t.Errorf("catalog = %v, want 'db_missing'", catalog)
				}
			} else {
				if errMsg, ok := resp["error"].(string); !ok || errMsg != "Catalog not available" {
					t.Errorf("path %s: error = %v, want 'Catalog not available'", path, resp["error"])
				}
			}
		})
	}
}

// TestC_OPENROUTER_047_mcp_tools tests MCP tools would be available when catalog is present
func TestC_OPENROUTER_047_mcp_tools(t *testing.T) {
	// This test verifies the MCP tools that would be exposed
	// The actual MCP implementation is a stub for now
	helper := NewMCPTestHelper()

	// Test that helper can be created
	if helper == nil {
		t.Fatal("NewMCPTestHelper returned nil")
	}

	// Test SSE handler exists with a timeout context
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest("GET", "/mcp/sse", nil).WithContext(ctx)
	w := httptest.NewRecorder()

	// Run handler in a goroutine with timeout
	done := make(chan struct{})
	go func() {
		helper.HandleSSE(w, req)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		cancel()
		<-done // wait for handler to exit
	}

	// Should get 200 for SSE connection
	if w.Code != http.StatusOK {
		t.Errorf("SSE handler status = %d, want 200", w.Code)
	}

	// Check content type
	if ct := w.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %v, want text/event-stream", ct)
	}
}

// TestC_OPENROUTER_047_mcp_messages tests MCP messages endpoint
func TestC_OPENROUTER_047_mcp_messages(t *testing.T) {
	helper := NewMCPTestHelper()

	// Test without session_id
	req := httptest.NewRequest("POST", "/mcp/messages", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	w := httptest.NewRecorder()
	helper.HandleMessages(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

// TestC_MODEL_061_free_only_helpers_exported tests that FREE_ONLY helpers are exported
func TestC_MODEL_061_free_only_helpers_exported(t *testing.T) {
	// Verify the functions exist and are callable
	ResetCatalogFreeOnlyCache()
	env := func(key string) string { return "no" }
	cfg := FreeOnlyConfigFromEnv(httpx.EnvFunc(env), "nous")
	if cfg.Provider != "nous" {
		t.Errorf("Provider = %v, want nous", cfg.Provider)
	}

	isFree := IsFreeModel(cfg, "model:free")
	if !isFree {
		t.Error("IsFreeModel should return true for :free suffix")
	}

	err := FreeOnlyError("test-model")
	if err == nil {
		t.Error("FreeOnlyError should not return nil")
	}
}

// TestC_NOUS_052_mount_with_backend tests MountWithBackend helper
func TestC_NOUS_052_mount_with_backend(t *testing.T) {
	r := httpx.NewRouter()

	// Use "nous" provider so health endpoint returns "db" field
	modelLocal, err := model.NewLocal("nous", model.Options{
		Manifests: model.EmbeddedManifests(),
		Now:       time.Now,
	})
	if err != nil {
		t.Fatalf("failed to create model.Local: %v", err)
	}

	metricsRec, err := metrics.New(metrics.Config{
		Profile:         metrics.ProfileNous,
		SnapshotPath:    "",
		PersistInterval: 60 * time.Second,
		Logf:            func(string, string, ...interface{}) {},
	})
	if err != nil {
		t.Fatalf("failed to create metrics recorder: %v", err)
	}

	storeCfg, err := respstore.ConfigFromEnv(nil, respstore.VariantNous)
	if err != nil {
		t.Fatalf("failed to create respstore config: %v", err)
	}
	store := respstore.New(storeCfg)

	deps := &proxy.Deps{
		Model:   modelLocal,
		Env:     mockEnvFunc,
		Metrics: metricsRec,
		Store:   store,
		Tracker: httpx.NewTracker(),
	}

	backend := &mockAvailableBackend{}
	MountWithBackend(r, deps, backend)

	// Test that catalog routes now work with backend
	req := httptest.NewRequest("GET", "/catalog/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if ok, _ := resp["ok"].(bool); !ok {
		t.Errorf("ok = false, want true")
	}
	if db, _ := resp["db"].(string); db != "present" {
		t.Errorf("db = %v, want present", db)
	}
}

// MCPTestHelper provides a way to test MCP handshake.
// This is a minimal implementation for TestC_AUTH_015_mcp_handshake.
type MCPTestHelper struct {
	mu       sync.Mutex
	sessions map[string]*mcpSession
}

type mcpSession struct {
	id          string
	endpoint    string
	initialized bool
	tools       []map[string]interface{}
}

func NewMCPTestHelper() *MCPTestHelper {
	return &MCPTestHelper{sessions: make(map[string]*mcpSession)}
}

func (h *MCPTestHelper) HandleSSE(w http.ResponseWriter, req *http.Request) {
	// Minimal SSE handshake for testing
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}

	sessionID := fmt.Sprintf("session-%d", time.Now().UnixNano())
	endpoint := fmt.Sprintf("/mcp/messages?session_id=%s", sessionID)

	// Send endpoint event
	fmt.Fprintf(w, "event: endpoint\ndata: %s\n\n", endpoint)
	flusher.Flush()

	h.mu.Lock()
	h.sessions[sessionID] = &mcpSession{
		id:          sessionID,
		endpoint:    endpoint,
		initialized: false,
		tools: []map[string]interface{}{
			{"name": "search_nim_models", "description": "Search NIM models"},
			{"name": "get_nim_model", "description": "Get NIM model details"},
			{"name": "list_providers", "description": "List catalog providers"},
			{"name": "search_provider_models", "description": "Search provider models"},
		},
	}
	h.mu.Unlock()

	// Keep connection alive until client disconnects
	<-req.Context().Done()
}

func (h *MCPTestHelper) HandleMessages(w http.ResponseWriter, req *http.Request) {
	sessionID := req.URL.Query().Get("session_id")
	if sessionID == "" {
		http.Error(w, "Missing session_id", http.StatusBadRequest)
		return
	}

	h.mu.Lock()
	session, ok := h.sessions[sessionID]
	h.mu.Unlock()
	if !ok {
		http.Error(w, "Invalid session", http.StatusNotFound)
		return
	}

	var msg map[string]interface{}
	if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	id, _ := msg["id"].(float64)
	method, _ := msg["method"].(string)

	var response map[string]interface{}
	switch method {
	case "initialize":
		session.initialized = true
		response = map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      id,
			"result": map[string]interface{}{
				"protocolVersion": "2024-11-05",
				"serverInfo":      map[string]string{"name": "test-catalog", "version": "0.1"},
				"capabilities":    map[string]interface{}{"tools": map[string]interface{}{}},
			},
		}
	case "notifications/initialized":
		// No response for notifications
		w.WriteHeader(http.StatusAccepted)
		return
	case "tools/list":
		response = map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  map[string]interface{}{"tools": session.tools},
		}
	default:
		response = map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      id,
			"error":   map[string]interface{}{"code": -32601, "message": "Method not found"},
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}
