// Parity: tests for common/sse.py:155-164 and the translator SSE line rules (STREAMING-012/013, CONTRACT-018) | STREAMING-012, STREAMING-013, CONTRACT-018
package sse

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// feedAll feeds chunks and flushes, returning every frame.
func feedAll(t testing.TB, s *Scanner, chunks ...string) []Frame {
	t.Helper()
	var all []Frame
	for _, c := range chunks {
		fr, err := s.Feed([]byte(c))
		if err != nil {
			t.Fatalf("Feed(%q): %v", c, err)
		}
		all = append(all, fr...)
	}
	return append(all, s.Flush()...)
}

func rawOf(frames []Frame) string {
	var b strings.Builder
	for _, f := range frames {
		b.Write(f.Raw)
	}
	return b.String()
}

// chunkings splits in into pieces at the given cut points.
func chunkings(in string, rnd *rand.Rand) []string {
	var out []string
	for len(in) > 0 {
		n := 1 + rnd.Intn(len(in))
		if rnd.Intn(3) == 0 {
			n = 1 + rnd.Intn(3)
		}
		if n > len(in) {
			n = len(in)
		}
		out = append(out, in[:n])
		in = in[n:]
	}
	return out
}

func describe(frames []Frame) string {
	var b strings.Builder
	for _, f := range frames {
		fmt.Fprintf(&b, "[raw=%q ev=%q id=%q retry=%q data=%q c=%v d=%v t=%v]", f.Raw, f.Event, f.ID, f.Retry, f.Data, f.Comment, f.Done, f.HasTerminator)
	}
	return b.String()
}

// refTranslator implements Translator with the rules every Python OpenAI-chat-source translator shares: only data
// lines count, empty payload is a keep-alive, [DONE] terminates, bad JSON and non-objects are dropped, "choices": []
// is legal, content deltas are collected.
type refTranslator struct {
	content strings.Builder
	dropped int
	done    bool
	eof     bool
	failed  error
}

func (r *refTranslator) Frame(f Frame, emit func([]byte)) (bool, error) {
	for _, p := range f.Payloads() {
		if string(p) == "[DONE]" || string(p) == `"[DONE]"` {
			r.done = true
			emit([]byte("done"))
			return true, nil
		}
		var v map[string]any
		if err := json.Unmarshal(ToValidUTF8(p), &v); err != nil {
			r.dropped++ // logged and dropped; never turned into assistant text
			continue
		}
		choices, _ := v["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		ch, _ := choices[0].(map[string]any)
		delta, _ := ch["delta"].(map[string]any)
		if s, ok := delta["content"].(string); ok {
			r.content.WriteString(s)
		}
	}
	return false, nil
}
func (r *refTranslator) EOF(emit func([]byte))        { r.eof = true }
func (r *refTranslator) Fail(c error, _ func([]byte)) { r.failed = c }

var _ Translator = (*refTranslator)(nil)

func runRef(t *testing.T, chunks ...string) *refTranslator {
	t.Helper()
	s := &Scanner{}
	r := &refTranslator{}
	emit := func([]byte) {}
	var all []Frame
	for _, c := range chunks {
		fr, err := s.Feed([]byte(c))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, fr...)
	}
	all = append(all, s.Flush()...)
	stopped := false
	for _, f := range all {
		stop, err := r.Frame(f, emit)
		if err != nil {
			t.Fatal(err)
		}
		if stop {
			stopped = true
			break
		}
	}
	if !stopped {
		r.EOF(emit)
	}
	return r
}

func chunkJSON(content string) string {
	b, _ := json.Marshal(content)
	return `{"choices":[{"index":0,"delta":{"content":` + string(b) + `}}]}`
}

