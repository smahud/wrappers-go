package streaming

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestChatCompletionsEmitter_BasicText(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	var buf bytes.Buffer

	emitter := NewChatCompletionsEmitter(&ChatEmitterConfig{
		Writer:       &buf,
		Flusher:      nil,
		Logger:       logger,
		ChunkID:      "chatcmpl-test",
		Model:        "gpt-4",
		IncludeUsage: false,
	})

	err := emitter.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	// Emit text delta
	err = emitter.EmitTextDelta("Hello")
	if err != nil {
		t.Fatalf("EmitTextDelta error: %v", err)
	}

	err = emitter.EmitTextDelta(" world")
	if err != nil {
		t.Fatalf("EmitTextDelta error: %v", err)
	}

	// Emit finish
	err = emitter.EmitFinishReason("stop")
	if err != nil {
		t.Fatalf("EmitFinishReason error: %v", err)
	}

	err = emitter.Close()
	if err != nil {
		t.Fatalf("Close error: %v", err)
	}

	output := buf.String()
	t.Logf("Output:\n%s", output)

	// Verify output contains expected frames
	frames := strings.Split(strings.TrimSpace(output), "\n\n")
	if len(frames) < 3 {
		t.Fatalf("Expected at least 3 frames (2 text + finish + DONE), got %d", len(frames))
	}

	// First frame should have role
	if !strings.Contains(frames[0], "\"role\":\"assistant\"") && !strings.Contains(frames[0], "\"role\": \"assistant\"") {
		t.Errorf("First frame should have role: %s", frames[0])
	}

	// Should have content deltas
	foundHello := false
	foundWorld := false
	foundFinish := false
	foundDone := false

	for _, frame := range frames {
		if strings.Contains(frame, "Hello") {
			foundHello = true
		}
		if strings.Contains(frame, "world") {
			foundWorld = true
		}
		if strings.Contains(frame, "\"finish_reason\":\"stop\"") || strings.Contains(frame, "\"finish_reason\": \"stop\"") {
			foundFinish = true
		}
		if strings.Contains(frame, "[DONE]") {
			foundDone = true
		}
	}

	if !foundHello {
		t.Error("Expected 'Hello' in output")
	}
	if !foundWorld {
		t.Error("Expected 'world' in output")
	}
	if !foundFinish {
		t.Error("Expected finish_reason=stop in output")
	}
	if !foundDone {
		t.Error("Expected [DONE] terminator in output")
	}
}

func TestChatCompletionsEmitter_ToolCalls(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	var buf bytes.Buffer

	emitter := NewChatCompletionsEmitter(&ChatEmitterConfig{
		Writer:       &buf,
		Flusher:      nil,
		Logger:       logger,
		ChunkID:      "chatcmpl-test",
		Model:        "gpt-4",
		IncludeUsage: false,
	})

	err := emitter.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	// Emit tool call start
	err = emitter.EmitToolCallStart(0, "call_123", "get_weather")
	if err != nil {
		t.Fatalf("EmitToolCallStart error: %v", err)
	}

	// Emit tool arguments in fragments
	err = emitter.EmitToolCallArguments(0, `{"location": "`)
	if err != nil {
		t.Fatalf("EmitToolCallArguments error: %v", err)
	}

	err = emitter.EmitToolCallArguments(0, `San Francisco`)
	if err != nil {
		t.Fatalf("EmitToolCallArguments error: %v", err)
	}

	err = emitter.EmitToolCallArguments(0, `"}`)
	if err != nil {
		t.Fatalf("EmitToolCallArguments error: %v", err)
	}

	// Emit finish
	err = emitter.EmitFinishReason("tool_calls")
	if err != nil {
		t.Fatalf("EmitFinishReason error: %v", err)
	}

	err = emitter.Close()
	if err != nil {
		t.Fatalf("Close error: %v", err)
	}

	output := buf.String()
	t.Logf("Output:\n%s", output)

	// Verify tool call structure
	frames := strings.Split(strings.TrimSpace(output), "\n\n")

	foundToolCall := false
	foundToolName := false
	foundArgs := false
	foundFinish := false
	foundDone := false

	for _, frame := range frames {
		if strings.Contains(frame, "\"tool_calls\"") {
			foundToolCall = true
		}
		if strings.Contains(frame, "get_weather") {
			foundToolName = true
		}
		if strings.Contains(frame, "San Francisco") {
			foundArgs = true
		}
		if strings.Contains(frame, "\"finish_reason\":\"tool_calls\"") || strings.Contains(frame, "\"finish_reason\": \"tool_calls\"") {
			foundFinish = true
		}
		if strings.Contains(frame, "[DONE]") {
			foundDone = true
		}
	}

	if !foundToolCall {
		t.Error("Expected tool_calls in output")
	}
	if !foundToolName {
		t.Error("Expected tool name 'get_weather' in output")
	}
	if !foundArgs {
		t.Error("Expected tool arguments in output")
	}
	if !foundFinish {
		t.Error("Expected finish_reason=tool_calls in output")
	}
	if !foundDone {
		t.Error("Expected [DONE] terminator in output")
	}
}

