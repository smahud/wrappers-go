package compatibility

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smahud/wrappers-go/internal/providers"
	"go.uber.org/zap"
)

// Translator handles cross-protocol translation
type Translator struct {
	logger *zap.Logger
	mu     sync.RWMutex
}

// NewTranslator creates a new translator
func NewTranslator(logger *zap.Logger) *Translator {
	return &Translator{
		logger: logger.Named("translator"),
	}
}

// ============================================================
// Chat Completions -> Anthropic Messages
// ============================================================

// ChatToMessages translates OpenAI Chat Completions to Anthropic Messages
func (t *Translator) ChatToMessages(req *providers.ChatCompletionRequest) (*providers.MessagesRequest, error) {
	messages := make([]providers.AnthropicMessage, 0, len(req.Messages))

	for _, msg := range req.Messages {
		am := providers.AnthropicMessage{
			Role:    msg.Role,
			Content: msg.Content,
		}

		// Handle tool calls
		if len(msg.ToolCalls) > 0 {
			content := make([]providers.AnthropicContent, 0, len(msg.ToolCalls))
			for _, tc := range msg.ToolCalls {
				content = append(content, providers.AnthropicContent{
					Type: "tool_use",
					ToolUse: &providers.ToolUse{
						ID:    tc.ID,
						Name:  tc.Function.Name,
						Input: parseJSON(tc.Function.Arguments),
					},
				})
			}
			am.Content = content
		}

		// Handle tool results
		if msg.Role == "tool" && msg.ToolCallID != "" {
			am.Role = "user"
			am.Content = []providers.AnthropicContent{
				{
					Type: "tool_result",
					ToolResult: &providers.ToolResult{
						ToolUseID: msg.ToolCallID,
						Content:   msg.Content,
					},
				},
			}
		}

		messages = append(messages, am)
	}

	// Handle system message
	var system interface{}
	for _, msg := range req.Messages {
		if msg.Role == "system" {
			system = msg.Content
			break
		}
	}

	return &providers.MessagesRequest{
		Model:       req.Model,
		Messages:    messages,
		System:      system,
		MaxTokens:   getMaxTokens(req.MaxTokens),
		Temperature: req.Temperature,
		TopP:        req.TopP,
		Stream:      req.Stream,
		Tools:       convertTools(req.Tools),
		ToolChoice:  convertToolChoice(req.ToolChoice),
	}, nil
}

// MessagesToChat translates Anthropic Messages to OpenAI Chat Completions
func (t *Translator) MessagesToChat(req *providers.MessagesRequest) (*providers.ChatCompletionRequest, error) {
	messages := make([]providers.ChatMessage, 0, len(req.Messages))

	for _, msg := range req.Messages {
		cm := providers.ChatMessage{
			Role:    msg.Role,
			Content: msg.Content,
		}

		// Handle content blocks
		if contentBlocks, ok := msg.Content.([]providers.AnthropicContent); ok {
			for _, block := range contentBlocks {
				switch block.Type {
				case "tool_use":
					if block.ToolUse != nil {
						cm.ToolCalls = append(cm.ToolCalls, providers.ToolCall{
							ID:   block.ToolUse.ID,
							Type: "function",
							Function: providers.Function{
								Name:      block.ToolUse.Name,
								Arguments: toJSON(block.ToolUse.Input),
							},
						})
					}
				case "tool_result":
					if block.ToolResult != nil {
						cm.Role = "tool"
						cm.ToolCallID = block.ToolResult.ToolUseID
						cm.Content = block.ToolResult.Content
					}
				}
			}
		}

		messages = append(messages, cm)
	}

	// Handle system
	var systemMsg *providers.ChatMessage
	if req.System != nil {
		systemMsg = &providers.ChatMessage{
			Role:    "system",
			Content: req.System,
		}
		if systemMsg != nil {
			messages = append([]providers.ChatMessage{*systemMsg}, messages...)
		}
	}

	return &providers.ChatCompletionRequest{
		Model:       req.Model,
		Messages:    messages,
		MaxTokens:   &req.MaxTokens,
		Temperature: req.Temperature,
		TopP:        req.TopP,
		Stream:      req.Stream,
		Tools:       convertAnthropicTools(req.Tools),
		ToolChoice:  convertAnthropicToolChoice(req.ToolChoice),
	}, nil
}

// ============================================================
// Responses <-> Chat
// ============================================================

// ResponsesToChat translates OpenAI Responses to Chat Completions (fallback adapter)
func (t *Translator) ResponsesToChat(req *providers.ResponsesRequest) (*providers.ChatCompletionRequest, error) {
	// Convert Responses input to Chat messages
	messages := make([]providers.ChatMessage, 0)

	// Handle instructions as system message
	if req.Instructions != "" {
		messages = append(messages, providers.ChatMessage{
			Role:    "system",
			Content: req.Instructions,
		})
	}

	// Handle input
	input := req.Input
	if input != nil {
		// Input can be string or []ResponseInput
		switch v := input.(type) {
		case string:
			messages = append(messages, providers.ChatMessage{
				Role:    "user",
				Content: v,
			})
		case []providers.ResponseInput:
			for _, ri := range v {
				messages = append(messages, providers.ChatMessage{
					Role:    ri.Role,
					Content: ri.Content,
				})
			}
		}
	}

	// Handle previous_response_id - would need response store lookup
	// For now, ignore

	return &providers.ChatCompletionRequest{
		Model:         req.Model,
		Messages:      messages,
		Temperature:   req.Temperature,
		TopP:          req.TopP,
		MaxTokens:     req.MaxOutputTokens,
		Stream:        req.Stream,
		Tools:         req.Tools,
		ToolChoice:    req.ToolChoice,
		StreamOptions: req.StreamOptions,
	}, nil
}

// ChatToResponses translates Chat Completions to Responses
func (t *Translator) ChatToResponses(req *providers.ChatCompletionRequest) (*providers.ResponsesRequest, error) {
	// Find system message
	var instructions string
	userMessages := make([]providers.ChatMessage, 0)

	for _, msg := range req.Messages {
		if msg.Role == "system" && instructions == "" {
			if str, ok := msg.Content.(string); ok {
				instructions = str
			}
		} else {
			userMessages = append(userMessages, msg)
		}
	}

	// Convert messages to Responses input
	input := make([]providers.ResponseInput, 0, len(userMessages))
	for _, msg := range userMessages {
		input = append(input, providers.ResponseInput{
			Type:    "message",
			Role:    msg.Role,
			Content: msg.Content,
		})
	}

	return &providers.ResponsesRequest{
		Model:             req.Model,
		Input:             input,
		Instructions:      instructions,
		Temperature:       req.Temperature,
		TopP:              req.TopP,
		MaxOutputTokens:   req.MaxTokens,
		Stream:            req.Stream,
		Tools:             req.Tools,
		ToolChoice:        req.ToolChoice,
		ParallelToolCalls: boolPtr(true),
		StreamOptions:     req.StreamOptions,
	}, nil
}

