// Parity: docs/architecture/CORE_V2_DESIGN.md:297-306 (section 5.5: pairwise first, then seeded random sampling, exact shard partition, stratified subset) | enabling WP09, owns no contract IDs
package gen

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"sort"
	"sync"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// emptyRow is a row with every dimension unassigned.
func emptyRow() Row {
	var r Row
	for i := range r {
		r[i] = -1
	}
	return r
}

// rowKey packs a complete row into a mixed-radix number (distinct rows have
// distinct keys).
func rowKey(r Row) uint64 {
	var k uint64
	for d := 0; d < numDims; d++ {
		k = k*uint64(len(Space[d].Values)) + uint64(r[d])
	}
	return k
}

// completeBudget bounds the backtracking of complete (search nodes per call).
const completeBudget = 2000

// hasSupport is the forward check of complete: every unassigned dimension of r
// still has at least one value that keeps the partial row valid. Constraints
// over three or more dimensions are only evaluated once every dimension they
// name is assigned, so without this check a choice can dead-end much later.
func hasSupport(r *Row) bool {
	for e := 0; e < numDims; e++ {
		if r[e] >= 0 {
			continue
		}
		ok := false
		for v := range Space[e].Values {
			r[e] = v
			if dimOK(r, e) {
				ok = true
				break
			}
		}
		r[e] = -1
		if !ok {
			return false
		}
	}
	return true
}

// complete fills every unassigned dimension of r with values that keep the
// row valid; see completeN.
func complete(r Row, rng *rand.Rand, score func(Row, int, int) int) (Row, bool) {
	// most rows complete greedily (a handful of cheap backtracks); only a dead end
	// pays for the forward-checking search
	if full, ok := search(r, rng, score, 16, false); ok {
		return full, true
	}
	return search(r, rng, score, completeBudget, true)
}

// completeN is a randomized depth-first search with forward checking. The
// dimensions are visited in a random order and, per dimension, the values in a
// random order; with score set the best-scoring value is tried first (ties keep
// the random order). It backtracks at most budget times, so it is a pure
// function of the rng state; ok=false after the budget is spent means "not
// found", and for small budgets on a row with few valid completions it can be
// a false negative.
func completeN(r Row, rng *rand.Rand, score func(Row, int, int) int, budget int) (Row, bool) {
	return search(r, rng, score, budget, true)
}

// search is the depth-first search behind complete and completeN; forward turns
// the forward check on.
func search(r Row, rng *rand.Rand, score func(Row, int, int) int, budget int, forward bool) (Row, bool) {
	if !partialOK(&r) || (forward && !hasSupport(&r)) {
		return r, false
	}
	order := rng.Perm(numDims)
	var rec func(i int) bool
	rec = func(i int) bool {
		for i < numDims && r[order[i]] >= 0 {
			i++
		}
		if i == numDims {
			return Valid(r)
		}
		d := order[i]
		vals := rng.Perm(len(Space[d].Values))
		type cand struct{ v, sc int }
		var cs []cand
		for _, v := range vals {
			r[d] = v
			if !dimOK(&r, d) {
				continue
			}
			sc := 0
			if score != nil {
				sc = score(r, d, v)
			}
			cs = append(cs, cand{v, sc})
		}
		if score != nil {
			sort.SliceStable(cs, func(a, b int) bool { return cs[a].sc > cs[b].sc })
		}
		for _, c := range cs {
			if budget--; budget < 0 {
				break
			}
			r[d] = c.v
			if (!forward || hasSupport(&r)) && rec(i+1) {
				return true
			}
		}
		r[d] = -1
		return false
	}
	if !rec(0) {
		return r, false
	}
	return r, true
}

// ---- pairwise ----

type pairIndex struct {
	off   [numDims][numDims]int
	total int
}

func newPairIndex() *pairIndex {
	p := &pairIndex{}
	for i := 0; i < numDims; i++ {
		for j := i + 1; j < numDims; j++ {
			p.off[i][j] = p.total
			p.total += len(Space[i].Values) * len(Space[j].Values)
		}
	}
	return p
}

func (p *pairIndex) at(i, a, j, b int) int { return p.off[i][j] + a*len(Space[j].Values) + b }

var pairCache = struct {
	sync.Mutex
	m map[int64][]Row
}{m: map[int64][]Row{}}

