// Parity: docs/architecture/CORE_V2_DESIGN.md:297-306, 491 (section 5.5, 6.6 WP09 required tests: determinism, constraint filter, stratification, shard partition) | enabling WP09, owns no contract IDs
package gen

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

func jsonl(t *testing.T, seed int64, n, si, sn int) []byte {
	t.Helper()
	var b bytes.Buffer
	if _, err := WriteJSONL(&b, seed, n, si, sn); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDeterminismSameSeedSameBytes(t *testing.T) {
	a, b := jsonl(t, 42, 1500, 1, 1), jsonl(t, 42, 1500, 1, 1)
	if !bytes.Equal(a, b) {
		t.Fatal("the same seed must give byte-identical JSONL")
	}
	if bytes.Equal(a, jsonl(t, 43, 1500, 1, 1)) {
		t.Fatal("a different seed must give a different sequence")
	}
	// a prefix of a longer run is the shorter run (the sequence does not depend on N)
	long := jsonl(t, 42, 2500, 1, 1)
	if !bytes.HasPrefix(long, a) {
		t.Fatal("the first N scenarios of a longer run must equal the shorter run")
	}
	// the pairwise rows are a pure function of the seed
	r1, r2 := PairwiseRows(7), PairwiseRows(7)
	if len(r1) != len(r2) || len(r1) == 0 {
		t.Fatal("pairwise rows differ in length")
	}
	for i := range r1 {
		if r1[i] != r2[i] {
			t.Fatalf("pairwise row %d differs", i)
		}
	}
}

func TestEveryScenarioIsValidAndDistinct(t *testing.T) {
	rows := Rows(5, 3000)
	if len(rows) != 3000 {
		t.Fatalf("want 3000 rows, got %d", len(rows))
	}
	ids := map[string]bool{}
	for _, r := range rows {
		if !Valid(r) {
			t.Fatalf("invalid row emitted: %s", r)
		}
		s := Build(r)
		if err := s.Validate(); err != nil {
			t.Fatalf("%s: %v\n%s", s.ID, err, r)
		}
		if ids[s.ID] {
			t.Fatalf("duplicate scenario id %s", s.ID)
		}
		ids[s.ID] = true
		if s.Title != r.String() || len(s.Touched) == 0 {
			t.Fatalf("scenario lacks title or touched contracts: %+v", s)
		}
		if len(s.Contracts) != 0 {
			t.Fatalf("a generated scenario asserts nothing, it only touches ids: %+v", s)
		}
	}
}

func row(t *testing.T, kv ...string) Row {
	t.Helper()
	r := emptyRow()
	for i := 0; i < len(kv); i += 2 {
		d := DimIndex(kv[i])
		if d < 0 {
			t.Fatalf("dimension %s", kv[i])
		}
		v := ValueIndex(d, kv[i+1])
		if v < 0 {
			t.Fatalf("value %s in %s", kv[i+1], kv[i])
		}
		r[d] = v
	}
	return r
}

func TestConstraintFilterRejectsInvalidCombinations(t *testing.T) {
	invalid := [][]string{
		{"surface", "health", "stream", "yes"},
		{"surface", "models", "upstream", "mode:http500"},
		{"surface", "count_tokens", "stream", "yes"},
		{"stream", "no", "upstream", "mode:midstream_error"},
		{"stream", "no", "fault", "abort-mid"},
		{"stream", "no", "plan", "bytes"},
		{"surface", "health", "body", "malformed"},
		{"surface", "models", "fault", "slow-reader"},
		{"provider", "openrouter", "surface", "health", "flags", "layer3"},
		{"provider", "nous", "surface", "models", "flags", "layer2"},
		{"provider", "nvidia-python", "keys", "zero"},
		{"provider", "nvidia-python", "auth", "disabled"},
		{"provider", "nvidia-python", "auth", "token-unset"},
		{"surface", "chat", "flags", "responses-native"},
		{"provider", "nvidia-python", "surface", "messages", "flags", "messages-translate"},
		{"stream", "no", "flags", "heartbeat"},
		{"keys", "zero", "upstream", "prog:429-then-200"},
		{"keys", "one", "upstream", "prog:401-first"},
		{"keys", "cooled", "upstream", "mode:http429"},
		{"surface", "health", "keys", "cooled"},
		{"reload", "rotate", "keys", "ten"},
		{"reload", "rotate", "surface", "health"},
		{"reload", "corrupt", "upstream", "prog:cloudflare"},
		{"auth", "invalid", "upstream", "mode:http500"},
		{"auth", "missing", "fault", "abort-early"},
		{"body", "malformed", "upstream", "mode:tools"},
		{"body", "empty", "surface", "chat", "plan", "rune"},
		{"surface", "health", "upstream", "prog:noheaders"},
		{"upstream", "prog:noheaders", "fault", "abort-early"},
	}
	for _, kv := range invalid {
		r := row(t, kv...)
		if partialOK(&r) {
			// a partial row passes until every dimension of the rule is assigned; complete it deterministically
			if _, ok := complete(r, rand.New(rand.NewSource(1)), nil); ok {
				t.Errorf("%v must be invalid but a valid completion exists", kv)
			}
		}
	}
	valid := [][]string{
		{"provider", "nvidia-python", "surface", "chat", "stream", "yes", "flags", "layer3"},
		{"provider", "nous", "surface", "chat", "flags", "layer3"},
		{"provider", "openrouter", "surface", "chat", "flags", "layer3"},
		{"provider", "openrouter", "surface", "chat", "flags", "layer2"},
		{"provider", "openrouter", "surface", "responses", "flags", "layer2"},
		{"provider", "openrouter", "surface", "messages", "flags", "layer2"},
		{"provider", "nous", "surface", "responses", "flags", "layer3"},
		{"provider", "nous", "surface", "chat", "keys", "zero", "auth", "disabled"},
		{"provider", "openrouter", "surface", "chat", "keys", "zero", "auth", "token-unset"},
		{"provider", "nous", "surface", "messages", "flags", "messages-translate"},
		{"surface", "responses", "flags", "responses-chat", "stream", "yes", "upstream", "mode:nofinish"},
		{"keys", "cooled", "surface", "chat", "upstream", "mode:normal"},
		{"reload", "rotate", "keys", "three", "surface", "chat", "upstream", "mode:normal"},
		{"surface", "health", "auth", "missing"},
		{"surface", "chat", "stream", "yes", "fault", "abort-mid", "plan", "random"},
	}
	for _, kv := range valid {
		r := row(t, kv...)
		if !partialOK(&r) {
			t.Errorf("%v must be a valid partial row", kv)
		}
		if _, ok := complete(r, rand.New(rand.NewSource(1)), nil); !ok {
			t.Errorf("%v must have a valid completion", kv)
		}
	}
	// every provider has every surface the table lists
	for s, spec := range surfaceSpecs {
		for _, p := range Space[dProvider].Values {
			if spec.Path[p] == "" {
				t.Errorf("surface %s has no path for %s", s, p)
			}
		}
	}
}

// TestPairwiseCoversEveryFeasiblePair checks the covering array: every pair of
// values of two dimensions that appears in at least one valid row appears in the
// generated rows. Feasibility is probed with randomized completion.
func TestPairwiseCoversEveryFeasiblePair(t *testing.T) {
	rows := PairwiseRows(11)
	if len(rows) < 30 || len(rows) > 2000 {
		t.Fatalf("suspicious covering array size %d", len(rows))
	}
	type pair struct{ i, a, j, b int }
	covered := map[pair]bool{}
	for _, r := range rows {
		if !Valid(r) {
			t.Fatalf("invalid pairwise row %s", r)
		}
		for i := 0; i < numDims; i++ {
			for j := i + 1; j < numDims; j++ {
				covered[pair{i, r[i], j, r[j]}] = true
			}
		}
	}
	rng := rand.New(rand.NewSource(99))
	missing := 0
	for i := 0; i < numDims; i++ {
		for j := i + 1; j < numDims; j++ {
			for a := range Space[i].Values {
				for b := range Space[j].Values {
					if covered[pair{i, a, j, b}] {
						continue
					}
					r := emptyRow()
					r[i], r[j] = a, b
					if !partialOK(&r) {
						continue
					}
					if _, ok := completeN(r, rng, nil, 200000); ok {
						missing++
						t.Errorf("feasible pair not covered: %s=%s %s=%s", Space[i].Name, Space[i].Values[a], Space[j].Name, Space[j].Values[b])
					}
				}
			}
		}
	}
	if missing != 0 {
		t.Fatalf("%d feasible pairs are not covered", missing)
	}
}

func TestPairwiseRowsComeFirstInTheSequence(t *testing.T) {
	pw := PairwiseRows(3)
	rows := Rows(3, len(pw)+50)
	for i, r := range pw {
		if rows[i] != r {
			t.Fatalf("row %d of the sequence must be pairwise row %d", i, i)
		}
	}
	if len(Rows(3, 10)) != 10 {
		t.Fatal("a short sequence is a prefix of the pairwise rows")
	}
	if len(Rows(3, 0)) != 0 {
		t.Fatal("n=0")
	}
}

func TestShardsPartitionTheSequenceExactlyOnce(t *testing.T) {
	const n = 4000
	wholeBytes := jsonl(t, 9, n, 1, 1)
	whole := scenarioIDs(t, wholeBytes)
	if len(whole) != n {
		t.Fatalf("want %d scenarios, got %d", n, len(whole))
	}
	lines := strings.Split(strings.TrimSpace(string(wholeBytes)), "\n")
	for _, shards := range []int{2, 3, 8} {
		seen := map[string]int{}
		sizes := make([]int, shards)
		for i := 1; i <= shards; i++ {
			// the writer's shard output must be exactly the lines of the whole run that belong to the shard
			var want []string
			for k, id := range whole {
				if InShard(id, i, shards) {
					want = append(want, lines[k])
					seen[id]++
					sizes[i-1]++
				}
			}
			if i == 1 || shards == 3 {
				got := strings.TrimSpace(string(jsonl(t, 9, n, i, shards)))
				if got != strings.Join(want, "\n") {
					t.Fatalf("shard %d/%d written by the generator differs from the matching lines of the whole run", i, shards)
				}
			}
		}
		if len(seen) != n {
			t.Fatalf("%d shards cover %d of %d scenarios", shards, len(seen), n)
		}
		for id, c := range seen {
			if c != 1 {
				t.Fatalf("%s appears in %d shards", id, c)
			}
		}
		want := n / shards
		for _, sz := range sizes {
			if sz < want*7/10 || sz > want*13/10 {
				t.Fatalf("unbalanced shards %v (want about %d each)", sizes, want)
			}
		}
	}
	if i, n, err := ParseShard("3/8"); err != nil || i != 3 || n != 8 {
		t.Fatal(err)
	}
	for _, bad := range []string{"0/4", "5/4", "a/b", "1/0", "3"} {
		if _, _, err := ParseShard(bad); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
	if i, n, _ := ParseShard(""); i != 1 || n != 1 {
		t.Fatal("empty shard is 1/1")
	}
}

func scenarioIDs(t *testing.T, b []byte) []string {
	t.Helper()
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var head struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(line), &head); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, head.ID)
	}
	return ids
}

