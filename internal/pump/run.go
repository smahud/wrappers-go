// Parity: common/compat.py:270-300 (_chunks_with_heartbeat state: last, framing_tail), nous/src/main.py:1768-1946, openrouter/src/main.py:1329-1371,3153-3190 | STREAMING-003, STREAMING-005, STREAMING-006, STREAMING-008, STREAMING-039, STREAMING-040, STREAMING-041, CONTRACT-020, CONTRACT-021
package pump

import (
	"net/http"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/sse"
)

var heartbeatBytes = []byte(HeartbeatComment)

// run is the state shared by Native and Translated for one stream. It lives on the handler goroutine.
type run struct {
	w      *httpx.Writer
	o      Opts
	clock  Clock
	st     *stream
	sn     *sniffer
	bd     sse.Boundary // last four bytes written to the client
	start  time.Time
	last   time.Time // last upstream activity or heartbeat (HeartbeatBoundary)
	lastHB time.Time // last heartbeat or the start (HeartbeatPaced)
	out    Outcome
	werr   error // sticky write failure
	done   bool  // OnFinish ran
}

// begin writes the response head (flushed at once, like Starlette's http.response.start) and starts the reader.
// It returns ErrClientGone without writing anything when the request context already ended, after releasing the
// source: a client that left before the head must cost nothing.
func begin(w *httpx.Writer, status int, h http.Header, src Source, o Opts, translated bool) (*run, error) {
	r := &run{w: w, o: o, clock: o.clock(), out: Outcome{Status: statusOr200(status)}}
	r.start = r.clock.Now()
	r.last, r.lastHB = r.start, r.start
	if o.Usage != UsageOff {
		r.sn = newSniffer(o.Usage)
	}
	if err := o.ctx().Err(); err != nil {
		r.out.End, r.out.Err = EndClientGone, ErrClientGone
		if src.Close != nil {
			src.Close()
		}
		r.finish()
		return nil, ErrClientGone
	}
	applyHeaders(w.Header(), h, translated)
	w.WriteHeader(r.out.Status)
	w.Flush()
	r.st = openStream(o.ctx(), r.clock, src, o.idleWindow(), o.ReadTimeout)
	return r, nil
}

// write sends b as one wire write followed by a flush; a failed or short write marks the client gone.
func (r *run) write(b []byte) error {
	if r.werr != nil {
		return r.werr
	}
	if len(b) == 0 {
		return nil
	}
	n, err := r.w.Write(b)
	r.out.BytesOut += int64(n)
	if err != nil || n < len(b) {
		r.werr = ErrClientGone
		return r.werr
	}
	r.w.Flush()
	r.bd.Observe(b)
	return nil
}

// chunk accounts one upstream chunk (sniff, counters, activity time). The caller writes or translates it.
func (r *run) chunk(b []byte) {
	if r.out.Chunks == 0 {
		r.out.FirstByte = r.clock.Now().Sub(r.start)
		if r.out.FirstByte <= 0 {
			r.out.FirstByte = 1 // arrived: distinguish "no byte yet" from an instantaneous fake clock
		}
	}
	r.out.Chunks++
	r.out.BytesIn += int64(len(b))
	r.sn.feed(b)
	r.last = r.clock.Now()
}

func (r *run) heartbeat(now time.Time) error {
	if err := r.write(heartbeatBytes); err != nil {
		return err
	}
	r.out.Heartbeats++
	r.last, r.lastHB = now, now
	return nil
}

// idle handles an idle tick according to the heartbeat mode (STREAMING-005/006/008). The boundary mode compares
// the elapsed time with >= like _chunks_with_heartbeat.
func (r *run) idle() error {
	now := r.clock.Now()
	switch r.o.Heartbeat {
	case HeartbeatBoundary:
		if r.bd.AtBoundary() && now.Sub(r.last) >= r.o.Interval {
			return r.heartbeat(now)
		}
	case HeartbeatEveryTick:
		return r.heartbeat(now)
	case HeartbeatPaced:
		if now.Sub(r.lastHB) > r.o.Interval {
			return r.heartbeat(now)
		}
	}
	return nil
}

// afterChunk is the Nous pacing rule: also after a received chunk, a heartbeat when one is due.
func (r *run) afterChunk() error {
	if r.o.Heartbeat != HeartbeatPaced || r.o.Interval <= 0 {
		return nil
	}
	now := r.clock.Now()
	if now.Sub(r.lastHB) > r.o.Interval {
		return r.heartbeat(now)
	}
	return nil
}

// close releases the stream (child before parent) and the sniffer residual; idempotent.
func (r *run) close() {
	if r.st != nil {
		r.st.close()
	}
}

// finish seals the outcome and calls OnFinish once. err is what the runner returns.
func (r *run) finish() {
	if r.done {
		return
	}
	r.done = true
	r.out.Usage = r.sn.finish()
	if r.o.OnFinish != nil {
		r.o.OnFinish(r.out, r.out.Err)
	}
}

func upstreamFailure(cause error) error {
	return &upstreamError{cause: cause}
}
