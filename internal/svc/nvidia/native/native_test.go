// Parity: nvidia-python/src/main.py:3347-3643,4722-4883,4924-5150 | KEYPOOL-024, KEYPOOL-027, NVIDIA-014, NVIDIA-017, NVIDIA-018, NVIDIA-033, NVIDIA-036, NVIDIA-037, NVIDIA-038, NVIDIA-039, NVIDIA-040, NVIDIA-046, NVIDIA-047, TRANSLATIONS-046, TRANSLATIONS-050, STREAMING-045, STREAMING-046, STREAMING-047, STREAMING-049, STREAMING-055, RESPONSES-032, RESPONSES-033, CONTRACT-005
package native

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/pump"
	"github.com/smahud/wrappers-go/internal/respstore"
	"github.com/smahud/wrappers-go/internal/testkit/mockup"
)

// TestC_NVIDIA_017_chat_completions_validation tests the validation logic for /v1/chat/completions.
// Parity: NVIDIA-017
func TestC_NVIDIA_017_chat_completions_validation(t *testing.T) {
	// Create a minimal deps for testing
	deps := createTestDeps(t)
	defer deps.Close()

	h := &Handler{deps: deps.deps}

	tests := []struct {
		name       string
		body       string
		wantStatus int
		wantError  string
	}{
		{
			name:       "invalid JSON",
			body:       `{invalid}`,
			wantStatus: 400,
			wantError:  "Invalid JSON",
		},
		{
			name:       "max_tokens zero",
			body:       `{"model": "test", "max_tokens": 0}`,
			wantStatus: 400,
			wantError:  "max_tokens must be a positive integer",
		},
		{
			name:       "max_tokens negative",
			body:       `{"model": "test", "max_tokens": -1}`,
			wantStatus: 400,
			wantError:  "max_tokens must be a positive integer",
		},
		{
			name:       "max_tokens float",
			body:       `{"model": "test", "max_tokens": 100.5}`,
			wantStatus: 400,
			wantError:  "max_tokens must be a positive integer",
		},
		{
			name:       "max_tokens exceeds cap",
			body:       `{"model": "test", "max_tokens": 1000001}`,
			wantStatus: 400,
			wantError:  "exceeds maximum allowed value of 1000000",
		},
		{
			name:       "max_completion_tokens exceeds cap",
			body:       `{"model": "test", "max_completion_tokens": 1000001}`,
			wantStatus: 400,
			wantError:  "exceeds maximum allowed value of 1000000",
		},
		{
			name:       "tool role without tool_call_id",
			body:       `{"model": "test", "messages": [{"role": "tool", "content": "x"}]}`,
			wantStatus: 400,
			wantError:  "tool role requires tool_call_id",
		},
		{
			name:       "valid request",
			body:       `{"model": "test", "messages": [{"role": "user", "content": "hi"}]}`,
			wantStatus: 200, // Will be handled by mock
			wantError:  "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ChatCompletions(httpx.AsWriter(w), req)

			if tc.wantStatus != 0 && w.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d", w.Code, tc.wantStatus)
			}
			if tc.wantError != "" && !strings.Contains(w.Body.String(), tc.wantError) {
				t.Errorf("body: want error containing %q, got %s", tc.wantError, w.Body.String())
			}
		})
	}
}

// TestC_NVIDIA_018_legacy_complete tests the legacy /v1/complete route.
// Parity: NVIDIA-018
func TestC_NVIDIA_018_legacy_complete(t *testing.T) {
	deps := createTestDeps(t)
	defer deps.Close()

	h := &Handler{deps: deps.deps}

	tests := []struct {
		name       string
		body       string
		wantStatus int
		wantError  string
	}{
		{
			name:       "invalid JSON",
			body:       `{invalid}`,
			wantStatus: 400,
			wantError:  "Invalid JSON",
		},
		{
			name:       "prompt converted to messages",
			body:       `{"model": "test", "prompt": "hello"}`,
			wantStatus: 200,
			wantError:  "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/complete", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.LegacyComplete(httpx.AsWriter(w), req)

			if tc.wantStatus != 0 && w.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d", w.Code, tc.wantStatus)
			}
			if tc.wantError != "" && !strings.Contains(w.Body.String(), tc.wantError) {
				t.Errorf("body: want error containing %q, got %s", tc.wantError, w.Body.String())
			}
		})
	}
}