func TestStratifiedSubsetHasAtLeastNPerContractID(t *testing.T) {
	const quota = 3
	res := StratifiedSubset(1, quota, 20000, nil)
	if len(res.Unreachable) != 0 {
		t.Fatalf("unreachable ids: %v", res.Unreachable)
	}
	counts := map[string]int{}
	for _, s := range res.Scenarios {
		for _, id := range s.Touched {
			counts[id]++
		}
		if err := s.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	universe := Universe()
	if len(universe) < 150 {
		t.Fatalf("the feature table covers only %d contract ids", len(universe))
	}
	for _, id := range universe {
		if counts[id] < quota {
			t.Errorf("%s is exercised by %d scenarios, want >= %d", id, counts[id], quota)
		}
		if res.Counts[id] != counts[id] {
			t.Errorf("%s: reported count %d != actual %d", id, res.Counts[id], counts[id])
		}
	}
	// deterministic
	again := StratifiedSubset(1, quota, 20000, nil)
	if len(again.Scenarios) != len(res.Scenarios) {
		t.Fatal("stratified subset is not deterministic")
	}
	for i := range res.Scenarios {
		if res.Scenarios[i].ID != again.Scenarios[i].ID {
			t.Fatal("stratified subset order differs")
		}
	}
	// scenarios of a preset (the WP scenario files) count toward the quota: a
	// preset that already exercises every id of the table `quota` times leaves
	// nothing to generate, and a preset for one id raises its reported count
	preset := &scenario.Scenario{ID: "wp-pre-all", Service: "nous", Contracts: universe, Requests: []scenario.Request{{Path: "/x"}}}
	covered := StratifiedSubset(1, quota, 20000, []*scenario.Scenario{preset, preset, preset})
	if len(covered.Scenarios) != 0 || len(covered.Unreachable) != 0 {
		t.Fatalf("a preset that covers every id %d times must leave nothing to generate: %d scenarios, unreachable %v",
			quota, len(covered.Scenarios), covered.Unreachable)
	}
	one := &scenario.Scenario{ID: "wp-pre-one", Service: "nous", Contracts: []string{"AUTH-006"}, Requests: []scenario.Request{{Path: "/x"}}}
	withOne := StratifiedSubset(1, quota, 20000, []*scenario.Scenario{one, one, one})
	incidental := 0
	for _, s := range withOne.Scenarios {
		for _, id := range s.Touched {
			if id == "AUTH-006" {
				incidental++
			}
		}
	}
	if withOne.Counts["AUTH-006"] != quota+incidental {
		t.Fatalf("AUTH-006: reported %d, want %d preset + %d incidental", withOne.Counts["AUTH-006"], quota, incidental)
	}
	if len(withOne.Scenarios) > len(res.Scenarios) {
		t.Fatalf("a preset for one id must not need more scenarios (%d) than none (%d)", len(withOne.Scenarios), len(res.Scenarios))
	}
}

// TestFeatureTableIDsExistInTheMatrix guards the table against typos: every id
// must be one of the 698 contracts of the G1 matrix.
func TestFeatureTableIDsExistInTheMatrix(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "report", "evidence", "g1_g2_raw.json"))
	if err != nil {
		t.Fatalf("matrix evidence: %v", err)
	}
	var areas []struct {
		Contracts []struct {
			ID string `json:"id"`
		} `json:"contracts"`
	}
	if err := json.Unmarshal(raw, &areas); err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, a := range areas {
		for _, c := range a.Contracts {
			known[c.ID] = true
		}
	}
	if len(known) != 698 {
		t.Fatalf("matrix has %d contracts, want 698", len(known))
	}
	for key, ids := range featureContracts {
		for _, id := range ids {
			if !known[id] {
				t.Errorf("feature %q lists %s which is not a G1 contract id", key, id)
			}
		}
		if !validFeatureKey(key) {
			t.Errorf("feature key %q does not name a dimension value", key)
		}
	}
}

