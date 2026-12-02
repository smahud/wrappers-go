// Parity: common/compat.py:270-300, common/sse.py:99-152, tests/test_active_native_passthrough.py:260-272, tests/test_sse_streaming_regressions.py:292-333, nous/src/main.py:1768-1946, openrouter/src/main.py:3153-3190 | STREAMING-004, STREAMING-005, STREAMING-006, STREAMING-008, STREAMING-009, CONTRACT-020
package pump

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// hbStream is a live Native stream driven by hand: a pipe upstream, a fake clock, a recording writer.
type hbStream struct {
	t     *testing.T
	rec   *recW
	clk   *fakeClock
	src   *pipeSrc
	wait  func(testing.TB)
	out   Outcome
	err   error
	fed   int // upstream bytes delivered so far
	debug string
}

func startHB(t *testing.T, o Opts) *hbStream {
	t.Helper()
	s := &hbStream{t: t, rec: newRecW(), clk: newFakeClock(), src: newPipeSrc()}
	o.Clock = s.clk
	o.NoAbort = true
	if o.Interval == 0 {
		o.Interval = 5 * time.Second
	}
	s.wait = runAsync(func() {
		s.out, s.err = Native(hw(s.rec), 200, nil, s.src.Source(), o)
	})
	t.Cleanup(func() { _ = s.src.pr.Close() })
	want := 0
	if o.Heartbeat != HeartbeatNone && o.Interval > 0 {
		want++
	}
	if o.ReadTimeout > 0 {
		want++
	}
	waitFor(t, "stream timers armed", func() bool { return s.clk.nTimers() == want })
	return s
}

// feed delivers a chunk and waits until the pump wrote it (heartbeats are stripped from the count).
func (s *hbStream) feed(piece string) {
	s.t.Helper()
	if err := s.src.Write(piece); err != nil {
		s.t.Fatal(err)
	}
	s.fed += len(piece)
	waitFor(s.t, "chunk written", func() bool { return len(stripHeartbeats(s.rec.body())) >= s.fed })
}

// tick advances the idle window and waits until the pump handled the idle tick.
func (s *hbStream) tick(d time.Duration) { s.clk.tick(s.t, d) }

func (s *hbStream) heartbeats() int {
	return bytes.Count(s.rec.body(), []byte(HeartbeatComment))
}

func (s *hbStream) finish() {
	s.t.Helper()
	s.src.End()
	s.wait(s.t)
}

// TestC_STREAMING_005_heartbeat_only_at_frame_boundary: port of
// test_idle_heartbeat_never_splits_event_type_data_or_crlf. Idle ticks after pieces that stop mid-line, after a
// single newline or inside a CRLF pair produce nothing; the tick after the last piece produces exactly one.
func TestC_STREAMING_005_heartbeat_only_at_frame_boundary(t *testing.T) {
	s := startHB(t, Opts{Heartbeat: HeartbeatBoundary})
	pieces := []string{"event: future\r", "\ndata: {\"x\":1}\r\n", "\r", "\n"}
	for i, p := range pieces {
		s.feed(p)
		s.tick(5 * time.Second)
		if i < len(pieces)-1 {
			// synchronise on the next write: the idle tick has been fully handled before it is read
			continue
		}
	}
	waitFor(t, "heartbeat", func() bool { return s.heartbeats() == 1 })
	body := string(s.rec.body())
	want := "event: future\r\ndata: {\"x\":1}\r\n\r\n" + HeartbeatComment
	if body != want {
		t.Fatalf("body %q want %q", body, want)
	}
	s.finish()
	if s.err != nil || s.out.Heartbeats != 1 || s.out.End != EndEOF {
		t.Fatalf("outcome %+v err %v", s.out, s.err)
	}
}

// TestC_STREAMING_005_heartbeat_before_first_byte: the initial state is "at a boundary", so a heartbeat can be
// sent before the first upstream byte once the interval passed without activity.
func TestC_STREAMING_005_heartbeat_before_first_byte(t *testing.T) {
	s := startHB(t, Opts{Heartbeat: HeartbeatBoundary})
	s.tick(5 * time.Second)
	waitFor(t, "heartbeat", func() bool { return s.heartbeats() == 1 })
	s.feed("data: a\n\n")
	s.finish()
	if got := string(s.rec.body()); got != HeartbeatComment+"data: a\n\n" {
		t.Fatalf("body %q", got)
	}
}

