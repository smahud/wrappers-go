// Parity: test helpers for the msgstream contract tests | TRANSLATIONS-030, STREAMING-016
package msgstream

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/sse"
)

// fixedClock pins every time source of the package.
var fixedClock = Clock{
	NowMillis: func() int64 { return 1700000000000 },
	NowUnix:   func() int64 { return 1700000000 },
	RandHex8:  func() string { return "deadbeef" },
}

// ended says how a driven stream finished.
type ended string

const (
	endStop ended = "stop"
	endEOF  ended = "eof"
	endFail ended = "fail"
)

type driven struct {
	Out string
	End ended
	Err error // the translator error that routed the stream to Fail
}

// drive feeds chunks through an sse.Scanner into tx exactly as pump.Translated does: frames in order, a stop ends the
// stream, a translator error calls Fail, upstream EOF offers the unterminated tail and then calls EOF (or Fail(cause)
// when cause is non-nil).
func drive(tx sse.Translator, chunks []string, cause error) driven {
	var out strings.Builder
	emit := func(b []byte) { out.Write(b) }
	sc := sse.NewScanner(0)
	frames := func(fs []sse.Frame) (done bool, d driven) {
		for _, f := range fs {
			stop, err := tx.Frame(f, emit)
			if err != nil {
				tx.Fail(err, emit)
				return true, driven{Out: out.String(), End: endFail, Err: err}
			}
			if stop {
				return true, driven{Out: out.String(), End: endStop}
			}
		}
		return false, driven{}
	}
	for _, c := range chunks {
		fs, err := sc.Feed([]byte(c))
		if done, d := frames(fs); done {
			return d
		}
		if err != nil {
			tx.Fail(err, emit)
			return driven{Out: out.String(), End: endFail, Err: err}
		}
	}
	if done, d := frames(sc.Flush()); done {
		return d
	}
	if cause != nil {
		tx.Fail(cause, emit)
		return driven{Out: out.String(), End: endFail, Err: cause}
	}
	tx.EOF(emit)
	return driven{Out: out.String(), End: endEOF}
}

func chatRun(o Options, chunks ...string) driven {
	if o.Clock.NowMillis == nil {
		o.Clock = fixedClock
	}
	return drive(NewChatToAnthropic(o), chunks, nil)
}

func anthRun(chunks ...string) driven {
	return drive(NewAnthropicToChat("claude-x", fixedClock), chunks, nil)
}

// evt is one parsed SSE event of the output.
type evt struct {
	Name string
	Raw  string // the data payload text
	Obj  map[string]any
}

func parseEvents(t testing.TB, out string) []evt {
	t.Helper()
	var evs []evt
	for _, blk := range strings.Split(out, "\n\n") {
		if blk == "" {
			continue
		}
		e := evt{}
		for _, ln := range strings.Split(blk, "\n") {
			switch {
			case strings.HasPrefix(ln, "event: "):
				e.Name = ln[7:]
			case strings.HasPrefix(ln, "data: "):
				e.Raw = ln[6:]
			}
		}
		if e.Raw != "" && e.Raw != "[DONE]" {
			if err := json.Unmarshal([]byte(e.Raw), &e.Obj); err != nil {
				t.Fatalf("event %q has invalid JSON %q: %v", e.Name, e.Raw, err)
			}
		}
		evs = append(evs, e)
	}
	return evs
}

// seq is a compact event sequence: "name", "name:index" and "name:index/delta-type".
func seq(t testing.TB, out string) []string {
	t.Helper()
	var s []string
	for _, e := range parseEvents(t, out) {
		x := e.Name
		if e.Obj != nil {
			if i, ok := e.Obj["index"]; ok {
				x += fmt.Sprintf(":%v", i)
			}
			if d, ok := e.Obj["delta"].(map[string]any); ok {
				if dt, ok := d["type"].(string); ok {
					x += "/" + dt
				}
			}
		}
		s = append(s, x)
	}
	return s
}

func seqStr(t testing.TB, out string) string { return strings.Join(seq(t, out), " ") }

func eqSeq(t testing.TB, out, want string) {
	t.Helper()
	if got := seqStr(t, out); got != want {
		t.Fatalf("event sequence mismatch\n got: %s\nwant: %s\nout:\n%s", got, want, out)
	}
}

func eqStr(t testing.TB, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("mismatch\n got: %q\nwant: %q", got, want)
	}
}

func count(s, sub string) int { return strings.Count(s, sub) }

// chat builds one OpenAI chat chunk frame.
func chat(delta, finish string) string {
	if finish == "" {
		finish = "null"
	}
	return `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":` + delta + `,"finish_reason":` + finish + `}]}` + "\n\n"
}

func chatU(delta, finish, usage string) string {
	if finish == "" {
		finish = "null"
	}
	return `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":` + delta + `,"finish_reason":` + finish + `}],"usage":` + usage + "}\n\n"
}

const chatDone = "data: [DONE]\n\n"

// anth builds one Anthropic SSE event.
func anth(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }

// splitAll returns whole, many two-way cuts and the byte-by-byte split of s (the chunking property).
func splitAll(s string) [][]string {
	out := [][]string{{s}}
	step := len(s)/150 + 1
	for i := 1; i < len(s); i += step {
		out = append(out, []string{s[:i], s[i:]})
	}
	var bytewise []string
	for i := 0; i < len(s); i++ {
		bytewise = append(bytewise, s[i:i+1])
	}
	return append(out, bytewise)
}

// frameOf scans s into its first frame.
func frameOf(s string) sse.Frame {
	fs, _ := sse.NewScanner(0).Feed([]byte(s))
	if len(fs) == 0 {
		return sse.Frame{Raw: []byte(s), HasTerminator: false}
	}
	return fs[0]
}
