// Parity: tests for common/translations/think_tags.py; tests/test_think_tags.py | TRANSLATIONS-027, TRANSLATIONS-028
package messages

import (
	"math/rand"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestC_TRANSLATIONS_027_inline_extraction_and_trailing_closers(t *testing.T) {
	cases := []struct{ in, th, vis string }{
		{"<think>reason</think>answer", "reason", "answer"},
		{"<thinking>deep</thinking>visible", "deep", "visible"},
		{"  \n<think>  r  </think>  a  ", "r", "  a"},
		{"<think>never closed  ", "never closed", ""},
		{"<thinking>x</think>y", "x</think>y", ""}, // pair must match: </think> does not close <thinking>
		{"discusses <thinking> tags in prose", "", "discusses <thinking> tags in prose"},
		{"answer.</think>\n", "", "answer."},
		{"answer</think></thinking> </think>", "", "answer"},
		{"plain", "", "plain"},
		{"", "", ""},
		{"<think></think>only", "", "only"},
		{"<think>a</think>b</thinking>", "a", "b"},
	}
	for _, c := range cases {
		th, vis := ExtractInlineThinking(c.in)
		if th != c.th || vis != c.vis {
			t.Fatalf("ExtractInlineThinking(%q) = (%q,%q), want (%q,%q)", c.in, th, vis, c.th, c.vis)
		}
	}
	for in, want := range map[string]string{
		"answer.</think>\n": "answer.", "plain text": "plain text", "": "",
		"a</think>b</think>": "a</think>b", "x </thinking> </think> \n": "x", "</think>": "",
		" x</think> ": " x", // unicode whitespace is stripped like str.rstrip
	} {
		eqStr(t, StripTrailingThinkTags(in), want)
	}

	// NVIDIA extract_internal_reasoning
	ir := []struct{ in, r, c string }{
		{`{"content":"c","reasoning_content":"rc"}`, "rc", "c"},
		{`{"content":"c","reasoning":"rz"}`, "rz", "c"},
		{`{"content":"<think> r </think> c </think>"}`, "r", "c"},
		{`{"content":"  <thinking>r2</thinking>c2"}`, "r2", "c2"},
		{`{"content":"<think>unclosed"}`, "", "<think>unclosed"},
		{`{"content":[{"type":"text","text":"<think>a</think>"},{"type":"text","text":"b"}]}`, "a", "b"},
		{`{"content":null}`, "", ""},
		{`{}`, "", ""},
		{`{"content":"tail</think>"}`, "", "tail"},
		{`{"content":"c","reasoning_content":["not str"],"reasoning":"ignored"}`, "", "c"},
	}
	for _, c := range ir {
		r, content := ExtractInternalReasoning(mo(t, c.in))
		if r != c.r || content != c.c {
			t.Fatalf("ExtractInternalReasoning(%s) = (%q,%q), want (%q,%q)", c.in, r, content, c.r, c.c)
		}
	}
	if r, c := ExtractInternalReasoning(nil); r != "" || c != "" {
		t.Fatal("nil msg")
	}
	if !ContainsThinkTags("a </thinking>") || ContainsThinkTags("a < think >") {
		t.Fatal("ContainsThinkTags")
	}
}

// ports of tests/test_think_tags.py stream cases
func TestC_TRANSLATIONS_028_think_tag_stream_filter(t *testing.T) {
	type tc struct {
		name   string
		chunks []string
		th, tx string
	}
	prose := "Now I have a clear picture. 1. **The `<thinking>` tag issue**: the function is never called. This is why `<thinking>` and `</thinking>` tags appear in responses."
	cases := []tc{
		{"basic", []string{"<think>reasoning here</think>the answer"}, "reasoning here", "the answer"},
		{"split_across_chunks", []string{"<th", "ink>re", "ason", "ing</thi", "nk>ans", "wer"}, "reasoning", "answer"},
		{"family", []string{"<thinking>deep thoughts</thinking>visible"}, "deep thoughts", "visible"},
		{"trailing_stray", []string{"Let me check the providers directory.</think>\n"}, "", "Let me check the providers directory."},
		{"trailing_stray_split", []string{"prose.", "</thi", "nk>", "\n"}, "", "prose."},
		{"trailing_stray_multi", []string{"answer.</think></think>\n\n"}, "", "answer."},
		{"midtext_mention", []string{prose, " Final sentence.</think>\n"}, "", prose + " Final sentence."},
		{"midtext_closer_then_text", []string{"a </think> b"}, "", "a </think> b"},
		{"unclosed_thinking", []string{"<think>reasoning that never closes"}, "reasoning that never closes", ""},
		{"leading_whitespace_before_opener", []string{"\n\n<think>reason</think>answer"}, "reason", "answer"},
		{"no_reopen_midstream", []string{"first ", "mention of <think> here", " and </think> there"}, "", "first mention of <think> here and </think> there"},
		{"opener_prefix_then_text", []string{"<th", "e cat"}, "", "<the cat"},
		{"tag_in_thinking_quote", []string{"<think>quoted <thinking> inside</think>done"}, "quoted <thinking> inside", "done"},
		{"empty_chunks", []string{"", "<think>", "", "x", "</think>", "", "y"}, "x", "y"},
		{"closer_prefix_held_thinking", []string{"<think>ab</thi", "nking>c"}, "ab", "c"}, // </thi + nking> is a full </thinking> closer
		{"closer_prefix_not_closer", []string{"<think>ab</th", "ee>c</think>d"}, "ab</thee>c", "d"},
	}
	for _, c := range cases {
		th, tx := collectFilter(c.chunks)
		if th != c.th || tx != c.tx {
			t.Fatalf("%s: got (%q,%q) want (%q,%q)", c.name, th, tx, c.th, c.tx)
		}
	}

	// whitespace-only chunk at detect: nothing released, close drops it
	f := NewThinkTagStreamFilter()
	if out := f.Feed("\n"); len(out) != 0 {
		t.Fatalf("detect hold: %v", out)
	}
	if out := f.Close(); len(out) != 0 {
		t.Fatalf("close drops whitespace: %v", out)
	}

	// flush_tool_boundary strips the stray closer and releases nothing more
	f = NewThinkTagStreamFilter()
	out := f.Feed("prose.</think>")
	if len(out) != 1 || out[0].Text != "prose." || out[0].Kind != Text {
		t.Fatalf("feed: %v", out)
	}
	if out := f.FlushToolBoundary(); len(out) != 0 {
		t.Fatalf("flush: %v", out)
	}

	// in-thinking state and unclosed flush as thinking
	f = NewThinkTagStreamFilter()
	f.Feed("<think>abc</thi")
	if !f.InThinking() {
		t.Fatal("InThinking")
	}
	if out := f.FlushToolBoundary(); len(out) != 1 || out[0] != (Piece{Thinking, "</thi"}) {
		t.Fatalf("unclosed flush: %v", out)
	}

	// kinds are reported per piece: thinking first, then text
	f = NewThinkTagStreamFilter()
	got := f.Feed("<think>r</think>t")
	if len(got) != 2 || got[0] != (Piece{Thinking, "r"}) || got[1] != (Piece{Text, "t"}) {
		t.Fatalf("pieces: %v", got)
	}
}

// merged returns the pieces as (thinking, text) concatenations.
func runFilter(chunks []string) (string, string) { return collectFilter(chunks) }

var filterCorpus = []string{
	"<think>reasoning here</think>the answer",
	"<thinking>deep</thinking>visible </think>\n",
	"  \t\n<think>x</think>  y  ",
	"plain text with no tags at all",
	"prose.</think></think>\n\n",
	"a </think> b </thinking> c",
	"<think>never closed",
	"<think>a</thinking>b</think>c",
	"text <think> mid </think> end",
	"<think></think>",
	"</think>",
	"<thi",
	"<thinking",
	"<think>é世界</think>ünï 世界</think>",
	" <think>nbsp</think>x",
	"<think>r</think>   </think>  more</think>   \n",
	"x</thinking>   y</think>",
	"<think>line1\nline2</think>\n\nanswer\n",
}

// quirkyRun matches a closer followed (after optional whitespace) by the start of another closer. The reference releases
// a closer as a literal mid-text mention when the same chunk continues with a partial tag, so a chunk boundary inside a
// run of stray closers is NOT chunking-invariant in the original (pinned by TestC_TRANSLATIONS_028_stray_run_chunk_quirk).
var quirkyRun = regexp.MustCompile(`</think(?:ing)?>` + pySpaceClass + `*</`)

// The streaming contract: any chunking of the input yields the same thinking and text as the single chunk.
func TestC_TRANSLATIONS_028_chunking_invariance_property(t *testing.T) {
	for _, in := range filterCorpus {
		if quirkyRun.MatchString(in) {
			continue
		}
		wantTh, wantTx := runFilter([]string{in})
		// every two-way split at a rune boundary
		for i := 0; i <= len(in); i++ {
			if i < len(in) && !utf8.RuneStart(in[i]) {
				continue
			}
			th, tx := runFilter([]string{in[:i], in[i:]})
			if th != wantTh || tx != wantTx {
				t.Fatalf("split %d of %q: got (%q,%q) want (%q,%q)", i, in, th, tx, wantTh, wantTx)
			}
		}
		// every three-way split at a rune boundary (ASCII-dense corpus keeps this small)
		for i := 0; i <= len(in); i++ {
			if i < len(in) && !utf8.RuneStart(in[i]) {
				continue
			}
			for j := i; j <= len(in); j++ {
				if j < len(in) && !utf8.RuneStart(in[j]) {
					continue
				}
				th, tx := runFilter([]string{in[:i], in[i:j], in[j:]})
				if th != wantTh || tx != wantTx {
					t.Fatalf("split %d,%d of %q: got (%q,%q) want (%q,%q)", i, j, in, th, tx, wantTh, wantTx)
				}
			}
		}
		// one rune per chunk
		var per []string
		for _, r := range in {
			per = append(per, string(r))
		}
		if th, tx := runFilter(per); th != wantTh || tx != wantTx {
			t.Fatalf("per-rune %q: got (%q,%q) want (%q,%q)", in, th, tx, wantTh, wantTx)
		}
	}
	// random chunkings of random tag soups
	rng := rand.New(rand.NewSource(28))
	atoms := []string{"<think>", "</think>", "<thinking>", "</thinking>", "a", "bc", " ", "\n", "<", "</", "think", ">", "é", "text", "<thi", "nk>"}
	for n := 0; n < 3000; n++ {
		var b strings.Builder
		for k := rng.Intn(12); k >= 0; k-- {
			b.WriteString(atoms[rng.Intn(len(atoms))])
		}
		in := b.String()
		if quirkyRun.MatchString(in) {
			continue
		}
		wantTh, wantTx := runFilter([]string{in})
		var chunks []string
		rest := in
		for len(rest) > 0 {
			cut := 1 + rng.Intn(len(rest))
			for cut < len(rest) && !utf8.RuneStart(rest[cut]) {
				cut++
			}
			chunks = append(chunks, rest[:cut])
			rest = rest[cut:]
		}
		if th, tx := runFilter(chunks); th != wantTh || tx != wantTx {
			t.Fatalf("chunks %q of %q: got (%q,%q) want (%q,%q)", chunks, in, th, tx, wantTh, wantTx)
		}
	}
}

func FuzzThinkTagStreamFilterSplits(f *testing.F) {
	for _, s := range filterCorpus {
		f.Add(s, uint8(3))
	}
	f.Fuzz(func(t *testing.T, in string, step uint8) {
		if !utf8.ValidString(in) {
			t.Skip()
		}
		if quirkyRun.MatchString(in) {
			t.Skip()
		}
		wantTh, wantTx := runFilter([]string{in})
		n := int(step%7) + 1
		var chunks []string
		rest := in
		for len(rest) > 0 {
			cut := n
			if cut > len(rest) {
				cut = len(rest)
			}
			for cut < len(rest) && !utf8.RuneStart(rest[cut]) {
				cut++
			}
			chunks = append(chunks, rest[:cut])
			rest = rest[cut:]
		}
		if th, tx := runFilter(chunks); th != wantTh || tx != wantTx {
			t.Fatalf("chunks %q: got (%q,%q) want (%q,%q)", chunks, th, tx, wantTh, wantTx)
		}
	})
}

// Pinned reference quirk: "prose.</think></think>\n\n" cut inside the second closer releases the first closer as a
// literal mention (the chunk that carries it also carries the start of another tag, so it is not a trailing run yet).
func TestC_TRANSLATIONS_028_stray_run_chunk_quirk(t *testing.T) {
	_, tx := collectFilter([]string{"prose.</think></think>\n\n"})
	eqStr(t, tx, "prose.")
	_, tx = collectFilter([]string{"prose.</think><", "/think>\n\n"})
	eqStr(t, tx, "prose.</think>")
}
