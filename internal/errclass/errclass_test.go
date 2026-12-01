// Parity: common/model/errors.py; common/translations/shared.py:299-464; nvidia-python/src/main.py:1983-2007 | KEYPOOL-018, KEYPOOL-045, KEYPOOL-046, KEYPOOL-047, MODEL-058, TRANSLATIONS-047, CONTRACT-011, CONTRACT-012
package errclass

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

var fixedNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func TestC_KEYPOOL_046_parse_retry_after_and_retriable(t *testing.T) {
	future := fixedNow.Add(90 * time.Second).Format(http.TimeFormat)
	past := fixedNow.Add(-90 * time.Second).Format(http.TimeFormat)
	cases := []struct {
		name string
		h    http.Header
		body string
		def  int
		want int
	}{
		{"int header", hdr("Retry-After", "7"), "", 65, 7},
		{"zero header is floored to 1", hdr("Retry-After", "0"), "", 65, 1},
		{"negative header is floored to 1", hdr("Retry-After", "-5"), "", 65, 1},
		{"padded int", hdr("Retry-After", " 12 "), "", 65, 12},
		{"http date in the future", hdr("Retry-After", future), "", 65, 90},
		{"http date in the past falls through to default", hdr("Retry-After", past), "", 65, 65},
		{"garbage header falls through to body", hdr("Retry-After", "soon"), `{"retry_after": 9}`, 65, 9},
		{"garbage header and no body", hdr("Retry-After", "soon"), "", 65, 65},
		{"body retry_after", nil, `{"retry_after": 11}`, 65, 11},
		{"body retry_after_seconds float", nil, `{"retry_after_seconds": 3.9}`, 65, 3},
		{"body retry-after string", nil, `{"retry-after": "14"}`, 65, 14},
		{"nested error object", nil, `{"error": {"retry_after": 21}}`, 65, 21},
		{"error object wins over top level", nil, `{"retry_after": 5, "error": {"message": "x"}}`, 65, 65},
		{"body zero is floored to 1", nil, `{"retry_after": 0}`, 65, 1},
		{"unparseable body value falls to default", nil, `{"retry_after": "abc"}`, 65, 65},
		{"null body value falls to default", nil, `{"retry_after": null}`, 65, 65},
		{"list body value falls to default", nil, `{"retry_after": [1]}`, 65, 65},
		{"custom default", nil, `{}`, 15, 15},
		{"default floored to 1", nil, `{}`, 0, 1},
		{"header beats body", hdr("Retry-After", "4"), `{"retry_after": 99}`, 65, 4},
		{"non-object body is ignored", nil, `[1,2]`, 65, 65},
	}
	for _, c := range cases {
		got := ParseRetryAfter(c.h, PayloadFromBody([]byte(c.body)), c.def, fixedNow)
		if got != c.want {
			t.Errorf("%s: got %d want %d", c.name, got, c.want)
		}
	}
	// The original tries four header casings; the Header map canonicalises all of them.
	for _, name := range []string{"Retry-After", "retry-after", "Retry-after", "RETRY-AFTER"} {
		h := http.Header{}
		h.Set(name, "8")
		if got := ParseRetryAfter(h, Payload{}, 65, fixedNow); got != 8 {
			t.Errorf("casing %q: got %d", name, got)
		}
	}
	for status, want := range map[int]bool{
		429: true, 500: true, 502: true, 599: true, 408: true, 409: true,
		400: false, 401: false, 403: false, 404: false, 410: false, 422: false, 425: false, 200: false, 499: false,
	} {
		if IsRetriableStatus(status) != want {
			t.Errorf("IsRetriableStatus(%d) != %v", status, want)
		}
	}
}

