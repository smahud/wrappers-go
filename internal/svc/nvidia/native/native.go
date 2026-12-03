// Parity: nvidia-python/src/main.py:3347-3643,4722-4883,4924-5150 | KEYPOOL-024, KEYPOOL-027, NVIDIA-014, NVIDIA-017, NVIDIA-018, NVIDIA-033, NVIDIA-036, NVIDIA-037, NVIDIA-038, NVIDIA-039, NVIDIA-040, NVIDIA-046, NVIDIA-047, TRANSLATIONS-046, TRANSLATIONS-050, STREAMING-045, STREAMING-046, STREAMING-047, STREAMING-049, STREAMING-055, RESPONSES-032, RESPONSES-033, CONTRACT-005
package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/pump"
	"github.com/smahud/wrappers-go/internal/svc/nvidia/native/buildcatalog"
)

// Mount registers the NVIDIA native surface handlers on the router.
func Mount(r *httpx.Router, d *proxy.Deps) {
	h := &Handler{deps: d}
	// Native OpenAI-compatible surfaces
	r.Post("/v1/chat/completions", h.ChatCompletions)
	r.Post("/v1/complete", h.LegacyComplete)
	r.Post("/v1/embeddings", h.Embeddings)
	r.Post("/v1/ranking", h.Ranking)

	// Image generation/editing
	r.Post("/v1/images/generations", h.ImageGenerations)
	r.Post("/v1/images/edits", h.ImageEdits)

	// Native contract proxy (Build documented contracts)
	r.Post("/v1/native/{model_id:path}", h.NativeContract)

	// Catch-all proxy for other OpenAI/legacy paths
	r.Handle([]string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead},
		"/{path:path}", h.CatchAll)
}

// Handler handles the NVIDIA native surfaces.
type Handler struct {
	deps *proxy.Deps
}

// ChatCompletions handles POST /v1/chat/completions.
// Parity: nvidia-python/src/main.py:3347-3381,3861-3889,4279-4303,4305-4619
func (h *Handler) ChatCompletions(w *httpx.Writer, req *http.Request) {
	// Create scope for lease leak backstop
	ctx, scope := keypool.WithScope(req.Context())
	req = req.WithContext(ctx)
	defer func() {
		if leaked := scope.ReleaseAll(); leaked > 0 {
			// Lease leak detected - counted in wrapper_lease_leaks_total
		}
	}()

	// Read body
	body, err := io.ReadAll(req.Body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Invalid JSON: unexpected EOF","type":"invalid_request_error"}}`)
		return
	}
	defer req.Body.Close()

	bodyObj, err := jsonedit.Parse(body)
	if err != nil {
		h.fail(w, 400, fmt.Sprintf(`{"error":{"message":"Invalid JSON: %s","type":"invalid_request_error"}}`, err.Error()))
		return
	}

	// Deprecated model redirect check (NVIDIA-032)
	if dep := getDeprecatedRedirectInfo(bodyObj, h.deps.Env); dep != nil {
		h.fail(w, 410, fmt.Sprintf(`{"error":{"message":"Model \"%s\" has been renamed to \"%s\" in the NVIDIA NIM catalog. Update your request to use \"%s\".","type":"invalid_request_error"}}`, dep.From, dep.To, dep.To))
		return
	}

	// max_tokens validation
	if err := validateMaxTokens(bodyObj); err != nil {
		h.fail(w, 400, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))
		return
	}

	// Tool role validation
	compatLayer := 0
	if h.deps.Env != nil {
		if val, err := strconv.Atoi(h.deps.Env("COMPATIBILITY_LAYER")); err == nil {
			compatLayer = val
		}
	}
	if err := validateToolRoles(bodyObj, compatLayer); err != nil {
		h.fail(w, 400, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))
		return
	}

	// Resolve model alias
	requestedModel := bodyObj.GetString("model", "")
	modelRef, err := h.deps.Model.Resolve(requestedModel, nil)
	if err != nil {
		h.fail(w, 400, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))
		return
	}
	modelID := modelRef.ProviderModelID

	// Check if model is retired/unavailable
	if isModelUnavailable(modelID, h.deps.Env) {
		h.fail(w, 404, fmt.Sprintf(`{"error":{"message":"Model %s is retired or unavailable","type":"invalid_request_error"}}`, modelID))
		return
	}

	// Set resolved model in body
	bodyObj.Set("model", modelID)

	// Map max_completion_tokens to max_tokens when max_tokens is absent
	// Parity: nvidia-python/src/main.py:4285-4287 in _prepare_proxy_body
	if _, hasMaxTokens := bodyObj.Get("max_tokens"); !hasMaxTokens {
		if maxCompletionRaw, ok := bodyObj.Get("max_completion_tokens"); ok && len(maxCompletionRaw) > 0 {
			bodyObj.SetRaw("max_tokens", maxCompletionRaw)
			bodyObj.Delete("max_completion_tokens")
		}
	}

	// Stream guard for non-chat model types (NVIDIA-033)
	// Python: body.get('stream') is not True (strict: only JSON true passes)
	isStreamingStrict := bodyObj.GetBool("stream", false)
	if isStreamingStrict {
		if !supportsStreaming(modelID) {
			h.fail(w, 400, fmt.Sprintf(`{"error":{"message":"Model \"%s\" (type=%s) does not support streaming via /v1/chat/completions. Streaming is only available for chat/vision_chat/parse models. Send stream=false or use a chat model.","type":"invalid_request_error"}}`, modelID, classifyModelType(modelID)))
			return
		}
	}

	// Apply MODEL_MAX_TOKENS_CAPS
	clampMaxTokensForModel(bodyObj, modelID, h.deps.Env)

	// stream_options injection (STREAMING-046)
	maybeInjectStreamOptions(bodyObj, h.deps.Env)

	// Proxy via core - use strict JSON boolean for chat/completions
	// Parity: Python uses body.get('stream') is not True for guard, but truthy for stream_options
	isStreaming := bodyObj.GetBool("stream", false)
	preq := &proxy.Request{
		Method:   http.MethodPost,
		Path:     "/v1/chat/completions",
		RawQuery: req.URL.RawQuery,
		Header:   req.Header,
		Body:     bodyObj.Bytes(),
		Model:    modelID,
		Stream:   isStreaming,
	}
	res, rep := h.deps.Core.Do(ctx, preq)
	if rep != nil {
		proxy.WriteResultSimple(w, nil, rep)
		return
	}
	proxy.WriteResult(w, res, nil, preq.Stream, nil, pump.Opts{
		Ctx:       ctx,
		Heartbeat: h.deps.Core.Policy.Heartbeat,
		Interval:  5 * time.Second, // HEARTBEAT_INTERVAL_MS default
		Usage:     pump.UsageNvidia,
	})
}

// LegacyComplete handles POST /v1/complete (legacy).
// Parity: nvidia-python/src/main.py:3383-3394
func (h *Handler) LegacyComplete(w *httpx.Writer, req *http.Request) {
	ctx, scope := keypool.WithScope(req.Context())
	req = req.WithContext(ctx)
	defer func() {
		if leaked := scope.ReleaseAll(); leaked > 0 {
		}
	}()

	body, err := io.ReadAll(req.Body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}
	defer req.Body.Close()

	bodyObj, err := jsonedit.Parse(body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}

	// Convert prompt to messages if present
	if promptRaw, ok := bodyObj.Get("prompt"); ok && len(promptRaw) > 0 {
		if _, hasMessages := bodyObj.Get("messages"); !hasMessages {
			bodyObj.Set("messages", []map[string]interface{}{
				{"role": "user", "content": string(promptRaw)},
			})
			bodyObj.Delete("prompt")
		}
	}

	// Resolve model alias
	requestedModel := bodyObj.GetString("model", "")
	modelRef, err := h.deps.Model.Resolve(requestedModel, nil)
	if err != nil {
		h.fail(w, 400, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))
		return
	}
	modelID := modelRef.ProviderModelID
	bodyObj.Set("model", modelID)

	// No max_tokens validation, no tool-role validation, no deprecated redirect check

	if isModelUnavailable(modelID, h.deps.Env) {
		h.fail(w, 404, fmt.Sprintf(`{"error":{"message":"Model %s is retired or unavailable","type":"invalid_request_error"}}`, modelID))
		return
	}

	// Use strict JSON boolean for chat/completions path
	isStreaming := bodyObj.GetBool("stream", false)
	preq := &proxy.Request{
		Method:   http.MethodPost,
		Path:     "/v1/chat/completions",
		RawQuery: req.URL.RawQuery,
		Header:   req.Header,
		Body:     bodyObj.Bytes(),
		Model:    modelID,
		Stream:   isStreaming,
	}
	res, rep := h.deps.Core.Do(ctx, preq)
	if rep != nil {
		proxy.WriteResultSimple(w, nil, rep)
		return
	}
	proxy.WriteResult(w, res, nil, preq.Stream, nil, pump.Opts{
		Ctx:       ctx,
		Heartbeat: h.deps.Core.Policy.Heartbeat,
		Interval:  5 * time.Second,
		Usage:     pump.UsageNvidia,
	})
}

