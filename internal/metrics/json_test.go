// Parity: openrouter/src/metrics.py:16-326 ; nous/src/main.py:2528-2812 | METRICS-013, METRICS-016, CONTRACT-042
package metrics

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func newJS(t *testing.T, p Profile, clk Clock, path string, interval time.Duration) *Recorder {
	t.Helper()
	r, err := New(Config{Profile: p, Clock: clk, SnapshotPath: path, PersistInterval: interval})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func readSnapshot(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("snapshot is not JSON: %v\n%s", err, b)
	}
	return m
}

func TestC_METRICS_013_record_request_counters_views_and_activity(t *testing.T) {
	clk := newFakeClock()
	r := newJS(t, ProfileOpenRouter, clk, "", 0)
	js := r.JSON()
	r.Record(Request{Model: "m1", KeyLabel: "key1", Status: 200, PromptTokens: 10, CompletionTokens: 5, LatencyMs: Float(100), Path: "/v1/chat/completions"})
	r.Record(Request{Model: "m1", KeyLabel: "key1", Status: 429, PromptTokens: 1, CompletionTokens: 2, LatencyMs: Float(300), Streaming: true})
	r.Record(Request{Model: "", KeyLabel: "", Status: 500}) // no model/key: only global + hourly + activity
	reqs, tin, tout, errs := js.Counters()
	if reqs != 3 || tin != 11 || tout != 7 || errs != 2 {
		t.Fatalf("counters = %d %d %d %d", reqs, tin, tout, errs)
	}
	pm := js.PerModelSummary()
	if len(pm) != 1 {
		t.Fatalf("per_model rows = %+v (empty model must not be tracked)", pm)
	}
	m := pm[0]
	want := ModelSummary{Model: "m1", Requests: 2, ErrorCount: 1, SuccessCount: 1, SuccessRate: 50.0, PromptTokens: 11, CompletionTokens: 7,
		TotalTokens: 18, AvgLatencyMs: f64(200), MaxLatencyMs: 300, LastLatencyMs: f64(300), FirstTs: t0, LastTs: t0, LastStatus: 429}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("m1\n got: %+v\nwant: %+v", m, want)
	}
	pk := js.PerKeySummary()
	if len(pk) != 1 || pk[0].KeyLabel != "key1" || pk[0].Requests != 2 || pk[0].RateLimitedCount != 1 || pk[0].Errors != 1 ||
		pk[0].PromptTokens != 11 || pk[0].CompletionTokens != 7 || pk[0].TotalTokens != 18 || *pk[0].LastUsedAgoS != 0 {
		t.Fatalf("per_key = %+v", pk)
	}
	clk.Advance(90 * time.Second)
	if pk = js.PerKeySummary(); *pk[0].LastUsedAgoS != 90 {
		t.Fatalf("last_used_ago_s = %d", *pk[0].LastUsedAgoS)
	}
	act := js.RecentActivity(50, 0)
	if len(act) != 3 || act[0].ID != 3 || act[0].Model != "unknown" || act[0].KeyLabel != "—" || act[0].StatusCode != 500 || act[0].LatencyMs != nil {
		t.Fatalf("activity newest = %+v", act)
	}
	if act[2].ID != 1 || act[2].Path != "/v1/chat/completions" || act[2].Ts != t0 || *act[2].LatencyMs != 100 || act[2].Streaming {
		t.Fatalf("activity oldest = %+v", act[2])
	}
	if b, _ := json.Marshal(act[2]); string(b) != fmt.Sprintf(`{"ts":%d,"id":1,"model":"m1","key_label":"key1","status_code":200,"prompt_tokens":10,"completion_tokens":5,"latency_ms":100,"streaming":false,"path":"/v1/chat/completions"}`, t0) {
		t.Fatalf("activity json = %s", b)
	}
	h := js.HourlyChart(1)
	bucket := int64(t0) / 3600 * 3600
	if len(h) != 1 || h[0].Ts != int64(t0+90)/3600*3600 {
		t.Fatalf("hourly = %+v", h)
	}
	_ = bucket
}

