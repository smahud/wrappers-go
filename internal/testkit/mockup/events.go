// Parity: tests/e2e_runtime/mock_upstream.py:363-445 (anthropic_messages, second definition) | DEPLOY-049, CONTRACT-051
package mockup

import (
	"fmt"
)

// event is one named SSE frame of the Anthropic and Responses dialects.
type event struct {
	name    string
	payload string
	final   bool // terminal frame(s): dropped by nofinish, unterminated by noterminator
	finish  bool // frame duplicated by dupfinish
}

// renderEvents turns events into writes, applying the framing modes that are
// independent of the dialect (crlf, nospace, keepalive, comments, slow,
// abrupt, midstream_error, nofinish, noterminator, dupfinish, bigchunk,
// bytesplit).
func (s *Server) renderEvents(mode string, evs []event) program {
	e := newEmitter(mode)
	frame := func(ev event, terminate bool) string {
		sep := "data: "
		if !e.space {
			sep = "data:"
		}
		nl := e.nl()
		out := ""
		if ev.name != "" {
			if e.space {
				out = "event: " + ev.name + nl
			} else {
				out = "event:" + ev.name + nl
			}
		}
		out += sep + ev.payload + nl
		if terminate {
			out += nl
		}
		return out
	}
	list := evs
	switch mode {
	case "nofinish":
		list = nil
		for _, ev := range evs {
			if !ev.final {
				list = append(list, ev)
			}
		}
	case "dupfinish":
		list = nil
		for _, ev := range evs {
			list = append(list, ev)
			if ev.finish {
				list = append(list, ev)
			}
		}
	case "midstream_error":
		if len(evs) > 1 {
			list = []event{evs[0], {name: "error", payload: dumps(obj{{"type", "error"},
				{"error", obj{{"type", "api_error"}, {"message", "upstream exploded"}}}}, true)}}
		}
	}
	switch mode {
	case "abrupt":
		f := frame(list[0], true)
		if len(f) > 56 {
			f = f[:56]
		}
		e.writeStr(f)
		return sseProgram(e)
	case "bigchunk":
		all := ""
		for _, ev := range list {
			all += frame(ev, true)
		}
		e.writeStr(all)
		return sseProgram(e)
	case "bytesplit":
		all := ""
		for _, ev := range list {
			all += frame(ev, true)
		}
		for i := 0; i < len(all); i++ {
			e.writeStr(all[i : i+1])
		}
		return sseProgram(e)
	}
	for i, ev := range list {
		last := i == len(list)-1
		e.writeStr(frame(ev, !(mode == "noterminator" && last)))
		switch {
		case mode == "keepalive" && i < 2:
			e.writeStr("data:\n\n")
			e.writeStr(": ping\n\n")
		case mode == "comments" && i == 0:
			e.writeStr(": this is an SSE comment\n\n")
			e.writeStr("retry: 3000\n\n")
			e.writeStr("id: evt-1\n\n")
		case mode == "slow" && i == 0:
			e.wait(s.cfg.SlowGap)
		}
	}
	return sseProgram(e)
}

func jstr(o obj) string { return dumps(o, true) }

// ---- Anthropic Messages ----

func (s *Server) messagesReject(mode string) (program, bool) {
	switch mode {
	case "error":
		return jsonProgram(500, obj{{"type", "error"}, {"error", obj{{"type", "api_error"}, {"message", "anthropic mock exploded"}}}}), true
	case "http500":
		return jsonProgram(500, obj{{"type", "error"}, {"error", obj{{"type", "api_error"}, {"message", "mock 500"}}}}), true
	case "http429":
		p := jsonProgram(429, obj{{"type", "error"}, {"error", obj{{"type", "rate_limit_error"}, {"message", "mock 429"}}}})
		p.header["Retry-After"] = "1"
		return p, true
	case "http429once":
		if s.nextOnce() <= 1 {
			return jsonProgram(429, obj{{"type", "error"}, {"error", obj{{"type", "rate_limit_error"}, {"message", "mock 429 once"}}}}), true
		}
	}
	return program{}, false
}

