// Parity: nvidia-python/src/responses_compat.py; nvidia-python/src/main.py:3798-3859 | NVIDIA-034, NVIDIA-035, NVIDIA-045, TRANSLATIONS-032, TRANSLATIONS-033, TRANSLATIONS-034, TRANSLATIONS-035, TRANSLATIONS-037, TRANSLATIONS-038, STREAMING-026, STREAMING-027, STREAMING-035, RESPONSES-008, RESPONSES-009, RESPONSES-010, RESPONSES-011, RESPONSES-013, RESPONSES-014, RESPONSES-015, RESPONSES-016, RESPONSES-017, RESPONSES-018, RESPONSES-019, RESPONSES-020, RESPONSES-021, RESPONSES-022, RESPONSES-023, RESPONSES-024, RESPONSES-025, RESPONSES-042, RESPONSES-043, RESPONSES-049, CONTRACT-055
package responses

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/pump"
	"github.com/smahud/wrappers-go/internal/translate/messages"
	"github.com/smahud/wrappers-go/internal/translate/responses"
)

// Mount registers the NVIDIA /v1/responses route.
func Mount(r *httpx.Router, d *proxy.Deps) {
	// Read response store config from environment
	maxBytes := 32 * 1024 * 1024
	maxEntries := 200
	ttlSec := 3600.0
	if d.Env != nil {
		if v := d.Env("RESPONSES_STORE_MAX_BYTES"); v != "" {
			fmt.Sscanf(v, "%d", &maxBytes)
		}
		if v := d.Env("RESPONSES_STORE_MAX_ENTRIES"); v != "" {
			fmt.Sscanf(v, "%d", &maxEntries)
		}
		if v := d.Env("RESPONSES_STORE_TTL_SEC"); v != "" {
			fmt.Sscanf(v, "%f", &ttlSec)
		}
	}
	store := newResponseStore(maxBytes, maxEntries, ttlSec)
	h := &Handler{deps: d, store: store}
	r.Post("/v1/responses", h.Responses)
}

// Handler handles the NVIDIA /v1/responses endpoint.
type Handler struct {
	deps  *proxy.Deps
	store *responseStore
}

// responseStore is a tenant-isolated in-memory store for previous_response_id history.
// Matches Python's _RESPONSE_STORE with tenant isolation (BUG-SEC-RESPONSE-STORE fix).
type responseStore struct {
	mu         sync.Mutex
	entries    map[string][]json.RawMessage
	sizes      map[string]int
	timestamps map[string]time.Time
	maxBytes   int
	maxEntries int
	ttlSec     float64
}

func newResponseStore(maxBytes, maxEntries int, ttlSec float64) *responseStore {
	return &responseStore{
		entries:    make(map[string][]json.RawMessage),
		sizes:      make(map[string]int),
		timestamps: make(map[string]time.Time),
		maxBytes:   maxBytes,
		maxEntries: maxEntries,
		ttlSec:     ttlSec,
	}
}

func (s *responseStore) storeKey(principal, respID string) string {
	return principal + "\x00" + respID
}

func (s *responseStore) prune() {
	now := time.Now()
	if s.ttlSec > 0 {
		for key, ts := range s.timestamps {
			if now.Sub(ts).Seconds() > s.ttlSec {
				delete(s.entries, key)
				delete(s.sizes, key)
				delete(s.timestamps, key)
			}
		}
	}
	total := 0
	for _, sz := range s.sizes {
		total += sz
	}
	for len(s.entries) > s.maxEntries || total > s.maxBytes {
		var oldest string
		var oldestTime time.Time
		for k, ts := range s.timestamps {
			if oldest == "" || ts.Before(oldestTime) {
				oldest = k
				oldestTime = ts
			}
		}
		if oldest == "" {
			break
		}
		total -= s.sizes[oldest]
		delete(s.entries, oldest)
		delete(s.sizes, oldest)
		delete(s.timestamps, oldest)
	}
}

func (s *responseStore) put(principal, respID string, messages []json.RawMessage) {
	if respID == "" {
		return
	}
	data, err := json.Marshal(messages)
	if err != nil {
		return
	}
	size := len(data)
	if size > s.maxBytes {
		return
	}
	var snapshot []json.RawMessage
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return
	}
	key := s.storeKey(principal, respID)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, key)
	delete(s.sizes, key)
	delete(s.timestamps, key)
	s.entries[key] = snapshot
	s.sizes[key] = size
	s.timestamps[key] = time.Now()
	s.prune()
}

func (s *responseStore) get(principal, respID string) []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	key := s.storeKey(principal, respID)
	msgs := s.entries[key]
	if msgs == nil {
		return nil
	}
	// Deep copy
	data, _ := json.Marshal(msgs)
	var copy []json.RawMessage
	json.Unmarshal(data, &copy)
	return copy
}

// has checks if a response ID exists for the principal (without returning the history).
func (s *responseStore) has(principal, respID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	key := s.storeKey(principal, respID)
	_, ok := s.entries[key]
	return ok
}

// extractPrincipal extracts a stable tenant identifier from the request.
// Matches Python's _extract_principal: SHA-256 of auth token or client IP, first 24 chars.
func extractPrincipal(req *http.Request) string {
	token := ""
	auth := req.Header.Get("Authorization")
	if auth != "" {
		if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
			token = strings.TrimSpace(auth[7:])
		} else {
			token = strings.TrimSpace(auth)
		}
	}
	if token == "" {
		token = strings.TrimSpace(req.Header.Get("x-api-key"))
	}
	if token == "" && req.RemoteAddr != "" {
		if idx := strings.LastIndex(req.RemoteAddr, ":"); idx > 0 {
			token = req.RemoteAddr[:idx]
		} else {
			token = req.RemoteAddr
		}
	}
	if token == "" {
		return "anonymous"
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])[:24]
}

// randRespID generates a response ID matching Python's _rand format: prefix_10rand_4hex
func randRespID(prefix string) string {
	chars := "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 10)
	rand.Read(b)
	for i := range b {
		b[i] = chars[int(b[i])%len(chars)]
	}
	timePart := fmt.Sprintf("%04x", time.Now().UnixMilli()&0xffff)
	return prefix + "_" + string(b) + timePart
}

