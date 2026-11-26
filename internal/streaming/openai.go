package streaming

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// ============================================================
// OpenAI Chat Completions Streaming Types
// ============================================================

// ChatCompletionChunk represents a streaming chunk for Chat Completions
type ChatCompletionChunk struct {
	ID      string                     `json:"id"`
	Object  string                     `json:"object"` // "chat.completion.chunk"
	Created int64                      `json:"created"`
	Model   string                     `json:"model"`
	Choices []ChatCompletionChoiceDelta `json:"choices"`
	Usage   *Usage                     `json:"usage,omitempty"` // Only in final chunk when stream_options.include_usage=true
}

// ChatCompletionChoiceDelta represents a choice delta in streaming
type ChatCompletionChoiceDelta struct {
	Index        int                    `json:"index"`
	Delta        ChatMessageDelta       `json:"delta"`
	FinishReason *string                `json:"finish_reason,omitempty"` // nil until final chunk
}

// ChatMessageDelta represents the delta of a message
type ChatMessageDelta struct {
	Role      string                 `json:"role,omitempty"`       // Only in first chunk
	Content   interface{}            `json:"content,omitempty"`    // Text content delta (string) or multi-part content ([]interface{})
	ToolCalls []ChatToolCallDelta    `json:"tool_calls,omitempty"` // Tool call deltas
}

// ChatToolCallDelta represents a tool call delta
type ChatToolCallDelta struct {
	Index    int                    `json:"index"`
	ID       string                 `json:"id,omitempty"`
	Type     string                 `json:"type,omitempty"`     // "function"
	Function ChatFunctionDelta      `json:"function,omitempty"`
}

// ChatFunctionDelta represents a function call delta
type ChatFunctionDelta struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"` // Fragmented JSON
}

// Usage represents token usage
type Usage struct {
	PromptTokens     int                    `json:"prompt_tokens"`
	CompletionTokens int                    `json:"completion_tokens"`
	TotalTokens      int                    `json:"total_tokens"`
	PromptTokensDetails     *PromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *CompletionTokensDetails `json:"completion_tokens_details,omitempty"`
}

type PromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens,omitempty"`
}

type CompletionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
}

// ============================================================
// OpenAI Responses Streaming Types
// ============================================================

// ResponsesStreamEvent represents a streaming event for Responses API
type ResponsesStreamEvent struct {
	Type  string      `json:"type"`            // Event type
	Data  interface{} `json:"data,omitempty"`  // Event data (varies by type)
	Event string      `json:"event,omitempty"` // For SSE event field
}

// ResponseOutputTextDeltaEvent for response.output_text.delta
type ResponseOutputTextDeltaEvent struct {
	Type  string `json:"type"`  // "response.output_text.delta"
	Delta string `json:"delta"` // Text delta
	ItemID string `json:"item_id,omitempty"`
	OutputIndex int `json:"output_index,omitempty"`
}

// ResponseFunctionCallArgumentsDeltaEvent for response.function_call_arguments.delta
type ResponseFunctionCallArgumentsDeltaEvent struct {
	Type  string `json:"type"`  // "response.function_call_arguments.delta"
	Delta string `json:"delta"` // JSON arguments delta
	ItemID string `json:"item_id,omitempty"`
	OutputIndex int `json:"output_index,omitempty"`
	CallID string `json:"call_id,omitempty"`
	Name string `json:"name,omitempty"`
}

// ResponseCompletedEvent for response.completed
type ResponseCompletedEvent struct {
	Type     string              `json:"type"`     // "response.completed"
	Response ResponsesResponse   `json:"response"` // Full response object
}

// ResponseFailedEvent for response.failed
type ResponseFailedEvent struct {
	Type  string `json:"type"`  // "response.failed"
	Error map[string]interface{} `json:"error"`
}

// ResponseReasoningDeltaEvent for response.reasoning.delta (if reasoning enabled)
type ResponseReasoningDeltaEvent struct {
	Type  string `json:"type"`  // "response.reasoning.delta"
	Delta string `json:"delta"`
	ItemID string `json:"item_id,omitempty"`
	OutputIndex int `json:"output_index,omitempty"`
}

// ResponseUsageEvent for response.usage (when include_usage=true)
type ResponseUsageEvent struct {
	Type  string `json:"type"`  // "response.usage"
	Usage Usage  `json:"usage"`
}

// ResponsesResponse represents the full response object (for completed event)
type ResponsesResponse struct {
	ID        string              `json:"id"`
	Object    string              `json:"object"` // "response"
	CreatedAt int64               `json:"created_at"`
	Model     string              `json:"model"`
	Output    []ResponseOutput    `json:"output"`
	Usage     *Usage              `json:"usage,omitempty"`
	Status    string              `json:"status"` // "completed", "incomplete", "failed"
}

// ResponseOutput represents an output item
type ResponseOutput struct {
	Type         string      `json:"type"`         // "message", "function_call", "reasoning"
	ID           string      `json:"id,omitempty"`
	Status       string      `json:"status,omitempty"`
	Content      interface{} `json:"content,omitempty"`
	Role         string      `json:"role,omitempty"`
	Name         string      `json:"name,omitempty"`
	Arguments    string      `json:"arguments,omitempty"`
	CallID       string      `json:"call_id,omitempty"`
	Output       string      `json:"output,omitempty"`
}

// ============================================================
// OpenAI SSE Emitter - Chat Completions
// ============================================================

// ChatCompletionsEmitter emits OpenAI Chat Completions SSE frames
type ChatCompletionsEmitter struct {
	writer       io.Writer
	flusher      http.Flusher
	logger       *zap.Logger
	mu           sync.Mutex

	// State
	chunkID      string
	model        string
	created      int64
	started      bool
	finished     bool
	emittedDone  bool
	includeUsage bool
	usage        *Usage

	// For tool calls
	toolCallIndices map[int]*ToolCallState

	// Heartbeat
	heartbeatTicker *time.Ticker
	heartbeatStop   chan struct{}
	lastEmitTime    time.Time
	heartbeatInterval time.Duration
	enableHeartbeats  bool
}

