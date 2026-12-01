// Parity: tests/e2e_runtime/mock_upstream.py:1-500 (request side) | CONTRACT-051 (recorder of design 5.2)
package mockup

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

// Dialect names the API surface a request addressed.
type Dialect string

// The dialects the mock serves.
const (
	DialectChat        Dialect = "chat"
	DialectCompletions Dialect = "completions"
	DialectMessages    Dialect = "messages"
	DialectResponses   Dialect = "responses"
	DialectEmbeddings  Dialect = "embeddings"
	DialectModels      Dialect = "models"
	DialectCatalog     Dialect = "catalog"
	DialectOther       Dialect = "other"
)

// Inference reports whether the dialect is a generation endpoint (the
// endpoints that scripted steps and the mode engine apply to).
func (d Dialect) Inference() bool {
	switch d {
	case DialectChat, DialectCompletions, DialectMessages, DialectResponses, DialectEmbeddings:
		return true
	}
	return false
}

// Request is one inbound request as the mock saw it.
type Request struct {
	Seq      int
	Time     time.Time
	Method   string
	Path     string
	RawQuery string
	Header   http.Header
	Body     []byte // exact bytes received
	KeyLabel string // sha256(Authorization or x-api-key)[:12], "" without credentials
	Dialect  Dialect
	Model    string // "model" member of a JSON body, if any
	Stream   bool   // "stream": true in the body
	Mode     string // mode selected by the model id
	Step     string // label of the scripted step that answered, "" for the mode engine
	// Outcome, filled when the handler returns.
	Status     int
	BytesSent  int
	ClientGone bool // the client closed the connection before the response ended
	Done       bool
}

// KeyLabel is the per-key label of a credential header value
// (sha256 hex, first 12 characters), used to key per-key response sequences.
func KeyLabel(credential string) string {
	if credential == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:])[:12]
}

func credentialOf(h http.Header) string {
	if v := h.Get("Authorization"); v != "" {
		return v
	}
	return h.Get("X-Api-Key")
}

func routeOf(method, path string) Dialect {
	p := strings.TrimPrefix(path, "/api")
	switch {
	case method == http.MethodPost && (p == "/v1/chat/completions" || p == "/chat/completions"):
		return DialectChat
	case method == http.MethodPost && (p == "/v1/completions" || p == "/completions"):
		return DialectCompletions
	case method == http.MethodPost && (p == "/v1/messages" || p == "/messages" || p == "/v1/messages/count_tokens"):
		return DialectMessages
	case method == http.MethodPost && (p == "/v1/responses" || p == "/responses"):
		return DialectResponses
	case method == http.MethodPost && (p == "/v1/embeddings" || p == "/embeddings"):
		return DialectEmbeddings
	case method == http.MethodGet && (p == "/v1/models" || p == "/models" || strings.HasPrefix(p, "/v1/models/")):
		return DialectModels
	case path == "/api/v1/key" || path == "/api/v1/credits" || path == "/api/v1/keys" || strings.HasPrefix(path, "/api/v1/keys/"):
		return DialectCatalog
	}
	return DialectOther
}

// Requests returns a copy of every recorded request in arrival order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Request, len(s.reqs))
	for i, r := range s.reqs {
		out[i] = r.clone()
	}
	return out
}

// RequestsTo returns the recorded requests for one exact path.
func (s *Server) RequestsTo(path string) []Request {
	var out []Request
	for _, r := range s.Requests() {
		if r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

// Inference returns the recorded generation requests.
func (s *Server) Inference() []Request {
	var out []Request
	for _, r := range s.Requests() {
		if r.Dialect.Inference() {
			out = append(out, r)
		}
	}
	return out
}

func (r *Request) clone() Request {
	c := *r
	c.Header = r.Header.Clone()
	c.Body = append([]byte(nil), r.Body...)
	return c
}

// WaitRequests blocks until at least n requests are recorded or the timeout passes.
func (s *Server) WaitRequests(n int, timeout time.Duration) bool {
	return waitFor(timeout, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.reqs) >= n
	})
}

// WaitDone blocks until n requests have finished (handler returned).
func (s *Server) WaitDone(n int, timeout time.Duration) bool {
	return waitFor(timeout, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		d := 0
		for _, r := range s.reqs {
			if r.Done {
				d++
			}
		}
		return d >= n
	})
}

func waitFor(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(2 * time.Millisecond)
	}
}
