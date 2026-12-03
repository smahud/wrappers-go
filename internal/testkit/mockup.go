// Parity: tests/e2e_runtime/mock_upstream.py | DEPLOY-007, WP02
package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

// Mode represents a mock upstream mode.
type Mode string

const (
	ModeNormal          Mode = "normal"
	ModeHealthOK        Mode = "health_ok"
	ModeReadyOK         Mode = "ready_ok"
	ModeHTTP500         Mode = "http500"
	ModeHTTP429         Mode = "http429"
	ModeHTTP429Once     Mode = "http429once"
	ModeError           Mode = "error"
	ModeEmpty           Mode = "empty"
	ModeReasoning       Mode = "reasoning"
	ModeReasoningOnly   Mode = "reasoning_only"
	ModeTools           Mode = "tools"
	ModeAbrupt          Mode = "abrupt"
	ModeSlow            Mode = "slow"
	ModeMidstreamError  Mode = "midstream_error"
	ModeBigChunk        Mode = "bigchunk"
	ModeByteSplit       Mode = "bytesplit"
	ModeComments        Mode = "comments"
	ModeDupFinish       Mode = "dupfinish"
	ModeNullContent     Mode = "nullcontent"
	ModeEmptyChoices    Mode = "emptychoices"
	ModeToolNoID        Mode = "toolnoid"
	ModeLongTool        Mode = "longtool"
	ModeUnicode         Mode = "unicode"
	ModeKeepalive       Mode = "keepalive"
	ModeNoFinish        Mode = "nofinish"
	ModeUsageAfter      Mode = "usage_after"
	ModeNoTerminator    Mode = "noterminator"
	ModeCRLF            Mode = "crlf"
	ModeNoSpace         Mode = "nospace"
	ModeSoak            Mode = "soak"
	ModeResponsesStream Mode = "responses_stream"
)

// MockUpstream is a controllable HTTP server that mimics upstream provider behavior.
type MockUpstream struct {
	mu       sync.Mutex
	modes    map[string]Mode
	handler  http.Handler
	server   *httptest.Server
	requests []MockRequest
}

// MockRequest captures an inbound request for verification.
type MockRequest struct {
	Method  string
	Path    string
	Headers http.Header
	Body    []byte
	KeyHash string
	Time    time.Time
}

// NewMockUpstream creates a new mock upstream server.
func NewMockUpstream(t TestingT) *MockUpstream {
	m := &MockUpstream{
		modes: make(map[string]Mode),
	}
	m.handler = http.HandlerFunc(m.handle)
	m.server = httptest.NewServer(m.handler)
	return m
}

// TestingT is the interface needed from *testing.T.
type TestingT interface {
	Helper()
	Fatalf(format string, args ...interface{})
}

// URL returns the base URL of the mock server.
func (m *MockUpstream) URL() string {
	return m.server.URL
}

// Handler returns the HTTP handler for embedding in other test servers.
func (m *MockUpstream) Handler() http.Handler {
	return m.handler
}

// SetMode sets the response mode for a given path prefix.
func (m *MockUpstream) SetMode(pathPrefix string, mode Mode) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.modes[pathPrefix] = mode
}

// GetRequests returns all recorded requests.
func (m *MockUpstream) GetRequests() []MockRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	reqs := make([]MockRequest, len(m.requests))
	copy(reqs, m.requests)
	return reqs
}

// Close shuts down the mock server.
func (m *MockUpstream) Close() {
	m.server.Close()
}

func (m *MockUpstream) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body.Close()

	// Record request
	keyHash := ""
	if auth := r.Header.Get("Authorization"); auth != "" {
		// Simple hash for key identification
		keyHash = fmt.Sprintf("%x", auth)[:12]
	}

	m.mu.Lock()
	m.requests = append(m.requests, MockRequest{
		Method:  r.Method,
		Path:    r.URL.Path,
		Headers: r.Header.Clone(),
		Body:    body,
		KeyHash: keyHash,
		Time:    time.Now(),
	})

	// Determine mode based on path (while holding lock to avoid race with SetMode)
	mode := ModeNormal
	for prefix, m := range m.modes {
		if len(r.URL.Path) >= len(prefix) && r.URL.Path[:len(prefix)] == prefix {
			mode = m
			break
		}
	}
	// Default to path-specific mode
	if mode == ModeNormal {
		switch r.URL.Path {
		case "/health":
			mode = ModeHealthOK
		case "/ready":
			mode = ModeReadyOK
		case "/v1/chat/completions":
			mode = ModeNormal
		case "/v1/messages":
			mode = ModeNormal
		case "/v1/responses":
			mode = ModeResponsesStream
		}
	}
	m.mu.Unlock()

	m.respond(w, r, mode)
}

func (m *MockUpstream) respond(w http.ResponseWriter, r *http.Request, mode Mode) {
	switch mode {
	case ModeHealthOK:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":     "ok",
			"version":    "test",
			"git_commit": "abc123",
			"pid":        12345,
		})

	case ModeReadyOK:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"ready": true,
		})

	case ModeHTTP500:
		w.WriteHeader(500)
		w.Write([]byte("Internal Server Error"))

	case ModeHTTP429:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(429)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"error": map[string]interface{}{
				"message": "Rate limit exceeded",
				"type":    "rate_limit",
			},
		})

	case ModeResponsesStream:
		m.respondResponsesStream(w, r)

	default:
		m.respondChatStream(w, r)
	}
}

func (m *MockUpstream) respondChatStream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(200)

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", 500)
		return
	}

	// Send a few SSE frames
	frames := []string{
		`data: {"id":"test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"Hello"},"finish_reason":null}]}` + "\n\n",
		`data: {"id":"test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":" World"},"finish_reason":null}]}` + "\n\n",
		`data: {"id":"test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n",
		`data: [DONE]` + "\n\n",
	}

	for _, frame := range frames {
		select {
		case <-r.Context().Done():
			return
		default:
			w.Write([]byte(frame))
			flusher.Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func (m *MockUpstream) respondResponsesStream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(200)

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", 500)
		return
	}

	frames := []string{
		`data: {"type":"response.created","response":{"id":"resp_test","status":"in_progress"}}` + "\n\n",
		`data: {"type":"response.output_text.delta","delta":"Hello"}` + "\n\n",
		`data: {"type":"response.output_text.delta","delta":" World"}` + "\n\n",
		`data: {"type":"response.completed","response":{"id":"resp_test","status":"completed"}}` + "\n\n",
		`data: [DONE]` + "\n\n",
	}

	for _, frame := range frames {
		select {
		case <-r.Context().Done():
			return
		default:
			w.Write([]byte(frame))
			flusher.Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// ContextKey is used for storing mock upstream in context.
type ContextKey string

const MockUpstreamKey ContextKey = "mock_upstream"

// WithMockUpstream returns a context with the mock upstream attached.
func WithMockUpstream(ctx context.Context, m *MockUpstream) context.Context {
	return context.WithValue(ctx, MockUpstreamKey, m)
}

// MockUpstreamFromContext retrieves the mock upstream from context.
func MockUpstreamFromContext(ctx context.Context) (*MockUpstream, bool) {
	m, ok := ctx.Value(MockUpstreamKey).(*MockUpstream)
	return m, ok
}