func TestC_TRANSLATIONS_047_retry_after_cooldown_heuristic(t *testing.T) {
	// parse_retry_after (shared)
	if got := ParseRetryAfter(hdr("Retry-After", "0"), Payload{}, 65, fixedNow); got != 1 {
		t.Fatalf("shared parser must floor 0 to 1, got %d", got)
	}
	if got := ParseRetryAfter(nil, PayloadFromBody([]byte(`{"error":{"retry-after":"6"}}`)), 65, fixedNow); got != 6 {
		t.Fatalf("nested body key: %d", got)
	}
	// NVIDIA-local _parse_retry_after(value, 65)
	future := fixedNow.Add(120 * time.Second).Format(http.TimeFormat)
	past := fixedNow.Add(-120 * time.Second).Format(http.TimeFormat)
	nv := []struct {
		v       string
		present bool
		want    int
	}{
		{"", false, 65}, {"", true, 65}, {"   ", true, 65}, {"0", true, 0}, {"5", true, 5}, {"7", true, 7},
		{"65", true, 65}, {"3600", true, 3600}, {"-3", true, 0}, {future, true, 120}, {past, true, 0}, {"nonsense", true, 65},
		{"Sun, 06 Nov 1994 08:49:37 -0000", true, 0},
	}
	for _, c := range nv {
		if got := ParseRetryAfterNvidia(c.v, c.present, fixedNow); got != c.want {
			t.Errorf("ParseRetryAfterNvidia(%q,%v) = %d want %d", c.v, c.present, got, c.want)
		}
	}
	// should_cooldown_key table.
	body := func(s string) Payload { return PayloadFromBody([]byte(s)) }
	sc := []struct {
		name   string
		status int
		p      Payload
		want   bool
	}{
		{"429 capacity marker no deployments", 429, body(`{"error":{"message":"No deployments available for selected model"}}`), false},
		{"404 capacity marker cooldown_list", 404, body(`{"error":{"message":"model in cooldown_list"}}`), false},
		{"429 invalid model name", 429, PayloadFromText("Invalid model name passed"), false},
		{"429 model unavailable", 429, PayloadFromText("model unavailable"), false},
		{"401 anti-bot html", 401, PayloadFromText("<!DOCTYPE html><html>cf-ray</html>"), false},
		{"403 anti-bot html", 403, PayloadFromText("<html>blocked</html>"), false},
		{"403 harness gated", 403, body(`{"error":{"message":"x is only available on agentic harnesses"}}`), false},
		{"403 region", 403, body(`{"error":{"message":"not available in your region"}}`), false},
		{"403 names a model id", 403, PayloadFromText("access to meta/llama-3.1-8b is restricted"), false},
		{"403 model id but with url", 403, PayloadFromText("see https://x/y for meta/llama"), true},
		{"403 api key text stays a key failure", 403, PayloadFromText("your api key is banned, only available on x"), true},
		{"403 banned", 403, PayloadFromText("key banned"), true},
		{"401 invalid", 401, body(`{"error":{"message":"invalid api key"}}`), true},
		{"402 quota", 402, body(`{"error":{"message":"quota exceeded"}}`), true},
		{"429 empty object", 429, body(`{}`), true},
		{"503 empty object", 503, body(`{}`), true},
		{"408", 408, Payload{}, true},
		{"409", 409, Payload{}, true},
		{"400 empty", 400, body(`{}`), false},
		{"404 plain", 404, PayloadFromText("not found"), false},
		{"200 error envelope rate limit", 200, body(`{"error":{"message":"Rate limit reached"}}`), true},
		{"200 envelope quota (top level message)", 200, body(`{"message":"monthly QUOTA used"}`), true},
		{"200 envelope too many requests", 200, body(`{"error":{"message":"Too many requests"}}`), true},
		{"200 envelope unrelated", 200, body(`{"error":{"message":"bad input"}}`), false},
		{"200 text body", 200, PayloadFromText("rate limit"), false},
	}
	for _, c := range sc {
		if got := ShouldCooldownKey(c.status, c.p); got != c.want {
			t.Errorf("%s: ShouldCooldownKey(%d) = %v want %v", c.name, c.status, got, c.want)
		}
	}
}

func TestC_KEYPOOL_045_should_cooldown_key_policy(t *testing.T) {
	// Evaluation order: capacity carve-out, anti-bot, model-scoped 403, then status rules.
	cases := []struct {
		status int
		body   string
		want   bool
	}{
		{429, `{"error":{"message":"The selected model is overloaded"}}`, false},
		{404, `{"error":"no deployments available"}`, false},
		{401, `<!doctype html>`, false},
		{402, `<html>`, false},
		{403, `<?xml version="1.0"?>`, false},
		{403, `{"error":{"message":"model is currently not served"}}`, false},
		{403, `{"error":{"message":"forbidden"}}`, true},
		{429, `{}`, true}, {401, `{}`, true}, {402, `{}`, true},
		{408, `{}`, true}, {409, `{}`, true}, {500, `{}`, true}, {599, `{}`, true},
		{400, `{}`, false}, {404, `{}`, false}, {410, `{}`, false}, {422, `{}`, false},
	}
	for _, c := range cases {
		if got := ShouldCooldownKey(c.status, PayloadFromBody([]byte(c.body))); got != c.want {
			t.Errorf("status %d body %q: got %v want %v", c.status, c.body, got, c.want)
		}
	}
}

