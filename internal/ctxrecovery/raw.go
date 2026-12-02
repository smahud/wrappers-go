// Parity: common/context_recovery.py:44-123 (Python truthiness, isinstance and slicing over parsed JSON values) | RESPONSES-026, RESPONSES-027
package ctxrecovery

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// Values are handled as raw JSON, never decoded into Go structures.

func isNull(r json.RawMessage) bool { return strings.TrimSpace(string(r)) == "null" }

func objOf(r json.RawMessage) (*jsonedit.Obj, bool) {
	if len(r) == 0 || r[0] != '{' {
		return nil, false
	}
	o, err := jsonedit.Parse(r)
	return o, err == nil
}

// arrayOf splits a JSON array into its element values.
func arrayOf(r json.RawMessage) ([]json.RawMessage, bool) {
	if len(r) == 0 || r[0] != '[' {
		return nil, false
	}
	o := jsonedit.NewObj()
	o.SetRaw("a", r)
	els, ok := o.Arr("a")
	return els, ok
}

func strOf(r json.RawMessage) (string, bool) {
	if len(r) == 0 || r[0] != '"' {
		return "", false
	}
	o := jsonedit.NewObj()
	o.SetRaw("s", r)
	return o.Str("s")
}

// truthy is Python bool() of a parsed JSON value.
func truthy(r json.RawMessage) bool {
	t := strings.TrimSpace(string(r))
	switch {
	case t == "" || t == "null" || t == "false" || t == `""` || t == "[]" || t == "{}":
		return false
	case t[0] == '[' || t[0] == '{':
		els, isArr := arrayOf(r)
		if isArr {
			return len(els) > 0
		}
		o, isObj := objOf(r)
		return !isObj || o.Len() > 0
	case t[0] == '-' || (t[0] >= '0' && t[0] <= '9'):
		f, err := strconv.ParseFloat(t, 64)
		return err != nil || f != 0
	}
	return true
}

// firstTruthy is `o.get(a) or o.get(b) or ...` up to the last operand: the first truthy value, and ok=false when
// every operand is falsy.
func firstTruthy(o *jsonedit.Obj, keys ...string) (json.RawMessage, bool) {
	for _, k := range keys {
		if r, ok := o.Get(k); ok && truthy(r) {
			return r, true
		}
	}
	return nil, false
}

// intLiteral reports whether r is a JSON integer literal (a Python int, not a bool or float) and returns its value,
// saturated at the int64 range.
func intLiteral(r json.RawMessage) (int64, bool) {
	t := string(r)
	if t == "" || !(t[0] == '-' || (t[0] >= '0' && t[0] <= '9')) {
		return 0, false
	}
	for i := 1; i < len(t); i++ {
		if t[i] < '0' || t[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(t, 10, 64)
	if err != nil {
		if t[0] == '-' {
			return -1 << 63, true
		}
		return 1<<63 - 1, true
	}
	return n, true
}

// truncRunes is s[:n] over code points.
func truncRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}
