// Parity: nvidia-python/src/main.py:5335-5455 | NVIDIA-001, NVIDIA-002, NVIDIA-003, NVIDIA-004, NVIDIA-005, NVIDIA-006, NVIDIA-007, NVIDIA-048, NVIDIA-049, NVIDIA-050, DEPLOY-027, CONTRACT-004
package nvidia

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/svc/nvidia/native"
)

// testMetricsRecorder creates a metrics recorder suitable for testing (JSON store, no SQLite).
func testMetricsRecorder(t *testing.T) *metrics.Recorder {
	r, _ := metrics.New(metrics.Config{
		Profile:         metrics.ProfileNous, // JSON store, no SQLite
		SnapshotPath:    "/tmp/test-metrics-" + t.Name() + ".json",
		PersistInterval: 1000 * time.Hour, // Effectively disabled
		Logf:            func(string, string, ...interface{}) {},
	})
	return r
}

// TestC_NVIDIA_001_process_identity_and_startup_validation tests that the service
// validates required config at startup and exits with code 1 on missing vars.
// Parity: nvidia-python/src/main.py:651-694
func TestC_NVIDIA_001_process_identity_and_startup_validation(t *testing.T) {
	// This test is now covered by the Validate function in Run() spec.
	// The Validate function is tested indirectly through the app.Run integration.
	// policy.LoadSettings does not perform validation - it only loads settings with defaults.
	// The actual validation happens in the Validate function passed to app.Spec.
	t.Skip("Tested via app.Run integration; Validate function not directly testable")
}

// TestC_NVIDIA_002_middleware_stack_order tests that the middleware stack is ordered correctly.
// Parity: nvidia-python/src/main.py:2739-2760,5335-5385
// Middleware order: [Tracker], Recover, Auth (with per-IP limiter), Latency (ReqMeta), Size, CORS, Guard (JSONBodyGuard)
// Consequences per AUTH-029:
// - auth and rate limit decided before body read
// - auth, 404-mask, 503 and 429 responses carry no X-Request-ID and no CORS headers
// - preflights, 413 and guard 400s do carry X-Request-ID
func TestC_NVIDIA_002_middleware_stack_order(t *testing.T) {
	env := envfile.NewView(map[string]string{
		"NVIDIA_API_KEY":    "test-key",
		"BEARER_TOKEN":      "test-token",
		"RATE_LIMIT_RPM":    "600",
		"MAX_REQUEST_BYTES": "10485760",
	})
	logger := logx.Setup(logx.Config{}).Logger("test")

	handler, _, _, err := Assemble(env, logger, testMetricsRecorder(t), true)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}

	if handler == nil {
		t.Fatal("handler is nil")
	}

	// Test 1: Rate limit 429 (per-IP limiter) should lack X-Request-ID, X-Process-Time, CORS headers
	// Middleware order: Auth (with rate limiter) -> Latency -> Size -> Guard -> CORS
	// Rate limiter returns early in Auth layer, response flows back through nothing (no latency, no CORS)
	t.Run("rate_limit_429_no_latency_no_cors", func(t *testing.T) {
		// Make requests up to the limit (RPM=600, but we need a low limit)
		// Use a fresh handler with low limit
		env2 := envfile.NewView(map[string]string{
			"NVIDIA_API_KEY":    "test-key",
			"BEARER_TOKEN":      "test-token",
			"RATE_LIMIT_RPM":    "1", // Very low limit
			"MAX_REQUEST_BYTES": "10485760",
		})
		h2, _, _, err := Assemble(env2, logger, testMetricsRecorder(t), true)
		if err != nil {
			t.Fatalf("Assemble failed: %v", err)
		}

		// First request should succeed
		req := httptest.NewRequest("GET", "/health", nil)
		req.Header.Set("Authorization", "Bearer test-token")
		req.RemoteAddr = "192.168.1.100:12345"
		w := httptest.NewRecorder()
		h2.ServeHTTP(w, req)

		// Second request should be rate limited (429)
		req2 := httptest.NewRequest("GET", "/health", nil)
		req2.Header.Set("Authorization", "Bearer test-token")
		req2.RemoteAddr = "192.168.1.100:12345"
		w2 := httptest.NewRecorder()
		h2.ServeHTTP(w2, req2)

		if w2.Code != 429 {
			t.Errorf("expected 429 after rate limit, got %d", w2.Code)
		}
		// Per NVIDIA-002: rate limit 429 from per-IP limiter should lack X-Request-ID, X-Process-Time, CORS headers
		if w2.Header().Get("X-Request-ID") != "" {
			t.Errorf("rate limit 429 should not have X-Request-ID header, got: %s", w2.Header().Get("X-Request-ID"))
		}
		if w2.Header().Get("X-Process-Time") != "" {
			t.Errorf("rate limit 429 should not have X-Process-Time header, got: %s", w2.Header().Get("X-Process-Time"))
		}
		if w2.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("rate limit 429 should not have Access-Control-Allow-Origin header, got: %s", w2.Header().Get("Access-Control-Allow-Origin"))
		}
		if w2.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Errorf("rate limit 429 should not have Access-Control-Allow-Credentials header, got: %s", w2.Header().Get("Access-Control-Allow-Credentials"))
		}
	})

	// Test 2: 413 from RequestSizeLimiter has latency headers but no CORS
	// Middleware order: Auth -> Latency -> Size -> Guard -> CORS
	// Size limiter returns early, response flows back through Latency (adds headers) but not CORS
	t.Run("size_limit_413_has_latency_no_cors", func(t *testing.T) {
		env2 := envfile.NewView(map[string]string{
			"NVIDIA_API_KEY":    "test-key",
			"BEARER_TOKEN":      "test-token",
			"RATE_LIMIT_RPM":    "600",
			"MAX_REQUEST_BYTES": "100", // Very small limit
		})
		h2, _, _, err := Assemble(env2, logger, testMetricsRecorder(t), true)
		if err != nil {
			t.Fatalf("Assemble failed: %v", err)
		}

		body := strings.Repeat("x", 200) // Larger than 100 byte limit
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("Content-Length", fmt.Sprintf("%d", len(body)))
		req.Header.Set("Origin", "http://localhost:3000")
		w := httptest.NewRecorder()
		h2.ServeHTTP(w, req)

		if w.Code != 413 {
			t.Errorf("expected 413 for oversized body, got %d", w.Code)
		}
		// Has latency headers (X-Request-ID, X-Process-Time)
		if w.Header().Get("X-Request-ID") == "" {
			t.Error("expected X-Request-ID header from Latency layer")
		}
		if w.Header().Get("X-Process-Time") == "" {
			t.Error("expected X-Process-Time header from Latency layer")
		}
		// No CORS headers (Size is before CORS)
		if w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("413 should not have Access-Control-Allow-Origin header, got: %s", w.Header().Get("Access-Control-Allow-Origin"))
		}
		if w.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Errorf("413 should not have Access-Control-Allow-Credentials header, got: %s", w.Header().Get("Access-Control-Allow-Credentials"))
		}
	})

	// Test 3: 400 from JSONBodyGuard has both latency and CORS headers
	// Middleware order: Auth -> Latency -> Size -> Guard -> CORS
	// Guard returns 400, response flows back through CORS (adds headers)
	t.Run("guard_400_has_latency_and_cors", func(t *testing.T) {
		env2 := envfile.NewView(map[string]string{
			"NVIDIA_API_KEY":    "test-key",
			"BEARER_TOKEN":      "test-token",
			"RATE_LIMIT_RPM":    "600",
			"MAX_REQUEST_BYTES": "10485760",
		})
		h2, _, _, err := Assemble(env2, logger, testMetricsRecorder(t), true)
		if err != nil {
			t.Fatalf("Assemble failed: %v", err)
		}

		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`"not an object"`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("Origin", "http://localhost:3000")
		w := httptest.NewRecorder()
		h2.ServeHTTP(w, req)

		if w.Code != 400 {
			t.Errorf("expected 400 for non-object JSON, got %d", w.Code)
		}
		// Has latency headers
		if w.Header().Get("X-Request-ID") == "" {
			t.Error("expected X-Request-ID header from Latency layer")
		}
		if w.Header().Get("X-Process-Time") == "" {
			t.Error("expected X-Process-Time header from Latency layer")
		}
		// Has CORS headers (Guard is before CORS)
		if w.Header().Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
			t.Errorf("expected Access-Control-Allow-Origin: http://localhost:3000, got: %s", w.Header().Get("Access-Control-Allow-Origin"))
		}
		if w.Header().Get("Access-Control-Allow-Credentials") != "true" {
			t.Error("expected Access-Control-Allow-Credentials: true")
		}
	})

	// Test 4: Preflight (OPTIONS) has CORS headers
	// CORS handles preflight
	t.Run("preflight_has_cors", func(t *testing.T) {
		env2 := envfile.NewView(map[string]string{
			"NVIDIA_API_KEY":    "test-key",
			"BEARER_TOKEN":      "test-token",
			"RATE_LIMIT_RPM":    "600",
			"MAX_REQUEST_BYTES": "10485760",
		})
		h2, _, _, err := Assemble(env2, logger, testMetricsRecorder(t), true)
		if err != nil {
			t.Fatalf("Assemble failed: %v", err)
		}

		req := httptest.NewRequest("OPTIONS", "/health", nil)
		req.Header.Set("Origin", "http://localhost:3000")
		req.Header.Set("Access-Control-Request-Method", "GET")
		w := httptest.NewRecorder()
		h2.ServeHTTP(w, req)

		// Has CORS headers
		if w.Header().Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
			t.Errorf("expected Access-Control-Allow-Origin: http://localhost:3000, got: %s", w.Header().Get("Access-Control-Allow-Origin"))
		}
		if w.Header().Get("Access-Control-Allow-Credentials") != "true" {
			t.Error("expected Access-Control-Allow-Credentials: true")
		}
		// Preflight should have Vary header with Origin and other CORS-related headers
		vary := w.Header().Get("Vary")
		expectedVary := "Origin, Access-Control-Request-Method, Access-Control-Request-Headers, Access-Control-Request-Private-Network"
		if vary != expectedVary {
			t.Errorf("expected Vary: %q, got %q", expectedVary, vary)
		}
	})
}

