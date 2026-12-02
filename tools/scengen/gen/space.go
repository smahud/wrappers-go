// Parity: docs/architecture/CORE_V2_DESIGN.md:297-306 (section 5.5 scenario space, dimensions, constraint filter) | enabling WP09, owns no contract IDs
// Package gen is the seeded scenario generator of design section 5.5: a space
// of independent dimensions, a validity table that removes impossible
// provider/surface combinations, pairwise enumeration followed by seeded random
// sampling, exact shard partitioning and contract-stratified subsets. Every
// result is a pure function of (seed, N, shard): the same inputs give
// byte-identical JSONL on every machine.
package gen

import "strings"

// Dim is one dimension of the scenario space.
type Dim struct {
	Name   string
	Values []string
}

// Dimension indices (the order is part of the determinism contract).
const (
	dProvider = iota
	dSurface
	dStream
	dAuth
	dFlags
	dKeys
	dUpstream
	dPlan
	dFault
	dBody
	dHeaders
	dReload
	numDims
)

// Space is the ordered list of dimensions.
var Space = [numDims]Dim{
	dProvider: {"provider", []string{"nvidia-python", "nous", "openrouter"}},
	dSurface:  {"surface", []string{"chat", "completions", "messages", "count_tokens", "responses", "embeddings", "models", "health"}},
	dStream:   {"stream", []string{"no", "yes"}},
	dAuth:     {"auth", []string{"valid", "invalid", "missing", "x-api-key", "disabled", "bearer-lower", "token-unset"}},
	dFlags:    {"flags", []string{"none", "free-only", "heartbeat", "layer2", "layer3", "responses-native", "responses-chat", "messages-translate"}},
	dKeys:     {"keys", []string{"zero", "one", "three", "ten", "cooled", "model-blocked"}},
	dUpstream: {"upstream", []string{
		"mode:normal", "mode:tools", "mode:reasoning", "mode:reasoning_only", "mode:keepalive", "mode:unicode", "mode:nullcontent",
		"mode:emptychoices", "mode:longtool", "mode:usage_after", "mode:nofinish", "mode:noterminator", "mode:midstream_error",
		"mode:abrupt", "mode:empty", "mode:comments", "mode:dupfinish", "mode:toolnoid", "mode:crlf", "mode:nospace", "mode:bigchunk",
		"mode:bytesplit", "mode:http500", "mode:http429", "mode:error",
		"prog:429-then-200", "prog:500-500-200", "prog:401-first", "prog:cloudflare", "prog:quota-402", "prog:reset-mid", "prog:noheaders",
	}},
	dPlan:    {"plan", []string{"natural", "whole", "bytes", "fixed7", "random", "crlf", "rune", "jsonstring"}},
	dFault:   {"fault", []string{"none", "abort-early", "abort-mid", "abort-rst", "slow-reader"}},
	dBody:    {"body", []string{"plain", "unknown-fields", "nulls", "bigint", "unicode", "long-args", "near-limit", "malformed", "non-object", "empty", "chunked-upload"}},
	dHeaders: {"headers", []string{"plain", "stainless", "anthropic-beta", "hop-by-hop", "credentials", "duplicate-xff", "nonascii"}},
	dReload:  {"reload", []string{"none", "rotate", "remove-key", "corrupt", "delete-file"}},
}

// Row is one point of the space: an index into every dimension's Values.
type Row [numDims]int

// Get returns the value of dimension d.
func (r Row) Get(d int) string { return Space[d].Values[r[d]] }

// Map renders the row as name=value pairs (for tags and diagnostics).
func (r Row) String() string {
	parts := make([]string, numDims)
	for d := 0; d < numDims; d++ {
		parts[d] = Space[d].Name + "=" + r.Get(d)
	}
	return strings.Join(parts, " ")
}

// DimIndex returns the index of a dimension name, or -1.
func DimIndex(name string) int {
	for i, d := range Space {
		if d.Name == name {
			return i
		}
	}
	return -1
}

