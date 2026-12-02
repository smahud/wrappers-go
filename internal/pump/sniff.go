// Parity: nvidia-python/src/main.py:1038-1148 (_usage_pair, _cached_tokens, _observe_sse_usage, _sniff_stream_usage), nous/src/main.py:2846-2905, openrouter/src/main.py:1037-1111 | STREAMING-041
package pump

import (
	"bytes"
	"math"
	"strconv"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// maxSniffLine bounds the sniffer's line buffer. A line longer than this is dropped (telemetry only; the client
// bytes are never affected); the Python sniffers have no bound.
const maxSniffLine = 4 << 20

// sniffer extracts token usage from a copy of the upstream bytes. It never sees or alters what goes to the client
// and cannot fail the stream: every parse problem is ignored, like the try/except blocks of the originals.
type sniffer struct {
	mode     UsageMode
	buf      []byte
	skipping bool // inside an over-long line, discarding until its LF
	u        Usage
}

func newSniffer(m UsageMode) *sniffer { return &sniffer{mode: m} }

// feed adds chunk (not retained). Complete lines (split on LF) are parsed; the tail waits for more bytes.
func (s *sniffer) feed(chunk []byte) {
	if s == nil || s.mode == UsageOff {
		return
	}
	for len(chunk) > 0 {
		i := bytes.IndexByte(chunk, '\n')
		if i < 0 {
			if s.skipping {
				return
			}
			s.buf = append(s.buf, chunk...)
			if len(s.buf) > maxSniffLine {
				s.buf, s.skipping = s.buf[:0], true
			}
			return
		}
		if s.skipping {
			s.skipping = false
			chunk = chunk[i+1:]
			continue
		}
		if len(s.buf) == 0 {
			s.line(chunk[:i])
		} else {
			s.buf = append(s.buf, chunk[:i]...)
			s.line(s.buf)
			s.buf = s.buf[:0]
		}
		chunk = chunk[i+1:]
	}
}

// finish handles the unterminated residual line. Only the NVIDIA sniffer parses it (some NIM gateways end the last
// data line without a newline); the Nous/OpenRouter sniffers drop it.
func (s *sniffer) finish() Usage {
	if s == nil || s.mode == UsageOff {
		return Usage{}
	}
	if s.mode == UsageNvidia && len(s.buf) > 0 && !s.skipping {
		s.line(s.buf)
	}
	s.buf = nil
	return s.u
}

func (s *sniffer) usage() Usage {
	if s == nil {
		return Usage{}
	}
	return s.u
}

var (
	usageWord = []byte("usage")
	uEscape   = []byte(`\u`)
	dataWord  = []byte("data:")
)

func (s *sniffer) line(raw []byte) {
	line := bytes.TrimSpace(raw)
	if !bytes.HasPrefix(line, dataWord) {
		return
	}
	payload := bytes.TrimSpace(line[len(dataWord):])
	if len(payload) == 0 {
		return
	}
	// Usage can only be found under a key spelled "usage" (possibly with \u escapes); skip the JSON parse otherwise.
	if !bytes.Contains(payload, usageWord) && !bytes.Contains(payload, uEscape) {
		return
	}
	obj, err := jsonedit.Parse(payload)
	if err != nil {
		return
	}
	if s.mode == UsageNvidia {
		s.observeNvidia(obj)
	} else {
		s.observeGeneric(obj)
	}
}

// observeNvidia is _observe_sse_usage: data.usage, data.message.usage and data.response.usage are all folded in.
func (s *sniffer) observeNvidia(data *jsonedit.Obj) {
	var cands []*jsonedit.Obj
	if u, ok := data.Obj("usage"); ok {
		cands = append(cands, u)
	} else {
		cands = append(cands, nil)
	}
	for _, k := range []string{"message", "response"} {
		if m, ok := data.Obj(k); ok {
			if u, ok := m.Obj("usage"); ok {
				cands = append(cands, u)
			} else {
				cands = append(cands, nil)
			}
		}
	}
	for _, u := range cands {
		p := nvidiaInt(u, "input_tokens", "prompt_tokens")
		c := nvidiaInt(u, "output_tokens", "completion_tokens")
		if p > s.u.Prompt {
			s.u.Prompt = p
		}
		if c > s.u.Completion {
			s.u.Completion = c
		}
		if k := cachedTokens(u); k > s.u.Cached {
			s.u.Cached = k
		}
	}
}

// nvidiaInt is _integer(*names): the first name whose value is not null and converts, clamped at 0.
func nvidiaInt(u *jsonedit.Obj, names ...string) int64 {
	if u == nil {
		return 0
	}
	for _, n := range names {
		raw, ok := u.Get(n)
		if !ok || isNull(raw) {
			continue
		}
		if v, ok := pyInt(raw); ok {
			if v < 0 {
				return 0
			}
			return v
		}
	}
	return 0
}

// cachedTokens is _cached_tokens: prompt_tokens_details.cached_tokens when that is an object, else cached_tokens.
func cachedTokens(u *jsonedit.Obj) int64 {
	if u == nil {
		return 0
	}
	var raw []byte
	var ok bool
	if d, isObj := u.Obj("prompt_tokens_details"); isObj {
		raw, ok = d.Get("cached_tokens")
	} else {
		raw, ok = u.Get("cached_tokens")
	}
	if !ok {
		return 0
	}
	v, ok := pyIntOr0(raw)
	if !ok || v < 0 {
		return 0
	}
	return v
}

// observeGeneric is the Nous/OpenRouter sniffer: the first of data.usage, data.message.usage, data.response.usage
// that is an object, max() over input/prompt and output/completion, abandoned at the first non-numeric value.
func (s *sniffer) observeGeneric(data *jsonedit.Obj) {
	u, ok := data.Obj("usage")
	if !ok {
		if m, isObj := data.Obj("message"); isObj {
			u, ok = m.Obj("usage")
		}
	}
	if !ok {
		if r, isObj := data.Obj("response"); isObj {
			u, ok = r.Obj("usage")
		}
	}
	if !ok {
		return
	}
	in1, ok1 := usageField(u, "input_tokens")
	in2, ok2 := usageField(u, "prompt_tokens")
	if !ok1 || !ok2 {
		return
	}
	s.u.Prompt = maxInt(s.u.Prompt, maxInt(in1, in2))
	o1, ok3 := usageField(u, "output_tokens")
	o2, ok4 := usageField(u, "completion_tokens")
	if !ok3 || !ok4 {
		return
	}
	s.u.Completion = maxInt(s.u.Completion, maxInt(o1, o2))
}

// usageField is int(usage.get(name, 0) or 0).
func usageField(u *jsonedit.Obj, name string) (int64, bool) {
	raw, ok := u.Get(name)
	if !ok {
		return 0, true
	}
	return pyIntOr0(raw)
}

func maxInt(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func isNull(raw []byte) bool { return string(bytes.TrimSpace(raw)) == "null" }

// pyIntOr0 is Python's int(value or 0) for a JSON value; ok is false where Python raises.
func pyIntOr0(raw []byte) (int64, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0, false
	}
	switch raw[0] {
	case 'n':
		return 0, true
	case '[', '{':
		if len(raw) >= 2 && len(bytes.TrimSpace(raw[1:len(raw)-1])) == 0 {
			return 0, true
		}
		return 0, false
	case '"':
		if string(raw) == `""` {
			return 0, true
		}
	}
	return pyInt(raw)
}

// pyInt is Python's int(value) for a JSON value; ok is false where Python raises (null, containers, bad text).
func pyInt(raw []byte) (int64, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0, false
	}
	switch raw[0] {
	case 't':
		return 1, true
	case 'f':
		return 0, true
	case '"':
		if len(raw) < 2 || bytes.IndexByte(raw, '\\') >= 0 {
			return 0, false
		}
		return pyIntText(string(raw[1 : len(raw)-1]))
	case 'n', '[', '{':
		return 0, false
	}
	txt := string(raw)
	if strings.ContainsAny(txt, ".eE") {
		f, err := strconv.ParseFloat(txt, 64)
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return 0, false
		}
		return floatToInt(f), true
	}
	v, err := strconv.ParseInt(txt, 10, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			if strings.HasPrefix(txt, "-") {
				return math.MinInt64, true
			}
			return math.MaxInt64, true
		}
		return 0, false
	}
	return v, true
}

func floatToInt(f float64) int64 {
	switch {
	case f >= math.MaxInt64:
		return math.MaxInt64
	case f <= math.MinInt64:
		return math.MinInt64
	}
	return int64(f)
}

// pyIntText is int(str): surrounding whitespace, an optional sign, decimal digits with single underscores between
// digits.
func pyIntText(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	if s == "" || s[0] == '_' || s[len(s)-1] == '_' || strings.Contains(s, "__") {
		return 0, false
	}
	s = strings.ReplaceAll(s, "_", "")
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		if neg {
			return math.MinInt64, true
		}
		return math.MaxInt64, true
	}
	if neg {
		v = -v
	}
	return v, true
}