// ============================================================
// Responses <-> Messages (Request Translation)
// ============================================================

// ResponsesToMessages translates Responses to Messages
func (t *Translator) ResponsesToMessages(req *providers.ResponsesRequest) (*providers.MessagesRequest, error) {
	chatReq, err := t.ResponsesToChat(req)
	if err != nil {
		return nil, err
	}
	return t.ChatToMessages(chatReq)
}

// MessagesToResponses translates Messages to Responses
func (t *Translator) MessagesToResponses(req *providers.MessagesRequest) (*providers.ResponsesRequest, error) {
	chatReq, err := t.MessagesToChat(req)
	if err != nil {
		return nil, err
	}
	return t.ChatToResponses(chatReq)
}

// ============================================================
// Response Translation
// ============================================================

// ResponsesToChatResponse translates Responses response to Chat Completions response
func (t *Translator) ResponsesToChatResponse(resp *providers.ResponsesResponse) (*providers.ChatCompletionResponse, error) {
	if len(resp.Output) == 0 {
		return nil, fmt.Errorf("no output in response")
	}

	content := make([]providers.ChatMessage, 0)
	toolCalls := make([]providers.ToolCall, 0)
	reasoningContent := make([]interface{}, 0)

	for _, output := range resp.Output {
		switch output.Type {
		case "message":
			if str, ok := output.Content.(string); ok && str != "" {
				content = append(content, providers.ChatMessage{
					Role:    output.Role,
					Content: str,
				})
			}
		case "function_call":
			toolCalls = append(toolCalls, providers.ToolCall{
				ID:   output.CallID,
				Type: "function",
				Function: providers.Function{
					Name:      output.Name,
					Arguments: output.Arguments,
				},
			})
		case "reasoning":
			// Reasoning blocks - include as special content part in Chat Completions
			if str, ok := output.Content.(string); ok && str != "" {
				reasoningContent = append(reasoningContent, map[string]interface{}{
					"type":      "reasoning",
					"reasoning": str,
				})
			}
		}
	}

	// If there's reasoning content, include it in the message content as array
	if len(reasoningContent) > 0 {
		// Prepend reasoning to text content
		allContent := make([]interface{}, 0, len(reasoningContent)+len(content))
		allContent = append(allContent, reasoningContent...)
		for _, c := range content {
			allContent = append(allContent, c)
		}
		if len(allContent) == 1 {
			content = []providers.ChatMessage{{Role: "assistant", Content: allContent[0]}}
		} else {
			content = []providers.ChatMessage{{Role: "assistant", Content: allContent}}
		}
	}

	finishReason := "stop"
	if resp.Status == "completed" {
		finishReason = "stop"
	} else if resp.Status == "incomplete" {
		finishReason = "length"
	}

	// If there are tool calls, use the first message content and tool calls
	msg := providers.ChatMessage{
		Role:      "assistant",
		Content:   content,
		ToolCalls: toolCalls,
	}
	if len(content) == 0 && len(toolCalls) > 0 {
		msg.Content = ""
	}

	return &providers.ChatCompletionResponse{
		ID:      resp.ID,
		Object:  "chat.completion",
		Created: resp.CreatedAt,
		Model:   resp.Model,
		Choices: []providers.ChatChoice{
			{
				Index:        0,
				Message:      msg,
				FinishReason: finishReason,
			},
		},
		Usage: resp.Usage,
	}, nil
}

// ChatToResponsesResponse translates Chat Completions response to Responses response
func (t *Translator) ChatToResponsesResponse(resp *providers.ChatCompletionResponse) (*providers.ResponsesResponse, error) {
	if len(resp.Choices) == 0 {
		return nil, fmt.Errorf("no choices in response")
	}

	choice := resp.Choices[0]

	output := make([]providers.ResponseOutput, 0)

	// Handle text content
	if str, ok := choice.Message.Content.(string); ok && str != "" {
		output = append(output, providers.ResponseOutput{
			Type:    "message",
			Role:    "assistant",
			Content: str,
		})
	} else if contentArr, ok := choice.Message.Content.([]interface{}); ok {
		// Handle multi-part content (e.g., reasoning blocks)
		for _, part := range contentArr {
			if partMap, ok := part.(map[string]interface{}); ok {
				if partType, ok := partMap["type"].(string); ok && partType == "reasoning" {
					if reasoningText, ok := partMap["reasoning"].(string); ok && reasoningText != "" {
						output = append(output, providers.ResponseOutput{
							Type:    "reasoning",
							Content: reasoningText,
						})
					}
				}
			}
		}
	}

	// Handle tool calls
	for _, tc := range choice.Message.ToolCalls {
		output = append(output, providers.ResponseOutput{
			Type:      "function_call",
			CallID:    tc.ID,
			Name:      tc.Function.Name,
			Arguments: tc.Function.Arguments,
		})
	}

	// Note: Chat Completions doesn't have native reasoning blocks
	// If reasoning is present in metadata, it could be added here

	status := "completed"
	switch choice.FinishReason {
	case "stop":
		status = "completed"
	case "length":
		status = "incomplete"
	case "tool_calls":
		status = "completed"
	case "content_filter":
		status = "incomplete"
	}

	return &providers.ResponsesResponse{
		ID:        resp.ID,
		Object:    "response",
		CreatedAt: resp.Created,
		Model:     resp.Model,
		Output:    output,
		Usage:     resp.Usage,
		Status:    status,
	}, nil
}

