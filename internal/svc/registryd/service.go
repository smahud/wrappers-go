// Parity: model-registry/service.py | AUTH-017, MODEL-001..017, MODEL-021, MODEL-022, MODEL-027, MODEL-033, MODEL-035, MODEL-038, MODEL-063, DEPLOY-030, DEPLOY-056
package registryd

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/logx"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/modelstore"
)

const (
	defaultHost     = "127.0.0.1"
	defaultPort     = 9200
	defaultDBPath   = "model-registry/registry-state.db"
	defaultLogFile  = "model-registry.log"
	serviceName     = "model-registry"
	serviceVersion  = "0.1.0"
	maxRequestBytes = 10 * 1024 * 1024
)

var (
	startTS    = time.Now()
	gitCommit  string
	sourceRoot string
	adminToken string // read once at startup and stripped
	// dbForClose holds the DB for shutdown close (accessed from main.go via GetDBForClose).
	dbForClose *modelstore.DB
)

// SetAdminToken sets the admin token (called from main.go at startup).
func SetAdminToken(token string) {
	adminToken = strings.TrimSpace(token)
}

// SetGitCommit sets the git commit (called from main.go at startup).
func SetGitCommit(commit string) {
	gitCommit = commit
}

// SetSourceRoot sets the source root (called from main.go at startup).
func SetSourceRoot(root string) {
	sourceRoot = root
}

// GetDBForClose returns the database for shutdown close (called from main.go).
func GetDBForClose() *modelstore.DB {
	return dbForClose
}

// centralRegistry holds one LocalModelRegistry + ModelStateStore per provider (lazy load).
type centralRegistry struct {
	mu         sync.Mutex
	registries map[string]*model.Local
	states     map[string]*modelstore.StateStore
	db         *modelstore.DB
	logf       func(format string, args ...interface{})
}

func newCentralRegistry(db *modelstore.DB, logf func(format string, args ...interface{})) *centralRegistry {
	return &centralRegistry{
		registries: make(map[string]*model.Local),
		states:     make(map[string]*modelstore.StateStore),
		db:         db,
		logf:       logf,
	}
}

func (c *centralRegistry) registry(provider string) (*model.Local, error) {
	provider = strings.TrimSpace(strings.ToLower(provider))
	if provider == "" {
		return nil, &model.ValueError{Msg: "provider is required"}
	}
	c.mu.Lock()
	if reg, ok := c.registries[provider]; ok {
		c.mu.Unlock()
		return reg, nil
	}
	c.mu.Unlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	// Double-check after acquiring write lock
	if reg, ok := c.registries[provider]; ok {
		return reg, nil
	}

	reg, err := model.NewLocal(provider, model.Options{
		Persister: c.db,
		Logf:      c.logf,
	})
	if err != nil {
		return nil, err
	}
	state := c.db.State(provider, modelstore.StateConfig{
		CatalogTTLSec:          modelstore.DefaultCatalogTTLSec,
		StatusWriteIntervalSec: modelstore.DefaultStatusWriteIntervalSec,
		MaxEvents:              modelstore.DefaultMaxEvents,
		MaxCacheKeys:           modelstore.DefaultMaxCacheKeys,
	})

	// Load cached catalog (fresh_only=False) and re-register with revision="cached-catalog"
	// Python pattern: load catalog BEFORE storing in maps, so partial init is not stored on failure
	cached, err := state.GetCatalog(false)
	if err != nil {
		return nil, err
	}
	if len(cached) > 0 {
		entries := make([]model.CatalogEntry, len(cached))
		for i, obj := range cached {
			entries[i] = model.ObjectEntry(obj)
		}
		_, _ = reg.RegisterCatalog(entries, "cached-catalog")
	}

	// Store only after successful catalog load (matches Python CentralRegistry.registry lines 90-98)
	c.registries[provider] = reg
	c.states[provider] = state
	return reg, nil
}

func (c *centralRegistry) state(provider string) (*modelstore.StateStore, error) {
	_, err := c.registry(provider)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.states[provider], nil
}

func (c *centralRegistry) listModels(provider string) ([]model.ModelProfile, error) {
	reg, err := c.registry(provider)
	if err != nil {
		return nil, err
	}
	return reg.Profiles(), nil
}

