// Parity: nvidia-python/src/metrics.py:29-633 | METRICS-009, CONTRACT-042
package metrics

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestC_METRICS_009_schema_ddl_golden(t *testing.T) {
	clk := newFakeClock()
	r, path := newNvidia(t, clk, nil)
	if err := r.Flush(); err != nil {
		t.Fatal(err)
	}
	db := roDB(t, path)
	rows, err := db.Query("SELECT name, sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for rows.Next() {
		var n, s string
		if err := rows.Scan(&n, &s); err != nil {
			t.Fatal(err)
		}
		got[n] = s
	}
	rows.Close()
	want := goldenSchema(t)
	for n, s := range want {
		if got[n] != s {
			t.Errorf("DDL mismatch for %s:\n got: %q\nwant: %q", n, got[n], s)
		}
	}
	for n := range got {
		if _, ok := want[n]; !ok {
			t.Errorf("unexpected schema object %s", n)
		}
	}
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q (%v), want wal", mode, err)
	}
	// Column list of the requests table, in order.
	cols := []string{"id", "ts", "method", "path", "model", "key_label", "streaming", "status_code", "latency_ms",
		"prompt_tokens", "completion_tokens", "cached_tokens", "total_tokens", "was_rate_limited", "retries",
		"request_bytes", "pacing_ms", "ttft_ms"}
	pr, err := db.Query("PRAGMA table_info(requests)")
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	i := 0
	for pr.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := pr.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		if i >= len(cols) || cols[i] != name {
			t.Fatalf("column %d = %s, want %v", i, name, cols)
		}
		i++
	}
	if i != len(cols) {
		t.Fatalf("got %d columns, want %d", i, len(cols))
	}
}

// legacyRequestsDDL is the recorded requests table without the two columns the
// original migrates in (total_tokens, ttft_ms). It is derived from the golden,
// never from a real database file.
func legacyRequestsDDL(t *testing.T) string {
	t.Helper()
	s := goldenSchema(t)["requests"]
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "total_tokens") || strings.Contains(l, "ttft_ms") {
			continue
		}
		keep = append(keep, l)
	}
	out := strings.Join(keep, "\n")
	// the last column line lost its comma-less terminator position: fix "pacing_ms ... DEFAULT 0,"
	out = strings.Replace(out, "pacing_ms         REAL    DEFAULT 0,", "pacing_ms         REAL    DEFAULT 0", 1)
	return out
}