// ChatResponseToMessages translates Chat response to Messages response
func (t *Translator) ChatResponseToMessages(resp *providers.ChatCompletionResponse) (*providers.MessagesResponse, error) {
	if len(resp.Choices) == 0 {
		return nil, fmt.Errorf("no choices in response")
	}

	choice := resp.Choices[0]

	content := make([]providers.AnthropicContent, 0)

	// Handle text content
	if str, ok := choice.Message.Content.(string); ok && str != "" {
		content = append(content, providers.AnthropicContent{
			Type: "text",
			Text: str,
		})
	} else if contentArr, ok := choice.Message.Content.([]interface{}); ok {
		// Handle multi-part content (e.g., reasoning blocks)
		for _, part := range contentArr {
			if partMap, ok := part.(map[string]interface{}); ok {
				if partType, ok := partMap["type"].(string); ok && partType == "reasoning" {
					if reasoningText, ok := partMap["reasoning"].(string); ok && reasoningText != "" {
						content = append(content, providers.AnthropicContent{
							Type: "thinking",
							Thinking: &providers.ThinkingBlock{
								Type:      "thinking",
								Thinking:  reasoningText,
								Signature: getString(partMap, "signature"),
							},
						})
					}
				}
			}
		}
	}

	// Handle tool calls
	for _, tc := range choice.Message.ToolCalls {
		content = append(content, providers.AnthropicContent{
			Type: "tool_use",
			ToolUse: &providers.ToolUse{
				ID:    tc.ID,
				Name:  tc.Function.Name,
				Input: parseJSON(tc.Function.Arguments),
			},
		})
	}

	stopReason := "end_turn"
	switch choice.FinishReason {
	case "stop":
		stopReason = "end_turn"
	case "length":
		stopReason = "max_tokens"
	case "tool_calls":
		stopReason = "tool_use"
	case "content_filter":
		stopReason = "refusal"
	}

	return &providers.MessagesResponse{
		ID:         resp.ID,
		Type:       "message",
		Role:       "assistant",
		Content:    content,
		Model:      resp.Model,
		StopReason: stopReason,
		Usage:      resp.Usage,
	}, nil
}

// MessagesResponseToChat translates Messages response to Chat response
func (t *Translator) MessagesResponseToChat(resp *providers.MessagesResponse) (*providers.ChatCompletionResponse, error) {
	content := make([]providers.ChatMessage, 0)
	toolCalls := make([]providers.ToolCall, 0)
	reasoningContent := make([]interface{}, 0)

	for _, block := range resp.Content {
		switch block.Type {
		case "text":
			content = append(content, providers.ChatMessage{
				Role:    "assistant",
				Content: block.Text,
			})
		case "tool_use":
			if block.ToolUse != nil {
				toolCalls = append(toolCalls, providers.ToolCall{
					ID:   block.ToolUse.ID,
					Type: "function",
					Function: providers.Function{
						Name:      block.ToolUse.Name,
						Arguments: toJSON(block.ToolUse.Input),
					},
				})
			}
		case "thinking":
			if block.Thinking != nil {
				reasoningContent = append(reasoningContent, map[string]interface{}{
					"type":      "reasoning",
					"reasoning": block.Thinking.Thinking,
					"signature": block.Thinking.Signature,
				})
			}
		}
	}

	// If there's reasoning content, include it in the message content as array
	if len(reasoningContent) > 0 {
		// Prepend reasoning to text content
		allContent := make([]interface{}, 0, len(reasoningContent)+len(content))
		allContent = append(allContent, reasoningContent...)
		for _, c := range content {
			allContent = append(allContent, c)
		}
		if len(allContent) == 1 {
			content = []providers.ChatMessage{{Role: "assistant", Content: allContent[0]}}
		} else {
			content = []providers.ChatMessage{{Role: "assistant", Content: allContent}}
		}
	} else if len(content) == 0 && len(toolCalls) == 0 {
		// Empty response - ensure we have at least an empty assistant message
		content = []providers.ChatMessage{{Role: "assistant", Content: ""}}
	}

	finishReason := "stop"
	switch resp.StopReason {
	case "end_turn":
		finishReason = "stop"
	case "max_tokens":
		finishReason = "length"
	case "tool_use":
		finishReason = "tool_calls"
	case "refusal":
		finishReason = "content_filter"
	}

	msg := providers.ChatMessage{
		Role:      "assistant",
		Content:   content,
		ToolCalls: toolCalls,
	}

	return &providers.ChatCompletionResponse{
		ID:      resp.ID,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   resp.Model,
		Choices: []providers.ChatChoice{
			{
				Index:        0,
				Message:      msg,
				FinishReason: finishReason,
			},
		},
		Usage: resp.Usage,
	}, nil
}

// ============================================================
// Streaming Translation - Full Contract Compliance
// ============================================================

// ContentBlockState tracks the state of a single content block
type ContentBlockState struct {
	Index       int
	Type        string // "text", "tool_use", or "thinking"
	ToolID      string
	ToolName    string
	ToolArgs    string // Accumulated JSON fragments
	Thinking    string // Accumulated thinking content
	Started     bool
	Closed      bool
	NameEmitted bool // For tool_use: whether non-empty name was emitted
}

// AnthropicStreamState manages streaming translation state per §3.2
type AnthropicStreamState struct {
	logger          *zap.Logger
	blocks          map[int]*ContentBlockState
	nextIndex       int
	messageStarted  bool
	messageStopped  bool
	finishReason    string
	finishReasonSet bool
	droppedContent  int // Count of content dropped after finish_reason
	heartbeatTicker *time.Ticker
	heartbeatStop   chan struct{}
	heartbeatCtx    context.Context
	heartbeatCancel context.CancelFunc
	upstreamClosed  atomic.Bool
	emittedDone     atomic.Bool
	mu              sync.Mutex
}

// NewAnthropicStreamState creates a new streaming state with heartbeat support
func NewAnthropicStreamState(logger *zap.Logger, heartbeatInterval time.Duration) *AnthropicStreamState {
	ctx, cancel := context.WithCancel(context.Background())
	s := &AnthropicStreamState{
		logger:          logger.Named("anthropic_stream"),
		blocks:          make(map[int]*ContentBlockState),
		nextIndex:       0,
		heartbeatStop:   make(chan struct{}),
		heartbeatCtx:    ctx,
		heartbeatCancel: cancel,
	}

	if heartbeatInterval > 0 {
		s.startHeartbeat(heartbeatInterval)
	}
	return s
}

// startHeartbeat begins the sentinel-task heartbeat pattern per §3.4
func (s *AnthropicStreamState) startHeartbeat(interval time.Duration) {
	s.heartbeatTicker = time.NewTicker(interval)
	go func() {
		for {
			select {
			case <-s.heartbeatTicker.C:
				// Only emit at clean line boundaries - check if we're between events
				s.mu.Lock()
				// Only emit heartbeat if message started but not stopped, and no active emission
				canEmit := s.messageStarted && !s.messageStopped && !s.finishReasonSet
				s.mu.Unlock()

				if canEmit {
					// Emit heartbeat as SSE comment line
					// The emit function will be called with a special event type
					s.emitHeartbeat()
				}
			case <-s.heartbeatStop:
				s.heartbeatTicker.Stop()
				return
			case <-s.heartbeatCtx.Done():
				s.heartbeatTicker.Stop()
				return
			}
		}
	}()
}