func (c *centralRegistry) registerCatalog(provider string, models []model.CatalogEntry, revision string) ([]string, error) {
	reg, err := c.registry(provider)
	if err != nil {
		return nil, err
	}
	state, err := c.state(provider)
	if err != nil {
		return nil, err
	}
	ids, err := reg.RegisterCatalog(models, revision)
	if err != nil {
		return nil, err
	}
	if state != nil && len(models) > 0 {
		_, _ = state.UpsertCatalog(models, "central:"+provider, state.CatalogTTLSec(), false)
	}
	return ids, nil
}

func (c *centralRegistry) resolve(provider, requested string, scopes []model.Scope) (model.ModelRef, error) {
	reg, err := c.registry(provider)
	if err != nil {
		return model.ModelRef{}, err
	}
	return reg.Resolve(requested, scopes)
}

func (c *centralRegistry) callPlan(provider, requested, surface string, scopes []model.Scope) (model.CallPlan, error) {
	reg, err := c.registry(provider)
	if err != nil {
		return model.CallPlan{}, err
	}
	return reg.CallPlan(requested, surface, scopes)
}

// Service is the model-registry HTTP service.
type Service struct {
	central *centralRegistry
	db      *modelstore.DB
	log     *logx.Logger
	router  *httpx.Router
}

// NewService creates the model-registry service.
func NewService(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
	log := rt.Logs.Logger("model-registry")

	// Open SQLite database
	dbPath := rt.Env.Load().Get("MODEL_REGISTRY_DB")
	if dbPath == "" {
		dbPath = filepath.Join(sourceRoot, defaultDBPath)
	}
	db, err := modelstore.Open(dbPath, modelstore.Options{
		Now:  nil,
		Logf: func(format string, args ...interface{}) { log.Errorf("[modelstore] "+format, args...) },
	})
	if err != nil {
		return nil, nil, err
	}
	dbForClose = db // Capture for shutdown close

	central := newCentralRegistry(db, func(format string, args ...interface{}) {
		log.Errorf("[model-registry] "+format, args...)
	})

	router := httpx.NewRouter()
	router.NotFound = func(w *httpx.Writer, r *http.Request) {
		body := jsonedit.NewObj()
		e := jsonedit.NewObj()
		_ = e.Set("type", "registry_error")
		_ = e.Set("message", "Not Found")
		_ = body.Set("error", e)
		b, _ := body.Encode(jsonedit.PyDefault)
		_ = w.Fail(http.StatusNotFound, http.Header{"Content-Type": {"application/json"}}, b)
	}
	router.MethodNotAllowed = func(w *httpx.Writer, r *http.Request, allow []string) {
		h := http.Header{}
		h.Set("Allow", strings.Join(allow, ", "))
		body := jsonedit.NewObj()
		e := jsonedit.NewObj()
		_ = e.Set("type", "registry_error")
		_ = e.Set("message", "Method Not Allowed")
		_ = body.Set("error", e)
		b, _ := body.Encode(jsonedit.PyDefault)
		_ = w.Fail(http.StatusMethodNotAllowed, h, b)
	}

	// Register routes
	s := &Service{central: central, db: db, log: log, router: router}
	router.Get("/health", s.handleHealth)
	router.Get("/ready", s.handleReady)
	router.Get("/stats", s.handleStats)
	router.Get("/v1/models", s.handleModels)
	router.Get("/v1/models/{canonical_id:path}", s.handleModelInfo)
	router.Post("/v1/resolve", s.handleResolve)
	router.Post("/v1/call-plan", s.handleCallPlan)
	router.Post("/internal/catalog", s.handleIngestCatalog)
	router.Post("/internal/aliases", s.handleIngestAliases)
	router.Post("/internal/observations", s.handleObservation)
	router.Get("/internal/status", s.handleStatus)

	// Wrap router with request size limiter
	handler := httpx.SizeLimiter(maxRequestBytes)(router)

	return handler, nil, nil
}

