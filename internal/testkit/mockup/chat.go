// Parity: tests/e2e_runtime/mock_upstream.py:68-262 (chat_completions) | DEPLOY-049, CONTRACT-051
package mockup

import (
	"fmt"
	"strings"
	"time"
)

func (s *Server) chatChunk(delta obj, finish interface{}, u obj) string {
	if delta == nil {
		delta = obj{}
	}
	o := obj{
		{"id", "chatcmpl-mock"}, {"object", "chat.completion.chunk"},
		{"created", s.cfg.Now()}, {"model", "mock"},
		{"choices", []interface{}{obj{{"index", 0}, {"delta", delta}, {"finish_reason", finish}}}},
	}
	if len(u) > 0 {
		o = append(o, kv{"usage", u})
	}
	return dumps(o, true)
}

func usage(p, c, t int) obj {
	return obj{{"prompt_tokens", p}, {"completion_tokens", c}, {"total_tokens", t}}
}

func roleDelta(content interface{}) obj { return obj{{"role", "assistant"}, {"content", content}} }

// chatReject returns the pre-stream rejection of a mode (a real HTTP error
// status sent before any stream byte), or false.
func (s *Server) chatReject(mode string, stream bool) (program, bool) {
	switch mode {
	case "http500":
		return jsonProgram(500, errBody("mock 500", "server_error")), true
	case "http429":
		p := jsonProgram(429, errBody("mock 429", "rate_limit_error"))
		p.header["Retry-After"] = "1"
		return p, true
	}
	if !stream {
		switch mode {
		case "error":
			return jsonProgram(500, errBody("mock exploded", "server_error")), true
		case "http429once":
			if s.nextOnce() <= 1 {
				return jsonProgram(429, errBody("mock 429 once", "rate_limit_error")), true
			}
		}
	}
	return program{}, false
}

func (s *Server) chatJSON(mode, model string, echoBody interface{}) program {
	var msg obj
	finish := "stop"
	switch {
	case mode == "echo":
		return jsonProgram(200, obj{
			{"id", "chatcmpl-mock"}, {"object", "chat.completion"}, {"created", s.cfg.Now()}, {"model", model},
			{"choices", []interface{}{obj{{"index", 0},
				{"message", obj{{"role", "assistant"}, {"content", dumps(echoBody, false)}}},
				{"finish_reason", "stop"}}}},
			{"usage", usage(11, 7, 18)},
		})
	case mode == "empty":
		msg = obj{{"role", "assistant"}, {"content", nil}}
	case mode == "reasoning" || mode == "reasoning_only":
		var content interface{} = "Hello from mock upstream."
		if mode == "reasoning_only" {
			content = nil
		}
		msg = obj{{"role", "assistant"}, {"content", content}, {"reasoning_content", "Let me think..."}}
	case mode == "tools":
		finish = "tool_calls"
		msg = obj{{"role", "assistant"}, {"content", nil}, {"tool_calls", []interface{}{
			obj{{"id", "call_a"}, {"type", "function"}, {"function", obj{{"name", "alpha"}, {"arguments", `{"x":1}`}}}},
			obj{{"id", "call_b"}, {"type", "function"}, {"function", obj{{"name", "beta"}, {"arguments", `{"y":2}`}}}},
		}}}
	default:
		msg = obj{{"role", "assistant"}, {"content", "Hello from mock upstream."}}
	}
	return jsonProgram(200, obj{
		{"id", "chatcmpl-mock"}, {"object", "chat.completion"}, {"created", s.cfg.Now()}, {"model", model},
		{"choices", []interface{}{obj{{"index", 0}, {"message", msg}, {"finish_reason", finish}}}},
		{"usage", usage(11, 7, 18)},
	})
}

