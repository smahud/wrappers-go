// Parity: docs/architecture/CORE_V2_DESIGN.md:283-295 (sections 5.3-5.4), 541-543 (results.json) | enabling WP09, owns no contract IDs
package runner

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/diff"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// Factory creates a Target (one per worker, so workers never share processes).
type Factory func() (Target, error)

// Options configures Run and Record.
type Options struct {
	Ref, Cand Factory
	Scenarios []*scenario.Scenario
	Allowed   *diff.AllowList
	// Workers runs that many scenarios concurrently, each worker with its own
	// targets (default 1).
	Workers  int
	Progress io.Writer
}

// Judge compares two observations of sc and renders the verdict.
func Judge(sc *scenario.Scenario, ref, cand *diff.Observation, al *diff.AllowList) diff.ScenarioResult {
	res := diff.ScenarioResult{ID: sc.ID, Contracts: sc.Contracts, Touched: sc.Touched, Verdict: diff.Pass}
	all := diff.Compare(sc, ref, cand)
	// O2 on the candidate alone: a native stream equals the bytes the mock sent
	// (the reference side is only a golden; the mock bytes are the truth).
	if v := diff.NativeBytesViolation(sc, cand); v != nil {
		all = append(all, v.ToDiff())
	}
	res.Diffs, res.Allowed = al.Split(sc, all)
	if len(res.Diffs) > 0 {
		res.Verdict = diff.Fail
	}
	return res
}

// JudgeFunc observes sc on both targets and judges it (an observation error is
// an ERROR verdict, never a pass).
func judgeOn(ref, cand Target, sc *scenario.Scenario, al *diff.AllowList) diff.ScenarioResult {
	start := time.Now()
	a, err := ref.Observe(sc)
	if err != nil {
		return diff.ScenarioResult{ID: sc.ID, Contracts: sc.Contracts, Touched: sc.Touched, Verdict: diff.Error, Error: "reference: " + err.Error(), Millis: time.Since(start).Milliseconds()}
	}
	b, err := cand.Observe(sc)
	if err != nil {
		return diff.ScenarioResult{ID: sc.ID, Contracts: sc.Contracts, Touched: sc.Touched, Verdict: diff.Error, Error: "candidate: " + err.Error(), Millis: time.Since(start).Milliseconds()}
	}
	r := Judge(sc, a, b, al)
	r.Millis = time.Since(start).Milliseconds()
	return r
}

// LogLeakReporter is implemented by targets that scan their service logs.
type LogLeakReporter interface {
	// LogLeaks lists fake credentials found in a service log outside any scenario
	// observation (the log tail of a shared process, read when it stopped).
	LogLeaks() []string
}

// LogLeaksID is the id of the result that reports log leaks no scenario carries.
const LogLeaksID = "run/log-leaks"

// logLeakResult turns leftover log findings of the candidate into a FAIL
// result (invariant O2: no fake key in any log line); nil when there are none.
func logLeakResult(leaks []string) *diff.ScenarioResult {
	if len(leaks) == 0 {
		return nil
	}
	r := &diff.ScenarioResult{ID: LogLeaksID, Verdict: diff.Fail, Error: strings.Join(leaks, "; ")}
	for _, l := range leaks {
		r.Diffs = append(r.Diffs, diff.Diff{Level: "O2", Where: "candidate", Field: "secret-leak", B: l})
	}
	return r
}

// Run judges every scenario and returns the results in input order plus the
// labels of both sides.
func Run(o Options) ([]diff.ScenarioResult, diff.TargetInfo, diff.TargetInfo, error) {
	workers := o.Workers
	if workers < 1 {
		workers = 1
	}
	if workers > len(o.Scenarios) {
		workers = len(o.Scenarios)
	}
	if workers == 0 {
		workers = 1
	}
	order := orderForReuse(o.Scenarios)
	results := make([]diff.ScenarioResult, len(o.Scenarios))
	var refInfo, candInfo diff.TargetInfo
	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error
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
			ref, err := o.Ref()
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("reference target: %v", err)
				}
				mu.Unlock()
				return
			}
			defer ref.Close()
			cand, err := o.Cand()
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("candidate target: %v", err)
				}
				mu.Unlock()
				return
			}
			defer func() {
				cand.Close()
				if lr, ok := cand.(LogLeakReporter); ok {
					mu.Lock()
					tailLeaks = append(tailLeaks, lr.LogLeaks()...)
					mu.Unlock()
				}
			}()
			mu.Lock()
			refInfo, candInfo = ref.Info(), cand.Info()
			mu.Unlock()
			for _, i := range idxs {
				r := judgeOn(ref, cand, o.Scenarios[i], o.Allowed)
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
	if firstErr != nil {
		return nil, refInfo, candInfo, firstErr
	}
	if lr := logLeakResult(tailLeaks); lr != nil {
		results = append(results, *lr)
	}
	return results, refInfo, candInfo, nil
}

// orderForReuse sorts scenario indices so scenarios that can share a process
// are adjacent.
func orderForReuse(ss []*scenario.Scenario) []int {
	idx := make([]int, len(ss))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		x, y := ss[idx[a]], ss[idx[b]]
		fx, fy := needsFreshProcess(x), needsFreshProcess(y)
		if fx != fy {
			return !fx
		}
		kx, ky := x.Service+"/"+groupKey(x), y.Service+"/"+groupKey(y)
		return kx < ky
	})
	return idx
}

// Record observes every scenario on the target and stores the observations as
// goldens; it returns the number recorded.
func Record(mk Factory, ss []*scenario.Scenario, store GoldenStore, prov GoldenProvenance, workers int, progress io.Writer) (int, error) {
	if workers < 1 {
		workers = 1
	}
	if workers > len(ss) {
		workers = len(ss)
	}
	if workers == 0 {
		return 0, nil
	}
	order := orderForReuse(ss)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error
	n := 0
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
			t, err := mk()
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			defer t.Close()
			for _, i := range idxs {
				obs, err := t.Observe(ss[i])
				if err == nil {
					err = store.Save(ss[i], prov, obs)
				}
				mu.Lock()
				if err != nil && firstErr == nil {
					firstErr = fmt.Errorf("%s: %v", ss[i].ID, err)
				} else if err == nil {
					n++
					if progress != nil {
						fmt.Fprintf(progress, "recorded %s\n", ss[i].ID)
					}
				}
				mu.Unlock()
			}
		}(order[lo:hi])
	}
	wg.Wait()
	return n, firstErr
}