// TestC_STREAMING_012_LineRules covers every row of the SSE line-parsing rules.
func TestC_STREAMING_012_LineRules(t *testing.T) {
	t.Run("data with and without space, payload stripped", func(t *testing.T) {
		for _, in := range []string{"data: {\"a\":1}\n\n", "data:{\"a\":1}\n\n", "data:   {\"a\":1}  \n\n", "  data: {\"a\":1}\n\n", "data:\t{\"a\":1}\t\n\n"} {
			fr := feedAll(t, &Scanner{}, in)
			if len(fr) != 1 || string(fr[0].Data) != `{"a":1}` || !fr[0].HasTerminator || fr[0].Comment || fr[0].Done {
				t.Errorf("%q => %s", in, describe(fr))
			}
		}
	})
	t.Run("empty data is keep-alive not end of stream", func(t *testing.T) {
		fr := feedAll(t, &Scanner{}, "data:\n\ndata: \n\n"+"data: "+chunkJSON("x")+"\n\n")
		if len(fr) != 3 || fr[0].Data != nil || fr[0].Done || fr[1].Data != nil || fr[1].Done || len(fr[0].Payloads()) != 0 {
			t.Fatalf("%s", describe(fr))
		}
		r := runRef(t, "data:\n\n", "data: "+chunkJSON("x")+"\n\n", "data: [DONE]\n\n")
		if r.content.String() != "x" || !r.done {
			t.Errorf("content=%q done=%v", r.content.String(), r.done)
		}
	})
	t.Run("only literal [DONE] terminates (quoted form flagged)", func(t *testing.T) {
		fr := feedAll(t, &Scanner{}, "data: [DONE]\n\n", "data: \"[DONE]\"\n\n", "data: [DONE-ISH]\n\n", "data: {\"x\":\"[DONE]\"}\n\n", "data:[DONE]\r\n\r\n")
		got := []bool{}
		for _, f := range fr {
			got = append(got, f.Done)
		}
		if fmt.Sprint(got) != "[true true false false true]" {
			t.Fatalf("done flags %v: %s", got, describe(fr))
		}
	})
	t.Run("comments id retry event", func(t *testing.T) {
		in := ": keep\n\nid: 7\nretry: 1500\nevent: msg\ndata: {\"a\":1}\n\n: only a comment\n: two\n\nevent: ping\n\n"
		fr := feedAll(t, &Scanner{}, in)
		if len(fr) != 4 {
			t.Fatalf("%s", describe(fr))
		}
		if !fr[0].Comment || fr[0].Data != nil || fr[0].IsEmpty() {
			t.Errorf("comment frame: %s", describe(fr[:1]))
		}
		if fr[1].ID != "7" || fr[1].Retry != "1500" || fr[1].Event != "msg" || string(fr[1].Data) != `{"a":1}` || fr[1].Comment {
			t.Errorf("field frame: %s", describe(fr[1:2]))
		}
		if !fr[2].Comment || fr[3].Event != "ping" || fr[3].Data != nil || fr[3].Comment {
			t.Errorf("tail frames: %s", describe(fr[2:]))
		}
		if rawOf(fr) != in {
			t.Errorf("raw concat differs")
		}
	})
	t.Run("multi-line data", func(t *testing.T) {
		fr := feedAll(t, &Scanner{}, "data: a\ndata:b\ndata:\ndata:  c \n\n")
		if len(fr) != 1 || string(fr[0].Data) != "a\nb\nc" {
			t.Fatalf("%s", describe(fr))
		}
		ps := fr[0].Payloads()
		if len(ps) != 3 || string(ps[0]) != "a" || string(ps[1]) != "b" || string(ps[2]) != "c" {
			t.Fatalf("payloads %q", ps)
		}
	})
	t.Run("unknown lines ignored", func(t *testing.T) {
		fr := feedAll(t, &Scanner{}, "garbage line\ndata\nfoo: bar\nDATA: x\n\n")
		if len(fr) != 1 || !fr[0].IsEmpty() || fr[0].Comment {
			t.Fatalf("%s", describe(fr))
		}
	})
	t.Run("malformed json and non-object payloads are dropped by the translator", func(t *testing.T) {
		r := runRef(t, "data: {broken\n\n", "data: [1,2]\n\n", "data: 42\n\n", "data: event: content_block_stop\n\n", "data: "+chunkJSON("ok")+"\n\n", "data: [DONE]\n\n")
		if r.content.String() != "ok" || r.dropped != 4 {
			t.Errorf("content=%q dropped=%d", r.content.String(), r.dropped)
		}
	})
	t.Run("empty choices is legal", func(t *testing.T) {
		r := runRef(t, "data: {\"choices\":[]}\n\n", "data: {\"choices\":[],\"usage\":{\"total_tokens\":3}}\n\n", "data: "+chunkJSON("z")+"\n\n", "data: [DONE]\n\n")
		if r.content.String() != "z" || r.dropped != 0 {
			t.Errorf("content=%q dropped=%d", r.content.String(), r.dropped)
		}
	})
	t.Run("null content", func(t *testing.T) {
		r := runRef(t, "data: {\"choices\":[{\"delta\":{\"content\":null}}]}\n\n", "data: "+chunkJSON("n")+"\n\n", "data: [DONE]\n\n")
		if r.content.String() != "n" {
			t.Errorf("content=%q", r.content.String())
		}
	})
	t.Run("trailing partial frame without blank line is parsed at EOF through the same parser", func(t *testing.T) {
		s := &Scanner{}
		fr, err := s.Feed([]byte("data: " + chunkJSON("a") + "\n\ndata: " + chunkJSON("tail")))
		if err != nil || len(fr) != 1 {
			t.Fatalf("%v %s", err, describe(fr))
		}
		tail := s.Flush()
		if len(tail) != 1 || tail[0].HasTerminator || string(tail[0].Data) != chunkJSON("tail") {
			t.Fatalf("tail %s", describe(tail))
		}
		if len(s.Flush()) != 0 {
			t.Error("second Flush must be empty")
		}
		r := runRef(t, "data: "+chunkJSON("a")+"\n\n", "data: "+chunkJSON("tail"))
		if r.content.String() != "atail" || !r.eof {
			t.Errorf("content=%q eof=%v", r.content.String(), r.eof)
		}
		// terminated-by-single-newline tail as well
		tail2 := feedAll(t, &Scanner{}, "data: "+chunkJSON("t2")+"\n")
		if len(tail2) != 1 || tail2[0].HasTerminator || len(tail2[0].Payloads()) != 1 {
			t.Errorf("single newline tail: %s", describe(tail2))
		}
	})
	t.Run("multi-byte UTF-8 split across chunks", func(t *testing.T) {
		frame := "data: " + chunkJSON("héllo 日本語 😀 end") + "\n\n"
		raw := []byte(frame)
		for cut := 1; cut < len(raw); cut++ { // every possible single split point
			r := runRef(t, string(raw[:cut]), string(raw[cut:]))
			if r.content.String() != "héllo 日本語 😀 end" {
				t.Fatalf("cut %d: content=%q", cut, r.content.String())
			}
		}
		r := &refTranslator{}
		s := &Scanner{}
		for i := range raw { // byte at a time
			fr, _ := s.Feed(raw[i : i+1])
			for _, f := range fr {
				r.Frame(f, func([]byte) {})
			}
		}
		if r.content.String() != "héllo 日本語 😀 end" {
			t.Errorf("byte-at-a-time: %q", r.content.String())
		}
	})
	t.Run("invalid UTF-8 payload is replaced like Python decode", func(t *testing.T) {
		fr := feedAll(t, &Scanner{}, "data: {\"choices\":[{\"delta\":{\"content\":\"a\xe2\x82b\"}}]}\n\n")
		if len(fr) != 1 {
			t.Fatal(describe(fr))
		}
		if got := string(ToValidUTF8(fr[0].Data)); !strings.Contains(got, "a\uFFFDb") || strings.Contains(got, "\uFFFD\uFFFD") {
			t.Errorf("got %q", got)
		}
	})
}

