// Parity: nvidia-python/src/main.py:4305-4618,4722-4883; nvidia-python/src/key_pool.py:438-627 | AUTH-019, AUTH-020, AUTH-040, KEYPOOL-019, KEYPOOL-020, KEYPOOL-021, KEYPOOL-022, KEYPOOL-023, KEYPOOL-025, KEYPOOL-026, KEYPOOL-029, KEYPOOL-030, KEYPOOL-050, HOT-017, NVIDIA-015, NVIDIA-016, NVIDIA-025, NVIDIA-026, NVIDIA-027, NVIDIA-030, NVIDIA-031, NVIDIA-032, TRANSLATIONS-048, STREAMING-010, STREAMING-011, STREAMING-034, RESPONSES-029, RESPONSES-030, MODEL-044, MODEL-047, CONTRACT-008, CONTRACT-013, CONTRACT-034, CONTRACT-044, CONTRACT-047
package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/pump"
)

// mockPool implements the pool interface for testing.
type mockPool struct {
	keys       []*keypool.KeyDef
	acquireErr error
	lease      *keypool.Lease
	acquireReq *keypool.AcquireReq
}

func (m *mockPool) Acquire(ctx context.Context, r keypool.AcquireReq) (*keypool.Lease, interface{}, error) {
	m.acquireReq = &r
	if m.acquireErr != nil {
		return nil, nil, m.acquireErr
	}
	if m.lease != nil {
		return m.lease, int64(0), nil
	}
	// Return a real NvidiaPool lease by creating a test pool
	return createTestLease(), int64(0), nil
}

func (m *mockPool) TotalKeys() int {
	return 1
}

// createTestLease creates a real lease from a test NvidiaPool.
func createTestLease() *keypool.Lease {
	cfg := keypool.Config{}
	set := keypool.NvidiaSettings{
		SoftLimit:    30,
		HardLimit:    40,
		QueueLimit:   60,
		MaxQueueSize: 1000,
	}
	keys := []keypool.KeyDef{{APIKey: keypool.Secret("test-key-1")}}
	pool := keypool.NewNvidia(cfg, set, keys, nil)
	ctx := context.Background()
	lease, _, _ := pool.Acquire(ctx, keypool.AcquireReq{Model: "test-model"})
	return lease
}

// newTestModel creates a model.Local for testing with embedded manifests.
func newTestModel(t *testing.T) *model.Local {
	t.Helper()
	m, err := model.NewLocal("nvidia", model.Options{})
	if err != nil {
		t.Fatalf("failed to create model.Local: %v", err)
	}
	return m
}

