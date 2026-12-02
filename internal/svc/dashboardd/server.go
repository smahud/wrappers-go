// Parity: dashboard/app.py:246-296,600-643 | DASHBOARD-001, DASHBOARD-002, DASHBOARD-003, DASHBOARD-004, DASHBOARD-005, DASHBOARD-006, DASHBOARD-009, DASHBOARD-025, DASHBOARD-026, DEPLOY-055

// Package dashboardd is the unified, read-only dashboard service (port 9106): the embedded control-room page,
// /api/status snapshots with a 5 s single-flight cache, the /api/status/stream server-sent events feed and the
// GET-only allow-listed proxy to the wrappers. wrappers.json is its only scope source; provider credentials never
// enter this process. It imports no inference package.
package dashboardd

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/scope"
	webdash "github.com/smahud/wrappers-go/web/dashboard"
)

// Config is the dashboard's injectable configuration; the zero value of every optional field is the original's
// behaviour.
type Config struct {
	// Repo is the directory that holds wrappers.json ("" = current directory).
	Repo string
	// ReadFile replaces os.ReadFile for wrappers.json (tests use it to prove nothing else is opened).
	ReadFile func(string) ([]byte, error)
	// Now is the wall clock (checked_at and the cache age); default time.Now.
	Now func() time.Time
	// CacheTTL is the status cache lifetime (5 s) and StreamInterval the SSE cadence (5 s).
	CacheTTL, StreamInterval time.Duration
	// ProbeHost is the only host ever contacted (127.0.0.1).
	ProbeHost string
	// FetcherPort and MCPPort are the hard-coded model-fetcher ports 8787 and 9100.
	FetcherPort, MCPPort int
	// ProxyWait bounds the wait for a proxy slot (2 s).
	ProxyWait time.Duration
	// Timeouts are the upstream timeouts of the original.
	Timeouts Timeouts
	// Transport replaces the upstream transport (tests); default is a direct loopback transport.
	Transport http.RoundTripper
	// HTML is the page body; default is the embedded reference index.html.
	HTML []byte
	// Tracker counts in-flight requests for shutdown; default a new one.
	Tracker *httpx.Tracker
	// Log receives one line per recovered panic.
	Log *logx.Logger
}

func (c *Config) defaults() {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.CacheTTL <= 0 {
		c.CacheTTL = 5 * time.Second
	}
	if c.StreamInterval <= 0 {
		c.StreamInterval = 5 * time.Second
	}
	if c.ProbeHost == "" {
		c.ProbeHost = "127.0.0.1"
	}
	if c.FetcherPort == 0 {
		c.FetcherPort = 8787
	}
	if c.MCPPort == 0 {
		c.MCPPort = 9100
	}
	if c.ProxyWait <= 0 {
		c.ProxyWait = 2 * time.Second
	}
	if c.Timeouts == (Timeouts{}) {
		c.Timeouts = defaultTimeouts()
	}
	if c.HTML == nil {
		c.HTML = webdash.IndexHTML
	}
	if c.Tracker == nil {
		c.Tracker = httpx.NewTracker()
	}
}

// Server is one dashboard instance.
type Server struct {
	cfg    Config
	src    *scope.Source
	client *http.Client

	poll, proxy, stream *slotPool

	cache     statusCache
	closing   context.Context
	closeNow  context.CancelFunc
	refreshes sync.WaitGroup
	closeOnce sync.Once
}

// New builds a Server. It starts nothing: refresh goroutines exist only while a snapshot is being built.
func New(cfg Config) *Server {
	cfg.defaults()
	s := &Server{
		cfg:    cfg,
		src:    &scope.Source{Repo: cfg.Repo, ReadFile: cfg.ReadFile},
		client: newClient(cfg.Transport),
		poll:   newSlotPool(8), proxy: newSlotPool(8), stream: newSlotPool(8),
	}
	s.closing, s.closeNow = context.WithCancel(context.Background())
	return s
}

// Tracker is the in-flight request tracker used by the handler stack.
func (s *Server) Tracker() *httpx.Tracker { return s.cfg.Tracker }

// SlotsFree reports the unused slots of the poll, proxy and SSE pools (all 8 when idle).
func (s *Server) SlotsFree() (poll, proxy, stream int) {
	return s.poll.Free(), s.proxy.Free(), s.stream.Free()
}

// Close cancels every in-flight refresh, waits for them and closes idle upstream connections, like the lifespan
// shutdown of the original. It is idempotent.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.closeNow()
		s.refreshes.Wait()
		if t, ok := s.client.Transport.(interface{ CloseIdleConnections() }); ok {
			t.CloseIdleConnections()
		}
	})
}

// Routes registers the dashboard routes: GET only, exact paths, no slash redirect, no HEAD.
func (s *Server) Routes() *httpx.Router {
	rt := httpx.NewRouter()
	rt.Get("/health", s.health)
	rt.Get("/ready", s.ready)
	rt.Get("/", s.home)
	rt.Get("/dashboard", s.home)
	rt.Get("/api/status", s.apiStatus)
	rt.Get("/api/status/stream", s.statusStream)
	rt.Get("/wrappers/{name}/{path:path}", s.proxyHandler)
	return rt
}

// Handler is the full stack, outermost first: in-flight tracker, panic recovery, the global response headers,
// router. There is no CORS and no authentication on the dashboard itself.
func (s *Server) Handler() http.Handler {
	return httpx.Chain(s.Routes(),
		s.cfg.Tracker.Middleware(),
		httpx.Recover(httpx.RecoverOptions{Log: s.cfg.Log}),
		globalHeaders,
	)
}

// globalHeaders adds Cache-Control: no-store, X-Content-Type-Options: nosniff and Referrer-Policy: no-referrer
// to every response after the handler ran, so it overrides a handler-set Cache-Control (DASHBOARD-002).
func globalHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w := httpx.AsWriter(rw)
		w.OnCommit(func(w *httpx.Writer) {
			h := w.Header()
			h.Set("Cache-Control", "no-store")
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
		})
		next.ServeHTTP(w, r)
	})
}

func (s *Server) health(w *httpx.Writer, r *http.Request) {
	if _, herr := s.metadata(); herr != nil {
		writeHTTPError(w, herr)
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, []byte(`{"status":"ok","service":"wrapper-dashboard","read_only":true}`), nil)
}

func (s *Server) ready(w *httpx.Writer, r *http.Request) {
	if _, herr := s.metadata(); herr != nil {
		writeHTTPError(w, herr)
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, []byte(`{"ready":true,"service":"wrapper-dashboard","scope":"dashboard_service"}`), nil)
}

func (s *Server) home(w *httpx.Writer, r *http.Request) {
	if _, herr := s.metadata(); herr != nil {
		writeHTTPError(w, herr)
		return
	}
	h := http.Header{}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(s.cfg.HTML)))
	_ = w.Fail(http.StatusOK, h, s.cfg.HTML)
}

func (s *Server) apiStatus(w *httpx.Writer, r *http.Request) {
	res, err := s.collect(r.Context(), forwardedAuth(r))
	if err != nil {
		if herr, ok := err.(*httpError); ok {
			writeHTTPError(w, herr)
			return
		}
		if r.Context().Err() != nil {
			return // the client is gone
		}
		if s.closing.Err() != nil {
			writeHTTPError(w, &httpError{http.StatusServiceUnavailable, "Dashboard is shutting down"})
			return
		}
		panic(err) // an unexpected refresh failure is a 500 like an uncaught exception
	}
	_ = httpx.WriteJSON(w, http.StatusOK, res, nil)
}
