package compatibility

import (
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/providers"
	"github.com/smahud/wrappers-go/internal/providers/nous"
	"go.uber.org/zap"
)

func ptrFloat64(f float64) *float64 {
	return &f
}

func ptrInt(i int) *int {
	return &i
}

func TestTranslator_ChatToMessages_Basic(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	temp := 0.7
	req := &providers.ChatCompletionRequest{
		Model:       "gpt-4",
		Messages:    []providers.ChatMessage{{Role: "user", Content: "Hello"}, {Role: "assistant", Content: "Hi there!"}},
		MaxTokens:   ptrInt(100),
		Temperature: &temp,
	}

	resp, err := tx.ChatToMessages(req)
	if err != nil {
		t.Fatalf("ChatToMessages failed: %v", err)
	}

	if resp.Model != "gpt-4" {
		t.Errorf("Model mismatch: %s", resp.Model)
	}
	if len(resp.Messages) != 2 {
		t.Errorf("Expected 2 messages, got %d", len(resp.Messages))
	}
	if resp.Messages[0].Role != "user" {
		t.Errorf("First message role: %s", resp.Messages[0].Role)
	}
	if resp.Messages[1].Role != "assistant" {
		t.Errorf("Second message role: %s", resp.Messages[1].Role)
	}
	if resp.MaxTokens != 100 {
		t.Errorf("MaxTokens: expected 100, got %d", resp.MaxTokens)
	}
}

func TestTranslator_ChatToMessages_WithSystem(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.ChatCompletionRequest{
		Model: "gpt-4",
		Messages: []providers.ChatMessage{
			{Role: "system", Content: "You are a helpful assistant"},
			{Role: "user", Content: "Hello"},
		},
	}

	resp, err := tx.ChatToMessages(req)
	if err != nil {
		t.Fatalf("ChatToMessages failed: %v", err)
	}

	if resp.System == nil {
		t.Error("System should be set")
	}
	if resp.System != "You are a helpful assistant" {
		t.Errorf("System mismatch: %v", resp.System)
	}
}

func TestTranslator_ChatToMessages_WithTools(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.ChatCompletionRequest{
		Model: "gpt-4",
		Messages: []providers.ChatMessage{
			{Role: "user", Content: "What's the weather?"},
		},
		Tools: []providers.Tool{
			{
				Type: "function",
				Function: providers.Function{
					Name:      "get_weather",
					Arguments: `{"type":"object","properties":{"location":{"type":"string"}}}`,
				},
			},
		},
	}

	resp, err := tx.ChatToMessages(req)
	if err != nil {
		t.Fatalf("ChatToMessages failed: %v", err)
	}

	if len(resp.Tools) != 1 {
		t.Errorf("Expected 1 tool, got %d", len(resp.Tools))
	}
	if resp.Tools[0].Name != "get_weather" {
		t.Errorf("Tool name mismatch: %s", resp.Tools[0].Name)
	}
}

func TestTranslator_ChatToMessages_ToolCalls(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.ChatCompletionRequest{
		Model: "gpt-4",
		Messages: []providers.ChatMessage{
			{
				Role:    "assistant",
				Content: "",
				ToolCalls: []providers.ToolCall{
					{
						ID:   "call_123",
						Type: "function",
						Function: providers.Function{
							Name:      "get_weather",
							Arguments: `{"location":"NYC"}`,
						},
					},
				},
			},
		},
	}

	resp, err := tx.ChatToMessages(req)
	if err != nil {
		t.Fatalf("ChatToMessages failed: %v", err)
	}

	if len(resp.Messages) != 1 {
		t.Errorf("Expected 1 message, got %d", len(resp.Messages))
	}
	content, ok := resp.Messages[0].Content.([]providers.AnthropicContent)
	if !ok {
		t.Fatal("Content should be []AnthropicContent")
	}
	if len(content) != 1 {
		t.Errorf("Expected 1 content block, got %d", len(content))
	}
	if content[0].Type != "tool_use" {
		t.Errorf("Content type: %s", content[0].Type)
	}
	if content[0].ToolUse == nil {
		t.Fatal("ToolUse should not be nil")
	}
	if content[0].ToolUse.ID != "call_123" {
		t.Errorf("ToolUse ID: %s", content[0].ToolUse.ID)
	}
	if content[0].ToolUse.Name != "get_weather" {
		t.Errorf("ToolUse name: %s", content[0].ToolUse.Name)
	}
}