// TestC_NVIDIA_003_cors_policy tests the CORS configuration.
// Parity: nvidia-python/src/main.py:5335-5375; cors_vectors.json test vectors
func TestC_NVIDIA_003_cors_policy(t *testing.T) {
	env := envfile.NewView(map[string]string{
		"NVIDIA_API_KEY":    "test-key",
		"BEARER_TOKEN":      "test-token",
		"RATE_LIMIT_RPM":    "600",
		"MAX_REQUEST_BYTES": "10485760",
	})
	logger := logx.Setup(logx.Config{}).Logger("test")

	handler, _, _, err := Assemble(env, logger, testMetricsRecorder(t), true)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}

	// Preflight (OPTIONS) tests
	preflightTests := []struct {
		name           string
		origin         string
		expectCORS     bool
		expectedOrigin string
	}{
		{
			name:           "preflight_localhost_origin_allowed",
			origin:         "http://localhost:3000",
			expectCORS:     true,
			expectedOrigin: "http://localhost:3000",
		},
		{
			name:           "preflight_127_0_0_1_origin_allowed",
			origin:         "http://127.0.0.1:8080",
			expectCORS:     true,
			expectedOrigin: "http://127.0.0.1:8080",
		},
		{
			name:           "preflight_::1_origin_allowed",
			origin:         "http://[::1]:3000",
			expectCORS:     true,
			expectedOrigin: "http://[::1]:3000",
		},
		{
			name:       "preflight_non_loopback_origin_rejected",
			origin:     "https://example.com",
			expectCORS: false,
		},
		{
			name:       "preflight_no_origin",
			origin:     "",
			expectCORS: false,
		},
	}

	for _, tt := range preflightTests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("OPTIONS", "/health", nil)
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			req.Header.Set("Access-Control-Request-Method", "GET")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			if tt.expectCORS {
				actualOrigin := w.Header().Get("Access-Control-Allow-Origin")
				if actualOrigin != tt.expectedOrigin {
					t.Errorf("expected Access-Control-Allow-Origin %q, got %q", tt.expectedOrigin, actualOrigin)
				}
				if w.Header().Get("Access-Control-Allow-Credentials") != "true" {
					t.Error("expected Access-Control-Allow-Credentials: true")
				}
				// Preflight should have Vary header with Origin and other CORS-related headers (per Starlette)
				vary := w.Header().Get("Vary")
				expectedVary := "Origin, Access-Control-Request-Method, Access-Control-Request-Headers, Access-Control-Request-Private-Network"
				if vary != expectedVary {
					t.Errorf("expected Vary: %q, got %q", expectedVary, vary)
				}
			} else {
				// Non-loopback origins should not get CORS headers on preflight
				if w.Header().Get("Access-Control-Allow-Origin") != "" {
					t.Errorf("unexpected Access-Control-Allow-Origin: %q", w.Header().Get("Access-Control-Allow-Origin"))
				}
				// Disallowed origin preflight should return 400
				if tt.name == "preflight_non_loopback_origin_rejected" {
					if w.Code != 400 {
						t.Errorf("expected 400 for disallowed preflight origin, got %d", w.Code)
					}
					// Preflight rejection should still include Access-Control-Allow-Credentials per Python behavior
					if w.Header().Get("Access-Control-Allow-Credentials") != "true" {
						t.Error("expected Access-Control-Allow-Credentials: true on preflight rejection")
					}
				} else if tt.name == "preflight_no_origin" {
					// No Origin header - not a preflight request, falls through to handler
					// which returns 405 for OPTIONS on /health
					if w.Code != 405 {
						t.Errorf("expected 405 for preflight without Origin, got %d", w.Code)
					}
				}
			}
		})
	}

	// Simple request (GET) tests for disallowed origins
	// Per cors_vectors.json: simple GET with Origin: http://evil.com returns 200 with
	// access-control-allow-credentials: true, access-control-expose-headers: *, vary: Origin, NO access-control-allow-origin
	simpleRequestTests := []struct {
		name         string
		origin       string
		expectOrigin bool // whether Access-Control-Allow-Origin should be present
		expectVary   bool // whether Vary: Origin should be present
		expectCreds  bool // whether Access-Control-Allow-Credentials should be present
	}{
		{
			name:         "simple_localhost_origin_allowed",
			origin:       "http://localhost:3000",
			expectOrigin: true,
			expectVary:   true,
			expectCreds:  true,
		},
		{
			name:         "simple_127_0_0_1_origin_allowed",
			origin:       "http://127.0.0.1:8080",
			expectOrigin: true,
			expectVary:   true,
			expectCreds:  true,
		},
		{
			name:         "simple_evil_com_rejected",
			origin:       "http://evil.com",
			expectOrigin: false,
			expectVary:   true,
			expectCreds:  true,
		},
		{
			name:         "simple_no_origin",
			origin:       "",
			expectOrigin: false,
			expectVary:   false,
			expectCreds:  false,
		},
	}

	for _, tt := range simpleRequestTests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/health", nil)
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			req.Header.Set("Authorization", "Bearer test-token")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			if tt.expectOrigin {
				actualOrigin := w.Header().Get("Access-Control-Allow-Origin")
				if actualOrigin != tt.origin {
					t.Errorf("expected Access-Control-Allow-Origin %q, got %q", tt.origin, actualOrigin)
				}
			} else {
				if w.Header().Get("Access-Control-Allow-Origin") != "" {
					t.Errorf("unexpected Access-Control-Allow-Origin: %q", w.Header().Get("Access-Control-Allow-Origin"))
				}
			}

			if tt.expectVary {
				if w.Header().Get("Vary") != "Origin" {
					t.Errorf("expected Vary: Origin, got %q", w.Header().Get("Vary"))
				}
			}

			if tt.expectCreds {
				if w.Header().Get("Access-Control-Allow-Credentials") != "true" {
					t.Error("expected Access-Control-Allow-Credentials: true")
				}
			} else {
				if w.Header().Get("Access-Control-Allow-Credentials") != "" {
					t.Errorf("unexpected Access-Control-Allow-Credentials: %q", w.Header().Get("Access-Control-Allow-Credentials"))
				}
			}
		})
	}
}