// TestC_KEYPOOL_022_RetryKeepsExactModelAndPayload tests that retries keep the exact model and payload,
// only changing the Authorization header.
func TestC_KEYPOOL_022_RetryKeepsExactModelAndPayload(t *testing.T) {
	pool := &mockPool{}
	mdl := newTestModel(t)

	policy := &Policy{
		Provider:            "nvidia",
		RetryMaxAttempts:    func(keyCount int) int { return 3 },
		RetryWallClockSec:   600,
		RetryHeaderDeadline: func(stream bool, body *jsonedit.Obj) time.Duration { return 0 },
		Exhausted: func(tried, max int, modelID string) *Reply {
			return &Reply{Status: 429, Header: http.Header{"Retry-After": []string{"30"}}, Body: []byte(fmt.Sprintf(`{"error":{"message":"All API keys exhausted or rate-limited for model %s","type":"rate_limit_error"}}`, modelID))}
		},
		BodyEdit:       func(obj *jsonedit.Obj, cp *model.CallPlan, pol *Policy) error { return nil },
		ForwardHeaders: func(h http.Header, targetURL string, requestPath string) http.Header { return h },
		ErrorBody:      func(status int, body []byte, surface string) (int, []byte) { return status, body },
		CompatLayer:    func(v *envfile.View) int { return 0 },
		Heartbeat:      pump.HeartbeatNone,
	}

	deps := &Deps{
		Core:    NewCore(policy, nil, nil),
		Pool:    pool,
		Model:   mdl,
		Metrics: nil,
		Env:     func(string) string { return "" },
		Tracker: httpx.NewTracker(),
	}

	transport := &mockTransport{
		responses: []mockResponse{
			{status: 429, body: `{"error":{"message":"rate limited"}}`, header: http.Header{"Retry-After": []string{"5"}}},
			{status: 200, body: `{"choices":[{"message":{"content":"hello"}}]}`, header: http.Header{}},
		},
	}

	core := NewCore(policy, deps, &http.Client{Transport: transport})

	req := &Request{
		Method: "POST",
		Path:   "/v1/chat/completions",
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   []byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`),
		Model:  "test-model",
		Stream: false,
	}

	ctx := context.Background()
	result, reply := core.Do(ctx, req)

	// Should succeed on second attempt
	if reply != nil {
		t.Fatalf("expected success, got reply: %s", string(reply.Body))
	}
	if result == nil {
		t.Fatal("expected result, got nil")
	}
	if result.Status != 200 {
		t.Fatalf("expected status 200, got %d", result.Status)
	}
	if pool.acquireReq == nil {
		t.Fatal("pool.Acquire not called")
	}
	if pool.acquireReq.Model != "test-model" {
		t.Errorf("expected model 'test-model', got '%s'", pool.acquireReq.Model)
	}

	// Verify byte-identical request bodies across retries (only Authorization differs)
	if len(transport.requestBodies) != 2 {
		t.Fatalf("expected 2 request bodies, got %d", len(transport.requestBodies))
	}
	if !bytes.Equal(transport.requestBodies[0], transport.requestBodies[1]) {
		t.Errorf("request bodies differ across retries:\n  attempt 1: %s\n  attempt 2: %s",
			string(transport.requestBodies[0]), string(transport.requestBodies[1]))
	}
}

// TestC_KEYPOOL_021_ExhaustionResponse tests that exhaustion returns 429 with Retry-After: 30.
func TestC_KEYPOOL_021_ExhaustionResponse(t *testing.T) {
	pool := &mockPool{
		acquireErr: keypool.ErrNoKey,
	}
	mdl := newTestModel(t)

	policy := &Policy{
		Provider:            "nvidia",
		RetryMaxAttempts:    func(keyCount int) int { return 3 },
		RetryWallClockSec:   600,
		RetryHeaderDeadline: func(stream bool, body *jsonedit.Obj) time.Duration { return 0 },
		Exhausted: func(tried, max int, modelID string) *Reply {
			return &Reply{Status: 429, Header: http.Header{"Retry-After": []string{"30"}}, Body: []byte(fmt.Sprintf(`{"error":{"message":"All API keys exhausted or rate-limited for model %s","type":"rate_limit_error"}}`, modelID))}
		},
		BodyEdit:       func(obj *jsonedit.Obj, cp *model.CallPlan, pol *Policy) error { return nil },
		ForwardHeaders: func(h http.Header, targetURL string, requestPath string) http.Header { return h },
		ErrorBody:      func(status int, body []byte, surface string) (int, []byte) { return status, body },
		CompatLayer:    func(v *envfile.View) int { return 0 },
		Heartbeat:      pump.HeartbeatNone,
	}

	deps := &Deps{
		Core:    NewCore(policy, nil, nil),
		Pool:    pool,
		Model:   mdl,
		Metrics: nil,
		Env:     func(string) string { return "" },
		Tracker: httpx.NewTracker(),
	}

	core := NewCore(policy, deps, &http.Client{})

	req := &Request{
		Method: "POST",
		Path:   "/v1/chat/completions",
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   []byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`),
		Model:  "test-model",
		Stream: false,
	}

	ctx := context.Background()
	result, reply := core.Do(ctx, req)

	if result != nil {
		t.Fatal("expected nil result on exhaustion")
	}
	if reply == nil {
		t.Fatal("expected reply on exhaustion")
	}
	if reply.Status != 429 {
		t.Errorf("expected status 429, got %d", reply.Status)
	}
	if retryAfter := reply.Header.Get("Retry-After"); retryAfter != "30" {
		t.Errorf("expected Retry-After: 30, got %s", retryAfter)
	}
}

