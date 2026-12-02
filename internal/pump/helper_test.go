// Parity: n/a (test helpers of internal/pump)
package pump

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/sse"
)

// ---------------------------------------------------------------- recording ResponseWriter

// recW is a ResponseWriter that records every call so tests can assert "one wire write per chunk, then a flush".
type recW struct {
	mu        sync.Mutex
	hdr       http.Header
	status    int
	ops       []string // H (head), W (write), F (flush)
	writes    [][]byte
	failAfter int // fail every Write once this many succeeded (-1: never)
	headAt    int // len(ops) when the head was written
}

func newRecW() *recW { return &recW{hdr: http.Header{}, failAfter: -1} }

func (r *recW) Header() http.Header { return r.hdr }

func (r *recW) WriteHeader(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status == 0 {
		r.status = code
		r.ops = append(r.ops, "H")
	}
}

func (r *recW) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status == 0 {
		r.status = 200
		r.ops = append(r.ops, "H")
	}
	if r.failAfter >= 0 && len(r.writes) >= r.failAfter {
		return 0, errors.New("broken pipe")
	}
	r.writes = append(r.writes, append([]byte(nil), b...))
	r.ops = append(r.ops, "W")
	return len(b), nil
}

func (r *recW) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ops = append(r.ops, "F")
}

func (r *recW) body() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bytes.Join(r.writes, nil)
}

func (r *recW) nWrites() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.writes)
}

func (r *recW) statusCode() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *recW) opString() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.ops, "")
}

func (r *recW) writeList() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]byte, len(r.writes))
	copy(out, r.writes)
	return out
}

// ---------------------------------------------------------------- fake clock

type fakeTimer struct {
	c      *fakeClock
	ch     chan time.Time
	active bool
	at     time.Time
	resets int
	cCalls int
}

// C is called once per loop iteration of the pump (stream.next), so cCalls counts the iterations started.
func (t *fakeTimer) C() <-chan time.Time {
	t.c.mu.Lock()
	t.cCalls++
	t.c.mu.Unlock()
	return t.ch
}

func (t *fakeTimer) Reset(d time.Duration) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	select {
	case <-t.ch:
	default:
	}
	t.active, t.at = true, t.c.now.Add(d)
	t.resets++
}

func (t *fakeTimer) Stop() {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	t.active = false
	select {
	case <-t.ch:
	default:
	}
}

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{c: c, ch: make(chan time.Time, 1), active: true, at: c.now.Add(d)}
	c.timers = append(c.timers, t)
	return t
}

// Advance moves time forward and fires every armed timer that became due.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, t := range c.timers {
		if t.active && !t.at.After(c.now) {
			t.active = false
			select {
			case t.ch <- c.now:
			default:
			}
		}
	}
}

func (c *fakeClock) nTimers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

// iterations is how many times the pump started waiting with timer i armed (see fakeTimer.C).
func (c *fakeClock) iterations(i int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i >= len(c.timers) {
		return -1
	}
	return c.timers[i].cCalls
}

func (c *fakeClock) resets(i int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i >= len(c.timers) {
		return -1
	}
	return c.timers[i].resets
}

// tick advances the clock by d and waits until the pump handled the idle tick (it re-arms timer 0).
func (c *fakeClock) tick(t testing.TB, d time.Duration) {
	t.Helper()
	waitFor(t, "idle timer armed", func() bool { return c.nTimers() > 0 })
	before := c.resets(0)
	c.Advance(d)
	waitFor(t, "idle tick handled", func() bool { return c.resets(0) > before })
}

func waitFor(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// ---------------------------------------------------------------- sources

// pipeSrc is an upstream the test drives by hand: Write delivers a chunk, End ends it, Fail breaks it. Close (the
// Source's Close) is counted and unblocks a pending read.
type pipeSrc struct {
	pr     *io.PipeReader
	pw     *io.PipeWriter
	closes int32
	order  *orderLog
}

func newPipeSrc() *pipeSrc {
	pr, pw := io.Pipe()
	return &pipeSrc{pr: pr, pw: pw}
}

func (p *pipeSrc) Source() Source {
	return Source{Body: p.pr, Close: func() {
		atomic.AddInt32(&p.closes, 1)
		p.order.add("close")
		_ = p.pr.Close()
	}}
}

// Write blocks until the pump's reader took the bytes.
func (p *pipeSrc) Write(s string) error { _, err := p.pw.Write([]byte(s)); return err }

func (p *pipeSrc) End()           { _ = p.pw.Close() }
func (p *pipeSrc) Fail(err error) { _ = p.pw.CloseWithError(err) }
func (p *pipeSrc) nClose() int    { return int(atomic.LoadInt32(&p.closes)) }

type orderLog struct {
	mu sync.Mutex
	ev []string
}

func (o *orderLog) add(s string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	o.ev = append(o.ev, s)
	o.mu.Unlock()
}

func (o *orderLog) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.ev, ",")
}