func TestChatCompletionsEmitter_Usage(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	var buf bytes.Buffer

	emitter := NewChatCompletionsEmitter(&ChatEmitterConfig{
		Writer:       &buf,
		Flusher:      nil,
		Logger:       logger,
		ChunkID:      "chatcmpl-test",
		Model:        "gpt-4",
		IncludeUsage: true,
	})

	err := emitter.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	// Emit text
	err = emitter.EmitTextDelta("Hello")
	if err != nil {
		t.Fatalf("EmitTextDelta error: %v", err)
	}

	// Set usage
	emitter.SetUsage(&Usage{
		PromptTokens:     10,
		CompletionTokens: 5,
		TotalTokens:      15,
	})

	// Emit finish
	err = emitter.EmitFinishReason("stop")
	if err != nil {
		t.Fatalf("EmitFinishReason error: %v", err)
	}

	err = emitter.Close()
	if err != nil {
		t.Fatalf("Close error: %v", err)
	}

	output := buf.String()
	t.Logf("Output:\n%s", output)

	// Verify usage is in final chunk
	if !strings.Contains(output, "\"usage\"") {
		t.Error("Expected usage in output")
	}
	if !strings.Contains(output, "prompt_tokens") {
		t.Error("Expected prompt_tokens in usage")
	}
	if !strings.Contains(output, "completion_tokens") {
		t.Error("Expected completion_tokens in usage")
	}
	if !strings.Contains(output, "total_tokens") {
		t.Error("Expected total_tokens in usage")
	}
}

func TestChatCompletionsEmitter_CloseWithoutFinish(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	var buf bytes.Buffer

	emitter := NewChatCompletionsEmitter(&ChatEmitterConfig{
		Writer:       &buf,
		Flusher:      nil,
		Logger:       logger,
		ChunkID:      "chatcmpl-test",
		Model:        "gpt-4",
		IncludeUsage: false,
	})

	err := emitter.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	// Emit text but don't call EmitFinishReason
	err = emitter.EmitTextDelta("Hello")
	if err != nil {
		t.Fatalf("EmitTextDelta error: %v", err)
	}

	// Close should auto-emit finish and [DONE]
	err = emitter.Close()
	if err != nil {
		t.Fatalf("Close error: %v", err)
	}

	output := buf.String()
	t.Logf("Output:\n%s", output)

	if !strings.Contains(output, "\"finish_reason\":\"stop\"") && !strings.Contains(output, "\"finish_reason\": \"stop\"") {
		t.Error("Expected auto-emitted finish_reason=stop")
	}
	if !strings.Contains(output, "[DONE]") {
		t.Error("Expected [DONE] terminator")
	}
}