func validFeatureKey(key string) bool {
	rest := key
	for _, p := range Space[dProvider].Values {
		if strings.HasPrefix(key, p+"/") {
			rest = strings.TrimPrefix(key, p+"/")
		}
	}
	i := strings.Index(rest, "=")
	if i < 0 {
		return false
	}
	d := DimIndex(rest[:i])
	return d >= 0 && ValueIndex(d, rest[i+1:]) >= 0
}

func TestBuiltScenarioShapes(t *testing.T) {
	// hot reload: keys come from the env file and the request repeats after the event
	s := Build(row2(t, "provider", "nous", "surface", "chat", "keys", "three", "reload", "rotate", "upstream", "mode:normal", "stream", "no", "auth", "valid",
		"flags", "none", "plan", "natural", "fault", "none", "body", "plain", "headers", "plain"))
	if s.Keys != 0 || len(s.Requests) != 2 || len(s.Events) != 1 || s.Events[0].After != 0 || s.Events[0].Op != "write" ||
		s.EnvFile["NOUS_API_KEY_1"] != "fake-nous-k1" || s.Events[0].File["NOUS_API_KEY_1"] != "fake-nous-r1" || s.Requests[1].Name != "after-reload" {
		t.Fatalf("%+v", s)
	}
	// pre-cooled pool: a priming request first, then the main one
	s = Build(row2(t, "provider", "openrouter", "surface", "chat", "keys", "cooled", "reload", "none", "upstream", "mode:normal", "stream", "no", "auth", "valid",
		"flags", "none", "plan", "natural", "fault", "none", "body", "plain", "headers", "plain"))
	if s.Keys != 3 || len(s.Requests) != 2 || s.Requests[0].Name != "prime" || len(s.Upstream) != 1 || s.Upstream[0].Match.Key != "k1" || s.Upstream[0].Status != 429 {
		t.Fatalf("%+v", s)
	}
	// disabled auth: no token and DISABLE_AUTH
	s = Build(row2(t, "provider", "nous", "surface", "health", "auth", "disabled", "keys", "one", "reload", "none", "upstream", "mode:normal", "stream", "no",
		"flags", "none", "plan", "natural", "fault", "none", "body", "plain", "headers", "plain"))
	if s.Token == nil || *s.Token != "" || s.Env["DISABLE_AUTH"] != "true" || s.Requests[0].Method != "GET" || s.Requests[0].Path != "/health" || len(s.Probes) != 0 {
		t.Fatalf("%+v", s)
	}
	// near limit body stays under the configured cap
	s = Build(row2(t, "provider", "nous", "surface", "chat", "body", "near-limit", "auth", "valid", "keys", "one", "reload", "none", "upstream", "mode:normal", "stream", "no",
		"flags", "none", "plan", "natural", "fault", "none", "headers", "plain"))
	if s.Env["MAX_REQUEST_BYTES"] != "4096" || len(s.Requests[0].JSON) < 3900 || len(s.Requests[0].JSON) >= 4096 {
		t.Fatalf("near-limit body is %d bytes", len(s.Requests[0].JSON))
	}
	// native-sse and terminal tags
	s = Build(row2(t, "provider", "nous", "surface", "chat", "stream", "yes", "auth", "valid", "keys", "one", "reload", "none", "upstream", "mode:normal",
		"flags", "none", "plan", "bytes", "fault", "none", "body", "plain", "headers", "plain"))
	if !hasTag(s, "native-sse") || hasTag(s, "terminal:anthropic") {
		t.Fatalf("tags %v", s.Tags)
	}
	s = Build(row2(t, "provider", "nvidia-python", "surface", "messages", "stream", "yes", "auth", "valid", "keys", "one", "reload", "none", "upstream", "mode:nofinish",
		"flags", "none", "plan", "natural", "fault", "none", "body", "plain", "headers", "plain"))
	if !hasTag(s, "terminal:anthropic") || hasTag(s, "native-sse") {
		t.Fatalf("tags %v", s.Tags)
	}
	// STREAMING-016: nous translated Responses streams carry no [DONE]
	for prov, want := range map[string]string{"nous": "terminal:responses-nodone", "nvidia-python": "terminal:responses", "openrouter": "terminal:responses"} {
		s = Build(row2(t, "provider", prov, "surface", "responses", "stream", "yes", "auth", "valid", "keys", "one", "reload", "none", "upstream", "mode:normal",
			"flags", "responses-chat", "plan", "natural", "fault", "none", "body", "plain", "headers", "plain"))
		other := "terminal:responses"
		if want == other {
			other = "terminal:responses-nodone"
		}
		if !hasTag(s, want) || hasTag(s, other) {
			t.Fatalf("%s: tags %v, want %s", prov, s.Tags, want)
		}
	}
	// every scenario that waits for a header timeout is tagged slow
	s = Build(row2(t, "provider", "nous", "surface", "chat", "upstream", "prog:noheaders", "auth", "valid", "keys", "three", "reload", "none", "stream", "no",
		"flags", "none", "plan", "natural", "fault", "none", "body", "plain", "headers", "plain"))
	if !hasTag(s, "slow") {
		t.Fatalf("tags %v", s.Tags)
	}
}

