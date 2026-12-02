// Parity: common/translations/think_tags.py:28-290; nvidia-python/src/anthropic_compat.py:98-136 | TRANSLATIONS-027, TRANSLATIONS-028, TRANSLATIONS-029, STREAMING-054, CONTRACT-053
package messages

import (
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// SignatureValue is base64("wrapper-thinking-v1"): the opaque constant every Anthropic thinking block produced by the
// wrapper carries (TRANSLATIONS-029, STREAMING-054).
const SignatureValue = "d3JhcHBlci10aGlua2luZy12MQ=="

// ThinkingSignature is thinking_signature(): the signature carried by every thinking block (TRANSLATIONS-029).
func ThinkingSignature() string { return SignatureValue }

// SignatureDeltaEvent is signature_delta_event(index): the content_block_delta payload a translator emits immediately
// before the content_block_stop of every thinking block, including blocks closed by a tool opening, finish, error or
// forced close (TRANSLATIONS-029, STREAMING-054). Key order is type, index, delta{type, signature}.
func SignatureDeltaEvent(index int) *jsonedit.Obj {
	d := jsonedit.NewObj()
	_ = d.Set("type", "signature_delta")
	_ = d.Set("signature", SignatureValue)
	o := jsonedit.NewObj()
	_ = o.Set("type", "content_block_delta")
	_ = o.Set("index", index)
	_ = o.Set("delta", d)
	return o
}

// Think-tag vocabulary (think_tags.py:THINK_OPENERS/THINK_CLOSERS/_PAIRS).
var (
	thinkOpeners = [2]string{"<think>", "<thinking>"}
	thinkClosers = [2]string{"</think>", "</thinking>"}
	thinkPairs   = [2][2]string{{"<think>", "</think>"}, {"<thinking>", "</thinking>"}}
)

const maxTag = len("</thinking>")

// StripTrailingThinkTags removes stray trailing closer tags plus trailing whitespace (strip_trailing_think_tags).
// Mid-text tags are preserved. TRANSLATIONS-027.
func StripTrailingThinkTags(text string) string {
	if text == "" {
		return ""
	}
	out := pyRStrip(text)
	for {
		trimmed := false
		for _, closer := range thinkClosers {
			if strings.HasSuffix(out, closer) {
				out = pyRStrip(out[:len(out)-len(closer)])
				trimmed = true
				break
			}
		}
		if !trimmed {
			return out
		}
	}
}

// ExtractInlineThinking is extract_inline_thinking for string content: start-anchored only (the content, left-stripped,
// must begin with an opener), the span up to the matching closer becomes thinking (stripped), the rest is the visible
// text with trailing stray closers removed; an unclosed opener makes everything thinking. TRANSLATIONS-027.
func ExtractInlineThinking(content string) (thinking, visible string) {
	if content == "" {
		return "", ""
	}
	text := content
	stripped := pyLStrip(text)
	for _, p := range thinkPairs {
		opener, closer := p[0], p[1]
		if strings.HasPrefix(stripped, opener) {
			rest := stripped[len(opener):]
			if end := strings.Index(rest, closer); end != -1 {
				thinking = pyStrip(rest[:end])
				text = rest[end+len(closer):]
			} else {
				thinking = pyStrip(rest)
				text = ""
			}
			break
		}
	}
	return thinking, StripTrailingThinkTags(text)
}

// ExtractInternalReasoning is NVIDIA extract_internal_reasoning for the shared message shape: reasoning comes from
// reasoning_content|reasoning first, else from a content that (after strip) starts with <think>/<thinking> and contains
// the matching closer (reasoning = between the tags, stripped; content = after the tag, stripped); trailing stray
// closers are then stripped. List content contributes its text parts joined with no separator. TRANSLATIONS-027.
func ExtractInternalReasoning(msg *jsonedit.Obj) (reasoning, content string) {
	if msg == nil {
		return "", ""
	}
	rawContent := ""
	if r, ok := msg.Get("content"); ok {
		switch kindOf(raw(r)) {
		case kStr:
			rawContent, _ = decodeStr(raw(r))
		case kArr:
			els, _ := arrElems(raw(r))
			var b strings.Builder
			for _, e := range els {
				if p, ok := parseObj(e); ok && getStrIs(p, "type", "text") {
					if t, ok := p.Get("text"); ok {
						if s, isStr := decodeStr(raw(t)); isStr {
							b.WriteString(s)
						}
					}
				}
			}
			if b.Len() > 0 {
				rawContent = b.String()
			} else {
				rawContent = pyStr(raw(r)) // list kept as-is in Python; str() is what callers see
			}
		case kNull:
			rawContent = ""
		default:
			rawContent = pyStr(raw(r))
		}
	}
	if rc, ok := getTruthy(msg, "reasoning_content"); ok {
		if s, isStr := decodeStr(rc); isStr {
			reasoning = s
		}
	} else if rc, ok := getTruthy(msg, "reasoning"); ok {
		if s, isStr := decodeStr(rc); isStr {
			reasoning = s
		}
	}
	content = rawContent
	if reasoning == "" {
		trimmed := pyStrip(content)
		start, end, tagLen := -1, -1, 0
		if strings.HasPrefix(trimmed, "<think>") {
			start = 7
			end = strings.Index(trimmed, "</think>")
		} else if strings.HasPrefix(trimmed, "<thinking>") {
			start = 10
			end = strings.Index(trimmed, "</thinking>")
		}
		if end != -1 && start != -1 {
			reasoning = pyStrip(trimmed[start:end])
			tagLen = 8
			if strings.HasPrefix(trimmed, "<thinking>") {
				tagLen = 11
			}
			content = pyStrip(trimmed[end+tagLen:])
		}
	}
	return reasoning, StripTrailingThinkTags(content)
}

// ContainsThinkTags is contains_think_tags.
func ContainsThinkTags(text string) bool {
	return strings.Contains(text, "<think>") || strings.Contains(text, "<thinking>") ||
		strings.Contains(text, "</think>") || strings.Contains(text, "</thinking>")
}

// PieceKind says whether a filter piece is reasoning or visible text.
type PieceKind string

const (
	// Thinking pieces become thinking_delta / reasoning events.
	Thinking PieceKind = "thinking"
	// Text pieces become text deltas.
	Text PieceKind = "text"
)

// Piece is one (kind, text) pair returned by ThinkTagStreamFilter. A Text piece may be empty (the filter reports the
// text before a held trailing-stray candidate even when that text is empty); consumers skip whitespace-only text pieces
// so they never open a standalone text block.
type Piece struct {
	Kind PieceKind
	Text string
}

type filterMode int

const (
	modeDetect filterMode = iota
	modeThinking
	modeText
)

// ThinkTagStreamFilter is the stateful anti-trace filter (TRANSLATIONS-028): detect -> thinking -> text. It is a pure
// value machine (no goroutine, no I/O) and is not safe for concurrent use. Chunks must be valid UTF-8 strings as
// decoded from JSON content deltas; reasoning_content / reasoning fields are never fed through it.
type ThinkTagStreamFilter struct {
	mode filterMode
	buf  string
}

// NewThinkTagStreamFilter returns a filter in detect mode.
func NewThinkTagStreamFilter() *ThinkTagStreamFilter { return &ThinkTagStreamFilter{} }

// InThinking reports whether the filter is currently inside a thinking span.
func (f *ThinkTagStreamFilter) InThinking() bool { return f.mode == modeThinking }

// longestCloserPrefixTail is _longest_closer_prefix_tail: the longest suffix of buf that is a proper prefix of a closer,
// or a full closer sitting at the very end.
func longestCloserPrefixTail(buf string) int {
	best := 0
	limit := len(buf)
	if limit > maxTag {
		limit = maxTag
	}
	for size := 1; size <= limit; size++ {
		tail := buf[len(buf)-size:]
		for _, closer := range thinkClosers {
			if tail == closer || strings.HasPrefix(closer, tail) {
				best = size
				break
			}
		}
	}
	return best
}

// findCloser is _find_closer: the earliest full closing tag in buf (idx -1 when none).
func findCloser(buf string) (idx, length int) {
	idx = -1
	for _, closer := range thinkClosers {
		if i := strings.Index(buf, closer); i != -1 && (idx == -1 || i < idx) {
			idx, length = i, len(closer)
		}
	}
	return idx, length
}

// strayTail is _STRAY_TAIL_RE.match: only whitespace and closers up to the end.
func strayTail(s string) bool {
	for len(s) > 0 {
		switch {
		case strings.HasPrefix(s, "</thinking>"):
			s = s[len("</thinking>"):]
		case strings.HasPrefix(s, "</think>"):
			s = s[len("</think>"):]
		default:
			r, w := decodeRune(s)
			if !isPySpace(r) {
				return false
			}
			s = s[w:]
		}
	}
	return true
}

func (f *ThinkTagStreamFilter) emitSafeText() []Piece {
	var out []Piece
	for {
		idx, clen := findCloser(f.buf)
		if idx != -1 {
			if strayTail(f.buf[idx:]) {
				// From this closer to the end there is only whitespace and closers: a trailing-stray candidate
				// region. Hold it all; if real text follows later it is released as a literal mention.
				out = append(out, Piece{Text, f.buf[:idx]})
				f.buf = f.buf[idx:]
				break
			}
			// A genuine mid-text mention: release the tag and keep scanning.
			out = append(out, Piece{Text, f.buf[:idx+clen]})
			f.buf = f.buf[idx+clen:]
			continue
		}
		keep := longestCloserPrefixTail(f.buf)
		switch {
		case keep > 0 && keep < len(f.buf):
			out = append(out, Piece{Text, f.buf[:len(f.buf)-keep]})
			f.buf = f.buf[len(f.buf)-keep:]
		case keep > 0:
			// the whole buffer is a partial or full closer: hold everything
		default:
			if f.buf != "" {
				out = append(out, Piece{Text, f.buf})
			}
			f.buf = ""
		}
		break
	}
	return out
}

func (f *ThinkTagStreamFilter) emitSafeThinking() []Piece {
	var out []Piece
	idx, clen := findCloser(f.buf)
	if idx != -1 {
		if f.buf[:idx] != "" {
			out = append(out, Piece{Thinking, f.buf[:idx]})
		}
		f.buf = f.buf[idx+clen:]
		f.mode = modeText
		return append(out, f.emitSafeText()...)
	}
	keep := longestCloserPrefixTail(f.buf)
	switch {
	case keep > 0 && keep < len(f.buf):
		out = append(out, Piece{Thinking, f.buf[:len(f.buf)-keep]})
		f.buf = f.buf[len(f.buf)-keep:]
	case keep == 0:
		if f.buf != "" {
			out = append(out, Piece{Thinking, f.buf})
		}
		f.buf = ""
	}
	return out
}

// Feed consumes one content chunk and returns the pieces that can be released now. In detect mode nothing is released
// until the start of the stream is known to be an opener or not; a proper prefix of a tag is held across chunks.
func (f *ThinkTagStreamFilter) Feed(chunk string) []Piece {
	if chunk == "" {
		return nil
	}
	f.buf += chunk
	switch f.mode {
	case modeDetect:
		stripped := pyLStrip(f.buf)
		for _, opener := range thinkOpeners {
			if strings.HasPrefix(stripped, opener) {
				f.mode = modeThinking
				f.buf = stripped[len(opener):]
				return f.emitSafeThinking()
			}
		}
		undecided := false
		if stripped != "" {
			for _, opener := range thinkOpeners {
				if strings.HasPrefix(opener, stripped) {
					undecided = true
				}
			}
		}
		if undecided || stripped == "" {
			return nil
		}
		f.mode = modeText
		return f.emitSafeText()
	case modeThinking:
		return f.emitSafeThinking()
	}
	return f.emitSafeText()
}

func (f *ThinkTagStreamFilter) flushBoundary() []Piece {
	var out []Piece
	if f.mode == modeDetect {
		f.buf = "" // nothing meaningful seen; drop the whitespace hold-back
		return out
	}
	if f.mode == modeThinking {
		if f.buf != "" {
			out = append(out, Piece{Thinking, f.buf}) // never closed: everything buffered is thinking
		}
		f.buf = ""
		return out
	}
	cleaned := StripTrailingThinkTags(f.buf)
	f.buf = ""
	if cleaned != "" {
		out = append(out, Piece{Text, cleaned})
	}
	return out
}

// FlushToolBoundary flushes pending text before a tool block opens; stray tags are removed.
func (f *ThinkTagStreamFilter) FlushToolBoundary() []Piece { return f.flushBoundary() }

// Close is the final flush at end of stream; trailing stray closers are removed.
func (f *ThinkTagStreamFilter) Close() []Piece { return f.flushBoundary() }
