// Parity: docs/architecture/CORE_V2_DESIGN.md:297-300 (section 5.5 scenario record fields) | enabling WP09, owns no contract IDs
package gen

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

type member struct{ k, v string }

func obj(ms []member) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, m := range ms {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(m.k)
		b.Write(kb)
		b.WriteByte(':')
		b.WriteString(m.v)
	}
	b.WriteByte('}')
	return b.String()
}

func jstr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

var keyPrefix = map[string]string{"nvidia-python": "NVIDIA", "nous": "NOUS", "openrouter": "OPENROUTER"}
var keyProvider = map[string]string{"nvidia-python": "nvidia", "nous": "nous", "openrouter": "openrouter"}

// modelFor is the mock model id that selects the upstream behaviour.
func modelFor(upstream string) string {
	if strings.HasPrefix(upstream, "mode:") {
		return "mock/" + strings.TrimPrefix(upstream, "mode:")
	}
	return "mock/normal"
}

// bodyMembers returns the ordered members of the request body of a surface.
func bodyMembers(surface, model string, stream bool, content string) []member {
	ms := []member{{"model", jstr(model)}}
	switch surface {
	case "chat":
		ms = append(ms, member{"messages", `[{"role":"user","content":` + jstr(content) + `}]`})
	case "completions":
		ms = append(ms, member{"prompt", jstr(content)})
	case "messages":
		ms = append(ms, member{"max_tokens", "64"}, member{"messages", `[{"role":"user","content":` + jstr(content) + `}]`})
	case "count_tokens":
		ms = append(ms, member{"messages", `[{"role":"user","content":` + jstr(content) + `}]`})
	case "responses":
		ms = append(ms, member{"input", jstr(content)})
	case "embeddings":
		ms = append(ms, member{"input", jstr(content)})
	}
	if stream {
		ms = append(ms, member{"stream", "true"})
	}
	return ms
}

const rateLimitBody = `{"error":{"message":"Rate limit exceeded","type":"rate_limit_error"}}`

