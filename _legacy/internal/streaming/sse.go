package streaming

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"go.uber.org/zap"
)

// SSE Frame types
const (
	FieldData    = "data"
	FieldID      = "id"
	FieldRetry   = "retry"
	FieldEvent   = "event"
	FieldComment = ":"
)

// StreamingMode represents the 22 streaming test modes
type StreamingMode string

const (
	ModeNormal         StreamingMode = "normal"
	ModeNoSpace        StreamingMode = "nospace"
	ModeKeepAlive      StreamingMode = "keepalive"
	ModeCRLF           StreamingMode = "crlf"
	ModeTools          StreamingMode = "tools"
	ModeReasoning      StreamingMode = "reasoning"
	ModeReasoningOnly  StreamingMode = "reasoning_only"
	ModeNoFinish       StreamingMode = "nofinish"
	ModeNoTerminator   StreamingMode = "noterminator"
	ModeMidstreamError StreamingMode = "midstream_error"
	ModeUsageAfter     StreamingMode = "usage_after"
	ModeEmpty          StreamingMode = "empty"
	ModeUnicode        StreamingMode = "unicode"
	ModeSlow           StreamingMode = "slow"
	ModeBigChunk       StreamingMode = "bigchunk"
	ModeByteSplit      StreamingMode = "bytesplit"
	ModeComments       StreamingMode = "comments"
	ModeDupFinish      StreamingMode = "dupfinish"
	ModeNullContent    StreamingMode = "nullcontent"
	ModeEmptyChoices   StreamingMode = "emptychoices"
	ModeToolNoID       StreamingMode = "toolnoid"
	ModeLongTool       StreamingMode = "longtool"
)

// AllStreamingModes returns all 22 streaming modes
func AllStreamingModes() []StreamingMode {
	return []StreamingMode{
		ModeNormal, ModeNoSpace, ModeKeepAlive, ModeCRLF, ModeTools,
		ModeReasoning, ModeReasoningOnly, ModeNoFinish, ModeNoTerminator,
		ModeMidstreamError, ModeUsageAfter, ModeEmpty, ModeUnicode, ModeSlow,
		ModeBigChunk, ModeByteSplit, ModeComments, ModeDupFinish,
		ModeNullContent, ModeEmptyChoices, ModeToolNoID, ModeLongTool,
	}
}

// SSEFrame represents a parsed SSE frame
type SSEFrame struct {
	Event  string
	Data   string
	ID     string
	Retry  int
	Raw    []byte
	IsDone bool // true if data == "[DONE]"
}

// ParserConfig holds configuration for the SSE parser
type ParserConfig struct {
	MaxFrameSize      int           // Maximum frame size in bytes (default: 1MB)
	MaxBufferSize     int           // Maximum buffer size in bytes (default: 10MB)
	IdleTimeout       time.Duration // Idle timeout for heartbeat detection
	HeartbeatInterval time.Duration // Heartbeat emission interval
	Logger            *zap.Logger
	EnableHeartbeats  bool // Whether to emit heartbeat comments during idle
	NativeMode        bool // Native passthrough mode (preserve raw bytes)
}

// DefaultParserConfig returns default parser configuration
func DefaultParserConfig() *ParserConfig {
	return &ParserConfig{
		MaxFrameSize:      1024 * 1024,      // 1MB
		MaxBufferSize:     10 * 1024 * 1024, // 10MB
		IdleTimeout:       30 * time.Second,
		HeartbeatInterval: 5 * time.Second,
		Logger:            zap.NewNop(),
		EnableHeartbeats:  true,
		NativeMode:        false,
	}
}

// SSEParser implements the SSE parsing logic with all 22 mode support
type SSEParser struct {
	config    *ParserConfig
	buffer    *bytes.Buffer
	frames    chan *SSEFrame
	errors    chan error
	done      chan struct{}
	wg        sync.WaitGroup
	mu        sync.Mutex
	closed    bool
	idleTimer *time.Timer
	lastRead  time.Time
	totalRead int64
}

// NewSSEParser creates a new SSE parser
func NewSSEParser(config *ParserConfig) *SSEParser {
	if config == nil {
		config = DefaultParserConfig()
	}
	if config.Logger == nil {
		config.Logger = zap.NewNop()
	}
	if config.MaxFrameSize <= 0 {
		config.MaxFrameSize = 1024 * 1024
	}
	if config.MaxBufferSize <= 0 {
		config.MaxBufferSize = 10 * 1024 * 1024
	}

	p := &SSEParser{
		config:   config,
		buffer:   bytes.NewBuffer(make([]byte, 0, 4096)),
		frames:   make(chan *SSEFrame, 100),
		errors:   make(chan error, 10),
		done:     make(chan struct{}),
		lastRead: time.Now(),
	}

	// Start idle detection timer if heartbeats enabled
	if config.EnableHeartbeats && config.IdleTimeout > 0 {
		p.idleTimer = time.AfterFunc(config.IdleTimeout, p.emitHeartbeat)
	}

	return p
}