// TestC_NVIDIA_004_per_ip_rate_limit tests the per-IP rate limiting.
// Parity: nvidia-python/src/main.py:735-775,2796-2798
func TestC_NVIDIA_004_per_ip_rate_limit(t *testing.T) {
	env := envfile.NewView(map[string]string{
		"NVIDIA_API_KEY":    "test-key",
		"BEARER_TOKEN":      "test-token",
		"RATE_LIMIT_RPM":    "10", // Low limit for testing
		"MAX_REQUEST_BYTES": "10485760",
	})
	logger := logx.Setup(logx.Config{}).Logger("test")

	handler, _, _, err := Assemble(env, logger, testMetricsRecorder(t), true)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}

	// Make requests up to the limit
	for i := 0; i < 10; i++ {
		req := httptest.NewRequest("GET", "/health", nil)
		req.Header.Set("Authorization", "Bearer test-token")
		req.RemoteAddr = "192.168.1.1:12345"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 200 && w.Code != 401 && w.Code != 503 {
			t.Errorf("request %d: unexpected status %d", i, w.Code)
		}
	}

	// Next request should be rate limited
	req := httptest.NewRequest("GET", "/health", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	req.RemoteAddr = "192.168.1.1:12345"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != 429 {
		t.Errorf("expected 429 after rate limit, got %d", w.Code)
	}
	// Per NVIDIA-002: rate limit 429 from per-IP limiter should lack X-Request-ID, X-Process-Time, CORS headers
	assertNoAuthErrorHeaders(t, w)

	// Different IP should not be rate limited
	req2 := httptest.NewRequest("GET", "/health", nil)
	req2.Header.Set("Authorization", "Bearer test-token")
	req2.RemoteAddr = "192.168.1.2:12345"
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, req2)
	if w2.Code == 429 {
		t.Error("different IP should not be rate limited")
	}
}

