// Parity: docs/architecture/CORE_V2_DESIGN.md:295, 491 (section 5.4 levels L0-L4, allowed diffs, results, shrinker) | enabling WP09, owns no contract IDs
package diff

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
	"github.com/smahud/wrappers-go/tools/wrapperdiff/scenario"
)

func sc(t *testing.T, body string) *scenario.Scenario {
	t.Helper()
	s, err := scenario.Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func base(t *testing.T) *scenario.Scenario {
	return sc(t, `{"id":"base","service":"nous","contracts":["AUTH-006","KEYPOOL-022"],"keys":2,"requests":[{"name":"r","path":"/v1/chat/completions"}]}`)
}

func jresp(status int, body string) Resp {
	return Resp{Status: status, Header: map[string][]string{"content-type": {"application/json"}}, Body: Blob(body)}
}

func obs(rs ...Resp) *Observation { return &Observation{Responses: rs} }

func levels(ds []Diff) string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Level+":"+d.Field)
	}
	return strings.Join(out, " ")
}

func TestIdenticalObservationsHaveNoDiffs(t *testing.T) {
	a := obs(jresp(200, `{"a":1,"b":[1,2]}`))
	b := obs(jresp(200, `{"a":1,"b":[1,2]}`))
	if ds := Compare(base(t), a, b); len(ds) != 0 {
		t.Fatalf("%v", ds)
	}
}

func TestL0StatusHeadersAndTransport(t *testing.T) {
	s := base(t)
	if got := levels(Compare(s, obs(jresp(200, `{}`)), obs(jresp(201, `{}`)))); got != "L0:status" {
		t.Fatalf("status: %s", got)
	}
	x, y := jresp(200, `{}`), jresp(200, `{}`)
	y.Header = map[string][]string{"content-type": {"application/json"}, "retry-after": {"30"}}
	if got := levels(Compare(s, obs(x), obs(y))); got != "L0:header:retry-after" {
		t.Fatalf("header: %s", got)
	}
	// header names are lower case, content type is normalised, volatile headers only by presence
	x.Header = map[string][]string{"content-type": {"Application/JSON; charset=UTF-8"}, "x-request-id": {"a"}, "x-process-time": {"1ms"}}
	y.Header = map[string][]string{"content-type": {"application/json;charset=utf-8"}, "x-request-id": {"b"}, "x-process-time": {"9ms"}}
	if ds := Compare(s, obs(x), obs(y)); len(ds) != 0 {
		t.Fatalf("normalised headers must match: %v", ds)
	}
	y.Header["x-request-id"] = nil
	if got := levels(Compare(s, obs(x), obs(y))); got != "L0:header:x-request-id" {
		t.Fatalf("presence of a volatile header: %s", got)
	}
	// a header outside the allow-list is ignored until the scenario asks for it
	x.Header = map[string][]string{"x-wrapper-model": {"a"}}
	y.Header = map[string][]string{"x-wrapper-model": {"b"}}
	if ds := Compare(s, obs(x), obs(y)); len(ds) != 0 {
		t.Fatalf("%v", ds)
	}
	s.Compare.Headers = []string{"*"}
	if got := levels(Compare(s, obs(x), obs(y))); got != "L0:header:x-wrapper-model" {
		t.Fatalf("%s", got)
	}
	if got := levels(Compare(s, obs(Resp{Error: "refused"}), obs(jresp(200, `{}`)))); got != "L0:transport" {
		t.Fatalf("%s", got)
	}
	tr := jresp(200, `{}`)
	tr.Truncated = "unexpected EOF"
	if got := levels(Compare(s, obs(jresp(200, `{}`)), obs(tr))); got != "L0:truncated" {
		t.Fatalf("%s", got)
	}
	if got := levels(Compare(s, obs(jresp(200, `{}`), jresp(200, `{}`)), obs(jresp(200, `{}`)))); !strings.Contains(got, "L0:count") {
		t.Fatalf("%s", got)
	}
}

func TestL1JSONSemanticNormalisers(t *testing.T) {
	s := base(t)
	cases := []struct{ a, b string }{
		{`{"x":1.0}`, `{"x":1.00}`},
		{`{"x":1e3}`, `{"x":1000.0}`},
		{`{"x":-0}`, `{"x":0}`},
		{`{"a":1,"b":2}`, `{"b":2,"a":1}`}, // key order is not compared by default
		{`{"id":"chatcmpl-abc123def","created":1700000000}`, `{"id":"chatcmpl-zzz999yyy","created":1700000999}`},
		{`{"id":"msg_01AbCdEfGh"}`, `{"id":"msg_99ZyXwVuTs"}`},
		{`{"t":"5d1e3b88-0000-4000-8000-123456789abc"}`, `{"t":"11111111-2222-4333-8444-555555555555"}`},
		{`{"h":"0123456789abcdef0123456789abcdef"}`, `{"h":"fedcba9876543210fedcba9876543210"}`},
		{`{"k":"aé"}`, `{"k":"aé"}`},
		{`{"x":1,"x":2}`, `{"x":2}`}, // Python json.loads: the last duplicate wins
		{`{"big":12345678901234567890123}`, `{"big":12345678901234567890123}`},
	}
	for _, c := range cases {
		if ds := Compare(s, obs(jresp(200, c.a)), obs(jresp(200, c.b))); len(ds) != 0 {
			t.Errorf("%s vs %s must be equal: %v", c.a, c.b, ds)
		}
	}
	unequal := []struct{ a, b, field string }{
		{`{"x":1}`, `{"x":2}`, "body$.x"},
		{`{"x":1.0}`, `{"x":1}`, "body$.x"}, // the int and float spellings are distinct on the wire
		{`{"top_p":1.0}`, `{"top_p":1}`, "body$.top_p"},
		{`{"x":1e3}`, `{"x":1000}`, "body$.x"},
		{`{"x":1.5}`, `{"x":1.25}`, "body$.x"},
		{`{"x":"a"}`, `{"x":"b"}`, "body$.x"},
		{`{"x":1}`, `{"y":1}`, "body$.x"},
		{`{"x":[1,2]}`, `{"x":[1,2,3]}`, "body$.x#len"},
		{`{"x":null}`, `{"x":0}`, "body$.x"},
		{`{"big":12345678901234567890123}`, `{"big":12345678901234567890124}`, "body$.big"},
		{`{"x":"msg_"}`, `{"x":"msg_a"}`, "body$.x"}, // too short to be an id: compared literally
	}
	for _, c := range unequal {
		ds := Compare(s, obs(jresp(200, c.a)), obs(jresp(200, c.b)))
		if len(ds) == 0 {
			t.Errorf("%s vs %s must differ", c.a, c.b)
		}
	}
	ds := Compare(s, obs(jresp(200, `{"a":{"b":[{"c":1}]}}`)), obs(jresp(200, `{"a":{"b":[{"c":2}]}}`)))
	if len(ds) != 1 || ds[0].Field != "body$.a.b[0].c" || ds[0].Level != "L1" {
		t.Fatalf("path reporting: %v", ds)
	}
	// non-JSON against JSON, and plain text bodies
	if got := levels(Compare(s, obs(jresp(200, `{}`)), obs(jresp(200, `oops`)))); got != "L1:body#json" {
		t.Fatalf("%s", got)
	}
	if got := levels(Compare(s, obs(jresp(200, `hello`)), obs(jresp(200, `help`)))); !strings.HasPrefix(got, "L1:body@") {
		t.Fatalf("%s", got)
	}
}