func TestResponsesEmitter_BasicText(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	var buf bytes.Buffer

	emitter := NewResponsesEmitter(&ResponsesEmitterConfig{
		Writer:       &buf,
		Flusher:      nil,
		Logger:       logger,
		ResponseID:   "resp-test",
		Model:        "gpt-4",
		IncludeUsage: false,
	})

	err := emitter.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	// Emit text delta
	err = emitter.EmitOutputTextDelta("item-1", 0, "Hello")
	if err != nil {
		t.Fatalf("EmitOutputTextDelta error: %v", err)
	}

	err = emitter.EmitOutputTextDelta("item-1", 0, " world")
	if err != nil {
		t.Fatalf("EmitOutputTextDelta error: %v", err)
	}

	// Emit completed
	response := &ResponsesResponse{
		ID:        "resp-test",
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     "gpt-4",
		Output: []ResponseOutput{
			{
				Type:    "message",
				ID:      "item-1",
				Role:    "assistant",
				Content: "Hello world",
			},
		},
		Status: "completed",
	}

	err = emitter.EmitCompleted(response)
	if err != nil {
		t.Fatalf("EmitCompleted error: %v", err)
	}

	err = emitter.Close()
	if err != nil {
		t.Fatalf("Close error: %v", err)
	}

	output := buf.String()
	t.Logf("Output:\n%s", output)

	// Verify events
	if !strings.Contains(output, "response.output_text.delta") {
		t.Error("Expected response.output_text.delta event")
	}
	if !strings.Contains(output, "Hello") || !strings.Contains(output, "world") {
		t.Error("Expected text deltas in output")
	}
	if !strings.Contains(output, "response.completed") {
		t.Error("Expected response.completed event")
	}
}

func TestResponsesEmitter_FunctionCall(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	var buf bytes.Buffer

	emitter := NewResponsesEmitter(&ResponsesEmitterConfig{
		Writer:       &buf,
		Flusher:      nil,
		Logger:       logger,
		ResponseID:   "resp-test",
		Model:        "gpt-4",
		IncludeUsage: false,
	})

	err := emitter.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	// Emit function call arguments
	err = emitter.EmitFunctionCallArgumentsDelta("item-1", 0, "call_123", "get_weather", `{"location": "`)
	if err != nil {
		t.Fatalf("EmitFunctionCallArgumentsDelta error: %v", err)
	}

	err = emitter.EmitFunctionCallArgumentsDelta("item-1", 0, "call_123", "get_weather", `NYC"`)
	if err != nil {
		t.Fatalf("EmitFunctionCallArgumentsDelta error: %v", err)
	}

	// Emit completed
	response := &ResponsesResponse{
		ID:        "resp-test",
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     "gpt-4",
		Output: []ResponseOutput{
			{
				Type:      "function_call",
				ID:        "item-1",
				CallID:    "call_123",
				Name:      "get_weather",
				Arguments: `{"location": "NYC"}`,
			},
		},
		Status: "completed",
	}

	err = emitter.EmitCompleted(response)
	if err != nil {
		t.Fatalf("EmitCompleted error: %v", err)
	}

	err = emitter.Close()
	if err != nil {
		t.Fatalf("Close error: %v", err)
	}

	output := buf.String()
	t.Logf("Output:\n%s", output)

	if !strings.Contains(output, "response.function_call_arguments.delta") {
		t.Error("Expected response.function_call_arguments.delta event")
	}
	if !strings.Contains(output, "get_weather") {
		t.Error("Expected function name in output")
	}
	if !strings.Contains(output, "NYC") {
		t.Error("Expected function arguments in output")
	}
	if !strings.Contains(output, "response.completed") {
		t.Error("Expected response.completed event")
	}
}

func TestResponsesEmitter_Failed(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	var buf bytes.Buffer

	emitter := NewResponsesEmitter(&ResponsesEmitterConfig{
		Writer:       &buf,
		Flusher:      nil,
		Logger:       logger,
		ResponseID:   "resp-test",
		Model:        "gpt-4",
		IncludeUsage: false,
	})

	err := emitter.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	// Emit failed
	err = emitter.EmitFailed("Rate limit exceeded", "rate_limit_exceeded")
	if err != nil {
		t.Fatalf("EmitFailed error: %v", err)
	}

	err = emitter.Close()
	if err != nil {
		t.Fatalf("Close error: %v", err)
	}

	output := buf.String()
	t.Logf("Output:\n%s", output)

	if !strings.Contains(output, "response.failed") {
		t.Error("Expected response.failed event")
	}
	if !strings.Contains(output, "rate_limit_exceeded") {
		t.Error("Expected error type in output")
	}
	if !strings.Contains(output, "Rate limit exceeded") {
		t.Error("Expected error message in output")
	}
}