func (h *Handler) Responses(w *httpx.Writer, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil || len(body) == 0 {
		h.writeError(w, 400, `{"error":{"message":"empty request body","type":"invalid_request_error"}}`)
		return
	}

	obj, err := jsonedit.Parse(body)
	if err != nil {
		h.writeError(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}

	modelID := ""
	if m, ok := obj.Str("model"); ok {
		modelID = m
	}
	if modelID == "" {
		h.writeError(w, 400, `{"error":{"message":"Missing \"model\" in /v1/responses request","type":"invalid_request_error"}}`)
		return
	}

	// Validate max_output_tokens and max_tokens (NVIDIA-034, NVIDIA-035, RESPONSES-008)
	// Python validates both max_output_tokens and max_tokens (positive int, <=1M)
	if maxOutRaw, ok := obj.Get("max_output_tokens"); ok && maxOutRaw != nil {
		var v int64
		if err := json.Unmarshal(maxOutRaw, &v); err != nil || v <= 0 {
			h.writeError(w, 400, `{"error":{"message":"max_output_tokens must be a positive integer","type":"invalid_request_error"}}`)
			return
		}
		if v > 1_000_000 {
			h.writeError(w, 400, `{"error":{"message":"max_output_tokens exceeds maximum allowed value of 1000000","type":"invalid_request_error"}}`)
			return
		}
	}
	if maxTokRaw, ok := obj.Get("max_tokens"); ok && maxTokRaw != nil {
		var v int64
		if err := json.Unmarshal(maxTokRaw, &v); err != nil || v <= 0 {
			h.writeError(w, 400, `{"error":{"message":"max_tokens must be a positive integer","type":"invalid_request_error"}}`)
			return
		}
		if v > 1_000_000 {
			h.writeError(w, 400, `{"error":{"message":"max_tokens exceeds maximum allowed value of 1000000","type":"invalid_request_error"}}`)
			return
		}
	}

	principal := extractPrincipal(req)
	prevID := ""
	if p, ok := obj.Str("previous_response_id"); ok {
		prevID = p
	}

	responsesMode := "auto"
	if h.deps.Env != nil {
		responsesMode = strings.ToLower(h.deps.Env("RESPONSES_UPSTREAM_MODE"))
		switch responsesMode {
		case "native", "chat", "auto":
		default:
			responsesMode = "auto"
		}
	}

	compatLayer := 0
	if h.deps.Env != nil {
		if v := h.deps.Env("COMPATIBILITY_LAYER"); v != "" {
			fmt.Sscanf(v, "%d", &compatLayer)
		}
	}

	if compatLayer == 2 {
		// Python's _compat2_responses: Responses -> Chat -> Anthropic -> Responses
		// Build chat body with history replay
		replayedObj := h.ReplayInput(obj, principal, prevID)
		chatBody := h.buildFullChatBody(replayedObj, modelID, false)

		// Convert chat body to Anthropic Messages format
		chatBodyBytes, _ := json.Marshal(chatBody)
		chatObj, err := jsonedit.Parse(chatBodyBytes)
		if err != nil {
			h.writeError(w, 500, `{"error":{"message":"failed to build chat body","type":"server_error"}}`)
			return
		}
		anthroReq := messages.OpenAIChatToAnthropicRequest(chatObj)
		// Set stream from original request
		if s, ok := obj.Bool("stream"); ok {
			anthroReq.Set("stream", s)
		}

		// Send to Anthropic upstream (/v1/messages)
		preq := &proxy.Request{
			Method:   http.MethodPost,
			Path:     "/v1/messages",
			RawQuery: req.URL.RawQuery,
			Header:   req.Header,
			Body:     anthroReq.Bytes(),
			Model:    modelID,
		}
		if s, ok := anthroReq.Bool("stream"); ok {
			preq.Stream = s
		}
		res, rep := h.deps.Core.Do(req.Context(), preq)
		if rep != nil {
			proxy.WriteResultSimple(w, nil, rep)
			return
		}
		if res == nil {
			h.writeError(w, 500, `{"error":{"message":"no response from upstream","type":"server_error"}}`)
			return
		}

		if preq.Stream {
			// For streaming, we need to translate Anthropic stream to Responses format
			// This is complex - for now delegate to the streaming handler with isCompatLayer2=true
			h.handleStreamingResponse(w, res, obj, modelID, principal, prevID, true)
		} else {
			// Non-streaming: translate Anthropic response to Responses format
			h.handleCompatLayer2NonStreaming(w, res, obj, modelID, principal, prevID, chatBody)
		}
		return
	}

	stream := false
	if s, ok := obj.Bool("stream"); ok {
		stream = s
	}

	useNative := responsesMode == "auto" || responsesMode == "native"

	var nativeRes *proxy.Result
	var nativeRep *proxy.Reply

	if useNative {
		preq := &proxy.Request{
			Method:   http.MethodPost,
			Path:     "/v1/responses",
			RawQuery: req.URL.RawQuery,
			Header:   req.Header,
			Body:     body,
			Model:    modelID,
			Stream:   stream,
			ReturnEarly: func(status int, body []byte) bool {
				return status == 404 || status == 405 || status == 501
			},
		}

		nativeRes, nativeRep = h.deps.Core.Do(req.Context(), preq)

		if nativeRep != nil {
			if responsesMode == "auto" && h.shouldFallback(nativeRep.Status, nativeRep.Body) {
				if prevID != "" {
					if !h.store.has(principal, prevID) {
						// RESPONSES-010: Exact message from Python
						h.writeError(w, 400, `{"error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"Native response history is unavailable to the Chat adapter. Send the complete conversation input without previous_response_id."}}`)
						return
					}
				}
				h.responsesViaChat(w, req, obj, modelID, principal, stream, prevID)
				return
			}
			proxy.WriteResultSimple(w, nil, nativeRep)
			return
		}
	}

	if nativeRes == nil && !useNative {
		h.writeError(w, 500, `{"error":{"message":"no response from upstream","type":"server_error"}}`)
		return
	}

	if nativeRes == nil {
		h.writeError(w, 500, `{"error":{"message":"no response from upstream","type":"server_error"}}`)
		return
	}

	if stream {
		h.handleStreamingResponse(w, nativeRes, obj, modelID, principal, prevID, false)
		return
	}

	resBytes, err := readAll(nativeRes.Body)
	if err != nil {
		h.writeError(w, 500, `{"error":{"message":"failed to read response","type":"server_error"}}`)
		return
	}
	nativeRes.Body.Close()

	chatBody := h.buildChatBody(obj, modelID)
	assistantMsg := h.assistantMessageFromResponses(resBytes)
	h.store.put(principal, getRespID(resBytes), append(chatBody, assistantMsg))

	h.writeRaw(w, nativeRes.Status, nativeRes.Header, resBytes)
}

// shouldFallback implements Python's responses_chat_fallback_allowed logic.
// Checks account_scoped and wrong_route classification (RESPONSES-011).
func (h *Handler) shouldFallback(status int, body []byte) bool {
	// Python: 405 and 501 always fallback
	if status == 405 || status == 501 {
		return true
	}
	if status != 404 {
		return false
	}
	// For 404, classify upstream error to check account_scoped and wrong_route
	classification := classifyUpstreamError(status, body)
	if classification.accountScoped {
		return false
	}
	if classification.state == errorStateWrongRoute {
		return true
	}
	// Check error codes in body
	var errResp map[string]interface{}
	if err := json.Unmarshal(body, &errResp); err == nil {
		if errMap, ok := errResp["error"].(map[string]interface{}); ok {
			if code, ok := errMap["code"].(string); ok {
				if code == "not_found" || code == "unsupported" || code == "not_implemented" ||
					code == "endpoint_not_found" || code == "route_not_found" || code == "path_not_allowed" {
					return true
				}
			}
			if typ, ok := errMap["type"].(string); ok {
				if typ == "not_found_error" || typ == "not_implemented_error" {
					return true
				}
			}
		}
		// Check FastAPI/Starlette detail
		if detail, ok := errResp["detail"].(string); ok {
			if strings.TrimSpace(strings.ToLower(detail)) == "not found" {
				return true
			}
		}
	}
	return false
}

// Error classification types matching Python's classify_upstream_error
type errorState int

const (
	errorStateAvailable errorState = iota
	errorStateInvalidCredential
	errorStateAccountUnavailable
	errorStateAccountForbidden
	errorStateWrongRoute
	errorStateModelRateLimited
	errorStateKeyRateLimited
	errorStateGloballyRetired
	errorStateTransientFailure
	errorStateUnknown
)

var errorStateNames = []string{
	"AVAILABLE", "INVALID_CREDENTIAL", "ACCOUNT_UNAVAILABLE", "ACCOUNT_FORBIDDEN",
	"WRONG_ROUTE", "MODEL_RATE_LIMITED", "KEY_RATE_LIMITED", "GLOBALLY_RETIRED",
	"TRANSIENT_FAILURE", "UNKNOWN",
}

func (e errorState) String() string {
	if int(e) < len(errorStateNames) {
		return errorStateNames[e]
	}
	return "UNKNOWN"
}

type errorClassification struct {
	state          errorState
	reasonCode     string
	retrySameModel bool
	rotateKey      bool
	hardBlock      bool
	accountScoped  bool
}

// classifyUpstreamError matches Python's classify_upstream_error from common/model/errors.py
func classifyUpstreamError(status int, payload []byte) errorClassification {
	text := string(payload)
	lower := strings.ToLower(text)

	if 200 <= status && status < 300 {
		return errorClassification{state: errorStateAvailable, reasonCode: "OK"}
	}
	if status == 401 {
		return errorClassification{
			state: errorStateInvalidCredential, reasonCode: "INVALID_CREDENTIAL",
			retrySameModel: true, rotateKey: true, accountScoped: true,
		}
	}
	if status == 402 {
		if looksAntiBotChallenge(payload) {
			return errorClassification{
				state: errorStateTransientFailure, reasonCode: "ANTI_BOT_CHALLENGE",
				retrySameModel: true,
			}
		}
		return errorClassification{
			state: errorStateAccountUnavailable, reasonCode: "ACCOUNT_QUOTA_EXHAUSTED",
			retrySameModel: true, rotateKey: true, accountScoped: true,
		}
	}
	if status == 403 {
		if looksAntiBotChallenge(payload) {
			return errorClassification{
				state: errorStateTransientFailure, reasonCode: "ANTI_BOT_CHALLENGE",
				retrySameModel: true,
			}
		}
		return errorClassification{
			state: errorStateAccountForbidden, reasonCode: "AUTH_OR_PERMISSION",
			retrySameModel: true, rotateKey: true, accountScoped: true,
		}
	}
	if status == 404 {
		if strings.Contains(lower, "not found for account") ||
			(strings.Contains(lower, "function") && strings.Contains(lower, "for account")) {
			return errorClassification{
				state: errorStateAccountUnavailable, reasonCode: "NOT_DEPLOYED_FOR_ACCOUNT",
				retrySameModel: true, rotateKey: true, accountScoped: true,
			}
		}
		if strings.Contains(lower, "page not found") || strings.Contains(lower, "route") {
			return errorClassification{state: errorStateWrongRoute, reasonCode: "UPSTREAM_ROUTE_NOT_FOUND"}
		}
		return errorClassification{state: errorStateUnknown, reasonCode: "MODEL_NOT_FOUND_OR_UNAVAILABLE"}
	}
	if status == 410 {
		if strings.Contains(lower, "end of life") || strings.Contains(lower, "eol") ||
			strings.Contains(lower, "retired") || strings.Contains(lower, "deprecated") ||
			strings.Contains(lower, "sunset") {
			return errorClassification{
				state: errorStateGloballyRetired, reasonCode: "PROVIDER_EOL", hardBlock: true,
			}
		}
		return errorClassification{state: errorStateUnknown, reasonCode: "HTTP_410_UNCONFIRMED"}
	}
	if status == 429 {
		modelLimited := strings.Contains(lower, "model") || strings.Contains(lower, "deployment") || strings.Contains(lower, "capacity")
		if modelLimited {
			return errorClassification{
				state: errorStateModelRateLimited, reasonCode: "MODEL_OR_DEPLOYMENT_RATE_LIMIT",
				retrySameModel: true, rotateKey: true,
			}
		}
		return errorClassification{
			state: errorStateKeyRateLimited, reasonCode: "KEY_RATE_LIMIT",
			retrySameModel: true, rotateKey: true, accountScoped: true,
		}
	}
	if status == 408 || status == 425 || status == 0 {
		return errorClassification{
			state: errorStateTransientFailure, reasonCode: "TIMEOUT_OR_TRANSPORT",
			retrySameModel: true,
		}
	}
	if status >= 500 {
		if looksAntiBotChallenge(payload) {
			return errorClassification{
				state: errorStateTransientFailure, reasonCode: "ANTI_BOT_CHALLENGE",
				retrySameModel: true,
			}
		}
		return errorClassification{
			state: errorStateTransientFailure, reasonCode: "UPSTREAM_ERROR",
			retrySameModel: true, rotateKey: true,
		}
	}
	return errorClassification{state: errorStateUnknown, reasonCode: "UNKNOWN_STATUS"}
}

func looksAntiBotChallenge(payload []byte) bool {
	text := strings.ToLower(string(payload))
	text = strings.TrimSpace(text)
	antiBotPrefixes := []string{"<!doctype", "<html", "<?xml"}
	for _, p := range antiBotPrefixes {
		if strings.HasPrefix(text, p) {
			return true
		}
	}
	strongMarkers := []string{"cf-ray", "cf-chl", "used cloudflare to restrict access", "anti-bot protection blocked the request"}
	for _, m := range strongMarkers {
		if strings.Contains(text, m) {
			return true
		}
	}
	markers := []string{"cloudflare", "cf-ray", "cf-chl", "cf-connecting-ip", "used cloudflare to restrict access", "access denied", "captcha", "just a moment", "security check", "verify you are human"}
	hits := 0
	for _, m := range markers {
		if strings.Contains(text, m) {
			hits++
		}
	}
	return hits >= 2
}

func (h *Handler) handleStreamingResponse(w *httpx.Writer, res *proxy.Result, reqObj *jsonedit.Obj, modelID, principal, prevID string, isCompatLayer2 bool) {
	if isCompatLayer2 {
		// COMPATIBILITY_LAYER=2: translate Anthropic stream to Responses
		// inputTokens estimation would require messages package; pass 0 for now
		tx := responses.NewChatToResponses(modelID, nil)
		opts := pump.Opts{Heartbeat: pump.HeartbeatBoundary}
		if hb := h.deps.Env("HEARTBEAT_INTERVAL_MS"); hb != "" {
			if ms, err := parseInt(hb); err == nil {
				opts.Interval = time.Duration(ms) * time.Millisecond
			}
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		proxy.WriteResult(w, res, nil, true, tx, opts)
		return
	}

	// Native Responses streaming - NVIDIA format uses data-only frames with sequence_number
	// Pass through if upstream already emits correct format, otherwise translate
	// For now, pass through with required headers (RESPONSES-022)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	proxy.WriteResult(w, res, nil, true, nil, pump.Opts{Heartbeat: pump.HeartbeatBoundary})
}

func (h *Handler) handleNonStreamingResponse(w *httpx.Writer, res *proxy.Result, obj *jsonedit.Obj, modelID, principal, prevID string, isCompatLayer2 bool) {
	resBytes, err := readAll(res.Body)
	if err != nil {
		h.writeError(w, 500, `{"error":{"message":"failed to read response","type":"server_error"}}`)
		return
	}
	res.Body.Close()

	chatBody := h.buildChatBody(obj, modelID)
	assistantMsg := h.assistantMessageFromResponses(resBytes)
	h.store.put(principal, getRespID(resBytes), append(chatBody, assistantMsg))

	h.writeRaw(w, res.Status, res.Header, resBytes)
}

// handleCompatLayer2NonStreaming handles the non-streaming response for COMPATIBILITY_LAYER=2.
// Translates Anthropic Messages response to OpenAI Responses format.
func (h *Handler) handleCompatLayer2NonStreaming(w *httpx.Writer, res *proxy.Result, obj *jsonedit.Obj, modelID, principal, prevID string, chatBody map[string]interface{}) {
	resBytes, err := readAll(res.Body)
	if err != nil {
		h.writeError(w, 500, `{"error":{"message":"failed to read response","type":"server_error"}}`)
		return
	}
	res.Body.Close()

	// Parse Anthropic response
	anthroResp, err := jsonedit.Parse(resBytes)
	if err != nil {
		// If not valid JSON, pass through as-is
		proxy.WriteResultSimple(w, res, nil)
		return
	}

	// Normalize upstream error if non-2xx status
	if res.Status != 200 {
		if h.deps.Core != nil && h.deps.Core.Policy != nil && h.deps.Core.Policy.ErrorBody != nil {
			status, normBody := h.deps.Core.Policy.ErrorBody(res.Status, resBytes, "/v1/messages")
			rep := &proxy.Reply{Status: status, Header: res.Header, Body: normBody}
			proxy.WriteResultSimple(w, nil, rep)
			return
		}
		normObj := messages.NormalizeUpstreamError(res.Status, resBytes)
		h.writeJSON(w, res.Status, res.Header, normObj)
		return
	}

	// Translate Anthropic response to OpenAI Chat format
	oaiResp := messages.OpenAIToAnthropicResponse(anthroResp, modelID, "")
	// Convert to Responses format
	respObj := h.chatToResponsesNonStream(oaiResp.Bytes(), modelID)

	// Store the conversation
	chatMessages := chatBody["messages"].([]json.RawMessage)
	assistantMsg := h.assistantMessageFromChat(resBytes)
	h.store.put(principal, getRespID(resBytes), append(chatMessages, assistantMsg))

	h.writeJSON(w, res.Status, res.Header, respObj)
}

// ReplayInput extracts and combines conversation history for Responses adapter.
// Matches Python's ReplayInput function (RESPONSES-013).
// Python: for non-list, non-string, non-null input, leave body['input'] unchanged and silently drop history.
func (h *Handler) ReplayInput(obj *jsonedit.Obj, principal, prevID string) *jsonedit.Obj {
	if prevID == "" {
		return obj
	}
	history := h.store.get(principal, prevID)
	if history == nil {
		return obj
	}

	// Clone the request object to avoid mutation (RESPONSES-013, TRANSLATIONS-037)
	cloned := obj.Clone()
	curRaw, _ := cloned.Get("input")

	if curRaw != nil && string(curRaw) != "null" {
		// Try to parse as array first (using json.Unmarshal since jsonedit.Parse expects object)
		var curArr []json.RawMessage
		if err := json.Unmarshal(curRaw, &curArr); err == nil && len(curArr) > 0 {
			// Input is an array - combine history + current
			combined := make([]json.RawMessage, len(history)+len(curArr))
			copy(combined, history)
			copy(combined[len(history):], curArr)
			newInput, _ := json.Marshal(combined)
			cloned.SetRaw("input", newInput)
			return cloned
		}
		// Try to parse as string
		var str string
		if err := json.Unmarshal(curRaw, &str); err == nil {
			userMsg := map[string]interface{}{"role": "user", "content": str}
			userBytes, _ := json.Marshal(userMsg)
			combined := make([]json.RawMessage, len(history)+1)
			copy(combined, history)
			combined[len(history)] = userBytes
			newInput, _ := json.Marshal(combined)
			cloned.SetRaw("input", newInput)
			return cloned
		}
		// Any other type (e.g. a dict) => leave body['input'] unchanged and silently drop history
		return cloned
	} else {
		// null or missing input => use history only
		newInput, _ := json.Marshal(history)
		cloned.SetRaw("input", newInput)
		return cloned
	}
}

func (h *Handler) responsesViaChat(w *httpx.Writer, req *http.Request, obj *jsonedit.Obj, modelID, principal string, stream bool, prevID string) {
	// Use ReplayInput for history injection (RESPONSES-013)
	replayedObj := h.ReplayInput(obj, principal, prevID)

	// Build complete Chat Completions request body (matching Python's build_chat_body)
	chatBody := h.buildFullChatBody(replayedObj, modelID, stream)
	chatBodyBytes, _ := json.Marshal(chatBody)

	preq := &proxy.Request{
		Method:   http.MethodPost,
		Path:     "/v1/chat/completions",
		RawQuery: req.URL.RawQuery,
		Header:   req.Header,
		Body:     chatBodyBytes,
		Model:    modelID,
		Stream:   stream,
	}

	res, rep := h.deps.Core.Do(req.Context(), preq)
	if rep != nil {
		errResp := h.convertErrorToResponses(rep.Status, rep.Body)
		proxy.WriteResultSimple(w, nil, &proxy.Reply{
			Status: rep.Status, Header: rep.Header, Body: errResp,
		})
		return
	}

	if stream {
		tx := responses.NewChatToResponses(modelID, nil)
		opts := pump.Opts{Heartbeat: pump.HeartbeatBoundary}
		if hb := h.deps.Env("HEARTBEAT_INTERVAL_MS"); hb != "" {
			if ms, err := parseInt(hb); err == nil {
				opts.Interval = time.Duration(ms) * time.Millisecond
			}
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		proxy.WriteResult(w, res, nil, true, tx, opts)
		return
	}

	resBytes, err := readAll(res.Body)
	if err != nil {
		h.writeError(w, 500, `{"error":{"message":"failed to read response","type":"server_error"}}`)
		return
	}
	res.Body.Close()

	// Extract messages from chatBody for storage
	chatMessages := chatBody["messages"].([]json.RawMessage)
	assistantMsg := h.assistantMessageFromChat(resBytes)
	h.store.put(principal, getRespID(resBytes), append(chatMessages, assistantMsg))

	respObj := h.chatToResponsesNonStream(resBytes, modelID)
	h.writeJSON(w, res.Status, res.Header, respObj)
}

// buildFullChatBody builds a complete Chat Completions request body.
// Matches Python's build_chat_body (responses_compat.py:478-528).
func (h *Handler) buildFullChatBody(obj *jsonedit.Obj, modelID string, stream bool) map[string]interface{} {
	body := make(map[string]interface{})
	body["model"] = modelID
	body["messages"] = h.buildChatBody(obj, modelID)
	body["stream"] = stream

	// max_output_tokens takes precedence over max_tokens, with int() casting
	// Python: max_output_tokens wins, int() cast with raw value fallback
	if maxOutRaw, ok := obj.Get("max_output_tokens"); ok && maxOutRaw != nil {
		var v int64
		if err := json.Unmarshal(maxOutRaw, &v); err == nil {
			body["max_tokens"] = v
		} else {
			// Fallback to raw value on casting failure
			var rawVal interface{}
			json.Unmarshal(maxOutRaw, &rawVal)
			body["max_tokens"] = rawVal
		}
	} else if maxTokRaw, ok := obj.Get("max_tokens"); ok && maxTokRaw != nil {
		var v int64
		if err := json.Unmarshal(maxTokRaw, &v); err == nil {
			body["max_tokens"] = v
		} else {
			var rawVal interface{}
			json.Unmarshal(maxTokRaw, &rawVal)
			body["max_tokens"] = rawVal
		}
	}

	// Forward other params verbatim (no casting for temperature, top_p, etc.)
	paramMap := []string{
		"temperature", "top_p", "top_k", "seed", "parallel_tool_calls",
		"frequency_penalty", "presence_penalty", "logit_bias", "logprobs",
		"top_logprobs", "response_format", "service_tier", "user",
		"metadata", "stream_options",
	}
	for _, k := range paramMap {
		if raw, ok := obj.Get(k); ok && raw != nil && string(raw) != "null" {
			var val interface{}
			json.Unmarshal(raw, &val)
			body[k] = val
		}
	}
	if stopRaw, ok := obj.Get("stop"); ok && stopRaw != nil && string(stopRaw) != "null" {
		var val interface{}
		json.Unmarshal(stopRaw, &val)
		body["stop"] = val
	}

	// Tools
	if toolsRaw, ok := obj.Get("tools"); ok && toolsRaw != nil {
		tools := h.convertTools(toolsRaw)
		if tools != nil {
			body["tools"] = tools
		}
	}

	// Tool choice
	if tcRaw, ok := obj.Get("tool_choice"); ok && tcRaw != nil {
		tc := h.convertToolChoice(tcRaw)
		if tc != nil {
			body["tool_choice"] = tc
		}
	}

	// Reasoning translation (Python: if body.get('reasoning') is not None and translate_thinking_to_nim)
	if reasoningRaw, ok := obj.Get("reasoning"); ok && reasoningRaw != nil {
		// Note: translate_thinking_to_nim is not directly available here.
		// The reasoning translation for Responses adapter is handled differently.
		// For now, we forward reasoning as-is; the upstream may handle it.
		var val interface{}
		json.Unmarshal(reasoningRaw, &val)
		body["reasoning"] = val
	}

	return body
}

// convertTools converts Responses tools to Chat tools format.
// Matches Python's convert_tools (responses_compat.py:336-369).
func (h *Handler) convertTools(toolsRaw json.RawMessage) interface{} {
	var tools []interface{}
	if err := json.Unmarshal(toolsRaw, &tools); err != nil {
		return nil
	}
	var out []interface{}
	for _, t := range tools {
		tMap, ok := t.(map[string]interface{})
		if !ok {
			continue
		}
		var fn map[string]interface{}
		if tMap["type"] == "function" && tMap["function"] != nil {
			fn, _ = tMap["function"].(map[string]interface{})
		} else if tMap["name"] != nil && (tMap["type"] == nil || tMap["type"] == "function") {
			fn = tMap
		} else {
			continue
		}
		name, _ := fn["name"].(string)
		if name == "" {
			continue
		}
		params := fn["parameters"]
		if params == nil {
			params = fn["input_schema"]
		}
		if params == nil {
			params = map[string]interface{}{}
		}
		tool := map[string]interface{}{
			"type": "function",
			"function": map[string]interface{}{
				"name":        name,
				"description": fn["description"],
				"parameters":  params,
			},
		}
		if strict, ok := fn["strict"]; ok {
			tool["function"].(map[string]interface{})["strict"] = strict
		}
		out = append(out, tool)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// convertToolChoice converts Responses tool_choice to Chat tool_choice format.
func (h *Handler) convertToolChoice(tcRaw json.RawMessage) interface{} {
	var tcMap map[string]interface{}
	if err := json.Unmarshal(tcRaw, &tcMap); err != nil {
		// Try as string
		var tcStr string
		if err := json.Unmarshal(tcRaw, &tcStr); err == nil {
			switch tcStr {
			case "auto", "required", "none":
				return tcStr
			}
		}
		return nil
	}
	tcType, _ := tcMap["type"].(string)
	switch tcType {
	case "function":
		name := ""
		if n, ok := tcMap["name"].(string); ok {
			name = n
		} else if fn, ok := tcMap["function"].(map[string]interface{}); ok {
			if n, ok := fn["name"].(string); ok {
				name = n
			}
		}
		if name != "" {
			return map[string]interface{}{
				"type":     "function",
				"function": map[string]interface{}{"name": name},
			}
		}
	case "required":
		return "required"
	case "auto":
		return "auto"
	case "none":
		return "none"
	}
	return nil
}

func (h *Handler) buildChatBody(obj *jsonedit.Obj, modelID string) []json.RawMessage {
	inputRaw, _ := obj.Get("input")
	instructionsRaw, _ := obj.Get("instructions")
	messages := inputToMessages(inputRaw, instructionsRaw)

	var msgs []json.RawMessage
	for _, m := range messages {
		b, _ := json.Marshal(m)
		msgs = append(msgs, b)
	}
	return msgs
}

func (h *Handler) assistantMessageFromResponses(body []byte) json.RawMessage {
	var resp map[string]interface{}
	if err := json.Unmarshal(body, &resp); err != nil {
		return json.RawMessage(`{}`)
	}
	output := resp["output"]
	if output == nil {
		// RESPONSES-009: Placeholder for empty output
		return json.RawMessage(`{"role":"assistant","content":[{"type":"output_text","text":"[No text response; the model returned no visible text.]","annotations":[]}]}`)
	}
	outArr, ok := output.([]interface{})
	if !ok {
		return json.RawMessage(`{}`)
	}
	for _, item := range outArr {
		if m, ok := item.(map[string]interface{}); ok {
			if m["type"] == "message" && m["role"] == "assistant" {
				b, _ := json.Marshal(m)
				return json.RawMessage(b)
			}
		}
	}
	// RESPONSES-009: Placeholder when no text and no tools
	return json.RawMessage(`{"role":"assistant","content":[{"type":"output_text","text":"[No text response; the model returned no visible text.]","annotations":[]}]}`)
}

func (h *Handler) assistantMessageFromChat(body []byte) json.RawMessage {
	var resp map[string]interface{}
	if err := json.Unmarshal(body, &resp); err != nil {
		return json.RawMessage(`{}`)
	}
	choices := resp["choices"]
	if choices == nil {
		return json.RawMessage(`{}`)
	}
	chArr, ok := choices.([]interface{})
	if !ok || len(chArr) == 0 {
		return json.RawMessage(`{}`)
	}
	ch, ok := chArr[0].(map[string]interface{})
	if !ok {
		return json.RawMessage(`{}`)
	}
	msg := ch["message"]
	if msg == nil {
		return json.RawMessage(`{}`)
	}
	b, _ := json.Marshal(msg)
	return json.RawMessage(b)
}

func getRespID(body []byte) string {
	var resp map[string]interface{}
	if err := json.Unmarshal(body, &resp); err != nil {
		return ""
	}
	if id, ok := resp["id"].(string); ok {
		return id
	}
	return ""
}

// httpStatusFromError matches Python's http_status_from_error (responses_compat.py:160-173).
func httpStatusFromError(errMap map[string]interface{}) int {
	if errMap == nil {
		return 500
	}
	if status, ok := errMap["status"].(float64); ok {
		return int(status)
	}
	if status, ok := errMap["status"].(int); ok {
		return status
	}
	errType := ""
	if t, ok := errMap["type"].(string); ok {
		errType = strings.ToLower(t)
	}
	mapping := map[string]int{
		"rate_limit_error":           429,
		"invalid_request_error":      400,
		"authentication_error":       401,
		"permission_error":           403,
		"not_found_error":            404,
		"request_too_large":          413,
		"unprocessable_entity_error": 422,
	}
	if status, ok := mapping[errType]; ok {
		return status
	}
	return 500
}

func (h *Handler) convertErrorToResponses(status int, body []byte) []byte {
	var errResp map[string]interface{}
	if err := json.Unmarshal(body, &errResp); err != nil {
		return []byte(fmt.Sprintf(`{"error":{"code":"upstream_error","message":"upstream error: %s"}}`, string(body)))
	}
	if err, ok := errResp["error"].(map[string]interface{}); ok {
		msg := ""
		if m, ok := err["message"].(string); ok {
			msg = m
		}
		// Use Python's error code mapping (not hardcoded 'upstream_error')
		code := "upstream_error"
		if c, ok := err["code"].(string); ok {
			code = c
		} else if t, ok := err["type"].(string); ok {
			code = t
		}
		// Map to correct HTTP status using Python's logic
		mappedStatus := httpStatusFromError(err)
		_ = mappedStatus // status is passed in, but we preserve the error code from upstream
		return []byte(fmt.Sprintf(`{"error":{"code":"%s","message":"upstream error: %s"}}`, code, msg))
	}
	return []byte(fmt.Sprintf(`{"error":{"code":"upstream_error","message":"upstream error"}}`))
}

func (h *Handler) chatToResponsesNonStream(body []byte, modelID string) *jsonedit.Obj {
	var data map[string]interface{}
	if err := json.Unmarshal(body, &data); err != nil {
		return jsonedit.NewObj()
	}

	choice := map[string]interface{}{}
	if choices, ok := data["choices"].([]interface{}); ok && len(choices) > 0 {
		if c, ok := choices[0].(map[string]interface{}); ok {
			choice = c
		}
	}

	msg := map[string]interface{}{}
	if m, ok := choice["message"].(map[string]interface{}); ok {
		msg = m
	}

	nr := extractInternalReasoning(msg)
	text := nr["content"]
	if text == nil {
		text = ""
	}
	reasonText := nr["reasoning"]
	if reasonText == nil {
		reasonText = ""
	}

	toolCalls := msg["tool_calls"]
	respID := randRespID("resp")

	output := []interface{}{}

	if reasonText != "" {
		output = append(output, makeReasoningItem(reasonText.(string)))
	}

	if text != "" || toolCalls == nil {
		output = append(output, map[string]interface{}{
			"id":      randRespID("msg"),
			"type":    "message",
			"status":  "completed",
			"role":    "assistant",
			"content": []interface{}{map[string]interface{}{"type": "output_text", "text": text, "annotations": []interface{}{}}},
		})
	}

	if toolCalls != nil {
		if tcArr, ok := toolCalls.([]interface{}); ok {
			for _, tc := range tcArr {
				if tcMap, ok := tc.(map[string]interface{}); ok {
					fn := tcMap["function"]
					name := ""
					args := ""
					if fnMap, ok := fn.(map[string]interface{}); ok {
						if n, ok := fnMap["name"].(string); ok {
							name = n
						}
						if a, ok := fnMap["arguments"].(string); ok {
							args = a
						}
					}
					output = append(output, map[string]interface{}{
						"id":        randRespID("fc"),
						"type":      "function_call",
						"status":    "completed",
						"call_id":   tcMap["id"],
						"name":      name,
						"arguments": args,
					})
				}
			}
		}
	}

	model := modelID
	if m, ok := data["model"].(string); ok {
		model = m
	}

	resp := map[string]interface{}{
		"id":                  respID,
		"object":              "response",
		"created_at":          time.Now().Unix(),
		"model":               model,
		"status":              "completed",
		"output":              output,
		"parallel_tool_calls": true,
		"tool_choice":         "auto",
		"tools":               []interface{}{},
		"usage":               convertUsage(data["usage"]),
	}

	respBytes, _ := json.Marshal(resp)
	obj, _ := jsonedit.Parse(respBytes)
	return obj
}

// writeError writes an error response using proxy.WriteResultSimple (archlint R4).
func (h *Handler) writeError(w *httpx.Writer, status int, body string) {
	rep := &proxy.Reply{
		Status: status,
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   []byte(body),
	}
	proxy.WriteResultSimple(w, nil, rep)
}

func readAll(body io.Reader) ([]byte, error) {
	var buf []byte
	tmp := make([]byte, 4096)
	for {
		n, err := body.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		if err != nil {
			break
		}
	}
	return buf, nil
}

// writeRaw writes a raw body response using proxy.WriteResultSimple (archlint R4).
func (h *Handler) writeRaw(w *httpx.Writer, status int, header http.Header, body []byte) {
	res := &proxy.Result{
		Status: status,
		Header: header,
		Body:   io.NopCloser(&bytesReader{data: body}),
	}
	proxy.WriteResultSimple(w, res, nil)
}

// writeJSON writes a JSON response using proxy.WriteResultSimple (archlint R4).
func (h *Handler) writeJSON(w *httpx.Writer, status int, header http.Header, obj *jsonedit.Obj) {
	res := &proxy.Result{
		Status: status,
		Header: header,
		Body:   io.NopCloser(&bytesReader{data: obj.Bytes()}),
	}
	proxy.WriteResultSimple(w, res, nil)
}

type bytesReader struct {
	data []byte
	pos  int
}

func (b *bytesReader) Read(p []byte) (int, error) {
	if b.pos >= len(b.data) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.pos:])
	b.pos += n
	return n, nil
}

func (b *bytesReader) Close() error { return nil }

func parseInt(s string) (int, error) {
	var v int
	_, err := fmt.Sscanf(s, "%d", &v)
	return v, err
}

func randMsgID() string {
	return "msg_" + randHex12()
}

func randFCID() string {
	return "fc_" + randHex12()
}

func randHex12() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%012x", time.Now().UnixNano()&0xffffffffffff)
	}
	return hex.EncodeToString(b[:])
}

func sha256Prefix(s string, n int) string {
	h := fnv.New64a()
	h.Write([]byte(s))
	return fmt.Sprintf("%016x", h.Sum64())[:n]
}

// inputToMessages converts Responses input to Chat messages.
// Matches Python's input_to_messages in responses_compat.py
func inputToMessages(inputVal json.RawMessage, instructions json.RawMessage) []map[string]interface{} {
	var messages []map[string]interface{}

	if instructions != nil {
		var instr string
		json.Unmarshal(instructions, &instr)
		if instr != "" {
			messages = append(messages, map[string]interface{}{
				"role":    "system",
				"content": instr,
			})
		}
	}

	var items []json.RawMessage
	if inputVal == nil {
		items = []json.RawMessage{}
	} else {
		var arr []json.RawMessage
		if err := json.Unmarshal(inputVal, &arr); err == nil {
			items = arr
		} else {
			items = []json.RawMessage{inputVal}
		}
	}

	for _, item := range items {
		// Check if item is a JSON string (starts with quote)
		if len(item) > 0 && item[0] == '"' {
			var str string
			if err := json.Unmarshal(item, &str); err == nil {
				messages = append(messages, map[string]interface{}{
					"role":    "user",
					"content": str,
				})
				continue
			}
		}

		var itemMap map[string]interface{}
		if err := json.Unmarshal(item, &itemMap); err != nil {
			continue
		}

		role := ""
		if r, ok := itemMap["role"].(string); ok {
			role = r
		}
		normalizedRole := role
		if role == "developer" {
			normalizedRole = "system"
		}
		itype := ""
		if t, ok := itemMap["type"].(string); ok {
			itype = t
		}

		if normalizedRole == "tool" || itype == "function_call_output" {
			var output interface{}
			if itype == "function_call_output" {
				output = itemMap["output"]
			} else {
				output = itemMap["content"]
			}
			var outputStr string
			if output == nil {
				outputStr = ""
			} else if s, ok := output.(string); ok {
				outputStr = s
			} else {
				b, _ := json.Marshal(output)
				outputStr = string(b)
			}
			toolCallID := ""
			if id, ok := itemMap["call_id"].(string); ok {
				toolCallID = id
			} else if id, ok := itemMap["tool_call_id"].(string); ok {
				toolCallID = id
			} else if id, ok := itemMap["tool_use_id"].(string); ok {
				toolCallID = id
			}
			messages = append(messages, map[string]interface{}{
				"role":         "tool",
				"tool_call_id": toolCallID,
				"content":      outputStr,
			})
			continue
		}

		if itype == "function_call" {
			rawArgs := itemMap["arguments"]
			var arguments string
			if rawArgs == nil {
				arguments = ""
			} else if s, ok := rawArgs.(string); ok {
				var parsed interface{}
				if err := json.Unmarshal([]byte(s), &parsed); err == nil {
					b, _ := json.Marshal(parsed)
					arguments = string(b)
				} else {
					arguments = s
				}
			} else {
				b, _ := json.Marshal(rawArgs)
				arguments = string(b)
			}
			callID := ""
			if id, ok := itemMap["call_id"].(string); ok {
				callID = id
			} else if id, ok := itemMap["id"].(string); ok {
				callID = id
			} else {
				callID = randHex12()
			}
			name := ""
			if n, ok := itemMap["name"].(string); ok {
				name = n
			}
			messages = append(messages, map[string]interface{}{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []interface{}{
					map[string]interface{}{
						"id":   callID,
						"type": "function",
						"function": map[string]interface{}{
							"name":      name,
							"arguments": arguments,
						},
					},
				},
			})
			continue
		}

		if itype == "message" || normalizedRole == "user" || normalizedRole == "system" || normalizedRole == "assistant" {
			content := convertContentParts(itemMap["content"])
			msg := map[string]interface{}{
				"role":    normalizedRole,
				"content": content,
			}
			if normalizedRole == "assistant" {
				if tcs, ok := itemMap["tool_calls"].([]interface{}); ok && len(tcs) > 0 {
					msg["tool_calls"] = tcs
					if msg["content"] == "" {
						msg["content"] = nil
					}
				}
			}
			if msg["content"] == nil {
				msg["content"] = ""
			}
			messages = append(messages, msg)
			continue
		}
	}

	return repairOrphanToolMessages(messages)
}

func convertContentParts(content interface{}) interface{} {
	if content == nil {
		return ""
	}
	if !isArray(content) {
		return content
	}
	arr := content.([]interface{})
	newContent := []interface{}{}
	for _, part := range arr {
		if part == nil {
			newContent = append(newContent, map[string]interface{}{"type": "text", "text": ""})
			continue
		}
		partMap, ok := part.(map[string]interface{})
		if !ok {
			newContent = append(newContent, map[string]interface{}{"type": "text", "text": fmt.Sprintf("%v", part)})
			continue
		}
		ptype := ""
		if t, ok := partMap["type"].(string); ok {
			ptype = t
		}
		if ptype == "input_text" || ptype == "output_text" || ptype == "text" {
			text := ""
			if t, ok := partMap["text"].(string); ok {
				text = t
			}
			newContent = append(newContent, map[string]interface{}{"type": "text", "text": text})
		} else if ptype == "input_image" {
			url := ""
			if iu, ok := partMap["image_url"].(map[string]interface{}); ok {
				if u, ok := iu["url"].(string); ok {
					url = u
				}
			} else if u, ok := partMap["url"].(string); ok {
				url = u
			}
			if url != "" {
				newContent = append(newContent, map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": url}})
			}
		} else if ptype == "input_file" {
			text := ""
			if t, ok := partMap["text"].(string); ok {
				text = t
			}
			newContent = append(newContent, map[string]interface{}{"type": "text", "text": text})
		} else {
			text := ""
			if t, ok := partMap["text"].(string); ok {
				text = t
			}
			newContent = append(newContent, map[string]interface{}{"type": "text", "text": text})
		}
	}
	if len(newContent) == 0 {
		return ""
	}
	allText := true
	for _, p := range newContent {
		if pm, ok := p.(map[string]interface{}); !ok || pm["type"] != "text" {
			allText = false
			break
		}
	}
	if allText {
		var texts []string
		for _, p := range newContent {
			if pm, ok := p.(map[string]interface{}); ok {
				if t, ok := pm["text"].(string); ok {
					texts = append(texts, t)
				}
			}
		}
		return strings.Join(texts, "")
	}
	return newContent
}

func isArray(v interface{}) bool {
	_, ok := v.([]interface{})
	return ok
}

func repairOrphanToolMessages(messages []map[string]interface{}) []map[string]interface{} {
	seenCallIDs := map[string]bool{}
	repaired := []map[string]interface{}{}
	for _, msg := range messages {
		if msg["role"] == "assistant" {
			if tcs, ok := msg["tool_calls"].([]interface{}); ok {
				for _, tc := range tcs {
					if tcMap, ok := tc.(map[string]interface{}); ok {
						if id, ok := tcMap["id"].(string); ok && id != "" {
							seenCallIDs[id] = true
						}
					}
				}
			}
			repaired = append(repaired, msg)
			continue
		}
		if msg["role"] == "tool" {
			tcid := ""
			if id, ok := msg["tool_call_id"].(string); ok {
				tcid = id
			}
			if tcid != "" && seenCallIDs[tcid] {
				repaired = append(repaired, msg)
			} else {
				content := ""
				if c, ok := msg["content"].(string); ok {
					content = c
				}
				repaired = append(repaired, map[string]interface{}{
					"role": "user",
					"content": fmt.Sprintf("Tool result%s: %s", func() string {
						if tcid != "" {
							return " for " + tcid
						}
						return ""
					}(), content),
				})
			}
			continue
		}
		repaired = append(repaired, msg)
	}
	return repaired
}

func extractInternalReasoning(msg map[string]interface{}) map[string]interface{} {
	var rawContent interface{}
	if c, ok := msg["content"]; ok {
		rawContent = c
	} else {
		rawContent = ""
	}

	var contentStr string
	var reasoningStr string

	if s, ok := rawContent.(string); ok {
		contentStr = s
	} else if arr, ok := rawContent.([]interface{}); ok {
		var b strings.Builder
		for _, blk := range arr {
			if blkMap, ok := blk.(map[string]interface{}); ok {
				if blkMap["type"] == "text" {
					if t, ok := blkMap["text"].(string); ok {
						b.WriteString(t)
					}
				}
			}
		}
		contentStr = b.String()
	} else {
		contentStr = fmt.Sprintf("%v", rawContent)
	}

	if rc, ok := msg["reasoning_content"].(string); ok && rc != "" {
		reasoningStr = rc
	} else if r, ok := msg["reasoning"].(string); ok && r != "" {
		reasoningStr = r
	}

	if reasoningStr == "" && contentStr != "" {
		trimmed := strings.TrimSpace(contentStr)
		if strings.HasPrefix(trimmed, "think") {
			start := 5
			if strings.HasPrefix(trimmed, "thinky") {
				start = 6
			}
			end := strings.Index(trimmed[start:], "done")
			if end == -1 {
				end = strings.Index(trimmed[start:], "*/")
			}
			if end != -1 {
				reasoningStr = strings.TrimSpace(trimmed[start : start+end])
				if strings.HasPrefix(trimmed, "thinky") {
					contentStr = strings.TrimSpace(trimmed[start+end+4:])
				} else {
					contentStr = strings.TrimSpace(trimmed[start+end+4:])
				}
			}
		}
	}

	contentStr = stripTrailingThinkTags(contentStr)

	return map[string]interface{}{
		"reasoning": reasoningStr,
		"content":   contentStr,
	}
}

func stripTrailingThinkTags(s string) string {
	for {
		trimmed := strings.TrimSpace(s)
		if strings.HasSuffix(trimmed, "done") {
			s = strings.TrimSpace(trimmed[:len(trimmed)-4])
			continue
		}
		if strings.HasSuffix(trimmed, "</thinking>") {
			s = strings.TrimSpace(trimmed[:len(trimmed)-11])
			continue
		}
		break
	}
	return s
}

func makeReasoningItem(text string) map[string]interface{} {
	return map[string]interface{}{
		"id":      randRespID("rsn"),
		"type":    "reasoning",
		"status":  "completed",
		"summary": []interface{}{},
		"content": []interface{}{map[string]interface{}{"type": "reasoning_text", "text": text}},
	}
}

func convertUsage(u interface{}) map[string]interface{} {
	if u == nil {
		return map[string]interface{}{
			"input_tokens":  0,
			"output_tokens": 0,
			"total_tokens":  0,
		}
	}
	um, ok := u.(map[string]interface{})
	if !ok {
		return map[string]interface{}{
			"input_tokens":  0,
			"output_tokens": 0,
			"total_tokens":  0,
		}
	}
	promptTokens := 0
	if v, ok := um["prompt_tokens"].(float64); ok {
		promptTokens = int(v)
	} else if v, ok := um["input_tokens"].(float64); ok {
		promptTokens = int(v)
	}
	completionTokens := 0
	if v, ok := um["completion_tokens"].(float64); ok {
		completionTokens = int(v)
	} else if v, ok := um["output_tokens"].(float64); ok {
		completionTokens = int(v)
	}
	totalTokens := promptTokens + completionTokens
	if v, ok := um["total_tokens"].(float64); ok {
		totalTokens = int(v)
	}
	return map[string]interface{}{
		"input_tokens":  promptTokens,
		"output_tokens": completionTokens,
		"total_tokens":  totalTokens,
	}
}
