// Parity: nvidia-python/src/main.py:3900-4031; nvidia-python/src/anthropic_compat.py:199-543,697-1308 | NVIDIA-019, NVIDIA-020, NVIDIA-021, NVIDIA-022, NVIDIA-023, NVIDIA-024, NVIDIA-028, NVIDIA-029, TRANSLATIONS-020, TRANSLATIONS-021, TRANSLATIONS-022, TRANSLATIONS-023, TRANSLATIONS-024, TRANSLATIONS-025, TRANSLATIONS-031, TRANSLATIONS-032, TRANSLATIONS-033, TRANSLATIONS-034, TRANSLATIONS-035, TRANSLATIONS-037, TRANSLATIONS-038, STREAMING-021, STREAMING-022, STREAMING-023, STREAMING-024, STREAMING-025, STREAMING-026, STREAMING-027, STREAMING-035, CONTRACT-046
package messages

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/proxy"
	"github.com/smahud/wrappers-go/internal/pump"
	"github.com/smahud/wrappers-go/internal/translate/messages"
	"github.com/smahud/wrappers-go/internal/translate/msgstream"
)

// Mount registers the NVIDIA /v1/messages and /v1/messages/count_tokens routes.
func Mount(r *httpx.Router, d *proxy.Deps) {
	h := &Handler{deps: d}
	r.Post("/v1/messages", h.Messages)
	r.Post("/v1/messages/count_tokens", h.CountTokens)
}

// Handler handles the NVIDIA protocol surfaces for Anthropic Messages API.
type Handler struct {
	deps *proxy.Deps
}

