package discovery

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// ProbeResult represents the result of a protocol probe
type ProbeResult struct {
	Protocol       string
	Status         CapabilityStatus
	Source         string        // catalog, probe, metadata
	Scope          string        // provider, model, credential
	Result         string        // success, failed, timeout, error, not_found, method_not_allowed, not_implemented
	Reason         string
	Confidence     float64       // 0.0 - 1.0
	HTTPStatus     int
	ResponseTime   time.Duration
	Endpoint       string
	Headers        map[string]string
	IsDefinitive   bool          // true if this is a definitive unsupported (404/405/501)
	Error          error
}

// ProbeConfig holds configuration for probing
type ProbeConfig struct {
	BaseURL           string
	APIKey            string
	Timeout           time.Duration
	ProbeBudget       int         // Max probes per discovery cycle
	ProbeDelay        time.Duration // Delay between probes
	AllowedEndpoints  []string    // Endpoints to probe
	RequireAuth       bool        // Whether to use auth for probes
}

// DefaultProbeConfig returns sensible defaults for probing
func DefaultProbeConfig(baseURL, apiKey string) *ProbeConfig {
	return &ProbeConfig{
		BaseURL:          baseURL,
		APIKey:           apiKey,
		Timeout:          10 * time.Second,
		ProbeBudget:      3,  // Max 3 probes per protocol per discovery
		ProbeDelay:       100 * time.Millisecond,
		AllowedEndpoints: []string{"/chat/completions", "/responses", "/messages"},
		RequireAuth:      true,
	}
}

// Prober handles safe, budgeted protocol probing
type Prober struct {
	client       *http.Client
	config       *ProbeConfig
	logger       *zap.Logger
	mu           sync.Mutex
	probesUsed   int
	probeBudget  int
}

// NewProber creates a new protocol prober
func NewProber(config *ProbeConfig, logger *zap.Logger) *Prober {
	client := &http.Client{
		Timeout: config.Timeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
			},
			MaxIdleConns:        10,
			MaxIdleConnsPerHost: 5,
			IdleConnTimeout:     30 * time.Second,
		},
	}

	return &Prober{
		client:      client,
		config:      config,
		logger:      logger.Named("prober"),
		probeBudget: config.ProbeBudget,
	}
}

// ProbeProtocol performs safe non-generation endpoint checks for a protocol
func (p *Prober) ProbeProtocol(ctx context.Context, provider, protocol, model, credentialHash string) *ProbeResult {
	// Check budget
	p.mu.Lock()
	if p.probesUsed >= p.probeBudget {
		p.mu.Unlock()
		return &ProbeResult{
			Protocol:     protocol,
			Status:       CapabilityUnknown,
			Source:       "probe",
			Scope:        "provider",
			Result:       "budget_exhausted",
			Reason:       "Probe budget exhausted for this cycle",
			Confidence:   0.0,
			IsDefinitive: false,
		}
	}
	p.probesUsed++
	p.mu.Unlock()

	// Delay between probes
	select {
	case <-ctx.Done():
		return &ProbeResult{
			Protocol:     protocol,
			Status:       CapabilityUnknown,
			Source:       "probe",
			Scope:        "provider",
			Result:       "timeout",
			Reason:       "Context cancelled",
			Confidence:   0.0,
			IsDefinitive: false,
		}
	case <-time.After(p.config.ProbeDelay):
	}

	endpoint := p.getEndpointForProtocol(protocol)
	if endpoint == "" {
		return &ProbeResult{
			Protocol:     protocol,
			Status:       CapabilityUnsupported,
			Source:       "probe",
			Scope:        "provider",
			Result:       "not_supported",
			Reason:       "No endpoint defined for protocol",
			Confidence:   1.0,
			IsDefinitive: true,
		}
	}

	// Try OPTIONS first (safe, no side effects)
	result := p.probeEndpoint(ctx, "OPTIONS", endpoint, provider, protocol, model, credentialHash)
	if result.IsDefinitive {
		return result
	}

	// If OPTIONS not definitive, try HEAD
	result = p.probeEndpoint(ctx, "HEAD", endpoint, provider, protocol, model, credentialHash)
	if result.IsDefinitive {
		return result
	}

	// If still not definitive and auth is available, try authenticated probe with minimal payload
	if p.config.RequireAuth && p.config.APIKey != "" {
		result = p.probeAuthenticated(ctx, endpoint, provider, protocol, model, credentialHash)
	}

	return result
}