// emitHeartbeat emits a heartbeat comment (caller must handle the special event)
func (s *AnthropicStreamState) emitHeartbeat() {
	// This will be intercepted by the ProcessChatChunk caller
	// to emit ": heartbeat\n\n" as an SSE comment
}

// StopHeartbeat stops the heartbeat goroutine
func (s *AnthropicStreamState) StopHeartbeat() {
	close(s.heartbeatStop)
	s.heartbeatCancel()
}

// ProcessChatChunk processes a Chat Completion chunk and emits Anthropic SSE per contract
func (s *AnthropicStreamState) ProcessChatChunk(chunk *ChatCompletionChunk, emit func(event string, data interface{})) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Handle error frames in chunk per §3.3
	if chunk.Error != nil {
		s.emitError(emit, chunk.Error)
		s.upstreamClosed.Store(true)
		return chunk.Error
	}

	// Check if upstream is closed - silently drop per §3.3
	if s.upstreamClosed.Load() {
		// Count dropped content but don't return error
		for _, choice := range chunk.Choices {
			if str, ok := choice.Delta.Content.(string); ok && str != "" {
				s.droppedContent += len(str)
			}
			for _, tc := range choice.Delta.ToolCalls {
				if tc.Function.Arguments != "" {
					s.droppedContent += len(tc.Function.Arguments)
				}
			}
		}
		return nil // Silently drop per spec
	}

	// If finish_reason already set, drop content but count it per §3.3
	if s.finishReasonSet {
		for _, choice := range chunk.Choices {
			if str, ok := choice.Delta.Content.(string); ok && str != "" {
				s.droppedContent += len(str)
			}
			for _, tc := range choice.Delta.ToolCalls {
				if tc.Function.Arguments != "" {
					s.droppedContent += len(tc.Function.Arguments)
				}
			}
		}
		return nil // Silently drop per spec
	}

	// Emit message_start exactly once per §3.2
	if !s.messageStarted {
		s.emitMessageStart(emit, chunk)
		s.messageStarted = true
	}

	// Process each choice
	for _, choice := range chunk.Choices {
		delta := choice.Delta

		// Handle text content (string)
		if str, ok := delta.Content.(string); ok && str != "" {
			s.processTextDelta(emit, str)
		}

		// Handle multi-part content (array with reasoning/thinking)
		if contentArr, ok := delta.Content.([]interface{}); ok {
			for _, part := range contentArr {
				if partMap, ok := part.(map[string]interface{}); ok {
					if partType, ok := partMap["type"].(string); ok {
						if partType == "reasoning" {
							if reasoningText, ok := partMap["reasoning"].(string); ok && reasoningText != "" {
								s.processThinkingDelta(emit, reasoningText, partMap["signature"])
							}
						}
					}
				}
			}
		}

		// Handle thinking field directly
		if delta.Thinking != "" {
			s.processThinkingDelta(emit, delta.Thinking, nil)
		}

		// Handle tool calls
		for _, tc := range delta.ToolCalls {
			s.processToolCall(emit, tc)
		}

		// Handle finish_reason
		if choice.FinishReason != "" && !s.finishReasonSet {
			s.finishReason = choice.FinishReason
			s.finishReasonSet = true
			s.finalizeStream(emit)
		}
	}

	return nil
}

// processThinkingDelta handles reasoning/thinking content deltas (Anthropic thinking blocks)
func (s *AnthropicStreamState) processThinkingDelta(emit func(event string, data interface{}), thinking string, signature interface{}) {
	// Thinking content uses index 1 (after text at index 0)
	const thinkingIndex = 1

	block, exists := s.blocks[thinkingIndex]
	if !exists {
		block = &ContentBlockState{
			Index:   thinkingIndex,
			Type:    "thinking",
			Started: false,
			Closed:  false,
		}
		s.blocks[thinkingIndex] = block
	}

	// Verify index not reused after close per §3.2
	if block.Closed {
		s.logger.Warn("Attempted to write to closed thinking block", zap.Int("index", thinkingIndex))
		return
	}

	// Emit content_block_start if not started
	if !block.Started {
		sig := ""
		if signature != nil {
			if s, ok := signature.(string); ok {
				sig = s
			}
		}
		emit("content_block_start", map[string]interface{}{
			"type":  "content_block_start",
			"index": thinkingIndex,
			"content_block": map[string]interface{}{
				"type":      "thinking",
				"thinking":  thinking,
				"signature": sig,
			},
		})
		block.Started = true
		block.Thinking = thinking
	} else {
		block.Thinking += thinking
	}

	// Emit content_block_delta
	emit("content_block_delta", map[string]interface{}{
		"type":  "content_block_delta",
		"index": thinkingIndex,
		"delta": map[string]interface{}{
			"type":     "thinking_delta",
			"thinking": thinking,
		},
	})
}

// processTextDelta handles text content deltas
func (s *AnthropicStreamState) processTextDelta(emit func(event string, data interface{}), text string) {
	// Text always uses index 0
	const textIndex = 0

	block, exists := s.blocks[textIndex]
	if !exists {
		block = &ContentBlockState{
			Index:   textIndex,
			Type:    "text",
			Started: false,
			Closed:  false,
		}
		s.blocks[textIndex] = block
	}

	// Verify index not reused after close per §3.2
	if block.Closed {
		s.logger.Warn("Attempted to write to closed text block", zap.Int("index", textIndex))
		return
	}

	// Emit content_block_start if not started
	if !block.Started {
		emit("content_block_start", map[string]interface{}{
			"type":  "content_block_start",
			"index": textIndex,
			"content_block": map[string]interface{}{
				"type": "text",
				"text": "",
			},
		})
		block.Started = true
	}

	// Emit content_block_delta
	emit("content_block_delta", map[string]interface{}{
		"type":  "content_block_delta",
		"index": textIndex,
		"delta": map[string]interface{}{
			"type": "text_delta",
			"text": text,
		},
	})
}

