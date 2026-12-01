// Parity: tests/e2e_runtime/mock_upstream.py:1-500 (scripted-step API replaces model-name programs) | DEPLOY-049, CONTRACT-051
package mockup

import (
	"fmt"
	"net/http"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/fault"
)

// Fault is a transport-level misbehaviour of a scripted step.
type Fault int

const (
	// FaultNone sends the response normally.
	FaultNone Fault = iota
	// FaultReset closes the socket with a TCP RST once FaultAt body bytes were
	// sent (FaultAt < 0: before the response head; 0: after the head).
	FaultReset
	// FaultHalfClose closes the write side (FIN) after FaultAt body bytes
	// without the chunked terminator, then keeps the socket open for reading.
	FaultHalfClose
	// FaultStall stops writing after FaultAt body bytes and holds the
	// connection until Release or Close.
	FaultStall
	// FaultNoHeaders accepts the request and never answers (header timeout).
	FaultNoHeaders
)

// Step is one scripted upstream answer.
type Step struct {
	Label  string
	Status int         // default 200
	Header http.Header // Content-Type defaults to application/json
	Body   []byte
	// Chunks, when set, is the explicit write plan and overrides Body.
	Chunks []fault.Segment
	// Plan overrides the server chunking plan for this step.
	Plan *fault.Plan
	// Delay is waited before the response head is sent.
	Delay   time.Duration
	Fault   Fault
	FaultAt int
	// Times is how many requests consume the step (0 or 1: one; -1: forever).
	Times int
}

// Match selects the requests a script queue applies to. Zero values match any
// inference request.
type Match struct {
	Path   string // exact path; "" = any inference endpoint
	Method string // "" = any
	Key    string // KeyLabel; "" = any
}

type queued struct {
	match Match
	steps []Step
	used  int // uses of steps[0]
}

// On registers a queue of steps for requests matching m. Queues are consulted
// in registration order; the first queue with steps left answers; when every
// queue is exhausted the model-selected mode answers.
func (s *Server) On(m Match, steps ...Step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queues = append(s.queues, &queued{match: m, steps: append([]Step(nil), steps...)})
}

// OnCall scripts the next generation requests regardless of path or key.
func (s *Server) OnCall(steps ...Step) { s.On(Match{}, steps...) }

// OnKey scripts the per-key response sequence of one credential (KeyLabel).
func (s *Server) OnKey(label string, steps ...Step) { s.On(Match{Key: label}, steps...) }

// OnPath scripts one exact path (any method).
func (s *Server) OnPath(path string, steps ...Step) { s.On(Match{Path: path}, steps...) }

// Pending returns how many scripted steps are still queued.
func (s *Server) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, q := range s.queues {
		n += len(q.steps)
	}
	return n
}

func (m Match) matches(r *Request) bool {
	if m.Method != "" && m.Method != r.Method {
		return false
	}
	if m.Key != "" && m.Key != r.KeyLabel {
		return false
	}
	if m.Path != "" {
		return m.Path == r.Path
	}
	return r.Dialect.Inference()
}

// nextStep pops the step answering r, or nil. Caller holds no lock.
func (s *Server) nextStep(r *Request) *Step {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.queues {
		if len(q.steps) == 0 || !q.match.matches(r) {
			continue
		}
		st := q.steps[0]
		q.used++
		if st.Times >= 0 && q.used >= max1(st.Times) {
			q.steps = q.steps[1:]
			q.used = 0
		}
		return &st
	}
	return nil
}

func max1(n int) int {
	if n < 1 {
		return 1
	}
	return n
}

// ---- step constructors for the upstream behaviours the wrappers must handle ----

// Respond answers with a fixed status and body.
func Respond(status int, body string) Step {
	return Step{Status: status, Body: []byte(body)}
}

// RetryAfterVariants are the Retry-After header values the wrappers must parse.
func RetryAfterVariants(now time.Time) map[string]string {
	return map[string]string{
		"seconds":   "7",
		"one":       "1",
		"zero":      "0",
		"negative":  "-5",
		"padded":    "  12  ",
		"float":     "1.5",
		"http-date": now.Add(90 * time.Second).UTC().Format(http.TimeFormat),
		"past-date": now.Add(-90 * time.Second).UTC().Format(http.TimeFormat),
		"garbage":   "soon",
		"huge":      "99999999",
	}
}

// RateLimit is a 429 with a Retry-After header value (omitted when empty).
func RateLimit(retryAfter string) Step {
	h := http.Header{}
	if retryAfter != "" {
		h.Set("Retry-After", retryAfter)
	}
	return Step{Label: "429", Status: 429, Header: h,
		Body: []byte(dumps(errBody("Rate limit exceeded", "rate_limit_error"), true))}
}

