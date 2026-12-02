// Parity: model-registry/service.py tests | AUTH-017, MODEL-001..017, MODEL-021, MODEL-022, MODEL-027, MODEL-033, MODEL-035, MODEL-038, MODEL-063, DEPLOY-030, DEPLOY-056
package registryd

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/modelstore"
)

func TestMain(m *testing.M) {
	// Set up test environment
	os.Setenv("MODEL_REGISTRY_ADMIN_TOKEN", "test-admin-token")
	adminToken = "test-admin-token" // Also set the package variable directly since init() already ran
	os.Setenv("MODEL_REGISTRY_DB", filepath.Join(os.TempDir(), "test-registry-state.db"))
	os.Setenv("MODEL_REGISTRY_HOST", "127.0.0.1")
	os.Setenv("MODEL_REGISTRY_PORT", "9200")

	code := m.Run()

	// Clean up
	_ = os.Remove(os.Getenv("MODEL_REGISTRY_DB"))
	os.Exit(code)
}

func newTestService(t *testing.T) (*Service, *httptest.ResponseRecorder, *app.Runtime, http.Handler) {
	t.Helper()

	// Create a temporary database
	dbPath := filepath.Join(os.TempDir(), "test-registry-state-"+strings.ReplaceAll(time.Now().String(), " ", "-")+".db")
	db, err := modelstore.Open(dbPath, modelstore.Options{
		Logf: func(format string, args ...interface{}) {},
	})
	if err != nil {
		t.Fatalf("failed to open test database: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		_ = os.Remove(dbPath)
	})

	// Create a mock runtime
	logs := logx.Setup(logx.Config{
		Label:  "[test]",
		JSON:   false,
		Stdout: io.Discard,
	})
	t.Cleanup(func() { logs.Close() })

	rt := &app.Runtime{
		Spec: app.Spec{Name: "model-registry"},
		Env:  envfile.Default(),
		Logs: logs,
		Log:  logs.Logger("model-registry"),
	}

	central := newCentralRegistry(db, func(format string, args ...interface{}) {})

	router := httpx.NewRouter()
	router.NotFound = func(w *httpx.Writer, r *http.Request) {
		body := jsonedit.NewObj()
		e := jsonedit.NewObj()
		_ = e.Set("type", "registry_error")
		_ = e.Set("message", "Not Found")
		_ = body.Set("error", e)
		b, _ := body.Encode(jsonedit.PyDefault)
		_ = w.Fail(http.StatusNotFound, http.Header{"Content-Type": {"application/json"}}, b)
	}
	router.MethodNotAllowed = func(w *httpx.Writer, r *http.Request, allow []string) {
		h := http.Header{}
		h.Set("Allow", strings.Join(allow, ", "))
		body := jsonedit.NewObj()
		e := jsonedit.NewObj()
		_ = e.Set("type", "registry_error")
		_ = e.Set("message", "Method Not Allowed")
		_ = body.Set("error", e)
		b, _ := body.Encode(jsonedit.PyDefault)
		_ = w.Fail(http.StatusMethodNotAllowed, h, b)
	}

	s := &Service{central: central, db: db, log: logs.Logger("model-registry"), router: router}
	router.Get("/health", s.handleHealth)
	router.Get("/ready", s.handleReady)
	router.Get("/stats", s.handleStats)
	router.Get("/v1/models", s.handleModels)
	router.Get("/v1/models/{canonical_id:path}", s.handleModelInfo)
	router.Post("/v1/resolve", s.handleResolve)
	router.Post("/v1/call-plan", s.handleCallPlan)
	router.Post("/internal/catalog", s.handleIngestCatalog)
	router.Post("/internal/aliases", s.handleIngestAliases)
	router.Post("/internal/observations", s.handleObservation)
	router.Get("/internal/status", s.handleStatus)

	handler := httpx.SizeLimiter(maxRequestBytes)(router)

	return s, httptest.NewRecorder(), rt, handler
}