// Embeddings handles POST /v1/embeddings.
// Parity: nvidia-python/src/main.py:3495-3512,4722-4883
func (h *Handler) Embeddings(w *httpx.Writer, req *http.Request) {
	ctx, scope := keypool.WithScope(req.Context())
	req = req.WithContext(ctx)
	defer func() {
		if leaked := scope.ReleaseAll(); leaked > 0 {
		}
	}()

	body, err := io.ReadAll(req.Body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}
	defer req.Body.Close()

	bodyObj, err := jsonedit.Parse(body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}

	// Add input_type='query' when input is a string (including empty) and input_type absent
	// Parity: nvidia-python/src/main.py:3502-3504 uses isinstance(body.get('input'), str) which includes empty string
	if _, ok := bodyObj.Str("input"); ok {
		if _, hasInputType := bodyObj.Get("input_type"); !hasInputType {
			bodyObj.Set("input_type", "query")
		}
	}

	// Resolve model alias
	requestedModel := bodyObj.GetString("model", "")
	modelRef, err := h.deps.Model.Resolve(requestedModel, nil)
	if err != nil {
		h.fail(w, 400, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))
		return
	}
	modelID := modelRef.ProviderModelID
	bodyObj.Set("model", modelID)

	if isModelUnavailable(modelID, h.deps.Env) {
		h.fail(w, 404, fmt.Sprintf(`{"error":{"message":"Model %s is retired or unavailable","type":"invalid_request_error"}}`, modelID))
		return
	}

	isStreaming := bodyObj.GetBool("stream", false)
	preq := &proxy.Request{
		Method:   http.MethodPost,
		Path:     "/v1/embeddings",
		RawQuery: req.URL.RawQuery,
		Header:   req.Header,
		Body:     bodyObj.Bytes(),
		Model:    modelID,
		Stream:   isStreaming,
	}
	res, rep := h.deps.Core.Do(ctx, preq)
	if rep != nil {
		proxy.WriteResultSimple(w, nil, rep)
		return
	}
	proxy.WriteResult(w, res, nil, preq.Stream, nil, pump.Opts{
		Ctx:       ctx,
		Heartbeat: h.deps.Core.Policy.Heartbeat,
		Interval:  5 * time.Second,
		Usage:     pump.UsageNvidia,
	})
}

// Ranking handles POST /v1/ranking (NeMo reranking).
// Parity: nvidia-python/src/main.py:3514-3530
func (h *Handler) Ranking(w *httpx.Writer, req *http.Request) {
	ctx, scope := keypool.WithScope(req.Context())
	req = req.WithContext(ctx)
	defer func() {
		if leaked := scope.ReleaseAll(); leaked > 0 {
		}
	}()

	body, err := io.ReadAll(req.Body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}
	defer req.Body.Close()

	bodyObj, err := jsonedit.Parse(body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}

	// Resolve model alias
	requestedModel := bodyObj.GetString("model", "")
	modelRef, err := h.deps.Model.Resolve(requestedModel, nil)
	if err != nil {
		h.fail(w, 400, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))
		return
	}
	modelID := modelRef.ProviderModelID
	bodyObj.Set("model", modelID)

	// For ranking URL, we need the full model ID with provider prefix (publisher/model).
	// Use CanonicalID which includes the provider prefix: "nvidia/publisher/model" -> "publisher/model"
	rankingModelID := modelRef.CanonicalID
	if strings.HasPrefix(rankingModelID, h.deps.Model.Provider()+"/") {
		rankingModelID = strings.TrimPrefix(rankingModelID, h.deps.Model.Provider()+"/")
	}

	// Normalize ranking body: query string -> {text: query}, passages items non-dict -> {text: str(item)}
	bodyObj = normalizeRankingBody(bodyObj, modelID)

	if isModelUnavailable(modelID, h.deps.Env) {
		h.fail(w, 404, fmt.Sprintf(`{"error":{"message":"Model %s is retired or unavailable","type":"invalid_request_error"}}`, modelID))
		return
	}

	// Model must have publisher/model format (contains '/')
	if !strings.Contains(rankingModelID, "/") {
		h.fail(w, 400, `{"error":{"message":"NVIDIA reranking requires a publisher/model id","type":"invalid_request_error"}}`)
		return
	}
	parts := strings.Split(rankingModelID, "/")

	// Build model-specific ranking target URL (NeMo reranking endpoint)
	// Parity: nvidia-python/src/main.py:1871-1877 nvidia_reranking_url
	targetURL := buildRankingTargetURL(rankingModelID)
	// Allow override for testing (e.g., point to mock server)
	if h.deps.Env != nil {
		if override := h.deps.Env("NVIDIA_RANKING_BASE_URL"); override != "" {
			targetURL = strings.TrimRight(override, "/") + "/v1/retrieval/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) + "/reranking"
		}
	}
	if targetURL == "" {
		h.fail(w, 400, `{"error":{"message":"NVIDIA reranking requires a publisher/model id","type":"invalid_request_error"}}`)
		return
	}

	isStreaming := bodyObj.GetBool("stream", false)
	preq := &proxy.Request{
		Method:    http.MethodPost,
		Path:      "/v1/ranking",
		RawQuery:  req.URL.RawQuery,
		Header:    req.Header,
		Body:      bodyObj.Bytes(),
		Model:     modelID,
		Stream:    isStreaming,
		TargetURL: targetURL,
	}
	res, rep := h.deps.Core.Do(ctx, preq)
	if rep != nil {
		proxy.WriteResultSimple(w, nil, rep)
		return
	}
	proxy.WriteResult(w, res, nil, preq.Stream, nil, pump.Opts{
		Ctx:       ctx,
		Heartbeat: h.deps.Core.Policy.Heartbeat,
		Interval:  5 * time.Second,
		Usage:     pump.UsageNvidia,
	})
}

