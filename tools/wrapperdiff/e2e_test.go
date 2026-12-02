// Parity: docs/architecture/CORE_V2_DESIGN.md:283-295, 491 (section 5.3 golden replay, 5.4 comparison, 6.6 WP09: make diff-go writes results.json mapping contract IDs to PASS/FAIL) | enabling WP09, owns no contract IDs
package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

const (
	selftestScenarios = "../../tests/scenarios/_shared/selftest"
	selftestGoldens   = "../../tests/golden/selftest"
)

// buildStandin compiles the stand-in service twice (faithful and mutated) into
// a bin directory named the way `wrapperdiff -bin-dir` expects (file "nous").
func buildStandin(t *testing.T, mode string) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not on PATH")
	}
	dir := t.TempDir()
	cmd := exec.Command(goBin, "build", "-ldflags", "-X main.mode="+mode, "-o", filepath.Join(dir, "nous"), "./testdata/standin")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the stand-in: %v\n%s", err, out)
	}
	return dir
}

// pickScenarios writes the two stand-in scenarios (identical to the self-test
// ones, so the committed goldens apply) into a directory of their own.
func pickScenarios(t *testing.T) string {
	t.Helper()
	all, err := scenario.LoadPaths(selftestScenarios)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var lines []string
	for _, s := range all {
		if s.ID == "selftest-nous-auth-401" || s.ID == "selftest-nous-native-sse" {
			b, err := scenario.MarshalLine(s)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(b))
		}
	}
	if len(lines) != 2 {
		t.Fatalf("expected two stand-in scenarios, found %d", len(lines))
	}
	if err := os.WriteFile(filepath.Join(dir, "picked"+scenario.ScenarioExt+"l"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

type resultsFile struct {
	Kind    string                          `json:"kind"`
	Totals  struct{ Pass, Fail, Error int } `json:"totals"`
	Results map[string]string               `json:"results"`
}

func readResults(t *testing.T, path string) resultsFile {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r resultsFile
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// TestDiffGoAgainstGoldensWritesResults runs `wrapperdiff run` (the make
// diff-go path) with a Go-built service as the candidate and the committed
// goldens, recorded from the isolated Python copy, as the reference: the
// faithful stand-in passes and results.json maps its contract IDs to PASS; the
// mutated one fails, exits 1 and maps them to FAIL.
func TestDiffGoAgainstGoldensWritesResults(t *testing.T) {
	scen := pickScenarios(t)
	for _, tc := range []struct {
		mode     string
		wantExit int
		want     string
	}{{"ok", 0, "PASS"}, {"mutated", 1, "FAIL"}} {
		t.Run(tc.mode, func(t *testing.T) {
			bins := buildStandin(t, tc.mode)
			out := t.TempDir()
			var stdout, stderr bytes.Buffer
			code := run([]string{"run", "-scenarios", scen, "-bin-dir", bins, "-ref", "golden", "-golden", selftestGoldens,
				"-out", out, "-run", "t", "-allowed", "../../tests/diff/allowed_diffs.yaml"}, &stdout, &stderr)
			if code != tc.wantExit {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, tc.wantExit, stdout.String(), stderr.String())
			}
			res := readResults(t, filepath.Join(out, "t", "results.json"))
			if res.Kind != "differential" || res.Totals.Error != 0 {
				t.Fatalf("results %+v", res)
			}
			for _, id := range []string{"AUTH-006", "STREAMING-014"} {
				if res.Results[id] != tc.want {
					t.Errorf("%s = %q, want %s (stdout:\n%s)", id, res.Results[id], tc.want, stdout.String())
				}
			}
			if tc.mode == "mutated" && !strings.Contains(stdout.String(), "Not authorized") && !strings.Contains(stdout.String(), "tags") {
				t.Errorf("the report must show what differs:\n%s", stdout.String())
			}
		})
	}
}

// TestOracleRunOnGoStandin judges the same service by the Go-only invariant
// oracles; the verdict file is oracle.json, never results.json.
func TestOracleRunOnGoStandin(t *testing.T) {
	scen := pickScenarios(t)
	bins := buildStandin(t, "ok")
	out := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"oracle", "-scenarios", scen, "-bin-dir", bins, "-out", out, "-run", "o"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(out, "o", "results.json")); err == nil {
		t.Fatal("an oracle run must not write results.json (it is not parity evidence)")
	}
	if res := readResults(t, filepath.Join(out, "o", "oracle.json")); res.Kind != "oracle" || res.Totals.Pass != 2 {
		t.Fatalf("%+v", res)
	}
}

func TestRunWithoutBinariesIsAnError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"run", "-scenarios", pickScenarios(t), "-bin-dir", t.TempDir(), "-golden", selftestGoldens, "-out", t.TempDir()}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "no Go binaries") {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
}