func TestC_METRICS_013_hourly_bucket_counts_and_clamp(t *testing.T) {
	clk := newFakeClock()
	r := newJS(t, ProfileOpenRouter, clk, "", 0)
	r.Record(Request{Model: "m", KeyLabel: "k", Status: 429, PromptTokens: 3, CompletionTokens: 4})
	r.Record(Request{Model: "m", KeyLabel: "k", Status: 200, PromptTokens: 1})
	clk.Advance(2 * time.Hour)
	r.Record(Request{Model: "m", KeyLabel: "k", Status: 500})
	h := r.JSON().HourlyChart(3)
	if len(h) != 3 || h[0].HourAgo != 2 || h[2].HourAgo != 0 {
		t.Fatalf("hourly = %+v", h)
	}
	if h[0].Requests != 2 || h[0].Tokens != 8 || h[0].TotalTokens != 8 || h[0].RateLimited != 1 || h[0].Errors != 1 {
		t.Fatalf("oldest bucket = %+v", h[0])
	}
	if h[1].Requests != 0 || h[2].Requests != 1 || h[2].Errors != 1 {
		t.Fatalf("buckets = %+v", h)
	}
	if h[2].Ts != (int64(t0)+7200)/3600*3600 {
		t.Fatalf("bucket ts = %d", h[2].Ts)
	}
	if n := len(r.JSON().HourlyChart(1000)); n != 168 {
		t.Fatalf("openrouter clamps hours to 168, got %d", n)
	}
	if n := len(r.JSON().HourlyChart(0)); n != 1 {
		t.Fatalf("hours<1 -> 1, got %d", n)
	}
	if b, _ := json.Marshal(h[2]); !strings.HasPrefix(string(b), `{"ts":`) || !strings.HasSuffix(string(b), `"hour_ago":0,"requests":1,"tokens":0,"total_tokens":0,"rate_limited":0,"errors":1}`) {
		t.Fatalf("hourly json = %s", b)
	}
}

func TestC_METRICS_013_record_tokens_does_not_recount_and_backfills_latest_row(t *testing.T) {
	clk := newFakeClock()
	r := newJS(t, ProfileOpenRouter, clk, "", 0)
	js := r.JSON()
	// an older complete row, then a pending streaming row for the same model+key
	r.Record(Request{Model: "m", KeyLabel: "k", Status: 200, PromptTokens: 5, CompletionTokens: 5, LatencyMs: Float(50), Path: "/old"})
	r.Record(Request{Model: "m", KeyLabel: "k", Status: 200, Streaming: true, Path: "/new"})
	r.Record(Request{Model: "other", KeyLabel: "k", Status: 200, Streaming: true}) // different model: not a match
	r.RecordTokens(TokenUsage{Model: "m", KeyLabel: "k", PromptTokens: 7, CompletionTokens: 9, LatencyMs: Float(250)})
	reqs, tin, tout, errs := js.Counters()
	if reqs != 3 || tin != 12 || tout != 14 || errs != 0 {
		t.Fatalf("counters after tokens = %d %d %d %d (requests must not be recounted)", reqs, tin, tout, errs)
	}
	act := js.RecentActivity(10, 0) // newest first: other, new, old
	if act[1].Path != "/new" || act[1].PromptTokens != 7 || act[1].CompletionTokens != 9 || *act[1].LatencyMs != 250 {
		t.Fatalf("pending row not back-filled: %+v", act[1])
	}
	if act[2].PromptTokens != 5 || *act[2].LatencyMs != 50 {
		t.Fatalf("complete row must be untouched: %+v", act[2])
	}
	if act[0].PromptTokens != 0 || act[0].LatencyMs != nil {
		t.Fatalf("other-model row must be untouched: %+v", act[0])
	}
	var m ModelSummary
	for _, x := range js.PerModelSummary() {
		if x.Model == "m" {
			m = x
		}
	}
	// 2 requests, +latency 50 (request) +250 (tokens): the tokens call adds a latency sample
	if m.Requests != 2 || m.TotalTokens != 26 || *m.AvgLatencyMs != 150 || m.MaxLatencyMs != 250 || *m.LastLatencyMs != 250 {
		t.Fatalf("m = %+v", m)
	}
	// no-op when nothing to add
	before, _, _, _ := js.Counters()
	r.RecordTokens(TokenUsage{Model: "m", KeyLabel: "k"})
	r.RecordTokens(TokenUsage{Model: "m", KeyLabel: "k", PromptTokens: -1})
	if after, ti, to, _ := js.Counters(); after != before || ti != 12 || to != 14 {
		t.Fatal("RecordTokens with nothing to add must be a no-op")
	}
	// negative latency is clamped to 0
	r.RecordTokens(TokenUsage{Model: "m", KeyLabel: "k", LatencyMs: Float(-5)})
	for _, x := range js.PerModelSummary() {
		if x.Model == "m" && *x.LastLatencyMs != 0 {
			t.Fatalf("latency not clamped: %+v", x)
		}
	}
}

