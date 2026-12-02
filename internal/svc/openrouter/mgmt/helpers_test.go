// Parity: n/a (shared test helpers of the mgmt package; the contract tests are the TestC_ functions)
package mgmt

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
)

const (
	loopbackPeer = "127.0.0.1:50000"
	remotePeer   = "203.0.113.9:44321"
	fakeMgmtTok  = "test-mgmt-token"
	fakeProvKey  = "test-provisioning-key"
	fixedUnix    = 1700000000
)

// fakeEnv is a mutable environment. Safe for concurrent use.
type fakeEnv struct {
	mu    sync.Mutex
	m     map[string]string
	reads []string
}

func newEnv(kv ...string) *fakeEnv {
	e := &fakeEnv{m: map[string]string{}}
	for i := 0; i+1 < len(kv); i += 2 {
		e.m[kv[i]] = kv[i+1]
	}
	return e
}

func (e *fakeEnv) Get(name string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.reads = append(e.reads, name)
	return e.m[name]
}

func (e *fakeEnv) Set(name, v string) {
	e.mu.Lock()
	e.m[name] = v
	e.mu.Unlock()
}

func (e *fakeEnv) Unset(name string) {
	e.mu.Lock()
	delete(e.m, name)
	e.mu.Unlock()
}

func (e *fakeEnv) Read() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.reads...)
}

// recorded is one request seen by the fake Provisioning API.
type recorded struct {
	Method   string
	Path     string
	RawQuery string
	Header   http.Header
	Body     []byte
}

// step programs the answer to one upstream call.
type step struct {
	Status      int
	ContentType string // "" = no Content-Type header
	Body        []byte
}

// fakeProv is a loopback stand-in for the OpenRouter Provisioning API that records every request.
type fakeProv struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []recorded
	plan func(n int, r recorded) step
}

func newProv(t *testing.T) *fakeProv {
	t.Helper()
	p := &fakeProv{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rc := recorded{Method: r.Method, Path: r.URL.EscapedPath(), RawQuery: r.URL.RawQuery, Header: r.Header.Clone(), Body: b}
		p.mu.Lock()
		p.reqs = append(p.reqs, rc)
		n := len(p.reqs)
		plan := p.plan
		p.mu.Unlock()
		st := step{Status: 200, ContentType: "application/json", Body: []byte(`{"data":[]}`)}
		if plan != nil {
			st = plan(n, rc)
		}
		if st.ContentType != "" {
			w.Header().Set("Content-Type", st.ContentType)
		} else {
			w.Header()["Content-Type"] = nil
		}
		w.WriteHeader(st.Status)
		_, _ = w.Write(st.Body)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakeProv) base() string { return p.srv.URL + "/api/v1/keys" }

func (p *fakeProv) Requests() []recorded {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]recorded(nil), p.reqs...)
}

func (p *fakeProv) only(t *testing.T) recorded {
	t.Helper()
	rs := p.Requests()
	if len(rs) != 1 {
		t.Fatalf("upstream saw %d requests, want exactly 1: %+v", len(rs), rs)
	}
	return rs[0]
}

func (p *fakeProv) program(f func(n int, r recorded) step) {
	p.mu.Lock()
	p.plan = f
	p.mu.Unlock()
}

func jsonStep(status int, body string) step {
	return step{Status: status, ContentType: "application/json", Body: []byte(body)}
}

// svc is a mounted management surface behind httpx.Recover (the layer that turns the deliberate handler
// panics into Starlette's 500), aimed at a fake Provisioning API.
type svc struct {
	t      *testing.T
	env    *fakeEnv
	prov   *fakeProv
	router *httpx.Router
	h      http.Handler

	mu       sync.Mutex
	statuses []int
}

func newSvc(t *testing.T, tune ...func(*Deps)) *svc {
	t.Helper()
	return newSvcWithEnv(t, newEnv(
		"OPENROUTER_MANAGEMENT_TOKEN", fakeMgmtTok,
		"OPENROUTER_MANAGEMENT_KEY", fakeProvKey,
	), tune...)
}

func newSvcWithEnv(t *testing.T, env *fakeEnv, tune ...func(*Deps)) *svc {
	t.Helper()
	s := &svc{t: t, prov: newProv(t), env: env}
	d := Deps{
		Enabled: true,
		Env:     s.env.Get,
		BaseURL: s.prov.base(),
		Now:     func() time.Time { return time.Unix(fixedUnix, 0) },
		RecordError: func(status int) {
			s.mu.Lock()
			s.statuses = append(s.statuses, status)
			s.mu.Unlock()
		},
	}
	for _, f := range tune {
		f(&d)
	}
	s.router = httpx.NewRouter()
	Mount(s.router, d)
	s.h = httpx.Recover(httpx.RecoverOptions{})(s.router)
	return s
}

func (s *svc) Errors() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.statuses...)
}

type result struct {
	Status int
	Header http.Header
	Body   string
}

func authHdr() http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+fakeMgmtTok)
	return h
}

// req issues an in-process request. A non-empty body is sent with a Content-Length header (what a wire client
// sends); noCL removes the header, simulating a chunked request.
type opts struct {
	hdr  http.Header
	peer string
	noCL bool
}

func (s *svc) do(method, path, body string, o opts) result {
	s.t.Helper()
	return doOn(s.h, method, path, body, o)
}

// doOn issues an in-process request against h.
func doOn(h http.Handler, method, path, body string, o opts) result {
	if o.hdr == nil {
		o.hdr = authHdr()
	}
	if o.peer == "" {
		o.peer = loopbackPeer
	}
	var rd io.Reader
	if body != "" {
		rd = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, path, rd)
	req.RemoteAddr = o.peer
	for k, vs := range o.hdr {
		req.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
	}
	if body != "" {
		if o.noCL {
			req.ContentLength = -1
			req.Header.Del("Content-Length")
		} else {
			req.Header.Set("Content-Length", strconv.Itoa(len(body)))
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return result{Status: res.StatusCode, Header: res.Header, Body: string(b)}
}

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }

func (s *svc) post(path, body string) result  { return s.do(http.MethodPost, path, body, opts{}) }
func (s *svc) get(path string) result         { return s.do(http.MethodGet, path, "", opts{}) }
func (s *svc) patch(path, body string) result { return s.do(http.MethodPatch, path, body, opts{}) }
func (s *svc) delete(path string) result      { return s.do(http.MethodDelete, path, "", opts{}) }
func ctOf(r result) string                    { return r.Header.Get("Content-Type") }
func bodyOf(r recorded) string                { return string(r.Body) }
func assertEq(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s:\n got  %q\n want %q", what, got, want)
	}
}

func assertStatus(t *testing.T, r result, want int) {
	t.Helper()
	if r.Status != want {
		t.Fatalf("status = %d, want %d (body %q)", r.Status, want, r.Body)
	}
}
