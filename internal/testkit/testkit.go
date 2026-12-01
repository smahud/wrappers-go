// Parity: docs/architecture/CORE_V2_DESIGN.md:277-282,305-308 (testkit.Boot of section 5.1, invariants of 5.6) | DEPLOY-049, CONTRACT-051
// Package testkit bundles the harness pieces a layer-2 test needs: a mock
// upstream, an isolated environment with fake credentials, loopback servers
// for the code under test, and the universal quiescence check run on cleanup.
package testkit

import (
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/inv"
	"github.com/smahud/wrappers-go/internal/testkit/isolation"
	"github.com/smahud/wrappers-go/internal/testkit/mockup"
)

// Harness owns everything started for one test and stops it on cleanup.
type Harness struct {
	T     testing.TB
	Mock  *mockup.Server
	Env   *isolation.Env
	Inv   *inv.Checker
	Local *inv.Scanner // secrets that must never appear in responses or logs
}

// New starts a mock upstream and an isolated environment, captures the
// quiescence baseline and registers cleanup (mock close, then AssertQuiescent).
func New(t testing.TB, cfg mockup.Config) *Harness {
	t.Helper()
	h := &Harness{T: t, Env: isolation.NewEnvDir(tempDir(t)), Local: inv.NewScanner()}
	h.Inv = inv.Start()
	m, err := mockup.New(cfg)
	if err != nil {
		t.Fatalf("mock upstream: %v", err)
	}
	h.Mock = m
	h.Inv.WatchMock(m)
	t.Cleanup(func() {
		m.Close()
		h.Inv.AssertQuiescent(t)
	})
	return h
}

func tempDir(t testing.TB) string { return t.TempDir() }

// Secrets registers fake credentials with the secret scanner.
func (h *Harness) Secrets(s ...string) { h.Local.Add(s...) }

// Server is a loopback HTTP server for the code under test.
type Server struct {
	URL  string
	Addr string
	srv  *http.Server
	wg   sync.WaitGroup
	once sync.Once
}

// Serve runs handler on 127.0.0.1:0; Close (also run on cleanup) stops it and
// waits for the serve goroutine.
func (h *Harness) Serve(handler http.Handler) *Server {
	h.T.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		h.T.Fatalf("listen: %v", err)
	}
	s := &Server{URL: "http://" + l.Addr().String(), Addr: l.Addr().String(), srv: &http.Server{Handler: handler}}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		_ = s.srv.Serve(l)
	}()
	h.T.Cleanup(s.Close)
	return s
}

// Close stops the server, closing every connection, and joins its goroutine.
func (s *Server) Close() {
	s.once.Do(func() {
		_ = s.srv.Close()
		s.wg.Wait()
	})
}

// Shutdown stops accepting and waits (bounded) for in-flight requests.
func (s *Server) Shutdown(d time.Duration) error {
	ctx, cancel := contextWithTimeout(d)
	defer cancel()
	return s.srv.Shutdown(ctx)
}
