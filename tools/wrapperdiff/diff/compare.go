// Parity: docs/architecture/CORE_V2_DESIGN.md:295 (section 5.4 comparison levels L0-L4) | enabling WP09, owns no contract IDs
package diff

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

// defaultHeaders is the L0 response header allow-list (case-insensitive).
var defaultHeaders = []string{
	"content-type", "retry-after", "allow", "www-authenticate", "cache-control", "x-accel-buffering",
	"access-control-allow-origin", "access-control-allow-methods", "access-control-allow-headers",
	"access-control-allow-credentials", "access-control-max-age", "access-control-expose-headers",
	"vary", "location", "x-request-id", "x-process-time",
}

// defaultUpHeaders is the L4 upstream request header allow-list.
var defaultUpHeaders = []string{"content-type", "accept", "anthropic-version", "anthropic-beta", "openai-beta"}

// volatileHeaders differ on every response; only their presence is compared.
var volatileHeaders = map[string]bool{"x-request-id": true, "x-process-time": true, "date": true, "server": true}

const maxDiffsPerResp = 24

// Compare returns every difference between the reference observation a and the
// candidate observation b for scenario sc, at levels L0-L4 (design 5.4) plus the
// secret-leak invariant O2 on the candidate.
func Compare(sc *scenario.Scenario, a, b *Observation) []Diff {
	var out []Diff
	cfg := sc.Compare
	nc := newNorm(sc)
	// design 5.4 L3: a native-sse scenario compares the streamed bytes exactly
	// (CRLF, comment frames and framing included), not only the parsed frames.
	nc.nativeSSE = hasTag(sc, "native-sse")
	if len(a.Responses) != len(b.Responses) {
		out = append(out, Diff{Level: "L0", Where: "responses", Field: "count", A: strconv.Itoa(len(a.Responses)), B: strconv.Itoa(len(b.Responses))})
	}
	n := minInt(len(a.Responses), len(b.Responses))
	for i := 0; i < n; i++ {
		out = append(out, compareResp(fmt.Sprintf("response[%d:%s]", i, label(a.Responses[i], sc, i)), &cfg, &nc, a.Responses[i], b.Responses[i])...)
	}
	if len(a.Probes) != len(b.Probes) {
		out = append(out, Diff{Level: "L4", Where: "probes", Field: "count", A: strconv.Itoa(len(a.Probes)), B: strconv.Itoa(len(b.Probes))})
	}
	for i := 0; i < minInt(len(a.Probes), len(b.Probes)); i++ {
		p := ""
		if i < len(sc.Probes) {
			p = sc.Probes[i]
		}
		ds := compareResp("probe["+p+"]", &cfg, &nc, a.Probes[i], b.Probes[i])
		for j := range ds {
			ds[j].Level = "L4"
		}
		out = append(out, ds...)
	}
	if !cfg.NoUpstream {
		out = append(out, compareUpstream(sc, &cfg, &nc, a.Upstream, b.Upstream)...)
	}
	for _, l := range b.Leaks {
		out = append(out, Diff{Level: "O2", Where: "candidate", Field: "secret-leak", A: "", B: l})
	}
	return out
}

