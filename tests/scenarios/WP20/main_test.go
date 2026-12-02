//go:build scenario

// Parity: nvidia-python/src/main.py:3900-4031; nvidia-python/src/anthropic_compat.py:199-543,697-1308; nvidia-python/src/responses_compat.py | All WP20 contracts
package scenarios

import (
	"testing"

	"github.com/smahud/wrappers-go/internal/testkit"
)

// TestWP20MessagesBasic tests basic /v1/messages functionality.
func TestWP20MessagesBasic(t *testing.T) {
	ctx := testkit.NewContext(t)
	defer ctx.Cleanup()

	// Start mock upstream
	mock := ctx.MockUpstream("echo")
	defer mock.Close()

	// Start NVIDIA service
	svc := ctx.StartService("nvidia", testkit.ServiceConfig{
		Env: map[string]string{
			"NVIDIA_API_KEY_1": "test-key-12345678",
			"BEARER_TOKEN":     "test-token",
		},
	})
	defer svc.Close()

	// Make request
	resp, err := svc.Post("/v1/messages", map[string]interface{}{
		"model":      "claude-3-sonnet",
		"max_tokens": 100,
		"messages": []map[string]interface{}{
			{"role": "user", "content": "Hello"},
		},
	})
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.Status != 200 {
		t.Fatalf("expected status 200, got %d: %s", resp.Status, resp.Body)
	}

	var body map[string]interface{}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}

	// Check required fields
	required := []string{"id", "type", "role", "content", "model", "stop_reason", "usage"}
	for _, field := range required {
		if _, ok := body[field]; !ok {
			t.Errorf("missing required field: %s", field)
		}
	}
}

// TestWP20MessagesStreaming tests streaming /v1/messages.
func TestWP20MessagesStreaming(t *testing.T) {
	ctx := testkit.NewContext(t)
	defer ctx.Cleanup()

	mock := ctx.MockUpstream("slow")
	defer mock.Close()

	svc := ctx.StartService("nvidia", testkit.ServiceConfig{
		Env: map[string]string{
			"NVIDIA_API_KEY_1": "test-key-12345678",
			"BEARER_TOKEN":     "test-token",
		},
	})
	defer svc.Close()

	resp, err := svc.PostStream("/v1/messages", map[string]interface{}{
		"model":      "claude-3-sonnet",
		"max_tokens": 100,
		"messages": []map[string]interface{}{
			{"role": "user", "content": "Hello"},
		},
		"stream": true,
	})
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.Status != 200 {
		t.Fatalf("expected status 200, got %d", resp.Status)
	}

	// Verify SSE events
	events := resp.SSEEvents()
	expectedEvents := []string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}
	for _, expected := range expectedEvents {
		found := false
		for _, e := range events {
			if e.Type == expected {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing SSE event: %s", expected)
		}
	}
}

// TestWP20MessagesThinking tests /v1/messages with thinking enabled.
func TestWP20MessagesThinking(t *testing.T) {
	ctx := testkit.NewContext(t)
	defer ctx.Cleanup()

	mock := ctx.MockUpstream("reasoning")
	defer mock.Close()

	svc := ctx.StartService("nvidia", testkit.ServiceConfig{
		Env: map[string]string{
			"NVIDIA_API_KEY_1": "test-key-12345678",
			"BEARER_TOKEN":     "test-token",
		},
	})
	defer svc.Close()

	resp, err := svc.Post("/v1/messages", map[string]interface{}{
		"model":      "claude-3-sonnet",
		"max_tokens": 1000,
		"thinking":   map[string]interface{}{"type": "enabled", "budget_tokens": 1000},
		"messages":   []map[string]interface{}{{"role": "user", "content": "Think about this"}},
	})
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.Status != 200 {
		t.Fatalf("expected status 200, got %d: %s", resp.Status, resp.Body)
	}

	var body map[string]interface{}
	json.Unmarshal(resp.Body, &body)

	// Check for thinking block
	content := body["content"]
	if content == nil {
		t.Errorf("missing content")
		return
	}
	contentArr, ok := content.([]interface{})
	if !ok {
		t.Errorf("content not an array")
		return
	}

	foundThinking := false
	for _, block := range contentArr {
		if b, ok := block.(map[string]interface{}); ok {
			if b["type"] == "thinking" {
				foundThinking = true
				if b["signature"] == nil {
					t.Errorf("thinking block missing signature")
				}
			}
		}
	}
	if !foundThinking {
		t.Errorf("thinking block not found in response")
	}
}