// InvalidKey is the OpenAI-style 401 for a rejected credential.
func InvalidKey() Step {
	return Step{Label: "401-invalid-key", Status: 401, Body: []byte(dumps(obj{{"error", obj{
		{"message", "Incorrect API key provided"}, {"type", "invalid_request_error"}, {"code", "invalid_api_key"}}}}, true))}
}

// InvalidKeyNIM is the NVIDIA NIM style 401 body.
func InvalidKeyNIM() Step {
	return Step{Label: "401-nim", Status: 401, Body: []byte(dumps(obj{
		{"status", 401}, {"title", "Unauthorized"}, {"detail", "Authentication failed"}}, true))}
}

// QuotaExceeded is a 429 whose body reports an exhausted quota.
func QuotaExceeded() Step {
	return Step{Label: "429-quota", Status: 429, Body: []byte(dumps(obj{{"error", obj{
		{"message", "You exceeded your current quota, please check your plan and billing details."},
		{"type", "insufficient_quota"}, {"code", "insufficient_quota"}}}}, true))}
}

// PaymentRequired is the OpenRouter-style 402 for exhausted credits.
func PaymentRequired() Step {
	return Step{Label: "402-credits", Status: 402, Body: []byte(dumps(obj{{"error", obj{
		{"message", "Insufficient credits. Add more using https://openrouter.ai/credits"}, {"code", 402}}}}, true))}
}

// Forbidden is a plain 403 permission error (not an anti-bot page).
func Forbidden() Step {
	return Step{Label: "403", Status: 403, Body: []byte(dumps(errBody("Forbidden: access to this model is not permitted", "permission_error"), true))}
}

// CloudflareChallenge is the 403 HTML anti-bot page of a transport block.
func CloudflareChallenge() Step {
	h := http.Header{}
	h.Set("Content-Type", "text/html; charset=UTF-8")
	h.Set("Server", "cloudflare")
	h.Set("CF-RAY", "8a1b2c3d4e5f6071-AMS")
	return Step{Label: "403-cloudflare", Status: 403, Header: h, Body: []byte(
		"<!DOCTYPE html>\n<html lang=\"en-US\"><head><title>Just a moment...</title></head>" +
			"<body><h1>Attention Required! | Cloudflare</h1>" +
			"<p>Sorry, you have been blocked. This website is using a security service to protect itself from online attacks. cf-ray: 8a1b2c3d4e5f6071</p>" +
			"</body></html>\n")}
}

// ServerError is a 5xx with a JSON error body.
func ServerError(status int) Step {
	return Step{Label: fmt.Sprintf("%d", status), Status: status, Body: []byte(dumps(errBody("mock upstream failure", "server_error"), true))}
}

// ModelNotFound is a 404 for an unknown model.
func ModelNotFound() Step {
	return Step{Label: "404-model", Status: 404, Body: []byte(dumps(obj{{"error", obj{
		{"message", "The model does not exist"}, {"type", "invalid_request_error"}, {"code", "model_not_found"}}}}, true))}
}

// Stream answers 200 text/event-stream with explicit writes.
func Stream(chunks ...fault.Segment) Step {
	h := http.Header{}
	h.Set("Content-Type", ctSSE)
	h.Set("Cache-Control", "no-cache")
	return Step{Label: "stream", Status: 200, Header: h, Chunks: chunks}
}

// Chunk builds one segment for Stream.
func Chunk(data string, delay time.Duration) fault.Segment {
	return fault.Segment{Data: []byte(data), Delay: delay}
}

// ResetAfter answers with a head and then a TCP RST after n body bytes.
func ResetAfter(n int, body string) Step {
	st := Stream(Chunk(body, 0))
	st.Label, st.Fault, st.FaultAt = "reset", FaultReset, n
	return st
}

// HalfCloseAfter truncates the body after n bytes with a FIN and no terminator.
func HalfCloseAfter(n int, body string) Step {
	st := Stream(Chunk(body, 0))
	st.Label, st.Fault, st.FaultAt = "half-close", FaultHalfClose, n
	return st
}

// StallAfter holds the connection open after n body bytes.
func StallAfter(n int, body string) Step {
	st := Stream(Chunk(body, 0))
	st.Label, st.Fault, st.FaultAt = "stall", FaultStall, n
	return st
}

// NeverRespond accepts the request and never sends a response head.
func NeverRespond() Step { return Step{Label: "no-headers", Fault: FaultNoHeaders} }