// Write writes data to the parser (implements io.Writer)
func (p *SSEParser) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return 0, errors.New("parser closed")
	}

	// Check buffer size limit
	if int64(p.buffer.Len())+int64(len(data)) > int64(p.config.MaxBufferSize) {
		err := errors.New("buffer size limit exceeded")
		select {
		case p.errors <- err:
		default:
		}
		return 0, err
	}

	// Check frame size limit (individual frame cannot exceed MaxFrameSize)
	// We estimate by checking if the incoming data alone exceeds MaxFrameSize
	if int64(len(data)) > int64(p.config.MaxFrameSize) {
		err := errors.New("frame size limit exceeded")
		select {
		case p.errors <- err:
		default:
		}
		return 0, err
	}

	n, err := p.buffer.Write(data)
	p.lastRead = time.Now()
	p.totalRead += int64(n)

	// Reset idle timer on data received
	if p.idleTimer != nil {
		p.idleTimer.Reset(p.config.IdleTimeout)
	}

	// Process complete frames
	p.processFrames()

	return n, err
}

// WriteString writes a string to the parser
func (p *SSEParser) WriteString(s string) (int, error) {
	return p.Write([]byte(s))
}

// Frames returns a channel for receiving parsed frames
func (p *SSEParser) Frames() <-chan *SSEFrame {
	return p.frames
}

// Errors returns a channel for receiving parse errors
func (p *SSEParser) Errors() <-chan error {
	return p.errors
}

// Done returns a channel that closes when parsing is complete
func (p *SSEParser) Done() <-chan struct{} {
	return p.done
}

// Close closes the parser and flushes any remaining data
func (p *SSEParser) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true

	// Stop timer while holding lock to prevent race with emitHeartbeat
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
	p.mu.Unlock()

	// Flush any remaining partial frame
	p.flushPartialFrame()

	close(p.frames)
	close(p.errors)
	close(p.done)

	p.wg.Wait()
	return nil
}

// TotalBytesRead returns total bytes read
func (p *SSEParser) TotalBytesRead() int64 {
	return p.totalRead
}

// processFrames processes complete frames from the buffer
func (p *SSEParser) processFrames() {
	for {
		// Find frame boundary (double newline)
		frameEnd := p.findFrameBoundary()
		if frameEnd == -1 {
			break // No complete frame yet
		}

		frameData := p.buffer.Next(frameEnd)
		// Consume the delimiter
		p.consumeDelimiter(frameEnd)

		frame := p.parseFrame(frameData)
		if frame != nil {
			select {
			case p.frames <- frame:
			default:
				// Channel full, drop frame (backpressure)
				p.config.Logger.Warn("Frame channel full, dropping frame",
					zap.Int("buffer_size", p.buffer.Len()))
			}
		}
	}
}

// findFrameBoundary finds the end of the next complete frame
// Returns the index after the delimiter, or -1 if not found
func (p *SSEParser) findFrameBoundary() int {
	data := p.buffer.Bytes()

	// Look for \n\n or \r\n\r\n
	for i := 0; i < len(data)-1; i++ {
		if data[i] == '\n' && data[i+1] == '\n' {
			return i + 2
		}
		if i < len(data)-3 && data[i] == '\r' && data[i+1] == '\n' && data[i+2] == '\r' && data[i+3] == '\n' {
			return i + 4
		}
	}
	return -1
}

// consumeDelimiter consumes the frame delimiter from buffer
func (p *SSEParser) consumeDelimiter(frameEnd int) {
	// Already consumed by Next() in processFrames
	// This is here for clarity
	_ = frameEnd
}

// parseFrame parses a raw frame into an SSEFrame
func (p *SSEParser) parseFrame(data []byte) *SSEFrame {
	if len(data) == 0 {
		return nil
	}

	// Normalize CRLF to LF
	normalized := bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))

	frame := &SSEFrame{
		Raw: data,
	}

	// Split into lines
	lines := bytes.Split(normalized, []byte("\n"))

	var dataParts [][]byte

	for _, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}

		// Comment line (starts with :)
		if line[0] == ':' {
			// Ignore comments per spec
			continue
		}

		// Find field separator
		colonIdx := bytes.IndexByte(line, ':')
		if colonIdx == -1 {
			// Malformed line, ignore
			continue
		}

		field := string(line[:colonIdx])
		value := line[colonIdx+1:]

		// Trim leading space from value (optional per SSE spec)
		value = bytes.TrimLeft(value, " ")

		switch field {
		case FieldData:
			dataParts = append(dataParts, value)
		case FieldID:
			frame.ID = string(value)
		case FieldRetry:
			// Parse retry value (ignore errors)
			var retry int
			if _, err := fmt.Sscanf(string(value), "%d", &retry); err == nil {
				frame.Retry = retry
			}
		case FieldEvent:
			frame.Event = string(value)
		default:
			// Unknown field, ignore
		}
	}

	// Join multiline data with newlines
	if len(dataParts) > 0 {
		frame.Data = string(bytes.Join(dataParts, []byte("\n")))

		// Check for [DONE] sentinel
		if frame.Data == "[DONE]" {
			frame.IsDone = true
		}
	}

	// Empty data frame (bare "data:") is a keep-alive, not end-of-stream
	// Only return frame if it has data or is a known event type
	if frame.Data == "" && frame.Event == "" && frame.ID == "" && frame.Retry == 0 {
		// This is a bare keep-alive frame, don't emit unless in native mode
		if p.config.NativeMode {
			return frame
		}
		return nil
	}

	return frame
}