func TestChatCompletionFrameValidator(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	validator := NewChatCompletionFrameValidator(logger)

	// Create test frames
	frames := []*SSEFrame{
		{
			Data: `{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{"role":"assistant","content":"Hello"},"finish_reason":null}]}`,
		},
		{
			Data: `{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{"content":" world"},"finish_reason":null}]}`,
		},
		{
			Data: `{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		},
		{
			Data: `[DONE]`,
			IsDone: true,
		},
	}

	for _, frame := range frames {
		err := validator.ValidateFrame(frame)
		if err != nil {
			t.Fatalf("ValidateFrame error: %v", err)
		}
	}

	err := validator.ValidateComplete()
	if err != nil {
		t.Fatalf("ValidateComplete error: %v", err)
	}
}

func TestChatCompletionFrameValidator_ToolCalls(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	validator := NewChatCompletionFrameValidator(logger)

	// Create test frames with tool calls
	frames := []*SSEFrame{
		{
			Data: `{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_123","type":"function","function":{"name":"get_weather","arguments":""}}]},"finish_reason":null}]}`,
		},
		{
			Data: `{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"location\":\"NYC\"}"}}]},"finish_reason":null}]}`,
		},
		{
			Data: `{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		},
		{
			Data: `[DONE]`,
			IsDone: true,
		},
	}

	for _, frame := range frames {
		err := validator.ValidateFrame(frame)
		if err != nil {
			t.Fatalf("ValidateFrame error: %v", err)
		}
	}

	err := validator.ValidateComplete()
	if err != nil {
		t.Fatalf("ValidateComplete error: %v", err)
	}
}

func TestContractComplianceChecker_ChatCompletions(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	checker := NewContractComplianceChecker(logger)

	// Valid stream
	frames := []*SSEFrame{
		{
			Data: `{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{"role":"assistant","content":"Hello"},"finish_reason":null}]}`,
		},
		{
			Data: `{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{"content":" world"},"finish_reason":null}]}`,
		},
		{
			Data: `{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		},
		{
			Data: `[DONE]`,
			IsDone: true,
		},
	}

	violations := checker.CheckChatCompletionsStream(frames)
	if len(violations) > 0 {
		t.Errorf("Expected no violations, got: %v", violations)
	}
}

func TestContractComplianceChecker_ChatCompletions_Invalid(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	checker := NewContractComplianceChecker(logger)

	// Invalid stream - missing [DONE]
	frames := []*SSEFrame{
		{
			Data: `{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{"content":"Hello"},"finish_reason":null}]}`,
		},
	}

	violations := checker.CheckChatCompletionsStream(frames)
	if len(violations) == 0 {
		t.Error("Expected violations for missing [DONE]")
	}

	found := false
	for _, v := range violations {
		if strings.Contains(v, "[DONE]") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("Expected violation about missing [DONE], got: %v", violations)
	}
}

func TestContractComplianceChecker_Responses(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	checker := NewContractComplianceChecker(logger)

	// Valid stream
	frames := []*SSEFrame{
		{
			Data: `{"type":"response.output_text.delta","delta":"Hello"}`,
		},
		{
			Data: `{"type":"response.output_text.delta","delta":" world"}`,
		},
		{
			Data: `{"type":"response.completed","response":{"id":"resp-123","object":"response","created_at":1234567890,"model":"gpt-4","output":[],"status":"completed"}}`,
		},
	}

	violations := checker.CheckResponsesStream(frames)
	if len(violations) > 0 {
		t.Errorf("Expected no violations, got: %v", violations)
	}
}

func TestContractComplianceChecker_Responses_Invalid(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	checker := NewContractComplianceChecker(logger)

	// Invalid stream - missing terminator
	frames := []*SSEFrame{
		{
			Data: `{"type":"response.output_text.delta","delta":"Hello"}`,
		},
	}

	violations := checker.CheckResponsesStream(frames)
	if len(violations) == 0 {
		t.Error("Expected violations for missing terminator")
	}

	found := false
	for _, v := range violations {
		if strings.Contains(v, "terminator") || strings.Contains(v, "completed") || strings.Contains(v, "failed") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("Expected violation about missing terminator, got: %v", violations)
	}
}

