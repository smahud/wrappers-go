// Parity: starlette/routing.py (Route matching, partial match -> 405, redirect_slashes), fastapi default 404/405 handlers; dashboard/app.py:272,282-296 | AUTH-016, DASHBOARD-006 (router shape), CONTRACT-029
package httpx

import (
	"context"
	"encoding/hex"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// Router is the minimal Starlette-compatible router: routes are tried in registration order; a route that
// matches path and method wins immediately; a route that matches only the path is remembered, and when nothing
// else matches the first such route answers 405 with an Allow header; otherwise the answer is 404. There is no
// implicit HEAD (HEAD on a GET route is 405), and no trailing-slash redirect unless RedirectSlashes is set
// (the Python wrappers' FastAPI default is to redirect; the dashboard turns it off, DASHBOARD-006).
//
// Patterns use Starlette syntax: {name} matches one path segment ([^/]+), {name:path} matches anything,
// including nothing (.*).
type Router struct {
	routes []*route
	// NotFound answers when no route matches the path. Default: {"detail":"Not Found"}.
	NotFound HandlerFunc
	// MethodNotAllowed answers a path match with the wrong method; allow is the sorted method list of the first
	// partially matching route. Default: {"detail":"Method Not Allowed"} with an Allow header.
	MethodNotAllowed func(w *Writer, r *http.Request, allow []string)
	// RedirectSlashes enables FastAPI's redirect_slashes: when nothing matches and the path ends with (or lacks)
	// a slash, a path that matches in its other form is answered 307 with an absolute Location.
	RedirectSlashes bool
}

type route struct {
	re      *regexp.Regexp
	names   []string
	methods map[string]struct{} // nil = every method
	allow   []string
	h       HandlerFunc
	pattern string
}

// NewRouter returns an empty router with the Starlette default 404/405 shapes.
func NewRouter() *Router { return &Router{} }

var paramRE = regexp.MustCompile(`\{([a-zA-Z_][a-zA-Z0-9_]*)(?::([a-z]+))?\}`)

func compile(pattern string) (*regexp.Regexp, []string) {
	var b strings.Builder
	var names []string
	b.WriteString("^")
	last := 0
	for _, m := range paramRE.FindAllStringSubmatchIndex(pattern, -1) {
		b.WriteString(regexp.QuoteMeta(pattern[last:m[0]]))
		name := pattern[m[2]:m[3]]
		conv := ""
		if m[4] >= 0 {
			conv = pattern[m[4]:m[5]]
		}
		if conv == "path" {
			b.WriteString("(.*)")
		} else {
			b.WriteString("([^/]+)")
		}
		names = append(names, name)
		last = m[1]
	}
	b.WriteString(regexp.QuoteMeta(pattern[last:]))
	b.WriteString("$")
	return regexp.MustCompile("(?s)" + b.String()), names
}

// Handle registers h for the methods (nil or empty = every method) on pattern.
func (rt *Router) Handle(methods []string, pattern string, h HandlerFunc) {
	re, names := compile(pattern)
	r := &route{re: re, names: names, h: h, pattern: pattern}
	if len(methods) > 0 {
		r.methods = map[string]struct{}{}
		for _, m := range methods {
			r.methods[strings.ToUpper(m)] = struct{}{}
		}
		for m := range r.methods {
			r.allow = append(r.allow, m)
		}
		sort.Strings(r.allow)
	}
	rt.routes = append(rt.routes, r)
}

// Get registers a GET-only route (no HEAD).
func (rt *Router) Get(pattern string, h HandlerFunc) { rt.Handle([]string{http.MethodGet}, pattern, h) }

// Post registers a POST-only route.
func (rt *Router) Post(pattern string, h HandlerFunc) {
	rt.Handle([]string{http.MethodPost}, pattern, h)
}

// Put, Patch and Delete register single-method routes.
func (rt *Router) Put(pattern string, h HandlerFunc) { rt.Handle([]string{http.MethodPut}, pattern, h) }

// Patch registers a PATCH-only route.
func (rt *Router) Patch(pattern string, h HandlerFunc) {
	rt.Handle([]string{http.MethodPatch}, pattern, h)
}

// Delete registers a DELETE-only route.
func (rt *Router) Delete(pattern string, h HandlerFunc) {
	rt.Handle([]string{http.MethodDelete}, pattern, h)
}

// Patterns lists the registered "METHODS pattern" pairs in registration order (route inventory tests).
func (rt *Router) Patterns() []string {
	out := make([]string, len(rt.routes))
	for i, r := range rt.routes {
		m := "*"
		if r.methods != nil {
			m = strings.Join(r.allow, ",")
		}
		out[i] = m + " " + r.pattern
	}
	return out
}

type paramsKey struct{}

// Param returns the value of a path parameter captured for this request ("" when absent).
func Param(r *http.Request, name string) string {
	m, _ := r.Context().Value(paramsKey{}).(map[string]string)
	return m[name]
}

type matchKind int

const (
	matchNone matchKind = iota
	matchPartial
	matchFull
)

func (r *route) match(path, method string) (matchKind, map[string]string) {
	sm := r.re.FindStringSubmatch(path)
	if sm == nil {
		return matchNone, nil
	}
	var params map[string]string
	if len(r.names) > 0 {
		params = make(map[string]string, len(r.names))
		for i, n := range r.names {
			params[n] = sm[i+1]
		}
	}
	if r.methods != nil {
		if _, ok := r.methods[method]; !ok {
			return matchPartial, params
		}
	}
	return matchFull, params
}

// ServeHTTP dispatches the request.
func (rt *Router) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	w := AsWriter(rw)
	path := pathText(req.URL.Path)
	var partial *route
	for _, r := range rt.routes {
		kind, params := r.match(path, req.Method)
		switch kind {
		case matchFull:
			if params != nil {
				req = req.WithContext(context.WithValue(req.Context(), paramsKey{}, params))
			}
			r.h(w, req)
			return
		case matchPartial:
			if partial == nil {
				partial = r
			}
		}
	}
	if partial != nil {
		rt.methodNotAllowed(w, req, partial.allow)
		return
	}
	if rt.RedirectSlashes && path != "/" {
		alt := path + "/"
		if strings.HasSuffix(path, "/") {
			alt = strings.TrimRight(path, "/")
		}
		for _, r := range rt.routes {
			if kind, _ := r.match(alt, req.Method); kind != matchNone {
				redirectTo(w, req, alt)
				return
			}
		}
	}
	if rt.NotFound != nil {
		rt.NotFound(w, req)
		return
	}
	_ = WriteJSON(w, http.StatusNotFound, DetailBody("Not Found"), nil)
}