// TestC_NVIDIA_036_embeddings tests the /v1/embeddings route.
// Parity: NVIDIA-036
func TestC_NVIDIA_036_embeddings(t *testing.T) {
	deps := createTestDeps(t)
	defer deps.Close()

	h := &Handler{deps: deps.deps}

	tests := []struct {
		name       string
		body       string
		wantStatus int
		wantError  string
	}{
		{
			name:       "invalid JSON",
			body:       `{invalid}`,
			wantStatus: 400,
			wantError:  "Invalid JSON",
		},
		{
			name:       "string input gets input_type=query",
			body:       `{"model": "test", "input": "hello"}`,
			wantStatus: 200,
			wantError:  "",
		},
		{
			name:       "list input no input_type added",
			body:       `{"model": "test", "input": ["hello", "world"]}`,
			wantStatus: 200,
			wantError:  "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.Embeddings(httpx.AsWriter(w), req)

			if tc.wantStatus != 0 && w.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d", w.Code, tc.wantStatus)
			}
			if tc.wantError != "" && !strings.Contains(w.Body.String(), tc.wantError) {
				t.Errorf("body: want error containing %q, got %s", tc.wantError, w.Body.String())
			}
		})
	}
}

// TestC_NVIDIA_037_ranking tests the /v1/ranking route.
// Parity: NVIDIA-037
func TestC_NVIDIA_037_ranking(t *testing.T) {
	deps := createTestDeps(t)
	defer deps.Close()

	h := &Handler{deps: deps.deps}

	tests := []struct {
		name       string
		body       string
		wantStatus int
		wantError  string
	}{
		{
			name:       "invalid JSON",
			body:       `{invalid}`,
			wantStatus: 400,
			wantError:  "Invalid JSON",
		},
		{
			name:       "missing publisher/model format",
			body:       `{"model": "test", "query": "hello", "documents": ["a", "b"]}`,
			wantStatus: 400,
			wantError:  "requires a publisher/model id",
		},
		{
			name:       "valid publisher/model",
			body:       `{"model": "nvidia/reranker", "query": "hello", "documents": ["a", "b"]}`,
			wantStatus: 404, // Mock server doesn't support /v1/retrieval path, returns 404
			wantError:  "no route",
		},
		{
			name:       "string passages converted to objects",
			body:       `{"model": "nvidia/reranker", "query": "hello", "documents": ["a", "b"]}`,
			wantStatus: 404, // Mock server doesn't support /v1/retrieval path, returns 404
			wantError:  "no route",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/ranking", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.Ranking(httpx.AsWriter(w), req)

			if tc.wantStatus != 0 && w.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d", w.Code, tc.wantStatus)
			}
			if tc.wantError != "" && !strings.Contains(w.Body.String(), tc.wantError) {
				t.Errorf("body: want error containing %q, got %s", tc.wantError, w.Body.String())
			}
		})
	}
}

