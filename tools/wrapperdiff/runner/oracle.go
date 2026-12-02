// Parity: docs/architecture/CORE_V2_DESIGN.md:304-305 (section 5.5 oracles O2 invariants and O3 metamorphic) | enabling WP09, owns no contract IDs
package runner

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/diff"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// OracleOptions configures RunOracle.
type OracleOptions struct {
	Target    Factory
	Scenarios []*scenario.Scenario
	Allowed   *diff.AllowList
	Workers   int
	// Meta adds the metamorphic oracles O3: replay determinism and re-chunking
	// invariance (each variant runs on a fresh process, so it is slower).
	Meta     bool
	Progress io.Writer
}

// RunOracle judges scenarios on one target with no reference: the invariants of
// diff.CheckInvariants and, with Meta, the metamorphic relations.
func RunOracle(o OracleOptions) ([]diff.ScenarioResult, diff.TargetInfo, error) {
	workers := o.Workers
	if workers < 1 {
		workers = 1
	}
	if workers > len(o.Scenarios) {
		workers = len(o.Scenarios)
	}
	results := make([]diff.ScenarioResult, len(o.Scenarios))
	if workers == 0 {
		return results, diff.TargetInfo{}, nil
	}
	order := orderForReuse(o.Scenarios)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error
	var info diff.TargetInfo
	var tailLeaks []string
	chunk := (len(order) + workers - 1) / workers
	for w := 0; w < workers; w++ {
		lo, hi := w*chunk, (w+1)*chunk
		if lo >= len(order) {
			break
		}
		if hi > len(order) {
			hi = len(order)
		}
		wg.Add(1)
		go func(idxs []int) {
			defer wg.Done()
			t, err := o.Target()
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			defer func() {
				t.Close()
				if lr, ok := t.(LogLeakReporter); ok {
					mu.Lock()
					tailLeaks = append(tailLeaks, lr.LogLeaks()...)
					mu.Unlock()
				}
			}()
			mu.Lock()
			info = t.Info()
			mu.Unlock()
			for _, i := range idxs {
				r := oracleOne(t, o.Scenarios[i], o.Allowed, o.Meta)
				mu.Lock()
				results[i] = r
				if o.Progress != nil {
					fmt.Fprintf(o.Progress, "%s %s (%d ms)\n", r.Verdict, r.ID, r.Millis)
				}
				mu.Unlock()
			}
		}(order[lo:hi])
	}
	wg.Wait()
	if firstErr == nil {
		if lr := logLeakResult(tailLeaks); lr != nil {
			results = append(results, *lr)
		}
	}
	return results, info, firstErr
}

func oracleOne(t Target, sc *scenario.Scenario, al *diff.AllowList, meta bool) diff.ScenarioResult {
	start := time.Now()
	res := diff.ScenarioResult{ID: sc.ID, Contracts: sc.Contracts, Touched: sc.Touched, Verdict: diff.Pass}
	fin := func() diff.ScenarioResult { res.Millis = time.Since(start).Milliseconds(); return res }
	base, err := t.Observe(sc)
	if err != nil {
		res.Verdict, res.Error = diff.Error, err.Error()
		return fin()
	}
	var ds []diff.Diff
	for _, v := range diff.CheckInvariants(sc, base) {
		ds = append(ds, v.ToDiff())
	}
	if meta && !mutating(sc) {
		// replay determinism: the same scenario on a fresh process behaves the same
		again := sc.Clone()
		again.Isolate = true
		if second, err := t.Observe(again); err != nil {
			res.Verdict, res.Error = diff.Error, "replay: "+err.Error()
			return fin()
		} else {
			for _, d := range diff.Compare(sc, noProbes(base), noProbes(second)) {
				d.Level, d.Field = "O3", "replay-determinism:"+d.Field
				ds = append(ds, d)
			}
		}
		// re-chunking invariance: a different upstream write pattern gives the same outcome
		if sc.UpstreamPlan == "" && streamed(sc) {
			for _, plan := range []string{"whole", "bytes"} {
				v := sc.Clone()
				v.UpstreamPlan, v.Isolate = plan, true
				obs, err := t.Observe(v)
				if err != nil {
					res.Verdict, res.Error = diff.Error, "rechunk "+plan+": "+err.Error()
					return fin()
				}
				for _, d := range diff.Compare(sc, noProbes(base), noProbes(obs)) {
					d.Level, d.Field = "O3", "rechunk-"+plan+":"+d.Field
					ds = append(ds, d)
				}
			}
		}
	}
	res.Diffs, res.Allowed = al.Split(sc, ds)
	if len(res.Diffs) > 0 {
		res.Verdict = diff.Fail
	}
	return fin()
}

// mutating reports scenarios whose outcome depends on timing or on faults, for
// which re-running is not a meaningful metamorphic test.
func mutating(sc *scenario.Scenario) bool {
	if len(sc.Events) > 0 {
		return true
	}
	for _, r := range sc.Requests {
		if r.AbortAfter > 0 || r.SlowMs > 0 || r.RawB64 != "" {
			return true
		}
	}
	for _, st := range sc.Upstream {
		if st.Fault != "" || st.DelayMs > 0 {
			return true
		}
	}
	for _, t := range sc.Tags {
		if t == "slow" {
			return true
		}
	}
	return false
}

func streamed(sc *scenario.Scenario) bool {
	for _, t := range sc.Tags {
		if t == "stream" {
			return true
		}
	}
	return false
}

// noProbes drops the probe readings (pool counters legitimately differ between
// two processes) before observations are compared metamorphically.
func noProbes(o *diff.Observation) *diff.Observation {
	c := *o
	c.Probes = nil
	return &c
}