// ValueIndex returns the index of a value inside dimension d, or -1.
func ValueIndex(d int, v string) int {
	for i, x := range Space[d].Values {
		if x == v {
			return i
		}
	}
	return -1
}

// SpaceSize is the size of the unconstrained cartesian product (as a float,
// the product overflows nothing but is only informational).
func SpaceSize() float64 {
	n := 1.0
	for _, d := range Space {
		n *= float64(len(d.Values))
	}
	return n
}

// ---- surfaces ----

// SurfaceSpec describes how a surface is requested.
type SurfaceSpec struct {
	Method string
	// Path per provider (a surface that does not exist for a provider is invalid).
	Path      map[string]string
	Streams   bool // the stream flag applies
	HasBody   bool
	Inference bool // reaches the upstream mock through a generation request
}

var surfaceSpecs = map[string]SurfaceSpec{
	"chat":         {"POST", map[string]string{"nvidia-python": "/v1/chat/completions", "nous": "/v1/chat/completions", "openrouter": "/v1/chat/completions"}, true, true, true},
	"completions":  {"POST", map[string]string{"nvidia-python": "/v1/completions", "nous": "/v1/completions", "openrouter": "/v1/completions"}, true, true, true},
	"messages":     {"POST", map[string]string{"nvidia-python": "/v1/messages", "nous": "/v1/messages", "openrouter": "/v1/messages"}, true, true, true},
	"count_tokens": {"POST", map[string]string{"nvidia-python": "/v1/messages/count_tokens", "nous": "/v1/messages/count_tokens", "openrouter": "/v1/messages/count_tokens"}, false, true, false},
	"responses":    {"POST", map[string]string{"nvidia-python": "/v1/responses", "nous": "/v1/responses", "openrouter": "/v1/responses"}, true, true, true},
	"embeddings":   {"POST", map[string]string{"nvidia-python": "/v1/embeddings", "nous": "/v1/embeddings", "openrouter": "/v1/embeddings"}, false, true, true},
	"models":       {"GET", map[string]string{"nvidia-python": "/v1/models", "nous": "/v1/models", "openrouter": "/v1/models"}, false, false, false},
	"health":       {"GET", map[string]string{"nvidia-python": "/health", "nous": "/health", "openrouter": "/health"}, false, false, false},
}

// streamOnlyModes only make sense on a streamed generation request.
var streamOnlyModes = map[string]bool{
	"mode:keepalive": true, "mode:usage_after": true, "mode:nofinish": true, "mode:noterminator": true, "mode:midstream_error": true,
	"mode:abrupt": true, "mode:comments": true, "mode:dupfinish": true, "mode:crlf": true, "mode:nospace": true, "mode:bigchunk": true,
	"mode:bytesplit": true, "prog:reset-mid": true,
}

// errorUpstream programs make the upstream fail or misbehave.
var errorUpstream = map[string]bool{
	"mode:http500": true, "mode:http429": true, "mode:error": true,
	"prog:429-then-200": true, "prog:500-500-200": true, "prog:401-first": true, "prog:cloudflare": true, "prog:quota-402": true,
	"prog:noheaders": true,
}

// ---- constraints ----

// constraint is a validity rule over a few dimensions. It is only evaluated when
// every dimension in deps is assigned (partial rows use -1).
type constraint struct {
	deps []int
	ok   func(r *Row) bool
}

func (r *Row) val(d int) string { return Space[d].Values[r[d]] }

// surfaceByIdx is surfaceSpecs indexed by the surface value index (a slice
// lookup instead of a map lookup in the hot constraint loop).
var surfaceByIdx = func() []SurfaceSpec {
	out := make([]SurfaceSpec, len(Space[dSurface].Values))
	for i, v := range Space[dSurface].Values {
		out[i] = surfaceSpecs[v]
	}
	return out
}()

