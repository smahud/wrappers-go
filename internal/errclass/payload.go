// Parity: common/model/errors.py:17-25; openrouter/src/main.py:1209-1215,1400-1407; common/translations/shared.py:299-464 | KEYPOOL-018, KEYPOOL-045, KEYPOOL-046, KEYPOOL-047, MODEL-058, TRANSLATIONS-047
package errclass

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// nodeKind enumerates the JSON value kinds of the ordered tree.
type nodeKind int

const (
	kNull nodeKind = iota
	kBool
	kNumber
	kString
	kArray
	kObject
)

// node is an insertion-ordered JSON value. Payload objects are never decoded
// into typed structs: error bodies are only inspected, never re-emitted.
type node struct {
	kind nodeKind
	b    bool
	num  string // literal as written
	str  string
	arr  []*node
	keys []string // insertion order, duplicates keep the first position
	vals map[string]*node
}

func (n *node) get(k string) (*node, bool) {
	if n == nil || n.kind != kObject {
		return nil, false
	}
	v, ok := n.vals[k]
	return v, ok
}

// maxJSONDepth caps container nesting while decoding an upstream error body.
// json.Decoder.Token enforces no limit of its own, so a 1 MiB body of '['
// would otherwise cost hundreds of MB; Python's json.loads raises
// RecursionError near depth 1000 and the callers then treat the body as text,
// which is exactly what errDepth makes PayloadFromBody do.
const maxJSONDepth = 1000

var errDepth = errors.New("errclass: json nesting too deep")

func parseNode(dec *json.Decoder, depth int) (*node, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	return nodeFromToken(dec, tok, depth)
}

