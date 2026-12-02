// Parity: common/compat.py:300-338,341-358 (translate_anthropic_stream_to_openai_chat feeding translate_openai_chat_sse_to_responses) | STREAMING-019, CONTRACT-039
package responses

import "github.com/smahud/wrappers-go/internal/sse"

// Compose chains two translators the way layer-2 /v1/responses chains its generators: everything first emits is
// re-framed and fed to second (Anthropic Messages SSE -> Chat SSE -> Responses SSE). Only second's output reaches the
// client. On EOF both are closed in order; on Fail first reports the failure into the chain and second then fails
// with the same cause (a response.failed the client can see, never a fabricated completion).
func Compose(first, second sse.Translator) sse.Translator {
	return &composed{first: first, second: second}
}

type composed struct {
	first, second sse.Translator
	sc            sse.Scanner
	stopped       bool
	err           error
}

// pipe feeds the bytes first emitted to second.
func (c *composed) pipe(emit func([]byte)) func([]byte) {
	return func(b []byte) {
		if c.stopped {
			return
		}
		frames, err := c.sc.Feed(b)
		if err != nil && c.err == nil {
			c.err = err
		}
		c.feed(frames, emit)
	}
}

func (c *composed) feed(frames []sse.Frame, emit func([]byte)) {
	for _, f := range frames {
		stop, err := c.second.Frame(f, emit)
		if err != nil && c.err == nil {
			c.err = err
		}
		if stop || err != nil {
			c.stopped = true
			return
		}
	}
}

func (c *composed) Frame(f sse.Frame, emit func([]byte)) (bool, error) {
	if c.stopped {
		return true, c.err
	}
	stop, err := c.first.Frame(f, c.pipe(emit))
	if err != nil {
		return false, err
	}
	if c.err != nil {
		return false, c.err
	}
	return stop || c.stopped, nil
}

func (c *composed) flush(emit func([]byte)) {
	if !c.stopped {
		c.feed(c.sc.Flush(), emit)
	}
}

func (c *composed) EOF(emit func([]byte)) {
	c.first.EOF(c.pipe(emit))
	c.flush(emit)
	c.second.EOF(emit)
}

func (c *composed) Fail(cause error, emit func([]byte)) {
	c.first.Fail(cause, c.pipe(emit))
	c.flush(emit)
	c.second.Fail(cause, emit)
}
