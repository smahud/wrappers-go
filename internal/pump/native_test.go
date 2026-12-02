// Parity: tests/test_active_native_passthrough.py:224-241,381-397, tests/test_sse_streaming_regressions.py:292-331, tests/test_streaming_response_cleanup.py:63-80, tests/e2e_runtime/mock_upstream.py (nofinish, noterminator, midstream_error, abrupt) | STREAMING-003, STREAMING-014, STREAMING-015, CONTRACT-021
package pump

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/testkit/fault"
	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

// nativeCorpus are the torture wires of STREAMING-014: everything a native relay must keep exactly.
var nativeCorpus = []struct{ name, wire string }{
	{"comments", ": hello\n\ndata: {\"a\":1}\n\n: trailing comment\n\n"},
	{"crlf", "data: {\"a\":1}\r\n\r\ndata: {\"b\":2}\r\n\r\n"},
	{"cr_only", "data: x\r\rdata: y\r\r"},
	{"mixed_endings", "data: a\n\r\ndata: b\r\n\n"},
	{"id_retry", "id: 7\nretry: 1500\nevent: ping\ndata: 1\n\n"},
	{"multiline_data", "data: a\ndata: b\ndata: c\n\n"},
	{"unknown_event", "event: future.event.type\ndata: {\"k\":[1,2,3],\"big\":12345678901234567890}\n\n"},
	{"unterminated_done", "data: {\"x\":1}\n\ndata: [DONE]"},
	{"terminated_done", "data: {\"x\":1}\n\ndata: [DONE]\n\n"},
	{"literal_done_in_json", "data: {\"choices\":[{\"delta\":{\"content\":\"literal [DONE] text\"}}]}\n\n"},
	{"no_terminator", "data: {\"x\":1}\n\n"},
	{"midstream_error_frame", "data: {\"x\":1}\n\ndata: {\"error\":{\"message\":\"boom\",\"type\":\"server_error\"}}\n\n"},
	{"keepalive_empty_data", "data:\n\ndata: x\n\n"},
	{"unicode", "data: {\"t\":\"héllo \\u00e9 \U0001F600\"}\n\n"},
	{"partial_last_line", "data: {\"x\":1}\n\ndata: {\"y\":"},
	{"no_final_newline_comment", ": only a comment"},
}

func runNative(t *testing.T, chunks []string, o Opts) (*recW, Outcome, error, *chunkSrc) {
	t.Helper()
	rec := newRecW()
	cs := newChunkSrc(nil, chunks...)
	out, err := Native(hw(rec), 200, nil, cs.Source(), o)
	return rec, out, err, cs
}

// TestC_STREAMING_014_native_passthrough_byte_exact: every fixture, split at every byte offset and at 1/7/whole
// chunking, comes out byte for byte with nothing appended and nothing re-framed.
func TestC_STREAMING_014_native_passthrough_byte_exact(t *testing.T) {
	for _, fx := range nativeCorpus {
		fx := fx
		t.Run(fx.name, func(t *testing.T) {
			check := func(label string, chunks []string) {
				rec, out, err, cs := runNative(t, chunks, Opts{})
				if err != nil {
					t.Fatalf("%s: err %v", label, err)
				}
				if got := string(rec.body()); got != fx.wire {
					t.Fatalf("%s: output %q != upstream %q", label, got, fx.wire)
				}
				if out.End != EndEOF || out.BytesOut != int64(len(fx.wire)) || out.BytesIn != int64(len(fx.wire)) {
					t.Fatalf("%s: outcome %+v", label, out)
				}
				if cs.nClose() != 1 {
					t.Fatalf("%s: source closed %d times", label, cs.nClose())
				}
				// STREAMING-003: the chunk boundaries are the upstream's, one write + one flush per chunk
				var want [][]byte
				for _, c := range chunks {
					want = append(want, []byte(c))
				}
				got := rec.writeList()
				if len(got) != len(want) {
					t.Fatalf("%s: %d writes for %d chunks", label, len(got), len(want))
				}
				for i := range got {
					if string(got[i]) != string(want[i]) {
						t.Fatalf("%s: write %d = %q want %q", label, i, got[i], want[i])
					}
				}
				if ops := rec.opString(); ops != "HF"+strings.Repeat("WF", len(chunks)) {
					t.Fatalf("%s: ops %q", label, ops)
				}
			}
			for k := 0; k <= len(fx.wire); k++ {
				var chunks []string
				for _, p := range []string{fx.wire[:k], fx.wire[k:]} {
					if p != "" {
						chunks = append(chunks, p)
					}
				}
				check(fmt.Sprintf("split@%d", k), chunks)
			}
			for _, size := range []int{1, 7, len(fx.wire) + 1} {
				check(fmt.Sprintf("size%d", size), splitChunks(fx.wire, size))
			}
		})
	}
}

// TestC_STREAMING_003_one_write_per_chunk: one wire write and one flush per upstream chunk, empty reads produce no
// write, and the head is flushed before the first body byte.
func TestC_STREAMING_003_one_write_per_chunk(t *testing.T) {
	chunks := []string{"event: a\n", "data: {}\n\n", "x", "\n\n"}
	rec, _, err, _ := runNative(t, chunks, Opts{})
	if err != nil {
		t.Fatal(err)
	}
	if ops := rec.opString(); ops != "HFWFWFWFWF" {
		t.Fatalf("ops %q", ops)
	}
	// An upstream with no body at all still commits the head and flushes it (Starlette sends the start message).
	rec = newRecW()
	out, err := Native(hw(rec), 200, nil, newChunkSrc(nil).Source(), Opts{})
	if err != nil || out.End != EndEOF || rec.opString() != "HF" || rec.statusCode() != 200 {
		t.Fatalf("empty body: %v %+v ops=%q", err, out, rec.opString())
	}
}

