// Parity: tests for TRANSLATIONS-053 (native-path body transparency); CONTRACT-008 ordering/null preservation exercised here at unit level | TRANSLATIONS-053
package jsonedit

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func mustParse(t *testing.T, s string) *Obj {
	t.Helper()
	o, err := Parse([]byte(s))
	if err != nil {
		t.Fatalf("Parse(%q): %v", s, err)
	}
	return o
}

// TestC_TRANSLATIONS_053_NativeBodyByteExact: unknown fields, nulls, big ints, number spellings, escapes and unicode
// survive Parse -> Bytes untouched; only whitespace between tokens is removed.
func TestC_TRANSLATIONS_053_NativeBodyByteExact(t *testing.T) {
	in := `{ "model" : "alias" ,"messages":[ {"role":"user","content":null,"future_field":{"a":[1, 2,  3]}} ],` +
		`"big":123456789012345678901234567890,"f":1.0,"e":1e5,"E":1E+5,"neg0":-0,"nul":null,"t":true,` +
		`"s":"caf\u00e9 \/ \ud83d\ude00 \"q\" é 日本","tools":[{"type":"future_tool_type","x":{"$ref":"#/y"}}],"nan":NaN}`
	want := `{"model":"alias","messages":[ {"role":"user","content":null,"future_field":{"a":[1, 2,  3]}} ],` +
		`"big":123456789012345678901234567890,"f":1.0,"e":1e5,"E":1E+5,"neg0":-0,"nul":null,"t":true,` +
		`"s":"caf\u00e9 \/ \ud83d\ude00 \"q\" é 日本","tools":[{"type":"future_tool_type","x":{"$ref":"#/y"}}],"nan":NaN}`
	o := mustParse(t, in)
	if got := string(o.Bytes()); got != want {
		t.Fatalf("round trip differs:\n got  %s\n want %s", got, want)
	}
	for k, raw := range map[string]string{"big": "123456789012345678901234567890", "f": "1.0", "e": "1e5", "E": "1E+5", "neg0": "-0",
		"nul": "null", "s": `"caf\u00e9 \/ \ud83d\ude00 \"q\" é 日本"`, "nan": "NaN"} {
		got, ok := o.Get(k)
		if !ok || string(got) != raw {
			t.Errorf("Get(%q)=%q,%v want %q", k, got, ok, raw)
		}
	}
	if got, _ := o.Str("s"); got != "café / \U0001F600 \"q\" é 日本" {
		t.Errorf("Str decode: %q", got)
	}
	if got, _ := o.Get("messages"); !strings.HasPrefix(string(got), `[ {"role"`) {
		t.Errorf("nested whitespace must be preserved verbatim: %q", got)
	}
	// Parse must not alias the caller's buffer.
	buf := []byte(`{"a":"x"}`)
	o2, _ := Parse(buf)
	buf[6] = 'Z'
	if string(o2.Bytes()) != `{"a":"x"}` {
		t.Errorf("Parse aliased caller buffer: %s", o2.Bytes())
	}
}

// TestC_TRANSLATIONS_053_OnlyNamedFieldsEdited: the native-path edit set (model alias, Nous tags, stream_options) changes
// exactly the named members and keeps every other member and the member order.
func TestC_TRANSLATIONS_053_OnlyNamedFieldsEdited(t *testing.T) {
	o := mustParse(t, `{"z":1,"model":"alias","tags":null,"stream":true,"unknown":{"k":[null]},"a":0.10}`)
	if err := o.Set("model", "provider/real-model"); err != nil {
		t.Fatal(err)
	}
	if err := o.Set("tags", []string{"product=x", "client=y"}); err != nil {
		t.Fatal(err)
	}
	if err := o.Set("stream_options", mustParse(t, `{"include_usage":true}`)); err != nil {
		t.Fatal(err)
	}
	want := `{"z":1,"model":"provider/real-model","tags":["product=x","client=y"],"stream":true,"unknown":{"k":[null]},"a":0.10,"stream_options":{"include_usage":true}}`
	if got := string(o.Bytes()); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	o.Delete("stream")
	o.Delete("absent")
	if got := string(o.Bytes()); got != `{"z":1,"model":"provider/real-model","tags":["product=x","client=y"],"unknown":{"k":[null]},"a":0.10,"stream_options":{"include_usage":true}}` {
		t.Fatalf("after Delete: %s", got)
	}
}