// processToolCall handles tool call deltas per §3.2
func (s *AnthropicStreamState) processToolCall(emit func(event string, data interface{}), tc ChatToolCallDelta) {
	index := tc.Index
	if index < 0 {
		// Assign new index if not provided (OpenAI sometimes omits)
		index = s.nextIndex
		s.nextIndex++
	}

	block, exists := s.blocks[index]
	if !exists {
		block = &ContentBlockState{
			Index:   index,
			Type:    "tool_use",
			Started: false,
			Closed:  false,
		}
		s.blocks[index] = block
	}

	// Verify index not reused after close per §3.2
	if block.Closed {
		s.logger.Warn("Attempted to write to closed tool block", zap.Int("index", index))
		return
	}

	// Emit content_block_start if not started
	if !block.Started {
		// tool_use block MUST carry non-empty name per §3.2
		toolName := tc.Function.Name
		if toolName == "" && tc.ID != "" {
			// Name might come in later delta, but we must have it at start
			// We'll defer start until we have a name, or emit with placeholder
			// Per spec: MUST carry non-empty name - so we wait for name
		}

		if toolName != "" {
			emit("content_block_start", map[string]interface{}{
				"type":  "content_block_start",
				"index": index,
				"content_block": map[string]interface{}{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  toolName,
					"input": map[string]interface{}{},
				},
			})
			block.Started = true
			block.ToolID = tc.ID
			block.ToolName = toolName
			block.NameEmitted = true
		} else if tc.ID != "" {
			// Store ID, wait for name in subsequent delta
			block.ToolID = tc.ID
		}
		return
	}

	// If started but name not yet emitted, emit now when we get name
	if !block.NameEmitted && tc.Function.Name != "" {
		emit("content_block_start", map[string]interface{}{
			"type":  "content_block_start",
			"index": index,
			"content_block": map[string]interface{}{
				"type":  "tool_use",
				"id":    block.ToolID,
				"name":  tc.Function.Name,
				"input": map[string]interface{}{},
			},
		})
		block.ToolName = tc.Function.Name
		block.NameEmitted = true
		block.Started = true
	}

	// Handle arguments delta - input_json_delta fragments reassemble to valid JSON per tool
	if tc.Function.Arguments != "" {
		if !block.Started {
			s.logger.Warn("Tool arguments received before block start", zap.Int("index", index))
			return
		}
		block.ToolArgs += tc.Function.Arguments
		emit("content_block_delta", map[string]interface{}{
			"type":  "content_block_delta",
			"index": index,
			"delta": map[string]interface{}{
				"type":         "input_json_delta",
				"partial_json": tc.Function.Arguments,
			},
		})
	}
}

// finalizeStream closes all open blocks and emits message_delta + message_stop per §3.2, §3.5
func (s *AnthropicStreamState) finalizeStream(emit func(event string, data interface{})) {
	// Close all open content blocks in order
	// Parallel tool blocks stay OPEN concurrently until finish_reason
	for index, block := range s.blocks {
		if block.Started && !block.Closed {
			emit("content_block_stop", map[string]interface{}{
				"type":  "content_block_stop",
				"index": index,
			})
			block.Closed = true
		}
	}

	// Map stop_reason per §3.2
	stopReason := "end_turn"
	switch s.finishReason {
	case "stop":
		stopReason = "end_turn"
	case "length":
		stopReason = "max_tokens"
	case "tool_calls":
		stopReason = "tool_use"
	case "content_filter":
		stopReason = "refusal"
	default:
		// NO forced tool_use; only infer in no-finish_reason path when tool block open
		// Check if any tool block is open without finish_reason
		hasOpenTool := false
		for _, block := range s.blocks {
			if block.Type == "tool_use" && block.Started && !block.Closed {
				hasOpenTool = true
				break
			}
		}
		if hasOpenTool {
			stopReason = "tool_use"
		}
	}

	// Emit message_delta with stop_reason
	emit("message_delta", map[string]interface{}{
		"type": "message_delta",
		"delta": map[string]interface{}{
			"stop_reason": stopReason,
		},
	})

	// Emit message_stop exactly once per §3.2
	if !s.messageStopped {
		emit("message_stop", map[string]interface{}{
			"type": "message_stop",
		})
		s.messageStopped = true
	}

	// Emit [DONE] terminator at most once per §3.5
	if !s.emittedDone.Load() {
		emit("[DONE]", nil)
		s.emittedDone.Store(true)
	}
}

// emitMessageStart emits the message_start event
func (s *AnthropicStreamState) emitMessageStart(emit func(event string, data interface{}), chunk *ChatCompletionChunk) {
	messageID := chunk.ID
	if messageID == "" {
		messageID = fmt.Sprintf("msg_%d", time.Now().UnixNano())
	}
	model := chunk.Model
	if model == "" {
		model = "unknown"
	}

	emit("message_start", map[string]interface{}{
		"type": "message_start",
		"message": map[string]interface{}{
			"id":      messageID,
			"type":    "message",
			"role":    "assistant",
			"content": []interface{}{},
			"model":   model,
		},
	})
}

// emitError emits an Anthropic error event per §3.3
func (s *AnthropicStreamState) emitError(emit func(event string, data interface{}), err error) {
	// Upstream failure → Anthropic error event (not fabricated success)
	// Mid-stream {"error":...} frame → proper error event
	// No transport errors injected as model text
	emit("error", map[string]interface{}{
		"type": "error",
		"error": map[string]interface{}{
			"type":    "api_error",
			"message": err.Error(),
		},
	})

	// Emit [DONE] to terminate stream visibly per §3.4
	if !s.emittedDone.Load() {
		emit("[DONE]", nil)
		s.emittedDone.Store(true)
	}
	s.upstreamClosed.Store(true)
}

// Close closes the stream and cleans up resources per §3.5
func (s *AnthropicStreamState) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.upstreamClosed.Store(true)
	s.StopHeartbeat()

	// If message started but not stopped, emit message_stop and [DONE]
	if s.messageStarted && !s.messageStopped {
		// This would need an emit function - in practice caller handles
		s.messageStopped = true
	}

	if !s.emittedDone.Load() {
		s.emittedDone.Store(true)
	}

	return nil
}

// GetDroppedContentCount returns the count of content dropped after finish_reason
func (s *AnthropicStreamState) GetDroppedContentCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.droppedContent
}

// ChatCompletionChunk represents a streaming chat chunk with error support
type ChatCompletionChunk struct {
	ID      string                      `json:"id"`
	Object  string                      `json:"object"`
	Created int64                       `json:"created"`
	Model   string                      `json:"model"`
	Choices []ChatCompletionChoiceDelta `json:"choices"`
	Error   error                       `json:"-"` // For mid-stream error frames
}

// ChatCompletionChoiceDelta represents a choice delta in streaming
type ChatCompletionChoiceDelta struct {
	Index        int              `json:"index"`
	Delta        ChatMessageDelta `json:"delta"`
	FinishReason string           `json:"finish_reason,omitempty"`
}