// ImageGenerations handles POST /v1/images/generations.
// Parity: nvidia-python/src/main.py:3539-3583
func (h *Handler) ImageGenerations(w *httpx.Writer, req *http.Request) {
	ctx, scope := keypool.WithScope(req.Context())
	req = req.WithContext(ctx)
	defer func() {
		if leaked := scope.ReleaseAll(); leaked > 0 {
		}
	}()

	body, err := io.ReadAll(req.Body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}
	defer req.Body.Close()

	bodyObj, err := jsonedit.Parse(body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}

	requestedModel := bodyObj.GetString("model", "")
	modelID := requestedModel // No alias resolution for images (raw body.model used)

	// Get NVIDIA pool for models_cached check
	// The Pool in proxy.Deps is an interface that wraps *keypool.NvidiaPool via poolAdapter
	var nvidiaPool *keypool.NvidiaPool
	if adapter, ok := h.deps.Pool.(interface{ GetNvidiaPool() *keypool.NvidiaPool }); ok {
		nvidiaPool = adapter.GetNvidiaPool()
	}

	// Check if model is known and available
	if !isImageModelKnown(modelID, nvidiaPool) || isModelUnavailable(modelID, h.deps.Env) {
		h.fail(w, 404, fmt.Sprintf(`{"error":{"message":"Image model %s is not available","type":"invalid_request_error"}}`, modelID))
		return
	}

	// Prepare native body: remove model, n, size, response_format, user
	nativeBody := bodyObj.Clone()
	for _, k := range []string{"model", "n", "size", "response_format", "user"} {
		nativeBody.Delete(k)
	}

	// Convert size WxH to width/height (setdefault: only set if not already present)
	// Parity: nvidia-python/src/main.py:3559-3564 uses setdefault
	if sizeStr, ok := bodyObj.Str("size"); ok && strings.Contains(strings.ToLower(sizeStr), "x") {
		parts := strings.Split(strings.ToLower(sizeStr), "x")
		if len(parts) == 2 {
			if w, err := parseInt(parts[0]); err == nil {
				if _, hasWidth := nativeBody.Get("width"); !hasWidth {
					nativeBody.Set("width", w)
				}
			}
			if h, err := parseInt(parts[1]); err == nil {
				if _, hasHeight := nativeBody.Get("height"); !hasHeight {
					nativeBody.Set("height", h)
				}
			}
		}
	}

	// flux-3-image-klein default steps (setdefault: only set if not already present)
	// Parity: nvidia-python/src/main.py:3567-3568 uses setdefault
	if strings.Contains(strings.ToLower(modelID), "flux-3-image-klein") {
		if _, hasSteps := nativeBody.Get("steps"); !hasSteps {
			nativeBody.Set("steps", 16)
		}
	}

	// Stability-style models
	if isStabilityModel(modelID) {
		prompt := bodyObj.GetString("prompt", "")
		nativeBody.Set("text_prompts", []map[string]interface{}{{"text": prompt, "weight": 1}})
		nativeBody.Delete("prompt")
	}

	// Check Build contract
	targetURL := ""
	if buildRow := getBuildContract(modelID); buildRow != nil {
		target, nativeError := getNativeContractTarget(modelID, buildRow, h.deps.Env)
		if nativeError == "DEPLOYMENT_REQUIRED" {
			h.fail(w, 503, `{"error":{"message":"This Downloadable NVIDIA NIM requires NVIDIA_NIM_BASE_URL","type":"service_unavailable","code":"DEPLOYMENT_REQUIRED"}}`)
			return
		}
		if nativeError == "NATIVE_PROTOCOL_REQUIRED" {
			h.fail(w, 501, `{"error":{"message":"This model uses a native NVIDIA protocol, not image REST","type":"not_implemented","code":"NATIVE_PROTOCOL_REQUIRED"}}`)
			return
		}
		if target != "" {
			// Custom target URL from Build contract
			// Parity: nvidia-python/src/main.py:3580-3582 uses target for proxy
			targetURL = target
		}
	}

	preq := &proxy.Request{
		Method:    http.MethodPost,
		Path:      "/v1/images/generations",
		RawQuery:  req.URL.RawQuery,
		Header:    req.Header,
		Body:      nativeBody.Bytes(),
		Model:     modelID,
		Stream:    false,
		TargetURL: targetURL,
	}
	res, rep := h.deps.Core.Do(ctx, preq)
	if rep != nil {
		proxy.WriteResultSimple(w, nil, rep)
		return
	}
	proxy.WriteResultSimple(w, res, nil)
}

// ImageEdits handles POST /v1/images/edits.
// Parity: nvidia-python/src/main.py:3585-3622
func (h *Handler) ImageEdits(w *httpx.Writer, req *http.Request) {
	ctx, scope := keypool.WithScope(req.Context())
	req = req.WithContext(ctx)
	defer func() {
		if leaked := scope.ReleaseAll(); leaked > 0 {
		}
	}()

	body, err := io.ReadAll(req.Body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}
	defer req.Body.Close()

	bodyObj, err := jsonedit.Parse(body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}

	requestedModel := bodyObj.GetString("model", "")
	modelID := requestedModel

	// Get NVIDIA pool for models_cached check
	// The Pool in proxy.Deps is an interface that wraps *keypool.NvidiaPool via poolAdapter
	var nvidiaPool *keypool.NvidiaPool
	if adapter, ok := h.deps.Pool.(interface{ GetNvidiaPool() *keypool.NvidiaPool }); ok {
		nvidiaPool = adapter.GetNvidiaPool()
	}

	if !isImageModelKnown(modelID, nvidiaPool) || isModelUnavailable(modelID, h.deps.Env) {
		h.fail(w, 404, fmt.Sprintf(`{"error":{"message":"Image model %s is not available","type":"invalid_request_error"}}`, modelID))
		return
	}

	nativeBody := bodyObj.Clone()
	for _, k := range []string{"model", "n", "size", "response_format", "user"} {
		nativeBody.Delete(k)
	}

	// Convert size WxH to width/height (setdefault: only set if not already present)
	// Parity: nvidia-python/src/main.py:3602-3607 uses setdefault
	if sizeStr, ok := bodyObj.Str("size"); ok && strings.Contains(strings.ToLower(sizeStr), "x") {
		parts := strings.Split(strings.ToLower(sizeStr), "x")
		if len(parts) == 2 {
			if w, err := parseInt(parts[0]); err == nil {
				if _, hasWidth := nativeBody.Get("width"); !hasWidth {
					nativeBody.Set("width", w)
				}
			}
			if h, err := parseInt(parts[1]); err == nil {
				if _, hasHeight := nativeBody.Get("height"); !hasHeight {
					nativeBody.Set("height", h)
				}
			}
		}
	}

	if strings.Contains(strings.ToLower(modelID), "flux-3-image-klein") {
		// setdefault: only set if not already present
		// Parity: nvidia-python/src/main.py:3610-3611 uses setdefault
		if _, hasSteps := nativeBody.Get("steps"); !hasSteps {
			nativeBody.Set("steps", 16)
		}
	}

	// Edits default mode (setdefault: only set if not already present)
	// Parity: nvidia-python/src/main.py:3612 uses setdefault
	if _, hasMode := nativeBody.Get("mode"); !hasMode {
		nativeBody.Set("mode", "Image Editing")
	}

	// Stability-style models: text_prompts conversion ONLY in ImageGenerations, not ImageEdits
	// Parity: nvidia-python/src/main.py:3569-3572 only in image_generations handler
	// ImageEdits does NOT have this conversion

	targetURL := ""
	if buildRow := getBuildContract(modelID); buildRow != nil {
		target, nativeError := getNativeContractTarget(modelID, buildRow, h.deps.Env)
		if nativeError == "DEPLOYMENT_REQUIRED" {
			h.fail(w, 503, `{"error":{"message":"This Downloadable NVIDIA NIM requires NVIDIA_NIM_BASE_URL","type":"service_unavailable","code":"DEPLOYMENT_REQUIRED"}}`)
			return
		}
		if nativeError == "NATIVE_PROTOCOL_REQUIRED" {
			h.fail(w, 501, `{"error":{"message":"This model uses a native NVIDIA protocol, not image REST","type":"not_implemented","code":"NATIVE_PROTOCOL_REQUIRED"}}`)
			return
		}
		if target != "" {
			// Custom target URL from Build contract
			// Parity: nvidia-python/src/main.py:3620-3622 uses target for proxy
			targetURL = target
		}
	}

	preq := &proxy.Request{
		Method:    http.MethodPost,
		Path:      "/v1/images/edits",
		RawQuery:  req.URL.RawQuery,
		Header:    req.Header,
		Body:      nativeBody.Bytes(),
		Model:     modelID,
		Stream:    false,
		TargetURL: targetURL,
	}
	res, rep := h.deps.Core.Do(ctx, preq)
	if rep != nil {
		proxy.WriteResultSimple(w, nil, rep)
		return
	}
	proxy.WriteResultSimple(w, res, nil)
}

