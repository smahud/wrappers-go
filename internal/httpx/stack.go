// Parity: starlette/applications.py:68-101 (middleware stack order); WRAPPER_CONTRACT.md:169-172 | AUTH-029, CONTRACT-029
package httpx

import (
	"net/http"
)

// HandlerFunc is a route handler. It receives the commit-tracking Writer of the request.
type HandlerFunc func(w *Writer, r *http.Request)

// ServeHTTP makes a HandlerFunc an http.Handler.
func (f HandlerFunc) ServeHTTP(w http.ResponseWriter, r *http.Request) { f(AsWriter(w), r) }

// Middleware wraps a handler. Implementations obtain the shared Writer with AsWriter and pass it on, so every
// layer sees one commit point.
type Middleware func(next http.Handler) http.Handler

// Layer is one named element of a stack. Names make the order of a wrapper's stack observable data (AUTH-029).
type Layer struct {
	Name string
	Wrap Middleware
}

// Stack is a list of layers, outermost first.
type Stack []Layer

// Names returns the layer names, outermost first.
func (s Stack) Names() []string {
	out := make([]string, len(s))
	for i, l := range s {
		out[i] = l.Name
	}
	return out
}

// Wrap applies the layers around h; the first layer ends up outermost.
func (s Stack) Wrap(h http.Handler) http.Handler {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i].Wrap != nil {
			h = s[i].Wrap(h)
		}
	}
	return h
}

// Layer names used by the presets.
const (
	LayerTracker = "tracker"
	LayerRecover = "recover"
	LayerAuth    = "auth"
	LayerLatency = "latency"
	LayerSize    = "size"
	LayerGuard   = "guard"
	LayerCORS    = "cors"
)

// Order of the application layers per wrapper, outermost first (AUTH-029). The Tracker and Recover layers
// always sit outside of these.
var (
	// NvidiaOrder: the auth middleware (which also rate limits) is outermost, then latency / X-Request-ID, the
	// size limiter, then CORS, then JSON guard.
	NvidiaOrder = []string{LayerAuth, LayerLatency, LayerSize, LayerCORS, LayerGuard}
	// OpenRouterOrder: auth + rate limit, size limiter, CORS, JSON guard; request id and latency headers are
	// added by the auth middleware after it passed the request on.
	OpenRouterOrder = []string{LayerAuth, LayerSize, LayerCORS, LayerGuard}
	// NousOrder: size limiter, JSON guard, CORS, latency / X-Request-ID; authentication and rate limiting
	// are per route (NousRoutePolicy), so 413 and 400 precede 401.
	NousOrder = []string{LayerSize, LayerGuard, LayerCORS, LayerLatency}
)

// Chain wraps h in mws, first = outermost.
func Chain(h http.Handler, mws ...Middleware) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}