// TestC_STREAMING_005_heartbeat_needs_elapsed_interval: an idle tick that fires earlier than hb_interval since the
// last activity (a real chunk or the previous heartbeat) sends nothing (now - last >= hb_interval).
func TestC_STREAMING_005_heartbeat_needs_elapsed_interval(t *testing.T) {
	s := startHB(t, Opts{Heartbeat: HeartbeatBoundary, Interval: 10 * time.Second})
	s.feed("data: a\n\n")
	// the timer was reset by the chunk; shorten the observed gap by moving time in two steps
	s.clk.Advance(4 * time.Second)
	s.feed("data: b\n\n") // activity again: last = now
	s.tick(10 * time.Second)
	waitFor(t, "heartbeat after the full interval", func() bool { return s.heartbeats() == 1 })
	// a second tick right after the heartbeat is a full interval later again: a second heartbeat
	s.tick(10 * time.Second)
	waitFor(t, "second heartbeat", func() bool { return s.heartbeats() == 2 })
	s.finish()
	if got := string(stripHeartbeats(s.rec.body())); got != "data: a\n\ndata: b\n\n" {
		t.Fatalf("payload changed: %q", got)
	}
}

// TestC_STREAMING_005_heartbeat_never_changes_payload: fuzzed split points; an idle tick after every piece.
// Output without heartbeats equals the input byte for byte, and every heartbeat sits at an event boundary.
func TestC_STREAMING_005_heartbeat_never_changes_payload(t *testing.T) {
	wires := []string{
		"event: a\ndata: {\"k\":1}\n\nevent: b\r\ndata: x\r\n\r\n: comment\n\ndata: tail\n\n",
		"id: 1\r\ndata: one\r\n\r\ndata: a\ndata: b\n\n",
		"data: mixed\n\r\n\ndata: z\r\n\n",
	}
	rng := rand.New(rand.NewSource(20261202))
	for wi, wire := range wires {
		for iter := 0; iter < 25; iter++ {
			var pieces []string
			rest := wire
			for len(rest) > 0 {
				n := 1 + rng.Intn(9)
				if n > len(rest) {
					n = len(rest)
				}
				pieces = append(pieces, rest[:n])
				rest = rest[n:]
			}
			s := startHB(t, Opts{Heartbeat: HeartbeatBoundary})
			for _, p := range pieces {
				s.feed(p)
				s.tick(5 * time.Second)
			}
			s.finish()
			body := s.rec.body()
			if got := stripHeartbeats(body); string(got) != wire {
				t.Fatalf("wire %d iter %d: payload altered: %q", wi, iter, got)
			}
			// every heartbeat is preceded (in the payload) by a boundary
			var payload []byte
			rest2 := body
			for len(rest2) > 0 {
				if bytes.HasPrefix(rest2, []byte(HeartbeatComment)) {
					if !(len(payload) == 0 || bytes.HasSuffix(payload, []byte("\n\n")) || bytes.HasSuffix(payload, []byte("\r\n\r\n"))) {
						t.Fatalf("wire %d iter %d: heartbeat inside a frame after %q", wi, iter, payload)
					}
					rest2 = rest2[len(HeartbeatComment):]
					continue
				}
				payload = append(payload, rest2[0])
				rest2 = rest2[1:]
			}
		}
	}
}