func TestC_KEYPOOL_047_anti_bot_never_cools(t *testing.T) {
	yes := []string{
		"<!DOCTYPE html><html></html>", "  \n<html lang=en>", "<?xml version='1.0'?>",
		"attention required cf-ray: 8a1b", "challenge cf-chl-bypass",
		"The site used Cloudflare to restrict access", "Upstream anti-bot protection blocked the request",
		"cloudflare says: access denied", "just a moment please, verify you are human",
		"captcha required; security check",
	}
	no := []string{"access denied", "cloudflare", "captcha", "Invalid API key", "", "rate limit exceeded"}
	for _, s := range yes {
		if !LooksAntiBot(PayloadFromText(s)) {
			t.Errorf("expected anti-bot: %q", s)
		}
	}
	for _, s := range no {
		if LooksAntiBot(PayloadFromText(s)) {
			t.Errorf("single generic marker must not be enough: %q", s)
		}
	}
	// JSON bodies go through error_text (json.dumps) so markers inside values are seen,
	// but an object never "starts with" an HTML prefix.
	if !LooksAntiBot(PayloadFromBody([]byte(`{"error":"blocked by cf-ray 123"}`))) {
		t.Error("strong marker inside a JSON body must be detected")
	}
	if LooksAntiBot(PayloadFromBody([]byte(`{"error":"<html>"}`))) {
		t.Error("a JSON object does not start with an html prefix")
	}
	// A 402/403 so detected is transient, retried on the next key, never punished, never cooled.
	for _, st := range []int{402, 403} {
		p := PayloadFromText("<!doctype html><html>cf-ray</html>")
		c := ClassifyUpstream(st, p)
		if c.State != StateTransientFailure || c.ReasonCode != "ANTI_BOT_CHALLENGE" || !c.RetrySameModel || c.RotateKey || c.AccountScoped {
			t.Errorf("status %d anti-bot classification wrong: %+v", st, c)
		}
		if ShouldCooldownKey(st, p) {
			t.Errorf("status %d anti-bot must not cool", st)
		}
	}
	// The 4000-character truncation applies to the searched text.
	long := strings.Repeat("x", 4001) + "cf-ray"
	if LooksAntiBot(PayloadFromText(long)) {
		t.Error("marker beyond 4000 characters is not seen")
	}
}

type classCase struct {
	status         int
	body           string
	state          State
	reason         string
	retry, rotate  bool
	hard, accScope bool
}

func TestC_KEYPOOL_018_shared_classification_table(t *testing.T) {
	cases := []classCase{
		{200, "", StateAvailable, "OK", false, false, false, false},
		{204, "", StateAvailable, "OK", false, false, false, false},
		{401, "bad", StateInvalidCredential, "INVALID_CREDENTIAL", true, true, false, true},
		{402, "payment", StateAccountUnavailable, "ACCOUNT_QUOTA_EXHAUSTED", true, true, false, true},
		{402, "<html>cf-ray", StateTransientFailure, "ANTI_BOT_CHALLENGE", true, false, false, false},
		{403, "nope", StateAccountForbidden, "AUTH_OR_PERMISSION", true, true, false, true},
		{403, "<!doctype html>", StateTransientFailure, "ANTI_BOT_CHALLENGE", true, false, false, false},
		{404, "Function 'x': Not found for account 'y'", StateAccountUnavailable, "NOT_DEPLOYED_FOR_ACCOUNT", true, true, false, true},
		{404, "the function is unavailable for account foo", StateAccountUnavailable, "NOT_DEPLOYED_FOR_ACCOUNT", true, true, false, true},
		{404, "Page Not Found", StateWrongRoute, "UPSTREAM_ROUTE_NOT_FOUND", false, false, false, false},
		{404, "no such route", StateWrongRoute, "UPSTREAM_ROUTE_NOT_FOUND", false, false, false, false},
		{404, "model missing", StateUnknown, "MODEL_NOT_FOUND_OR_UNAVAILABLE", false, false, false, false},
		{410, "this model reached end of life", StateGloballyRetired, "PROVIDER_EOL", false, false, true, false},
		{410, "sunset", StateGloballyRetired, "PROVIDER_EOL", false, false, true, false},
		{410, "gone", StateUnknown, "HTTP_410_UNCONFIRMED", false, false, false, false},
		{429, "model overloaded", StateModelRateLimited, "MODEL_OR_DEPLOYMENT_RATE_LIMIT", true, true, false, false},
		{429, "deployment busy", StateModelRateLimited, "MODEL_OR_DEPLOYMENT_RATE_LIMIT", true, true, false, false},
		{429, "no capacity", StateModelRateLimited, "MODEL_OR_DEPLOYMENT_RATE_LIMIT", true, true, false, false},
		{429, "slow down", StateKeyRateLimited, "KEY_RATE_LIMIT", true, true, false, true},
		{408, "", StateNetworkTimeout, "NETWORK_OR_TIMEOUT", true, true, false, false},
		{0, "", StateNetworkTimeout, "NETWORK_OR_TIMEOUT", true, true, false, false},
		{425, "", StateTransientFailure, "NETWORK_OR_TIMEOUT", true, true, false, false},
		{500, "", StateTransientFailure, "UPSTREAM_TRANSIENT", true, true, false, false},
		{503, "", StateTransientFailure, "UPSTREAM_TRANSIENT", true, true, false, false},
		{400, "", StateCapabilityMismatch, "INVALID_REQUEST_OR_PARAMETER", false, false, false, false},
		{422, "", StateCapabilityMismatch, "INVALID_REQUEST_OR_PARAMETER", false, false, false, false},
		{409, "", StateUnknown, "HTTP_409", false, false, false, false},
		{418, "", StateUnknown, "HTTP_418", false, false, false, false},
		{301, "", StateUnknown, "HTTP_301", false, false, false, false},
	}
	for _, c := range cases {
		got := ClassifyUpstream(c.status, PayloadFromText(c.body))
		want := Classification{c.state, c.reason, c.retry, c.rotate, c.hard, c.accScope}
		if got != want {
			t.Errorf("status %d body %q:\n got  %+v\n want %+v", c.status, c.body, got, want)
		}
	}
	// NVIDIA manifest rules actually used (body needle present) take precedence.
	nv := ManifestFor("nvidia")
	mc := []struct {
		status int
		body   string
		want   Classification
	}{
		{404, "Not found for account 'abc'", Classification{StateAccountUnavailable, "NOT_DEPLOYED_FOR_ACCOUNT", true, true, false, true}},
		{404, "Specified function in account 'abc' is not found", Classification{StateAccountUnavailable, "NOT_DEPLOYED_FOR_ACCOUNT", true, true, false, true}},
		{404, "page not found", Classification{StateWrongRoute, "wrong_route", false, false, false, false}},
		{410, "model end of life", Classification{StateGloballyRetired, "globally_retired", false, false, true, false}},
	}
	for _, c := range mc {
		if got := ClassifyProvider(nv, c.status, PayloadFromText(c.body)); got != c.want {
			t.Errorf("manifest %d %q: got %+v want %+v", c.status, c.body, got, c.want)
		}
	}
	// Rules without body_contains are ignored: 401 falls to the shared classifier.
	if got := ClassifyProvider(nv, 401, PayloadFromText("x")); got != ClassifyUpstream(401, PayloadFromText("x")) {
		t.Errorf("body-less rule must be ignored: %+v", got)
	}
	// Providers without a manifest use the shared classifier.
	if got := ClassifyProvider(ManifestFor("openrouter"), 404, PayloadFromText("page not found")); got.ReasonCode != "UPSTREAM_ROUTE_NOT_FOUND" {
		t.Errorf("openrouter: %+v", got)
	}
}