// NativeContract handles POST /v1/native/{model_id:path}.
// Parity: nvidia-python/src/main.py:3532-3537,4621-4720
func (h *Handler) NativeContract(w *httpx.Writer, req *http.Request) {
	ctx, scope := keypool.WithScope(req.Context())
	req = req.WithContext(ctx)
	defer func() {
		if leaked := scope.ReleaseAll(); leaked > 0 {
		}
	}()

	modelID := httpx.Param(req, "model_id")
	modelRef, err := h.deps.Model.Resolve(modelID, nil)
	if err != nil {
		h.fail(w, 400, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))
		return
	}
	modelID = modelRef.ProviderModelID

	// Check Build catalog
	buildRow := getBuildContract(modelID)
	if buildRow == nil {
		h.fail(w, 404, fmt.Sprintf(`{"error":{"message":"Model %s is not present in the reconciled NVIDIA Build catalog","type":"invalid_request_error","code":"MODEL_NOT_IN_BUILD_CATALOG"}}`, modelID))
		return
	}

	target, nativeError := getNativeContractTarget(modelID, buildRow, h.deps.Env)
	if nativeError == "MODEL_NOT_IN_BUILD_CATALOG" {
		h.fail(w, 404, fmt.Sprintf(`{"error":{"message":"Model %s is not present in the reconciled NVIDIA Build catalog","type":"invalid_request_error","code":"MODEL_NOT_IN_BUILD_CATALOG"}}`, modelID))
		return
	}
	if nativeError == "NATIVE_PROTOCOL_REQUIRED" {
		grpcMethod := ""
		if contractRaw, ok := buildRow.Get("contract"); ok {
			if contractObj, err := jsonedit.Parse(contractRaw); err == nil {
				grpcMethod = contractObj.GetString("grpc_method", "")
			}
		}
		h.fail(w, 501, fmt.Sprintf(`{"error":{"message":"This Build model exposes a native NVIDIA gRPC contract; use the documented gRPC client","type":"not_implemented","code":"NATIVE_PROTOCOL_REQUIRED","endpoint":"grpc://grpc.nvcf.nvidia.com:443","grpc_method":"%s"}}`, grpcMethod))
		return
	}
	if nativeError == "DEPLOYMENT_REQUIRED" {
		buildURL := buildRow.GetString("build_url", "")
		h.fail(w, 503, fmt.Sprintf(`{"error":{"message":"This Downloadable NVIDIA NIM requires a deployed NIM endpoint; set NVIDIA_NIM_BASE_URL","type":"service_unavailable","code":"DEPLOYMENT_REQUIRED","model":"%s","build_url":"%s"}}`, modelID, buildURL))
		return
	}
	if target == "" {
		h.fail(w, 503, `{"error":{"message":"The documented native contract is not currently routable","type":"service_unavailable","code":"CONTRACT_UNVERIFIED"}}`)
		return
	}

	body, err := io.ReadAll(req.Body)
	if err != nil {
		h.fail(w, 400, `{"error":{"message":"Native NVIDIA contract requires a JSON request body","type":"invalid_request_error","code":"INVALID_NATIVE_JSON"}}`)
		return
	}
	defer req.Body.Close()

	bodyObj := jsonedit.NewObj()
	if len(body) > 0 {
		bodyObj, err = jsonedit.Parse(body)
		if err != nil {
			// Parity: Python returns INVALID_NATIVE_BODY for non-object, INVALID_NATIVE_JSON for invalid JSON
			if errors.Is(err, jsonedit.ErrNotObject) {
				h.fail(w, 400, `{"error":{"message":"Native NVIDIA contract requires a JSON object body","type":"invalid_request_error","code":"INVALID_NATIVE_BODY"}}`)
			} else {
				h.fail(w, 400, `{"error":{"message":"Native NVIDIA contract requires a JSON request body","type":"invalid_request_error","code":"INVALID_NATIVE_JSON"}}`)
			}
			return
		}
	}
	// jsonedit.Parse ensures top-level is an object (ErrNotObject for non-object)

	// Stream guard for non-chat model types (NVIDIA-033)
	// Parity: nvidia-python/src/main.py:1597-1606 guard_stream_unsupported
	if guardErr := streamGuardUnsupported(bodyObj, modelID); guardErr != "" {
		h.fail(w, 400, guardErr)
		return
	}

	// Remove model field unless path contains /chat/completions, /embeddings, /reranking or contract schema declares 'model' property
	// Parity: nvidia-python/src/main.py:4703-4711
	contractRaw, _ := buildRow.Get("contract")
	removeModel := true
	if len(contractRaw) > 0 {
		contractObj, err := jsonedit.Parse(contractRaw)
		if err == nil && contractObj != nil {
			path := contractObj.GetString("path", "")
			reqSchemaRaw, _ := contractObj.Get("request")
			if strings.Contains(path, "/chat/completions") || strings.Contains(path, "/embeddings") || strings.Contains(path, "/reranking") {
				removeModel = false
			} else if len(reqSchemaRaw) > 0 {
				if reqSchemaObj, err := jsonedit.Parse(reqSchemaRaw); err == nil {
					if propsRaw, ok := reqSchemaObj.Get("properties"); ok {
						// Parse properties object to check for 'model' field
						if propsObj, err := jsonedit.Parse(propsRaw); err == nil {
							if _, hasModel := propsObj.Get("model"); hasModel {
								removeModel = false
							}
						}
					}
				}
			}
		}
	}
	if removeModel {
		bodyObj.Delete("model")
	}

	// Use strict JSON boolean for native contract (chat/completions-like)
	isStreaming := bodyObj.GetBool("stream", false)
	preq := &proxy.Request{
		Method:   http.MethodPost,
		Path:     "/v1/native/" + modelID,
		RawQuery: req.URL.RawQuery,
		Header:   req.Header,
		Body:     bodyObj.Bytes(),
		Model:    modelID,
		Stream:   isStreaming,
	}
	res, rep := h.deps.Core.Do(ctx, preq)
	if rep != nil {
		proxy.WriteResultSimple(w, nil, rep)
		return
	}
	proxy.WriteResult(w, res, nil, preq.Stream, nil, pump.Opts{
		Ctx:       ctx,
		Heartbeat: h.deps.Core.Policy.Heartbeat,
		Interval:  5 * time.Second,
		Usage:     pump.UsageNvidia,
	})
}

