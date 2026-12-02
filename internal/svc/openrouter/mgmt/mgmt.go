// Parity: openrouter/src/main.py:895-927,3511-3629 | AUTH-014, OPENROUTER-007, OPENROUTER-043, OPENROUTER-044, OPENROUTER-045, CONTRACT-030
//
// Package mgmt is the OpenRouter key-management surface (/openrouter/keys/*): a loopback-only, separately
// authenticated pass-through to the OpenRouter Provisioning API. It never touches the inference key pool and
// never inherits DISABLE_AUTH or REQUIRE_AUTH. WP23 mounts it with Mount.
package mgmt

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/model"
)

// Deps are the collaborators of the management surface.
type Deps struct {
	// Enabled is MANAGEMENT_ENABLED, computed once at boot (see EnabledAtBoot). False answers every handler
	// with 501 after the body checks, as in the original.
	Enabled bool
	// Env reads call-time variables (the three management tokens, OPENROUTER_MANAGEMENT_KEY, the connection
	// settings). nil selects the live process view, envfile.Current().Get, so a reload is effective on the next call.
	Env httpx.EnvFunc
	// RecordError is called for every locally generated error answer (400, 401, 403, 501, 502, 503): the
	// original counts them in the error metric. nil disables counting.
	RecordError func(status int)
	// Log receives the warning/error lines; nil discards them.
	Log *logx.Logger
	// Now supplies the clock of the generated default key names; nil selects time.Now.
	Now func() time.Time
	// MaxBodyBytes bounds a request body read by a handler (the size limiter of the stack normally rejects
	// earlier); <= 0 selects httpx.DefaultMaxRequestBytes.
	MaxBodyBytes int64

	// BaseURL replaces the hard-coded Provisioning API root. Production wiring leaves it empty (ProvisioningBase);
	// it exists so tests can aim the surface at a loopback fake.
	BaseURL string
	// Client replaces the HTTP session built from the environment. Tests only.
	Client *http.Client
	// MaxResponseBytes bounds an upstream answer; <= 0 selects 32 MiB.
	MaxResponseBytes int64
}

func (d *Deps) env(name string) string {
	if d.Env != nil {
		return d.Env(name)
	}
	return envfile.Current().Get(name)
}

func (d *Deps) base() string {
	if d.BaseURL != "" {
		return d.BaseURL
	}
	return ProvisioningBase
}

func (d *Deps) maxResponse() int64 {
	if d.MaxResponseBytes > 0 {
		return d.MaxResponseBytes
	}
	return defaultMaxResponseBytes
}

func (d *Deps) maxBody() int64 {
	if d.MaxBodyBytes > 0 {
		return d.MaxBodyBytes
	}
	return httpx.DefaultMaxRequestBytes
}

func (d *Deps) unix() int64 {
	if d.Now != nil {
		return d.Now().Unix()
	}
	return time.Now().Unix()
}

// EnabledAtBoot is the import-time MANAGEMENT_ENABLED value: the provider-management module is importable
// (moduleAvailable, the catalog repository of the original), OPENROUTER_MANAGEMENT_ENABLED is one of yes, true,
// 1, y, and OPENROUTER_MANAGEMENT_KEY is non-empty at that moment (OPENROUTER-043).
func EnabledAtBoot(env httpx.EnvFunc, moduleAvailable bool) bool {
	if !moduleAvailable {
		return false
	}
	get := func(name string) string {
		if env != nil {
			return env(name)
		}
		return envfile.Current().Get(name)
	}
	switch strings.ToLower(strings.TrimFunc(get("OPENROUTER_MANAGEMENT_ENABLED"), isPySpace)) {
	case "yes", "true", "1", "y":
	default:
		return false
	}
	return strings.TrimFunc(get("OPENROUTER_MANAGEMENT_KEY"), isPySpace) != ""
}

type mount struct {
	d  Deps
	mu sync.Mutex
	cl *http.Client
}

// Mount registers the management routes on r in the registration order of the original, so route shadowing is
// the same: GET /openrouter/keys/usage is served by the get-key route (upstream GET /keys/usage); the dedicated
// usage handler of the original is unreachable and is not registered. Every route is guarded by the loopback and
// management-token checks, so the surface is safe on its own as well as behind the stack's auth layer (which
// decides first when present, with identical answers).
func Mount(r *httpx.Router, d Deps) {
	m := &mount{d: d}
	r.Post("/openrouter/keys/list", m.guard(m.list))
	r.Post("/openrouter/keys/create", m.guard(m.create))
	r.Get("/openrouter/keys/{key_hash}", m.guard(m.get))
	r.Patch("/openrouter/keys/{key_hash}", m.guard(m.update))
	r.Delete("/openrouter/keys/{key_hash}", m.guard(m.remove))
	r.Post("/openrouter/keys/rotate", m.guard(m.rotate))
}

