// Parity: starlette/middleware/cors.py:11-200 (CORSMiddleware, starlette 1.7.0 as pinned by tests/constraints-verified.txt); nvidia-python/src/main.py:5354-5361; nous/src/main.py:3218-3225; openrouter/src/main.py:831-844 | AUTH-035, AUTH-036, AUTH-016, CONTRACT-033
package httpx

import (
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// CORSConfig mirrors the arguments of starlette's CORSMiddleware.
type CORSConfig struct {
	AllowOrigins     []string
	AllowOriginRegex string // anchored full match, like re.fullmatch
	AllowMethods     []string
	AllowHeaders     []string
	AllowCredentials bool
	ExposeHeaders    []string
	MaxAge           int // default 600
}

// loopbackOriginRegex is the origin regex shared by every wrapper: loopback names only, http or https, any port.
const loopbackOriginRegex = `https?://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?$`

// corsAllMethods is starlette 1.7.0 ALL_METHODS (it gained QUERY compared with 1.0.0).
var corsAllMethods = []string{"DELETE", "GET", "HEAD", "OPTIONS", "PATCH", "POST", "PUT", "QUERY"}

// corsPreflightVary is the Vary value starlette 1.7.0 puts on every preflight response.
const corsPreflightVary = "Origin, Access-Control-Request-Method, Access-Control-Request-Headers, Access-Control-Request-Private-Network"

// NvidiaCORS is the NVIDIA and Nous configuration: credentials allowed, every header exposed, ALLOWED_ORIGINS
// ignored (AUTH-035).
func NvidiaCORS() CORSConfig {
	return CORSConfig{
		AllowOriginRegex: loopbackOriginRegex,
		AllowMethods:     []string{"*"},
		AllowHeaders:     []string{"*"},
		AllowCredentials: true,
		ExposeHeaders:    []string{"*"},
	}
}

// NousCORS is identical to NvidiaCORS.
func NousCORS() CORSConfig { return NvidiaCORS() }

// DefaultOpenRouterOrigins is the origin list used when ALLOWED_ORIGINS is empty.
var DefaultOpenRouterOrigins = []string{"http://127.0.0.1", "http://localhost", "http://[::1]"}

// ParseAllowedOrigins is the OpenRouter ALLOWED_ORIGINS parsing: comma split, entries stripped, empties dropped;
// an empty (or whitespace-only) variable gives the default list. Read once at boot.
func ParseAllowedOrigins(raw string) []string {
	raw = pyStrip(raw)
	if raw == "" {
		return append([]string(nil), DefaultOpenRouterOrigins...)
	}
	var out []string
	for _, o := range strings.Split(raw, ",") {
		if o = pyStrip(o); o != "" {
			out = append(out, o)
		}
	}
	return out
}

// OpenRouterCORS is the OpenRouter configuration: no credentials, x-request-id and x-process-time exposed,
// origins from ALLOWED_ORIGINS in addition to the loopback regex.
func OpenRouterCORS(origins []string) CORSConfig {
	return CORSConfig{
		AllowOrigins:     origins,
		AllowOriginRegex: loopbackOriginRegex,
		AllowMethods:     []string{"*"},
		AllowHeaders:     []string{"*"},
		ExposeHeaders:    []string{"x-request-id", "x-process-time"},
	}
}

type cors struct {
	allowOrigins    map[string]struct{}
	allowAllOrigins bool
	re              *regexp.Regexp
	allowMethods    []string
	allowHeaders    map[string]struct{}
	allowAllHeaders bool
	credentials     bool
	explicitOrigin  bool // preflight echoes the origin
	simple          [][2]string
	preflight       [][2]string
}

func newCORS(c CORSConfig) *cors {
	m := &cors{credentials: c.AllowCredentials, allowOrigins: map[string]struct{}{}}
	methods := c.AllowMethods
	for _, x := range methods {
		if x == "*" {
			methods = corsAllMethods
			break
		}
	}
	m.allowMethods = methods
	if c.AllowOriginRegex != "" {
		m.re = regexp.MustCompile(`^(?:` + c.AllowOriginRegex + `)$`)
	}
	for _, o := range c.AllowOrigins {
		m.allowOrigins[o] = struct{}{}
		if o == "*" {
			m.allowAllOrigins = true
		}
	}
	for _, h := range c.AllowHeaders {
		if h == "*" {
			m.allowAllHeaders = true
		}
	}
	m.explicitOrigin = !m.allowAllOrigins || m.credentials
	maxAge := c.MaxAge
	if maxAge == 0 {
		maxAge = 600
	}
	if m.allowAllOrigins {
		m.simple = append(m.simple, [2]string{"Access-Control-Allow-Origin", "*"})
	}
	if m.credentials {
		m.simple = append(m.simple, [2]string{"Access-Control-Allow-Credentials", "true"})
	}
	if len(c.ExposeHeaders) > 0 {
		m.simple = append(m.simple, [2]string{"Access-Control-Expose-Headers", strings.Join(c.ExposeHeaders, ", ")})
	}
	m.preflight = append(m.preflight, [2]string{"Vary", corsPreflightVary})
	if !m.explicitOrigin {
		m.preflight = append(m.preflight, [2]string{"Access-Control-Allow-Origin", "*"})
	}
	m.preflight = append(m.preflight,
		[2]string{"Access-Control-Allow-Methods", strings.Join(methods, ", ")},
		[2]string{"Access-Control-Max-Age", strconv.Itoa(maxAge)})
	safelisted := map[string]struct{}{"Accept": {}, "Accept-Language": {}, "Content-Language": {}, "Content-Type": {}}
	for _, h := range c.AllowHeaders {
		safelisted[h] = struct{}{}
	}
	names := make([]string, 0, len(safelisted))
	m.allowHeaders = map[string]struct{}{}
	for h := range safelisted {
		names = append(names, h)
		m.allowHeaders[strings.ToLower(h)] = struct{}{}
	}
	sort.Strings(names)
	if len(names) > 0 && !m.allowAllHeaders {
		m.preflight = append(m.preflight, [2]string{"Access-Control-Allow-Headers", strings.Join(names, ", ")})
	}
	if m.credentials {
		m.preflight = append(m.preflight, [2]string{"Access-Control-Allow-Credentials", "true"})
	}
	return m
}

func (m *cors) originAllowed(origin string) bool {
	if m.allowAllOrigins {
		return true
	}
	if m.re != nil && m.re.MatchString(origin) {
		return true
	}
	_, ok := m.allowOrigins[origin]
	return ok
}

func hasHeader(h http.Header, name string) bool {
	_, ok := h[http.CanonicalHeaderKey(name)]
	return ok
}

func (m *cors) preflightResponse(w *Writer, r *http.Request) {
	origin := latin1(firstValue(r.Header, "Origin"))
	method := latin1(firstValue(r.Header, "Access-Control-Request-Method"))
	reqHeaders, hasReqHeaders := "", hasHeader(r.Header, "Access-Control-Request-Headers")
	if hasReqHeaders {
		reqHeaders = latin1(firstValue(r.Header, "Access-Control-Request-Headers"))
	}
	hasPrivate := hasHeader(r.Header, "Access-Control-Request-Private-Network")

	h := http.Header{}
	for _, kv := range m.preflight {
		h.Set(kv[0], kv[1])
	}
	var failures []string
	if m.originAllowed(origin) {
		if m.explicitOrigin {
			h.Set("Access-Control-Allow-Origin", origin)
		}
	} else {
		failures = append(failures, "origin")
	}
	found := false
	for _, x := range m.allowMethods {
		if x == method {
			found = true
			break
		}
	}
	if !found {
		failures = append(failures, "method")
	}
	if m.allowAllHeaders && hasReqHeaders {
		h.Set("Access-Control-Allow-Headers", reqHeaders)
	} else if hasReqHeaders {
		for _, name := range strings.Split(reqHeaders, ",") {
			if _, ok := m.allowHeaders[strings.TrimSpace(strings.ToLower(name))]; !ok {
				failures = append(failures, "headers")
				break
			}
		}
	}
	if hasPrivate {
		failures = append(failures, "private-network")
	}
	if len(failures) > 0 {
		_ = WritePlain(w, http.StatusBadRequest, "Disallowed CORS "+strings.Join(failures, ", "), h)
		return
	}
	_ = WritePlain(w, http.StatusOK, "OK", h)
}

// appendVary is MutableHeaders["Vary"] = ", ".join([*getlist("Vary"), "Origin"]): every existing Vary line is
// folded into one value that ends with Origin.
func appendVary(h http.Header) {
	h.Set("Vary", strings.Join(append(append([]string(nil), h.Values("Vary")...), "Origin"), ", "))
}

// simpleHeaders is CORSMiddleware.send for the response start. hasOrigin is false when the request carried no
// Origin header: the CORS headers are then not added, but starlette 1.7.0 still appends Vary: Origin (the else
// branch is taken for every response that is not an explicit-origin match).
func (m *cors) simpleHeaders(w *Writer, origin string, hasOrigin bool) {
	h := w.Header()
	if hasOrigin {
		for _, kv := range m.simple {
			h.Set(kv[0], kv[1])
		}
	}
	if hasOrigin && ((m.allowAllOrigins && m.credentials) || (!m.allowAllOrigins && m.originAllowed(origin))) {
		h.Set("Access-Control-Allow-Origin", origin)
	}
	appendVary(h)
}

// CORS is Starlette's CORSMiddleware (1.7.0): a preflight (OPTIONS with Origin and Access-Control-Request-Method)
// is answered here (200 "OK" or 400 "Disallowed CORS ..."); every other response gets the CORS headers added
// when it starts (only when the request has an Origin) and Vary: Origin appended, also without an Origin and for
// disallowed origins (AUTH-035, AUTH-036). Disallowed origins are still served, only without
// Access-Control-Allow-Origin.
func CORS(cfg CORSConfig) Middleware {
	m := newCORS(cfg)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			w := AsWriter(rw)
			hasOrigin := hasHeader(r.Header, "Origin")
			if hasOrigin && r.Method == http.MethodOptions && hasHeader(r.Header, "Access-Control-Request-Method") {
				m.preflightResponse(w, r)
				return
			}
			origin := latin1(firstValue(r.Header, "Origin"))
			w.OnCommit(func(w *Writer) { m.simpleHeaders(w, origin, hasOrigin) })
			next.ServeHTTP(w, r)
		})
	}
}
