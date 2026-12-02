// Parity: common/translations/shared.py:232-296 | TRANSLATIONS-045, CONTRACT-045
package messages

import (
	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// maxUnwrap bounds the str -> json.loads -> str unwrapping loop (Python recurses until json.loads fails; a value whose
// str() re-parses to itself ends in a RecursionError that the reference swallows, which is the same result as stopping).
const maxUnwrap = 64

// NormalizeUpstreamError is normalize_upstream_error(status, text) for an upstream body held as text: it returns the
// OpenAI-shaped {"error":{"message":<=2000 chars,"type","code":status}} envelope. A body that is JSON text is normalised
// recursively (double-encoded errors are unwrapped); the empty body yields "HTTP <status>" ("Unknown upstream error"
// when status is 0); anti-bot HTML pages are replaced by AntiBotMessage with type api_error before the status mapping;
// otherwise the type is rate_limit_error (429), authentication_error (401/402/403), not_found_error (404),
// server_error (>=500) or the upstream-supplied/api_error default. TRANSLATIONS-045, CONTRACT-045.
func NormalizeUpstreamError(status int, body []byte) *jsonedit.Obj {
	if len(body) == 0 {
		return normalizeRaw(status, nil)
	}
	return normalizeRaw(status, strRaw(string(body)))
}

// NormalizeUpstreamErrorValue is normalize_upstream_error(status, data) for an already parsed upstream body (any JSON
// value; nil is Python None). TRANSLATIONS-045.
func NormalizeUpstreamErrorValue(status int, value []byte) *jsonedit.Obj {
	if len(value) == 0 {
		return normalizeRaw(status, nil)
	}
	return normalizeRaw(status, raw(value))
}

func normalizeRaw(status int, in raw) *jsonedit.Obj {
	msg := raw(`""`)
	etype := raw(`"api_error"`)
	cur := in
	for i := 0; ; i++ {
		if len(cur) == 0 || kindOf(cur) == kNull {
			cur = raw(`""`)
		}
		if o, ok := parseObj(cur); ok {
			msg, etype = fromDict(o, cur, etype)
			break
		}
		s := ""
		if truthy(cur) {
			s = pyStr(cur)
		}
		msg = strRaw(s)
		if i >= maxUnwrap {
			break
		}
		parsed, ok := pyLoads(s)
		if !ok {
			break
		}
		if kindOf(parsed) != kObj {
			next := ""
			if truthy(parsed) {
				next = pyStr(parsed)
			}
			if next == s { // fixed point: Python hits RecursionError here, swallows it and keeps this message
				break
			}
		}
		cur = parsed
	}

	// A string message that is itself a JSON object (double-encoded envelope) is unwrapped once more.
	if s, ok := decodeStr(msg); ok {
		if parsed, ok := pyLoads(s); ok {
			if inner, ok := parseObj(parsed); ok {
				if ev, has := inner.Get("error"); has && kindOf(raw(ev)) == kObj {
					eo, _ := parseObj(raw(ev))
					if m, ok := getTruthy(eo, "message"); ok {
						msg = m
					}
					if t, ok := getTruthy(eo, "type"); ok {
						etype = t
					}
				} else if m, ok := getTruthy(inner, "message"); ok {
					msg = m
				}
			}
		}
	}

	if !truthy(msg) {
		if status != 0 {
			msg = strRaw("HTTP " + itoa(status))
		} else {
			msg = strRaw("Unknown upstream error")
		}
	}

	switch {
	case looksAntiBot(errorText(msg)):
		msg = strRaw(AntiBotMessage)
		etype = strRaw("api_error")
	case status == 429:
		etype = strRaw("rate_limit_error")
	case status == 401 || status == 402 || status == 403:
		etype = strRaw("authentication_error")
	case status == 404:
		etype = strRaw("not_found_error")
	case status >= 500:
		etype = strRaw("server_error")
	}

	inner := jsonedit.NewObj()
	_ = inner.Set("message", truncRunes(pyStr(msg), 2000))
	inner.SetRaw("type", etype)
	_ = inner.Set("code", status)
	out := jsonedit.NewObj()
	_ = out.Set("error", inner)
	return out
}

// fromDict is the dict branch of normalize_upstream_error.
func fromDict(o *jsonedit.Obj, whole raw, etype raw) (msg, outType raw) {
	outType = etype
	if ev, has := o.Get("error"); has && kindOf(raw(ev)) == kObj {
		eo, _ := parseObj(raw(ev))
		if m, ok := getTruthy(eo, "message"); ok {
			msg = m
		} else if m, ok := getTruthy(eo, "msg"); ok {
			msg = m
		} else {
			msg = strRaw(pyStr(raw(ev)))
		}
		if t, ok := getTruthy(eo, "type"); ok {
			outType = t
		}
		return msg, outType
	}
	if m, ok := getTruthy(o, "message"); ok {
		if t, ok := getTruthy(o, "type"); ok {
			outType = t
		}
		return m, outType
	}
	s, ok := pyJSONDumps(whole)
	if !ok {
		s = pyStr(whole)
	}
	return strRaw(truncRunes(s, 2000)), outType
}