// Messages handles POST /v1/messages (Anthropic Messages API).
func (h *Handler) Messages(w *httpx.Writer, req *http.Request) {
	// Read body
	body, err := io.ReadAll(req.Body)
	if err != nil || len(body) == 0 {
		h.writeError(w, 400, `{"error":{"message":"empty request body","type":"invalid_request_error"}}`)
		return
	}

	// Parse JSON
	obj, err := jsonedit.Parse(body)
	if err != nil {
		// Python returns OpenAI-shaped error for invalid JSON (NVIDIA-019)
		h.writeError(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
		return
	}

	// Python validation order (matches nvidia-python/src/main.py:3912-3973):
	// 1. validate_anthropic_request (messages array, model string, thinking/object_config object, tools array)
	// 2. max_tokens check
	// 3. system field
	// 4. role validation (including orphan tool message check)
	// 5. model resolution
	// 6. stream guard
	// 7. anthropic_to_openai translation
	// NOTE: This validation runs BEFORE COMPATIBILITY_LAYER=2 check to match Python's order exactly.

	if err := validateMessagesRequest(obj); err != nil {
		h.writeError(w, 400, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))
		return
	}

	// Check system field (Python: line 3933-3935)
	if sysRaw, ok := obj.Get("system"); ok && sysRaw != nil {
		if !isStringOrArray(sysRaw) {
			h.writeError(w, 400, `{"error":{"message":"\"system\" must be a string or array of content blocks","type":"invalid_request_error"}}`)
			return
		}
	}

	// Check for invalid roles / orphan tool messages (Python: line 3937-3942)
	// This validation must run BEFORE COMPATIBILITY_LAYER=2 check to match Python order
	if msgsRaw, ok := obj.Get("messages"); ok {
		msgsObj, err := jsonedit.Parse(msgsRaw)
		if err == nil {
			if arr, isArr := msgsObj.Arr(""); isArr {
				for _, m := range arr {
					mObj, err := jsonedit.Parse(m)
					if err != nil {
						continue
					}
					if role, ok := mObj.Str("role"); ok {
						if !isValidRole(role) {
							// Python: f"Invalid role: {_m.get('role')!r}" -> includes quotes via repr()
							h.writeError(w, 400, fmt.Sprintf(`{"error":{"message":"Invalid role: '%s'","type":"invalid_request_error"}}`, role))
							return
						}
						if role == "tool" {
							if !mObj.Has("tool_use_id") && !mObj.Has("tool_call_id") {
								h.writeError(w, 400, `{"error":{"message":"tool message requires tool_use_id","type":"invalid_request_error"}}`)
								return
							}
						}
					}
				}
			}
		}
	}

	// COMPATIBILITY_LAYER=2: pass through to Anthropic upstream with model alias resolved
	compatLayer := 0
	if h.deps.Env != nil {
		v := h.deps.Env("COMPATIBILITY_LAYER")
		if v != "" {
			fmt.Sscanf(v, "%d", &compatLayer)
		}
	}
	if compatLayer == 2 {
		// Resolve model alias if present
		if m, ok := obj.Str("model"); ok && m != "" {
			// The proxy core's BodyEdit will handle model resolution via CallPlan
		}
		// Pass through to proxy core with model alias resolution handled by BodyEdit
		preq := &proxy.Request{
			Method:   http.MethodPost,
			Path:     "/v1/messages",
			RawQuery: req.URL.RawQuery,
			Header:   req.Header,
			Body:     body,
			Model:    "",
			Stream:   false,
		}
		if s, ok := obj.Bool("stream"); ok {
			preq.Stream = s
		}
		if m, ok := obj.Str("model"); ok {
			preq.Model = m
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
		// Handle streaming vs non-streaming
		if preq.Stream {
			h.handleStreamingResponse(w, res, obj, preq.Model)
		} else {
			h.handleNonStreamingResponse(w, res, preq.Model)
		}
		return
	}

	// Check system field (Python: line 3933-3935)
	if sysRaw, ok := obj.Get("system"); ok && sysRaw != nil {
		if !isStringOrArray(sysRaw) {
			h.writeError(w, 400, `{"error":{"message":"\"system\" must be a string or array of content blocks","type":"invalid_request_error"}}`)
			return
		}
	}

	// Check for invalid roles / orphan tool messages (Python: line 3937-3942)
	if msgsRaw, ok := obj.Get("messages"); ok {
		msgsObj, err := jsonedit.Parse(msgsRaw)
		if err == nil {
			if arr, isArr := msgsObj.Arr(""); isArr {
				for _, m := range arr {
					mObj, err := jsonedit.Parse(m)
					if err != nil {
						continue
					}
					if role, ok := mObj.Str("role"); ok {
						if !isValidRole(role) {
							// Python: f"Invalid role: {_m.get('role')!r}" -> includes quotes
							h.writeError(w, 400, fmt.Sprintf(`{"error":{"message":"Invalid role: '%s'","type":"invalid_request_error"}}`, role))
							return
						}
						if role == "tool" {
							if !mObj.Has("tool_use_id") && !mObj.Has("tool_call_id") {
								h.writeError(w, 400, `{"error":{"message":"tool message requires tool_use_id","type":"invalid_request_error"}}`)
								return
							}
						}
					}
				}
			}
		}
	}

	// Extract model and resolve alias via proxy core's BodyEdit
	modelID := ""
	if m, ok := obj.Str("model"); ok {
		modelID = m
	}

	// Determine if streaming
	stream := false
	if s, ok := obj.Bool("stream"); ok {
		stream = s
	}

	// Translate Anthropic request to OpenAI format (Python: anthropic_to_openai at line 3955)
	// We need to translate the request body before sending upstream
	translatedBody, err := TranslateAnthropicToOpenAI(obj, modelID)
	if err != nil {
		// Python returns structured error from anthropic_to_openai
		if oaiErr := extractOpenAIError(translatedBody); oaiErr != "" {
			h.writeError(w, 400, oaiErr)
		} else {
			h.writeError(w, 400, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))
		}
		return
	}

	// Parse translated body back to jsonedit.Obj for reasoning transformations
	oaiObj, err := jsonedit.Parse(translatedBody)
	if err != nil {
		h.writeError(w, 500, `{"error":{"message":"failed to parse translated body","type":"server_error"}}`)
		return
	}

	// Apply default reasoning (Python: apply_default_reasoning at line 3967)
	autoReasoning := false
	disablePatterns := []string{"moonshotai/kimi-k2.6", "kimi-k2.6"}
	if h.deps.Env != nil {
		autoReasoning = messages.EnvTruthy(h.deps.Env("WRAPPER_AUTO_REASONING"), "0")
		disablePatterns = messages.CsvPatterns(h.deps.Env("DISABLE_REASONING_INJECTION_PATTERNS"), "moonshotai/kimi-k2.6,kimi-k2.6")
	}
	messages.ApplyDefaultReasoning(oaiObj, modelID, autoReasoning, disablePatterns)

	// Translate thinking/output_config to NIM controls (Python: translate_thinking_to_nim at line 3971)
	thinkingRaw, _ := obj.Get("thinking")
	outputConfigRaw, _ := obj.Get("output_config")
	if err := messages.TranslateThinkingToNim(oaiObj, modelID, thinkingRaw, outputConfigRaw, disablePatterns); err != nil {
		h.writeError(w, 400, fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))
		return
	}

	// Clamp max_tokens for model (Python: clamp_max_tokens_for_model at line 3975)
	maxTokensCaps := make(map[string]int)
	if h.deps.Env != nil {
		maxTokensCaps = messages.ParseModelMaxTokensCaps(h.deps.Env("MODEL_MAX_TOKENS_CAPS"))
	}
	messages.ClampMaxTokensForModel(oaiObj, modelID, maxTokensCaps)

	// Re-marshal the modified body
	translatedBody = oaiObj.Bytes()

	// Prepare proxy request with translated body
	preq := &proxy.Request{
		Method:   http.MethodPost,
		Path:     "/v1/chat/completions",
		RawQuery: req.URL.RawQuery,
		Header:   req.Header,
		Body:     translatedBody,
		Model:    modelID,
		Stream:   stream,
	}

	// Execute via proxy core
	res, rep := h.deps.Core.Do(req.Context(), preq)

	// Handle response
	if rep != nil {
		proxy.WriteResultSimple(w, nil, rep)
		return
	}

	if res == nil {
		h.writeError(w, 500, `{"error":{"message":"no response from upstream","type":"server_error"}}`)
		return
	}

	if stream {
		h.handleStreamingResponse(w, res, obj, modelID)
		return
	}

	// Non-streaming: translate OpenAI response to Anthropic
	h.handleNonStreamingResponse(w, res, modelID)
}