func label(r Resp, sc *scenario.Scenario, i int) string {
	if r.Name != "" {
		return r.Name
	}
	if i < len(sc.Requests) {
		return sc.Requests[i].Path
	}
	return ""
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func headerValue(h map[string][]string, name string) string {
	return strings.Join(h[name], ", ")
}

func normHeaderValue(name, v string) string {
	if volatileHeaders[name] {
		if v == "" {
			return "<absent>"
		}
		return "<present>"
	}
	if name == "content-type" {
		v = strings.ToLower(v)
		v = strings.ReplaceAll(v, "; ", ";")
	}
	return v
}

func headerSet(allow []string, a, b map[string][]string) []string {
	if len(allow) == 0 {
		allow = defaultHeaders
	}
	set := map[string]bool{}
	for _, n := range allow {
		if n == "*" {
			for k := range a {
				set[k] = true
			}
			for k := range b {
				set[k] = true
			}
			continue
		}
		set[strings.ToLower(n)] = true
	}
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func compareResp(where string, cfg *scenario.Compare, nc *normCfg, a, b Resp) []Diff {
	var out []Diff
	add := func(level, field, x, y string) {
		out = append(out, Diff{Level: level, Where: where, Field: field, A: clip(x), B: clip(y)})
	}
	if (a.Error != "") != (b.Error != "") {
		add("L0", "transport", orNone(a.Error), orNone(b.Error))
		return out
	}
	if a.Error != "" {
		return out
	}
	if a.Status != b.Status {
		add("L0", "status", strconv.Itoa(a.Status), strconv.Itoa(b.Status))
	}
	for _, n := range headerSet(cfg.Headers, a.Header, b.Header) {
		x := normHeaderValue(n, headerValue(a.Header, n))
		y := normHeaderValue(n, headerValue(b.Header, n))
		if x != y {
			add("L0", "header:"+n, orAbsent(x), orAbsent(y))
		}
	}
	if (a.Truncated != "") != (b.Truncated != "") {
		add("L0", "truncated", orNone(a.Truncated), orNone(b.Truncated))
	}
	if a.Aborted != b.Aborted {
		add("L0", "aborted", strconv.FormatBool(a.Aborted), strconv.FormatBool(b.Aborted))
	}
	out = append(out, compareBody(where, cfg, nc, a, b)...)
	return out
}

// exactSSE reports whether a pair of responses is a clean native SSE stream
// that L3 compares byte for byte: the scenario carries the native-sse tag, both
// sides answered 200 with an event stream and neither stream was cut short.
func exactSSE(nc *normCfg, a, b Resp) bool {
	if !nc.nativeSSE {
		return false
	}
	for _, r := range []Resp{a, b} {
		if r.Status != 200 || !isSSE(r) || r.Truncated != "" || r.Aborted {
			return false
		}
	}
	return true
}

func orNone(s string) string {
	if s == "" {
		return "<none>"
	}
	return s
}

func orAbsent(s string) string {
	if s == "" {
		return "<absent>"
	}
	return s
}

func isSSE(r Resp) bool {
	return strings.Contains(strings.ToLower(headerValue(r.Header, "content-type")), "text/event-stream")
}

func compareBody(where string, cfg *scenario.Compare, nc *normCfg, a, b Resp) []Diff {
	var out []Diff
	if cfg.ByteExact || exactSSE(nc, a, b) {
		if !bytes.Equal(a.Body, b.Body) {
			i := firstDiff(a.Body, b.Body)
			out = append(out, Diff{Level: "L3", Where: where, Field: "body@" + strconv.Itoa(i),
				A: clip(window(a.Body, i)), B: clip(window(b.Body, i))})
		}
		return out
	}
	if isSSE(a) || isSSE(b) {
		return compareFrames(where, cfg, nc, a.Body, b.Body)
	}
	ja, ea := parseJSON(a.Body)
	jb, eb := parseJSON(b.Body)
	switch {
	case ea == nil && eb == nil:
		normalise(ja, nil, nc)
		normalise(jb, nil, nc)
		jdiff(&out, "L1", where, "body$", ja, jb, cfg.KeyOrder, maxDiffsPerResp)
	case (ea == nil) != (eb == nil):
		out = append(out, Diff{Level: "L1", Where: where, Field: "body#json", A: clip(string(a.Body)), B: clip(string(b.Body))})
	default:
		if !bytes.Equal(a.Body, b.Body) {
			i := firstDiff(a.Body, b.Body)
			out = append(out, Diff{Level: "L1", Where: where, Field: "body@" + strconv.Itoa(i),
				A: clip(window(a.Body, i)), B: clip(window(b.Body, i))})
		}
	}
	return out
}

func firstDiff(a, b []byte) int {
	n := minInt(len(a), len(b))
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}

func window(b []byte, i int) string {
	lo := i - 20
	if lo < 0 {
		lo = 0
	}
	hi := i + 60
	if hi > len(b) {
		hi = len(b)
	}
	if lo > hi {
		lo = hi
	}
	return strconv.Quote(string(b[lo:hi]))
}

// ---- SSE ----

// Frame is one parsed server-sent event (a comment frame has only Comment).
type Frame struct {
	Event, ID, Retry string
	Data             string
	HasData          bool
	Comment          string
	IsComment        bool
}

// ParseFrames splits an SSE body at blank lines (LF, CRLF and CR line ends).
// An unterminated tail becomes a final frame.
func ParseFrames(body []byte) []Frame {
	s := strings.ReplaceAll(string(body), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var frames []Frame
	for _, block := range strings.Split(s, "\n\n") {
		block = strings.Trim(block, "\n")
		if block == "" {
			continue
		}
		var f Frame
		var data []string
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, ":"):
				f.IsComment = true
				f.Comment = strings.TrimPrefix(line, ":")
			case line == "":
			default:
				name, val := line, ""
				if i := strings.IndexByte(line, ':'); i >= 0 {
					name, val = line[:i], strings.TrimPrefix(line[i+1:], " ")
				}
				switch name {
				case "event":
					f.Event = val
				case "id":
					f.ID = val
				case "retry":
					f.Retry = val
				case "data":
					f.HasData = true
					data = append(data, val)
				default:
					data = append(data, "?"+line)
					f.HasData = true
				}
			}
		}
		f.Data = strings.Join(data, "\n")
		if f.IsComment && !f.HasData && f.Event == "" {
			// pure comment frame
		} else {
			f.IsComment = false
		}
		frames = append(frames, f)
	}
	return frames
}

