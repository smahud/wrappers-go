// Parity: common/sse.py:99-152 (iter_chunks_with_idle: retained read, idle sentinel, error propagation), common/sse.py:42-97 (close ordering) | STREAMING-004, STREAMING-009, STREAMING-038, STREAMING-040, CONTRACT-020, CONTRACT-021
package pump

import (
	"context"
	"io"
	"time"
)

// This file is the only place in the package that uses channels (archlint R7). It owns:
//
//   - the single reader goroutine of a stream: it runs Body.Read into a 32 KiB buffer and hands each chunk to the
//     pump loop through a one-slot channel, selecting against done so it can never block after the pump left;
//   - the timers the pump loop selects on (idle tick, upstream read timeout) behind a Clock so tests can drive time;
//   - the wait itself (stream.next), which selects on the chunk slot, the timers and the request context.
//
// The read is RETAINED across idle ticks: an idle tick never cancels or restarts the pending Read (asyncio.wait
// with a timeout, never wait_for), so a chunk that arrives after several idle windows is still delivered, and a
// dead upstream is detected by the read timeout / read error instead of being heartbeated forever. There are no
// read deadlines and no context timeouts here (archlint R15).

// chunkSize is the upstream read buffer size (design section 3.2).
const chunkSize = 32 << 10

// Timer is the subset of time.Timer the pump needs. C may return nil for a disabled timer.
type Timer interface {
	C() <-chan time.Time
	Reset(d time.Duration)
	Stop()
}

// Clock is the time source of a stream. The zero Opts uses the wall clock; tests inject a fake one.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

func (wallClock) NewTimer(d time.Duration) Timer { return &wallTimer{t: time.NewTimer(d)} }

type wallTimer struct{ t *time.Timer }

func (w *wallTimer) C() <-chan time.Time { return w.t.C }

func (w *wallTimer) Reset(d time.Duration) {
	if !w.t.Stop() {
		select {
		case <-w.t.C:
		default:
		}
	}
	w.t.Reset(d)
}

func (w *wallTimer) Stop() {
	if !w.t.Stop() {
		select {
		case <-w.t.C:
		default:
		}
	}
}

type chunkMsg struct {
	data []byte
	err  error // io.EOF for a clean end
}

// reader is the one goroutine of a stream. It exits after delivering a terminal message, or as soon as done is
// closed.
type reader struct {
	out    chan chunkMsg
	done   chan struct{}
	exited chan struct{}
	closed bool
}

func startReader(body io.Reader) *reader {
	r := &reader{out: make(chan chunkMsg, 1), done: make(chan struct{}), exited: make(chan struct{})}
	go r.run(body)
	return r
}

func (r *reader) run(body io.Reader) {
	defer close(r.exited)
	if body == nil {
		r.send(chunkMsg{err: io.EOF})
		return
	}
	buf := make([]byte, chunkSize)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if !r.send(chunkMsg{data: append([]byte(nil), buf[:n]...)}) {
				return
			}
		}
		if err != nil {
			r.send(chunkMsg{err: err})
			return
		}
	}
}

func (r *reader) send(m chunkMsg) bool {
	select {
	case r.out <- m:
		return true
	case <-r.done:
		return false
	}
}

// stop tells the reader to leave; it does not wait.
func (r *reader) stop() {
	if !r.closed {
		r.closed = true
		close(r.done)
	}
}

// join waits for the reader goroutine to exit. It returns only after the upstream body was closed (the Source's
// Close must unblock a pending Read), so every stream always joins its reader.
func (r *reader) join() { <-r.exited }

type evKind int

const (
	evChunk       evKind = iota // data holds upstream bytes
	evEOF                       // the upstream ended cleanly
	evErr                       // the upstream read failed: err
	evIdle                      // the idle window elapsed with no bytes (the read is still pending)
	evReadTimeout               // no upstream byte for the read timeout
	evCtx                       // the request context ended
)

type event struct {
	kind evKind
	data []byte
	err  error
}

// stream couples the reader goroutine, the timers and the Source of one response.
type stream struct {
	ctx    context.Context
	rd     *reader
	src    Source
	idle   Timer
	rto    Timer
	idleD  time.Duration
	rtoD   time.Duration
	closed bool
}

// openStream starts the reader. idleD <= 0 disables idle ticks, rtoD <= 0 disables the read timeout.
func openStream(ctx context.Context, clock Clock, src Source, idleD, rtoD time.Duration) *stream {
	s := &stream{ctx: ctx, src: src, idleD: idleD, rtoD: rtoD}
	if idleD > 0 {
		s.idle = clock.NewTimer(idleD)
	}
	if rtoD > 0 {
		s.rto = clock.NewTimer(rtoD)
	}
	s.rd = startReader(src.Body)
	return s
}

// next waits for the next event. Cancellation of the request context has priority over a ready chunk.
func (s *stream) next() event {
	if s.ctx.Err() != nil {
		return event{kind: evCtx, err: s.ctx.Err()}
	}
	var idleC, rtoC <-chan time.Time
	if s.idle != nil {
		idleC = s.idle.C()
	}
	if s.rto != nil {
		rtoC = s.rto.C()
	}
	select {
	case m := <-s.rd.out:
		switch {
		case m.err == io.EOF:
			return event{kind: evEOF}
		case m.err != nil:
			return event{kind: evErr, err: m.err}
		}
		if s.idle != nil {
			s.idle.Reset(s.idleD)
		}
		if s.rto != nil {
			s.rto.Reset(s.rtoD)
		}
		return event{kind: evChunk, data: m.data}
	case <-idleC:
		s.idle.Reset(s.idleD)
		return event{kind: evIdle}
	case <-rtoC:
		return event{kind: evReadTimeout}
	case <-s.ctx.Done():
		return event{kind: evCtx, err: s.ctx.Err()}
	}
}

// close releases the stream child-before-parent: the pump's reader is told to leave, the upstream body is closed
// (Source.Close, which for the proxy also cancels the attempt and releases the lease), then the reader goroutine
// is joined. Idempotent; Source.Close runs exactly once.
func (s *stream) close() {
	if s.closed {
		return
	}
	s.closed = true
	s.rd.stop()
	if s.src.Close != nil {
		s.src.Close()
	}
	s.rd.join()
	if s.idle != nil {
		s.idle.Stop()
	}
	if s.rto != nil {
		s.rto.Stop()
	}
}