func hasTag(s *scenario.Scenario, t string) bool {
	for _, x := range s.Tags {
		if x == t {
			return true
		}
	}
	return false
}

// row2 builds a complete row and fails the test when it is not valid.
func row2(t *testing.T, kv ...string) Row {
	t.Helper()
	r := row(t, kv...)
	for d := 0; d < numDims; d++ {
		if r[d] < 0 {
			t.Fatalf("dimension %s not assigned", Space[d].Name)
		}
	}
	if !Valid(r) {
		t.Fatalf("row must be valid: %s", r)
	}
	return r
}

func TestContractsForIsSortedAndProviderSpecific(t *testing.T) {
	r := row2(t, "provider", "nous", "surface", "chat", "stream", "no", "auth", "valid", "keys", "one", "reload", "none", "upstream", "mode:normal",
		"flags", "none", "plan", "natural", "fault", "none", "body", "plain", "headers", "plain")
	ids := ContractsFor(r)
	if !sort.StringsAreSorted(ids) {
		t.Fatal("not sorted")
	}
	has := func(id string) bool {
		for _, x := range ids {
			if x == id {
				return true
			}
		}
		return false
	}
	if !has("NOUS-013") || has("NVIDIA-017") || has("OPENROUTER-022") || !has("AUTH-001") {
		t.Fatalf("%v", ids)
	}
	// boot key discovery ids are provider specific: a nous run must not touch the NVIDIA or OpenRouter ones
	if !has("KEYPOOL-003") || has("KEYPOOL-001") || has("KEYPOOL-002") {
		t.Fatalf("keys=one must tag only the provider's own discovery id: %v", ids)
	}
}