// PairwiseRows returns a covering array: every feasible pair of values of two
// dimensions appears in at least one valid row. It is a pure function of seed
// (and memoised per process).
func PairwiseRows(seed int64) []Row {
	pairCache.Lock()
	defer pairCache.Unlock()
	if rows, ok := pairCache.m[seed]; ok {
		return append([]Row(nil), rows...)
	}
	rows := pairwiseRows(seed)
	pairCache.m[seed] = rows
	return append([]Row(nil), rows...)
}

func pairwiseRows(seed int64) []Row {
	rng := rand.New(rand.NewSource(seed*7919 + 1))
	pi := newPairIndex()
	covered := make([]bool, pi.total)
	infeasible := make([]bool, pi.total)
	// feasibility: a pair is feasible when some valid row contains it
	for i := 0; i < numDims; i++ {
		for j := i + 1; j < numDims; j++ {
			for a := range Space[i].Values {
				for b := range Space[j].Values {
					r := emptyRow()
					r[i], r[j] = a, b
					ok := partialOK(&r)
					if ok {
						ok = false
						for try := 0; try < 6 && !ok; try++ {
							_, ok = complete(r, rng, nil)
						}
					}
					infeasible[pi.at(i, a, j, b)] = !ok
				}
			}
		}
	}
	mark := func(r Row) int {
		n := 0
		for i := 0; i < numDims; i++ {
			for j := i + 1; j < numDims; j++ {
				k := pi.at(i, r[i], j, r[j])
				if !covered[k] {
					covered[k] = true
					n++
				}
			}
		}
		return n
	}
	gain := func(r Row, d, v int) int {
		g := 0
		for o := 0; o < numDims; o++ {
			if o == d || r[o] < 0 {
				continue
			}
			i, a, j, b := d, v, o, r[o]
			if o < d {
				i, a, j, b = o, r[o], d, v
			}
			if !covered[pi.at(i, a, j, b)] && !infeasible[pi.at(i, a, j, b)] {
				g++
			}
		}
		return g
	}
	var rows []Row
	for {
		// first uncovered feasible pair in a fixed scan order
		found := false
		var fi, fa, fj, fb int
	scan:
		for i := 0; i < numDims; i++ {
			for j := i + 1; j < numDims; j++ {
				for a := range Space[i].Values {
					for b := range Space[j].Values {
						k := pi.at(i, a, j, b)
						if !covered[k] && !infeasible[k] {
							fi, fa, fj, fb, found = i, a, j, b, true
							break scan
						}
					}
				}
			}
		}
		if !found {
			return rows
		}
		var best Row
		bestGain := -1
		for try := 0; try < 8; try++ {
			r := emptyRow()
			r[fi], r[fj] = fa, fb
			full, ok := complete(r, rng, gain)
			if !ok {
				continue
			}
			g := 0
			for i := 0; i < numDims; i++ {
				for j := i + 1; j < numDims; j++ {
					if !covered[pi.at(i, full[i], j, full[j])] {
						g++
					}
				}
			}
			if g > bestGain {
				best, bestGain = full, g
			}
		}
		if bestGain < 0 {
			// no greedy completion worked: rare pairs have few valid completions, so fall back to plain random ones
			r := emptyRow()
			r[fi], r[fj] = fa, fb
			for try := 0; try < 20 && bestGain < 0; try++ {
				if full, ok := complete(r, rng, nil); ok {
					best, bestGain = full, 0
				}
			}
		}
		if bestGain < 0 {
			// the pair passed the feasibility probe but cannot be completed now: retire it
			infeasible[pi.at(fi, fa, fj, fb)] = true
			continue
		}
		mark(best)
		rows = append(rows, best)
	}
}

// Rows returns the first n distinct valid rows of the sequence "pairwise rows,
// then seeded random rows". Fewer rows come back only when the valid space is
// exhausted.
func Rows(seed int64, n int) []Row {
	out := make([]Row, 0, n)
	seen := make(map[uint64]struct{}, n)
	add := func(r Row) bool {
		k := rowKey(r)
		if _, dup := seen[k]; dup {
			return false
		}
		seen[k] = struct{}{}
		out = append(out, r)
		return len(out) >= n
	}
	if n <= 0 {
		return out
	}
	for _, r := range PairwiseRows(seed) {
		if add(r) {
			return out
		}
	}
	rng := rand.New(rand.NewSource(seed*104729 + 3))
	budget := 200*n + 100000
	for ; budget > 0; budget-- {
		r, ok := complete(emptyRow(), rng, nil)
		if ok && add(r) {
			break
		}
	}
	return out
}

