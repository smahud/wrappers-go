// Parity: report/G1_ORIGINAL_CONTRACT_MATRIX.md (contract ids touched per scenario dimension), docs/architecture/CORE_V2_DESIGN.md:297-306 | enabling WP09, owns no contract IDs
package gen

import "sort"

// featureContracts maps a dimension value to the G1 contract ids a scenario with
// that value TOUCHES (is aimed at; it does not prove them). The generator records
// them as Scenario.Touched ("contracts_touched"), which no results file turns
// into a PASS: only hand-written scenarios, whose "contracts" a human wrote
// against the matrix, are parity evidence (design 5.8). The table drives
// stratification only. A key is "dim=value" (any provider) or
// "provider/dim=value"; ids that belong to one provider are provider-qualified.
// A test checks that every id exists in the matrix.
var featureContracts = map[string][]string{
	// provider and surface
	"nvidia-python/surface=chat":         {"NVIDIA-017", "TRANSLATIONS-050"},
	"nous/surface=chat":                  {"NOUS-013"},
	"openrouter/surface=chat":            {"OPENROUTER-022"},
	"nvidia-python/surface=completions":  {"NVIDIA-040"},
	"nous/surface=completions":           {"NOUS-018"},
	"openrouter/surface=completions":     {"OPENROUTER-022"},
	"nvidia-python/surface=messages":     {"NVIDIA-019", "NVIDIA-020", "NVIDIA-021", "STREAMING-021"},
	"nous/surface=messages":              {"NOUS-014", "NOUS-021"},
	"openrouter/surface=messages":        {"OPENROUTER-025"},
	"nvidia-python/surface=count_tokens": {"NVIDIA-023", "CONTRACT-046"},
	"nous/surface=count_tokens":          {"NOUS-017", "CONTRACT-046"},
	"openrouter/surface=count_tokens":    {"OPENROUTER-026", "CONTRACT-046"},
	"nvidia-python/surface=responses":    {"NVIDIA-034", "NVIDIA-035", "STREAMING-026"},
	"nous/surface=responses":             {"NOUS-014", "NOUS-030"},
	"openrouter/surface=responses":       {"OPENROUTER-023", "OPENROUTER-024"},
	"surface=responses":                  {"TRANSLATIONS-002", "TRANSLATIONS-003", "CONTRACT-055"},
	"nvidia-python/surface=embeddings":   {"NVIDIA-036"},
	"nous/surface=embeddings":            {"NOUS-019", "CONTRACT-005"},
	"openrouter/surface=embeddings":      {"OPENROUTER-027"},
	"surface=embeddings":                 {"CONTRACT-029"},
	"nvidia-python/surface=models":       {"NVIDIA-041"},
	"nous/surface=models":                {"NOUS-041"},
	"openrouter/surface=models":          {"OPENROUTER-032"},
	"surface=models":                     {"CONTRACT-056"},
	"nvidia-python/surface=health":       {"NVIDIA-009"},
	"nous/surface=health":                {"NOUS-047"},
	"openrouter/surface=health":          {"OPENROUTER-037"},
	"surface=health":                     {"CONTRACT-007"},

	// streaming
	"stream=yes":               {"STREAMING-001", "STREAMING-003", "STREAMING-014", "CONTRACT-021", "STREAMING-039"},
	"nvidia-python/stream=yes": {"NVIDIA-047", "STREAMING-049"},
	"nous/stream=yes":          {"NOUS-015", "NOUS-035"},
	"openrouter/stream=yes":    {"OPENROUTER-019", "STREAMING-056"},

	// authentication
	"auth=valid":                 {"AUTH-001", "AUTH-002", "AUTH-019"},
	"auth=invalid":               {"AUTH-003", "AUTH-006", "CONTRACT-027"},
	"auth=missing":               {"AUTH-006", "CONTRACT-027", "CONTRACT-029"},
	"auth=x-api-key":             {"AUTH-002", "CONTRACT-027"},
	"auth=bearer-lower":          {"AUTH-001", "AUTH-044"},
	"auth=disabled":              {"AUTH-005", "CONTRACT-032"},
	"auth=token-unset":           {"AUTH-004", "AUTH-007", "CONTRACT-027"},
	"nvidia-python/auth=invalid": {"AUTH-008"},
	"nous/auth=invalid":          {"AUTH-010", "AUTH-011"},
	"openrouter/auth=invalid":    {"AUTH-012"},

	// flags
	"flags=free-only":               {"CONTRACT-048"},
	"nous/flags=free-only":          {"NOUS-022"},
	"openrouter/flags=free-only":    {"OPENROUTER-030"},
	"flags=heartbeat":               {"STREAMING-005", "STREAMING-006", "CONTRACT-020"},
	"flags=layer2":                  {"TRANSLATIONS-001", "TRANSLATIONS-016", "TRANSLATIONS-019"},
	"nvidia-python/flags=layer2":    {"NVIDIA-045"},
	"nous/flags=layer2":             {"NOUS-034"},
	"openrouter/flags=layer2":       {"OPENROUTER-020", "OPENROUTER-022", "OPENROUTER-023", "OPENROUTER-025"},
	"flags=layer3":                  {"TRANSLATIONS-006", "CONTRACT-039"},
	"nvidia-python/flags=layer3":    {"NVIDIA-045"},
	"nous/flags=layer3":             {"NOUS-034"},
	"openrouter/flags=layer3":       {"OPENROUTER-048"},
	"flags=responses-native":        {"TRANSLATIONS-002", "TRANSLATIONS-005", "RESPONSES-024"},
	"flags=responses-chat":          {"TRANSLATIONS-002", "TRANSLATIONS-017", "TRANSLATIONS-018", "RESPONSES-013"},
	"flags=messages-translate":      {"TRANSLATIONS-042", "TRANSLATIONS-043"},
	"nous/flags=messages-translate": {"NOUS-025", "NOUS-026"},

	// key pool state
	"keys=zero":                     {"KEYPOOL-048", "HOT-017", "CONTRACT-013"},
	"openrouter/keys=zero":          {"KEYPOOL-038"},
	"nous/keys=zero":                {"KEYPOOL-042"},
	"nvidia-python/keys=one":        {"KEYPOOL-001"},
	"openrouter/keys=one":           {"KEYPOOL-002"},
	"nous/keys=one":                 {"KEYPOOL-003"},
	"keys=three":                    {"KEYPOOL-011", "CONTRACT-015"},
	"keys=ten":                      {"KEYPOOL-011", "CONTRACT-015"},
	"openrouter/keys=three":         {"KEYPOOL-012"},
	"nous/keys=three":               {"KEYPOOL-013"},
	"keys=cooled":                   {"KEYPOOL-007", "KEYPOOL-045", "CONTRACT-011", "CONTRACT-012"},
	"nvidia-python/keys=cooled":     {"KEYPOOL-015"},
	"openrouter/keys=cooled":        {"KEYPOOL-035"},
	"nous/keys=cooled":              {"KEYPOOL-040"},
	"keys=model-blocked":            {"KEYPOOL-016", "KEYPOOL-007"},
	"openrouter/keys=model-blocked": {"KEYPOOL-036"},

	// upstream behaviour
	"upstream=mode:normal":               {"KEYPOOL-022", "CONTRACT-008"},
	"nvidia-python/upstream=mode:normal": {"KEYPOOL-024"},
	"upstream=mode:tools":                {"STREAMING-022", "TRANSLATIONS-053"},
	"upstream=mode:reasoning":            {"TRANSLATIONS-027", "TRANSLATIONS-028", "TRANSLATIONS-029"},
	"upstream=mode:reasoning_only":       {"STREAMING-050", "TRANSLATIONS-028"},
	"upstream=mode:keepalive":            {"STREAMING-005", "STREAMING-013"},
	"upstream=mode:unicode":              {"STREAMING-012", "TRANSLATIONS-053"},
	"upstream=mode:nullcontent":          {"STREAMING-043", "TRANSLATIONS-053"},
	"upstream=mode:emptychoices":         {"STREAMING-050", "STREAMING-043"},
	"upstream=mode:longtool":             {"STREAMING-022", "TRANSLATIONS-053"},
	"upstream=mode:usage_after":          {"STREAMING-041", "STREAMING-042"},
	"upstream=mode:nofinish":             {"STREAMING-014", "STREAMING-016"},
	"upstream=mode:noterminator":         {"STREAMING-014", "STREAMING-015", "STREAMING-016"},
	"upstream=mode:midstream_error":      {"STREAMING-015", "STREAMING-018", "STREAMING-024"},
	"upstream=mode:abrupt":               {"STREAMING-015", "STREAMING-038"},
	"upstream=mode:empty":                {"STREAMING-025", "STREAMING-050"},
	"upstream=mode:comments":             {"STREAMING-012"},
	"upstream=mode:dupfinish":            {"STREAMING-043"},
	"upstream=mode:toolnoid":             {"TRANSLATIONS-008", "STREAMING-022"},
	"upstream=mode:crlf":                 {"STREAMING-012", "STREAMING-013"},
	"upstream=mode:nospace":              {"STREAMING-012"},
	"upstream=mode:bigchunk":             {"STREAMING-003"},
	"upstream=mode:bytesplit":            {"STREAMING-003", "STREAMING-012"},
	"upstream=mode:http500":              {"KEYPOOL-017", "STREAMING-034", "STREAMING-036", "STREAMING-037", "KEYPOOL-050"},
	"upstream=mode:http429":              {"KEYPOOL-015", "KEYPOOL-037", "CONTRACT-013"},
	"upstream=mode:error":                {"TRANSLATIONS-045", "CONTRACT-045", "CONTRACT-019"},
	"nous/upstream=mode:error":           {"NOUS-040"},
	"nvidia-python/upstream=mode:error":  {"TRANSLATIONS-046"},
	"upstream=prog:429-then-200":         {"KEYPOOL-020", "KEYPOOL-022", "KEYPOOL-037"},
	"upstream=prog:500-500-200":          {"KEYPOOL-017", "KEYPOOL-037", "KEYPOOL-022"},
	"upstream=prog:401-first":            {"KEYPOOL-018", "KEYPOOL-035", "KEYPOOL-040"},
	"upstream=prog:cloudflare":           {"KEYPOOL-047"},
	"upstream=prog:quota-402":            {"KEYPOOL-018", "KEYPOOL-035"},
	"upstream=prog:reset-mid":            {"STREAMING-015", "STREAMING-038"},
	"upstream=prog:noheaders":            {"STREAMING-010", "KEYPOOL-023", "KEYPOOL-050"},

	// chunking, faults
	"plan=whole":        {"STREAMING-003"},
	"plan=bytes":        {"STREAMING-003", "STREAMING-012", "STREAMING-014"},
	"plan=fixed7":       {"STREAMING-003", "STREAMING-012"},
	"plan=random":       {"STREAMING-003", "STREAMING-012"},
	"plan=crlf":         {"STREAMING-013", "STREAMING-012"},
	"plan=rune":         {"STREAMING-012", "STREAMING-014"},
	"plan=jsonstring":   {"STREAMING-012", "STREAMING-014"},
	"fault=abort-early": {"STREAMING-038", "STREAMING-039", "KEYPOOL-014", "CONTRACT-014"},
	"fault=abort-mid":   {"STREAMING-038", "STREAMING-039", "STREAMING-040", "KEYPOOL-014"},
	"fault=abort-rst":   {"STREAMING-038", "STREAMING-039", "CONTRACT-021"},
	"fault=slow-reader": {"STREAMING-004", "STREAMING-009"},

	// body and headers
	"body=plain":                      {"CONTRACT-008"},
	"body=unknown-fields":             {"CONTRACT-008", "TRANSLATIONS-053"},
	"body=nulls":                      {"CONTRACT-008", "TRANSLATIONS-053"},
	"body=bigint":                     {"TRANSLATIONS-053"},
	"body=unicode":                    {"TRANSLATIONS-053", "STREAMING-012"},
	"body=long-args":                  {"CONTRACT-008", "TRANSLATIONS-053"},
	"body=near-limit":                 {"AUTH-026", "AUTH-027", "CONTRACT-025"},
	"body=malformed":                  {"AUTH-030", "AUTH-031", "AUTH-033", "CONTRACT-023"},
	"body=non-object":                 {"AUTH-030", "CONTRACT-022"},
	"body=empty":                      {"AUTH-030", "AUTH-033"},
	"body=chunked-upload":             {"AUTH-027"},
	"headers=plain":                   {"AUTH-037"},
	"headers=stainless":               {"TRANSLATIONS-048", "CONTRACT-044"},
	"headers=anthropic-beta":          {"TRANSLATIONS-048", "CONTRACT-044"},
	"headers=hop-by-hop":              {"AUTH-020", "TRANSLATIONS-048"},
	"headers=credentials":             {"AUTH-019", "CONTRACT-044"},
	"headers=duplicate-xff":           {"AUTH-023", "AUTH-044"},
	"headers=nonascii":                {"AUTH-044"},
	"nvidia-python/headers=stainless": {"NVIDIA-015"},
	"nous/headers=stainless":          {"NOUS-012"},
	"openrouter/headers=stainless":    {"OPENROUTER-003"},

	// reload
	"reload=rotate":     {"HOT-014", "HOT-019", "HOT-021", "HOT-037", "CONTRACT-037"},
	"reload=remove-key": {"HOT-016", "HOT-021", "HOT-022", "HOT-042"},
	// nvidia-python cannot boot with zero keys (NVIDIA-001), so its zero-key
	// exhaustion state is reached only by removing the last key at runtime.
	"nvidia-python/reload=remove-key": {"KEYPOOL-021"},
	"reload=corrupt":                  {"HOT-006", "HOT-015"},
	"reload=delete-file":              {"HOT-006", "HOT-016"},
}

