// Parity: nvidia-python/src/main.py:2740-2759; nous/src/main.py:3187-3209; openrouter/src/main.py:998-1007 | AUTH-037, STREAMING-002, METRICS-017, DEPLOY-040, CONTRACT-041
package httpx

import (
	"fmt"
	"net/http"
	"time"

	"github.com/smahud/wrappers-go/internal/logx"
)

// ReqIDStyle selects how a wrapper names and formats the request id and latency headers.
type ReqIDStyle int

const (
	// ReqIDNvidia: X-Request-ID = inbound x-request-id when non-empty else a uuid4; X-Process-Time = "<ms:.2f>ms";
	// one log line per request.
	ReqIDNvidia ReqIDStyle = iota
	// ReqIDNous: X-Request-ID = inbound x-request-id (even when empty) else the literal "N/A"; X-Process-Time as
	// NVIDIA; one log line per request.
	ReqIDNous
	// ReqIDOpenRouter: x-request-id = inbound (even when empty) else a uuid4; x-process-time = "<seconds:.3f>"
	// with no unit; no log line.
	ReqIDOpenRouter
)

// ReqMetaConfig configures the request id / latency layer.
type ReqMetaConfig struct {
	Style ReqIDStyle
	// AppTitle is the FastAPI app title in the log line ("wrapper-nvidia", "wrapper-nous").
	AppTitle string
	// Log receives the per-request line (NVIDIA and Nous).
	Log *logx.Logger
	// Now is the clock (default time.Now); NewID generates the uuid (default NewUUID4).
	Now   func() time.Time
	NewID func() string
}

// ReqMeta sets the correlation and latency headers when the response STARTS (time to first response, not
// stream end) and overwrites any same-named header copied from upstream (STREAMING-002). The headers are added
// by an OnCommit hook, so they are present on every response that passes through this layer, streaming
// included, and on none that were produced outside of it (AUTH-037).
func ReqMeta(cfg ReqMetaConfig) Middleware {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	newID := cfg.NewID
	if newID == nil {
		newID = NewUUID4
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			w := AsWriter(rw)
			start := now()
			w.OnCommit(func(w *Writer) {
				elapsed := now().Sub(start)
				h := w.Header()
				if cfg.Style == ReqIDOpenRouter {
					rid, ok := headerPresent(r.Header, "X-Request-Id")
					if !ok {
						rid = newID()
					}
					h.Set("X-Request-Id", rid)
					h.Set("X-Process-Time", fmt.Sprintf("%.3f", elapsed.Seconds()))
					return
				}
				var rid string
				if cfg.Style == ReqIDNous {
					var ok bool
					if rid, ok = headerPresent(r.Header, "X-Request-Id"); !ok {
						rid = "N/A"
					}
				} else if rid, _ = headerPresent(r.Header, "X-Request-Id"); rid == "" {
					rid = newID()
				}
				ms := float64(elapsed) / float64(time.Millisecond)
				status := w.Status()
				if status == 0 {
					status = http.StatusOK
				}
				cfg.Log.Infof("[%s] request_id=%s method=%s path=%s latency=%.2fms status=%d",
					cfg.AppTitle, rid, r.Method, pathText(r.URL.Path), ms, status)
				h.Set("X-Process-Time", fmt.Sprintf("%.2fms", ms))
				h.Set("X-Request-Id", rid)
			})
			next.ServeHTTP(w, r)
		})
	}
}

// headerPresent is request.headers.get(name, default): the first value when the header exists, even if empty.
func headerPresent(h http.Header, name string) (string, bool) {
	if vs, ok := h[http.CanonicalHeaderKey(name)]; ok && len(vs) > 0 {
		return vs[0], true
	}
	return "", false
}
