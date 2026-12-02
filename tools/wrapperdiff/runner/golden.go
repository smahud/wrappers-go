// Parity: docs/architecture/CORE_V2_DESIGN.md:292 (section 5.3 rule 5: recorded goldens, make diff-record) | enabling WP09, owns no contract IDs
package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/diff"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// GoldenFile is the stored, normalised-at-compare-time observation of one
// scenario recorded from a reference run.
type GoldenFile struct {
	Scenario string `json:"scenario"`
	// Hash is scenario.Hash() at recording time: a changed scenario makes its golden stale.
	Hash        string            `json:"hash"`
	Recorded    GoldenProvenance  `json:"recorded"`
	Observation *diff.Observation `json:"observation"`
}

// GoldenProvenance says where a golden came from.
type GoldenProvenance struct {
	Kind   string `json:"kind"` // pyref, or "capture" for an owner-supplied capture in the same format
	Label  string `json:"label,omitempty"`
	Python string `json:"python,omitempty"`
	At     string `json:"at,omitempty"`
}

// GoldenStore is a directory of <scenario id>.json files.
type GoldenStore struct{ Dir string }

// Path of the golden of scenario id.
func (g GoldenStore) Path(id string) string { return filepath.Join(g.Dir, id+".json") }

// Save writes the golden atomically.
func (g GoldenStore) Save(sc *scenario.Scenario, prov GoldenProvenance, obs *diff.Observation) error {
	if prov.At == "" {
		prov.At = time.Now().UTC().Format(time.RFC3339)
	}
	f := GoldenFile{Scenario: sc.ID, Hash: sc.Hash(), Recorded: prov, Observation: obs}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(&f); err != nil {
		return err
	}
	if err := os.MkdirAll(g.Dir, 0o755); err != nil {
		return err
	}
	p := g.Path(sc.ID)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Load reads the golden of sc and rejects a stale one.
func (g GoldenStore) Load(sc *scenario.Scenario) (*GoldenFile, error) {
	b, err := os.ReadFile(g.Path(sc.ID))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("no golden recorded for scenario %s in %s (run make diff-record)", sc.ID, g.Dir)
		}
		return nil, err
	}
	var f GoldenFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("golden %s: %v", g.Path(sc.ID), err)
	}
	if f.Observation == nil {
		return nil, fmt.Errorf("golden %s has no observation", g.Path(sc.ID))
	}
	if f.Hash != sc.Hash() {
		return nil, fmt.Errorf("golden of %s is stale: the scenario changed after it was recorded (run make diff-record)", sc.ID)
	}
	return &f, nil
}

// GoldenTarget replays recorded observations; it can only be a reference side.
type GoldenTarget struct {
	Store GoldenStore
	Label string
}

// Info implements Target.
func (g *GoldenTarget) Info() diff.TargetInfo {
	l := g.Label
	if l == "" {
		l = g.Store.Dir
	}
	return diff.TargetInfo{Kind: "golden", Label: l}
}

// Observe implements Target.
func (g *GoldenTarget) Observe(sc *scenario.Scenario) (*diff.Observation, error) {
	f, err := g.Store.Load(sc)
	if err != nil {
		return nil, err
	}
	return f.Observation, nil
}

// Close implements Target.
func (g *GoldenTarget) Close() error { return nil }
