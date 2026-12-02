// Parity: common/translations/shared.py:555-757 | TRANSLATIONS-012, TRANSLATIONS-013, TRANSLATIONS-029, CONTRACT-053
package messages

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// uuidHex12 is uuid.uuid4().hex[:12].
func uuidHex12() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%012x", nowMillis()&0xffffffffffff)
	}
	return hex.EncodeToString(b[:])
}

var anthropicToOpenAIFinish = map[string]string{
	"end_turn": "stop", "stop_sequence": "stop", "max_tokens": "length", "tool_use": "tool_calls", "refusal": "content_filter",
}

var openAIToAnthropicFinish = map[string]string{
	"stop": "end_turn", "length": "max_tokens", "tool_calls": "tool_use", "content_filter": "refusal",
}

// AnthropicToOpenAIResponseJSON applies AnthropicToOpenAIResponse to a response body: a body whose top level is not an
// object is returned unchanged (anthropic_to_openai_response returns non-dicts as-is); invalid JSON is an error.
func AnthropicToOpenAIResponseJSON(body []byte, requestModel string) ([]byte, error) {
	o, err := jsonedit.Parse(body)
	if err != nil {
		if errors.Is(err, jsonedit.ErrNotObject) {
			return body, nil
		}
		return nil, err
	}
	return AnthropicToOpenAIResponse(o, requestModel).Bytes(), nil
}

// OpenAIToAnthropicResponseJSON is the byte-level OpenAIToAnthropicResponse with the same non-object pass-through.
func OpenAIToAnthropicResponseJSON(body []byte, model, requestID string) ([]byte, error) {
	o, err := jsonedit.Parse(body)
	if err != nil {
		if errors.Is(err, jsonedit.ErrNotObject) {
			return body, nil
		}
		return nil, err
	}
	return OpenAIToAnthropicResponse(o, model, requestID).Bytes(), nil
}

// AnthropicToOpenAIResponse is anthropic_to_openai_response: an Anthropic Message becomes an OpenAI chat.completion.
// An object that already has "choices" is returned unchanged (idempotent). The id is wrapper-owned
// ("chatcmpl-<ms>-<12 hex>", never derived from the msg_ id); model = a.model or requestModel or ""; text blocks join,
// thinking/reasoning blocks accumulate into reasoning_content, tool_use becomes tool_calls (arguments =
// json.dumps(input) when not a string), every other block type is ignored; finish_reason maps
// end_turn/stop_sequence->stop, max_tokens->length, tool_use->tool_calls, refusal->content_filter, anything else
// "tool_calls" when calls exist else "stop"; usage is input/output/sum with cache tokens neither added nor surfaced.
// TRANSLATIONS-012.
func AnthropicToOpenAIResponse(a *jsonedit.Obj, requestModel string) *jsonedit.Obj {
	if a == nil || a.Has("choices") {
		return a
	}
	id := fmt.Sprintf("chatcmpl-%d-%s", nowMillis(), uuidHex12())
	var model raw = strRaw(requestModel)
	if m, ok := getTruthy(a, "model"); ok {
		model = m
	}
	var role raw = strRaw("assistant")
	if r, ok := a.Get("role"); ok {
		role = raw(r)
	}

	var texts, reasonings []string
	var toolCalls []raw
	if cb, ok := a.Get("content"); ok {
		switch kindOf(raw(cb)) {
		case kStr:
			s, _ := decodeStr(raw(cb))
			texts = append(texts, s)
		case kArr:
			els, _ := arrElems(raw(cb))
			for _, e := range els {
				b, ok := parseObj(e)
				if !ok {
					continue
				}
				switch {
				case getStrIs(b, "type", "text") && b.Has("text"):
					texts = append(texts, pyStr(rawOf(b, "text")))
				case (getStrIs(b, "type", "thinking") || getStrIs(b, "type", "reasoning")) && (b.Has("thinking") || b.Has("reasoning")):
					s := ""
					if v, ok := getTruthy(b, "thinking"); ok {
						s = pyStr(v)
					} else if v, ok := getTruthy(b, "reasoning"); ok {
						s = pyStr(v)
					}
					reasonings = append(reasonings, s)
				case getStrIs(b, "type", "tool_use"):
					var tcID raw = strRaw(fmt.Sprintf("call_%d", len(toolCalls)))
					if v, ok := getTruthy(b, "id"); ok {
						tcID = v
					}
					var name raw = strRaw("")
					if v, ok := getTruthy(b, "name"); ok {
						name = v
					}
					args := "{}"
					if in, ok := b.Get("input"); ok {
						if s, isStr := decodeStr(raw(in)); isStr {
							args = s
						} else if d, ok := pyJSONDumps(raw(in)); ok {
							args = d
						} else {
							args = pyStr(raw(in))
						}
					}
					fn := newObj("name", name, "arguments", args)
					toolCalls = append(toolCalls, newObj("id", tcID, "type", "function", "function", fn).Bytes())
				}
			}
		}
	}
	finalText := strings.Join(texts, "")
	finalReasoning := strings.Join(reasonings, "")

	finish := ""
	if sr, ok := a.Get("stop_reason"); ok {
		if s, isStr := decodeStr(raw(sr)); isStr {
			finish = anthropicToOpenAIFinish[s]
		}
	}
	if finish == "" {
		finish = "stop"
		if len(toolCalls) > 0 {
			finish = "tool_calls"
		}
	}

	msg := jsonedit.NewObj()
	msg.SetRaw("role", role)
	switch {
	case finalText != "":
		_ = msg.Set("content", finalText)
	case len(toolCalls) > 0:
		_ = msg.Set("content", nil)
	default:
		_ = msg.Set("content", "")
	}
	if finalReasoning != "" {
		_ = msg.Set("reasoning_content", finalReasoning)
	}
	if len(toolCalls) > 0 {
		msg.SetRaw("tool_calls", joinRaw(toolCalls))
	}

	usage := jsonedit.NewObj()
	if u, ok := a.Obj("usage"); ok {
		usage = u
	}
	inR, inOK := usage.Get("input_tokens")
	outR, outOK := usage.Get("output_tokens")
	inTok, outTok := numOf(raw(inR), inOK), numOf(raw(outR), outOK)
	usageOut := jsonedit.NewObj()
	usageOut.SetRaw("prompt_tokens", orZero(raw(inR), inOK))
	usageOut.SetRaw("completion_tokens", orZero(raw(outR), outOK))
	usageOut.SetRaw("total_tokens", sumRaw(inTok, outTok))

	choice := jsonedit.NewObj()
	_ = choice.Set("index", 0)
	_ = choice.Set("message", msg)
	_ = choice.Set("finish_reason", finish)

	out := jsonedit.NewObj()
	_ = out.Set("id", id)
	_ = out.Set("object", "chat.completion")
	_ = out.Set("created", nowSecond())
	out.SetRaw("model", model)
	out.SetRaw("choices", joinRaw([]raw{choice.Bytes()}))
	_ = out.Set("usage", usageOut)
	return out.Clone()
}

