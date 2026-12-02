// Parity: docs/architecture/CORE_V2_DESIGN.md:295 (section 5.4 L1 JSON-semantic equality, normalisers) | enabling WP09, owns no contract IDs
package diff

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// jv is a parsed JSON value that remembers member order.
type jv struct {
	kind byte // 'o' object, 'a' array, 's' string, 'n' number, 'b' bool, 'z' null
	str  string
	keys []string
	obj  map[string]*jv
	arr  []*jv
}

// parseJSON parses exactly one JSON value; duplicate keys follow Python
// json.loads (last value wins, first position kept).
func parseJSON(b []byte) (*jv, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := readValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data after JSON value")
	}
	return v, nil
}

func readValue(dec *json.Decoder) (*jv, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch x := t.(type) {
	case json.Delim:
		switch x {
		case '{':
			o := &jv{kind: 'o', obj: map[string]*jv{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, _ := kt.(string)
				v, err := readValue(dec)
				if err != nil {
					return nil, err
				}
				if _, dup := o.obj[k]; !dup {
					o.keys = append(o.keys, k)
				}
				o.obj[k] = v
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			a := &jv{kind: 'a'}
			for dec.More() {
				v, err := readValue(dec)
				if err != nil {
					return nil, err
				}
				a.arr = append(a.arr, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return a, nil
		}
		return nil, fmt.Errorf("unexpected delimiter %v", x)
	case string:
		return &jv{kind: 's', str: x}, nil
	case json.Number:
		return &jv{kind: 'n', str: canonNumber(string(x))}, nil
	case bool:
		return &jv{kind: 'b', str: strconv.FormatBool(x)}, nil
	case nil:
		return &jv{kind: 'z', str: "null"}, nil
	}
	return nil, fmt.Errorf("unexpected token %T", t)
}

var intRE = regexp.MustCompile(`^-?[0-9]+$`)

// canonNumber maps equal spellings of one number to a single form while keeping
// the integer and float kinds apart, because the spelling is observable on the
// wire (Python re-serialises 1.0 as "1.0", an integer stays "1"): integers stay
// exact digits ("-0" is "0"), every other literal is a float and uses the
// shortest round-trip form, with ".0" added to an integral value, so 1.0, 1.00
// and 1e0 are equal to each other but never equal to the integer 1.
func canonNumber(s string) string {
	if intRE.MatchString(s) {
		if s == "-0" {
			return "0"
		}
		return s
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	t := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(t, ".eIN") {
		t += ".0"
	}
	return t
}

// render writes v back as compact JSON (in member order, or sorted when sorted is set).
func (v *jv) render(sorted bool) string {
	var b strings.Builder
	v.write(&b, sorted)
	return b.String()
}

func (v *jv) write(b *strings.Builder, sorted bool) {
	switch v.kind {
	case 'o':
		b.WriteByte('{')
		keys := v.keys
		if sorted {
			keys = sortedKeys(v)
		}
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
			v.obj[k].write(b, sorted)
		}
		b.WriteByte('}')
	case 'a':
		b.WriteByte('[')
		for i, e := range v.arr {
			if i > 0 {
				b.WriteByte(',')
			}
			e.write(b, sorted)
		}
		b.WriteByte(']')
	case 's':
		sb, _ := json.Marshal(v.str)
		b.Write(sb)
	default:
		b.WriteString(v.str)
	}
}

func sortedKeys(v *jv) []string {
	keys := append([]string(nil), v.keys...)
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// ---- normalisers ----

var (
	prefixedID = regexp.MustCompile(`^(chatcmpl|cmpl|msg|resp|toolu|call|req|rs|fc|run|item|trace|gen|resp_msg|chatcmpl-tool)[-_][A-Za-z0-9_-]{6,}$`)
	uuidRE     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	hexID      = regexp.MustCompile(`^[0-9a-f]{24,64}$`)
)

// defaultTimeKeys are members whose value is a clock reading and is masked.
var defaultTimeKeys = map[string]bool{
	"created": true, "created_at": true, "updated_at": true, "timestamp": true, "ts": true,
	"checked_at": true, "expires_at": true, "last_sync": true, "last_attempt": true,
	"uptime": true, "uptime_s": true, "uptime_seconds": true, "completed_at": true, "started_at": true,
}

// normCfg selects what normalise masks. Masking hides a real divergence when it
// covers a value the Go side must reproduce exactly, so the defaults are:
//   - an identifier the scenario itself supplies (a client tool_use / tool_call
//     id, a scripted upstream id) is never masked: a translator that rewrites it,
//     or pairs a tool_use with the wrong tool_result, differs;
//   - hex fingerprints and clock members are masked in response bodies only,
//     never in the upstream request bodies of L4;
//   - compare.raw_ids / compare.raw_times switch generated-id and clock masking
//     off for a scenario (model lists, status payloads, id-preservation checks).
type normCfg struct {
	ignore []string
	keep   map[string]bool // strings the scenario supplies: compared verbatim
	ids    bool            // mask generated identifiers (prefixed ids, uuids)
	hex    bool            // mask long lowercase hex strings
	times  bool            // mask clock members
	// nativeSSE: the scenario is tagged native-sse, so clean event streams are
	// compared byte for byte (L3) instead of frame by frame (L2).
	nativeSSE bool
}

// quotedRE finds string-like tokens in request and upstream scripts (JSON, SSE data lines).
var quotedRE = regexp.MustCompile(`"([^"\\]{6,200})"`)

// scenarioStrings collects the generated-looking identifiers a scenario supplies
// itself, in requests and in scripted upstream answers.
func scenarioStrings(sc *scenario.Scenario) map[string]bool {
	keep := map[string]bool{}
	add := func(text string) {
		for _, m := range quotedRE.FindAllStringSubmatch(text, -1) {
			if _, masked := maskID(m[1], true); masked {
				keep[m[1]] = true
			}
		}
	}
	addB64 := func(b64 string) {
		if b64 == "" {
			return
		}
		if raw, err := base64.StdEncoding.DecodeString(b64); err == nil {
			add(string(raw))
		}
	}
	for _, r := range sc.Requests {
		add(string(r.JSON))
		add(r.Body)
		addB64(r.BodyB64)
		addB64(r.RawB64)
	}
	for _, st := range sc.Upstream {
		add(st.Body)
		addB64(st.BodyB64)
		for _, c := range st.Chunks {
			add(c.Data)
			addB64(c.DataB64)
		}
	}
	return keep
}

// newNorm builds the response-side normaliser configuration of sc.
func newNorm(sc *scenario.Scenario) normCfg {
	c := sc.Compare
	return normCfg{ignore: c.IgnorePaths, keep: scenarioStrings(sc), ids: !c.RawIDs, hex: !c.RawIDs, times: !c.RawTimes}
}

// request returns the configuration for upstream REQUEST bodies: no clock or hex masking.
func (n normCfg) request() normCfg {
	n.hex, n.times = false, false
	return n
}

// maskID returns a placeholder for generated identifiers; hex selects the long hex rule.
func maskID(s string, hex bool) (string, bool) {
	if m := prefixedID.FindStringSubmatch(s); m != nil {
		return "<" + strings.TrimRight(m[1], "-_") + "-id>", true
	}
	if uuidRE.MatchString(s) {
		return "<uuid>", true
	}
	if hex && hexID.MatchString(s) {
		return "<hex-id>", true
	}
	return s, false
}

// pathMatch matches a path (segments, array positions as "[]") against a
// pattern such as "$.a.b", "$..pid" (any depth) or "$.a[*].id".
func pathMatch(pattern string, segs []string) bool {
	p := strings.TrimPrefix(pattern, "$")
	p = strings.ReplaceAll(p, "[*]", ".[]")
	p = strings.ReplaceAll(p, "..", ".**.")
	var ps []string
	for _, x := range strings.Split(p, ".") {
		if x != "" {
			ps = append(ps, x)
		}
	}
	return matchSegs(ps, segs)
}

func matchSegs(ps, segs []string) bool {
	if len(ps) == 0 {
		return len(segs) == 0
	}
	switch ps[0] {
	case "**":
		for i := 0; i <= len(segs); i++ {
			if matchSegs(ps[1:], segs[i:]) {
				return true
			}
		}
		return false
	case "*":
		return len(segs) > 0 && matchSegs(ps[1:], segs[1:])
	}
	return len(segs) > 0 && ps[0] == segs[0] && matchSegs(ps[1:], segs[1:])
}

// normalise masks identifiers, clock members and ignored paths in place.
func normalise(v *jv, segs []string, nc *normCfg) {
	for _, p := range nc.ignore {
		if pathMatch(p, segs) {
			*v = jv{kind: 's', str: "<ignored>"}
			return
		}
	}
	switch v.kind {
	case 'o':
		for _, k := range v.keys {
			c := v.obj[k]
			child := append(append([]string(nil), segs...), k)
			if nc.times && defaultTimeKeys[strings.ToLower(k)] && (c.kind == 'n' || c.kind == 's') {
				*c = jv{kind: 's', str: "<ts>"}
				continue
			}
			normalise(c, child, nc)
		}
	case 'a':
		for _, e := range v.arr {
			normalise(e, append(append([]string(nil), segs...), "[]"), nc)
		}
	case 's':
		if !nc.keep[v.str] {
			if m, ok := maskID(v.str, nc.hex); ok && nc.ids {
				v.str = m
			}
		}
	}
}

// jdiff appends the differences between two normalised trees.
func jdiff(out *[]Diff, level, where, field string, a, b *jv, keyOrder bool, limit int) {
	if len(*out) >= limit {
		return
	}
	add := func(f, x, y string) {
		if len(*out) < limit {
			*out = append(*out, Diff{Level: level, Where: where, Field: f, A: clip(x), B: clip(y)})
		}
	}
	if a.kind != b.kind {
		add(field, a.render(true), b.render(true))
		return
	}
	switch a.kind {
	case 'o':
		if keyOrder && strings.Join(a.keys, "\x00") != strings.Join(b.keys, "\x00") {
			add(field+"#key-order", strings.Join(a.keys, ","), strings.Join(b.keys, ","))
		}
		for _, k := range sortedKeys(a) {
			bv, ok := b.obj[k]
			if !ok {
				add(field+"."+k, a.obj[k].render(true), "<missing>")
				continue
			}
			jdiff(out, level, where, field+"."+k, a.obj[k], bv, keyOrder, limit)
		}
		for _, k := range sortedKeys(b) {
			if _, ok := a.obj[k]; !ok {
				add(field+"."+k, "<missing>", b.obj[k].render(true))
			}
		}
	case 'a':
		if len(a.arr) != len(b.arr) {
			add(field+"#len", strconv.Itoa(len(a.arr)), strconv.Itoa(len(b.arr)))
		}
		n := len(a.arr)
		if len(b.arr) < n {
			n = len(b.arr)
		}
		for i := 0; i < n; i++ {
			jdiff(out, level, where, fmt.Sprintf("%s[%d]", field, i), a.arr[i], b.arr[i], keyOrder, limit)
		}
	default:
		if a.str != b.str {
			add(field, a.str, b.str)
		}
	}
}