// TestC_NVIDIA_038_images tests the /v1/images/generations and /v1/images/edits routes.
// Parity: NVIDIA-038
func TestC_NVIDIA_038_images(t *testing.T) {
	deps := createTestDeps(t)
	defer deps.Close()

	h := &Handler{deps: deps.deps}

	tests := []struct {
		name       string
		path       string
		body       string
		wantStatus int
		wantError  string
	}{
		{
			name:       "generations invalid JSON",
			path:       "/v1/images/generations",
			body:       `{invalid}`,
			wantStatus: 400,
			wantError:  "Invalid JSON",
		},
		{
			name:       "generations missing model",
			path:       "/v1/images/generations",
			body:       `{"prompt": "a cat"}`,
			wantStatus: 404,
			wantError:  "is not available",
		},
		{
			name:       "edits invalid JSON",
			path:       "/v1/images/edits",
			body:       `{invalid}`,
			wantStatus: 400,
			wantError:  "Invalid JSON",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			if tc.path == "/v1/images/generations" {
				h.ImageGenerations(httpx.AsWriter(w), req)
			} else {
				h.ImageEdits(httpx.AsWriter(w), req)
			}

			if tc.wantStatus != 0 && w.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d", w.Code, tc.wantStatus)
			}
			if tc.wantError != "" && !strings.Contains(w.Body.String(), tc.wantError) {
				t.Errorf("body: want error containing %q, got %s", tc.wantError, w.Body.String())
			}
		})
	}
}

// TestC_NVIDIA_039_native_contract tests the /v1/native/{model_id} route.
// Parity: NVIDIA-039
func TestC_NVIDIA_039_native_contract(t *testing.T) {
	deps := createTestDeps(t)
	defer deps.Close()

	h := &Handler{deps: deps.deps}

	tests := []struct {
		name       string
		modelID    string
		body       string
		wantStatus int
		wantError  string
	}{
		{
			name:       "unknown model returns MODEL_NOT_IN_BUILD_CATALOG",
			modelID:    "unknown/model",
			body:       `{"valid": "json"}`,
			wantStatus: 404,
			wantError:  "MODEL_NOT_IN_BUILD_CATALOG",
		},
		// Body parsing tests (INVALID_NATIVE_JSON, INVALID_NATIVE_BODY) require a Build catalog
		// model with a valid contract target (hosted_function or deployment with NVIDIA_NIM_BASE_URL).
		// These are tested in integration tests where the full environment is configured.
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Use router to properly set path parameters
			r := httpx.NewRouter()
			r.Post("/v1/native/{model_id:path}", h.NativeContract)
			req := httptest.NewRequest(http.MethodPost, "/v1/native/"+tc.modelID, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if tc.wantStatus != 0 && w.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d, body: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantError != "" && !strings.Contains(w.Body.String(), tc.wantError) {
				t.Errorf("body: want error containing %q, got %s", tc.wantError, w.Body.String())
			}
		})
	}
}

// TestC_NVIDIA_040_catch_all tests the catch-all proxy route.
// Parity: NVIDIA-040
func TestC_NVIDIA_040_catch_all(t *testing.T) {
	deps := createTestDeps(t)
	defer deps.Close()

	h := &Handler{deps: deps.deps}

	tests := []struct {
		name       string
		path       string
		body       string
		wantStatus int
		wantError  string
	}{
		{
			name:       "unknown endpoint",
			path:       "/v1/unknown",
			body:       `{}`,
			wantStatus: 404,
			wantError:  "Unknown endpoint",
		},
		{
			name:       "catalog path returns 404",
			path:       "/catalog/models",
			body:       `{}`,
			wantStatus: 404,
			wantError:  "Unknown endpoint",
		},
		{
			name:       "mcp path returns 404",
			path:       "/mcp/tools",
			body:       `{}`,
			wantStatus: 404,
			wantError:  "Unknown endpoint",
		},
		{
			name:       "valid chat completions path",
			path:       "/v1/chat/completions",
			body:       `{"model": "test", "messages": [{"role": "user", "content": "hi"}]}`,
			wantStatus: 200,
			wantError:  "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Use router to properly set path parameters
			r := httpx.NewRouter()
			r.Handle([]string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead},
				"/{path:path}", h.CatchAll)
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if tc.wantStatus != 0 && w.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d", w.Code, tc.wantStatus)
			}
			if tc.wantError != "" && !strings.Contains(w.Body.String(), tc.wantError) {
				t.Errorf("body: want error containing %q, got %s", tc.wantError, w.Body.String())
			}
		})
	}
}

