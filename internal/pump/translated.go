// Parity: common/compat.py:270-338 (_chunks_with_heartbeat, translate_* adapters), nous/src/main.py:1768-1946, openrouter/src/main.py:1329-1371,3153-3190, nvidia-python/src/anthropic_compat.py:1039-1165 | STREAMING-003, STREAMING-004, STREAMING-006, STREAMING-008, STREAMING-038, STREAMING-039, STREAMING-040, STREAMING-041, CONTRACT-020, CONTRACT-021
package pump

import (
	"net/http"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/sse"
)

// Translated runs a translated stream: upstream chunks go through an sse.Scanner into tx, and every slice tx
// emits is one wire write followed by a flush (translators emit whole frames, never half an event).
//
//   - tx.Frame is called for every scanner frame in order. stop=true ends the stream right after the bytes it
//     emitted: neither EOF nor Fail follows. A non-nil error (or an oversized frame) ends the stream through
//     tx.Fail.
//   - Upstream EOF: the unterminated tail frame (if any) goes through tx.Frame, then tx.EOF.
//   - Upstream failure or read timeout: the unterminated tail is offered to tx.Frame (the Nous translator
//     finalises a partial block before reporting the error), then tx.Fail(cause) emits the surface's error
//     terminal, and the returned error satisfies errors.Is(err, ErrUpstreamMidBody).
//   - The request context ending calls tx.Fail(ctx error) once (the emitted bytes go nowhere if the client left)
//     and returns ErrClientGone. A failed write returns ErrClientGone and calls nothing further, so a translator
//     never emits after a cancellation.
//
// Exactly one of {stop, EOF, Fail} ends a stream; each is invoked at most once. The upstream bytes are sniffed for
// usage and heartbeats follow Opts.Heartbeat; the pump itself never writes a terminal frame. src.Close runs
// exactly once on every path.
func Translated(w *httpx.Writer, status int, h http.Header, src Source, tx sse.Translator, o Opts) (Outcome, error) {
	r, err := begin(w, status, h, src, o, true)
	if err != nil {
		return Outcome{Status: statusOr200(status), End: EndClientGone, Err: err}, err
	}
	defer func() {
		r.close()
		r.finish()
	}()
	err = r.translate(tx)
	r.out.Err = err
	r.close()
	r.finish()
	return r.out, err
}

func (r *run) translate(tx sse.Translator) error {
	sc := sse.NewScanner(r.o.MaxFrame)
	emit := func(b []byte) {
		if len(b) > 0 {
			_ = r.write(b) // a failure is sticky in r.werr and checked after each translator call
		}
	}
	// frames feeds frames to the translator; stop reports a translator stop, err a translator failure.
	frames := func(fs []sse.Frame) (stop bool, err error) {
		for _, f := range fs {
			s, ferr := tx.Frame(f, emit)
			if r.werr != nil {
				return false, r.werr
			}
			if ferr != nil {
				return false, ferr
			}
			if s {
				return true, nil
			}
		}
		return false, nil
	}
	// fail ends the stream through tx.Fail, then reports the cause.
	fail := func(cause, ret error, end End) error {
		tx.Fail(cause, emit)
		r.out.End = end
		return ret
	}
	// upstreamEnd offers the truncated tail, then fails with the cause.
	upstreamEnd := func(cause error) error {
		stop, err := frames(sc.Flush())
		switch {
		case r.werr != nil:
			r.out.End = EndClientGone
			return r.werr
		case stop:
			r.out.End = EndStopped
			return nil
		case err != nil:
			return fail(err, err, EndTranslator)
		}
		return fail(cause, upstreamFailure(cause), EndUpstream)
	}
	for {
		ev := r.st.next()
		switch ev.kind {
		case evChunk:
			r.chunk(ev.data)
			fs, ferr := sc.Feed(ev.data)
			stop, err := frames(fs)
			switch {
			case r.werr != nil:
				r.out.End = EndClientGone
				return r.werr
			case err != nil:
				return fail(err, err, EndTranslator)
			case stop:
				r.out.End = EndStopped
				return nil
			case ferr != nil:
				return fail(ferr, ferr, EndTranslator)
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
			stop, err := frames(sc.Flush())
			switch {
			case r.werr != nil:
				r.out.End = EndClientGone
				return r.werr
			case err != nil:
				return fail(err, err, EndTranslator)
			case stop:
				r.out.End = EndStopped
				return nil
			}
			tx.EOF(emit)
			r.out.End = EndEOF
			if r.werr != nil {
				r.out.End = EndClientGone
				return r.werr
			}
			return nil
		case evCtx:
			tx.Fail(ev.err, emit)
			r.out.End = EndClientGone
			return ErrClientGone
		case evReadTimeout:
			return upstreamEnd(ErrReadTimeout)
		case evErr:
			if r.o.ctx().Err() != nil {
				tx.Fail(r.o.ctx().Err(), emit)
				r.out.End = EndClientGone
				return ErrClientGone
			}
			return upstreamEnd(ev.err)
		}
	}
}
