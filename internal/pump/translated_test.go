// Parity: common/compat.py:270-338, nous/src/main.py:1768-1946, openrouter/src/main.py:1329-1371,3153-3190, tests/test_streaming_response_cleanup.py:63-80 | STREAMING-003, STREAMING-038, STREAMING-039, STREAMING-040, STREAMING-008, CONTRACT-020, CONTRACT-021
package pump

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/sse"
	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

// TestC_STREAMING_003_translated_one_write_per_emit: every slice a translator emits is one wire write followed by
// one flush (whole frames, never half an event), whatever the upstream chunking; a translator emitting nothing
// writes nothing.
func TestC_STREAMING_003_translated_one_write_per_emit(t *testing.T) {
	wire := "event: a\ndata: {\"n\":1}\n\ndata: {\"n\":2}\n\n: c\n\ndata: tail"
	for _, size := range []int{1, 2, 5, 11, len(wire)} {
		rec := newRecW()
		st := &stubTx{echo: true, onEOF: "event: done\ndata: {}\n\n"}
		out, err := Translated(hw(rec), 200, nil, newChunkSrc(nil, splitChunks(wire, size)...).Source(), st, Opts{})
		if err != nil || out.End != EndEOF {
			t.Fatalf("size %d: %v %+v", size, err, out)
		}
		frames, eof, fail := st.counts()
		if frames != 4 || eof != 1 || fail != 0 {
			t.Fatalf("size %d: frames %d eof %d fail %d", size, frames, eof, fail)
		}
		// every frame is whole (4 frames + the EOF terminal), so exactly 5 writes, each followed by a flush
		if ops := rec.opString(); ops != "HF"+strings.Repeat("WF", 5) {
			t.Fatalf("size %d: ops %q", size, ops)
		}
		if got := string(rec.body()); got != wire+"event: done\ndata: {}\n\n" {
			t.Fatalf("size %d: body %q", size, got)
		}
		// the tail frame is offered with HasTerminator=false and the other frames with true
		for i, f := range st.frames {
			if f.HasTerminator != (i != 3) {
				t.Fatalf("size %d: frame %d HasTerminator %v", size, i, f.HasTerminator)
			}
		}
	}
	rec := newRecW()
	if _, err := Translated(hw(rec), 200, nil, newChunkSrc(nil, "data: x\n\n").Source(), &stubTx{}, Opts{}); err != nil {
		t.Fatal(err)
	}
	if rec.nWrites() != 0 || rec.opString() != "HF" {
		t.Fatalf("translator that emits nothing wrote %q", rec.opString())
	}
}

