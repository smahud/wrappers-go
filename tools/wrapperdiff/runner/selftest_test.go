// Parity: docs/architecture/CORE_V2_DESIGN.md:491 (section 6.6 WP09 required tests) | enabling WP09, owns no contract IDs
package runner

import (
	"os"
	"testing"

	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/diff"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

const selftestDir = "../../../tests/scenarios/_shared/selftest"

func needReference(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("boots Python services; skipped with -short")
	}
	if _, err := os.Stat(refcopy.Reference + "/common"); err != nil {
		t.Skip("reference tree not present on this machine")
	}
	if _, err := pythonExe(); err != nil {
		t.Skip("python3 not available")
	}
}

// TestSelfTest runs the whole harness self-test against the real reference
// (design 5.3 rule 4): isolated copies, Python-vs-Python zero diffs, golden
// round trip, mutated copy detected, failing scenario shrunk.
func TestSelfTest(t *testing.T) {
	needReference(t)
	ss, err := scenario.LoadPaths(selftestDir)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := SelfTest(SelfTestOptions{Scenarios: ss, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + rep.String())
	for _, c := range rep.Checks {
		if !c.OK {
			t.Errorf("selftest check failed: %s: %s", c.Name, c.Detail)
		}
	}
	if rep.Shrunk != nil {
		b, _ := scenario.MarshalLine(rep.Shrunk)
		t.Logf("shrunk scenario: %s", b)
	}
}

const selftestGoldenDir = "../../../tests/golden/selftest"

// TestCommittedSelftestGoldensAreFresh needs no Python: every self-test
// scenario has a committed golden recorded from the isolated Python copy, the
// golden is not stale (its scenario hash matches), and replaying it against
// itself yields no diff. A scenario edited without `make diff-record` fails here.
func TestCommittedSelftestGoldensAreFresh(t *testing.T) {
	ss, err := scenario.LoadPaths(selftestDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) == 0 {
		t.Fatal("no self-test scenarios")
	}
	store := GoldenStore{Dir: selftestGoldenDir}
	gt := &GoldenTarget{Store: store}
	for _, s := range ss {
		f, err := store.Load(s)
		if err != nil {
			t.Errorf("%s: %v", s.ID, err)
			continue
		}
		if f.Recorded.Kind != KindPyRef {
			t.Errorf("%s: golden kind %q, want %s", s.ID, f.Recorded.Kind, KindPyRef)
		}
		a, err := gt.Observe(s)
		if err != nil {
			t.Errorf("%s: %v", s.ID, err)
			continue
		}
		if r := Judge(s, a, a, &diff.AllowList{}); r.Verdict != diff.Pass {
			t.Errorf("%s: a golden compared with itself must pass: %v", s.ID, r.Diffs)
		}
	}
}