func TestKeyOrderIgnorePathsAndTimeKeys(t *testing.T) {
	s := base(t)
	a, b := obs(jresp(200, `{"a":1,"b":2}`)), obs(jresp(200, `{"b":2,"a":1}`))
	s.Compare.KeyOrder = true
	if got := levels(Compare(s, a, b)); got != "L1:body$#key-order" {
		t.Fatalf("%s", got)
	}
	s.Compare.KeyOrder = false
	s.Compare.IgnorePaths = []string{"$.pid", "$..source_root", "$.items[*].n"}
	x := obs(jresp(200, `{"pid":1,"deep":{"source_root":"/a"},"items":[{"n":1,"k":1},{"n":2,"k":2}],"uptime":5,"timestamp":"t1"}`))
	y := obs(jresp(200, `{"pid":99,"deep":{"source_root":"/b"},"items":[{"n":7,"k":1},{"n":8,"k":2}],"uptime":900,"timestamp":"t2"}`))
	if ds := Compare(s, x, y); len(ds) != 0 {
		t.Fatalf("ignored paths and default clock keys must not differ: %v", ds)
	}
	z := obs(jresp(200, `{"pid":99,"deep":{"source_root":"/b"},"items":[{"n":7,"k":9},{"n":8,"k":2}]}`))
	if ds := Compare(s, x, z); len(ds) == 0 {
		t.Fatal("a real difference next to ignored members must still be reported")
	}
}

func sse(body string) Resp {
	return Resp{Status: 200, Header: map[string][]string{"content-type": {"text/event-stream"}}, Body: Blob(body)}
}

func TestL2SSEFrames(t *testing.T) {
	s := base(t)
	f1 := "data: {\"id\":\"chatcmpl-aaaaaaaa\",\"n\":1}\n\ndata: [DONE]\n\n"
	// different framing of the same frames: CRLF, comments, "data:" without a space
	f2 := ": heartbeat\r\n\r\ndata:{\"id\":\"chatcmpl-bbbbbbbb\",\"n\":1}\r\n\r\n: another\r\n\r\ndata: [DONE]\r\n\r\n"
	if ds := Compare(s, obs(sse(f1)), obs(sse(f2))); len(ds) != 0 {
		t.Fatalf("%v", ds)
	}
	s.Compare.Comments = true
	if ds := Compare(s, obs(sse(f1)), obs(sse(f2))); len(ds) == 0 {
		t.Fatal("comments are compared when the scenario asks for it")
	}
	s.Compare.Comments = false
	if got := levels(Compare(s, obs(sse(f1)), obs(sse("data: {\"n\":1}\n\n")))); !strings.Contains(got, "L2:frames#len") {
		t.Fatalf("a missing terminal frame: %s", got)
	}
	if got := levels(Compare(s, obs(sse("event: a\ndata: {}\n\n")), obs(sse("event: b\ndata: {}\n\n")))); got != "L2:frame[0].event" {
		t.Fatalf("%s", got)
	}
	if got := levels(Compare(s, obs(sse("data: {\"n\":1}\n\n")), obs(sse("data: {\"n\":2}\n\n")))); got != "L2:frame[0].data$.n" {
		t.Fatalf("%s", got)
	}
	if got := levels(Compare(s, obs(sse("id: 1\ndata: x\n\n")), obs(sse("id: 2\ndata: x\n\n")))); got != "L2:frame[0].id" {
		t.Fatalf("%s", got)
	}
	if got := levels(Compare(s, obs(sse("data: [DONE]\n\n")), obs(sse("data: [done]\n\n")))); got != "L2:frame[0].data" {
		t.Fatalf("%s", got)
	}
}

func TestL3ByteExact(t *testing.T) {
	s := base(t)
	s.Compare.ByteExact = true
	a, b := sse("data: {\"a\":1}\n\n"), sse("data: {\"a\":1}\r\n\r\n")
	ds := Compare(s, obs(a), obs(b))
	if len(ds) != 1 || ds[0].Level != "L3" {
		t.Fatalf("byte exactness must see CRLF vs LF: %v", ds)
	}
	if ds := Compare(s, obs(a), obs(a)); len(ds) != 0 {
		t.Fatal(ds)
	}
	x, y := jresp(200, `{"a":1}`), jresp(200, `{"a": 1}`)
	if got := levels(Compare(s, obs(x), obs(y))); !strings.HasPrefix(got, "L3:body@") {
		t.Fatalf("spacing is a byte difference: %s", got)
	}
}

