// Parity: nvidia-python/src/main.py:1930-1935; openrouter/src/main.py:428-432; nous/src/main.py:2971 | AUTH-023, CONTRACT-031
package httpx

import (
	"crypto/rand"
	"fmt"
	"net"
	"net/http"
)

// ClientIP is the socket peer host and nothing else: X-Forwarded-For and X-Real-IP are never trusted
// (AUTH-023). A request without a peer address yields "unknown". IPv4 and IPv6 literals are separate
// keys; nothing is normalised.
func ClientIP(r *http.Request) string {
	if r == nil || r.RemoteAddr == "" {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if host == "" {
		return "unknown"
	}
	return host
}

// NewUUID4 returns a random RFC 4122 version 4 UUID in the 36-character hyphenated form of Python's
// str(uuid.uuid4()).
func NewUUID4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on supported platforms; a zero id is still a valid header value.
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