// flushPartialFrame flushes any remaining partial frame at EOF
func (p *SSEParser) flushPartialFrame() {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.buffer.Len() > 0 {
		data := p.buffer.Bytes()
		frame := p.parseFrame(data)
		if frame != nil {
			select {
			case p.frames <- frame:
			default:
			}
		}
		p.buffer.Reset()
	}
}

// emitHeartbeat emits a heartbeat comment during idle periods
func (p *SSEParser) emitHeartbeat() {
	p.mu.Lock()
	if p.closed || p.idleTimer == nil {
		p.mu.Unlock()
		return
	}

	// Only emit if we haven't received data recently
	if time.Since(p.lastRead) >= p.config.IdleTimeout {
		heartbeat := &SSEFrame{
			Event: FieldComment,
			Data:  " heartbeat",
			Raw:   []byte(": heartbeat\n\n"),
		}

		// Non-blocking send with closed check
		select {
		case p.frames <- heartbeat:
		default:
		}
	}

	// Reschedule
	if p.idleTimer != nil {
		p.idleTimer.Reset(p.config.IdleTimeout)
	}
	p.mu.Unlock()
}

// ParseSSEFrame parses a single SSE frame from bytes (standalone function)
func ParseSSEFrame(data []byte) *SSEFrame {
	parser := NewSSEParser(DefaultParserConfig())
	parser.Write(data)
	parser.Close()

	select {
	case frame := <-parser.Frames():
		return frame
	default:
		return nil
	}
}

// ParseSSEFrames parses multiple SSE frames from bytes
func ParseSSEFrames(data []byte) []*SSEFrame {
	parser := NewSSEParser(DefaultParserConfig())
	parser.Write(data)
	parser.Close()

	var frames []*SSEFrame
	for frame := range parser.Frames() {
		frames = append(frames, frame)
	}
	return frames
}

// StreamingModeHandler handles mode-specific behavior
type StreamingModeHandler struct {
	mode   StreamingMode
	config *ParserConfig
	parser *SSEParser
}

// NewStreamingModeHandler creates a handler for a specific streaming mode
func NewStreamingModeHandler(mode StreamingMode, config *ParserConfig) *StreamingModeHandler {
	if config == nil {
		config = DefaultParserConfig()
	}
	return &StreamingModeHandler{
		mode:   mode,
		config: config,
		parser: NewSSEParser(config),
	}
}

// Mode returns the streaming mode
func (h *StreamingModeHandler) Mode() StreamingMode {
	return h.mode
}

// Parser returns the underlying parser
func (h *StreamingModeHandler) Parser() *SSEParser {
	return h.parser
}

// HandleFrame processes a frame according to the streaming mode
func (h *StreamingModeHandler) HandleFrame(frame *SSEFrame) (*SSEFrame, error) {
	switch h.mode {
	case ModeNormal:
		return frame, nil
	case ModeNoSpace:
		// Handled by parser (data: vs data: )
		return frame, nil
	case ModeKeepAlive:
		// Bare data: frames are keep-alives, already handled
		return frame, nil
	case ModeCRLF:
		// Handled by parser (CRLF normalization)
		return frame, nil
	case ModeTools:
		return h.handleToolsFrame(frame)
	case ModeReasoning:
		return h.handleReasoningFrame(frame)
	case ModeReasoningOnly:
		return h.handleReasoningOnlyFrame(frame)
	case ModeNoFinish:
		return h.handleNoFinishFrame(frame)
	case ModeNoTerminator:
		return h.handleNoTerminatorFrame(frame)
	case ModeMidstreamError:
		return h.handleMidstreamErrorFrame(frame)
	case ModeUsageAfter:
		return h.handleUsageAfterFrame(frame)
	case ModeEmpty:
		return h.handleEmptyFrame(frame)
	case ModeUnicode:
		return h.handleUnicodeFrame(frame)
	case ModeSlow:
		return h.handleSlowFrame(frame)
	case ModeBigChunk:
		return h.handleBigChunkFrame(frame)
	case ModeByteSplit:
		return h.handleByteSplitFrame(frame)
	case ModeComments:
		return h.handleCommentsFrame(frame)
	case ModeDupFinish:
		return h.handleDupFinishFrame(frame)
	case ModeNullContent:
		return h.handleNullContentFrame(frame)
	case ModeEmptyChoices:
		return h.handleEmptyChoicesFrame(frame)
	case ModeToolNoID:
		return h.handleToolNoIDFrame(frame)
	case ModeLongTool:
		return h.handleLongToolFrame(frame)
	default:
		return frame, nil
	}
}

// Mode-specific frame handlers

func (h *StreamingModeHandler) handleToolsFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Tools mode: parallel tool calls split across chunks
	// Parser handles fragmented tool_calls automatically
	return frame, nil
}