// TestC_STREAMING_034_PreFirstByteFailure tests that pre-first-byte upstream failures
// return the real status, never 200.
func TestC_STREAMING_034_PreFirstByteFailure(t *testing.T) {
	testCases := []struct {
		name       string
		status     int
		body       string
		wantStatus int
	}{
		{"429 rate limited", 429, `{"error":{"message":"rate limited"}}`, 429},
		{"500 server error", 500, `{"error":{"message":"internal error"}}`, 500},
		{"401 unauthorized", 401, `{"error":{"message":"unauthorized"}}`, 401},
		{"403 forbidden", 403, `{"error":{"message":"forbidden"}}`, 403},
		{"404 not found", 404, `{"error":{"message":"not found"}}`, 404},
		{"502 bad gateway", 502, `{"error":{"message":"bad gateway"}}`, 502},
		{"503 service unavailable", 503, `{"error":{"message":"unavailable"}}`, 503},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			pool := &mockPool{}
			mdl := newTestModel(t)

			policy := &Policy{
				Provider:            "nvidia",
				RetryMaxAttempts:    func(keyCount int) int { return 1 }, // No retries
				RetryWallClockSec:   600,
				RetryHeaderDeadline: func(stream bool, body *jsonedit.Obj) time.Duration { return 0 },
				Exhausted: func(tried, max int, modelID string) *Reply {
					return &Reply{Status: 429, Header: http.Header{"Retry-After": []string{"30"}}, Body: []byte(fmt.Sprintf(`{"error":{"message":"All API keys exhausted or rate-limited for model %s","type":"rate_limit_error"}}`, modelID))}
				},
				BodyEdit:       func(obj *jsonedit.Obj, cp *model.CallPlan, pol *Policy) error { return nil },
				ForwardHeaders: func(h http.Header, targetURL string, requestPath string) http.Header { return h },
				ErrorBody:      func(status int, body []byte, surface string) (int, []byte) { return status, body },
				CompatLayer:    func(v *envfile.View) int { return 0 },
				Heartbeat:      pump.HeartbeatNone,
			}

			deps := &Deps{
				Core:    NewCore(policy, nil, nil),
				Pool:    pool,
				Model:   mdl,
				Metrics: nil,
				Env:     func(string) string { return "" },
				Tracker: httpx.NewTracker(),
			}

			core := NewCore(policy, deps, &http.Client{
				Transport: &mockTransport{
					responses: []mockResponse{
						{status: tc.status, body: tc.body, header: http.Header{}},
					},
				},
			})

			req := &Request{
				Method: "POST",
				Path:   "/v1/chat/completions",
				Header: http.Header{"Content-Type": []string{"application/json"}},
				Body:   []byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`),
				Model:  "test-model",
				Stream: false,
			}

			ctx := context.Background()
			result, reply := core.Do(ctx, req)

			if result != nil {
				t.Fatalf("expected nil result for status %d", tc.status)
			}
			if reply == nil {
				t.Fatal("expected reply")
			}
			if reply.Status != tc.wantStatus {
				t.Errorf("expected status %d, got %d", tc.wantStatus, reply.Status)
			}
			if reply.Status == 200 {
				t.Errorf("pre-first-byte failure must never return 200")
			}
		})
	}
}

// TestC_AUTH_019_CredentialsNotForwarded tests that local client credentials are never forwarded upstream.
func TestC_AUTH_019_CredentialsNotForwarded(t *testing.T) {
	pool := &mockPool{}
	mdl := newTestModel(t)

	policy := &Policy{
		Provider:            "nvidia",
		RetryMaxAttempts:    func(keyCount int) int { return 1 },
		RetryWallClockSec:   600,
		RetryHeaderDeadline: func(stream bool, body *jsonedit.Obj) time.Duration { return 0 },
		Exhausted: func(tried, max int, modelID string) *Reply {
			return &Reply{Status: 429, Header: http.Header{"Retry-After": []string{"30"}}, Body: []byte(fmt.Sprintf(`{"error":{"message":"All API keys exhausted or rate-limited for model %s","type":"rate_limit_error"}}`, modelID))}
		},
		BodyEdit: func(obj *jsonedit.Obj, cp *model.CallPlan, pol *Policy) error { return nil },
		ForwardHeaders: func(h http.Header, targetURL string, requestPath string) http.Header {
			return BuildForwardHeaders(h, nil, targetURL, requestPath)
		},
		ErrorBody:   func(status int, body []byte, surface string) (int, []byte) { return status, body },
		CompatLayer: func(v *envfile.View) int { return 0 },
		Heartbeat:   pump.HeartbeatNone,
	}

	deps := &Deps{
		Core:    NewCore(policy, nil, nil),
		Pool:    pool,
		Model:   mdl,
		Metrics: nil,
		Env:     func(string) string { return "" },
		Tracker: httpx.NewTracker(),
	}

	transport := &mockTransport{
		responses: []mockResponse{
			{status: 200, body: `{"choices":[{"message":{"content":"hello"}}]}`, header: http.Header{}},
		},
	}
	core := NewCore(policy, deps, &http.Client{Transport: transport})

	req := &Request{
		Method: "POST",
		Path:   "/v1/chat/completions",
		Header: http.Header{
			"Content-Type":    []string{"application/json"},
			"Authorization":   []string{"Bearer client-token"},
			"X-API-Key":       []string{"client-api-key"},
			"Cookie":          []string{"session=abc"},
			"X-Forwarded-For": []string{"1.2.3.4"},
		},
		Body:   []byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`),
		Model:  "test-model",
		Stream: false,
	}

	ctx := context.Background()
	_, _ = core.Do(ctx, req)

	// Check that the upstream request didn't have client credentials
	if transport.req == nil {
		t.Fatal("no upstream request captured")
	}

	// Verify Authorization is replaced with pool key (not client token)
	auth := transport.req.Header.Get("Authorization")
	if auth == "" {
		t.Error("Authorization header missing from upstream request")
	} else if auth == "Bearer client-token" {
		t.Error("client Authorization was forwarded upstream instead of pool key")
	} else if !strings.HasPrefix(auth, "Bearer ") {
		t.Errorf("Authorization header has unexpected format: %s", auth)
	}

	// Verify X-API-Key is not forwarded
	if transport.req.Header.Get("X-Api-Key") != "" {
		t.Errorf("X-API-Key was forwarded upstream: %s", transport.req.Header.Get("X-Api-Key"))
	}

	// Verify Cookie is not forwarded
	if transport.req.Header.Get("Cookie") != "" {
		t.Errorf("Cookie was forwarded upstream: %s", transport.req.Header.Get("Cookie"))
	}

	// Verify X-Forwarded-For is not forwarded
	if transport.req.Header.Get("X-Forwarded-For") != "" {
		t.Errorf("X-Forwarded-For was forwarded upstream: %s", transport.req.Header.Get("X-Forwarded-For"))
	}

	// Verify no x-forwarded-* headers are forwarded
	for key := range transport.req.Header {
		if strings.HasPrefix(strings.ToLower(key), "x-forwarded-") {
			t.Errorf("x-forwarded-* header was forwarded upstream: %s", key)
		}
	}
}