// TestC_TRANSLATIONS_053_InsertionOrderAndDuplicates: key order is insertion order; duplicate keys follow Python
// json.loads (last value wins, first position).
func TestC_TRANSLATIONS_053_InsertionOrderAndDuplicates(t *testing.T) {
	o := mustParse(t, `{"b":1,"a":2,"c":3,"a":9,"b":{"x":1},"c":null}`)
	if got := strings.Join(o.Keys(), ","); got != "b,a,c" {
		t.Fatalf("keys %s", got)
	}
	if got := string(o.Bytes()); got != `{"b":{"x":1},"a":9,"c":null}` {
		t.Fatalf("dup collapse: %s", got)
	}
	if v, ok := o.Get("c"); !ok || string(v) != "null" {
		t.Fatalf("null member must stay present: %q %v", v, ok)
	}
	// larger objects use the index; behaviour must be identical
	var sb strings.Builder
	sb.WriteString("{")
	for i := 0; i < 40; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(`"k` + string(rune('A'+i%26)) + string(rune('a'+i/26)) + `":` + string(rune('0'+i%10)))
	}
	sb.WriteString(`,"kAa":"last"}`)
	big := mustParse(t, sb.String())
	if v, _ := big.Get("kAa"); string(v) != `"last"` || big.Len() != 40 || big.Keys()[0] != "kAa" {
		t.Fatalf("indexed object: %q len=%d first=%s", v, big.Len(), big.Keys()[0])
	}
	big.Delete("kBa")
	if big.Has("kBa") || big.Len() != 39 || !big.Has("kCa") {
		t.Fatalf("delete on indexed object broke lookup")
	}
	// Set on an existing key keeps its position (Python dict assignment)
	o.SetRaw("a", json.RawMessage(`"new"`))
	if got := string(o.Bytes()); got != `{"b":{"x":1},"a":"new","c":null}` {
		t.Fatalf("SetRaw position: %s", got)
	}
}

// TestC_TRANSLATIONS_053_NotObject: non-object top-level JSON yields ErrNotObject with the Python type name used by the
// body guard; the rejection happens only after the document proved syntactically valid.
func TestC_TRANSLATIONS_053_NotObject(t *testing.T) {
	cases := map[string]string{`[1]`: "list", ` "s" `: "str", `12`: "int", `1.5`: "float", `true`: "bool", `false`: "bool",
		`null`: "null", `NaN`: "float", `Infinity`: "float", `-Infinity`: "float", `1e999`: "float", `[]`: "list"}
	for doc, typ := range cases {
		_, err := Parse([]byte(doc))
		var no *NotObjectError
		if !errors.Is(err, ErrNotObject) || !errors.As(err, &no) || no.PyType != typ {
			t.Errorf("Parse(%s) = %v, want ErrNotObject/%s", doc, err, typ)
		}
	}
	if _, err := Parse([]byte(`[1,`)); errors.Is(err, ErrNotObject) {
		t.Errorf("invalid JSON must be a syntax error, not ErrNotObject")
	}
	_, err := Parse([]byte(""))
	var se *SyntaxError
	if !errors.As(err, &se) || err.Error() != "Expecting value: line 1 column 1 (char 0)" {
		t.Errorf("empty body: %v", err)
	}
}

