// Parity: common/sse.py:155-164; nous/src/main.py:1796-1838,1855-1866; openrouter/src/main.py:1883-1900,3155-3190; nvidia-python/src/anthropic_compat.py:1039-1071; nvidia-python/src/responses_compat.py:641-668 | STREAMING-012, STREAMING-013, CONTRACT-018

// Package sse is the push-style SSE frame scanner shared by every translator (design decision D4). It has no
// goroutine, no channel and no frame-count cap: Feed returns every frame completed by the bytes given so far,
// Flush returns the unterminated tail, and the concatenation of all Frame.Raw values equals the input byte-for-byte
// for any chunking of any input (native passthrough therefore never needs the scanner to keep CRLF or comments).
//
// Line grammar follows the Python translators rather than the WHATWG text where they differ:
//   - lines end with LF, CRLF or a lone CR (mixed endings allowed); a blank line ends the frame;
//   - each line is stripped of surrounding whitespace first, then "data:" is recognised with or without a
//     following space, and the payload is stripped (Python line.strip() / line[5:].strip());
//   - a "data:" line with an empty payload is a keep-alive and contributes nothing;
//   - lines starting with ':' are comments; "event:", "id:" and "retry:" are exposed but a translator may ignore them;
//   - an unterminated trailing frame is returned by Flush so it goes through the same frame parser (HasTerminator=false).
package sse

import (
	"bytes"
	"errors"
)

// DefaultMaxFrame is the frame-size ceiling of a zero-value Scanner (bytes of Raw, terminator included).
const DefaultMaxFrame = 16 << 20

// ErrFrameTooLarge is returned by Feed when a single frame exceeds the ceiling. The scanner is then failed: every
// later Feed returns the same error and Flush returns nothing; data is never dropped silently.
var ErrFrameTooLarge = errors.New("sse: frame exceeds size ceiling")

// Frame is one SSE event block (everything up to and including the blank line that ends it).
type Frame struct {
	// Raw is the exact input bytes of the frame, terminator included. It is owned by the caller.
	Raw []byte
	// Event, ID, Retry are the last "event:", "id:", "retry:" values (stripped); empty when absent.
	Event, ID, Retry string
	// Data is the non-empty "data:" payloads joined with "\n" (a single payload is the common case). It aliases Raw
	// (or is a fresh slice for multi-line data) and is nil for keep-alives, comments and empty frames.
	Data []byte
	// Comment is true when the frame has comment lines and no data/event/id/retry field.
	Comment bool
	// Done is true when a payload is the literal [DONE] or the quoted "[DONE]" (the quoted form is only
	// honoured by some Python translators; check Payloads when the distinction matters).
	Done bool
	// HasTerminator is false only for the unterminated tail returned by Flush.
	HasTerminator bool
}

// Payloads returns every non-empty stripped "data:" payload of the frame, one per line, which is how the Python
// translators iterate a frame. The slices alias Raw.
func (f Frame) Payloads() [][]byte {
	var out [][]byte
	eachLine(f.Raw, func(line []byte) {
		if p, ok := dataPayload(line); ok && len(p) > 0 {
			out = append(out, p)
		}
	})
	return out
}

// IsEmpty reports a frame made only of blank lines (stray extra terminators between events).
func (f Frame) IsEmpty() bool {
	return !f.Comment && f.Data == nil && f.Event == "" && f.ID == "" && f.Retry == "" && !f.Done
}

// Scanner splits a byte stream into frames. The zero value is ready to use; it is not safe for concurrent use.
type Scanner struct {
	// MaxFrame overrides DefaultMaxFrame when > 0 (set before the first Feed).
	MaxFrame int

	buf  []byte // carry: bytes of the in-progress frame
	scan int    // bytes of buf already searched for a line terminator
	ls   int    // offset in buf where the current (unterminated) line starts
	err  error
}

// NewScanner returns a scanner with the given frame ceiling (0 selects DefaultMaxFrame).
func NewScanner(maxFrame int) *Scanner { return &Scanner{MaxFrame: maxFrame} }

// Err returns the sticky error set by an oversize frame.
func (s *Scanner) Err() error { return s.err }

func (s *Scanner) limit() int {
	if s.MaxFrame > 0 {
		return s.MaxFrame
	}
	return DefaultMaxFrame
}

