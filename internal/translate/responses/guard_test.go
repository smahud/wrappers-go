// Parity: common/compat.py:85-107; nvidia-python/src/main.py:3418-3441; nous/src/main.py:3782-3811; openrouter/src/main.py:1604-1626; tests/test_active_responses_fallback_continuation.py | TRANSLATIONS-003, TRANSLATIONS-004, CONTRACT-009, RESPONSES-007, RESPONSES-012
package responses

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/respstore"
)

const (
	nvidiaMsg = "Native response history is unavailable to the Chat adapter. Send the complete conversation input without previous_response_id."
	otherMsg  = "previous_response_id is unavailable to the Chat adapter. Retry with the full conversation in input and omit previous_response_id."
)

func TestC_TRANSLATIONS_003_FallbackExplicitTable(t *testing.T) {
	mk := func(s string) Payload {
		p, err := PayloadFromJSON([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	type row struct {
		status int
		body   string
		want   bool
	}
	rows := []row{
		{405, `{}`, true}, {501, `null`, true}, {405, `"anything"`, true},
		{404, `{"detail":"Not found"}`, true},
		{404, `"Not Found"`, true}, {404, `"404 not found"`, true},
		{404, `{"error":{"code":"route_not_found"}}`, true}, {404, `{"error":{"code":"endpoint_not_found"}}`, true},
		{404, `{"error":{"code":"path_not_allowed"}}`, true}, {404, `{"error":{"message":"Page Not Found"}}`, true},
		{404, `{"message":"unknown route"}`, true},
		// never: model / account 404, auth, quota, bad request, timeouts, conflicts, rate limit, 5xx, success
		{404, `{"error":{"code":"model_not_found","message":"The model does not exist"}}`, false},
		{404, `{"error":{"message":"Function 1 not found for account 2"}}`, false},
		{404, `{"error":{"message":"route not found for account X"}}`, false},
		{404, `{}`, false}, {404, `null`, false}, {404, `[]`, false}, {404, `"model x"`, false},
		{400, `{"detail":"Not found"}`, false}, {401, `{}`, false}, {402, `{}`, false}, {403, `{}`, false},
		{408, `{}`, false}, {409, `{}`, false}, {429, `{}`, false},
		{500, `{}`, false}, {502, `{}`, false}, {503, `{}`, false}, {504, `{}`, false},
		{200, `{}`, false}, {422, `{}`, false}, {410, `{}`, false},
	}
	for _, r := range rows {
		if got := FallbackAllowedFor(ModeAuto, true, r.status, mk(r.body)); got != r.want {
			t.Errorf("auto/openai %d %s = %v want %v", r.status, r.body, got, r.want)
		}
		// Mode native or chat, or an Anthropic upstream: never a fallback regardless of the status.
		if FallbackAllowedFor(ModeNative, true, r.status, mk(r.body)) || FallbackAllowedFor(ModeChat, true, r.status, mk(r.body)) ||
			FallbackAllowedFor(ModeAuto, false, r.status, mk(r.body)) {
			t.Errorf("%d %s: native/chat mode or Anthropic upstream must never fall back", r.status, r.body)
		}
	}
	// A malformed native error body (invalid JSON) is the caller's call: the parse error is surfaced.
	if _, err := PayloadFromJSON([]byte(`{"error":`)); err == nil {
		t.Fatal("invalid JSON must be reported")
	}
	if _, err := PayloadFromJSON([]byte(`   `)); err == nil {
		t.Fatal("empty body must be reported")
	}
	if FallbackAllowedFor(ModeAuto, true, 404, PayloadNone()) {
		t.Fatal("None payload")
	}
}

func TestC_TRANSLATIONS_004_GuardMessagesAndStyles(t *testing.T) {
	known := func(string, string) bool { return false }
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }

	// NVIDIA: applies to a truthy previous_response_id only.
	body, reject := PreviousResponseGuard(GuardNvidia, raw(`"resp_x"`), true, "p", known)
	if !reject {
		t.Fatal("unknown id must be rejected")
	}
	if string(body) != `{"error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"`+nvidiaMsg+`"}}` {
		t.Fatalf("nvidia body = %s", body)
	}
	for _, falsy := range []string{`""`, `null`, `0`, `false`, `[]`, `{}`} {
		if _, rej := PreviousResponseGuard(GuardNvidia, raw(falsy), true, "p", known); rej {
			t.Fatalf("NVIDIA: falsy %s is not a previous_response_id", falsy)
		}
	}
	if _, rej := PreviousResponseGuard(GuardNvidia, nil, false, "p", known); rej {
		t.Fatal("absent member")
	}

	// Nous and OpenRouter: any non-null value, empty string included.
	for _, st := range []GuardStyle{GuardNous, GuardOpenRouter} {
		body, rej := PreviousResponseGuard(st, raw(`"resp_x"`), true, "p", known)
		if !rej || string(body) != `{"error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"`+otherMsg+`"}}` {
			t.Fatalf("style %d: %s %v", st, body, rej)
		}
		if _, rej := PreviousResponseGuard(st, raw(`""`), true, "p", known); !rej {
			t.Fatalf("style %d: an empty string is not None", st)
		}
		if _, rej := PreviousResponseGuard(st, raw(`null`), true, "p", known); rej {
			t.Fatalf("style %d: null is None", st)
		}
		if _, rej := PreviousResponseGuard(st, nil, false, "p", known); rej {
			t.Fatalf("style %d: absent", st)
		}
	}
	// The message always contains "full conversation" (NVIDIA: "complete conversation" + Nous: "full conversation").
	var env struct {
		Error struct{ Message string }
	}
	_ = json.Unmarshal(PreviousResponseNotFoundBody(otherMsg), &env)
	if env.Error.Message != otherMsg {
		t.Fatalf("envelope = %+v", env)
	}
	// A non-string id is looked up by its Python str().
	var seen string
	PreviousResponseGuard(GuardNous, raw(`123`), true, "p", func(_, id string) bool { seen = id; return true })
	if seen != "123" {
		t.Fatalf("lookup id = %q", seen)
	}
}

func TestC_TRANSLATIONS_004_GuardAgainstStore(t *testing.T) {
	now := time.Unix(10_000, 0)
	store := respstore.New(respstore.Config{MaxEntries: 10, MaxBytes: 1 << 20, TTLSec: 60, Variant: respstore.VariantNvidia, Now: func() time.Time { return now }})
	store.Put("tenant-a", "resp_known", []json.RawMessage{json.RawMessage(`{"role":"user","content":"hi"}`)})
	store.Put("tenant-a", "resp_empty", nil) // an EMPTY history is known
	lookup := store.Has
	prev := func(id string) json.RawMessage { b, _ := json.Marshal(id); return b }

	if _, rej := PreviousResponseGuard(GuardNvidia, prev("resp_known"), true, "tenant-a", lookup); rej {
		t.Fatal("known id proceeds to the adapter")
	}
	if _, rej := PreviousResponseGuard(GuardNvidia, prev("resp_empty"), true, "tenant-a", lookup); rej {
		t.Fatal("a stored empty history counts as known")
	}
	if _, rej := PreviousResponseGuard(GuardNvidia, prev("resp_never"), true, "tenant-a", lookup); !rej {
		t.Fatal("never stored")
	}
	// RESPONSES-007/012: another tenant's id and an expired id are unknown.
	if _, rej := PreviousResponseGuard(GuardNvidia, prev("resp_known"), true, "tenant-b", lookup); !rej {
		t.Fatal("foreign tenant must be rejected exactly like an unknown id")
	}
	now = now.Add(61 * time.Second)
	if _, rej := PreviousResponseGuard(GuardNvidia, prev("resp_known"), true, "tenant-a", lookup); !rej {
		t.Fatal("age 61 vs TTL 60 is unknown")
	}
}

func TestC_RESPONSES_012_ExpiredOrForeignRejectedBeforeAnyChatRequest(t *testing.T) {
	// The decision sequence of the handler: fallback approved (404 route error) -> guard -> reject => no chat request.
	now := time.Unix(1, 0)
	store := respstore.New(respstore.Config{MaxEntries: 10, MaxBytes: 1 << 20, TTLSec: 60, Variant: respstore.VariantNvidia, Now: func() time.Time { return now }})
	store.Put("tenant-a", "r1", []json.RawMessage{json.RawMessage(`{"role":"user","content":"x"}`)})
	comp := NewCompat(nil, 300, nil)
	p, _ := PayloadFromJSON([]byte(`{"detail":"Not found"}`))
	chatRequests := 0
	handle := func(principal, id string) int {
		ok, err := comp.FallbackAllowed(404, p)
		if err != nil || !ok {
			t.Fatal("fallback must be approved for the route 404")
		}
		idRaw, _ := json.Marshal(id)
		if body, rej := PreviousResponseGuard(GuardNvidia, idRaw, true, principal, store.Has); rej {
			_ = body
			return 400
		}
		chatRequests++
		return 200
	}
	if handle("tenant-a", "r1") != 200 || chatRequests != 1 {
		t.Fatal("own fresh history proceeds")
	}
	if handle("tenant-b", "r1") != 400 || chatRequests != 1 {
		t.Fatal("tenant mismatch: 400 and no chat request")
	}
	now = now.Add(61 * time.Second)
	if handle("tenant-a", "r1") != 400 || chatRequests != 1 {
		t.Fatal("expired: 400 and no chat request")
	}
}

func TestC_CONTRACT_009_FallbackScopeAndModes(t *testing.T) {
	route404, _ := PayloadFromJSON([]byte(`{"detail":"Not found"}`))
	modelErr, _ := PayloadFromJSON([]byte(`{"error":{"code":"model_not_found","message":"no such model"}}`))
	envs := func(layer, mode string) *Compat { return NewCompat(envFunc(&layer, &mode), 300, nil) }

	// Fallback only in mode auto on an OpenAI-dialect upstream.
	for _, c := range []struct {
		layer, mode string
		want        bool
	}{{"1", "auto", true}, {"1", "native", false}, {"1", "chat", false}, {"2", "auto", false}, {"2", "chat", false}} {
		got, err := envs(c.layer, c.mode).FallbackAllowed(404, route404)
		if err != nil || got != c.want {
			t.Fatalf("layer %s mode %s: %v %v want %v", c.layer, c.mode, got, err, c.want)
		}
	}
	// Mode chat forces the legacy adapter (never native) but is itself not a "fallback".
	if native, _ := envs("1", "chat").UseNativeUpstream(); native {
		t.Fatal("mode chat forces the adapter")
	}
	// An invalid mode raises ValueError at validation and at the decision.
	if _, err := envs("1", "bogus").FallbackAllowed(404, route404); err == nil {
		t.Fatal("invalid mode must raise")
	}
	if _, err := envs("1", "bogus").Validate(); err == nil {
		t.Fatal("invalid mode must fail validation")
	}
	// 405 / 501 qualify; 405 and 501 even with a model-style body.
	for _, st := range []int{405, 501} {
		if !FallbackAllowedFor(ModeAuto, true, st, modelErr) {
			t.Fatalf("%d must qualify", st)
		}
	}
	// Model/account 404, generic 400, 408, 5xx, 401/403/quota never qualify.
	for _, st := range []int{400, 401, 402, 403, 408, 429, 500, 502, 503} {
		if FallbackAllowedFor(ModeAuto, true, st, route404) {
			t.Fatalf("%d must never qualify", st)
		}
	}
	if FallbackAllowedFor(ModeAuto, true, 404, modelErr) {
		t.Fatal("a model 404 must stay a model error")
	}
	// When the fallback is used and the history is unknown, the 400 envelope is the exact NVIDIA message.
	body, rej := PreviousResponseGuard(GuardNvidia, []byte(`"resp_gone"`), true, "p", func(string, string) bool { return false })
	if !rej || string(body) != `{"error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"Native response history is unavailable to the Chat adapter. Send the complete conversation input without previous_response_id."}}` {
		t.Fatalf("%s %v", body, rej)
	}
}