// probeEndpoint performs a single endpoint probe with the given method
func (p *Prober) probeEndpoint(ctx context.Context, method, endpoint, provider, protocol, model, credentialHash string) *ProbeResult {
	start := time.Now()
	url := strings.TrimSuffix(p.config.BaseURL, "/") + endpoint

	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return &ProbeResult{
			Protocol:     protocol,
			Status:       CapabilityUnknown,
			Source:       "probe",
			Scope:        "provider",
			Result:       "error",
			Reason:       fmt.Sprintf("Failed to create request: %v", err),
			Confidence:   0.0,
			HTTPStatus:   0,
			ResponseTime: time.Since(start),
			Endpoint:     endpoint,
			IsDefinitive: false,
		}
	}

	req.Header.Set("User-Agent", "wrappers-go-discovery/1.0")
	req.Header.Set("Accept", "application/json")

	// Add auth if available
	if p.config.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.config.APIKey)
	}

	resp, err := p.client.Do(req)
	responseTime := time.Since(start)

	if err != nil {
		return &ProbeResult{
			Protocol:     protocol,
			Status:       CapabilityUnknown,
			Source:       "probe",
			Scope:        "provider",
			Result:       "timeout",
			Reason:       fmt.Sprintf("Request failed: %v", err),
			Confidence:   0.1,
			HTTPStatus:   0,
			ResponseTime: responseTime,
			Endpoint:     endpoint,
			IsDefinitive: false,
		}
	}
	defer resp.Body.Close()

	// Extract headers
	headers := make(map[string]string)
	for k, v := range resp.Header {
		if len(v) > 0 {
			headers[k] = v[0]
		}
	}

	return p.interpretResponse(provider, protocol, model, credentialHash, endpoint, method, resp.StatusCode, responseTime, headers)
}

// probeAuthenticated performs an authenticated probe with minimal valid payload
func (p *Prober) probeAuthenticated(ctx context.Context, endpoint, provider, protocol, model, credentialHash string) *ProbeResult {
	start := time.Now()
	url := strings.TrimSuffix(p.config.BaseURL, "/") + endpoint

	// Build minimal valid request for the protocol
	var body string
	switch protocol {
	case "chat":
		body = `{"model":"` + model + `","messages":[{"role":"user","content":"ping"}],"max_tokens":1,"stream":false}`
	case "responses":
		body = `{"model":"` + model + `","input":"ping","max_output_tokens":1}`
	case "messages":
		body = `{"model":"` + model + `","messages":[{"role":"user","content":"ping"}],"max_tokens":1}`
	default:
		body = `{}`
	}

	req, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(body))
	if err != nil {
		return &ProbeResult{
			Protocol:     protocol,
			Status:       CapabilityUnknown,
			Source:       "probe",
			Scope:        "credential",
			Result:       "error",
			Reason:       fmt.Sprintf("Failed to create request: %v", err),
			Confidence:   0.0,
			HTTPStatus:   0,
			ResponseTime: time.Since(start),
			Endpoint:     endpoint,
			IsDefinitive: false,
		}
	}

	req.Header.Set("User-Agent", "wrappers-go-discovery/1.0")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.config.APIKey)

	resp, err := p.client.Do(req)
	responseTime := time.Since(start)

	if err != nil {
		return &ProbeResult{
			Protocol:     protocol,
			Status:       CapabilityUnknown,
			Source:       "probe",
			Scope:        "credential",
			Result:       "timeout",
			Reason:       fmt.Sprintf("Request failed: %v", err),
			Confidence:   0.1,
			HTTPStatus:   0,
			ResponseTime: responseTime,
			Endpoint:     endpoint,
			IsDefinitive: false,
		}
	}
	defer resp.Body.Close()

	headers := make(map[string]string)
	for k, v := range resp.Header {
		if len(v) > 0 {
			headers[k] = v[0]
		}
	}

	return p.interpretResponse(provider, protocol, model, credentialHash, endpoint, "POST", resp.StatusCode, responseTime, headers)
}