// TranslateAnthropicToOpenAI translates an Anthropic Messages request to OpenAI Chat Completions format.
// This mirrors Python's anthropic_to_openai function in anthropic_compat.py.
func TranslateAnthropicToOpenAI(obj *jsonedit.Obj, modelID string) ([]byte, error) {
	// Build the OpenAI request using jsonedit.Obj for ordered, byte-exact output
	oai := jsonedit.NewObj()
	oai.Set("model", modelID)

	// System handling: collect system and developer messages
	var systemTexts []string

	if sysRaw, ok := obj.Get("system"); ok && sysRaw != nil {
		var sysStr string
		if err := json.Unmarshal(sysRaw, &sysStr); err == nil && sysStr != "" {
			systemTexts = append(systemTexts, sysStr)
		}
	}

	// Process messages
	msgsRaw, hasMsgs := obj.Get("messages")
	if !hasMsgs {
		return nil, fmt.Errorf("messages must be an array")
	}

	// Parse messages as array directly using json.Unmarshal
	var msgArr []json.RawMessage
	if err := json.Unmarshal(msgsRaw, &msgArr); err != nil {
		return nil, fmt.Errorf("messages must be an array")
	}

	var oaiMsgList []json.RawMessage

	// First pass: collect system/developer messages
	for _, m := range msgArr {
		mObj, err := jsonedit.Parse(m)
		if err != nil {
			continue
		}
		role, _ := mObj.Str("role")
		if role == "system" || role == "developer" {
			contentRaw, _ := mObj.Get("content")
			if contentRaw != nil {
				var contentStr string
				if err := json.Unmarshal(contentRaw, &contentStr); err == nil && contentStr != "" {
					systemTexts = append(systemTexts, contentStr)
				}
			}
		}
	}

	// Add combined system message if any
	if len(systemTexts) > 0 {
		sysMsg := jsonedit.NewObj()
		sysMsg.Set("role", "system")
		sysMsg.Set("content", joinWithDoubleNewline(systemTexts))
		oaiMsgList = append(oaiMsgList, sysMsg.Bytes())
	}

	// Second pass: process user/assistant/tool messages
	for _, m := range msgArr {
		mObj, err := jsonedit.Parse(m)
		if err != nil {
			continue
		}
		role, _ := mObj.Str("role")
		if role == "system" || role == "developer" {
			continue
		}

		contentRaw, hasContent := mObj.Get("content")

		if role == "tool" {
			tcid := ""
			if id, ok := mObj.Str("tool_call_id"); ok {
				tcid = id
			} else if id, ok := mObj.Str("tool_use_id"); ok {
				tcid = id
			}
			contentStr := ""
			if hasContent && contentRaw != nil {
				var errParse error
				if contentStr, errParse = jsonedit.ParseStringOrArray(contentRaw); errParse != nil {
					// Try to marshal as JSON
					var v interface{}
					json.Unmarshal(contentRaw, &v)
					b, _ := json.Marshal(v)
					contentStr = string(b)
				}
			}
			toolMsg := jsonedit.NewObj()
			toolMsg.Set("role", "tool")
			toolMsg.Set("tool_call_id", tcid)
			toolMsg.Set("content", contentStr)
			oaiMsgList = append(oaiMsgList, toolMsg.Bytes())
			continue
		}

		if !hasContent || contentRaw == nil {
			// Empty content
			msg := jsonedit.NewObj()
			msg.Set("role", role)
			msg.Set("content", "")
			oaiMsgList = append(oaiMsgList, msg.Bytes())
			continue
		}

		// Check if content is string or array
		// First check if it's an array (starts with '[')
		isArray := len(contentRaw) > 0 && contentRaw[0] == '['
		var contentStr string
		if !isArray {
			// Only try ParseStringOrArray for non-arrays
			if cStr, err := jsonedit.ParseStringOrArray(contentRaw); err == nil {
				contentStr = cStr
				// Simple string content
				msg := jsonedit.NewObj()
				msg.Set("role", role)
				msg.Set("content", contentStr)
				oaiMsgList = append(oaiMsgList, msg.Bytes())
				continue
			}
		}

		// Content is array of blocks
		contentArr, ok := mObj.Arr("content")
		if !ok {
			// Not an array, treat as string
			var v interface{}
			json.Unmarshal(contentRaw, &v)
			b, _ := json.Marshal(v)
			contentStr = string(b)
			msg := jsonedit.NewObj()
			msg.Set("role", role)
			msg.Set("content", contentStr)
			oaiMsgList = append(oaiMsgList, msg.Bytes())
			continue
		}

		var parts []json.RawMessage
		var toolUses []json.RawMessage
		var reasoningParts []string

		for _, block := range contentArr {
			bObj, err := jsonedit.Parse(block)
			if err != nil {
				continue
			}
			bt, _ := bObj.Str("type")
			switch bt {
			case "text":
				text, _ := bObj.Str("text")
				part := jsonedit.NewObj()
				part.Set("type", "text")
				part.Set("text", text)
				parts = append(parts, part.Bytes())
			case "thinking":
				thinking, _ := bObj.Str("thinking")
				reasoningParts = append(reasoningParts, thinking)
			case "redacted_thinking":
				reasoningParts = append(reasoningParts, "[redacted]")
			case "image":
				srcRaw, _ := bObj.Get("source")
				url := ""
				if srcRaw != nil {
					srcObj, _ := jsonedit.Parse(srcRaw)
					srcType, _ := srcObj.Str("type")
					if srcType == "base64" {
						mediaType, _ := srcObj.Str("media_type")
						if mediaType == "" {
							mediaType = "image/png"
						}
						data, _ := srcObj.Str("data")
						url = fmt.Sprintf("data:%s;base64,%s", mediaType, data)
					} else if srcType == "url" {
						url, _ = srcObj.Str("url")
					} else {
						url, _ = srcObj.Str("url")
					}
				}
				part := jsonedit.NewObj()
				part.Set("type", "image_url")
				imgUrl := jsonedit.NewObj()
				imgUrl.Set("url", url)
				part.SetRaw("image_url", imgUrl.Bytes())
				parts = append(parts, part.Bytes())
			case "tool_use":
				toolUses = append(toolUses, block)
			case "tool_result":
				rc := ""
				contentBlockRaw, _ := bObj.Get("content")
				if contentBlockRaw != nil {
					if rcStr, err := jsonedit.ParseStringOrArray(contentBlockRaw); err == nil {
						rc = rcStr
					} else {
						var v interface{}
						json.Unmarshal(contentBlockRaw, &v)
						b, _ := json.Marshal(v)
						rc = string(b)
					}
				}
				toolUseID, _ := bObj.Str("tool_use_id")
				if toolUseID == "" {
					toolUseID, _ = bObj.Str("id")
				}
				toolMsg := jsonedit.NewObj()
				toolMsg.Set("role", "tool")
				toolMsg.Set("tool_call_id", toolUseID)
				toolMsg.Set("content", rc)
				oaiMsgList = append(oaiMsgList, toolMsg.Bytes())
			}
		}

		if role == "user" {
			if len(parts) > 0 {
				allText := true
				for _, p := range parts {
					pObj, _ := jsonedit.Parse(p)
					if pType, _ := pObj.Str("type"); pType != "text" {
						allText = false
						break
					}
				}
				msg := jsonedit.NewObj()
				msg.Set("role", "user")
				if allText && len(parts) == 1 {
					pObj, _ := jsonedit.Parse(parts[0])
					text, _ := pObj.Str("text")
					msg.Set("content", text)
				} else {
					msg.SetRaw("content", json.RawMessage("["+joinRawMessages(parts)+"]"))
				}
				oaiMsgList = append(oaiMsgList, msg.Bytes())
			}
		} else if role == "assistant" {
			msg := jsonedit.NewObj()
			msg.Set("role", "assistant")
			if len(parts) > 0 {
				if len(parts) == 1 {
					pObj, _ := jsonedit.Parse(parts[0])
					if pType, _ := pObj.Str("type"); pType == "text" {
						text, _ := pObj.Str("text")
						msg.Set("content", text)
					} else {
						msg.SetRaw("content", parts[0])
					}
				} else {
					msg.SetRaw("content", json.RawMessage("["+joinRawMessages(parts)+"]"))
				}
			} else {
				if len(toolUses) > 0 {
					msg.Set("content", nil)
				} else {
					msg.Set("content", "")
				}
			}
			if len(toolUses) > 0 {
				var toolCalls []json.RawMessage
				for _, tu := range toolUses {
					tuObj, _ := jsonedit.Parse(tu)
					tc := jsonedit.NewObj()
					id, _ := tuObj.Str("id")
					if id == "" {
						id = fmt.Sprintf("toolu_%d", time.Now().UnixMilli())
					}
					tc.Set("id", id)
					tc.Set("type", "function")
					fn := jsonedit.NewObj()
					name, _ := tuObj.Str("name")
					fn.Set("name", name)
					inputRaw, _ := tuObj.Get("input")
					if inputRaw != nil {
						var argsStr string
						if inputStr, err := jsonedit.ParseStringOrArray(inputRaw); err == nil {
							argsStr = inputStr
						} else {
							var v interface{}
							json.Unmarshal(inputRaw, &v)
							b, _ := json.Marshal(v)
							argsStr = string(b)
						}
						fn.Set("arguments", argsStr)
					} else {
						fn.Set("arguments", "{}")
					}
					tc.SetRaw("function", fn.Bytes())
					toolCalls = append(toolCalls, tc.Bytes())
				}
				msg.SetRaw("tool_calls", json.RawMessage("["+joinRawMessages(toolCalls)+"]"))
				if msg.Has("content") {
					contentRaw, _ := msg.Get("content")
					if contentRaw != nil && (string(contentRaw) == "null" || string(contentRaw) == `""`) {
						msg.Set("content", nil)
					}
				}
			}
			if len(reasoningParts) > 0 {
				msg.Set("reasoning_content", joinWithNewline(reasoningParts))
			}
			// Skip empty assistant shells
			hasContent := msg.Has("content") && msg.Len() > 1
			hasReasoning := msg.Has("reasoning_content")
			hasTools := msg.Has("tool_calls")
			if hasContent || hasReasoning || hasTools {
				oaiMsgList = append(oaiMsgList, msg.Bytes())
			}
		}
	}

	// Set messages array
	oai.SetRaw("messages", json.RawMessage("["+joinRawMessages(oaiMsgList)+"]"))

	// max_tokens (only if explicitly sent)
	if mtRaw, ok := obj.Get("max_tokens"); ok {
		var mt int64
		if err := json.Unmarshal(mtRaw, &mt); err == nil {
			oai.Set("max_tokens", mt)
		}
	}

	// Forward other params verbatim
	paramMap := []struct{ src, dst string }{
		{"temperature", "temperature"}, {"top_p", "top_p"}, {"top_k", "top_k"},
		{"stop_sequences", "stop"}, {"seed", "seed"}, {"parallel_tool_calls", "parallel_tool_calls"},
		{"frequency_penalty", "frequency_penalty"}, {"presence_penalty", "presence_penalty"},
		{"logit_bias", "logit_bias"}, {"logprobs", "logprobs"}, {"top_logprobs", "top_logprobs"},
		{"response_format", "response_format"}, {"service_tier", "service_tier"}, {"user", "user"},
		{"metadata", "metadata"}, {"chat_template_kwargs", "chat_template_kwargs"},
		{"reasoning_effort", "reasoning_effort"}, {"reasoning_budget", "reasoning_budget"},
	}
	for _, p := range paramMap {
		if raw, ok := obj.Get(p.src); ok && raw != nil && string(raw) != "null" {
			oai.SetRaw(p.dst, raw)
		}
	}

	// Stream
	if stream, ok := obj.Bool("stream"); ok && stream {
		oai.Set("stream", true)
	}

	// Tools - replicate Python's sanitize_anthropic_tools behavior (anthropic_compat.py:200-213)
	// Drop tools with missing/invalid input_schema, and drop search tools (type starting with "tool_search_tool_")
	if toolsRaw, ok := obj.Get("tools"); ok && toolsRaw != nil {
		toolsObj, err := jsonedit.Parse(toolsRaw)
		if err == nil {
			if toolsArr, ok := toolsObj.Arr(""); ok && len(toolsArr) > 0 {
				var oaiTools []json.RawMessage
				for _, t := range toolsArr {
					tObj, err := jsonedit.Parse(t)
					if err != nil {
						continue
					}
					// Drop search tools (Python: type_val.startswith('tool_search_tool_'))
					if typeVal, ok := tObj.Str("type"); ok && strings.HasPrefix(typeVal, "tool_search_tool_") {
						continue
					}
					// Handle both Anthropic native {name, description, input_schema} and OpenAI nested {type, function:{...}}
					var name, desc string
					var params json.RawMessage
					if fnRaw, ok := tObj.Get("function"); ok {
						fnObj, _ := jsonedit.Parse(fnRaw)
						name, _ = fnObj.Str("name")
						desc, _ = fnObj.Str("description")
						paramsRaw, _ := fnObj.Get("parameters")
						if paramsRaw == nil {
							paramsRaw, _ = fnObj.Get("input_schema")
						}
						params = paramsRaw
					} else {
						name, _ = tObj.Str("name")
						desc, _ = tObj.Str("description")
						paramsRaw, _ := tObj.Get("input_schema")
						if paramsRaw == nil {
							paramsRaw, _ = tObj.Get("parameters")
						}
						params = paramsRaw
					}
					// Python's sanitize_anthropic_tools doesn't explicitly check input_schema here,
					// but validate_anthropic_request does (anthropic_compat.py:238-239).
					// However, we should drop tools with missing/invalid input_schema to match Python behavior.
					if name == "" {
						continue
					}
					// Validate input_schema is present and is an object (matching Python validation)
					if params == nil || len(params) == 0 {
						continue // Drop tool with missing input_schema
					}
					var paramsObj *jsonedit.Obj
					if params != nil {
						paramsObj, _ = jsonedit.Parse(params)
					}
					if paramsObj == nil || paramsObj.Len() == 0 {
						continue // Drop tool with invalid/empty input_schema
					}
					oaiTool := jsonedit.NewObj()
					oaiTool.Set("type", "function")
					fn := jsonedit.NewObj()
					fn.Set("name", name)
					fn.Set("description", desc)
					fn.SetRaw("parameters", params)
					if strictRaw, ok := tObj.Get("strict"); ok {
						fn.SetRaw("strict", strictRaw)
					}
					oaiTool.SetRaw("function", fn.Bytes())
					oaiTools = append(oaiTools, oaiTool.Bytes())
				}
				if len(oaiTools) > 0 {
					oai.SetRaw("tools", json.RawMessage("["+joinRawMessages(oaiTools)+"]"))
				}
			}
		}
	}

	// Tool choice - replicate Python's handling (anthropic_compat.py:515-533, responses_compat.py:513-523)
	// Python handles dict with type='tool' and nested function object: tc.get('name') OR tc.get('function', {}).get('name')
	if tcRaw, ok := obj.Get("tool_choice"); ok && tcRaw != nil {
		tcObj, err := jsonedit.Parse(tcRaw)
		if err == nil {
			if tcType, ok := tcObj.Str("type"); ok {
				switch tcType {
				case "auto":
					oai.Set("tool_choice", "auto")
				case "any":
					oai.Set("tool_choice", "required")
				case "none":
					oai.Set("tool_choice", "none")
				case "tool":
					tc := jsonedit.NewObj()
					tc.Set("type", "function")
					fn := jsonedit.NewObj()
					// Python: tc.get('name') OR tc.get('function', {}).get('name')
					name, _ := tcObj.Str("name")
					if name == "" {
						if fnObj, ok := tcObj.Obj("function"); ok {
							name, _ = fnObj.Str("name")
						}
					}
					fn.Set("name", name)
					tc.SetRaw("function", fn.Bytes())
					oai.SetRaw("tool_choice", tc.Bytes())
				}
			} else if tcStr, ok := tcObj.Str(""); ok {
				switch tcStr {
				case "auto":
					oai.Set("tool_choice", "auto")
				case "any":
					oai.Set("tool_choice", "required")
				case "none":
					oai.Set("tool_choice", "none")
				}
			}
		}
	}

	// extra_body and nvext
	if ebRaw, ok := obj.Get("extra_body"); ok && ebRaw != nil {
		oai.SetRaw("extra_body", ebRaw)
	}
	if nvRaw, ok := obj.Get("nvext"); ok && nvRaw != nil {
		oai.SetRaw("nvext", nvRaw)
	}

	return oai.Bytes(), nil
}