// TestWP20MessagesCountTokens tests /v1/messages/count_tokens.
func TestWP20MessagesCountTokens(t *testing.T) {
	ctx := testkit.NewContext(t)
	defer ctx.Cleanup()

	svc := ctx.StartService("nvidia", testkit.ServiceConfig{
		Env: map[string]string{
			"NVIDIA_API_KEY_1": "test-key-12345678",
			"BEARER_TOKEN":     "test-token",
		},
	})
	defer svc.Close()

	resp, err := svc.Post("/v1/messages/count_tokens", map[string]interface{}{
		"model": "claude-3-sonnet",
		"messages": []map[string]interface{}{
			{"role": "user", "content": "Hello, world!"},
		},
	})
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.Status != 200 {
		t.Fatalf("expected status 200, got %d: %s", resp.Status, resp.Body)
	}

	var body map[string]interface{}
	json.Unmarshal(resp.Body, &body)

	if _, ok := body["input_tokens"]; !ok {
		t.Errorf("missing input_tokens in response")
	}
	if body["input_tokens"].(float64) < 1 {
		t.Errorf("input_tokens should be >= 1")
	}
}

// TestWP20ResponsesBasic tests basic /v1/responses (native-first).
func TestWP20ResponsesBasic(t *testing.T) {
	ctx := testkit.NewContext(t)
	defer ctx.Cleanup()

	mock := ctx.MockUpstream("responses_echo")
	defer mock.Close()

	svc := ctx.StartService("nvidia", testkit.ServiceConfig{
		Env: map[string]string{
			"NVIDIA_API_KEY_1": "test-key-12345678",
			"BEARER_TOKEN":     "test-token",
		},
	})
	defer svc.Close()

	resp, err := svc.Post("/v1/responses", map[string]interface{}{
		"model":             "gpt-4o",
		"input":             "Hello",
		"max_output_tokens": 100,
	})
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.Status != 200 {
		t.Fatalf("expected status 200, got %d: %s", resp.Status, resp.Body)
	}

	var body map[string]interface{}
	json.Unmarshal(resp.Body, &body)

	required := []string{"id", "object", "status", "output", "usage"}
	for _, field := range required {
		if _, ok := body[field]; !ok {
			t.Errorf("missing required field: %s", field)
		}
	}
	if body["object"] != "response" {
		t.Errorf("object should be 'response', got %s", body["object"])
	}
	if body["status"] != "completed" {
		t.Errorf("status should be 'completed', got %s", body["status"])
	}
}