// spec is the SurfaceSpec of the row's surface (the surface must be assigned).
func (r *Row) spec() SurfaceSpec { return surfaceByIdx[r[dSurface]] }

var constraints = []constraint{
	// streaming applies to generation surfaces only
	{[]int{dSurface, dStream}, func(r *Row) bool {
		s := r.spec()
		return s.Streams || r.val(dStream) == "no"
	}},
	// stream-only upstream behaviours need a streamed generation request
	{[]int{dStream, dUpstream}, func(r *Row) bool {
		return !streamOnlyModes[r.val(dUpstream)] || r.val(dStream) == "yes"
	}},
	// non-generation surfaces ignore the upstream program, chunking plan and client faults
	{[]int{dSurface, dUpstream}, func(r *Row) bool {
		s := r.spec()
		return s.Inference || r.val(dUpstream) == "mode:normal"
	}},
	{[]int{dSurface, dPlan}, func(r *Row) bool {
		s := r.spec()
		return s.Inference || r.val(dPlan) == "natural"
	}},
	{[]int{dSurface, dFault}, func(r *Row) bool {
		s := r.spec()
		return s.Inference || r.val(dFault) == "none"
	}},
	// client aborts and slow reads need a body that is still streaming
	{[]int{dStream, dFault}, func(r *Row) bool {
		return r.val(dFault) == "none" || r.val(dStream) == "yes"
	}},
	// chunking plans only matter for streamed bodies
	{[]int{dStream, dPlan}, func(r *Row) bool {
		return r.val(dPlan) == "natural" || r.val(dStream) == "yes"
	}},
	// request body variants need a body
	{[]int{dSurface, dBody}, func(r *Row) bool {
		s := r.spec()
		return s.HasBody || r.val(dBody) == "plain"
	}},
	// dialect flags
	{[]int{dProvider, dSurface, dFlags}, func(r *Row) bool {
		p, s, f := r.val(dProvider), r.val(dSurface), r.val(dFlags)
		switch f {
		case "layer2", "layer3":
			// COMPATIBILITY_LAYER 2 (Anthropic upstream) and 3 (auto discovery) are
			// implemented by all three Python services on chat, responses and messages
			// (common/compat.py is shared; nvidia-python, nous and openrouter all
			// branch on is_anthropic_upstream()).
			return s == "chat" || s == "responses" || s == "messages"
		case "responses-native", "responses-chat":
			return s == "responses"
		case "messages-translate":
			return (p == "openrouter" || p == "nous") && s == "messages"
		case "free-only":
			return surfaceSpecs[s].Inference || s == "models"
		}
		return true
	}},
	{[]int{dStream, dFlags}, func(r *Row) bool {
		return r.val(dFlags) != "heartbeat" || r.val(dStream) == "yes"
	}},
	// pre-cooled and model-blocked pools need several keys, an inference request and an upstream that answers
	{[]int{dSurface, dKeys, dUpstream}, func(r *Row) bool {
		k := r.val(dKeys)
		if k != "cooled" && k != "model-blocked" {
			return true
		}
		return r.spec().Inference && !errorUpstream[r.val(dUpstream)] && !strings.HasPrefix(r.val(dUpstream), "prog:")
	}},
	// scripted programs that target a key need keys; zero keys with a program is pointless
	{[]int{dKeys, dUpstream}, func(r *Row) bool {
		k := r.val(dKeys)
		u := r.val(dUpstream)
		if k == "zero" && strings.HasPrefix(u, "prog:") {
			return false
		}
		if (k == "one") && (u == "prog:429-then-200" || u == "prog:401-first" || u == "prog:quota-402") {
			return false
		}
		return true
	}},
	// nvidia-python refuses to boot without an API key or without BEARER_TOKEN
	// (nvidia-python/src/main.py validate_config, called by the lifespan: exit 1,
	// NVIDIA-001), so a request scenario can never run against zero keys or an
	// empty token (auth=disabled and auth=token-unset both leave BEARER_TOKEN
	// empty). Those are boot failures, not request scenarios.
	{[]int{dProvider, dKeys, dAuth}, func(r *Row) bool {
		if r.val(dProvider) != "nvidia-python" {
			return true
		}
		a := r.val(dAuth)
		return r.val(dKeys) != "zero" && a != "disabled" && a != "token-unset"
	}},
	// hot reload: the key set comes from the env file; only small sets
	{[]int{dReload, dKeys}, func(r *Row) bool {
		if r.val(dReload) == "none" {
			return true
		}
		k := r.val(dKeys)
		return k == "zero" || k == "one" || k == "three"
	}},
	{[]int{dReload, dSurface}, func(r *Row) bool {
		return r.val(dReload) == "none" || r.spec().Inference
	}},
	{[]int{dReload, dUpstream}, func(r *Row) bool {
		return r.val(dReload) == "none" || !strings.HasPrefix(r.val(dUpstream), "prog:")
	}},
	// a header-timeout program holds the request open for the wrapper's own deadline: only without faults
	{[]int{dUpstream, dFault}, func(r *Row) bool {
		return r.val(dUpstream) != "prog:noheaders" || r.val(dFault) == "none"
	}},
	// auth variants that stop the request before the upstream make body/upstream choices redundant
	{[]int{dAuth, dUpstream, dFault}, func(r *Row) bool {
		a := r.val(dAuth)
		if a == "invalid" || a == "missing" || a == "token-unset" {
			return r.val(dUpstream) == "mode:normal" && r.val(dFault) == "none"
		}
		return true
	}},
	{[]int{dAuth, dPlan}, func(r *Row) bool {
		a := r.val(dAuth)
		if a == "invalid" || a == "missing" || a == "token-unset" {
			return r.val(dPlan) == "natural"
		}
		return true
	}},
	// a rejected body never reaches the upstream either
	{[]int{dBody, dUpstream, dFault, dPlan}, func(r *Row) bool {
		switch r.val(dBody) {
		case "malformed", "non-object", "empty":
			return r.val(dUpstream) == "mode:normal" && r.val(dFault) == "none" && r.val(dPlan) == "natural"
		}
		return true
	}},
}