func TestSpaceSizeSupportsAMillionScenarios(t *testing.T) {
	if SpaceSize() < 1e9 {
		t.Fatalf("the unconstrained space (%g) must be far above 1,000,000 scenarios", SpaceSize())
	}
	// the valid space is also far above a million: sample and measure the valid fraction
	rng := rand.New(rand.NewSource(1))
	valid, tries := 0, 20000
	for i := 0; i < tries; i++ {
		var r Row
		for d := 0; d < numDims; d++ {
			r[d] = rng.Intn(len(Space[d].Values))
		}
		if Valid(r) {
			valid++
		}
	}
	if est := SpaceSize() * float64(valid) / float64(tries); est < 2e6 {
		t.Fatalf("estimated valid space %g is too small for 1,000,000 distinct scenarios", est)
	}
}

// TestNvidiaNeverGeneratesABootFailure: the Python nvidia service exits 1 at
// startup without an API key or BEARER_TOKEN (NVIDIA-001), so no generated
// nvidia row may have zero keys, auth=disabled or auth=token-unset (both leave
// the token empty); the other providers keep those rows.
func TestNvidiaNeverGeneratesABootFailure(t *testing.T) {
	seen := map[string]bool{}
	for _, seed := range []int64{1, 3, 7} {
		for _, r := range Rows(seed, 3000) {
			p := r.Get(dProvider)
			zero, noTok := r.Get(dKeys) == "zero", r.Get(dAuth) == "disabled" || r.Get(dAuth) == "token-unset"
			if p == "nvidia-python" && (zero || noTok) {
				t.Fatalf("nvidia row cannot boot: %s", r)
			}
			if zero {
				seen[p+"/zero"] = true
			}
			if noTok {
				seen[p+"/notoken"] = true
			}
		}
	}
	for _, k := range []string{"nous/zero", "nous/notoken", "openrouter/zero", "openrouter/notoken"} {
		if !seen[k] {
			t.Errorf("the constraint must only remove nvidia rows: %s never generated", k)
		}
	}
}

