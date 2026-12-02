// Parity: common/translations/shared.py:169-210; nous/src/main.py:1189-1203; nvidia-python/src/main.py:3374-3379,3947-3951; nous/src/main.py:3692-3696,3969-3976 | TRANSLATIONS-041, RESPONSES-050, CONTRACT-026
package messages

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// idKey makes a hashable key for a tool_call id (strings compare by value, any other JSON value by its raw text).
func idKey(r raw) string {
	if s, ok := decodeStr(r); ok {
		return "s:" + s
	}
	return "r:" + string(r)
}

func userToolResult(tcid raw, content string) json.RawMessage {
	label := "Tool result"
	if truthy(tcid) {
		label += " for " + pyStr(tcid)
	}
	return newObj("role", "user", "content", label+": "+content).Bytes()
}

// RepairOrphanToolMessages is the shared repair_orphan_tool_messages: it walks messages (non-objects are dropped),
// remembers the ids of assistant tool_calls, keeps a role=tool message only when its tool_call_id is non-empty and was
// seen in a PRECEDING assistant message, and otherwise converts it to
// {"role":"user","content":"Tool result for <id>: <content>"} ("Tool result: <content>" without an id). List content is
// the text blocks joined with a single space (NVIDIA's own Responses variant joins with ""; that variant belongs to the
// NVIDIA adapter). Other messages are returned byte-identical and in order. TRANSLATIONS-041, RESPONSES-050, CONTRACT-026.
func RepairOrphanToolMessages(msgs []json.RawMessage) []json.RawMessage {
	seen := map[string]struct{}{}
	repaired := make([]json.RawMessage, 0, len(msgs))
	for _, mr := range msgs {
		m, ok := parseObj(bytes.TrimSpace(mr))
		if !ok {
			continue
		}
		switch {
		case getStrIs(m, "role", "assistant"):
			noteToolCallIDs(m, seen)
			repaired = append(repaired, mr)
		case getStrIs(m, "role", "tool"):
			tcid, _ := getTruthy(m, "tool_call_id")
			if tcid != nil {
				if _, ok := seen[idKey(tcid)]; ok {
					repaired = append(repaired, mr)
					continue
				}
			}
			content := ""
			if c, ok := m.Get("content"); ok {
				if kindOf(raw(c)) == kArr {
					els, _ := arrElems(raw(c))
					var parts []string
					for _, e := range els {
						if b, ok := parseObj(e); ok && getStrIs(b, "type", "text") {
							t := ""
							if tr, ok := b.Get("text"); ok {
								t = pyStr(raw(tr))
							}
							parts = append(parts, t)
						}
					}
					content = strings.Join(parts, " ")
				} else {
					content = pyStr(raw(c))
				}
			}
			repaired = append(repaired, userToolResult(tcid, content))
		default:
			repaired = append(repaired, mr)
		}
	}
	return repaired
}

// RepairOrphanToolMessagesNous is the Nous-local variant of the same repair (nous/src/main.py:1189): a tool message is an
// orphan whenever its tool_call_id is not in the seen set (so an absent or empty id is always an orphan), and content is
// formatted raw (a list content is str(list), not joined). TRANSLATIONS-041.
func RepairOrphanToolMessagesNous(msgs []json.RawMessage) []json.RawMessage {
	seen := map[string]struct{}{}
	out := make([]json.RawMessage, 0, len(msgs))
	for _, mr := range msgs {
		m, ok := parseObj(bytes.TrimSpace(mr))
		if !ok {
			continue
		}
		switch {
		case getStrIs(m, "role", "assistant"):
			noteToolCallIDs(m, seen)
			out = append(out, mr)
		case getStrIs(m, "role", "tool"):
			if idr, has := m.Get("tool_call_id"); has && kindOf(raw(idr)) != kNull {
				if _, ok := seen[idKey(raw(idr))]; ok {
					out = append(out, mr)
					continue
				}
			}
			tcid, _ := getTruthy(m, "tool_call_id")
			content := ""
			if c, ok := m.Get("content"); ok {
				content = pyStr(raw(c))
			}
			out = append(out, userToolResult(tcid, content))
		default:
			out = append(out, mr)
		}
	}
	return out
}

func noteToolCallIDs(m *jsonedit.Obj, seen map[string]struct{}) {
	tcr, ok := getTruthy(m, "tool_calls")
	if !ok {
		return
	}
	tcs, _ := arrElems(tcr)
	for _, t := range tcs {
		if tc, ok := parseObj(t); ok {
			if id, ok := getTruthy(tc, "id"); ok {
				seen[idKey(id)] = struct{}{}
			}
		}
	}
}