func TestC_METRICS_013_record_error_counts_without_views(t *testing.T) {
	clk := newFakeClock()
	r := newJS(t, ProfileOpenRouter, clk, "", 0)
	if !r.RecordError() {
		t.Fatal("openrouter supports RecordError")
	}
	reqs, tin, tout, errs := r.JSON().Counters()
	if reqs != 1 || errs != 1 || tin != 0 || tout != 0 {
		t.Fatalf("counters = %d %d %d %d", reqs, tin, tout, errs)
	}
	if len(r.JSON().RecentActivity(10, 0)) != 0 || len(r.JSON().PerModelSummary()) != 0 {
		t.Fatal("record_error must not create activity or model rows")
	}
	if h := r.JSON().HourlyChart(1); h[0].Requests != 0 {
		t.Fatalf("record_error must not touch the hourly bucket: %+v", h)
	}
	if tot := r.JSON().Totals(); tot.ErrorRate != 1.0 || tot.TotalRequests != 1 {
		t.Fatalf("totals = %+v", tot)
	}
}

func TestC_METRICS_013_summary_error_rate_cap_and_uptime(t *testing.T) {
	clk := newFakeClock()
	path := filepath.Join(t.TempDir(), "snap.json")
	if err := os.WriteFile(path, []byte(`{"requests":2,"tokens_in":3,"tokens_out":4,"errors":5}`), 0o644); err != nil {
		t.Fatal(err)
	}
	or := newJS(t, ProfileOpenRouter, clk, path, 0)
	no := newJS(t, ProfileNous, clk, path, 0)
	clk.Advance(125 * time.Second)
	if got := or.JSON().Totals(); got != (Totals{UptimeSeconds: 125, TotalRequests: 2, TotalTokens: 7, InputTokens: 3, OutputTokens: 4, ErrorRate: 1.0}) {
		t.Fatalf("openrouter totals = %+v", got)
	}
	if got := no.JSON().Totals(); got.ErrorRate != 2.5 {
		t.Fatalf("nous error_rate is not capped, got %v", got.ErrorRate)
	}
	b, _ := json.Marshal(or.JSON().Totals())
	if string(b) != `{"uptime_seconds":125,"total_requests":2,"total_tokens":7,"input_tokens":3,"output_tokens":4,"error_rate":1}` {
		t.Fatalf("totals json = %s", b)
	}
	empty := newJS(t, ProfileOpenRouter, clk, "", 0)
	if got := empty.JSON().Totals(); got.ErrorRate != 0 || got.TotalRequests != 0 {
		t.Fatalf("empty totals = %+v", got)
	}
}

func TestC_METRICS_013_summaries_sort_stable_by_insertion_order_on_ties(t *testing.T) {
	clk := newFakeClock()
	r := newJS(t, ProfileOpenRouter, clk, "", 0)
	js := r.JSON()
	names := func() string {
		var s []string
		for _, m := range js.PerModelSummary() {
			s = append(s, m.Model)
		}
		return strings.Join(s, ",")
	}
	r.Record(Request{Model: "a", KeyLabel: "k1", Status: 200})
	r.Record(Request{Model: "b", KeyLabel: "k2", Status: 200})
	r.Record(Request{Model: "c", KeyLabel: "k3", Status: 200})
	if got := names(); got != "a,b,c" {
		t.Fatalf("tie order = %s", got)
	}
	clk.Advance(10 * time.Second)
	r.Record(Request{Model: "b", KeyLabel: "k2", Status: 200})
	if got := names(); got != "b,a,c" {
		t.Fatalf("order after b = %s", got)
	}
	keys := func() string {
		var s []string
		for _, k := range js.PerKeySummary() {
			s = append(s, k.KeyLabel)
		}
		return strings.Join(s, ",")
	}
	// requests desc, ties by insertion: k2 has 2, then k1,k3
	if got := keys(); got != "k2,k1,k3" {
		t.Fatalf("key order = %s", got)
	}
}

