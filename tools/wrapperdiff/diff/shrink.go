// Parity: docs/architecture/CORE_V2_DESIGN.md:306 (section 5.5 delta-debug shrinker), 6.6 WP09 | enabling WP09, owns no contract IDs
package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// FailsFunc reports whether a (smaller) scenario still shows the difference.
// An error means "could not judge" and is treated as "does not fail", so the
// shrinker never accepts a reduction it could not verify.
type FailsFunc func(*scenario.Scenario) (bool, error)

// ShrinkStats describes a shrink run.
type ShrinkStats struct {
	Tried    int
	Accepted int
	Budget   bool // stopped because MaxTries was reached
}

// Shrink greedily applies one-step reductions (drop requests, events, probes,
// upstream steps, environment entries, headers, body members and array
// elements, shorten strings, lower numbers, clear chunking flags) while fails
// stays true, until a full pass accepts nothing or maxTries runs are spent. The
// result still fails and no single reduction of it fails (a local minimum).
func Shrink(sc *scenario.Scenario, fails FailsFunc, maxTries int) (*scenario.Scenario, ShrinkStats) {
	var st ShrinkStats
	cur := sc.Clone()
	for {
		accepted := false
		for _, cand := range reductions(cur) {
			if maxTries > 0 && st.Tried >= maxTries {
				st.Budget = true
				return finish(cur, sc), st
			}
			if cand.Validate() != nil {
				continue
			}
			st.Tried++
			ok, err := fails(cand)
			if err == nil && ok {
				cur = cand
				st.Accepted++
				accepted = true
				break
			}
		}
		if !accepted {
			return finish(cur, sc), st
		}
	}
}

func finish(cur, orig *scenario.Scenario) *scenario.Scenario {
	out := cur.Clone()
	if out.Hash() != orig.Hash() && !strings.HasSuffix(orig.ID, "-min") {
		out.ID = orig.ID + "-min"
	}
	return out
}

