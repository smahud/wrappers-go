// Parity: tests/e2e_runtime/mock_upstream.py:1-500, tests/test_mock_upstream_contract.py:1-60 | DEPLOY-049, CONTRACT-051
package mockup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/testkit/fault"
)

const fixedNow = 1700000000

func newMock(t *testing.T, cfg Config) *Server {
	t.Helper()
	if cfg.Now == nil {
		cfg.Now = func() int64 { return fixedNow }
	}
	if cfg.SlowGap == 0 {
		cfg.SlowGap = 3 * time.Millisecond
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func post(t *testing.T, s *Server, path, body string, hdr http.Header, o fault.Options) *fault.Response {
	t.Helper()
	if hdr == nil {
		hdr = http.Header{}
	}
	hdr.Set("Content-Type", "application/json")
	o.Timeout = 10 * time.Second
	r, err := fault.Client{Addr: s.Addr()}.Do("POST", path, hdr, []byte(body), o)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return r
}

func reqBody(model string, stream bool) string {
	return fmt.Sprintf(`{"model": %q, "stream": %v, "messages": [{"role": "user", "content": "hi"}]}`, model, stream)
}

var chatPaths = map[string]string{
	"chat": "/v1/chat/completions", "messages": "/v1/messages", "responses": "/v1/responses", "completions": "/v1/completions",
}

// Reference output of mock_upstream.py (json.dumps defaults) at created=1700000000.
const (
	goldChunkRole  = `data: {"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 1700000000, "model": "mock", "choices": [{"index": 0, "delta": {"role": "assistant", "content": ""}, "finish_reason": null}]}` + "\n\n"
	goldChunkHello = `data: {"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 1700000000, "model": "mock", "choices": [{"index": 0, "delta": {"content": "Hello "}, "finish_reason": null}]}` + "\n\n"
	goldChunkFrom  = `data: {"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 1700000000, "model": "mock", "choices": [{"index": 0, "delta": {"content": "from mock upstream."}, "finish_reason": null}]}` + "\n\n"
	goldChunkStop  = `data: {"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 1700000000, "model": "mock", "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}], "usage": {"prompt_tokens": 11, "completion_tokens": 7, "total_tokens": 18}}` + "\n\n"
	goldChunkStopN = `data: {"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 1700000000, "model": "mock", "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}]}` + "\n\n"
	goldUnicode    = `data: {"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 1700000000, "model": "mock", "choices": [{"index": 0, "delta": {"content": "halo \ud83d\udc4b dunia"}, "finish_reason": null}]}` + "\n\n"
	goldJSON       = `{"id": "chatcmpl-mock", "object": "chat.completion", "created": 1700000000, "model": "mock/default", "choices": [{"index": 0, "message": {"role": "assistant", "content": "Hello from mock upstream."}, "finish_reason": "stop"}], "usage": {"prompt_tokens": 11, "completion_tokens": 7, "total_tokens": 18}}`
)

func TestChatModesMatchReferenceBytes(t *testing.T) {
	s := newMock(t, Config{})
	normal := goldChunkRole + goldChunkHello + goldChunkFrom + goldChunkStop + "data: [DONE]\n\n"
	cases := map[string]string{
		"normal":       normal,
		"crlf":         strings.ReplaceAll(normal, "\n", "\r\n"),
		"nospace":      strings.ReplaceAll(normal, "data: ", "data:"),
		"unicode":      goldChunkRole + goldUnicode + goldChunkStopN + "data: [DONE]\n\n",
		"nofinish":     goldChunkRole + goldChunkHello + goldChunkFrom,
		"noterminator": goldChunkRole + goldChunkHello + goldChunkFrom + goldChunkStop + "data: [DONE]",
		"keepalive":    goldChunkRole + "data:\n\n" + goldChunkHello + "data:\n\n" + ": ping\n\n" + goldChunkFrom + goldChunkStop + "data: [DONE]\n\n",
	}
	for mode, want := range cases {
		r := post(t, s, "/v1/chat/completions", reqBody("mock/"+mode, true), nil, fault.Options{})
		if r.Status != 200 || r.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("%s: status %d ct %q", mode, r.Status, r.Header.Get("Content-Type"))
		}
		if string(r.Body) != want {
			t.Errorf("%s: bytes differ from reference\n got: %q\nwant: %q", mode, r.Body, want)
		}
	}
	r := post(t, s, "/v1/chat/completions", reqBody("mock/default", false), nil, fault.Options{})
	if string(r.Body) != goldJSON || r.Header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Errorf("json body %q ct %q", r.Body, r.Header.Get("Content-Type"))
	}
}

