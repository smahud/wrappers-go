// Parity: common/sse.py:42-97, tests/test_streaming_response_cleanup.py:30-120,229-266, tests/test_nvidia_stream_ownership.py:195-282, tests/test_nous_stream_transport_cleanup.py:352-416, nvidia-python/src/main.py:4393-4410,4475-4531 | STREAMING-038, STREAMING-039, STREAMING-040, STREAMING-041, CONTRACT-021
package pump

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/testkit/fault"
	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

// counted wraps a Source so the test sees how often the pump closed it. It stands for the proxy's
// Result.Close (body + attempt cancel + lease release): the lease is acquired once per stream and released by
// Close, so inFlight is 1 until Close ran and Close must run exactly once.
type counted struct {
	calls    int32
	inFlight int32
	order    *orderLog
}

func (c *counted) wrap(src Source) Source {
	atomic.AddInt32(&c.inFlight, 1)
	inner := src.Close
	return Source{Body: src.Body, Close: func() {
		atomic.AddInt32(&c.calls, 1)
		atomic.AddInt32(&c.inFlight, -1)
		c.order.add("close")
		if inner != nil {
			inner()
		}
	}}
}

func (c *counted) assertOnce(t testing.TB, label string) {
	t.Helper()
	if n := atomic.LoadInt32(&c.calls); n != 1 {
		t.Fatalf("%s: source closed %d times, want exactly once", label, n)
	}
	if n := atomic.LoadInt32(&c.inFlight); n != 0 {
		t.Fatalf("%s: in_flight %d after the stream, want 0", label, n)
	}
}

// pumpReaders is the number of live pump reader goroutines (must be 0 as soon as Native/Translated returned).
func pumpReaders() int {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	return strings.Count(string(buf[:n]), "pump.(*reader).run")
}

type finishCount struct {
	n   int32
	out Outcome
	err error
}

func (f *finishCount) fn() func(Outcome, error) {
	return func(o Outcome, err error) { atomic.AddInt32(&f.n, 1); f.out, f.err = o, err }
}

type exitCase struct {
	name   string
	setup  func() (src Source, o Opts, rec *recW, drive func())
	wantIs error // errors.Is target of the returned error (nil: no error)
	want   End
}