// reductions returns every one-step reduction of s, coarse first.
func reductions(s *scenario.Scenario) []*scenario.Scenario {
	var out []*scenario.Scenario
	add := func(f func(c *scenario.Scenario) bool) {
		c := s.Clone()
		if f(c) {
			out = append(out, c)
		}
	}
	// 1. drop whole requests (events are re-indexed)
	if len(s.Requests) > 1 {
		for i := range s.Requests {
			i := i
			add(func(c *scenario.Scenario) bool {
				c.Requests = append(c.Requests[:i:i], c.Requests[i+1:]...)
				var ev []scenario.Event
				for _, e := range c.Events {
					if e.After >= i {
						e.After--
					}
					ev = append(ev, e)
				}
				c.Events = ev
				return true
			})
		}
	}
	for i := range s.Events {
		i := i
		add(func(c *scenario.Scenario) bool { c.Events = append(c.Events[:i:i], c.Events[i+1:]...); return true })
	}
	for i := range s.Probes {
		i := i
		add(func(c *scenario.Scenario) bool { c.Probes = append(c.Probes[:i:i], c.Probes[i+1:]...); return true })
	}
	for i := range s.Upstream {
		i := i
		add(func(c *scenario.Scenario) bool {
			c.Upstream = append(c.Upstream[:i:i], c.Upstream[i+1:]...)
			return true
		})
	}
	if s.UpstreamPlan != "" {
		add(func(c *scenario.Scenario) bool { c.UpstreamPlan = ""; return true })
	}
	// 2. environment and keys
	for _, k := range sortedMapKeys(s.Env) {
		k := k
		add(func(c *scenario.Scenario) bool { delete(c.Env, k); return true })
	}
	for _, k := range sortedMapKeys(s.EnvFile) {
		k := k
		add(func(c *scenario.Scenario) bool { delete(c.EnvFile, k); return true })
	}
	if s.Keys > 1 {
		add(func(c *scenario.Scenario) bool { c.Keys = 1; return true })
		add(func(c *scenario.Scenario) bool { c.Keys--; return true })
	}
	if s.Isolate {
		add(func(c *scenario.Scenario) bool { c.Isolate = false; return true })
	}
	// 3. per request details
	for i, r := range s.Requests {
		i := i
		for _, k := range sortedMapKeys(r.Headers) {
			k := k
			add(func(c *scenario.Scenario) bool { delete(c.Requests[i].Headers, k); return true })
		}
		for j := range r.ExtraHeaders {
			j := j
			add(func(c *scenario.Scenario) bool {
				h := c.Requests[i].ExtraHeaders
				c.Requests[i].ExtraHeaders = append(h[:j:j], h[j+1:]...)
				return true
			})
		}
		if r.Chunk != 0 {
			add(func(c *scenario.Scenario) bool { c.Requests[i].Chunk = 0; return true })
		}
		if r.DeclareLength != nil {
			add(func(c *scenario.Scenario) bool { c.Requests[i].DeclareLength = nil; return true })
		}
		if r.AbortAfter != 0 {
			add(func(c *scenario.Scenario) bool {
				c.Requests[i].AbortAfter = 0
				c.Requests[i].AbortRST = false
				return true
			})
		}
		if r.SlowMs != 0 {
			add(func(c *scenario.Scenario) bool { c.Requests[i].SlowMs = 0; return true })
		}
		if r.WaitMs != 0 {
			add(func(c *scenario.Scenario) bool { c.Requests[i].WaitMs = 0; return true })
		}
		if len(r.JSON) > 0 || r.Body != "" || r.BodyB64 != "" {
			add(func(c *scenario.Scenario) bool {
				c.Requests[i].JSON, c.Requests[i].Body, c.Requests[i].BodyB64, c.Requests[i].Chunk = nil, "", "", 0
				return true
			})
		}
		if len(r.JSON) > 0 {
			for _, v := range shrinkJSON(r.JSON, 300) {
				v := v
				add(func(c *scenario.Scenario) bool { c.Requests[i].JSON = v; return true })
			}
		}
		if len(r.Body) > 1 {
			add(func(c *scenario.Scenario) bool {
				c.Requests[i].Body = c.Requests[i].Body[:len(c.Requests[i].Body)/2]
				return true
			})
		}
	}
	return out
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// shrinkJSON returns valid one-step reductions of a JSON document: members and
// elements removed, strings emptied or halved, numbers lowered to 0, booleans to
// false, nested values replaced by null. At most limit variants are produced.
func shrinkJSON(raw json.RawMessage, limit int) []json.RawMessage {
	v, err := parseJSON(raw)
	if err != nil {
		return nil
	}
	var out []json.RawMessage
	var walk func(node *jv, rebuild func(*jv) json.RawMessage)
	walk = func(node *jv, rebuild func(*jv) json.RawMessage) {
		if len(out) >= limit {
			return
		}
		emit := func(repl *jv) {
			if len(out) < limit {
				out = append(out, rebuild(repl))
			}
		}
		switch node.kind {
		case 'o':
			for i, k := range node.keys {
				i, k := i, k
				drop := &jv{kind: 'o', obj: map[string]*jv{}}
				for j, kk := range node.keys {
					if j != i {
						drop.keys = append(drop.keys, kk)
						drop.obj[kk] = node.obj[kk]
					}
				}
				emit(drop)
				walk(node.obj[k], func(c *jv) json.RawMessage {
					cp := &jv{kind: 'o', keys: node.keys, obj: map[string]*jv{}}
					for kk, vv := range node.obj {
						cp.obj[kk] = vv
					}
					cp.obj[k] = c
					return rebuild(cp)
				})
			}
		case 'a':
			for i := range node.arr {
				i := i
				drop := &jv{kind: 'a'}
				drop.arr = append(drop.arr, node.arr[:i]...)
				drop.arr = append(drop.arr, node.arr[i+1:]...)
				emit(drop)
				walk(node.arr[i], func(c *jv) json.RawMessage {
					cp := &jv{kind: 'a', arr: append([]*jv(nil), node.arr...)}
					cp.arr[i] = c
					return rebuild(cp)
				})
			}
		case 's':
			if node.str != "" {
				emit(&jv{kind: 's', str: ""})
			}
			if len(node.str) > 3 {
				emit(&jv{kind: 's', str: node.str[:len(node.str)/2]})
			}
		case 'n':
			if node.str != "0" {
				emit(&jv{kind: 'n', str: "0"})
			}
		case 'b':
			if node.str != "false" {
				emit(&jv{kind: 'b', str: "false"})
			}
		}
		if node.kind != 'z' && (node.kind == 'o' || node.kind == 'a') {
			emit(&jv{kind: 'z', str: "null"})
		}
	}
	walk(v, func(n *jv) json.RawMessage { return json.RawMessage(n.render(false)) })
	// drop variants identical to the input and duplicates
	seen := map[string]bool{string(compact(raw)): true}
	res := out[:0]
	for _, o := range out {
		k := string(compact(o))
		if seen[k] {
			continue
		}
		seen[k] = true
		res = append(res, o)
	}
	return res
}

func compact(raw []byte) []byte {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return raw
	}
	return b.Bytes()
}

// Describe summarises a shrunk scenario for reports.
func Describe(s *scenario.Scenario) string {
	n := 0
	for _, r := range s.Requests {
		n += len(r.JSON) + len(r.Body)
	}
	return fmt.Sprintf("%s: %d request(s), %d env, %d upstream step(s), %d body bytes", s.ID, len(s.Requests), len(s.Env)+len(s.EnvFile), len(s.Upstream), n)
}