// requireInternal enforces admin auth on internal endpoints (MODEL-009, MODEL-010).
func (s *Service) requireInternal(w *httpx.Writer, r *http.Request) error {
	if adminToken == "" {
		body := jsonedit.NewObj()
		e := jsonedit.NewObj()
		_ = e.Set("type", "registry_error")
		_ = e.Set("message", "Internal registry writes are disabled; configure MODEL_REGISTRY_ADMIN_TOKEN")
		_ = body.Set("error", e)
		b, _ := body.Encode(jsonedit.PyDefault)
		return w.Fail(http.StatusServiceUnavailable, http.Header{"Content-Type": {"application/json"}}, b)
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	var token string
	if len(auth) >= 7 && strings.EqualFold(auth[:7], "Bearer ") {
		token = auth[7:] // NOT further stripped
	} else {
		token = auth
	}
	if !hmac.Equal([]byte(token), []byte(adminToken)) {
		body := jsonedit.NewObj()
		e := jsonedit.NewObj()
		_ = e.Set("type", "registry_error")
		_ = e.Set("message", "Unauthorized")
		_ = body.Set("error", e)
		b, _ := body.Encode(jsonedit.PyDefault)
		return w.Fail(http.StatusUnauthorized, http.Header{"Content-Type": {"application/json"}}, b)
	}
	return nil
}

// readJSONBody parses the request body as JSON object (MODEL-011).
func (s *Service) readJSONBody(w *httpx.Writer, r *http.Request) (map[string]json.RawMessage, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBytes+1))
	if err != nil {
		return nil, s.failJSON(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
	}
	if int64(len(body)) > maxRequestBytes {
		return nil, s.failJSON(w, http.StatusBadRequest, "invalid JSON body: body too large")
	}
	if len(body) == 0 {
		return nil, s.failJSON(w, http.StatusBadRequest, "invalid JSON body: empty body")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, s.failJSON(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
	}
	return obj, nil
}

func (s *Service) failJSON(w *httpx.Writer, status int, msg string) error {
	body := jsonedit.NewObj()
	e := jsonedit.NewObj()
	_ = e.Set("type", "registry_error")
	_ = e.Set("message", msg)
	_ = body.Set("error", e)
	b, _ := body.Encode(jsonedit.PyDefault)
	return w.Fail(status, http.Header{"Content-Type": {"application/json"}}, b)
}

func (s *Service) validateProvider(body map[string]json.RawMessage) (string, error) {
	raw, ok := body["provider"]
	if !ok {
		return "", &model.ValueError{Msg: "provider is required"}
	}
	var provider string
	if err := json.Unmarshal(raw, &provider); err != nil {
		provider = strings.Trim(strings.TrimSpace(string(raw)), "\"")
	}
	return model.ValidateProviderName(provider)
}

func (s *Service) validateRequestedModel(body map[string]json.RawMessage) (string, error) {
	var raw json.RawMessage
	ok := false
	if raw, ok = body["requested_model"]; !ok {
		raw, ok = body["model"]
	}
	if !ok {
		return "", &model.ValueError{Msg: "requested_model must be a non-empty string"}
	}
	var requested string
	if err := json.Unmarshal(raw, &requested); err != nil {
		requested = strings.Trim(strings.TrimSpace(string(raw)), "\"")
	}
	if requested == "" {
		return "", &model.ValueError{Msg: "requested_model must be a non-empty string"}
	}
	requested = strings.TrimSpace(requested)
	// Validate model id syntax (normalize for validation, but return raw stripped)
	norm := model.PyUnquote(requested)
	if _, err := model.ValidateModelID(norm); err != nil {
		return "", err
	}
	return requested, nil
}

func (s *Service) validateScopeChain(body map[string]json.RawMessage) ([]model.Scope, error) {
	raw, ok := body["scope_chain"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	// Unmarshal as array of arrays (Python uses list of tuples/lists)
	var rawScopes [][]string
	if err := json.Unmarshal(raw, &rawScopes); err != nil {
		return nil, &model.ValueError{Msg: "scope_chain must be a list of at most 100 scopes"}
	}
	if len(rawScopes) > 100 {
		return nil, &model.ValueError{Msg: "scope_chain must be a list of at most 100 scopes"}
	}
	scopes := make([]model.Scope, len(rawScopes))
	for i, sc := range rawScopes {
		if len(sc) != 2 {
			return nil, &model.ValueError{Msg: "scope entries must contain string type and id"}
		}
		// Python rejects whitespace-only strings via strip()
		if strings.TrimSpace(sc[0]) == "" || strings.TrimSpace(sc[1]) == "" || len(sc[0]) > 256 || len(sc[1]) > 256 {
			return nil, &model.ValueError{Msg: "scope entries must contain string type and id"}
		}
		scopes[i] = model.Scope{Type: sc[0], ID: sc[1]}
	}
	return scopes, nil
}

// handleHealth returns the health payload (MODEL-005).
func (s *Service) handleHealth(w *httpx.Writer, r *http.Request) {
	providers := make([]string, 0, len(s.central.registries))
	s.central.mu.Lock()
	for p := range s.central.registries {
		providers = append(providers, p)
	}
	s.central.mu.Unlock()
	sort.Strings(providers)

	o := jsonedit.NewObj()
	_ = o.Set("status", "ok")
	_ = o.Set("service", serviceName)
	_ = o.Set("git_commit", gitCommit)
	_ = o.Set("source_root", sourceRoot)
	_ = o.Set("pid", os.Getpid())
	_ = o.Set("providers_loaded", providers)
	_ = o.Set("model_substitution", false)
	_ = o.Set("provider_substitution", false)
	_ = o.Set("key_rotation", true)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleReady returns the readiness payload (MODEL-006).
func (s *Service) handleReady(w *httpx.Writer, r *http.Request) {
	dbPath := s.db.Path()
	dbOK := false
	if _, err := os.Stat(dbPath); err == nil {
		dbOK = true
	}

	providers := make([]string, 0, len(s.central.registries))
	s.central.mu.Lock()
	for p := range s.central.registries {
		providers = append(providers, p)
	}
	s.central.mu.Unlock()
	sort.Strings(providers)

	// Report ready only if DB is OK AND at least one provider is loaded.
	// Python reference: "ready": bool(db_ok and providers) (service.py:230)
	ready := dbOK && len(providers) > 0
	o := jsonedit.NewObj()
	_ = o.Set("ready", ready)
	_ = o.Set("service", serviceName)
	_ = o.Set("upstream_ok", dbOK)
	_ = o.Set("available", len(providers))
	_ = o.Set("keys", len(providers))
	_ = o.Set("providers", providers)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleStats returns the stats payload (MODEL-007).
func (s *Service) handleStats(w *httpx.Writer, r *http.Request) {
	providers := make([]string, 0, len(s.central.registries))
	s.central.mu.Lock()
	for p := range s.central.registries {
		providers = append(providers, p)
	}
	s.central.mu.Unlock()
	sort.Strings(providers)

	modelsCached := 0
	perProvider := make(map[string]int)
	observations := 0
	for _, p := range providers {
		profiles, err := s.central.listModels(p)
		count := 0
		if err == nil {
			count = len(profiles)
		}
		perProvider[p] = count
		modelsCached += count
		state, err := s.central.state(p)
		if err == nil {
			sm, _ := state.StatusMap("", "")
			observations += len(sm)
		}
	}

	o := jsonedit.NewObj()
	_ = o.Set("uptime_seconds", int64(time.Since(startTS).Seconds()))
	_ = o.Set("keys", len(providers))
	_ = o.Set("available", len(providers))
	_ = o.Set("models_cached", modelsCached)
	_ = o.Set("total_requests", observations)
	_ = o.Set("per_provider_models", perProvider)
	_ = o.Set("providers", providers)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleModels returns the model list for a provider (MODEL-015).
func (s *Service) handleModels(w *httpx.Writer, r *http.Request) {
	provider := r.URL.Query().Get("provider")
	if provider == "" {
		// FastAPI validation error for missing required query param
		detail := jsonedit.NewObj()
		_ = detail.Set("type", "missing")
		_ = detail.Set("loc", []any{"query", "provider"})
		_ = detail.Set("msg", "Field required")
		_ = detail.Set("input", nil)
		errArr := jsonedit.NewObj()
		_ = errArr.Set("detail", []any{detail})
		b, _ := errArr.Encode(jsonedit.PyDefault)
		_ = httpx.WriteJSON(w, http.StatusUnprocessableEntity, b, nil)
		return
	}
	provider, err := model.ValidateProviderName(provider)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	profiles, err := s.central.listModels(provider)
	if err != nil {
		_ = s.failJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	data := make([]any, len(profiles))
	for i, p := range profiles {
		data[i] = p.Obj()
	}
	state, _ := s.central.state(provider)
	ageSec, ok, _ := state.CatalogAgeSec()
	var catalogAge any = nil
	if ok {
		catalogAge = ageSec // float64 from CatalogAgeSec()
	}
	o := jsonedit.NewObj()
	_ = o.Set("object", "list")
	_ = o.Set("provider", provider)
	_ = o.Set("data", data)
	_ = o.Set("model_substitution", false)
	_ = o.Set("catalog_age_sec", catalogAge)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleModelInfo returns a single model profile (MODEL-016).
func (s *Service) handleModelInfo(w *httpx.Writer, r *http.Request) {
	canonicalID := httpx.Param(r, "canonical_id")
	if canonicalID == "" || !strings.Contains(canonicalID, "/") {
		_ = s.failJSON(w, http.StatusBadRequest, "canonical model id must include provider")
		return
	}
	providerPart := canonicalID[:strings.Index(canonicalID, "/")]
	provider, err := model.ValidateProviderName(providerPart)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	reg, err := s.central.registry(provider)
	if err != nil {
		_ = s.failJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	profile, ok := reg.Profile(canonicalID)
	if !ok {
		_ = s.failJSON(w, http.StatusNotFound, "Model profile not found")
		return
	}
	b, _ := profile.Obj().Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleResolve resolves a requested model (MODEL-017).
func (s *Service) handleResolve(w *httpx.Writer, r *http.Request) {
	body, err := s.readJSONBody(w, r)
	if err != nil {
		return
	}
	provider, err := s.validateProvider(body)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	requested, err := s.validateRequestedModel(body)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	scopes, err := s.validateScopeChain(body)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	ref, err := s.central.resolve(provider, requested, scopes)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	o := jsonedit.NewObj()
	_ = o.Set("requested_model", requested)
	_ = o.Set("resolved", ref.Obj())
	_ = o.Set("alias_resolved", ref.IsAlias)
	_ = o.Set("model_changed", false)
	_ = o.Set("model_substitution", false)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleCallPlan builds a call plan (MODEL-021, MODEL-022).
func (s *Service) handleCallPlan(w *httpx.Writer, r *http.Request) {
	body, err := s.readJSONBody(w, r)
	if err != nil {
		return
	}
	provider, err := s.validateProvider(body)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	requested, err := s.validateRequestedModel(body)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	// client_surface validation
	var surface string
	if raw, ok := body["client_surface"]; ok {
		if err := json.Unmarshal(raw, &surface); err != nil {
			surface = strings.Trim(strings.TrimSpace(string(raw)), "\"")
		}
	}
	surface = strings.TrimSpace(surface)
	if surface == "" {
		_ = s.failJSON(w, http.StatusBadRequest, "client_surface must be a non-empty string")
		return
	}
	scopes, err := s.validateScopeChain(body)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	plan, err := s.central.callPlan(provider, requested, surface, scopes)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	o := jsonedit.NewObj()
	_ = o.Set("plan", plan.Obj())
	_ = o.Set("model_substitution", false)
	_ = o.Set("provider_substitution", false)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleIngestCatalog ingests a catalog (MODEL-027).
func (s *Service) handleIngestCatalog(w *httpx.Writer, r *http.Request) {
	if err := s.requireInternal(w, r); err != nil {
		return
	}
	body, err := s.readJSONBody(w, r)
	if err != nil {
		return
	}
	provider, err := s.validateProvider(body)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	// models: body["models"] or body["data"] or [] (null treated as empty list)
	var modelsRaw json.RawMessage
	if raw, ok := body["models"]; ok {
		modelsRaw = raw
	} else if raw, ok := body["data"]; ok {
		modelsRaw = raw
	}
	var modelsList []json.RawMessage
	if modelsRaw != nil && string(modelsRaw) != "null" {
		if err := json.Unmarshal(modelsRaw, &modelsList); err != nil || modelsList == nil {
			_ = s.failJSON(w, http.StatusBadRequest, "models must be a list")
			return
		}
	}
	entries := model.EntriesFromRaw(modelsList)
	if err := model.ValidateCatalogEntries(entries); err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	revision := "catalog"
	if raw, ok := body["revision"]; ok {
		var rev string
		if err := json.Unmarshal(raw, &rev); err == nil {
			revision = rev
		} else {
			revision = strings.Trim(strings.TrimSpace(string(raw)), "\"")
		}
	}
	ids, err := s.central.registerCatalog(provider, entries, revision)
	if err != nil {
		_ = s.failJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	o := jsonedit.NewObj()
	_ = o.Set("provider", provider)
	_ = o.Set("registered", len(ids))
	_ = o.Set("ids", ids)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleIngestAliases ingests alias bindings (MODEL-033).
func (s *Service) handleIngestAliases(w *httpx.Writer, r *http.Request) {
	if err := s.requireInternal(w, r); err != nil {
		return
	}
	body, err := s.readJSONBody(w, r)
	if err != nil {
		return
	}
	provider, err := s.validateProvider(body)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	var bindingsRaw json.RawMessage
	if raw, ok := body["bindings"]; ok {
		bindingsRaw = raw
	}
	var bindingsList []json.RawMessage
	if bindingsRaw != nil {
		if err := json.Unmarshal(bindingsRaw, &bindingsList); err != nil || bindingsList == nil {
			_ = s.failJSON(w, http.StatusBadRequest, "bindings must be a list of at most 1000 items")
			return
		}
	}
	if len(bindingsList) > 1000 {
		_ = s.failJSON(w, http.StatusBadRequest, "bindings must be a list of at most 1000 items")
		return
	}
	var validated []model.AliasBinding
	for _, raw := range bindingsList {
		var item map[string]json.RawMessage
		if err := json.Unmarshal(raw, &item); err != nil {
			_ = s.failJSON(w, http.StatusBadRequest, "alias binding must be an object")
			return
		}
		getStr := func(key string) string {
			if raw, ok := item[key]; ok {
				var s string
				if err := json.Unmarshal(raw, &s); err == nil {
					return s
				}
				return strings.Trim(strings.TrimSpace(string(raw)), "\"")
			}
			return ""
		}
		binding := model.AliasBinding{
			ScopeType:       getStr("scope_type"),
			ScopeID:         getStr("scope_id"),
			Alias:           getStr("alias"),
			CanonicalTarget: getStr("canonical_target"),
			Revision:        getStr("revision"),
			Source:          getStr("source"),
		}
		if binding.ScopeType == "" {
			binding.ScopeType = "wrapper"
		}
		if binding.ScopeID == "" {
			binding.ScopeID = provider
		}
		if binding.Source == "" {
			binding.Source = "central"
		}
		// Validate alias and canonical_target
		normAlias := model.PyUnquote(binding.Alias)
		if _, err := model.ValidateModelID(normAlias); err != nil {
			_ = s.failJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		if _, err := model.ValidateModelID(binding.CanonicalTarget); err != nil {
			_ = s.failJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		prefix := provider + "/"
		if len(binding.CanonicalTarget) < len(prefix) || binding.CanonicalTarget[:len(prefix)] != prefix {
			_ = s.failJSON(w, http.StatusBadRequest, "alias target must belong to the registry provider and include a model id")
			return
		}
		if binding.CanonicalTarget[len(prefix):] == "" {
			_ = s.failJSON(w, http.StatusBadRequest, "alias target must belong to the registry provider and include a model id")
			return
		}
		validated = append(validated, binding)
	}
	// Atomic batch: validate all first, then apply all atomically (MODEL-033)
	reg, err := s.central.registry(provider)
	if err != nil {
		_ = s.failJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Apply all bindings atomically - all succeed or none are persisted
	if len(validated) > 0 {
		if err := reg.BindMany(validated); err != nil {
			_ = s.failJSON(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	// Return response
	o := jsonedit.NewObj()
	_ = o.Set("provider", provider)
	_ = o.Set("registered", len(validated))
	bindingsData := make([]any, len(validated))
	for i, b := range validated {
		bindingsData[i] = b.Obj()
	}
	_ = o.Set("bindings", bindingsData)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleObservation records an observation (MODEL-035).
func (s *Service) handleObservation(w *httpx.Writer, r *http.Request) {
	if err := s.requireInternal(w, r); err != nil {
		return
	}
	body, err := s.readJSONBody(w, r)
	if err != nil {
		return
	}
	provider, err := s.validateProvider(body)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	getStr := func(key string) string {
		if raw, ok := body[key]; ok {
			var s string
			if err := json.Unmarshal(raw, &s); err == nil {
				return s
			}
			return strings.Trim(strings.TrimSpace(string(raw)), "\"")
		}
		return ""
	}
	modelID := strings.TrimSpace(getStr("canonical_model_id"))
	if modelID == "" {
		modelID = strings.TrimSpace(getStr("model"))
	}
	if modelID == "" {
		_ = s.failJSON(w, http.StatusBadRequest, "canonical_model_id is required")
		return
	}
	accountScope := getStr("account_scope_hash")
	state := getStr("state")
	if state == "" {
		state = "unknown"
	}
	reasonCode := getStr("reason_code")
	reasonDetail := getStr("reason_detail")
	endpoint := getStr("endpoint")
	// http_status validation - reject float (with decimal point), bool, dict, list per Python behavior
	var httpStatus int
	if raw, ok := body["http_status"]; ok {
		// Check raw JSON for float format (contains '.' or 'e'/'E')
		rawStr := string(raw)
		isFloat := false
		for _, c := range rawStr {
			if c == '.' || c == 'e' || c == 'E' {
				isFloat = true
				break
			}
		}
		var v any
		if err := json.Unmarshal(raw, &v); err == nil {
			switch val := v.(type) {
			case float64:
				if isFloat {
					// Python explicitly rejects float (e.g., 200.0, 1e2)
					_ = s.failJSON(w, http.StatusBadRequest, "http_status must be 0 or an integer from 100 to 599")
					return
				}
				// Integer JSON number (e.g., 200) - accept
				httpStatus = int(val)
			case bool:
				_ = s.failJSON(w, http.StatusBadRequest, "http_status must be 0 or an integer from 100 to 599")
				return
			case map[string]any: // dict
				_ = s.failJSON(w, http.StatusBadRequest, "http_status must be 0 or an integer from 100 to 599")
				return
			case []any: // list
				_ = s.failJSON(w, http.StatusBadRequest, "http_status must be 0 or an integer from 100 to 599")
				return
			case string:
				if n, err := strconv.Atoi(val); err == nil {
					httpStatus = n
				} else {
					_ = s.failJSON(w, http.StatusBadRequest, "http_status must be 0 or an integer from 100 to 599")
					return
				}
			default:
				_ = s.failJSON(w, http.StatusBadRequest, "http_status must be 0 or an integer from 100 to 599")
				return
			}
		}
	}
	if httpStatus != 0 && (httpStatus < 100 || httpStatus > 599) {
		_ = s.failJSON(w, http.StatusBadRequest, "http_status must be 0 or an integer from 100 to 599")
		return
	}
	// Validate observation
	v, err := model.ValidateObservation(modelID, accountScope, state, reasonCode, reasonDetail, endpoint)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	stateStore, err := s.central.state(provider)
	if err != nil {
		_ = s.failJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	result, err := stateStore.RecordStatus(v.ModelID, v.AccountScope, v.State, httpStatus, v.ReasonCode, v.ReasonDetail, v.Endpoint, 0)
	if err != nil {
		_ = s.failJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	o := jsonedit.NewObj()
	_ = o.Set("provider", provider)
	_ = o.Set("model", v.ModelID)
	_ = o.Set("observation", result.Obj())
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}

// handleStatus returns the scoped status map (MODEL-038).
func (s *Service) handleStatus(w *httpx.Writer, r *http.Request) {
	// GET /internal/status has 422-before-401 quirk (MODEL-010): provider validation first
	provider := r.URL.Query().Get("provider")
	if provider == "" {
		// FastAPI validation error for missing required query param
		detail := jsonedit.NewObj()
		_ = detail.Set("type", "missing")
		_ = detail.Set("loc", []any{"query", "provider"})
		_ = detail.Set("msg", "Field required")
		_ = detail.Set("input", nil)
		errArr := jsonedit.NewObj()
		_ = errArr.Set("detail", []any{detail})
		b, _ := errArr.Encode(jsonedit.PyDefault)
		_ = httpx.WriteJSON(w, http.StatusUnprocessableEntity, b, nil)
		return
	}
	// Then auth
	if err := s.requireInternal(w, r); err != nil {
		return
	}
	provider, err := model.ValidateProviderName(provider)
	if err != nil {
		_ = s.failJSON(w, http.StatusBadRequest, "invalid provider: "+err.Error())
		return
	}
	stateStore, err := s.central.state(provider)
	if err != nil {
		_ = s.failJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	states, err := stateStore.StatusMap("", "")
	if err != nil {
		_ = s.failJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	o := jsonedit.NewObj()
	_ = o.Set("provider", provider)
	statesObj := jsonedit.NewObj()
	for k, v := range states {
		_ = statesObj.Set(k, v)
	}
	_ = o.Set("states", statesObj)
	b, _ := o.Encode(jsonedit.Starlette)
	_ = httpx.WriteJSON(w, http.StatusOK, b, nil)
}
