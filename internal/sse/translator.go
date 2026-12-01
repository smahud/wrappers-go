// Parity: nous/src/main.py:1796-1905; nvidia-python/src/anthropic_compat.py:1039-1165; openrouter/src/main.py:3155-3190; common/compat.py:402-420 | STREAMING-012, CONTRACT-018
package sse

// Translator is the one interface of the stream path (design section 2.3). The pump feeds it frames from a Scanner and
// writes whatever it emits, flushing after each emitted slice.
//
//   - Frame is called for every scanner frame (including comments and empty frames; implementations skip what they do not
//     interpret). stop=true ends the stream after the emitted bytes (an upstream [DONE] or a terminal error frame).
//     A non-nil err is a translator failure; the pump then calls Fail.
//   - EOF is called when the upstream ended without a terminator; it emits the surface's closing events.
//   - Fail is called for idle timeouts, transport errors and context cancellation; it emits the surface's error terminal.
//
// emit receives bytes that are written to the client verbatim; implementations must not retain the slice after emit returns.
type Translator interface {
	Frame(f Frame, emit func([]byte)) (stop bool, err error)
	EOF(emit func([]byte))
	Fail(cause error, emit func([]byte))
}