func TestParseFrames(t *testing.T) {
	fr := ParseFrames([]byte(": hb\n\nevent: e\nid: 7\nretry: 5\ndata: a\ndata: b\n\ndata: tail"))
	if len(fr) != 3 || !fr[0].IsComment || fr[1].Event != "e" || fr[1].ID != "7" || fr[1].Retry != "5" || fr[1].Data != "a\nb" || fr[2].Data != "tail" {
		t.Fatalf("%+v", fr)
	}
	if len(ParseFrames(nil)) != 0 {
		t.Fatal("empty body has no frames")
	}
	cr := ParseFrames([]byte("data: 1\r\r"))
	if len(cr) != 1 || cr[0].Data != "1" {
		t.Fatalf("CR line ends: %+v", cr)
	}
}

func up(path, key, body string) Up {
	return Up{Seq: 1, Method: "POST", Path: path, Key: key, Body: Blob(body), Header: map[string][]string{"content-type": {"application/json"}}}
}

func TestL4UpstreamAndProbes(t *testing.T) {
	s := base(t)
	r := jresp(200, `{}`)
	a := &Observation{Responses: []Resp{r}, Upstream: []Up{up("/v1/chat/completions", "k1", `{"model":"m","stream":true}`)}}
	b := &Observation{Responses: []Resp{r}, Upstream: []Up{up("/v1/chat/completions", "k1", `{"stream":true,"model":"m"}`)}}
	if ds := Compare(s, a, b); len(ds) != 0 {
		t.Fatalf("%v", ds)
	}
	b.Upstream[0].Key = "k2"
	b.Upstream[0].Body = Blob(`{"model":"m"}`)
	b.Upstream[0].Header = map[string][]string{"content-type": {"text/plain"}, "accept": {"*/*"}}
	got := levels(Compare(s, a, b))
	for _, want := range []string{"L4:key", "L4:header:content-type", "L4:header:accept", "L4:body$.stream"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	b.Upstream = append(b.Upstream, up("/x", "k1", `{}`))
	if got := levels(Compare(s, a, b)); !strings.Contains(got, "L4:count") {
		t.Fatalf("%s", got)
	}
	s.Compare.NoUpstream = true
	if ds := Compare(s, a, b); len(ds) != 0 {
		t.Fatal("no_upstream skips L4")
	}
	// probes compare as L4 and respect ignore paths
	s2 := sc(t, `{"id":"p","service":"nous","probes":["/health"],"requests":[{"path":"/x"}],"compare":{"ignore_paths":["$.uptime_s"],"no_upstream":true}}`)
	pa := &Observation{Responses: []Resp{r}, Probes: []Resp{jresp(200, `{"in_flight":0,"uptime_s":1}`)}}
	pb := &Observation{Responses: []Resp{r}, Probes: []Resp{jresp(200, `{"in_flight":1,"uptime_s":2}`)}}
	ds := Compare(s2, pa, pb)
	if len(ds) != 1 || ds[0].Level != "L4" || ds[0].Field != "body$.in_flight" || !strings.HasPrefix(ds[0].Where, "probe[/health]") {
		t.Fatalf("%v", ds)
	}
	// client_gone is compared only when a request aborts
	a.Upstream[0].ClientGone = true
	b = &Observation{Responses: []Resp{r}, Upstream: []Up{up("/v1/chat/completions", "k1", `{"model":"m","stream":true}`)}}
	if ds := Compare(base(t), a, b); len(ds) != 0 {
		t.Fatalf("%v", ds)
	}
	ab := sc(t, `{"id":"ab","service":"nous","requests":[{"path":"/x","abort_after":10}]}`)
	if got := levels(Compare(ab, a, b)); got != "L4:client_gone" {
		t.Fatalf("%s", got)
	}
}

func TestSecretLeakIsAnInvariantViolationOfTheCandidate(t *testing.T) {
	a, b := obs(jresp(200, `{}`)), obs(jresp(200, `{}`))
	b.Leaks = []string{"response[0] body: credential fak*** (raw)"}
	ds := Compare(base(t), a, b)
	if len(ds) != 1 || ds[0].Level != "O2" || ds[0].Field != "secret-leak" {
		t.Fatalf("%v", ds)
	}
}

func TestPathMatchAndCanonNumber(t *testing.T) {
	yes := [][2]string{{"$.a.b", "a.b"}, {"$..pid", "x.y.pid"}, {"$..pid", "pid"}, {"$.a[*].id", "a.[].id"}, {"$.a.*", "a.z"}, {"$", ""}}
	for _, c := range yes {
		var segs []string
		if c[1] != "" {
			segs = strings.Split(c[1], ".")
		}
		if !pathMatch(c[0], segs) {
			t.Errorf("%s must match %s", c[0], c[1])
		}
	}
	no := [][2]string{{"$.a.b", "a"}, {"$.a.b", "a.b.c"}, {"$.a[*].id", "a.id"}, {"$.pid", "x.pid"}}
	for _, c := range no {
		if pathMatch(c[0], strings.Split(c[1], ".")) {
			t.Errorf("%s must not match %s", c[0], c[1])
		}
	}
	for in, want := range map[string]string{"1": "1", "1.0": "1.0", "1.00": "1.0", "1e0": "1.0", "1E2": "100.0", "100": "100", "0.5": "0.5", "-0": "0", "-0.0": "-0.0", "123456789012345678901234567890": "123456789012345678901234567890", "1e400": "1e400", "2.50": "2.5"} {
		if got := canonNumber(in); got != want {
			t.Errorf("canonNumber(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestBlobRoundTrip(t *testing.T) {
	type w struct {
		B Blob `json:"b"`
	}
	for _, in := range []Blob{Blob("plain text é"), Blob([]byte{0xff, 0xfe, 0x00, 'a'}), nil} {
		raw, err := json.Marshal(w{in})
		if err != nil {
			t.Fatal(err)
		}
		var out w
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if string(out.B) != string(in) {
			t.Fatalf("round trip %q -> %s -> %q", in, raw, out.B)
		}
	}
}

// ---- allowed diffs ----

const allowedYAML = `# allowed diffs
allowed:
  - id: AUTH-006
    scenario: "ba*"
    level: L0
    field: "header:x-request-id"   # trailing comment
    justification: "Go emits a request id on 401, Python does not (documented keep-vs-improve)"
    approval: "owner-approved: resolution Q7"
  - id: KEYPOOL-022
    field: body$.choices[*]
    justification: 'single quoted: yes'
    approval: ref-12
`

func TestAllowedYAMLParseAndMatch(t *testing.T) {
	al, err := ParseAllowed(strings.NewReader(allowedYAML))
	if err != nil {
		t.Fatal(err)
	}
	if len(al.Entries) != 2 || al.Entries[0].Field != "header:x-request-id" || al.Entries[1].Justification != "single quoted: yes" || al.Entries[1].Approval != "ref-12" {
		t.Fatalf("%+v", al.Entries)
	}
	s := base(t)
	d := Diff{Level: "L0", Field: "header:x-request-id"}
	if al.Match(s, d) == nil {
		t.Fatal("must match")
	}
	for _, other := range []Diff{{Level: "L1", Field: "header:x-request-id"}, {Level: "L0", Field: "header:retry-after"}} {
		if e := al.Match(s, other); e != nil && e.ID == "AUTH-006" {
			t.Fatalf("must not match %v", other)
		}
	}
	// an entry for a contract the scenario does not touch never applies
	s2 := sc(t, `{"id":"base2","service":"nous","contracts":["HOT-001"],"requests":[{"path":"/x"}]}`)
	if al.Match(s2, d) != nil {
		t.Fatal("contract id must be among the scenario's")
	}
	// scenario glob
	s3 := sc(t, `{"id":"zzz","service":"nous","contracts":["AUTH-006"],"requests":[{"path":"/x"}]}`)
	if al.Match(s3, d) != nil {
		t.Fatal("scenario glob")
	}
	failing, allowed := al.Split(s, []Diff{d, {Level: "L0", Field: "status"}})
	if len(failing) != 1 || failing[0].Field != "status" || len(allowed) != 1 || allowed[0].ID != "AUTH-006" || allowed[0].Approval == "" {
		t.Fatalf("%v %v", failing, allowed)
	}
	var nilList *AllowList
	if nilList.Match(s, d) != nil {
		t.Fatal("nil list allows nothing")
	}
}

func TestAllowedYAMLRejects(t *testing.T) {
	cases := map[string]string{
		"no justification": "allowed:\n  - id: AUTH-006\n    field: f\n    approval: x\n",
		"no approval":      "allowed:\n  - id: AUTH-006\n    field: f\n    justification: y\n",
		"no field":         "allowed:\n  - id: AUTH-006\n    justification: y\n    approval: x\n",
		"bad id":           "allowed:\n  - id: auth\n    justification: y\n    approval: x\n",
		"unknown key":      "allowed:\n  - id: AUTH-006\n    field: f\n    justification: y\n    approval: x\n    bogus: 1\n",
		"bad level":        "allowed:\n  - id: AUTH-006\n    field: f\n    level: L9\n    justification: y\n    approval: x\n",
		"tab":              "allowed:\n\t- id: AUTH-006\n",
		"no header":        "- id: AUTH-006\n",
		"empty file":       "# only a comment\n",
		"flow list":        "allowed:\n  - id: [a]\n",
		"stray top level":  "allowed:\nother: 1\n",
		"key outside":      "allowed:\n    id: AUTH-006\n",
		"unterminated":     "allowed:\n  - id: \"AUTH-006\n",
	}
	for name, y := range cases {
		if _, err := ParseAllowed(strings.NewReader(y)); err == nil {
			t.Errorf("%s: must be rejected", name)
		}
	}
	if al, err := ParseAllowed(strings.NewReader("allowed: []\n")); err != nil || len(al.Entries) != 0 {
		t.Fatalf("empty list: %v %v", al, err)
	}
	if al, err := LoadAllowed(filepath.Join(t.TempDir(), "missing.yaml")); err != nil || len(al.Entries) != 0 {
		t.Fatalf("a missing file is an empty list: %v %v", al, err)
	}
}

func TestRepositoryAllowedDiffsFileIsValid(t *testing.T) {
	p := filepath.Join("..", "..", "..", "tests", "diff", "allowed_diffs.yaml")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("tests/diff/allowed_diffs.yaml must exist: %v", err)
	}
	al, err := LoadAllowed(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range al.Entries {
		if e.Justification == "" || e.Approval == "" {
			t.Fatalf("entry %s lacks justification or approval", e.ID)
		}
	}
}

// ---- results ----

// A scenario that only touches an id (a generated one) is never evidence for it.
func TestSummariseNeverPassesTouchedContracts(t *testing.T) {
	rs := []ScenarioResult{
		{ID: "gen", Touched: []string{"KEYPOOL-001", "AUTH-001"}, Verdict: Pass},
		{ID: "wp", Contracts: []string{"AUTH-002"}, Touched: []string{"KEYPOOL-002"}, Verdict: Pass},
	}
	res := Summarise(KindDifferential, "r", TargetInfo{Kind: "golden"}, TargetInfo{Kind: "go"}, rs, time.Unix(0, 0))
	if len(res.Results) != 1 || res.Results["AUTH-002"] != "PASS" {
		t.Fatalf("only asserted contracts may reach results.json: %v", res.Results)
	}
}

func TestSummariseAndFileNames(t *testing.T) {
	rs := []ScenarioResult{
		{ID: "a", Contracts: []string{"AUTH-001", "AUTH-002"}, Verdict: Pass},
		{ID: "b", Contracts: []string{"AUTH-002", "KEYPOOL-001"}, Verdict: Fail, Diffs: []Diff{{Level: "L0", Where: "response[0]", Field: "status", A: "200", B: "500"}}},
		{ID: "c", Contracts: []string{"HOT-001"}, Verdict: Error, Error: "candidate: did not start"},
		{ID: "d", Contracts: []string{"AUTH-001"}, Verdict: Pass},
	}
	res := Summarise(KindDifferential, "run1", TargetInfo{Kind: "golden"}, TargetInfo{Kind: "go"}, rs, time.Unix(0, 0))
	want := map[string]string{"AUTH-001": "PASS", "AUTH-002": "FAIL", "KEYPOOL-001": "FAIL", "HOT-001": "FAIL"}
	for k, v := range want {
		if res.Results[k] != v {
			t.Errorf("%s = %s, want %s", k, res.Results[k], v)
		}
	}
	if res.Totals != (Totals{Scenarios: 4, Pass: 2, Fail: 1, Error: 1}) {
		t.Fatalf("%+v", res.Totals)
	}
	if res.FileName() != "results.json" {
		t.Fatal("only a differential run is called results.json")
	}
	for kind, name := range map[string]string{KindOracle: "oracle.json", KindSelftest: "summary.json"} {
		r := Summarise(kind, "x", TargetInfo{}, TargetInfo{}, nil, time.Now())
		if r.FileName() != name {
			t.Errorf("%s -> %s, want %s", kind, r.FileName(), name)
		}
	}
	dir := t.TempDir()
	p, err := res.Write(filepath.Join(dir, "run1"))
	if err != nil || filepath.Base(p) != "results.json" {
		t.Fatalf("%v %v", p, err)
	}
	raw, _ := os.ReadFile(p)
	// the shape contractcov reads: {"results": {"ID": "PASS"|"FAIL"}}
	var shape struct {
		Results map[string]string `json:"results"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil || shape.Results["AUTH-001"] != "PASS" || shape.Results["AUTH-002"] != "FAIL" {
		t.Fatalf("%v %s", err, raw)
	}
	if got := res.Failed(); strings.Join(got, ",") != "b,c" {
		t.Fatalf("%v", got)
	}
	rep := res.Report()
	if !strings.Contains(rep, "FAIL b") || !strings.Contains(rep, "ERROR c") || !strings.Contains(rep, "L0 response[0] status") {
		t.Fatalf("%s", rep)
	}
}

// ---- shrinker ----

func TestShrinkMinimisesToTheFailingCore(t *testing.T) {
	s := sc(t, `{"id":"big","service":"nous","keys":4,"env":{"A":"1","B":"2"},"probes":["/health"],
	 "upstream":[{"status":500,"times":2}],"upstream_plan":"bytes",
	 "requests":[
	  {"name":"r1","path":"/a","headers":{"X-A":"1"},"json":{"x":1,"keep":{"inner":[1,2,3],"culprit":"long string value here"},"y":"zzzzzzzz"},"chunk":5,"wait_ms":10},
	  {"name":"r2","path":"/b","json":{"culprit":true}},
	  {"name":"r3","path":"/c"}]}`)
	tries := 0
	fails := func(c *scenario.Scenario) (bool, error) {
		tries++
		for _, r := range c.Requests {
			if strings.Contains(string(r.JSON), `"culprit"`) {
				return true, nil
			}
		}
		return false, nil
	}
	min, st := Shrink(s, fails, 0)
	if ok, _ := fails(min); !ok {
		t.Fatal("the result must still fail")
	}
	if len(min.Requests) != 1 || len(min.Env) != 0 || len(min.Probes) != 0 || len(min.Upstream) != 0 || min.UpstreamPlan != "" || min.Keys != 1 {
		t.Fatalf("not minimal: %s", Describe(min))
	}
	r := min.Requests[0]
	if len(r.Headers) != 0 || r.Chunk != 0 || r.WaitMs != 0 || string(r.JSON) != `{"culprit":true}` && !strings.Contains(string(r.JSON), "culprit") {
		t.Fatalf("request not minimal: %+v", r)
	}
	if len(r.JSON) > 20 {
		t.Fatalf("body not minimal: %s", r.JSON)
	}
	if min.ID != "big-min" || st.Accepted == 0 || st.Tried != tries-1 {
		t.Fatalf("id %s stats %+v tries %d", min.ID, st, tries)
	}
	// local minimum: no single reduction of the result still fails
	for _, c := range reductions(min) {
		if c.Validate() != nil {
			continue
		}
		if ok, _ := fails(c); ok {
			t.Fatalf("a further reduction still fails: %s", Describe(c))
		}
	}
	// the input is not modified
	if len(s.Requests) != 3 || s.Keys != 4 {
		t.Fatal("Shrink mutated its input")
	}
}

func TestShrinkBudgetAndErrors(t *testing.T) {
	s := sc(t, `{"id":"b","service":"nous","requests":[{"path":"/a"},{"path":"/b"},{"path":"/c"}]}`)
	n := 0
	min, st := Shrink(s, func(*scenario.Scenario) (bool, error) { n++; return true, nil }, 1)
	if !st.Budget || st.Tried != 1 || n != 1 || len(min.Requests) != 2 {
		t.Fatalf("%+v %d %d", st, n, len(min.Requests))
	}
	// an evaluation error is never an accepted reduction
	min, _ = Shrink(s, func(*scenario.Scenario) (bool, error) { return true, os.ErrNotExist }, 0)
	if len(min.Requests) != 3 || min.Hash() != s.Hash() {
		t.Fatalf("errors must not shrink: %s", Describe(min))
	}
}

func TestShrinkJSONVariantsAreValidAndDistinct(t *testing.T) {
	raw := json.RawMessage(`{"a":[1,"two",{"b":true}],"c":null,"d":"text"}`)
	vs := shrinkJSON(raw, 1000)
	if len(vs) < 8 {
		t.Fatalf("expected many variants, got %d", len(vs))
	}
	seen := map[string]bool{}
	for _, v := range vs {
		if !json.Valid(v) {
			t.Fatalf("invalid variant %s", v)
		}
		if seen[string(v)] {
			t.Fatalf("duplicate variant %s", v)
		}
		seen[string(v)] = true
	}
	if got := shrinkJSON(raw, 3); len(got) > 3 {
		t.Fatalf("limit ignored: %d", len(got))
	}
	if shrinkJSON(json.RawMessage(`{`), 10) != nil {
		t.Fatal("invalid input has no variants")
	}
}

// ---- oracles ----

func TestCheckInvariants(t *testing.T) {
	clean := func() *Observation {
		return &Observation{Responses: []Resp{jresp(200, `{}`)},
			Upstream: []Up{{Path: "/p", Status: 200, Key: "k1", Body: Blob(`{"model":"m"}`), Header: map[string][]string{}}}}
	}
	s := sc(t, `{"id":"o","service":"nous","keys":2,"requests":[{"path":"/x"}]}`)
	if vs := CheckInvariants(s, clean()); len(vs) != 0 {
		t.Fatalf("%v", vs)
	}
	has := func(vs []Violation, name string) bool {
		for _, v := range vs {
			if v.Oracle == name {
				return true
			}
		}
		return false
	}
	o := clean()
	o.Leaks = []string{"x"}
	if !has(CheckInvariants(s, o), "secret-leak") {
		t.Fatal("leak")
	}
	o = clean()
	o.Upstream[0].Status = 500
	if !has(CheckInvariants(s, o), "pre-first-byte-200") {
		t.Fatal("200 after only failed attempts")
	}
	o = clean()
	o.Upstream = []Up{{Path: "/p", Status: 429, Key: "k1", Body: Blob(`{"model":"m"}`)}, {Path: "/p", Status: 200, Key: "k2", Body: Blob(`{"model":"other"}`)}}
	if !has(CheckInvariants(s, o), "retry-body-identical") {
		t.Fatal("retry body")
	}
	o.Upstream[1].Body = o.Upstream[0].Body
	o.Upstream[0].Header = map[string][]string{"x-title": {"a"}}
	o.Upstream[1].Header = map[string][]string{"x-title": {"b"}}
	if !has(CheckInvariants(s, o), "retry-only-auth-differs") {
		t.Fatal("retry headers")
	}
	o = clean()
	o.Upstream[0].Key = "k?"
	if !has(CheckInvariants(s, o), "no-local-credential") {
		t.Fatal("local credential")
	}
	o = clean()
	o.Probes = []Resp{jresp(200, `{"live_keys":[{"in_flight":0},{"in_flight":2}]}`)}
	if !has(CheckInvariants(s, o), "quiescence") {
		t.Fatal("in_flight")
	}
	o.Probes = []Resp{jresp(200, `{"live_keys":[{"in_flight":0}],"in_flight":0}`)}
	if has(CheckInvariants(s, o), "quiescence") {
		t.Fatal("zero in_flight is quiescent")
	}
	// native bytes
	n := sc(t, `{"id":"n","service":"nous","tags":["native-sse"],"requests":[{"path":"/x"}]}`)
	o = &Observation{Responses: []Resp{sse("data: {\"a\":1}\n\ndata: [DONE]\n\n")}, NativeExpect: Blob("data: {\"a\":1}\n\n")}
	if !has(CheckInvariants(n, o), "native-sse-bytes") {
		t.Fatal("a synthetic terminal must be caught")
	}
	o.NativeExpect = Blob("data: {\"a\":1}\n\ndata: [DONE]\n\n")
	if has(CheckInvariants(n, o), "native-sse-bytes") {
		t.Fatal("equal bytes")
	}
	// terminal matrix
	a := sc(t, `{"id":"a","service":"nous","tags":["terminal:anthropic"],"requests":[{"path":"/x"}]}`)
	good := "event: message_start\ndata: {\"type\":\"message_start\"}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	if vs := CheckInvariants(a, &Observation{Responses: []Resp{sse(good)}}); len(vs) != 0 {
		t.Fatalf("%v", vs)
	}
	for name, body := range map[string]string{
		"done":  good + "data: [DONE]\n\n",
		"none":  "event: message_start\ndata: {\"type\":\"message_start\"}\n\n",
		"both":  good + "event: error\ndata: {\"type\":\"error\"}\n\n",
		"twice": good + good,
		"empty": "",
	} {
		if !has(CheckInvariants(a, &Observation{Responses: []Resp{sse(body)}}), "terminal-matrix") {
			t.Errorf("%s: terminal-matrix violation expected", name)
		}
	}
	r := sc(t, `{"id":"r","service":"nous","tags":["terminal:responses"],"requests":[{"path":"/x"}]}`)
	rok := "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\ndata: [DONE]\n\n"
	if vs := CheckInvariants(r, &Observation{Responses: []Resp{sse(rok)}}); len(vs) != 0 {
		t.Fatalf("%v", vs)
	}
	for name, body := range map[string]string{
		"no done":    "event: response.completed\ndata: {}\n\n",
		"two done":   rok + "data: [DONE]\n\n",
		"wrong prev": "event: response.created\ndata: {}\n\ndata: [DONE]\n\n",
	} {
		if !has(CheckInvariants(r, &Observation{Responses: []Resp{sse(body)}}), "terminal-matrix") {
			t.Errorf("%s: terminal-matrix violation expected", name)
		}
	}
	// nous translated Responses streams end at response.completed/failed with no [DONE]
	rn := sc(t, `{"id":"rn","service":"nous","tags":["terminal:responses-nodone"],"requests":[{"path":"/x"}]}`)
	for name, body := range map[string]string{
		"completed": "event: response.created\ndata: {}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\"}\n\n",
		"failed":    "event: response.created\ndata: {}\n\nevent: response.failed\ndata: {\"type\":\"response.failed\"}\n\n",
	} {
		if vs := CheckInvariants(rn, &Observation{Responses: []Resp{sse(body)}}); len(vs) != 0 {
			t.Errorf("%s: %v", name, vs)
		}
	}
	for name, body := range map[string]string{
		"done appended":  rok,
		"done in middle": "event: response.created\ndata: {}\n\ndata: [DONE]\n\nevent: response.completed\ndata: {}\n\n",
		"not terminal":   "event: response.created\ndata: {}\n\n",
		"empty":          "",
	} {
		if !has(CheckInvariants(rn, &Observation{Responses: []Resp{sse(body)}}), "terminal-matrix") {
			t.Errorf("%s: terminal-matrix violation expected", name)
		}
	}
	// the [DONE] tag still rejects a stream that has none
	if !has(CheckInvariants(r, &Observation{Responses: []Resp{sse("event: response.completed\ndata: {}\n\n")}}), "terminal-matrix") {
		t.Error("terminal:responses must still demand [DONE]")
	}
	// truncated or aborted streams are not judged by the terminal matrix
	tr := sse(good[:20])
	tr.Truncated = "unexpected EOF"
	if vs := CheckInvariants(a, &Observation{Responses: []Resp{tr}}); len(vs) != 0 {
		t.Fatalf("%v", vs)
	}
	if d := (Violation{Oracle: "x", Where: "w", Detail: "d"}).ToDiff(); d.Level != "O2" || d.Field != "x" || d.B != "d" {
		t.Fatalf("%v", d)
	}
}

// ---- id masking must not hide divergences in client supplied identifiers ----

func TestClientSuppliedIDsAreComparedVerbatim(t *testing.T) {
	s := sc(t, `{"id":"ids","service":"nous","keys":1,"requests":[{"path":"/v1/messages","json":{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_abc12345"}]}]}}]}`)
	a := obs(jresp(200, `{"id":"msg_generated01","tool_use_id":"toolu_abc12345","fp":"0123456789abcdef0123456789abcdef"}`))
	same := obs(jresp(200, `{"id":"msg_generated99","tool_use_id":"toolu_abc12345","fp":"fedcba9876543210fedcba9876543210"}`))
	if ds := Compare(s, a, same); len(ds) != 0 {
		t.Fatalf("generated ids and hex fingerprints are still masked: %v", ds)
	}
	rewritten := obs(jresp(200, `{"id":"msg_generated99","tool_use_id":"toolu_zzz99999","fp":"fedcba9876543210fedcba9876543210"}`))
	ds := Compare(s, a, rewritten)
	if len(ds) != 1 || ds[0].Field != "body$.tool_use_id" {
		t.Fatalf("a rewritten client tool id must differ: %v", ds)
	}
	// the same id inside an SSE frame
	fa := "data: {\"id\":\"call_abc12345\"}\n\n"
	s2 := sc(t, `{"id":"ids2","service":"nous","keys":1,"requests":[{"path":"/v1/chat/completions","json":{"tool_call_id":"call_abc12345"}}]}`)
	if ds := Compare(s2, obs(sse(fa)), obs(sse("data: {\"id\":\"call_other999\"}\n\n"))); len(ds) != 1 {
		t.Fatalf("a changed client id in an SSE frame must differ: %v", ds)
	}
}

func TestRawIDsAndRawTimesSwitchMaskingOff(t *testing.T) {
	s := base(t)
	a, b := obs(jresp(200, `{"id":"chatcmpl-aaaaaaaa","created":1}`)), obs(jresp(200, `{"id":"chatcmpl-bbbbbbbb","created":2}`))
	if ds := Compare(s, a, b); len(ds) != 0 {
		t.Fatalf("default masking: %v", ds)
	}
	s.Compare.RawIDs = true
	if ds := Compare(s, a, b); len(ds) != 1 || ds[0].Field != "body$.id" {
		t.Fatalf("raw_ids: %v", ds)
	}
	s.Compare.RawIDs, s.Compare.RawTimes = false, true
	if ds := Compare(s, a, b); len(ds) != 1 || ds[0].Field != "body$.created" {
		t.Fatalf("raw_times: %v", ds)
	}
}

func TestUpstreamRequestBodiesKeepClientIDsHexAndClockMembers(t *testing.T) {
	s := sc(t, `{"id":"up","service":"nous","keys":1,"requests":[{"path":"/v1/messages","json":{"id":"toolu_abc12345"}}]}`)
	up := func(body string) *Observation {
		return &Observation{Upstream: []Up{{Method: "POST", Path: "/v1/chat/completions", Body: Blob(body)}}}
	}
	// generated ids and uuids stay masked (a translator invents them)
	if ds := Compare(s, up(`{"x":"call_aaaaaaaa"}`), up(`{"x":"call_bbbbbbbb"}`)); len(ds) != 0 {
		t.Fatalf("%v", ds)
	}
	// the client's own id, a hex fingerprint and a clock member are compared exactly
	for _, c := range [][2]string{
		{`{"x":"toolu_abc12345"}`, `{"x":"toolu_abc99999"}`},
		{`{"x":"0123456789abcdef0123456789abcdef"}`, `{"x":"fedcba9876543210fedcba9876543210"}`},
		{`{"ts":1}`, `{"ts":2}`},
	} {
		if ds := Compare(s, up(c[0]), up(c[1])); len(ds) == 0 {
			t.Fatalf("%s vs %s must differ at L4", c[0], c[1])
		}
	}
}

// TestResultsWriteRefusesTheReferenceTree is the defence in depth of design
// 5.3 rule 1: Write never creates a directory or file under the reference tree.
func TestResultsWriteRefusesTheReferenceTree(t *testing.T) {
	r := Summarise(KindOracle, "x", TargetInfo{Kind: "oracle"}, TargetInfo{Kind: "go"}, nil, time.Now())
	probe := filepath.Join(refcopy.Reference, "wrapperdiff-write-probe")
	if _, err := r.Write(probe); err == nil || !strings.Contains(err.Error(), "refusing path") {
		t.Fatalf("Write into the reference tree must be refused, got %v", err)
	}
	if _, err := os.Lstat(probe); err == nil {
		t.Fatalf("the reference tree was written to")
	}
	if p, err := r.Write(filepath.Join(t.TempDir(), "ok")); err != nil || p == "" {
		t.Fatalf("Write to a temp dir: %q %v", p, err)
	}
}

// TestC_STREAMING_014_NativeSSEIsByteExactInDifferentialRuns proves that a
// scenario tagged native-sse compares clean event streams byte for byte (design
// 5.4 L3) in a differential run, while an untagged one only compares frames: a
// CRLF turned into LF, a dropped or reflowed comment and a changed frame
// separator are all caught, and the candidate is judged against the bytes the
// mock sent (the native-sse-bytes invariant, which Judge applies too).
func TestC_STREAMING_014_NativeSSEIsByteExactInDifferentialRuns(t *testing.T) {
	sse := func(body string) Resp {
		return Resp{Status: 200, Header: map[string][]string{"content-type": {"text/event-stream"}}, Body: Blob(body)}
	}
	tagged := sc(t, `{"id":"nat","service":"nous","tags":["native-sse"],"requests":[{"name":"s","path":"/v1/chat/completions"}]}`)
	plain := sc(t, `{"id":"nat","service":"nous","requests":[{"name":"s","path":"/v1/chat/completions"}]}`)
	want := ": keep-alive\r\n\r\nid: 7\r\nretry: 100\r\ndata: {\"a\":1}\r\n\r\ndata: [DONE]"
	for _, mut := range []struct{ name, body string }{
		{"crlf-to-lf", strings.ReplaceAll(want, "\r\n", "\n")},
		{"comment-dropped", strings.TrimPrefix(want, ": keep-alive\r\n\r\n")},
		{"comment-reflowed", strings.Replace(want, ": keep-alive", ":keep-alive", 1)},
		{"json-reserialised", strings.Replace(want, `{"a":1}`, `{"a": 1}`, 1)},
		{"terminal-newline-added", want + "\n\n"},
	} {
		ds := Compare(tagged, obs(sse(want)), obs(sse(mut.body)))
		if len(ds) == 0 || ds[0].Level != "L3" {
			t.Errorf("%s: a native-sse scenario must report an L3 byte difference, got %v", mut.name, ds)
		}
		if mut.name == "crlf-to-lf" || mut.name == "comment-dropped" {
			if ds := Compare(plain, obs(sse(want)), obs(sse(mut.body))); len(ds) != 0 {
				t.Errorf("%s: an untagged scenario compares frames only, got %v", mut.name, ds)
			}
		}
	}
	if ds := Compare(tagged, obs(sse(want)), obs(sse(want))); len(ds) != 0 {
		t.Fatalf("identical streams: %v", ds)
	}
	// a stream cut short on purpose is not a clean native stream: frame level only
	cut := sse(want)
	cut.Truncated = "unexpected EOF"
	if ds := Compare(tagged, obs(cut), obs(cut)); len(ds) != 0 {
		t.Fatalf("%v", ds)
	}
	// the candidate against the bytes the mock sent
	cand := obs(sse(want))
	cand.NativeExpect = Blob(want)
	if v := NativeBytesViolation(tagged, cand); v != nil {
		t.Fatalf("%+v", v)
	}
	cand.NativeExpect = Blob(want + "\n")
	if v := NativeBytesViolation(tagged, cand); v == nil || v.Oracle != "native-sse-bytes" {
		t.Fatalf("a candidate stream that differs from the mock bytes must be a violation, got %+v", v)
	}
	if v := NativeBytesViolation(plain, cand); v != nil {
		t.Fatalf("only native-sse scenarios are checked, got %+v", v)
	}
}

// TestUpstreamBodyNumberSpellingIsCompared proves L4 distinguishes 1.0 from 1 in
// a forwarded request body (the bigint probe's top_p), so a service that
// rewrites a float literal as an integer is caught.
func TestUpstreamBodyNumberSpellingIsCompared(t *testing.T) {
	s := base(t)
	r := jresp(200, `{}`)
	a := &Observation{Responses: []Resp{r}, Upstream: []Up{up("/v1/chat/completions", "k1", `{"model":"m","top_p":1.0}`)}}
	b := &Observation{Responses: []Resp{r}, Upstream: []Up{up("/v1/chat/completions", "k1", `{"model":"m","top_p":1}`)}}
	if ds := Compare(s, a, b); len(ds) == 0 {
		t.Fatalf("1.0 rewritten as 1 must be a difference")
	}
	b.Upstream[0].Body = Blob(`{"model":"m","top_p":1.00}`)
	if ds := Compare(s, a, b); len(ds) != 0 {
		t.Fatalf("1.0 and 1.00 are the same float: %v", ds)
	}
}