// TestC_TRANSLATIONS_053_EncoderProfiles checks the three Python serialisations on a hand-written case.
func TestC_TRANSLATIONS_053_EncoderProfiles(t *testing.T) {
	o := NewObj()
	_ = o.Set("s", "é\u2028😀<&>\x7f\"\n")
	_ = o.Set("f", 1.0)
	_ = o.Set("g", 1e16)
	_ = o.Set("h", 0.00001)
	_ = o.Set("i", 100000.0)
	_ = o.Set("n", nil)
	_ = o.Set("l", []any{1, "a", true, nil, []any{}, NewObj()})
	_ = o.SetRaw
	cases := []struct {
		p    Profile
		want string
	}{
		{Starlette, "{\"s\":\"é\u2028😀<&>\x7f\\\"\\n\",\"f\":1.0,\"g\":1e+16,\"h\":1e-05,\"i\":100000.0,\"n\":null,\"l\":[1,\"a\",true,null,[],{}]}"},
		{PyDefault, `{"s": "\u00e9\u2028\ud83d\ude00<&>\u007f\"\n", "f": 1.0, "g": 1e+16, "h": 1e-05, "i": 100000.0, "n": null, "l": [1, "a", true, null, [], {}]}`},
		{SSEData, "{\"s\": \"é\u2028😀<&>\x7f\\\"\\n\", \"f\": 1.0, \"g\": 1e+16, \"h\": 1e-05, \"i\": 100000.0, \"n\": null, \"l\": [1, \"a\", true, null, [], {}]}"},
	}
	for _, c := range cases {
		got, err := o.Encode(c.p)
		if err != nil || string(got) != c.want {
			t.Errorf("profile %d:\n got  %q (%v)\n want %q", c.p, got, err, c.want)
		}
		m, err := Marshal(o, c.p)
		if err != nil || string(m) != c.want {
			t.Errorf("Marshal profile %d:\n got  %q (%v)", c.p, m, err)
		}
	}
	// Bytes is the compact UTF-8 form with HTML escaping off
	if got := string(o.Bytes()); !strings.Contains(got, `"s":"é`+"\u2028😀<&>\x7f"+`\"\n"`) {
		t.Errorf("Bytes must not HTML-escape: %s", got)
	}
	// NaN: Starlette refuses (ValueError in Python), PyDefault prints NaN
	n := NewObj()
	_ = n.Set("x", math.NaN())
	_ = n.Set("y", math.Inf(-1))
	if _, err := n.Encode(Starlette); !errors.Is(err, ErrNaN) {
		t.Errorf("Starlette NaN err=%v", err)
	}
	if b, err := n.Encode(PyDefault); err != nil || string(b) != `{"x": NaN, "y": -Infinity}` {
		t.Errorf("PyDefault NaN: %q %v", b, err)
	}
}

// TestC_TRANSLATIONS_053_PyFloatRepr compares float formatting with Python's repr on boundary values.
func TestC_TRANSLATIONS_053_PyFloatRepr(t *testing.T) {
	cases := map[float64]string{0.1: "0.1", 1: "1.0", -2.5: "-2.5", 1e15: "1000000000000000.0", 1e16: "1e+16", 1.5e16: "1.5e+16",
		1e-4: "0.0001", 1e-5: "1e-05", 123456789.125: "123456789.125", 5e-324: "5e-324", 1.7976931348623157e308: "1.7976931348623157e+308",
		0.30000000000000004: "0.30000000000000004", 1e22: "1e+22", 12345678901234567.0: "1.2345678901234568e+16", math.Copysign(0, -1): "-0.0"}
	for f, want := range cases {
		if got := pyFloatRepr(f); got != want {
			t.Errorf("repr(%v)=%s want %s", f, got, want)
		}
	}
}

