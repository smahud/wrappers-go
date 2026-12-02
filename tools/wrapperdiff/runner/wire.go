// Parity: tests/e2e_runtime/soak.py:36-106 (raw client with abort and slow read), internal/testkit/fault/client.go | enabling WP09, owns no contract IDs
package runner

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/diff"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// hopHeaders are not recorded: they describe the connection, not the response.
var hopHeaders = map[string]bool{"connection": true, "keep-alive": true, "transfer-encoding": true, "content-length": true,
	"date": true, "server": true, "proxy-connection": true, "upgrade": true}

// requestBytes returns the body of r and its Content-Type default.
func requestBody(r scenario.Request) ([]byte, bool, error) {
	switch {
	case len(r.JSON) > 0:
		return []byte(r.JSON), true, nil
	case r.BodyB64 != "":
		b, err := base64.StdEncoding.DecodeString(r.BodyB64)
		return b, false, err
	case r.Body != "":
		return []byte(r.Body), false, nil
	}
	return nil, false, nil
}

func authHeaders(mode, token string) ([][2]string, error) {
	switch mode {
	case "", "valid":
		if token == "" {
			return nil, nil
		}
		return [][2]string{{"Authorization", "Bearer " + token}}, nil
	case "none":
		return nil, nil
	case "invalid":
		return [][2]string{{"Authorization", "Bearer wrong-" + token}}, nil
	case "x-api-key":
		return [][2]string{{"x-api-key", token}}, nil
	case "x-api-key-invalid":
		return [][2]string{{"x-api-key", "wrong-" + token}}, nil
	case "bearer-lower":
		return [][2]string{{"Authorization", "bearer " + token}}, nil
	case "raw":
		return [][2]string{{"Authorization", token}}, nil
	case "both-invalid":
		return [][2]string{{"Authorization", "Bearer wrong-" + token}, {"x-api-key", "wrong-" + token}}, nil
	}
	return nil, fmt.Errorf("unknown auth mode %q", mode)
}

// buildRequest renders the wire bytes of a request (head and, for fixed length
// bodies, the body) and the pieces of a chunked body.
func buildRequest(addr string, r scenario.Request, token string) (head []byte, pieces [][]byte, err error) {
	body, isJSON, err := requestBody(r)
	if err != nil {
		return nil, nil, err
	}
	method := r.Method
	if method == "" {
		method = "GET"
		if body != nil {
			method = "POST"
		}
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n", method, r.Path, addr)
	ah, err := authHeaders(r.Auth, token)
	if err != nil {
		return nil, nil, err
	}
	hdr := map[string]string{}
	for k, v := range r.Headers {
		hdr[k] = v
	}
	if isJSON {
		has := false
		for k := range hdr {
			if strings.EqualFold(k, "content-type") {
				has = true
			}
		}
		if !has {
			hdr["Content-Type"] = "application/json"
		}
	}
	names := make([]string, 0, len(hdr))
	for k := range hdr {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		fmt.Fprintf(&b, "%s: %s\r\n", k, hdr[k])
	}
	for _, kv := range ah {
		fmt.Fprintf(&b, "%s: %s\r\n", kv[0], kv[1])
	}
	for _, kv := range r.ExtraHeaders {
		fmt.Fprintf(&b, "%s: %s\r\n", kv[0], kv[1])
	}
	switch {
	case r.Chunk > 0:
		b.WriteString("Transfer-Encoding: chunked\r\n\r\n")
		for i := 0; i < len(body); i += r.Chunk {
			j := i + r.Chunk
			if j > len(body) {
				j = len(body)
			}
			pieces = append(pieces, []byte(fmt.Sprintf("%x\r\n%s\r\n", j-i, body[i:j])))
		}
		pieces = append(pieces, []byte("0\r\n\r\n"))
		return b.Bytes(), pieces, nil
	default:
		n := len(body)
		if r.DeclareLength != nil {
			n = *r.DeclareLength
		}
		if body != nil || method == "POST" || method == "PUT" || method == "PATCH" || r.DeclareLength != nil {
			fmt.Fprintf(&b, "Content-Length: %d\r\n", n)
		}
		b.WriteString("\r\n")
		b.Write(body)
		return b.Bytes(), nil, nil
	}
}

// errClass reduces a network error to a stable class, so two runtimes that fail
// the same way compare equal.
func errClass(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF) || strings.Contains(s, "unexpected EOF"):
		return "unexpected EOF"
	case errors.Is(err, io.EOF):
		return "eof"
	case strings.Contains(s, "reset"):
		return "reset"
	case strings.Contains(s, "timeout") || strings.Contains(s, "deadline"):
		return "timeout"
	case strings.Contains(s, "refused"):
		return "refused"
	}
	return "error: " + s
}

// do sends one request over a fresh TCP connection and records the response.
func do(addr string, r scenario.Request, token string) diff.Resp {
	out := diff.Resp{Name: r.Name}
	timeout := 20 * time.Second
	if r.TimeoutMs > 0 {
		timeout = time.Duration(r.TimeoutMs) * time.Millisecond
	}
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		out.Error = errClass(err)
		return out
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if r.RawB64 != "" {
		raw, derr := base64.StdEncoding.DecodeString(r.RawB64)
		if derr != nil {
			out.Error = "bad raw_b64"
			return out
		}
		if _, err := conn.Write(raw); err != nil {
			out.Error = errClass(err)
			return out
		}
	} else {
		head, pieces, berr := buildRequest(addr, r, token)
		if berr != nil {
			out.Error = berr.Error()
			return out
		}
		if _, err := conn.Write(head); err != nil {
			out.Error = errClass(err)
			return out
		}
		for _, p := range pieces {
			if _, err := conn.Write(p); err != nil {
				break // the server may answer (413) before the body ends; read its answer
			}
			time.Sleep(time.Millisecond)
		}
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		out.Error = errClass(err)
		return out
	}
	out.Status = resp.StatusCode
	out.Header = map[string][]string{}
	for k, vs := range resp.Header {
		l := strings.ToLower(k)
		if hopHeaders[l] {
			continue
		}
		out.Header[l] = append([]string(nil), vs...)
	}
	buf := make([]byte, 32*1024)
	if r.SlowMs > 0 {
		buf = buf[:64]
	}
	var body []byte
	for {
		want := len(buf)
		if r.AbortAfter > 0 {
			if left := r.AbortAfter - len(body); left < want {
				want = left
			}
			if want <= 0 {
				out.Aborted = true
				if r.AbortRST {
					if tc, ok := conn.(*net.TCPConn); ok {
						_ = tc.SetLinger(0)
					}
				}
				_ = conn.Close()
				break
			}
		}
		n, rerr := resp.Body.Read(buf[:want])
		body = append(body, buf[:n]...)
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				out.Truncated = errClass(rerr)
			}
			break
		}
		if r.SlowMs > 0 {
			time.Sleep(time.Duration(r.SlowMs) * time.Millisecond)
		}
	}
	_ = resp.Body.Close()
	out.Body = diff.Blob(body)
	return out
}