// partialOK evaluates every constraint whose dimensions are all assigned in the
// partial row (unassigned dimensions hold -1).
func partialOK(r *Row) bool {
	for _, c := range constraints {
		known := true
		for _, d := range c.deps {
			if r[d] < 0 {
				known = false
				break
			}
		}
		if known && !c.ok(r) {
			return false
		}
	}
	// the provider/surface table
	if r[dProvider] >= 0 && r[dSurface] >= 0 {
		if _, ok := r.spec().Path[r.val(dProvider)]; !ok {
			return false
		}
	}
	return true
}

// constraintsByDim lists, per dimension, the constraints that name it.
var constraintsByDim = func() [numDims][]int {
	var out [numDims][]int
	for i, c := range constraints {
		for _, d := range c.deps {
			out[d] = append(out[d], i)
		}
	}
	return out
}()

// dimOK evaluates only the constraints that name dimension d, for a row that
// already passed partialOK before d was assigned: assigning d can only break
// the rules that mention d.
func dimOK(r *Row, d int) bool {
	for _, ci := range constraintsByDim[d] {
		c := &constraints[ci]
		known := true
		for _, x := range c.deps {
			if r[x] < 0 {
				known = false
				break
			}
		}
		if known && !c.ok(r) {
			return false
		}
	}
	if (d == dProvider || d == dSurface) && r[dProvider] >= 0 && r[dSurface] >= 0 {
		if _, ok := r.spec().Path[r.val(dProvider)]; !ok {
			return false
		}
	}
	return true
}

// Valid reports whether a complete row is a valid scenario.
func Valid(r Row) bool { return partialOK(&r) }