func TestC_MODEL_058_provider_classification_and_manifest_precedence(t *testing.T) {
	// Manifest rule wins over the generic classifier when status and needle match (case-insensitive).
	nous := ManifestFor("nous")
	got := ClassifyProvider(nous, 404, PayloadFromText("Resource NOT FOUND FOR ACCOUNT x"))
	if got.State != StateAccountUnavailable || got.ReasonCode != "account_unavailable" || !got.RetrySameModel || !got.RotateKey || !got.AccountScoped {
		t.Errorf("nous manifest rule (reason code defaults to the state): %+v", got)
	}
	// A needle for another status does not match.
	got = ClassifyProvider(nous, 410, PayloadFromText("sunset"))
	if got.ReasonCode != "PROVIDER_EOL" {
		t.Errorf("410 without 'end of life' falls to the generic table: %+v", got)
	}
	// Custom manifest document: invalid states are skipped, empty-needle rules are ignored,
	// reason_code defaults to rule.reason_code then state.
	doc := `{"rules":[
	  {"status":404,"body_contains":"zzz","state":"not_a_state","rotate_key":true},
	  {"status":404,"body_contains":"zzz","state":"deprecated","reason_code":"R1","retry_same_model":true},
	  {"status":500,"state":"transient_failure"}]}`
	m := ParseManifest("x", []byte(doc))
	if len(m.Rules) != 3 {
		t.Fatalf("rules: %d", len(m.Rules))
	}
	got = ClassifyProvider(m, 404, PayloadFromText("ZZZ here"))
	if got.State != StateDeprecated || got.ReasonCode != "R1" || !got.RetrySameModel || got.AccountScoped {
		t.Errorf("custom manifest: %+v", got)
	}
	if got := ClassifyProvider(m, 500, PayloadFromText("")); got.ReasonCode != "UPSTREAM_TRANSIENT" {
		t.Errorf("body-less rule ignored: %+v", got)
	}
	if m := ParseManifest("x", []byte("[]")); len(m.Rules) != 0 {
		t.Error("non-object manifest is the empty manifest")
	}
	// JSON payload: error_text is json.dumps(ensure_ascii=False): matching sees nested text.
	p := PayloadFromBody([]byte(`{"error":{"message":"Model quota exceeded","code":429}}`))
	if c := ClassifyUpstream(429, p); c.State != StateModelRateLimited {
		t.Errorf("dict payload: %+v", c)
	}
	// The searched text is capped at 4000 characters.
	late := PayloadFromText(strings.Repeat("a", 4000) + "model")
	if c := ClassifyUpstream(429, late); c.State != StateKeyRateLimited {
		t.Errorf("text beyond 4000 chars must not be searched: %+v", c)
	}
	// Retryable (nvidia _classify_retry): flag first, then the state list.
	if !(Classification{State: StateAccountForbidden}).Retryable() || (Classification{State: StateWrongRoute}).Retryable() {
		t.Error("Retryable state list")
	}
}