// extractOpenAIError checks if the translated body contains an OpenAI-shaped error.
func extractOpenAIError(body []byte) string {
	var obj map[string]interface{}
	if err := json.Unmarshal(body, &obj); err != nil {
		return ""
	}
	if errMap, ok := obj["error"].(map[string]interface{}); ok {
		msg := ""
		if m, ok := errMap["message"].(string); ok {
			msg = m
		}
		errType := "invalid_request_error"
		if t, ok := errMap["type"].(string); ok {
			errType = t
		}
		return fmt.Sprintf(`{"error":{"message":"%s","type":"%s"}}`, msg, errType)
	}
	return ""
}

// dummy function to force parse
func _dummy() {}

// CountTokens handles POST /v1/messages/count_tokens.
// Python only validates JSON parsing, then calls estimate_input_tokens on any dict.
// For non-object JSON, Python returns 1 token (minimum).
func (h *Handler) CountTokens(w *httpx.Writer, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil || len(body) == 0 {
		h.writeError(w, 400, `{"error":{"message":"empty request body","type":"invalid_request_error"}}`)
		return
	}

	obj, err := jsonedit.Parse(body)
	if err != nil {
		// Python accepts any valid JSON dict, but jsonedit.Parse returns ErrNotObject for non-objects.
		// For non-object JSON (array, string, number, etc.), return 1 token minimum.
		// Check if it's valid JSON at all.
		var v interface{}
		if json.Unmarshal(body, &v) != nil {
			h.writeError(w, 400, `{"error":{"message":"Invalid JSON","type":"invalid_request_error"}}`)
			return
		}
		// Valid JSON but not an object - Python returns 1
		respObj, _ := jsonedit.Parse([]byte(`{"input_tokens":1}`))
		h.writeJSON(w, http.StatusOK, nil, respObj)
		return
	}

	// Python only validates JSON parsing, no structural validation (NVIDIA-023)
	// Local token estimation (TRANSLATIONS-031)
	tokens := estimateInputTokens(obj)

	// Return Anthropic count_tokens response format
	respObj, _ := jsonedit.Parse([]byte(fmt.Sprintf(`{"input_tokens":%d}`, tokens)))
	h.writeJSON(w, http.StatusOK, nil, respObj)
}