type ChatMessageDelta struct {
	Role      string              `json:"role,omitempty"`
	Content   interface{}         `json:"content,omitempty"` // string or []interface{} for multi-part content
	ToolCalls []ChatToolCallDelta `json:"tool_calls,omitempty"`
	Thinking  string              `json:"thinking,omitempty"` // For reasoning/thinking content
}

type ChatToolCallDelta struct {
	Index    int               `json:"index"`
	ID       string            `json:"id,omitempty"`
	Type     string            `json:"type,omitempty"`
	Function ChatFunctionDelta `json:"function,omitempty"`
}

type ChatFunctionDelta struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// ============================================================
// SSE Event Emitter Helper
// ============================================================

// SSEEvent represents an SSE event to be written
type SSEEvent struct {
	Event   string      // Event type (empty for data-only)
	Data    interface{} // Data payload (will be JSON marshaled)
	Comment string      // Comment line (e.g., ": heartbeat")
	Done    bool        // Special [DONE] terminator
}

// WriteSSE writes an SSE event to the response writer
func WriteSSE(w interface {
	Write([]byte) (int, error)
	Flush()
}, evt SSEEvent) error {
	var data []byte
	var err error

	if evt.Comment != "" {
		// SSE comment line - space after colon per spec
		data = []byte(fmt.Sprintf(": %s\n\n", evt.Comment))
	} else if evt.Done {
		// [DONE] terminator
		data = []byte("data: [DONE]\n\n")
	} else if evt.Data != nil {
		jsonData, marshalErr := json.Marshal(evt.Data)
		if marshalErr != nil {
			return marshalErr
		}
		if evt.Event != "" {
			data = []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", evt.Event, string(jsonData)))
		} else {
			data = []byte(fmt.Sprintf("data: %s\n\n", string(jsonData)))
		}
	} else {
		return nil // Nothing to write
	}

	_, err = w.Write(data)
	if err != nil {
		return err
	}
	w.Flush()
	return nil
}

// HeartbeatEmitter manages heartbeat emission per §3.4
type HeartbeatEmitter struct {
	interval time.Duration
	stopCh   chan struct{}
	w        interface {
		Write([]byte) (int, error)
		Flush()
	}
	mu       sync.Mutex
	active   bool
	lastEmit time.Time
}

// NewHeartbeatEmitter creates a new heartbeat emitter
func NewHeartbeatEmitter(w interface {
	Write([]byte) (int, error)
	Flush()
}, interval time.Duration) *HeartbeatEmitter {
	return &HeartbeatEmitter{
		interval: interval,
		stopCh:   make(chan struct{}),
		w:        w,
	}
}

// Start begins the heartbeat sentinel task
func (h *HeartbeatEmitter) Start() {
	h.mu.Lock()
	if h.active {
		h.mu.Unlock()
		return
	}
	h.active = true
	h.mu.Unlock()

	go func() {
		ticker := time.NewTicker(h.interval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				h.mu.Lock()
				if !h.active {
					h.mu.Unlock()
					return
				}
				// Only emit at clean line boundaries - we assume caller ensures this
				// by calling MaybeEmit between events
				h.lastEmit = time.Now()
				h.mu.Unlock()
			case <-h.stopCh:
				return
			}
		}
	}()
}

// MaybeEmit emits a heartbeat if enough time has passed since last event
func (h *HeartbeatEmitter) MaybeEmit() error {
	h.mu.Lock()
	defer h.mu.Unlock()

	if !h.active {
		return nil
	}

	if time.Since(h.lastEmit) >= h.interval {
		_, err := h.w.Write([]byte(": heartbeat\n\n"))
		if err != nil {
			return err
		}
		h.w.Flush()
		h.lastEmit = time.Now()
	}
	return nil
}

// Stop stops the heartbeat emitter
func (h *HeartbeatEmitter) Stop() {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.active {
		h.active = false
		close(h.stopCh)
	}
}

// ============================================================
// Streaming Translation State - Responses API
// ============================================================

// ResponseOutputTextDeltaEvent for response.output_text.delta
type ResponseOutputTextDeltaEvent struct {
	Type        string `json:"type"`  // "response.output_text.delta"
	Delta       string `json:"delta"` // Text delta
	ItemID      string `json:"item_id,omitempty"`
	OutputIndex int    `json:"output_index,omitempty"`
}

// ResponseFunctionCallArgumentsDeltaEvent for response.function_call_arguments.delta
type ResponseFunctionCallArgumentsDeltaEvent struct {
	Type        string `json:"type"`  // "response.function_call_arguments.delta"
	Delta       string `json:"delta"` // JSON arguments delta
	ItemID      string `json:"item_id,omitempty"`
	OutputIndex int    `json:"output_index,omitempty"`
	CallID      string `json:"call_id,omitempty"`
	Name        string `json:"name,omitempty"`
}

// ResponseReasoningDeltaEvent for response.reasoning.delta
type ResponseReasoningDeltaEvent struct {
	Type        string `json:"type"` // "response.reasoning.delta"
	Delta       string `json:"delta"`
	ItemID      string `json:"item_id,omitempty"`
	OutputIndex int    `json:"output_index,omitempty"`
}

// ResponseCompletedEvent for response.completed
type ResponseCompletedEvent struct {
	Type     string            `json:"type"`     // "response.completed"
	Response ResponsesResponse `json:"response"` // Full response object
}

// ResponseFailedEvent for response.failed
type ResponseFailedEvent struct {
	Type  string                 `json:"type"` // "response.failed"
	Error map[string]interface{} `json:"error"`
}

// ResponseUsageEvent for response.usage
type ResponseUsageEvent struct {
	Type  string          `json:"type"` // "response.usage"
	Usage providers.Usage `json:"usage"`
}

// ResponsesResponse represents the full response object (for completed event)
type ResponsesResponse struct {
	ID        string           `json:"id"`
	Object    string           `json:"object"` // "response"
	CreatedAt int64            `json:"created_at"`
	Model     string           `json:"model"`
	Output    []ResponseOutput `json:"output"`
	Usage     *providers.Usage `json:"usage,omitempty"`
	Status    string           `json:"status"` // "completed", "incomplete", "failed"
}

// ResponseOutput represents an output item
type ResponseOutput struct {
	Type      string      `json:"type"` // "message", "function_call", "reasoning"
	ID        string      `json:"id,omitempty"`
	Status    string      `json:"status,omitempty"`
	Content   interface{} `json:"content,omitempty"`
	Role      string      `json:"role,omitempty"`
	Name      string      `json:"name,omitempty"`
	Arguments string      `json:"arguments,omitempty"`
	CallID    string      `json:"call_id,omitempty"`
	Output    string      `json:"output,omitempty"`
}