func TestC_METRICS_013_activity_ring_keeps_500_and_paginates(t *testing.T) {
	clk := newFakeClock()
	r := newJS(t, ProfileOpenRouter, clk, "", 0)
	for i := 0; i < 520; i++ {
		r.Record(Request{Model: "m", Status: 200})
	}
	all := r.JSON().RecentActivity(10000, 0)
	if len(all) != 500 || all[0].ID != 520 || all[499].ID != 21 {
		t.Fatalf("ring: len=%d first=%d last=%d", len(all), all[0].ID, all[len(all)-1].ID)
	}
	page := r.JSON().RecentActivity(3, 1)
	if len(page) != 3 || page[0].ID != 519 || page[2].ID != 517 {
		t.Fatalf("page = %+v", page)
	}
	if got := r.JSON().RecentActivity(0, 0); len(got) != 1 || got[0].ID != 520 {
		t.Fatalf("limit<1 -> 1: %+v", got)
	}
	if got := r.JSON().RecentActivity(5, -9); len(got) != 5 || got[0].ID != 520 {
		t.Fatalf("negative offset -> 0: %+v", got)
	}
	if got := r.JSON().RecentActivity(5, 498); len(got) != 2 {
		t.Fatalf("tail page = %d rows", len(got))
	}
	if got := r.JSON().RecentActivity(5, 900); len(got) != 0 {
		t.Fatalf("offset past the end = %d rows", len(got))
	}
}

func TestC_METRICS_016_nous_record_semantics_and_error_flag(t *testing.T) {
	clk := newFakeClock()
	r := newJS(t, ProfileNous, clk, "", 0)
	js := r.JSON()
	// nous derives nothing from status: the explicit error flag counts errors
	r.Record(Request{Model: "m", KeyLabel: "k", Status: 500, Error: false, PromptTokens: 1})
	r.Record(Request{Model: "m", KeyLabel: "k", Status: 200, Error: true, CompletionTokens: 2})
	r.Record(Request{Model: "m", KeyLabel: "k", Status: 429, Error: true})
	reqs, _, _, errs := js.Counters()
	if reqs != 3 || errs != 2 {
		t.Fatalf("requests=%d errors=%d", reqs, errs)
	}
	m := js.PerModelSummary()[0]
	if m.ErrorCount != 2 || m.SuccessCount != 1 || m.LastStatus != 429 {
		t.Fatalf("model = %+v", m)
	}
	k := js.PerKeySummary()[0]
	if k.Errors != 2 || k.RateLimitedCount != 1 {
		t.Fatalf("key = %+v", k)
	}
	if r.RecordError() {
		t.Fatal("nous has no record_error")
	}
	if n := len(js.HourlyChart(1000)); n != 1000 {
		t.Fatalf("nous hourly_chart does not clamp (its route does), got %d", n)
	}
}

func TestC_METRICS_016_nous_stream_usage_backfills_only_streaming_rows(t *testing.T) {
	clk := newFakeClock()
	r := newJS(t, ProfileNous, clk, "", 0)
	js := r.JSON()
	r.Record(Request{Model: "m", KeyLabel: "k", Status: 200, Streaming: false, Path: "/plain"})
	r.RecordTokens(TokenUsage{Model: "m", KeyLabel: "k", PromptTokens: 4, CompletionTokens: 5, LatencyMs: Float(10)})
	act := js.RecentActivity(5, 0)
	if act[0].PromptTokens != 0 || act[0].LatencyMs != nil {
		t.Fatalf("non-streaming row must not be back-filled in nous: %+v", act[0])
	}
	reqs, tin, tout, _ := js.Counters()
	if reqs != 1 || tin != 4 || tout != 5 {
		t.Fatalf("counters = %d %d %d", reqs, tin, tout)
	}
	r.Record(Request{Model: "m", KeyLabel: "k", Status: 200, Streaming: true, Path: "/stream"})
	r.RecordTokens(TokenUsage{Model: "m", KeyLabel: "k", PromptTokens: 6, CompletionTokens: 7, LatencyMs: Float(20)})
	act = js.RecentActivity(5, 0)
	if act[0].Path != "/stream" || act[0].PromptTokens != 6 || act[0].CompletionTokens != 7 || *act[0].LatencyMs != 20 {
		t.Fatalf("streaming row = %+v", act[0])
	}
	if act[1].PromptTokens != 0 {
		t.Fatalf("older row changed: %+v", act[1])
	}
}