func TestTranslator_ChatToMessages_ToolResult(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.ChatCompletionRequest{
		Model: "gpt-4",
		Messages: []providers.ChatMessage{
			{
				Role:       "tool",
				Content:    "Sunny, 72°F",
				ToolCallID: "call_123",
			},
		},
	}

	resp, err := tx.ChatToMessages(req)
	if err != nil {
		t.Fatalf("ChatToMessages failed: %v", err)
	}

	if resp.Messages[0].Role != "user" {
		t.Errorf("Tool result role should be user, got %s", resp.Messages[0].Role)
	}
	content, ok := resp.Messages[0].Content.([]providers.AnthropicContent)
	if !ok {
		t.Fatal("Content should be []AnthropicContent")
	}
	if len(content) != 1 {
		t.Errorf("Expected 1 content block, got %d", len(content))
	}
	if content[0].Type != "tool_result" {
		t.Errorf("Content type: %s", content[0].Type)
	}
	if content[0].ToolResult == nil {
		t.Fatal("ToolResult should not be nil")
	}
	if content[0].ToolResult.ToolUseID != "call_123" {
		t.Errorf("ToolResult ToolUseID: %s", content[0].ToolResult.ToolUseID)
	}
	if content[0].ToolResult.Content != "Sunny, 72°F" {
		t.Errorf("ToolResult content: %s", content[0].ToolResult.Content)
	}
}

func TestTranslator_MessagesToChat_Basic(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.MessagesRequest{
		Model:     "claude-3-opus",
		Messages:  []providers.AnthropicMessage{{Role: "user", Content: "Hello"}, {Role: "assistant", Content: "Hi there!"}},
		MaxTokens: 100,
	}

	resp, err := tx.MessagesToChat(req)
	if err != nil {
		t.Fatalf("MessagesToChat failed: %v", err)
	}

	if resp.Model != "claude-3-opus" {
		t.Errorf("Model mismatch: %s", resp.Model)
	}
	if len(resp.Messages) != 2 {
		t.Errorf("Expected 2 messages, got %d", len(resp.Messages))
	}
	if *resp.MaxTokens != 100 {
		t.Errorf("MaxTokens: expected 100, got %d", *resp.MaxTokens)
	}
}

func TestTranslator_MessagesToChat_WithSystem(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.MessagesRequest{
		Model:  "claude-3-opus",
		System: "You are a helpful assistant",
		Messages: []providers.AnthropicMessage{
			{Role: "user", Content: "Hello"},
		},
		MaxTokens: 100,
	}

	resp, err := tx.MessagesToChat(req)
	if err != nil {
		t.Fatalf("MessagesToChat failed: %v", err)
	}

	if len(resp.Messages) != 2 {
		t.Errorf("Expected 2 messages (system + user), got %d", len(resp.Messages))
	}
	if resp.Messages[0].Role != "system" {
		t.Errorf("First message should be system: %s", resp.Messages[0].Role)
	}
	if resp.Messages[0].Content != "You are a helpful assistant" {
		t.Errorf("System content mismatch: %v", resp.Messages[0].Content)
	}
}

func TestTranslator_MessagesToChat_ToolUse(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.MessagesRequest{
		Model: "claude-3-opus",
		Messages: []providers.AnthropicMessage{
			{
				Role: "assistant",
				Content: []providers.AnthropicContent{
					{
						Type: "tool_use",
						ToolUse: &providers.ToolUse{
							ID:    "call_123",
							Name:  "get_weather",
							Input: map[string]interface{}{"location": "NYC"},
						},
					},
				},
			},
		},
		MaxTokens: 100,
	}

	resp, err := tx.MessagesToChat(req)
	if err != nil {
		t.Fatalf("MessagesToChat failed: %v", err)
	}

	if len(resp.Messages) != 1 {
		t.Errorf("Expected 1 message, got %d", len(resp.Messages))
	}
	if len(resp.Messages[0].ToolCalls) != 1 {
		t.Errorf("Expected 1 tool call, got %d", len(resp.Messages[0].ToolCalls))
	}
	if resp.Messages[0].ToolCalls[0].ID != "call_123" {
		t.Errorf("ToolCall ID: %s", resp.Messages[0].ToolCalls[0].ID)
	}
	if resp.Messages[0].ToolCalls[0].Function.Name != "get_weather" {
		t.Errorf("ToolCall name: %s", resp.Messages[0].ToolCalls[0].Function.Name)
	}
}