func TestEchoPreservesOrderAndUnicode(t *testing.T) {
	s := newMock(t, Config{})
	in := `{"model": "mock/echo", "messages": [{"role": "user", "content": "héllo ✓"}], "temperature": 0.7, "top_p": 1.0, "max_tokens": 100, "x": 1e-5}`
	r := post(t, s, "/v1/chat/completions", in, nil, fault.Options{})
	var got struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(r.Body, &got); err != nil {
		t.Fatal(err)
	}
	want := `{"model": "mock/echo", "messages": [{"role": "user", "content": "héllo ✓"}], "temperature": 0.7, "top_p": 1.0, "max_tokens": 100, "x": 1e-05}`
	if got.Choices[0].Message.Content != want {
		t.Errorf("echo\n got %q\nwant %q", got.Choices[0].Message.Content, want)
	}
}

func TestModeSelection(t *testing.T) {
	for model, want := range map[string]string{
		"mock/tools": "tools", "tools": "tools", "my-tools": "tools", "mock/http429once": "http429once",
		"mock/reasoning_only": "reasoning_only", "mock/midstream_error": "midstream_error",
		"mock/unknown": "normal", "": "normal", "mock/http429": "http429", "mock/default": "normal",
	} {
		if got := ModeFor(model); got != want {
			t.Errorf("ModeFor(%q) = %q, want %q", model, got, want)
		}
	}
}

// DEPLOY-049: the soak payload modes are exactly the reference soak.py MODES, in order,
// and every one of them ends in the terminal frame of its dialect.
func TestC_DEPLOY_049_soak_modes_are_the_reference_nine_and_terminate(t *testing.T) {
	want := []string{"normal", "tools", "reasoning", "keepalive", "unicode", "nullcontent", "emptychoices", "longtool", "usage_after"}
	if strings.Join(SoakModes, ",") != strings.Join(want, ",") {
		t.Fatalf("SoakModes = %v, want %v", SoakModes, want)
	}
	s := newMock(t, Config{})
	terminal := map[string]string{
		"chat": "data: [DONE]\n\n", "completions": "data: [DONE]\n\n",
		"messages": "event: message_stop\n", "responses": "event: response.completed\n",
	}
	for dialect, path := range chatPaths {
		for _, m := range SoakModes {
			if ModeFor("mock/"+m) != m {
				t.Errorf("mock/%s selects mode %s", m, ModeFor("mock/"+m))
			}
			r := post(t, s, path, reqBody("mock/"+m, true), nil, fault.Options{})
			body := string(r.Body)
			if r.Status != 200 || !strings.Contains(body, terminal[dialect]) {
				t.Errorf("%s %s: status %d, no terminal frame %q in %q", dialect, m, r.Status, terminal[dialect], body)
				continue
			}
			if dialect == "chat" && !strings.HasSuffix(body, terminal[dialect]) {
				t.Errorf("chat %s: stream does not end with [DONE]: %q", m, body)
			}
		}
	}
}

// The utf8raw extra: the frame carries the emoji as raw UTF-8 bytes and is split inside the rune.
func TestC_CONTRACT_051_utf8raw_splits_inside_a_raw_rune(t *testing.T) {
	s := newMock(t, Config{})
	if ModeFor("mock/utf8raw") != "utf8raw" {
		t.Fatalf("utf8raw is not selectable")
	}
	p := s.chatStream("utf8raw")
	var joined []byte
	for _, seg := range p.segs {
		joined = append(joined, seg.Data...)
	}
	if !utf8.Valid(joined) || !strings.Contains(string(joined), "halo \U0001F44B dunia") {
		t.Fatalf("joined stream is not valid raw UTF-8 with the emoji: %q", joined)
	}
	if strings.Contains(string(joined), `\ud83d`) {
		t.Errorf("emoji was ASCII-escaped: %q", joined)
	}
	split := -1
	for i, seg := range p.segs {
		if !utf8.Valid(seg.Data) {
			split = i
			break
		}
	}
	if split < 0 || split+1 >= len(p.segs) {
		t.Fatalf("no segment ends inside a multibyte rune")
	}
	if !bytes.HasSuffix(p.segs[split].Data, []byte("halo \xf0\x9f")) || !bytes.HasPrefix(p.segs[split+1].Data, []byte("\x91\x8b dunia")) {
		t.Errorf("split is not after two bytes of the 4-byte rune: %q | %q", p.segs[split].Data, p.segs[split+1].Data)
	}
	// An extra of this port: selectable, but never advertised in the reference model listing.
	for _, m := range Modes {
		if m == "utf8raw" {
			t.Errorf("utf8raw must not be part of the reference Modes inventory")
		}
	}
}