func (s *Server) messagesJSON(mode, model string) program {
	content := []interface{}{}
	if mode == "reasoning" || mode == "reasoning_only" {
		content = append(content, obj{{"type", "thinking"}, {"thinking", "Let me think..."}})
	}
	stop := "end_turn"
	if mode == "tools" {
		content = append(content, obj{{"type", "text"}, {"text", ""}},
			obj{{"type", "tool_use"}, {"id", "toolu_a"}, {"name", "alpha"}, {"input", obj{{"x", 1}}}},
			obj{{"type", "tool_use"}, {"id", "toolu_b"}, {"name", "beta"}, {"input", obj{{"y", 2}}}})
		stop = "tool_use"
	} else if mode != "reasoning_only" {
		content = append(content, obj{{"type", "text"}, {"text", "Hello from anthropic mock."}})
	}
	return jsonProgram(200, obj{
		{"id", fmt.Sprintf("msg_anthropic_%d", s.cfg.Now()*1000)}, {"type", "message"}, {"role", "assistant"},
		{"model", model}, {"content", content}, {"stop_reason", stop}, {"stop_sequence", nil},
		{"usage", obj{{"input_tokens", 12}, {"output_tokens", 8}}},
	})
}

func (s *Server) messagesStream(mode, model string) program {
	id := fmt.Sprintf("msg_anthropic_%d", s.cfg.Now()*1000)
	var evs []event
	add := func(t string, o obj, final, finish bool) {
		evs = append(evs, event{name: t, payload: jstr(append(obj{{"type", t}}, o...)), final: final, finish: finish})
	}
	add("message_start", obj{{"message", obj{{"id", id}, {"type", "message"}, {"role", "assistant"}, {"model", model},
		{"content", []interface{}{}}, {"stop_reason", nil}, {"stop_sequence", nil},
		{"usage", obj{{"input_tokens", 12}, {"output_tokens", 0}}}}}}, false, false)
	idx := 0
	block := func(kind obj, delta obj) {
		add("content_block_start", obj{{"index", idx}, {"content_block", kind}}, false, false)
		add("content_block_delta", obj{{"index", idx}, {"delta", delta}}, false, false)
		add("content_block_stop", obj{{"index", idx}}, false, false)
		idx++
	}
	if mode == "reasoning" || mode == "reasoning_only" {
		block(obj{{"type", "thinking"}, {"thinking", ""}}, obj{{"type", "thinking_delta"}, {"thinking", "Let me think..."}})
	}
	if mode == "tools" {
		block(obj{{"type", "tool_use"}, {"id", "toolu_a"}, {"name", "alpha"}, {"input", obj{}}},
			obj{{"type", "input_json_delta"}, {"partial_json", `{"x":1}`}})
		block(obj{{"type", "tool_use"}, {"id", "toolu_b"}, {"name", "beta"}, {"input", obj{}}},
			obj{{"type", "input_json_delta"}, {"partial_json", `{"y":2}`}})
	}
	if mode != "reasoning_only" {
		text := "Hello from anthropic mock."
		if mode == "empty" {
			text = ""
		}
		block(obj{{"type", "text"}, {"text", ""}}, obj{{"type", "text_delta"}, {"text", text}})
	}
	stop := "end_turn"
	if mode == "tools" {
		stop = "tool_use"
	}
	add("message_delta", obj{{"delta", obj{{"stop_reason", stop}, {"stop_sequence", nil}}},
		{"usage", obj{{"input_tokens", 12}, {"output_tokens", 8}}}}, true, true)
	add("message_stop", nil, true, false)
	return s.renderEvents(mode, evs)
}

// ---- OpenAI Responses ----

func (s *Server) responseObject(model, status string, output []interface{}) obj {
	return obj{{"id", "resp_mock"}, {"object", "response"}, {"created_at", s.cfg.Now()}, {"status", status},
		{"model", model}, {"output", output},
		{"usage", obj{{"input_tokens", 11}, {"output_tokens", 7}, {"total_tokens", 18}}}}
}

func respMessage(text string) obj {
	return obj{{"id", "msg_mock"}, {"type", "message"}, {"status", "completed"}, {"role", "assistant"},
		{"content", []interface{}{obj{{"type", "output_text"}, {"text", text}, {"annotations", []interface{}{}}}}}}
}

func respReasoning() obj {
	return obj{{"id", "rs_mock"}, {"type", "reasoning"},
		{"summary", []interface{}{obj{{"type", "summary_text"}, {"text", "Let me think..."}}}}}
}

func respCall(id, call, name, args string) obj {
	return obj{{"id", id}, {"type", "function_call"}, {"status", "completed"}, {"call_id", call}, {"name", name}, {"arguments", args}}
}