func TestTranslator_MessagesToChat_ToolResult(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.MessagesRequest{
		Model: "claude-3-opus",
		Messages: []providers.AnthropicMessage{
			{
				Role: "user",
				Content: []providers.AnthropicContent{
					{
						Type: "tool_result",
						ToolResult: &providers.ToolResult{
							ToolUseID: "call_123",
							Content:   "Sunny, 72°F",
						},
					},
				},
			},
		},
		MaxTokens: 100,
	}

	resp, err := tx.MessagesToChat(req)
	if err != nil {
		t.Fatalf("MessagesToChat failed: %v", err)
	}

	if len(resp.Messages) != 1 {
		t.Errorf("Expected 1 message, got %d", len(resp.Messages))
	}
	if resp.Messages[0].Role != "tool" {
		t.Errorf("Tool result role should be tool, got %s", resp.Messages[0].Role)
	}
	if resp.Messages[0].ToolCallID != "call_123" {
		t.Errorf("ToolCallID: %s", resp.Messages[0].ToolCallID)
	}
	if resp.Messages[0].Content != "Sunny, 72°F" {
		t.Errorf("Content: %v", resp.Messages[0].Content)
	}
}

func TestTranslator_ResponsesToChat_Basic(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	temp := 0.7
	req := &providers.ResponsesRequest{
		Model: "gpt-4",
		Input: []providers.ResponseInput{
			{Type: "message", Role: "user", Content: "Hello"},
		},
		Temperature: &temp,
	}

	resp, err := tx.ResponsesToChat(req)
	if err != nil {
		t.Fatalf("ResponsesToChat failed: %v", err)
	}

	if resp.Model != "gpt-4" {
		t.Errorf("Model mismatch: %s", resp.Model)
	}
	if len(resp.Messages) != 1 {
		t.Errorf("Expected 1 message, got %d", len(resp.Messages))
	}
	if resp.Messages[0].Role != "user" {
		t.Errorf("Message role: %s", resp.Messages[0].Role)
	}
}

func TestTranslator_ResponsesToChat_WithInstructions(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.ResponsesRequest{
		Model:        "gpt-4",
		Instructions: "You are a helpful assistant",
		Input: []providers.ResponseInput{
			{Type: "message", Role: "user", Content: "Hello"},
		},
	}

	resp, err := tx.ResponsesToChat(req)
	if err != nil {
		t.Fatalf("ResponsesToChat failed: %v", err)
	}

	if len(resp.Messages) != 2 {
		t.Errorf("Expected 2 messages (system + user), got %d", len(resp.Messages))
	}
	if resp.Messages[0].Role != "system" {
		t.Errorf("First message should be system: %s", resp.Messages[0].Role)
	}
}

func TestTranslator_ChatToResponses_Basic(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.ChatCompletionRequest{
		Model: "gpt-4",
		Messages: []providers.ChatMessage{
			{Role: "user", Content: "Hello"},
			{Role: "assistant", Content: "Hi there!"},
		},
		Temperature: ptrFloat64(0.7),
	}

	resp, err := tx.ChatToResponses(req)
	if err != nil {
		t.Fatalf("ChatToResponses failed: %v", err)
	}

	if resp.Model != "gpt-4" {
		t.Errorf("Model mismatch: %s", resp.Model)
	}
	inputArr := resp.Input.([]providers.ResponseInput)
	if len(inputArr) != 2 {
		t.Errorf("Expected 2 input items, got %d", len(inputArr))
	}
	if inputArr[0].Role != "user" {
		t.Errorf("First input role: %s", inputArr[0].Role)
	}
}

func TestTranslator_ChatToResponses_WithSystem(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.ChatCompletionRequest{
		Model: "gpt-4",
		Messages: []providers.ChatMessage{
			{Role: "system", Content: "You are helpful"},
			{Role: "user", Content: "Hello"},
		},
	}

	resp, err := tx.ChatToResponses(req)
	if err != nil {
		t.Fatalf("ChatToResponses failed: %v", err)
	}

	if resp.Instructions != "You are helpful" {
		t.Errorf("Instructions mismatch: %s", resp.Instructions)
	}
	inputArr := resp.Input.([]providers.ResponseInput)
	if len(inputArr) != 1 {
		t.Errorf("Expected 1 input (excluding system), got %d", len(inputArr))
	}
}

