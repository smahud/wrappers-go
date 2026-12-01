// Parity: tests/e2e_runtime/mock_upstream.py:263-500 (build_app, routes, models, embeddings) | DEPLOY-049, CONTRACT-051
package mockup

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/fault"
)

// Config tunes a Server. The zero value is usable.
type Config struct {
	// Now returns the unix time stamped into "created" members (default wall clock).
	Now func() int64
	// SlowGap is the idle gap of the slow mode (reference: 1.2 s).
	SlowGap time.Duration
	// Plan is the default chunking plan (default: natural writes).
	Plan fault.Plan
	// MaxBody bounds the recorded request body (default 64 MiB).
	MaxBody int64
}

// ConnStats counts TCP connections accepted by the mock.
type ConnStats struct{ Opened, Closed, Open int }

// Server is the controlled mock upstream.
type Server struct {
	cfg  Config
	ln   *trackListener
	srv  *http.Server
	done chan struct{}

	active  sync.WaitGroup
	release chan struct{}
	relOnce sync.Once

	mu     sync.Mutex
	plan   fault.Plan
	reqs   []*Request
	onceN  int
	queues []*queued
	models []byte
	closed bool
}

// New starts a mock on 127.0.0.1 with an ephemeral port.
func New(cfg Config) (*Server, error) {
	if cfg.Now == nil {
		cfg.Now = func() int64 { return time.Now().Unix() }
	}
	if cfg.SlowGap <= 0 {
		cfg.SlowGap = 1200 * time.Millisecond
	}
	if cfg.MaxBody <= 0 {
		cfg.MaxBody = 64 << 20
	}
	if cfg.Plan.Name == "" {
		cfg.Plan = fault.Natural()
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, plan: cfg.Plan, release: make(chan struct{}), done: make(chan struct{})}
	s.ln = newTrackListener(l)
	s.srv = &http.Server{Handler: http.HandlerFunc(s.handle), ErrorLog: log.New(io.Discard, "", 0)}
	go func() {
		defer close(s.done)
		_ = s.srv.Serve(s.ln)
	}()
	return s, nil
}

// URL is the base URL ("http://127.0.0.1:port"), without a path.
func (s *Server) URL() string { return "http://" + s.ln.Addr().String() }

// Addr is host:port.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// SetPlan changes the default chunking plan for later responses.
func (s *Server) SetPlan(p fault.Plan) {
	s.mu.Lock()
	s.plan = p
	s.mu.Unlock()
}

// SetModels overrides the body of GET /v1/models and /models.
func (s *Server) SetModels(body []byte) {
	s.mu.Lock()
	s.models = append([]byte(nil), body...)
	s.mu.Unlock()
}

// Clear forgets recorded requests, queued steps and the http429once counter.
func (s *Server) Clear() {
	s.mu.Lock()
	s.reqs, s.queues, s.onceN = nil, nil, 0
	s.mu.Unlock()
}

// Release wakes every stalled or never-answering handler; they abort their
// connections. Close calls it.
func (s *Server) Release() { s.relOnce.Do(func() { close(s.release) }) }

// Conns reports accepted/closed connection counts.
func (s *Server) Conns() ConnStats { return s.ln.stats() }

// WaitConnsClosed waits until every accepted connection is closed.
func (s *Server) WaitConnsClosed(timeout time.Duration) bool {
	return waitFor(timeout, func() bool { return s.Conns().Open == 0 })
}

// Close stops the server, aborts every connection and waits for every handler.
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	s.Release()
	_ = s.srv.Close()
	s.ln.closeAll()
	<-s.done
	s.active.Wait()
}

func (s *Server) nextOnce() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onceN++
	return s.onceN
}

func (s *Server) currentPlan() fault.Plan {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.plan
}

// ---- request handling ----

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.active.Add(1)
	defer s.active.Done()
	body, _ := io.ReadAll(io.LimitReader(r.Body, s.cfg.MaxBody))
	rec := &Request{Time: time.Now(), Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery,
		Header: r.Header.Clone(), Body: body, KeyLabel: KeyLabel(credentialOf(r.Header)),
		Dialect: routeOf(r.Method, r.URL.Path)}
	var parsed interface{}
	var perr error
	if rec.Dialect.Inference() {
		parsed, perr = decodeOrdered(body)
		if o, ok := parsed.(obj); ok && perr == nil {
			if m, ok := o.get("model"); ok {
				rec.Model, _ = m.(string)
			}
			if st, ok := o.get("stream"); ok {
				rec.Stream, _ = st.(bool)
			}
		}
		rec.Mode = ModeFor(rec.Model)
	}
	s.mu.Lock()
	rec.Seq = len(s.reqs) + 1
	s.reqs = append(s.reqs, rec)
	s.mu.Unlock()
	cw := &countingWriter{ResponseWriter: w}
	defer func() {
		s.mu.Lock()
		rec.Status, rec.BytesSent, rec.Done = cw.status, cw.n, true
		if r.Context().Err() != nil || cw.werr != nil {
			rec.ClientGone = true
		}
		s.mu.Unlock()
	}()

	if st := s.nextStep(rec); st != nil {
		s.mu.Lock()
		rec.Step = st.Label
		s.mu.Unlock()
		s.serveStep(cw, r, st)
		return
	}
	if rec.Dialect.Inference() && perr != nil {
		s.serveProgram(cw, r, jsonProgram(400, errBody("mock: invalid JSON body", "invalid_request_error")), s.currentPlan())
		return
	}
	s.serveProgram(cw, r, s.route(rec, parsed, r), s.currentPlan())
}