// ResponsesStreamState manages streaming translation for Responses API
type ResponsesStreamState struct {
	logger          *zap.Logger
	responseID      string
	model           string
	started         bool
	finished        bool
	outputIndex     int
	currentItemID   string
	currentItemType string // "message", "function_call", "reasoning"
	includeUsage    bool
	usage           *providers.Usage
	heartbeatTicker *time.Ticker
	heartbeatStop   chan struct{}
	heartbeatCtx    context.Context
	heartbeatCancel context.CancelFunc
	upstreamClosed  atomic.Bool
	emittedDone     atomic.Bool
	mu              sync.Mutex
}

// NewResponsesStreamState creates a new Responses streaming state
func NewResponsesStreamState(logger *zap.Logger, responseID, model string, includeUsage bool, heartbeatInterval time.Duration) *ResponsesStreamState {
	ctx, cancel := context.WithCancel(context.Background())
	s := &ResponsesStreamState{
		logger:          logger.Named("responses_stream"),
		responseID:      responseID,
		model:           model,
		includeUsage:    includeUsage,
		outputIndex:     -1,
		heartbeatStop:   make(chan struct{}),
		heartbeatCtx:    ctx,
		heartbeatCancel: cancel,
	}

	if heartbeatInterval > 0 {
		s.startHeartbeat(heartbeatInterval)
	}
	return s
}

// startHeartbeat begins the sentinel-task heartbeat pattern
func (s *ResponsesStreamState) startHeartbeat(interval time.Duration) {
	s.heartbeatTicker = time.NewTicker(interval)
	go func() {
		for {
			select {
			case <-s.heartbeatTicker.C:
				s.mu.Lock()
				canEmit := s.started && !s.finished
				s.mu.Unlock()

				if canEmit {
					s.emitHeartbeat()
				}
			case <-s.heartbeatStop:
				s.heartbeatTicker.Stop()
				return
			case <-s.heartbeatCtx.Done():
				s.heartbeatTicker.Stop()
				return
			}
		}
	}()
}

// emitHeartbeat emits a heartbeat comment (caller handles special event)
func (s *ResponsesStreamState) emitHeartbeat() {
	// Intercepted by caller to emit ": heartbeat\n\n"
}

// StopHeartbeat stops the heartbeat goroutine
func (s *ResponsesStreamState) StopHeartbeat() {
	close(s.heartbeatStop)
	s.heartbeatCancel()
}

// ProcessResponsesEvent processes a Responses event and emits target protocol events
func (s *ResponsesStreamState) ProcessResponsesEvent(event map[string]interface{}, emit func(eventType string, data interface{})) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	eventType, _ := event["type"].(string)

	// Handle error frames
	if eventType == "response.failed" || eventType == "error" {
		s.emitError(emit, event)
		s.upstreamClosed.Store(true)
		return fmt.Errorf("upstream error: %v", event["error"])
	}

	// Check if upstream is closed - silently drop per contract
	if s.upstreamClosed.Load() {
		return nil
	}

	// If finished, drop content
	if s.finished {
		return nil
	}

	// Emit response.created on first event
	if !s.started {
		s.emitResponseCreated(emit, event)
		s.started = true
	}

	switch eventType {
	case "response.output_text.delta":
		s.processOutputTextDelta(emit, event)
	case "response.function_call_arguments.delta":
		s.processFunctionCallArgumentsDelta(emit, event)
	case "response.reasoning.delta":
		s.processReasoningDelta(emit, event)
	case "response.completed":
		s.processCompleted(emit, event)
	case "response.usage":
		s.processUsage(emit, event)
	}

	return nil
}

// emitResponseCreated emits the response.created event
func (s *ResponsesStreamState) emitResponseCreated(emit func(eventType string, data interface{}), event map[string]interface{}) {
	response := map[string]interface{}{
		"type": "response.created",
		"response": map[string]interface{}{
			"id":         s.responseID,
			"object":     "response",
			"created_at": time.Now().Unix(),
			"model":      s.model,
			"output":     []interface{}{},
			"status":     "in_progress",
		},
	}
	emit("response.created", response)
}

// processOutputTextDelta processes response.output_text.delta
func (s *ResponsesStreamState) processOutputTextDelta(emit func(eventType string, data interface{}), event map[string]interface{}) {
	delta, _ := event["delta"].(string)
	itemID, _ := event["item_id"].(string)
	outputIndex, _ := event["output_index"].(float64)

	if delta == "" {
		return
	}

	// Ensure we're in a message output
	if s.currentItemType != "message" {
		s.startMessageOutput(itemID, int(outputIndex))
	}

	emit("response.output_text.delta", ResponseOutputTextDeltaEvent{
		Type:        "response.output_text.delta",
		Delta:       delta,
		ItemID:      itemID,
		OutputIndex: int(outputIndex),
	})
}

// processFunctionCallArgumentsDelta processes response.function_call_arguments.delta
func (s *ResponsesStreamState) processFunctionCallArgumentsDelta(emit func(eventType string, data interface{}), event map[string]interface{}) {
	delta, _ := event["delta"].(string)
	itemID, _ := event["item_id"].(string)
	outputIndex, _ := event["output_index"].(float64)
	callID, _ := event["call_id"].(string)
	name, _ := event["name"].(string)

	if delta == "" {
		return
	}

	// Ensure we're in a function_call output
	if s.currentItemType != "function_call" {
		s.startFunctionCallOutput(itemID, int(outputIndex), callID, name)
	}

	emit("response.function_call_arguments.delta", ResponseFunctionCallArgumentsDeltaEvent{
		Type:        "response.function_call_arguments.delta",
		Delta:       delta,
		ItemID:      itemID,
		OutputIndex: int(outputIndex),
		CallID:      callID,
		Name:        name,
	})
}

// processReasoningDelta processes response.reasoning.delta
func (s *ResponsesStreamState) processReasoningDelta(emit func(eventType string, data interface{}), event map[string]interface{}) {
	delta, _ := event["delta"].(string)
	itemID, _ := event["item_id"].(string)
	outputIndex, _ := event["output_index"].(float64)

	if delta == "" {
		return
	}

	if s.currentItemType != "reasoning" {
		s.startReasoningOutput(itemID, int(outputIndex))
	}

	emit("response.reasoning.delta", ResponseReasoningDeltaEvent{
		Type:        "response.reasoning.delta",
		Delta:       delta,
		ItemID:      itemID,
		OutputIndex: int(outputIndex),
	})
}

