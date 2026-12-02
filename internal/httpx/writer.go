// Parity: starlette/responses.py (response start/commit), starlette/middleware/base.py (headers set after call_next) | STREAMING-002, AUTH-037, CONTRACT-041
package httpx

import (
	"errors"
	"net/http"
)

// ErrCommitted is returned by Writer.Fail when the response head has already been handed to the connection.
var ErrCommitted = errors.New("httpx: response already committed")

// Writer wraps an http.ResponseWriter and makes the commit point explicit (design D9):
//
//   - WriteHeader records the status; the underlying WriteHeader is called exactly once, at commit.
//   - Commit happens on the first body byte, on Flush, or on Finish. Committed() is false until then, so a
//     caller that learns of an upstream failure before the first byte can still replace the response (Fail).
//   - OnCommit hooks run (last registered first, so inner layers act before outer ones, as with ASGI send
//     wrappers) immediately before the head is handed over; this is where response headers that Starlette
//     middleware set "after call_next" (X-Request-ID, CORS) are added.
//
// A Writer is used by one goroutine at a time (the handler goroutine); it is not safe for concurrent use.
type Writer struct {
	w         http.ResponseWriter
	status    int
	committed bool
	hooks     []func(*Writer)
	written   int64
	extra     int
}

// NewWriter wraps w.
func NewWriter(w http.ResponseWriter) *Writer { return &Writer{w: w} }

// AsWriter returns w itself when it already is a *Writer, otherwise a new Writer around it.
func AsWriter(w http.ResponseWriter) *Writer {
	if ww, ok := w.(*Writer); ok {
		return ww
	}
	return NewWriter(w)
}

// Unwrap returns the underlying ResponseWriter.
func (w *Writer) Unwrap() http.ResponseWriter { return w.w }

// Header returns the header map; it may be modified until the response is committed.
func (w *Writer) Header() http.Header { return w.w.Header() }

// WriteHeader records the status code. Only the first call before commit counts; later calls are ignored
// (and counted, see Superfluous) so that exactly one WriteHeader reaches the connection.
func (w *Writer) WriteHeader(code int) {
	if w.committed || w.status != 0 {
		w.extra++
		return
	}
	w.status = code
}

// Superfluous is the number of WriteHeader calls that were ignored.
func (w *Writer) Superfluous() int { return w.extra }

// OnCommit registers fn to run right before the head is committed. Hooks run in reverse registration order.
// Registering after commit is a no-op.
func (w *Writer) OnCommit(fn func(*Writer)) {
	if w.committed || fn == nil {
		return
	}
	w.hooks = append(w.hooks, fn)
}

// HookMark returns the number of pending OnCommit hooks. A layer that wants to later drop the hooks registered
// by the layers inside it (and keep its own and its outer layers') takes a mark before calling next.
func (w *Writer) HookMark() int { return len(w.hooks) }

// DiscardSince drops the pending OnCommit hooks registered after mark (see HookMark) and the staged,
// uncommitted status, so a replacement response is produced as if the inner layers had never run. It is a
// no-op after commit.
func (w *Writer) DiscardSince(mark int) {
	if w.committed {
		return
	}
	if mark < 0 {
		mark = 0
	}
	if mark < len(w.hooks) {
		w.hooks = w.hooks[:mark]
	}
	w.status = 0
}

// Committed reports whether the response head has been handed to the connection.
func (w *Writer) Committed() bool { return w.committed }

// Status is the committed status, or the pending one, or 0 when none was set yet.
func (w *Writer) Status() int { return w.status }

// BytesWritten is the number of body bytes written.
func (w *Writer) BytesWritten() int64 { return w.written }

func (w *Writer) commit() {
	if w.committed {
		return
	}
	for len(w.hooks) > 0 {
		fn := w.hooks[len(w.hooks)-1]
		w.hooks = w.hooks[:len(w.hooks)-1]
		fn(w)
	}
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.committed = true
	w.w.WriteHeader(w.status)
}

// Write commits the head and writes b. An empty write does not commit.
func (w *Writer) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	w.commit()
	n, err := w.w.Write(b)
	w.written += int64(n)
	return n, err
}

// Flush commits the head and flushes buffered bytes to the connection.
func (w *Writer) Flush() {
	w.commit()
	if f, ok := w.w.(http.Flusher); ok {
		f.Flush()
	}
}

// Finish commits the head of a response that wrote no body (net/http would send 200 here).
func (w *Writer) Finish() { w.commit() }

// Fail replaces whatever was staged with a complete error response. It is legal only before commit: after
// the first byte the status is on the wire and ErrCommitted is returned. Headers set so far are kept
// except the entity headers (Content-Type, Content-Length, Content-Encoding, Transfer-Encoding), which
// describe the replaced body; h (may be nil) is then applied with Set.
func (w *Writer) Fail(status int, h http.Header, body []byte) error {
	if w.committed {
		return ErrCommitted
	}
	hd := w.Header()
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Encoding", "Transfer-Encoding"} {
		hd.Del(k)
	}
	for k, vs := range h {
		hd.Del(k)
		for _, v := range vs {
			hd.Add(k, v)
		}
	}
	w.status = status
	if len(body) == 0 {
		w.commit()
		return nil
	}
	_, err := w.Write(body)
	return err
}