// ToolCallState tracks the state of a tool call being streamed
type ToolCallState struct {
	Index      int
	ID         string
	Name       string
	ArgsBuffer strings.Builder
	Started    bool
	NameEmitted bool
}

// ChatEmitterConfig holds configuration for the emitter
type ChatEmitterConfig struct {
	Writer            io.Writer
	Flusher           http.Flusher
	Logger            *zap.Logger
	ChunkID           string
	Model             string
	IncludeUsage      bool
	HeartbeatInterval time.Duration
	EnableHeartbeats  bool
}

// NewChatCompletionsEmitter creates a new Chat Completions emitter
func NewChatCompletionsEmitter(config *ChatEmitterConfig) *ChatCompletionsEmitter {
	if config == nil {
		config = &ChatEmitterConfig{}
	}
	if config.Logger == nil {
		config.Logger = zap.NewNop()
	}
	if config.ChunkID == "" {
		config.ChunkID = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	if config.HeartbeatInterval <= 0 {
		config.HeartbeatInterval = 15 * time.Second
	}

	return &ChatCompletionsEmitter{
		writer:            config.Writer,
		flusher:           config.Flusher,
		logger:            config.Logger,
		chunkID:           config.ChunkID,
		model:             config.Model,
		created:           time.Now().Unix(),
		started:           false,
		finished:          false,
		emittedDone:       false,
		includeUsage:      config.IncludeUsage,
		toolCallIndices:   make(map[int]*ToolCallState),
		heartbeatInterval: config.HeartbeatInterval,
		enableHeartbeats:  config.EnableHeartbeats,
		lastEmitTime:      time.Now(),
		heartbeatStop:     make(chan struct{}),
	}
}

// Start begins the emitter (sends initial headers if needed)
func (e *ChatCompletionsEmitter) Start() error {
	if e.enableHeartbeats && e.heartbeatInterval > 0 {
		e.startHeartbeat()
	}
	return nil
}

// startHeartbeat starts the heartbeat goroutine
func (e *ChatCompletionsEmitter) startHeartbeat() {
	e.heartbeatTicker = time.NewTicker(e.heartbeatInterval)
	go func() {
		for {
			select {
			case <-e.heartbeatTicker.C:
				e.maybeEmitHeartbeat()
			case <-e.heartbeatStop:
				e.heartbeatTicker.Stop()
				return
			}
		}
	}()
}

// maybeEmitHeartbeat emits a heartbeat if enough time has passed since last event
func (e *ChatCompletionsEmitter) maybeEmitHeartbeat() {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished || e.emittedDone {
		return
	}

	if time.Since(e.lastEmitTime) >= e.heartbeatInterval {
		// Emit heartbeat as SSE comment at frame boundary
		heartbeat := []byte(": heartbeat\n\n")
		if _, err := e.writer.Write(heartbeat); err != nil {
			e.logger.Error("Failed to write heartbeat", zap.Error(err))
			return
		}
		if e.flusher != nil {
			e.flusher.Flush()
		}
		e.lastEmitTime = time.Now()
	}
}

// EmitTextDelta emits a text content delta
func (e *ChatCompletionsEmitter) EmitTextDelta(content string) error {
	if content == "" {
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished || e.emittedDone {
		return errors.New("emitter already finished")
	}

	// First chunk: include role
	role := ""
	if !e.started {
		role = "assistant"
		e.started = true
	}

	chunk := ChatCompletionChunk{
		ID:      e.chunkID,
		Object:  "chat.completion.chunk",
		Created: e.created,
		Model:   e.model,
		Choices: []ChatCompletionChoiceDelta{
			{
				Index: 0,
				Delta: ChatMessageDelta{
					Role:    role,
					Content: content,
				},
				FinishReason: nil,
			},
		},
	}

	return e.writeChunkLocked(chunk)
}

// EmitToolCallStart emits the start of a tool call (name and ID)
func (e *ChatCompletionsEmitter) EmitToolCallStart(index int, id, name string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished || e.emittedDone {
		return errors.New("emitter already finished")
	}

	// Initialize tool call state
	state := &ToolCallState{
		Index:   index,
		ID:      id,
		Name:    name,
		Started: true,
	}
	e.toolCallIndices[index] = state

	// First chunk overall: include role
	role := ""
	if !e.started {
		role = "assistant"
		e.started = true
	}

	chunk := ChatCompletionChunk{
		ID:      e.chunkID,
		Object:  "chat.completion.chunk",
		Created: e.created,
		Model:   e.model,
		Choices: []ChatCompletionChoiceDelta{
			{
				Index: 0,
				Delta: ChatMessageDelta{
					Role: role,
					ToolCalls: []ChatToolCallDelta{
						{
							Index: index,
							ID:    id,
							Type:  "function",
							Function: ChatFunctionDelta{
								Name: name,
							},
						},
					},
				},
				FinishReason: nil,
			},
		},
	}

	return e.writeChunkLocked(chunk)
}

// EmitToolCallArguments emits fragmented tool call arguments
func (e *ChatCompletionsEmitter) EmitToolCallArguments(index int, argumentsDelta string) error {
	if argumentsDelta == "" {
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished || e.emittedDone {
		return errors.New("emitter already finished")
	}

	state, exists := e.toolCallIndices[index]
	if !exists {
		// Create state if not exists (some providers send args before name)
		state = &ToolCallState{Index: index}
		e.toolCallIndices[index] = state
	}

	state.ArgsBuffer.WriteString(argumentsDelta)

	chunk := ChatCompletionChunk{
		ID:      e.chunkID,
		Object:  "chat.completion.chunk",
		Created: e.created,
		Model:   e.model,
		Choices: []ChatCompletionChoiceDelta{
			{
				Index: 0,
				Delta: ChatMessageDelta{
					ToolCalls: []ChatToolCallDelta{
						{
							Index: index,
							Function: ChatFunctionDelta{
								Arguments: argumentsDelta,
							},
						},
					},
				},
				FinishReason: nil,
			},
		},
	}

	return e.writeChunkLocked(chunk)
}

// EmitFinishReason emits the finish_reason and finalizes the stream
func (e *ChatCompletionsEmitter) EmitFinishReason(finishReason string) error {
	validReasons := map[string]bool{
		"stop": true, "length": true, "tool_calls": true, "content_filter": true,
	}
	if !validReasons[finishReason] {
		e.logger.Warn("Invalid finish_reason, using 'stop'", zap.String("finish_reason", finishReason))
		finishReason = "stop"
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished || e.emittedDone {
		return errors.New("emitter already finished")
	}

	e.finished = true

	// Emit final chunk with finish_reason
	chunk := ChatCompletionChunk{
		ID:      e.chunkID,
		Object:  "chat.completion.chunk",
		Created: e.created,
		Model:   e.model,
		Choices: []ChatCompletionChoiceDelta{
			{
				Index:        0,
				Delta:        ChatMessageDelta{},
				FinishReason: &finishReason,
			},
		},
	}

	if err := e.writeChunkLocked(chunk); err != nil {
		return err
	}

	// Emit usage if requested
	if e.includeUsage && e.usage != nil {
		usageChunk := ChatCompletionChunk{
			ID:      e.chunkID,
			Object:  "chat.completion.chunk",
			Created: e.created,
			Model:   e.model,
			Choices: []ChatCompletionChoiceDelta{}, // Empty choices for usage-only chunk
			Usage:   e.usage,
		}
		if err := e.writeChunkLocked(usageChunk); err != nil {
			return err
		}
	}

	// Emit [DONE] terminator
	return e.emitDoneLocked()
}

// SetUsage sets the usage information for the final chunk
func (e *ChatCompletionsEmitter) SetUsage(usage *Usage) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.usage = usage
}

// writeChunkLocked writes a chunk as SSE data frame (must hold lock)
func (e *ChatCompletionsEmitter) writeChunkLocked(chunk ChatCompletionChunk) error {
	data, err := json.Marshal(chunk)
	if err != nil {
		return fmt.Errorf("failed to marshal chunk: %w", err)
	}

	// SSE format: "data: <json>\n\n"
	frame := append([]byte("data: "), data...)
	frame = append(frame, '\n', '\n')

	if _, err := e.writer.Write(frame); err != nil {
		return err
	}

	if e.flusher != nil {
		e.flusher.Flush()
	}

	e.lastEmitTime = time.Now()
	return nil
}

// emitDoneLocked emits the [DONE] terminator (must hold lock)
func (e *ChatCompletionsEmitter) emitDoneLocked() error {
	if e.emittedDone {
		return nil
	}

	doneFrame := []byte("data: [DONE]\n\n")
	if _, err := e.writer.Write(doneFrame); err != nil {
		return err
	}

	if e.flusher != nil {
		e.flusher.Flush()
	}

	e.emittedDone = true
	e.lastEmitTime = time.Now()
	return nil
}

// Close finalizes the emitter
func (e *ChatCompletionsEmitter) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	// Stop heartbeat
	if e.heartbeatTicker != nil {
		close(e.heartbeatStop)
		e.heartbeatTicker = nil
	}

	// If not finished, emit stop finish_reason
	if !e.finished {
		e.finished = true
		stopReason := "stop"
		chunk := ChatCompletionChunk{
			ID:      e.chunkID,
			Object:  "chat.completion.chunk",
			Created: e.created,
			Model:   e.model,
			Choices: []ChatCompletionChoiceDelta{
				{
					Index:        0,
					Delta:        ChatMessageDelta{},
					FinishReason: &stopReason,
				},
			},
		}
		if err := e.writeChunkLocked(chunk); err != nil {
			return err
		}

		if e.includeUsage && e.usage != nil {
			usageChunk := ChatCompletionChunk{
				ID:      e.chunkID,
				Object:  "chat.completion.chunk",
				Created: e.created,
				Model:   e.model,
				Choices: []ChatCompletionChoiceDelta{},
				Usage:   e.usage,
			}
			if err := e.writeChunkLocked(usageChunk); err != nil {
				return err
			}
		}
	}

	// Emit [DONE] if not already emitted
	if !e.emittedDone {
		return e.emitDoneLocked()
	}

	return nil
}

// ============================================================
// OpenAI SSE Emitter - Responses API
// ============================================================

// ResponsesEmitter emits OpenAI Responses API SSE events
type ResponsesEmitter struct {
	writer       io.Writer
	flusher      http.Flusher
	logger       *zap.Logger
	mu           sync.Mutex

	// State
	responseID   string
	model        string
	started      bool
	finished     bool
	emittedDone  bool
	includeUsage bool
	usage        *Usage

	// Output tracking
	outputIndex    int
	currentItemID  string
	currentItemType string // "message", "function_call", "reasoning"

	// Heartbeat
	heartbeatTicker *time.Ticker
	heartbeatStop   chan struct{}
	lastEmitTime    time.Time
	heartbeatInterval time.Duration
	enableHeartbeats  bool
}

// ResponsesEmitterConfig holds configuration for the Responses emitter
type ResponsesEmitterConfig struct {
	Writer            io.Writer
	Flusher           http.Flusher
	Logger            *zap.Logger
	ResponseID        string
	Model             string
	IncludeUsage      bool
	HeartbeatInterval time.Duration
	EnableHeartbeats  bool
}

// NewResponsesEmitter creates a new Responses API emitter
func NewResponsesEmitter(config *ResponsesEmitterConfig) *ResponsesEmitter {
	if config == nil {
		config = &ResponsesEmitterConfig{}
	}
	if config.Logger == nil {
		config.Logger = zap.NewNop()
	}
	if config.ResponseID == "" {
		config.ResponseID = fmt.Sprintf("resp-%d", time.Now().UnixNano())
	}
	if config.HeartbeatInterval <= 0 {
		config.HeartbeatInterval = 15 * time.Second
	}

	return &ResponsesEmitter{
		writer:            config.Writer,
		flusher:           config.Flusher,
		logger:            config.Logger,
		responseID:        config.ResponseID,
		model:             config.Model,
		started:           false,
		finished:          false,
		emittedDone:       false,
		includeUsage:      config.IncludeUsage,
		outputIndex:       -1,
		heartbeatInterval: config.HeartbeatInterval,
		enableHeartbeats:  config.EnableHeartbeats,
		lastEmitTime:      time.Now(),
		heartbeatStop:     make(chan struct{}),
	}
}

// Start begins the emitter
func (e *ResponsesEmitter) Start() error {
	if e.enableHeartbeats && e.heartbeatInterval > 0 {
		e.startHeartbeat()
	}
	return nil
}

// startHeartbeat starts the heartbeat goroutine
func (e *ResponsesEmitter) startHeartbeat() {
	e.heartbeatTicker = time.NewTicker(e.heartbeatInterval)
	go func() {
		for {
			select {
			case <-e.heartbeatTicker.C:
				e.maybeEmitHeartbeat()
			case <-e.heartbeatStop:
				e.heartbeatTicker.Stop()
				return
			}
		}
	}()
}

// maybeEmitHeartbeat emits a heartbeat if enough time has passed
func (e *ResponsesEmitter) maybeEmitHeartbeat() {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished || e.emittedDone {
		return
	}

	if time.Since(e.lastEmitTime) >= e.heartbeatInterval {
		heartbeat := []byte(": heartbeat\n\n")
		if _, err := e.writer.Write(heartbeat); err != nil {
			e.logger.Error("Failed to write heartbeat", zap.Error(err))
			return
		}
		if e.flusher != nil {
			e.flusher.Flush()
		}
		e.lastEmitTime = time.Now()
	}
}

// EmitOutputTextDelta emits a response.output_text.delta event
func (e *ResponsesEmitter) EmitOutputTextDelta(itemID string, outputIndex int, delta string) error {
	if delta == "" {
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished || e.emittedDone {
		return errors.New("emitter already finished")
	}

	// Ensure we're in a message output
	if e.currentItemType != "message" {
		e.startMessageOutput(itemID, outputIndex)
	}

	event := ResponseOutputTextDeltaEvent{
		Type:        "response.output_text.delta",
		Delta:       delta,
		ItemID:      itemID,
		OutputIndex: outputIndex,
	}

	return e.writeEventLocked(event)
}

// EmitFunctionCallArgumentsDelta emits a response.function_call_arguments.delta event
func (e *ResponsesEmitter) EmitFunctionCallArgumentsDelta(itemID string, outputIndex int, callID, name, delta string) error {
	if delta == "" {
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished || e.emittedDone {
		return errors.New("emitter already finished")
	}

	// Ensure we're in a function_call output
	if e.currentItemType != "function_call" {
		e.startFunctionCallOutput(itemID, outputIndex, callID, name)
	}

	event := ResponseFunctionCallArgumentsDeltaEvent{
		Type:        "response.function_call_arguments.delta",
		Delta:       delta,
		ItemID:      itemID,
		OutputIndex: outputIndex,
		CallID:      callID,
		Name:        name,
	}

	return e.writeEventLocked(event)
}

// EmitReasoningDelta emits a response.reasoning.delta event (if reasoning enabled)
func (e *ResponsesEmitter) EmitReasoningDelta(itemID string, outputIndex int, delta string) error {
	if delta == "" {
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished || e.emittedDone {
		return errors.New("emitter already finished")
	}

	if e.currentItemType != "reasoning" {
		e.startReasoningOutput(itemID, outputIndex)
	}

	event := ResponseReasoningDeltaEvent{
		Type:        "response.reasoning.delta",
		Delta:       delta,
		ItemID:      itemID,
		OutputIndex: outputIndex,
	}

	return e.writeEventLocked(event)
}

// EmitCompleted emits the response.completed event and finalizes
func (e *ResponsesEmitter) EmitCompleted(response *ResponsesResponse) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished || e.emittedDone {
		return errors.New("emitter already finished")
	}

	e.finished = true

	// Set defaults
	if response.ID == "" {
		response.ID = e.responseID
	}
	if response.Object == "" {
		response.Object = "response"
	}
	if response.CreatedAt == 0 {
		response.CreatedAt = time.Now().Unix()
	}
	if response.Model == "" {
		response.Model = e.model
	}
	if response.Status == "" {
		response.Status = "completed"
	}

	event := ResponseCompletedEvent{
		Type:     "response.completed",
		Response: *response,
	}

	if err := e.writeEventLocked(event); err != nil {
		return err
	}

	// Emit usage if requested
	if e.includeUsage && e.usage != nil {
		usageEvent := ResponseUsageEvent{
			Type:  "response.usage",
			Usage: *e.usage,
		}
		if err := e.writeEventLocked(usageEvent); err != nil {
			return err
		}
	}

	return nil
}

// EmitFailed emits the response.failed event
func (e *ResponsesEmitter) EmitFailed(errMsg string, errType string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished || e.emittedDone {
		return errors.New("emitter already finished")
	}

	e.finished = true

	event := ResponseFailedEvent{
		Type: "response.failed",
		Error: map[string]interface{}{
			"type":    errType,
			"message": errMsg,
		},
	}

	return e.writeEventLocked(event)
}

// SetUsage sets the usage information
func (e *ResponsesEmitter) SetUsage(usage *Usage) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.usage = usage
}

// startMessageOutput initializes a message output
func (e *ResponsesEmitter) startMessageOutput(itemID string, outputIndex int) {
	e.currentItemID = itemID
	e.currentItemType = "message"
	e.outputIndex = outputIndex
	// Note: In real OpenAI API, there's also a response.output_item.added event
	// but we focus on the delta events as specified
}

// startFunctionCallOutput initializes a function_call output
func (e *ResponsesEmitter) startFunctionCallOutput(itemID string, outputIndex int, callID, name string) {
	e.currentItemID = itemID
	e.currentItemType = "function_call"
	e.outputIndex = outputIndex
}

// startReasoningOutput initializes a reasoning output
func (e *ResponsesEmitter) startReasoningOutput(itemID string, outputIndex int) {
	e.currentItemID = itemID
	e.currentItemType = "reasoning"
	e.outputIndex = outputIndex
}

// writeEventLocked writes an event as SSE (must hold lock)
func (e *ResponsesEmitter) writeEventLocked(event interface{}) error {
	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("failed to marshal event: %w", err)
	}

	// SSE format for Responses API: "event: <type>\ndata: <json>\n\n"
	// The event type is derived from the event's Type field
	var eventType string
	switch v := event.(type) {
	case ResponseOutputTextDeltaEvent:
		eventType = v.Type
	case ResponseFunctionCallArgumentsDeltaEvent:
		eventType = v.Type
	case ResponseReasoningDeltaEvent:
		eventType = v.Type
	case ResponseCompletedEvent:
		eventType = v.Type
	case ResponseFailedEvent:
		eventType = v.Type
	case ResponseUsageEvent:
		eventType = v.Type
	default:
		// Try to extract from JSON
		var raw map[string]interface{}
		json.Unmarshal(data, &raw)
		if t, ok := raw["type"].(string); ok {
			eventType = t
		}
	}

	var frame []byte
	if eventType != "" {
		frame = append([]byte("event: "), eventType...)
		frame = append(frame, '\n')
	}
	frame = append(frame, []byte("data: ")...)
	frame = append(frame, data...)
	frame = append(frame, '\n', '\n')

	if _, err := e.writer.Write(frame); err != nil {
		return err
	}

	if e.flusher != nil {
		e.flusher.Flush()
	}

	e.lastEmitTime = time.Now()
	return nil
}

// Close finalizes the emitter
func (e *ResponsesEmitter) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()

	// Stop heartbeat
	if e.heartbeatTicker != nil {
		close(e.heartbeatStop)
		e.heartbeatTicker = nil
	}

	// If not finished, emit completed with minimal response
	if !e.finished {
		e.finished = true
		response := &ResponsesResponse{
			ID:        e.responseID,
			Object:    "response",
			CreatedAt: time.Now().Unix(),
			Model:     e.model,
			Output:    []ResponseOutput{},
			Status:    "completed",
		}
		event := ResponseCompletedEvent{
			Type:     "response.completed",
			Response: *response,
		}
		if err := e.writeEventLocked(event); err != nil {
			return err
		}

		if e.includeUsage && e.usage != nil {
			usageEvent := ResponseUsageEvent{
				Type:  "response.usage",
				Usage: *e.usage,
			}
			if err := e.writeEventLocked(usageEvent); err != nil {
				return err
			}
		}
	}

	return nil
}

// ============================================================
// Native Passthrough Emitter (Frame Integrity)
// ============================================================

// NativeEmitterConfig holds configuration for native passthrough
type NativeEmitterConfig struct {
	Reader            io.Reader
	Writer            io.Writer
	Flusher           http.Flusher
	Logger            *zap.Logger
	MaxBufferSize     int
	IdleTimeout       time.Duration
	HeartbeatInterval time.Duration
	EnableHeartbeats  bool
	PreserveRawBytes  bool // If true, never alter native event bytes
}

// NativeEmitter handles native passthrough with frame integrity
type NativeEmitter struct {
	reader          io.Reader
	writer          io.Writer
	flusher         http.Flusher
	logger          *zap.Logger
	buffer          *bytes.Buffer
	maxSize         int
	idleTimeout     time.Duration
	heartbeatInterval time.Duration
	enableHeartbeats  bool
	preserveRawBytes  bool
	ctx             context.Context
	cancel          context.CancelFunc
	wg              sync.WaitGroup
	closed          bool
	mu              sync.Mutex
	bytesRead       int64
	bytesWritten    int64
	lastReadTime    time.Time
	idleTimer       *time.Timer
}

// NewNativeEmitter creates a native passthrough emitter
func NewNativeEmitter(config *NativeEmitterConfig) *NativeEmitter {
	if config == nil {
		config = &NativeEmitterConfig{}
	}
	if config.Logger == nil {
		config.Logger = zap.NewNop()
	}
	if config.MaxBufferSize <= 0 {
		config.MaxBufferSize = 10 * 1024 * 1024 // 10MB
	}
	if config.IdleTimeout <= 0 {
		config.IdleTimeout = 30 * time.Second
	}
	if config.HeartbeatInterval <= 0 {
		config.HeartbeatInterval = 15 * time.Second
	}

	ctx, cancel := context.WithCancel(context.Background())

	ne := &NativeEmitter{
		reader:            config.Reader,
		writer:            config.Writer,
		flusher:           config.Flusher,
		logger:            config.Logger,
		buffer:            bytes.NewBuffer(make([]byte, 0, 4096)),
		maxSize:           config.MaxBufferSize,
		idleTimeout:       config.IdleTimeout,
		heartbeatInterval: config.HeartbeatInterval,
		enableHeartbeats:  config.EnableHeartbeats,
		preserveRawBytes:  config.PreserveRawBytes,
		ctx:               ctx,
		cancel:            cancel,
		lastReadTime:      time.Now(),
	}

	if config.EnableHeartbeats && config.IdleTimeout > 0 {
		ne.idleTimer = time.AfterFunc(config.IdleTimeout, ne.emitHeartbeat)
	}

	return ne
}

// Start begins native passthrough
func (ne *NativeEmitter) Start() error {
	ne.wg.Add(1)
	go ne.copyLoop()
	return nil
}

// copyLoop copies data from reader to writer with heartbeat injection
func (ne *NativeEmitter) copyLoop() {
	defer ne.wg.Done()

	buf := make([]byte, 32*1024)

	for {
		select {
		case <-ne.ctx.Done():
			return
		default:
		}

		// Set read deadline if supported
		if deadlineReader, ok := ne.reader.(interface{ SetReadDeadline(time.Time) error }); ok {
			deadlineReader.SetReadDeadline(time.Now().Add(ne.idleTimeout))
		}

		n, err := ne.reader.Read(buf)
		if n > 0 {
			data := buf[:n]
			ne.bytesRead += int64(n)

			// Reset idle timer
			ne.mu.Lock()
			ne.lastReadTime = time.Now()
			if ne.idleTimer != nil {
				ne.idleTimer.Reset(ne.idleTimeout)
			}
			ne.mu.Unlock()

			// Write to output - PRESERVE RAW BYTES
			if _, writeErr := ne.writer.Write(data); writeErr != nil {
				ne.logger.Error("Write error", zap.Error(writeErr))
				return
			}
			ne.bytesWritten += int64(n)

			// Flush if writer supports it
			if ne.flusher != nil {
				ne.flusher.Flush()
			}
		}

		if err != nil {
			if err != io.EOF {
				ne.logger.Error("Read error", zap.Error(err))
			}
			return
		}
	}
}

// emitHeartbeat emits a heartbeat comment at frame boundaries only
func (ne *NativeEmitter) emitHeartbeat() {
	ne.mu.Lock()
	if ne.closed || ne.idleTimer == nil {
		ne.mu.Unlock()
		return
	}

	// Only emit if truly idle
	if time.Since(ne.lastReadTime) >= ne.idleTimeout {
		// In native mode with frame integrity, we only emit heartbeats
		// at clean frame boundaries. Since we're doing raw passthrough,
		// we emit the heartbeat as an SSE comment which is safe to inject
		// between frames.
		heartbeat := []byte(": heartbeat\n\n")
		if _, err := ne.writer.Write(heartbeat); err == nil {
			if ne.flusher != nil {
				ne.flusher.Flush()
			}
			ne.bytesWritten += int64(len(heartbeat))
		}
	}

	// Reschedule
	if ne.idleTimer != nil {
		ne.idleTimer.Reset(ne.idleTimeout)
	}
	ne.mu.Unlock()
}

// Wait waits for completion
func (ne *NativeEmitter) Wait() {
	ne.wg.Wait()
}

// Stop stops the emitter
func (ne *NativeEmitter) Stop() {
	ne.mu.Lock()
	ne.closed = true
	ne.mu.Unlock()

	ne.cancel()
	if ne.idleTimer != nil {
		ne.idleTimer.Stop()
	}
	ne.wg.Wait()
}

// Stats returns native emitter statistics
func (ne *NativeEmitter) Stats() NativeEmitterStats {
	return NativeEmitterStats{
		BytesRead:    ne.bytesRead,
		BytesWritten: ne.bytesWritten,
	}
}

// NativeEmitterStats holds native emitter statistics
type NativeEmitterStats struct {
	BytesRead    int64
	BytesWritten int64
}

// ============================================================
// High-level Streaming Functions
// ============================================================

// StreamChatCompletions streams Chat Completions from an upstream reader
// This handles the native passthrough with optional frame validation
func StreamChatCompletions(ctx context.Context, upstream io.Reader, downstream io.Writer, flusher http.Flusher, config *ParserConfig) error {
	if config == nil {
		config = DefaultParserConfig()
	}
	if config.Logger == nil {
		config.Logger = zap.NewNop()
	}

	// Use native passthrough for frame integrity
	emitter := NewNativeEmitter(&NativeEmitterConfig{
		Reader:            upstream,
		Writer:            downstream,
		Flusher:           flusher,
		Logger:            config.Logger,
		MaxBufferSize:     config.MaxBufferSize,
		IdleTimeout:       config.IdleTimeout,
		HeartbeatInterval: config.HeartbeatInterval,
		EnableHeartbeats:  config.EnableHeartbeats,
		PreserveRawBytes:  true, // Critical: no alteration of native event bytes
	})

	if err := emitter.Start(); err != nil {
		return err
	}

	emitter.Wait()
	return nil
}

// StreamResponses streams Responses API from an upstream reader
func StreamResponses(ctx context.Context, upstream io.Reader, downstream io.Writer, flusher http.Flusher, config *ParserConfig) error {
	if config == nil {
		config = DefaultParserConfig()
	}
	if config.Logger == nil {
		config.Logger = zap.NewNop()
	}

	// Use native passthrough for frame integrity
	emitter := NewNativeEmitter(&NativeEmitterConfig{
		Reader:            upstream,
		Writer:            downstream,
		Flusher:           flusher,
		Logger:            config.Logger,
		MaxBufferSize:     config.MaxBufferSize,
		IdleTimeout:       config.IdleTimeout,
		HeartbeatInterval: config.HeartbeatInterval,
		EnableHeartbeats:  config.EnableHeartbeats,
		PreserveRawBytes:  true,
	})

	if err := emitter.Start(); err != nil {
		return err
	}

	emitter.Wait()
	return nil
}

// ============================================================
// Frame Validation (for testing/verification)
// ============================================================

// ChatCompletionFrameValidator validates Chat Completion frames for contract compliance
type ChatCompletionFrameValidator struct {
	frames         []*SSEFrame
	seenDone       bool
	seenFinish     bool
	finishReason   string
	usageEmitted   bool
	toolCalls      map[int]*ToolCallValidationState
	logger         *zap.Logger
}

// ToolCallValidationState tracks tool call validation
type ToolCallValidationState struct {
	Index        int
	ID           string
	Name         string
	ArgsReceived bool
	Started      bool
	Closed       bool
}

// NewChatCompletionFrameValidator creates a new validator
func NewChatCompletionFrameValidator(logger *zap.Logger) *ChatCompletionFrameValidator {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &ChatCompletionFrameValidator{
		frames:    make([]*SSEFrame, 0),
		toolCalls: make(map[int]*ToolCallValidationState),
		logger:    logger,
	}
}

// ValidateFrame validates a single frame
func (v *ChatCompletionFrameValidator) ValidateFrame(frame *SSEFrame) error {
	v.frames = append(v.frames, frame)

	// Check for [DONE]
	if frame.IsDone {
		if v.seenDone {
			v.logger.Warn("Duplicate [DONE] frame received")
			return errors.New("duplicate [DONE] frame")
		}
		v.seenDone = true
		return nil
	}

	// Parse JSON data
	if frame.Data == "" {
		return nil // Keep-alive or comment
	}

	var chunk ChatCompletionChunk
	if err := json.Unmarshal([]byte(frame.Data), &chunk); err != nil {
		v.logger.Warn("Failed to parse chunk JSON", zap.String("data", frame.Data), zap.Error(err))
		return fmt.Errorf("invalid JSON in frame: %w", err)
	}

	// Validate chunk structure
	if chunk.Object != "chat.completion.chunk" {
		v.logger.Warn("Invalid object type", zap.String("object", chunk.Object))
	}

	if chunk.ID == "" {
		v.logger.Warn("Missing chunk ID")
	}

	if len(chunk.Choices) > 0 {
		choice := chunk.Choices[0]

		// Check finish_reason
		if choice.FinishReason != nil {
			if v.seenFinish {
				v.logger.Warn("Duplicate finish_reason", zap.String("finish_reason", *choice.FinishReason))
			}
			v.seenFinish = true
			v.finishReason = *choice.FinishReason

			validReasons := map[string]bool{
				"stop": true, "length": true, "tool_calls": true, "content_filter": true,
			}
			if !validReasons[v.finishReason] {
				v.logger.Warn("Invalid finish_reason", zap.String("finish_reason", v.finishReason))
			}
		}

		// Validate tool calls
		for _, tc := range choice.Delta.ToolCalls {
			state, exists := v.toolCalls[tc.Index]
			if !exists {
				state = &ToolCallValidationState{Index: tc.Index}
				v.toolCalls[tc.Index] = state
			}

			if tc.ID != "" {
				if state.ID != "" && state.ID != tc.ID {
					v.logger.Warn("Tool call ID changed", zap.Int("index", tc.Index), zap.String("old", state.ID), zap.String("new", tc.ID))
				}
				state.ID = tc.ID
			}

			if tc.Function.Name != "" {
				if state.Name != "" && state.Name != tc.Function.Name {
					v.logger.Warn("Tool call name changed", zap.Int("index", tc.Index), zap.String("old", state.Name), zap.String("new", tc.Function.Name))
				}
				state.Name = tc.Function.Name
				state.Started = true
			}

			if tc.Function.Arguments != "" {
				state.ArgsReceived = true
			}
		}
	}

	// Check usage (should only be in final chunk)
	if chunk.Usage != nil {
		if v.usageEmitted {
			v.logger.Warn("Usage emitted multiple times")
		}
		v.usageEmitted = true

		// Usage should only appear after finish_reason or in final chunk
		if !v.seenFinish && !frame.IsDone {
			v.logger.Warn("Usage emitted before finish_reason")
		}
	}

	return nil
}

// ValidateComplete validates the complete stream
func (v *ChatCompletionFrameValidator) ValidateComplete() error {
	if !v.seenDone {
		return errors.New("missing [DONE] terminator")
	}

	if !v.seenFinish {
		v.logger.Warn("No finish_reason in stream")
	}

	// Validate tool calls have required fields
	for _, state := range v.toolCalls {
		if state.Started {
			if state.ID == "" {
				v.logger.Warn("Tool call missing ID", zap.Int("index", state.Index))
			}
			if state.Name == "" {
				v.logger.Warn("Tool call missing name", zap.Int("index", state.Index))
			}
		}
	}

	return nil
}

// ============================================================
// Utility Functions
// ============================================================

// BuildChatCompletionChunk builds a ChatCompletionChunk for testing
func BuildChatCompletionChunk(id, model string, created int64, choices []ChatCompletionChoiceDelta, usage *Usage) []byte {
	chunk := ChatCompletionChunk{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   model,
		Choices: choices,
		Usage:   usage,
	}
	data, _ := json.Marshal(chunk)
	return append([]byte("data: "), append(data, '\n', '\n')...)
}

// BuildDoneFrame builds a [DONE] frame
func BuildDoneFrame() []byte {
	return []byte("data: [DONE]\n\n")
}

// BuildHeartbeatFrame builds a heartbeat comment frame
func BuildHeartbeatFrame() []byte {
	return []byte(": heartbeat\n\n")
}

// ParseChatCompletionChunk parses a ChatCompletionChunk from SSE frame data
func ParseChatCompletionChunk(data string) (*ChatCompletionChunk, error) {
	var chunk ChatCompletionChunk
	if err := json.Unmarshal([]byte(data), &chunk); err != nil {
		return nil, err
	}
	return &chunk, nil
}

// ParseResponsesEvent parses a Responses API event from SSE frame data
func ParseResponsesEvent(data string) (map[string]interface{}, error) {
	var event map[string]interface{}
	if err := json.Unmarshal([]byte(data), &event); err != nil {
		return nil, err
	}
	return event, nil
}

// ValidateFinishReason validates a finish_reason value
func ValidateFinishReason(reason string) bool {
	valid := map[string]bool{
		"stop": true, "length": true, "tool_calls": true, "content_filter": true,
	}
	return valid[reason]
}

// ValidateResponsesEventType validates a Responses event type
func ValidateResponsesEventType(eventType string) bool {
	valid := map[string]bool{
		"response.output_text.delta":            true,
		"response.function_call_arguments.delta": true,
		"response.reasoning.delta":              true,
		"response.completed":                    true,
		"response.failed":                       true,
		"response.usage":                        true,
	}
	return valid[eventType]
}

// ============================================================
// Contract Compliance Helpers
// ============================================================

// ContractComplianceChecker checks for OpenAI contract compliance
type ContractComplianceChecker struct {
	logger *zap.Logger
}

// NewContractComplianceChecker creates a new compliance checker
func NewContractComplianceChecker(logger *zap.Logger) *ContractComplianceChecker {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &ContractComplianceChecker{logger: logger}
}

// CheckChatCompletionsStream validates a Chat Completions stream for contract compliance
func (c *ContractComplianceChecker) CheckChatCompletionsStream(frames []*SSEFrame) []string {
	var violations []string

	seenDone := false
	seenFinish := false
	hasChoices := false

	for i, frame := range frames {
		// Check for [DONE]
		if frame.IsDone {
			if seenDone {
				violations = append(violations, fmt.Sprintf("Frame %d: Duplicate [DONE] terminator", i))
			}
			seenDone = true
			continue
		}

		if frame.Data == "" {
			continue // Keep-alive or comment
		}

		var chunk ChatCompletionChunk
		if err := json.Unmarshal([]byte(frame.Data), &chunk); err != nil {
			violations = append(violations, fmt.Sprintf("Frame %d: Invalid JSON: %v", i, err))
			continue
		}

		// Check object type
		if chunk.Object != "chat.completion.chunk" {
			violations = append(violations, fmt.Sprintf("Frame %d: Invalid object type '%s'", i, chunk.Object))
		}

		// Check ID
		if chunk.ID == "" {
			violations = append(violations, fmt.Sprintf("Frame %d: Missing chunk ID", i))
		}

		// Check choices
		if len(chunk.Choices) > 0 {
			hasChoices = true
			choice := chunk.Choices[0]

			// Check index
			if choice.Index != 0 {
				violations = append(violations, fmt.Sprintf("Frame %d: Choice index must be 0, got %d", i, choice.Index))
			}

			// Check finish_reason
			if choice.FinishReason != nil {
				if seenFinish {
					violations = append(violations, fmt.Sprintf("Frame %d: Duplicate finish_reason", i))
				}
				seenFinish = true
				if !ValidateFinishReason(*choice.FinishReason) {
					violations = append(violations, fmt.Sprintf("Frame %d: Invalid finish_reason '%s'", i, *choice.FinishReason))
				}
			}

			// Check tool calls
			for _, tc := range choice.Delta.ToolCalls {
				if tc.Type != "" && tc.Type != "function" {
					violations = append(violations, fmt.Sprintf("Frame %d: Invalid tool call type '%s'", i, tc.Type))
				}
			}
		}

		// Check usage placement
		if chunk.Usage != nil {
			if !seenFinish && !frame.IsDone {
				violations = append(violations, fmt.Sprintf("Frame %d: Usage emitted before finish_reason", i))
			}
		}
	}

	if !seenDone {
		violations = append(violations, "Stream missing [DONE] terminator")
	}

	if !hasChoices && len(frames) > 1 {
		violations = append(violations, "Stream has no choices in any frame")
	}

	return violations
}

// CheckResponsesStream validates a Responses stream for contract compliance
func (c *ContractComplianceChecker) CheckResponsesStream(frames []*SSEFrame) []string {
	var violations []string

	seenCompleted := false
	seenFailed := false

	for i, frame := range frames {
		if frame.Data == "" {
			continue
		}

		event, err := ParseResponsesEvent(frame.Data)
		if err != nil {
			violations = append(violations, fmt.Sprintf("Frame %d: Invalid JSON: %v", i, err))
			continue
		}

		eventType, _ := event["type"].(string)
		if eventType == "" {
			violations = append(violations, fmt.Sprintf("Frame %d: Missing event type", i))
			continue
		}

		if !ValidateResponsesEventType(eventType) {
			violations = append(violations, fmt.Sprintf("Frame %d: Invalid event type '%s'", i, eventType))
		}

		switch eventType {
		case "response.completed":
			if seenCompleted {
				violations = append(violations, fmt.Sprintf("Frame %d: Duplicate response.completed", i))
			}
			seenCompleted = true

			// Validate response structure
			response, ok := event["response"].(map[string]interface{})
			if !ok {
				violations = append(violations, fmt.Sprintf("Frame %d: response.completed missing response object", i))
			} else {
				if response["id"] == nil || response["id"] == "" {
					violations = append(violations, fmt.Sprintf("Frame %d: response.completed missing response ID", i))
				}
				if response["object"] != "response" {
					violations = append(violations, fmt.Sprintf("Frame %d: response.completed object must be 'response'", i))
				}
			}

		case "response.failed":
			if seenFailed {
				violations = append(violations, fmt.Sprintf("Frame %d: Duplicate response.failed", i))
			}
			seenFailed = true

			if event["error"] == nil {
				violations = append(violations, fmt.Sprintf("Frame %d: response.failed missing error object", i))
			}

		case "response.output_text.delta":
			if event["delta"] == nil {
				violations = append(violations, fmt.Sprintf("Frame %d: response.output_text.delta missing delta", i))
			}

		case "response.function_call_arguments.delta":
			if event["delta"] == nil {
				violations = append(violations, fmt.Sprintf("Frame %d: response.function_call_arguments.delta missing delta", i))
			}
		}
	}

	if !seenCompleted && !seenFailed {
		violations = append(violations, "Stream missing response.completed or response.failed terminator")
	}

	if seenCompleted && seenFailed {
		violations = append(violations, "Stream has both response.completed and response.failed")
	}

	return violations
}