// Parity: common/env_reload.py:92-112,403-414 (recorded vectors); Python int()/float() | HOT-005, HOT-006, HOT-009, HOT-027, CONTRACT-038
package envfile

import (
	"encoding/json"
	"math"
	"os"
	"reflect"
	"strconv"
	"testing"
)

type pyVectors struct {
	Parse []struct {
		In          string            `json:"in"`
		Want        map[string]string `json:"want"`
		Fingerprint string            `json:"fingerprint"`
	} `json:"parse"`
	Conv struct {
		Int []struct {
			In  string      `json:"in"`
			OK  bool        `json:"ok"`
			V   json.Number `json:"v"`
			Err string      `json:"err"`
		} `json:"int"`
		Float []struct {
			In  string `json:"in"`
			OK  bool   `json:"ok"`
			V   string `json:"v"`
			Err string `json:"err"`
		} `json:"float"`
	} `json:"conv"`
}

func loadVectors(t *testing.T) pyVectors {
	t.Helper()
	raw, err := os.ReadFile("../../tests/scenarios/WP03/env_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v pyVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Parse) < 500 {
		t.Fatalf("vector file truncated: %d parse cases", len(v.Parse))
	}
	return v
}

// The vectors were recorded from a verbatim transcription of parse_env_file and _hash (the reference
// tree is read-only and never executed): the Go parser and fingerprint must agree on every one.
func TestC_HOT_005_parser_matches_recorded_python_vectors(t *testing.T) {
	v := loadVectors(t)
	for i, c := range v.Parse {
		got := ParseText(c.In, DialectShared)
		want := Snapshot(c.Want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("case %d ParseText(%q) = %v, want %v", i, c.In, map[string]string(got), c.Want)
			continue
		}
		if fp := Fingerprint(got); fp != c.Fingerprint {
			t.Errorf("case %d fingerprint(%q) = %s, want %s", i, c.In, fp, c.Fingerprint)
		}
		// Through the byte entry point (valid UTF-8, no NUL) the result is identical.
		if b, err := ParseBytes([]byte(c.In), DialectShared); err != nil || !reflect.DeepEqual(b, want) {
			t.Errorf("case %d ParseBytes: %v %v", i, b, err)
		}
	}
}

func TestC_CONTRACT_038_int_and_float_conversion_match_python(t *testing.T) {
	v := loadVectors(t)
	for _, c := range v.Conv.Int {
		got, err := PyInt(c.In)
		if c.In == "99999999999999999999" {
			// Python ints are unbounded; values outside int64 are rejected (documented limit).
			if err == nil {
				t.Errorf("PyInt(%q) must be rejected as out of range", c.In)
			}
			continue
		}
		if c.OK != (err == nil) {
			t.Errorf("PyInt(%q): err=%v, python ok=%v (%s)", c.In, err, c.OK, c.Err)
			continue
		}
		if c.OK && strconv.FormatInt(got, 10) != c.V.String() {
			t.Errorf("PyInt(%q) = %d, want %s", c.In, got, c.V)
		}
		if !c.OK && err.Error() != c.Err {
			t.Errorf("PyInt(%q) error %q, want %q", c.In, err.Error(), c.Err)
		}
	}
	for _, c := range v.Conv.Float {
		got, err := PyFloat(c.In)
		if c.OK != (err == nil) {
			t.Errorf("PyFloat(%q): err=%v, python ok=%v (%s)", c.In, err, c.OK, c.Err)
			continue
		}
		if !c.OK {
			if err.Error() != c.Err {
				t.Errorf("PyFloat(%q) error %q, want %q", c.In, err.Error(), c.Err)
			}
			continue
		}
		switch c.V {
		case "nan":
			if !math.IsNaN(got) {
				t.Errorf("PyFloat(%q) = %v, want nan", c.In, got)
			}
		case "inf":
			if !math.IsInf(got, 1) {
				t.Errorf("PyFloat(%q) = %v, want +inf", c.In, got)
			}
		case "-inf":
			if !math.IsInf(got, -1) {
				t.Errorf("PyFloat(%q) = %v, want -inf", c.In, got)
			}
		default:
			want, _ := strconv.ParseFloat(c.V, 64)
			if got != want {
				t.Errorf("PyFloat(%q) = %v, want %v", c.In, got, want)
			}
		}
	}
}
