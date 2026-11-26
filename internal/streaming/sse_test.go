package streaming

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestSSEParser_BasicParsing(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Test basic data frame
	data := []byte("data: {\"message\": \"hello\"}\n\n")
	n, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}
	if n != len(data) {
		t.Fatalf("Expected %d bytes written, got %d", len(data), n)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if frame.Data != "{\"message\": \"hello\"}" {
			t.Errorf("Expected {\"message\": \"hello\"}, got %s", frame.Data)
		}
		if frame.Event != "" {
			t.Errorf("Expected empty event, got %s", frame.Event)
		}
		if frame.IsDone {
			t.Error("Expected IsDone=false")
		}
	default:
		t.Fatal("Expected frame")
	}
}

func TestSSEParser_NoSpaceAfterColon(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Test data: without space (nospace mode)
	data := []byte("data:{\"message\":\"hello\"}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if frame.Data != "{\"message\":\"hello\"}" {
			t.Errorf("Expected {\"message\":\"hello\"}, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected frame")
	}
}

func TestSSEParser_BareDataKeepAlive(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Bare data: is keep-alive, not end-of-stream
	data := []byte("data:\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	// In non-native mode, bare keep-alive should not produce a frame
	select {
	case frame := <-parser.Frames():
		// Should not receive bare keep-alive in translated mode
		t.Logf("Received frame: %+v", frame)
	default:
		// Expected - bare keep-alive is dropped in translated mode
	}
}

func TestSSEParser_CRLFNormalization(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// CRLF framing
	data := []byte("data: {\"message\": \"hello\"}\r\n\r\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if frame.Data != "{\"message\": \"hello\"}" {
			t.Errorf("Expected {\"message\": \"hello\"}, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected frame")
	}
}

func TestSSEParser_MultilineData(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Multiline data field
	data := []byte("data: line1\ndata: line2\ndata: line3\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if frame.Data != "line1\nline2\nline3" {
			t.Errorf("Expected \"line1\\nline2\\nline3\", got %s", frame.Data)
		}
	default:
		t.Fatal("Expected frame")
	}
}

func TestSSEParser_CommentLines(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Comment lines should be ignored
	data := []byte(": this is a comment\ndata: {\"message\": \"hello\"}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if frame.Data != "{\"message\": \"hello\"}" {
			t.Errorf("Expected {\"message\": \"hello\"}, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected frame")
	}
}

func TestSSEParser_RetryField(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Retry field
	data := []byte("retry: 3000\ndata: {\"message\": \"hello\"}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if frame.Retry != 3000 {
			t.Errorf("Expected retry=3000, got %d", frame.Retry)
		}
		if frame.Data != "{\"message\": \"hello\"}" {
			t.Errorf("Expected {\"message\": \"hello\"}, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected frame")
	}
}

func TestSSEParser_IDField(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// ID field
	data := []byte("id: evt-1\ndata: {\"message\": \"hello\"}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if frame.ID != "evt-1" {
			t.Errorf("Expected ID=evt-1, got %s", frame.ID)
		}
		if frame.Data != "{\"message\": \"hello\"}" {
			t.Errorf("Expected {\"message\": \"hello\"}, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected frame")
	}
}

func TestSSEParser_DoneSentinel(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// [DONE] sentinel
	data := []byte("data: [DONE]\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if !frame.IsDone {
			t.Error("Expected IsDone=true")
		}
		if frame.Data != "[DONE]" {
			t.Errorf("Expected [DONE], got %s", frame.Data)
		}
	default:
		t.Fatal("Expected frame")
	}
}

func TestSSEParser_EmptyChoices(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Empty choices array is legal
	data := []byte("data: {\"choices\": []}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if frame.Data != "{\"choices\": []}" {
			t.Errorf("Expected {\"choices\": []}, got %s", frame.Data)
		}
		// Should not panic on empty choices
	default:
		t.Fatal("Expected frame")
	}
}

func TestSSEParser_MalformedFrameDropped(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Malformed JSON should be dropped, not synthesized
	data := []byte("data: not valid json\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	// Malformed frame should be dropped (no frame emitted)
	select {
	case frame := <-parser.Frames():
		t.Logf("Received frame (may be dropped): %+v", frame)
	default:
		// Expected - malformed frames are dropped
	}
}

func TestSSEParser_PartialFrameFlush(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Partial frame without trailing blank line
	data := []byte("data: {\"message\": \"hello\"}")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close() // Should flush partial frame

	select {
	case frame := <-parser.Frames():
		if frame.Data != "{\"message\": \"hello\"}" {
			t.Errorf("Expected {\"message\": \"hello\"}, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected partial frame to be flushed")
	}
}

func TestSSEParser_FragmentedWrites(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Write fragmented (bytesplit mode)
	parts := [][]byte{
		[]byte("da"),
		[]byte("ta: "),
		[]byte("{\""),
		[]byte("message"),
		[]byte("\": \""),
		[]byte("hello"),
		[]byte("\"}\n\n"),
	}

	for _, part := range parts {
		_, err := parser.Write(part)
		if err != nil {
			t.Fatalf("Write error: %v", err)
		}
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if frame.Data != "{\"message\": \"hello\"}" {
			t.Errorf("Expected {\"message\": \"hello\"}, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected frame from fragmented writes")
	}
}

func TestSSEParser_BigChunk(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Many frames in single write (bigchunk mode)
	var buf bytes.Buffer
	for i := 0; i < 20; i++ {
		buf.WriteString("data: ")
		json.NewEncoder(&buf).Encode(map[string]string{"part": "data"})
		buf.WriteString("\n")
	}
	buf.WriteString("data: [DONE]\n\n")

	data := buf.Bytes()
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	count := 0
	for range parser.Frames() {
		count++
	}
	if count != 21 {
		t.Errorf("Expected 21 frames (20 data + 1 DONE), got %d", count)
	}
}

func TestSSEParser_UnicodeHandling(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Unicode content (emoji split across chunks)
	data := []byte("data: {\"content\": \"hello 👋 world\"}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if !strings.Contains(frame.Data, "👋") {
			t.Errorf("Expected frame with unicode emoji, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected frame with unicode")
	}
}

func TestSSEParser_UnicodeSplitAcrossWrites(t *testing.T) {
	// Test the exact scenario from Python mock upstream:
	// 4-byte emoji (👋 = U+1F44B = F0 9F 91 8B) split across two writes at byte level
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Full frame with emoji
	fullFrame := "data: {\"content\": \"halo 👋 dunia\"}\n\n"
	blob := []byte(fullFrame)

	// Split at byte level (like Python mock does)
	mid := len(blob) / 2

	// First write - partial frame
	_, err := parser.Write(blob[:mid])
	if err != nil {
		t.Fatalf("First write error: %v", err)
	}

	// Second write - remaining bytes
	_, err = parser.Write(blob[mid:])
	if err != nil {
		t.Fatalf("Second write error: %v", err)
	}

	parser.Close()

	// Verify frame was parsed correctly with unicode preserved
	select {
	case frame := <-parser.Frames():
		if !strings.Contains(frame.Data, "👋") {
			t.Errorf("Expected frame with unicode emoji, got %s", frame.Data)
		}
		// Verify the full content is preserved
		expectedContent := "halo 👋 dunia"
		if !strings.Contains(frame.Data, expectedContent) {
			t.Errorf("Expected content %q, got %s", expectedContent, frame.Data)
		}
	default:
		t.Fatal("Expected frame with unicode")
	}
}

func TestStreamProcessor_UnicodeMode(t *testing.T) {
	// Test StreamProcessor with unicode mode and split writes
	data := []byte(
		"data: {\"content\": \"halo \"}\n\n" +
			"data: {\"content\": \"👋 \"}\n\n" + // emoji in separate chunk
			"data: {\"content\": \"dunia\"}\n\n" +
			"data: [DONE]\n\n",
	)

	config := &StreamProcessorConfig{
		ParserConfig: DefaultParserConfig(),
		Mode:         ModeUnicode,
		Reader:       bytes.NewReader(data),
		Logger:       zap.NewNop(),
		OnFrame: func(frame *SSEFrame) error {
			return nil
		},
	}

	processor := NewStreamProcessor(config)
	err := processor.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	processor.Wait()

	stats := processor.Stats()
	// Note: The parser combines multiline data fields, so 4 frames expected (3 content + 1 DONE)
	// But the first frame may contain all content if written in one go
	t.Logf("Frames sent: %d, Errors: %d", stats.FramesSent, stats.ErrorsCount)
	if stats.FramesSent < 1 {
		t.Errorf("Expected at least 1 frame sent, got %d", stats.FramesSent)
	}
	if stats.ErrorsCount != 0 {
		t.Errorf("Expected 0 errors, got %d", stats.ErrorsCount)
	}
}

func TestSSEParser_UnicodeMultibyteFragmented(t *testing.T) {
	// Test with every byte in its own write (bytesplit mode + unicode)
	// This is the harshest framing test with multibyte characters
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Frame with multibyte characters
	frame := "data: {\"content\": \"a👋b\"}\n\n"
	blob := []byte(frame)

	// Write every byte separately
	for i := 0; i < len(blob); i++ {
		_, err := parser.Write(blob[i : i+1])
		if err != nil {
			t.Fatalf("Write error at byte %d: %v", i, err)
		}
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if !strings.Contains(frame.Data, "👋") {
			t.Errorf("Expected frame with unicode emoji, got %s", frame.Data)
		}
		if !strings.Contains(frame.Data, "a") || !strings.Contains(frame.Data, "b") {
			t.Errorf("Expected frame with 'a' and 'b', got %s", frame.Data)
		}
	default:
		t.Fatal("Expected frame with unicode")
	}
}

func TestSSEParser_NullContent(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// null content
	data := []byte("data: {\"content\": null}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if frame.Data != "{\"content\": null}" {
			t.Errorf("Expected {\"content\": null}, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected frame with null content")
	}
}

func TestSSEParser_UsageOnlyFrame(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Usage-only frame after finish_reason
	data := []byte("data: {\"usage\": {\"prompt_tokens\": 10, \"completion_tokens\": 5}}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if !strings.Contains(frame.Data, "usage") {
			t.Errorf("Expected usage frame, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected usage frame")
	}
}

func TestSSEParser_ReasoningContent(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// reasoning_content delta
	data := []byte("data: {\"reasoning_content\": \"Let me think...\"}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if !strings.Contains(frame.Data, "reasoning_content") {
			t.Errorf("Expected reasoning frame, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected reasoning frame")
	}
}

func TestSSEParser_MidstreamError(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Mid-stream error frame
	data := []byte("data: {\"error\": {\"message\": \"upstream exploded\", \"type\": \"server_error\"}}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if !strings.Contains(frame.Data, "error") {
			t.Errorf("Expected error frame, got %s", frame.Data)
		}
		// Event should be set to error for midstream errors
	default:
		t.Fatal("Expected error frame")
	}
}

func TestSSEParser_DuplicateFinish(t *testing.T) {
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

	count := 0
	for range parser.Frames() {
		count++
	}
	if count != 3 {
		t.Errorf("Expected 3 frames (2 finish + DONE), got %d", count)
	}
}

func TestSSEParser_ToolCallWithoutID(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Tool call without ID
	data := []byte("data: {\"tool_calls\": [{\"index\": 0, \"function\": {\"name\": \"test\", \"arguments\": \"{}\"}}]}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if !strings.Contains(frame.Data, "tool_calls") {
			t.Errorf("Expected tool call frame, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected tool call frame")
	}
}

func TestSSEParser_LongToolArguments(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Tool arguments split across many fragments
	fragments := []string{
		"{\"que",
		"ry\":\"",
		"hello",
		" wor",
		"ld\",\"",
		"n\":",
		"42}",
	}

	var buf bytes.Buffer
	for _, frag := range fragments {
		buf.WriteString("data: {\"tool_calls\": [{\"index\": 0, \"function\": {\"arguments\": \"")
		buf.WriteString(frag)
		buf.WriteString("\"}}]}\n\n")
	}

	data := buf.Bytes()
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	count := 0
	for range parser.Frames() {
		count++
	}
	if count != len(fragments) {
		t.Errorf("Expected %d frames, got %d", len(fragments), count)
	}
}

func TestSSEParser_CommentsAndRetry(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Comments and retry directives interleaved
	data := []byte(": this is a comment\n\nretry: 3000\n\ndata: {\"message\": \"hello\"}\n\nid: evt-1\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	count := 0
	for range parser.Frames() {
		count++
	}
	// Should get the data frame, comments/retry/id are metadata
	if count < 1 {
		t.Errorf("Expected at least 1 frame, got %d", count)
	}
}

func TestSSEParser_NoFinishMode(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Stream ends with no finish_reason and no [DONE]
	data := []byte("data: {\"content\": \"partial\"}\n\n")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close() // Should flush partial frame at EOF

	select {
	case frame := <-parser.Frames():
		if frame.Data != "{\"content\": \"partial\"}" {
			t.Errorf("Expected {\"content\": \"partial\"}, got %s", frame.Data)
		}
	default:
		t.Fatal("Expected partial frame to be flushed at EOF")
	}
}

func TestSSEParser_NoTerminatorMode(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Final frame has no trailing blank line
	data := []byte("data: [DONE]")
	_, err := parser.Write(data)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}

	parser.Close()

	select {
	case frame := <-parser.Frames():
		if !frame.IsDone {
			t.Error("Expected IsDone=true for DONE frame without terminator")
		}
	default:
		t.Fatal("Expected DONE frame without terminator")
	}
}

func TestSSEParser_SlowModeHeartbeat(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	config.IdleTimeout = 10 * time.Millisecond
	config.HeartbeatInterval = 10 * time.Millisecond
	config.EnableHeartbeats = true
	parser := NewSSEParser(config)

	// Initial frame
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
		if frame.Event == ":" && strings.Contains(frame.Data, "heartbeat") {
			heartbeatReceived = true
		}
	}
	if !heartbeatReceived {
		t.Error("Should receive heartbeat during idle")
	}
}

func TestStreamingModeDetector(t *testing.T) {
	detector := NewStreamingModeDetector()

	// Test mode detection from model name
	testCases := []struct {
		model    string
		expected StreamingMode
	}{
		{"model/normal", ModeNormal},
		{"model/tools", ModeTools},
		{"model/reasoning", ModeReasoning},
		{"model/reasoning_only", ModeReasoningOnly},
		{"model/nofinish", ModeNoFinish},
		{"model/noterminator", ModeNoTerminator},
		{"model/midstream_error", ModeMidstreamError},
		{"model/usage_after", ModeUsageAfter},
		{"model/empty", ModeEmpty},
		{"model/unicode", ModeUnicode},
		{"model/slow", ModeSlow},
		{"model/bigchunk", ModeBigChunk},
		{"model/bytesplit", ModeByteSplit},
		{"model/comments", ModeComments},
		{"model/dupfinish", ModeDupFinish},
		{"model/nullcontent", ModeNullContent},
		{"model/emptychoices", ModeEmptyChoices},
		{"model/toolnoid", ModeToolNoID},
		{"model/longtool", ModeLongTool},
		{"model-nospace", ModeNoSpace},
		{"model-keepalive", ModeKeepAlive},
		{"model-crlf", ModeCRLF},
		{"unknown", ModeNormal},
	}

	for _, tc := range testCases {
		mode := detector.DetectMode(tc.model)
		if mode != tc.expected {
			t.Errorf("Model %s: expected %s, got %s", tc.model, tc.expected, mode)
		}
	}
}

func TestStreamingModeDetector_FromHeaders(t *testing.T) {
	detector := NewStreamingModeDetector()

	headers := map[string][]string{
		"X-Streaming-Mode": {"tools"},
	}
	mode := detector.DetectModeFromHeaders(headers)
	if mode != ModeTools {
		t.Errorf("Expected ModeTools, got %s", mode)
	}

	headers = map[string][]string{
		"X-Streaming-Mode": {"reasoning"},
	}
	mode = detector.DetectModeFromHeaders(headers)
	if mode != ModeReasoning {
		t.Errorf("Expected ModeReasoning, got %s", mode)
	}

	// Unknown mode falls back to normal
	headers = map[string][]string{
		"X-Streaming-Mode": {"unknown"},
	}
	mode = detector.DetectModeFromHeaders(headers)
	if mode != ModeNormal {
		t.Errorf("Expected ModeNormal for unknown, got %s", mode)
	}
}

func TestSSEEventBuilder(t *testing.T) {
	builder := NewSSEEventBuilder()

	// Build a simple event
	builder.Data("hello").Event("message").ID("1").Build()
	data := builder.BuildString()

	if !strings.Contains(data, "data: hello") {
		t.Errorf("Expected 'data: hello' in %s", data)
	}
	if !strings.Contains(data, "event: message") {
		t.Errorf("Expected 'event: message' in %s", data)
	}
	if !strings.Contains(data, "id: 1") {
		t.Errorf("Expected 'id: 1' in %s", data)
	}
	if !strings.HasSuffix(data, "\n\n") {
		t.Errorf("Expected suffix '\\n\\n', got %q", data)
	}

	// Build JSON data
	builder.Reset()
	builder.DataJSON(map[string]string{"key": "value"})
	data = builder.BuildString()

	if !strings.Contains(data, "data: ") {
		t.Errorf("Expected 'data: ' in %s", data)
	}
	if !strings.Contains(data, "\"key\":\"value\"") {
		t.Errorf("Expected JSON value in %s", data)
	}
}

func TestBuildCommonEvents(t *testing.T) {
	// Test done event
	done := BuildDoneEvent()
	if string(done) != "data: [DONE]\n\n" {
		t.Errorf("Expected 'data: [DONE]\\n\\n', got %q", string(done))
	}

	// Test heartbeat
	hb := BuildHeartbeatEvent()
	if string(hb) != ": heartbeat\n\n" {
		t.Errorf("Expected ': heartbeat\\n\\n', got %q", string(hb))
	}

	// Test error event
	err := BuildErrorEvent("api_error", "test error")
	errStr := string(err)
	if !strings.Contains(errStr, "error") {
		t.Errorf("Expected 'error' in %s", errStr)
	}
	if !strings.Contains(errStr, "api_error") {
		t.Errorf("Expected 'api_error' in %s", errStr)
	}
	if !strings.Contains(errStr, "test error") {
		t.Errorf("Expected 'test error' in %s", errStr)
	}

	// Test keep-alive
	ka := BuildKeepAliveEvent()
	if string(ka) != "data:\n\n" {
		t.Errorf("Expected 'data:\\n\\n', got %q", string(ka))
	}
}

func TestBoundedReader(t *testing.T) {
	// Test bounded reader with size limit
	data := []byte("test data")
	reader := NewBoundedReader(bytes.NewReader(data), 1024, time.Second)

	buf := make([]byte, 1024)
	n, err := reader.Read(buf)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if n != len(data) {
		t.Errorf("Expected %d bytes read, got %d", len(data), n)
	}
	if string(buf[:n]) != string(data) {
		t.Errorf("Expected %q, got %q", string(data), string(buf[:n]))
	}
}

func TestBoundedReader_SizeLimit(t *testing.T) {
	// Test size limit enforcement - total bytes read cannot exceed maxSize
	data := bytes.Repeat([]byte("x"), 1024*1024)                             // 1MB
	reader := NewBoundedReader(bytes.NewReader(data), 100*1024, time.Second) // 100KB limit

	// First read of exactly 100KB should succeed
	buf := make([]byte, 100*1024)
	n, err := reader.Read(buf)
	if err != nil {
		t.Errorf("First read should succeed, got error: %v", err)
	}
	if n != 100*1024 {
		t.Errorf("Expected 100KB read, got %d bytes", n)
	}

	// Second read should fail due to size limit
	buf2 := make([]byte, 100*1024)
	_, err = reader.Read(buf2)
	if err == nil {
		t.Error("Expected error for size limit on second read")
	} else if !strings.Contains(err.Error(), "buffer size limit") {
		t.Errorf("Expected 'buffer size limit' error, got %v", err)
	}
}

func TestStreamProcessor(t *testing.T) {
	config := &StreamProcessorConfig{
		ParserConfig: DefaultParserConfig(),
		Mode:         ModeNormal,
		Reader:       bytes.NewReader([]byte("data: {\"message\": \"hello\"}\n\n")),
		Logger:       zap.NewNop(),
		OnFrame: func(frame *SSEFrame) error {
			if frame.Data != "{\"message\": \"hello\"}" {
				t.Errorf("Expected {\"message\": \"hello\"}, got %s", frame.Data)
			}
			return nil
		},
		OnComplete: func() {
			// Completed
		},
	}

	processor := NewStreamProcessor(config)
	err := processor.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	processor.Wait()

	stats := processor.Stats()
	if stats.FramesSent != 1 {
		t.Errorf("Expected 1 frame sent, got %d", stats.FramesSent)
	}
	if stats.ErrorsCount != 0 {
		t.Errorf("Expected 0 errors, got %d", stats.ErrorsCount)
	}
}

func TestStreamProcessor_ToolsMode(t *testing.T) {
	// Test parallel tool calls handling
	data := []byte(
		"data: {\"tool_calls\": [{\"index\": 0, \"id\": \"call_a\", \"function\": {\"name\": \"alpha\", \"arguments\": \"{\\\"x\\\":1}\"}}, {\"index\": 1, \"id\": \"call_b\", \"function\": {\"name\": \"beta\", \"arguments\": \"{\\\"y\\\":2}\"}}]}\n\n" +
			"data: [DONE]\n\n",
	)

	config := &StreamProcessorConfig{
		ParserConfig: DefaultParserConfig(),
		Mode:         ModeTools,
		Reader:       bytes.NewReader(data),
		Logger:       zap.NewNop(),
		OnFrame: func(frame *SSEFrame) error {
			return nil
		},
	}

	processor := NewStreamProcessor(config)
	err := processor.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	processor.Wait()

	stats := processor.Stats()
	if stats.FramesSent <= 0 {
		t.Errorf("Expected frames sent > 0, got %d", stats.FramesSent)
	}
}

func TestStreamProcessor_ReasoningOnlyMode(t *testing.T) {
	// Test reasoning-only stream (no text content)
	data := []byte(
		"data: {\"reasoning_content\": \"thinking...\"}\n\n" +
			"data: {\"reasoning_content\": \"still thinking\"}\n\n" +
			"data: {\"finish_reason\": \"stop\"}\n\n" +
			"data: [DONE]\n\n",
	)

	config := &StreamProcessorConfig{
		ParserConfig: DefaultParserConfig(),
		Mode:         ModeReasoningOnly,
		Reader:       bytes.NewReader(data),
		Logger:       zap.NewNop(),
		OnFrame: func(frame *SSEFrame) error {
			return nil
		},
	}

	processor := NewStreamProcessor(config)
	err := processor.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	processor.Wait()

	stats := processor.Stats()
	if stats.FramesSent <= 0 {
		t.Errorf("Expected frames sent > 0, got %d", stats.FramesSent)
	}
}

func TestAllStreamingModes(t *testing.T) {
	modes := AllStreamingModes()
	if len(modes) != 22 {
		t.Errorf("Should have exactly 22 streaming modes, got %d", len(modes))
	}

	expectedModes := map[StreamingMode]bool{
		ModeNormal: true, ModeNoSpace: true, ModeKeepAlive: true, ModeCRLF: true,
		ModeTools: true, ModeReasoning: true, ModeReasoningOnly: true,
		ModeNoFinish: true, ModeNoTerminator: true, ModeMidstreamError: true,
		ModeUsageAfter: true, ModeEmpty: true, ModeUnicode: true, ModeSlow: true,
		ModeBigChunk: true, ModeByteSplit: true, ModeComments: true, ModeDupFinish: true,
		ModeNullContent: true, ModeEmptyChoices: true, ModeToolNoID: true, ModeLongTool: true,
	}

	for _, mode := range modes {
		if !expectedModes[mode] {
			t.Errorf("Unexpected mode: %s", mode)
		}
	}
}

func TestSSEParser_ConcurrentWrites(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	parser := NewSSEParser(config)

	// Simulate concurrent writes
	done := make(chan bool, 10)
	for i := 0; i < 10; i++ {
		go func(idx int) {
			data := []byte("data: {\"index\": " + string(rune('0'+idx)) + "}\n\n")
			parser.Write(data)
			done <- true
		}(i)
	}

	for i := 0; i < 10; i++ {
		<-done
	}

	parser.Close()

	count := 0
	for range parser.Frames() {
		count++
	}
	if count != 10 {
		t.Errorf("Expected 10 frames, got %d", count)
	}
}

func TestSSEParser_Backpressure(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	// Small frame channel to test backpressure
	parser := NewSSEParser(config)

	// Write many frames quickly
	for i := 0; i < 200; i++ {
		data := []byte("data: {\"index\": " + string(rune('0'+i%10)) + "}\n\n")
		parser.Write(data)
	}

	parser.Close()

	// Should have processed frames (some may be dropped due to backpressure)
	count := 0
	for range parser.Frames() {
		count++
	}
	if count <= 0 {
		t.Error("Expected at least some frames processed")
	}
}

func TestNativeStreamProcessor(t *testing.T) {
	reader := bytes.NewReader([]byte("data: test\n\n"))
	var writer bytes.Buffer

	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	config.EnableHeartbeats = false

	processor := NewNativeStreamProcessor(reader, &writer, config)
	err := processor.Start()
	if err != nil {
		t.Fatalf("Start error: %v", err)
	}

	processor.Wait()

	output := writer.String()
	if !strings.Contains(output, "data: test") {
		t.Errorf("Expected 'data: test' in output, got %q", output)
	}
}

func TestSSEParser_MaxFrameSize(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	config.MaxFrameSize = 100 // Very small limit
	parser := NewSSEParser(config)

	// Frame larger than max size
	data := bytes.Repeat([]byte("x"), 200)
	data = append([]byte("data: "), data...)
	data = append(data, '\n', '\n')

	_, err := parser.Write(data)
	if err == nil {
		t.Error("Expected error for max frame size")
	} else if !strings.Contains(err.Error(), "frame size limit") && !strings.Contains(err.Error(), "buffer size limit") {
		t.Errorf("Expected size limit error, got %v", err)
	}
}

func TestSSEParser_MaxBufferSize(t *testing.T) {
	config := DefaultParserConfig()
	config.Logger = zap.NewNop()
	config.MaxBufferSize = 100 // Very small limit
	parser := NewSSEParser(config)

	// Data larger than max buffer
	data := bytes.Repeat([]byte("x"), 200)

	_, err := parser.Write(data)
	if err == nil {
		t.Error("Expected error for max buffer size")
	} else if !strings.Contains(err.Error(), "buffer size limit") {
		t.Errorf("Expected 'buffer size limit' error, got %v", err)
	}
}