func (s *Server) route(rec *Request, parsed interface{}, r *http.Request) program {
	mode, model, stream := rec.Mode, rec.Model, rec.Stream
	switch rec.Dialect {
	case DialectChat, DialectCompletions:
		if p, ok := s.chatReject(mode, stream); ok {
			return p
		}
		if !stream {
			return s.chatJSON(mode, model, parsed)
		}
		return s.chatStream(mode)
	case DialectMessages:
		if strings.HasSuffix(rec.Path, "/count_tokens") {
			return jsonProgram(200, obj{{"input_tokens", 11}})
		}
		if p, ok := s.messagesReject(mode); ok {
			return p
		}
		if !stream {
			return s.messagesJSON(mode, model)
		}
		return s.messagesStream(mode, model)
	case DialectResponses:
		if p, ok := s.messagesReject(mode); ok {
			return p
		}
		if !stream {
			return s.responsesJSON(mode, model)
		}
		return s.responsesStream(mode, model)
	case DialectEmbeddings:
		n := 1
		if o, ok := parsed.(obj); ok {
			if in, ok := o.get("input"); ok {
				if l, ok := in.([]interface{}); ok {
					n = len(l)
				}
			}
		}
		data := make([]interface{}, n)
		for i := range data {
			data[i] = obj{{"object", "embedding"}, {"index", i}, {"embedding", []interface{}{0.1, 0.2, 0.3}}}
		}
		return jsonProgram(200, obj{{"object", "list"}, {"model", model}, {"data", data},
			{"usage", obj{{"prompt_tokens", 5}, {"total_tokens", 5}}}})
	case DialectModels:
		return s.modelsProgram(rec.Path)
	case DialectCatalog:
		return s.catalogProgram(rec)
	}
	return s.otherProgram(rec, r)
}

// ---- writing ----

type countingWriter struct {
	http.ResponseWriter
	status int
	n      int
	werr   error
}

func (c *countingWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = 200
	}
	n, err := c.ResponseWriter.Write(b)
	c.n += n
	if err != nil {
		c.werr = err
	}
	return n, err
}

func (c *countingWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// pause waits d, returning false when released, closed or the client left.
func (s *Server) pause(r *http.Request, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-s.release:
		return false
	case <-r.Context().Done():
		return false
	}
}

func (s *Server) serveProgram(w *countingWriter, r *http.Request, p program, plan fault.Plan) {
	segs := fault.Apply(plan, p.segs)
	total := 0
	for _, sg := range segs {
		total += len(sg.Data)
	}
	hdr := w.Header()
	for k, v := range p.header {
		hdr.Set(k, v)
	}
	if p.header["Content-Type"] == ctJSON {
		hdr.Set("Content-Length", fmt.Sprint(total))
	}
	w.WriteHeader(p.status)
	for _, sg := range segs {
		if !s.pause(r, sg.Delay) {
			return
		}
		if _, err := w.Write(sg.Data); err != nil {
			return
		}
		w.Flush()
	}
}