// Every mode emits exactly the same bytes under every chunking plan, on every dialect.
func TestEveryModeEmitsExactBytesUnderEveryPlan(t *testing.T) {
	s := newMock(t, Config{})
	plans := fault.All(7)
	for dialect, path := range chatPaths {
		for _, stream := range []bool{true, false} {
			for _, mode := range Modes {
				s.Clear()
				base := post(t, s, path, reqBody("mock/"+mode, stream), nil, fault.Options{})
				if len(base.Body) == 0 && base.Status == 200 && mode != "empty" {
					t.Fatalf("%s %s stream=%v: empty body", dialect, mode, stream)
				}
				for _, p := range plans {
					if p.Name == "bytes" && dialect != "chat" {
						continue // byte-per-write on the large dialects only adds wall time
					}
					s.Clear()
					s.SetPlan(p)
					got := post(t, s, path, reqBody("mock/"+mode, stream), nil, fault.Options{})
					if got.Status != base.Status || !bytes.Equal(got.Body, base.Body) || got.TruncatedErr != nil {
						t.Fatalf("%s %s stream=%v plan=%s: bytes differ (status %d vs %d, err %v)\n got %q\nwant %q",
							dialect, mode, stream, p.Name, got.Status, base.Status, got.TruncatedErr, got.Body, base.Body)
					}
				}
				s.SetPlan(fault.Natural())
			}
		}
	}
}

func TestStreamTerminalsPerDialect(t *testing.T) {
	s := newMock(t, Config{})
	chat := post(t, s, "/v1/chat/completions", reqBody("mock/normal", true), nil, fault.Options{})
	if !strings.HasSuffix(string(chat.Body), "data: [DONE]\n\n") {
		t.Error("chat stream must end with [DONE]")
	}
	msg := post(t, s, "/v1/messages", reqBody("mock/normal", true), nil, fault.Options{})
	if !strings.HasSuffix(string(msg.Body), "event: message_stop\ndata: {\"type\": \"message_stop\"}\n\n") || strings.Contains(string(msg.Body), "[DONE]") {
		t.Errorf("messages stream terminal wrong: %q", msg.Body)
	}
	resp := post(t, s, "/v1/responses", reqBody("mock/normal", true), nil, fault.Options{})
	if !strings.Contains(string(resp.Body), "event: response.completed\n") {
		t.Errorf("responses stream lacks response.completed: %q", resp.Body)
	}
	nf := post(t, s, "/v1/responses", reqBody("mock/nofinish", true), nil, fault.Options{})
	if strings.Contains(string(nf.Body), "response.completed") {
		t.Error("nofinish responses stream must not complete")
	}
}

func TestPreStreamRejectionsAreRealStatuses(t *testing.T) {
	s := newMock(t, Config{})
	for _, stream := range []bool{false, true} {
		for mode, status := range map[string]int{"http500": 500, "http429": 429} {
			r := post(t, s, "/v1/chat/completions", reqBody("mock/"+mode, stream), nil, fault.Options{})
			if r.Status != status || r.Header.Get("Content-Type") != "application/json; charset=utf-8" || !strings.Contains(string(r.Body), `"error"`) {
				t.Errorf("%s stream=%v: status %d body %q", mode, stream, r.Status, r.Body)
			}
			if status == 429 && r.Header.Get("Retry-After") != "1" {
				t.Errorf("429 lacks Retry-After: 1")
			}
		}
	}
	// reference quirk: error and http429once reject only non-stream chat requests
	if r := post(t, s, "/v1/chat/completions", reqBody("mock/error", true), nil, fault.Options{}); r.Status != 200 {
		t.Errorf("chat error stream = %d, want 200 (reference)", r.Status)
	}
	if r := post(t, s, "/v1/chat/completions", reqBody("mock/error", false), nil, fault.Options{}); r.Status != 500 {
		t.Errorf("chat error non-stream = %d, want 500", r.Status)
	}
	s.Clear()
	a := post(t, s, "/v1/chat/completions", reqBody("mock/http429once", false), nil, fault.Options{})
	b := post(t, s, "/v1/chat/completions", reqBody("mock/http429once", false), nil, fault.Options{})
	if a.Status != 429 || b.Status != 200 {
		t.Errorf("http429once statuses %d,%d want 429,200", a.Status, b.Status)
	}
	if r := post(t, s, "/v1/messages", reqBody("mock/error", true), nil, fault.Options{}); r.Status != 500 {
		t.Errorf("messages error = %d", r.Status)
	}
}

