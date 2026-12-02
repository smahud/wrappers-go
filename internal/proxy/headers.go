// Parity: common/translations/shared.py:506-552; common/http_headers.py:12-30; nvidia-python/src/main.py:1923-1939 | TRANSLATIONS-048, NVIDIA-015, NVIDIA-016, CONTRACT-044
package proxy

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	// maxHeaderValueLen is the maximum length for a header value (matches Python's 8192)
	maxHeaderValueLen = 8192
)

// Hop-by-hop headers (RFC 7230) — must NOT be forwarded by proxies.
var hopByHopHeaders = map[string]bool{
	"connection":          true,
	"keep-alive":          true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"te":                  true,
	"trailer":             true,
	"trailers":            true,
	"transfer-encoding":   true,
	"upgrade":             true,
}

// Headers that the wrapper sets itself (must not be overwritten by client).
var wrapperOwnedHeaders = map[string]bool{
	"authorization":    true,
	"content-length":   true,
	"content-type":     true,
	"content-encoding": true,
	"host":             true,
	"accept-encoding":  true, // wrapper handles decompression
}

// Local client headers that must not be forwarded upstream.
var localClientHeaders = map[string]bool{
	"x-api-key": true,
	"api-key":   true,
	"cookie":    true,
	"forwarded": true,
	"x-real-ip": true,
	"via":       true,
}

// Compatibility export for older consumers. This documents familiar headers;
// it is not an allowlist controlling native forwarding.
var forwardHeaderAllowlist = map[string]bool{
	// OpenAI / Anthropic SDK identity
	"user-agent":                  true,
	"x-stainless-lang":            true,
	"x-stainless-package-version": true,
	"x-stainless-os":              true,
	"x-stainless-arch":            true,
	"x-stainless-runtime":         true,
	"x-stainless-runtime-version": true,
	"x-stainless-retry-count":     true,
	// Anthropic-specific
	"anthropic-version":                         true,
	"anthropic-beta":                            true,
	"anthropic-dangerous-direct-browser-access": true,
	// OpenAI-specific
	"openai-beta":         true,
	"openai-organization": true,
	"openai-project":      true,
	// Request tracing
	"x-request-id":     true,
	"x-correlation-id": true,
	"traceparent":      true,
	"tracestate":       true,
	// Client identity (for logging/metrics upstream)
	"x-client-id":  true,
	"x-session-id": true,
	// Content negotiation
	"accept":          true,
	"accept-language": true,
	// Caching (some upstreams honor these)
	"if-none-match":     true,
	"if-modified-since": true,
}

