// Parity: n/a (keeps the hand-written WP15 scenario files loadable and valid for the differential runner)
package mgmt

import (
	"path/filepath"
	"testing"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

func TestScenarioFilesAreValid(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "..", "tests", "scenarios", "WP15", "*.scn.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no WP15 scenario files found: %v", err)
	}
	for _, f := range files {
		ss, err := scenario.LoadFile(f)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if len(ss) == 0 {
			t.Fatalf("%s holds no scenario", f)
		}
		for _, s := range ss {
			if s.Service != "openrouter" {
				t.Fatalf("%s: service %q", s.ID, s.Service)
			}
		}
	}
}
