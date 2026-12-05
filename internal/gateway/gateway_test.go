// Parity: nvidia-python/src/main.py:1619-1631,2810-2897 | CONTRACT-002, DEPLOY-032, AUTH-029
package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExtractProviderFromRequest(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantPrefix string
		wantModel  string
	}{
		{
			name:       "nvidia model with double prefix",
			body:       `{"model": "nvidia/nvidia/nemotron-3-ultra-550b-a55b", "messages": []}`,
			wantPrefix: "nvidia",
			wantModel:  "nvidia/nemotron-3-ultra-550b-a55b",
		},
		{
			name:       "openrouter model with nvidia upstream",
			body:       `{"model": "openrouter/nvidia/nemotron-3-ultra-550b-a55b:free", "messages": []}`,
			wantPrefix: "openrouter",
			wantModel:  "nvidia/nemotron-3-ultra-550b-a55b:free",
		},
		{
			name:       "nous model",
			body:       `{"model": "nous/some-model", "messages": []}`,
			wantPrefix: "nous",
			wantModel:  "some-model",
		},
		{
			name:       "unknown prefix",
			body:       `{"model": "unknown/model", "messages": []}`,
			wantPrefix: "",
			wantModel:  "",
		},
		{
			name:       "no model field",
			body:       `{"messages": []}`,
			wantPrefix: "",
			wantModel:  "",
		},
		{
			name:       "empty model",
			body:       `{"model": "", "messages": []}`,
			wantPrefix: "",
			wantModel:  "",
		},
		{
			name:       "malformed json",
			body:       `{"model": "nvidia/test"`,
			wantPrefix: "",
			wantModel:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")

			// Create a minimal gateway with all three providers
			providers := map[string]*ProviderHandler{
				"nvidia":     {Prefix: "nvidia"},
				"nous":       {Prefix: "nous"},
				"openrouter": {Prefix: "openrouter"},
			}
			g := &Gateway{provider: providers}

			prefix, newBody := g.extractProviderFromRequest(req)
			if prefix != tt.wantPrefix {
				t.Errorf("prefix = %q, want %q", prefix, tt.wantPrefix)
			}
			if tt.wantPrefix != "" && newBody != nil {
				var obj map[string]interface{}
				if err := json.Unmarshal(newBody, &obj); err != nil {
					t.Errorf("failed to unmarshal new body: %v", err)
				} else if model, ok := obj["model"].(string); ok {
					if model != tt.wantModel {
						t.Errorf("model = %q, want %q", model, tt.wantModel)
					}
				} else {
					t.Errorf("model field not found or not string in new body")
				}
			}
		})
	}
}

func TestPrefixParsing(t *testing.T) {
	tests := []struct {
		model      string
		wantPrefix string
		wantRest   string
		wantFound  bool
	}{
		{"nvidia/nemotron-3-ultra", "nvidia", "nemotron-3-ultra", true},
		{"nvidia/nvidia/nemotron-3-ultra", "nvidia", "nvidia/nemotron-3-ultra", true},
		{"openrouter/nvidia/nemotron-3-ultra:free", "openrouter", "nvidia/nemotron-3-ultra:free", true},
		{"nous/model", "nous", "model", true},
		{"unknown/model", "", "", false},
		{"nvidia", "", "", false},
		{"", "", "", false},
	}

	providers := map[string]*ProviderHandler{
		"nvidia":     {Prefix: "nvidia"},
		"nous":       {Prefix: "nous"},
		"openrouter": {Prefix: "openrouter"},
	}
	g := &Gateway{provider: providers}

	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			body := `{"model": "` + tt.model + `", "messages": []}`
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
			req.Header.Set("Content-Type", "application/json")

			prefix, newBody := g.extractProviderFromRequest(req)
			if (prefix != "") != tt.wantFound {
				t.Errorf("found = %v, want %v", prefix != "", tt.wantFound)
			}
			if tt.wantFound {
				if prefix != tt.wantPrefix {
					t.Errorf("prefix = %q, want %q", prefix, tt.wantPrefix)
				}
				if newBody != nil {
					var obj map[string]interface{}
					if err := json.Unmarshal(newBody, &obj); err != nil {
						t.Errorf("failed to unmarshal: %v", err)
					} else if model, ok := obj["model"].(string); ok {
						if model != tt.wantRest {
							t.Errorf("model = %q, want %q", model, tt.wantRest)
						}
					}
				}
			}
		})
	}
}

func TestPrefixSplit(t *testing.T) {
	// Test the prefix splitting logic used in extractProviderFromRequest
	// Note: splitN always splits on "/" if present; provider validation happens later
	tests := []struct {
		model      string
		wantPrefix string
		wantRest   string
		wantParts  int
	}{
		{"nvidia/nemotron-3-ultra", "nvidia", "nemotron-3-ultra", 2},
		{"nvidia/nvidia/nemotron-3-ultra", "nvidia", "nvidia/nemotron-3-ultra", 2},
		{"openrouter/nvidia/nemotron-3-ultra:free", "openrouter", "nvidia/nemotron-3-ultra:free", 2},
		{"nous/model", "nous", "model", 2},
		{"unknown/model", "unknown", "model", 2}, // splitN splits on "/" regardless
		{"nvidia", "nvidia", "", 1},
		{"", "", "", 1},
	}

	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			parts := splitN(tt.model, "/", 2)
			if len(parts) != tt.wantParts {
				t.Errorf("parts = %v, want %v", len(parts), tt.wantParts)
			}
			if len(parts) > 0 && parts[0] != tt.wantPrefix {
				t.Errorf("prefix = %q, want %q", parts[0], tt.wantPrefix)
			}
			if len(parts) > 1 && parts[1] != tt.wantRest {
				t.Errorf("rest = %q, want %q", parts[1], tt.wantRest)
			}
		})
	}
}

func splitN(s, sep string, n int) []string {
	result := []string{}
	start := 0
	for i := 0; i < n-1; i++ {
		idx := -1
		for j := start; j <= len(s)-len(sep); j++ {
			if s[j:j+len(sep)] == sep {
				idx = j
				break
			}
		}
		if idx == -1 {
			result = append(result, s[start:])
			return result
		}
		result = append(result, s[start:idx])
		start = idx + len(sep)
	}
	result = append(result, s[start:])
	return result
}
