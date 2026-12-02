// Parity: docs/architecture/CORE_V2_DESIGN.md:304-305 (section 5.5 oracles O2 invariants), 5.6 (universal invariants) | enabling WP09, owns no contract IDs
package diff

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// Violation is a broken invariant of a single observation.
type Violation struct {
	Oracle string
	Where  string
	Detail string
}

// ToDiff renders a violation in the common diff form (level O2).
func (v Violation) ToDiff() Diff {
	return Diff{Level: "O2", Where: v.Where, Field: v.Oracle, A: "", B: clip(v.Detail)}
}

func hasTag(sc *scenario.Scenario, t string) bool {
	for _, x := range sc.Tags {
		if x == t {
			return true
		}
	}
	return false
}

// CheckInvariants applies the oracle O2 invariants of design 5.5 to one
// observation, with no reference at all:
//
//   - no fake credential in any response body or header;
//   - a pre-first-byte upstream failure is never a 200;
//   - retries carry identical bodies and only the credential differs;
//   - the local token (or any credential that is not one of the fake keys) never
//     reaches the upstream;
//   - the stream of a native-sse scenario equals the bytes the mock sent (so no
//     synthetic terminal exists);
//   - terminal matrix of STREAMING-016 for translated Anthropic and Responses streams
//     (Responses: one [DONE] for nvidia-python and openrouter, none for nous);
//   - quiescence: every in_flight counter of a /health probe is zero.
func CheckInvariants(sc *scenario.Scenario, obs *Observation) []Violation {
	var out []Violation
	for _, l := range obs.Leaks {
		out = append(out, Violation{"secret-leak", "observation", l})
	}
	single := len(sc.Requests) == 1 && len(obs.Responses) == 1
	if single {
		r := obs.Responses[0]
		if len(obs.Upstream) > 0 && r.Error == "" && r.Status == 200 {
			all4xx := true
			for _, u := range obs.Upstream {
				if u.Status < 400 {
					all4xx = false
				}
			}
			if all4xx {
				out = append(out, Violation{"pre-first-byte-200", "response[0]", "every upstream attempt failed but the client got 200"})
			}
		}
		for i := 1; i < len(obs.Upstream); i++ {
			a, b := obs.Upstream[i-1], obs.Upstream[i]
			if a.Path != b.Path {
				continue
			}
			if !bytes.Equal(a.Body, b.Body) {
				out = append(out, Violation{"retry-body-identical", fmt.Sprintf("upstream[%d]", i), "a retry carried a different body"})
			}
			for _, n := range headerSet([]string{"*"}, a.Header, b.Header) {
				if volatileHeaders[n] {
					continue
				}
				if headerValue(a.Header, n) != headerValue(b.Header, n) {
					out = append(out, Violation{"retry-only-auth-differs", fmt.Sprintf("upstream[%d]", i), "header " + n + " changed between attempts"})
				}
			}
		}
	}
	if sc.Keys > 0 && sc.EnvFile == nil {
		for i, u := range obs.Upstream {
			if u.Key == "k?" {
				out = append(out, Violation{"no-local-credential", fmt.Sprintf("upstream[%d]", i), "a credential that is not one of the fake keys reached the upstream"})
			}
		}
	}
	if v := NativeBytesViolation(sc, obs); v != nil {
		out = append(out, *v)
	}
	for i, r := range obs.Responses {
		if r.Error != "" || r.Status != 200 || r.Truncated != "" || r.Aborted || !isSSE(r) {
			continue
		}
		switch {
		case hasTag(sc, "terminal:anthropic"):
			if v := anthropicTerminal(r.Body); v != "" {
				out = append(out, Violation{"terminal-matrix", fmt.Sprintf("response[%d]", i), v})
			}
		case hasTag(sc, "terminal:responses"):
			if v := responsesTerminal(r.Body); v != "" {
				out = append(out, Violation{"terminal-matrix", fmt.Sprintf("response[%d]", i), v})
			}
		case hasTag(sc, "terminal:responses-nodone"):
			if v := responsesNoDoneTerminal(r.Body); v != "" {
				out = append(out, Violation{"terminal-matrix", fmt.Sprintf("response[%d]", i), v})
			}
		}
	}
	for i, p := range obs.Probes {
		if p.Error != "" || p.Status != 200 {
			continue
		}
		if j, err := parseJSON(p.Body); err == nil {
			if n := nonZeroInFlight(j, ""); n != "" {
				out = append(out, Violation{"quiescence", fmt.Sprintf("probe[%d]", i), n})
			}
		}
	}
	return out
}