// interpretResponse interprets HTTP response into capability status
func (p *Prober) interpretResponse(provider, protocol, model, credentialHash, endpoint, method string, statusCode int, responseTime time.Duration, headers map[string]string) *ProbeResult {
	result := &ProbeResult{
		Protocol:     protocol,
		Source:       "probe",
		Scope:        "provider",
		HTTPStatus:   statusCode,
		ResponseTime: responseTime,
		Endpoint:     endpoint,
		Headers:      headers,
		IsDefinitive: false,
	}

	// Adjust scope based on model/credential
	if model != "" {
		result.Scope = "model"
	}
	if credentialHash != "" {
		result.Scope = "credential"
	}

	switch statusCode {
	case 200, 201, 202:
		result.Status = CapabilitySupported
		result.Result = "success"
		result.Reason = fmt.Sprintf("%s %s returned %d", method, endpoint, statusCode)
		result.Confidence = 0.9
		result.IsDefinitive = true

	case 401, 403:
		// Auth issues ≠ unsupported
		result.Status = CapabilityUnavailable
		result.Result = "auth_failed"
		result.Reason = fmt.Sprintf("%s %s returned %d (auth issue)", method, endpoint, statusCode)
		result.Confidence = 0.1
		result.IsDefinitive = false

	case 404:
		// Route not found = definitive unsupported
		result.Status = CapabilityUnsupported
		result.Result = "not_found"
		result.Reason = fmt.Sprintf("%s %s returned 404 (route not found)", method, endpoint)
		result.Confidence = 0.95
		result.IsDefinitive = true

	case 405:
		// Method not allowed = definitive unsupported
		result.Status = CapabilityUnsupported
		result.Result = "method_not_allowed"
		result.Reason = fmt.Sprintf("%s %s returned 405 (method not allowed)", method, endpoint)
		result.Confidence = 0.95
		result.IsDefinitive = true

	case 408, 429:
		// Request timeout / Rate limited ≠ unsupported
		if statusCode == 408 {
			result.Status = CapabilityUnavailable
			result.Result = "timeout"
			result.Reason = fmt.Sprintf("%s %s returned 408 (request timeout)", method, endpoint)
		} else {
			result.Status = CapabilityUnavailable
			result.Result = "rate_limited"
			result.Reason = fmt.Sprintf("%s %s returned 429 (rate limited)", method, endpoint)
		}
		result.Confidence = 0.1
		result.IsDefinitive = false

	case 500, 501, 502, 503, 504:
		// 501 = not implemented = definitive unsupported
		// Other 5xx = temporary unavailable
		if statusCode == 501 {
			result.Status = CapabilityUnsupported
			result.Result = "not_implemented"
			result.Reason = fmt.Sprintf("%s %s returned 501 (not implemented)", method, endpoint)
			result.Confidence = 0.95
			result.IsDefinitive = true
		} else {
			result.Status = CapabilityUnavailable
			result.Result = "server_error"
			result.Reason = fmt.Sprintf("%s %s returned %d (server error)", method, endpoint, statusCode)
			result.Confidence = 0.1
			result.IsDefinitive = false
		}

	case 400:
		// Ambiguous 400 - check if it's model-specific or auth
		// Could be "model not found" or "invalid request"
		// Treat as unknown, not unsupported
		result.Status = CapabilityUnknown
		result.Result = "ambiguous_error"
		result.Reason = fmt.Sprintf("%s %s returned 400 (ambiguous)", method, endpoint)
		result.Confidence = 0.2
		result.IsDefinitive = false

	default:
		result.Status = CapabilityUnknown
		result.Result = "unexpected_status"
		result.Reason = fmt.Sprintf("%s %s returned %d", method, endpoint, statusCode)
		result.Confidence = 0.1
		result.IsDefinitive = false
	}

	return result
}

// getEndpointForProtocol returns the endpoint path for a protocol
func (p *Prober) getEndpointForProtocol(protocol string) string {
	switch protocol {
	case "chat":
		return "/chat/completions"
	case "responses":
		return "/responses"
	case "messages":
		return "/messages"
	default:
		return ""
	}
}

// ResetBudget resets the probe budget for a new discovery cycle
func (p *Prober) ResetBudget() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.probesUsed = 0
}

// GetBudgetStatus returns current budget usage
func (p *Prober) GetBudgetStatus() (used, budget int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.probesUsed, p.probeBudget
}

// CatalogFetcher fetches provider model catalogs
type CatalogFetcher struct {
	client *http.Client
	logger *zap.Logger
}

// NewCatalogFetcher creates a new catalog fetcher
func NewCatalogFetcher(timeout time.Duration, logger *zap.Logger) *CatalogFetcher {
	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
			},
			MaxIdleConns:        10,
			MaxIdleConnsPerHost: 5,
			IdleConnTimeout:     30 * time.Second,
		},
	}

	return &CatalogFetcher{
		client: client,
		logger: logger.Named("catalog"),
	}
}