func TestBuildChatCompletionChunk(t *testing.T) {
	chunk := ChatCompletionChunk{
		ID:      "chatcmpl-123",
		Object:  "chat.completion.chunk",
		Created: 1234567890,
		Model:   "gpt-4",
		Choices: []ChatCompletionChoiceDelta{
			{
				Index: 0,
				Delta: ChatMessageDelta{
					Role:    "assistant",
					Content: "Hello",
				},
				FinishReason: nil,
			},
		},
	}

	data := BuildChatCompletionChunk(chunk.ID, chunk.Model, chunk.Created, chunk.Choices, nil)
	output := string(data)

	if !strings.Contains(output, "data: ") {
		t.Error("Expected 'data: ' prefix")
	}
	if !strings.Contains(output, "chatcmpl-123") {
		t.Error("Expected chunk ID in output")
	}
	if !strings.Contains(output, "Hello") {
		t.Error("Expected content in output")
	}
	if !strings.HasSuffix(output, "\n\n") {
		t.Error("Expected double newline suffix")
	}
}

func TestBuildDoneFrame(t *testing.T) {
	data := BuildDoneFrame()
	output := string(data)

	if output != "data: [DONE]\n\n" {
		t.Errorf("Expected 'data: [DONE]\\n\\n', got %q", output)
	}
}

func TestBuildHeartbeatFrame(t *testing.T) {
	data := BuildHeartbeatFrame()
	output := string(data)

	if output != ": heartbeat\n\n" {
		t.Errorf("Expected ': heartbeat\\n\\n', got %q", output)
	}
}

func TestParseChatCompletionChunk(t *testing.T) {
	data := `{"id":"chatcmpl-123","object":"chat.completion.chunk","created":1234567890,"model":"gpt-4","choices":[{"index":0,"delta":{"content":"Hello"},"finish_reason":null}]}`

	chunk, err := ParseChatCompletionChunk(data)
	if err != nil {
		t.Fatalf("ParseChatCompletionChunk error: %v", err)
	}

	if chunk.ID != "chatcmpl-123" {
		t.Errorf("Expected ID chatcmpl-123, got %s", chunk.ID)
	}
	if chunk.Model != "gpt-4" {
		t.Errorf("Expected model gpt-4, got %s", chunk.Model)
	}
	if len(chunk.Choices) != 1 {
		t.Errorf("Expected 1 choice, got %d", len(chunk.Choices))
	}
	if chunk.Choices[0].Delta.Content != "Hello" {
		t.Errorf("Expected content Hello, got %s", chunk.Choices[0].Delta.Content)
	}
}

func TestParseResponsesEvent(t *testing.T) {
	data := `{"type":"response.output_text.delta","delta":"Hello","item_id":"item-1","output_index":0}`

	event, err := ParseResponsesEvent(data)
	if err != nil {
		t.Fatalf("ParseResponsesEvent error: %v", err)
	}

	if event["type"] != "response.output_text.delta" {
		t.Errorf("Expected type response.output_text.delta, got %v", event["type"])
	}
	if event["delta"] != "Hello" {
		t.Errorf("Expected delta Hello, got %v", event["delta"])
	}
}

func TestValidateFinishReason(t *testing.T) {
	validReasons := []string{"stop", "length", "tool_calls", "content_filter"}
	invalidReasons := []string{"invalid", "error", "cancelled", ""}

	for _, r := range validReasons {
		if !ValidateFinishReason(r) {
			t.Errorf("Expected %s to be valid", r)
		}
	}

	for _, r := range invalidReasons {
		if ValidateFinishReason(r) {
			t.Errorf("Expected %s to be invalid", r)
		}
	}
}

func TestValidateResponsesEventType(t *testing.T) {
	validTypes := []string{
		"response.output_text.delta",
		"response.function_call_arguments.delta",
		"response.reasoning.delta",
		"response.completed",
		"response.failed",
		"response.usage",
	}
	invalidTypes := []string{"invalid", "chat.completion.chunk", ""}

	for _, t2 := range validTypes {
		if !ValidateResponsesEventType(t2) {
			t.Errorf("Expected %s to be valid", t2)
		}
	}

	for _, t2 := range invalidTypes {
		if ValidateResponsesEventType(t2) {
			t.Errorf("Expected %s to be invalid", t2)
		}
	}
}