// TestC_STREAMING_013_CRLFFraming: CRLF (and CR / mixed) framing streams incrementally and native bytes stay verbatim.
func TestC_STREAMING_013_CRLFFraming(t *testing.T) {
	wire := "data: " + chunkJSON("a") + "\r\n\r\ndata: " + chunkJSON("b") + "\r\n\r\ndata: [DONE]\r\n\r\n"
	t.Run("incremental: a frame is emitted at its own blank line, before EOF", func(t *testing.T) {
		s := &Scanner{}
		first := "data: " + chunkJSON("a") + "\r\n\r\n"
		fr, err := s.Feed([]byte(first))
		if err != nil || len(fr) != 1 || !fr[0].HasTerminator || string(fr[0].Data) != chunkJSON("a") {
			t.Fatalf("%v %s", err, describe(fr))
		}
		fr, _ = s.Feed([]byte("data: " + chunkJSON("b") + "\r\n"))
		if len(fr) != 0 {
			t.Fatalf("partial frame leaked: %s", describe(fr))
		}
		fr, _ = s.Feed([]byte("\r\n"))
		if len(fr) != 1 {
			t.Fatalf("second frame: %s", describe(fr))
		}
	})
	t.Run("native passthrough byte equality", func(t *testing.T) {
		for _, w := range []string{wire, strings.ReplaceAll(wire, "\r\n", "\r"), strings.ReplaceAll(wire, "\r\n", "\n\r\n"), ": c\r\n\r\ndata: x\n\r\r\n\n"} {
			for _, chunks := range [][]string{{w}, chunkings(w, rand.New(rand.NewSource(1)))} {
				if got := rawOf(feedAll(t, &Scanner{}, chunks...)); got != w {
					t.Fatalf("raw differs:\n got  %q\n want %q", got, w)
				}
			}
		}
	})
	t.Run("line endings", func(t *testing.T) {
		for name, nl := range map[string]string{"LF": "\n", "CRLF": "\r\n", "CR": "\r"} {
			in := "event: e" + nl + "data: x" + nl + nl + "data: y" + nl + nl
			fr := feedAll(t, &Scanner{}, in)
			if len(fr) != 2 || string(fr[0].Data) != "x" || fr[0].Event != "e" || string(fr[1].Data) != "y" {
				t.Errorf("%s: %s", name, describe(fr))
			}
		}
		fr := feedAll(t, &Scanner{}, "data: m\r\ndata: n\r\r\n\ndata: z\n\r\n")
		if len(fr) < 3 || string(fr[0].Data) != "m\nn" {
			t.Errorf("mixed: %s", describe(fr))
		}
	})
	t.Run("CR at a chunk end waits for a possible LF", func(t *testing.T) {
		s := &Scanner{}
		fr, _ := s.Feed([]byte("data: x\r\n\r"))
		if len(fr) != 0 {
			t.Fatalf("CR must be held: %s", describe(fr))
		}
		fr, _ = s.Feed([]byte("\n"))
		if len(fr) != 1 || fr[0].Raw[len(fr[0].Raw)-2] != '\r' {
			t.Fatalf("%s", describe(fr))
		}
		s2 := &Scanner{}
		s2.Feed([]byte("data: x\r\n\r"))
		tail := s2.Flush()
		if len(tail) != 1 || !tail[0].HasTerminator {
			t.Errorf("Flush must complete the held CR: %s", describe(tail))
		}
	})
}

