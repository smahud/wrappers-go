// Parity: dashboard/app.py:34-40,63-125,156-168 | DASHBOARD-014, DASHBOARD-015, DASHBOARD-018, DASHBOARD-017

package dashboardd

import (
	"bytes"
	"encoding/json"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// body is the parsed JSON a probe returned: a dict, a list, or the empty dict that stands for "unreadable".
// Values below the top level stay raw (jsonedit never decodes what nobody asks for).
type body struct {
	obj    *jsonedit.Obj
	list   []json.RawMessage
	isList bool
}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

func emptyBody() body { return body{obj: jsonedit.NewObj()} }

// parseBody is `json.loads(raw)` followed by "anything that is not a dict or a list becomes {}".
func parseBody(raw []byte) body {
	raw = bytes.TrimPrefix(raw, utf8BOM)
	i := 0
	for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
		i++
	}
	if i >= len(raw) {
		return emptyBody()
	}
	switch raw[i] {
	case '{':
		o, err := jsonedit.Parse(raw)
		if err != nil {
			return emptyBody()
		}
		return body{obj: o}
	case '[':
		// jsonedit parses objects only: a one-member wrapper is a valid document exactly when raw is one valid array.
		wrapped := make([]byte, 0, len(raw)+8)
		wrapped = append(wrapped, `{"v":`...)
		wrapped = append(wrapped, raw...)
		wrapped = append(wrapped, '}')
		o, err := jsonedit.Parse(wrapped)
		if err != nil || o.Len() != 1 {
			return emptyBody()
		}
		items, ok := o.Arr("v")
		if !ok {
			return emptyBody()
		}
		return body{list: items, isList: true}
	}
	return emptyBody()
}

// dict returns the body as an object (nil for a list).
func (b body) dict() *jsonedit.Obj {
	if b.isList {
		return nil
	}
	return b.obj
}

// rawMember returns the raw member k of a dict body.
func (b body) rawMember(k string) (json.RawMessage, bool) {
	if o := b.dict(); o != nil {
		return o.Get(k)
	}
	return nil, false
}

// listUnder is the list body itself, or the first member among keys that is a list (dict bodies only).
func (b body) listUnder(keys ...string) ([]json.RawMessage, bool) {
	if b.isList {
		return b.list, true
	}
	for _, k := range keys {
		if items, ok := b.obj.Arr(k); ok {
			return items, true
		}
	}
	return nil, false
}

// collectionCount is collection_count: the full length of the list, or null.
func collectionCount(b body, keys ...string) json.RawMessage {
	if items, ok := b.listUnder(keys...); ok {
		return json.RawMessage(strconv.Itoa(len(items)))
	}
	return nullRaw
}

var (
	nullRaw  = json.RawMessage("null")
	trueRaw  = json.RawMessage("true")
	falseRaw = json.RawMessage("false")
)

func boolRaw(v bool) json.RawMessage {
	if v {
		return trueRaw
	}
	return falseRaw
}

// sensitiveFields is SENSITIVE_FIELDS (compared lower-cased).
var sensitiveFields = map[string]struct{}{
	"token": {}, "tokens": {}, "live_keys": {}, "api_key": {}, "api_keys": {}, "key_pool": {},
	"authorization": {}, "credentials": {}, "password": {}, "secret": {}, "source_root": {},
	"prompt": {}, "messages": {}, "request_headers": {}, "response_headers": {},
	"error": {}, "errors": {}, "detail": {}, "message": {}, "last_error": {}, "reason_detail": {},
}

const (
	maxDepth    = 5
	maxKeys     = 100
	maxItems    = 250
	maxStrChars = 2000
)

// isNumberToken reports whether raw is a JSON number (or one of Python's NaN/Infinity literals): a real int or
// float for isinstance(value, (int, float)); true/false/null are not.
func isNumberToken(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	c := raw[0]
	return c == '-' || (c >= '0' && c <= '9') || c == 'N' || c == 'I'
}

// publicJSON is public_json for a body (dict or list) at depth 0.
func publicJSON(b body) []byte {
	if b.isList {
		return sanitizeList(b.list, 0)
	}
	return sanitizeObj(b.obj, 0, "")
}

// publicCollection is public_collection: always a JSON array of at most 250 sanitized items.
func publicCollection(b body, keys ...string) []byte {
	items, ok := b.listUnder(keys...)
	if !ok {
		return []byte("[]")
	}
	if len(items) > maxItems {
		items = items[:maxItems]
	}
	return sanitizeList(items, 0)
}