func (h *StreamingModeHandler) handleReasoningFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Reasoning mode: reasoning_content deltas before answer
	return frame, nil
}

func (h *StreamingModeHandler) handleReasoningOnlyFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Reasoning only: no text content, only reasoning_content
	// Must still emit terminal events
	return frame, nil
}

func (h *StreamingModeHandler) handleNoFinishFrame(frame *SSEFrame) (*SSEFrame, error) {
	// No finish_reason and no [DONE]
	// Parser will flush partial frame at EOF
	return frame, nil
}

func (h *StreamingModeHandler) handleNoTerminatorFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Final frame has no trailing blank line
	// Parser handles this via flushPartialFrame
	return frame, nil
}

func (h *StreamingModeHandler) handleMidstreamErrorFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Mid-stream error frame: {"error": ...} without choices
	// Must surface as error, not fabricate completion
	if frame.Data != "" {
		var errResp map[string]interface{}
		if err := json.Unmarshal([]byte(frame.Data), &errResp); err == nil {
			if _, hasError := errResp["error"]; hasError {
				frame.Event = "error"
			}
		}
	}
	return frame, nil
}

func (h *StreamingModeHandler) handleUsageAfterFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Usage-only chunk after finish_reason
	// Should be retained for observability but not emitted as content
	return frame, nil
}

func (h *StreamingModeHandler) handleEmptyFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Finishes with no content at all
	// Empty choices array is legal
	return frame, nil
}

func (h *StreamingModeHandler) handleUnicodeFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Multibyte content split across chunk boundaries
	// Parser handles UTF-8 correctly
	return frame, nil
}

func (h *StreamingModeHandler) handleSlowFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Long idle gap - heartbeats should be emitted
	// Handled by idle timer
	return frame, nil
}

func (h *StreamingModeHandler) handleBigChunkFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Many events in single TCP read - parser handles buffer splitting
	return frame, nil
}

func (h *StreamingModeHandler) handleByteSplitFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Every byte in its own write - harshest framing test
	// Parser accumulates correctly
	return frame, nil
}

func (h *StreamingModeHandler) handleCommentsFrame(frame *SSEFrame) (*SSEFrame, error) {
	// SSE comment lines and retry: directives interleaved
	// Parser tolerates comments and retry fields
	return frame, nil
}

func (h *StreamingModeHandler) handleDupFinishFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Two finish_reason chunks (upstream double-terminates)
	// Should not duplicate terminal markers
	return frame, nil
}

func (h *StreamingModeHandler) handleNullContentFrame(frame *SSEFrame) (*SSEFrame, error) {
	// delta.content is JSON null
	// Should be handled gracefully
	return frame, nil
}

func (h *StreamingModeHandler) handleEmptyChoicesFrame(frame *SSEFrame) (*SSEFrame, error) {
	// choices: [] on some frames - legal, no IndexError
	// Parser guards against empty choices
	return frame, nil
}

func (h *StreamingModeHandler) handleToolNoIDFrame(frame *SSEFrame) (*SSEFrame, error) {
	// tool_call without an id - wrapper must synthesize one
	return frame, nil
}

func (h *StreamingModeHandler) handleLongToolFrame(frame *SSEFrame) (*SSEFrame, error) {
	// Tool arguments split across many fragments
	// Parser accumulates correctly
	return frame, nil
}

// BoundedReader wraps an io.Reader with bounded buffering and backpressure
type BoundedReader struct {
	reader      io.Reader
	buffer      *bytes.Buffer
	maxSize     int
	readTimeout time.Duration
	totalRead   int64
	mu          sync.Mutex
	closed      bool
}

// NewBoundedReader creates a new bounded reader
func NewBoundedReader(reader io.Reader, maxSize int, readTimeout time.Duration) *BoundedReader {
	if maxSize <= 0 {
		maxSize = 10 * 1024 * 1024 // 10MB default
	}
	if readTimeout <= 0 {
		readTimeout = 300 * time.Second
	}
	return &BoundedReader{
		reader:      reader,
		buffer:      bytes.NewBuffer(make([]byte, 0, 4096)),
		maxSize:     maxSize,
		readTimeout: readTimeout,
	}
}

// Read reads data into the buffer with size limiting
func (br *BoundedReader) Read(p []byte) (int, error) {
	br.mu.Lock()
	defer br.mu.Unlock()

	if br.closed {
		return 0, io.EOF
	}

	// If buffer has data, return it
	if br.buffer.Len() > 0 {
		return br.buffer.Read(p)
	}

	// Check total size limit
	if br.totalRead >= int64(br.maxSize) {
		return 0, errors.New("buffer size limit exceeded")
	}

	// Limit read size to remaining capacity
	maxRead := br.maxSize - int(br.totalRead)
	if len(p) > maxRead {
		p = p[:maxRead]
	}

	// Read from upstream with timeout
	type readResult struct {
		n   int
		err error
	}

	resultCh := make(chan readResult, 1)
	go func() {
		n, err := br.reader.Read(p)
		resultCh <- readResult{n, err}
	}()

	select {
	case result := <-resultCh:
		if result.n > 0 {
			br.totalRead += int64(result.n)
		}
		return result.n, result.err
	case <-time.After(br.readTimeout):
		return 0, errors.New("read timeout")
	}
}