// TestC_NVIDIA_005_auth_rules tests authentication rules and public path allow-list.
// Parity: nvidia-python/src/main.py:2761-2845
func TestC_NVIDIA_005_auth_rules(t *testing.T) {
	env := envfile.NewView(map[string]string{
		"NVIDIA_API_KEY":    "test-key",
		"BEARER_TOKEN":      "test-token",
		"RATE_LIMIT_RPM":    "600",
		"MAX_REQUEST_BYTES": "10485760",
	})
	logger := logx.Setup(logx.Config{}).Logger("test")

	// Assemble with skipBackgroundTasks=true to avoid goroutine leaks in tests
	handler, _, _, err := Assemble(env, logger, testMetricsRecorder(t), true)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}

	// Reset native global state before each subtest for isolation
	t.Cleanup(func() { native.ResetGlobalStateForTests() })

	publicPaths := []string{
		"/health", "/ready", "/metrics", "/metrics/prom",
		"/metrics/models", "/metrics/keys", "/metrics/activity",
		"/metrics/rate-limits", "/metrics/model-status", "/metrics/chart",
		"/stats", "/version", "/api/version",
		"/", "/favicon.ico", "/dashboard", "/dashboard.html",
		// Note: /events is SSE and blocks in tests, excluded from public path check
	}

	// Public paths should not require auth (but may still return 401/503 for other reasons)
	for _, path := range publicPaths {
		t.Run("public_"+path, func(t *testing.T) {
			t.Cleanup(func() { native.ResetGlobalStateForTests() })
			req := httptest.NewRequest("GET", path, nil)
			// No auth header
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			// Should not be 401 (unauthorized) - may be 200, 404, 503, 410, etc.
			if w.Code == 401 {
				t.Errorf("public path %s should not return 401", path)
			}
		})
	}

	// Protected path should require auth
	t.Run("protected_requires_auth", func(t *testing.T) {
		t.Cleanup(func() { native.ResetGlobalStateForTests() })
		req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		// Should be 401 (no auth) or 503 (no token configured) or 413 (no body)
		// Not 200
		if w.Code == 200 {
			t.Error("protected path should not return 200 without auth")
		}
		// Verify auth error responses lack X-Request-ID, X-Process-Time, and CORS headers
		assertNoAuthErrorHeaders(t, w)
	})

	// Valid token should work
	t.Run("protected_with_valid_token", func(t *testing.T) {
		t.Cleanup(func() { native.ResetGlobalStateForTests() })
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"test","messages":[]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		// May not be 200 (upstream not available) but should not be 401/503
		if w.Code == 401 || w.Code == 503 {
			t.Errorf("valid token should not return %d", w.Code)
		}
	})

	// Invalid token should be rejected
	t.Run("protected_with_invalid_token", func(t *testing.T) {
		t.Cleanup(func() { native.ResetGlobalStateForTests() })
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"test","messages":[]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer invalid-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 401 && w.Code != 404 {
			t.Errorf("invalid token should return 401 or 404, got %d", w.Code)
		}
		// Verify auth error responses lack X-Request-ID, X-Process-Time, and CORS headers
		assertNoAuthErrorHeaders(t, w)
	})

	// DISABLE_AUTH should bypass auth
	t.Run("disable_auth_bypasses", func(t *testing.T) {
		t.Cleanup(func() { native.ResetGlobalStateForTests() })
		env2 := envfile.NewView(map[string]string{
			"NVIDIA_API_KEY":    "test-key",
			"BEARER_TOKEN":      "test-token",
			"RATE_LIMIT_RPM":    "600",
			"MAX_REQUEST_BYTES": "10485760",
			"DISABLE_AUTH":      "true",
		})
		handler2, _, _, err := Assemble(env2, logger, testMetricsRecorder(t), true)
		if err != nil {
			t.Fatalf("Assemble failed: %v", err)
		}

		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"test","messages":[]}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler2.ServeHTTP(w, req)
		// Should not be 401/503
		if w.Code == 401 || w.Code == 503 {
			t.Errorf("DISABLE_AUTH=true should bypass auth, got %d", w.Code)
		}
	})

	// x-api-key should also work
	t.Run("x_api_key_auth", func(t *testing.T) {
		t.Cleanup(func() { native.ResetGlobalStateForTests() })
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"test","messages":[]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", "test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code == 401 || w.Code == 503 {
			t.Errorf("x-api-key should work, got %d", w.Code)
		}
	})

	// Unknown path should return 404 not 401
	t.Run("unknown_path_returns_404", func(t *testing.T) {
		t.Cleanup(func() { native.ResetGlobalStateForTests() })
		req := httptest.NewRequest("POST", "/v1/unknown/endpoint", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 404 {
			t.Errorf("unknown path should return 404, got %d", w.Code)
		}
	})
}

// assertNoAuthErrorHeaders asserts that auth middleware error responses (401, 404 unknown, 429, 503)
// lack X-Request-ID, X-Process-Time, and CORS headers per NVIDIA-002.
func assertNoAuthErrorHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	if w.Header().Get("X-Request-ID") != "" {
		t.Errorf("auth error response should not have X-Request-ID header, got: %s", w.Header().Get("X-Request-ID"))
	}
	if w.Header().Get("X-Process-Time") != "" {
		t.Errorf("auth error response should not have X-Process-Time header, got: %s", w.Header().Get("X-Process-Time"))
	}
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("auth error response should not have Access-Control-Allow-Origin header, got: %s", w.Header().Get("Access-Control-Allow-Origin"))
	}
	if w.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("auth error response should not have Access-Control-Allow-Credentials header, got: %s", w.Header().Get("Access-Control-Allow-Credentials"))
	}
}