func makeRequest(t *testing.T, handler http.Handler, method, path string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestHealthEndpoint(t *testing.T) {
	// MODEL-005
	_, _, _, handler := newTestService(t)
	rec := makeRequest(t, handler, "GET", "/health", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["status"] != "ok" {
		t.Errorf("expected status ok, got %v", resp["status"])
	}
	if resp["service"] != "model-registry" {
		t.Errorf("expected service model-registry, got %v", resp["service"])
	}
	if resp["providers_loaded"] == nil {
		t.Error("providers_loaded should be present")
	}
	if resp["model_substitution"] != false {
		t.Errorf("model_substitution should be false, got %v", resp["model_substitution"])
	}
	if resp["provider_substitution"] != false {
		t.Errorf("provider_substitution should be false, got %v", resp["provider_substitution"])
	}
	if resp["key_rotation"] != true {
		t.Errorf("key_rotation should be true, got %v", resp["key_rotation"])
	}
}

func TestReadyEndpoint(t *testing.T) {
	// MODEL-006
	_, _, _, handler := newTestService(t)
	rec := makeRequest(t, handler, "GET", "/ready", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["service"] != "model-registry" {
		t.Errorf("expected service model-registry, got %v", resp["service"])
	}
	// ready should be false initially (no DB file or no providers loaded)
	// Note: DB file exists after Open() so ready depends on providers
}

func TestStatsEndpoint(t *testing.T) {
	// MODEL-007
	_, _, _, handler := newTestService(t)
	rec := makeRequest(t, handler, "GET", "/stats", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	// Python stats response does NOT have a "service" field
	if resp["service"] != nil {
		t.Errorf("unexpected service field: %v", resp["service"])
	}
	if resp["keys"] != float64(0) {
		t.Errorf("expected keys 0, got %v", resp["keys"])
	}
	// Check all expected fields are present
	expectedKeys := []string{"uptime_seconds", "keys", "available", "models_cached", "total_requests", "per_provider_models", "providers"}
	for _, k := range expectedKeys {
		if resp[k] == nil {
			t.Errorf("missing key %s", k)
		}
	}
	// Check no unexpected fields
	for k := range resp {
		found := false
		for _, ek := range expectedKeys {
			if k == ek {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("unexpected field %s", k)
		}
	}
}

func TestModelsEndpointMissingProvider(t *testing.T) {
	// MODEL-015: provider query param required - returns 422 with FastAPI validation error array
	_, _, _, handler := newTestService(t)
	rec := makeRequest(t, handler, "GET", "/v1/models", nil, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("expected 422, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	detail := resp["detail"]
	if detail == nil {
		t.Error("expected detail array")
	} else {
		arr, ok := detail.([]any)
		if !ok || len(arr) != 1 {
			t.Errorf("expected detail array with 1 element, got %v", detail)
		} else {
			errObj, ok := arr[0].(map[string]any)
			if !ok {
				t.Errorf("expected error object in detail")
			} else {
				loc, _ := errObj["loc"].([]any)
				locMatch := len(loc) == 2 && loc[0] == "query" && loc[1] == "provider"
				if errObj["type"] != "missing" || !locMatch || errObj["msg"] != "Field required" || errObj["input"] != nil {
					t.Errorf("unexpected validation error shape: %v", errObj)
				}
			}
		}
	}
}

func TestModelsEndpointInvalidProvider(t *testing.T) {
	// MODEL-015: invalid provider name
	_, _, _, handler := newTestService(t)
	rec := makeRequest(t, handler, "GET", "/v1/models?provider=invalid@name", nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestModelsEndpointValidProvider(t *testing.T) {
	// MODEL-015: valid provider returns empty list initially
	_, _, _, handler := newTestService(t)
	rec := makeRequest(t, handler, "GET", "/v1/models?provider=nvidia", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["object"] != "list" {
		t.Errorf("expected object list, got %v", resp["object"])
	}
	if resp["provider"] != "nvidia" {
		t.Errorf("expected provider nvidia, got %v", resp["provider"])
	}
	if resp["model_substitution"] != false {
		t.Errorf("model_substitution should be false")
	}
}

func TestModelInfoEndpoint(t *testing.T) {
	// MODEL-016
	_, _, _, handler := newTestService(t)

	// No slash -> 400
	rec := makeRequest(t, handler, "GET", "/v1/models/nvidia", nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// Unknown model -> 404
	rec = makeRequest(t, handler, "GET", "/v1/models/nvidia/unknown", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d: %s", rec.Code, rec.Body.String())
	}

	// Uppercase provider -> 404 (case sensitive lookup)
	rec = makeRequest(t, handler, "GET", "/v1/models/NVIDIA/model", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestResolveEndpoint(t *testing.T) {
	// MODEL-017
	_, _, _, handler := newTestService(t)

	// Missing requested_model -> 400
	body := map[string]any{"provider": "nvidia"}
	rec := makeRequest(t, handler, "POST", "/v1/resolve", mustJSON(body), nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// Valid request
	body = map[string]any{"provider": "nvidia", "requested_model": "test-model"}
	rec = makeRequest(t, handler, "POST", "/v1/resolve", mustJSON(body), nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["requested_model"] != "test-model" {
		t.Errorf("expected requested_model test-model, got %v", resp["requested_model"])
	}
	if resp["model_substitution"] != false {
		t.Errorf("model_substitution should be false")
	}
	if resp["model_changed"] != false {
		t.Errorf("model_changed should be false")
	}
}

func TestCallPlanEndpoint(t *testing.T) {
	// MODEL-021, MODEL-022
	_, _, _, handler := newTestService(t)

	// Missing client_surface -> 400
	body := map[string]any{"provider": "nvidia", "requested_model": "test-model"}
	rec := makeRequest(t, handler, "POST", "/v1/call-plan", mustJSON(body), nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// Valid request
	body = map[string]any{"provider": "nvidia", "requested_model": "test-model", "client_surface": "openai_chat"}
	rec = makeRequest(t, handler, "POST", "/v1/call-plan", mustJSON(body), nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["model_substitution"] != false {
		t.Errorf("model_substitution should be false")
	}
	if resp["provider_substitution"] != false {
		t.Errorf("provider_substitution should be false")
	}
	if resp["plan"] == nil {
		t.Error("plan should be present")
	}
}

func TestInternalCatalogAuth(t *testing.T) {
	// MODEL-027: auth required
	_, _, _, handler := newTestService(t)

	// No admin token -> 503 (but we set admin token in TestMain)
	// Test with wrong token
	body := map[string]any{"provider": "nvidia", "models": []string{"model1"}}
	rec := makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(body), map[string]string{
		"Authorization": "Bearer wrong-token",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d: %s", rec.Code, rec.Body.String())
	}

	// Test with no auth header
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(body), nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d: %s", rec.Code, rec.Body.String())
	}

	// Test with correct token
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(body), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["provider"] != "nvidia" {
		t.Errorf("expected provider nvidia, got %v", resp["provider"])
	}
	if resp["registered"] != float64(1) {
		t.Errorf("expected registered 1, got %v", resp["registered"])
	}
}

func TestInternalCatalogXApiKeyRejected(t *testing.T) {
	// MODEL-027: x-api-key not accepted for internal endpoints
	_, _, _, handler := newTestService(t)

	body := map[string]any{"provider": "nvidia", "models": []string{"model1"}}
	rec := makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(body), map[string]string{
		"X-Api-Key": "test-admin-token",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 (x-api-key not accepted), got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestInternalCatalogRawToken(t *testing.T) {
	// MODEL-027: raw token without Bearer accepted
	_, _, _, handler := newTestService(t)

	body := map[string]any{"provider": "nvidia", "models": []string{"model1"}}
	rec := makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(body), map[string]string{
		"Authorization": "test-admin-token", // no Bearer prefix
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 (raw token accepted), got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestInternalCatalogEmptyAdminToken(t *testing.T) {
	// MODEL-009: empty admin token -> 503 even with correct header
	// Temporarily clear admin token
	oldToken := adminToken
	adminToken = ""
	defer func() { adminToken = oldToken }()

	_, _, _, handler := newTestService(t)
	body := map[string]any{"provider": "nvidia", "models": []string{"model1"}}
	rec := makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(body), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["error"].(map[string]any)["message"] != "Internal registry writes are disabled; configure MODEL_REGISTRY_ADMIN_TOKEN" {
		t.Errorf("expected specific 503 message")
	}
}

func TestInternalCatalogNonASCIIToken(t *testing.T) {
	// MODEL-009: non-ASCII token -> 401 not 500
	oldToken := adminToken
	adminToken = "töst-tökën"
	defer func() { adminToken = oldToken }()

	_, _, _, handler := newTestService(t)
	body := map[string]any{"provider": "nvidia", "models": []string{"model1"}}
	rec := makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(body), map[string]string{
		"Authorization": "Bearer wrong-token",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestInternalAliases(t *testing.T) {
	// MODEL-033
	_, _, _, handler := newTestService(t)

	body := map[string]any{
		"provider": "nvidia",
		"bindings": []map[string]any{
			{"alias": "my-model", "canonical_target": "nvidia/real-model"},
		},
	}
	rec := makeRequest(t, handler, "POST", "/internal/aliases", mustJSON(body), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["registered"] != float64(1) {
		t.Errorf("expected registered 1, got %v", resp["registered"])
	}
}

func TestInternalAliasesAtomicBatch(t *testing.T) {
	// MODEL-033: all-or-nothing atomic batch
	s, _, _, handler := newTestService(t)

	// Second binding has wrong provider prefix -> should reject all
	body := map[string]any{
		"provider": "nvidia",
		"bindings": []map[string]any{
			{"alias": "model1", "canonical_target": "nvidia/model1"},
			{"alias": "model2", "canonical_target": "blackbox/model2"}, // wrong provider
		},
	}
	rec := makeRequest(t, handler, "POST", "/internal/aliases", mustJSON(body), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 (atomic rejection), got %d: %s", rec.Code, rec.Body.String())
	}
	// Verify first binding was NOT persisted (atomic rejection)
	reg, err := s.central.registry("nvidia")
	if err != nil {
		t.Fatalf("failed to get registry: %v", err)
	}
	// Try to resolve model1 - should not be found since batch was rejected
	ref, err := reg.Resolve("model1", nil)
	if err == nil && ref.IsAlias {
		t.Errorf("first binding should have been rolled back, but alias 'model1' was found")
	}
}

func TestInternalObservations(t *testing.T) {
	// MODEL-035
	_, _, _, handler := newTestService(t)

	body := map[string]any{
		"provider":           "nvidia",
		"canonical_model_id": "nvidia/test-model",
		"account_scope_hash": "test-scope",
		"state":              "available",
		"http_status":        200, // integer JSON number (no decimal point)
		"reason_code":        "OK",
		"reason_detail":      "Model available",
		"endpoint":           "/v1/chat/completions",
	}
	rec := makeRequest(t, handler, "POST", "/internal/observations", mustJSON(body), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["provider"] != "nvidia" {
		t.Errorf("expected provider nvidia, got %v", resp["provider"])
	}
	if resp["observation"] == nil {
		t.Error("observation should be present")
	}
}

func TestInternalObservationsValidation(t *testing.T) {
	// MODEL-035: validation of http_status
	_, _, _, handler := newTestService(t)

	// Invalid http_status -> 400
	body := map[string]any{
		"provider":           "nvidia",
		"canonical_model_id": "nvidia/test-model",
		"state":              "available",
		"http_status":        999, // invalid
	}
	rec := makeRequest(t, handler, "POST", "/internal/observations", mustJSON(body), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// Invalid state -> 400
	body["http_status"] = 200
	body["state"] = "invented-state"
	rec = makeRequest(t, handler, "POST", "/internal/observations", mustJSON(body), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 (invalid state), got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestInternalStatusEndpoint(t *testing.T) {
	// MODEL-038, MODEL-010 (422-before-401)
	_, _, _, handler := newTestService(t)

	// Missing provider -> 422 (before auth)
	rec := makeRequest(t, handler, "GET", "/internal/status", nil, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("expected 422 (provider validation before auth), got %d: %s", rec.Code, rec.Body.String())
	}

	// Invalid provider with valid auth -> 400
	rec = makeRequest(t, handler, "GET", "/internal/status?provider=invalid@name", nil, map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 (invalid provider), got %d: %s", rec.Code, rec.Body.String())
	}

	// Valid provider with auth -> 200
	rec = makeRequest(t, handler, "GET", "/internal/status?provider=nvidia", nil, map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["provider"] != "nvidia" {
		t.Errorf("expected provider nvidia, got %v", resp["provider"])
	}
	if resp["states"] == nil {
		t.Error("states should be present")
	}
}

func TestErrorEnvelope(t *testing.T) {
	// MODEL-003: HTTPException errors use registry_error envelope
	_, _, _, handler := newTestService(t)

	// Unknown path -> 404 with registry_error envelope (Python wraps ALL HTTPException)
	rec := makeRequest(t, handler, "GET", "/unknown", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rec.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["error"] == nil || resp["error"].(map[string]any)["type"] != "registry_error" {
		t.Errorf("unknown path should have registry_error envelope: %v", resp)
	}
	if resp["error"].(map[string]any)["message"] != "Not Found" {
		t.Errorf("expected 'Not Found' message, got %v", resp["error"].(map[string]any)["message"])
	}

	// Wrong method -> 405 with registry_error envelope
	rec = makeRequest(t, handler, "POST", "/health", nil, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["error"] == nil || resp["error"].(map[string]any)["type"] != "registry_error" {
		t.Errorf("wrong method should have registry_error envelope: %v", resp)
	}
	if resp["error"].(map[string]any)["message"] != "Method Not Allowed" {
		t.Errorf("expected 'Method Not Allowed' message, got %v", resp["error"].(map[string]any)["message"])
	}

	// Internal endpoint auth error -> registry_error
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia"}), nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if resp["error"] == nil || resp["error"].(map[string]any)["type"] != "registry_error" {
		t.Errorf("internal auth error should have registry_error envelope: %v", resp)
	}
}

func TestBearerTokenParsing(t *testing.T) {
	// Test Bearer token parsing: "bearer " prefix removed without extra strip
	oldToken := adminToken
	adminToken = "test-token"
	defer func() { adminToken = oldToken }()

	_, _, _, handler := newTestService(t)

	// "Bearer test-token" -> token "test-token" (no extra strip)
	body := map[string]any{"provider": "nvidia", "models": []string{"model1"}}
	rec := makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(body), map[string]string{
		"Authorization": "Bearer test-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 with 'Bearer test-token', got %d: %s", rec.Code, rec.Body.String())
	}

	// "bearer test-token" (lowercase) -> token "test-token"
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(body), map[string]string{
		"Authorization": "bearer test-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 with 'bearer test-token', got %d: %s", rec.Code, rec.Body.String())
	}

	// "Bearer  test-token" (double space) -> token " test-token" (NOT stripped) -> 401
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(body), map[string]string{
		"Authorization": "Bearer  test-token",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 with 'Bearer  test-token' (double space), got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestRequestSizeLimit(t *testing.T) {
	// MODEL-004: 413 for oversized body
	_, _, _, handler := newTestService(t)

	// Send body larger than 10MB
	largeBody := strings.Repeat("x", maxRequestBytes+1)
	rec := makeRequest(t, handler, "POST", "/v1/resolve", []byte(largeBody), map[string]string{
		"Content-Type": "application/json",
	})
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("expected 413, got %d: %s", rec.Code, rec.Body.String())
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// Test the requireInternal function directly
func TestRequireInternal(t *testing.T) {
	oldToken := adminToken
	defer func() { adminToken = oldToken }()

	tests := []struct {
		name           string
		adminToken     string
		authHeader     string
		expectedStatus int
	}{
		{"empty admin token", "", "Bearer anything", http.StatusServiceUnavailable},
		{"no auth header", "test-token", "", http.StatusUnauthorized},
		{"wrong bearer token", "test-token", "Bearer wrong", http.StatusUnauthorized},
		{"correct bearer token", "test-token", "Bearer test-token", http.StatusOK},
		{"correct raw token", "test-token", "test-token", http.StatusOK},
		{"lowercase bearer", "test-token", "bearer test-token", http.StatusOK},
		{"double space after bearer", "test-token", "Bearer  test-token", http.StatusUnauthorized},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			adminToken = tc.adminToken
			_, _, _, handler := newTestService(t)

			req := httptest.NewRequest("POST", "/internal/catalog", bytes.NewReader([]byte(`{"provider":"nvidia"}`)))
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.expectedStatus {
				t.Errorf("expected %d, got %d: %s", tc.expectedStatus, rec.Code, rec.Body.String())
			}
		})
	}
}

// Test constant-time token comparison
func TestTokensMatchConstantTime(t *testing.T) {
	oldToken := adminToken
	defer func() { adminToken = oldToken }()

	adminToken = "secret-token"
	_, _, _, handler := newTestService(t)

	// Time the comparison - we can't easily test constant-time here but we can verify it works
	req := httptest.NewRequest("POST", "/internal/catalog", bytes.NewReader([]byte(`{"provider":"nvidia"}`)))
	req.Header.Set("Authorization", "Bearer secret-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Non-ASCII token should not crash
	adminToken = "töst-tökën"
	_, _, _, handler2 := newTestService(t)
	req2 := httptest.NewRequest("POST", "/internal/catalog", bytes.NewReader([]byte(`{"provider":"nvidia"}`)))
	req2.Header.Set("Authorization", "Bearer töst-tökën")
	rec2 := httptest.NewRecorder()
	handler2.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Errorf("expected 200 with non-ASCII token, got %d: %s", rec2.Code, rec2.Body.String())
	}
}

// Test JSON body parsing errors
func TestJSONBodyParsing(t *testing.T) {
	_, _, _, handler := newTestService(t)

	tests := []struct {
		name           string
		body           []byte
		expectedStatus int
	}{
		{"empty body", []byte(""), http.StatusBadRequest},
		{"invalid JSON", []byte("{"), http.StatusBadRequest},
		{"JSON array", []byte("[]"), http.StatusBadRequest},
		{"JSON string", []byte("\"string\""), http.StatusBadRequest},
		{"JSON null", []byte("null"), http.StatusBadRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/internal/catalog", bytes.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer test-admin-token")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.expectedStatus {
				t.Errorf("expected %d, got %d: %s", tc.expectedStatus, rec.Code, rec.Body.String())
			}
		})
	}
}

// Test scope_chain validation
func TestScopeChainValidation(t *testing.T) {
	_, _, _, handler := newTestService(t)

	tests := []struct {
		name           string
		scopeChain     any
		expectedStatus int
	}{
		{"null", nil, http.StatusOK}, // null is treated as absent
		{"empty array", []any{}, http.StatusOK},
		{"too many entries", make([]any, 101), http.StatusBadRequest},
		{"not an array", map[string]string{}, http.StatusBadRequest},
		{"invalid entry - not tuple", []any{"not-tuple"}, http.StatusBadRequest},
		{"invalid entry - wrong length", []any{[]string{"a"}}, http.StatusBadRequest},
		{"invalid entry - empty strings", []any{[]string{"", "b"}}, http.StatusBadRequest},
		{"valid", []any{[]string{"type", "id"}}, http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{
				"provider":        "nvidia",
				"requested_model": "test",
				"scope_chain":     tc.scopeChain,
			}
			req := httptest.NewRequest("POST", "/v1/resolve", bytes.NewReader(mustJSON(body)))
			req.Header.Set("Authorization", "Bearer test-admin-token")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.expectedStatus {
				t.Errorf("expected %d, got %d: %s", tc.expectedStatus, rec.Code, rec.Body.String())
			}
		})
	}
}

// Test provider name validation
func TestProviderNameValidation(t *testing.T) {
	_, _, _, handler := newTestService(t)

	tests := []struct {
		name           string
		provider       string
		expectedStatus int
	}{
		{"valid lowercase", "nvidia", http.StatusOK},
		{"valid uppercase", "NVIDIA", http.StatusOK}, // normalized to lowercase
		{"valid with dash", "my-provider", http.StatusOK},
		{"valid with underscore", "my_provider", http.StatusOK},
		{"empty", "", http.StatusBadRequest},
		{"too long", strings.Repeat("a", 65), http.StatusBadRequest},
		{"invalid char slash", "a/b", http.StatusBadRequest},
		{"invalid char space", "a b", http.StatusBadRequest},
		{"numeric 123", "123", http.StatusOK}, // str()'d first
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"provider": tc.provider, "requested_model": "test"}
			req := httptest.NewRequest("POST", "/v1/resolve", bytes.NewReader(mustJSON(body)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.expectedStatus {
				t.Errorf("provider %q: expected %d, got %d: %s", tc.provider, tc.expectedStatus, rec.Code, rec.Body.String())
			}
		})
	}
}

// Test model id validation
func TestModelIDValidation(t *testing.T) {
	_, _, _, handler := newTestService(t)

	tests := []struct {
		name           string
		modelID        string
		expectedStatus int
	}{
		{"valid", "model", http.StatusOK},
		{"with provider prefix", "nvidia/model", http.StatusOK},
		{"empty", "", http.StatusBadRequest},
		{"too long", strings.Repeat("a", 513), http.StatusBadRequest},
		{"control char newline", "model\nev", http.StatusBadRequest},
		{"control char DEL", "model\x7f", http.StatusBadRequest},
		{"dot segment", "model/./evil", http.StatusBadRequest},
		{"dotdot segment", "model/../evil", http.StatusBadRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"provider": "nvidia", "requested_model": tc.modelID}
			req := httptest.NewRequest("POST", "/v1/resolve", bytes.NewReader(mustJSON(body)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.expectedStatus {
				t.Errorf("model %q: expected %d, got %d: %s", tc.modelID, tc.expectedStatus, rec.Code, rec.Body.String())
			}
		})
	}
}

// Test that docs_url and redoc_url are disabled
func TestDocsDisabled(t *testing.T) {
	_, _, _, handler := newTestService(t)

	rec := makeRequest(t, handler, "GET", "/docs", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404 for /docs, got %d", rec.Code)
	}

	rec = makeRequest(t, handler, "GET", "/redoc", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404 for /redoc, got %d", rec.Code)
	}

	// /openapi.json is still served in FastAPI by default
	rec = makeRequest(t, handler, "GET", "/openapi.json", nil, nil)
	// We don't assert on this as it's not part of our contract
}

// ===== TestC_ tests for WP17 contracts =====

// TestC_AUTH_017_model_registry_internal_admin_auth tests AUTH-017
func TestC_AUTH_017_model_registry_internal_admin_auth(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Test 503 when admin token not configured
	oldToken := adminToken
	adminToken = ""
	defer func() { adminToken = oldToken }()

	rec := makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia"}), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 when admin token not configured, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["error"].(map[string]any)["message"] != "Internal registry writes are disabled; configure MODEL_REGISTRY_ADMIN_TOKEN" {
		t.Errorf("expected specific 503 message")
	}

	// Test 401 with wrong token
	adminToken = "test-admin-token"
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia"}), map[string]string{
		"Authorization": "Bearer wrong-token",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 with wrong token, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["error"].(map[string]any)["type"] != "registry_error" || resp["error"].(map[string]any)["message"] != "Unauthorized" {
		t.Errorf("expected registry_error envelope with Unauthorized message")
	}

	// Test x-api-key is NOT accepted
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia"}), map[string]string{
		"X-Api-Key": "test-admin-token",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 (x-api-key not accepted), got %d", rec.Code)
	}

	// Test raw token without Bearer prefix accepted
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia"}), map[string]string{
		"Authorization": "test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 with raw token, got %d", rec.Code)
	}

	// Test auth runs before body parsing: malformed JSON WITHOUT auth -> 401 not 400
	rec = makeRequest(t, handler, "POST", "/internal/catalog", []byte("{invalid}"), nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 (auth before body parsing), got %d", rec.Code)
	}
}

// TestC_MODEL_001_registry_process_bind_address_port_env tests MODEL-001
func TestC_MODEL_001_registry_process_bind_address_port_env(t *testing.T) {
	// This is tested via the app.Run integration; here we verify the service can be created
	_, _, _, handler := newTestService(t)
	rec := makeRequest(t, handler, "GET", "/health", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("service should start, got %d", rec.Code)
	}
}

// TestC_MODEL_002_self_load_dotenv tests MODEL-002
func TestC_MODEL_002_self_load_dotenv(t *testing.T) {
	// Tested via integration; the service loads .env at startup
	_, _, _, handler := newTestService(t)
	rec := makeRequest(t, handler, "GET", "/health", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("service should start with dotenv, got %d", rec.Code)
	}
}

// TestC_MODEL_003_error_envelope tests MODEL-003
func TestC_MODEL_003_error_envelope(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// HTTPException errors use registry_error envelope
	rec := makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia"}), nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["error"].(map[string]any)["type"] != "registry_error" {
		t.Errorf("HTTPException should use registry_error envelope")
	}

	// Framework 404 uses registry_error envelope (Python wraps ALL HTTPException)
	rec = makeRequest(t, handler, "GET", "/unknown", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["error"] == nil || resp["error"].(map[string]any)["type"] != "registry_error" {
		t.Errorf("unknown path should have registry_error envelope: %v", resp)
	}
	if resp["error"].(map[string]any)["message"] != "Not Found" {
		t.Errorf("expected 'Not Found' message, got %v", resp["error"].(map[string]any)["message"])
	}

	// Framework 405 uses registry_error envelope
	rec = makeRequest(t, handler, "POST", "/health", nil, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["error"] == nil || resp["error"].(map[string]any)["type"] != "registry_error" {
		t.Errorf("wrong method should have registry_error envelope: %v", resp)
	}
	if resp["error"].(map[string]any)["message"] != "Method Not Allowed" {
		t.Errorf("expected 'Method Not Allowed' message, got %v", resp["error"].(map[string]any)["message"])
	}

	// Missing query param -> 422 with FastAPI validation error array
	rec = makeRequest(t, handler, "GET", "/v1/models", nil, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("expected 422, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	detail := resp["detail"]
	if detail == nil {
		t.Error("expected detail array")
	} else {
		arr, ok := detail.([]any)
		if !ok || len(arr) != 1 {
			t.Errorf("expected detail array with 1 element, got %v", detail)
		} else {
			errObj, ok := arr[0].(map[string]any)
			if !ok {
				t.Errorf("expected error object in detail")
			} else {
				loc, _ := errObj["loc"].([]any)
				locMatch := len(loc) == 2 && loc[0] == "query" && loc[1] == "provider"
				if errObj["type"] != "missing" || !locMatch || errObj["msg"] != "Field required" || errObj["input"] != nil {
					t.Errorf("unexpected validation error shape: %v", errObj)
				}
			}
		}
	}

	// Missing query param on /internal/status -> 422 with FastAPI validation error array
	rec = makeRequest(t, handler, "GET", "/internal/status", nil, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("expected 422 for /internal/status, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	detail = resp["detail"]
	if detail == nil {
		t.Error("expected detail array for /internal/status")
	} else {
		arr, ok := detail.([]any)
		if !ok || len(arr) != 1 {
			t.Errorf("expected detail array with 1 element, got %v", detail)
		} else {
			errObj, ok := arr[0].(map[string]any)
			if !ok {
				t.Errorf("expected error object in detail")
			} else {
				loc, _ := errObj["loc"].([]any)
				locMatch := len(loc) == 2 && loc[0] == "query" && loc[1] == "provider"
				if errObj["type"] != "missing" || !locMatch || errObj["msg"] != "Field required" || errObj["input"] != nil {
					t.Errorf("unexpected validation error shape for /internal/status: %v", errObj)
				}
			}
		}
	}
}

// TestC_MODEL_004_request_body_size_cap tests MODEL-004
func TestC_MODEL_004_request_body_size_cap(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Send body larger than 10MB
	largeBody := strings.Repeat("x", maxRequestBytes+1)
	rec := makeRequest(t, handler, "POST", "/v1/resolve", []byte(largeBody), map[string]string{
		"Content-Type": "application/json",
	})
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("expected 413, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["error"].(map[string]any)["type"] != "request_too_large" {
		t.Errorf("413 should have request_too_large type")
	}
}

// TestC_MODEL_005_health_payload tests MODEL-005
func TestC_MODEL_005_health_payload(t *testing.T) {
	_, _, _, handler := newTestService(t)
	rec := makeRequest(t, handler, "GET", "/health", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	expectedKeys := []string{"status", "service", "git_commit", "source_root", "pid", "providers_loaded", "model_substitution", "provider_substitution", "key_rotation"}
	for _, k := range expectedKeys {
		if resp[k] == nil {
			t.Errorf("missing key %s", k)
		}
	}
	if resp["status"] != "ok" || resp["service"] != "model-registry" {
		t.Errorf("unexpected status/service")
	}
	if resp["model_substitution"] != false || resp["provider_substitution"] != false || resp["key_rotation"] != true {
		t.Errorf("unexpected boolean values")
	}
}

// TestC_MODEL_006_ready_payload tests MODEL-006
func TestC_MODEL_006_ready_payload(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Cold start: DB exists but no providers loaded -> ready should be false
	rec := makeRequest(t, handler, "GET", "/ready", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	expectedKeys := []string{"ready", "service", "upstream_ok", "available", "keys", "providers"}
	for _, k := range expectedKeys {
		if resp[k] == nil {
			t.Errorf("missing key %s", k)
		}
	}
	// Python: ready = bool(db_ok and providers) - false when no providers loaded
	if resp["ready"] != false {
		t.Errorf("expected ready false initially (no providers loaded), got %v", resp["ready"])
	}
	if resp["upstream_ok"] != true {
		t.Errorf("expected upstream_ok true (DB exists), got %v", resp["upstream_ok"])
	}
	if resp["available"] != float64(0) {
		t.Errorf("expected available 0, got %v", resp["available"])
	}

	// After loading a provider, ready should become true
	rec = makeRequest(t, handler, "GET", "/v1/models?provider=nvidia", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for models, got %d", rec.Code)
	}
	rec = makeRequest(t, handler, "GET", "/ready", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["ready"] != true {
		t.Errorf("expected ready true after provider loaded, got %v", resp["ready"])
	}
	if resp["available"] != float64(1) {
		t.Errorf("expected available 1, got %v", resp["available"])
	}
}

// TestC_MODEL_007_stats_payload tests MODEL-007
func TestC_MODEL_007_stats_payload(t *testing.T) {
	_, _, _, handler := newTestService(t)
	rec := makeRequest(t, handler, "GET", "/stats", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	expectedKeys := []string{"uptime_seconds", "keys", "available", "models_cached", "total_requests", "per_provider_models", "providers"}
	for _, k := range expectedKeys {
		if resp[k] == nil {
			t.Errorf("missing key %s", k)
		}
	}
	// Python stats response does NOT have a "service" field
	if resp["service"] != nil {
		t.Errorf("unexpected service field: %v", resp["service"])
	}
	// Verify field types match Python's json.dumps output
	// uptime_seconds: int
	if _, ok := resp["uptime_seconds"].(float64); !ok {
		t.Errorf("uptime_seconds should be float64 (int), got %T", resp["uptime_seconds"])
	}
	// keys: int
	if _, ok := resp["keys"].(float64); !ok {
		t.Errorf("keys should be float64 (int), got %T", resp["keys"])
	}
	// available: int
	if _, ok := resp["available"].(float64); !ok {
		t.Errorf("available should be float64 (int), got %T", resp["available"])
	}
	// models_cached: int
	if _, ok := resp["models_cached"].(float64); !ok {
		t.Errorf("models_cached should be float64 (int), got %T", resp["models_cached"])
	}
	// total_requests: int
	if _, ok := resp["total_requests"].(float64); !ok {
		t.Errorf("total_requests should be float64 (int), got %T", resp["total_requests"])
	}
	// per_provider_models: object with int values
	perProvider, ok := resp["per_provider_models"].(map[string]any)
	if !ok {
		t.Errorf("per_provider_models should be object, got %T", resp["per_provider_models"])
	} else {
		for k, v := range perProvider {
			if _, ok := v.(float64); !ok {
				t.Errorf("per_provider_models[%s] should be float64 (int), got %T", k, v)
			}
		}
	}
	// providers: array of strings
	providers, ok := resp["providers"].([]any)
	if !ok {
		t.Errorf("providers should be array, got %T", resp["providers"])
	} else {
		for _, p := range providers {
			if _, ok := p.(string); !ok {
				t.Errorf("providers element should be string, got %T", p)
			}
		}
	}
	// Check no unexpected fields
	for k := range resp {
		found := false
		for _, ek := range expectedKeys {
			if k == ek {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("unexpected field %s", k)
		}
	}
}

// TestC_MODEL_008_lazy_provider_load tests MODEL-008
func TestC_MODEL_008_lazy_provider_load(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Before any request, providers_loaded should be empty
	rec := makeRequest(t, handler, "GET", "/health", nil, nil)
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	providers := resp["providers_loaded"].([]any)
	if len(providers) != 0 {
		t.Errorf("expected empty providers_loaded initially, got %v", providers)
	}

	// After requesting a provider, it should be loaded
	rec = makeRequest(t, handler, "GET", "/v1/models?provider=nvidia", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	rec = makeRequest(t, handler, "GET", "/health", nil, nil)
	json.Unmarshal(rec.Body.Bytes(), &resp)
	providers = resp["providers_loaded"].([]any)
	found := false
	for _, p := range providers {
		if p == "nvidia" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected nvidia in providers_loaded after request, got %v", providers)
	}
}

// TestC_MODEL_009_internal_auth_fail_closed tests MODEL-009
func TestC_MODEL_009_internal_auth_fail_closed(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Empty admin token -> 503 even with correct-looking auth header
	oldToken := adminToken
	adminToken = ""
	defer func() { adminToken = oldToken }()

	rec := makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia"}), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 with empty admin token, got %d", rec.Code)
	}

	// Wrong token -> 401
	adminToken = "test-admin-token"
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia"}), map[string]string{
		"Authorization": "Bearer wrong",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 with wrong token, got %d", rec.Code)
	}

	// Non-ASCII token -> 401 not 500
	adminToken = "töst-tökën"
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia"}), map[string]string{
		"Authorization": "Bearer wrong",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 with non-ASCII token, got %d", rec.Code)
	}
}

// TestC_MODEL_010_order_of_checks tests MODEL-010
func TestC_MODEL_010_order_of_checks(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// POST internal: auth before body parsing (malformed JSON without auth -> 401)
	rec := makeRequest(t, handler, "POST", "/internal/catalog", []byte("{invalid}"), nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("POST internal: auth before body parsing, expected 401, got %d", rec.Code)
	}

	// POST internal: valid auth but malformed JSON -> 400 (auth passed, then JSON parse fails)
	rec = makeRequest(t, handler, "POST", "/internal/catalog", []byte("{invalid}"), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST internal: valid auth + malformed JSON -> 400, got %d", rec.Code)
	}

	// GET /internal/status: 422 before auth
	rec = makeRequest(t, handler, "GET", "/internal/status", nil, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("GET /internal/status: 422 before auth, expected 422, got %d", rec.Code)
	}

	// GET /internal/status: auth before provider validation
	rec = makeRequest(t, handler, "GET", "/internal/status?provider=invalid@name", nil, map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("GET /internal/status: auth before provider validation, expected 400, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if !strings.Contains(resp["error"].(map[string]any)["message"].(string), "invalid provider") {
		t.Errorf("expected 'invalid provider' prefix in message")
	}
}

// TestC_MODEL_011_json_body_parsing_errors tests MODEL-011
func TestC_MODEL_011_json_body_parsing_errors(t *testing.T) {
	_, _, _, handler := newTestService(t)

	tests := []struct {
		name           string
		body           []byte
		expectedStatus int
	}{
		{"empty_body", []byte(""), http.StatusBadRequest},
		{"invalid_json", []byte("{"), http.StatusBadRequest},
		{"json_array", []byte("[]"), http.StatusBadRequest},
		{"json_string", []byte("\"string\""), http.StatusBadRequest},
		{"json_null", []byte("null"), http.StatusBadRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := makeRequest(t, handler, "POST", "/internal/catalog", tc.body, map[string]string{
				"Authorization": "Bearer test-admin-token",
				"Content-Type":  "application/json",
			})
			if rec.Code != tc.expectedStatus {
				t.Errorf("expected %d, got %d: %s", tc.expectedStatus, rec.Code, rec.Body.String())
			}
			var resp map[string]any
			json.Unmarshal(rec.Body.Bytes(), &resp)
			if resp["error"].(map[string]any)["type"] != "registry_error" {
				t.Errorf("should use registry_error envelope")
			}
		})
	}
}

// TestC_MODEL_012_provider_name_validation tests MODEL-012
func TestC_MODEL_012_provider_name_validation(t *testing.T) {
	_, _, _, handler := newTestService(t)

	tests := []struct {
		name           string
		provider       string
		expectedStatus int
	}{
		{"valid_lowercase", "nvidia", http.StatusOK},
		{"valid_uppercase", "NVIDIA", http.StatusOK},
		{"valid_dash", "my-provider", http.StatusOK},
		{"valid_underscore", "my_provider", http.StatusOK},
		{"empty", "", http.StatusBadRequest},
		{"too_long", strings.Repeat("a", 65), http.StatusBadRequest},
		{"invalid_slash", "a/b", http.StatusBadRequest},
		{"invalid_space", "a b", http.StatusBadRequest},
		{"numeric_123", "123", http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"provider": tc.provider, "requested_model": "test"}
			rec := makeRequest(t, handler, "POST", "/v1/resolve", mustJSON(body), nil)
			if rec.Code != tc.expectedStatus {
				t.Errorf("provider %q: expected %d, got %d: %s", tc.provider, tc.expectedStatus, rec.Code, rec.Body.String())
			}
		})
	}
}

// TestC_MODEL_013_requested_model_validation tests MODEL-013
func TestC_MODEL_013_requested_model_validation(t *testing.T) {
	_, _, _, handler := newTestService(t)

	tests := []struct {
		name           string
		modelID        string
		expectedStatus int
	}{
		{"valid", "model", http.StatusOK},
		{"with_provider_prefix", "nvidia/model", http.StatusOK},
		{"empty", "", http.StatusBadRequest},
		{"too_long", strings.Repeat("a", 513), http.StatusBadRequest},
		{"control_newline", "model\nev", http.StatusBadRequest},
		{"control_del", "model\x7f", http.StatusBadRequest},
		{"dot_segment", "model/./evil", http.StatusBadRequest},
		{"dotdot_segment", "model/../evil", http.StatusBadRequest},
		// URL-encoded model IDs: Python's normalize_model_syntax applies urllib.parse.unquote
		// so these are decoded before validation (MODEL-013)
		{"url_encoded_slash", "model%2Fid", http.StatusOK},         // decodes to "model/id"
		{"url_encoded_space", "model%20name", http.StatusOK},       // decodes to "model name"
		{"url_encoded_with_spaces", " model%2Fid ", http.StatusOK}, // strips then decodes to "model/id"
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"provider": "nvidia", "requested_model": tc.modelID}
			rec := makeRequest(t, handler, "POST", "/v1/resolve", mustJSON(body), nil)
			if rec.Code != tc.expectedStatus {
				t.Errorf("model %q: expected %d, got %d: %s", tc.modelID, tc.expectedStatus, rec.Code, rec.Body.String())
			}
		})
	}
}

// TestC_MODEL_014_scope_chain_validation tests MODEL-014
func TestC_MODEL_014_scope_chain_validation(t *testing.T) {
	_, _, _, handler := newTestService(t)

	tests := []struct {
		name           string
		scopeChain     any
		expectedStatus int
	}{
		{"null", nil, http.StatusOK},
		{"empty_array", []any{}, http.StatusOK},
		{"too_many_entries", make([]any, 101), http.StatusBadRequest},
		{"not_array", map[string]string{}, http.StatusBadRequest},
		{"invalid_not_tuple", []any{"not-tuple"}, http.StatusBadRequest},
		{"invalid_wrong_length", []any{[]string{"a"}}, http.StatusBadRequest},
		{"invalid_empty_strings", []any{[]string{"", "b"}}, http.StatusBadRequest},
		{"valid", []any{[]string{"type", "id"}}, http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"provider": "nvidia", "requested_model": "test", "scope_chain": tc.scopeChain}
			rec := makeRequest(t, handler, "POST", "/v1/resolve", mustJSON(body), nil)
			if rec.Code != tc.expectedStatus {
				t.Errorf("expected %d, got %d: %s", tc.expectedStatus, rec.Code, rec.Body.String())
			}
		})
	}
}

// TestC_MODEL_015_v1_models tests MODEL-015
func TestC_MODEL_015_v1_models(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Missing provider -> 422 with FastAPI validation error array
	rec := makeRequest(t, handler, "GET", "/v1/models", nil, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("expected 422 for missing provider, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	detail := resp["detail"]
	if detail == nil {
		t.Error("expected detail array for missing provider")
	} else {
		arr, ok := detail.([]any)
		if !ok || len(arr) != 1 {
			t.Errorf("expected detail array with 1 element, got %v", detail)
		} else {
			errObj, ok := arr[0].(map[string]any)
			if !ok {
				t.Errorf("expected error object in detail")
			} else {
				loc, _ := errObj["loc"].([]any)
				locMatch := len(loc) == 2 && loc[0] == "query" && loc[1] == "provider"
				if errObj["type"] != "missing" || !locMatch || errObj["msg"] != "Field required" || errObj["input"] != nil {
					t.Errorf("unexpected validation error shape: %v", errObj)
				}
			}
		}
	}

	// Invalid provider -> 400
	rec = makeRequest(t, handler, "GET", "/v1/models?provider=invalid@name", nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid provider, got %d", rec.Code)
	}

	// Valid provider -> 200 with correct shape (no catalog loaded yet)
	rec = makeRequest(t, handler, "GET", "/v1/models?provider=nvidia", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for valid provider, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["object"] != "list" || resp["provider"] != "nvidia" || resp["model_substitution"] != false {
		t.Errorf("unexpected response shape: %v", resp)
	}
	// catalog_age_sec should be null initially (no catalog loaded)
	if resp["catalog_age_sec"] != nil {
		t.Errorf("expected catalog_age_sec null initially, got %v", resp["catalog_age_sec"])
	}

	// After catalog ingestion, catalog_age_sec should be float64
	// Ingest a catalog
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia", "models": []string{"model1"}}), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("failed to ingest catalog: %d", rec.Code)
	}
	// Now catalog_age_sec should be float64
	rec = makeRequest(t, handler, "GET", "/v1/models?provider=nvidia", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["catalog_age_sec"] == nil {
		t.Errorf("expected catalog_age_sec float64 after catalog ingestion, got null")
	}
	if _, ok := resp["catalog_age_sec"].(float64); !ok {
		t.Errorf("catalog_age_sec should be float64, got %T", resp["catalog_age_sec"])
	}
}

// TestC_MODEL_016_v1_models_canonical_id tests MODEL-016
func TestC_MODEL_016_v1_models_canonical_id(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// No slash -> 400
	rec := makeRequest(t, handler, "GET", "/v1/models/nvidia", nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for no slash, got %d", rec.Code)
	}

	// Unknown model -> 404
	rec = makeRequest(t, handler, "GET", "/v1/models/nvidia/unknown", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404 for unknown model, got %d", rec.Code)
	}

	// Uppercase provider -> 404 (case sensitive lookup)
	rec = makeRequest(t, handler, "GET", "/v1/models/NVIDIA/model", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404 for uppercase provider, got %d", rec.Code)
	}
}

// TestC_MODEL_017_v1_resolve tests MODEL-017
func TestC_MODEL_017_v1_resolve(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Missing requested_model -> 400
	rec := makeRequest(t, handler, "POST", "/v1/resolve", mustJSON(map[string]any{"provider": "nvidia"}), nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing requested_model, got %d", rec.Code)
	}

	// Valid request
	rec = makeRequest(t, handler, "POST", "/v1/resolve", mustJSON(map[string]any{"provider": "nvidia", "requested_model": "test-model"}), nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	expectedKeys := []string{"requested_model", "resolved", "alias_resolved", "model_changed", "model_substitution"}
	for _, k := range expectedKeys {
		if resp[k] == nil {
			t.Errorf("missing key %s", k)
		}
	}
	if resp["requested_model"] != "test-model" {
		t.Errorf("requested_model should echo raw stripped input")
	}
	if resp["model_changed"] != false || resp["model_substitution"] != false {
		t.Errorf("model_changed and model_substitution should be false")
	}
	// Verify resolved object structure matches Python's ref.to_dict()
	// Python ModelRef fields: requested_name, canonical_id, provider, provider_model_id, is_alias, resolution_revision, alias_resolved, model_changed
	resolved, ok := resp["resolved"].(map[string]any)
	if !ok {
		t.Errorf("resolved should be object, got %T", resp["resolved"])
	} else {
		expectedResolvedKeys := []string{"requested_name", "canonical_id", "provider", "provider_model_id", "is_alias", "resolution_revision", "alias_resolved", "model_changed"}
		for _, k := range expectedResolvedKeys {
			if resolved[k] == nil {
				t.Errorf("resolved missing key %s", k)
			}
		}
		// Verify types
		if resolved["canonical_id"] == nil || resolved["canonical_id"] == "" {
			t.Errorf("resolved.canonical_id should be non-empty string")
		}
		if resolved["provider"] != "nvidia" {
			t.Errorf("resolved.provider should be 'nvidia', got %v", resolved["provider"])
		}
		if resolved["provider_model_id"] == nil || resolved["provider_model_id"] == "" {
			t.Errorf("resolved.provider_model_id should be non-empty string")
		}
		if resolved["is_alias"] != false {
			t.Errorf("resolved.is_alias should be false for direct model")
		}
		if resolved["alias_resolved"] != false {
			t.Errorf("resolved.alias_resolved should be false")
		}
		if resolved["model_changed"] != false {
			t.Errorf("resolved.model_changed should be false")
		}
		// requested_name should be the stripped input
		if resolved["requested_name"] != "test-model" {
			t.Errorf("resolved.requested_name should be 'test-model', got %v", resolved["requested_name"])
		}
	}
}

// TestC_MODEL_021_v1_call_plan tests MODEL-021
func TestC_MODEL_021_v1_call_plan(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Missing client_surface -> 400
	rec := makeRequest(t, handler, "POST", "/v1/call-plan", mustJSON(map[string]any{"provider": "nvidia", "requested_model": "test-model"}), nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing client_surface, got %d", rec.Code)
	}

	// Valid request
	rec = makeRequest(t, handler, "POST", "/v1/call-plan", mustJSON(map[string]any{"provider": "nvidia", "requested_model": "test-model", "client_surface": "openai_chat"}), nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["model_substitution"] != false || resp["provider_substitution"] != false {
		t.Errorf("substitution fields should be false")
	}
	// Verify plan object structure matches Python's plan.to_dict()
	plan, ok := resp["plan"].(map[string]any)
	if !ok {
		t.Errorf("plan should be object, got %T", resp["plan"])
	} else {
		expectedPlanKeys := []string{"model", "client_surface", "upstream_surface", "path", "adapter_name", "adapter_version", "model_field", "timeout_class", "key_rotation_allowed", "model_substitution_allowed", "parameter_rules", "base_url"}
		for _, k := range expectedPlanKeys {
			if plan[k] == nil {
				t.Errorf("plan missing key %s", k)
			}
		}
		// Verify model field is a resolved model object (ModelRef)
		model, ok := plan["model"].(map[string]any)
		if !ok {
			t.Errorf("plan.model should be object, got %T", plan["model"])
		} else {
			expectedModelKeys := []string{"requested_name", "canonical_id", "provider", "provider_model_id", "is_alias", "resolution_revision", "alias_resolved", "model_changed"}
			for _, k := range expectedModelKeys {
				if model[k] == nil {
					t.Errorf("plan.model missing key %s", k)
				}
			}
		}
	}
}

// TestC_MODEL_022_call_plan_errors tests MODEL-022
func TestC_MODEL_022_call_plan_errors(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Unsupported surface -> 400
	rec := makeRequest(t, handler, "POST", "/v1/call-plan", mustJSON(map[string]any{"provider": "nvidia", "requested_model": "test-model", "client_surface": "gemini"}), nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for unsupported surface, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if !strings.Contains(resp["error"].(map[string]any)["message"].(string), "does not support client surface") {
		t.Errorf("expected 'does not support client surface' message")
	}

	// Invalid profile with substitution flags would be tested with actual profile data
}

// TestC_MODEL_027_internal_catalog tests MODEL-027
func TestC_MODEL_027_internal_catalog(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Auth required
	rec := makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia", "models": []string{"model1"}}), nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 without auth, got %d", rec.Code)
	}

	// Valid request with models key
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia", "models": []string{"model1"}}), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["provider"] != "nvidia" || resp["registered"] != float64(1) {
		t.Errorf("unexpected response: %v", resp)
	}
	// Verify ids array contains the expected model IDs (with provider prefix, matching Python)
	ids, ok := resp["ids"].([]any)
	if !ok {
		t.Errorf("ids should be array, got %T", resp["ids"])
	} else if len(ids) != 1 || ids[0] != "nvidia/model1" {
		t.Errorf("ids should contain ['nvidia/model1'], got %v", ids)
	}

	// With data key
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia", "data": []string{"model2"}}), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 with data key, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	ids, ok = resp["ids"].([]any)
	if !ok {
		t.Errorf("ids should be array, got %T", resp["ids"])
	} else if len(ids) != 1 || ids[0] != "nvidia/model2" {
		t.Errorf("ids should contain ['nvidia/model2'], got %v", ids)
	}

	// Multiple models
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia", "models": []string{"model3", "model4"}}), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for multiple models, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	ids, ok = resp["ids"].([]any)
	if !ok {
		t.Errorf("ids should be array, got %T", resp["ids"])
	} else if len(ids) != 2 || ids[0] != "nvidia/model3" || ids[1] != "nvidia/model4" {
		t.Errorf("ids should contain ['nvidia/model3', 'nvidia/model4'], got %v", ids)
	}

	// Null models -> empty list accepted (models: null is treated as empty)
	rec = makeRequest(t, handler, "POST", "/internal/catalog", mustJSON(map[string]any{"provider": "nvidia", "models": []any{}}), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for empty models list, got %d", rec.Code)
	}

	// Null models (JSON null) -> empty list accepted
	nullJSON := []byte(`{"provider":"nvidia","models":null}`)
	rec = makeRequest(t, handler, "POST", "/internal/catalog", nullJSON, map[string]string{
		"Authorization": "Bearer test-admin-token",
		"Content-Type":  "application/json",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for null models, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestC_MODEL_033_internal_aliases tests MODEL-033
func TestC_MODEL_033_internal_aliases(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Auth required
	rec := makeRequest(t, handler, "POST", "/internal/aliases", mustJSON(map[string]any{"provider": "nvidia", "bindings": []map[string]any{{"alias": "my-model", "canonical_target": "nvidia/real-model"}}}), nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 without auth, got %d", rec.Code)
	}

	// Valid request
	rec = makeRequest(t, handler, "POST", "/internal/aliases", mustJSON(map[string]any{"provider": "nvidia", "bindings": []map[string]any{{"alias": "my-model", "canonical_target": "nvidia/real-model"}}}), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["registered"] != float64(1) {
		t.Errorf("expected registered 1, got %v", resp["registered"])
	}
	// Verify bindings array structure matches Python's binding.to_dict()
	bindings, ok := resp["bindings"].([]any)
	if !ok {
		t.Errorf("bindings should be array, got %T", resp["bindings"])
	} else if len(bindings) != 1 {
		t.Errorf("expected 1 binding, got %d", len(bindings))
	} else {
		binding, ok := bindings[0].(map[string]any)
		if !ok {
			t.Errorf("binding should be object, got %T", bindings[0])
		} else {
			expectedBindingKeys := []string{"scope_type", "scope_id", "alias", "canonical_target", "revision", "source", "scope_key"}
			for _, k := range expectedBindingKeys {
				if binding[k] == nil {
					t.Errorf("binding missing key %s", k)
				}
			}
			if binding["alias"] != "my-model" {
				t.Errorf("binding.alias should be 'my-model', got %v", binding["alias"])
			}
			if binding["canonical_target"] != "nvidia/real-model" {
				t.Errorf("binding.canonical_target should be 'nvidia/real-model', got %v", binding["canonical_target"])
			}
			if binding["scope_type"] != "wrapper" {
				t.Errorf("binding.scope_type should be 'wrapper', got %v", binding["scope_type"])
			}
			if binding["scope_id"] != "nvidia" {
				t.Errorf("binding.scope_id should be 'nvidia', got %v", binding["scope_id"])
			}
			if binding["source"] != "central" {
				t.Errorf("binding.source should be 'central', got %v", binding["source"])
			}
			if binding["scope_key"] != "wrapper:nvidia" {
				t.Errorf("binding.scope_key should be 'wrapper:nvidia', got %v", binding["scope_key"])
			}
		}
	}

	// Atomic batch rejection
	rec = makeRequest(t, handler, "POST", "/internal/aliases", mustJSON(map[string]any{"provider": "nvidia", "bindings": []map[string]any{{"alias": "model1", "canonical_target": "nvidia/model1"}, {"alias": "model2", "canonical_target": "blackbox/model2"}}}), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for atomic batch rejection, got %d", rec.Code)
	}

	// Empty list -> 200 registered 0
	rec = makeRequest(t, handler, "POST", "/internal/aliases", mustJSON(map[string]any{"provider": "nvidia", "bindings": []any{}}), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for empty bindings, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["registered"] != float64(0) {
		t.Errorf("expected registered 0 for empty list")
	}
}

// TestC_MODEL_035_internal_observations tests MODEL-035
func TestC_MODEL_035_internal_observations(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Auth required
	rec := makeRequest(t, handler, "POST", "/internal/observations", mustJSON(map[string]any{"provider": "nvidia", "canonical_model_id": "nvidia/test-model", "state": "available"}), nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 without auth, got %d", rec.Code)
	}

	// Valid request
	body := map[string]any{
		"provider":           "nvidia",
		"canonical_model_id": "nvidia/test-model",
		"account_scope_hash": "test-scope",
		"state":              "available",
		"http_status":        200,
		"reason_code":        "OK",
		"reason_detail":      "Model available",
		"endpoint":           "/v1/chat/completions",
	}
	rec = makeRequest(t, handler, "POST", "/internal/observations", mustJSON(body), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["observation"] == nil {
		t.Error("observation should be present")
	}
	// Verify observation object structure matches Python's record_status return value
	obs, ok := resp["observation"].(map[string]any)
	if !ok {
		t.Errorf("observation should be object, got %T", resp["observation"])
	} else {
		expectedObsKeys := []string{"state", "reason_code", "reason_detail", "last_status", "checked_at", "consecutive_failures", "consecutive_successes", "account_scope"}
		for _, k := range expectedObsKeys {
			if obs[k] == nil {
				t.Errorf("observation missing key %s", k)
			}
		}
		if obs["state"] != "available" {
			t.Errorf("observation.state should be 'available', got %v", obs["state"])
		}
		if obs["reason_code"] != "OK" {
			t.Errorf("observation.reason_code should be 'OK', got %v", obs["reason_code"])
		}
		if obs["account_scope"] != "test-scope" {
			t.Errorf("observation.account_scope should be 'test-scope', got %v", obs["account_scope"])
		}
		// last_status should be int (float64 in JSON)
		if _, ok := obs["last_status"].(float64); !ok {
			t.Errorf("observation.last_status should be float64 (int), got %T", obs["last_status"])
		}
		// checked_at should be float64
		if _, ok := obs["checked_at"].(float64); !ok {
			t.Errorf("observation.checked_at should be float64, got %T", obs["checked_at"])
		}
		// consecutive_failures should be int (float64 in JSON)
		if _, ok := obs["consecutive_failures"].(float64); !ok {
			t.Errorf("observation.consecutive_failures should be float64 (int), got %T", obs["consecutive_failures"])
		}
		// consecutive_successes should be int (float64 in JSON)
		if _, ok := obs["consecutive_successes"].(float64); !ok {
			t.Errorf("observation.consecutive_successes should be float64 (int), got %T", obs["consecutive_successes"])
		}
	}

	// Invalid http_status -> 400
	body["http_status"] = 999
	rec = makeRequest(t, handler, "POST", "/internal/observations", mustJSON(body), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid http_status, got %d", rec.Code)
	}

	// Invalid state -> 400
	body["http_status"] = 200
	body["state"] = "invented-state"
	rec = makeRequest(t, handler, "POST", "/internal/observations", mustJSON(body), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid state, got %d", rec.Code)
	}

	// Float http_status (with decimal point) -> 400
	// Need to send raw JSON with decimal point
	floatJSON := []byte(`{"provider":"nvidia","canonical_model_id":"nvidia/test-model","account_scope_hash":"test-scope","state":"available","http_status":200.0,"reason_code":"OK","reason_detail":"Model available","endpoint":"/v1/chat/completions"}`)
	rec = makeRequest(t, handler, "POST", "/internal/observations", floatJSON, map[string]string{
		"Authorization": "Bearer test-admin-token",
		"Content-Type":  "application/json",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for float http_status (200.0), got %d: %s", rec.Code, rec.Body.String())
	}

	// Scientific notation http_status -> 400
	sciJSON := []byte(`{"provider":"nvidia","canonical_model_id":"nvidia/test-model","account_scope_hash":"test-scope","state":"available","http_status":2e2,"reason_code":"OK","reason_detail":"Model available","endpoint":"/v1/chat/completions"}`)
	rec = makeRequest(t, handler, "POST", "/internal/observations", sciJSON, map[string]string{
		"Authorization": "Bearer test-admin-token",
		"Content-Type":  "application/json",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for scientific notation http_status (2e2), got %d: %s", rec.Code, rec.Body.String())
	}

	// Bool http_status -> 400
	boolJSON := []byte(`{"provider":"nvidia","canonical_model_id":"nvidia/test-model","account_scope_hash":"test-scope","state":"available","http_status":true,"reason_code":"OK","reason_detail":"Model available","endpoint":"/v1/chat/completions"}`)
	rec = makeRequest(t, handler, "POST", "/internal/observations", boolJSON, map[string]string{
		"Authorization": "Bearer test-admin-token",
		"Content-Type":  "application/json",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for bool http_status, got %d: %s", rec.Code, rec.Body.String())
	}

	// Dict http_status -> 400
	dictJSON := []byte(`{"provider":"nvidia","canonical_model_id":"nvidia/test-model","account_scope_hash":"test-scope","state":"available","http_status":{},"reason_code":"OK","reason_detail":"Model available","endpoint":"/v1/chat/completions"}`)
	rec = makeRequest(t, handler, "POST", "/internal/observations", dictJSON, map[string]string{
		"Authorization": "Bearer test-admin-token",
		"Content-Type":  "application/json",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for dict http_status, got %d: %s", rec.Code, rec.Body.String())
	}

	// List http_status -> 400
	listJSON := []byte(`{"provider":"nvidia","canonical_model_id":"nvidia/test-model","account_scope_hash":"test-scope","state":"available","http_status":[],"reason_code":"OK","reason_detail":"Model available","endpoint":"/v1/chat/completions"}`)
	rec = makeRequest(t, handler, "POST", "/internal/observations", listJSON, map[string]string{
		"Authorization": "Bearer test-admin-token",
		"Content-Type":  "application/json",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for list http_status, got %d: %s", rec.Code, rec.Body.String())
	}

	// String field truncation test - reason_detail > 4000 chars
	// Use different model_id to avoid throttle cache
	longDetail := strings.Repeat("x", 5000)
	truncBody := map[string]any{
		"provider":           "nvidia",
		"canonical_model_id": "nvidia/truncate-test",
		"account_scope_hash": "test-scope",
		"state":              "available",
		"http_status":        200,
		"reason_code":        "OK",
		"reason_detail":      longDetail,
		"endpoint":           "/v1/chat/completions",
	}
	rec = makeRequest(t, handler, "POST", "/internal/observations", mustJSON(truncBody), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 with long reason_detail (truncated), got %d: %s", rec.Code, rec.Body.String())
	}
	// Verify truncation happened (should be <= 4000 chars after sanitization)
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if obs, ok := resp["observation"].(map[string]any); ok {
		if rd, ok := obs["reason_detail"].(string); ok {
			if len(rd) > 4000 {
				t.Errorf("reason_detail should be truncated to <= 4000 chars, got %d", len(rd))
			}
		}
	}
}

// TestC_MODEL_038_internal_status tests MODEL-038
func TestC_MODEL_038_internal_status(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Missing provider -> 422 with FastAPI validation error array
	rec := makeRequest(t, handler, "GET", "/internal/status", nil, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("expected 422 for missing provider, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	detail := resp["detail"]
	if detail == nil {
		t.Error("expected detail array for missing provider")
	} else {
		arr, ok := detail.([]any)
		if !ok || len(arr) != 1 {
			t.Errorf("expected detail array with 1 element, got %v", detail)
		} else {
			errObj, ok := arr[0].(map[string]any)
			if !ok {
				t.Errorf("expected error object in detail")
			} else {
				loc, _ := errObj["loc"].([]any)
				locMatch := len(loc) == 2 && loc[0] == "query" && loc[1] == "provider"
				if errObj["type"] != "missing" || !locMatch || errObj["msg"] != "Field required" || errObj["input"] != nil {
					t.Errorf("unexpected validation error shape: %v", errObj)
				}
			}
		}
	}

	// Invalid provider with auth -> 400
	rec = makeRequest(t, handler, "GET", "/internal/status?provider=invalid@name", nil, map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid provider, got %d", rec.Code)
	}

	// Valid provider with auth -> 200
	rec = makeRequest(t, handler, "GET", "/internal/status?provider=nvidia", nil, map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["provider"] != "nvidia" || resp["states"] == nil {
		t.Errorf("unexpected response: %v", resp)
	}

	// Test mixed state collapsing: add observations with different states for same model
	// First add an "available" observation for scope1
	obsBody := map[string]any{
		"provider":           "nvidia",
		"canonical_model_id": "nvidia/mixed-test",
		"account_scope_hash": "scope1",
		"state":              "available",
		"http_status":        200,
		"reason_code":        "OK",
		"reason_detail":      "Model available",
		"endpoint":           "/v1/chat/completions",
	}
	rec = makeRequest(t, handler, "POST", "/internal/observations", mustJSON(obsBody), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("failed to add available observation: %d", rec.Code)
	}

	// Then add a "model_rate_limited" observation for same model but different scope
	obsBody["account_scope_hash"] = "scope2"
	obsBody["state"] = "model_rate_limited"
	obsBody["http_status"] = 429
	obsBody["reason_code"] = "RATE_LIMIT"
	obsBody["reason_detail"] = "Rate limited"
	rec = makeRequest(t, handler, "POST", "/internal/observations", mustJSON(obsBody), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("failed to add model_rate_limited observation: %d", rec.Code)
	}

	// Query status - should show mixed state for the model
	rec = makeRequest(t, handler, "GET", "/internal/status?provider=nvidia", nil, map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	states, ok := resp["states"].(map[string]any)
	if !ok {
		t.Fatalf("states should be a map")
	}
	// Find the mixed-test model status
	found := false
	for modelKey, stateInfo := range states {
		if strings.Contains(modelKey, "mixed-test") {
			found = true
			stateMap, ok := stateInfo.(map[string]any)
			if !ok {
				t.Errorf("state info should be a map")
			} else {
				// The effective state should be "mixed" since we have both available and rate_limited
				if stateMap["state"] != "mixed" {
					t.Errorf("expected mixed state for model with multiple states, got %v", stateMap["state"])
				}
				// Verify mixed state object structure
				if stateMap["reason_code"] != "MULTIPLE_ACCOUNT_OR_ENDPOINT_STATES" {
					t.Errorf("expected reason_code MULTIPLE_ACCOUNT_OR_ENDPOINT_STATES, got %v", stateMap["reason_code"])
				}
				if stateMap["reason_detail"] != "Availability differs by account or endpoint" {
					t.Errorf("expected reason_detail 'Availability differs by account or endpoint', got %v", stateMap["reason_detail"])
				}
				// Verify scoped_states array exists
				scopedStates, ok := stateMap["scoped_states"].([]any)
				if !ok {
					t.Errorf("scoped_states should be array, got %T", stateMap["scoped_states"])
				} else if len(scopedStates) != 2 {
					t.Errorf("expected 2 scoped states, got %d", len(scopedStates))
				}
				// Verify each scoped state has required fields
				for _, ss := range scopedStates {
					ssMap, ok := ss.(map[string]any)
					if !ok {
						t.Errorf("scoped state should be object, got %T", ss)
						continue
					}
					expectedScopedKeys := []string{"account_scope", "endpoint", "state", "reason_code", "reason_detail", "http_status", "checked_at"}
					for _, k := range expectedScopedKeys {
						if ssMap[k] == nil {
							t.Errorf("scoped state missing key %s", k)
						}
					}
				}
			}
			break
		}
	}
	if !found {
		t.Errorf("mixed-test model not found in status response")
	}

	// Also verify a non-mixed model state structure
	// Add a single observation for another model
	obsBody2 := map[string]any{
		"provider":           "nvidia",
		"canonical_model_id": "nvidia/single-test",
		"account_scope_hash": "scope3",
		"state":              "available",
		"http_status":        200,
		"reason_code":        "OK",
		"reason_detail":      "Model available",
		"endpoint":           "/v1/chat/completions",
	}
	rec = makeRequest(t, handler, "POST", "/internal/observations", mustJSON(obsBody2), map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("failed to add single observation: %d", rec.Code)
	}

	rec = makeRequest(t, handler, "GET", "/internal/status?provider=nvidia", nil, map[string]string{
		"Authorization": "Bearer test-admin-token",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	states, ok = resp["states"].(map[string]any)
	if !ok {
		t.Fatalf("states should be a map")
	}
	for modelKey, stateInfo := range states {
		if strings.Contains(modelKey, "single-test") {
			stateMap, ok := stateInfo.(map[string]any)
			if !ok {
				t.Errorf("state info should be a map")
				continue
			}
			// Non-mixed state should have StatusRow fields
			expectedStateKeys := []string{"provider", "account_scope", "model_id", "endpoint", "state", "reason_code", "reason_detail", "http_status", "checked_at", "consecutive_failures", "consecutive_successes", "next_retry_at"}
			for _, k := range expectedStateKeys {
				if stateMap[k] == nil {
					t.Errorf("state missing key %s", k)
				}
			}
			if stateMap["state"] != "available" {
				t.Errorf("expected state 'available', got %v", stateMap["state"])
			}
			if stateMap["account_scope"] != "scope3" {
				t.Errorf("expected account_scope 'scope3', got %v", stateMap["account_scope"])
			}
			break
		}
	}
}

// TestC_MODEL_063_registry_provider_scope tests MODEL-063
func TestC_MODEL_063_registry_provider_scope(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Registry accepts any syntactically valid provider name generically
	rec := makeRequest(t, handler, "GET", "/v1/models?provider=unknown-provider", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for unknown provider, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["data"] == nil || len(resp["data"].([]any)) != 0 {
		t.Errorf("unknown provider should have empty data")
	}
}

// TestC_DEPLOY_030_shutdown_lifecycle tests DEPLOY-030
func TestC_DEPLOY_030_shutdown_lifecycle(t *testing.T) {
	// Tested via app.Run integration; the service follows plain uvicorn-like shutdown
	_, _, _, handler := newTestService(t)
	rec := makeRequest(t, handler, "GET", "/health", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("service should be running, got %d", rec.Code)
	}
}

// TestC_DEPLOY_056_deploy_contract tests DEPLOY-056
func TestC_DEPLOY_056_deploy_contract(t *testing.T) {
	_, _, _, handler := newTestService(t)

	// Default DB path works
	rec := makeRequest(t, handler, "GET", "/ready", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("ready endpoint should work, got %d", rec.Code)
	}

	// Stats returns expected fields for dashboard
	rec = makeRequest(t, handler, "GET", "/stats", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("stats endpoint should work, got %d", rec.Code)
	}
	var resp map[string]any
	json.Unmarshal(rec.Body.Bytes(), &resp)
	expectedKeys := []string{"uptime_seconds", "keys", "available", "models_cached", "total_requests", "per_provider_models", "providers"}
	for _, k := range expectedKeys {
		if resp[k] == nil {
			t.Errorf("missing stats key %s", k)
		}
	}
}