func TestChatCompletionsEmitter_ParallelToolCalls(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	var buf bytes.Buffer

	emitter := NewChatCompletionsEmitter(&ChatEmitterConfig{
		Writer:       &buf,
		Flusher:      nil,
		Logger:       logger,
		ChunkID:      "chatcmpl-test",
		Model:        "gpt-4",
		IncludeUsage: false,
	})

	err := emitter.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	// Emit two parallel tool calls
	err = emitter.EmitToolCallStart(0, "call_1", "tool_a")
	if err != nil {
		t.Fatalf("EmitToolCallStart error: %v", err)
	}

	err = emitter.EmitToolCallStart(1, "call_2", "tool_b")
	if err != nil {
		t.Fatalf("EmitToolCallStart error: %v", err)
	}

	// Arguments for both
	err = emitter.EmitToolCallArguments(0, `{"x":1}`)
	if err != nil {
		t.Fatalf("EmitToolCallArguments error: %v", err)
	}

	err = emitter.EmitToolCallArguments(1, `{"y":2}`)
	if err != nil {
		t.Fatalf("EmitToolCallArguments error: %v", err)
	}

	// Finish
	err = emitter.EmitFinishReason("tool_calls")
	if err != nil {
		t.Fatalf("EmitFinishReason error: %v", err)
	}

	err = emitter.Close()
	if err != nil {
		t.Fatalf("Close error: %v", err)
	}

	output := buf.String()
	t.Logf("Output:\n%s", output)

	// Both tool calls should be present
	if !strings.Contains(output, "tool_a") {
		t.Error("Expected tool_a in output")
	}
	if !strings.Contains(output, "tool_b") {
		t.Error("Expected tool_b in output")
	}
	if !strings.Contains(output, "call_1") {
		t.Error("Expected call_1 in output")
	}
	if !strings.Contains(output, "call_2") {
		t.Error("Expected call_2 in output")
	}
}

func TestResponsesEmitter_Reasoning(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	var buf bytes.Buffer

	emitter := NewResponsesEmitter(&ResponsesEmitterConfig{
		Writer:       &buf,
		Flusher:      nil,
		Logger:       logger,
		ResponseID:   "resp-test",
		Model:        "gpt-4",
		IncludeUsage: false,
	})

	err := emitter.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	// Emit reasoning delta
	err = emitter.EmitReasoningDelta("item-1", 0, "Let me think...")
	if err != nil {
		t.Fatalf("EmitReasoningDelta error: %v", err)
	}

	// Emit completed
	response := &ResponsesResponse{
		ID:        "resp-test",
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     "gpt-4",
		Output: []ResponseOutput{
			{
				Type:     "reasoning",
				ID:       "item-1",
				Output:   "Let me think...",
			},
		},
		Status: "completed",
	}

	err = emitter.EmitCompleted(response)
	if err != nil {
		t.Fatalf("EmitCompleted error: %v", err)
	}

	err = emitter.Close()
	if err != nil {
		t.Fatalf("Close error: %v", err)
	}

	output := buf.String()
	t.Logf("Output:\n%s", output)

	if !strings.Contains(output, "response.reasoning.delta") {
		t.Error("Expected response.reasoning.delta event")
	}
	if !strings.Contains(output, "Let me think") {
		t.Error("Expected reasoning content in output")
	}
}

func TestResponsesEmitter_Usage(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	var buf bytes.Buffer

	emitter := NewResponsesEmitter(&ResponsesEmitterConfig{
		Writer:       &buf,
		Flusher:      nil,
		Logger:       logger,
		ResponseID:   "resp-test",
		Model:        "gpt-4",
		IncludeUsage: true,
	})

	err := emitter.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	// Emit text
	err = emitter.EmitOutputTextDelta("item-1", 0, "Hello")
	if err != nil {
		t.Fatalf("EmitOutputTextDelta error: %v", err)
	}

	// Set usage
	emitter.SetUsage(&Usage{
		PromptTokens:     10,
		CompletionTokens: 5,
		TotalTokens:      15,
	})

	// Emit completed
	response := &ResponsesResponse{
		ID:        "resp-test",
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     "gpt-4",
		Output:    []ResponseOutput{},
		Status:    "completed",
	}

	err = emitter.EmitCompleted(response)
	if err != nil {
		t.Fatalf("EmitCompleted error: %v", err)
	}

	err = emitter.Close()
	if err != nil {
		t.Fatalf("Close error: %v", err)
	}

	output := buf.String()
	t.Logf("Output:\n%s", output)

	// Should have response.usage event
	if !strings.Contains(output, "response.usage") {
		t.Error("Expected response.usage event")
	}
	if !strings.Contains(output, "prompt_tokens") {
		t.Error("Expected prompt_tokens in usage")
	}
}