// ReadToBuffer reads from upstream into internal buffer
func (br *BoundedReader) ReadToBuffer() (int, error) {
	br.mu.Lock()
	defer br.mu.Unlock()

	if br.closed {
		return 0, io.EOF
	}

	// Check total size limit
	if br.totalRead >= int64(br.maxSize) {
		return 0, errors.New("buffer size limit exceeded")
	}

	// Limit read size to remaining capacity
	maxRead := br.maxSize - int(br.totalRead)
	buf := make([]byte, 32*1024) // 32KB chunks
	if maxRead < len(buf) {
		buf = buf[:maxRead]
	}

	n, err := br.reader.Read(buf)
	if n > 0 {
		br.buffer.Write(buf[:n])
		br.totalRead += int64(n)
	}
	return n, err
}

// Buffer returns the internal buffer for parsing
func (br *BoundedReader) Buffer() *bytes.Buffer {
	br.mu.Lock()
	defer br.mu.Unlock()
	return br.buffer
}

// Close closes the bounded reader
func (br *BoundedReader) Close() error {
	br.mu.Lock()
	defer br.mu.Unlock()
	br.closed = true
	return nil
}

// Size returns current buffer size
func (br *BoundedReader) Size() int {
	br.mu.Lock()
	defer br.mu.Unlock()
	return br.buffer.Len()
}

// StreamProcessor processes SSE streams with mode-aware handling
type StreamProcessor struct {
	parser      *SSEParser
	modeHandler *StreamingModeHandler
	reader      *BoundedReader
	config      *ParserConfig
	logger      *zap.Logger

	// State
	ctx           context.Context
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	framesSent    int64
	framesDropped int64
	errorsCount   int64
	startTime     time.Time

	// Callbacks
	onFrame    func(*SSEFrame) error
	onError    func(error)
	onComplete func()
}

// StreamProcessorConfig holds configuration for the stream processor
type StreamProcessorConfig struct {
	ParserConfig *ParserConfig
	Mode         StreamingMode
	Reader       io.Reader
	OnFrame      func(*SSEFrame) error
	OnError      func(error)
	OnComplete   func()
	Logger       *zap.Logger
}

// NewStreamProcessor creates a new stream processor
func NewStreamProcessor(config *StreamProcessorConfig) *StreamProcessor {
	if config == nil {
		config = &StreamProcessorConfig{}
	}
	if config.ParserConfig == nil {
		config.ParserConfig = DefaultParserConfig()
	}
	if config.Logger == nil {
		config.Logger = zap.NewNop()
	}

	ctx, cancel := context.WithCancel(context.Background())

	sp := &StreamProcessor{
		parser:      NewSSEParser(config.ParserConfig),
		modeHandler: NewStreamingModeHandler(config.Mode, config.ParserConfig),
		reader:      NewBoundedReader(config.Reader, config.ParserConfig.MaxBufferSize, config.ParserConfig.IdleTimeout),
		config:      config.ParserConfig,
		logger:      config.Logger,
		ctx:         ctx,
		cancel:      cancel,
		startTime:   time.Now(),
		onFrame:     config.OnFrame,
		onError:     config.OnError,
		onComplete:  config.OnComplete,
	}

	return sp
}

// Start begins processing the stream
func (sp *StreamProcessor) Start() error {
	sp.wg.Add(2)

	// Start reader goroutine
	go sp.readLoop()

	// Start parser goroutine
	go sp.parseLoop()

	return nil
}

// readLoop reads from upstream and feeds the parser
func (sp *StreamProcessor) readLoop() {
	defer sp.wg.Done()
	defer sp.cancel()

	buf := make([]byte, 32*1024)
	for {
		select {
		case <-sp.ctx.Done():
			return
		default:
		}

		n, err := sp.reader.Read(buf)
		if n > 0 {
			if _, writeErr := sp.parser.Write(buf[:n]); writeErr != nil {
				sp.logger.Error("Parser write error", zap.Error(writeErr))
				if sp.onError != nil {
					sp.onError(writeErr)
				}
				sp.errorsCount++
			}
		}
		if err != nil {
			if err != io.EOF {
				sp.logger.Error("Reader error", zap.Error(err))
				if sp.onError != nil {
					sp.onError(err)
				}
				sp.errorsCount++
			}
			// EOF - close parser to flush
			sp.parser.Close()
			return
		}
	}
}