func (s *Server) responsesJSON(mode, model string) program {
	var out []interface{}
	if mode == "reasoning" || mode == "reasoning_only" {
		out = append(out, respReasoning())
	}
	if mode == "tools" {
		out = append(out, respCall("fc_a", "call_a", "alpha", `{"x":1}`), respCall("fc_b", "call_b", "beta", `{"y":2}`))
	} else if mode != "reasoning_only" {
		text := "Hello from mock upstream."
		if mode == "empty" {
			text = ""
		}
		out = append(out, respMessage(text))
	}
	if out == nil {
		out = []interface{}{}
	}
	return jsonProgram(200, s.responseObject(model, "completed", out))
}

func (s *Server) responsesStream(mode, model string) program {
	var evs []event
	seq := 0
	add := func(t string, o obj, final, finish bool) {
		evs = append(evs, event{name: t, payload: jstr(append(obj{{"type", t}, {"sequence_number", seq}}, o...)), final: final, finish: finish})
		seq++
	}
	add("response.created", obj{{"response", s.responseObject(model, "in_progress", []interface{}{})}}, false, false)
	add("response.in_progress", obj{{"response", s.responseObject(model, "in_progress", []interface{}{})}}, false, false)
	var out []interface{}
	oi := 0
	if mode == "reasoning" || mode == "reasoning_only" {
		item := respReasoning()
		add("response.output_item.added", obj{{"output_index", oi}, {"item", obj{{"id", "rs_mock"}, {"type", "reasoning"}, {"summary", []interface{}{}}}}}, false, false)
		add("response.reasoning_summary_text.delta", obj{{"item_id", "rs_mock"}, {"output_index", oi}, {"summary_index", 0}, {"delta", "Let me think..."}}, false, false)
		add("response.output_item.done", obj{{"output_index", oi}, {"item", item}}, false, false)
		out = append(out, item)
		oi++
	}
	if mode == "tools" {
		for _, c := range [][3]string{{"fc_a", "alpha", `{"x":1}`}, {"fc_b", "beta", `{"y":2}`}} {
			call := "call_" + c[0][3:]
			add("response.output_item.added", obj{{"output_index", oi}, {"item", respCall(c[0], call, c[1], "")}}, false, false)
			add("response.function_call_arguments.delta", obj{{"item_id", c[0]}, {"output_index", oi}, {"delta", c[2]}}, false, false)
			add("response.function_call_arguments.done", obj{{"item_id", c[0]}, {"output_index", oi}, {"arguments", c[2]}}, false, false)
			item := respCall(c[0], call, c[1], c[2])
			add("response.output_item.done", obj{{"output_index", oi}, {"item", item}}, false, false)
			out = append(out, item)
			oi++
		}
	} else if mode != "reasoning_only" {
		text := "Hello from mock upstream."
		if mode == "empty" {
			text = ""
		}
		add("response.output_item.added", obj{{"output_index", oi}, {"item", obj{{"id", "msg_mock"}, {"type", "message"}, {"status", "in_progress"}, {"role", "assistant"}, {"content", []interface{}{}}}}}, false, false)
		add("response.content_part.added", obj{{"item_id", "msg_mock"}, {"output_index", oi}, {"content_index", 0}, {"part", obj{{"type", "output_text"}, {"text", ""}, {"annotations", []interface{}{}}}}}, false, false)
		add("response.output_text.delta", obj{{"item_id", "msg_mock"}, {"output_index", oi}, {"content_index", 0}, {"delta", text}}, false, false)
		add("response.output_text.done", obj{{"item_id", "msg_mock"}, {"output_index", oi}, {"content_index", 0}, {"text", text}}, false, false)
		add("response.content_part.done", obj{{"item_id", "msg_mock"}, {"output_index", oi}, {"content_index", 0}, {"part", obj{{"type", "output_text"}, {"text", text}, {"annotations", []interface{}{}}}}}, false, false)
		item := respMessage(text)
		add("response.output_item.done", obj{{"output_index", oi}, {"item", item}}, false, false)
		out = append(out, item)
	}
	if out == nil {
		out = []interface{}{}
	}
	add("response.completed", obj{{"response", s.responseObject(model, "completed", out)}}, true, true)
	return s.renderEvents(mode, evs)
}