func TestTranslator_ResponsesToMessages(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.ResponsesRequest{
		Model: "gpt-4",
		Input: []providers.ResponseInput{
			{Type: "message", Role: "user", Content: "Hello"},
		},
	}

	resp, err := tx.ResponsesToMessages(req)
	if err != nil {
		t.Fatalf("ResponsesToMessages failed: %v", err)
	}

	if resp.Model != "gpt-4" {
		t.Errorf("Model mismatch: %s", resp.Model)
	}
	if len(resp.Messages) != 1 {
		t.Errorf("Expected 1 message, got %d", len(resp.Messages))
	}
}

func TestTranslator_MessagesToResponses(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	req := &providers.MessagesRequest{
		Model: "claude-3-opus",
		Messages: []providers.AnthropicMessage{
			{Role: "user", Content: "Hello"},
		},
		MaxTokens: 100,
	}

	resp, err := tx.MessagesToResponses(req)
	if err != nil {
		t.Fatalf("MessagesToResponses failed: %v", err)
	}

	if resp.Model != "claude-3-opus" {
		t.Errorf("Model mismatch: %s", resp.Model)
	}
	inputArr := resp.Input.([]providers.ResponseInput)
	if len(inputArr) != 1 {
		t.Errorf("Expected 1 input, got %d", len(inputArr))
	}
}

func TestTranslator_ResponsesToChatResponse(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	resp := &providers.ResponsesResponse{
		ID:        "resp-123",
		Object:    "response",
		CreatedAt: 1234567890,
		Model:     "gpt-4",
		Output: []providers.ResponseOutput{
			{
				Type:    "message",
				Role:    "assistant",
				Content: "Hello world",
			},
		},
		Usage: &providers.Usage{
			PromptTokens:     10,
			CompletionTokens: 20,
			TotalTokens:      30,
		},
		Status: "completed",
	}

	chatResp, err := tx.ResponsesToChatResponse(resp)
	if err != nil {
		t.Fatalf("ResponsesToChatResponse failed: %v", err)
	}

	if chatResp.ID != "resp-123" {
		t.Errorf("ID mismatch: %s", chatResp.ID)
	}
	if chatResp.Object != "chat.completion" {
		t.Errorf("Object mismatch: %s", chatResp.Object)
	}
	if len(chatResp.Choices) != 1 {
		t.Errorf("Expected 1 choice, got %d", len(chatResp.Choices))
	}
	// Content may be string or []interface{} or []providers.ChatMessage depending on implementation
	content := chatResp.Choices[0].Message.Content
	if str, ok := content.(string); ok {
		if str != "Hello world" {
			t.Errorf("Content mismatch: %v", str)
		}
	} else if arr, ok := content.([]interface{}); ok {
		if len(arr) != 1 {
			t.Errorf("Expected 1 content item, got %d", len(arr))
		}
		if msg, ok := arr[0].(providers.ChatMessage); ok {
			if msg.Content != "Hello world" {
				t.Errorf("Content mismatch: %v", msg.Content)
			}
		}
	} else if arr, ok := content.([]providers.ChatMessage); ok {
		if len(arr) != 1 {
			t.Errorf("Expected 1 content item, got %d", len(arr))
		}
		if arr[0].Content != "Hello world" {
			t.Errorf("Content mismatch: %v", arr[0].Content)
		}
	} else {
		t.Errorf("Unexpected content type: %T", content)
	}
	if chatResp.Choices[0].FinishReason != "stop" {
		t.Errorf("FinishReason: %s", chatResp.Choices[0].FinishReason)
	}
}