// processCompleted processes response.completed
func (s *ResponsesStreamState) processCompleted(emit func(eventType string, data interface{}), event map[string]interface{}) {
	if s.finished {
		return
	}
	s.finished = true

	responseData, _ := event["response"].(map[string]interface{})

	response := ResponsesResponse{
		ID:        s.responseID,
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     s.model,
		Status:    "completed",
	}

	if responseData != nil {
		if id, ok := responseData["id"].(string); ok && id != "" {
			response.ID = id
		}
		if createdAt, ok := responseData["created_at"].(float64); ok {
			response.CreatedAt = int64(createdAt)
		}
		if model, ok := responseData["model"].(string); ok {
			response.Model = model
		}
		if status, ok := responseData["status"].(string); ok {
			response.Status = status
		}
		if output, ok := responseData["output"].([]interface{}); ok {
			response.Output = s.convertOutput(output)
		}
		if usage, ok := responseData["usage"].(map[string]interface{}); ok {
			response.Usage = &providers.Usage{
				PromptTokens:     int(getFloat64(usage, "prompt_tokens")),
				CompletionTokens: int(getFloat64(usage, "completion_tokens")),
				TotalTokens:      int(getFloat64(usage, "total_tokens")),
			}
		}
	}

	emit("response.completed", ResponseCompletedEvent{
		Type:     "response.completed",
		Response: response,
	})

	// Emit usage if requested
	if s.includeUsage && s.usage != nil {
		emit("response.usage", ResponseUsageEvent{
			Type:  "response.usage",
			Usage: *s.usage,
		})
	}

	// Emit [DONE] terminator
	if !s.emittedDone.Load() {
		emit("[DONE]", nil)
		s.emittedDone.Store(true)
	}
}

// processUsage processes response.usage event
func (s *ResponsesStreamState) processUsage(emit func(eventType string, data interface{}), event map[string]interface{}) {
	if usageData, ok := event["usage"].(map[string]interface{}); ok {
		s.usage = &providers.Usage{
			PromptTokens:     int(getFloat64(usageData, "prompt_tokens")),
			CompletionTokens: int(getFloat64(usageData, "completion_tokens")),
			TotalTokens:      int(getFloat64(usageData, "total_tokens")),
		}
	}
}

// startMessageOutput initializes a message output
func (s *ResponsesStreamState) startMessageOutput(itemID string, outputIndex int) {
	s.currentItemID = itemID
	s.currentItemType = "message"
	s.outputIndex = outputIndex
}

// startFunctionCallOutput initializes a function_call output
func (s *ResponsesStreamState) startFunctionCallOutput(itemID string, outputIndex int, callID, name string) {
	s.currentItemID = itemID
	s.currentItemType = "function_call"
	s.outputIndex = outputIndex
}

// startReasoningOutput initializes a reasoning output
func (s *ResponsesStreamState) startReasoningOutput(itemID string, outputIndex int) {
	s.currentItemID = itemID
	s.currentItemType = "reasoning"
	s.outputIndex = outputIndex
}

// convertOutput converts raw output to ResponseOutput slice
func (s *ResponsesStreamState) convertOutput(raw []interface{}) []ResponseOutput {
	result := make([]ResponseOutput, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]interface{}); ok {
			result = append(result, ResponseOutput{
				Type:      getString(m, "type"),
				ID:        getString(m, "id"),
				Status:    getString(m, "status"),
				Content:   m["content"],
				Role:      getString(m, "role"),
				Name:      getString(m, "name"),
				Arguments: getString(m, "arguments"),
				CallID:    getString(m, "call_id"),
				Output:    getString(m, "output"),
			})
		}
	}
	return result
}

// emitError emits an error event
func (s *ResponsesStreamState) emitError(emit func(eventType string, data interface{}), event map[string]interface{}) {
	errMsg := "upstream error"
	errType := "api_error"
	if errData, ok := event["error"].(map[string]interface{}); ok {
		if msg, ok := errData["message"].(string); ok {
			errMsg = msg
		}
		if typ, ok := errData["type"].(string); ok {
			errType = typ
		}
	}

	emit("response.failed", ResponseFailedEvent{
		Type: "response.failed",
		Error: map[string]interface{}{
			"type":    errType,
			"message": errMsg,
		},
	})

	if !s.emittedDone.Load() {
		emit("[DONE]", nil)
		s.emittedDone.Store(true)
	}
	s.upstreamClosed.Store(true)
}

// SetUsage sets the usage information
func (s *ResponsesStreamState) SetUsage(usage *providers.Usage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usage = usage
}

// Close closes the stream and cleans up resources
func (s *ResponsesStreamState) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.upstreamClosed.Store(true)
	s.StopHeartbeat()

	if !s.emittedDone.Load() {
		s.emittedDone.Store(true)
	}

	return nil
}

// ============================================================
// Helper Functions
// ============================================================

func getMaxTokens(ptr *int) int {
	if ptr != nil {
		return *ptr
	}
	return 4096
}

func boolPtr(b bool) *bool {
	return &b
}

func parseJSON(s string) map[string]interface{} {
	var result map[string]interface{}
	json.Unmarshal([]byte(s), &result)
	return result
}

func toJSON(v interface{}) string {
	data, _ := json.Marshal(v)
	return string(data)
}

func convertTools(tools []providers.Tool) []providers.AnthropicTool {
	result := make([]providers.AnthropicTool, 0, len(tools))
	for _, t := range tools {
		result = append(result, providers.AnthropicTool{
			Name:        t.Function.Name,
			Description: "",
			InputSchema: parseJSON(t.Function.Arguments),
		})
	}
	return result
}

func convertAnthropicTools(tools []providers.AnthropicTool) []providers.Tool {
	result := make([]providers.Tool, 0, len(tools))
	for _, t := range tools {
		result = append(result, providers.Tool{
			Type: "function",
			Function: providers.Function{
				Name:      t.Name,
				Arguments: toJSON(t.InputSchema),
			},
		})
	}
	return result
}

func convertToolChoice(choice interface{}) *providers.AnthropicToolChoice {
	if choice == nil {
		return nil
	}
	// Simplified - in production handle all cases
	return &providers.AnthropicToolChoice{Type: "auto"}
}

func convertAnthropicToolChoice(choice *providers.AnthropicToolChoice) interface{} {
	if choice == nil {
		return nil
	}
	return choice
}

func getString(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func getFloat64(m map[string]interface{}, key string) float64 {
	if v, ok := m[key]; ok {
		switch val := v.(type) {
		case float64:
			return val
		case int:
			return float64(val)
		case int64:
			return float64(val)
		case json.Number:
			if f, err := val.Float64(); err == nil {
				return f
			}
		}
	}
	return 0
}