// guard is the management branch of auth_middleware: loopback peer first (403), then the dedicated token
// (503 when none is configured, 401 on mismatch), never consulting DISABLE_AUTH or REQUIRE_AUTH.
func (m *mount) guard(h httpx.HandlerFunc) httpx.HandlerFunc {
	return func(w *httpx.Writer, r *http.Request) {
		path := r.URL.Path
		if !httpx.IsLoopbackClient(r) {
			host := ""
			if r.RemoteAddr != "" {
				host = httpx.ClientIP(r)
			}
			m.d.Log.Warnf("%s", logx.AuthNonLoopbackManagement(host, path))
			m.reject(w, http.StatusForbidden, httpx.OpenAIErrorBody("OpenRouter management API is loopback-only", "authentication_error"), nil)
			return
		}
		token := httpx.ManagementToken(m.d.Env)
		if token == "" {
			m.d.Log.Errorf("%s", logx.AuthOpenRouterRefusing(true, path))
			m.reject(w, http.StatusServiceUnavailable, httpx.OpenAIErrorBody("Server auth not configured", "authentication_error"), nil)
			return
		}
		ok := false
		for _, c := range httpx.ExtractClientTokens(r.Header) {
			if httpx.TokensMatch(c, token) {
				ok = true
				break
			}
		}
		if !ok {
			h := http.Header{}
			h.Set("WWW-Authenticate", "Bearer")
			m.reject(w, http.StatusUnauthorized, httpx.OpenAIErrorBody("Unauthorized", "authentication_error"), h)
			return
		}
		defer m.recoverServerError(w)
		h(w, r)
	}
}

// recoverServerError answers a deliberate handler failure (serverError) with Starlette's ServerErrorMiddleware
// reply, 500 text/plain "Internal Server Error", so the surface behaves the same whether or not an outer
// httpx.Recover is present. Any other panic (including http.ErrAbortHandler) propagates untouched.
func (m *mount) recoverServerError(w *httpx.Writer) {
	v := recover()
	if v == nil {
		return
	}
	se, ok := v.(*serverError)
	if !ok {
		panic(v)
	}
	m.d.Log.Errorf("[openrouter] Exception in management handler: %s", se.msg)
	_ = httpx.WritePlain(w, http.StatusInternalServerError, "Internal Server Error", nil)
}

func (m *mount) reject(w *httpx.Writer, status int, body []byte, extra http.Header) {
	if m.d.RecordError != nil {
		m.d.RecordError(status)
	}
	_ = httpx.WriteJSON(w, status, body, extra)
}

// serverError is raised (as a panic, converted to Starlette's 500 by the guard) where the original handler
// raises an unhandled exception: invalid JSON behind a content-length header, a non-object body where the
// handler calls .get().
type serverError struct{ msg string }

func (e *serverError) Error() string { return e.msg }

func fail500(format string, args ...interface{}) {
	panic(&serverError{msg: fmt.Sprintf(format, args...)})
}

// body is `await request.json() if request.headers.get("content-length") else {}`.
type body struct {
	obj    *jsonedit.Obj // the decoded object ({} when no content-length header was sent)
	isObj  bool
	topRaw []byte // PyDefault rendering of a non-object top-level value (PATCH forwards it verbatim)
}

func (m *mount) readBody(r *http.Request) *body {
	if r.Header.Get("Content-Length") == "" && r.ContentLength <= 0 {
		return &body{obj: jsonedit.NewObj(), isObj: true}
	}
	var data []byte
	if r.Body != nil {
		var err error
		data, err = io.ReadAll(io.LimitReader(r.Body, m.d.maxBody()+1))
		if err != nil {
			fail500("reading the request body failed: %v", err)
		}
		if int64(len(data)) > m.d.maxBody() {
			fail500("request body exceeds %d bytes", m.d.maxBody())
		}
	}
	obj, err := jsonedit.Parse(data)
	if err == nil {
		return &body{obj: obj, isObj: true}
	}
	if !errors.Is(err, jsonedit.ErrNotObject) {
		fail500("request.json() failed: %v", err)
	}
	top, err := jsonedit.Reformat(data, jsonedit.PyDefault)
	if err != nil {
		fail500("request.json() failed: %v", err)
	}
	return &body{topRaw: top}
}

// dict is the value on which the handler calls .get(...): a non-object is AttributeError, a 500.
func (b *body) dict() *jsonedit.Obj {
	if !b.isObj {
		fail500("the JSON body is not an object: it has no attribute 'get'")
	}
	return b.obj
}