func sanitizeList(items []json.RawMessage, depth int) []byte {
	if depth > maxDepth {
		return []byte("null")
	}
	if len(items) > maxItems {
		items = items[:maxItems]
	}
	out := make([]byte, 0, 64)
	out = append(out, '[')
	for i, it := range items {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, sanitizeRaw(it, depth+1, "")...)
	}
	return append(out, ']')
}

func sanitizeObj(o *jsonedit.Obj, depth int, parent string) []byte {
	if depth > maxDepth {
		return []byte("null")
	}
	members := o.Members()
	if len(members) > maxKeys {
		members = members[:maxKeys]
	}
	out := make([]byte, 0, 64)
	out = append(out, '{')
	first := true
	lowParent := strings.ToLower(parent)
	for _, m := range members {
		low := strings.ToLower(m.Key)
		if _, sensitive := sensitiveFields[low]; sensitive {
			pricing := lowParent == "pricing" &&
				(low == "prompt" || low == "completion" || low == "input" || low == "output") &&
				(isNumberToken(m.Raw) || (len(m.Raw) > 0 && m.Raw[0] == '"'))
			counter := (low == "error" || low == "errors" || low == "tokens") && isNumberToken(m.Raw)
			if !pricing && !counter {
				continue
			}
		}
		if !first {
			out = append(out, ',')
		}
		first = false
		key, _ := jsonedit.Marshal(m.Key, jsonedit.Starlette)
		out = append(out, key...)
		out = append(out, ':')
		out = append(out, sanitizeRaw(m.Raw, depth+1, m.Key)...)
	}
	return append(out, '}')
}

// sanitizeRaw sanitizes one raw JSON value found at depth.
func sanitizeRaw(raw json.RawMessage, depth int, parent string) []byte {
	if depth > maxDepth || len(raw) == 0 {
		return []byte("null")
	}
	switch raw[0] {
	case '{':
		o, err := jsonedit.Parse(raw)
		if err != nil {
			return []byte("null")
		}
		return sanitizeObj(o, depth, parent)
	case '[':
		items, ok := rawArray(raw)
		if !ok {
			return []byte("null")
		}
		return sanitizeList(items, depth)
	case '"':
		return truncateString(raw)
	case 't', 'f', 'n':
		return raw
	}
	return normNumber(raw)
}

func rawArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	w := jsonedit.NewObj()
	w.SetRaw("v", raw)
	return w.Arr("v")
}

// normNumber renders a number the way json.dumps would after json.loads (1e2 -> 100.0, -0 -> 0). Non-finite
// values cannot be rendered by the Starlette profile and become null.
func normNumber(raw json.RawMessage) []byte {
	out, err := jsonedit.Reformat(raw, jsonedit.Starlette)
	if err != nil {
		return []byte("null")
	}
	return out
}

// normRaw re-renders any raw JSON value in the Starlette profile (used for values echoed from wrappers.json).
func normRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nullRaw
	}
	out, err := jsonedit.Reformat(raw, jsonedit.Starlette)
	if err != nil {
		return nullRaw
	}
	return out
}

// decodeString returns the decoded value of a raw JSON string.
func decodeString(raw json.RawMessage) string {
	if bytes.IndexByte(raw, '\\') < 0 && len(raw) >= 2 {
		return string(raw[1 : len(raw)-1])
	}
	w := jsonedit.NewObj()
	w.SetRaw("s", raw)
	s, _ := w.Str("s")
	return s
}

// truncateString is `value[:2000]` (code points) of a raw JSON string, re-rendered as JSON.
func truncateString(raw json.RawMessage) []byte {
	if bytes.IndexByte(raw, '\\') < 0 && len(raw) <= maxStrChars+2 {
		return raw // no escapes and at most 2000 bytes: already the canonical rendering
	}
	s := decodeString(raw)
	if len(s) > maxStrChars && utf8.RuneCountInString(s) > maxStrChars {
		n := 0
		for i := range s {
			if n == maxStrChars {
				s = s[:i]
				break
			}
			n++
		}
	}
	out, err := jsonedit.Marshal(s, jsonedit.Starlette)
	if err != nil {
		return []byte(`""`)
	}
	return out
}