// TestC_AUTH_020_ResponseHeadersFiltered tests that upstream response headers are filtered before returning to client.
func TestC_AUTH_020_ResponseHeadersFiltered(t *testing.T) {
	pool := &mockPool{}
	mdl := newTestModel(t)

	policy := &Policy{
		Provider:            "nvidia",
		RetryMaxAttempts:    func(keyCount int) int { return 1 },
		RetryWallClockSec:   600,
		RetryHeaderDeadline: func(stream bool, body *jsonedit.Obj) time.Duration { return 0 },
		Exhausted: func(tried, max int, modelID string) *Reply {
			return &Reply{Status: 429, Header: http.Header{"Retry-After": []string{"30"}}, Body: []byte(fmt.Sprintf(`{"error":{"message":"All API keys exhausted or rate-limited for model %s","type":"rate_limit_error"}}`, modelID))}
		},
		BodyEdit:       func(obj *jsonedit.Obj, cp *model.CallPlan, pol *Policy) error { return nil },
		ForwardHeaders: func(h http.Header, targetURL string, requestPath string) http.Header { return h },
		ErrorBody:      func(status int, body []byte, surface string) (int, []byte) { return status, body },
		CompatLayer:    func(v *envfile.View) int { return 0 },
		Heartbeat:      pump.HeartbeatNone,
	}

	deps := &Deps{
		Core:    NewCore(policy, nil, nil),
		Pool:    pool,
		Model:   mdl,
		Metrics: nil,
		Env:     func(string) string { return "" },
		Tracker: httpx.NewTracker(),
	}

	core := NewCore(policy, deps, &http.Client{
		Transport: &mockTransport{
			responses: []mockResponse{
				{
					status: 200,
					body:   `{"choices":[{"message":{"content":"hello"}}]}`,
					header: http.Header{
						"Content-Type":                          []string{"application/json"},
						"Content-Length":                        []string{"100"},
						"Content-Encoding":                      []string{"gzip"},
						"Transfer-Encoding":                     []string{"chunked"},
						"Connection":                            []string{"keep-alive"},
						"Set-Cookie":                            []string{"session=xyz"},
						"X-Custom-Header":                       []string{"custom-value"},
						http.CanonicalHeaderKey("X-Request-ID"): []string{"req-123"},
					},
				},
			},
		},
	})

	req := &Request{
		Method: "POST",
		Path:   "/v1/chat/completions",
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   []byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`),
		Model:  "test-model",
		Stream: false,
	}

	ctx := context.Background()
	result, _ := core.Do(ctx, req)

	if result == nil {
		t.Fatal("expected result")
	}

	// Check that hop-by-hop headers are filtered
	forbidden := []string{"Content-Length", "Content-Encoding", "Transfer-Encoding", "Connection", "Set-Cookie"}
	for _, h := range forbidden {
		if result.Header.Get(h) != "" {
			t.Errorf("header %s should be filtered but was present: %s", h, result.Header.Get(h))
		}
	}

	// Check that custom headers are preserved
	if result.Header.Get("X-Custom-Header") != "custom-value" {
		t.Errorf("X-Custom-Header should be preserved, got: %q", result.Header.Get("X-Custom-Header"))
	}
	if result.Header.Get("X-Request-ID") != "req-123" {
		t.Errorf("X-Request-ID should be preserved, got: %q", result.Header.Get("X-Request-ID"))
	}
}

// TestC_CONTRACT_008_NativeProtocolForwarding tests that native protocol forwarding preserves unknown fields, nulls, big ints, and key order.
func TestC_CONTRACT_008_NativeProtocolForwarding(t *testing.T) {
	pool := &mockPool{}
	mdl := newTestModel(t)

	policy := &Policy{
		Provider:            "nvidia",
		RetryMaxAttempts:    func(keyCount int) int { return 1 },
		RetryWallClockSec:   600,
		RetryHeaderDeadline: func(stream bool, body *jsonedit.Obj) time.Duration { return 0 },
		Exhausted: func(tried, max int, modelID string) *Reply {
			return &Reply{Status: 429, Header: http.Header{"Retry-After": []string{"30"}}, Body: []byte(fmt.Sprintf(`{"error":{"message":"All API keys exhausted or rate-limited for model %s","type":"rate_limit_error"}}`, modelID))}
		},
		BodyEdit:       func(obj *jsonedit.Obj, cp *model.CallPlan, pol *Policy) error { return nil },
		ForwardHeaders: func(h http.Header, targetURL string, requestPath string) http.Header { return h },
		ErrorBody:      func(status int, body []byte, surface string) (int, []byte) { return status, body },
		CompatLayer:    func(v *envfile.View) int { return 0 },
		Heartbeat:      pump.HeartbeatNone,
	}

	deps := &Deps{
		Core:    NewCore(policy, nil, nil),
		Pool:    pool,
		Model:   mdl,
		Metrics: nil,
		Env:     func(string) string { return "" },
		Tracker: httpx.NewTracker(),
	}

	// Body with unknown fields, nulls, big ints
	body := []byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}],"unknown_field":"value","null_field":null,"big_int":9223372036854775807,"another_field":1.0}`)

	transport := &mockTransport{
		responses: []mockResponse{
			{status: 200, body: `{"choices":[{"message":{"content":"hello"}}]}`, header: http.Header{}},
		},
	}
	core := NewCore(policy, deps, &http.Client{Transport: transport})

	req := &Request{
		Method: "POST",
		Path:   "/v1/chat/completions",
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   body,
		Model:  "test-model",
		Stream: false,
	}

	ctx := context.Background()
	_, _ = core.Do(ctx, req)

	// Verify byte-exact forwarding: unknown fields, nulls, big ints, key order preserved
	if len(transport.requestBodies) != 1 {
		t.Fatalf("expected 1 request body, got %d", len(transport.requestBodies))
	}
	if !bytes.Equal(transport.requestBodies[0], body) {
		t.Errorf("request body not forwarded byte-exact:\n  expected: %s\n  got:      %s",
			string(body), string(transport.requestBodies[0]))
	}
}