// Build turns a valid row into an executable scenario (ids are set by Finalize).
func Build(r Row) *scenario.Scenario {
	provider, surface := r.val(dProvider), r.val(dSurface)
	spec := surfaceSpecs[surface]
	stream := r.val(dStream) == "yes"
	up := r.val(dUpstream)
	model := modelFor(up)
	s := &scenario.Scenario{
		Service: provider, Surface: surface,
		Title: r.String(),
		Tags:  []string{"gen", "provider:" + provider, "surface:" + surface},
	}
	if stream {
		s.Tags = append(s.Tags, "stream")
	}
	env := map[string]string{}

	// keys
	switch r.val(dKeys) {
	case "zero":
		s.Keys = 0
	case "one":
		s.Keys = 1
	case "three", "cooled", "model-blocked":
		s.Keys = 3
	case "ten":
		s.Keys = 10
	}

	// auth
	auth := "valid"
	switch r.val(dAuth) {
	case "invalid":
		auth = "invalid"
	case "missing":
		auth = "none"
	case "x-api-key":
		auth = "x-api-key"
	case "bearer-lower":
		auth = "bearer-lower"
	case "disabled":
		auth = "none"
		empty := ""
		s.Token = &empty
		env["DISABLE_AUTH"] = "true"
	case "token-unset":
		empty := ""
		s.Token = &empty
	}

	// flags
	switch r.val(dFlags) {
	case "free-only":
		env["FREE_ONLY"] = "yes"
	case "heartbeat":
		env["HEARTBEAT_INTERVAL_MS"] = "300"
	case "layer2":
		env["COMPATIBILITY_LAYER"] = "2"
	case "layer3":
		env["COMPATIBILITY_LAYER"] = "3"
	case "responses-native":
		env["RESPONSES_UPSTREAM_MODE"] = "native"
	case "responses-chat":
		env["RESPONSES_UPSTREAM_MODE"] = "chat"
	case "messages-translate":
		env["NATIVE_MESSAGES_MODE"] = "translate"
	}

	// request
	req := scenario.Request{Name: "main", Method: spec.Method, Path: spec.Path[provider], Auth: auth}
	if spec.HasBody {
		content := "hello"
		ms := bodyMembers(surface, model, stream, content)
		switch r.val(dBody) {
		case "unknown-fields":
			ms = append(ms, member{"x_unknown", `{"a":[1,2,{"b":null}],"c":"d"}`}, member{"vendor_ext", `"zzz"`})
		case "nulls":
			ms = append(ms, member{"temperature", "null"}, member{"stop", "null"}, member{"user", "null"})
		case "bigint":
			ms = append(ms, member{"seed", "12345678901234567890123"}, member{"logit_bias_n", "9007199254740993"}, member{"top_p", "1.0"})
		case "unicode":
			ms = bodyMembers(surface, model, stream, "héllo 世界 \U0001F600   \\ \" /")
		case "long-args":
			ms = append(ms, member{"tools", `[{"type":"function","function":{"name":"lookup","description":` + jstr(strings.Repeat("x", 2000)) + `,"parameters":{"type":"object","properties":{"q":{"type":"string"}}}}}]`})
		case "near-limit":
			env["MAX_REQUEST_BYTES"] = "4096"
			pad := 4000 - len(obj(append(append([]member{}, ms...), member{"pad", `""`})))
			if pad < 0 {
				pad = 0
			}
			ms = append(ms, member{"pad", jstr(strings.Repeat("p", pad))})
		}
		switch r.val(dBody) {
		case "malformed":
			req.Body = `{"model":"mock/normal","messages":[`
		case "non-object":
			req.JSON = json.RawMessage(`[1,2,3]`)
		case "empty":
			req.Method = "POST"
		default:
			req.JSON = json.RawMessage(obj(ms))
		}
		if r.val(dBody) == "chunked-upload" {
			req.Chunk = 7
		}
	}

	// headers
	switch r.val(dHeaders) {
	case "stainless":
		req.Headers = map[string]string{"x-stainless-lang": "python", "x-stainless-package-version": "1.0.0", "x-stainless-retry-count": "0", "user-agent": "OpenAI/Python 1.0.0"}
	case "anthropic-beta":
		req.Headers = map[string]string{"anthropic-version": "2023-06-01", "anthropic-beta": "tools-2024-04-04"}
	case "hop-by-hop":
		req.ExtraHeaders = [][2]string{{"Keep-Alive", "timeout=5"}, {"TE", "trailers"}}
	case "credentials":
		req.Headers = map[string]string{"Cookie": "session=abc", "X-Goog-Api-Key": "leak-me", "Proxy-Authorization": "Basic Zm9v"}
	case "duplicate-xff":
		req.ExtraHeaders = [][2]string{{"X-Forwarded-For", "10.0.0.1"}, {"X-Forwarded-For", "10.0.0.2"}}
	case "nonascii":
		req.ExtraHeaders = [][2]string{{"X-Note", "café"}}
	}

	// client faults
	switch r.val(dFault) {
	case "abort-early":
		req.AbortAfter = 50
	case "abort-mid":
		req.AbortAfter = 300
	case "abort-rst":
		req.AbortAfter, req.AbortRST = 120, true
	case "slow-reader":
		req.SlowMs = 5
	}

	s.UpstreamPlan = planOf(r.val(dPlan))
	s.Requests = []scenario.Request{req}

	// upstream programs and pool priming
	switch up {
	case "prog:429-then-200":
		s.Upstream = append(s.Upstream, scenario.UpStep{Label: "k1-429", Match: scenario.UpMatch{Key: "k1"}, Status: 429, Headers: map[string]string{"retry-after": "1"}, Body: rateLimitBody, Times: 1})
	case "prog:500-500-200":
		s.Upstream = append(s.Upstream, scenario.UpStep{Label: "5xx", Status: 500, Body: `{"error":{"message":"upstream failure"}}`, Times: 2})
	case "prog:401-first":
		s.Upstream = append(s.Upstream, scenario.UpStep{Label: "k1-401", Match: scenario.UpMatch{Key: "k1"}, Status: 401, Body: `{"error":{"message":"Invalid API key","type":"invalid_request_error"}}`, Times: 1})
	case "prog:cloudflare":
		s.Upstream = append(s.Upstream, scenario.UpStep{Label: "cf", Status: 403, Headers: map[string]string{"content-type": "text/html; charset=UTF-8", "cf-mitigated": "challenge"},
			Body: "<!DOCTYPE html><html><head><title>Just a moment...</title></head><body>Enable JavaScript and cookies to continue</body></html>", Times: 1})
	case "prog:quota-402":
		s.Upstream = append(s.Upstream, scenario.UpStep{Label: "k1-402", Match: scenario.UpMatch{Key: "k1"}, Status: 402, Body: `{"error":{"message":"Insufficient credits","code":402}}`, Times: 1})
	case "prog:reset-mid":
		s.Upstream = append(s.Upstream, scenario.UpStep{Label: "reset", Status: 200, Headers: map[string]string{"content-type": "text/event-stream"},
			Body: "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n", Fault: "reset", FaultAt: 40, Times: 1})
	case "prog:noheaders":
		s.Upstream = append(s.Upstream, scenario.UpStep{Label: "silent", Fault: "noheaders", Times: 1})
		s.Tags = append(s.Tags, "slow")
	}
	switch r.val(dKeys) {
	case "cooled":
		s.Upstream = append(s.Upstream, scenario.UpStep{Label: "prime-cooldown", Match: scenario.UpMatch{Key: "k1"}, Status: 429, Headers: map[string]string{"retry-after": "120"}, Body: rateLimitBody, Times: 1})
		s.Requests = append([]scenario.Request{{Name: "prime", Method: spec.Method, Path: spec.Path[provider], Auth: "valid", JSON: json.RawMessage(obj(bodyMembers(surface, "mock/normal", false, "prime")))}}, s.Requests...)
	case "model-blocked":
		s.Upstream = append(s.Upstream, scenario.UpStep{Label: "prime-model-block", Match: scenario.UpMatch{Key: "k1"}, Status: 404,
			Body: `{"error":{"message":"The model ` + "`mock/normal`" + ` does not exist or you do not have access to it.","type":"invalid_request_error","code":"model_not_found"}}`, Times: 1})
		s.Requests = append([]scenario.Request{{Name: "prime", Method: spec.Method, Path: spec.Path[provider], Auth: "valid", JSON: json.RawMessage(obj(bodyMembers(surface, "mock/normal", false, "prime")))}}, s.Requests...)
	}

	// hot reload: keys come from the env file; the main request runs again after the change
	if rl := r.val(dReload); rl != "none" {
		n := s.Keys
		pfx, prov := keyPrefix[provider], keyProvider[provider]
		file := func(names []string) map[string]string {
			m := map[string]string{"SCENGEN_RELOAD": "1"}
			for i, k := range names {
				m[fmt.Sprintf("%s_API_KEY_%d", pfx, i+1)] = k
			}
			return m
		}
		var orig, rotated []string
		for i := 1; i <= n; i++ {
			orig = append(orig, fmt.Sprintf("fake-%s-k%d", prov, i))
			rotated = append(rotated, fmt.Sprintf("fake-%s-r%d", prov, i))
		}
		s.Keys = 0
		s.EnvFile = file(orig)
		again := s.Requests[len(s.Requests)-1]
		again.Name = "after-reload"
		s.Requests = append(s.Requests, again)
		ev := scenario.Event{After: len(s.Requests) - 2}
		switch rl {
		case "rotate":
			ev.Op, ev.File = "write", file(rotated)
		case "remove-key":
			ev.Op = "write"
			if len(orig) > 0 {
				ev.File = file(orig[1:])
			} else {
				ev.File = file(nil)
			}
		case "corrupt":
			ev.Op, ev.Raw = "raw", "\u0000garbage\n=\n'unterminated\n"
		case "delete-file":
			ev.Op = "delete"
		}
		s.Events = []scenario.Event{ev}
	}
	if len(env) > 0 {
		s.Env = env
	}
	if spec.Inference {
		s.Probes = []string{"/health"}
	}
	if isNativeSSE(r) {
		s.Tags = append(s.Tags, "native-sse")
	}
	if t := terminalTag(r); t != "" {
		s.Tags = append(s.Tags, t)
	}
	s.Touched = ContractsFor(r)
	s.Finalize()
	return s
}