// TestC_STREAMING_039_exactly_once_release_native: every native exit path (EOF, upstream failure, read timeout,
// client disconnect before the head, at the first write, mid-stream and during an idle read, writer panic)
// releases the source exactly once, leaves in_flight at 0, reports once and leaves no reader goroutine behind.
func TestC_STREAMING_039_exactly_once_release_native(t *testing.T) {
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })
	boom := errors.New("reset")
	cases := []exitCase{
		{"eof", func() (Source, Opts, *recW, func()) {
			return newChunkSrc(nil, "data: a\n\n", "data: b\n\n").Source(), Opts{}, newRecW(), nil
		}, nil, EndEOF},
		{"upstream_error", func() (Source, Opts, *recW, func()) {
			return newChunkSrc(boom, "data: a\n\n").Source(), Opts{NoAbort: true}, newRecW(), nil
		}, ErrUpstreamMidBody, EndUpstream},
		{"read_timeout", func() (Source, Opts, *recW, func()) {
			clk := newFakeClock()
			s := newSlowSrc()
			return s.Source(), Opts{NoAbort: true, ReadTimeout: time.Second, Clock: clk}, newRecW(), func() {
				waitFor(t, "timer", func() bool { return clk.nTimers() == 1 })
				clk.Advance(time.Second)
			}
		}, ErrUpstreamMidBody, EndUpstream},
		{"ctx_before_head", func() (Source, Opts, *recW, func()) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return newChunkSrc(nil, "data: a\n\n").Source(), Opts{Ctx: ctx}, newRecW(), nil
		}, ErrClientGone, EndClientGone},
		{"write_fails_first_write", func() (Source, Opts, *recW, func()) {
			rec := newRecW()
			rec.failAfter = 0
			return newChunkSrc(nil, "data: a\n\n", "data: b\n\n").Source(), Opts{}, rec, nil
		}, ErrClientGone, EndClientGone},
		{"write_fails_mid_stream", func() (Source, Opts, *recW, func()) {
			rec := newRecW()
			rec.failAfter = 2
			return newChunkSrc(nil, "1\n\n", "2\n\n", "3\n\n", "4\n\n").Source(), Opts{}, rec, nil
		}, ErrClientGone, EndClientGone},
		{"ctx_during_idle_read", func() (Source, Opts, *recW, func()) {
			ctx, cancel := context.WithCancel(context.Background())
			s := newSlowSrc()
			return s.Source(), Opts{Ctx: ctx}, newRecW(), func() {
				waitFor(t, "pending read", func() bool { return s.nReads() == 1 })
				cancel()
			}
		}, ErrClientGone, EndClientGone},
		{"ctx_mid_stream", func() (Source, Opts, *recW, func()) {
			ctx, cancel := context.WithCancel(context.Background())
			p := newPipeSrc()
			rec := newRecW()
			return p.Source(), Opts{Ctx: ctx}, rec, func() {
				_ = p.Write("data: a\n\n")
				waitFor(t, "first chunk", func() bool { return rec.nWrites() == 1 })
				cancel()
			}
		}, ErrClientGone, EndClientGone},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			src, o, rec, drive := tc.setup()
			var c counted
			var fin finishCount
			o.OnFinish = fin.fn()
			var out Outcome
			var err error
			wait := runAsync(func() { out, err = Native(hw(rec), 200, nil, c.wrap(src), o) })
			if drive != nil {
				drive()
			}
			wait(t)
			c.assertOnce(t, tc.name)
			if atomic.LoadInt32(&fin.n) != 1 {
				t.Fatalf("OnFinish ran %d times", fin.n)
			}
			if tc.wantIs == nil && err != nil || tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Fatalf("err %v want %v", err, tc.wantIs)
			}
			if out.End != tc.want || fin.out.End != tc.want || !errors.Is(fin.err, tc.wantIs) && tc.wantIs != nil {
				t.Fatalf("outcome %+v finish %+v/%v", out, fin.out, fin.err)
			}
			if n := pumpReaders(); n != 0 {
				t.Fatalf("%d reader goroutine(s) alive after the stream returned", n)
			}
		})
	}
}

type panicWriter struct {
	*recW
	armed bool
}

func (p *panicWriter) Write(b []byte) (int, error) {
	if p.armed {
		panic("writer exploded")
	}
	return p.recW.Write(b)
}

// TestC_STREAMING_039_panic_paths_release_once: a panic on the pump goroutine (writer or translator) is not
// swallowed, but the source is still closed once, the reader joined and OnFinish called once.
func TestC_STREAMING_039_panic_paths_release_once(t *testing.T) {
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })
	t.Run("native_writer_panic", func(t *testing.T) {
		var c counted
		var fin finishCount
		pw := &panicWriter{recW: newRecW(), armed: true}
		func() {
			defer func() {
				if v := recover(); v != "writer exploded" {
					t.Fatalf("recovered %v", v)
				}
			}()
			_, _ = Native(httpx.NewWriter(pw), 200, nil, c.wrap(newChunkSrc(nil, "data: a\n\n").Source()), Opts{OnFinish: fin.fn()})
			t.Fatal("no panic")
		}()
		c.assertOnce(t, "native panic")
		if fin.n != 1 || pumpReaders() != 0 {
			t.Fatalf("finish %d readers %d", fin.n, pumpReaders())
		}
	})
	t.Run("translator_panic", func(t *testing.T) {
		var c counted
		var fin finishCount
		st := &stubTx{panicAt: 2}
		func() {
			defer func() {
				if v := recover(); v != "stub translator panic" {
					t.Fatalf("recovered %v", v)
				}
			}()
			_, _ = Translated(hw(newRecW()), 200, nil, c.wrap(newChunkSrc(nil, "data: 1\n\n", "data: 2\n\n").Source()), st, Opts{OnFinish: fin.fn()})
			t.Fatal("no panic")
		}()
		c.assertOnce(t, "translator panic")
		if fin.n != 1 || pumpReaders() != 0 {
			t.Fatalf("finish %d readers %d", fin.n, pumpReaders())
		}
		if _, eof, fail := st.counts(); eof != 0 || fail != 0 {
			t.Fatalf("translator terminal after its own panic: eof %d fail %d", eof, fail)
		}
	})
}