func TestC_METRICS_016_snapshot_round_trip_atomic_and_key_set(t *testing.T) {
	clk := newFakeClock()
	dir := t.TempDir()
	path := filepath.Join(dir, "metrics-snapshot.json")
	r := newJS(t, ProfileNous, clk, path, 0)
	r.Record(Request{Model: "m1", KeyLabel: "key1", Status: 429, Error: true, PromptTokens: 10, CompletionTokens: 20, LatencyMs: Float(12.5), Path: "/v1/messages", Streaming: true})
	clk.Advance(time.Minute)
	r.Record(Request{Model: "m2", KeyLabel: "key2", Status: 200, PromptTokens: 1, CompletionTokens: 2, LatencyMs: Float(7)})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("tmp file left behind: %v", err)
	}
	b, _ := os.ReadFile(path)
	var keys []string
	decodeOrdered(b, func(k string, _ json.RawMessage) { keys = append(keys, k) })
	if !reflect.DeepEqual(keys, []string{"requests", "tokens_in", "tokens_out", "errors", "per_model", "per_key", "hourly", "activity", "saved_at"}) {
		t.Fatalf("snapshot keys = %v", keys)
	}
	var saved float64
	snap := readSnapshot(t, path)
	if err := json.Unmarshal(snap["saved_at"], &saved); err != nil || saved != float64(t0+60) {
		t.Fatalf("saved_at = %v (%v)", saved, err)
	}

	r2 := newJS(t, ProfileNous, clk, path, 0)
	defer r2.Close()
	a, b2 := r.JSON(), r2.JSON()
	ra, ta, oa, ea := a.Counters()
	rb, tb, ob, eb := b2.Counters()
	if ra != rb || ta != tb || oa != ob || ea != eb {
		t.Fatalf("counters differ after reload: %v vs %v", []int64{ra, ta, oa, ea}, []int64{rb, tb, ob, eb})
	}
	if !reflect.DeepEqual(a.PerModelSummary(), b2.PerModelSummary()) {
		t.Fatalf("per_model differs after reload:\n%+v\n%+v", a.PerModelSummary(), b2.PerModelSummary())
	}
	if !reflect.DeepEqual(a.PerKeySummary(), b2.PerKeySummary()) {
		t.Fatalf("per_key differs after reload")
	}
	if !reflect.DeepEqual(a.RecentActivity(500, 0), b2.RecentActivity(500, 0)) {
		t.Fatalf("activity differs after reload")
	}
	// the document stays loadable after a second round trip
	if err := r2.Flush(); err != nil {
		t.Fatal(err)
	}
	r3 := newJS(t, ProfileNous, clk, path, 0)
	defer r3.Close()
	if x, _, _, _ := r3.JSON().Counters(); x != 2 {
		t.Fatalf("second reload requests = %d", x)
	}
}