// TestC_TRANSLATIONS_053_TypedAccessors covers the lazy typed views.
func TestC_TRANSLATIONS_053_TypedAccessors(t *testing.T) {
	o := mustParse(t, `{"o":{"a":1,"a":2,"b":[1,"x",{"y":null}]},"arr":[ 1 , "two",[3],{"k":4},null ],"empty":[],"s":"a\nb","i":-7,"f":1.5,"t":true,"u":"\ud800"}`)
	sub, ok := o.Obj("o")
	if !ok || string(sub.Bytes()) != `{"a":2,"b":[1,"x",{"y":null}]}` {
		t.Fatalf("Obj: %v %v", sub, ok)
	}
	arr, ok := o.Arr("arr")
	var got []string
	for _, e := range arr {
		got = append(got, string(e))
	}
	if !ok || strings.Join(got, "|") != `1|"two"|[3]|{"k":4}|null` {
		t.Fatalf("Arr: %v", got)
	}
	if e, ok := o.Arr("empty"); !ok || e == nil || len(e) != 0 {
		t.Fatalf("empty Arr: %v %v", e, ok)
	}
	if _, ok := o.Arr("s"); ok {
		t.Error("Arr on string")
	}
	if _, ok := o.Obj("arr"); ok {
		t.Error("Obj on array")
	}
	if s, ok := o.Str("s"); !ok || s != "a\nb" {
		t.Errorf("Str %q", s)
	}
	if _, ok := o.Str("i"); ok {
		t.Error("Str on int")
	}
	if n, ok := o.Int("i"); !ok || n != -7 {
		t.Errorf("Int %d", n)
	}
	if _, ok := o.Int("f"); ok {
		t.Error("Int on float")
	}
	if _, ok := o.Int("t"); ok {
		t.Error("Int on bool")
	}
	if b, ok := o.Bool("t"); !ok || !b {
		t.Error("Bool")
	}
	if _, ok := o.Bool("s"); ok {
		t.Error("Bool on string")
	}
	if s, ok := o.Str("u"); !ok || s != "\uFFFD" {
		t.Errorf("lone surrogate value: %q", s)
	}
	c := o.Clone()
	c.Delete("o")
	if !o.Has("o") || c.Has("o") || string(c.Bytes()) == string(o.Bytes()) {
		t.Error("Clone must be independent")
	}
}

// TestC_TRANSLATIONS_053_DepthLimit: pathological nesting is rejected, not a stack overflow.
func TestC_TRANSLATIONS_053_DepthLimit(t *testing.T) {
	deep := strings.Repeat("[", MaxDepth+5) + strings.Repeat("]", MaxDepth+5)
	if _, err := Parse([]byte(`{"a":` + deep + `}`)); !errors.Is(err, ErrDepth) {
		t.Fatalf("err=%v", err)
	}
	ok := strings.Repeat("[", 500) + strings.Repeat("]", 500)
	if _, err := Parse([]byte(`{"a":` + ok + `}`)); err != nil {
		t.Fatal(err)
	}
}

// TestC_TRANSLATIONS_053_SetValueKinds exercises Marshal for builder inputs.
func TestC_TRANSLATIONS_053_SetValueKinds(t *testing.T) {
	type S struct {
		A int    `json:"a"`
		B string `json:"b,omitempty"`
	}
	o := NewObj()
	vals := []struct {
		k string
		v any
		w string
	}{
		{"int", 42, `42`}, {"i64", int64(-1) << 62, `-4611686018427387904`}, {"u64", uint64(math.MaxUint64), `18446744073709551615`},
		{"f32", float32(0.1), `0.1`}, {"str", "<a&b>", `"<a&b>"`}, {"num", json.Number("1e5"), `1e5`}, {"raw", json.RawMessage(` {"a" : 1} `), `{"a" : 1}`},
		{"map", map[string]any{"b": 1, "a": 2}, `{"a":2,"b":1}`}, {"strs", []string{"x"}, `["x"]`}, {"nilmap", map[string]any(nil), `null`},
		{"struct", S{A: 1}, `{"a":1}`}, {"ptr", &S{A: 2, B: "<"}, `{"a":2,"b":"<"}`}, {"nilptr", (*S)(nil), `null`}, {"bad", "\xff", `"\ufffd"`},
	}
	for _, c := range vals {
		if err := o.Set(c.k, c.v); err != nil {
			t.Fatalf("%s: %v", c.k, err)
		}
	}
	for _, c := range vals {
		got, _ := o.Get(c.k)
		w := c.w
		if c.k == "bad" {
			w = "\"\uFFFD\""
		}
		if string(got) != w {
			t.Errorf("%s: got %s want %s", c.k, got, w)
		}
	}
	if err := o.Set("x", make(chan int)); err == nil {
		t.Error("unsupported type must fail")
	}
	if err := o.Set("x", json.RawMessage(`{bad`)); err == nil {
		t.Error("invalid raw must fail")
	}
}

