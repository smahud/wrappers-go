// Parity: dashboard/app.py:25-33,41,645-706 | DASHBOARD-027, DASHBOARD-028, DASHBOARD-029, DASHBOARD-030, DASHBOARD-031, DASHBOARD-032, DASHBOARD-033, DEPLOY-055

package dashboardd

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/httpx"
)

// proxyPaths is PROXY_PATHS: exact, GET-only, no prefix, no trailing slash, no traversal.
var proxyPaths = map[string]struct{}{
	"/health": {}, "/ready": {}, "/stats": {}, "/version": {},
	"/api/version": {}, "/events": {}, "/metrics": {}, "/metrics/prom": {}, "/metrics/tokens": {},
	"/metrics/models": {}, "/metrics/models/timeseries": {}, "/metrics/keys": {},
	"/metrics/activity": {}, "/metrics/rate-limits": {}, "/metrics/model-status": {},
	"/metrics/chart/hourly": {}, "/metrics/chart/daily": {}, "/v1/models": {},
	"/v1/capabilities": {}, "/catalog/health": {}, "/catalog/stats": {}, "/catalog/providers": {},
	"/catalog/models": {}, "/catalog/model": {}, "/catalog/provider-models": {},
}

// ProxyPaths lists the allow-list (sorted by the caller if needed); the slice is a copy.
func ProxyPaths() []string {
	out := make([]string, 0, len(proxyPaths))
	for p := range proxyPaths {
		out = append(out, p)
	}
	return out
}

// secretQuery is SECRET_QUERY: a case-insensitive substring search, so max_tokens and author are dropped as well.
var secretQuery = regexp.MustCompile(`(?i)token|api[-_]?key|authorization|auth|secret|password|credential`)

type queryPair struct{ key, value string }

// queryPairs is Starlette's `query_params.multi_items()`: split on "&", blank values kept, "+" is a space,
// percent escapes decoded permissively (a malformed escape stays literal), raw non-ASCII bytes read as latin-1.
func queryPairs(raw string) []queryPair {
	var out []queryPair
	for _, seg := range strings.Split(raw, "&") {
		if seg == "" {
			continue
		}
		k, v := seg, ""
		if i := strings.IndexByte(seg, '='); i >= 0 {
			k, v = seg[:i], seg[i+1:]
		}
		out = append(out, queryPair{unquoteQuery(k), unquoteQuery(v)})
	}
	return out
}

func unhex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func unquoteQuery(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '+':
			b = append(b, ' ')
		case c == '%' && i+2 < len(s)+0 && unhex(s[i+1]) >= 0 && unhex(s[i+2]) >= 0:
			b = append(b, byte(unhex(s[i+1])<<4|unhex(s[i+2])))
			i += 2
		case c >= 0x80:
			b = append(b, string(rune(c))...)
		default:
			b = append(b, c)
		}
	}
	return strings.ToValidUTF8(string(b), "�")
}

// quotePlus is urllib.parse.quote_plus (safe set: letters, digits and "_.-~").
func quotePlus(s string) string {
	const hexd = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '.', c == '-', c == '~':
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			b.WriteByte('%')
			b.WriteByte(hexd[c>>4])
			b.WriteByte(hexd[c&15])
		}
	}
	return b.String()
}

// strippedQuery rebuilds the query string without any pair whose KEY looks like a credential; order, duplicates
// and blank values are kept (DASHBOARD-029).
func strippedQuery(raw string) string {
	var parts []string
	for _, p := range queryPairs(raw) {
		if secretQuery.MatchString(p.key) {
			continue
		}
		parts = append(parts, quotePlus(p.key)+"="+quotePlus(p.value))
	}
	return strings.Join(parts, "&")
}

// proxyHeaders is the exact outbound header set: authorization, x-api-key, accept and last-event-id, sent
// lower-case, and nothing else (no X-Wrapper-Dashboard, no defaults).
func proxyHeaders(r *http.Request) map[string]string {
	out := map[string]string{}
	for _, name := range []string{"authorization", "x-api-key", "accept", "last-event-id"} {
		vs := r.Header.Values(name)
		if len(vs) > 0 {
			out[name] = vs[len(vs)-1]
		}
	}
	return out
}

var (
	errRedirect   = &httpError{http.StatusBadGateway, "Wrapper redirect blocked by dashboard"}
	errTooBig     = &httpError{http.StatusBadGateway, "Wrapper response exceeds dashboard limit"}
	errUnreach    = &httpError{http.StatusBadGateway, "Wrapper is unavailable or timed out"}
	errNoCapacity = &httpError{http.StatusServiceUnavailable, "Dashboard connection capacity reached; retry shortly"}
)