// CatchAll handles the catch-all proxy for other paths.
// Parity: nvidia-python/src/main.py:3625-3643,4924-5150
func (h *Handler) CatchAll(w *httpx.Writer, req *http.Request) {
	ctx, scope := keypool.WithScope(req.Context())
	req = req.WithContext(ctx)
	defer func() {
		if leaked := scope.ReleaseAll(); leaked > 0 {
		}
	}()

	path := httpx.Param(req, "path")
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	// Normalize path: add /v1 prefix for known stems when not already prefixed
	// Python: _normalize_path adds /v1 for known stems when path doesn't start with /v1, /v2, /api
	if !strings.HasPrefix(path, "/v1/") && !strings.HasPrefix(path, "/v2/") && !strings.HasPrefix(path, "/api/") {
		knownStems := []string{
			"/chat/completions", "/completions", "/embeddings",
			"/models", "/engines", "/images/generations", "/images/edits", "/images/variations",
			"/audio/transcriptions", "/audio/translations", "/audio/speech",
			"/moderations", "/responses", "/files", "/fine_tuning", "/batches",
			"/ranking", "/infer",
		}
		for _, stem := range knownStems {
			if path == stem || strings.HasPrefix(path, stem+"/") {
				path = "/v1" + path
				break
			}
		}
	}

	method := req.Method
	isPost := method == "POST" || method == "PUT" || method == "PATCH"

	// D11: return 404 for unknown endpoints
	// Skip catalog/mcp paths
	if strings.HasPrefix(path, "/catalog/") || strings.HasPrefix(path, "/mcp/") {
		h.fail(w, 404, fmt.Sprintf(`{"error":{"message":"Unknown endpoint: %s","type":"invalid_request_error"}}`, path))
		return
	}

	matched := false
	knownStems := []string{
		"/v1/chat/completions", "/v1/completions", "/v1/embeddings",
		"/v1/models", "/v1/engines", "/v1/images", "/v1/audio",
		"/v1/moderations", "/v1/responses", "/v1/files", "/v1/genai",
		"/v1/fine_tuning", "/v1/batches", "/v1/ranking", "/v1/infer",
		"/v1/native", "/v1/messages", "/v1/messages/count_tokens",
		"/v1/capabilities", "/v1/capabilities/params",
		"/v2/", "/api/", "/v1/complete",
		"/catalog", "/catalog/", "/mcp", "/mcp/",
	}
	for _, stem := range knownStems {
		if path == stem || strings.HasPrefix(path, stem) {
			matched = true
			break
		}
	}
	if path != "/" && !matched {
		h.fail(w, 404, fmt.Sprintf(`{"error":{"message":"Unknown endpoint: %s","type":"invalid_request_error"}}`, path))
		return
	}

	var bodyObj *jsonedit.Obj
	if isPost {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			h.fail(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
			return
		}
		defer req.Body.Close()
		if len(body) > 0 {
			bodyObj, err = jsonedit.Parse(body)
			if err != nil {
				bodyObj = jsonedit.NewObj()
			}
		} else {
			bodyObj = jsonedit.NewObj()
		}
	} else {
		bodyObj = jsonedit.NewObj()
	}

	// Derive model
	requestedModel := bodyObj.GetString("model", "")
	if requestedModel == "" {
		requestedModel = modelFromPath(path)
	}
	if requestedModel == "" {
		requestedModel = "unknown"
	}

	modelRef, err := h.deps.Model.Resolve(requestedModel, nil)
	if err != nil {
		h.fail(w, 400, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))
		return
	}
	modelID := modelRef.ProviderModelID

	if isPost {
		bodyObj.Set("model", modelID)
	}

	// Stream guard for non-chat model types (NVIDIA-033)
	// Parity: nvidia-python/src/main.py:1597-1606 guard_stream_unsupported
	// Only check for POST requests
	if isPost {
		if guardErr := streamGuardUnsupported(bodyObj, modelID); guardErr != "" {
			h.fail(w, 400, guardErr)
			return
		}
	}

	if isModelUnavailable(modelID, h.deps.Env) || modelID == "unknown" {
		msg := "Unknown model — cannot route request"
		if modelID != "unknown" {
			msg = fmt.Sprintf("Model %s is retired or unavailable", modelID)
		}
		h.fail(w, 404, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, msg))
		return
	}

	// Fast-fail gate
	if h.deps.Core.Policy.FastFail != nil && h.deps.Core.ModelState != nil {
		liveKeyCount := h.deps.Pool.TotalKeys()
		if reason, shouldFail := h.deps.Core.Policy.FastFail(modelID, h.deps.Core.ModelState, liveKeyCount, h.deps.Core.Policy.FastFailTTL); shouldFail {
			w.Header().Set("x-wrapper-fastfail", "1")
			h.fail(w, 404, reason)
			return
		}
	}

	// Determine target host
	targetHost := routeUpstream(path, h.deps.Env)
	targetURL := targetHost + path
	if req.URL.RawQuery != "" {
		targetURL += "?" + req.URL.RawQuery
	}

	// Stream detection: truthy check like Python's bool(body.get('stream') or ...)
	// Parity: nvidia-python/src/main.py:4981
	isStreaming := isTruthyStream(bodyObj) || (req.Header.Get("Accept") != "" && strings.Contains(req.Header.Get("Accept"), "text/event-stream"))

	preq := &proxy.Request{
		Method:   method,
		Path:     path,
		RawQuery: req.URL.RawQuery,
		Header:   req.Header,
		Body:     bodyObj.Bytes(),
		Model:    modelID,
		Stream:   isStreaming,
	}
	res, rep := h.deps.Core.Do(ctx, preq)
	if rep != nil {
		proxy.WriteResultSimple(w, nil, rep)
		return
	}
	proxy.WriteResult(w, res, nil, isStreaming, nil, pump.Opts{
		Ctx:       ctx,
		Heartbeat: h.deps.Core.Policy.Heartbeat,
		Interval:  5 * time.Second,
		Usage:     pump.UsageNvidia,
	})
}

func (h *Handler) fail(w *httpx.Writer, status int, body string) {
	// Check if headers already committed (D5) - only for pre-stream errors which is current usage pattern
	if w.Committed() {
		return
	}
	// Use proxy.WriteResultSimple to write error response (R4: WriteHeader only in httpx, pump, proxy/writeresult.go)
	rep := &proxy.Reply{
		Status: status,
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   []byte(body),
	}
	proxy.WriteResultSimple(w, nil, rep)
}

// --- Helper types and functions ---

type deprecatedRedirect struct {
	From string
	To   string
}

// DEPRECATED_MODEL_REDIRECTS maps deprecated model IDs to their current replacements.
// Parity: nvidia-python/src/main.py:1389-1401
var DEPRECATED_MODEL_REDIRECTS = map[string]string{
	"minimaxai/minimax-m2.5":                 "minimaxai/minimax-m2.7",
	"minimaxai/minimax-m2.1":                 "minimaxai/minimax-m2.7",
	"minimax/minimax-m2.5":                   "minimaxai/minimax-m2.7",
	"z-ai/glm5":                              "z-ai/glm-5.2",
	"z-ai/glm-5":                             "z-ai/glm-5.2",
	"z-ai/glm-5.1":                           "z-ai/glm-5.2",
	"zai/glm5":                               "z-ai/glm-5.2",
	"zai/glm-5.1":                            "z-ai/glm-5.2",
	"deepseek-ai/deepseek-v4":                "deepseek-ai/deepseek-v4-pro",
	"nvidia/llama-3.3-nemotron-super-49b":    "nvidia/llama-3.3-nemotron-super-49b-v1.5",
	"nvidia/llama-3.3-nemotron-super-49b-v1": "nvidia/llama-3.3-nemotron-super-49b-v1.5",
}

func getDeprecatedRedirectInfo(bodyObj *jsonedit.Obj, envFunc func(string) string) *deprecatedRedirect {
	// Check DEPRECATED_MODEL_REDIRECT_ERROR env gate
	if envFunc != nil && envFunc("DEPRECATED_MODEL_REDIRECT_ERROR") != "1" {
		return nil
	}
	model := bodyObj.GetString("model", "")
	if model == "" {
		return nil
	}
	to := resolveDeprecatedRedirect(model)
	if to == "" {
		return nil
	}
	return &deprecatedRedirect{From: model, To: to}
}

// resolveDeprecatedRedirect implements Python's resolve_deprecated_redirect logic.
// Parity: nvidia-python/src/main.py:1609-1624
func resolveDeprecatedRedirect(requestedID string) string {
	if requestedID == "" {
		return ""
	}
	lower := strings.ToLower(requestedID)
	// Exact match
	if to, ok := DEPRECATED_MODEL_REDIRECTS[lower]; ok {
		return to
	}
	// BUG-H2 fix: hyphen-separated variant match (not dot-separated)
	for dep, cur := range DEPRECATED_MODEL_REDIRECTS {
		stem := dep
		if idx := strings.Index(dep, "/"); idx >= 0 {
			stem = dep[idx+1:]
		}
		got := requestedID
		if idx := strings.Index(got, "/"); idx >= 0 {
			got = got[idx+1:]
		}
		got = strings.ToLower(got)
		curStem := cur
		if idx := strings.Index(cur, "/"); idx >= 0 {
			curStem = cur[idx+1:]
		}
		if stem != "" && got != "" && got != curStem {
			if got == stem || strings.HasPrefix(got, stem+"-") {
				return cur
			}
		}
	}
	return ""
}

func validateMaxTokens(bodyObj *jsonedit.Obj) error {
	for _, key := range []string{"max_tokens", "max_completion_tokens"} {
		// Python accepts bool in chat/completions (bool is subclass of int)
		if val, ok := bodyObj.Get(key); ok && val != nil {
			// Check if it's a bool first (JSON true/false)
			if _, ok := bodyObj.Bool(key); ok {
				// Python treats bool as int (True=1, False=0) - accept it
				// but we still need to check the value
				if b, _ := bodyObj.Bool(key); !b {
					return fmt.Errorf("%s must be a positive integer", key)
				}
				// true is treated as 1, which is valid
				continue
			}
			// Use Int for integer validation
			if i, ok := bodyObj.Int(key); ok {
				if i <= 0 {
					return fmt.Errorf("%s must be a positive integer", key)
				}
				if i > 1000000 {
					return fmt.Errorf("%s exceeds maximum allowed value of 1000000", key)
				}
				continue
			}
			// Check if it's a float (not an integer)
			f := bodyObj.Float(key)
			if f > 0 {
				if f <= 0 || f != float64(int64(f)) {
					return fmt.Errorf("%s must be a positive integer", key)
				}
				if f > 1000000 {
					return fmt.Errorf("%s exceeds maximum allowed value of 1000000", key)
				}
				continue
			}
			return fmt.Errorf("%s must be a positive integer", key)
		}
	}
	return nil
}

