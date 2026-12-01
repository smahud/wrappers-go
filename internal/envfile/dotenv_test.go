// Parity: python-dotenv load_dotenv (recorded vectors); nvidia-python/src/main.py:1158-1163; openrouter/src/main.py:251-259 | HOT-003
package envfile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

type dotenvVectors struct {
	Version string `json:"python_dotenv_version"`
	Cases   []struct {
		Name   string            `json:"name"`
		Files  []string          `json:"files"`
		Env    map[string]string `json:"env"`
		Result map[string]string `json:"result"`
	} `json:"cases"`
}

func loadDotenvVectors(t *testing.T) dotenvVectors {
	t.Helper()
	raw, err := os.ReadFile("../../tests/scenarios/WP03/dotenv_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v dotenvVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Cases) < 100 {
		t.Fatalf("dotenv vector file truncated: %d cases", len(v.Cases))
	}
	return v
}

// Every vector was recorded by running python-dotenv load_dotenv(path) (override=False,
// interpolate=True) against the same files and the same preset process environment; the Go boot of
// nvidia and openrouter must end with an identical environment.
func TestC_HOT_003_boot_dotenv_dialect_matches_python_dotenv_vectors(t *testing.T) {
	v := loadDotenvVectors(t)
	for _, c := range v.Cases {
		dir := t.TempDir()
		var files []string
		for i, content := range c.Files {
			p := filepath.Join(dir, fmt.Sprintf("case-%d.env", i))
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			files = append(files, p)
		}
		var environ []string
		for k, val := range c.Env {
			environ = append(environ, k+"="+val)
		}
		sort.Strings(environ)
		res := Boot(environ, BootSpec{Defaults: files, Dialect: DialectDotenv})
		if len(res.Problems) != 0 {
			t.Errorf("%s: unexpected problems %v", c.Name, res.Problems)
			continue
		}
		if got := res.View.Map(); !reflect.DeepEqual(got, c.Result) {
			t.Errorf("%s: boot env = %q, python-dotenv = %q (files %q)", c.Name, got, c.Result, c.Files)
		}
	}
}

// The review example: the shared hot-reload grammar keeps the quotes of a quoted value followed by an
// inline comment, python-dotenv (and therefore the nvidia/openrouter boot) strips them; the hot-reload
// and nous grammars are unchanged.
func TestC_HOT_003_boot_dotenv_differs_from_shared_grammar_where_python_does(t *testing.T) {
	text := "NVIDIA_API_KEY=\"nvapi-abc def\" # primary\nHOME_REF=${HOME}x\nESC=\"a\\nb\"\n"
	dot := ParseDotenv(text, func(n string) (string, bool) {
		if n == "HOME" {
			return "/root", true
		}
		return "", false
	})
	want := Snapshot{"NVIDIA_API_KEY": "nvapi-abc def", "HOME_REF": "/rootx", "ESC": "a\nb"}
	if !dot.Equal(want) {
		t.Fatalf("dotenv = %v", map[string]string(dot))
	}
	shared := ParseText(text, DialectShared)
	if shared["NVIDIA_API_KEY"] != `"nvapi-abc def"` || shared["HOME_REF"] != "${HOME}x" || shared["ESC"] != `a\nb` {
		t.Fatalf("shared grammar must stay as HOT-005: %v", map[string]string(shared))
	}
	if nous := ParseText(text, DialectNousBoot); nous["NVIDIA_API_KEY"] != shared["NVIDIA_API_KEY"] {
		t.Fatalf("nous grammar must stay shared-like: %v", map[string]string(nous))
	}
	// ParseText/ParseBytes/ParseFile route DialectDotenv through the same parser.
	if got := ParseText("K=\"x\" # c\n", DialectDotenv); got["K"] != "x" {
		t.Fatalf("ParseText dotenv: %v", got)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "a.env")
	if err := os.WriteFile(p, []byte("K='y' # c\nB=${K}z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ParseFileDialect(p, DialectDotenv)
	if err != nil || got["K"] != "y" || got["B"] != "yz" {
		t.Fatalf("ParseFileDialect dotenv: %v %v", got, err)
	}
	// Binary and undecodable files are skipped with a problem (python-dotenv would abort the import).
	if _, err := ParseBytes([]byte("K=1\x00\n"), DialectDotenv); err == nil {
		t.Fatal("NUL must be a content error")
	}
	if _, err := ParseBytes([]byte("K=\xff\n"), DialectDotenv); err == nil {
		t.Fatal("invalid UTF-8 must be a content error")
	}
}