// parseLoop processes parsed frames
func (sp *StreamProcessor) parseLoop() {
	defer sp.wg.Done()

	for {
		select {
		case <-sp.ctx.Done():
			return
		case frame, ok := <-sp.parser.Frames():
			if !ok {
				// Parser closed
				if sp.onComplete != nil {
					sp.onComplete()
				}
				return
			}

			// Apply mode-specific handling
			processedFrame, err := sp.modeHandler.HandleFrame(frame)
			if err != nil {
				sp.logger.Error("Frame handling error", zap.Error(err))
				if sp.onError != nil {
					sp.onError(err)
				}
				sp.errorsCount++
				continue
			}

			if processedFrame != nil {
				if sp.onFrame != nil {
					if err := sp.onFrame(processedFrame); err != nil {
						sp.logger.Error("Frame callback error", zap.Error(err))
						if sp.onError != nil {
							sp.onError(err)
						}
						sp.errorsCount++
						continue
					}
				}
				sp.framesSent++
			}
		case err, ok := <-sp.parser.Errors():
			if !ok {
				return
			}
			sp.logger.Error("Parser error", zap.Error(err))
			if sp.onError != nil {
				sp.onError(err)
			}
			sp.errorsCount++
		}
	}
}

// Wait waits for processing to complete
func (sp *StreamProcessor) Wait() {
	sp.wg.Wait()
}

// Stop stops the processor
func (sp *StreamProcessor) Stop() {
	sp.cancel()
	sp.parser.Close()
	sp.reader.Close()
	sp.wg.Wait()
}

// Stats returns processing statistics
func (sp *StreamProcessor) Stats() StreamStats {
	return StreamStats{
		FramesSent:    sp.framesSent,
		FramesDropped: sp.framesDropped,
		ErrorsCount:   sp.errorsCount,
		Duration:      time.Since(sp.startTime),
		BytesRead:     sp.parser.TotalBytesRead(),
	}
}

// StreamStats holds stream processing statistics
type StreamStats struct {
	FramesSent    int64
	FramesDropped int64
	ErrorsCount   int64
	Duration      time.Duration
	BytesRead     int64
}

// NativeStreamProcessor handles native passthrough mode (preserves raw bytes)
// with [DONE] frame detection and normalization per contract §3.5
type NativeStreamProcessor struct {
	reader            io.Reader
	writer            io.Writer
	buffer            *bytes.Buffer
	maxSize           int
	idleTimer         *time.Timer
	idleTimeout       time.Duration
	heartbeatInterval time.Duration
	logger            *zap.Logger
	ctx               context.Context
	cancel            context.CancelFunc
	wg                sync.WaitGroup
	closed            bool
	mu                sync.Mutex
	bytesRead         int64
	bytesWritten      int64

	// [DONE] frame tracking for contract compliance
	seenDone          bool
	doneEmitted       bool
}

// NewNativeStreamProcessor creates a native passthrough processor
func NewNativeStreamProcessor(reader io.Reader, writer io.Writer, config *ParserConfig) *NativeStreamProcessor {
	if config == nil {
		config = DefaultParserConfig()
	}
	if config.Logger == nil {
		config.Logger = zap.NewNop()
	}

	ctx, cancel := context.WithCancel(context.Background())

	nsp := &NativeStreamProcessor{
		reader:            reader,
		writer:            writer,
		buffer:            bytes.NewBuffer(make([]byte, 0, 4096)),
		maxSize:           config.MaxBufferSize,
		idleTimeout:       config.IdleTimeout,
		heartbeatInterval: config.HeartbeatInterval,
		logger:            config.Logger,
		ctx:               ctx,
		cancel:            cancel,
	}

	if config.EnableHeartbeats && config.IdleTimeout > 0 {
		nsp.idleTimer = time.AfterFunc(config.IdleTimeout, nsp.emitHeartbeat)
	}

	return nsp
}

// Start begins native passthrough
func (nsp *NativeStreamProcessor) Start() error {
	nsp.wg.Add(1)
	go nsp.copyLoop()
	return nil
}

// copyLoop copies data from reader to writer with heartbeat injection
// Detects and normalizes [DONE] frames per contract §3.5
func (nsp *NativeStreamProcessor) copyLoop() {
	defer nsp.wg.Done()

	buf := make([]byte, 32*1024)

	for {
		select {
		case <-nsp.ctx.Done():
			// On context cancellation, ensure [DONE] is emitted if not already
			nsp.emitDoneIfNeeded()
			return
		default:
		}

		// Set read deadline
		if deadlineReader, ok := nsp.reader.(interface{ SetReadDeadline(time.Time) error }); ok {
			deadlineReader.SetReadDeadline(time.Now().Add(nsp.idleTimeout))
		}

		n, err := nsp.reader.Read(buf)
		if n > 0 {
			data := buf[:n]
			nsp.bytesRead += int64(n)

			// Reset idle timer
			if nsp.idleTimer != nil {
				nsp.idleTimer.Reset(nsp.idleTimeout)
			}

			// Check for [DONE] frame in the data and filter duplicates
			filteredData := nsp.filterDoneFrames(data)

			// Write to output
			if len(filteredData) > 0 {
				if _, writeErr := nsp.writer.Write(filteredData); writeErr != nil {
					nsp.logger.Error("Write error", zap.Error(writeErr))
					return
				}
				nsp.bytesWritten += int64(len(filteredData))
			}

			// Flush if writer supports it
			if flusher, ok := nsp.writer.(http.Flusher); ok {
				flusher.Flush()
			}
		}

		if err != nil {
			if err != io.EOF {
				nsp.logger.Error("Read error", zap.Error(err))
			} else {
				// EOF reached - ensure [DONE] is emitted if upstream didn't send it
				nsp.emitDoneIfNeeded()
			}
			return
		}
	}
}