// allowedRolesForAnthropicUpstream are the allowed roles when COMPATIBILITY_LAYER=2.
// Parity: nvidia-python/src/main.py:3374-3378
var allowedRolesForAnthropicUpstream = map[string]struct{}{
	"system": {}, "user": {}, "assistant": {}, "tool": {}, "developer": {}, "function": {},
}

func validateToolRoles(bodyObj *jsonedit.Obj, compatLayer int) error {
	if _, ok := bodyObj.Get("messages"); !ok {
		return nil
	}
	arr, ok := bodyObj.Arr("messages")
	if !ok {
		return nil
	}
	for _, mRaw := range arr {
		// Parse each message as an object
		if len(mRaw) == 0 || mRaw[0] != '{' {
			continue
		}
		msgObj, err := jsonedit.Parse(mRaw)
		if err != nil {
			continue
		}
		role, _ := msgObj.Str("role")
		if role == "tool" {
			// Check for tool_call_id field existence
			if _, hasToolCallID := msgObj.Get("tool_call_id"); !hasToolCallID {
				return fmt.Errorf("tool role requires tool_call_id")
			}
		}
		// Anthropic upstream role validation (COMPATIBILITY_LAYER=2)
		// Parity: nvidia-python/src/main.py:3374-3378
		if compatLayer == 2 && role != "" {
			if _, allowed := allowedRolesForAnthropicUpstream[role]; !allowed {
				return fmt.Errorf("Invalid role: %q (must be one of: system, user, assistant, tool, developer, function)", role)
			}
		}
	}
	return nil
}

// retiredModels holds models explicitly marked as retired/EOL.
// Populated by verification sweeps (ops package).
var retiredModels = make(map[string]struct{})
var retiredModelsMu sync.Mutex

// unavailableModels holds models with state="unknown" from verification.
// Populated by verification sweeps.
var unavailableModels = make(map[string]struct{})
var unavailableModelsMu sync.Mutex

// CURATED_GENAI is a list of curated GenAI models (image/audio/video) not in /v1/models.
// Parity: nvidia-python/src/capabilities.py:41-64
var CURATED_GENAI = []string{
	"nvidia/ai-synthetic-video-detector",
	"black-forest-labs/flux.1-dev",
	"black-forest-labs/flux.1-schnell",
	"black-forest-labs/flux.1-kontext-dev",
	"black-forest-labs/flux.1-canny-dev",
	"black-forest-labs/flux.1-depth-dev",
	"black-forest-labs/flux-3-image-klein",
	"black-forest-labs/flux.2-klein",
	"stabilityai/stable-diffusion-3.5-large",
	"qwen/qwen-image",
	"qwen/qwen-image-edit",
	"playgroundai/playground-v2.5-1024px-aesthetic",
	"consistory/consistory",
	"kandinsky-community/kandinsky-3",
	"nvidia/fugatto",
}

// BUILD_MODEL_IDS is populated from the Build catalog at runtime.
// Parity: common/nvidia_build_catalog.py BUILD_MODEL_IDS
var BUILD_MODEL_IDS = []string{}

// ResetGlobalStateForTests resets package-level global state for test isolation.
// This should be called in TestMain and/or t.Cleanup to ensure tests don't interfere with each other.
func ResetGlobalStateForTests() {
	retiredModelsMu.Lock()
	retiredModels = make(map[string]struct{})
	retiredModelsMu.Unlock()

	unavailableModelsMu.Lock()
	unavailableModels = make(map[string]struct{})
	unavailableModelsMu.Unlock()

	BUILD_MODEL_IDS = []string{}
}

// isStrictBlockUnavailableModels enables blocking models with state="unknown".
// Read from env per request via envFunc (R6: no os.Getenv in svc/**).
// Parity: nvidia-python/src/main.py STRICT_BLOCK_UNAVAILABLE_MODELS
func isStrictBlockUnavailableModels(envFunc func(string) string) bool {
	if envFunc == nil {
		return false
	}
	val := strings.ToLower(envFunc("STRICT_BLOCK_UNAVAILABLE_MODELS"))
	return val == "1" || val == "true" || val == "yes" || val == "on"
}

// MarkModelRetired marks a model as retired (called by verification sweep).
func MarkModelRetired(modelID string) {
	retiredModelsMu.Lock()
	defer retiredModelsMu.Unlock()
	retiredModels[modelID] = struct{}{}
}

// MarkModelUnavailable marks a model as unavailable (state=unknown, called by verification sweep).
func MarkModelUnavailable(modelID string) {
	unavailableModelsMu.Lock()
	defer unavailableModelsMu.Unlock()
	unavailableModels[modelID] = struct{}{}
}

// UnmarkModelRetired removes a model from retired set.
func UnmarkModelRetired(modelID string) {
	retiredModelsMu.Lock()
	defer retiredModelsMu.Unlock()
	delete(retiredModels, modelID)
}

// UnmarkModelUnavailable removes a model from unavailable set.
func UnmarkModelUnavailable(modelID string) {
	unavailableModelsMu.Lock()
	defer unavailableModelsMu.Unlock()
	delete(unavailableModels, modelID)
}

func isModelUnavailable(modelID string, envFunc func(string) string) bool {
	// Check retired models set
	retiredModelsMu.Lock()
	_, retired := retiredModels[modelID]
	retiredModelsMu.Unlock()
	if retired {
		return true
	}
	// Check strict mode for unavailable models with state="unknown"
	if isStrictBlockUnavailableModels(envFunc) {
		unavailableModelsMu.Lock()
		_, unavailable := unavailableModels[modelID]
		unavailableModelsMu.Unlock()
		if unavailable {
			return true
		}
	}
	return false
}

func classifyModelType(modelID string) string {
	lower := strings.ToLower(modelID)
	if strings.Contains(lower, "ai-synthetic-video-detector") {
		return "video_analysis"
	}
	visionKeywords := []string{"vila", "neva", "-vision", "vision-", "paligemma", "kosmos", "llava", "florence", "phi-3-vision", "phi-3.5-vision", "phi-4-multimodal", "fuyu", "deplot", "pix2struct", "git-base", "git-large", "mm-reasoner", "qwen2-vl", "qwen-vl", "internvl", "cogvlm", "internlm-xcomposer", "gemma-3", "llama-3.2-vision", "pixtral", "molmo", "aria", "nemotron-3-vision", "nemotron-vision"}
	for _, kw := range visionKeywords {
		if strings.Contains(lower, kw) {
			return "vision_chat"
		}
	}
	codeKeywords := []string{"code", "codestral", "starcoder", "codegemma", "deepseek-coder", "qwen-coder"}
	for _, kw := range codeKeywords {
		if strings.Contains(lower, kw) {
			return "chat"
		}
	}
	embedKeywords := []string{"embed", "embedqa", "nv-embed", "nvclip", "bge-", "e5-", "gte-"}
	for _, kw := range embedKeywords {
		if strings.Contains(lower, kw) {
			return "embedding"
		}
	}
	imageKeywords := []string{"flux", "sdxl", "stable-diffusion", "sd3", "sd3.5", "stable-diffusion-3", "qwen-image", "consistory", "kandinsky", "shuttle", "playground", "kolors", "sana", "lumina"}
	for _, kw := range imageKeywords {
		if strings.Contains(lower, kw) {
			return "image"
		}
	}
	rerankKeywords := []string{"rerank", "reranking", "nv-rerank", "bge-rerank"}
	for _, kw := range rerankKeywords {
		if strings.Contains(lower, kw) {
			return "rerank"
		}
	}
	asrKeywords := []string{"parakeet", "canary", "whisper", "asr", "conformer", "citrinet", "nemo-asr"}
	for _, kw := range asrKeywords {
		if strings.Contains(lower, kw) {
			return "asr"
		}
	}
	ttsKeywords := []string{"magpie-tts", "fastpitch", "radtts", "tts", "text-to-speech", "xtts", "bark", "valle", "nemo-tts"}
	for _, kw := range ttsKeywords {
		if strings.Contains(lower, kw) {
			return "tts"
		}
	}
	audioKeywords := []string{"fugatto", "audiogen", "musicgen", "audio2", "audioldm", "musiclm", "audiocraft", "encodec"}
	for _, kw := range audioKeywords {
		if strings.Contains(lower, kw) {
			return "audio"
		}
	}
	videoKeywords := []string{"cosmos", "stable-video", "svd", "video", "ltx", "wan2", "mochi", "videocrafter", "modelscope", "videopoet", "phenaki", "make-a-video"}
	for _, kw := range videoKeywords {
		if strings.Contains(lower, kw) {
			return "video"
		}
	}
	ocrKeywords := []string{"ocr", "ocdrnet", "ocrnet", "paddleocr", "trocr"}
	for _, kw := range ocrKeywords {
		if strings.Contains(lower, kw) {
			return "ocr"
		}
	}
	parseKeywords := []string{"-parse", "retriever-parse", "layoutlm", "donut", "nougat"}
	for _, kw := range parseKeywords {
		if strings.Contains(lower, kw) {
			return "parse"
		}
	}
	if strings.Contains(lower, "cosmos-reason") || strings.Contains(lower, "cosmos-reason2") {
		return "chat"
	}
	return "chat"
}