// TestC_CONTRACT_018_AdapterFramingTable runs the framing table of the upstream SSE rules through a Translator.
func TestC_CONTRACT_018_AdapterFramingTable(t *testing.T) {
	cj := func(s string) string { return "data: " + chunkJSON(s) }
	cases := []struct {
		name   string
		chunks []string
		want   string
		done   bool
		eof    bool
		drops  int
	}{
		{"nospace", []string{"data:" + chunkJSON("a") + "\n\n", "data: [DONE]\n\n"}, "a", true, false, 0},
		{"keepalive", []string{"data:\n\n", cj("a") + "\n\n", "data:\n\n", "data: [DONE]\n\n"}, "a", true, false, 0},
		{"crlf", []string{cj("a") + "\r\n\r\n", cj("b") + "\r\n\r\n", "data: [DONE]\r\n\r\n"}, "ab", true, false, 0},
		{"comments", []string{": ping\n\n", "id: 1\nretry: 10\n" + cj("a") + "\n\n", ": c2\n", "event: x\n" + cj("b") + "\n\n", "data: [DONE]\n\n"}, "ab", true, false, 0},
		{"bytesplit", []string{cj("日")[:12], cj("日")[12:] + "\n\n", "data: [DONE]\n\n"}, "日", true, false, 0},
		{"emptychoices", []string{"data: {\"choices\":[]}\n\n", cj("a") + "\n\n", "data: [DONE]\n\n"}, "a", true, false, 0},
		{"nullcontent", []string{"data: {\"choices\":[{\"delta\":{\"content\":null}}]}\n\n", cj("a") + "\n\n", "data: [DONE]\n\n"}, "a", true, false, 0},
		{"noterminator", []string{cj("a") + "\n\n", cj("b")}, "ab", false, true, 0},
		{"badjson dropped", []string{"data: {nope\n\n", cj("a") + "\n\n", "data: [DONE]\n\n"}, "a", true, false, 1},
		{"unicode", []string{cj("héllo 😀") + "\n\n", "data: [DONE]\n\n"}, "héllo 😀", true, false, 0},
		{"no DONE but EOF", []string{cj("a") + "\n\n"}, "a", false, true, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := runRef(t, c.chunks...)
			if r.content.String() != c.want || r.done != c.done || r.eof != c.eof || r.dropped != c.drops {
				t.Errorf("content=%q done=%v eof=%v dropped=%d", r.content.String(), r.done, r.eof, r.dropped)
			}
		})
	}
}