// TestC_STREAMING_006_heartbeat_surface_matrix: which surface receives heartbeats. HeartbeatNone (Nous and
// OpenRouter native paths) never writes one however long the upstream is silent; Boundary is NVIDIA; EveryTick is
// OpenRouter translated (no boundary check); Paced is Nous translated.
func TestC_STREAMING_006_heartbeat_surface_matrix(t *testing.T) {
	t.Run("none_native", func(t *testing.T) {
		s := startHB(t, Opts{Heartbeat: HeartbeatNone})
		s.feed("data: a\n\n")
		s.clk.Advance(12 * time.Second)
		s.feed("data: b\n\n")
		s.finish()
		if s.heartbeats() != 0 || s.clk.nTimers() != 0 {
			t.Fatalf("HeartbeatNone armed timers=%d heartbeats=%d", s.clk.nTimers(), s.heartbeats())
		}
		if string(s.rec.body()) != "data: a\n\ndata: b\n\n" {
			t.Fatalf("body %q", s.rec.body())
		}
	})
	t.Run("zero_interval_disables", func(t *testing.T) {
		rec := newRecW()
		clk := newFakeClock()
		_, err := Native(hw(rec), 200, nil, newChunkSrc(nil, "data: a\n\n").Source(), Opts{Heartbeat: HeartbeatBoundary, Interval: 0, Clock: clk})
		if err != nil || clk.nTimers() != 0 {
			t.Fatalf("err %v timers %d", err, clk.nTimers())
		}
	})
	t.Run("every_tick_ignores_boundary", func(t *testing.T) {
		s := startHB(t, Opts{Heartbeat: HeartbeatEveryTick})
		s.feed("event: x\ndata: {\"half\":")
		s.tick(5 * time.Second)
		waitFor(t, "mid-frame heartbeat", func() bool { return s.heartbeats() == 1 })
		s.feed("1}\n\n")
		s.finish()
		// OpenRouter translated paths heartbeat on every idle tick (STREAMING-008): inside the frame too
		if got := string(s.rec.body()); got != "event: x\ndata: {\"half\":"+HeartbeatComment+"1}\n\n" {
			t.Fatalf("body %q", got)
		}
	})
	t.Run("paced_nous", func(t *testing.T) {
		s := startHB(t, Opts{Heartbeat: HeartbeatPaced, Interval: 5 * time.Second})
		// not strictly greater than the interval: no heartbeat at exactly 5 s, on an idle tick or after a chunk
		s.tick(5 * time.Second)
		s.feed("data: a\n\n")
		s.feed("data: b\n\n") // the clock did not move: a and b are both at exactly 5 s
		// The pump decides on the chunk-path heartbeat after it wrote the chunk. Wait until it went back to
		// waiting (one iteration per event: start, tick, a, b) so the clock only moves after that decision.
		waitFor(t, "pump idle again", func() bool { return s.clk.iterations(0) >= 4 })
		if s.heartbeats() != 0 {
			t.Fatalf("heartbeat at exactly the interval")
		}
		s.clk.Advance(time.Second) // 6 s since the start: the chunk path emits one after the chunk
		s.feed("data: c\n\n")
		waitFor(t, "paced heartbeat after chunk", func() bool { return s.heartbeats() == 1 })
		s.finish()
		if got := string(s.rec.body()); got != "data: a\n\ndata: b\n\ndata: c\n\n"+HeartbeatComment {
			t.Fatalf("body %q", got)
		}
	})
	t.Run("default_interval_5s", func(t *testing.T) {
		if DefaultHeartbeatInterval != 5*time.Second || HeartbeatComment != ": heartbeat\n\n" {
			t.Fatalf("defaults %v %q", DefaultHeartbeatInterval, HeartbeatComment)
		}
	})
}

// slowSrc is a body whose Read blocks until released; it counts Read calls so a test can prove that idle ticks
// never cancel or restart the pending read.
type slowSrc struct {
	mu     sync.Mutex
	reads  int
	feed   chan []byte
	closed chan struct{}
	once   sync.Once
	nclose int32
}

func newSlowSrc() *slowSrc { return &slowSrc{feed: make(chan []byte), closed: make(chan struct{})} }

func (s *slowSrc) Read(p []byte) (int, error) {
	s.mu.Lock()
	s.reads++
	s.mu.Unlock()
	select {
	case b, ok := <-s.feed:
		if !ok {
			return 0, io.EOF
		}
		return copy(p, b), nil
	case <-s.closed:
		return 0, errors.New("body closed")
	}
}