func supportsStreaming(modelID string) bool {
	t := classifyModelType(modelID)
	return t == "chat" || t == "vision_chat" || t == "parse"
}

// streamGuardUnsupported checks if streaming is unsupported for the model type.
// Parity: nvidia-python/src/main.py:1597-1606 guard_stream_unsupported uses `body.get('stream') is not True`
// (strict JSON boolean true only)
func streamGuardUnsupported(bodyObj *jsonedit.Obj, modelID string) string {
	// Strict JSON boolean check (Python: body.get('stream') is not True)
	if !bodyObj.GetBool("stream", false) {
		return ""
	}
	if supportsStreaming(modelID) {
		return ""
	}
	return fmt.Sprintf(`{"error":{"message":"Model \"%s\" (type=%s) does not support streaming via /v1/chat/completions. Streaming is only available for chat/vision_chat/parse models. Send stream=false or use a chat model.","type":"invalid_request_error"}}`, modelID, classifyModelType(modelID))
}

// parseModelMaxTokensCaps parses MODEL_MAX_TOKENS_CAPS='pattern:cap,other:cap'.
// Returns map with patterns sorted by length (longest first) for matching.
// Parity: nvidia-python/src/main.py:1820-1843
func parseModelMaxTokensCaps(envFunc func(string) string) map[string]int {
	caps := make(map[string]int)
	var raw string
	if envFunc != nil {
		raw = envFunc("MODEL_MAX_TOKENS_CAPS")
	}
	if raw == "" {
		return caps
	}
	type patternCap struct {
		pattern string
		cap     int
	}
	var pairs []patternCap
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		idx := strings.LastIndex(item, ":")
		if idx <= 0 || idx == len(item)-1 {
			continue
		}
		pat := strings.TrimSpace(strings.ToLower(item[:idx]))
		valStr := strings.TrimSpace(item[idx+1:])
		cap, err := strconv.Atoi(valStr)
		if err != nil || cap <= 0 {
			continue
		}
		if pat != "" {
			pairs = append(pairs, patternCap{pattern: pat, cap: cap})
		}
	}
	// Sort by pattern length descending (longest match first)
	sort.Slice(pairs, func(i, j int) bool {
		return len(pairs[i].pattern) > len(pairs[j].pattern)
	})
	for _, pc := range pairs {
		caps[pc.pattern] = pc.cap
	}
	return caps
}

func getModelMaxTokensCaps(envFunc func(string) string) map[string]int {
	// Parse on each call to pick up env changes (hot reload)
	// Parity: nvidia-python/src/main.py:1820-1843 parses env on each call
	return parseModelMaxTokensCaps(envFunc)
}

func clampMaxTokensForModel(bodyObj *jsonedit.Obj, modelID string, envFunc func(string) string) {
	caps := getModelMaxTokensCaps(envFunc)
	if len(caps) == 0 {
		return
	}
	modelLower := strings.ToLower(modelID)
	for pattern, cap := range caps {
		if strings.Contains(modelLower, pattern) {
			for _, key := range []string{"max_tokens", "max_completion_tokens"} {
				if val, ok := bodyObj.Int(key); ok {
					if val > int64(cap) {
						// Log warning per Python behavior (no os.Stderr in svc/** per R6)
						// fmt.Fprintf(os.Stderr, "[model-cap] clamping %s for %s: %d -> %d\n", key, modelID, val, cap)
						bodyObj.Set(key, cap)
					}
				}
			}
			break // longest match first, so first match wins
		}
	}
}

func maybeInjectStreamOptions(bodyObj *jsonedit.Obj, envFunc func(string) string) {
	val := envFunc("NVIDIA_STREAM_USAGE_TELEMETRY")
	if val == "" || !isTruthy(val) {
		return
	}
	// Use truthy check for stream (Python: body.get('stream') is truthy)
	// Parity: nvidia-python/src/main.py:4297-4298
	if !isTruthyStream(bodyObj) {
		return
	}
	streamOptsRaw, ok := bodyObj.Get("stream_options")
	if !ok {
		bodyObj.Set("stream_options", map[string]interface{}{"include_usage": true})
	} else if len(streamOptsRaw) > 0 && streamOptsRaw[0] == '{' {
		if optsObj, err := jsonedit.Parse(streamOptsRaw); err == nil {
			if _, hasInclude := optsObj.Get("include_usage"); !hasInclude {
				optsObj.Set("include_usage", true)
			}
		}
	}
}

func isTruthy(s string) bool {
	s = strings.TrimSpace(strings.ToLower(s))
	return s == "1" || s == "true" || s == "yes" || s == "on" || s == "y"
}

// isTruthyStream checks if stream value is truthy (matches Python's bool() semantics).
// Accepts JSON boolean true, string "true"/"1"/"yes"/"on", number 1, etc.
func isTruthyStream(bodyObj *jsonedit.Obj) bool {
	// Check JSON boolean first
	if bodyObj.GetBool("stream", false) {
		return true
	}
	// Check string value
	if streamVal, ok := bodyObj.Str("stream"); ok {
		return isTruthy(streamVal)
	}
	// Check numeric value (1 = true)
	if streamInt, ok := bodyObj.Int("stream"); ok {
		return streamInt != 0
	}
	return false
}

func normalizeRankingBody(bodyObj *jsonedit.Obj, modelID string) *jsonedit.Obj {
	bodyObj.Set("model", modelID)
	// query string -> {text: query}
	if queryStr, ok := bodyObj.Str("query"); ok {
		bodyObj.Set("query", map[string]interface{}{"text": queryStr})
	}
	// passages items non-dict -> {text: str(item)}
	// Parity: nvidia-python/src/main.py:1880-1890 normalize_nvidia_ranking_body uses str(p) for any type
	if passagesRaw, ok := bodyObj.Get("passages"); ok {
		// Parse as array
		if len(passagesRaw) > 0 && passagesRaw[0] == '[' {
			// Use Arr to get raw elements
			if passages, ok := bodyObj.Arr("passages"); ok {
				newPassages := make([]interface{}, len(passages))
				for i, pRaw := range passages {
					// Check if element is an object
					if len(pRaw) > 0 && pRaw[0] == '{' {
						// Parse as object
						if pObj, err := jsonedit.Parse(pRaw); err == nil {
							newPassages[i] = pObj
						} else {
							// Fallback: treat as text
							newPassages[i] = map[string]interface{}{"text": string(pRaw)}
						}
					} else {
						// String or other primitive -> wrap as {text: str_representation}
						// Use jsonedit to convert any JSON value to string representation
						// similar to Python's str(p)
						text := jsonValueToString(pRaw)
						newPassages[i] = map[string]interface{}{"text": text}
					}
				}
				bodyObj.Set("passages", newPassages)
			}
		}
	}
	return bodyObj
}

