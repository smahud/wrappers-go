// Parity: tests/e2e_runtime/mock_upstream.py:57-65 (json.dumps framing of mock chunks) | CONTRACT-051
package mockup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
)

// kv is one member of an ordered JSON object.
type kv struct {
	K string
	V interface{}
}

// obj is an insertion-ordered JSON object (the reference builds Python dicts,
// whose order is insertion order).
type obj []kv

// raw is an already-encoded JSON value that dumps copies verbatim.
type raw string

// dumps encodes v like Python json.dumps(v, ensure_ascii=ascii): separators
// ", " and ": ", non-ASCII escaped as \uXXXX (surrogate pairs) when ascii.
func dumps(v interface{}, ascii bool) string {
	var b strings.Builder
	writeVal(&b, v, ascii)
	return b.String()
}

func writeVal(b *strings.Builder, v interface{}, ascii bool) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case float64:
		b.WriteString(pyFloat(x))
	case json.Number:
		b.WriteString(pyNumber(x))
	case raw:
		b.WriteString(string(x))
	case string:
		writeStr(b, x, ascii)
	case obj:
		b.WriteByte('{')
		for i, m := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			writeStr(b, m.K, ascii)
			b.WriteString(": ")
			writeVal(b, m.V, ascii)
		}
		b.WriteByte('}')
	case []interface{}:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			writeVal(b, e, ascii)
		}
		b.WriteByte(']')
	default:
		panic(fmt.Sprintf("mockup: unsupported value %T", v))
	}
}

func writeStr(b *strings.Builder, s string, ascii bool) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r < 0x20:
				fmt.Fprintf(b, `\u%04x`, r)
			case r <= 0x7e || !ascii:
				b.WriteRune(r)
			case r > 0xFFFF:
				r1, r2 := utf16.EncodeRune(r)
				fmt.Fprintf(b, `\u%04x\u%04x`, r1, r2)
			default:
				fmt.Fprintf(b, `\u%04x`, r)
			}
		}
	}
	b.WriteByte('"')
}

// pyFloat renders a float like Python repr(float).
func pyFloat(f float64) string {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return "null"
	}
	if f == math.Trunc(f) && math.Abs(f) < 1e16 {
		return strconv.FormatFloat(f, 'f', 1, 64)
	}
	exp := math.Floor(math.Log10(math.Abs(f)))
	if exp < -4 || exp >= 16 {
		s := strconv.FormatFloat(f, 'e', -1, 64)
		// Go: 1e-05 -> "1e-05"; Python repr: 1e-05; Go uses at least two exponent digits too.
		return s
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// pyNumber re-renders a JSON number literal the way Python's json module
// would after a load/dump round trip (ints stay ints, floats use repr).
func pyNumber(n json.Number) string {
	s := n.String()
	if !strings.ContainsAny(s, ".eE") {
		return s
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	return pyFloat(f)
}

// decodeOrdered parses JSON text into obj/[]interface{}/string/json.Number/bool/nil,
// keeping member order (duplicate keys: last value wins at the first position,
// like Python json.loads).
func decodeOrdered(data []byte) (interface{}, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (interface{}, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	d, ok := t.(json.Delim)
	if !ok {
		return t, nil
	}
	if d == '[' {
		out := []interface{}{}
		for dec.More() {
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err := dec.Token()
		return out, err
	}
	out := obj{}
	idx := map[string]int{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key := kt.(string)
		v, err := decodeValue(dec)
		if err != nil {
			return nil, err
		}
		if i, dup := idx[key]; dup {
			out[i].V = v
			continue
		}
		idx[key] = len(out)
		out = append(out, kv{key, v})
	}
	_, err = dec.Token()
	return out, err
}

// get returns the member k of an obj.
func (o obj) get(k string) (interface{}, bool) {
	for _, m := range o {
		if m.K == k {
			return m.V, true
		}
	}
	return nil, false
}
