// Parity: n/a (shared test helpers of the httpx package; contract tests live in the TestC_ functions)
package httpx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
)

// fakeEnv is a mutable environment for call-time reads. Safe for concurrent use.
type fakeEnv struct {
	mu sync.Mutex
	m  map[string]string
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

func (e *fakeEnv) Func() EnvFunc { return e.Get }

// fakeClock is a settable clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// resp is a captured HTTP response.
type resp struct {
	Status int
	Header http.Header
	Body   string
}

func (r resp) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Body), &m); err != nil {
		t.Fatalf("body is not a JSON object: %q (%v)", r.Body, err)
	}
	return m
}

// serve calls h in process with a request from the given peer and returns the captured response.
func serve(h http.Handler, method, target string, hdr http.Header, body []byte, peer string) resp {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rd)
	req.RemoteAddr = peer
	for k, vs := range hdr {
		req.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return resp{Status: res.StatusCode, Header: res.Header, Body: string(b)}
}

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Add(kv[i], kv[i+1])
	}
	return h
}

const loopback = "127.0.0.1:50000"

// echoHandler answers with a small JSON document so tests can see that the handler ran.
func echoHandler(w *Writer, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	out := obj("ok", "true", "path", r.URL.Path, "method", r.Method, "body_len", fmt.Sprint(len(b)))
	_ = WriteJSON(w, http.StatusOK, encode(out, 0), nil)
}

// rawExchange opens a TCP connection to the test server, writes raw, half-closes nothing and reads the
// response head and body of one HTTP/1.1 response.
func rawExchange(t *testing.T, srv *httptest.Server, raw string) (string, string) {
	t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	var head strings.Builder
	for {
		line, err := br.ReadString('\n')
		head.WriteString(line)
		if err != nil || line == "\r\n" {
			break
		}
	}
	var body strings.Builder
	h := strings.ToLower(head.String())
	switch {
	case strings.Contains(h, "transfer-encoding: chunked"):
		for {
			sz, err := br.ReadString('\n')
			if err != nil {
				break
			}
			var n int
			fmt.Sscanf(strings.TrimSpace(sz), "%x", &n)
			if n == 0 {
				break
			}
			buf := make([]byte, n)
			if _, err := io.ReadFull(br, buf); err != nil {
				break
			}
			body.Write(buf)
			br.ReadString('\n')
		}
	case strings.Contains(h, "content-length:"):
		var n int
		for _, l := range strings.Split(head.String(), "\r\n") {
			if strings.HasPrefix(strings.ToLower(l), "content-length:") {
				fmt.Sscanf(strings.TrimSpace(l[len("content-length:"):]), "%d", &n)
			}
		}
		buf := make([]byte, n)
		io.ReadFull(br, buf)
		body.Write(buf)
	}
	return head.String(), body.String()
}

// vectorPath locates tests/scenarios/WP06/<name> from the package directory.
func vectorPath(name string) string {
	return filepath.Join("..", "..", "tests", "scenarios", "WP06", name)
}

func readVectors(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(vectorPath(name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// withLiveEnv publishes a process-wide env view for the duration of a test and restores the previous one.
func withLiveEnv(t *testing.T, kv ...string) func(map[string]string) {
	t.Helper()
	prev := envfile.Current()
	set := func(m map[string]string) { envfile.Publish(envfile.NewView(m)) }
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	set(m)
	t.Cleanup(func() { envfile.Publish(prev) })
	return set
}

// newEnvView builds an envfile view from key/value pairs.
func newEnvView(kv ...string) *envfile.View {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return envfile.NewView(m)
}

func contextWithCancel(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithCancel(r.Context())
}