// orZero is `x or 0` for a raw value.
func orZero(r raw, present bool) raw {
	if present && truthy(r) {
		return r
	}
	return raw("0")
}

// OpenAIToAnthropicResponse is openai_to_anthropic_response: the shared non-stream chat.completion -> Anthropic Message
// converter. An object with type "message" and a "content" key is returned unchanged. Content order: (1) a thinking
// block (carrying ThinkingSignature) from reasoning_content/reasoning, or from start-anchored inline think extraction
// when no reasoning field exists (trailing stray closers are stripped otherwise); (2) non-empty text through the DSML
// parser (clean text block, then DSML tool_use blocks); (3) an empty text block when there is no text, reasoning or
// tool call; (4) tool_calls as tool_use blocks. stop_reason maps an explicit finish_reason authoritatively
// (stop->end_turn, length->max_tokens, tool_calls->tool_use, content_filter->refusal, anything else end_turn even when
// tool_use blocks exist) and infers tool_use only when finish_reason is absent/null. usage never subtracts cached tokens.
// id = requestID or o.id or "msg_<ms>", prefixed "msg_" unless it already starts with it. TRANSLATIONS-013, TRANSLATIONS-029.
func OpenAIToAnthropicResponse(o *jsonedit.Obj, model, requestID string) *jsonedit.Obj {
	if o == nil {
		return o
	}
	if getStrIs(o, "type", "message") && o.Has("content") {
		return o
	}
	choice := jsonedit.NewObj()
	if cr, ok := getTruthy(o, "choices"); ok {
		if els, isArr := arrElems(cr); isArr && len(els) > 0 {
			if c, ok := parseObj(els[0]); ok {
				choice = c
			}
		}
	}
	msg := jsonedit.NewObj()
	if m, ok := getTruthy(choice, "message"); ok {
		if mo, ok := parseObj(m); ok {
			msg = mo
		}
	}

	var content []raw
	reasoningTruthy := false
	reasoningRaw, hasReasoning := getTruthy(msg, "reasoning_content")
	if !hasReasoning {
		reasoningRaw, hasReasoning = getTruthy(msg, "reasoning")
	}
	if hasReasoning {
		reasoningTruthy = true
		if s, isStr := decodeStr(reasoningRaw); isStr {
			content = append(content, newObj("type", "thinking", "thinking", s, "signature", SignatureValue).Bytes())
		}
	}
	rawText := raw(`""`)
	if t, ok := getTruthy(msg, "content"); ok {
		rawText = t
	}
	if s, isStr := decodeStr(rawText); isStr {
		if !reasoningTruthy {
			inline, rest := ExtractInlineThinking(s)
			s = rest
			if inline != "" {
				reasoningTruthy = true
				content = append(content, newObj("type", "thinking", "thinking", inline, "signature", SignatureValue).Bytes())
			}
		} else {
			s = StripTrailingThinkTags(s)
		}
		rawText = strRaw(s)
	}

	if truthy(rawText) {
		if s, isStr := decodeStr(rawText); isStr {
			clean, tools := ParseDSMLFromText(s)
			if clean != "" {
				content = append(content, newObj("type", "text", "text", clean).Bytes())
			}
			for _, t := range tools {
				content = append(content, t.Bytes())
			}
		} else {
			// Non-string truthy content (an unconverted parts list) is not normalised; Python passes the object through.
			s := pyStr(rawText)
			clean, tools := ParseDSMLFromText(s)
			if len(tools) == 0 && clean == s {
				content = append(content, newObj("type", "text", "text", rawText).Bytes())
			} else {
				if clean != "" {
					content = append(content, newObj("type", "text", "text", clean).Bytes())
				}
				for _, t := range tools {
					content = append(content, t.Bytes())
				}
			}
		}
	} else if !reasoningTruthy {
		if _, ok := getTruthy(msg, "tool_calls"); !ok {
			content = append(content, newObj("type", "text", "text", "").Bytes())
		}
	}

	hasToolUse := len(content) > 0 && func() bool {
		for _, c := range content {
			if co, ok := parseObj(c); ok && getStrIs(co, "type", "tool_use") {
				return true
			}
		}
		return false
	}()
	if tcr, ok := getTruthy(msg, "tool_calls"); ok {
		tcs, _ := arrElems(tcr)
		for _, t := range tcs {
			tc, ok := parseObj(t)
			if !ok {
				continue
			}
			fn := jsonedit.NewObj()
			if f, ok := getTruthy(tc, "function"); ok {
				if fo, ok := parseObj(f); ok {
					fn = fo
				}
			}
			args := strRaw("{}")
			if a, ok := getTruthy(fn, "arguments"); ok {
				args = a
			}
			var input raw
			switch {
			case kindOf(args) == kObj:
				input = compactRaw(args)
			case kindOf(args) == kStr:
				s, _ := decodeStr(args)
				if parsed, ok := pyLoads(s); ok {
					input = compactRaw(parsed)
				} else {
					input = newObj("raw", s).Bytes()
				}
			default:
				input = newObj("raw", pyStr(args)).Bytes()
			}
			var id raw = strRaw(fmt.Sprintf("toolu_%d", nowMillis()))
			if v, ok := getTruthy(tc, "id"); ok {
				id = v
			}
			var name raw = strRaw("")
			if v, ok := getTruthy(fn, "name"); ok {
				name = v
			}
			tu := jsonedit.NewObj()
			_ = tu.Set("type", "tool_use")
			_ = tu.Set("id", id)
			_ = tu.Set("name", name)
			tu.SetRaw("input", input)
			content = append(content, tu.Bytes())
			hasToolUse = true
		}
	}

	stop := "end_turn"
	if fr, ok := getNotNull(choice, "finish_reason"); ok {
		// An explicit upstream finish_reason is authoritative even when the turn contains tool_use blocks.
		if s, isStr := decodeStr(fr); isStr {
			if m, ok := openAIToAnthropicFinish[s]; ok {
				stop = m
			}
		}
	} else if hasToolUse {
		stop = "tool_use"
	}

	usage := jsonedit.NewObj()
	if u, ok := getTruthy(o, "usage"); ok {
		if uo, ok := parseObj(u); ok {
			usage = uo
		}
	}
	promptTok := raw("0")
	if v, ok := getTruthy(usage, "prompt_tokens"); ok {
		promptTok = v
	} else if v, ok := getTruthy(usage, "input_tokens"); ok {
		promptTok = v
	}
	compTok := raw("0")
	if v, ok := getTruthy(usage, "completion_tokens"); ok {
		compTok = v
	} else if v, ok := getTruthy(usage, "output_tokens"); ok {
		compTok = v
	}
	cached := raw("0")
	if d, ok := getTruthy(usage, "prompt_tokens_details"); ok {
		if do, ok := parseObj(d); ok {
			if c, ok := do.Get("cached_tokens"); ok {
				cached = raw(c)
			}
		}
	}

	var resModel raw = strRaw(model)
	if m, ok := getTruthy(o, "model"); ok {
		resModel = m
	}
	resID := requestID
	if resID == "" {
		if v, ok := getTruthy(o, "id"); ok {
			resID = pyStr(v)
		} else {
			resID = fmt.Sprintf("msg_%d", nowMillis())
		}
	}
	if !strings.HasPrefix(resID, "msg_") {
		resID = "msg_" + resID
	}

	us := jsonedit.NewObj()
	us.SetRaw("input_tokens", promptTok)
	us.SetRaw("output_tokens", compTok)
	_ = us.Set("cache_creation_input_tokens", 0)
	us.SetRaw("cache_read_input_tokens", cached)

	out := jsonedit.NewObj()
	_ = out.Set("id", resID)
	_ = out.Set("type", "message")
	_ = out.Set("role", "assistant")
	out.SetRaw("model", resModel)
	out.SetRaw("content", joinRaw(content))
	_ = out.Set("stop_reason", stop)
	_ = out.Set("stop_sequence", nil)
	_ = out.Set("usage", us)
	return out.Clone()
}