// payload renders an object for the upstream call, json.dumps default form (aiohttp json=).
func payload(o *jsonedit.Obj) []byte {
	b, err := o.Encode(jsonedit.PyDefault)
	if err != nil {
		fail500("encoding the payload failed: %v", err)
	}
	return b
}

func (m *mount) write(w *httpx.Writer, rep *reply) {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	if rep.status == http.StatusNoContent || rep.status == http.StatusNotModified || rep.status < 200 {
		// Starlette sets no content-length for these statuses and the server drops the body.
		_ = w.Fail(rep.status, h, nil)
		return
	}
	_ = httpx.WriteJSON(w, rep.status, rep.body, nil)
}

// POST /openrouter/keys/list: a truthy "offset" becomes GET /keys?offset=<str(offset)>; nothing else is read.
func (m *mount) list(w *httpx.Writer, r *http.Request) {
	d := m.readBody(r).dict()
	query := ""
	if raw, ok := d.Get("offset"); ok && pyTruthy(raw) {
		query = "offset=" + formQuote(model.PyStr(raw))
	}
	m.write(w, m.request(r.Context(), http.MethodGet, "", nil, query))
}

// POST /openrouter/keys/create: name (default wrapper-created-<unix>) and limit (only when not null).
func (m *mount) create(w *httpx.Writer, r *http.Request) {
	d := m.readBody(r).dict()
	p := jsonedit.NewObj()
	if raw, ok := d.Get("name"); ok {
		p.SetRaw("name", raw)
	} else {
		_ = p.Set("name", "wrapper-created-"+strconv.FormatInt(m.d.unix(), 10))
	}
	if raw, ok := d.Get("limit"); ok && string(raw) != "null" {
		p.SetRaw("limit", raw)
	}
	m.write(w, m.request(r.Context(), http.MethodPost, "", payload(p), ""))
}

// GET /openrouter/keys/{key_hash}; also serves /openrouter/keys/usage (route shadowing, OPENROUTER-044).
func (m *mount) get(w *httpx.Writer, r *http.Request) {
	m.write(w, m.request(r.Context(), http.MethodGet, httpx.Param(r, "key_hash"), nil, ""))
}

// PATCH /openrouter/keys/{key_hash}: the client's JSON body is forwarded (re-serialised) unless it is falsy.
func (m *mount) update(w *httpx.Writer, r *http.Request) {
	b := m.readBody(r)
	var out []byte
	if b.isObj {
		if b.obj.Len() > 0 {
			out = payload(b.obj)
		}
	} else if pyTruthy(b.topRaw) {
		out = b.topRaw
	}
	m.write(w, m.request(r.Context(), http.MethodPatch, httpx.Param(r, "key_hash"), out, ""))
}

// DELETE /openrouter/keys/{key_hash}.
func (m *mount) remove(w *httpx.Writer, r *http.Request) {
	m.write(w, m.request(r.Context(), http.MethodDelete, httpx.Param(r, "key_hash"), nil, ""))
}

// POST /openrouter/keys/rotate: creates a replacement key and reports both hashes; the old key is not deleted
// and the new key is not added to the inference pool (OPENROUTER-045).
func (m *mount) rotate(w *httpx.Writer, r *http.Request) {
	d := m.readBody(r).dict()
	oldHash, _ := d.Get("old_key_hash")
	if len(oldHash) == 0 || !pyTruthy(oldHash) {
		m.write(w, m.errReply(http.StatusBadRequest, "old_key_hash is required"))
		return
	}
	p := jsonedit.NewObj()
	if raw, ok := d.Get("new_name"); ok && pyTruthy(raw) {
		p.SetRaw("name", raw)
	} else {
		_ = p.Set("name", "rotated-"+strconv.FormatInt(m.d.unix(), 10))
	}
	if raw, ok := d.Get("new_limit"); ok && string(raw) != "null" {
		p.SetRaw("limit", raw)
	}
	created := m.request(r.Context(), http.MethodPost, "", payload(p), "")
	if created.status != http.StatusOK && created.status != http.StatusCreated {
		m.write(w, created)
		return
	}
	out := jsonedit.NewObj()
	_ = out.Set("success", true)
	out.SetRaw("new_key", created.body)
	out.SetRaw("old_key_hash", oldHash)
	_ = out.Set("message", "New key created. Deploy it, verify it works, then delete the old key.")
	_ = out.Set("warning", "Both keys are valid during transition.")
	b, err := out.Encode(jsonedit.Starlette)
	if err != nil {
		m.write(w, m.errReply(http.StatusBadGateway, err.Error()))
		return
	}
	m.write(w, &reply{status: http.StatusOK, body: b})
}