// TestC_STREAMING_012_ChunkingProperty: any chunking of any corpus yields the same frames, and the concatenation of
// Frame.Raw equals the input.
func TestC_STREAMING_012_ChunkingProperty(t *testing.T) {
	corpus := []string{
		"data: a\n\ndata: b\n\n",
		"data: a\r\n\r\ndata: b\r\n\r\n: c\r\n\r\n",
		"data: a\rdata: b\r\rdata: c\r\r",
		"event: x\ndata: 1\ndata: 2\n\n\n\n\ndata: 3\n\n",
		"data: héllo 日本語 😀\n\n: tail comment\n",
		"\n\n\r\n\r\r\n\n",
		"data: x\n\r\n\r\n\ndata: y\r\r\n\ndata: z",
		"id: 1\r\nretry: 5\r\ndata: q\r\n\r\ndata: [DONE]\r\n\r\n",
		"\r", "\r\n", "\n", "x", "data:", "data: a\r",
	}
	rnd := rand.New(rand.NewSource(42))
	alphabet := []string{"data: ", "x", "\n", "\r", "\r\n", ":", " ", "é", "\n\n", "\r\n\r\n", "event: e", "id: 4", "[DONE]"}
	for i := 0; i < 300; i++ {
		var b strings.Builder
		for j, n := 0, 1+rnd.Intn(40); j < n; j++ {
			b.WriteString(alphabet[rnd.Intn(len(alphabet))])
		}
		corpus = append(corpus, b.String())
	}
	for _, in := range corpus {
		want := feedAll(t, &Scanner{}, in)
		if rawOf(want) != in {
			t.Fatalf("whole-input raw concat differs for %q: %q", in, rawOf(want))
		}
		wantD := describe(want)
		for k := 0; k < 12; k++ {
			got := feedAll(t, &Scanner{}, chunkings(in, rnd)...)
			if d := describe(got); d != wantD {
				t.Fatalf("chunking changed result for %q:\n got  %s\n want %s", in, d, wantD)
			}
		}
		var bb []string // byte at a time
		for i := 0; i < len(in); i++ {
			bb = append(bb, in[i:i+1])
		}
		if d := describe(feedAll(t, &Scanner{}, bb...)); d != wantD {
			t.Fatalf("byte-wise changed result for %q:\n got  %s\n want %s", in, d, wantD)
		}
	}
}