// chunkSrc serves fixed chunks, one per Read, then err (io.EOF when nil). Close is counted.
type chunkSrc struct {
	chunks [][]byte
	err    error
	closes int32
	i      int
}

func newChunkSrc(err error, chunks ...string) *chunkSrc {
	c := &chunkSrc{err: err}
	for _, s := range chunks {
		c.chunks = append(c.chunks, []byte(s))
	}
	if err == nil {
		c.err = io.EOF
	}
	return c
}

func (c *chunkSrc) Read(p []byte) (int, error) {
	if c.i < len(c.chunks) {
		n := copy(p, c.chunks[c.i])
		if n < len(c.chunks[c.i]) {
			c.chunks[c.i] = c.chunks[c.i][n:]
		} else {
			c.i++
		}
		return n, nil
	}
	return 0, c.err
}

func (c *chunkSrc) Source() Source {
	return Source{Body: c, Close: func() { atomic.AddInt32(&c.closes, 1) }}
}

func (c *chunkSrc) nClose() int { return int(atomic.LoadInt32(&c.closes)) }

// splitChunks cuts data into pieces of at most size bytes.
func splitChunks(data string, size int) []string {
	var out []string
	for len(data) > size {
		out = append(out, data[:size])
		data = data[size:]
	}
	if data != "" {
		out = append(out, data)
	}
	return out
}

// ---------------------------------------------------------------- stub translator

type stubTx struct {
	mu      sync.Mutex
	frames  []sse.Frame
	eofN    int
	failN   int
	cause   error
	stopAt  int    // stop after this many frames (0: never)
	errAt   int    // return an error from this frame number (1-based, 0: never)
	panicAt int    // panic on this frame number (0: never)
	echo    bool   // emit each frame's Raw
	onEOF   string // emitted by EOF
	onFail  string // emitted by Fail
	order   *orderLog
}

func (s *stubTx) Frame(f sse.Frame, emit func([]byte)) (bool, error) {
	s.mu.Lock()
	s.frames = append(s.frames, f)
	n := len(s.frames)
	s.mu.Unlock()
	if s.panicAt != 0 && n == s.panicAt {
		panic("stub translator panic")
	}
	if s.echo {
		emit(f.Raw)
	}
	if s.errAt != 0 && n == s.errAt {
		return false, errors.New("stub translate error")
	}
	return s.stopAt != 0 && n == s.stopAt, nil
}

func (s *stubTx) EOF(emit func([]byte)) {
	s.mu.Lock()
	s.eofN++
	s.mu.Unlock()
	s.order.add("eof")
	if s.onEOF != "" {
		emit([]byte(s.onEOF))
	}
}

func (s *stubTx) Fail(cause error, emit func([]byte)) {
	s.mu.Lock()
	s.failN++
	s.cause = cause
	s.mu.Unlock()
	s.order.add("fail")
	if s.onFail != "" {
		emit([]byte(s.onFail))
	}
}

func (s *stubTx) counts() (frames, eof, fail int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.frames), s.eofN, s.failN
}

// ---------------------------------------------------------------- misc

func hw(r *recW) *httpx.Writer { return httpx.NewWriter(r) }

// runAsync runs fn on its own goroutine and returns a function that waits for it.
func runAsync(fn func()) (wait func(t testing.TB)) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	return func(t testing.TB) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("stream did not finish")
		}
	}
}

func stripHeartbeats(b []byte) []byte { return bytes.ReplaceAll(b, []byte(HeartbeatComment), nil) }

// dialer sends a complete request over a raw socket and resets the connection without reading the response.
type dialer struct{ addr string }

func (d *dialer) sendAndReset() (struct{}, error) {
	conn, err := net.DialTimeout("tcp", d.addr, 5*time.Second)
	if err != nil {
		return struct{}{}, err
	}
	if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")); err != nil {
		_ = conn.Close()
		return struct{}{}, err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	return struct{}{}, conn.Close()
}
