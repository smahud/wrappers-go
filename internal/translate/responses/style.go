// Parity: nvidia-python/src/responses_compat.py:605-607,630-640; common/compat.py:366-369; openrouter/src/main.py:1814-1816; nous/src/main.py:2262-2265 | TRANSLATIONS-052, STREAMING-029
package responses

import (
	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// Style names one of the four Responses SSE frame formats of the reference. The three wrappers and the shared layer-2
// translator disagree on purpose (keep-vs-improve register, TRANSLATIONS-052) and a drop-in must reproduce each.
type Style int

const (
	// StyleCompat is the shared common.compat translator (layer 2, any wrapper): "event: <type>\ndata: {...}\n\n",
	// sequence_number from 1, usage zeros, response.in_progress carries only {id, status}.
	StyleCompat Style = iota
	// StyleNvidia is the NVIDIA native adapter stream: "data: {...}\n\n" only (no event line), sequence_number present,
	// response.completed carries usage and the full base_response fields.
	StyleNvidia
	// StyleOpenRouter is the OpenRouter adapter stream: event line, NO sequence_number, response.completed has no usage.
	StyleOpenRouter
	// StyleNous is the Nous adapter stream: event line, sequence_number present, fixed id "msg-1" and "rsn-<ms>",
	// no "annotations" in output_text parts, json.dumps with ensure_ascii (default), usage populated at completed.
	StyleNous
)

// DoneFrame is the terminal that follows response.completed or response.failed in every style, exactly once.
const DoneFrame = "data: [DONE]\n\n"

// UsageMode says what response.completed carries as usage.
type UsageMode int

const (
	// UsageZero is {input_tokens:0, output_tokens:0, total_tokens:0} always.
	UsageZero UsageMode = iota
	// UsagePopulated is the usage accumulated from the upstream stream.
	UsagePopulated
	// UsageAbsent means the response object has no usage member.
	UsageAbsent
)

// StyleSpec is the table row of a Style: the observable frame-format facts.
type StyleSpec struct {
	Name string
	// EventLine is true when each frame starts with "event: <type>\n".
	EventLine bool
	// SequenceNumber is true when every payload carries a per-stream sequence_number starting at 1.
	SequenceNumber bool
	// EnsureASCII is true when the data JSON is json.dumps with its ensure_ascii default (Nous); the others pass
	// ensure_ascii=False and keep UTF-8.
	EnsureASCII bool
	// Completed is the usage mode of response.completed.
	Completed UsageMode
	// InProgressFull is true when response.in_progress carries the full base response object (NVIDIA) instead of
	// {id, status} (compat) .
	InProgressFull bool
	// Annotations is true when output_text parts carry "annotations": [].
	Annotations bool
	// FixedMessageID is the constant message item id ("msg-1" for Nous) or "" for msg_<ms>.
	FixedMessageID string
	// ReasoningIDPrefix is the prefix of the reasoning item id before the millisecond suffix ("rsn_" or "rsn-").
	ReasoningIDPrefix string
}

var styleTable = map[Style]StyleSpec{
	StyleCompat: {Name: "compat", EventLine: true, SequenceNumber: true, Completed: UsageZero, Annotations: true, ReasoningIDPrefix: "rsn_"},
	StyleNvidia: {Name: "nvidia", EventLine: false, SequenceNumber: true, Completed: UsagePopulated, InProgressFull: true,
		Annotations: true, ReasoningIDPrefix: "rsn_"},
	StyleOpenRouter: {Name: "openrouter", EventLine: true, SequenceNumber: false, Completed: UsageAbsent, Annotations: true, ReasoningIDPrefix: "rsn_"},
	StyleNous: {Name: "nous", EventLine: true, SequenceNumber: true, EnsureASCII: true, Completed: UsagePopulated,
		FixedMessageID: "msg-1", ReasoningIDPrefix: "rsn-"},
}

// Spec returns the table row of s (StyleCompat for an unknown value).
func (s Style) Spec() StyleSpec {
	if sp, ok := styleTable[s]; ok {
		return sp
	}
	return styleTable[StyleCompat]
}

// Styles lists every style in table order.
func Styles() []Style { return []Style{StyleCompat, StyleNvidia, StyleOpenRouter, StyleNous} }

// Framer builds the frames of one stream in one style; it owns the sequence counter.
type Framer struct {
	spec StyleSpec
	seq  int
}

// NewFramer returns a Framer for style s.
func NewFramer(s Style) *Framer { return &Framer{spec: s.Spec()} }

// Seq is the number of frames framed so far (the last sequence_number).
func (f *Framer) Seq() int { return f.seq }

// Frame renders one event: payload members follow "type" (and "sequence_number" when the style has it), in order.
// The members of fields are copied byte-exact; the JSON profile follows the style (UTF-8 or ensure_ascii).
func (f *Framer) Frame(eventType string, fields *jsonedit.Obj) []byte {
	obj := jsonedit.NewObj()
	_ = obj.Set("type", eventType)
	if f.spec.SequenceNumber {
		f.seq++
		_ = obj.Set("sequence_number", f.seq)
	}
	if fields != nil {
		for _, m := range fields.Members() {
			obj.SetRaw(m.Key, m.Raw)
		}
	}
	p := jsonedit.SSEData
	if f.spec.EnsureASCII {
		p = jsonedit.PyDefault
	}
	data, err := obj.Encode(p)
	if err != nil { // lone surrogates cannot occur in text decoded from valid UTF-8; fall back to the stored form
		data = obj.Bytes()
	}
	out := make([]byte, 0, len(data)+len(eventType)+16)
	if f.spec.EventLine {
		out = append(out, "event: "...)
		out = append(out, eventType...)
		out = append(out, '\n')
	}
	out = append(out, "data: "...)
	out = append(out, data...)
	return append(out, '\n', '\n')
}