// TestC_STREAMING_012_NeverDropsFrames: 200k frames are all returned (the Go channel parser lost everything above 100),
// in one call and when fed in small pieces.
func TestC_STREAMING_012_NeverDropsFrames(t *testing.T) {
	const n = 200000
	var b bytes.Buffer
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "data: {\"i\":%d}\n\n", i)
	}
	in := b.Bytes()
	s := &Scanner{}
	fr, err := s.Feed(in)
	if err != nil || len(fr) != n {
		t.Fatalf("single Feed: %d frames, err=%v", len(fr), err)
	}
	for i, f := range fr {
		if string(f.Data) != fmt.Sprintf("{\"i\":%d}", i) {
			t.Fatalf("frame %d: %q", i, f.Data)
		}
	}
	if len(s.Flush()) != 0 {
		t.Fatal("unexpected tail")
	}
	s = &Scanner{}
	count := 0
	for off := 0; off < len(in); off += 4093 {
		end := off + 4093
		if end > len(in) {
			end = len(in)
		}
		fr, err := s.Feed(in[off:end])
		if err != nil {
			t.Fatal(err)
		}
		count += len(fr)
	}
	if count != n || len(s.Flush()) != 0 {
		t.Fatalf("chunked: %d frames", count)
	}
}

// TestC_STREAMING_012_FrameCeiling: an oversize frame is an error, never a silent drop, and earlier frames are kept.
func TestC_STREAMING_012_FrameCeiling(t *testing.T) {
	s := &Scanner{MaxFrame: 64}
	fr, err := s.Feed([]byte("data: ok\n\n" + "data: " + strings.Repeat("x", 100)))
	if !errors.Is(err, ErrFrameTooLarge) || len(fr) != 1 || string(fr[0].Data) != "ok" {
		t.Fatalf("err=%v frames=%s", err, describe(fr))
	}
	if _, err := s.Feed([]byte("data: y\n\n")); !errors.Is(err, ErrFrameTooLarge) || !errors.Is(s.Err(), ErrFrameTooLarge) {
		t.Fatalf("scanner must stay failed: %v", err)
	}
	if len(s.Flush()) != 0 {
		t.Error("failed scanner must not flush data")
	}
	// terminated but too large
	s = &Scanner{MaxFrame: 32}
	fr, err = s.Feed([]byte("data: " + strings.Repeat("y", 60) + "\n\n"))
	if !errors.Is(err, ErrFrameTooLarge) || len(fr) != 0 {
		t.Fatalf("terminated oversize: err=%v frames=%d", err, len(fr))
	}
	// growing across many small feeds hits the ceiling as soon as the carry exceeds it
	s = &Scanner{MaxFrame: 128}
	var gerr error
	for i := 0; i < 100 && gerr == nil; i++ {
		_, gerr = s.Feed([]byte("data: 0123456789"))
	}
	if !errors.Is(gerr, ErrFrameTooLarge) {
		t.Fatalf("growth: %v", gerr)
	}
	// exactly at the ceiling is fine
	s = &Scanner{MaxFrame: 12}
	fr, err = s.Feed([]byte("data: 12345\n\n"[:12]))
	if err != nil {
		t.Fatalf("at ceiling: %v", err)
	}
	_ = fr
	// the default ceiling admits large frames
	big := "data: " + strings.Repeat("z", 1<<20) + "\n\n"
	if fr := feedAll(t, &Scanner{}, big); len(fr) != 1 || len(fr[0].Data) != 1<<20 {
		t.Fatal("1 MiB frame must pass the default ceiling")
	}
}