func (h *Handler) handleStreamingResponse(w *httpx.Writer, res *proxy.Result, reqObj *jsonedit.Obj, modelID string) {
	inputTokens := estimateInputTokens(reqObj)
	requestID := ""
	if reqIDRaw, ok := reqObj.Get("request_id"); ok && reqIDRaw != nil {
		if s, err := jsonedit.Parse(reqIDRaw); err == nil {
			if str, ok := s.Str(""); ok {
				requestID = str
			}
		}
	} else if h.deps.Env != nil {
		requestID = h.deps.Env("x-request-id")
	}

	expectThinking := false
	if thinkingRaw, ok := reqObj.Get("thinking"); ok && thinkingRaw != nil {
		thinkingObj, err := jsonedit.Parse(thinkingRaw)
		if err == nil {
			if typ, ok := thinkingObj.Str("type"); ok && typ == "enabled" {
				expectThinking = true
			}
		}
	}
	if reqObj.Has("extended_thinking") {
		expectThinking = true
	}

	tx := msgstream.NewChatToAnthropic(msgstream.Options{
		Style:             msgstream.StyleNvidia,
		Model:             modelID,
		RequestID:         requestID,
		InputTokens:       int64(inputTokens),
		ExpectThinking:    expectThinking,
		SyntheticThinking: h.deps.Env("WRAPPER_SYNTHETIC_THINKING") == "1",
		Clock:             msgstream.Clock{},
	})

	opts := pump.Opts{
		Heartbeat: pump.HeartbeatBoundary,
	}
	if hb := h.deps.Env("HEARTBEAT_INTERVAL_MS"); hb != "" {
		if ms, err := parseInt(hb); err == nil {
			opts.Interval = time.Duration(ms) * time.Millisecond
		}
	}

	proxy.WriteResult(w, res, nil, true, tx, opts)
}