func nodeFromToken(dec *json.Decoder, tok json.Token, depth int) (*node, error) {
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{', '[':
			if depth > maxJSONDepth {
				return nil, errDepth
			}
		}
		switch t {
		case '{':
			n := &node{kind: kObject, vals: map[string]*node{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, _ := kt.(string)
				v, err := parseNode(dec, depth+1)
				if err != nil {
					return nil, err
				}
				if _, dup := n.vals[key]; !dup {
					n.keys = append(n.keys, key)
				}
				n.vals[key] = v
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return n, nil
		case '[':
			n := &node{kind: kArray}
			for dec.More() {
				v, err := parseNode(dec, depth+1)
				if err != nil {
					return nil, err
				}
				n.arr = append(n.arr, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return n, nil
		}
		return nil, io.ErrUnexpectedEOF
	case string:
		return &node{kind: kString, str: t}, nil
	case json.Number:
		return &node{kind: kNumber, num: string(t)}, nil
	case bool:
		return &node{kind: kBool, b: t}, nil
	case nil:
		return &node{kind: kNull}, nil
	}
	return nil, io.ErrUnexpectedEOF
}

// Payload is an upstream error body as the Python code sees it: either a
// parsed JSON object ("dict") or plain text ("str"). Both forms expose the
// lowercase search blob the classifiers use.
type Payload struct {
	text string // str payload text, or the json.dumps(ensure_ascii=False) blob of the object
	root *node  // non-nil iff the payload is a JSON object
}

// PayloadFromText wraps a plain-text (str) payload.
func PayloadFromText(s string) Payload { return Payload{text: s} }

// PayloadFromBody wraps raw upstream bytes: a top-level JSON object becomes a
// dict payload (re-serialised the way json.dumps does), anything else is text.
func PayloadFromBody(b []byte) Payload {
	if p, ok := parseObjectBody(b); ok {
		return p
	}
	return Payload{text: string(b)}
}

// parseObjectBody decodes b when it is exactly one JSON object nested at most
// maxJSONDepth levels deep.
func parseObjectBody(b []byte) (Payload, bool) {
	trim := bytes.TrimSpace(b)
	if len(trim) == 0 || trim[0] != '{' {
		return Payload{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(trim))
	dec.UseNumber()
	n, err := parseNode(dec, 1)
	if err != nil || n.kind != kObject {
		return Payload{}, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return Payload{}, false
	}
	var sb strings.Builder
	dumpNode(&sb, n)
	return Payload{text: sb.String(), root: n}, true
}

// upstreamEnvelopeLimit is the number of characters of a non-JSON body the
// OpenRouter proxy keeps in its error envelope (error_text[:2000]).
const upstreamEnvelopeLimit = 2000

// PayloadFromOpenRouterBody mirrors how the OpenRouter proxy shapes an error
// body before classifying it (main.py:1209-1215 and :1400-1407): a body that
// json.loads cannot parse becomes
//
//	{"error": {"message": body[:2000], "type": "upstream_error", "status": N}}
//
// so the classifier sees a dict whose text starts with '{"error"' and the
// anti-bot HTML-prefix rule can never fire for it; only the marker rules can,
// and only inside the first 2000 characters. Valid JSON that is not an object
// (a list, a string, a number) is kept as text, as Python keeps it as a
// non-dict value. An empty body stays an empty text payload.
func PayloadFromOpenRouterBody(b []byte, status int) Payload {
	if p, ok := parseObjectBody(b); ok {
		return p
	}
	trim := bytes.TrimSpace(b)
	if len(trim) == 0 || (trim[0] != '{' && json.Valid(trim)) {
		return Payload{text: string(b)}
	}
	inner := &node{kind: kObject, vals: map[string]*node{
		"message": {kind: kString, str: truncRunes(string(b), upstreamEnvelopeLimit)},
		"type":    {kind: kString, str: "upstream_error"},
		"status":  {kind: kNumber, num: strconv.Itoa(status)},
	}, keys: []string{"message", "type", "status"}}
	root := &node{kind: kObject, vals: map[string]*node{"error": inner}, keys: []string{"error"}}
	var sb strings.Builder
	dumpNode(&sb, root)
	return Payload{text: sb.String(), root: root}
}

// IsObject reports whether the payload is a JSON object.
func (p Payload) IsObject() bool { return p.root != nil }

// Text returns the str payload or the json.dumps blob of the object.
func (p Payload) Text() string { return p.text }

// ErrorText mirrors common.model.errors.error_text: at most 4000 characters.
func (p Payload) ErrorText() string { return truncRunes(p.text, 4000) }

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

// blob mirrors the lowercase search text of should_cooldown_key helpers.
func (p Payload) blob() string { return strings.ToLower(p.text) }

// errObject returns body["error"] when it is an object, else the body itself
// (the lookup used by parse_retry_after and should_cooldown_key).
func (p Payload) errObject() *node {
	if p.root == nil {
		return nil
	}
	if e, ok := p.root.get("error"); ok && e.kind == kObject {
		return e
	}
	return p.root
}

// pyStr mirrors Python str(value) for JSON-decoded values.
func (n *node) pyStr() string {
	switch n.kind {
	case kNull:
		return "None"
	case kBool:
		if n.b {
			return "True"
		}
		return "False"
	case kNumber:
		return pyNumberRepr(n.num)
	case kString:
		return n.str
	default:
		var sb strings.Builder
		dumpNode(&sb, n)
		return sb.String()
	}
}

// dumpNode mirrors json.dumps(obj, ensure_ascii=False) with the default
// separators ", " and ": ".
func dumpNode(sb *strings.Builder, n *node) {
	switch n.kind {
	case kNull:
		sb.WriteString("null")
	case kBool:
		if n.b {
			sb.WriteString("true")
		} else {
			sb.WriteString("false")
		}
	case kNumber:
		sb.WriteString(pyNumberRepr(n.num))
	case kString:
		dumpString(sb, n.str)
	case kArray:
		sb.WriteByte('[')
		for i, v := range n.arr {
			if i > 0 {
				sb.WriteString(", ")
			}
			dumpNode(sb, v)
		}
		sb.WriteByte(']')
	case kObject:
		sb.WriteByte('{')
		for i, k := range n.keys {
			if i > 0 {
				sb.WriteString(", ")
			}
			dumpString(sb, k)
			sb.WriteString(": ")
			dumpNode(sb, n.vals[k])
		}
		sb.WriteByte('}')
	}
}

func dumpString(sb *strings.Builder, s string) {
	const hex = "0123456789abcdef"
	sb.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			sb.WriteString(`\"`)
		case '\\':
			sb.WriteString(`\\`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		case '\b':
			sb.WriteString(`\b`)
		case '\f':
			sb.WriteString(`\f`)
		default:
			if r < 0x20 {
				sb.WriteString(`\u00`)
				sb.WriteByte(hex[r>>4])
				sb.WriteByte(hex[r&0xf])
			} else if r == utf8.RuneError {
				sb.WriteString("�")
			} else {
				sb.WriteRune(r)
			}
		}
	}
	sb.WriteByte('"')
}

// pyNumberRepr re-renders a JSON number literal the way a json.loads then
// json.dumps round trip would: integers stay integers, everything with a
// fraction or exponent becomes the Python float repr.
func pyNumberRepr(lit string) string {
	if !strings.ContainsAny(lit, ".eE") {
		if lit == "-0" {
			return "0"
		}
		return lit
	}
	f, err := strconv.ParseFloat(lit, 64)
	if err != nil {
		return lit
	}
	return pyFloatRepr(f)
}

// pyFloatRepr renders f like Python repr(float).
func pyFloatRepr(f float64) string {
	if math.IsInf(f, 1) {
		return "Infinity"
	}
	if math.IsInf(f, -1) {
		return "-Infinity"
	}
	if math.IsNaN(f) {
		return "NaN"
	}
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	e := strconv.FormatFloat(f, 'e', -1, 64) // d.ddddde+XX
	neg := false
	if e[0] == '-' {
		neg = true
		e = e[1:]
	}
	ePos := strings.IndexByte(e, 'e')
	mant := strings.Replace(e[:ePos], ".", "", 1)
	exp, _ := strconv.Atoi(e[ePos+1:])
	var out string
	if exp < -4 || exp >= 16 {
		out = mant[:1]
		if len(mant) > 1 {
			out += "." + mant[1:]
		}
		sign := "+"
		if exp < 0 {
			sign = "-"
			exp = -exp
		}
		es := strconv.Itoa(exp)
		if len(es) < 2 {
			es = "0" + es
		}
		out += "e" + sign + es
	} else if exp >= 0 {
		if len(mant) <= exp+1 {
			out = mant + strings.Repeat("0", exp+1-len(mant)) + ".0"
		} else {
			out = mant[:exp+1] + "." + mant[exp+1:]
		}
	} else {
		out = "0." + strings.Repeat("0", -exp-1) + mant
	}
	if neg {
		out = "-" + out
	}
	return out
}
