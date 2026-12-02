// Parity: common/compat.py:303-320 (passthrough_anthropic_sse), common/sse.py:42-152, nvidia-python/src/main.py:4485-4531,4885-4922, nous/src/main.py:1732-1765, openrouter/src/main.py:1250-1321 | STREAMING-001, STREAMING-003, STREAMING-004, STREAMING-005, STREAMING-006, STREAMING-009, STREAMING-014, STREAMING-015, STREAMING-038, STREAMING-039, STREAMING-040, STREAMING-041, CONTRACT-020, CONTRACT-021
package pump

import (
	"net/http"

	"github.com/smahud/wrappers-go/internal/httpx"
)

// Native relays src to the client unmodified.
//
//   - Every upstream chunk is written and flushed exactly as received (STREAMING-003, STREAMING-014): no parsing,
//     no re-framing, no terminator invented or required. Upstream-sent error frames are ordinary bytes and the
//     stream ends exactly where the upstream ends.
//   - The head (status and headers, see applyHeaders for the SSE defaults an upstream header may override) is
//     flushed before the first body byte. A heartbeat comment may be inserted only on an idle tick, only in the
//     modes Opts.Heartbeat allows, and in HeartbeatBoundary mode only between frames.
//   - EOF returns (outcome, nil). A request context that ends, a failed write or a disconnect returns
//     ErrClientGone without panicking. An upstream read failure or read timeout after the head was written runs
//     the cleanup, calls OnFinish and then panics http.ErrAbortHandler, so the server tears the connection down
//     and the client sees a truncated chunked body with no terminal (STREAMING-015); with Opts.NoAbort the
//     error (errors.Is ErrUpstreamMidBody) is returned instead.
//
// src.Close runs exactly once on every path.
func Native(w *httpx.Writer, status int, h http.Header, src Source, o Opts) (Outcome, error) {
	r, err := begin(w, status, h, src, o, false)
	if err != nil {
		return Outcome{Status: statusOr200(status), End: EndClientGone, Err: err}, err
	}
	defer func() {
		// An unexpected panic (not the abort below) still releases the stream and reports the outcome.
		r.close()
		r.finish()
	}()
	err = r.relay()
	r.out.Err = err
	r.close()
	r.finish()
	if err != nil && !r.o.NoAbort && isMidBody(err) {
		panic(http.ErrAbortHandler)
	}
	return r.out, err
}

func isMidBody(err error) bool {
	_, ok := err.(*upstreamError)
	return ok
}

// relay is the native loop.
func (r *run) relay() error {
	for {
		ev := r.st.next()
		switch ev.kind {
		case evChunk:
			r.chunk(ev.data)
			if err := r.write(ev.data); err != nil {
				r.out.End = EndClientGone
				return err
			}
			if err := r.afterChunk(); err != nil {
				r.out.End = EndClientGone
				return err
			}
		case evIdle:
			if err := r.idle(); err != nil {
				r.out.End = EndClientGone
				return err
			}
		case evEOF:
			r.out.End = EndEOF
			return nil
		case evCtx:
			r.out.End = EndClientGone
			return ErrClientGone
		case evReadTimeout:
			r.out.End = EndUpstream
			return upstreamFailure(ErrReadTimeout)
		case evErr:
			if r.o.ctx().Err() != nil {
				// the transport failed because the request context ended: that is a disconnect, not an upstream fault
				r.out.End = EndClientGone
				return ErrClientGone
			}
			r.out.End = EndUpstream
			return upstreamFailure(ev.err)
		}
	}
}
