// Parity: tests/e2e_runtime/soak.py:36-106, tests/e2e_runtime/hot_swap_acceptance.py (client abort/slow reader faults) | STREAMING-040, CONTRACT-051
package fault

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

// AbortMode selects how Client closes the connection when an abort triggers.
type AbortMode int

const (
	// AbortNone reads the whole response.
	AbortNone AbortMode = iota
	// AbortFIN closes the connection normally after AfterBytes body bytes.
	AbortFIN
	// AbortRST closes the connection with SO_LINGER 0 (TCP reset).
	AbortRST
)

// Options controls one raw request.
type Options struct {
	// Abort and AfterBytes stop reading after AfterBytes decoded body bytes
	// and close the socket as described by Abort.
	Abort      AbortMode
	AfterBytes int
	// SlowChunk and SlowEvery make the reader consume SlowChunk bytes per
	// SlowEvery (a slow reader exercising back-pressure).
	SlowChunk int
	SlowEvery time.Duration
	// Timeout bounds the whole exchange (default 10 s).
	Timeout time.Duration
	// HeaderTimeout bounds the wait for the response head (default Timeout).
	HeaderTimeout time.Duration
}

// Response is the outcome of Client.Do.
type Response struct {
	Status  int
	Header  http.Header
	Body    []byte // decoded body bytes read before any abort
	Aborted bool   // the client closed the socket on purpose
	// TruncatedErr is the read error that ended the body early (unexpected
	// EOF, connection reset), nil when the body ended cleanly.
	TruncatedErr error
}

// Client speaks HTTP/1.1 over a plain TCP socket so tests control exactly when
// the socket closes and how fast the body is read.
type Client struct{ Addr string }

// Do sends one request with Connection: close and reads the response.
func (c Client) Do(method, path string, hdr http.Header, body []byte, o Options) (*Response, error) {
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Second
	}
	if o.HeaderTimeout <= 0 {
		o.HeaderTimeout = o.Timeout
	}
	conn, err := net.DialTimeout("tcp", c.Addr, o.Timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(o.Timeout))
	var req bytes.Buffer
	fmt.Fprintf(&req, "%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n", method, path, c.Addr)
	for k, vs := range hdr {
		for _, v := range vs {
			fmt.Fprintf(&req, "%s: %s\r\n", k, v)
		}
	}
	if body != nil {
		fmt.Fprintf(&req, "Content-Length: %d\r\n", len(body))
	}
	req.WriteString("\r\n")
	req.Write(body)
	if _, err := conn.Write(req.Bytes()); err != nil {
		return nil, err
	}
	br := bufio.NewReader(conn)
	_ = conn.SetReadDeadline(time.Now().Add(o.HeaderTimeout))
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return nil, err
	}
	_ = conn.SetReadDeadline(time.Now().Add(o.Timeout))
	out := &Response{Status: resp.StatusCode, Header: resp.Header}
	buf := make([]byte, 32*1024)
	if o.SlowChunk > 0 {
		buf = buf[:o.SlowChunk]
	}
	for {
		want := len(buf)
		if o.Abort != AbortNone {
			if left := o.AfterBytes - len(out.Body); left < want {
				want = left
			}
			if want <= 0 {
				out.Aborted = true
				closeAs(conn, o.Abort)
				_ = resp.Body.Close()
				return out, nil
			}
		}
		n, rerr := resp.Body.Read(buf[:want])
		out.Body = append(out.Body, buf[:n]...)
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				out.TruncatedErr = rerr
			}
			_ = resp.Body.Close()
			return out, nil
		}
		if o.SlowEvery > 0 {
			time.Sleep(o.SlowEvery)
		}
	}
}

// ContentLengthOf returns the declared length or -1.
func ContentLengthOf(h http.Header) int {
	if v := h.Get("Content-Length"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return -1
}

func closeAs(c net.Conn, m AbortMode) {
	if m == AbortRST {
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetLinger(0)
		}
	}
	_ = c.Close()
}