// TestC_STREAMING_013_Boundary: heartbeats may only be written at a frame boundary.
func TestC_STREAMING_013_Boundary(t *testing.T) {
	var b Boundary
	if !b.AtBoundary() {
		t.Fatal("initial state must be a boundary")
	}
	steps := []struct {
		w    string
		want bool
	}{
		{"data: x", false}, {"\n", false}, {"\n", true}, {"data: y\r\n", false}, {"\r\n", true}, {"x", false}, {"\r", false}, {"\r", false},
		{"data", false}, {"\r\n\r", false}, {"\n", true}, {"a\n", false}, {"\n", true}, {": heartbeat\n\n", true}, {"d", false}, {"\r\n", false}, {"\n", true},
		{"\n", true},
		// compat.py endswith((b"\n\n", b"\r\n\r\n")): a half CRLF, a lone CR and a mixed tail are never boundaries
		{"x\r\n\r", false}, {"\n", true}, {"x\r", false}, {"x\n\r\n", false}, {"\r", false}, {"\n", true}, {"x\n", false}, {"\r\n\r\n", true},
		{"", true}, {"x", false}, {"", false},
	}
	for i, st := range steps {
		b.Write([]byte(st.w))
		if got := b.AtBoundary(); got != st.want {
			t.Fatalf("step %d after %q: AtBoundary=%v want %v", i, st.w, got, st.want)
		}
	}
	b.Reset()
	if !b.AtBoundary() {
		t.Error("Reset")
	}
	b.Observe([]byte("data: x\n\ndata: partial"))
	if b.AtBoundary() {
		t.Error("mid-frame is not a boundary")
	}
	// property: for any chunking AtBoundary equals Python's endswith on the last four bytes of the whole stream
	rnd := rand.New(rand.NewSource(9))
	alphabet := []string{"data: x", "\n", "\r", "\r\n", "\n\n", "\r\n\r\n", "a"}
	for i := 0; i < 500; i++ {
		var sb strings.Builder
		for j, n := 0, rnd.Intn(8); j < n; j++ {
			sb.WriteString(alphabet[rnd.Intn(len(alphabet))])
		}
		in := sb.String()
		var bd Boundary
		for _, c := range chunkings(in, rnd) {
			bd.Write([]byte(c))
		}
		want := in == "" || strings.HasSuffix(in, "\n\n") || strings.HasSuffix(in, "\r\n\r\n")
		if got := bd.AtBoundary(); got != want {
			t.Fatalf("%q: Boundary=%v, python rule says %v", in, got, want)
		}
	}
}

// TestC_STREAMING_012_ToValidUTF8 compares with Python bytes.decode('utf-8', 'replace') vectors.
func TestC_STREAMING_012_ToValidUTF8(t *testing.T) {
	raw, err := os.ReadFile("testdata/utf8_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vs []struct{ In, Out string }
	if err := json.Unmarshal(raw, &vs); err != nil {
		t.Fatal(err)
	}
	if len(vs) < 1000 {
		t.Fatalf("corpus %d", len(vs))
	}
	for i, v := range vs {
		in, _ := base64.StdEncoding.DecodeString(v.In)
		want, _ := base64.StdEncoding.DecodeString(v.Out)
		if got := ToValidUTF8(in); !bytes.Equal(got, want) {
			t.Fatalf("#%d %q: got %q want %q", i, in, got, want)
		}
	}
	valid := []byte("plain ascii é 日本")
	if got := ToValidUTF8(valid); &got[0] != &valid[0] {
		t.Error("valid input must be returned without copying")
	}
}

// TestNoGoroutinesNoChannels enforces the package rule (archlint R7 and the WP01 done-criteria) at test time.
func TestNoGoroutinesNoChannels(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		if len(af.Comments) == 0 || !strings.HasPrefix(af.Comments[0].Text(), "Parity:") {
			t.Errorf("%s: missing // Parity: header", f)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			switch n.(type) {
			case *ast.GoStmt, *ast.ChanType, *ast.SelectStmt, *ast.SendStmt:
				t.Errorf("%s: goroutine/channel construct at %s", f, fset.Position(n.Pos()))
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no files checked")
	}
}

// FuzzFeed: arbitrary bytes and split points never panic, raw concatenation equals the input, and chunking does not
// change the frames.
func FuzzFeed(f *testing.F) {
	for _, s := range []string{"data: a\n\n", "data: a\r\n\r\ndata: b", "\r", ": c\n\nid: 1\n\n", "data:\r\r\n\n", "é\xff\n\n"} {
		f.Add([]byte(s), uint8(3))
	}
	f.Fuzz(func(t *testing.T, in []byte, cut uint8) {
		whole := feedAll(t, &Scanner{}, string(in))
		if rawOf(whole) != string(in) {
			t.Fatalf("raw concat differs")
		}
		step := int(cut)%7 + 1
		var chunks []string
		for i := 0; i < len(in); i += step {
			e := i + step
			if e > len(in) {
				e = len(in)
			}
			chunks = append(chunks, string(in[i:e]))
		}
		if describe(feedAll(t, &Scanner{}, chunks...)) != describe(whole) {
			t.Fatalf("chunking changed frames for %q step %d", in, step)
		}
	})
}