func (h *Handler) handleNonStreamingResponse(w *httpx.Writer, res *proxy.Result, modelID string) {
	resBytes, err := readAll(res.Body)
	if err != nil {
		h.writeError(w, 500, `{"error":{"message":"failed to read response","type":"server_error"}}`)
		return
	}
	res.Body.Close()

	// Parse the OpenAI response
	oaiResp, err := jsonedit.Parse(resBytes)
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
		// Fallback to shared normalizer
		normObj := messages.NormalizeUpstreamError(res.Status, resBytes)
		h.writeJSON(w, res.Status, res.Header, normObj)
		return
	}

	// Translate to Anthropic format using shared package
	anthroResp := messages.OpenAIToAnthropicResponse(oaiResp, modelID, "")

	// Write translated response
	h.writeJSON(w, res.Status, res.Header, anthroResp)
}

// writeError writes an error response using proxy.WriteResultSimple with a Reply.
// This avoids direct WriteHeader calls (archlint R4).
func (h *Handler) writeError(w *httpx.Writer, status int, body string) {
	rep := &proxy.Reply{
		Status: status,
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   []byte(body),
	}
	proxy.WriteResultSimple(w, nil, rep)
}

// writeJSON writes a JSON response using proxy.WriteResultSimple.
func (h *Handler) writeJSON(w *httpx.Writer, status int, header http.Header, obj *jsonedit.Obj) {
	res := &proxy.Result{
		Status: status,
		Header: header,
		Body:   io.NopCloser(&bytesReader{data: obj.Bytes()}), // We need a reader
	}
	// For non-streaming, we can use WriteResultSimple with a constructed Result
	// But simpler: use the Writer directly since we're not in a streaming context
	// and the body is already in memory. We need to avoid WriteHeader per R4.
	// Use a temporary Result with the body.
	res.Body = io.NopCloser(&bytesReader{data: obj.Bytes()})
	proxy.WriteResultSimple(w, res, nil)
}

