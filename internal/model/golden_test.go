// Parity: common/model/call_plan.py:1-37; common/model/registry.py:84-299; common/model/metadata.py:15-193 (golden vectors) | MODEL-018, MODEL-019, MODEL-023, MODEL-026, MODEL-051, MODEL-055, CONTRACT-010
package model

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// testdata/vectors/golden.json was recorded from the reference common/model package (isolated copy, pinned clock,
// the three embedded provider manifests). Comparison is byte-for-byte on json.dumps(ensure_ascii=False) output:
// key order, number spelling and unknown catalog fields included.

type goldenFile struct {
	Fixed float64 `json:"fixed"`
	Plans []struct {
		Provider  string          `json:"provider"`
		Model     string          `json:"model"`
		Surface   string          `json:"surface"`
		Out       json.RawMessage `json:"out"`
		Protocols json.RawMessage `json:"protocols"`
	} `json:"plans"`
	Scenarios []struct {
		Name     string                       `json:"name"`
		Provider string                       `json:"provider"`
		Ops      []map[string]json.RawMessage `json:"ops"`
		Results  []json.RawMessage            `json:"results"`
		Profiles json.RawMessage              `json:"profiles"`
	} `json:"scenarios"`
	Ctx []struct {
		Name string            `json:"name"`
		Fn   string            `json:"fn"`
		Args []json.RawMessage `json:"args"`
		Out  json.RawMessage   `json:"out"`
	} `json:"ctx"`
}

func loadGolden(t *testing.T) goldenFile {
	t.Helper()
	var g goldenFile
	loadVectors(t, "golden.json", &g)
	return g
}

func fixedClock(sec float64) func() time.Time {
	return func() time.Time { return time.Unix(0, int64(sec*1e9)) }
}