var validHeaderNameRegex = regexp.MustCompile(`^[!#$%&'*+\.^_\` + "`" + `|~0-9a-z-]+$`)

// buildForwardHeaders forwards end-to-end fields, including unknown SDK/protocol extensions.
// Local authentication, proxy identity and body/framing headers are replaced at the wrapper boundary.
// Every Connection-nominated field also belongs to this hop. `extra` is trusted wrapper configuration,
// so it may supply the provider credential or content type; it never revives hop-by-hop fields.
// Names are normalized to avoid duplicate keys with different capitalization.
// BuildForwardHeaders is the exported version of buildForwardHeaders for use in provider policies.
func BuildForwardHeaders(clientHeader http.Header, extra http.Header, targetURL string, requestPath string) http.Header {
	return buildForwardHeaders(clientHeader, extra, targetURL, requestPath)
}

func buildForwardHeaders(clientHeader http.Header, extra http.Header, targetURL string, requestPath string) http.Header {
	out := http.Header{}
	excluded := make(map[string]bool)
	for k := range hopByHopHeaders {
		excluded[k] = true
	}

	// Collect Connection-nominated headers from client
	if clientHeader != nil {
		if conn := clientHeader.Get("Connection"); conn != "" {
			for _, v := range strings.Split(conn, ",") {
				excluded[strings.TrimSpace(strings.ToLower(v))] = true
			}
		}
	}
	// Collect Connection-nominated headers from extra
	if extra != nil {
		if conn := extra.Get("Connection"); conn != "" {
			for _, v := range strings.Split(conn, ",") {
				excluded[strings.TrimSpace(strings.ToLower(v))] = true
			}
		}
	}

	process := func(h http.Header, trusted bool) {
		if h == nil {
			return
		}
		for key, values := range h {
			name := strings.ToLower(key)
			if len(values) == 0 {
				continue
			}
			// Join multiple values with comma per RFC 7230
			value := strings.Join(values, ",")
			if name == "" || value == "" || excluded[name] {
				continue
			}
			if !trusted && (wrapperOwnedHeaders[name] || localClientHeaders[name] || strings.HasPrefix(name, "x-forwarded-")) {
				continue
			}
			// Valid HTTP field names are tokens. Reject malformed names instead
			// of sending CR/LF or whitespace into another HTTP request.
			if !validHeaderNameRegex.MatchString(name) {
				continue
			}
			// Sanitize value
			out.Set(name, sanitizeHeaderValue(value))
		}
	}

	// Client headers first (untrusted), then extra (trusted) so extra can override
	process(clientHeader, false)
	process(extra, true)

	// x-request-id: generate if not provided by client (matches Python's generate_request_id)
	// Format: req_<unix_seconds>_<8_hex_chars>
	if out.Get("x-request-id") == "" {
		now := time.Now().Unix()
		randBytes := make([]byte, 4)
		if _, err := rand.Read(randBytes); err == nil {
			out.Set("x-request-id", "req_"+fmt.Sprintf("%d", now)+"_"+hex.EncodeToString(randBytes))
		} else {
			// Fallback if rand fails
			out.Set("x-request-id", "req_"+fmt.Sprintf("%d", now)+"_00000000")
		}
	}

	// NVCF-POLL-SECONDS for NVIDIA invocation API (native paths only)
	// Python: only for path.startswith('/v1/native/'), uses setdefault with client header or default '5'
	if targetURL != "" && strings.Contains(targetURL, "invocation.api.nvcf.nvidia.com") &&
		strings.HasPrefix(requestPath, "/v1/native/") {
		if out.Get("nvcf-poll-seconds") == "" {
			// Use client header value if present, otherwise default '5'
			val := "5"
			if clientHeader != nil {
				if clientVal := clientHeader.Get("NVCF-POLL-SECONDS"); clientVal != "" {
					val = clientVal
				}
			}
			out.Set("nvcf-poll-seconds", val)
		}
	}

	return out
}

// sanitizeHeaderValue sanitizes a header value for safe forwarding.
// Strips CR/LF (CRLF injection prevention), control chars (except tab), and truncates to maxHeaderValueLen.
func sanitizeHeaderValue(value string) string {
	if value == "" {
		return ""
	}
	s := value
	// Strip CR/LF and other control chars (except tab, which is allowed in headers).
	var b strings.Builder
	b.Grow(len(s))
	for _, c := range s {
		if c == '\t' || (c >= 32 && c != 127) {
			b.WriteRune(c)
		}
	}
	result := b.String()
	// Truncate to maxHeaderValueLen (8192) like Python
	if len(result) > maxHeaderValueLen {
		result = result[:maxHeaderValueLen]
	}
	return result
}

// FilterUpstreamResponseHeaders filters upstream response headers before returning to client.
// If ctxRecoveryHeaders is provided, they are merged with local headers taking precedence.
func FilterUpstreamResponseHeaders(h http.Header, ctxRecoveryHeaders map[string]string) http.Header {
	excluded := map[string]bool{
		"content-length":      true,
		"content-encoding":    true,
		"transfer-encoding":   true,
		"connection":          true,
		"keep-alive":          true,
		"proxy-authenticate":  true,
		"proxy-authorization": true,
		"te":                  true,
		"trailer":             true,
		"trailers":            true,
		"upgrade":             true,
		"authorization":       true,
		"x-api-key":           true,
		"api-key":             true,
		"x-goog-api-key":      true,
		"cookie":              true,
		"set-cookie":          true,
	}

	// Also exclude Connection-nominated headers
	if conn := h.Get("Connection"); conn != "" {
		for _, v := range strings.Split(conn, ",") {
			excluded[strings.TrimSpace(strings.ToLower(v))] = true
		}
	}

	out := http.Header{}
	for k, v := range h {
		lk := strings.ToLower(k)
		if !excluded[lk] {
			out[k] = v
		}
	}

	// Merge context recovery headers (local overrides upstream)
	for k, v := range ctxRecoveryHeaders {
		out.Set(k, v)
	}

	return out
}