// TestC_STREAMING_039_exactly_once_release_translated: the same exit-path table for the translated runner.
func TestC_STREAMING_039_exactly_once_release_translated(t *testing.T) {
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })
	boom := errors.New("reset")
	type tcase struct {
		name  string
		setup func() (Source, Opts, *recW, *stubTx, func())
		want  End
		eof   int
		fail  int
	}
	cases := []tcase{
		{"eof", func() (Source, Opts, *recW, *stubTx, func()) {
			return newChunkSrc(nil, "data: a\n\n").Source(), Opts{}, newRecW(), &stubTx{echo: true}, nil
		}, EndEOF, 1, 0},
		{"stop", func() (Source, Opts, *recW, *stubTx, func()) {
			return newChunkSrc(nil, "data: a\n\n", "data: b\n\n").Source(), Opts{}, newRecW(), &stubTx{echo: true, stopAt: 1}, nil
		}, EndStopped, 0, 0},
		{"translator_error", func() (Source, Opts, *recW, *stubTx, func()) {
			return newChunkSrc(nil, "data: a\n\n").Source(), Opts{}, newRecW(), &stubTx{errAt: 1}, nil
		}, EndTranslator, 0, 1},
		{"upstream_error", func() (Source, Opts, *recW, *stubTx, func()) {
			return newChunkSrc(boom, "data: a\n\n").Source(), Opts{}, newRecW(), &stubTx{echo: true}, nil
		}, EndUpstream, 0, 1},
		{"write_fails", func() (Source, Opts, *recW, *stubTx, func()) {
			rec := newRecW()
			rec.failAfter = 0
			return newChunkSrc(nil, "data: a\n\n", "data: b\n\n").Source(), Opts{}, rec, &stubTx{echo: true}, nil
		}, EndClientGone, 0, 0},
		{"ctx_before_head", func() (Source, Opts, *recW, *stubTx, func()) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return newChunkSrc(nil, "data: a\n\n").Source(), Opts{Ctx: ctx}, newRecW(), &stubTx{}, nil
		}, EndClientGone, 0, 0},
		{"ctx_during_idle_read", func() (Source, Opts, *recW, *stubTx, func()) {
			ctx, cancel := context.WithCancel(context.Background())
			s := newSlowSrc()
			return s.Source(), Opts{Ctx: ctx}, newRecW(), &stubTx{}, func() {
				waitFor(t, "pending read", func() bool { return s.nReads() == 1 })
				cancel()
			}
		}, EndClientGone, 0, 1},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			src, o, rec, st, drive := tc.setup()
			var c counted
			var fin finishCount
			o.OnFinish = fin.fn()
			var out Outcome
			wait := runAsync(func() { out, _ = Translated(hw(rec), 200, nil, c.wrap(src), st, o) })
			if drive != nil {
				drive()
			}
			wait(t)
			c.assertOnce(t, tc.name)
			if fin.n != 1 || out.End != tc.want {
				t.Fatalf("finish %d outcome %+v", fin.n, out)
			}
			if _, eof, fail := st.counts(); eof != tc.eof || fail != tc.fail {
				t.Fatalf("translator terminals eof=%d fail=%d, want %d/%d", eof, fail, tc.eof, tc.fail)
			}
			if n := pumpReaders(); n != 0 {
				t.Fatalf("%d reader goroutine(s) alive", n)
			}
		})
	}
}