func TestTranslator_ChatToResponsesResponse(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	resp := &providers.ChatCompletionResponse{
		ID:      "chatcmpl-123",
		Object:  "chat.completion",
		Created: 1234567890,
		Model:   "gpt-4",
		Choices: []providers.ChatChoice{
			{
				Index: 0,
				Message: providers.ChatMessage{
					Role:    "assistant",
					Content: "Hello world",
				},
				FinishReason: "stop",
			},
		},
		Usage: &providers.Usage{
			PromptTokens:     10,
			CompletionTokens: 20,
			TotalTokens:      30,
		},
	}

	responsesResp, err := tx.ChatToResponsesResponse(resp)
	if err != nil {
		t.Fatalf("ChatToResponsesResponse failed: %v", err)
	}

	if responsesResp.ID != "chatcmpl-123" {
		t.Errorf("ID mismatch: %s", responsesResp.ID)
	}
	if responsesResp.Object != "response" {
		t.Errorf("Object mismatch: %s", responsesResp.Object)
	}
	if len(responsesResp.Output) != 1 {
		t.Errorf("Expected 1 output, got %d", len(responsesResp.Output))
	}
	if responsesResp.Output[0].Type != "message" {
		t.Errorf("Output type: %s", responsesResp.Output[0].Type)
	}
	if responsesResp.Status != "completed" {
		t.Errorf("Status: %s", responsesResp.Status)
	}
}

func TestTranslator_ChatResponseToMessages(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	resp := &providers.ChatCompletionResponse{
		ID:      "chatcmpl-123",
		Object:  "chat.completion",
		Created: 1234567890,
		Model:   "gpt-4",
		Choices: []providers.ChatChoice{
			{
				Index: 0,
				Message: providers.ChatMessage{
					Role:    "assistant",
					Content: "Hello world",
				},
				FinishReason: "stop",
			},
		},
		Usage: &providers.Usage{
			PromptTokens:     10,
			CompletionTokens: 20,
			TotalTokens:      30,
		},
	}

	msgResp, err := tx.ChatResponseToMessages(resp)
	if err != nil {
		t.Fatalf("ChatResponseToMessages failed: %v", err)
	}

	if msgResp.ID != "chatcmpl-123" {
		t.Errorf("ID mismatch: %s", msgResp.ID)
	}
	if msgResp.Type != "message" {
		t.Errorf("Type mismatch: %s", msgResp.Type)
	}
	if msgResp.Role != "assistant" {
		t.Errorf("Role mismatch: %s", msgResp.Role)
	}
	content := msgResp.Content
	if len(content) != 1 {
		t.Errorf("Content mismatch: %v", msgResp.Content)
	}
	if content[0].Type != "text" {
		t.Errorf("Content type: %s", content[0].Type)
	}
	if content[0].Text != "Hello world" {
		t.Errorf("Content text: %s", content[0].Text)
	}
	if msgResp.StopReason != "end_turn" {
		t.Errorf("StopReason: %s", msgResp.StopReason)
	}
}

func TestTranslator_MessagesResponseToChat(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	tx := NewTranslator(logger)

	resp := &providers.MessagesResponse{
		ID:   "msg-123",
		Type: "message",
		Role: "assistant",
		Content: []providers.AnthropicContent{
			{Type: "text", Text: "Hello world"},
		},
		Model:      "claude-3-opus",
		StopReason: "end_turn",
		Usage: &providers.Usage{
			PromptTokens:     10,
			CompletionTokens: 20,
			TotalTokens:      30,
		},
	}

	chatResp, err := tx.MessagesResponseToChat(resp)
	if err != nil {
		t.Fatalf("MessagesResponseToChat failed: %v", err)
	}

	if chatResp.ID != "msg-123" {
		t.Errorf("ID mismatch: %s", chatResp.ID)
	}
	if len(chatResp.Choices) != 1 {
		t.Errorf("Expected 1 choice, got %d", len(chatResp.Choices))
	}
	// Content may be string or []interface{} or []providers.ChatMessage depending on implementation
	content := chatResp.Choices[0].Message.Content
	if str, ok := content.(string); ok {
		if str != "Hello world" {
			t.Errorf("Content mismatch: %v", str)
		}
	} else if arr, ok := content.([]interface{}); ok {
		if len(arr) != 1 {
			t.Errorf("Expected 1 content item, got %d", len(arr))
		}
		if msg, ok := arr[0].(providers.ChatMessage); ok {
			if msg.Content != "Hello world" {
				t.Errorf("Content mismatch: %v", msg.Content)
			}
		}
	} else if arr, ok := content.([]providers.ChatMessage); ok {
		if len(arr) != 1 {
			t.Errorf("Expected 1 content item, got %d", len(arr))
		}
		if arr[0].Content != "Hello world" {
			t.Errorf("Content mismatch: %v", arr[0].Content)
		}
	} else {
		t.Errorf("Unexpected content type: %T", content)
	}
	if chatResp.Choices[0].FinishReason != "stop" {
		t.Errorf("FinishReason: %s", chatResp.Choices[0].FinishReason)
	}
}

