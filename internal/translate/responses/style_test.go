// Parity: nvidia-python/src/responses_compat.py:605-607,630-640; common/compat.py:366-369; openrouter/src/main.py:1814-1816; nous/src/main.py:2262-2265,2272-2274 | TRANSLATIONS-052, STREAMING-029
package responses

import (
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

func TestC_TRANSLATIONS_052_StyleTable(t *testing.T) {
	want := map[Style]StyleSpec{
		StyleCompat:     {Name: "compat", EventLine: true, SequenceNumber: true, Completed: UsageZero},
		StyleNvidia:     {Name: "nvidia", EventLine: false, SequenceNumber: true, Completed: UsagePopulated, InProgressFull: true},
		StyleOpenRouter: {Name: "openrouter", EventLine: true, SequenceNumber: false, Completed: UsageAbsent},
		StyleNous:       {Name: "nous", EventLine: true, SequenceNumber: true, EnsureASCII: true, Completed: UsagePopulated, FixedMessageID: "msg-1"},
	}
	for s, w := range want {
		g := s.Spec()
		if g.Name != w.Name || g.EventLine != w.EventLine || g.SequenceNumber != w.SequenceNumber || g.EnsureASCII != w.EnsureASCII ||
			g.Completed != w.Completed || g.InProgressFull != w.InProgressFull || g.FixedMessageID != w.FixedMessageID {
			t.Fatalf("%s: spec = %+v want %+v", w.Name, g, w)
		}
	}
	// Annotations: every style but Nous (no "annotations" in output_text parts); reasoning id prefix: Nous rsn-, others rsn_.
	for _, s := range Styles() {
		g := s.Spec()
		if g.Annotations == (s == StyleNous) {
			t.Fatalf("%s: annotations = %v", g.Name, g.Annotations)
		}
		wantPrefix := "rsn_"
		if s == StyleNous {
			wantPrefix = "rsn-"
		}
		if g.ReasoningIDPrefix != wantPrefix {
			t.Fatalf("%s: reasoning prefix = %q", g.Name, g.ReasoningIDPrefix)
		}
	}
	if len(Styles()) != 4 {
		t.Fatal("four frame formats")
	}
	if Style(99).Spec().Name != "compat" {
		t.Fatal("unknown style falls back to compat")
	}
	if DoneFrame != "data: [DONE]\n\n" {
		t.Fatalf("done frame = %q", DoneFrame)
	}
}

func TestC_TRANSLATIONS_052_FramerBytesPerStyle(t *testing.T) {
	fields := func() *jsonedit.Obj {
		return obj("item_id", "msg_1", "output_index", 0, "delta", "h\u00e9 \u754c")
	}
	cases := []struct {
		style Style
		first string
		next  string
	}{
		{StyleCompat,
			"event: response.output_text.delta\ndata: {\"type\": \"response.output_text.delta\", \"sequence_number\": 1, \"item_id\": \"msg_1\", \"output_index\": 0, \"delta\": \"h\u00e9 \u754c\"}\n\n",
			"event: response.output_text.delta\ndata: {\"type\": \"response.output_text.delta\", \"sequence_number\": 2, \"item_id\": \"msg_1\", \"output_index\": 0, \"delta\": \"h\u00e9 \u754c\"}\n\n"},
		{StyleNvidia,
			"data: {\"type\": \"response.output_text.delta\", \"sequence_number\": 1, \"item_id\": \"msg_1\", \"output_index\": 0, \"delta\": \"h\u00e9 \u754c\"}\n\n",
			"data: {\"type\": \"response.output_text.delta\", \"sequence_number\": 2, \"item_id\": \"msg_1\", \"output_index\": 0, \"delta\": \"h\u00e9 \u754c\"}\n\n"},
		{StyleOpenRouter,
			"event: response.output_text.delta\ndata: {\"type\": \"response.output_text.delta\", \"item_id\": \"msg_1\", \"output_index\": 0, \"delta\": \"h\u00e9 \u754c\"}\n\n",
			"event: response.output_text.delta\ndata: {\"type\": \"response.output_text.delta\", \"item_id\": \"msg_1\", \"output_index\": 0, \"delta\": \"h\u00e9 \u754c\"}\n\n"},
		{StyleNous,
			"event: response.output_text.delta\ndata: {\"type\": \"response.output_text.delta\", \"sequence_number\": 1, \"item_id\": \"msg_1\", \"output_index\": 0, \"delta\": \"h\\u00e9 \\u754c\"}\n\n",
			"event: response.output_text.delta\ndata: {\"type\": \"response.output_text.delta\", \"sequence_number\": 2, \"item_id\": \"msg_1\", \"output_index\": 0, \"delta\": \"h\\u00e9 \\u754c\"}\n\n"},
	}
	for _, c := range cases {
		f := NewFramer(c.style)
		if got := string(f.Frame("response.output_text.delta", fields())); got != c.first {
			t.Fatalf("%s: first frame\n got: %q\nwant: %q", c.style.Spec().Name, got, c.first)
		}
		if got := string(f.Frame("response.output_text.delta", fields())); got != c.next {
			t.Fatalf("%s: second frame\n got: %q\nwant: %q", c.style.Spec().Name, got, c.next)
		}
		wantSeq := 2
		if !c.style.Spec().SequenceNumber {
			wantSeq = 0
		}
		if f.Seq() != wantSeq {
			t.Fatalf("%s: seq = %d want %d", c.style.Spec().Name, f.Seq(), wantSeq)
		}
	}
	// A frame without fields still carries type (and sequence_number).
	if got := string(NewFramer(StyleNvidia).Frame("response.in_progress", nil)); got != "data: {\"type\": \"response.in_progress\", \"sequence_number\": 1}\n\n" {
		t.Fatalf("empty fields: %q", got)
	}
}

// The adapter streams of every style begin with the same four opening events in the same order, differing only in the
// format of each frame; sequence numbers count per Framer (per stream), so two streams never share a counter.
func TestC_TRANSLATIONS_052_SequenceIsPerStream(t *testing.T) {
	a, b := NewFramer(StyleCompat), NewFramer(StyleCompat)
	a.Frame("x", nil)
	a.Frame("x", nil)
	if got := string(b.Frame("x", nil)); !strings.Contains(got, `"sequence_number": 1`) {
		t.Fatalf("second stream must start at 1: %q", got)
	}
}