// proxyHandler is GET /wrappers/{name}/{path:path}. The gate order is fixed and every rejection happens before
// any outbound call: scope (503), unknown wrapper (404), pending (409), per-wrapper dashboard (410), path not in
// the allow-list (404), slot (503).
func (s *Server) proxyHandler(w *httpx.Writer, r *http.Request) {
	m, herr := s.metadata()
	if herr != nil {
		writeHTTPError(w, herr)
		return
	}
	name, path := httpx.Param(r, "name"), httpx.Param(r, "path")
	entry, known := m.all.Get(name)
	if !known {
		writeHTTPError(w, &httpError{http.StatusNotFound, "Unknown wrapper"})
		return
	}
	if !m.isActive(name) {
		writeHTTPError(w, &httpError{http.StatusConflict, "Pending wrapper is frozen; dashboard access is disabled"})
		return
	}
	upstreamPath := "/" + path
	if upstreamPath == "/dashboard" || upstreamPath == "/dashboard.html" {
		writeHTTPError(w, &httpError{http.StatusGone, "Per-wrapper dashboards are disabled; use the unified dashboard"})
		return
	}
	if _, ok := proxyPaths[upstreamPath]; !ok {
		writeHTTPError(w, &httpError{http.StatusNotFound, "Dashboard proxy permits only selected read-only endpoints"})
		return
	}
	port, _ := entry.Port()
	url := s.upstreamURL(port, upstreamPath)
	if q := strippedQuery(r.URL.RawQuery); q != "" {
		url += "?" + q
	}
	events := upstreamPath == "/events"
	pool, to := s.proxy, timeouts{total: s.cfg.Timeouts.ProxyTotal, sockRead: s.cfg.Timeouts.ProxySockRead}
	if events {
		pool, to = s.stream, timeouts{sockRead: s.cfg.Timeouts.EventsSockRead}
	}

	wait, cancelWait := context.WithTimeout(r.Context(), s.cfg.ProxyWait)
	release, err := pool.Acquire(wait)
	cancelWait()
	if err != nil {
		if r.Context().Err() != nil {
			return // the client went away while queued
		}
		writeHTTPError(w, errNoCapacity)
		return
	}
	defer release() // exactly once, whatever path the exchange takes

	ex, err := s.get(r.Context(), url, proxyHeaders(r), to)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeHTTPError(w, errUnreach)
		return
	}
	defer ex.Close()
	status := ex.resp.StatusCode
	if status >= 300 && status < 400 {
		writeHTTPError(w, errRedirect)
		return
	}
	ctype := ex.resp.Header.Get("Content-Type")
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	if events && status == http.StatusOK && strings.Contains(ctype, "text/event-stream") {
		s.passThroughEvents(w, r, ex, ctype)
		return
	}
	data, err := ex.readBounded(maxBody)
	if err != nil {
		switch {
		case r.Context().Err() != nil:
		case err == errTooLarge:
			writeHTTPError(w, errTooBig)
		default:
			writeHTTPError(w, errUnreach)
		}
		return
	}
	h := http.Header{}
	h.Set("Content-Type", ctype)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	_ = w.Fail(status, h, data)
	if len(data) == 0 {
		w.Finish()
	}
}

// passThroughEvents relays the upstream event stream byte for byte in chunks of at most 64 KiB with status 200,
// the upstream Content-Type and X-Accel-Buffering: no. The deferred cleanups of proxyHandler (upstream body,
// context, slot) run on EOF, upstream error and client disconnect alike.
func (s *Server) passThroughEvents(w *httpx.Writer, r *http.Request, ex *exchange, ctype string) {
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Accel-Buffering", "no")
	w.Flush()
	buf := make([]byte, readChunk)
	for {
		n, err := ex.resp.Body.Read(buf)
		if n > 0 {
			ex.touch()
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			w.Flush()
		}
		if err != nil {
			if err != io.EOF && r.Context().Err() == nil && s.closing.Err() == nil {
				// An upstream read error after the head is committed: the original's generator raises, so the
				// client sees a truncated chunked body with no terminator (never a clean end of stream).
				panic(http.ErrAbortHandler)
			}
			return
		}
		if r.Context().Err() != nil || s.closing.Err() != nil {
			return
		}
	}
}

// validUTF8 reports whether s is valid UTF-8 (kept for query decoding tests).
func validUTF8(s string) bool { return utf8.ValidString(s) }