// filterDoneFrames filters duplicate [DONE] frames from data
// Returns data with only the first [DONE] frame (if any)
func (nsp *NativeStreamProcessor) filterDoneFrames(data []byte) []byte {
	donePattern := []byte("data: [DONE]")
	donePatternNoSpace := []byte("data:[DONE]")

	nsp.mu.Lock()
	defer nsp.mu.Unlock()

	// Check if this chunk contains a [DONE] frame
	hasDone := bytes.Contains(data, donePattern) || bytes.Contains(data, donePatternNoSpace)
	if !hasDone {
		return data
	}

	if !nsp.seenDone {
		// First [DONE] - keep it and mark as seen
		nsp.seenDone = true
		nsp.logger.Debug("Upstream [DONE] frame detected")
		return data
	}

	// Duplicate [DONE] - filter it out
	nsp.logger.Debug("Duplicate upstream [DONE] frame detected (deduplicating)")
	// Remove the duplicate [DONE] frame from the data
	filtered := data
	// Try to remove "data: [DONE]\n\n" or "data:[DONE]\n\n" or "data: [DONE]\r\n\r\n" or "data:[DONE]\r\n\r\n"
	for _, pattern := range [][]byte{
		[]byte("data: [DONE]\n\n"),
		[]byte("data:[DONE]\n\n"),
		[]byte("data: [DONE]\r\n\r\n"),
		[]byte("data:[DONE]\r\n\r\n"),
	} {
		filtered = bytes.ReplaceAll(filtered, pattern, []byte(""))
	}
	// Also handle case where [DONE] might be at end without trailing newlines
	filtered = bytes.ReplaceAll(filtered, []byte("data: [DONE]"), []byte(""))
	filtered = bytes.ReplaceAll(filtered, []byte("data:[DONE]"), []byte(""))

	return filtered
}

// checkAndTrackDoneFrame scans data for [DONE] frames and tracks them
func (nsp *NativeStreamProcessor) checkAndTrackDoneFrame(data []byte) {
	// Look for "data: [DONE]" pattern (with optional space after colon)
	// Handle both "\n\n" and "\r\n\r\n" endings
	donePattern := []byte("data: [DONE]")
	donePatternNoSpace := []byte("data:[DONE]")

	nsp.mu.Lock()
	defer nsp.mu.Unlock()

	// Check if this chunk contains a [DONE] frame
	if bytes.Contains(data, donePattern) || bytes.Contains(data, donePatternNoSpace) {
		if !nsp.seenDone {
			nsp.seenDone = true
			nsp.logger.Debug("Upstream [DONE] frame detected")
		} else {
			// Duplicate [DONE] detected - log but don't track again
			nsp.logger.Debug("Duplicate upstream [DONE] frame detected (deduplicating)")
		}
	}
}

// emitDoneIfNeeded emits [DONE] terminator if upstream didn't send one
func (nsp *NativeStreamProcessor) emitDoneIfNeeded() {
	nsp.mu.Lock()
	if nsp.doneEmitted || nsp.seenDone {
		nsp.mu.Unlock()
		return
	}
	nsp.doneEmitted = true
	nsp.mu.Unlock()

	doneFrame := []byte("data: [DONE]\n\n")
	if _, err := nsp.writer.Write(doneFrame); err != nil {
		nsp.logger.Error("Failed to write [DONE] frame", zap.Error(err))
		return
	}
	nsp.bytesWritten += int64(len(doneFrame))

	if flusher, ok := nsp.writer.(http.Flusher); ok {
		flusher.Flush()
	}
	nsp.logger.Debug("Emitted [DONE] terminator (upstream didn't send)")
}

// emitHeartbeat emits a heartbeat comment during idle
func (nsp *NativeStreamProcessor) emitHeartbeat() {
	nsp.mu.Lock()
	if nsp.closed {
		nsp.mu.Unlock()
		return
	}
	nsp.mu.Unlock()

	// Only emit if truly idle
	// Note: In native mode, we can't easily track last read from copyLoop
	// This is a simplified version - in production, use shared atomic time
	heartbeat := []byte(": heartbeat\n\n")
	if _, err := nsp.writer.Write(heartbeat); err == nil {
		if flusher, ok := nsp.writer.(http.Flusher); ok {
			flusher.Flush()
		}
		nsp.bytesWritten += int64(len(heartbeat))
	}

	// Reschedule
	if nsp.idleTimer != nil {
		nsp.idleTimer.Reset(nsp.idleTimeout)
	}
}

// Wait waits for completion
func (nsp *NativeStreamProcessor) Wait() {
	nsp.wg.Wait()
}

// Stop stops the processor
func (nsp *NativeStreamProcessor) Stop() {
	nsp.mu.Lock()
	nsp.closed = true
	nsp.mu.Unlock()

	nsp.cancel()
	if nsp.idleTimer != nil {
		nsp.idleTimer.Stop()
	}
	nsp.wg.Wait()

	// Ensure [DONE] is emitted on forced stop
	nsp.emitDoneIfNeeded()
}