func planOf(v string) string {
	switch v {
	case "natural":
		return ""
	case "fixed7":
		return "fixed:7"
	case "random":
		return "random:7:12"
	}
	return v
}

// isNativeSSE marks scenarios whose streamed output must equal the upstream
// bytes exactly (STREAMING-014): a native passthrough of a healthy stream.
func isNativeSSE(r Row) bool {
	if r.val(dStream) != "yes" {
		return false
	}
	switch r.val(dAuth) {
	case "valid", "x-api-key", "bearer-lower", "disabled":
	default:
		return false
	}
	switch r.val(dKeys) {
	case "one", "three", "ten":
	default:
		return false
	}
	switch r.val(dBody) {
	case "plain", "unknown-fields", "nulls", "bigint", "unicode", "chunked-upload":
	default:
		return false
	}
	if r.val(dFault) != "none" || r.val(dReload) != "none" {
		return false
	}
	u := r.val(dUpstream)
	if strings.HasPrefix(u, "prog:") || errorUpstream[u] || u == "mode:midstream_error" || u == "mode:abrupt" || u == "mode:empty" {
		return false
	}
	switch r.val(dFlags) {
	case "none", "free-only":
	case "responses-native":
	default:
		return false
	}
	p, s := r.val(dProvider), r.val(dSurface)
	switch s {
	case "chat", "completions":
		return true
	case "messages":
		return (p == "nous" || p == "openrouter") && r.val(dFlags) != "messages-translate"
	case "responses":
		return r.val(dFlags) == "responses-native"
	}
	return false
}