// jsonValueToString converts a JSON raw message to its string representation.
// Parity: Python's str(p) for any JSON value.
// Python's str() on JSON values: strings are unescaped, numbers->"42", bool->"True"/"False", null->"None", arrays/objects->Python repr.
func jsonValueToString(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	// Check if it's a JSON string (starts and ends with quotes)
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		// Properly unescape JSON string (like Python's json.loads then str)
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return s
		}
		// Fallback: basic unescape
		inner := raw[1 : len(raw)-1]
		return strings.ReplaceAll(strings.ReplaceAll(string(inner), "\\\"", "\""), "\\\\", "\\")
	}
	// For numbers, booleans, null, arrays, objects - parse and format like Python's str()
	var v interface{}
	if err := json.Unmarshal(raw, &v); err == nil {
		// Format to match Python's str() behavior
		switch val := v.(type) {
		case string:
			return val
		case float64:
			// Python's str() on numbers: 42.0 -> "42.0", 42 -> "42"
			if val == float64(int64(val)) {
				return fmt.Sprintf("%.0f", val)
			}
			return fmt.Sprintf("%v", val)
		case bool:
			if val {
				return "True"
			}
			return "False"
		case nil:
			return "None"
		default:
			// arrays, objects - use JSON marshaling which is close to Python repr
			b, _ := json.Marshal(val)
			return string(b)
		}
	}
	// Fallback: return raw JSON
	return string(raw)
}

func isImageModelKnown(modelID string, pool *keypool.NvidiaPool) bool {
	if modelID == "" {
		return false
	}
	// Check CURATED_GENAI (curated GenAI models not in /v1/models)
	// Parity: nvidia-python/src/capabilities.py:41-64 CURATED_GENAI
	for _, m := range CURATED_GENAI {
		if m == modelID {
			return true
		}
	}
	// Check BUILD_MODEL_IDS (models from Build catalog)
	// Parity: common/nvidia_build_catalog.py BUILD_MODEL_IDS
	for _, m := range BUILD_MODEL_IDS {
		if m == modelID {
			return true
		}
	}
	// Check Build catalog
	if buildcatalog.GetBuildContract(modelID) != nil {
		return true
	}
	// Check pool's cached models (models_cached)
	// Parity: nvidia-python/src/main.py:3594-3596 checks pool.models_cached
	if pool != nil {
		for _, m := range pool.ModelsCached() {
			if m == modelID {
				return true
			}
		}
	}
	// Fallback to keyword classification for backward compatibility
	if classifyModelType(modelID) == "image" {
		return true
	}
	return false
}

func isStabilityModel(modelID string) bool {
	lower := strings.ToLower(modelID)
	keywords := []string{"stable-diffusion", "sdxl", "playground", "kandinsky"}
	for _, kw := range keywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func getBuildContract(modelID string) *jsonedit.Obj {
	bc := buildcatalog.GetBuildContract(modelID)
	if bc == nil {
		return nil
	}
	// Build jsonedit.Obj from BuildContract struct for compatibility with existing code
	obj := jsonedit.NewObj()
	_ = obj.Set("id", bc.ID)
	_ = obj.Set("build_url", bc.BuildURL)
	_ = obj.Set("title", bc.Title)
	_ = obj.Set("badges", bc.Badges)
	_ = obj.Set("downloadable", bc.Downloadable)
	_ = obj.Set("free_endpoint", bc.FreeEndpoint)
	_ = obj.Set("partner_endpoint", bc.PartnerEndpoint)
	_ = obj.Set("download_available", bc.DownloadAvail)
	_ = obj.Set("deprecated", bc.Deprecated)
	_ = obj.Set("hosted_function", bc.HostedFunction)
	_ = obj.Set("api_reference", bc.APIReference)
	_ = obj.Set("docs", bc.Docs)
	if bc.Contract != nil {
		obj.SetRaw("contract", bc.Contract.Bytes())
	}
	_ = obj.Set("website_listed", bc.WebsiteListed)
	_ = obj.Set("website_source", bc.WebsiteSource)
	_ = obj.Set("access_badges", bc.AccessBadges)
	return obj
}

func getNativeContractTarget(modelID string, buildRow *jsonedit.Obj, envFunc func(string) string) (string, string) {
	bc := buildcatalog.GetBuildContract(modelID)
	if bc == nil {
		return "", "MODEL_NOT_IN_BUILD_CATALOG"
	}

	kind := bc.ContractKind()
	deploymentBase := ""
	if envFunc != nil {
		deploymentBase = strings.TrimSpace(envFunc("NVIDIA_NIM_BASE_URL"))
		if deploymentBase == "" {
			deploymentBase = strings.TrimSpace(envFunc("NVIDIA_DEPLOYED_NIM_URL"))
		}
	}

	hostClass := bc.ContractHostClass()
	verification := bc.ContractVerification()
	hostedFunction := bc.HostedFunction
	deploymentPath := bc.ContractDeploymentPath()
	contractPath := bc.ContractPath()

	// Riva/Maxine rows on Build use the native protocol (usually gRPC).
	// A deployed HTTP NIM may opt in through an explicit deployment_path;
	// otherwise keep the protocol distinction and do not send fake JSON.
	if (kind == "grpc" || kind == "riva") && !(deploymentBase != "" && deploymentPath != "") {
		return "", "NATIVE_PROTOCOL_REQUIRED"
	}

	deploymentOnly := hostClass == "local" || verification == "deployment_required" || !hostedFunction
	if deploymentOnly || (deploymentBase != "" && deploymentPath != "") {
		if deploymentBase == "" {
			return "", "DEPLOYMENT_REQUIRED"
		}
		host := strings.TrimRight(deploymentBase, "/")
		path := deploymentPath
		if path == "" {
			path = contractPath
		}
		if path == "" {
			path = "/v1/infer"
		}
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		if strings.HasSuffix(host, "/v1") && strings.HasPrefix(path, "/v1/") {
			path = path[3:]
		}
		return host + path, ""
	}

	// Check contract probe URL for hosted functions
	target := bc.ContractProbeURL()
	if target == "" {
		return "", "CONTRACT_UNVERIFIED"
	}
	return target, ""
}

func buildRankingTargetURL(modelID string) string {
	parts := strings.Split(modelID, "/")
	if len(parts) != 2 {
		return ""
	}
	publisher := parts[0]
	name := parts[1]
	// URL-encode publisher and name segments
	// Parity: nvidia-python/src/main.py:1871-1877 uses _url_quote(publisher, safe='') and _url_quote(name, safe='')
	return "https://ai.api.nvidia.com/v1/retrieval/" + url.PathEscape(publisher) + "/" + url.PathEscape(name) + "/reranking"
}

func modelFromPath(path string) string {
	if strings.HasPrefix(path, "/v1/models/") {
		return strings.TrimPrefix(path, "/v1/models/")
	}
	if strings.HasPrefix(path, "/v1/engines/") {
		return strings.TrimPrefix(path, "/v1/engines/")
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) > 0 {
		return parts[len(parts)-1]
	}
	return ""
}

func routeUpstream(path string, envFunc func(string) string) string {
	// Base URLs from environment (with defaults)
	// Parity: nvidia-python/src/main.py:1865-1868 uses BASE_GENAI and BASE_LLM constants
	baseGenAI := "https://ai.api.nvidia.com"
	baseLLM := "https://integrate.api.nvidia.com"
	if envFunc != nil {
		if v := envFunc("NVIDIA_BASE_GENAI"); v != "" {
			baseGenAI = v
		}
		if v := envFunc("NVIDIA_BASE_LLM"); v != "" {
			baseLLM = v
		}
	}
	genaiPrefixes := []string{"/v1/images", "/v1/audio", "/v1/video", "/v1/ranking", "/v1/infer", "/v1/genai"}
	for _, prefix := range genaiPrefixes {
		if strings.HasPrefix(path, prefix) {
			return baseGenAI
		}
	}
	return baseLLM
}

func parseInt(s string) (int, error) {
	var v int
	_, err := fmt.Sscanf(s, "%d", &v)
	return v, err
}