func TestPayloadDumpMatchesPython(t *testing.T) {
	p := PayloadFromBody([]byte(`{"b": 1, "a": [true, null, 1.50, "é\n\u0001"], "n": {"x": 1e2}, "b": 2}`))
	want := `{"b": 2, "a": [true, null, 1.5, "é\n\u0001"], "n": {"x": 100.0}}`
	if p.Text() != want {
		t.Errorf("got  %s\nwant %s", p.Text(), want)
	}
	for in, want := range map[float64]string{1e16: "1e+16", 1.5e-5: "1.5e-05", 0.0001: "0.0001", 123456789.0: "123456789.0", 1e15: "1000000000000000.0"} {
		if got := pyFloatRepr(in); got != want {
			t.Errorf("pyFloatRepr(%v) = %s want %s", in, got, want)
		}
	}
}

func TestC_CONTRACT_011_all_key_retry_classification(t *testing.T) {
	// Actual retriable classification (classify_upstream_error).
	retry := map[int]bool{401: true, 402: true, 403: true, 408: true, 425: true, 0: true, 429: true,
		500: true, 502: true, 503: true, 504: true,
		400: false, 422: false, 410: false, 409: false, 404: false}
	for st, want := range retry {
		if got := ClassifyUpstream(st, PayloadFromText("")).RetrySameModel; got != want {
			t.Errorf("status %d retriable = %v want %v", st, got, want)
		}
	}
	if !ClassifyUpstream(404, PayloadFromText("not found for account x")).RetrySameModel {
		t.Error("404 not found for account is retriable")
	}
	if !ClassifyUpstream(404, PayloadFromText("function f for account a")).RetrySameModel {
		t.Error("404 'function ... for account' is retriable")
	}
	if ClassifyUpstream(404, PayloadFromText("unknown model")).RetrySameModel {
		t.Error("other 404 is not retriable")
	}
	// Failure builders: NVIDIA retry decision and the per-provider cooldown eligibility.
	nv := Classify(ProviderNvidia, 503, nil, []byte("boom"), "m", fixedNow)
	if !nv.Retry || nv.CoolKey || nv.Status != 503 {
		t.Errorf("nvidia 503: %+v", nv)
	}
	nv = Classify(ProviderNvidia, 404, nil, []byte("Specified function in account 'a' is not found"), "m", fixedNow)
	if !nv.Retry || nv.Class.ReasonCode != "NOT_DEPLOYED_FOR_ACCOUNT" {
		t.Errorf("nvidia 404 account: %+v", nv)
	}
	if nv = Classify(ProviderNvidia, 400, nil, []byte("bad"), "m", fixedNow); nv.Retry {
		t.Error("nvidia 400 is not retried")
	}
	nv = Classify(ProviderNvidia, 429, hdr("Retry-After", "5"), []byte("slow"), "m", fixedNow)
	if !nv.Retry || nv.RetryAfter != 5 || nv.Body != "slow" {
		t.Errorf("nvidia 429: %+v", nv)
	}
	if nv = Classify(ProviderNvidia, 429, nil, nil, "m", fixedNow); nv.RetryAfter != 65 {
		t.Errorf("nvidia 429 default: %+v", nv)
	}
	or := Classify(ProviderOpenRouter, 429, hdr("Retry-After", "3"), []byte(`{"error":{"message":"x"}}`), "m", fixedNow)
	if !or.Retry || !or.CoolKey || or.RetryAfter != 3 {
		t.Errorf("openrouter 429: %+v", or)
	}
	or = Classify(ProviderOpenRouter, 503, hdr("Retry-After", "30"), []byte(`{}`), "m", fixedNow)
	if or.RetryAfter != 0 || !or.CoolKey || !or.Retry {
		t.Errorf("openrouter 503 ignores upstream Retry-After: %+v", or)
	}
	or = Classify(ProviderOpenRouter, 409, nil, []byte(`{}`), "m", fixedNow)
	if !or.Retry || !or.CoolKey {
		t.Errorf("openrouter 409 retriable by status: %+v", or)
	}
	ns := Classify(ProviderNous, 409, nil, []byte(`{}`), "m", fixedNow)
	if ns.Retry || ns.CoolKey {
		t.Errorf("nous 409 is not retriable (classifier): %+v", ns)
	}
	ns = Classify(ProviderNous, 429, nil, []byte(`{"error":{"message":"No deployments available"}}`), "m", fixedNow)
	if !ns.Retry || ns.CoolKey || !ns.ModelScoped || ns.CapacityRetryAfter != 15 || ns.RetryAfter != 65 {
		t.Errorf("nous capacity 429: %+v", ns)
	}
	ns = Classify(ProviderNous, 429, nil, []byte(`{"error":{"message":"No deployments available"}}`), "", fixedNow)
	if ns.ModelScoped || ns.CoolKey {
		t.Errorf("nous capacity without model id: %+v", ns)
	}
	ns = Classify(ProviderNous, 401, hdr("Retry-After", "20"), []byte(`{}`), "m", fixedNow)
	if !ns.CoolKey || ns.RetryAfter != 20 {
		t.Errorf("nous 401: %+v", ns)
	}
	tr := Transport(ProviderOpenRouter, strings.Repeat("e", 300), "m")
	if tr.Status != 0 || len(tr.Reason) != 100 || !tr.Retry || tr.Model != "" {
		t.Errorf("openrouter transport carries no model: %+v", tr)
	}
	if pl := PlanOpenRouter(Transport(ProviderOpenRouter, "timeout", "m"), nil, 2); pl.Scope != ScopeKey || pl.Seconds != 15 || pl.Reason != "timeout" {
		t.Errorf("openrouter timeout with a model is a whole-key 15 s block: %+v", pl)
	}
	nt := Transport(ProviderNous, "timeout", "m")
	want := Classify(ProviderNous, 502, nil, []byte(`{"error":{"type":"api_error","message":"Upstream connection error: timeout","code":"upstream_connection_error"}}`), "m", fixedNow)
	if nt.Status != 502 || !nt.CoolKey || !nt.Retry || nt.RetryAfter != 65 || nt.Model != "m" || nt.CoolKey != want.CoolKey || nt.RetryAfter != want.RetryAfter {
		t.Errorf("nous transport = synthetic 502: %+v want %+v", nt, want)
	}
	if pl := PlanNous(nt, nil); pl.Scope != ScopeModel || pl.Seconds != 65 || pl.Reason != "model_transient" {
		t.Errorf("nous transport with a model: %+v", pl)
	}
	if pl := PlanNous(Transport(ProviderNous, "boom", ""), nil); pl.Scope != ScopeKey || pl.Seconds != 65 || pl.Reason != "transient" {
		t.Errorf("nous transport without a model: %+v", pl)
	}
	// Jittered backoff: base*attempt + uniform(0, base).
	if got := BackoffSeconds(0.25, 2, 0.5); got != 0.625 {
		t.Errorf("backoff %v", got)
	}
	if got := BackoffSeconds(0.25, 1, 0); got != 0.25 {
		t.Errorf("backoff %v", got)
	}
}

