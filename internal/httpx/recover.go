// Parity: starlette/middleware/errors.py (ServerErrorMiddleware); uvicorn (aborted response); WRAPPER_CONTRACT.md:169-172 | AUTH-029, CONTRACT-029
package httpx

import (
	"net/http"
	"runtime/debug"

	"github.com/smahud/wrappers-go/internal/logx"
)

// RecoverOptions configures Recover.
type RecoverOptions struct {
	// Respond writes the surface 500 envelope; it is called only while the response is uncommitted. The default
	// is Starlette's ServerErrorMiddleware reply: 500 text/plain "Internal Server Error".
	Respond func(w *Writer, r *http.Request)
	// Log receives one error line per recovered panic (never request headers or bodies).
	Log *logx.Logger
}

// Recover turns a handler panic into the 500 envelope. http.ErrAbortHandler is always re-panicked: it is the
// deliberate "cut the connection" signal of the native stream path (STREAMING-015). A panic after the first
// byte cannot be answered, so the connection is aborted the same way instead of being left half-finished.
func Recover(opts RecoverOptions) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			w := AsWriter(rw)
			// The 500 is Starlette's ServerErrorMiddleware reply: it is outermost, so it bypasses the CORS and
			// latency send-wrappers of the inner layers (AUTH-037). Their pending hooks are dropped on a panic.
			mark := w.HookMark()
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				if v == http.ErrAbortHandler {
					panic(v)
				}
				opts.Log.Errorf("[httpx] panic serving %s %s: %v\n%s", r.Method, pathText(r.URL.Path), v, debug.Stack())
				if w.Committed() {
					panic(http.ErrAbortHandler)
				}
				w.DiscardSince(mark)
				if opts.Respond != nil {
					opts.Respond(w, r)
				} else {
					_ = WritePlain(w, http.StatusInternalServerError, "Internal Server Error", nil)
				}
				w.Finish()
			}()
			next.ServeHTTP(w, r)
			// A handler that returned without a body (WriteHeader only, or headers only) has not committed yet:
			// hand the recorded status and the OnCommit headers to the connection now (STREAMING-002).
			w.Finish()
		})
	}
}