// TestC_STREAMING_039_translated_invoked_exactly_once: Frame is called once per frame in order, and exactly one of
// stop, EOF and Fail ends the stream (each invoked at most once); stop halts reading.
func TestC_STREAMING_039_translated_invoked_exactly_once(t *testing.T) {
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })

	t.Run("eof_once", func(t *testing.T) {
		st := &stubTx{}
		if _, err := Translated(hw(newRecW()), 200, nil, newChunkSrc(nil, "data: 1\n\ndata: 2\n\n").Source(), st, Opts{}); err != nil {
			t.Fatal(err)
		}
		if f, e, x := st.counts(); f != 2 || e != 1 || x != 0 {
			t.Fatalf("frame/eof/fail = %d/%d/%d", f, e, x)
		}
	})
	t.Run("stop_halts_reading", func(t *testing.T) {
		// an upstream that never ends: stop after the first frame must return without EOF/Fail and release it
		p := newPipeSrc()
		st := &stubTx{echo: true, stopAt: 1}
		rec := newRecW()
		var out Outcome
		var err error
		var c counted
		wait := runAsync(func() { out, err = Translated(hw(rec), 200, nil, c.wrap(p.Source()), st, Opts{}) })
		_ = p.Write("data: first\n\ndata: second\n\n")
		wait(t)
		if err != nil || out.End != EndStopped {
			t.Fatalf("%v %+v", err, out)
		}
		if f, e, x := st.counts(); f != 1 || e != 0 || x != 0 {
			t.Fatalf("frame/eof/fail = %d/%d/%d (second frame must not be processed)", f, e, x)
		}
		if got := string(rec.body()); got != "data: first\n\n" {
			t.Fatalf("body %q", got)
		}
		c.assertOnce(t, "stop")
	})
	t.Run("stop_on_tail_frame", func(t *testing.T) {
		st := &stubTx{echo: true, stopAt: 2}
		out, err := Translated(hw(newRecW()), 200, nil, newChunkSrc(nil, "data: 1\n\ndata: 2").Source(), st, Opts{})
		if err != nil || out.End != EndStopped {
			t.Fatalf("%v %+v", err, out)
		}
		if _, e, x := st.counts(); e != 0 || x != 0 {
			t.Fatalf("eof %d fail %d after a stop on the tail frame", e, x)
		}
	})
	t.Run("translator_error_fails_once", func(t *testing.T) {
		st := &stubTx{errAt: 2, onFail: "event: error\ndata: {}\n\n"}
		rec := newRecW()
		out, err := Translated(hw(rec), 200, nil, newChunkSrc(nil, "data: 1\n\ndata: 2\n\ndata: 3\n\n").Source(), st, Opts{})
		if err == nil || !strings.Contains(err.Error(), "stub translate error") || out.End != EndTranslator {
			t.Fatalf("%v %+v", err, out)
		}
		if f, e, x := st.counts(); f != 2 || e != 0 || x != 1 {
			t.Fatalf("frame/eof/fail = %d/%d/%d", f, e, x)
		}
		if st.cause == nil || st.cause.Error() != "stub translate error" {
			t.Fatalf("cause %v", st.cause)
		}
		if string(rec.body()) != "event: error\ndata: {}\n\n" {
			t.Fatalf("body %q", rec.body())
		}
	})
	t.Run("oversize_frame_fails", func(t *testing.T) {
		st := &stubTx{onFail: "E"}
		rec := newRecW()
		out, err := Translated(hw(rec), 200, nil, newChunkSrc(nil, "data: "+strings.Repeat("x", 300)+"\n\n").Source(), st, Opts{MaxFrame: 64})
		if !errors.Is(err, sse.ErrFrameTooLarge) || out.End != EndTranslator {
			t.Fatalf("%v %+v", err, out)
		}
		if f, e, x := st.counts(); f != 0 || e != 0 || x != 1 || !errors.Is(st.cause, sse.ErrFrameTooLarge) {
			t.Fatalf("frame/eof/fail = %d/%d/%d cause %v", f, e, x, st.cause)
		}
	})
	t.Run("upstream_failure_flushes_tail_then_fails", func(t *testing.T) {
		boom := errors.New("connection reset")
		st := &stubTx{echo: true, onFail: "event: error\n\n"}
		rec := newRecW()
		out, err := Translated(hw(rec), 200, nil, newChunkSrc(boom, "data: 1\n\ndata: part").Source(), st, Opts{})
		if !errors.Is(err, ErrUpstreamMidBody) || !errors.Is(err, boom) || out.End != EndUpstream {
			t.Fatalf("%v %+v", err, out)
		}
		if f, e, x := st.counts(); f != 2 || e != 0 || x != 1 || !errors.Is(st.cause, boom) {
			t.Fatalf("frame/eof/fail = %d/%d/%d cause %v", f, e, x, st.cause)
		}
		// the truncated tail is offered to Frame before the per-surface error terminal
		if got := string(rec.body()); got != "data: 1\n\ndata: partevent: error\n\n" {
			t.Fatalf("body %q", got)
		}
	})
	t.Run("ctx_cancel_fails_once_returns_client_gone", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		s := newSlowSrc()
		st := &stubTx{}
		var out Outcome
		var err error
		wait := runAsync(func() { out, err = Translated(hw(newRecW()), 200, nil, s.Source(), st, Opts{Ctx: ctx}) })
		waitFor(t, "pending read", func() bool { return s.nReads() == 1 })
		cancel()
		wait(t)
		if !errors.Is(err, ErrClientGone) || out.End != EndClientGone {
			t.Fatalf("%v %+v", err, out)
		}
		if f, e, x := st.counts(); f != 0 || e != 0 || x != 1 || !errors.Is(st.cause, context.Canceled) {
			t.Fatalf("frame/eof/fail = %d/%d/%d cause %v", f, e, x, st.cause)
		}
	})
}

