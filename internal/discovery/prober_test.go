package discovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/zap"
)

// TestProberInterpretResponse tests HTTP response interpretation
func TestProberInterpretResponse(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	config := DefaultProbeConfig("http://test", "test-key")
	prober := NewProber(config, logger)

	tests := []struct {
		name           string
		statusCode     int
		expectedStatus CapabilityStatus
		expectedResult string
		expectDefinitive bool
		minConfidence  float64
		maxConfidence  float64
	}{
		{"200_OK", 200, CapabilitySupported, "success", true, 0.8, 1.0},
		{"201_Created", 201, CapabilitySupported, "success", true, 0.8, 1.0},
		{"401_Unauthorized", 401, CapabilityUnavailable, "auth_failed", false, 0.0, 0.2},
		{"403_Forbidden", 403, CapabilityUnavailable, "auth_failed", false, 0.0, 0.2},
		{"404_NotFound", 404, CapabilityUnsupported, "not_found", true, 0.9, 1.0},
		{"405_MethodNotAllowed", 405, CapabilityUnsupported, "method_not_allowed", true, 0.9, 1.0},
		{"429_RateLimited", 429, CapabilityUnavailable, "rate_limited", false, 0.0, 0.2},
		{"500_ServerError", 500, CapabilityUnavailable, "server_error", false, 0.0, 0.2},
		{"501_NotImplemented", 501, CapabilityUnsupported, "not_implemented", true, 0.9, 1.0},
		{"502_BadGateway", 502, CapabilityUnavailable, "server_error", false, 0.0, 0.2},
		{"503_ServiceUnavailable", 503, CapabilityUnavailable, "server_error", false, 0.0, 0.2},
		{"400_Ambiguous", 400, CapabilityUnknown, "ambiguous_error", false, 0.0, 0.3},
		{"408_RequestTimeout", 408, CapabilityUnavailable, "timeout", false, 0.0, 0.2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := prober.interpretResponse("test", "chat", "", "", "/chat/completions", "OPTIONS", tt.statusCode, 100*time.Millisecond, nil)

			if result.Status != tt.expectedStatus {
				t.Errorf("Status: expected %s, got %s", tt.expectedStatus, result.Status)
			}
			if result.Result != tt.expectedResult {
				t.Errorf("Result: expected %s, got %s", tt.expectedResult, result.Result)
			}
			if result.IsDefinitive != tt.expectDefinitive {
				t.Errorf("IsDefinitive: expected %v, got %v", tt.expectDefinitive, result.IsDefinitive)
			}
			if result.Confidence < tt.minConfidence || result.Confidence > tt.maxConfidence {
				t.Errorf("Confidence %.2f not in range [%.2f, %.2f]", result.Confidence, tt.minConfidence, tt.maxConfidence)
			}
		})
	}
}

// TestProberProbeEndpoint tests actual endpoint probing
func TestProberProbeEndpoint(t *testing.T) {
	logger, _ := zap.NewDevelopment()

	tests := []struct {
		name           string
		serverCode     int
		expectedStatus CapabilityStatus
		expectedResult string
	}{
		{"OPTIONS_200", 200, CapabilitySupported, "success"},
		{"OPTIONS_404", 404, CapabilityUnsupported, "not_found"},
		{"OPTIONS_401", 401, CapabilityUnavailable, "auth_failed"},
		{"OPTIONS_500", 500, CapabilityUnavailable, "server_error"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.serverCode)
				w.Write([]byte(`{"error": "test"}`))
			}))
			defer server.Close()

			config := DefaultProbeConfig(server.URL, "test-key")
			config.ProbeBudget = 10
			prober := NewProber(config, logger)

			ctx := context.Background()
			result := prober.ProbeProtocol(ctx, "test", "chat", "", "cred-hash")

			if result.Status != tt.expectedStatus {
				t.Errorf("Status: expected %s, got %s (reason: %s)", tt.expectedStatus, result.Status, result.Reason)
			}
			if result.Result != tt.expectedResult {
				t.Errorf("Result: expected %s, got %s", tt.expectedResult, result.Result)
			}
		})
	}
}