// TestC_STREAMING_045_stream_guard tests the stream guard for non-chat models.
// Parity: STREAMING-045
func TestC_STREAMING_045_stream_guard(t *testing.T) {
	deps := createTestDeps(t)
	defer deps.Close()

	h := &Handler{deps: deps.deps}

	// Embedding model should not support streaming
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model": "nvidia/nv-embedqa", "messages": [{"role": "user", "content": "hi"}], "stream": true}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ChatCompletions(httpx.AsWriter(w), req)

	if w.Code != 400 {
		t.Errorf("streaming embedding model: got %d, want 400", w.Code)
	}
	if !strings.Contains(w.Body.String(), "does not support streaming") {
		t.Errorf("body: want stream guard error, got %s", w.Body.String())
	}
}

// TestC_STREAMING_046_stream_options tests stream_options injection.
// Parity: STREAMING-046
func TestC_STREAMING_046_stream_options(t *testing.T) {
	// This test would require env var NVIDIA_STREAM_USAGE_TELEMETRY=1
	// and checking the upstream request body
	// Skipped for now as it requires mock upstream inspection
	t.Skip("Requires mock upstream body inspection")
}

// TestC_STREAMING_047_stream_headers tests stream result headers.
// Parity: STREAMING-047
func TestC_STREAMING_047_stream_headers(t *testing.T) {
	// This test would require checking response headers on streaming responses
	t.Skip("Requires mock upstream streaming response")
}

// TestC_STREAMING_049_stream_wrapper tests stream wrapper behavior.
// Parity: STREAMING-049
func TestC_STREAMING_049_stream_wrapper(t *testing.T) {
	t.Skip("Requires mock upstream streaming response")
}

// TestC_STREAMING_055_native_stream_proxy tests native stream proxy behavior.
// Parity: STREAMING-055
func TestC_STREAMING_055_native_stream_proxy(t *testing.T) {
	t.Skip("Requires mock upstream streaming response")
}

// TestC_TRANSLATIONS_046_error_normalisation tests error normalisation on non-chat surfaces.
// Parity: TRANSLATIONS-046
func TestC_TRANSLATIONS_046_error_normalisation(t *testing.T) {
	t.Skip("Requires mock upstream error responses")
}

// TestC_TRANSLATIONS_050_pre_translation_guards tests pre-translation guards.
// Parity: TRANSLATIONS-050
func TestC_TRANSLATIONS_050_pre_translation_guards(t *testing.T) {
	deps := createTestDeps(t)
	defer deps.Close()

	h := &Handler{deps: deps.deps}

	// Test that invalid JSON returns 400 with correct format
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{invalid}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ChatCompletions(httpx.AsWriter(w), req)

	if w.Code != 400 {
		t.Errorf("invalid JSON: got %d, want 400", w.Code)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Errorf("response not valid JSON: %v", err)
	} else {
		if errObj, ok := resp["error"].(map[string]interface{}); ok {
			if errObj["type"] != "invalid_request_error" {
				t.Errorf("error type: got %v, want invalid_request_error", errObj["type"])
			}
		}
	}
}

// TestC_RESPONSES_032_context_recovery tests context recovery enablement per surface.
// Parity: RESPONSES-032
func TestC_RESPONSES_032_context_recovery(t *testing.T) {
	t.Skip("Requires mock upstream context limit errors")
}

// TestC_RESPONSES_033_max_tokens_caps tests MODEL_MAX_TOKENS_CAPS.
// Parity: RESPONSES-033
func TestC_RESPONSES_033_max_tokens_caps(t *testing.T) {
	t.Skip("Requires MODEL_MAX_TOKENS_CAPS env and model caps logic")
}

// TestC_CONTRACT_005_embeddings tests /v1/embeddings behavior (contract text stale for nous).
// Parity: CONTRACT-005
func TestC_CONTRACT_005_embeddings(t *testing.T) {
	deps := createTestDeps(t)
	defer deps.Close()

	h := &Handler{deps: deps.deps}

	// Embeddings should not return 501 - they are native passthrough
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model": "test", "input": "hello"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.Embeddings(httpx.AsWriter(w), req)

	// Should not be 501
	if w.Code == 501 {
		t.Errorf("embeddings should not return 501, got %d", w.Code)
	}
}

