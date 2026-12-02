// Parity: dashboard/app.py:604-643; dashboard/index.html:1975-1992 | DASHBOARD-026, DASHBOARD-035, DEPLOY-055

package dashboardd

import (
	"context"
	"net/http"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
)

const (
	streamRetry = "retry: 3000\n\n"
	streamError = "event: error\ndata: {\"message\":\"status stream unavailable\"}\n\n"
)

// statusStream is GET /api/status/stream: `retry: 3000`, then one `event: status` frame per cycle built from the
// shared cache, a pause of StreamInterval between frames, and a single generic error frame (no detail) before the
// stream ends when a snapshot cannot be built. The 200 head is committed with the first chunk, so even an invalid
// wrappers.json produces an error event rather than a 503 (the original validates inside the generator).
func (s *Server) statusStream(w *httpx.Writer, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache") // replaced by the global no-store header at commit
	h.Set("X-Accel-Buffering", "no")
	if _, err := w.Write([]byte(streamRetry)); err != nil {
		return
	}
	w.Flush()
	ctx := r.Context()
	fwd := forwardedAuth(r)
	for {
		if ctx.Err() != nil || s.closing.Err() != nil {
			return
		}
		payload, err := s.collect(ctx, fwd)
		if err != nil {
			if ctx.Err() != nil || s.closing.Err() != nil {
				return
			}
			_, _ = w.Write([]byte(streamError))
			w.Flush()
			return
		}
		frame := make([]byte, 0, len(payload)+32)
		frame = append(frame, "event: status\ndata: "...)
		frame = append(frame, payload...)
		frame = append(frame, '\n', '\n')
		if _, err := w.Write(frame); err != nil {
			return
		}
		w.Flush()
		if !s.sleep(ctx, s.cfg.StreamInterval) {
			return
		}
	}
}

// sleep waits d or until the client goes away or the server closes; it reports whether the full wait elapsed.
func (s *Server) sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	case <-s.closing.Done():
		return false
	}
}