func TestAnthropicStreamState_Basic(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := NewAnthropicStreamState(logger, 0)

	emitted := []string{}
	emit := func(event string, data interface{}) {
		emitted = append(emitted, event)
	}

	chunk := &ChatCompletionChunk{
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
				FinishReason: "",
			},
		},
	}

	err := state.ProcessChatChunk(chunk, emit)
	if err != nil {
		t.Fatalf("ProcessChatChunk failed: %v", err)
	}

	// Should emit message_start and content_block_start + content_block_delta
	foundStart := false
	foundDelta := false
	for _, e := range emitted {
		if e == "message_start" {
			foundStart = true
		}
		if e == "content_block_delta" {
			foundDelta = true
		}
	}
	if !foundStart {
		t.Error("Should emit message_start")
	}
	if !foundDelta {
		t.Error("Should emit content_block_delta")
	}
}

func TestAnthropicStreamState_FinishReason(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := NewAnthropicStreamState(logger, 0)

	emitted := []string{}
	emit := func(event string, data interface{}) {
		emitted = append(emitted, event)
	}

	// First chunk with content
	chunk1 := &ChatCompletionChunk{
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
				FinishReason: "",
			},
		},
	}
	state.ProcessChatChunk(chunk1, emit)

	// Second chunk with finish_reason
	chunk2 := &ChatCompletionChunk{
		ID:      "chatcmpl-123",
		Object:  "chat.completion.chunk",
		Created: 1234567890,
		Model:   "gpt-4",
		Choices: []ChatCompletionChoiceDelta{
			{
				Index: 0,
				Delta: ChatMessageDelta{
					Content: "",
				},
				FinishReason: "stop",
			},
		},
	}
	state.ProcessChatChunk(chunk2, emit)

	// Should have message_delta with stop_reason and message_stop and [DONE]
	foundStopReason := false
	foundMessageStop := false
	foundDone := false
	for _, e := range emitted {
		if e == "message_delta" {
			foundStopReason = true
		}
		if e == "message_stop" {
			foundMessageStop = true
		}
		if e == "[DONE]" {
			foundDone = true
		}
	}
	if !foundStopReason {
		t.Error("Should emit message_delta with stop_reason")
	}
	if !foundMessageStop {
		t.Error("Should emit message_stop")
	}
	if !foundDone {
		t.Error("Should emit [DONE]")
	}
}

func TestAnthropicStreamState_ToolCalls(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := NewAnthropicStreamState(logger, 0)

	emitted := []string{}
	emit := func(event string, data interface{}) {
		emitted = append(emitted, event)
	}

	// First chunk: tool call with name only
	chunk1 := &ChatCompletionChunk{
		ID:      "chatcmpl-123",
		Object:  "chat.completion.chunk",
		Created: 1234567890,
		Model:   "gpt-4",
		Choices: []ChatCompletionChoiceDelta{
			{
				Index: 0,
				Delta: ChatMessageDelta{
					Role: "assistant",
					ToolCalls: []ChatToolCallDelta{
						{
							Index: 0,
							ID:    "call_123",
							Type:  "function",
							Function: ChatFunctionDelta{
								Name: "get_weather",
							},
						},
					},
				},
				FinishReason: "",
			},
		},
	}

	err := state.ProcessChatChunk(chunk1, emit)
	if err != nil {
		t.Fatalf("ProcessChatChunk failed: %v", err)
	}

	// Second chunk: tool call with arguments
	chunk2 := &ChatCompletionChunk{
		ID:      "chatcmpl-123",
		Object:  "chat.completion.chunk",
		Created: 1234567890,
		Model:   "gpt-4",
		Choices: []ChatCompletionChoiceDelta{
			{
				Index: 0,
				Delta: ChatMessageDelta{
					ToolCalls: []ChatToolCallDelta{
						{
							Index: 0,
							Function: ChatFunctionDelta{
								Arguments: `{"location":"NYC"}`,
							},
						},
					},
				},
				FinishReason: "",
			},
		},
	}

	err = state.ProcessChatChunk(chunk2, emit)
	if err != nil {
		t.Fatalf("ProcessChatChunk failed: %v", err)
	}

	// Should emit content_block_start for tool_use and content_block_delta for input_json_delta
	foundToolStart := false
	foundToolDelta := false
	for _, e := range emitted {
		if e == "content_block_start" {
			foundToolStart = true
		}
		if e == "content_block_delta" {
			foundToolDelta = true
		}
	}
	if !foundToolStart {
		t.Error("Should emit content_block_start for tool_use")
	}
	if !foundToolDelta {
		t.Error("Should emit content_block_delta for input_json_delta")
	}
}