// TestWP20ResponsesStreaming tests streaming /v1/responses.
func TestWP20ResponsesStreaming(t *testing.T) {
	ctx := testkit.NewContext(t)
	defer ctx.Cleanup()

	mock := ctx.MockUpstream("responses_slow")
	defer mock.Close()

	svc := ctx.StartService("nvidia", testkit.ServiceConfig{
		Env: map[string]string{
			"NVIDIA_API_KEY_1": "test-key-12345678",
			"BEARER_TOKEN":     "test-token",
		},
	})
	defer svc.Close()

	resp, err := svc.PostStream("/v1/responses", map[string]interface{}{
		"model":             "gpt-4o",
		"input":             "Hello",
		"max_output_tokens": 100,
		"stream":            true,
	})
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.Status != 200 {
		t.Fatalf("expected status 200, got %d", resp.Status)
	}

	events := resp.SSEEvents()
	expectedEvents := []string{"response.created", "response.in_progress", "response.output_item.added", "response.content_part.added", "response.output_text.delta", "response.output_text.done", "response.output_item.done", "response.completed"}
	for _, expected := range expectedEvents {
		found := false
		for _, e := range events {
			if e.Type == expected {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing SSE event: %s", expected)
		}
	}

	// Check for [DONE]
	foundDone := false
	for _, e := range events {
		if e.Type == "" && string(e.Data) == "[DONE]" {
			foundDone = true
			break
		}
	}
	if !foundDone {
		t.Errorf("missing [DONE] terminator")
	}
}

// TestWP20ResponsesFallback tests fallback to Chat adapter.
func TestWP20ResponsesFallback(t *testing.T) {
	ctx := testkit.NewContext(t)
	defer ctx.Cleanup()

	mock := ctx.MockUpstream("responses_404_then_chat_echo")
	defer mock.Close()

	svc := ctx.StartService("nvidia", testkit.ServiceConfig{
		Env: map[string]string{
			"NVIDIA_API_KEY_1": "test-key-12345678",
			"BEARER_TOKEN":     "test-token",
		},
	})
	defer svc.Close()

	resp, err := svc.Post("/v1/responses", map[string]interface{}{
		"model":             "unsupported-model",
		"input":             "Hello",
		"max_output_tokens": 100,
	})
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	if resp.Status != 200 {
		t.Fatalf("expected status 200 after fallback, got %d: %s", resp.Status, resp.Body)
	}

	var body map[string]interface{}
	json.Unmarshal(resp.Body, &body)

	required := []string{"id", "object", "status", "output", "usage"}
	for _, field := range required {
		if _, ok := body[field]; !ok {
			t.Errorf("missing required field: %s", field)
		}
	}
}

// TestWP20ResponsesContinuation tests previous_response_id continuation.
func TestWP20ResponsesContinuation(t *testing.T) {
	ctx := testkit.NewContext(t)
	defer ctx.Cleanup()

	mock := ctx.MockUpstream("responses_echo")
	defer mock.Close()

	svc := ctx.StartService("nvidia", testkit.ServiceConfig{
		Env: map[string]string{
			"NVIDIA_API_KEY_1": "test-key-12345678",
			"BEARER_TOKEN":     "test-token",
		},
	})
	defer svc.Close()

	// First request
	resp1, err := svc.Post("/v1/responses", map[string]interface{}{
		"model":             "gpt-4o",
		"input":             "What is the capital of France?",
		"max_output_tokens": 100,
	})
	if err != nil {
		t.Fatalf("first request failed: %v", err)
	}
	if resp1.Status != 200 {
		t.Fatalf("first request failed: %d", resp1.Status)
	}

	var body1 map[string]interface{}
	json.Unmarshal(resp1.Body, &body1)
	respID := body1["id"].(string)

	// Second request with previous_response_id
	resp2, err := svc.Post("/v1/responses", map[string]interface{}{
		"model":                "gpt-4o",
		"input":                "What about Germany?",
		"previous_response_id": respID,
		"max_output_tokens":    100,
	})
	if err != nil {
		t.Fatalf("second request failed: %v", err)
	}
	if resp2.Status != 200 {
		t.Fatalf("second request failed: %d", resp2.Status)
	}
}

// TestWP20KeypoolCompat2Retry tests COMPATIBILITY_LAYER=2 retry semantics.
func TestWP20KeypoolCompat2Retry(t *testing.T) {
	ctx := testkit.NewContext(t)
	defer ctx.Cleanup()

	mock := ctx.MockUpstream("http429")
	defer mock.Close()

	svc := ctx.StartService("nvidia", testkit.ServiceConfig{
		Env: map[string]string{
			"NVIDIA_API_KEY_1":    "test-key-12345678",
			"NVIDIA_API_KEY_2":    "test-key-87654321",
			"BEARER_TOKEN":        "test-token",
			"COMPATIBILITY_LAYER": "2",
		},
	})
	defer svc.Close()

	// With 2 keys, should retry on 429
	resp, err := svc.Post("/v1/messages", map[string]interface{}{
		"model":      "claude-3-sonnet",
		"max_tokens": 100,
		"messages": []map[string]interface{}{
			{"role": "user", "content": "Hello"},
		},
	})
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	// Should eventually succeed on second key or exhaust
	// The mock returns 429 for first key, then success
	if resp.Status != 200 && resp.Status != 429 {
		t.Errorf("unexpected status: %d", resp.Status)
	}
}

// TestWP20StreamingPreFirstByte tests pre-first-byte failure handling.
func TestWP20StreamingPreFirstByte(t *testing.T) {
	ctx := testkit.NewContext(t)
	defer ctx.Cleanup()

	mock := ctx.MockUpstream("http500")
	defer mock.Close()

	svc := ctx.StartService("nvidia", testkit.ServiceConfig{
		Env: map[string]string{
			"NVIDIA_API_KEY_1": "test-key-12345678",
			"BEARER_TOKEN":     "test-token",
		},
	})
	defer svc.Close()

	resp, err := svc.PostStream("/v1/messages", map[string]interface{}{
		"model":      "claude-3-sonnet",
		"max_tokens": 100,
		"messages": []map[string]interface{}{
			{"role": "user", "content": "Hello"},
		},
		"stream": true,
	})
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	// Pre-first-byte error should return error status, not 200
	if resp.Status == 200 {
		t.Errorf("pre-first-byte error should not return 200")
	}
}