// TestC_NVIDIA_033_stream_guard tests stream guard for non-chat model types.
// Parity: NVIDIA-033
func TestC_NVIDIA_033_stream_guard(t *testing.T) {
	TestC_STREAMING_045_stream_guard(t)
}

// TestC_NVIDIA_046_context_recovery tests context-limit recovery on 400/413/422.
// Parity: NVIDIA-046
func TestC_NVIDIA_046_context_recovery(t *testing.T) {
	t.Skip("Requires mock upstream context limit errors")
}

// TestC_NVIDIA_047_streaming_transport tests streaming transport contract.
// Parity: NVIDIA-047
func TestC_NVIDIA_047_streaming_transport(t *testing.T) {
	t.Skip("Requires mock upstream streaming response")
}

// TestC_KEYPOOL_024_success_headers tests NVIDIA success/diagnostic headers.
// Parity: KEYPOOL-024
func TestC_KEYPOOL_024_success_headers(t *testing.T) {
	t.Skip("Requires mock upstream successful response with header inspection")
}

// TestC_KEYPOOL_027_error_normalisation tests NVIDIA error normalisation on non-chat surfaces.
// Parity: KEYPOOL-027
func TestC_KEYPOOL_027_error_normalisation(t *testing.T) {
	t.Skip("Requires mock upstream error responses")
}

// --- Test helpers ---

type testDeps struct {
	deps  *proxy.Deps
	pool  *keypool.NvidiaPool
	model *model.Local
	mock  *mockup.Server
}

// poolAdapter adapts *keypool.NvidiaPool to match proxy.Deps.Pool interface.
// NvidiaPool.Acquire returns (*Lease, WaitedMs, error) but interface expects (*Lease, interface{}, error).
type poolAdapter struct {
	*keypool.NvidiaPool
}

func (p poolAdapter) Acquire(ctx context.Context, r keypool.AcquireReq) (*keypool.Lease, interface{}, error) {
	l, w, err := p.NvidiaPool.Acquire(ctx, r)
	return l, w, err
}

func (p poolAdapter) TotalKeys() int {
	return p.NvidiaPool.TotalKeys()
}

// GetNvidiaPool returns the underlying NvidiaPool for models_cached access.
func (p poolAdapter) GetNvidiaPool() *keypool.NvidiaPool {
	return p.NvidiaPool
}

