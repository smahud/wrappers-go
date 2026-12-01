// Parity: docs/architecture/CORE_V2_DESIGN.md:309-324, /root/wrapper/WRAPPER_CONTRACT.md:258-269, conftest.py:1-125 | CONTRACT-051, DEPLOY-007
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/ioutil"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var wantRE = regexp.MustCompile(`// want (R\d+)`)

type key struct {
	file string
	line int
	rule string
}

func wantsOf(t *testing.T, root string) map[key]bool {
	t.Helper()
	out := map[key]bool{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		b, _ := ioutil.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		for i, line := range strings.Split(string(b), "\n") {
			for _, m := range wantRE.FindAllStringSubmatch(line, -1) {
				out[key{filepath.ToSlash(rel), i + 1, m[1]}] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func lintDir(t *testing.T, dir string) []Finding {
	t.Helper()
	abs, _ := filepath.Abs(dir)
	fs, err := lint(abs, nil, nil, mustSelect(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func mustSelect(t *testing.T, arg string) map[string]bool {
	t.Helper()
	s, err := selectRules(arg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// One failing fixture per rule (and one passing fixture per rule): the
// findings must be exactly the "// want Rn" markers of the bad fixture.
func TestEveryRuleHasAFailingAndAPassingFixture(t *testing.T) {
	for _, r := range allRules {
		r := r
		t.Run(r.ID, func(t *testing.T) {
			bad := filepath.Join("testdata", r.ID, "bad")
			good := filepath.Join("testdata", r.ID, "good")
			if _, err := os.Stat(bad); err != nil {
				t.Fatalf("rule %s has no failing fixture", r.ID)
			}
			got := map[key]bool{}
			for _, f := range lintDir(t, bad) {
				if f.Rule != r.ID {
					t.Errorf("fixture of %s also triggered %s: %s:%d %s", r.ID, f.Rule, f.File, f.Line, f.Msg)
				}
				got[key{f.File, f.Line, f.Rule}] = true
			}
			want := wantsOf(t, bad)
			if len(want) == 0 {
				t.Fatalf("fixture of %s carries no want markers", r.ID)
			}
			for k := range want {
				if !got[k] {
					t.Errorf("missing finding %v", k)
				}
			}
			for k := range got {
				if !want[k] {
					t.Errorf("unexpected finding %v", k)
				}
			}
			if _, err := os.Stat(good); err == nil {
				for _, f := range lintDir(t, good) {
					t.Errorf("good fixture flagged: %s:%d %s: %s", f.File, f.Line, f.Rule, f.Msg)
				}
			} else {
				t.Errorf("rule %s has no passing fixture", r.ID)
			}
		})
	}
	if len(allRules) != 17 {
		t.Errorf("R1-R12 plus R13-R17 expected, have %d rules", len(allRules))
	}
}

// CONTRACT-051: the cross-wrapper parity guards exist as static rules.
func TestC_CONTRACT_051_parity_guards_are_lint_rules(t *testing.T) {
	for rule, what := range map[string]string{
		"R13": "no loop variable shadows a function parameter",
		"R14": "no unguarded choices[0] indexing",
		"R15": "heartbeat/idle handling never cancels a pending read (sentinel pattern, not wait_for)",
		"R16": "no local shadowing of a shared helper such as should_cooldown_key",
		"R17": "the unused reference base wrapper is not revived (AUTH-043)",
	} {
		t.Run(rule, func(t *testing.T) {
			bad := lintDir(t, filepath.Join("testdata", rule, "bad"))
			if len(bad) == 0 {
				t.Fatalf("%s: %s is not enforced", rule, what)
			}
			if good := lintDir(t, filepath.Join("testdata", rule, "good")); len(good) != 0 {
				t.Fatalf("%s: compliant code flagged: %v", rule, good)
			}
		})
	}
}

// CONTRACT-051: single shared package, no per-wrapper fork (R16 on a realistic tree).
func TestC_CONTRACT_051_shared_cooldown_helper_cannot_be_forked(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := ioutil.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/errclass/cooldown.go", "// Parity: n/a (fixture)\npackage errclass\n\nfunc ShouldCooldownKey(status int) bool { return status == 429 }\n")
	for _, w := range []string{"nous", "openrouter"} {
		write("internal/svc/"+w+"/a.go", "// Parity: n/a (fixture)\npackage "+w+"\n\nfunc _shouldCooldownKey() {}\nfunc shouldCooldownKey(status int) bool { return false }\n")
	}
	write("internal/svc/nvidia/a.go", "// Parity: n/a (fixture)\npackage nvidia\n\nfunc cooldown(status int) bool { return status == 429 }\n")
	fs := lintDir(t, dir)
	var hit []string
	for _, f := range fs {
		if f.Rule == "R16" {
			hit = append(hit, f.File)
		}
	}
	sort.Strings(hit)
	// both the Go spelling and the reference's underscore-prefixed spelling are caught
	if strings.Join(hit, ",") != "internal/svc/nous/a.go,internal/svc/nous/a.go,internal/svc/openrouter/a.go,internal/svc/openrouter/a.go" {
		t.Errorf("R16 hits: %v (all findings %v)", hit, fs)
	}
}

// The owned trees obey the rules they enforce.
func TestOwnTreesAreLintClean(t *testing.T) {
	root, _ := filepath.Abs("../..")
	fs, err := lint(root, []string{filepath.Join(root, "internal/testkit"), filepath.Join(root, "tools/archlint"), filepath.Join(root, "tools/contractcov")}, nil, mustSelect(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		t.Errorf("%s:%d: %s: %s", f.File, f.Line, f.Rule, f.Msg)
	}
}

func TestAllowDirectives(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = ioutil.WriteFile(p, []byte(body), 0o644)
	}
	write("internal/foo/ok.go", "// Parity: n/a (fixture)\npackage foo\n\nfunc f() {\n\t// archlint:allow R7 owned by the supervisor design\n\t_ = make(chan int)\n}\n")
	write("internal/foo/noreason.go", "// Parity: n/a (fixture)\npackage foo\n\nfunc g() {\n\t_ = make(chan int) // archlint:allow R7\n}\n")
	write("internal/foo/file.go", "// Parity: n/a (fixture)\n// archlint:allow-file R7 whole file is a worker pool\npackage foo\n\nfunc h() { _ = make(chan int) }\n")
	write("internal/pump/hard.go", "// Parity: n/a (fixture)\npackage pump\n\nvar x = \"[DONE]\" // archlint:allow R5 trying to bypass\n")
	got := map[string]bool{}
	for _, f := range lintDir(t, dir) {
		got[fmt.Sprintf("%s:%s", f.File, f.Rule)] = true
	}
	want := map[string]bool{"internal/foo/noreason.go:R0": true, "internal/foo/noreason.go:R7": true, "internal/pump/hard.go:R5": true}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v want %v", got, want)
	}
}

func TestCLIExitCodesAndOutputs(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"-root", "testdata/R3/good"}, &out, &errb); code != 0 || out.Len() != 0 {
		t.Errorf("clean: %d %q %q", code, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"-root", "testdata/R3/bad"}, &out, &errb); code != 1 || !strings.Contains(out.String(), "internal/foo/a.go:7:5: R3:") || !strings.Contains(errb.String(), "1 finding") {
		t.Errorf("findings: %d %q %q", code, out.String(), errb.String())
	}
	out.Reset()
	if code := run([]string{"-root", "testdata/R3/bad", "-json"}, &out, &errb); code != 1 {
		t.Errorf("json: %d", code)
	}
	var fs []Finding
	if err := json.Unmarshal(out.Bytes(), &fs); err != nil || len(fs) != 1 || fs[0].Rule != "R3" || fs[0].Line != 7 {
		t.Errorf("json output: %v %s", err, out.String())
	}
	out.Reset()
	if code := run([]string{"-root", "testdata/R3/good", "-json"}, &out, &errb); code != 0 || strings.TrimSpace(out.String()) != "[]" {
		t.Errorf("empty json: %d %q", code, out.String())
	}
	if code := run([]string{"-root", "testdata/R3/bad", "-rules", "R4"}, &out, &errb); code != 0 {
		t.Errorf("rule filter: %d", code)
	}
	errb.Reset()
	if code := run([]string{"-rules", "R99"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "unknown rule") {
		t.Errorf("unknown rule: %d %q", code, errb.String())
	}
	if code := run([]string{"-bogus"}, &out, &errb); code != 2 {
		t.Errorf("bad flag: %d", code)
	}
	out.Reset()
	if code := run([]string{"-list"}, &out, &errb); code != 0 || strings.Count(out.String(), "\n") != 17 {
		t.Errorf("list: %d %q", code, out.String())
	}
	errb.Reset()
	if code := run([]string{"-root", "testdata/R1/bad", "-rules", "R1"}, &out, &errb); code != 1 {
		t.Errorf("R1 only: %d", code)
	}
}

const scopeJSON = `{"wrappers": {"nvidia-python": {"status": "production", "port": 9101}, "blackbox": {"status": "pending", "port": 9104}, "opencode": {"status": "pending", "port": 9105}, "model-registry": {"status": "production", "port": 9200}}}`

// DEPLOY-007: --wrapper naming a frozen provider exits 2 before anything is read,
// and a path argument inside a frozen provider directory is refused.
func TestC_DEPLOY_007_archlint_refuses_frozen_providers(t *testing.T) {
	repo := t.TempDir()
	_ = ioutil.WriteFile(filepath.Join(repo, "wrappers.json"), []byte(scopeJSON), 0o600)
	// a frozen directory containing an unparsable file: it must never be opened
	_ = os.MkdirAll(filepath.Join(repo, "blackbox"), 0o755)
	_ = ioutil.WriteFile(filepath.Join(repo, "blackbox", "x.go"), []byte("not go"), 0o600)
	for _, name := range []string{"blackbox", "opencode"} {
		var out, errb bytes.Buffer
		code := run([]string{"-root", repo, "-wrapper", name}, &out, &errb)
		if code != 2 || !strings.Contains(errb.String(), "pending wrapper is frozen") || out.Len() != 0 {
			t.Errorf("%s: exit %d stderr %q stdout %q", name, code, errb.String(), out.String())
		}
	}
	var out, errb bytes.Buffer
	if code := run([]string{"-root", repo, filepath.Join(repo, "blackbox")}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "blackbox: pending provider wrapper is frozen by wrappers.json; collection is excluded") {
		t.Errorf("path arg: %d %q", code, errb.String())
	}
	// a full-tree run ignores the frozen directory (its unparsable file is never read)
	out.Reset()
	errb.Reset()
	if code := run([]string{"-root", repo}, &out, &errb); code != 0 {
		t.Errorf("tree run: %d %q %q", code, out.String(), errb.String())
	}
	if code := run([]string{"-root", repo, "-wrapper", "nvidia"}, &out, &errb); code != 0 {
		t.Errorf("production wrapper refused: %d", code)
	}
	if code := run([]string{"-root", repo, "-wrapper", "unknown"}, &out, &errb); code != 2 {
		t.Errorf("unknown wrapper accepted: %d", code)
	}
}

// CONTRACT-051: R16 does not flag ordinary private names that merely coincide with a
// shared exported name, and R14 is flow-sensitive (the three reviewed bypasses).
func TestC_CONTRACT_051_r14_r16_precision(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := ioutil.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/keypool/a.go", "// Parity: n/a (fixture)\npackage keypool\n\nfunc Parse(s string) string { return s }\nfunc New() int { return 0 }\n")
	write("internal/svc/openrouter/a.go", "// Parity: n/a (fixture)\npackage openrouter\n\nfunc parse(s string) string { return s }\nfunc new2() int { return 0 }\nfunc _parse(s string) string { return s }\n")
	write("internal/foo/c.go", "// Parity: n/a (fixture)\npackage foo\n\ntype resp struct{ Choices []int }\n\n"+
		"func a(choices []int) int { x := choices[0]; _ = len(choices); return x }\n"+
		"func b(r resp) int { ch := r.Choices; return ch[0] }\n"+
		"func c(choices []int) int {\n\tif len(choices) > 0 {\n\t\treturn 0\n\t}\n\treturn choices[0]\n}\n")
	var r14 int
	for _, f := range lintDir(t, dir) {
		switch f.Rule {
		case "R16":
			t.Errorf("R16 false positive: %s:%d %s", f.File, f.Line, f.Msg)
		case "R14":
			r14++
		}
	}
	if r14 != 3 {
		t.Errorf("R14 findings = %d, want 3", r14)
	}
}