// TestC_STREAMING_014_no_terminator_invented: nofinish, noterminator and midstream_error wires end exactly where
// the upstream ends; a frame without its blank line is not completed and no terminal is appended.
func TestC_STREAMING_014_no_terminator_invented(t *testing.T) {
	for _, wire := range []string{
		"data: {\"id\":\"c\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n", // nofinish: no finish_reason, no terminator
		"data: [DONE]", // noterminator: literal without blank line
		"data: {\"error\":{\"message\":\"upstream exploded\"}}\n\n", // midstream_error frame, then the upstream just ends
	} {
		rec, out, err, _ := runNative(t, splitChunks(wire, 5), Opts{})
		if err != nil || out.End != EndEOF {
			t.Fatalf("%v %+v", err, out)
		}
		if got := string(rec.body()); got != wire {
			t.Fatalf("appended or altered bytes: %q vs %q", got, wire)
		}
	}
}

// TestC_CONTRACT_021_done_never_doubled: an upstream terminator that lacks its blank line is never followed by a
// pump-written one ("[DONE]data: [DONE]" cannot happen), and nothing is written after the stream ended.
func TestC_CONTRACT_021_done_never_doubled(t *testing.T) {
	wire := "data: {\"x\":1}\n\ndata: [DONE]"
	rec, _, err, _ := runNative(t, []string{wire}, Opts{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(rec.body()); got != wire || strings.Count(got, "[DONE]") != 1 {
		t.Fatalf("output %q", got)
	}
}

// TestC_STREAMING_015_midbody_failure_aborts_connection: after the first byte an upstream read failure tears the
// connection down: the client receives the upstream bytes and then a truncated chunked body (no terminal, no
// error event), and the source is released exactly once before the abort.
func TestC_STREAMING_015_midbody_failure_aborts_connection(t *testing.T) {
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })
	var closes, finishes int32
	var finished Outcome
	var finishedErr error
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		cs := newChunkSrc(errors.New("connection reset by peer"), "data: {\"a\":1}\n\n", "data: {\"b\":")
		src := cs.Source()
		inner := src.Close
		src.Close = func() { atomic.AddInt32(&closes, 1); inner() }
		_, _ = Native(httpx.NewWriter(rw), 200, nil, src, Opts{Ctx: r.Context(), OnFinish: func(o Outcome, err error) {
			atomic.AddInt32(&finishes, 1)
			mu.Lock()
			finished, finishedErr = o, err
			mu.Unlock()
		}})
		t.Error("Native returned instead of aborting the connection")
	}))
	t.Cleanup(srv.Close)

	resp, err := (fault.Client{Addr: srv.Listener.Addr().String()}).Do("GET", "/", nil, nil, fault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != 200 {
		t.Fatalf("status %d", resp.Status)
	}
	if resp.TruncatedErr == nil {
		t.Fatalf("client saw a clean end of body %q, want a truncated chunked response", resp.Body)
	}
	if got := string(resp.Body); got != "data: {\"a\":1}\n\ndata: {\"b\":" {
		t.Fatalf("client bytes %q", got)
	}
	if atomic.LoadInt32(&closes) != 1 || atomic.LoadInt32(&finishes) != 1 {
		t.Fatalf("closes=%d finishes=%d", closes, finishes)
	}
	mu.Lock()
	defer mu.Unlock()
	if finished.End != EndUpstream || !errors.Is(finishedErr, ErrUpstreamMidBody) || finished.Chunks != 2 {
		t.Fatalf("outcome %+v err %v", finished, finishedErr)
	}
}

// TestC_STREAMING_015_abort_panic_is_errabort: the only panic is http.ErrAbortHandler, raised after the source was
// closed and OnFinish ran; NoAbort returns the error instead.
func TestC_STREAMING_015_abort_panic_is_errabort(t *testing.T) {
	cause := errors.New("boom")
	cs := newChunkSrc(cause, "data: 1\n\n")
	var order orderLog
	var rec = newRecW()
	func() {
		defer func() {
			v := recover()
			if v != http.ErrAbortHandler {
				t.Fatalf("recovered %v, want http.ErrAbortHandler", v)
			}
			order.add("panic")
		}()
		_, _ = Native(hw(rec), 200, nil, Source{Body: cs, Close: func() { order.add("close"); cs.Source().Close() }}, Opts{
			OnFinish: func(o Outcome, err error) { order.add("finish") },
		})
		t.Fatal("no panic")
	}()
	if got := order.String(); got != "close,finish,panic" {
		t.Fatalf("order %s", got)
	}
	if string(rec.body()) != "data: 1\n\n" {
		t.Fatalf("body %q", rec.body())
	}

	cs = newChunkSrc(cause, "data: 1\n\n")
	rec = newRecW()
	out, err := Native(hw(rec), 200, nil, cs.Source(), Opts{NoAbort: true})
	if !errors.Is(err, ErrUpstreamMidBody) || !errors.Is(err, cause) || out.End != EndUpstream || cs.nClose() != 1 {
		t.Fatalf("NoAbort: %v %+v closes=%d", err, out, cs.nClose())
	}
	if string(rec.body()) != "data: 1\n\n" {
		t.Fatalf("body %q", rec.body())
	}
}