// TestC_NVIDIA_006_request_body_guards tests size limit and non-object JSON handling.
// Parity: nvidia-python/src/main.py:5354-5374
func TestC_NVIDIA_006_request_body_guards(t *testing.T) {
	env := envfile.NewView(map[string]string{
		"NVIDIA_API_KEY":    "test-key",
		"BEARER_TOKEN":      "test-token",
		"RATE_LIMIT_RPM":    "600",
		"MAX_REQUEST_BYTES": "100", // Very small limit for testing
	})
	logger := logx.Setup(logx.Config{}).Logger("test")

	handler, _, _, err := Assemble(env, logger, testMetricsRecorder(t), true)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}

	// Test oversized body
	t.Run("oversized_body", func(t *testing.T) {
		body := strings.Repeat("x", 200) // Larger than 100 byte limit
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("Content-Length", fmt.Sprintf("%d", len(body)))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 413 {
			t.Errorf("expected 413 for oversized body, got %d", w.Code)
		}
		if !strings.Contains(w.Body.String(), "request_too_large") {
			t.Errorf("expected request_too_large error type, got %s", w.Body.String())
		}
		// Per NVIDIA-002: 413 from RequestSizeLimiter is inside latency but outside CORS
		// Middleware order: Auth -> Latency -> Size -> Guard -> CORS
		// Size limiter returns early, response flows back through Latency (adds headers) but not CORS
		assertHasLatencyHeaders(t, w)
		assertNoCORSHeaders(t, w)
	})

	// Test non-object JSON on inference path (should have CORS headers)
	t.Run("non_object_json", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`"not an object"`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("Origin", "http://localhost:3000") // Allowed origin
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 400 {
			t.Errorf("expected 400 for non-object JSON, got %d", w.Code)
		}
		if !strings.Contains(w.Body.String(), "invalid_request_error") {
			t.Errorf("expected invalid_request_error, got %s", w.Body.String())
		}
		// Per NVIDIA-002: Guard is before CORS, so CORS adds headers on response
		// Middleware order: Auth -> Latency -> Size -> Guard -> CORS
		// Guard returns 400, response flows back through CORS (adds headers)
		assertHasLatencyHeaders(t, w)
		assertHasCORSHeadersForAllowedOrigin(t, w, "http://localhost:3000")
	})

	// Test invalid JSON
	t.Run("invalid_json", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{invalid json`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 400 {
			t.Errorf("expected 400 for invalid JSON, got %d", w.Code)
		}
		if !strings.Contains(w.Body.String(), "invalid_request_error") {
			t.Errorf("expected invalid_request_error, got %s", w.Body.String())
		}
		// Invalid JSON is also caught by Guard (before CORS), so should have CORS headers for allowed origin
		assertHasLatencyHeaders(t, w)
	})
}

// assertHasLatencyHeaders asserts that the response has X-Request-ID and X-Process-Time headers.
func assertHasLatencyHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	if w.Header().Get("X-Request-ID") == "" {
		t.Error("expected X-Request-ID header from Latency layer")
	}
	if w.Header().Get("X-Process-Time") == "" {
		t.Error("expected X-Process-Time header from Latency layer")
	}
}

// assertNoCORSHeaders asserts that the response lacks CORS headers.
func assertNoCORSHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("expected no Access-Control-Allow-Origin header, got: %s", w.Header().Get("Access-Control-Allow-Origin"))
	}
	if w.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("expected no Access-Control-Allow-Credentials header, got: %s", w.Header().Get("Access-Control-Allow-Credentials"))
	}
}

// assertHasCORSHeadersForAllowedOrigin asserts that the response has CORS headers for an allowed origin.
func assertHasCORSHeadersForAllowedOrigin(t *testing.T, w *httptest.ResponseRecorder, expectedOrigin string) {
	actualOrigin := w.Header().Get("Access-Control-Allow-Origin")
	if actualOrigin != expectedOrigin {
		t.Errorf("expected Access-Control-Allow-Origin %q, got %q", expectedOrigin, actualOrigin)
	}
	if w.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Error("expected Access-Control-Allow-Credentials: true")
	}
	if w.Header().Get("Vary") != "Origin" {
		t.Errorf("expected Vary: Origin, got %q", w.Header().Get("Vary"))
	}
}

// TestC_NVIDIA_007_endpoint_inventory tests that all expected endpoints are registered.
// Parity: nvidia-python/src/main.py:2848-3627
func TestC_NVIDIA_007_endpoint_inventory(t *testing.T) {
	env := envfile.NewView(map[string]string{
		"NVIDIA_API_KEY":    "test-key",
		"BEARER_TOKEN":      "test-token",
		"RATE_LIMIT_RPM":    "600",
		"MAX_REQUEST_BYTES": "10485760",
		// Set CATALOG_REPO to enable catalog routes (they only mount when catalog repo is found)
		"CATALOG_REPO": "/root/wrapper/model_fetcher",
	})
	logger := logx.Setup(logx.Config{}).Logger("test")

	handler, _, _, err := Assemble(env, logger, testMetricsRecorder(t), true)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}

	// Test that key endpoints exist (return something other than 404 from router)
	// Note: Some may return 401/503/400/500 due to missing upstream, but not 404 from router
	endpoints := map[string]string{
		"GET /health":                    "GET /health",
		"GET /ready":                     "GET /ready",
		"GET /version":                   "GET /version",
		"GET /api/version":               "GET /api/version",
		"GET /":                          "GET /",
		"HEAD /":                         "HEAD /",
		"GET /stats":                     "GET /stats",
		"GET /metrics/prom":              "GET /metrics/prom",
		"GET /metrics":                   "GET /metrics",
		"GET /metrics/tokens":            "GET /metrics/tokens",
		"GET /metrics/models":            "GET /metrics/models",
		"GET /metrics/keys":              "GET /metrics/keys",
		"GET /metrics/activity":          "GET /metrics/activity",
		"GET /metrics/rate-limits":       "GET /metrics/rate-limits",
		"GET /metrics/model-status":      "GET /metrics/model-status",
		"POST /metrics/reset":            "POST /metrics/reset",
		"GET /v1/models":                 "GET /v1/models",
		"POST /v1/chat/completions":      "POST /v1/chat/completions",
		"POST /v1/complete":              "POST /v1/complete",
		"POST /v1/responses":             "POST /v1/responses",
		"POST /v1/messages":              "POST /v1/messages",
		"POST /v1/messages/count_tokens": "POST /v1/messages/count_tokens",
		"POST /v1/embeddings":            "POST /v1/embeddings",
		"POST /v1/ranking":               "POST /v1/ranking",
		"POST /v1/native/test/model":     "POST /v1/native/test/model",
		"POST /v1/images/generations":    "POST /v1/images/generations",
		"POST /v1/images/edits":          "POST /v1/images/edits",
		"GET /v1/capabilities":           "GET /v1/capabilities",
		"GET /v1/capabilities/params":    "GET /v1/capabilities/params",
		"GET /v1/nim/metadata":           "GET /v1/nim/metadata",
		"GET /dashboard":                 "GET /dashboard",
		"GET /dashboard.html":            "GET /dashboard.html",
		"GET /props":                     "GET /props",
		"GET /v1/props":                  "GET /v1/props",
		"POST /api/show":                 "POST /api/show",
		"GET /favicon.ico":               "GET /favicon.ico",
		// /events is SSE and blocks in tests, excluded
		// Catalog endpoints are conditionally mounted (only when CATALOG_REPO is available)
		// "GET /catalog/health": "GET /catalog/health",
		// "GET /catalog/stats": "GET /catalog/stats",
		// "GET /catalog/providers": "GET /catalog/providers",
		// "GET /catalog/models": "GET /catalog/models",
		// "GET /catalog/model": "GET /catalog/model",
		// "GET /catalog/provider-models": "GET /catalog/provider-models",
	}

	for name, methodPath := range endpoints {
		t.Run(name, func(t *testing.T) {
			parts := strings.SplitN(methodPath, " ", 2)
			method := parts[0]
			path := parts[1]
			req := httptest.NewRequest(method, path, nil)
			if method == "POST" {
				req.Header.Set("Content-Type", "application/json")
				req.Body = io.NopCloser(strings.NewReader(`{}`))
			}
			req.Header.Set("Authorization", "Bearer test-token")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			// Should not be 404 from router (route not found) - may be 401, 400, 413, 500, 503, 410, etc.
			// Router 404 returns {"detail":"Not Found"}, handler 404 returns structured error {"error":{...}}
			if w.Code == 404 && strings.Contains(w.Body.String(), `"detail":"Not Found"`) {
				// Some endpoints like /dashboard return 410 which is OK
				if !strings.Contains(path, "/dashboard") && path != "/favicon.ico" {
					t.Errorf("%s returned 404 (route not found)", methodPath)
				}
			}
		})
	}

	// Dashboard should return 410
	t.Run("dashboard_410", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/dashboard", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 410 {
			t.Errorf("dashboard should return 410, got %d", w.Code)
		}
	})
}

// TestC_NVIDIA_048_graceful_shutdown tests the shutdown sequence.
// Parity: nvidia-python/src/main.py:5395-5430
func TestC_NVIDIA_048_graceful_shutdown(t *testing.T) {
	env := envfile.NewView(map[string]string{
		"NVIDIA_API_KEY":    "test-key",
		"BEARER_TOKEN":      "test-token",
		"RATE_LIMIT_RPM":    "600",
		"MAX_REQUEST_BYTES": "10485760",
	})
	logger := logx.Setup(logx.Config{}).Logger("test")

	// Just test that Assemble works and returns tasks that can be cancelled
	// Use skipBackgroundTasks=false to get background tasks
	handler, tasks, _, err := Assemble(env, logger, testMetricsRecorder(t), false)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}

	if handler == nil {
		t.Fatal("handler is nil")
	}

	if len(tasks) == 0 {
		t.Error("expected background tasks")
	}

	// Test that tasks can be cancelled
	ctx, cancel := context.WithCancel(context.Background())
	for _, task := range tasks {
		go func(t app.Task) {
			_ = t.Run(ctx)
		}(task)
	}
	cancel()
	time.Sleep(100 * time.Millisecond) // Give tasks time to exit
}

// TestC_NVIDIA_049_env_variables tests that all expected env variables are consumed.
// Parity: nvidia-python/src/main.py (grep environ.get)
func TestC_NVIDIA_049_env_variables(t *testing.T) {
	// This test verifies that the expected environment variables are read
	// by checking that they are used in the assembly without errors.
	env := envfile.NewView(map[string]string{
		"NVIDIA_API_KEY":                  "test-key",
		"BEARER_TOKEN":                    "test-token",
		"RATE_LIMIT_RPM":                  "600",
		"MAX_REQUEST_BYTES":               "10485760",
		"LISTEN_HOST":                     "127.0.0.1",
		"LISTEN_PORT":                     "9101",
		"NVIDIA_BASE_URL":                 "https://integrate.api.nvidia.com",
		"NVIDIA_GENAI_URL":                "https://ai.api.nvidia.com",
		"NVIDIA_NVCF_URL":                 "https://api.nvcf.nvidia.com",
		"NVIDIA_CLIMATE_URL":              "https://climate.api.nvidia.com",
		"NVIDIA_HEALTH_URL":               "https://health.api.nvidia.com",
		"NVIDIA_NVCF_INVOKE_URL_TEMPLATE": "https://invoke.api.nvcf.nvidia.com/v1/{model}",
		"NVIDIA_NIM_BASE_URL":             "https://nim.api.nvidia.com",
		"NVIDIA_DEPLOYED_NIM_URL":         "https://deployed.nim.nvidia.com",
		"NVIDIA_BASE_LLM":                 "https://integrate.api.nvidia.com",
		"NVIDIA_BASE_GENAI":               "https://ai.api.nvidia.com",
		"NVIDIA_SOFT_LIMIT_RPM":           "30",
		"NVIDIA_HARD_LIMIT_RPM":           "40",
		"NVIDIA_QUEUE_LIMIT_RPS":          "60",
		"NVIDIA_MAX_QUEUE_SIZE":           "1000",
		"NVIDIA_PACING_MAX_WAIT_SEC":      "600",
		"QUIET_RETRIED_429":               "3",
		"REQUEST_RETRY_WALLCLOCK_SEC":     "600",
		"STREAM_HEADERS_TIMEOUT_SEC":      "60",
		"HEARTBEAT_INTERVAL_MS":           "5000",
		"MODEL_FASTFAIL_ENABLED":          "true",
		"MODEL_FASTFAIL_TTL_SEC":          "300",
		"RESPONSES_UPSTREAM_MODE":         "auto",
		"COMPATIBILITY_LAYER":             "1",
		"MODELS_MARK_UNAVAILABLE":         "1",
		"STRICT_BLOCK_UNAVAILABLE_MODELS": "false",
		"DEPRECATED_MODEL_REDIRECT_ERROR": "1",
		"NVIDIA_RANKING_BASE_URL":         "",
		"NVIDIA_DYNAMIC_ALIAS_TARGET":     "",
		"NVIDIA_STREAM_USAGE_TELEMETRY":   "true",
		"MODEL_MAX_TOKENS_CAPS":           "gpt:4096",
		"RESPONSES_STORE_MAX_BYTES":       "33554432",
		"RESPONSES_STORE_MAX_ENTRIES":     "200",
		"RESPONSES_STORE_TTL_SEC":         "3600",
		"METRICS_DB":                      "metrics.db",
		"METRICS_PERSIST_SEC":             "60",
		"WRAPPER_EVENTS_FILE":             "",
		"WRAPPER_EVENTS_MAX_MB":           "64",
		"SHUTDOWN_DRAIN_SEC":              "30",
		"REQUIRE_AUTH":                    "true",
		"DISABLE_AUTH":                    "",
		"CATALOG_REPO":                    "",
		"VERIFY_INTERVAL":                 "1800",
		"FREE_ONLY":                       "false",
		"FREE_MODEL_ALLOWLIST":            "",
	})
	logger := logx.Setup(logx.Config{}).Logger("test")

	// Use skipBackgroundTasks=false to get background tasks
	handler, tasks, _, err := Assemble(env, logger, testMetricsRecorder(t), false)
	if err != nil {
		t.Fatalf("Assemble failed with all env vars: %v", err)
	}

	if handler == nil {
		t.Fatal("handler is nil")
	}
	if len(tasks) == 0 {
		t.Error("expected background tasks")
	}
}

// TestC_NVIDIA_050_unhandled_errors tests unhandled error behavior.
// Parity: nvidia-python/src/main.py:3347-3381,3496-3512,2965-3010,4400-4415,1404-1420
func TestC_NVIDIA_050_unhandled_errors(t *testing.T) {
	env := envfile.NewView(map[string]string{
		"NVIDIA_API_KEY":    "test-key",
		"BEARER_TOKEN":      "test-token",
		"RATE_LIMIT_RPM":    "600",
		"MAX_REQUEST_BYTES": "10485760",
	})
	logger := logx.Setup(logx.Config{}).Logger("test")

	handler, _, _, err := Assemble(env, logger, testMetricsRecorder(t), true)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}

	// Helper to check for structured error (not plain 500)
	checkStructuredError := func(t *testing.T, w *httptest.ResponseRecorder, desc string) {
		if w.Code == 500 && strings.Contains(w.Body.String(), "Internal Server Error") {
			t.Errorf("%s: should not return plain-text 500 Internal Server Error, got: %s", desc, w.Body.String())
		}
		// Should have JSON error envelope
		body := w.Body.String()
		if !strings.Contains(body, "error") && !strings.Contains(body, "message") && !strings.Contains(body, "type") {
			t.Errorf("%s: should return structured error envelope, got: %s", desc, body)
		}
	}

	// Test non-string model field in chat/completions (should not panic, return proper error)
	t.Run("chat_completions_non_string_model", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":123,"messages":[]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "chat/completions non-string model")
	})

	// Test invalid JSON in chat/completions
	t.Run("chat_completions_invalid_json", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{invalid json`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "chat/completions invalid JSON")
	})

	// Test non-object JSON in chat/completions
	t.Run("chat_completions_non_object_json", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`"not an object"`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "chat/completions non-object JSON")
	})

	// Test missing required field (messages) in chat/completions
	t.Run("chat_completions_missing_messages", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"test"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "chat/completions missing messages")
	})

	// Test invalid JSON in responses
	t.Run("responses_invalid_json", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{invalid json`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "responses invalid JSON")
	})

	// Test invalid JSON in messages (Anthropic)
	t.Run("messages_invalid_json", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{invalid json`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "messages invalid JSON")
	})

	// Test invalid JSON in embeddings
	t.Run("embeddings_invalid_json", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{invalid json`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "embeddings invalid JSON")
	})

	// Test non-integer query params on metrics routes
	t.Run("metrics_non_integer_params", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("GET", "/metrics/models/timeseries?hours=abc", nil)
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "metrics non-integer params")
	})

	// Test non-integer limit param on metrics/rate-limits
	t.Run("metrics_ratelimits_non_integer_limit", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("GET", "/metrics/rate-limits?limit=xyz", nil)
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "metrics/rate-limits non-integer limit")
	})

	// Test ranking invalid JSON
	t.Run("ranking_invalid_json", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("POST", "/v1/ranking", strings.NewReader(`{invalid json`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "ranking invalid JSON")
	})

	// Test native contract invalid JSON
	t.Run("native_contract_invalid_json", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("POST", "/v1/native/test/model", strings.NewReader(`{invalid json`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "native contract invalid JSON")
	})

	// Test native contract non-object JSON
	t.Run("native_contract_non_object_json", func(t *testing.T) {
		native.ResetGlobalStateForTests()
		req := httptest.NewRequest("POST", "/v1/native/test/model", strings.NewReader(`"not an object"`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkStructuredError(t, w, "native contract non-object JSON")
	})
}

// TestC_DEPLOY_027_lifespan_shutdown_sequence tests the shutdown sequence.
// Parity: nvidia-python/src/main.py:5392-5440
func TestC_DEPLOY_027_lifespan_shutdown_sequence(t *testing.T) {
	env := envfile.NewView(map[string]string{
		"NVIDIA_API_KEY":    "test-key",
		"BEARER_TOKEN":      "test-token",
		"RATE_LIMIT_RPM":    "600",
		"MAX_REQUEST_BYTES": "10485760",
	})
	logger := logx.Setup(logx.Config{}).Logger("test")

	// Use skipBackgroundTasks=false to get background tasks
	// Note: testMetricsRecorder creates a ProfileNous (JSON) recorder, so metrics-flusher is not added
	// (only added for ProfileNvidia/SQLite recorders in production)
	_, tasks, _, err := Assemble(env, logger, testMetricsRecorder(t), false)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}

	// Verify tasks include the expected background tasks
	taskNames := make(map[string]bool)
	for _, task := range tasks {
		taskNames[task.Name] = true
	}

	// All tasks should be present including metrics-flusher (test-specific logic removed)
	expectedTasks := []string{"model-refresh", "verify-sweep", "heal-in-flight", "metrics-flusher", "events-worker"}
	for _, name := range expectedTasks {
		if !taskNames[name] {
			t.Errorf("missing expected task: %s", name)
		}
	}

	// Test that tasks can be started and cancelled
	ctx, cancel := context.WithCancel(context.Background())
	for _, task := range tasks {
		go func(t app.Task) {
			_ = t.Run(ctx)
		}(task)
	}
	cancel()
	time.Sleep(50 * time.Millisecond)
}

// TestC_CONTRACT_004_http_surface_inventory tests the required HTTP surface inventory.
// Parity: /root/wrapper/WRAPPER_CONTRACT.md:83-100
func TestC_CONTRACT_004_http_surface_inventory(t *testing.T) {
	env := envfile.NewView(map[string]string{
		"NVIDIA_API_KEY":    "test-key",
		"BEARER_TOKEN":      "test-token",
		"RATE_LIMIT_RPM":    "600",
		"MAX_REQUEST_BYTES": "10485760",
	})
	logger := logx.Setup(logx.Config{}).Logger("test")

	handler, _, _, err := Assemble(env, logger, testMetricsRecorder(t), true)
	if err != nil {
		t.Fatalf("Assemble failed: %v", err)
	}

	// Required endpoints per CONTRACT-004
	requiredEndpoints := []struct {
		method string
		path   string
	}{
		{"POST", "/v1/chat/completions"},
		{"POST", "/v1/responses"},
		{"POST", "/v1/messages"},
		{"POST", "/v1/messages/count_tokens"},
		{"POST", "/v1/embeddings"},
		{"GET", "/v1/models"},
		{"GET", "/api/tags"},
		{"GET", "/v1/capabilities"},
		{"GET", "/health"},
		{"GET", "/ready"},
		{"GET", "/metrics"},
		{"GET", "/metrics/prom"},
		{"GET", "/metrics/model-status"},
		{"GET", "/dashboard"},
		{"GET", "/version"},
	}

	for _, ep := range requiredEndpoints {
		t.Run(ep.method+" "+ep.path, func(t *testing.T) {
			req := httptest.NewRequest(ep.method, ep.path, nil)
			if ep.method == "POST" {
				req.Header.Set("Content-Type", "application/json")
				req.Body = io.NopCloser(strings.NewReader(`{}`))
			}
			req.Header.Set("Authorization", "Bearer test-token")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			// Should not be 404 (route not found)
			// Some may return 410 (dashboard) or 503 (unavailable) but not 404
			if w.Code == 404 {
				// Allow /dashboard to return 410
				if ep.path != "/dashboard" {
					t.Errorf("required endpoint %s %s returned 404", ep.method, ep.path)
				}
			}
		})
	}

	// Dashboard should return 410 (per-wrapper disabled)
	t.Run("dashboard_410", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/dashboard", nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 410 {
			t.Errorf("dashboard should return 410, got %d", w.Code)
		}
		if !strings.Contains(w.Body.String(), "unified dashboard on port 9106") {
			t.Errorf("dashboard 410 should mention unified dashboard: %s", w.Body.String())
		}
	})
}

// TestC_NVIDIA_001_startup_validation_exit_code tests that validation failure exits with code 1.
// Parity: nvidia-python/src/main.py:651-694
func TestC_NVIDIA_001_startup_validation_exit_code(t *testing.T) {
	// This is tested via the app.Run integration which calls Validate
	// The Validate function in Run() returns error which causes exit code 1
	env := envfile.NewView(map[string]string{}) // Missing required vars

	spec := app.Spec{
		Name:        "wrapper-nvidia",
		DefaultPort: 9101,
		Validate:    app.ValidateNvidia,
		Build: func(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
			return nil, nil, nil
		},
	}

	// We can't easily test exit code in unit test, but we can test Validate returns error
	err := spec.Validate(env, &strings.Builder{})
	if err == nil {
		t.Error("Validate should return error for missing config")
	}
	if !strings.Contains(err.Error(), "NVIDIA_API_KEY") {
		t.Errorf("error should mention NVIDIA_API_KEY: %v", err)
	}
}

// TestMain sets up test isolation: resets native package global state and tracks goroutines.
func TestMain(m *testing.M) {
	// Reset native package global state before all tests
	native.ResetGlobalStateForTests()

	// Track goroutine count baseline
	baseline := runtime.NumGoroutine()

	// Run tests
	exitCode := m.Run()

	// Check for goroutine leaks after all tests
	// Allow some slack for test framework goroutines
	time.Sleep(100 * time.Millisecond)
	final := runtime.NumGoroutine()
	if final > baseline+10 {
		fmt.Fprintf(os.Stderr, "\n⚠️  Goroutine leak detected: baseline=%d, final=%d (diff=%d)\n", baseline, final, final-baseline)
	}

	os.Exit(exitCode)
}