// TestLayerFlagsReachEveryProvider: COMPATIBILITY_LAYER 2 and 3 exist on all
// three Python services (common/compat.py), so the generator emits both for each.
func TestLayerFlagsReachEveryProvider(t *testing.T) {
	seen := map[string]bool{}
	for _, seed := range []int64{1, 2, 3} {
		for _, r := range Rows(seed, 4000) {
			if f := r.Get(dFlags); f == "layer2" || f == "layer3" {
				seen[r.Get(dProvider)+"/"+f] = true
			}
		}
	}
	for _, p := range Space[dProvider].Values {
		for _, f := range []string{"layer2", "layer3"} {
			if !seen[p+"/"+f] {
				t.Errorf("%s/%s never generated", p, f)
			}
		}
	}
	s := Build(row2(t, "provider", "openrouter", "surface", "chat", "flags", "layer2", "auth", "valid", "keys", "one", "reload", "none", "upstream", "mode:normal", "stream", "no",
		"plan", "natural", "fault", "none", "body", "plain", "headers", "plain"))
	if s.Env["COMPATIBILITY_LAYER"] != "2" {
		t.Fatalf("env %v", s.Env)
	}
	touched := map[string]bool{}
	for _, id := range s.Touched {
		touched[id] = true
	}
	if !touched["OPENROUTER-025"] || !touched["OPENROUTER-023"] {
		t.Fatalf("openrouter layer2 must touch its provider ids: %v", s.Touched)
	}
}