// writeRaw writes a raw body response.
func (h *Handler) writeRaw(w *httpx.Writer, status int, header http.Header, body []byte) {
	res := &proxy.Result{
		Status: status,
		Header: header,
		Body:   io.NopCloser(&bytesReader{data: body}),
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

func parseInt(s string) (int, error) {
	var v int
	_, err := fmt.Sscanf(s, "%d", &v)
	return v, err
}

// validateMessagesRequest validates the Anthropic Messages request structure.
// Uses jsonedit.Obj for all parsing (archlint R2).
func validateMessagesRequest(obj *jsonedit.Obj) error {
	if !obj.Has("messages") {
		return fmt.Errorf("messages must be an array")
	}
	msgsRaw, ok := obj.Get("messages")
	if !ok {
		return fmt.Errorf("messages must be an array")
	}
	// Parse messages as array directly using json.Unmarshal since jsonedit.Parse expects object at top level
	var msgsArr []json.RawMessage
	if err := json.Unmarshal(msgsRaw, &msgsArr); err != nil {
		return fmt.Errorf("messages must be an array")
	}

	// Validate model if present
	if obj.Has("model") {
		_, ok := obj.Str("model")
		if !ok {
			return fmt.Errorf("model must be a string")
		}
	}

	// Validate thinking/output_config
	for _, field := range []string{"thinking", "output_config"} {
		if obj.Has(field) {
			vRaw, ok := obj.Get(field)
			if !ok {
				return fmt.Errorf("%s must be an object", field)
			}
			vObj, err := jsonedit.Parse(vRaw)
			if err != nil {
				return fmt.Errorf("%s must be an object", field)
			}
			if vObj.Len() == 0 && string(vRaw) != "{}" {
				return fmt.Errorf("%s must be an object", field)
			}
		}
	}

	// Validate tools
	if obj.Has("tools") {
		toolsRaw, ok := obj.Get("tools")
		if !ok {
			return fmt.Errorf("tools must be an array")
		}
		// Parse tools as array directly using json.Unmarshal since jsonedit.Parse expects object at top level
		var toolsArr []json.RawMessage
		if err := json.Unmarshal(toolsRaw, &toolsArr); err != nil {
			return fmt.Errorf("tools must be an array")
		}
		for i, t := range toolsArr {
			tObj, err := jsonedit.Parse(t)
			if err != nil {
				return fmt.Errorf("tools[%d] must be an object", i)
			}
			if !tObj.Has("input_schema") {
				return fmt.Errorf("tools[%d].input_schema must be an object", i)
			}
			schemaRaw, _ := tObj.Get("input_schema")
			schemaObj, err := jsonedit.Parse(schemaRaw)
			if err != nil || schemaObj == nil || schemaObj.Len() == 0 {
				return fmt.Errorf("tools[%d].input_schema must be an object", i)
			}
			if name, ok := tObj.Str("name"); !ok || name == "" {
				return fmt.Errorf("tools[%d].name must be a non-empty string", i)
			}
		}
	}

	// Validate messages content
	for i, m := range msgsArr {
		mObj, err := jsonedit.Parse(m)
		if err != nil {
			return fmt.Errorf("messages[%d] must be an object", i)
		}
		// Check if role exists and is a string
		roleRaw, hasRole := mObj.Get("role")
		if hasRole {
			if roleRaw == nil || len(roleRaw) == 4 && string(roleRaw) == "null" {
				// role is null, skip validation (Python allows None)
			} else {
				role, ok := mObj.Str("role")
				if !ok {
					return fmt.Errorf("messages[%d].role must be a string", i)
				}
				if role != "" && !isValidRole(role) {
					return fmt.Errorf("messages[%d].role must be a string", i)
				}
			}
		}
		if contentRaw, ok := mObj.Get("content"); ok && contentRaw != nil {
			if err := validateContent(contentRaw, fmt.Sprintf("messages[%d].content", i), false); err != nil {
				return err
			}
		}
	}

	// Validate system content
	if sysRaw, ok := obj.Get("system"); ok && sysRaw != nil {
		if err := validateContent(sysRaw, "system", false); err != nil {
			return err
		}
	}

	return nil
}

// validateContent validates content blocks using jsonedit.Obj.
func validateContent(raw json.RawMessage, path string, toolResult bool) error {
	if toolResult && len(raw) == 0 {
		return nil
	}
	if len(raw) == 0 {
		return nil
	}

	// Check if it's a string
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return nil // string is valid
	}

	// Check if it's an array
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		return fmt.Errorf("%s must be a string or array of content blocks", path)
	}

	for i, block := range arr {
		bObj, err := jsonedit.Parse(block)
		if err != nil {
			return fmt.Errorf("%s[%d] must be an object", path, i)
		}
		kind, ok := bObj.Str("type")
		if !ok {
			return fmt.Errorf("%s[%d].type is required", path, i)
		}

		switch kind {
		case "text", "thinking":
			field := "text"
			if kind == "thinking" {
				field = "thinking"
			}
			if _, ok := bObj.Get(field); !ok {
				return fmt.Errorf("%s[%d].%s must be a string", path, i, field)
			}
			if _, ok := bObj.Str(field); !ok {
				return fmt.Errorf("%s[%d].%s must be a string", path, i, field)
			}
		case "image":
			srcRaw, ok := bObj.Get("source")
			if !ok {
				return fmt.Errorf("%s[%d].source must be an object", path, i)
			}
			srcObj, err := jsonedit.Parse(srcRaw)
			if err != nil {
				return fmt.Errorf("%s[%d].source must be an object", path, i)
			}
			for _, field := range []string{"type", "url", "data", "media_type"} {
				if _, ok := srcObj.Get(field); ok {
					if _, ok := srcObj.Str(field); !ok {
						return fmt.Errorf("%s[%d].source.%s must be a string", path, i, field)
					}
				}
			}
		case "tool_use":
			for _, field := range []string{"id", "name"} {
				if _, ok := bObj.Get(field); !ok {
					return fmt.Errorf("%s[%d].%s must be a non-empty string", path, i, field)
				}
				if val, ok := bObj.Str(field); !ok || val == "" {
					return fmt.Errorf("%s[%d].%s must be a non-empty string", path, i, field)
				}
			}
			if _, ok := bObj.Get("input"); ok {
				// input must be object - validated at translation time
			}
		case "tool_result":
			if _, ok := bObj.Get("tool_use_id"); !ok {
				return fmt.Errorf("%s[%d].tool_use_id must be a non-empty string", path, i)
			}
			if toolUseID, ok := bObj.Str("tool_use_id"); !ok || toolUseID == "" {
				return fmt.Errorf("%s[%d].tool_use_id must be a non-empty string", path, i)
			}
			if contentRaw, ok := bObj.Get("content"); ok {
				if err := validateContent(contentRaw, fmt.Sprintf("%s[%d].content", path, i), true); err != nil {
					return err
				}
			}
		default:
			// Unknown block types are allowed but passed through
		}
	}
	return nil
}