func (rt *Router) methodNotAllowed(w *Writer, req *http.Request, allow []string) {
	if rt.MethodNotAllowed != nil {
		rt.MethodNotAllowed(w, req, allow)
		return
	}
	h := http.Header{}
	h.Set("Allow", strings.Join(allow, ", "))
	_ = WriteJSON(w, http.StatusMethodNotAllowed, DetailBody("Method Not Allowed"), h)
}

// redirectTo answers 307 with the absolute URL of the alternative path, query preserved.
func redirectTo(w *Writer, req *http.Request, path string) {
	scheme := "http"
	if req.TLS != nil {
		scheme = "https"
	}
	loc := scheme + "://" + req.Host + path
	if req.URL.RawQuery != "" {
		loc += "?" + req.URL.RawQuery
	}
	h := http.Header{}
	h.Set("Location", escapeLocation(loc))
	h.Set("Content-Length", "0")
	_ = w.Fail(http.StatusTemporaryRedirect, h, nil)
}

// escapeLocation percent-encodes everything outside Starlette's safe set ":/%#?=@[]!$&'()*+,;".
func escapeLocation(s string) string {
	const safe = ":/%#?=@[]!$&'()*+,;"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '.', c == '_', c == '~', strings.IndexByte(safe, c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
		}
	}
	return b.String()
}