func (s *slowSrc) nReads() int { s.mu.Lock(); defer s.mu.Unlock(); return s.reads }

func (s *slowSrc) Source() Source {
	return Source{Body: s, Close: func() {
		atomic.AddInt32(&s.nclose, 1)
		s.once.Do(func() { close(s.closed) })
	}}
}

// TestC_STREAMING_004_read_retained_across_idle_ticks: several idle ticks pass while one Read is pending; the read
// is neither cancelled nor restarted, and a chunk that arrives after the idle windows is still delivered.
func TestC_STREAMING_004_read_retained_across_idle_ticks(t *testing.T) {
	src := newSlowSrc()
	rec := newRecW()
	clk := newFakeClock()
	var out Outcome
	var err error
	wait := runAsync(func() {
		out, err = Native(hw(rec), 200, nil, src.Source(), Opts{Heartbeat: HeartbeatBoundary, Interval: 5 * time.Second, Clock: clk})
	})
	waitFor(t, "first read", func() bool { return src.nReads() == 1 })
	for i := 0; i < 3; i++ {
		clk.tick(t, 5*time.Second)
	}
	waitFor(t, "3 heartbeats", func() bool { return strings.Count(string(rec.body()), HeartbeatComment) == 3 })
	if src.nReads() != 1 {
		t.Fatalf("idle ticks restarted the read: %d Read calls", src.nReads())
	}
	src.feed <- []byte("data: late\n\n") // delivered by the very same pending read
	waitFor(t, "late chunk", func() bool { return strings.HasSuffix(string(rec.body()), "data: late\n\n") })
	close(src.feed)
	wait(t)
	if err != nil || out.End != EndEOF || out.Heartbeats != 3 {
		t.Fatalf("outcome %+v err %v", out, err)
	}
	if got := string(rec.body()); got != strings.Repeat(HeartbeatComment, 3)+"data: late\n\n" {
		t.Fatalf("body %q", got)
	}
}

// TestC_STREAMING_004_upstream_error_not_heartbeated: a real read error (reset) after idle windows is reported as
// an upstream failure at once; a dead upstream is never heartbeated forever.
func TestC_STREAMING_004_upstream_error_not_heartbeated(t *testing.T) {
	s := startHB(t, Opts{Heartbeat: HeartbeatBoundary, NoAbort: true})
	s.feed("data: a\n\n")
	s.tick(5 * time.Second)
	waitFor(t, "heartbeat", func() bool { return s.heartbeats() == 1 })
	cause := errors.New("connection reset by peer")
	s.src.Fail(cause)
	s.wait(t)
	if !errors.Is(s.err, ErrUpstreamMidBody) || !errors.Is(s.err, cause) || s.out.End != EndUpstream {
		t.Fatalf("outcome %+v err %v", s.out, s.err)
	}
	if s.src.nClose() != 1 {
		t.Fatalf("closes %d", s.src.nClose())
	}
}

// TestC_STREAMING_009_read_timeout_ends_stream: no upstream byte for ReadTimeout (sock_read) ends the stream as an
// upstream failure, and heartbeats do not reset that timeout.
func TestC_STREAMING_009_read_timeout_ends_stream(t *testing.T) {
	s := startHB(t, Opts{Heartbeat: HeartbeatBoundary, ReadTimeout: 12 * time.Second, NoAbort: true})
	s.tick(5 * time.Second)
	s.tick(5 * time.Second)
	waitFor(t, "two heartbeats", func() bool { return s.heartbeats() == 2 })
	s.clk.Advance(2 * time.Second) // 12 s since the start: the read timeout fires although heartbeats flowed
	s.wait(t)
	if !errors.Is(s.err, ErrUpstreamMidBody) || !errors.Is(s.err, ErrReadTimeout) || s.out.End != EndUpstream {
		t.Fatalf("outcome %+v err %v", s.out, s.err)
	}
	if s.src.nClose() != 1 {
		t.Fatalf("closes %d", s.src.nClose())
	}
}