// TestC_NVIDIA_015_RequestHeaderForwarding tests upstream request header forwarding.
func TestC_NVIDIA_015_RequestHeaderForwarding(t *testing.T) {
	pool := &mockPool{}
	mdl := newTestModel(t)

	policy := &Policy{
		Provider:            "nvidia",
		RetryMaxAttempts:    func(keyCount int) int { return 1 },
		RetryWallClockSec:   600,
		RetryHeaderDeadline: func(stream bool, body *jsonedit.Obj) time.Duration { return 0 },
		Exhausted: func(tried, max int, modelID string) *Reply {
			return &Reply{Status: 429, Header: http.Header{"Retry-After": []string{"30"}}, Body: []byte(fmt.Sprintf(`{"error":{"message":"All API keys exhausted or rate-limited for model %s","type":"rate_limit_error"}}`, modelID))}
		},
		BodyEdit: func(obj *jsonedit.Obj, cp *model.CallPlan, pol *Policy) error { return nil },
		ForwardHeaders: func(h http.Header, targetURL string, requestPath string) http.Header {
			return BuildForwardHeaders(h, nil, targetURL, requestPath)
		},
		ErrorBody:   func(status int, body []byte, surface string) (int, []byte) { return status, body },
		CompatLayer: func(v *envfile.View) int { return 0 },
		Heartbeat:   pump.HeartbeatNone,
	}

	deps := &Deps{
		Core:    NewCore(policy, nil, nil),
		Pool:    pool,
		Model:   mdl,
		Metrics: nil,
		Env:     func(string) string { return "" },
		Tracker: httpx.NewTracker(),
	}

	transport := &mockTransport{
		responses: []mockResponse{
			{status: 200, body: `{"choices":[{"message":{"content":"hello"}}]}`, header: http.Header{}},
		},
	}
	core := NewCore(policy, deps, &http.Client{Transport: transport})

	req := &Request{
		Method: "POST",
		Path:   "/v1/chat/completions",
		Header: http.Header{
			"Content-Type":      []string{"application/json"},
			"User-Agent":        []string{"test-client/1.0"},
			"X-Stainless-Lang":  []string{"go"},
			"Anthropic-Version": []string{"2023-06-01"},
			"X-Request-ID":      []string{"req-123"},
			"Accept":            []string{"application/json"},
			"Authorization":     []string{"Bearer client-token"}, // Should be replaced
		},
		Body:   []byte(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`),
		Model:  "test-model",
		Stream: false,
	}

	ctx := context.Background()
	_, _ = core.Do(ctx, req)

	// Verify upstream request headers
	if transport.req == nil {
		t.Fatal("no upstream request captured")
	}

	// 1) Client Authorization should be replaced with pool key
	auth := transport.req.Header.Get("Authorization")
	if auth == "" {
		t.Error("Authorization header missing from upstream request")
	} else if auth == "Bearer client-token" {
		t.Error("client Authorization was forwarded upstream instead of pool key")
	} else if !strings.HasPrefix(auth, "Bearer ") {
		t.Errorf("Authorization header has unexpected format: %s", auth)
	}

	// 2) Allowed headers should be forwarded
	expectedHeaders := map[string]string{
		"User-Agent":        "test-client/1.0",
		"X-Stainless-Lang":  "go",
		"Anthropic-Version": "2023-06-01",
		"X-Request-ID":      "req-123",
		"Accept":            "application/json",
	}
	for key, expectedValue := range expectedHeaders {
		actualValue := transport.req.Header.Get(key)
		if actualValue != expectedValue {
			t.Errorf("header %s: expected %q, got %q", key, expectedValue, actualValue)
		}
	}

	// 3) Hop-by-hop and local-client headers should be dropped
	forbiddenHeaders := []string{
		"X-Api-Key", "Api-Key", "Cookie", "Forwarded", "X-Real-Ip", "Via",
		"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
		"Te", "Trailer", "Trailers", "Transfer-Encoding", "Upgrade",
	}
	for _, h := range forbiddenHeaders {
		if transport.req.Header.Get(h) != "" {
			t.Errorf("forbidden header %s was forwarded: %s", h, transport.req.Header.Get(h))
		}
	}

	// 4) x-forwarded-* headers should be dropped
	for key := range transport.req.Header {
		if strings.HasPrefix(strings.ToLower(key), "x-forwarded-") {
			t.Errorf("x-forwarded-* header was forwarded upstream: %s", key)
		}
	}
}

// mockTransport is a test transport that returns predefined responses.
type mockTransport struct {
	responses     []mockResponse
	index         int
	req           *http.Request
	requestBodies [][]byte
}

type mockResponse struct {
	status int
	body   string
	header http.Header
}

func (m *mockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	m.req = req
	body, _ := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(body))
	m.requestBodies = append(m.requestBodies, body)
	if m.index >= len(m.responses) {
		return &http.Response{
			StatusCode: 500,
			Body:       io.NopCloser(bytes.NewReader([]byte(`{"error":"no more responses"}`))),
			Header:     http.Header{},
		}, nil
	}
	resp := m.responses[m.index]
	m.index++
	return &http.Response{
		StatusCode: resp.status,
		Body:       io.NopCloser(bytes.NewReader([]byte(resp.body))),
		Header:     resp.header,
	}, nil
}