// terminalTag marks translated streams whose terminal is fixed by STREAMING-016.
func terminalTag(r Row) string {
	if r.val(dStream) != "yes" || r.val(dFault) != "none" || r.val(dReload) != "none" {
		return ""
	}
	switch r.val(dAuth) {
	case "valid", "x-api-key", "bearer-lower", "disabled":
	default:
		return ""
	}
	switch r.val(dKeys) {
	case "one", "three", "ten":
	default:
		return ""
	}
	switch r.val(dBody) {
	case "plain", "unknown-fields", "nulls", "bigint", "unicode", "chunked-upload":
	default:
		return ""
	}
	u := r.val(dUpstream)
	if strings.HasPrefix(u, "prog:") || errorUpstream[u] || u == "mode:abrupt" || u == "mode:empty" {
		return ""
	}
	p, s, f := r.val(dProvider), r.val(dSurface), r.val(dFlags)
	if s == "messages" && (p == "nvidia-python" || f == "messages-translate") && f != "layer2" && f != "layer3" {
		return "terminal:anthropic"
	}
	if s == "responses" && f == "responses-chat" {
		// STREAMING-016: the nvidia-python and openrouter Responses adapters end
		// with exactly one [DONE]; the nous translated stream (state object)
		// ends at response.completed/failed and never appends [DONE].
		if p == "nous" {
			return "terminal:responses-nodone"
		}
		return "terminal:responses"
	}
	return ""
}
