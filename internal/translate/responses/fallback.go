// Parity: common/compat.py:85-107; common/model/errors.py:93-100,126-185; nvidia-python/src/main.py:3418-3441; nous/src/main.py:3782-3811; openrouter/src/main.py:1604-1626 | TRANSLATIONS-003, TRANSLATIONS-004, CONTRACT-009, RESPONSES-007, RESPONSES-012
package responses

import (
	"errors"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

type payloadKind int

const (
	pkNull payloadKind = iota // JSON null (Python None)
	pkObject
	pkString
	pkOther // list, number, bool
)

// Payload is a native upstream error body the way common.compat sees it after json.loads: a dict, a str, or another
// JSON value. It exists here (and not as errclass.Payload) because translate/* may not import errclass (layering R11);
// the 404 branch of classify_upstream_error that the fallback needs is a handful of substring tests and lives below.
type Payload struct {
	kind payloadKind
	obj  *jsonedit.Obj
	str  string // the decoded string of a pkString payload
	text string // error_text(payload): the search text before lower-casing, at most 4000 characters
}

const errorTextLimit = 4000

// PayloadFromJSON is json.loads(body) for the fallback decision. A syntax error is returned; what the caller does with
// an unparsable body differs per wrapper (NVIDIA proceeds with {}, Nous and OpenRouter return the native reply).
func PayloadFromJSON(body []byte) (Payload, error) {
	doc := strings.TrimSpace(string(body))
	if doc == "" {
		return Payload{}, errors.New("responses: empty JSON document")
	}
	kind, err := jsonedit.PyType(body)
	if err != nil {
		return Payload{}, err
	}
	switch kind {
	case "dict":
		o, err := jsonedit.Parse(body)
		if err != nil {
			return Payload{}, err
		}
		return PayloadFromObj(o), nil
	case "str":
		o, err := jsonedit.Parse([]byte(`{"s":` + doc + `}`))
		if err != nil {
			return Payload{}, err
		}
		s, _ := o.Str("s")
		return Payload{kind: pkString, str: s, text: truncRunes(s, errorTextLimit)}, nil
	case "null":
		return Payload{kind: pkNull}, nil
	}
	dumped, err := jsonedit.Reformat(body, jsonedit.SSEData)
	if err != nil {
		return Payload{}, err
	}
	return Payload{kind: pkOther, text: truncRunes(string(dumped), errorTextLimit)}, nil
}

// PayloadFromObj wraps an already parsed JSON object (a dict payload).
func PayloadFromObj(o *jsonedit.Obj) Payload {
	enc, err := o.Encode(jsonedit.SSEData)
	if err != nil {
		enc = o.Bytes()
	}
	return Payload{kind: pkObject, obj: o, text: truncRunes(string(enc), errorTextLimit)}
}

// PayloadFromText wraps a plain-text (str) payload.
func PayloadFromText(s string) Payload {
	return Payload{kind: pkString, str: s, text: truncRunes(s, errorTextLimit)}
}

// PayloadNone is the Python None payload (error_text is "").
func PayloadNone() Payload { return Payload{kind: pkNull} }

// FallbackAllowedFor is responses_chat_fallback_allowed with the mode and dialect already resolved: the owner permits
// the Chat adapter only for a confirmed unsupported native route and only in mode auto on an OpenAI-dialect upstream.
//
//   - 405 and 501 qualify unconditionally;
//   - every other non-404 status (200, 400, 401, 402, 403, 408, 409, 429, 5xx) never qualifies;
//   - 404 qualifies when it is not account scoped AND the text says wrong route ("page not found" or "route"), or the
//     dict carries error.code in {endpoint_not_found, route_not_found, path_not_allowed}, or detail == "not found"
//     (FastAPI's missing-route envelope), or the payload is the plain text "not found" / "404 not found".
//     A model or account 404 never qualifies.
func FallbackAllowedFor(mode string, openAI bool, status int, p Payload) bool {
	if mode != ModeAuto || !openAI {
		return false
	}
	if status == 405 || status == 501 {
		return true
	}
	if status != 404 {
		return false
	}
	lower := strings.ToLower(p.text)
	// classify_upstream_error(404): account scoped first, then wrong_route.
	if strings.Contains(lower, "not found for account") || (strings.Contains(lower, "function") && strings.Contains(lower, "for account")) {
		return false
	}
	if strings.Contains(lower, "page not found") || strings.Contains(lower, "route") {
		return true
	}
	switch p.kind {
	case pkObject:
		if errRaw, ok := getTruthy(p.obj, "error"); ok { // payload.get('error') or {}
			if eo, isObj := parseObj(errRaw); isObj {
				if codeRaw, has := eo.Get("code"); has { // str(error.get('code', '')).lower()
					switch strings.ToLower(pyStr(codeRaw)) {
					case "endpoint_not_found", "route_not_found", "path_not_allowed":
						return true
					}
				}
			}
		}
		detail, ok := p.obj.Get("detail")
		if !ok {
			return false // str('') != 'not found'
		}
		return strings.ToLower(pyStrip(pyStr(raw(detail)))) == "not found"
	case pkString:
		switch strings.ToLower(pyStrip(p.str)) {
		case "not found", "404 not found":
			return true
		}
	}
	return false
}

// FallbackAllowed is responses_chat_fallback_allowed. The ValueError of an invalid RESPONSES_UPSTREAM_MODE is
// returned (a request-time 500 in the Python).
func (c *Compat) FallbackAllowed(status int, p Payload) (bool, error) {
	mode, err := c.Mode()
	if err != nil {
		return false, err
	}
	return FallbackAllowedFor(mode, c.IsOpenAIUpstream(), status, p), nil
}

// GuardStyle selects the per-wrapper variant of the guard: the three wrappers differ in when it applies and in its message.
type GuardStyle int

const (
	// GuardNvidia applies only to a truthy previous_response_id; "known" means the store returns a history
	// (an empty list counts as known). Message: "Native response history is unavailable to the Chat adapter...".
	GuardNvidia GuardStyle = iota
	// GuardNous applies to any previous_response_id that is not null.
	GuardNous
	// GuardOpenRouter applies to any previous_response_id that is not null; "known" means the key is in the store.
	GuardOpenRouter
)

const (
	guardMessageNvidia = "Native response history is unavailable to the Chat adapter. Send the complete conversation input without previous_response_id."
	guardMessageOther  = "previous_response_id is unavailable to the Chat adapter. Retry with the full conversation in input and omit previous_response_id."
)

// HistoryLookup answers whether the tenant-scoped adapter store holds an unexpired entry for (principal, id); an
// entry whose history is an empty list is known. respstore.Store.Has has this shape.
type HistoryLookup func(principal, id string) bool

// PreviousResponseGuard decides whether an approved fallback must be rejected before any Chat request: it returns the
// 400 body when the request carries a previous_response_id (per style) that the store does not know for this
// principal. prev is the raw JSON of the request's previous_response_id (present=false when the member is absent).
// Only called after FallbackAllowed approved the fallback; a native success never consults the store.
func PreviousResponseGuard(style GuardStyle, prev raw, present bool, principal string, known HistoryLookup) (body []byte, reject bool) {
	if !present {
		return nil, false
	}
	switch style {
	case GuardNvidia:
		if !truthy(prev) {
			return nil, false
		}
	default:
		if kindOf(prev) == kNull {
			return nil, false
		}
	}
	if known(principal, pyStr(prev)) {
		return nil, false
	}
	msg := guardMessageOther
	if style == GuardNvidia {
		msg = guardMessageNvidia
	}
	return PreviousResponseNotFoundBody(msg), true
}

// PreviousResponseNotFoundBody is the Starlette-compact JSON of the 400 envelope.
func PreviousResponseNotFoundBody(message string) []byte {
	inner := jsonedit.NewObj()
	_ = inner.Set("type", "invalid_request_error")
	_ = inner.Set("code", "previous_response_not_found")
	_ = inner.Set("message", message)
	outer := jsonedit.NewObj()
	outer.SetRaw("error", inner.Bytes())
	return outer.Bytes()
}