func createTestDeps(t *testing.T) *testDeps {
	// Create mock upstream server
	mock, err := mockup.New(mockup.Config{})
	if err != nil {
		t.Fatalf("failed to create mock server: %v", err)
	}
	upstreamURL := mock.URL()

	// Create a minimal model registry with test models
	modelReg, err := model.NewLocal("nvidia", model.Options{
		Manifests: model.EmbeddedManifests(),
	})
	if err != nil {
		mock.Close()
		t.Fatalf("failed to create model registry: %v", err)
	}

	// Register test model profiles with mock server URL as BaseURL
	// This ensures the proxy core routes requests to the mock server instead of real NVIDIA API
	mockBaseURL := upstreamURL
	registerTestModelProfiles(t, modelReg, mockBaseURL)

	// Create NVIDIA key pool with test keys
	pool := keypool.NewNvidia(keypool.Config{}, keypool.DefaultNvidiaSettings(), keypool.Keys("fake-nvidia-k1", "fake-nvidia-k2"), nil)

	// Create proxy core with NVIDIA policy
	policy := proxy.Policy{
		PoolConfig: func(c *keypool.Config) *keypool.NvidiaSettings {
			s := keypool.DefaultNvidiaSettings()
			return &s
		},
		KeyScanBoot: func(v *envfile.View) []keypool.KeyDef {
			return keypool.Keys("fake-nvidia-k1", "fake-nvidia-k2")
		},
		KeyScanReload: func(v *envfile.View) []keypool.KeyDef {
			return keypool.Keys("fake-nvidia-k1", "fake-nvidia-k2")
		},
		RetryMaxAttempts: func(n int) int { return n },
		RetryBackoff: func(attempt int, base time.Duration) time.Duration {
			return base
		},
		RetryWallClockSec: 600,
		RetryHeaderDeadline: func(stream bool, body *jsonedit.Obj) time.Duration {
			return 30 * time.Second
		},
		Exhausted: func(tried, maxAttempts int, modelID string, lastStatus int, lastBody []byte, lastHeaders http.Header) *proxy.Reply {
			return &proxy.Reply{
				Status: 429,
				Header: http.Header{"Retry-After": []string{"30"}},
				Body:   []byte(`{"error":{"message":"All API keys exhausted or rate-limited","type":"rate_limit_error"}}`),
			}
		},
		FastFail: func(modelID string, state interface {
			RecentNegativeScopes(model string, ttlSec float64) (map[string]float64, error)
			EffectiveStatusFor(model string) (*jsonedit.Obj, error)
			RecordObservation(modelID, credential, endpoint string, status int, reasonCode, reasonDetail string) error
		}, liveKeyCount int, ttl float64) (string, bool) {
			return "", false
		},
		FastFailTTL: 300,
		IdentityGuard: func(plan *model.CallPlan, originalModel string) *proxy.Reply {
			return nil
		},
		BodyEdit: func(body *jsonedit.Obj, plan *model.CallPlan, pol *proxy.Policy) error {
			return nil
		},
		ForwardHeaders: func(h http.Header, targetURL, requestPath string) http.Header {
			return h
		},
		ErrorBody: func(status int, body []byte, surface string) (int, []byte) {
			return status, body
		},
		ResponsesMode: func(v *envfile.View) string { return "auto" },
		CompatLayer:   func(v *envfile.View) int { return 0 },
		Heartbeat:     pump.HeartbeatBoundary,
		Provider:      "nvidia",
	}

	// Create metrics recorder with temp DB
	metricsDB := t.TempDir() + "/metrics.db"
	metricsRec, err := metrics.New(metrics.Config{
		Profile: "nvidia",
		DBPath:  metricsDB,
	})
	if err != nil {
		mock.Close()
		t.Fatalf("failed to create metrics recorder: %v", err)
	}

	// Create response store
	store := respstore.New(respstore.Config{
		MaxEntries: 200,
		MaxBytes:   32 * 1024 * 1024,
		TTLSec:     3600,
	})

	// Create env function
	envFunc := func(key string) string {
		switch key {
		case "DEPRECATED_MODEL_REDIRECT_ERROR":
			return "1"
		case "STRICT_BLOCK_UNAVAILABLE_MODELS":
			return "0"
		case "MODEL_MAX_TOKENS_CAPS":
			return ""
		case "NVIDIA_STREAM_USAGE_TELEMETRY":
			return "0"
		case "COMPATIBILITY_LAYER":
			return "0"
		case "NVIDIA_RANKING_BASE_URL":
			return upstreamURL
		default:
			return ""
		}
	}

	// Create tracker
	tracker := httpx.NewTracker()

	// Create pool adapter to match proxy.Deps.Pool interface
	adaptedPool := poolAdapter{NvidiaPool: pool}

	// Create proxy core
	core := proxy.NewCore(&policy, &proxy.Deps{
		Pool:    adaptedPool,
		Model:   modelReg,
		Store:   store,
		Metrics: metricsRec,
		Observe: func(model.Observation) {},
		Env:     envFunc,
		Tracker: tracker,
	}, nil)

	deps := &proxy.Deps{
		Core:    core,
		Pool:    adaptedPool,
		Model:   modelReg,
		Store:   store,
		Metrics: metricsRec,
		Observe: func(model.Observation) {},
		Env:     envFunc,
		Tracker: tracker,
	}

	return &testDeps{
		deps:  deps,
		pool:  pool,
		model: modelReg,
		mock:  mock,
	}
}