// ValidationError is a 400 invalid_request_error message produced by a pure request guard.
type ValidationError struct{ Message string }

func (e *ValidationError) Error() string { return e.Message }

var chatRoles = map[string]bool{"system": true, "user": true, "assistant": true, "tool": true, "developer": true, "function": true}
var anthropicRoles = map[string]bool{"user": true, "assistant": true, "tool": true, "system": true, "developer": true}

// roleOutsideSet reports whether role is present, not null and not in the allowed set (the Python
// `m.get('role') not in (None, ...)` test).
func roleOutsideSet(m *jsonedit.Obj, allowed map[string]bool) (raw, bool) {
	r, ok := m.Get("role")
	if !ok || kindOf(raw(r)) == kNull {
		return nil, false
	}
	if s, isStr := decodeStr(raw(r)); isStr && allowed[s] {
		return nil, false
	}
	return raw(r), true
}

// ValidateChatMessages is the guard run on OpenAI chat requests before translation: when checkRoles is set (the
// upstream is Anthropic / the path is cross-dialect) an unknown role is rejected with
// "Invalid role: <repr> (must be one of: system, user, assistant, tool, developer, function)", and a role=tool message
// without a truthy tool_call_id with "tool role requires tool_call_id". The first offending message wins; native paths
// pass checkRoles=false and keep unknown roles. Non-object messages are ignored. CONTRACT-026.
func ValidateChatMessages(messages []json.RawMessage, checkRoles bool) *ValidationError {
	for _, mr := range messages {
		m, ok := parseObj(bytes.TrimSpace(mr))
		if !ok {
			continue
		}
		if checkRoles {
			if r, bad := roleOutsideSet(m, chatRoles); bad {
				return &ValidationError{"Invalid role: " + pyRepr(r) + " (must be one of: system, user, assistant, tool, developer, function)"}
			}
		}
		if getStrIs(m, "role", "tool") {
			if _, ok := getTruthy(m, "tool_call_id"); !ok {
				return &ValidationError{"tool role requires tool_call_id"}
			}
		}
	}
	return nil
}

// ValidateAnthropicMessages is the same guard for /v1/messages bodies: an unknown role is rejected with
// "Invalid role: <repr>" (allowed: user, assistant, tool, system, developer) when checkRoles is set, and a role=tool
// message without tool_use_id and tool_call_id with "tool message requires tool_use_id". CONTRACT-026.
func ValidateAnthropicMessages(messages []json.RawMessage, checkRoles bool) *ValidationError {
	for _, mr := range messages {
		m, ok := parseObj(bytes.TrimSpace(mr))
		if !ok {
			continue
		}
		if checkRoles {
			if r, bad := roleOutsideSet(m, anthropicRoles); bad {
				return &ValidationError{"Invalid role: " + pyRepr(r)}
			}
		}
		if getStrIs(m, "role", "tool") {
			_, a := getTruthy(m, "tool_use_id")
			_, b := getTruthy(m, "tool_call_id")
			if !a && !b {
				return &ValidationError{"tool message requires tool_use_id"}
			}
		}
	}
	return nil
}

// MaxTokensCap is MAX_TOKENS_CAP: the largest max_tokens the API-level guard accepts.
const MaxTokensCap = 1000000

// ValidateMaxTokens is validate_max_tokens_field: ok=false is returned as the message. present=false or a JSON null is
// "absent" (an error only when required). A bool or non-integer (float, string, ...) or a value <= 0 is
// "<field> must be a positive integer"; a value above MaxTokensCap is "<field> exceeds maximum allowed value of 1000000".
// TRANSLATIONS-010.
func ValidateMaxTokens(value []byte, present bool, field string, required bool) (message string, ok bool) {
	if !present || kindOf(raw(value)) == kNull {
		if required {
			return field + " is required and must be a positive integer", false
		}
		return "", true
	}
	s := string(value)
	if kindOf(raw(value)) != kNum || strings.ContainsAny(s, ".eE") || s == "NaN" || s == "Infinity" || s == "-Infinity" {
		return field + " must be a positive integer", false
	}
	if strings.HasPrefix(s, "-") || isZeroNumber(raw(value)) {
		return field + " must be a positive integer", false
	}
	if len(s) > 7 || (len(s) == 7 && s > "1000000") {
		return field + " exceeds maximum allowed value of 1000000", false
	}
	return "", true
}