func (s *Server) serveStep(w *countingWriter, r *http.Request, st *Step) {
	if st.Fault == FaultNoHeaders {
		s.hold(r)
		panic(http.ErrAbortHandler)
	}
	if !s.pause(r, st.Delay) {
		return
	}
	status := st.Status
	if status == 0 {
		status = 200
	}
	segs := st.Chunks
	if segs == nil {
		segs = []fault.Segment{{Data: st.Body}}
	}
	plan := s.currentPlan()
	if st.Plan != nil {
		plan = *st.Plan
	}
	if st.Fault != FaultNone && st.FaultAt > 0 {
		// Make FaultAt a write boundary so the fault triggers on an exact byte.
		segs = fault.Apply(fault.At(st.FaultAt), fault.Apply(plan, segs))
	} else {
		segs = fault.Apply(plan, segs)
	}
	hdr := http.Header{}
	for k, vs := range st.Header {
		hdr[k] = append([]string(nil), vs...)
	}
	if hdr.Get("Content-Type") == "" {
		hdr.Set("Content-Type", ctJSON)
	}
	switch st.Fault {
	case FaultReset, FaultHalfClose:
		s.serveHijacked(w, r, status, hdr, segs, st)
		return
	}
	for k, vs := range hdr {
		w.Header()[k] = vs
	}
	if st.Fault == FaultNone && hdr.Get("Content-Type") == ctJSON {
		total := 0
		for _, sg := range segs {
			total += len(sg.Data)
		}
		w.Header().Set("Content-Length", fmt.Sprint(total))
	}
	w.WriteHeader(status)
	w.Flush()
	sent := 0
	for _, sg := range segs {
		if st.Fault == FaultStall && sent >= st.FaultAt {
			break
		}
		if !s.pause(r, sg.Delay) {
			return
		}
		if _, err := w.Write(sg.Data); err != nil {
			return
		}
		w.Flush()
		sent += len(sg.Data)
	}
	if st.Fault == FaultStall {
		s.hold(r)
		panic(http.ErrAbortHandler)
	}
}

// hold blocks until Release/Close or the client disconnects.
func (s *Server) hold(r *http.Request) {
	select {
	case <-s.release:
	case <-r.Context().Done():
	}
}

func (s *Server) serveHijacked(w *countingWriter, r *http.Request, status int, hdr http.Header, segs []fault.Segment, st *Step) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	if st.FaultAt < 0 {
		resetConn(conn)
		return
	}
	var head bytes.Buffer
	fmt.Fprintf(&head, "HTTP/1.1 %d %s\r\n", status, http.StatusText(status))
	keys := make([]string, 0, len(hdr))
	for k := range hdr {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range hdr[k] {
			fmt.Fprintf(&head, "%s: %s\r\n", k, v)
		}
	}
	head.WriteString("Transfer-Encoding: chunked\r\nConnection: close\r\n\r\n")
	bw := bufio.NewWriter(conn)
	bw.Write(head.Bytes())
	bw.Flush()
	_ = brw
	sent := 0
	for _, sg := range segs {
		if sent >= st.FaultAt {
			break
		}
		if !s.pause(r, sg.Delay) {
			return
		}
		fmt.Fprintf(bw, "%x\r\n", len(sg.Data))
		bw.Write(sg.Data)
		bw.WriteString("\r\n")
		if bw.Flush() != nil {
			return
		}
		sent += len(sg.Data)
	}
	w.status, w.n = status, sent
	if st.Fault == FaultReset {
		resetConn(conn)
		return
	}
	if tc := tcpOf(conn); tc != nil {
		_ = tc.CloseWrite()
	}
	// keep reading until the peer closes or the server is released
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, conn)
	}()
	select {
	case <-done:
	case <-s.release:
		conn.Close()
		<-done
	}
}

func resetConn(c net.Conn) {
	if tc := tcpOf(c); tc != nil {
		_ = tc.SetLinger(0)
	}
	_ = c.Close()
}

func tcpOf(c net.Conn) *net.TCPConn {
	for {
		switch x := c.(type) {
		case *net.TCPConn:
			return x
		case *trackConn:
			c = x.Conn
		default:
			return nil
		}
	}
}

// ---- connection accounting ----

type trackListener struct {
	net.Listener
	mu     sync.Mutex
	opened int
	closed int
	live   map[*trackConn]struct{}
}

func newTrackListener(l net.Listener) *trackListener {
	return &trackListener{Listener: l, live: map[*trackConn]struct{}{}}
}

func (l *trackListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc := &trackConn{Conn: c, l: l}
	l.mu.Lock()
	l.opened++
	l.live[tc] = struct{}{}
	l.mu.Unlock()
	return tc, nil
}

func (l *trackListener) stats() ConnStats {
	l.mu.Lock()
	defer l.mu.Unlock()
	return ConnStats{Opened: l.opened, Closed: l.closed, Open: l.opened - l.closed}
}

func (l *trackListener) closeAll() {
	l.mu.Lock()
	var live []*trackConn
	for c := range l.live {
		live = append(live, c)
	}
	l.mu.Unlock()
	for _, c := range live {
		_ = c.Close()
	}
}

type trackConn struct {
	net.Conn
	l    *trackListener
	once sync.Once
}

func (c *trackConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		c.l.mu.Lock()
		c.l.closed++
		delete(c.l.live, c)
		c.l.mu.Unlock()
	})
	return err
}

func segsOf(b []byte) []fault.Segment { return []fault.Segment{{Data: b}} }
