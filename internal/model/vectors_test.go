// Parity: common/model/identity.py:12-24; common/model/validation.py:1-76; common/model/metadata.py:15-115; common/model/sanitize.py:1-75 | MODEL-018, MODEL-028, MODEL-037, MODEL-051, MODEL-052
package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// The vector files under testdata/vectors were produced once from the pure functions of the reference
// common/model package (run from an isolated copy outside the reference tree). The Go tests only read them.

func loadVectors(t *testing.T, name string, v interface{}) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "vectors", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

type strVec struct {
	In  string `json:"in"`
	Out string `json:"out"`
}

type miscVectors struct {
	Normalize []strVec `json:"normalize"`
	Lower     []strVec `json:"lower"`
	Strip     []strVec `json:"strip"`
	PosInt    []struct {
		In  string          `json:"in"`
		Out json.RawMessage `json:"out"`
	} `json:"positive_int"`
	Extract []struct {
		In  json.RawMessage   `json:"in"`
		Out []json.RawMessage `json:"out"`
	} `json:"extract_limits"`
	ValidateModelID []struct {
		In  string `json:"in"`
		Out struct {
			OK  *string `json:"ok"`
			Err *string `json:"err"`
		} `json:"out"`
	} `json:"validate_model_id"`
	ValidateProvider []struct {
		In  string `json:"in"`
		Out struct {
			OK  *string `json:"ok"`
			Err *string `json:"err"`
		} `json:"out"`
	} `json:"validate_provider"`
	Endpoint []struct {
		In  string `json:"in"`
		Out struct {
			OK  *string `json:"ok"`
			Err *string `json:"err"`
		} `json:"out"`
	} `json:"endpoint"`
}

func TestVectors_python_string_helpers(t *testing.T) {
	var v miscVectors
	loadVectors(t, "misc.json", &v)
	for _, c := range v.Normalize {
		if got := NormalizeModelSyntax(c.In); got != c.Out {
			t.Errorf("NormalizeModelSyntax(%q) = %q, want %q", c.In, got, c.Out)
		}
	}
	for _, c := range v.Lower {
		if got := PyLower(c.In); got != c.Out {
			t.Errorf("PyLower(%q) = %q, want %q", c.In, got, c.Out)
		}
	}
	for _, c := range v.Strip {
		if got := PyStrip(c.In); got != c.Out {
			t.Errorf("PyStrip(%q) = %q, want %q", c.In, got, c.Out)
		}
	}
}

func TestVectors_positive_int_and_extract(t *testing.T) {
	var v miscVectors
	loadVectors(t, "misc.json", &v)
	for _, c := range v.PosInt {
		got, ok := PositiveInt(json.RawMessage(c.In))
		want := string(c.Out)
		if want == "null" {
			if ok {
				t.Errorf("PositiveInt(%s) = %d, want none", c.In, got)
			}
			continue
		}
		if !ok || json.Number(want).String() != jsonInt(got) {
			t.Errorf("PositiveInt(%s) = %d,%v want %s", c.In, got, ok, want)
		}
	}
}

func TestVectors_extract_limits(t *testing.T) {
	var v miscVectors
	loadVectors(t, "misc.json", &v)
	if len(v.Extract) == 0 {
		t.Fatal("no vectors")
	}
	for _, c := range v.Extract {
		o, err := jsonedit.Parse(c.In)
		if err != nil {
			t.Fatal(err)
		}
		lim := ExtractLimits(o)
		var wantLim map[string]int64
		var wantFields map[string]string
		if err := json.Unmarshal(c.Out[0], &wantLim); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(c.Out[1], &wantFields); err != nil {
			t.Fatal(err)
		}
		for _, k := range limitKeys {
			if lim.Get(k) != wantLim[k] || lim.Fields[k] != wantFields[k] {
				t.Errorf("ExtractLimits(%s)[%s] = %d (%q), want %d (%q)", c.In, k, lim.Get(k), lim.Fields[k], wantLim[k], wantFields[k])
			}
		}
	}
}

func jsonInt(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestVectors_validators_and_endpoint(t *testing.T) {
	var v miscVectors
	loadVectors(t, "misc.json", &v)
	for _, c := range v.ValidateModelID {
		got, err := ValidateModelID(c.In)
		switch {
		case c.Out.Err != nil:
			if err == nil || err.Error() != *c.Out.Err {
				t.Errorf("ValidateModelID(%q) err = %v, want %q", c.In, err, *c.Out.Err)
			}
		default:
			if err != nil || got != *c.Out.OK {
				t.Errorf("ValidateModelID(%q) = %q,%v want %q", c.In, got, err, *c.Out.OK)
			}
		}
	}
	for _, c := range v.ValidateProvider {
		got, err := ValidateProviderName(c.In)
		switch {
		case c.Out.Err != nil:
			if err == nil || err.Error() != *c.Out.Err {
				t.Errorf("ValidateProviderName(%q) err = %v, want %q", c.In, err, *c.Out.Err)
			}
		default:
			if err != nil || got != *c.Out.OK {
				t.Errorf("ValidateProviderName(%q) = %q,%v want %q", c.In, got, err, *c.Out.OK)
			}
		}
	}
	for _, c := range v.Endpoint {
		got, err := SafeEndpoint(c.In)
		switch {
		case c.Out.Err != nil:
			if err == nil {
				t.Errorf("SafeEndpoint(%q) = %q, want an error (%s)", c.In, got, *c.Out.Err)
			}
		default:
			if err != nil || got != *c.Out.OK {
				t.Errorf("SafeEndpoint(%q) = %q,%v want %q", c.In, got, err, *c.Out.OK)
			}
		}
	}
}

type sanVec struct {
	In  string `json:"in"`
	Max int    `json:"max"`
	Out string `json:"out"`
}

func TestVectors_sanitize_error_detail(t *testing.T) {
	var v struct {
		Str []sanVec `json:"sanitize_str"`
		Val []sanVec `json:"sanitize_value"`
	}
	loadVectors(t, "sanitize.json", &v)
	bad := 0
	for _, c := range v.Str {
		if got := SanitizeErrorDetail(c.In, c.Max); got != c.Out {
			bad++
			if bad <= 12 {
				t.Errorf("SanitizeErrorDetail(%q, %d)\n got  %q\n want %q", c.In, c.Max, got, c.Out)
			}
		}
	}
	for _, c := range v.Val {
		if got := SanitizeErrorValue(json.RawMessage(c.In), c.Max); got != c.Out {
			t.Errorf("SanitizeErrorValue(%s)\n got  %q\n want %q", c.In, got, c.Out)
		}
	}
	if bad > 0 {
		t.Errorf("%d/%d sanitize vectors differ", bad, len(v.Str))
	}
}

var _ = jsonedit.NewObj
