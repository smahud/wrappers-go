// Parity: common/translations/shared.py:878-1146 | TRANSLATIONS-007, TRANSLATIONS-008, TRANSLATIONS-009, TRANSLATIONS-010, TRANSLATIONS-011
package messages

import (
	"fmt"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// DefaultMaxTokens is the Anthropic max_tokens the converter injects when the chat request has none (the Messages API
// hard-requires it). max_completion_tokens is deliberately not mapped. TRANSLATIONS-010.
const DefaultMaxTokens = 8192

// content kinds of a converted OpenAI content value.
const (
	cNone  byte = iota // Python None
	cStr               // str
	cList              // list of Anthropic blocks
	cOther             // a non-str scalar/object that Python passes through untouched (text part with a non-str text)
)

// content is _openai_content_to_anthropic's result.
type content struct {
	kind   byte
	s      string
	other  raw
	blocks []raw
}

type block struct {
	bytes   raw
	isText  bool
	textRaw raw
}

func newObj(kv ...any) *jsonedit.Obj {
	o := jsonedit.NewObj()
	for i := 0; i+1 < len(kv); i += 2 {
		_ = o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

func textBlock(textRaw raw) block {
	o := newObj("type", "text", "text", textRaw)
	return block{bytes: o.Bytes(), isText: true, textRaw: textRaw}
}

// openAIContentToAnthropic is _openai_content_to_anthropic: None stays None, str stays str, a non-list scalar becomes
// str(content), list parts become text / base64 image blocks (http(s) image URLs become a "[image: url]" text block,
// unknown part types keep only their truthy text). No blocks -> None; exactly one text block -> its text; else the
// block list. TRANSLATIONS-009.
func openAIContentToAnthropic(r raw, present bool) content {
	if !present || kindOf(r) == kNull {
		return content{kind: cNone}
	}
	switch kindOf(r) {
	case kStr:
		s, _ := decodeStr(r)
		return content{kind: cStr, s: s}
	case kArr:
	default:
		return content{kind: cStr, s: pyStr(r)}
	}
	parts, _ := arrElems(r)
	var blocks []block
	for _, pr := range parts {
		part, ok := parseObj(pr)
		if !ok {
			continue
		}
		switch {
		case getStrIs(part, "type", "text"):
			if t, ok := part.Get("text"); ok && truthy(raw(t)) {
				blocks = append(blocks, textBlock(raw(t)))
			}
		case getStrIs(part, "type", "image_url"):
			var url raw
			iu, has := part.Get("image_url")
			if io, ok := parseObj(raw(iu)); has && ok {
				if u, ok := io.Get("url"); ok {
					url = raw(u)
				} else {
					url = strRaw("")
				}
			} else if has {
				url = raw(iu)
			} else {
				url = strRaw("")
			}
			if us, isStr := decodeStr(url); isStr && strings.HasPrefix(us, "data:") {
				comma := strings.IndexByte(us, ',')
				if comma < 0 {
					blocks = append(blocks, textBlock(strRaw(us)))
					continue
				}
				header, b64 := us[:comma], us[comma+1:]
				mt := strings.SplitN(header[5:], ";", 2)[0]
				if mt == "" {
					mt = "image/png"
				}
				src := newObj("type", "base64", "media_type", mt, "data", b64)
				blocks = append(blocks, block{bytes: newObj("type", "image", "source", src).Bytes()})
			} else if truthy(url) {
				blocks = append(blocks, textBlock(strRaw("[image: "+pyStr(url)+"]")))
			}
		default:
			if t, ok := getTruthy(part, "text"); ok {
				blocks = append(blocks, textBlock(t))
			}
		}
	}
	if len(blocks) == 0 {
		return content{kind: cNone}
	}
	if len(blocks) == 1 && blocks[0].isText {
		if s, isStr := decodeStr(blocks[0].textRaw); isStr {
			return content{kind: cStr, s: s}
		}
		return content{kind: cOther, other: blocks[0].textRaw}
	}
	c := content{kind: cList}
	for _, b := range blocks {
		c.blocks = append(c.blocks, b.bytes)
	}
	return c
}

// chatMsg is one converted Anthropic message before the same-role merge.
type chatMsg struct {
	role string
	c    content
}

func (c content) rawValue() raw {
	switch c.kind {
	case cStr:
		return strRaw(c.s)
	case cList:
		return joinRaw(c.blocks)
	case cOther:
		return c.other
	}
	return raw("null")
}

func joinRaw(els []raw) raw {
	var b strings.Builder
	b.WriteByte('[')
	for i, e := range els {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(e)
	}
	b.WriteByte(']')
	return raw(b.String())
}

// toolInput is the Anthropic tool_use input for OpenAI function arguments (TRANSLATIONS-008): a string is parsed as JSON
// (a parsed non-object is wrapped {"value": ...}, a parse failure becomes {"raw": <string>}); an object is used as-is;
// any other type becomes {"raw": str(x)}.
func toolInput(args raw) raw {
	switch kindOf(args) {
	case kStr:
		s, _ := decodeStr(args)
		parsed, ok := pyLoads(s)
		if !ok {
			return newObj("raw", s).Bytes()
		}
		if kindOf(parsed) != kObj {
			o := jsonedit.NewObj()
			o.SetRaw("value", compactRaw(parsed))
			return o.Bytes()
		}
		return compactRaw(parsed)
	case kObj:
		return compactRaw(args)
	}
	return newObj("raw", pyStr(args)).Bytes()
}

// OpenAIChatToAnthropicRequest is openai_chat_to_anthropic_request: the layer-2 (Anthropic upstream) request converter.
//
//   - system/developer messages become the top-level system ("\n\n" join; a single empty string still yields "");
//   - role=tool becomes a user message holding a tool_result block (content = the string, else json.dumps(ensure_ascii=False));
//   - assistant tool_calls become tool_use blocks (id default "toolu_<ms>", arguments parsed per toolInput); an assistant
//     message with nothing to send keeps content null;
//   - every other role is a user message (empty converted content is skipped);
//   - consecutive same-role messages are merged (text becomes text blocks), there is no first-message-must-be-user repair;
//   - max_tokens defaults to 8192 (DefaultMaxTokens), stream is bool(chat.stream) only when present and not null,
//     temperature/top_p/top_k are copied when not null, stop becomes stop_sequences, and every other OpenAI field is
//     dropped on this cross-dialect path (n, seed, user, metadata, response_format, reasoning_effort, stream_options,
//     max_completion_tokens, unknown fields);
//   - tools keep name/description/input_schema (+ strict only when the key exists), tool_choice maps per the matrix.
//
// chat is never mutated and the result shares no storage with it. A nil chat (non-object input) yields
// {"model":"","messages":[]}. Output key order: model, messages, system, stream, max_tokens, temperature, top_p, top_k,
// stop_sequences, tools, tool_choice. TRANSLATIONS-007..011.
func OpenAIChatToAnthropicRequest(chat *jsonedit.Obj) *jsonedit.Obj {
	if chat == nil {
		out := jsonedit.NewObj()
		_ = out.Set("model", "")
		_ = out.Set("messages", []any{})
		return out
	}
	var systemParts []string
	var msgs []chatMsg

	if mr, ok := getTruthy(chat, "messages"); ok {
		els, _ := arrElems(mr)
		for _, er := range els {
			m, ok := parseObj(er)
			if !ok {
				continue
			}
			role := "user"
			if rr, has := m.Get("role"); has {
				if s, isStr := decodeStr(raw(rr)); isStr {
					role = s
				} else {
					role = "\x00non-string"
				}
			}
			cr, hasContent := m.Get("content")
			switch role {
			case "system", "developer":
				if s, isStr := decodeStr(raw(cr)); hasContent && isStr {
					systemParts = append(systemParts, s)
				} else if hasContent && kindOf(raw(cr)) == kArr {
					var b strings.Builder
					ps, _ := arrElems(raw(cr))
					for _, p := range ps {
						if po, ok := parseObj(p); ok && getStrIs(po, "type", "text") {
							if t, ok := po.Get("text"); ok {
								if ts, isStr := decodeStr(raw(t)); isStr {
									b.WriteString(ts)
								}
							}
						}
					}
					systemParts = append(systemParts, b.String())
				}
			case "tool":
				var tcid raw = strRaw("")
				if v, ok := getTruthy(m, "tool_call_id"); ok {
					tcid = v
				}
				var txt string
				switch {
				case !hasContent:
					txt = ""
				case kindOf(raw(cr)) == kStr:
					txt, _ = decodeStr(raw(cr))
				case kindOf(raw(cr)) == kNull:
					txt = ""
				default:
					var ok bool
					if txt, ok = pyJSONDumpsUTF8(raw(cr)); !ok {
						txt = string(cr)
					}
				}
				tr := newObj("type", "tool_result", "tool_use_id", tcid, "content", txt)
				msgs = append(msgs, chatMsg{role: "user", c: content{kind: cList, blocks: []raw{tr.Bytes()}}})
			case "assistant":
				conv := openAIContentToAnthropic(raw(cr), hasContent)
				var blocks []raw
				switch conv.kind {
				case cStr:
					if conv.s != "" {
						blocks = append(blocks, textBlock(strRaw(conv.s)).bytes)
					}
				case cList:
					blocks = append(blocks, conv.blocks...)
				}
				if tcr, ok := getTruthy(m, "tool_calls"); ok {
					tcs, _ := arrElems(tcr)
					for _, t := range tcs {
						tc, ok := parseObj(t)
						if !ok {
							continue
						}
						fn := jsonedit.NewObj()
						if f, ok := tc.Obj("function"); ok && truthy(rawOf(tc, "function")) {
							fn = f
						}
						args := strRaw("{}")
						if a, ok := getTruthy(fn, "arguments"); ok {
							args = a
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
						_ = tu.Set("input", toolInput(args))
						blocks = append(blocks, tu.Bytes())
					}
				}
				if len(blocks) > 0 {
					msgs = append(msgs, chatMsg{role: "assistant", c: content{kind: cList, blocks: blocks}})
				} else {
					msgs = append(msgs, chatMsg{role: "assistant", c: content{kind: cNone}})
				}
			default: // user, function, unknown roles
				conv := openAIContentToAnthropic(raw(cr), hasContent)
				if conv.kind == cNone || (conv.kind == cStr && conv.s == "") {
					continue
				}
				msgs = append(msgs, chatMsg{role: "user", c: conv})
			}
		}
	}

	// Merge consecutive same-role messages: Anthropic requires alternating roles and one user message per tool-result
	// batch.
	var merged []chatMsg
	for _, m := range msgs {
		if n := len(merged); n > 0 && merged[n-1].role == m.role {
			prev := &merged[n-1]
			var prevBlocks []raw
			switch prev.c.kind {
			case cList:
				prevBlocks = prev.c.blocks
			case cStr:
				if prev.c.s != "" {
					prevBlocks = []raw{textBlock(strRaw(prev.c.s)).bytes}
				}
			}
			var add []raw
			switch m.c.kind {
			case cStr:
				if m.c.s != "" {
					add = []raw{textBlock(strRaw(m.c.s)).bytes}
				}
			case cList:
				add = m.c.blocks
			}
			prev.c = content{kind: cList, blocks: append(append([]raw{}, prevBlocks...), add...)}
			continue
		}
		merged = append(merged, m)
	}

	out := jsonedit.NewObj()
	if mr, ok := chat.Get("model"); ok {
		out.SetRaw("model", raw(mr))
	} else {
		_ = out.Set("model", "")
	}
	outMsgs := make([]raw, len(merged))
	for i, m := range merged {
		o := newObj("role", m.role)
		o.SetRaw("content", m.c.rawValue())
		outMsgs[i] = o.Bytes()
	}
	out.SetRaw("messages", joinRaw(outMsgs))

	if len(systemParts) > 0 {
		_ = out.Set("system", strings.Join(systemParts, "\n\n"))
	}
	if sr, ok := getNotNull(chat, "stream"); ok {
		_ = out.Set("stream", truthy(sr))
	}
	if mt, ok := getNotNull(chat, "max_tokens"); ok {
		out.SetRaw("max_tokens", mt)
	} else {
		_ = out.Set("max_tokens", DefaultMaxTokens)
	}
	for _, k := range [...]string{"temperature", "top_p", "top_k"} {
		if v, ok := getNotNull(chat, k); ok {
			out.SetRaw(k, v)
		}
	}
	if sr, ok := chat.Get("stop"); ok {
		switch kindOf(raw(sr)) {
		case kStr:
			s, _ := decodeStr(raw(sr))
			_ = out.Set("stop_sequences", []string{s})
		case kArr:
			els, _ := arrElems(raw(sr))
			seqs := []string{}
			for _, e := range els {
				if truthy(e) {
					seqs = append(seqs, pyStr(e))
				}
			}
			_ = out.Set("stop_sequences", seqs)
		}
	}
	if tr, ok := chat.Get("tools"); ok && kindOf(raw(tr)) == kArr {
		els, _ := arrElems(raw(tr))
		var tools []raw
		for _, e := range els {
			t, ok := parseObj(e)
			if !ok {
				continue
			}
			fd := t
			if f, ok := t.Obj("function"); ok {
				fd = f
			}
			name, isStr := "", false
			if nr, ok := fd.Get("name"); ok {
				name, isStr = decodeStr(raw(nr))
			}
			if !isStr || name == "" {
				continue
			}
			tool := jsonedit.NewObj()
			_ = tool.Set("name", name)
			if d, ok := getTruthy(fd, "description"); ok {
				tool.SetRaw("description", d)
			} else {
				_ = tool.Set("description", "")
			}
			if p, ok := getTruthy(fd, "parameters"); ok {
				tool.SetRaw("input_schema", p)
			} else {
				tool.SetRaw("input_schema", raw(`{"type":"object","properties":{}}`))
			}
			if s, ok := fd.Get("strict"); ok {
				tool.SetRaw("strict", raw(s))
			}
			tools = append(tools, tool.Bytes())
		}
		if len(tools) > 0 {
			out.SetRaw("tools", joinRaw(tools))
		}
	}
	if tc, ok := getNotNull(chat, "tool_choice"); ok {
		switch kindOf(tc) {
		case kStr:
			s, _ := decodeStr(tc)
			switch s {
			case "none":
				out.SetRaw("tool_choice", raw(`{"type":"none"}`))
			case "required":
				out.SetRaw("tool_choice", raw(`{"type":"any"}`))
			default:
				out.SetRaw("tool_choice", raw(`{"type":"auto"}`))
			}
		case kObj:
			o, _ := parseObj(tc)
			switch {
			case getStrIs(o, "type", "function") && kindOf(rawOf(o, "function")) == kObj:
				fo, _ := o.Obj("function")
				var name raw = strRaw("")
				if n, ok := fo.Get("name"); ok {
					name = raw(n)
				}
				ch := jsonedit.NewObj()
				_ = ch.Set("type", "tool")
				_ = ch.Set("name", name)
				out.SetRaw("tool_choice", ch.Bytes())
			case getStrIs(o, "type", "none"):
				out.SetRaw("tool_choice", raw(`{"type":"none"}`))
			case getStrIs(o, "type", "required"):
				out.SetRaw("tool_choice", raw(`{"type":"any"}`))
			default:
				out.SetRaw("tool_choice", raw(`{"type":"auto"}`))
			}
		}
	}
	return out.Clone() // the result shares no storage with the input
}

// rawOf returns o.get(k) or nil.
func rawOf(o *jsonedit.Obj, k string) raw {
	r, _ := o.Get(k)
	return raw(r)
}