// Feed consumes b and returns all frames it completes. A CR at the very end of the input is held back until the
// next byte (or Flush) because it may be the first half of CRLF; this keeps the result independent of chunking.
func (s *Scanner) Feed(b []byte) ([]Frame, error) {
	if s.err != nil {
		return nil, s.err
	}
	direct := len(s.buf) == 0
	data := b
	if direct {
		s.scan, s.ls = 0, 0
	} else {
		s.buf = append(s.buf, b...)
		data = s.buf
	}
	frames, st, err := s.split(data, false)
	rest := data[st.consumed:]
	if direct {
		s.buf = append(s.buf[:0], rest...)
	} else {
		n := copy(s.buf, rest)
		s.buf = s.buf[:n]
	}
	s.scan, s.ls = st.scan-st.consumed, st.ls-st.consumed
	if err == nil && len(s.buf) > s.limit() {
		err = ErrFrameTooLarge
	}
	if err != nil {
		s.err = err
		s.buf = nil
	}
	return frames, err
}

// Flush ends the stream: it completes a held-back CR and returns the unterminated tail (if any) as a final frame
// with HasTerminator=false. The scanner is reset and may be reused.
func (s *Scanner) Flush() []Frame {
	if s.err != nil {
		return nil
	}
	data := s.buf
	frames, st, _ := s.split(data, true)
	if st.consumed < len(data) {
		frames = append(frames, parseFrame(append([]byte(nil), data[st.consumed:]...), false))
	}
	s.buf, s.scan, s.ls = nil, 0, 0
	return frames
}

type splitState struct {
	consumed int // bytes handed out as complete frames
	scan     int // bytes searched for terminators
	ls       int // start of the current line
}

// split extracts complete frames from data, resuming at the scanner's saved scan/line offsets. final means no more
// input will follow (a trailing CR is then a complete terminator).
func (s *Scanner) split(data []byte, final bool) (frames []Frame, st splitState, err error) {
	ceil := s.limit()
	i, ls := s.scan, s.ls
	for {
		t := -1
		for j := i; j < len(data); j++ {
			if c := data[j]; c == '\n' || c == '\r' {
				t = j
				break
			}
		}
		if t < 0 {
			st.scan, st.ls = len(data), ls
			return
		}
		tl := 1
		if data[t] == '\r' {
			if t+1 >= len(data) {
				if !final { // possible CRLF: wait for the next byte
					st.scan, st.ls = t, ls
					return
				}
			} else if data[t+1] == '\n' {
				tl = 2
			}
		}
		end := t + tl
		if t == ls { // blank line: the frame ends here
			if end-st.consumed > ceil {
				st.scan, st.ls, err = end, end, ErrFrameTooLarge
				return
			}
			frames = append(frames, parseFrame(append([]byte(nil), data[st.consumed:end]...), true))
			st.consumed, ls, i = end, end, end
			continue
		}
		if end-st.consumed > ceil {
			st.scan, st.ls, err = end, end, ErrFrameTooLarge
			return
		}
		ls, i = end, end
	}
}

// eachLine calls fn for every line of raw (terminators removed), including a final unterminated one.
func eachLine(raw []byte, fn func(line []byte)) {
	start := 0
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c != '\n' && c != '\r' {
			continue
		}
		fn(raw[start:i])
		if c == '\r' && i+1 < len(raw) && raw[i+1] == '\n' {
			i++
		}
		start = i + 1
	}
	if start < len(raw) {
		fn(raw[start:])
	}
}

func isPySpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// strip is Python's str.strip() on a UTF-8 line.
func strip(b []byte) []byte { return bytes.TrimFunc(b, isPySpace) }

// dataPayload returns the stripped payload when line (after stripping) starts with "data:".
func dataPayload(line []byte) ([]byte, bool) {
	l := strip(line)
	if len(l) >= 5 && string(l[:5]) == "data:" {
		return strip(l[5:]), true
	}
	return nil, false
}

func parseFrame(raw []byte, terminated bool) Frame {
	f := Frame{Raw: raw, HasTerminator: terminated}
	var payloads [][]byte
	comments, fields := 0, 0
	eachLine(raw, func(line []byte) {
		l := strip(line)
		if len(l) == 0 {
			return
		}
		if l[0] == ':' {
			comments++
			return
		}
		colon := bytes.IndexByte(l, ':')
		if colon < 0 {
			return
		}
		name, val := l[:colon], strip(l[colon+1:])
		switch string(name) {
		case "data":
			fields++
			if len(val) > 0 {
				payloads = append(payloads, val)
			}
		case "event":
			fields++
			f.Event = string(val)
		case "id":
			fields++
			f.ID = string(val)
		case "retry":
			fields++
			f.Retry = string(val)
		}
	})
	f.Comment = comments > 0 && fields == 0
	switch len(payloads) {
	case 0:
	case 1:
		f.Data = payloads[0]
	default:
		f.Data = bytes.Join(payloads, []byte{'\n'})
	}
	for _, p := range payloads {
		if string(p) == "[DONE]" || string(p) == `"[DONE]"` {
			f.Done = true
		}
	}
	return f
}