func TestC_METRICS_009_migration_adds_columns_to_fixture_db(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(legacyRequestsDDL(t)); err != nil {
		t.Fatalf("legacy ddl: %v\n%s", err, legacyRequestsDDL(t))
	}
	if _, err := db.Exec(`INSERT INTO requests (ts, method, path, model, key_label, streaming, status_code, latency_ms, prompt_tokens, completion_tokens)
	                      VALUES (?, 'POST', '/v1/chat/completions', 'old-model', 'key1', 0, 200, 12.5, 3, 4)`, float64(t0-100)); err != nil {
		t.Fatal(err)
	}
	db.Close()

	clk := newFakeClock()
	r, err := New(Config{Profile: ProfileNvidia, DBPath: path, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	rows := r.SQL().RecentRequests(10, 0)
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	n := len(rows[0].Cols)
	if rows[0].Cols[n-2] != "total_tokens" || rows[0].Cols[n-1] != "ttft_ms" {
		t.Fatalf("migrated columns not appended at the end: %v", rows[0].Cols)
	}
	if v, _ := rows[0].Get("total_tokens"); intVal(t, v) != 0 {
		t.Fatalf("total_tokens default = %v", v)
	}
	if v, _ := rows[0].Get("ttft_ms"); v.(float64) != 0 {
		t.Fatalf("ttft_ms default = %v", v)
	}
	// New rows work on the migrated table and the JSON keeps column order.
	r.Record(Request{Model: "new", PromptTokens: 1, CompletionTokens: 2})
	rows = r.SQL().RecentRequests(10, 0)
	b, err := json.Marshal(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), `{"id":2,"ts":`) || !strings.HasSuffix(string(b), `"total_tokens":3,"ttft_ms":0}`) {
		t.Fatalf("row json = %s", b)
	}
}

func TestC_METRICS_009_reads_python_written_fixture_db(t *testing.T) {
	// A database laid out and filled the way the Python wrapper does it: the
	// recorded DDL plus rows with REAL timestamps, including rows with NULL
	// optional columns.
	path := filepath.Join(t.TempDir(), "py.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"requests", "model_status", "rate_limit_events"} {
		if _, err := db.Exec(goldenSchema(t)[name]); err != nil {
			t.Fatal(err)
		}
	}
	ins := `INSERT INTO requests (ts, method, path, model, key_label, streaming, status_code, latency_ms, prompt_tokens,
	        completion_tokens, cached_tokens, total_tokens, was_rate_limited, retries, request_bytes, pacing_ms, ttft_ms)
	        VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	for i := 0; i < 4; i++ {
		_, err := db.Exec(ins, float64(t0-10-i), "POST", "/v1/chat/completions", "m", "key1", i%2, 200+300*(i%2), 100.0*float64(i+1), 10, 20, 5, 30, 0, 0, 100, 0.0, 40.0)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO model_status VALUES ('m1', 0, 404, 'gone', '/chat', ?)`, float64(t0-5)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO rate_limit_events (ts, key_label, model, retry_after_s) VALUES (?, 'key1', 'm', 7)`, float64(t0-5)); err != nil {
		t.Fatal(err)
	}
	db.Close()

	clk := newFakeClock()
	r, err := New(Config{Profile: ProfileNvidia, DBPath: path, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	s, err := r.SQL().Summary("24h")
	if err != nil {
		t.Fatal(err)
	}
	if s.TotalRequests != 4 || s.TotalTokens != 120 || s.CachedTokens != 20 || s.Errors != 2 || s.StreamingCount != 2 {
		t.Fatalf("summary = %+v", s)
	}
	if s.AvgLatencyMs != 250.0 || s.ErrorRate != 0.5 || s.AvgTtftMs != 40.0 {
		t.Fatalf("summary math = %+v", s)
	}
	ev := r.SQL().RateLimitEvents(5)
	if len(ev) != 1 {
		t.Fatalf("events = %d", len(ev))
	}
	if v, _ := ev[0].Get("scope"); v != "key" {
		t.Fatalf("scope default = %v", v)
	}
	if v, _ := ev[0].Get("detected_limit"); v != nil {
		t.Fatalf("detected_limit = %v, want null", v)
	}
	un := r.SQL().UnavailableModelsDetailed()
	if len(un) != 1 || un[0].Model != "m1" || *un[0].LastStatus != 404 || *un[0].Reason != "gone" {
		t.Fatalf("unavailable = %+v", un)
	}
}

func TestC_METRICS_009_record_defaults_and_total_tokens(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	r.Record(Request{Model: "m"})
	r.Record(Request{Method: "GET", Path: "/x", Model: "m", Status: 429, KeyLabel: "key2", Streaming: true,
		LatencyMs: Float(12), PromptTokens: 5, CompletionTokens: 6, CachedTokens: 2, WasRateLimited: true,
		Retries: 3, RequestBytes: 99, PacingMs: 1.5, TtftMs: 7})
	r.Record(Request{Model: "m", PromptTokens: 5, CompletionTokens: 6, TotalTokens: 100})
	rows := r.SQL().RecentRequests(10, 0)
	if len(rows) != 3 {
		t.Fatalf("rows=%d", len(rows))
	}
	// same ts: ORDER BY ts DESC is unspecified for ties, so index by id.
	byID := map[int64]Row{}
	for _, row := range rows {
		v, _ := row.Get("id")
		byID[intVal(t, v)] = row
	}
	get := func(id int64, col string) interface{} { v, _ := byID[id].Get(col); return v }
	if get(1, "method") != "POST" || intVal(t, get(1, "status_code")) != 200 || get(1, "latency_ms").(float64) != 0 ||
		intVal(t, get(1, "prompt_tokens")) != 0 || intVal(t, get(1, "total_tokens")) != 0 || get(1, "key_label") != "" || get(1, "path") != "" {
		t.Fatalf("defaults row = %#v", byID[1])
	}
	if get(2, "method") != "GET" || intVal(t, get(2, "status_code")) != 429 || intVal(t, get(2, "streaming")) != 1 ||
		intVal(t, get(2, "was_rate_limited")) != 1 || intVal(t, get(2, "total_tokens")) != 11 || // prompt+completion when not given
		intVal(t, get(2, "request_bytes")) != 99 || get(2, "pacing_ms").(float64) != 1.5 || get(2, "ttft_ms").(float64) != 7 {
		t.Fatalf("explicit row = %#v", byID[2])
	}
	if intVal(t, get(3, "total_tokens")) != 100 {
		t.Fatalf("given total_tokens must win: %#v", byID[3])
	}
}

// seedSummaryDataset records 100 requests. Request i (1..100) happens at
// T0-(100-i)*60 s. See the expectations in the tests for the arithmetic.
func seedSummaryDataset(t *testing.T, r *Recorder, clk *fakeClock) {
	t.Helper()
	for i := 1; i <= 100; i++ {
		clk.Set(t0 - int64(100-i)*60)
		model, key := "m1", "key1"
		if i > 60 {
			model, key = "m2", "key2"
			if i%2 == 0 {
				key = "key3"
			}
		}
		status := 200
		if i%10 == 0 {
			status = 500
		}
		req := Request{
			Model: model, KeyLabel: key, Status: status, LatencyMs: Float(float64(i)),
			PromptTokens: 10, CompletionTokens: 20, CachedTokens: 3, TotalTokens: 30,
			WasRateLimited: i%25 == 0,
		}
		if i%20 == 0 {
			req.Retries = 2
		}
		if i%4 == 0 {
			req.PacingMs = 7.5
		}
		if i%2 == 0 {
			req.Streaming = true
			req.TtftMs = float64(i)
		}
		r.Record(req)
	}
	clk.Set(t0)
}

func TestC_METRICS_009_summary_math_golden(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	seedSummaryDataset(t, r, clk)
	s, err := r.SQL().Summary("24h")
	if err != nil {
		t.Fatal(err)
	}
	want := Summary{
		Window: "24h", TotalRequests: 100, PromptTokens: 1000, CompletionTokens: 2000, CachedTokens: 300,
		TotalTokens: 3000, CacheHitPct: 10.0, AvgLatencyMs: 50.5,
		// nearest rank: offset = min(cnt-1, int(cnt*p)) -> the 96th and 100th smallest of 1..100
		P95LatencyMs: 96, P99LatencyMs: 100,
		RateLimitedCount: 4, TotalRetries: 10,
		TotalPacingMs: 188, // 25 * 7.5 = 187.5 -> Python round() half-even -> 188
		PacedRequests: 25, StreamingCount: 50, AvgTtftMs: 51.0,
		ReqPerMin: 2, ReqPer5Min: 6, ReqPerHour: 61, ReqPerDay: 100,
		Errors: 10, ErrorRate: 0.1,
	}
	if s != want {
		t.Fatalf("summary mismatch\n got: %+v\nwant: %+v", s, want)
	}
}

func TestC_METRICS_009_summary_json_key_order_and_empty_on_error(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	r.Record(Request{Model: "m", LatencyMs: Float(10)})
	b := r.SQL().SummaryJSON("1h")
	keys := []string{"window", "total_requests", "prompt_tokens", "completion_tokens", "cached_tokens", "total_tokens",
		"cache_hit_pct", "avg_latency_ms", "p95_latency_ms", "p99_latency_ms", "rate_limited_count", "total_retries",
		"total_pacing_ms", "paced_requests", "streaming_count", "avg_ttft_ms", "req_per_min", "req_per_5min",
		"req_per_hour", "req_per_day", "errors", "error_rate"}
	pos := -1
	for _, k := range keys {
		i := strings.Index(string(b), `"`+k+`":`)
		if i <= pos {
			t.Fatalf("key %s out of order in %s", k, b)
		}
		pos = i
	}
	r.Close()
	if got := string(r.SQL().SummaryJSON("1h")); got != "{}" {
		t.Fatalf("summary after close = %s, want {}", got)
	}
}

func TestC_METRICS_009_summary_windows_and_unknown_window(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	seedSummaryDataset(t, r, clk)
	want := map[string]int64{"1m": 2, "5m": 6, "1h": 61, "24h": 100, "7d": 100, "30d": 100, "bogus": 100, "": 100}
	for w, n := range want {
		s, err := r.SQL().Summary(w)
		if err != nil {
			t.Fatal(err)
		}
		if s.TotalRequests != n || s.Window != w {
			t.Errorf("window %q: total_requests=%d window=%q, want %d", w, s.TotalRequests, s.Window, n)
		}
	}
	for w, secs := range map[string]int64{"1m": 60, "5m": 300, "1h": 3600, "24h": 86400, "7d": 604800, "30d": 2592000, "x": 86400} {
		if WindowSecs(w) != secs {
			t.Errorf("WindowSecs(%q) = %d, want %d", w, WindowSecs(w), secs)
		}
	}
}

func TestC_METRICS_009_summary_empty_and_single_row(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	s, _ := r.SQL().Summary("24h")
	if s != (Summary{Window: "24h"}) {
		t.Fatalf("empty summary = %+v", s)
	}
	r.Record(Request{Model: "m", LatencyMs: Float(42.26), PromptTokens: 1, CompletionTokens: 1})
	clk.Advance(6 * time.Second) // past the 5 s cache
	s, _ = r.SQL().Summary("24h")
	if s.P95LatencyMs != 42.3 || s.P99LatencyMs != 42.3 || s.AvgLatencyMs != 42.3 || s.TotalTokens != 2 {
		t.Fatalf("single row summary = %+v", s)
	}
	// rows with latency 0 are excluded from percentiles but counted in the average
	r.Record(Request{Model: "m"})
	clk.Advance(6 * time.Second)
	s, _ = r.SQL().Summary("24h")
	if s.P95LatencyMs != 42.3 || s.AvgLatencyMs != 21.1 || s.TotalRequests != 2 {
		t.Fatalf("zero-latency row handling = %+v", s)
	}
}

func TestC_METRICS_009_summary_cache_ttl_5s(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	r.Record(Request{Model: "m"})
	a, _ := r.SQL().Summary("24h")
	r.Record(Request{Model: "m"})
	clk.Advance(4 * time.Second)
	b, _ := r.SQL().Summary("24h")
	if a.TotalRequests != 1 || b.TotalRequests != 1 {
		t.Fatalf("cache must serve within 5 s: %d %d", a.TotalRequests, b.TotalRequests)
	}
	other, _ := r.SQL().Summary("1h") // cache is per window string
	if other.TotalRequests != 2 {
		t.Fatalf("1h window = %d", other.TotalRequests)
	}
	clk.Advance(2 * time.Second)
	c, _ := r.SQL().Summary("24h")
	if c.TotalRequests != 2 {
		t.Fatalf("after TTL = %d", c.TotalRequests)
	}
}

func TestC_METRICS_009_summary_cache_bounded(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	r.Record(Request{Model: "m"})
	st := r.SQL()
	for i := 0; i < 10000; i++ {
		if _, err := st.Summary(fmt.Sprintf("w%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	st.dbMu.Lock()
	n := len(st.cache)
	st.dbMu.Unlock()
	if n > summaryCacheMax {
		t.Fatalf("cache grew to %d > %d", n, summaryCacheMax)
	}
	// Expired entries are swept so new windows can be cached again.
	clk.Advance(6 * time.Second)
	if _, err := st.Summary("fresh"); err != nil {
		t.Fatal(err)
	}
	st.dbMu.Lock()
	_, ok := st.cache["fresh"]
	n = len(st.cache)
	st.dbMu.Unlock()
	if !ok || n > summaryCacheMax {
		t.Fatalf("after expiry sweep: cached=%v len=%d", ok, n)
	}
	// Echoed window is unchanged for uncached overflow keys.
	s, _ := st.Summary("zzz-weird")
	if s.Window != "zzz-weird" {
		t.Fatalf("window echo = %q", s.Window)
	}
}

func TestC_METRICS_009_per_model_rows(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	seedSummaryDataset(t, r, clk)
	rows, err := r.SQL().PerModel("24h")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Model != "m1" || rows[1].Model != "m2" {
		t.Fatalf("rows = %+v", rows)
	}
	m1 := ModelRow{
		Model: "m1", Requests: 60, TotalTokens: 1800, PromptTokens: 600, CompletionTokens: 1200, CachedTokens: 180,
		AvgLatencyMs: 30.5, MaxLatencyMs: 60, RateLimited: 2, TotalRetries: 6, SuccessCount: 54, ErrorCount: 6,
		StreamingCount: 30, KeysUsed: 1, LastTs: float64(t0 - 40*60), FirstTs: float64(t0 - 99*60), AvgTtftMs: 31.0,
		NonStreamingCount: 30, SuccessRate: 90.0, AvgTotalTokens: 30, AvgOutputTokens: 20, CacheHitPct: 10.0,
	}
	if rows[0] != m1 {
		t.Fatalf("m1\n got: %+v\nwant: %+v", rows[0], m1)
	}
	m2 := ModelRow{
		Model: "m2", Requests: 40, TotalTokens: 1200, PromptTokens: 400, CompletionTokens: 800, CachedTokens: 120,
		AvgLatencyMs: 80.5, MaxLatencyMs: 100, RateLimited: 2, TotalRetries: 4, SuccessCount: 36, ErrorCount: 4,
		StreamingCount: 20, KeysUsed: 2, LastTs: float64(t0), FirstTs: float64(t0 - 39*60), AvgTtftMs: 81.0,
		NonStreamingCount: 20, SuccessRate: 90.0, AvgTotalTokens: 30, AvgOutputTokens: 20, CacheHitPct: 10.0,
	}
	if rows[1] != m2 {
		t.Fatalf("m2\n got: %+v\nwant: %+v", rows[1], m2)
	}
	b, _ := json.Marshal(rows[0])
	if !strings.HasPrefix(string(b), `{"model":"m1","requests":60,"total_tokens":1800,`) ||
		!strings.Contains(string(b), `"avg_ttft_ms":31,"non_streaming_count":30,"success_rate":90,"avg_total_tokens":30,"avg_output_tokens":20,"cache_hit_pct":10}`) {
		t.Fatalf("json order = %s", b)
	}
}

func TestC_METRICS_009_per_key_rows_exclude_none_and_exhausted(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	seedSummaryDataset(t, r, clk)
	r.Record(Request{Model: "m", KeyLabel: "none"})
	r.Record(Request{Model: "m", KeyLabel: "exhausted"})
	rows, err := r.SQL().PerKey("24h")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %+v", rows)
	}
	by := map[string]KeyRow{}
	for _, k := range rows {
		by[k.KeyLabel] = k
	}
	if rows[0].KeyLabel != "key1" {
		t.Fatalf("ordered by requests desc, got %v first", rows[0].KeyLabel)
	}
	if by["key1"] != (KeyRow{KeyLabel: "key1", Requests: 60, TotalTokens: 1800, PromptTokens: 600, CompletionTokens: 1200, CachedTokens: 180, AvgLatencyMs: 30.5, RateLimitedCount: 2, TotalRetries: 6}) {
		t.Fatalf("key1 = %+v", by["key1"])
	}
	if by["key2"] != (KeyRow{KeyLabel: "key2", Requests: 20, TotalTokens: 600, PromptTokens: 200, CompletionTokens: 400, CachedTokens: 60, AvgLatencyMs: 80.0, RateLimitedCount: 1, TotalRetries: 0}) {
		t.Fatalf("key2 = %+v", by["key2"])
	}
	if by["key3"] != (KeyRow{KeyLabel: "key3", Requests: 20, TotalTokens: 600, PromptTokens: 200, CompletionTokens: 400, CachedTokens: 60, AvgLatencyMs: 81.0, RateLimitedCount: 1, TotalRetries: 4}) {
		t.Fatalf("key3 = %+v", by["key3"])
	}
}

func TestC_METRICS_009_charts_buckets(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	// ages in seconds before "now" -> bucket index (hour_ago)
	for _, c := range []struct {
		age   int64
		model string
		tok   int64
		rl    bool
	}{
		{10, "a", 5, false},     // hour_ago 1
		{3599, "a", 7, true},    // hour_ago 1
		{3600, "b", 11, false},  // exactly on the boundary: start of bucket 1 (ts >= now-3600)
		{3601, "a", 13, false},  // hour_ago 2
		{9000, "a", 17, true},   // hour_ago 3
		{20000, "a", 19, false}, // outside a 3 h chart
	} {
		clk.Set(t0 - c.age)
		r.Record(Request{Model: c.model, PromptTokens: c.tok, TotalTokens: c.tok, WasRateLimited: c.rl})
	}
	clk.Set(t0)
	hours, err := r.SQL().HourlyChart(3)
	if err != nil {
		t.Fatal(err)
	}
	want := []HourPoint{
		{Requests: 1, TotalTokens: 17, RateLimited: 1, HourAgo: 3},
		{Requests: 1, TotalTokens: 13, RateLimited: 0, HourAgo: 2},
		{Requests: 3, TotalTokens: 23, RateLimited: 1, HourAgo: 1},
	}
	if fmt.Sprint(hours) != fmt.Sprint(want) {
		t.Fatalf("hourly = %+v want %+v", hours, want)
	}
	b, _ := json.Marshal(hours[0])
	if string(b) != `{"requests":1,"total_tokens":17,"rate_limited":1,"hour_ago":3}` {
		t.Fatalf("hourly json = %s", b)
	}
	days, _ := r.SQL().DailyChart(2)
	if len(days) != 2 || days[0].DayAgo != 2 || days[1].DayAgo != 1 || days[1].Requests != 6 {
		t.Fatalf("daily = %+v", days)
	}
	b, _ = json.Marshal(days[1])
	if !strings.HasSuffix(string(b), `"day_ago":1}`) {
		t.Fatalf("daily json = %s", b)
	}
	ts, _ := r.SQL().ModelTimeseries("b", 2)
	if len(ts) != 2 || ts[0].HourAgo != 2 || ts[1].HourAgo != 1 || ts[1].Requests != 1 || ts[1].TotalTokens != 11 || ts[0].Requests != 0 {
		t.Fatalf("timeseries = %+v", ts)
	}
	b, _ = json.Marshal(ts[1])
	if string(b) != `{"hour_ago":1,"requests":1,"total_tokens":11,"rate_limited":0}` {
		t.Fatalf("timeseries json = %s", b)
	}
	if z, _ := r.SQL().HourlyChart(0); len(z) != 0 {
		t.Fatalf("hours=0 must be empty, got %v", z)
	}
	if z, _ := r.SQL().HourlyChart(-4); len(z) != 0 {
		t.Fatalf("hours<0 must be empty, got %v", z)
	}
	if _, err := r.SQL().HourlyChart(maxBuckets + 1); err == nil {
		t.Fatal("absurd bucket counts must be refused")
	}
}

func TestC_METRICS_009_total_counts_avg_latency_and_exhaustions(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	r.Record(Request{Model: "m", LatencyMs: Float(10), TotalTokens: 7, WasRateLimited: true})
	r.Record(Request{Model: "m", LatencyMs: Float(15), TotalTokens: 8})
	r.SQL().RecordRateLimit(RateLimit{KeyLabel: "key1", Model: "m", RetryAfterS: 5})
	r.SQL().RecordRateLimit(RateLimit{KeyLabel: "key2", Model: "m", Scope: "model", DetectedLimit: i64(40), RotatedTo: str("key3"), ObservedRPM: i64(41)})
	if got := r.SQL().TotalCounts(); got != (TotalCounts{AllTimeRequests: 2, AllTimeTokens: 15, AllTimeRLRequests: 1, AllTimeRLEvents: 2}) {
		t.Fatalf("totals = %+v", got)
	}
	if got := r.SQL().AvgLatency24h(); got != 12 { // CAST(12.5 AS INTEGER)
		t.Fatalf("avg latency = %d", got)
	}
	if got := r.SQL().ExhaustionCount24h(); got != 2 {
		t.Fatalf("exhaustions = %d", got)
	}
	if got := r.SQL().RateLimitSummary("24h"); got != (RateLimitSummary{KeyEvents: 1, ModelEvents: 1, Total: 2}) {
		t.Fatalf("rate limit summary = %+v", got)
	}
	ev := r.SQL().RateLimitEvents(10)
	if len(ev) != 2 {
		t.Fatalf("events = %d", len(ev))
	}
	b, _ := json.Marshal(ev[1])
	if !strings.Contains(string(b), `"key_label":"key1","model":"m","retry_after_s":5,"detected_limit":null,"rotated_to":null,"scope":"key","observed_rpm":null}`) {
		t.Fatalf("event json = %s", b)
	}
}

func TestC_METRICS_009_model_status_upsert(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, nil)
	s := r.SQL()
	if err := s.SetModelStatus("m1", false, i64(404), str("not found"), str("/v1/chat/completions")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelStatus("m2", true, i64(200), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.UnavailableModels(); len(got) != 1 {
		t.Fatalf("unavailable = %v", got)
	}
	clk.Advance(time.Minute)
	if err := s.SetModelStatus("m1", true, i64(200), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.UnavailableModels(); len(got) != 0 {
		t.Fatalf("unavailable after upsert = %v", got)
	}
	st := s.ModelStatus()
	if len(st) != 2 || st[0].Model != "m1" || *st[0].OK != 1 || st[0].Reason != nil || *st[0].CheckedAt != float64(t0+60) {
		t.Fatalf("status = %+v", st)
	}
}

func TestC_METRICS_009_reset_all(t *testing.T) {
	clk := newFakeClock()
	r, path := newNvidia(t, clk, nil)
	r.Record(Request{Model: "m"})
	r.Record(Request{Model: "m"})
	r.SQL().RecordRateLimit(RateLimit{KeyLabel: "k"})
	_ = r.SQL().SetModelStatus("m", true, nil, nil, nil)
	req, rl, err := r.SQL().ResetAll()
	if err != nil || req != 2 || rl != 1 {
		t.Fatalf("reset = %d %d %v", req, rl, err)
	}
	db := roDB(t, path)
	if countRows(t, db, "requests") != 0 || countRows(t, db, "rate_limit_events") != 0 {
		t.Fatal("rows remain after reset")
	}
	if countRows(t, db, "model_status") != 1 {
		t.Fatal("reset_all must keep model_status")
	}
	if s, _ := r.SQL().Summary("24h"); s.TotalRequests != 0 {
		t.Fatal("summary cache must be cleared by reset")
	}
}

func TestC_METRICS_009_commit_cadence_50_writes_and_30s(t *testing.T) {
	clk := newFakeClock()
	r, path := newNvidia(t, clk, nil)
	s := r.SQL()
	db := roDB(t, path)
	for i := 0; i < 49; i++ {
		r.Record(Request{Model: "m"})
	}
	s.Step()
	if s.Pending() != 0 {
		t.Fatalf("pending = %d", s.Pending())
	}
	if n := countRows(t, db, "requests"); n != 0 || s.Commits() != 0 {
		t.Fatalf("49 writes must stay uncommitted: committed rows=%d commits=%d", n, s.Commits())
	}
	r.Record(Request{Model: "m"}) // the 50th write
	s.Step()
	if n := countRows(t, db, "requests"); n != 50 || s.Commits() != 1 {
		t.Fatalf("50th write commits: rows=%d commits=%d", n, s.Commits())
	}
	for i := 0; i < 10; i++ {
		r.Record(Request{Model: "m"})
	}
	s.Step()
	if n := countRows(t, db, "requests"); n != 50 {
		t.Fatalf("10 more writes must wait: %d", n)
	}
	clk.Advance(29 * time.Second)
	s.Step()
	if n := countRows(t, db, "requests"); n != 50 {
		t.Fatalf("29 s must not commit: %d", n)
	}
	clk.Advance(time.Second)
	s.Step()
	if n := countRows(t, db, "requests"); n != 60 {
		t.Fatalf("30 s commit: rows=%d", n)
	}
	// A single drain of 100 queued writes commits at the 100th write only
	// (counter%50==0 after 10 uncommitted writes were flushed: writes 61..110 -> commit at 100).
	for i := 0; i < 50; i++ {
		r.Record(Request{Model: "m"})
	}
	before := s.Commits()
	s.Step()
	if s.Commits() != before+1 {
		t.Fatalf("expected one commit at write 100, commits %d -> %d", before, s.Commits())
	}
	if n := countRows(t, db, "requests"); n != 100 {
		t.Fatalf("rows at write 100 = %d", n)
	}
}

func TestC_METRICS_009_reads_see_uncommitted_rows_of_the_same_connection(t *testing.T) {
	clk := newFakeClock()
	r, path := newNvidia(t, clk, nil)
	r.Record(Request{Model: "m", PromptTokens: 1})
	s, _ := r.SQL().Summary("24h") // drains the queue first
	if s.TotalRequests != 1 {
		t.Fatalf("read-your-writes violated: %+v", s)
	}
	if n := countRows(t, roDB(t, path), "requests"); n != 0 {
		t.Fatalf("other connections must not see uncommitted rows, saw %d", n)
	}
}

func TestC_METRICS_009_prune_30_days_manual_and_daily(t *testing.T) {
	clk := newFakeClock()
	r, path := newNvidia(t, clk, nil)
	s := r.SQL()
	day := int64(86400)
	for _, age := range []int64{31 * day, 29 * day, 1 * day} {
		clk.Set(t0 - age)
		r.Record(Request{Model: "m"})
		s.RecordRateLimit(RateLimit{KeyLabel: "k"})
		_ = s.SetModelStatus(fmt.Sprintf("m-%d", age), true, nil, nil, nil)
	}
	clk.Set(t0)
	if err := s.Prune(30); err != nil {
		t.Fatal(err)
	}
	db := roDB(t, path)
	if countRows(t, db, "requests") != 2 || countRows(t, db, "rate_limit_events") != 2 || countRows(t, db, "model_status") != 2 {
		t.Fatalf("prune(30) left req=%d rl=%d ms=%d", countRows(t, db, "requests"), countRows(t, db, "rate_limit_events"), countRows(t, db, "model_status"))
	}
	// the daily prune fires 24 h after start and uses the 30-day horizon
	clk.Set(t0 + 24*3600 - 1)
	s.Step()
	if countRows(t, db, "requests") != 2 {
		t.Fatal("prune must not run before 24 h")
	}
	clk.Set(t0 + day + 1) // the 29-day-old row is now just over 30 days old
	s.Step()
	if n := countRows(t, db, "requests"); n != 1 {
		t.Fatalf("daily prune left %d requests", n)
	}
}

func TestC_METRICS_009_queue_full_drops_and_counts_never_blocks(t *testing.T) {
	clk := newFakeClock()
	r, _ := newNvidia(t, clk, func(c *Config) { c.QueueSize = 5 })
	s := r.SQL()
	accepted := 0
	for i := 0; i < 8; i++ {
		if r.Record(Request{Model: "m"}) {
			accepted++
		}
	}
	if accepted != 5 || s.Dropped() != 3 || s.Pending() != 5 {
		t.Fatalf("accepted=%d dropped=%d pending=%d", accepted, s.Dropped(), s.Pending())
	}
	// Record must not wait for the database: hold the DB mutex and record.
	s.dbMu.Lock()
	var finished atomic.Bool
	go func() {
		r.Record(Request{Model: "m"})
		s.RecordRateLimit(RateLimit{KeyLabel: "k"})
		finished.Store(true)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for !finished.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	blocked := !finished.Load()
	s.dbMu.Unlock()
	if blocked {
		t.Fatal("Record blocked on the database mutex")
	}
	if s.Dropped() != 5 {
		t.Fatalf("dropped = %d", s.Dropped())
	}
	s.Step()
	if sum, _ := s.Summary("24h"); sum.TotalRequests != 5 {
		t.Fatalf("persisted = %d, want the 5 accepted", sum.TotalRequests)
	}
}

func TestC_METRICS_009_hooks_on_request_and_rate_limit(t *testing.T) {
	clk := newFakeClock()
	var evs []RequestEvent
	var rls []RateLimitEvent
	r, _ := newNvidia(t, clk, func(c *Config) {
		c.OnRequest = func(e RequestEvent) { evs = append(evs, e) }
		c.OnRateLimit = func(e RateLimitEvent) { rls = append(rls, e) }
	})
	r.Record(Request{Model: "m", KeyLabel: "key1", Streaming: true, WasRateLimited: true, PromptTokens: 2, CompletionTokens: 3})
	r.SQL().RecordRateLimit(RateLimit{KeyLabel: "key1", Model: "m", RetryAfterS: 9})
	if len(evs) != 1 || len(rls) != 1 {
		t.Fatalf("hooks fired %d/%d", len(evs), len(rls))
	}
	b, _ := json.Marshal(evs[0])
	want := fmt.Sprintf(`{"ts":%d,"method":"POST","path":"","model":"m","key_label":"key1","streaming":1,"status_code":200,"latency_ms":0,"ttft_ms":0,"prompt_tokens":2,"completion_tokens":3,"cached_tokens":0,"total_tokens":5,"was_rate_limited":1,"retries":0,"request_bytes":0,"pacing_ms":0}`, t0)
	if string(b) != want {
		t.Fatalf("event json\n got: %s\nwant: %s", b, want)
	}
	b, _ = json.Marshal(rls[0])
	if string(b) != fmt.Sprintf(`{"ts":%d,"key_label":"key1","model":"m","retry_after_s":9,"detected_limit":null,"rotated_to":null,"scope":"key","observed_rpm":null}`, t0) {
		t.Fatalf("rl json = %s", b)
	}
}

func TestC_METRICS_009_concurrent_record_with_flusher_race(t *testing.T) {
	r, path := newNvidia(t, RealClock{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	var runWG sync.WaitGroup
	runWG.Add(1)
	go func() {
		defer runWG.Done()
		if err := r.Run(ctx); err != nil {
			t.Errorf("Run: %v", err)
		}
	}()
	const workers, per = 8, 200
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				r.Record(Request{Model: fmt.Sprintf("m%d", w%3), KeyLabel: "key1", LatencyMs: Float(float64(i + 1)), PromptTokens: 1, CompletionTokens: 1})
				if i%50 == 0 {
					r.SQL().Summary("1m")
					r.SQL().PerModel("1m")
				}
			}
		}(w)
	}
	wg.Wait()
	cancel()
	runWG.Wait()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if r.SQL().Dropped() != 0 {
		t.Fatalf("dropped = %d", r.SQL().Dropped())
	}
	if n := countRows(t, roDB(t, path), "requests"); n != workers*per {
		t.Fatalf("rows = %d, want %d", n, workers*per)
	}
	if r.Record(Request{Model: "late"}) {
		t.Fatal("Record after Close must be dropped")
	}
	if _, err := r.SQL().Summary("24h"); err != ErrClosed {
		t.Fatalf("Summary after Close = %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("Close not idempotent: %v", err)
	}
}

func TestC_METRICS_009_run_flushes_queue_in_background(t *testing.T) {
	r, path := newNvidia(t, RealClock{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	var exited atomic.Bool
	go func() { _ = r.Run(ctx); exited.Store(true) }()
	for i := 0; i < 50; i++ {
		r.Record(Request{Model: "m"})
	}
	deadline := time.Now().Add(5 * time.Second)
	for r.SQL().Pending() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if r.SQL().Pending() != 0 {
		t.Fatal("flusher did not drain the queue")
	}
	cancel()
	deadline = time.Now().Add(5 * time.Second)
	for !exited.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !exited.Load() {
		t.Fatal("Run did not return after cancel")
	}
	// the final flush at cancel committed everything
	if n := countRows(t, roDB(t, path), "requests"); n != 50 {
		t.Fatalf("rows after Run exit = %d", n)
	}
}

func TestC_CONTRACT_042_sqlite_metrics_survive_restart(t *testing.T) {
	clk := newFakeClock()
	path := filepath.Join(t.TempDir(), "metrics.db")
	r, err := New(Config{Profile: ProfileNvidia, DBPath: path, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	r.Record(Request{Model: "m", Status: 200, PromptTokens: 4, CompletionTokens: 6})
	r.Record(Request{Model: "m", Status: 502, Streaming: true}) // streaming error path
	r.Record(Request{Model: "m", Status: 429, KeyLabel: "exhausted"})
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r2, err := New(Config{Profile: ProfileNvidia, DBPath: path, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	s, _ := r2.SQL().Summary("24h")
	if s.TotalRequests != 3 || s.Errors != 2 || s.StreamingCount != 1 || s.TotalTokens != 10 {
		t.Fatalf("after restart: %+v", s)
	}
	if math.Abs(s.ErrorRate-0.6667) > 1e-9 {
		t.Fatalf("error_rate = %v", s.ErrorRate)
	}
}

func TestC_METRICS_009_dsn_and_profile_validation(t *testing.T) {
	if _, err := New(Config{Profile: "bogus"}); err == nil {
		t.Fatal("unknown profile must fail")
	}
	if _, err := New(Config{Profile: ProfileNvidia}); err == nil {
		t.Fatal("missing DBPath must fail")
	}
	if _, err := New(Config{Profile: ProfileNvidia, DBPath: "x?y"}); err == nil {
		t.Fatal("DBPath with '?' must fail")
	}
	r, _ := newNvidia(t, newFakeClock(), nil)
	if r.JSON() != nil || r.SQL() == nil || r.Profile() != ProfileNvidia {
		t.Fatal("backend selection by profile")
	}
	if r.RecordError() {
		t.Fatal("RecordError is openrouter-only")
	}
	if got := SchemaDDL(); len(got) != 13 {
		t.Fatalf("SchemaDDL statements = %d", len(got))
	}
}