// TestC_STREAMING_039_translated_chunking_invariant: the frames a translator sees (and the bytes an echo translator
// produces) do not depend on how the upstream was chunked.
func TestC_STREAMING_039_translated_chunking_invariant(t *testing.T) {
	wire := "event: x\r\ndata: {\"a\":1}\r\n\r\ndata: p\ndata: q\n\n: hello\n\nid: 3\nretry: 9\ndata: [DONE]\n\ndata: tail"
	run := func(chunks []string) (string, []string) {
		st := &stubTx{echo: true}
		rec := newRecW()
		if _, err := Translated(hw(rec), 200, nil, newChunkSrc(nil, chunks...).Source(), st, Opts{}); err != nil {
			t.Fatal(err)
		}
		var evs []string
		for _, f := range st.frames {
			evs = append(evs, f.Event+"|"+string(f.Data)+"|"+f.ID+"|"+f.Retry)
		}
		return string(rec.body()), evs
	}
	wantBody, wantEv := run([]string{wire})
	if wantBody != wire {
		t.Fatalf("echo changed bytes: %q", wantBody)
	}
	for k := 1; k < len(wire); k++ {
		b, ev := run([]string{wire[:k], wire[k:]})
		if b != wantBody || strings.Join(ev, "\n") != strings.Join(wantEv, "\n") {
			t.Fatalf("split@%d changed the result", k)
		}
	}
	for _, size := range []int{1, 3, 7} {
		b, ev := run(splitChunks(wire, size))
		if b != wantBody || strings.Join(ev, "\n") != strings.Join(wantEv, "\n") {
			t.Fatalf("size %d changed the result", size)
		}
	}
}

// TestC_STREAMING_008_translated_heartbeat_every_tick: the OpenRouter translated paths write a heartbeat on every
// idle tick with no boundary check, and the idle logic never reaches the translator.
func TestC_STREAMING_008_translated_heartbeat_every_tick(t *testing.T) {
	src := newPipeSrc()
	rec := newRecW()
	clk := newFakeClock()
	st := &stubTx{echo: true}
	var out Outcome
	var err error
	wait := runAsync(func() {
		out, err = Translated(hw(rec), 200, nil, src.Source(), st, Opts{Heartbeat: HeartbeatEveryTick, Interval: 5 * time.Second, Clock: clk})
	})
	t.Cleanup(func() { _ = src.pr.Close() })
	_ = src.Write("data: {\"half\":")                                      // mid-frame: nothing reaches the translator yet
	waitFor(t, "chunk handled", func() bool { return clk.resets(0) >= 1 }) // the chunk re-armed the idle timer
	clk.tick(t, 5*time.Second)
	waitFor(t, "heartbeat", func() bool { return strings.Count(string(rec.body()), HeartbeatComment) == 1 })
	clk.tick(t, 5*time.Second)
	waitFor(t, "second heartbeat", func() bool { return strings.Count(string(rec.body()), HeartbeatComment) == 2 })
	_ = src.Write("1}\n\n")
	waitFor(t, "frame", func() bool { return strings.HasSuffix(string(rec.body()), "data: {\"half\":1}\n\n") })
	src.End()
	wait(t)
	if err != nil || out.Heartbeats != 2 {
		t.Fatalf("%v %+v", err, out)
	}
	if f, _, _ := st.counts(); f != 1 {
		t.Fatalf("translator saw %d frames", f)
	}
	if got := string(rec.body()); got != strings.Repeat(HeartbeatComment, 2)+"data: {\"half\":1}\n\n" {
		t.Fatalf("body %q", got)
	}
}

// TestC_CONTRACT_021_translator_owns_terminals: the pump writes no terminal of its own. An upstream that ends with
// no terminator produces exactly what the translator's EOF emits; a translator that emits nothing leaves the stream
// as it is; nothing is written after the stream ended.
func TestC_CONTRACT_021_translator_owns_terminals(t *testing.T) {
	for _, tc := range []struct{ onEOF, want string }{
		{"", "data: 1\n\n"},
		{"data: END\n\n", "data: 1\n\ndata: END\n\n"},
	} {
		rec := newRecW()
		if _, err := Translated(hw(rec), 200, nil, newChunkSrc(nil, "data: 1\n\n").Source(), &stubTx{echo: true, onEOF: tc.onEOF}, Opts{}); err != nil {
			t.Fatal(err)
		}
		if got := string(rec.body()); got != tc.want {
			t.Fatalf("body %q want %q", got, tc.want)
		}
	}
	// "[DONE]data: [DONE]" cannot be produced by the pump: an unterminated upstream [DONE] tail reaches the
	// translator as a frame (HasTerminator false) and only the translator decides what is written.
	st := &stubTx{}
	rec := newRecW()
	if _, err := Translated(hw(rec), 200, nil, newChunkSrc(nil, "data: [DONE]").Source(), st, Opts{}); err != nil {
		t.Fatal(err)
	}
	if len(st.frames) != 1 || !st.frames[0].Done || st.frames[0].HasTerminator || rec.nWrites() != 0 {
		t.Fatalf("frames %+v writes %d", st.frames, rec.nWrites())
	}
}
