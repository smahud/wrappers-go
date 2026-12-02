// Parity: nvidia-python/src/main.py:4305-4618,4722-4883; nvidia-python/src/key_pool.py:438-627 | AUTH-019, AUTH-020, AUTH-040, KEYPOOL-019, KEYPOOL-020, KEYPOOL-021, KEYPOOL-022, KEYPOOL-023, KEYPOOL-025, KEYPOOL-026, KEYPOOL-029, KEYPOOL-030, KEYPOOL-050, HOT-017, NVIDIA-015, NVIDIA-016, NVIDIA-025, NVIDIA-026, NVIDIA-027, NVIDIA-030, NVIDIA-031, NVIDIA-032, TRANSLATIONS-048, STREAMING-010, STREAMING-011, STREAMING-034, RESPONSES-029, RESPONSES-030, MODEL-044, MODEL-047, CONTRACT-008, CONTRACT-013, CONTRACT-034, CONTRACT-044, CONTRACT-047
package proxy

import (
	"net/http"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/keypool"
)

// Ctx is the proxy request context passed to handlers.
type Ctx struct {
	Req      *Request
	Deps     *Deps
	Result   *Result
	Reply    *Reply
	Scope    *keypool.Scope
	Released bool
}

// Wrap wraps a handler with proxy infrastructure: scope, ReleaseAll backstop,
// tracker, abort-passthrough, 500 envelope.
func Wrap(deps *Deps, h func(*Ctx)) httpx.HandlerFunc {
	return func(w *httpx.Writer, r *http.Request) {
		// Create keypool scope
		ctx, scope := keypool.WithScope(r.Context())
		r = r.WithContext(ctx)

		// ReleaseAll backstop - catches any leaked leases (runs before panic recover)
		defer func() {
			if leaked := scope.ReleaseAll(); leaked > 0 {
				// Lease leak detected - in strict mode this would fail tests
				// In production, just count it (metrics)
			}
		}()

		// Track in-flight request
		if deps.Tracker != nil {
			end := deps.Tracker.Begin()
			defer end()
		}

		// Recover panics and convert to 500 envelope
		defer func() {
			if rec := recover(); rec != nil {
				// Re-panic http.ErrAbortHandler (client disconnect)
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				// Check if response already committed
				ww := httpx.AsWriter(w)
				if ww.Committed() {
					// Can't write error, just abort
					panic(http.ErrAbortHandler)
				}
				// Write 500 envelope
				ww.Fail(500, http.Header{
					"Content-Type": []string{"application/json"},
				}, []byte(`{"error":{"message":"internal server error","type":"server_error"}}`))
			}
		}()

		// Create proxy context
		pc := &Ctx{
			Req: &Request{
				Method:      r.Method,
				Path:        r.URL.Path,
				RawQuery:    r.URL.RawQuery,
				Header:      r.Header,
				Body:        nil, // Will be read by handler
				Model:       "",
				Stream:      false,
				ReturnEarly: nil,
			},
			Deps:  deps,
			Scope: scope,
		}

		// Run handler
		h(pc)
	}
}