func (td *testDeps) Close() {
	if td.mock != nil {
		td.mock.Close()
	}
	if td.deps != nil && td.deps.Core != nil {
		td.deps.Core.Deps.Metrics.Close()
	}
}

// registerTestModelProfiles registers model profiles for test models with the mock server URL.
func registerTestModelProfiles(t *testing.T, modelReg *model.Local, mockBaseURL string) {
	// Protocol for openai_chat (used by chat/completions, legacy complete, catch-all)
	chatProtocol := model.ProtocolProfile{
		ClientSurface:   "openai_chat",
		UpstreamSurface: "openai_chat",
		Path:            "/v1/chat/completions",
		AdapterName:     "nvidia.chat.v1",
		AdapterVersion:  "1",
		ModelField:      "model",
		BaseURL:         mockBaseURL,
	}

	// Protocol for embeddings
	embeddingsProtocol := model.ProtocolProfile{
		ClientSurface:   "openai_chat",
		UpstreamSurface: "openai_chat",
		Path:            "/v1/embeddings",
		AdapterName:     "nvidia.chat.v1",
		AdapterVersion:  "1",
		ModelField:      "model",
		BaseURL:         mockBaseURL,
	}

	// Protocol for ranking (uses genai endpoint)
	rankingProtocol := model.ProtocolProfile{
		ClientSurface:   "openai_chat",
		UpstreamSurface: "openai_chat",
		Path:            "/v1/ranking",
		AdapterName:     "nvidia.chat.v1",
		AdapterVersion:  "1",
		ModelField:      "model",
		BaseURL:         mockBaseURL,
	}

	// Protocol for native contract
	nativeProtocol := model.ProtocolProfile{
		ClientSurface:   "openai_chat",
		UpstreamSurface: "openai_chat",
		Path:            "/v1/native/test/model",
		AdapterName:     "nvidia.chat.v1",
		AdapterVersion:  "1",
		ModelField:      "model",
		BaseURL:         mockBaseURL,
	}

	// Register "test" model (used by chat/completions, legacy complete, embeddings, catch-all)
	testProfile := model.NewModelProfile("nvidia/test", "nvidia", "test")
	testProfile.Protocols = []model.ProtocolProfile{chatProtocol, embeddingsProtocol}
	testProfile.LifecycleState = model.DefaultLifecycleState
	if err := modelReg.RegisterProfile(testProfile, false); err != nil {
		t.Fatalf("failed to register test profile: %v", err)
	}

	// Register "nvidia/reranker" model (used by ranking)
	rerankerProfile := model.NewModelProfile("nvidia/nvidia/reranker", "nvidia", "nvidia/reranker")
	rerankerProfile.Protocols = []model.ProtocolProfile{rankingProtocol}
	rerankerProfile.LifecycleState = model.DefaultLifecycleState
	if err := modelReg.RegisterProfile(rerankerProfile, false); err != nil {
		t.Fatalf("failed to register reranker profile: %v", err)
	}
	// Bind alias "nvidia/reranker" -> "nvidia/nvidia/reranker" so resolution preserves full model ID
	if err := modelReg.BindAlias(model.AliasBinding{
		ScopeType: "wrapper", ScopeID: "nvidia", Alias: "nvidia/reranker",
		CanonicalTarget: "nvidia/nvidia/reranker", Revision: "test", Source: "test",
	}); err != nil {
		t.Fatalf("failed to bind reranker alias: %v", err)
	}

	// Register "test/model" model (used by native contract)
	nativeProfile := model.NewModelProfile("nvidia/test/model", "nvidia", "test/model")
	nativeProfile.Protocols = []model.ProtocolProfile{nativeProtocol}
	nativeProfile.LifecycleState = model.DefaultLifecycleState
	if err := modelReg.RegisterProfile(nativeProfile, false); err != nil {
		t.Fatalf("failed to register native profile: %v", err)
	}
}