// TestC_STREAMING_040_child_closed_before_parent: the order on every path is translator terminal (a layer's own
// output), then the upstream source closed (child resources: body, attempt context, lease), then the reader joined
// (so no goroutine survives the call), then OnFinish (telemetry) last.
func TestC_STREAMING_040_child_closed_before_parent(t *testing.T) {
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })
	var order orderLog
	var c = counted{order: &order}
	st := &stubTx{echo: true, order: &order}
	var readersAtFinish = -1
	_, err := Translated(hw(newRecW()), 200, nil, c.wrap(newChunkSrc(nil, "data: a\n\n").Source()), st, Opts{OnFinish: func(Outcome, error) {
		order.add("finish")
		readersAtFinish = pumpReaders()
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := order.String(); got != "eof,close,finish" {
		t.Fatalf("order %s", got)
	}
	if readersAtFinish != 0 {
		t.Fatalf("reader still alive when OnFinish ran: %d", readersAtFinish)
	}
}

// TestC_STREAMING_040_close_unblocks_pending_read: the pending upstream Read is blocked, nothing ever arrives; the
// source's Close (which closes the body) is what unblocks it, the pump never waits on the reader without closing
// first, and the call returns only after the reader exited (no goroutine leak, no GC reliance).
func TestC_STREAMING_040_close_unblocks_pending_read(t *testing.T) {
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newSlowSrc()
	var c counted
	wait := runAsync(func() { _, _ = Native(hw(newRecW()), 200, nil, c.wrap(s.Source()), Opts{Ctx: ctx}) })
	waitFor(t, "pending read", func() bool { return s.nReads() == 1 })
	cancel()
	wait(t)
	c.assertOnce(t, "pending read")
	if s.nReads() != 1 || pumpReaders() != 0 {
		t.Fatalf("reads %d readers %d", s.nReads(), pumpReaders())
	}
}

// TestC_STREAMING_038_client_disconnect_real_connection: against a real server the client resets the connection
// before the head is written, right after the head (idle read), and mid-body of an endless upstream; each time the
// handler returns without panicking, the upstream is closed once and nothing leaks.
func TestC_STREAMING_038_client_disconnect_real_connection(t *testing.T) {
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })

	type probe struct {
		c        counted
		err      error
		out      Outcome
		returned chan struct{}
	}
	var probes = make(chan *probe, 8)
	mkHandler := func(mode string) http.HandlerFunc {
		return func(rw http.ResponseWriter, r *http.Request) {
			p := &probe{returned: make(chan struct{})}
			defer func() { probes <- p; close(p.returned) }()
			ps := newPipeSrc()
			stopProducer := make(chan struct{})
			src := p.c.wrap(ps.Source())
			switch mode {
			case "before_head":
				<-r.Context().Done() // the client left before the handler started streaming
			case "mid_body":
				go func() {
					for {
						select {
						case <-stopProducer:
							return
						default:
						}
						if ps.Write("data: "+strings.Repeat("x", 512)+"\n\n") != nil {
							return
						}
						time.Sleep(time.Millisecond)
					}
				}()
			}
			p.out, p.err = Native(httpx.NewWriter(rw), 200, nil, src, Opts{Ctx: r.Context()})
			close(stopProducer)
		}
	}
	for _, mode := range []string{"before_head", "idle_read", "mid_body"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(mkHandler(mode))
			defer srv.Close()
			cl := fault.Client{Addr: srv.Listener.Addr().String()}
			opts := fault.Options{Abort: fault.AbortRST, AfterBytes: 0}
			switch mode {
			case "before_head":
				// raw dial that closes before any response is read
				conn, err := (&dialer{addr: srv.Listener.Addr().String()}).sendAndReset()
				if err != nil {
					t.Fatal(err)
				}
				_ = conn
			case "idle_read":
				resp, err := cl.Do("GET", "/", nil, nil, opts)
				if err != nil || !resp.Aborted || resp.Status != 200 {
					t.Fatalf("client: %v %+v", err, resp)
				}
			case "mid_body":
				opts.AfterBytes = 2000
				resp, err := cl.Do("GET", "/", nil, nil, opts)
				if err != nil || !resp.Aborted {
					t.Fatalf("client: %v %+v", err, resp)
				}
			}
			select {
			case p := <-probes:
				<-p.returned
				p.c.assertOnce(t, mode)
				if !errors.Is(p.err, ErrClientGone) || p.out.End != EndClientGone {
					t.Fatalf("err %v outcome %+v", p.err, p.out)
				}
				if mode == "before_head" && p.out.BytesOut != 0 {
					t.Fatalf("bytes written to a client that already left: %d", p.out.BytesOut)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("handler did not return after the client disconnected")
			}
		})
	}
}
