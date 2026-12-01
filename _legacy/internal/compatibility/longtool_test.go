package compatibility

import (
	"encoding/json"
	"testing"

	"go.uber.org/zap"
)

func TestAnthropicStreamState_LongToolArguments(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := NewAnthropicStreamState(logger, 0)
	defer state.Close()

	var events []SSEEvent
	emit := func(event string, data interface{}) {
		evt := SSEEvent{Event: event, Data: data}
		if event == "[DONE]" {
			evt.Done = true
		}
		events = append(events, evt)
	}

	// Tool start
	chunk1 := &ChatCompletionChunk{
		ID:    "chatcmpl-123",
		Model: "gpt-4",
		Choices: []ChatCompletionChoiceDelta{
			{
				Index: 0,
				Delta: ChatMessageDelta{
					ToolCalls: []ChatToolCallDelta{
						{
							Index: 0,
							ID:    "call_1",
							Type:  "function",
							Function: ChatFunctionDelta{
								Name:      "test_tool",
								Arguments: "",
							},
						},
					},
				},
			},
		},
	}

	err := state.ProcessChatChunk(chunk1, emit)
	if err != nil {
		t.Fatalf("ProcessChatChunk error: %v", err)
	}

	// Arguments in many fragments (longtool mode)
	fragments := []string{
		`{"que`,
		`ry":"`,
		`hello`,
		` wor`,
		`ld","`,
		`n":`,
		`42}`,
	}

	for _, frag := range fragments {
		chunk := &ChatCompletionChunk{
			ID:    "chatcmpl-123",
			Model: "gpt-4",
			Choices: []ChatCompletionChoiceDelta{
				{
					Index: 0,
					Delta: ChatMessageDelta{
						ToolCalls: []ChatToolCallDelta{
							{
								Index: 0,
								Function: ChatFunctionDelta{
									Arguments: frag,
								},
							},
						},
					},
				},
			},
		}
		err = state.ProcessChatChunk(chunk, emit)
		if err != nil {
			t.Fatalf("ProcessChatChunk error: %v", err)
		}
	}

	// Finish
	chunkFinish := &ChatCompletionChunk{
		ID:    "chatcmpl-123",
		Model: "gpt-4",
		Choices: []ChatCompletionChoiceDelta{
			{
				Index:        0,
				Delta:        ChatMessageDelta{},
				FinishReason: "tool_calls",
			},
		},
	}

	err = state.ProcessChatChunk(chunkFinish, emit)
	if err != nil {
		t.Fatalf("ProcessChatChunk error: %v", err)
	}

	// Verify accumulated JSON is valid
	state.mu.Lock()
	block := state.blocks[0]
	state.mu.Unlock()

	var parsed map[string]interface{}
	err = json.Unmarshal([]byte(block.ToolArgs), &parsed)
	if err != nil {
		t.Errorf("Accumulated JSON is not valid: %s, error: %v", block.ToolArgs, err)
	}
	if parsed["query"] != "hello world" {
		t.Errorf("Expected query=hello world, got %v", parsed["query"])
	}
	if parsed["n"] != float64(42) {
		t.Errorf("Expected n=42, got %v", parsed["n"])
	}

	// Verify all input_json_delta events were emitted
	inputDeltas := 0
	for _, e := range events {
		if e.Event == "content_block_delta" {
			data := e.Data.(map[string]interface{})
			if delta, ok := data["delta"].(map[string]interface{}); ok {
				if delta["type"] == "input_json_delta" {
					inputDeltas++
				}
			}
		}
	}
	if inputDeltas != len(fragments) {
		t.Errorf("Expected %d input_json_delta events, got %d", len(fragments), inputDeltas)
	}

	// Verify content_block_stop was emitted
	toolStops := 0
	for _, e := range events {
		if e.Event == "content_block_stop" {
			data := e.Data.(map[string]interface{})
			if getIndex(data["index"]) == 0 {
				toolStops++
			}
		}
	}
	if toolStops != 1 {
		t.Errorf("Expected 1 content_block_stop, got %d", toolStops)
	}
}

func getIndex(v interface{}) int {
	switch val := v.(type) {
	case int:
		return val
	case float64:
		return int(val)
	default:
		return -1
	}
}