func TestC_METRICS_016_hourly_history_after_restart_is_string_keyed_quirk(t *testing.T) {
	// The original keeps hourly buckets int-keyed in memory but string-keyed
	// after a JSON round trip, so int lookups never see pre-restart history
	// (the chart renders zeros for it). The Go port replicates that.
	clk := newFakeClock()
	path := filepath.Join(t.TempDir(), "snap.json")
	cur := int64(t0) / 3600 * 3600
	doc := fmt.Sprintf(`{"requests":9,"tokens_in":0,"tokens_out":0,"errors":0,"per_model":{},"per_key":{},
	  "hourly":{"%d":{"requests":9,"errors":0,"rate_limited":0,"tokens":90},"1000":{"requests":4,"errors":1,"rate_limited":0,"tokens":5}},"activity":[]}`, cur)
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Profile{ProfileNous, ProfileOpenRouter} {
		r := newJS(t, p, clk, path, 0)
		h := r.JSON().HourlyChart(1)
		if h[0].Requests != 0 || h[0].Tokens != 0 {
			t.Fatalf("%s: pre-restart history must render zeros, got %+v", p, h[0])
		}
		if x, _, _, _ := r.JSON().Counters(); x != 9 {
			t.Fatalf("%s: counters restored = %d", p, x)
		}
		r.Record(Request{Model: "m", Status: 200, PromptTokens: 1})
		if h = r.JSON().HourlyChart(1); h[0].Requests != 1 {
			t.Fatalf("%s: live bucket = %+v", p, h[0])
		}
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		hourly := map[string]hourBucket{}
		if err := json.Unmarshal(readSnapshot(t, path)["hourly"], &hourly); err != nil {
			t.Fatal(err)
		}
		if hourly[fmt.Sprint(cur)].Requests != 1 {
			t.Fatalf("%s: live value must win for the shared key, got %+v", p, hourly[fmt.Sprint(cur)])
		}
		if hourly["1000"].Requests != 4 || hourly["1000"].Errors != 1 {
			t.Fatalf("%s: old legacy bucket must be preserved, got %+v", p, hourly["1000"])
		}
		// reset the fixture for the next profile
		if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestC_METRICS_016_load_failures_are_swallowed_and_partial(t *testing.T) {
	clk := newFakeClock()
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, body := range map[string]string{"corrupt": "{not json", "empty": "", "array": "[1,2]", "null": "null"} {
		r := newJS(t, ProfileNous, clk, write(name, body), 0)
		if x, _, _, _ := r.JSON().Counters(); x != 0 {
			t.Fatalf("%s: counters = %d", name, x)
		}
	}
	if r := newJS(t, ProfileNous, clk, filepath.Join(dir, "missing.json"), 0); r == nil {
		t.Fatal("missing file")
	}
	// int() semantics: strings and floats convert; a bad value stops the load
	// but keeps what was already assigned.
	p := write("partial", `{"requests":"5","tokens_in":2.9,"tokens_out":"x","errors":7,"per_model":{"m":{"requests":1}}}`)
	r := newJS(t, ProfileNous, clk, p, 0)
	reqs, tin, tout, errs := r.JSON().Counters()
	if reqs != 5 || tin != 2 || tout != 0 || errs != 0 || len(r.JSON().PerModelSummary()) != 0 {
		t.Fatalf("partial load = %d %d %d %d", reqs, tin, tout, errs)
	}
	// non-object sections are ignored; activity keeps only the last 500
	var act []string
	for i := 1; i <= 505; i++ {
		act = append(act, fmt.Sprintf(`{"ts":1,"id":%d,"model":"m","key_label":"k","status_code":200,"prompt_tokens":0,"completion_tokens":0,"latency_ms":null,"streaming":false,"path":""}`, i))
	}
	p = write("sections", `{"requests":1,"per_model":[1],"per_key":"x","hourly":3,"activity":[`+strings.Join(act, ",")+`,7]}`)
	r = newJS(t, ProfileNous, clk, p, 0)
	rows := r.JSON().RecentActivity(1000, 0)
	// the original slices the last 500 raw items first (the stray 7 takes a slot)
	if len(rows) != 499 || rows[0].ID != 505 {
		t.Fatalf("activity load: %d rows, newest id %d", len(rows), rows[0].ID)
	}
}

func TestC_CONTRACT_042_persist_happens_at_next_record_after_interval_not_on_timer(t *testing.T) {
	clk := newFakeClock()
	path := filepath.Join(t.TempDir(), "snap.json")
	r := newJS(t, ProfileOpenRouter, clk, path, 60*time.Second)
	r.Record(Request{Model: "m", Status: 200})
	clk.Advance(59 * time.Second)
	r.Record(Request{Model: "m", Status: 200})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("snapshot written before the interval elapsed (%v)", err)
	}
	clk.Advance(time.Second)
	// time passed but nothing was recorded: there is no background timer
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("persistence must not run on a timer")
	}
	r.Record(Request{Model: "m", Status: 200})
	var got int64
	if err := json.Unmarshal(readSnapshot(t, path)["requests"], &got); err != nil || got != 3 {
		t.Fatalf("snapshot requests = %d (%v)", got, err)
	}
	clk.Advance(30 * time.Second)
	r.Record(Request{Model: "m", Status: 200})
	if err := json.Unmarshal(readSnapshot(t, path)["requests"], &got); err != nil || got != 3 {
		t.Fatalf("second record inside the interval must not write, snapshot = %d", got)
	}
	r.RecordTokens(TokenUsage{Model: "m", PromptTokens: 1})
	clk.Advance(31 * time.Second)
	r.RecordTokens(TokenUsage{Model: "m", PromptTokens: 1}) // RecordTokens also triggers the interval write
	if err := json.Unmarshal(readSnapshot(t, path)["requests"], &got); err != nil || got != 4 {
		t.Fatalf("RecordTokens persistence: snapshot requests = %d", got)
	}
	r.RecordError()
	if err := r.Close(); err != nil { // shutdown writes again
		t.Fatal(err)
	}
	if err := json.Unmarshal(readSnapshot(t, path)["requests"], &got); err != nil || got != 5 {
		t.Fatalf("final flush: requests = %d", got)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("Close must be idempotent: %v", err)
	}
}