// NativeBytesViolation is the native-sse-bytes invariant (STREAMING-014, design
// 5.5 O2): the clean stream of a native-sse scenario equals the bytes the mock
// upstream sent, so the service invented no terminal and re-framed nothing. It
// needs no reference side, so differential runs apply it to the candidate too.
func NativeBytesViolation(sc *scenario.Scenario, obs *Observation) *Violation {
	if !hasTag(sc, "native-sse") || len(obs.Responses) == 0 || obs.NativeExpect == nil {
		return nil
	}
	r := obs.Responses[len(obs.Responses)-1]
	if r.Error != "" || r.Status != 200 || r.Truncated != "" || r.Aborted || !isSSE(r) {
		return nil
	}
	if bytes.Equal(r.Body, obs.NativeExpect) {
		return nil
	}
	i := firstDiff(r.Body, obs.NativeExpect)
	return &Violation{"native-sse-bytes", "response[last]", fmt.Sprintf("stream differs from the upstream bytes at offset %d: got %s want %s", i, window(r.Body, i), window(obs.NativeExpect, i))}
}

func nonZeroInFlight(v *jv, path string) string {
	switch v.kind {
	case 'o':
		for _, k := range v.keys {
			c := v.obj[k]
			if k == "in_flight" && c.kind == 'n' && c.str != "0" {
				return path + "." + k + " = " + c.str
			}
			if r := nonZeroInFlight(c, path+"."+k); r != "" {
				return r
			}
		}
	case 'a':
		for i, e := range v.arr {
			if r := nonZeroInFlight(e, fmt.Sprintf("%s[%d]", path, i)); r != "" {
				return r
			}
		}
	}
	return ""
}

// anthropicTerminal checks an Anthropic Messages stream: it ends with exactly one
// message_stop or exactly one terminal error event and never carries [DONE].
func anthropicTerminal(body []byte) string {
	frames := filterFrames(ParseFrames(body), false)
	if len(frames) == 0 {
		return "empty Anthropic stream"
	}
	stops, errs, done := 0, 0, 0
	for _, f := range frames {
		if f.Data == "[DONE]" {
			done++
		}
		if f.Event == "message_stop" || strings.Contains(f.Data, `"type": "message_stop"`) || strings.Contains(f.Data, `"type":"message_stop"`) {
			stops++
		}
		if f.Event == "error" {
			errs++
		}
	}
	last := frames[len(frames)-1]
	switch {
	case done > 0:
		return "[DONE] on an Anthropic stream"
	case stops+errs == 0:
		return "no message_stop and no error terminal"
	case stops > 1 || errs > 1 || (stops > 0 && errs > 0):
		return fmt.Sprintf("%d message_stop and %d error terminals", stops, errs)
	case last.Event != "message_stop" && last.Event != "error" && !strings.Contains(last.Data, "message_stop") && !strings.Contains(last.Data, `"error"`):
		return "the terminal is not the last event"
	}
	return ""
}

// responsesTerminal checks a Responses adapter stream: exactly one [DONE] as the
// last frame, right after response.completed or response.failed.
func responsesTerminal(body []byte) string {
	frames := filterFrames(ParseFrames(body), false)
	if len(frames) < 2 {
		return "Responses stream shorter than two frames"
	}
	done := 0
	for _, f := range frames {
		if f.Data == "[DONE]" {
			done++
		}
	}
	if done != 1 || frames[len(frames)-1].Data != "[DONE]" {
		return fmt.Sprintf("%d [DONE] frames, last frame %q", done, frames[len(frames)-1].Data)
	}
	prev := frames[len(frames)-2]
	if !strings.Contains(prev.Event+prev.Data, "response.completed") && !strings.Contains(prev.Event+prev.Data, "response.failed") {
		return "[DONE] does not follow response.completed or response.failed"
	}
	return ""
}

// responsesNoDoneTerminal checks the nous translated Responses stream
// (STREAMING-016: the stream state object ends the stream, no [DONE] is ever
// appended): no [DONE] frame at all and the last frame is response.completed or
// response.failed.
func responsesNoDoneTerminal(body []byte) string {
	frames := filterFrames(ParseFrames(body), false)
	if len(frames) == 0 {
		return "empty Responses stream"
	}
	for _, f := range frames {
		if f.Data == "[DONE]" {
			return "[DONE] on a nous translated Responses stream"
		}
	}
	last := frames[len(frames)-1]
	if !strings.Contains(last.Event+last.Data, "response.completed") && !strings.Contains(last.Event+last.Data, "response.failed") {
		return fmt.Sprintf("last frame is not response.completed or response.failed: %q", last.Event)
	}
	return ""
}
