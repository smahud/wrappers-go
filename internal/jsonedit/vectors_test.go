// Parity: tests for common/body_guard.py:111-125 and CPython json.loads/json.dumps vectors | TRANSLATIONS-053
package jsonedit

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

type pyVector struct {
	B64  string `json:"b64"`
	Err  string `json:"err"`
	Bare bool   `json:"bare"`
	Pos  int    `json:"pos"`
	Line int    `json:"line"`
	Col  int    `json:"col"`
	Type string `json:"type"`
	Prof map[string]struct {
		Out string `json:"out"`
		Err string `json:"err"`
	} `json:"prof"`
	Keys []string `json:"keys"`
}

func loadVectors(t testing.TB) []pyVector {
	t.Helper()
	raw, err := os.ReadFile("testdata/py_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vs []pyVector
	if err := json.Unmarshal(raw, &vs); err != nil {
		t.Fatal(err)
	}
	return vs
}

var profiles = map[string]Profile{"starlette": Starlette, "pydefault": PyDefault, "ssedata": SSEData}

// TestC_TRANSLATIONS_053_PythonVectors replays vectors recorded from CPython 3.11 json.loads/json.dumps (generated with
// the stdlib outside the reference tree): syntax error text and position, top-level type, duplicate-key collapse
// and the three encoder profiles must agree for every document.
func TestC_TRANSLATIONS_053_PythonVectors(t *testing.T) {
	vs := loadVectors(t)
	if len(vs) < 2000 {
		t.Fatalf("vector corpus too small: %d", len(vs))
	}
	nerr, nok := 0, 0
	for n, v := range vs {
		doc, _ := base64.StdEncoding.DecodeString(v.B64)
		if v.Err != "" {
			nerr++
			_, err := Parse(doc)
			if err == nil {
				t.Fatalf("#%d %q: Parse accepted a document Python rejects (%s)", n, doc, v.Err)
			}
			_, terr := PyType(doc)
			if terr == nil {
				t.Fatalf("#%d %q: PyType accepted a document Python rejects", n, doc)
			}
			var se *SyntaxError
			if !errors.As(terr, &se) {
				t.Fatalf("#%d %q: error %T is not *SyntaxError: %v", n, doc, terr, terr)
			}
			if se.Error() != v.Err {
				t.Fatalf("#%d %q:\n got  %q\n want %q", n, doc, se.Error(), v.Err)
			}
			if !v.Bare && (se.Pos != v.Pos || se.Line != v.Line || se.Col != v.Col) {
				t.Fatalf("#%d %q: pos/line/col got %d/%d/%d want %d/%d/%d", n, doc, se.Pos, se.Line, se.Col, v.Pos, v.Line, v.Col)
			}
			continue
		}
		nok++
		typ, err := PyType(doc)
		if err != nil || typ != v.Type {
			t.Fatalf("#%d %q: PyType=%q,%v want %q", n, doc, typ, err, v.Type)
		}
		o, perr := Parse(doc)
		if v.Type != "dict" {
			var no *NotObjectError
			if !errors.Is(perr, ErrNotObject) || !errors.As(perr, &no) || no.PyType != v.Type {
				t.Fatalf("#%d %q: Parse err %v want ErrNotObject(%s)", n, doc, perr, v.Type)
			}
		} else if perr != nil {
			t.Fatalf("#%d %q: Parse: %v", n, doc, perr)
		} else if v.Keys != nil {
			got := o.Keys()
			if len(got) != len(v.Keys) {
				t.Fatalf("#%d %q: keys %q want %q", n, doc, got, v.Keys)
			}
			for i := range got {
				if got[i] != v.Keys[i] {
					t.Fatalf("#%d %q: keys %q want %q", n, doc, got, v.Keys)
				}
			}
		}
		for name, want := range v.Prof {
			p := profiles[name]
			out, rerr := Reformat(doc, p)
			var enc []byte
			var eerr error
			if v.Type == "dict" {
				enc, eerr = o.Encode(p)
			}
			if want.Err != "" {
				if rerr == nil {
					t.Fatalf("#%d %q %s: Reformat succeeded, Python failed (%s)", n, doc, name, want.Err)
				}
				if v.Type == "dict" && eerr == nil {
					t.Fatalf("#%d %q %s: Encode succeeded, Python failed (%s)", n, doc, name, want.Err)
				}
				switch want.Err {
				case "nan":
					if !errors.Is(rerr, ErrNaN) {
						t.Fatalf("#%d %q: err %v want ErrNaN", n, doc, rerr)
					}
				case "surrogate":
					if !errors.Is(rerr, ErrSurrogate) {
						t.Fatalf("#%d %q: err %v want ErrSurrogate", n, doc, rerr)
					}
				}
				continue
			}
			exp, _ := base64.StdEncoding.DecodeString(want.Out)
			if rerr != nil || string(out) != string(exp) {
				t.Fatalf("#%d %q %s Reformat:\n got  %q (%v)\n want %q", n, doc, name, out, rerr, exp)
			}
			if v.Type == "dict" && (eerr != nil || string(enc) != string(exp)) {
				t.Fatalf("#%d %q %s Encode:\n got  %q (%v)\n want %q", n, doc, name, enc, eerr, exp)
			}
		}
	}
	t.Logf("vectors: %d accepted, %d rejected", nok, nerr)
	if nok < 1000 || nerr < 500 {
		t.Fatalf("corpus lost balance: ok=%d err=%d", nok, nerr)
	}
}

func baseDecode(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }
