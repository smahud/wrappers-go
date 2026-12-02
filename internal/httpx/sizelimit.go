// Parity: common/middleware.py:18-105 (RequestSizeLimiter) | AUTH-026, AUTH-027, AUTH-028, DEPLOY-039, CONTRACT-025
package httpx

import (
	"bytes"
	"io"
	"net/http"

	"github.com/smahud/wrappers-go/internal/envfile"
)

// DefaultMaxRequestBytes is the default of MAX_REQUEST_BYTES: 10 MiB.
const DefaultMaxRequestBytes int64 = 10 * 1024 * 1024

// MaxRequestBytes is int(os.environ.get("MAX_REQUEST_BYTES", "10485760")) evaluated once at boot (AUTH-026).
func MaxRequestBytes(v *envfile.View) (int64, error) {
	return v.Int("MAX_REQUEST_BYTES", DefaultMaxRequestBytes)
}

// SizeLimiter is the RequestSizeLimiter middleware. It applies to every method and path.
//
//  1. Any Content-Length value greater than max (header or parsed request) is rejected with 413 before a
//     byte of the body is read; unparsable or negative values are ignored.
//  2. Otherwise the body is read and counted regardless of headers: more than max bytes (chunked, missing or
//     understated Content-Length) is 413; exactly max is accepted.
//  3. A read failure before the body is complete (client disconnect) ends the request silently: no response,
//     downstream is not called.
//  4. The buffered body is replayed to the handler as one body. The request context is untouched, so a real
//     disconnect still cancels it; no disconnect is ever fabricated.
func SizeLimiter(max int64) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			w := AsWriter(rw)
			if declaredTooLarge(r, max) {
				writeTooLarge(w, max)
				return
			}
			var body []byte
			if r.Body != nil && r.Body != http.NoBody {
				var err error
				body, err = readCounted(r.Body, max)
				if err == errTooLarge {
					writeTooLarge(w, max)
					return
				}
				if err != nil {
					return // disconnect: nothing is sent, the app is not dispatched
				}
			} else if max < 0 {
				writeTooLarge(w, max)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			next.ServeHTTP(w, r)
		})
	}
}

type tooLargeError struct{}

func (tooLargeError) Error() string { return "request body too large" }

var errTooLarge error = tooLargeError{}

func declaredTooLarge(r *http.Request, max int64) bool {
	if r.ContentLength > max {
		return true
	}
	for _, v := range r.Header["Content-Length"] {
		if n, err := envfile.PyInt(v); err == nil && n > max && isASCII(v) {
			return true
		}
	}
	return false
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// readCounted reads the whole body but stops with errTooLarge as soon as more than max bytes were seen.
func readCounted(body io.Reader, max int64) ([]byte, error) {
	var buf bytes.Buffer
	chunk := make([]byte, 32*1024)
	var total int64
	for {
		n, err := body.Read(chunk)
		if n > 0 {
			total += int64(n)
			if total > max {
				return nil, errTooLarge
			}
			buf.Write(chunk[:n])
		}
		if err == io.EOF {
			return buf.Bytes(), nil
		}
		if err != nil {
			return nil, err
		}
	}
}