// TestProberBudget tests probe budget enforcement
func TestProberBudget(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.Write([]byte(`{}`))
	}))
	defer server.Close()

	config := DefaultProbeConfig(server.URL, "test-key")
	config.ProbeBudget = 3
	prober := NewProber(config, logger)

	ctx := context.Background()

	// Use up budget
	for i := 0; i < 3; i++ {
		result := prober.ProbeProtocol(ctx, "test", "chat", "", "cred-hash")
		if result.Result == "budget_exhausted" {
			t.Errorf("Probe %d should not be budget exhausted", i+1)
		}
	}

	// Next probe should be budget exhausted
	result := prober.ProbeProtocol(ctx, "test", "chat", "", "cred-hash")
	if result.Result != "budget_exhausted" {
		t.Errorf("Probe 4 should be budget exhausted, got %s", result.Result)
	}

	// Reset budget
	prober.ResetBudget()
	result = prober.ProbeProtocol(ctx, "test", "chat", "", "cred-hash")
	if result.Result == "budget_exhausted" {
		t.Error("After reset, probe should not be budget exhausted")
	}
}

// TestProberDelay tests probe delay enforcement
func TestProberDelay(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.Write([]byte(`{}`))
	}))
	defer server.Close()

	config := DefaultProbeConfig(server.URL, "test-key")
	config.ProbeBudget = 10
	config.ProbeDelay = 50 * time.Millisecond
	prober := NewProber(config, logger)

	ctx := context.Background()

	start := time.Now()
	for i := 0; i < 3; i++ {
		prober.ProbeProtocol(ctx, "test", "chat", "", "cred-hash")
	}
	elapsed := time.Since(start)

	// Should have at least 2 delays of 50ms = 100ms
	if elapsed < 100*time.Millisecond {
		t.Errorf("Expected at least 100ms delay, got %v", elapsed)
	}
}

// TestCatalogFetcher tests catalog fetching
func TestCatalogFetcher(t *testing.T) {
	logger, _ := zap.NewDevelopment()

	catalogServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(200)
			w.Write([]byte(`{
				"data": [
					{
						"id": "model-a",
						"object": "model",
						"created": 1234567890,
						"owned_by": "test",
						"metadata": {
							"input_modalities": ["text"],
							"protocols": ["chat", "responses"]
						},
						"endpoints": ["/chat/completions", "/responses"]
					},
					{
						"id": "model-b",
						"object": "model",
						"created": 1234567890,
						"owned_by": "test",
						"metadata": {
							"input_modalities": ["text"],
							"protocols": ["chat"]
						},
						"endpoints": ["/chat/completions"]
					}
				]
			}`))
		} else {
			w.WriteHeader(404)
		}
	}))
	defer catalogServer.Close()

	fetcher := NewCatalogFetcher(10*time.Second, logger)
	result := fetcher.FetchCatalog(context.Background(), catalogServer.URL, "test-key")

	if result.Error != nil {
		t.Fatalf("Catalog fetch failed: %v", result.Error)
	}

	if len(result.Models) != 2 {
		t.Errorf("Expected 2 models, got %d", len(result.Models))
	}

	if !result.Models[0].SupportsChat {
		t.Error("Model-a should support chat")
	}
	if !result.Models[0].SupportsResponses {
		t.Error("Model-a should support responses")
	}
	if result.Models[0].SupportsMessages {
		t.Error("Model-a should not support messages")
	}

	if !result.Models[1].SupportsChat {
		t.Error("Model-b should support chat")
	}
	if result.Models[1].SupportsResponses {
		t.Error("Model-b should not support responses")
	}
}

// TestProberAuthenticatedProbe tests authenticated probe with minimal payload
func TestProberAuthenticatedProbe(t *testing.T) {
	logger, _ := zap.NewDevelopment()

	requestBody := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			// Read body
			buf := make([]byte, 1024)
			n, _ := r.Body.Read(buf)
			requestBody = string(buf[:n])
		}
		// Return 401 for OPTIONS/HEAD to force authenticated probe
		if r.Method == "OPTIONS" || r.Method == "HEAD" {
			w.WriteHeader(401)
		} else {
			w.WriteHeader(200)
		}
		w.Write([]byte(`{"id": "test", "object": "chat.completion"}`))
	}))
	defer server.Close()

	config := DefaultProbeConfig(server.URL, "test-key")
	config.ProbeBudget = 10
	config.RequireAuth = true
	prober := NewProber(config, logger)

	ctx := context.Background()
	result := prober.ProbeProtocol(ctx, "test", "chat", "test-model", "cred-hash")

	if result.Status != CapabilitySupported {
		t.Errorf("Expected supported, got %s: %s", result.Status, result.Reason)
	}

	if requestBody == "" {
		t.Error("Expected request body to be sent")
	} else {
		// Verify it's a minimal valid request
		if len(requestBody) > 500 {
			t.Errorf("Request body too large: %d bytes", len(requestBody))
		}
	}
}