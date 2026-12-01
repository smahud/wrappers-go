// Parity: tests/e2e_runtime/mock_upstream.py:1-60 (mode inventory and _mode) | DEPLOY-049, CONTRACT-051
// Package mockup is a controlled HTTP upstream: a Go port of the mode
// inventory of the reference mock_upstream.py plus a scripted-step API,
// a request recorder and connection accounting (design section 5.2).
package mockup

import (
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/fault"
)

// Modes lists every model-selected behaviour in the order of the reference
// MODES tuple (the first matching entry wins, exactly like _mode); it is also
// the /v1/models listing.
var Modes = []string{
	"normal", "echo", "error", "http429once", "nospace", "keepalive", "crlf", "tools", "reasoning", "reasoning_only",
	"nofinish", "noterminator", "midstream_error", "abrupt", "slow", "usage_after",
	"empty", "unicode",
	"bigchunk", "bytesplit", "comments", "dupfinish", "nullcontent", "emptychoices", "toolnoid", "longtool",
	"http500", "http429",
}

// ExtraModes are selectable like Modes but are an addition of this port, not part
// of the reference inventory (so they are not listed by /v1/models): utf8raw is a
// raw UTF-8 frame split inside a 4-byte rune.
var ExtraModes = []string{"utf8raw"}

// SoakModes are the nine DEPLOY-049 soak payload modes (reference soak.py MODES).
var SoakModes = []string{"normal", "tools", "reasoning", "keepalive", "unicode", "nullcontent", "emptychoices", "longtool", "usage_after"}

// ModeFor returns the mode selected by a model id: the first mode m of Modes
// for which model ends with "/m", equals m, or contains "-m"; "normal" otherwise.
func ModeFor(model string) string {
	for _, list := range [][]string{Modes, ExtraModes} {
		for _, m := range list {
			if strings.HasSuffix(model, "/"+m) || model == m || strings.Contains(model, "-"+m) {
				return m
			}
		}
	}
	return "normal"
}

// emitter accumulates the writes of one streamed response.
type emitter struct {
	segs    []fault.Segment
	space   bool
	crlf    bool
	pending time.Duration
}

func newEmitter(mode string) *emitter {
	return &emitter{space: mode != "nospace", crlf: mode == "crlf"}
}

func (e *emitter) write(b []byte) {
	e.segs = append(e.segs, fault.Segment{Data: b, Delay: e.pending})
	e.pending = 0
}

func (e *emitter) writeStr(s string) { e.write([]byte(s)) }

func (e *emitter) wait(d time.Duration) { e.pending += d }

func (e *emitter) nl() string {
	if e.crlf {
		return "\r\n"
	}
	return "\n"
}

// data writes one "data:" frame honouring the nospace/crlf flags.
func (e *emitter) data(payload string) {
	sep := "data: "
	if !e.space {
		sep = "data:"
	}
	e.writeStr(sep + payload + e.nl() + e.nl())
}

// program is what a mode produces: status, headers and the write plan.
type program struct {
	status int
	header map[string]string
	segs   []fault.Segment
}

const (
	ctJSON = "application/json; charset=utf-8"
	ctSSE  = "text/event-stream"
)

func jsonProgram(status int, v interface{}) program {
	return program{status: status, header: map[string]string{"Content-Type": ctJSON},
		segs: []fault.Segment{{Data: []byte(dumps(v, true))}}}
}

func sseProgram(e *emitter) program {
	return program{status: 200, header: map[string]string{
		"Content-Type": ctSSE, "Cache-Control": "no-cache", "Connection": "close"}, segs: e.segs}
}

func errBody(msg, typ string) obj {
	return obj{{"error", obj{{"message", msg}, {"type", typ}}}}
}