// ContractsFor returns the sorted contract ids a row exercises.
func ContractsFor(r Row) []string {
	seen := map[string]bool{}
	provider := r.val(dProvider)
	for d := 0; d < numDims; d++ {
		if d == dProvider {
			continue
		}
		base := Space[d].Name + "=" + r.val(d)
		for _, k := range []string{base, provider + "/" + base} {
			for _, id := range featureContracts[k] {
				seen[id] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Universe lists every contract id the table can produce, sorted.
func Universe() []string {
	seen := map[string]bool{}
	for _, ids := range featureContracts {
		for _, id := range ids {
			seen[id] = true
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// witnesses returns, for a contract id, the (dimension, value) assignments that
// make a scenario exercise it, in deterministic order. Provider-qualified keys
// also pin the provider.
type witness struct {
	provider string // "" = any
	dim      int
	value    int
}

func witnessesOf(id string) []witness {
	var keys []string
	for k, ids := range featureContracts {
		for _, x := range ids {
			if x == id {
				keys = append(keys, k)
				break
			}
		}
	}
	sort.Strings(keys)
	var out []witness
	for _, k := range keys {
		provider, rest := "", k
		for _, p := range Space[dProvider].Values {
			if len(k) > len(p)+1 && k[:len(p)+1] == p+"/" {
				provider, rest = p, k[len(p)+1:]
			}
		}
		for d := 0; d < numDims; d++ {
			name := Space[d].Name + "="
			if len(rest) > len(name) && rest[:len(name)] == name {
				if v := ValueIndex(d, rest[len(name):]); v >= 0 {
					out = append(out, witness{provider, d, v})
				}
			}
		}
	}
	return out
}
