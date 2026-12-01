package compatibility

import (
	"testing"

	"go.uber.org/zap"
)

func TestResponsesStreamState_LongToolArguments(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := NewResponsesStreamState(logger, "resp-123", "gpt-4", true, 0)
	defer state.Close()

	var events []SSEEvent
	emit := func(eventType string, data interface{}) {
		evt := SSEEvent{Event: eventType, Data: data}
		if eventType == "[DONE]" {
			evt.Done = true
		}
		events = append(events, evt)
	}

	// Function call arguments delta in fragments (longtool mode)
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
		event := map[string]interface{}{
			"type":         "response.function_call_arguments.delta",
			"delta":        frag,
			"item_id":      "item-1",
			"output_index": 0,
			"call_id":      "call_1",
			"name":         "test_tool",
		}
		err := state.ProcessResponsesEvent(event, emit)
		if err != nil {
			t.Fatalf("ProcessResponsesEvent error: %v", err)
		}
	}

	// Completed event
	completedEvent := map[string]interface{}{
		"type": "response.completed",
		"response": map[string]interface{}{
			"id":         "resp-123",
			"object":     "response",
			"created_at": 1234567890,
			"model":      "gpt-4",
			"output": []interface{}{
				map[string]interface{}{
					"type":      "function_call",
					"id":        "item-1",
					"call_id":   "call_1",
					"name":      "test_tool",
					"arguments": `{"query":"hello world","n":42}`,
				},
			},
			"status": "completed",
		},
	}
	err := state.ProcessResponsesEvent(completedEvent, emit)
	if err != nil {
		t.Fatalf("ProcessResponsesEvent error: %v", err)
	}

	// Verify all function_call_arguments.delta events were emitted
	funcCallDeltas := 0
	for _, e := range events {
		if e.Event == "response.function_call_arguments.delta" {
			funcCallDeltas++
			data := e.Data.(ResponseFunctionCallArgumentsDeltaEvent)
			if data.Delta != fragments[funcCallDeltas-1] {
				t.Errorf("Fragment %d mismatch: expected %q, got %q", funcCallDeltas, fragments[funcCallDeltas-1], data.Delta)
			}
		}
	}
	if funcCallDeltas != len(fragments) {
		t.Errorf("Expected %d function_call_arguments.delta events, got %d", len(fragments), funcCallDeltas)
	}

	// Verify response.completed was emitted
	completedFound := false
	for _, e := range events {
		if e.Event == "response.completed" {
			completedFound = true
			data := e.Data.(ResponseCompletedEvent)
			if data.Response.Output == nil || len(data.Response.Output) == 0 {
				t.Error("Expected output in completed response")
			}
		}
	}
	if !completedFound {
		t.Error("Expected response.completed event")
	}

	// Verify [DONE] was emitted
	doneFound := false
	for _, e := range events {
		if e.Done {
			doneFound = true
		}
	}
	if !doneFound {
		t.Error("Expected [DONE] terminator")
	}
}