func envMap(m map[string]string) EnvFunc {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestC_CONTRACT_012_cooldown_clamp_and_plans(t *testing.T) {
	// Clamp to [1, KEY_COOLDOWN_MAX_SEC=300]; a falsy 0 becomes 1.
	for in, want := range map[int]int{0: 1, -5: 1, 1: 1, 65: 65, 300: 300, 301: 300, 99999: 300} {
		if got := ClampCooldown(in, nil); got != want {
			t.Errorf("clamp(%d)=%d want %d", in, got, want)
		}
	}
	if got := ClampCooldown(500, envMap(map[string]string{"KEY_COOLDOWN_MAX_SEC": "100"})); got != 100 {
		t.Errorf("env max: %d", got)
	}
	// OpenRouter plans: 429 -> retry_after (default 65); model scoped when a model is known.
	p := PlanOpenRouter(Failure{Status: 429, RetryAfter: 40, Model: "m"}, nil, 3)
	if p.Scope != ScopeModel || p.Seconds != 40 || p.Reason != "rate_limit" {
		t.Errorf("429 with model: %+v", p)
	}
	p = PlanOpenRouter(Failure{Status: 429}, nil, 3)
	if p.Scope != ScopeKey || p.Seconds != 65 || p.Reason != "rate_limit" || !p.CountsRate {
		t.Errorf("429 whole key: %+v", p)
	}
	for _, st := range []int{401, 402, 403} {
		if p := PlanOpenRouter(Failure{Status: st}, nil, 3); p.Scope != ScopeKey || p.Seconds != 300 || p.Reason != "auth_or_quota" {
			t.Errorf("%d: %+v", st, p)
		}
	}
	for _, st := range []int{500, 503, 408, 409} {
		if p := PlanOpenRouter(Failure{Status: st}, nil, 3); p.Scope != ScopeKey || p.Seconds != 15 || p.Reason != "transient" {
			t.Errorf("%d: %+v", st, p)
		}
	}
	if p := PlanOpenRouter(Failure{Status: 503, Model: "m"}, nil, 3); p.Scope != ScopeModel || p.Seconds != 15 {
		t.Errorf("503 with model: %+v", p)
	}
	if p := PlanOpenRouter(Failure{Status: 503}, nil, 0); p.Seconds != 1 {
		t.Errorf("no available keys shortens the transient cooldown to 1 s: %+v", p)
	}
	if p := PlanOpenRouter(Failure{Status: 0, Reason: "timeout"}, nil, 3); p.Scope != ScopeKey || p.Seconds != 15 || p.Reason != "timeout" {
		t.Errorf("transport: %+v", p)
	}
	if p := PlanOpenRouter(Failure{Status: 400}, nil, 3); p.Scope != ScopeNone {
		t.Errorf("400 does nothing: %+v", p)
	}
	env := envMap(map[string]string{"RATE_LIMIT_COOLDOWN_SEC": "11", "AUTH_KEY_COOLDOWN_SEC": "22", "TRANSIENT_KEY_COOLDOWN_SEC": "33"})
	if p := PlanOpenRouter(Failure{Status: 401}, env, 3); p.Seconds != 22 {
		t.Errorf("env auth: %+v", p)
	}
	if p := PlanOpenRouter(Failure{Status: 500}, env, 3); p.Seconds != 33 {
		t.Errorf("env transient: %+v", p)
	}
	// Nous plans: retry_after (always >= 1 from the shared parser) drives every duration.
	if p := PlanNous(Failure{Status: 401, RetryAfter: 65}, nil); p.Scope != ScopeKey || p.Seconds != 65 || p.Reason != "auth_or_quota" {
		t.Errorf("nous 401: %+v", p)
	}
	if p := PlanNous(Failure{Status: 503, RetryAfter: 65, Model: "m"}, nil); p.Scope != ScopeModel || p.Reason != "model_transient" {
		t.Errorf("nous 5xx with model: %+v", p)
	}
	if p := PlanNous(Failure{Status: 503, RetryAfter: 65}, nil); p.Scope != ScopeKey || p.Reason != "transient" {
		t.Errorf("nous 5xx without model: %+v", p)
	}
	if p := PlanNous(Failure{Status: 408, RetryAfter: 65, Model: "m"}, nil); p.Scope != ScopeKey || p.Reason != "transient" {
		t.Errorf("nous 408 is whole key: %+v", p)
	}
	if p := PlanNous(Failure{Status: 429, RetryAfter: 65}, nil); p.Scope != ScopeKey || p.Reason != "rate_limit" || !p.CountsRate {
		t.Errorf("nous 429: %+v", p)
	}
	if p := PlanNous(Failure{Status: 429, ModelScoped: true, Model: "m", CapacityRetryAfter: 15}, nil); p.Scope != ScopeModel || p.Seconds != 15 || p.Reason != "model_rate_limit" {
		t.Errorf("nous capacity 429: %+v", p)
	}
	if p := PlanNous(Failure{Status: 502, ModelScoped: true, Model: "m", CapacityRetryAfter: 15}, nil); p.Scope != ScopeModel || p.Reason != "model_transient" {
		t.Errorf("nous capacity 5xx: %+v", p)
	}
	// Env helpers.
	if !EnvTruthy(envMap(map[string]string{"X": "YES"}), "X") || EnvTruthy(envMap(map[string]string{"X": "y"}), "X") || EnvTruthy(nil, "X") {
		t.Error("EnvTruthy accepts 1/true/yes/on only (not y)")
	}
	if EnvInt(envMap(map[string]string{"X": "bad"}), "X", 7) != 7 || EnvInt(envMap(map[string]string{"X": " 9 "}), "X", 7) != 9 {
		t.Error("EnvInt")
	}
}

// The taxonomy tables carry a checksum of the matrix rows they were authored from (WP04 done-criteria).
func TestTablesChecksumMatchesMatrix(t *testing.T) {
	raw, err := os.ReadFile("../../report/evidence/g1_g2_raw.json")
	if err != nil {
		t.Skipf("matrix evidence not available: %v", err)
	}
	var areas []struct {
		Contracts []struct {
			ID       string `json:"id"`
			Expected string `json:"expected_behavior"`
		} `json:"contracts"`
	}
	if err := json.Unmarshal(raw, &areas); err != nil {
		t.Fatal(err)
	}
	byID := map[string]string{}
	for _, a := range areas {
		for _, c := range a.Contracts {
			byID[c.ID] = c.Expected
		}
	}
	ids := []string{"KEYPOOL-018", "KEYPOOL-035", "KEYPOOL-040", "KEYPOOL-045", "KEYPOOL-046", "KEYPOOL-047",
		"MODEL-058", "TRANSLATIONS-047", "CONTRACT-011", "CONTRACT-012"}
	var rows []string
	for _, id := range ids {
		if _, ok := byID[id]; !ok {
			t.Fatalf("matrix row %s missing", id)
		}
		rows = append(rows, id+"\t"+byID[id])
	}
	sum := sha256.Sum256([]byte(strings.Join(rows, "\n")))
	src, err := os.ReadFile("taxonomy.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), hex.EncodeToString(sum[:])) {
		t.Fatalf("taxonomy.go checksum comment is stale; want %x", sum)
	}
	for _, id := range ids {
		if !strings.Contains(string(src), id) {
			t.Errorf("taxonomy.go does not name matrix row %s", id)
		}
	}
}

func TestC_KEYPOOL_047_openrouter_non_json_body_is_enveloped(t *testing.T) {
	// A plain nginx page has no marker: in the original the dict envelope hides the
	// html prefix, so the 403 is an auth failure that cools the key for 300 s.
	f := Classify(ProviderOpenRouter, 403, nil, []byte("<html>Forbidden</html>"), "m", fixedNow)
	if !f.CoolKey || f.Class.ReasonCode != "AUTH_OR_PERMISSION" {
		t.Fatalf("html 403 without markers: %+v", f)
	}
	if pl := PlanOpenRouter(f, nil, 1); pl.Scope != ScopeKey || pl.Seconds != 300 || pl.Reason != "auth_or_quota" {
		t.Fatalf("plan: %+v", pl)
	}
	// Markers are still found (strong marker, or two generic ones).
	if f := Classify(ProviderOpenRouter, 403, nil, []byte("<html>cf-ray 8a1b</html>"), "m", fixedNow); f.CoolKey || f.Class.ReasonCode != "ANTI_BOT_CHALLENGE" {
		t.Fatalf("html with cf-ray: %+v", f)
	}
	// The envelope shape is json.dumps of {"error": {message, type, status}}.
	p := PayloadFromOpenRouterBody([]byte("oops \"x\""), 502)
	if p.Text() != `{"error": {"message": "oops \"x\"", "type": "upstream_error", "status": 502}}` || !p.IsObject() {
		t.Fatalf("envelope: %q", p.Text())
	}
	// The message is cut to 2000 characters, so a marker beyond it is invisible.
	late := "<html>" + strings.Repeat("a", 2100) + " cf-ray</html>"
	if f := Classify(ProviderOpenRouter, 403, nil, []byte(late), "m", fixedNow); !f.CoolKey {
		t.Fatalf("marker beyond 2000 chars must not be seen: %+v", f)
	}
	// A JSON object passes through unchanged; valid non-object JSON and empty bodies stay text.
	if p := PayloadFromOpenRouterBody([]byte(`{"error":{"message":"x"}}`), 500); !p.IsObject() || p.Text() != `{"error": {"message": "x"}}` {
		t.Fatalf("object passthrough: %q", p.Text())
	}
	if p := PayloadFromOpenRouterBody([]byte(`[1, 2]`), 500); p.IsObject() || p.Text() != `[1, 2]` {
		t.Fatalf("non-object json: %q", p.Text())
	}
	if p := PayloadFromOpenRouterBody(nil, 500); p.IsObject() || p.Text() != "" {
		t.Fatalf("empty: %q", p.Text())
	}
	// Nous is unaffected: its html body stays text and the prefix rule applies.
	if f := Classify(ProviderNous, 403, nil, []byte("<html>Forbidden</html>"), "m", fixedNow); f.CoolKey {
		t.Fatalf("nous html 403 is anti-bot: %+v", f)
	}
}

func TestC_KEYPOOL_045_deeply_nested_body_is_bounded(t *testing.T) {
	deepObj := `{"error":` + strings.Repeat("[", 1<<20-20) + `}`
	deepNous := `{"a":` + strings.Repeat("[", 1<<19) + strings.Repeat("]", 1<<19) + `}`
	start := time.Now()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f := Classify(ProviderOpenRouter, 429, nil, []byte(deepObj), "m", fixedNow)
	g := Classify(ProviderNous, 500, nil, []byte(deepNous), "m", fixedNow)
	runtime.ReadMemStats(&after)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("classification took %v", d)
	}
	if grown := after.TotalAlloc - before.TotalAlloc; grown > 64<<20 {
		t.Fatalf("allocated %d MiB", grown>>20)
	}
	// Text fallback (Python: RecursionError -> not a dict); OpenRouter then wraps it.
	if !f.CoolKey || f.RetryAfter != 65 || f.Class.ReasonCode == "" {
		t.Fatalf("openrouter deep body: %+v", f)
	}
	if !g.CoolKey || !g.Retry {
		t.Fatalf("nous deep body: %+v", g)
	}
	if PayloadFromBody([]byte(deepNous)).IsObject() {
		t.Fatal("too deep must fall back to text")
	}
	// Depth at the cap still parses.
	ok := `{"a":` + strings.Repeat("[", maxJSONDepth-1) + strings.Repeat("]", maxJSONDepth-1) + `}`
	if !PayloadFromBody([]byte(ok)).IsObject() {
		t.Fatal("depth == cap must parse")
	}
	over := `{"a":` + strings.Repeat("[", maxJSONDepth) + strings.Repeat("]", maxJSONDepth) + `}`
	if PayloadFromBody([]byte(over)).IsObject() {
		t.Fatal("depth cap+1 must fall back")
	}
}
