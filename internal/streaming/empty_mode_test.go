package streaming

import (
	"bytes"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/compatibility"
	"go.uber.org/zap"
)

func TestEmptyMode_SSEParserEmptyStream(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Empty stream: just [DONE] with no content chunks
	data := []byte("data: [DONE]\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}
	parser.Close()

	frames := []*SSEFrame{}
	for frame := range parser.Frames() {
		frames = append(frames, frame)
	}

	if len(frames) != 1 || !frames[0].IsDone {
		t.Errorf("Expected 1 frame with IsDone, got %d frames", len(frames))
	}
}

func TestEmptyMode_AnthropicStreamStateEmptyContent(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := compatibility.NewAnthropicStreamState(logger, 0)
	defer state.Close()

	var events []compatibility.SSEEvent
	emit := func(event string, data interface{}) {
		evt := compatibility.SSEEvent{Event: event, Data: data}
		if event == "[DONE]" {
			evt.Done = true
		}
		events = append(events, evt)
	}

	// Chunk with finish_reason but no content
	chunk := &compatibility.ChatCompletionChunk{
		ID:    "chatcmpl-123",
		Model: "gpt-4",
		Choices: []compatibility.ChatCompletionChoiceDelta{
			{
				Index:        0,
				Delta:        compatibility.ChatMessageDelta{},
				FinishReason: "stop",
			},
		},
	}

	err := state.ProcessChatChunk(chunk, emit)
	if err != nil {
		t.Fatalf("ProcessChatChunk error: %v", err)
	}

	// Check events
	msgStartCount := 0
	msgStopCount := 0
	doneCount := 0
	for _, e := range events {
		if e.Event == "message_start" {
			msgStartCount++
		}
		if e.Event == "message_stop" {
			msgStopCount++
		}
		if e.Done {
			doneCount++
		}
	}

	if msgStartCount != 1 || msgStopCount != 1 || doneCount != 1 {
		t.Errorf("Expected 1 message_start, 1 message_stop, 1 [DONE], got %d, %d, %d", msgStartCount, msgStopCount, doneCount)
	}
}

func TestEmptyMode_ModeEmptyHandler(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	modeHandler := NewStreamingModeHandler(ModeEmpty, config)
	
	// Create a frame with empty choices (valid for empty mode)
	emptyChoicesFrame := &SSEFrame{
		Data: `{"choices": []}`,
		Raw:  []byte(`data: {"choices": []}\n\n`),
	}
	
	processedFrame, err := modeHandler.HandleFrame(emptyChoicesFrame)
	if err != nil {
		t.Fatalf("HandleFrame error: %v", err)
	}
	if processedFrame == nil {
		t.Error("ModeEmpty dropped empty choices frame")
	}
}

func TestEmptyMode_NativePassthrough(t *testing.T) {
	var buf bytes.Buffer
	nativeConfig := &NativeEmitterConfig{
		Reader:           bytes.NewReader([]byte("data: [DONE]\n\n")),
		Writer:           &buf,
		Logger:           zap.NewNop(),
		EnableHeartbeats: false,
	}

	nativeEmitter := NewNativeEmitter(nativeConfig)
	err := nativeEmitter.Start()
	if err != nil {
		t.Fatalf("NativeEmitter start error: %v", err)
	}
	nativeEmitter.Wait()
	output := buf.String()
	if output != "data: [DONE]\n\n" {
		t.Errorf("Native passthrough output mismatch: %q", output)
	}
}

func TestEmptyMode_EmptyChoicesArray(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)
	
	data := []byte("data: {\"choices\": []}\n\ndata: [DONE]\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}
	parser.Close()
	count := 0
	for range parser.Frames() {
		count++
	}
	if count < 2 {
		t.Errorf("Expected 2+ frames, got %d", count)
	}
}

func TestEmptyMode_ContractCompliance(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	frames := []*SSEFrame{
		{Data: `[DONE]`, IsDone: true, Raw: []byte("data: [DONE]\n\n")},
	}
	
	checker := NewContractComplianceChecker(logger)
	violations := checker.CheckChatCompletionsStream(frames)
	if len(violations) != 0 {
		t.Errorf("Contract violations: %v", violations)
	}
}

func TestEmptyMode_HeartbeatCleanBoundary(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	config.IdleTimeout = 10 * time.Millisecond
	config.HeartbeatInterval = 10 * time.Millisecond
	config.EnableHeartbeats = true
	parser := NewSSEParser(config)

	data := []byte("data: {\"content\": \"start\"}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	// Wait for heartbeat
	time.Sleep(50 * time.Millisecond)

	parser.Close()

	heartbeatReceived := false
	for frame := range parser.Frames() {
		if frame.Event == ":" && bytes.Contains(frame.Raw, []byte("heartbeat")) {
			heartbeatReceived = true
		}
	}
	if !heartbeatReceived {
		t.Error("No heartbeat received during idle")
	}
}

func TestEmptyMode_DuplicateFinish(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Two finish_reason chunks
	data := []byte("data: {\"finish_reason\": \"stop\"}\n\ndata: {\"finish_reason\": \"stop\"}\n\ndata: [DONE]\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}
	parser.Close()

	doneCount := 0
	for frame := range parser.Frames() {
		if frame.IsDone {
			doneCount++
		}
	}
	if doneCount != 1 {
		t.Errorf("Expected 1 [DONE], got %d", doneCount)
	}
}

func TestEmptyMode_MidstreamError(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Use midstream_error mode to trigger error handling
	modeHandler := NewStreamingModeHandler(ModeMidstreamError, config)

	data := []byte("data: {\"error\": {\"message\": \"upstream exploded\", \"type\": \"server_error\"}}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}
	parser.Close()

	errorFrameFound := false
	for frame := range parser.Frames() {
		// Apply mode handler
		processedFrame, err := modeHandler.HandleFrame(frame)
		if err != nil {
			t.Fatalf("HandleFrame error: %v", err)
		}
		if processedFrame != nil && processedFrame.Event == "error" {
			errorFrameFound = true
			break
		}
	}
	if !errorFrameFound {
		t.Error("Midstream error not surfaced as error event")
	}
}

func TestEmptyMode_NoContentAfterFinish(t *testing.T) {
	logger, _ := zap.NewDevelopment()
	state := compatibility.NewAnthropicStreamState(logger, 0)
	defer state.Close()

	var events []compatibility.SSEEvent
	emit := func(event string, data interface{}) {
		evt := compatibility.SSEEvent{Event: event, Data: data}
		if event == "[DONE]" {
			evt.Done = true
		}
		events = append(events, evt)
	}

	// First chunk with finish_reason
	chunk1 := &compatibility.ChatCompletionChunk{
		ID:    "chatcmpl-123",
		Model: "gpt-4",
		Choices: []compatibility.ChatCompletionChoiceDelta{
			{
				Index:        0,
				Delta:        compatibility.ChatMessageDelta{Content: "Hello"},
				FinishReason: "stop",
			},
		},
	}

	err := state.ProcessChatChunk(chunk1, emit)
	if err != nil {
		t.Fatalf("ProcessChatChunk error: %v", err)
	}

	// Second chunk after finish - content should be dropped
	chunk2 := &compatibility.ChatCompletionChunk{
		ID:    "chatcmpl-123",
		Model: "gpt-4",
		Choices: []compatibility.ChatCompletionChoiceDelta{
			{
				Index: 0,
				Delta: compatibility.ChatMessageDelta{Content: " world"},
			},
		},
	}

	err = state.ProcessChatChunk(chunk2, emit)
	if err != nil {
		t.Fatalf("ProcessChatChunk error: %v", err)
	}

	// Check that no content events after message_stop
	contentAfterFinish := 0
	finishSeen := false
	for _, e := range events {
		if e.Event == "message_stop" {
			finishSeen = true
			continue
		}
		if finishSeen && (e.Event == "content_block_delta" || e.Event == "content_block_start") {
			contentAfterFinish++
		}
	}
	if contentAfterFinish > 0 {
		t.Errorf("Expected no content events after message_stop, got %d", contentAfterFinish)
	}
	
	// Dropped content should be counted
	if state.GetDroppedContentCount() != len(" world") {
		t.Errorf("Expected dropped content count %d, got %d", len(" world"), state.GetDroppedContentCount())
	}
}