// TestC_STREAMING_009_read_timeout_reset_by_chunks: each real chunk re-arms the per-read timeout (it is a
// per-read idle timeout, never a total timeout).
func TestC_STREAMING_009_read_timeout_reset_by_chunks(t *testing.T) {
	s := startHB(t, Opts{Heartbeat: HeartbeatNone, ReadTimeout: 10 * time.Second, NoAbort: true})
	for i := 0; i < 5; i++ {
		s.clk.Advance(9 * time.Second)
		s.feed("data: x\n\n")
	}
	s.finish()
	if s.err != nil || s.out.End != EndEOF {
		t.Fatalf("a stream of slow-but-alive reads was cut: %+v %v", s.out, s.err)
	}
}

// TestC_STREAMING_009_translated_read_timeout: the translated runner reports the timeout through the translator
// (Fail with ErrReadTimeout) exactly once and returns ErrUpstreamMidBody.
func TestC_STREAMING_009_translated_read_timeout(t *testing.T) {
	src := newPipeSrc()
	rec := newRecW()
	clk := newFakeClock()
	st := &stubTx{onFail: "event: error\ndata: {}\n\n"}
	var out Outcome
	var err error
	wait := runAsync(func() {
		out, err = Translated(hw(rec), 200, nil, src.Source(), st, Opts{ReadTimeout: time.Minute, Clock: clk})
	})
	t.Cleanup(func() { _ = src.pr.Close() })
	waitFor(t, "read timeout armed", func() bool { return clk.nTimers() == 1 })
	clk.Advance(time.Minute)
	wait(t)
	_, eof, fail := st.counts()
	if !errors.Is(err, ErrUpstreamMidBody) || !errors.Is(st.cause, ErrReadTimeout) || eof != 0 || fail != 1 || out.End != EndUpstream {
		t.Fatalf("err %v cause %v eof %d fail %d out %+v", err, st.cause, eof, fail, out)
	}
	if string(rec.body()) != "event: error\ndata: {}\n\n" {
		t.Fatalf("body %q", rec.body())
	}
}

// TestC_CONTRACT_020_dead_upstream_terminates_visibly: during silence heartbeats flow only while the upstream read
// is alive; once the read fails the stream ends with the error visible (abort), not with more heartbeats.
func TestC_CONTRACT_020_dead_upstream_terminates_visibly(t *testing.T) {
	s := startHB(t, Opts{Heartbeat: HeartbeatBoundary, NoAbort: true})
	s.tick(5 * time.Second)
	s.tick(5 * time.Second)
	waitFor(t, "heartbeats", func() bool { return s.heartbeats() == 2 })
	s.src.Fail(errors.New("sock_read timeout"))
	s.wait(t)
	if !errors.Is(s.err, ErrUpstreamMidBody) {
		t.Fatalf("err %v", s.err)
	}
	if n := s.heartbeats(); n != 2 {
		t.Fatalf("heartbeats after the failure: %d", n)
	}
	// and with the default abort the pump panics http.ErrAbortHandler (covered by the 015 tests)
}

// TestC_CONTRACT_020_heartbeat_every_interval_clean_boundary: HEARTBEAT_INTERVAL_MS of silence yields one
// ": heartbeat" comment per interval at a clean frame boundary, and the pending read is never cancelled by
// the timeout (the stream still ends cleanly with the late data).
func TestC_CONTRACT_020_heartbeat_every_interval_clean_boundary(t *testing.T) {
	s := startHB(t, Opts{Heartbeat: HeartbeatBoundary, Interval: 5 * time.Second})
	s.feed("data: {\"reasoning\":1}\n\n")
	for i := 1; i <= 4; i++ {
		s.tick(5 * time.Second)
		n := i
		waitFor(t, "heartbeat", func() bool { return s.heartbeats() == n })
	}
	s.feed("data: {\"done\":1}\n\n")
	s.finish()
	want := "data: {\"reasoning\":1}\n\n" + strings.Repeat(HeartbeatComment, 4) + "data: {\"done\":1}\n\n"
	if got := string(s.rec.body()); got != want || s.err != nil {
		t.Fatalf("body %q err %v", got, s.err)
	}
}