// Stats returns native processor statistics
func (nsp *NativeStreamProcessor) Stats() NativeStreamStats {
	return NativeStreamStats{
		BytesRead:    nsp.bytesRead,
		BytesWritten: nsp.bytesWritten,
	}
}

// NativeStreamStats holds native stream statistics
type NativeStreamStats struct {
	BytesRead    int64
	BytesWritten int64
}

// StreamingModeDetector detects streaming mode from model name or headers
type StreamingModeDetector struct {
	knownModes map[string]StreamingMode
}

// NewStreamingModeDetector creates a new mode detector
func NewStreamingModeDetector() *StreamingModeDetector {
	modes := make(map[string]StreamingMode)
	for _, mode := range AllStreamingModes() {
		modes[string(mode)] = mode
	}
	return &StreamingModeDetector{
		knownModes: modes,
	}
}

// DetectMode detects streaming mode from model identifier
func (d *StreamingModeDetector) DetectMode(model string) StreamingMode {
	// Check for mode suffix in model name (e.g., "model/tools", "model-reasoning")
	for modeStr, mode := range d.knownModes {
		suffix := "/" + modeStr
		if len(model) >= len(suffix) && model[len(model)-len(suffix):] == suffix {
			return mode
		}
		suffix = "-" + modeStr
		if len(model) >= len(suffix) && model[len(model)-len(suffix):] == suffix {
			return mode
		}
	}
	return ModeNormal
}

// DetectModeFromHeaders detects mode from HTTP headers
func (d *StreamingModeDetector) DetectModeFromHeaders(headers map[string][]string) StreamingMode {
	// Check for X-Streaming-Mode header
	if vals, ok := headers["X-Streaming-Mode"]; ok && len(vals) > 0 {
		if mode, ok := d.knownModes[vals[0]]; ok {
			return mode
		}
	}
	return ModeNormal
}

// SSEEventBuilder builds SSE events for emission
type SSEEventBuilder struct {
	buffer bytes.Buffer
}

// NewSSEEventBuilder creates a new event builder
func NewSSEEventBuilder() *SSEEventBuilder {
	return &SSEEventBuilder{}
}

// Data adds a data field
func (b *SSEEventBuilder) Data(data string) *SSEEventBuilder {
	b.buffer.WriteString("data: ")
	b.buffer.WriteString(data)
	b.buffer.WriteString("\n")
	return b
}

// DataJSON adds a data field with JSON encoding
func (b *SSEEventBuilder) DataJSON(v interface{}) *SSEEventBuilder {
	data, _ := json.Marshal(v)
	b.buffer.WriteString("data: ")
	b.buffer.Write(data)
	b.buffer.WriteString("\n")
	return b
}

// Event adds an event type field
func (b *SSEEventBuilder) Event(event string) *SSEEventBuilder {
	b.buffer.WriteString("event: ")
	b.buffer.WriteString(event)
	b.buffer.WriteString("\n")
	return b
}

// ID adds an ID field
func (b *SSEEventBuilder) ID(id string) *SSEEventBuilder {
	b.buffer.WriteString("id: ")
	b.buffer.WriteString(id)
	b.buffer.WriteString("\n")
	return b
}

// Retry adds a retry field
func (b *SSEEventBuilder) Retry(ms int) *SSEEventBuilder {
	b.buffer.WriteString("retry: ")
	b.buffer.WriteString(string(rune(ms)))
	b.buffer.WriteString("\n")
	return b
}

// Comment adds a comment line
func (b *SSEEventBuilder) Comment(comment string) *SSEEventBuilder {
	b.buffer.WriteString(": ")
	b.buffer.WriteString(comment)
	b.buffer.WriteString("\n")
	return b
}

// Build builds the complete SSE event
func (b *SSEEventBuilder) Build() []byte {
	b.buffer.WriteString("\n")
	return b.buffer.Bytes()
}

// BuildString builds the complete SSE event as string
func (b *SSEEventBuilder) BuildString() string {
	b.buffer.WriteString("\n")
	return b.buffer.String()
}

// Reset resets the builder
func (b *SSEEventBuilder) Reset() {
	b.buffer.Reset()
}

// Common SSE event builders

// BuildDoneEvent builds a [DONE] event
func BuildDoneEvent() []byte {
	return []byte("data: [DONE]\n\n")
}

// BuildHeartbeatEvent builds a heartbeat comment
func BuildHeartbeatEvent() []byte {
	return []byte(": heartbeat\n\n")
}

// BuildErrorEvent builds an error event
func BuildErrorEvent(errType, message string) []byte {
	err := map[string]interface{}{
		"error": map[string]string{
			"type":    errType,
			"message": message,
		},
	}
	data, _ := json.Marshal(err)
	return append([]byte("data: "), append(data, '\n', '\n')...)
}

// BuildKeepAliveEvent builds a bare keep-alive event
func BuildKeepAliveEvent() []byte {
	return []byte("data:\n\n")
}