func isValidRole(role string) bool {
	switch role {
	case "user", "assistant", "tool", "system", "developer":
		return true
	default:
		return false
	}
}

func isStringOrArray(raw json.RawMessage) bool {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return true
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err == nil {
		return true
	}
	return false
}

func estimateInputTokens(obj *jsonedit.Obj) int {
	// Matches Python's estimate_input_tokens in anthropic_compat.py
	chars := 0

	// System
	if sysRaw, ok := obj.Get("system"); ok && sysRaw != nil {
		chars += flattenTextChars(sysRaw)
	}

	// Messages
	if msgsRaw, ok := obj.Get("messages"); ok && msgsRaw != nil {
		// Parse messages as array directly using json.Unmarshal
		var msgsArr []json.RawMessage
		if err := json.Unmarshal(msgsRaw, &msgsArr); err == nil {
			for _, m := range msgsArr {
				mObj, err := jsonedit.Parse(m)
				if err == nil {
					if content, ok := mObj.Get("content"); ok {
						chars += flattenTextChars(content)
					}
				}
			}
		}
	}

	// Tools
	if toolsRaw, ok := obj.Get("tools"); ok && toolsRaw != nil {
		// Parse tools as array directly using json.Unmarshal
		var toolsArr []json.RawMessage
		if err := json.Unmarshal(toolsRaw, &toolsArr); err == nil {
			for _, t := range toolsArr {
				tObj, err := jsonedit.Parse(t)
				if err == nil {
					if name, ok := tObj.Get("name"); ok {
						var n string
						json.Unmarshal(name, &n)
						chars += len(n)
					}
					if desc, ok := tObj.Get("description"); ok {
						var d string
						json.Unmarshal(desc, &d)
						chars += len(d)
					}
					if schema, ok := tObj.Get("input_schema"); ok {
						chars += len(string(schema))
					}
				}
			}
		}
	}

	if chars == 0 {
		return 1
	}
	return (chars + 3) / 4
}

func flattenTextChars(raw json.RawMessage) int {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return len(s)
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err == nil {
		chars := 0
		for _, block := range arr {
			bObj, err := jsonedit.Parse(block)
			if err != nil {
				continue
			}
			kind, _ := bObj.Str("type")
			if kind == "text" {
				if t, ok := bObj.Get("text"); ok {
					var val string
					json.Unmarshal(t, &val)
					chars += len(val)
				}
			} else if kind == "thinking" {
				if t, ok := bObj.Get("thinking"); ok {
					var val string
					json.Unmarshal(t, &val)
					chars += len(val)
				}
			} else if kind == "tool_use" {
				if n, ok := bObj.Get("name"); ok {
					var val string
					json.Unmarshal(n, &val)
					chars += len(val)
				}
				if inp, ok := bObj.Get("input"); ok {
					chars += len(string(inp))
				}
			} else if kind == "tool_result" {
				if c, ok := bObj.Get("content"); ok {
					chars += flattenTextChars(c)
				}
			} else if kind == "image" {
				chars += 1600 * 4 // 1600 tokens * 4 chars/token
			}
		}
		return chars
	}
	return 0
}

// Helper functions for jsonedit.Obj string/array parsing
// These should ideally be in jsonedit package, but we keep them here for now.

func jsoneditParseStringOrArray(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, true
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err == nil {
		// Flatten array of text blocks
		var parts []string
		for _, block := range arr {
			bObj, err := jsonedit.Parse(block)
			if err != nil {
				continue
			}
			kind, _ := bObj.Str("type")
			if kind == "text" || kind == "input_text" || kind == "output_text" {
				if text, ok := bObj.Str("text"); ok {
					parts = append(parts, text)
				}
			} else if kind == "thinking" {
				if thinking, ok := bObj.Str("thinking"); ok {
					parts = append(parts, thinking)
				}
			}
		}
		return joinWithDoubleNewline(parts), true
	}
	return "", false
}

// Add these methods to jsonedit.Obj locally since we can't modify the package
// In practice, these should be added to the jsonedit package

func joinWithDoubleNewline(parts []string) string {
	result := ""
	for i, p := range parts {
		if i > 0 {
			result += "\n\n"
		}
		result += p
	}
	return result
}

func joinWithNewline(parts []string) string {
	result := ""
	for i, p := range parts {
		if i > 0 {
			result += "\n"
		}
		result += p
	}
	return result
}

func joinRawMessages(parts []json.RawMessage) string {
	if len(parts) == 0 {
		return ""
	}
	result := string(parts[0])
	for i := 1; i < len(parts); i++ {
		result += "," + string(parts[i])
	}
	return result
}