func TestRecorderCapturesRawBodiesAndKeys(t *testing.T) {
	s := newMock(t, Config{})
	body := "{ \"model\" :\"mock/normal\",\n \"stream\":false,  \"zz\":1.0, \"aa\": 12345678901234567890 }"
	h := http.Header{}
	h.Set("Authorization", "Bearer fake-nvidia-k1")
	h.Set("X-Stainless-Lang", "go")
	post(t, s, "/v1/chat/completions", body, h, fault.Options{})
	h2 := http.Header{}
	h2.Set("X-Api-Key", "fake-anthropic-k1")
	post(t, s, "/v1/messages", reqBody("mock/tools", true), h2, fault.Options{})
	if _, err := (fault.Client{Addr: s.Addr()}).Do("GET", "/v1/models", http.Header{}, nil, fault.Options{}); err != nil {
		t.Fatal(err)
	}
	reqs := s.Requests()
	if len(reqs) != 3 {
		t.Fatalf("recorded %d requests", len(reqs))
	}
	if string(reqs[0].Body) != body {
		t.Errorf("body not byte-exact: %q", reqs[0].Body)
	}
	if reqs[0].KeyLabel != KeyLabel("Bearer fake-nvidia-k1") || len(reqs[0].KeyLabel) != 12 {
		t.Errorf("key label %q", reqs[0].KeyLabel)
	}
	if reqs[0].Header.Get("X-Stainless-Lang") != "go" || reqs[0].Model != "mock/normal" || reqs[0].Dialect != DialectChat {
		t.Errorf("record fields: %+v", reqs[0])
	}
	if reqs[1].KeyLabel != KeyLabel("fake-anthropic-k1") || !reqs[1].Stream || reqs[1].Mode != "tools" || reqs[1].Dialect != DialectMessages {
		t.Errorf("messages record: %+v", reqs[1])
	}
	if reqs[2].Dialect != DialectModels || reqs[2].KeyLabel != "" {
		t.Errorf("models record: %+v", reqs[2])
	}
	if len(s.Inference()) != 2 || len(s.RequestsTo("/v1/models")) != 1 {
		t.Error("filters wrong")
	}
	if !s.WaitDone(3, time.Second) {
		t.Error("requests never finished")
	}
	if got := s.Requests()[0]; got.Status != 200 || got.BytesSent == 0 || !got.Done {
		t.Errorf("outcome not recorded: %+v", got)
	}
}

func TestScriptedStepsPerKeyAndSequence(t *testing.T) {
	s := newMock(t, Config{})
	k1, k2 := KeyLabel("Bearer fake-k1"), KeyLabel("Bearer fake-k2")
	s.OnKey(k1, RateLimit("7"), Respond(200, `{"ok":1}`))
	s.OnKey(k2, InvalidKey())
	s.OnCall(Step{Status: 503, Body: []byte("x"), Times: 2})
	do := func(key string) *fault.Response {
		h := http.Header{}
		h.Set("Authorization", "Bearer "+key)
		return post(t, s, "/v1/chat/completions", reqBody("mock/normal", false), h, fault.Options{})
	}
	if r := do("fake-k1"); r.Status != 429 || r.Header.Get("Retry-After") != "7" {
		t.Errorf("k1 first: %d %v", r.Status, r.Header)
	}
	if r := do("fake-k2"); r.Status != 401 || !strings.Contains(string(r.Body), "invalid_api_key") {
		t.Errorf("k2: %d %s", r.Status, r.Body)
	}
	if r := do("fake-k1"); r.Status != 200 || string(r.Body) != `{"ok":1}` {
		t.Errorf("k1 second: %d %s", r.Status, r.Body)
	}
	for i := 0; i < 2; i++ {
		if r := do("fake-k3"); r.Status != 503 {
			t.Errorf("call queue use %d: %d", i, r.Status)
		}
	}
	if r := do("fake-k3"); r.Status != 200 || !strings.Contains(string(r.Body), "Hello from mock upstream.") {
		t.Errorf("fall through to mode: %d %s", r.Status, r.Body)
	}
	if s.Pending() != 0 {
		t.Errorf("pending %d", s.Pending())
	}
	if got := s.Requests()[0].Step; got != "429" {
		t.Errorf("step label %q", got)
	}
}

