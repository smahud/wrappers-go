// Parity: common/http_headers.py:1-30, common/translations/shared.py:468-471,540-552, common/context_recovery.py:180-184, nvidia-python/src/main.py:3760-3761,3793,4822-4826, nous/src/main.py:3650-3655, openrouter/src/main.py:1323-1327,1374-1384 | STREAMING-001
package pump

import (
	"net/http"
	"strings"
)

// Header names the pump writes are lower-case like the Starlette/uvicorn originals (net/http emits a
// non-canonical map key verbatim).

const (
	// MediaType is the SSE media type; Starlette appends the charset when no content-type header was supplied.
	MediaType = "text/event-stream; charset=utf-8"

	hdrContentType = "content-type"
	hdrCache       = "cache-control"
	hdrAccel       = "x-accel-buffering"
	hdrConnection  = "connection"
)

var hopByHop = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-authenticate": true, "proxy-authorization": true,
	"te": true, "trailer": true, "trailers": true, "transfer-encoding": true, "upgrade": true,
}

var credentialHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "x-api-key": true, "api-key": true,
	"x-goog-api-key": true, "cookie": true, "set-cookie": true,
}

var framingHeaders = map[string]bool{
	"content-length": true, "content-encoding": true, "trailer": true, "proxy-connection": true,
}

// sanitizeValue strips control characters (tab is kept) and truncates to 8192 bytes, like sanitize_header_value.
func sanitizeValue(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == '\t' || (c >= 32 && c != 127) {
			b.WriteByte(c)
		}
	}
	s := b.String()
	if len(s) > 8192 {
		s = s[:8192]
	}
	return s
}

// lastValue is the value Python's dict comprehension keeps for a repeated header (the last one).
func lastValue(vs []string) string {
	if len(vs) == 0 {
		return ""
	}
	return vs[len(vs)-1]
}

// UpstreamHeaders is upstream_response_headers: the end-to-end headers of an upstream response that may be
// forwarded to the client. Names are lower-cased, values sanitised (a repeated header keeps its last value);
// hop-by-hop headers, any header named in Connection, content-length, content-encoding, trailer,
// proxy-connection and credential headers are dropped. local (may be nil) are the x-context-* annotations of the
// local recovery layer: they are applied after the upstream copies, so they win, and are filtered the same way.
func UpstreamHeaders(upstream, local http.Header) http.Header {
	headers := map[string]string{}
	for k, vs := range upstream {
		headers[strings.ToLower(k)] = sanitizeValue(lastValue(vs))
	}
	excluded := map[string]bool{}
	for k := range hopByHop {
		excluded[k] = true
	}
	for k := range credentialHeaders {
		excluded[k] = true
	}
	for k := range framingHeaders {
		excluded[k] = true
	}
	for _, tok := range strings.Split(headers[hdrConnection], ",") {
		excluded[strings.ToLower(strings.TrimSpace(tok))] = true
	}
	for k, vs := range local {
		headers[strings.ToLower(k)] = sanitizeValue(lastValue(vs))
	}
	out := http.Header{}
	for k, v := range headers {
		if !excluded[k] {
			out[k] = []string{v}
		}
	}
	return out
}

// TranslatedHeaders are the headers of a translated stream: extra (upstream and x-wrapper-* headers a surface
// wants to show; may be nil) with the three fixed SSE headers forced on top.
func TranslatedHeaders(extra http.Header) http.Header {
	out := http.Header{}
	for k, vs := range extra {
		out[strings.ToLower(k)] = append([]string(nil), vs...)
	}
	out[hdrCache] = []string{"no-cache"}
	out[hdrConnection] = []string{"keep-alive"}
	out[hdrAccel] = []string{"no"}
	return out
}

// applyHeaders copies h into dst under lower-case names (h wins over what dst holds) and then fills the SSE
// defaults for names h did not supply: content-type (media type text/event-stream), cache-control and
// x-accel-buffering. A caller-supplied cache-control or content-type therefore overrides the default, which is
// how an upstream header beats the wrapper's (STREAMING-001).
func applyHeaders(dst, h http.Header, translated bool) {
	set := func(k string, vs []string) {
		lk := strings.ToLower(k)
		for existing := range dst {
			if strings.EqualFold(existing, lk) {
				delete(dst, existing)
			}
		}
		dst[lk] = append([]string(nil), vs...)
	}
	supplied := map[string]bool{}
	for k, vs := range h {
		set(k, vs)
		supplied[strings.ToLower(k)] = true
	}
	def := func(k, v string) {
		if !supplied[k] {
			set(k, []string{v})
		}
	}
	def(hdrContentType, MediaType)
	def(hdrCache, "no-cache")
	def(hdrAccel, "no")
	if translated {
		def(hdrConnection, "keep-alive")
	}
}