func enc(t *testing.T, o *jsonedit.Obj) string {
	t.Helper()
	b, err := o.Encode(jsonedit.SSEData)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func normRaw(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	b, err := jsonedit.Reformat(raw, jsonedit.SSEData)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func unmarshalStr(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func newGoldenLocal(t *testing.T, provider string, fixed float64) *Local {
	t.Helper()
	l, err := NewLocal(provider, Options{Now: fixedClock(fixed)})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestGolden_call_plans_per_provider_and_surface(t *testing.T) {
	g := loadGolden(t)
	locals := map[string]*Local{}
	n := 0
	for _, c := range g.Plans {
		l := locals[c.Provider]
		if l == nil {
			l = newGoldenLocal(t, c.Provider, g.Fixed)
			locals[c.Provider] = l
		}
		if c.Protocols != nil {
			var arr []any
			for _, p := range l.DefaultProtocols() {
				arr = append(arr, p.Obj())
			}
			b, err := jsonedit.Marshal(arr, jsonedit.SSEData)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != normRaw(t, c.Protocols) {
				t.Errorf("%s default protocols\n got  %s\n want %s", c.Provider, b, c.Protocols)
			}
			continue
		}
		out := jsonedit.NewObj()
		plan, err := l.CallPlan(c.Model, c.Surface, nil)
		if err != nil {
			if !IsValueError(err) {
				t.Fatalf("non-value error %v", err)
			}
			_ = out.Set("err", err.Error())
		} else {
			_ = out.Set("ok", plan.Obj())
		}
		if got, want := enc(t, out), normRaw(t, c.Out); got != want {
			t.Errorf("%s %q %s\n got  %s\n want %s", c.Provider, c.Model, c.Surface, got, want)
		}
		n++
	}
	if n < 100 {
		t.Fatalf("only %d plan vectors ran", n)
	}
}

func opString(t *testing.T, op map[string]json.RawMessage, k string) string {
	t.Helper()
	return unmarshalStr(op[k])
}

func opChain(t *testing.T, op map[string]json.RawMessage) []Scope {
	t.Helper()
	var raw [][]string
	if r, ok := op["chain"]; ok {
		if err := json.Unmarshal(r, &raw); err != nil {
			t.Fatal(err)
		}
	}
	var out []Scope
	for _, p := range raw {
		out = append(out, Scope{p[0], p[1]})
	}
	return out
}

func TestGolden_registry_scenarios(t *testing.T) {
	g := loadGolden(t)
	for _, sc := range g.Scenarios {
		sc := sc
		t.Run(sc.Name, func(t *testing.T) {
			l := newGoldenLocal(t, sc.Provider, g.Fixed)
			for i, op := range sc.Ops {
				res := jsonedit.NewObj()
				var err error
				switch opString(t, op, "op") {
				case "catalog":
					var items []json.RawMessage
					if e := json.Unmarshal(op["entries"], &items); e != nil {
						t.Fatal(e)
					}
					rev := "catalog"
					if r, ok := op["revision"]; ok {
						rev = unmarshalStr(r)
					}
					var ids []string
					ids, err = l.RegisterCatalog(EntriesFromRaw(items), rev)
					if err == nil {
						_ = res.Set("ids", ids)
					}
				case "profile":
					var p ModelProfile
					p, err = ParseProfile(op["profile"])
					if err != nil {
						t.Fatalf("op %d: %v", i, err)
					}
					err = l.RegisterProfile(p, false)
				case "bind":
					rev, src := "", DefaultAliasSource
					if r, ok := op["revision"]; ok {
						rev = unmarshalStr(r)
					}
					if r, ok := op["source"]; ok {
						src = unmarshalStr(r)
					}
					err = l.BindAlias(AliasBinding{ScopeType: opString(t, op, "scope_type"), ScopeID: opString(t, op, "scope_id"),
						Alias: opString(t, op, "alias"), CanonicalTarget: opString(t, op, "target"), Revision: rev, Source: src})
				case "plan":
					var plan CallPlan
					plan, err = l.CallPlan(opString(t, op, "model"), opString(t, op, "surface"), opChain(t, op))
					if err == nil {
						_ = res.Set("plan", plan.Obj())
					}
				case "resolve":
					var ref ModelRef
					ref, err = l.Resolve(opString(t, op, "model"), opChain(t, op))
					if err == nil {
						_ = res.Set("ref", ref.Obj())
					}
				default:
					t.Fatalf("unknown op %s", op["op"])
				}
				if err != nil {
					if !IsValueError(err) {
						t.Fatalf("op %d: non-value error %v", i, err)
					}
					res = jsonedit.NewObj()
					_ = res.Set("err", err.Error())
				}
				if got, want := enc(t, res), normRaw(t, sc.Results[i]); got != want {
					t.Errorf("op %d (%s)\n got  %s\n want %s", i, op["op"], got, want)
				}
			}
			profiles := jsonedit.NewObj()
			for _, p := range l.Profiles() {
				_ = profiles.Set(p.CanonicalID, p.Obj())
			}
			if got, want := enc(t, profiles), normRaw(t, sc.Profiles); got != want {
				t.Errorf("final profiles differ\n got  %s\n want %s", got, want)
			}
		})
	}
}

func parseObjRaw(t *testing.T, raw json.RawMessage) *jsonedit.Obj {
	t.Helper()
	if string(raw) == "null" {
		return nil
	}
	o, err := jsonedit.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func floatArg(t *testing.T, raw json.RawMessage) float64 {
	t.Helper()
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func parseObservations(t *testing.T, raw json.RawMessage) []ContextObservation {
	t.Helper()
	var in []struct {
		Limits    map[string]int64 `json:"limits"`
		CheckedAt float64          `json:"checked_at"`
		ExpiresAt float64          `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	var out []ContextObservation
	for _, o := range in {
		out = append(out, ContextObservation{
			Limits:    ContextLimits{ContextWindow: o.Limits["context_window"], InputTokens: o.Limits["input_tokens"], MaxOutputTokens: o.Limits["max_output_tokens"]},
			CheckedAt: o.CheckedAt, ExpiresAt: o.ExpiresAt, Source: ObservationSourceError, Scope: ObservationScope,
		})
	}
	return out
}

func TestGolden_context_metadata(t *testing.T) {
	g := loadGolden(t)
	now := g.Fixed
	for _, c := range g.Ctx {
		var got *jsonedit.Obj
		switch c.Fn {
		case "annotate":
			got = AnnotateCatalog(parseObjRaw(t, c.Args[0]), unmarshalStr(c.Args[1]), floatArg(t, c.Args[2]), floatArg(t, c.Args[3]), unmarshalStr(c.Args[4]))
		case "context_metadata":
			got = ContextMetadata(parseObjRaw(t, c.Args[0]), now)
		case "discovery":
			got = DiscoveryLimits(parseObjRaw(t, c.Args[0]), now)
		case "merge":
			got = MergeContextMetadata(parseObjRaw(t, c.Args[0]), parseObjRaw(t, c.Args[1]), now)
		case "observed":
			got = MergeObservedContext(parseObjRaw(t, c.Args[0]), parseObservations(t, c.Args[1]), now)
		default:
			t.Fatalf("unknown fn %s", c.Fn)
		}
		if g, w := enc(t, got), normRaw(t, c.Out); g != w {
			t.Errorf("%s (%s)\n got  %s\n want %s", c.Name, c.Fn, g, w)
		}
	}
	if len(g.Ctx) < 30 {
		t.Fatal(fmt.Sprintf("only %d context vectors", len(g.Ctx)))
	}
}