func TestErrorBodiesAndRetryAfterVariants(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	v := RetryAfterVariants(now)
	for _, k := range []string{"seconds", "zero", "negative", "float", "http-date", "past-date", "garbage", "huge", "padded", "one"} {
		if _, ok := v[k]; !ok {
			t.Errorf("missing Retry-After variant %s", k)
		}
	}
	s := newMock(t, Config{})
	s.OnCall(RateLimit(v["http-date"]), CloudflareChallenge(), QuotaExceeded(), PaymentRequired(), InvalidKeyNIM(), Forbidden(), ModelNotFound(), ServerError(502), RateLimit(""))
	want := []int{429, 403, 429, 402, 401, 403, 404, 502, 429}
	for i, st := range want {
		r := post(t, s, "/v1/chat/completions", reqBody("mock/normal", true), nil, fault.Options{})
		if r.Status != st {
			t.Fatalf("step %d: status %d want %d", i, r.Status, st)
		}
		switch i {
		case 0:
			if r.Header.Get("Retry-After") != v["http-date"] {
				t.Error("http-date Retry-After not sent")
			}
		case 1:
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") || !strings.Contains(string(r.Body), "cf-ray") || r.Header.Get("Cf-Ray") == "" {
				t.Errorf("cloudflare page wrong: %q", r.Body)
			}
		case 8:
			if r.Header.Get("Retry-After") != "" {
				t.Error("empty variant must omit the header")
			}
		}
	}
}

func TestFaultsResetHalfCloseStallNoHeaders(t *testing.T) {
	s := newMock(t, Config{})
	payload := strings.Repeat("data: x\n\n", 20)
	s.OnCall(ResetAfter(30, payload), HalfCloseAfter(30, payload), StallAfter(30, payload), NeverRespond())

	r := post(t, s, "/v1/chat/completions", reqBody("mock/normal", true), nil, fault.Options{})
	if r.TruncatedErr == nil || len(r.Body) > 30 {
		t.Errorf("reset: want truncated body <=30 bytes, got %d err %v", len(r.Body), r.TruncatedErr)
	}
	r = post(t, s, "/v1/chat/completions", reqBody("mock/normal", true), nil, fault.Options{})
	if r.TruncatedErr == nil || string(r.Body) != payload[:30] {
		t.Errorf("half-close: body %q err %v", r.Body, r.TruncatedErr)
	}
	// stall: the client reads 30 bytes and then aborts; the mock handler must notice
	r = post(t, s, "/v1/chat/completions", reqBody("mock/normal", true), nil, fault.Options{Abort: fault.AbortFIN, AfterBytes: 30})
	if string(r.Body) != payload[:30] || !r.Aborted {
		t.Errorf("stall: body %q aborted=%v", r.Body, r.Aborted)
	}
	if !s.WaitDone(3, 2*time.Second) {
		t.Fatal("stalled handler did not notice the client disconnect")
	}
	if !s.Requests()[2].ClientGone {
		t.Error("ClientGone not recorded for the aborted stall")
	}
	// no headers: client header timeout, then the connection closes
	_, err := fault.Client{Addr: s.Addr()}.Do("POST", "/v1/chat/completions", http.Header{}, []byte(reqBody("mock/normal", true)),
		fault.Options{HeaderTimeout: 100 * time.Millisecond})
	if err == nil {
		t.Error("never-respond step answered")
	}
	if !s.WaitConnsClosed(2 * time.Second) {
		t.Errorf("connections still open after client gave up: %+v", s.Conns())
	}
}