// numericFields is NUMERIC_FIELDS.
var numericFields = []string{
	"keys", "available", "keys_loaded", "total_keys", "available_keys", "models_cached", "uptime", "uptime_seconds",
	"total_requests", "requests", "errors", "total_errors", "success_count",
	"error_count", "avg_latency_ms", "p50_latency_ms", "p95_latency_ms",
	"input_tokens", "output_tokens", "total_tokens", "tokens_in", "tokens_out",
	"requests_total", "errors_total", "success_rate", "error_rate", "rate_limits",
}

// number is one finite counter: an exact integer or a float.
type number struct {
	isInt bool
	i     *big.Int
	f     float64
	text  []byte // rendering as json.dumps would print it
}

// parseNumber classifies a raw number token; ok is false for non-finite values and non-numbers.
func parseNumber(raw json.RawMessage) (number, bool) {
	if !isNumberToken(raw) || raw[0] == 'N' || raw[0] == 'I' || (len(raw) > 1 && raw[0] == '-' && raw[1] == 'I') {
		return number{}, false
	}
	text, err := jsonedit.Reformat(raw, jsonedit.Starlette)
	if err != nil {
		return number{}, false
	}
	if bytes.ContainsAny(text, ".eE") {
		f, err := strconv.ParseFloat(string(text), 64)
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return number{}, false
		}
		return number{f: f, text: text}, true
	}
	i, ok := new(big.Int).SetString(string(text), 10)
	if !ok {
		return number{}, false
	}
	return number{isInt: true, i: i, text: text}, true
}

func (n number) float() float64 {
	if !n.isInt {
		return n.f
	}
	f, _ := new(big.Float).SetInt(n.i).Float64()
	return f
}

// sub is Python's `a - b`.
func (n number) sub(m number) json.RawMessage {
	if n.isInt && m.isInt {
		return json.RawMessage(new(big.Int).Sub(n.i, m.i).String())
	}
	out, err := jsonedit.Marshal(n.float()-m.float(), jsonedit.Starlette)
	if err != nil {
		return nullRaw
	}
	return out
}

// safeNumbers is safe_numbers: only the allow-listed numeric counters of the body and of its metrics, summary,
// totals and key_pool containers (later containers win).
func safeNumbers(b body) map[string]number {
	out := map[string]number{}
	o := b.dict()
	if o == nil {
		return out
	}
	containers := []*jsonedit.Obj{o}
	for _, k := range []string{"metrics", "summary", "totals", "key_pool"} {
		if c, ok := o.Obj(k); ok {
			containers = append(containers, c)
		} else {
			containers = append(containers, nil)
		}
	}
	for _, c := range containers {
		if c == nil {
			continue
		}
		for _, k := range numericFields {
			raw, ok := c.Get(k)
			if !ok {
				continue
			}
			if n, ok := parseNumber(raw); ok {
				out[k] = n
			}
		}
	}
	return out
}

// mergeCounters is {**safe_numbers(health), **safe_numbers(stats)}.
func mergeCounters(a, b map[string]number) map[string]number {
	out := make(map[string]number, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// countersJSON renders the merged counters (key order is unspecified in the original; sorted here).
func countersJSON(c map[string]number) json.RawMessage {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	o := jsonedit.NewObj()
	for _, k := range keys {
		o.SetRaw(k, c[k].text)
	}
	return o.Bytes()
}

// pick is `counters.get(a, counters.get(b, counters.get(c)))`.
func (c counterSet) pick(names ...string) (number, bool) {
	for _, n := range names {
		if v, ok := c[n]; ok {
			return v, true
		}
	}
	return number{}, false
}

type counterSet map[string]number

// keySummary is the key_summary object (DASHBOARD-015): total, available, blocked, labels_redacted.
func keySummary(c counterSet) json.RawMessage {
	total, hasTotal := c.pick("keys", "total_keys", "keys_loaded")
	avail, hasAvail := c.pick("available", "available_keys")
	o := jsonedit.NewObj()
	set := func(k string, n number, ok bool) {
		if ok {
			o.SetRaw(k, n.text)
		} else {
			o.SetRaw(k, nullRaw)
		}
	}
	set("total", total, hasTotal)
	set("available", avail, hasAvail)
	if hasTotal && hasAvail {
		o.SetRaw("blocked", total.sub(avail))
	} else {
		o.SetRaw("blocked", nullRaw)
	}
	o.SetRaw("labels_redacted", trueRaw)
	return o.Bytes()
}