func TestAnthropicStreamState_ErrorFrame(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := NewAnthropicStreamState(logger, 0)

	emitted := []string{}
	emit := func(event string, data interface{}) {
		emitted = append(emitted, event)
	}

	chunk := &ChatCompletionChunk{
		ID:      "chatcmpl-123",
		Object:  "chat.completion.chunk",
		Created: 1234567890,
		Model:   "gpt-4",
		Choices: []ChatCompletionChoiceDelta{},
		Error:   &nous.ProviderError{Code: "rate_limit_exceeded", Message: "Rate limit exceeded", Status: 429},
	}

	err := state.ProcessChatChunk(chunk, emit)
	if err == nil {
		t.Error("Expected error for error frame")
	}

	// Should emit error event and [DONE]
	foundError := false
	foundDone := false
	for _, e := range emitted {
		if e == "error" {
			foundError = true
		}
		if e == "[DONE]" {
			foundDone = true
		}
	}
	if !foundError {
		t.Error("Should emit error event")
	}
	if !foundDone {
		t.Error("Should emit [DONE] after error")
	}
}

func TestAnthropicStreamState_DropAfterFinish(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := NewAnthropicStreamState(logger, 0)

	emitted := []string{}
	emit := func(event string, data interface{}) {
		emitted = append(emitted, event)
	}

	// Send finish_reason
	chunk1 := &ChatCompletionChunk{
		ID:      "chatcmpl-123",
		Object:  "chat.completion.chunk",
		Created: 1234567890,
		Model:   "gpt-4",
		Choices: []ChatCompletionChoiceDelta{
			{
				Index: 0,
				Delta: ChatMessageDelta{Content: ""},
				FinishReason: "stop",
			},
		},
	}
	state.ProcessChatChunk(chunk1, emit)

	// Send more content after finish_reason - should be dropped
	chunk2 := &ChatCompletionChunk{
		ID:      "chatcmpl-123",
		Object:  "chat.completion.chunk",
		Created: 1234567890,
		Model:   "gpt-4",
		Choices: []ChatCompletionChoiceDelta{
			{
				Index: 0,
				Delta: ChatMessageDelta{Content: "extra content"},
				FinishReason: "",
			},
		},
	}
	state.ProcessChatChunk(chunk2, emit)

	// Should have dropped content count
	dropped := state.GetDroppedContentCount()
	if dropped < len("extra content") {
		t.Errorf("Expected dropped content >= %d, got %d", len("extra content"), dropped)
	}
}

func TestResponsesStreamState_Basic(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := NewResponsesStreamState(logger, "resp-123", "gpt-4", false, 0)

	emitted := []string{}
	emit := func(eventType string, data interface{}) {
		emitted = append(emitted, eventType)
	}

	event := map[string]interface{}{
		"type":         "response.output_text.delta",
		"delta":        "Hello",
		"item_id":      "item-1",
		"output_index": 0,
	}

	err := state.ProcessResponsesEvent(event, emit)
	if err != nil {
		t.Fatalf("ProcessResponsesEvent failed: %v", err)
	}

	// Should emit response.created and response.output_text.delta
	foundCreated := false
	foundDelta := false
	for _, e := range emitted {
		if e == "response.created" {
			foundCreated = true
		}
		if e == "response.output_text.delta" {
			foundDelta = true
		}
	}
	if !foundCreated {
		t.Error("Should emit response.created")
	}
	if !foundDelta {
		t.Error("Should emit response.output_text.delta")
	}
}

