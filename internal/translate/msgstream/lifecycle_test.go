// Parity: common/translations/anthropic_stream.py:30-47,112-310; WRAPPER_CONTRACT.md:131-139 | CONTRACT-016, CONTRACT-017, STREAMING-016
package msgstream

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
)

// checkLifecycle verifies the Anthropic emission rules of CONTRACT-017 on a complete output and returns the violation.
func checkLifecycle(t testing.TB, out string, wantTerminal string) error {
	t.Helper()
	evs := parseEvents(t, out)
	if len(evs) == 0 || evs[0].Name != "message_start" {
		return fmt.Errorf("first event is not message_start")
	}
	open := map[int]string{}
	everOpened := map[int]bool{}
	frags := map[int]string{}
	var msgStarts, msgStops, msgDeltas, errs int
	sawStop := false
	for i, e := range evs {
		if sawStop {
			return fmt.Errorf("event %q after message_stop", e.Name)
		}
		if errs > 0 {
			return fmt.Errorf("event %q after a terminal error event", e.Name)
		}
		idx := -1
		if f, ok := e.Obj["index"].(float64); ok {
			idx = int(f)
		}
		switch e.Name {
		case "message_start":
			msgStarts++
		case "content_block_start":
			if everOpened[idx] {
				return fmt.Errorf("index %d reused", idx)
			}
			everOpened[idx] = true
			cb, _ := e.Obj["content_block"].(map[string]any)
			open[idx], _ = cb["type"].(string)
		case "content_block_delta":
			kind, ok := open[idx]
			if !ok {
				return fmt.Errorf("delta on closed/unopened index %d (event %d)", idx, i)
			}
			d, _ := e.Obj["delta"].(map[string]any)
			dt, _ := d["type"].(string)
			okKind := map[string]string{"text_delta": "text", "thinking_delta": "thinking", "signature_delta": "thinking", "input_json_delta": "tool_use"}[dt]
			if okKind != kind {
				return fmt.Errorf("%s on a %s block", dt, kind)
			}
			if dt == "input_json_delta" {
				frags[idx] += d["partial_json"].(string)
			}
		case "content_block_stop":
			kind, ok := open[idx]
			if !ok {
				return fmt.Errorf("stop of unopened index %d", idx)
			}
			if kind == "thinking" {
				p := evs[i-1]
				pd, _ := p.Obj["delta"].(map[string]any)
				if p.Name != "content_block_delta" || pd["type"] != "signature_delta" || p.Obj["index"] != e.Obj["index"] {
					return fmt.Errorf("thinking block %d stopped without a signature_delta right before", idx)
				}
			}
			delete(open, idx)
		case "message_delta":
			msgDeltas++
			if len(open) != 0 {
				return fmt.Errorf("message_delta with open blocks %v", open)
			}
			// the tool blocks closed right before it go lowest index first
			var tail []int
			for j := i - 1; j >= 0 && evs[j].Name == "content_block_stop"; j-- {
				tail = append([]int{int(evs[j].Obj["index"].(float64))}, tail...)
			}
			if !sort.IntsAreSorted(tail) {
				return fmt.Errorf("blocks closed out of order: %v", tail)
			}
		case "message_stop":
			msgStops++
			sawStop = true
		case "error":
			errs++
		}
	}
	if msgStarts != 1 {
		return fmt.Errorf("%d message_start", msgStarts)
	}
	for idx, s := range frags {
		if s != "" && !json.Valid([]byte(s)) {
			return fmt.Errorf("tool %d fragments do not concatenate to JSON: %q", idx, s)
		}
	}
	switch wantTerminal {
	case "stop":
		if msgStops != 1 || msgDeltas != 1 || errs != 0 {
			return fmt.Errorf("terminal: %d message_delta %d message_stop %d error", msgDeltas, msgStops, errs)
		}
	case "error":
		if errs != 1 || msgDeltas != 0 {
			return fmt.Errorf("terminal: %d error %d message_delta", errs, msgDeltas)
		}
	}
	if len(open) != 0 {
		return fmt.Errorf("blocks left open: %v", open)
	}
	return nil
}

// genStream builds a random but well-formed upstream chat stream: reasoning/content segments, then parallel tools with
// interleaved argument fragments, then a finish chunk (omitted when noFinish).
func genStream(r *rand.Rand, noFinish bool) []string {
	var out []string
	words := []string{"a", "bc", " d", "ö", "line\\n", "  "}
	for s, n := 0, r.Intn(5); s < n; s++ {
		for p, m := 0, 1+r.Intn(3); p < m; p++ {
			w := words[r.Intn(len(words))]
			if r.Intn(2) == 0 {
				out = append(out, chat(`{"reasoning_content":"`+w+`"}`, ""))
			} else {
				out = append(out, chat(`{"content":"`+w+`"}`, ""))
			}
		}
	}
	nt := r.Intn(4)
	args := make([][]string, nt)
	for i := range args {
		args[i] = []string{`{"k`, `":`, fmt.Sprint(i), `}`}
	}
	started := make([]bool, nt)
	left := nt * 4
	for left > 0 {
		i := r.Intn(nt)
		if len(args[i]) == 0 {
			continue
		}
		frag := args[i][0]
		args[i] = args[i][1:]
		left--
		call := `{"index":` + fmt.Sprint(i)
		if !started[i] {
			started[i] = true
			call += `,"id":"call_` + fmt.Sprint(i) + `","function":{"name":"fn` + fmt.Sprint(i) + `","arguments":` + quote(frag) + `}`
		} else {
			call += `,"function":{"arguments":` + quote(frag) + `}`
		}
		out = append(out, chat(`{"tool_calls":[`+call+`}]}`, ""))
	}
	if !noFinish {
		fr := []string{`"stop"`, `"length"`, `"tool_calls"`}[r.Intn(3)]
		out = append(out, chat(`{}`, fr))
		out = append(out, chatDone)
	}
	return out
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

var allStyles = []Style{StyleShared, StyleNvidia, StyleNous, StyleOpenRouter}

func TestC_CONTRACT_017_LifecycleInvariantsRandomStreams(t *testing.T) {
	r := rand.New(rand.NewSource(17))
	for n := 0; n < 300; n++ {
		in := genStream(r, false)
		for _, st := range allStyles {
			out := chatRun(Options{Style: st, Model: "m", InputTokens: 3}, in...).Out
			if err := checkLifecycle(t, out, "stop"); err != nil {
				t.Fatalf("%s: %v\ninput: %q\noutput:\n%s", st, err, in, out)
			}
		}
	}
}

func TestC_CONTRACT_016_TerminalCompletenessRandomStreams(t *testing.T) {
	r := rand.New(rand.NewSource(16))
	for n := 0; n < 200; n++ {
		in := genStream(r, r.Intn(3) == 0) // a third end by EOF with no finish_reason and no [DONE]
		for _, st := range allStyles {
			res := chatRun(Options{Style: st, Model: "m", InputTokens: 3}, in...)
			if err := checkLifecycle(t, res.Out, "stop"); err != nil {
				t.Fatalf("%s: %v\ninput: %q\noutput:\n%s", st, err, in, res.Out)
			}
			if strings.Contains(res.Out, "[DONE]") {
				t.Fatalf("%s: [DONE] on an Anthropic stream", st)
			}
			if !strings.HasSuffix(res.Out, stopSuffix()) {
				t.Fatalf("%s: stream does not end with message_stop", st)
			}
		}
	}
}