func TestC_CONTRACT_042_kill_and_restart_keeps_counters_written_at_interval(t *testing.T) {
	clk := newFakeClock()
	path := filepath.Join(t.TempDir(), "snap.json")
	r := newJS(t, ProfileNous, clk, path, 60*time.Second)
	for i := 0; i < 3; i++ {
		r.Record(Request{Model: "m", KeyLabel: "k", Status: 500, Error: true, PromptTokens: 2, CompletionTokens: 3, Streaming: true})
	}
	clk.Advance(61 * time.Second)
	r.Record(Request{Model: "m", KeyLabel: "k", Status: 200, PromptTokens: 2, CompletionTokens: 3})
	// SIGKILL: no Close. A restart sees the last interval snapshot.
	r2 := newJS(t, ProfileNous, clk, path, 60*time.Second)
	defer r2.Close()
	reqs, tin, tout, errs := r2.JSON().Counters()
	if reqs != 4 || tin != 8 || tout != 12 || errs != 3 {
		t.Fatalf("after kill/restart: %d %d %d %d", reqs, tin, tout, errs)
	}
	if tot := r2.JSON().Totals(); tot.ErrorRate != 0.75 {
		t.Fatalf("error rate = %v", tot.ErrorRate)
	}
}

func TestC_CONTRACT_042_error_counting_streaming_error_and_local_error_paths(t *testing.T) {
	clk := newFakeClock()
	or := newJS(t, ProfileOpenRouter, clk, "", 0)
	or.Record(Request{Model: "m", Status: 200, Streaming: true})
	or.Record(Request{Model: "m", Status: 503, Streaming: true}) // streaming upstream error counts
	or.Record(Request{Model: "m", Status: 400})
	or.RecordError() // locally generated error
	if _, _, _, errs := or.JSON().Counters(); errs != 3 {
		t.Fatalf("openrouter errors = %d", errs)
	}
	if reqs, _, _, _ := or.JSON().Counters(); reqs != 4 {
		t.Fatalf("openrouter requests = %d", reqs)
	}
	no := newJS(t, ProfileNous, clk, "", 0)
	no.Record(Request{Model: "m", Status: 200, Streaming: true})
	no.Record(Request{Model: "m", Status: 502, Streaming: true, Error: true})
	if _, _, _, errs := no.JSON().Counters(); errs != 1 {
		t.Fatalf("nous errors = %d", errs)
	}
}