func TestResponsesStreamState_Completed(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := NewResponsesStreamState(logger, "resp-123", "gpt-4", false, 0)

	emitted := []string{}
	emit := func(eventType string, data interface{}) {
		emitted = append(emitted, eventType)
	}

	// First emit a delta
	event1 := map[string]interface{}{
		"type":         "response.output_text.delta",
		"delta":        "Hello",
		"item_id":      "item-1",
		"output_index": 0,
	}
	state.ProcessResponsesEvent(event1, emit)

	// Then emit completed
	event2 := map[string]interface{}{
		"type": "response.completed",
		"response": map[string]interface{}{
			"id":         "resp-123",
			"object":     "response",
			"created_at": 1234567890,
			"model":      "gpt-4",
			"output":     []interface{}{},
			"status":     "completed",
		},
	}
	state.ProcessResponsesEvent(event2, emit)

	// Should emit response.completed and [DONE]
	foundCompleted := false
	foundDone := false
	for _, e := range emitted {
		if e == "response.completed" {
			foundCompleted = true
		}
		if e == "[DONE]" {
			foundDone = true
		}
	}
	if !foundCompleted {
		t.Error("Should emit response.completed")
	}
	if !foundDone {
		t.Error("Should emit [DONE]")
	}
}

func TestResponsesStreamState_Error(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := NewResponsesStreamState(logger, "resp-123", "gpt-4", false, 0)

	emitted := []string{}
	emit := func(eventType string, data interface{}) {
		emitted = append(emitted, eventType)
	}

	event := map[string]interface{}{
		"type": "response.failed",
		"error": map[string]interface{}{
			"type":    "rate_limit_exceeded",
			"message": "Rate limit exceeded",
		},
	}

	err := state.ProcessResponsesEvent(event, emit)
	if err == nil {
		t.Error("Expected error for failed response")
	}

	// Should emit response.failed and [DONE]
	foundFailed := false
	foundDone := false
	for _, e := range emitted {
		if e == "response.failed" {
			foundFailed = true
		}
		if e == "[DONE]" {
			foundDone = true
		}
	}
	if !foundFailed {
		t.Error("Should emit response.failed")
	}
	if !foundDone {
		t.Error("Should emit [DONE] after error")
	}
}

func TestSSEEvent_Write(t *testing.T) {
	var buf []byte
	w := &bufferWriter{data: &buf}

	// Test data event
	err := WriteSSE(w, SSEEvent{
		Event: "message",
		Data:  map[string]string{"key": "value"},
	})
	if err != nil {
		t.Fatalf("WriteSSE failed: %v", err)
	}
	output := string(*w.data)
	if !contains(output, "event: message") {
		t.Errorf("Missing event field: %s", output)
	}
	if !contains(output, "\"key\":\"value\"") {
		t.Errorf("Missing data: %s", output)
	}

	// Test comment (heartbeat)
	w.data = &[]byte{}
	err = WriteSSE(w, SSEEvent{
		Comment: "heartbeat",
	})
	if err != nil {
		t.Fatalf("WriteSSE comment failed: %v", err)
	}
	output = string(*w.data)
	if output != ": heartbeat\n\n" {
		t.Errorf("Heartbeat format wrong: %q", output)
	}

	// Test [DONE]
	w.data = &[]byte{}
	err = WriteSSE(w, SSEEvent{
		Done: true,
	})
	if err != nil {
		t.Fatalf("WriteSSE done failed: %v", err)
	}
	output = string(*w.data)
	if output != "data: [DONE]\n\n" {
		t.Errorf("DONE format wrong: %q", output)
	}
}

type bufferWriter struct {
	data *[]byte
}

func (b *bufferWriter) Write(p []byte) (int, error) {
	*b.data = append(*b.data, p...)
	return len(p), nil
}

func (b *bufferWriter) Flush() {
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > len(substr) && findSubstring(s, substr))
}

func findSubstring(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func TestHeartbeatEmitter(t *testing.T) {
	var buf []byte
	w := &bufferWriter{data: &buf}

	emitter := NewHeartbeatEmitter(w, 10*time.Millisecond)
	emitter.Start()

	// Call MaybeEmit multiple times with small sleeps to simulate events
	// The ticker updates lastEmit, then MaybeEmit writes if enough time passed
	for i := 0; i < 10; i++ {
		time.Sleep(20 * time.Millisecond)
		err := emitter.MaybeEmit()
		if err != nil {
			t.Fatalf("MaybeEmit failed: %v", err)
		}
	}

	emitter.Stop()

	output := string(buf)
	if !contains(output, ": heartbeat") {
		t.Errorf("Expected heartbeat in output: %s", output)
	}
}