// Sequence builds the scenarios of Rows(seed, n).
func Sequence(seed int64, n int) []*scenario.Scenario {
	rows := Rows(seed, n)
	out := make([]*scenario.Scenario, len(rows))
	for i, r := range rows {
		out[i] = Build(r)
	}
	return out
}

// ShardOf assigns a scenario id to one of n shards (0-based) by its hash, so a
// scenario lands in the same shard on every run and every machine.
func ShardOf(id string, n int) int {
	if n <= 1 {
		return 0
	}
	h := sha256.Sum256([]byte(id))
	return int(binary.BigEndian.Uint64(h[:8]) % uint64(n))
}

// InShard reports whether id belongs to shard i of n (i is 1-based, "i/n").
func InShard(id string, i, n int) bool { return ShardOf(id, n) == i-1 }

// ParseShard parses "i/n" (1 <= i <= n).
func ParseShard(s string) (i, n int, err error) {
	if s == "" {
		return 1, 1, nil
	}
	if _, err = fmt.Sscanf(s, "%d/%d", &i, &n); err != nil || n < 1 || i < 1 || i > n {
		return 0, 0, fmt.Errorf("shard %q must be i/n with 1 <= i <= n", s)
	}
	return i, n, nil
}

// WriteJSONL writes the scenarios of shard i/n of Sequence(seed, n) as JSONL
// and returns how many lines it wrote.
func WriteJSONL(w io.Writer, seed int64, total, shardI, shardN int) (int, error) {
	bw := bufio.NewWriterSize(w, 1<<20)
	count := 0
	for _, r := range Rows(seed, total) {
		s := Build(r)
		if !InShard(s.ID, shardI, shardN) {
			continue
		}
		line, err := scenario.MarshalLine(s)
		if err != nil {
			return count, err
		}
		bw.Write(line)
		bw.WriteByte('\n')
		count++
	}
	return count, bw.Flush()
}

// ---- stratified subset ----

// Stratified is the result of StratifiedRows.
type Stratified struct {
	Scenarios []*scenario.Scenario
	// Counts is the number of selected scenarios per contract id.
	Counts map[string]int
	// Unreachable lists ids that could not reach the quota.
	Unreachable []string
}

// StratifiedSubset selects scenarios so that every contract id of the feature
// table is exercised by at least perID of them. It scans the first pool rows of
// the sequence greedily, then generates targeted rows for ids still below the
// quota. Contracts already covered by preset (hand-written scenario files that
// are always included) count toward the quota.
func StratifiedSubset(seed int64, perID, pool int, preset []*scenario.Scenario) *Stratified {
	counts := map[string]int{}
	for _, s := range preset {
		for _, id := range s.Contracts {
			counts[id]++
		}
		for _, id := range s.Touched {
			counts[id]++
		}
	}
	universe := Universe()
	inUniverse := map[string]bool{}
	for _, id := range universe {
		inUniverse[id] = true
	}
	out := &Stratified{Counts: counts}
	seen := map[uint64]struct{}{}
	take := func(r Row) {
		k := rowKey(r)
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		s := Build(r)
		out.Scenarios = append(out.Scenarios, s)
		for _, id := range s.Touched {
			counts[id]++
		}
	}
	for _, r := range Rows(seed, pool) {
		gain := 0
		for _, id := range ContractsFor(r) {
			if counts[id] < perID {
				gain++
			}
		}
		if gain > 0 {
			take(r)
		}
	}
	rng := rand.New(rand.NewSource(seed*15485863 + 5))
	for _, id := range universe {
		if counts[id] >= perID {
			continue
		}
		ws := witnessesOf(id)
		for attempts := 0; counts[id] < perID && attempts < 400*perID && len(ws) > 0; attempts++ {
			w := ws[attempts%len(ws)]
			r := emptyRow()
			r[w.dim] = w.value
			if w.provider != "" {
				r[dProvider] = ValueIndex(dProvider, w.provider)
			}
			if !partialOK(&r) {
				continue
			}
			full, ok := complete(r, rng, nil)
			if !ok {
				continue
			}
			has := false
			for _, c := range ContractsFor(full) {
				if c == id {
					has = true
				}
			}
			if has {
				take(full)
			}
		}
		if counts[id] < perID {
			out.Unreachable = append(out.Unreachable, id)
		}
	}
	sort.Strings(out.Unreachable)
	return out
}