// chatStream builds the SSE body of one mode exactly as the reference does.
func (s *Server) chatStream(mode string) program {
	e := newEmitter(mode)
	ch := s.chatChunk
	switch mode {
	case "abrupt":
		e.writeStr(`data: {"id":"x","object":"chat.completion.chunk","choi`)
	case "slow":
		e.data(ch(obj{{"role", "assistant"}, {"content", ""}}, nil, nil))
		e.wait(s.cfg.SlowGap)
		e.data(ch(obj{{"content", "after a long think"}}, nil, nil))
		e.data(ch(nil, "stop", nil))
		e.data("[DONE]")
	case "tools":
		e.data(ch(roleDelta(nil), nil, nil))
		e.data(ch(obj{{"tool_calls", []interface{}{
			obj{{"index", 0}, {"id", "call_a"}, {"type", "function"}, {"function", obj{{"name", "alpha"}, {"arguments", `{"x`}}}},
			obj{{"index", 1}, {"id", "call_b"}, {"type", "function"}, {"function", obj{{"name", "beta"}, {"arguments", `{"y`}}}},
		}}}, nil, nil))
		e.data(ch(obj{{"tool_calls", []interface{}{
			obj{{"index", 0}, {"function", obj{{"arguments", `":1}`}}}},
			obj{{"index", 1}, {"function", obj{{"arguments", `":2}`}}}},
		}}}, nil, nil))
		e.data(ch(nil, "tool_calls", nil))
		e.data("[DONE]")
	case "reasoning", "reasoning_only":
		e.data(ch(obj{{"role", "assistant"}, {"content", ""}}, nil, nil))
		e.data(ch(obj{{"reasoning_content", "Let me think... "}}, nil, nil))
		e.data(ch(obj{{"reasoning_content", "still thinking."}}, nil, nil))
		if mode == "reasoning" {
			e.data(ch(obj{{"content", "The answer is 42."}}, nil, nil))
		}
		e.data(ch(nil, "stop", nil))
		e.data("[DONE]")
	case "midstream_error":
		e.data(ch(obj{{"role", "assistant"}, {"content", "partial"}}, nil, nil))
		e.data(dumps(errBody("upstream exploded", "server_error"), true))
	case "empty":
		e.data(ch(obj{{"role", "assistant"}, {"content", ""}}, nil, nil))
		e.data(ch(nil, "stop", nil))
		e.data("[DONE]")
	case "bigchunk":
		var b strings.Builder
		b.WriteString("data: " + ch(obj{{"role", "assistant"}, {"content", ""}}, nil, nil) + "\n\n")
		for i := 0; i < 20; i++ {
			b.WriteString("data: " + ch(obj{{"content", fmt.Sprintf("part%d ", i)}}, nil, nil) + "\n\n")
		}
		b.WriteString("data: " + ch(nil, "stop", nil) + "\n\ndata: [DONE]\n\n")
		e.writeStr(b.String())
	case "bytesplit":
		blob := "data: " + ch(obj{{"role", "assistant"}, {"content", ""}}, nil, nil) + "\n\n" +
			"data: " + ch(obj{{"content", "split bytes ok"}}, nil, nil) + "\n\n" +
			"data: " + ch(nil, "stop", nil) + "\n\n" + "data: [DONE]\n\n"
		for i := 0; i < len(blob); i++ {
			e.writeStr(blob[i : i+1])
		}
	case "comments":
		e.data(ch(obj{{"role", "assistant"}, {"content", ""}}, nil, nil))
		e.writeStr(": this is an SSE comment\n\n")
		e.writeStr("retry: 3000\n\n")
		e.writeStr("id: evt-1\n\n")
		e.data(ch(obj{{"content", "after comments"}}, nil, nil))
		e.data(ch(nil, "stop", nil))
		e.data("[DONE]")
	case "dupfinish":
		e.data(ch(roleDelta("hi"), nil, nil))
		e.data(ch(nil, "stop", nil))
		e.data(ch(nil, "stop", nil))
		e.data("[DONE]")
	case "nullcontent":
		e.data(ch(roleDelta(nil), nil, nil))
		e.data(ch(obj{{"content", nil}}, nil, nil))
		e.data(ch(obj{{"content", "real text"}}, nil, nil))
		e.data(ch(nil, "stop", nil))
		e.data("[DONE]")
	case "emptychoices":
		e.data(ch(obj{{"role", "assistant"}, {"content", ""}}, nil, nil))
		e.writeStr("data: " + dumps(obj{{"id", "x"}, {"object", "chat.completion.chunk"}, {"choices", []interface{}{}}}, true) + "\n\n")
		e.data(ch(obj{{"content", "survived empty choices"}}, nil, nil))
		e.data(ch(nil, "stop", nil))
		e.data("[DONE]")
	case "toolnoid":
		e.data(ch(obj{{"tool_calls", []interface{}{
			obj{{"index", 0}, {"function", obj{{"name", "noid"}, {"arguments", `{"a":1}`}}}}}}}, nil, nil))
		e.data(ch(nil, "tool_calls", nil))
		e.data("[DONE]")
	case "longtool":
		e.data(ch(obj{{"tool_calls", []interface{}{
			obj{{"index", 0}, {"id", "call_long"}, {"function", obj{{"name", "search"}, {"arguments", ""}}}}}}}, nil, nil))
		for _, f := range []string{`{"que`, `ry":"`, `hello`, ` wor`, `ld","`, `n":`, `42`, `}`} {
			e.data(ch(obj{{"tool_calls", []interface{}{obj{{"index", 0}, {"function", obj{{"arguments", f}}}}}}}, nil, nil))
		}
		e.data(ch(nil, "tool_calls", nil))
		e.data("[DONE]")
	case "unicode":
		e.data(ch(obj{{"role", "assistant"}, {"content", ""}}, nil, nil))
		blob := "data: " + ch(obj{{"content", "halo \U0001F44B dunia"}}, nil, nil) + "\n\n"
		e.writeStr(blob[:len(blob)/2])
		e.wait(20 * time.Millisecond)
		e.writeStr(blob[len(blob)/2:])
		e.data(ch(nil, "stop", nil))
		e.data("[DONE]")
	case "utf8raw":
		e.data(ch(obj{{"role", "assistant"}, {"content", ""}}, nil, nil))
		// ensure_ascii=false: the emoji stays as its four raw UTF-8 bytes and the
		// frame is cut after the first two of them.
		frame := obj{
			{"id", "chatcmpl-mock"}, {"object", "chat.completion.chunk"},
			{"created", s.cfg.Now()}, {"model", "mock"},
			{"choices", []interface{}{obj{{"index", 0}, {"delta", obj{{"content", "halo \U0001F44B dunia"}}}, {"finish_reason", nil}}}},
		}
		blob := "data: " + dumps(frame, false) + "\n\n"
		cut := strings.Index(blob, "\U0001F44B") + 2
		e.writeStr(blob[:cut])
		e.wait(20 * time.Millisecond)
		e.writeStr(blob[cut:])
		e.data(ch(nil, "stop", nil))
		e.data("[DONE]")
	default: // normal nospace keepalive crlf nofinish noterminator usage_after
		e.data(ch(obj{{"role", "assistant"}, {"content", ""}}, nil, nil))
		if mode == "keepalive" {
			e.writeStr("data:\n\n")
		}
		e.data(ch(obj{{"content", "Hello "}}, nil, nil))
		if mode == "keepalive" {
			e.writeStr("data:\n\n")
			e.writeStr(": ping\n\n")
		}
		e.data(ch(obj{{"content", "from mock upstream."}}, nil, nil))
		if mode == "nofinish" {
			break
		}
		e.data(ch(nil, "stop", usage(11, 7, 18)))
		if mode == "usage_after" {
			e.data(ch(nil, nil, usage(11, 9, 20)))
		}
		if mode == "noterminator" {
			e.writeStr("data: [DONE]")
			break
		}
		e.data("[DONE]")
	}
	return sseProgram(e)
}