// FuzzParse: Parse never panics, and an accepted object round-trips idempotently through Bytes.
func FuzzParse(f *testing.F) {
	for _, s := range []string{`{}`, `{"a":1}`, `{"a":"\ud800","a":2}`, `[1]`, `{"a":[1,{"b":null}],"c":1e5}`, "\xef\xbb\xbf{}", `{"a":1 "b"}`, `{"é":"\u00e9"}`} {
		f.Add([]byte(s))
	}
	for i, v := range loadVectors(f) {
		if i%7 == 0 && len(v.B64) < 400 {
			if raw, err := baseDecode(v.B64); err == nil {
				f.Add(raw)
			}
		}
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		o, err := Parse(b)
		if err != nil {
			if _, e2 := PyType(b); e2 == nil && !errors.Is(err, ErrNotObject) {
				t.Fatalf("Parse failed but PyType accepted: %v", err)
			}
			return
		}
		out := o.Bytes()
		o2, err := Parse(out)
		if err != nil {
			t.Fatalf("Bytes() output does not parse: %v\n%q", err, out)
		}
		if string(o2.Bytes()) != string(out) {
			t.Fatalf("Bytes not idempotent:\n%q\n%q", out, o2.Bytes())
		}
		if _, err := o.Encode(PyDefault); err != nil && !errors.Is(err, ErrNaN) {
			t.Fatalf("Encode: %v", err)
		}
	})
}

// TestNoGoroutinesNoChannels enforces the package rule (archlint R7 and the WP01 done-criteria) at test time, together
// with the Parity header rule R8 and R3 (no RWMutex).
func TestNoGoroutinesNoChannels(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		if len(af.Comments) == 0 || !strings.HasPrefix(af.Comments[0].Text(), "Parity:") {
			t.Errorf("%s: missing // Parity: header", f)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.GoStmt, *ast.ChanType, *ast.SelectStmt, *ast.SendStmt:
				t.Errorf("%s: goroutine/channel construct at %s", f, fset.Position(n.Pos()))
			case *ast.SelectorExpr:
				if x.Sel.Name == "RWMutex" {
					t.Errorf("%s: sync.RWMutex is banned", f)
				}
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no files checked")
	}
}

// FuzzReformat: any input either fails like json.loads or re-encodes (in every profile) into a document that parses
// to the same re-encoding (idempotence), without panics.
func FuzzReformat(f *testing.F) {
	for i, v := range loadVectors(f) {
		if i%11 == 0 && len(v.B64) < 300 {
			if raw, err := baseDecode(v.B64); err == nil {
				f.Add(raw)
			}
		}
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, p := range []Profile{Starlette, PyDefault, SSEData} {
			out, err := Reformat(b, p)
			if err != nil {
				continue
			}
			out2, err := Reformat(out, p)
			if err != nil || string(out2) != string(out) {
				t.Fatalf("profile %d not idempotent:\n in  %q\n out %q\n out2 %q (%v)", p, b, out, out2, err)
			}
		}
	})
}

// TestC_TRANSLATIONS_053_ConcurrentReads: reads of one shared Obj (also after Set/Delete/Clone growth) never write.
func TestC_TRANSLATIONS_053_ConcurrentReads(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("{")
	for i := 0; i < 20; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, `"k%d":{"v":%d}`, i, i)
	}
	sb.WriteString("}")
	parsed, err := Parse([]byte(sb.String()))
	if err != nil {
		t.Fatal(err)
	}
	small, _ := Parse([]byte(`{"a":1}`))
	for i := 0; i < 12; i++ {
		small.SetRaw(fmt.Sprintf("g%d", i), json.RawMessage("1")) // grows past the index threshold by mutation
	}
	del := parsed.Clone()
	del.Delete("k3")
	nested, _ := parsed.Obj("k5")
	objs := []*Obj{parsed, small, parsed.Clone(), del, nested}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, o := range objs {
				for i := 0; i < 50; i++ {
					o.Has("k5")
					o.Get("g7")
					o.Get("missing")
					o.Keys()
					o.Bytes()
				}
			}
		}()
	}
	wg.Wait()
	if v, ok := small.Get("g11"); !ok || string(v) != "1" {
		t.Fatalf("g11 = %q %v", v, ok)
	}
	if del.Has("k3") || !del.Has("k4") {
		t.Fatal("Delete + reindex")
	}
}