// CatalogResult represents a fetched model catalog
type CatalogResult struct {
	Provider       string
	Models         []CatalogModel
	Source         string
	Timestamp      time.Time
	Error          error
}

// CatalogModel represents a model from the catalog
type CatalogModel struct {
	ID             string                 `json:"id"`
	Object         string                 `json:"object"`
	Created        int64                  `json:"created"`
	OwnedBy        string                 `json:"owned_by"`
	Metadata       map[string]interface{} `json:"metadata,omitempty"`
	Capabilities   []string               `json:"capabilities,omitempty"`
	Endpoints      []string               `json:"endpoints,omitempty"`
	SupportsChat   bool                   `json:"supports_chat"`
	SupportsResponses bool                `json:"supports_responses"`
	SupportsMessages  bool               `json:"supports_messages"`
}

// FetchCatalog fetches the model catalog from a provider
func (cf *CatalogFetcher) FetchCatalog(ctx context.Context, baseURL, apiKey string) *CatalogResult {
	url := strings.TrimSuffix(baseURL, "/") + "/models"

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return &CatalogResult{
			Provider:  "",
			Source:    "catalog",
			Timestamp: time.Now(),
			Error:     err,
		}
	}

	req.Header.Set("User-Agent", "wrappers-go-discovery/1.0")
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := cf.client.Do(req)
	if err != nil {
		return &CatalogResult{
			Provider:  "",
			Source:    "catalog",
			Timestamp: time.Now(),
			Error:     err,
		}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return &CatalogResult{
			Provider:  "",
			Source:    "catalog",
			Timestamp: time.Now(),
			Error:     fmt.Errorf("catalog fetch failed with status %d", resp.StatusCode),
		}
	}

	var result struct {
		Data []CatalogModel `json:"data"`
	}

	// Parse response
	decoder := json.NewDecoder(resp.Body)
	if err := decoder.Decode(&result); err != nil {
		return &CatalogResult{
			Provider:  "",
			Source:    "catalog",
			Timestamp: time.Now(),
			Error:     err,
		}
	}

	// Infer capabilities from metadata
	for i := range result.Data {
		cf.inferCapabilities(&result.Data[i])
	}

	return &CatalogResult{
		Provider:  "",
		Models:    result.Data,
		Source:    "catalog",
		Timestamp: time.Now(),
		Error:     nil,
	}
}

// inferCapabilities infers protocol capabilities from model metadata
func (cf *CatalogFetcher) inferCapabilities(model *CatalogModel) {
	supportsChat := false
	supportsResponses := false
	supportsMessages := false

	// Check endpoints
	for _, ep := range model.Endpoints {
		switch ep {
		case "/chat/completions", "/v1/chat/completions":
			supportsChat = true
		case "/responses", "/v1/responses":
			supportsResponses = true
		case "/messages", "/v1/messages":
			supportsMessages = true
		}
	}

	// Check capabilities array
	for _, cap := range model.Capabilities {
		switch strings.ToLower(cap) {
		case "chat", "chat_completions", "completions":
			supportsChat = true
		case "responses", "responses_api":
			supportsResponses = true
		case "messages", "anthropic_messages", "messages_api":
			supportsMessages = true
		}
	}

	// Check metadata
	if meta := model.Metadata; meta != nil {
		// Check for explicit protocol support FIRST (most authoritative)
		hasExplicitProtocols := false
		if protocols, ok := meta["protocols"].([]interface{}); ok && len(protocols) > 0 {
			hasExplicitProtocols = true
			for _, p := range protocols {
				switch strings.ToLower(fmt.Sprintf("%v", p)) {
				case "chat", "chat_completions":
					supportsChat = true
				case "responses":
					supportsResponses = true
				case "messages", "anthropic":
					supportsMessages = true
				}
			}
		}

		// Only infer from input_modalities if no explicit protocols specified
		if !hasExplicitProtocols {
			if mods, ok := meta["input_modalities"].([]interface{}); ok {
				for _, mod := range mods {
					if mod == "text" {
						// Text modality implies chat support at minimum
						supportsChat = true
						// Don't assume responses/messages from text modality alone
						break
					}
				}
			}
			if _, ok := meta["supports_tools"].(bool); ok {
				supportsChat = true
				// Don't assume responses/messages from tools alone
			}
		}
	}

	model.SupportsChat = supportsChat
	model.SupportsResponses = supportsResponses
	model.SupportsMessages = supportsMessages
}