func TestC_CONTRACT_042_explicit_snapshot_path_fully_isolates_from_deployed_snapshot(t *testing.T) {
	dir := t.TempDir()
	deployedDir := filepath.Join(dir, "wrapper")
	if err := os.MkdirAll(deployedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	deployed := filepath.Join(deployedDir, "metrics-snapshot.json")
	orig := []byte(`{"requests":1000,"tokens_in":1,"tokens_out":2,"errors":3}`)
	if err := os.WriteFile(deployed, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	explicit := filepath.Join(dir, "isolated.json")
	env := func(k string) string {
		if k == "METRICS_SNAPSHOT_FILE" {
			return explicit
		}
		return ""
	}
	clk := newFakeClock()
	for _, p := range []Profile{ProfileNous, ProfileOpenRouter} {
		path := SnapshotPath(p, env, "", deployedDir)
		if path != explicit {
			t.Fatalf("%s: path = %s", p, path)
		}
		r := newJS(t, p, clk, path, 0)
		if x, _, _, _ := r.JSON().Counters(); x != 0 {
			t.Fatalf("%s: loaded the deployed snapshot (%d)", p, x)
		}
		r.Record(Request{Model: "m", Status: 200})
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		cur, _ := os.ReadFile(deployed)
		if string(cur) != string(orig) {
			t.Fatalf("%s: deployed snapshot was modified: %s", p, cur)
		}
		if _, err := os.Stat(explicit); err != nil {
			t.Fatalf("%s: isolated snapshot missing: %v", p, err)
		}
		os.Remove(explicit)
	}
}

func TestC_CONTRACT_042_snapshot_path_and_interval_resolution(t *testing.T) {
	none := func(string) string { return "" }
	set := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if got := SnapshotPath(ProfileNous, none, "/data/x.db", "/srv/nous"); got != "/srv/nous/metrics-snapshot.json" {
		t.Fatalf("nous default = %s", got)
	}
	if got := SnapshotPath(ProfileOpenRouter, none, "", "/srv/or"); got != "/srv/or/metrics-snapshot.json" {
		t.Fatalf("openrouter default = %s", got)
	}
	if got := SnapshotPath(ProfileOpenRouter, none, "/data/or.db", "/srv/or"); got != "/data/or-metrics.json" {
		t.Fatalf("openrouter from db path = %s", got)
	}
	if got := SnapshotPath(ProfileOpenRouter, set(map[string]string{"METRICS_SNAPSHOT_FILE": "/tmp/s.json"}), "/data/or.db", "/srv/or"); got != "/tmp/s.json" {
		t.Fatalf("explicit = %s", got)
	}
	if got := DBPath(none, "/srv/nv"); got != "/srv/nv/metrics.db" {
		t.Fatalf("db default = %s", got)
	}
	if got := DBPath(set(map[string]string{"METRICS_DB": "/x/m.db"}), "/srv/nv"); got != "/x/m.db" {
		t.Fatalf("db env = %s", got)
	}
	for in, want := range map[string]time.Duration{"": 60 * time.Second, "5": 5 * time.Second, " 7 ": 7 * time.Second, "0.5": 500 * time.Millisecond, "0": time.Nanosecond, "1e1": 10 * time.Second, "-3": time.Nanosecond} {
		got, err := PersistInterval(set(map[string]string{"METRICS_PERSIST_SEC": in}))
		if err != nil || got != want {
			t.Errorf("PersistInterval(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"abc", "nan", "5s"} {
		if _, err := PersistInterval(set(map[string]string{"METRICS_PERSIST_SEC": bad})); err == nil {
			t.Errorf("PersistInterval(%q) must fail", bad)
		}
	}
}

func TestC_CONTRACT_042_snapshot_write_failure_is_swallowed(t *testing.T) {
	clk := newFakeClock()
	path := filepath.Join(t.TempDir(), "missing-dir", "snap.json")
	r := newJS(t, ProfileNous, clk, path, time.Nanosecond)
	clk.Advance(time.Second)
	r.Record(Request{Model: "m", Status: 200}) // must not panic or fail
	if r.JSON().PersistErrors() == 0 {
		t.Fatal("write failure should be counted")
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("snapshot must not exist")
	}
	if x, _, _, _ := r.JSON().Counters(); x != 1 {
		t.Fatal("counters must survive a failed write")
	}
	_ = r.Close()
}

func TestC_METRICS_016_concurrent_records_and_persist_race(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snap.json")
	r := newJS(t, ProfileNous, RealClock{}, path, 20*time.Millisecond)
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				r.Record(Request{Model: fmt.Sprintf("m%d", w%3), KeyLabel: "k", Status: 200, Streaming: true, PromptTokens: 1})
				r.RecordTokens(TokenUsage{Model: fmt.Sprintf("m%d", w%3), KeyLabel: "k", CompletionTokens: 1, LatencyMs: Float(1)})
				r.JSON().PerModelSummary()
				r.JSON().RecentActivity(10, 0)
				r.JSON().HourlyChart(3)
				if i == 30 {
					_ = r.Flush()
				}
			}
		}(w)
	}
	wg.Wait()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	reqs, tin, tout, _ := r.JSON().Counters()
	if reqs != 480 || tin != 480 || tout != 480 {
		t.Fatalf("counters = %d %d %d", reqs, tin, tout)
	}
	var got int64
	if err := json.Unmarshal(readSnapshot(t, path)["requests"], &got); err != nil || got != 480 {
		t.Fatalf("final snapshot requests = %d (%v)", got, err)
	}
}

func TestC_METRICS_016_run_waits_for_ctx_and_flushes(t *testing.T) {
	clk := newFakeClock()
	path := filepath.Join(t.TempDir(), "snap.json")
	r := newJS(t, ProfileNous, clk, path, time.Hour)
	r.Record(Request{Model: "m", Status: 200})
	ctx, cancel := contextWithCancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _ = r.Run(ctx) }()
	cancel()
	wg.Wait()
	var got int64
	if err := json.Unmarshal(readSnapshot(t, path)["requests"], &got); err != nil || got != 1 {
		t.Fatalf("Run exit flush: requests = %d (%v)", got, err)
	}
}