func compareFrames(where string, cfg *scenario.Compare, nc *normCfg, a, b []byte) []Diff {
	fa, fb := filterFrames(ParseFrames(a), cfg.Comments), filterFrames(ParseFrames(b), cfg.Comments)
	var out []Diff
	add := func(f, x, y string) {
		if len(out) < maxDiffsPerResp {
			out = append(out, Diff{Level: "L2", Where: where, Field: f, A: clip(x), B: clip(y)})
		}
	}
	if len(fa) != len(fb) {
		add("frames#len", strconv.Itoa(len(fa)), strconv.Itoa(len(fb)))
	}
	for i := 0; i < minInt(len(fa), len(fb)); i++ {
		x, y := fa[i], fb[i]
		p := fmt.Sprintf("frame[%d]", i)
		if x.IsComment != y.IsComment || x.Comment != y.Comment {
			add(p+".comment", x.Comment, y.Comment)
		}
		if x.Event != y.Event {
			add(p+".event", orNone(x.Event), orNone(y.Event))
		}
		if x.ID != y.ID {
			add(p+".id", x.ID, y.ID)
		}
		if x.Retry != y.Retry {
			add(p+".retry", x.Retry, y.Retry)
		}
		ja, ea := parseJSON([]byte(x.Data))
		jb, eb := parseJSON([]byte(y.Data))
		if ea == nil && eb == nil {
			normalise(ja, nil, nc)
			normalise(jb, nil, nc)
			jdiff(&out, "L2", where, p+".data$", ja, jb, cfg.KeyOrder, maxDiffsPerResp)
		} else if x.Data != y.Data {
			add(p+".data", x.Data, y.Data)
		}
	}
	return out
}

func filterFrames(in []Frame, comments bool) []Frame {
	if comments {
		return in
	}
	out := in[:0:0]
	for _, f := range in {
		if f.IsComment {
			continue
		}
		out = append(out, f)
	}
	return out
}

// ---- L4 upstream side effects ----

func compareUpstream(sc *scenario.Scenario, cfg *scenario.Compare, nc *normCfg, a, b []Up) []Diff {
	var out []Diff
	if len(a) != len(b) {
		out = append(out, Diff{Level: "L4", Where: "upstream", Field: "count", A: strconv.Itoa(len(a)), B: strconv.Itoa(len(b))})
	}
	aborting := false
	for _, r := range sc.Requests {
		if r.AbortAfter > 0 {
			aborting = true
		}
	}
	req := nc.request()
	allow := cfg.UpHeaders
	if len(allow) == 0 {
		allow = defaultUpHeaders
	}
	for i := 0; i < minInt(len(a), len(b)); i++ {
		x, y := a[i], b[i]
		where := fmt.Sprintf("upstream[%d]", i)
		add := func(f, p, q string) {
			out = append(out, Diff{Level: "L4", Where: where, Field: f, A: clip(p), B: clip(q)})
		}
		if x.Method != y.Method {
			add("method", x.Method, y.Method)
		}
		if x.Path != y.Path {
			add("path", x.Path, y.Path)
		}
		if x.Query != y.Query {
			add("query", x.Query, y.Query)
		}
		if x.Key != y.Key {
			add("key", orNone(x.Key), orNone(y.Key))
		}
		if aborting && x.ClientGone != y.ClientGone {
			add("client_gone", strconv.FormatBool(x.ClientGone), strconv.FormatBool(y.ClientGone))
		}
		for _, n := range headerSet(allow, x.Header, y.Header) {
			p, q := normHeaderValue(n, headerValue(x.Header, n)), normHeaderValue(n, headerValue(y.Header, n))
			if p != q {
				add("header:"+n, orAbsent(p), orAbsent(q))
			}
		}
		if cfg.ByteExact {
			if !bytes.Equal(x.Body, y.Body) {
				k := firstDiff(x.Body, y.Body)
				add("body@"+strconv.Itoa(k), window(x.Body, k), window(y.Body, k))
			}
			continue
		}
		ja, ea := parseJSON(x.Body)
		jb, eb := parseJSON(y.Body)
		switch {
		case ea == nil && eb == nil:
			normalise(ja, nil, &req)
			normalise(jb, nil, &req)
			jdiff(&out, "L4", where, "body$", ja, jb, cfg.KeyOrder, len(out)+maxDiffsPerResp)
		case !bytes.Equal(x.Body, y.Body):
			add("body", string(x.Body), string(y.Body))
		}
	}
	return out
}