func TestReleaseWakesStalledHandlers(t *testing.T) {
	s := newMock(t, Config{})
	s.OnCall(NeverRespond())
	errc := make(chan error, 1)
	go func() {
		_, err := fault.Client{Addr: s.Addr()}.Do("POST", "/v1/chat/completions", http.Header{}, []byte(reqBody("mock/normal", true)), fault.Options{Timeout: 5 * time.Second})
		errc <- err
	}()
	if !s.WaitRequests(1, time.Second) {
		t.Fatal("request not seen")
	}
	s.Release()
	select {
	case err := <-errc:
		if err == nil {
			t.Error("released handler answered normally")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("client not woken by Release")
	}
}

func TestConnectionAccountingAndClientAbort(t *testing.T) {
	s := newMock(t, Config{SlowGap: 400 * time.Millisecond})
	// client RST mid-stream of the slow mode: the mock must see the disconnect
	r := post(t, s, "/v1/chat/completions", reqBody("mock/slow", true), nil, fault.Options{Abort: fault.AbortRST, AfterBytes: 10})
	if !r.Aborted {
		t.Fatal("client did not abort")
	}
	if !s.WaitDone(1, 3*time.Second) {
		t.Fatal("handler still running after client abort")
	}
	if !s.Requests()[0].ClientGone {
		t.Error("ClientGone not recorded")
	}
	if !s.WaitConnsClosed(2 * time.Second) {
		t.Errorf("open connections: %+v", s.Conns())
	}
	if st := s.Conns(); st.Opened != 1 || st.Closed != 1 {
		t.Errorf("conn stats %+v", st)
	}
}

func TestPlanOverrideOnStep(t *testing.T) {
	s := newMock(t, Config{})
	p := fault.Bytes()
	st := Stream(Chunk("data: a\n\n", 0), Chunk("data: b\n\n", 0))
	st.Plan = &p
	s.OnCall(st)
	r := post(t, s, "/v1/chat/completions", reqBody("mock/normal", true), nil, fault.Options{})
	if string(r.Body) != "data: a\n\ndata: b\n\n" {
		t.Errorf("body %q", r.Body)
	}
}

func TestOtherSurfaces(t *testing.T) {
	s := newMock(t, Config{})
	get := func(path string) *fault.Response {
		r, err := fault.Client{Addr: s.Addr()}.Do("GET", path, http.Header{}, nil, fault.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	m := get("/v1/models")
	var models struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(m.Body, &models); err != nil || len(models.Data) != len(Modes)+1 || models.Data[len(models.Data)-1].ID != "mock/default" {
		t.Errorf("models: %v %d", err, len(models.Data))
	}
	if r := get("/api/v1/models"); !strings.Contains(string(r.Body), `"pricing"`) || !strings.Contains(string(r.Body), ":free") {
		t.Errorf("openrouter catalog: %s", r.Body)
	}
	for path, frag := range map[string]string{"/api/v1/key": "is_free_tier", "/api/v1/credits": "total_credits", "/api/v1/keys": "mockhash1", "/api/v1/keys/abc": `"hash": "abc"`, "/v1/models/a/b": `"id": "a/b"`} {
		if r := get(path); r.Status != 200 || !strings.Contains(string(r.Body), frag) {
			t.Errorf("%s: %d %s", path, r.Status, r.Body)
		}
	}
	if r := get("/nope"); r.Status != 404 {
		t.Errorf("unknown route %d", r.Status)
	}
	e := post(t, s, "/v1/embeddings", `{"model":"m","input":["a","b","c"]}`, nil, fault.Options{})
	if !strings.Contains(string(e.Body), `"index": 2`) || strings.Contains(string(e.Body), `"index": 3`) {
		t.Errorf("embeddings: %s", e.Body)
	}
	if r := post(t, s, "/v1/chat/completions", "{not json", nil, fault.Options{}); r.Status != 400 {
		t.Errorf("invalid json: %d", r.Status)
	}
	s.SetModels([]byte(`{"data":[{"id":"custom"}]}`))
	if r := get("/v1/models"); string(r.Body) != `{"data":[{"id":"custom"}]}` {
		t.Errorf("override: %s", r.Body)
	}
	if r := post(t, s, "/v1/messages/count_tokens", `{"model":"m"}`, nil, fault.Options{}); !strings.Contains(string(r.Body), "input_tokens") {
		t.Errorf("count_tokens: %s", r.Body)
	}
}

func TestCloseIsIdempotentAndJoinsHandlers(t *testing.T) {
	s, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	s.OnCall(NeverRespond())
	go func() {
		_, _ = fault.Client{Addr: s.Addr()}.Do("POST", "/v1/chat/completions", http.Header{}, []byte(reqBody("mock/normal", true)), fault.Options{Timeout: 3 * time.Second})
	}()
	s.WaitRequests(1, time.Second)
	s.Close()
	s.Close()
	if st := s.Conns(); st.Open != 0 {
		t.Errorf("connections open after Close: %+v", st)
	}
}
