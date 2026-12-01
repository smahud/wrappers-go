// Parity: nvidia-python/src/metrics.py:210-603 | METRICS-009, CONTRACT-042
package metrics

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
)

// WindowSecs mirrors WINDOW_SECS; an unknown window means 24h.
func WindowSecs(window string) int64 {
	switch window {
	case "1m":
		return 60
	case "5m":
		return 300
	case "1h":
		return 3600
	case "24h":
		return 86400
	case "7d":
		return 604800
	case "30d":
		return 2592000
	}
	return 86400
}

// Summary is summary(window) with the original key order.
type Summary struct {
	Window           string  `json:"window"`
	TotalRequests    int64   `json:"total_requests"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CachedTokens     int64   `json:"cached_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	CacheHitPct      float64 `json:"cache_hit_pct"`
	AvgLatencyMs     float64 `json:"avg_latency_ms"`
	P95LatencyMs     float64 `json:"p95_latency_ms"`
	P99LatencyMs     float64 `json:"p99_latency_ms"`
	RateLimitedCount int64   `json:"rate_limited_count"`
	TotalRetries     int64   `json:"total_retries"`
	TotalPacingMs    int64   `json:"total_pacing_ms"`
	PacedRequests    int64   `json:"paced_requests"`
	StreamingCount   int64   `json:"streaming_count"`
	AvgTtftMs        float64 `json:"avg_ttft_ms"`
	ReqPerMin        int64   `json:"req_per_min"`
	ReqPer5Min       int64   `json:"req_per_5min"`
	ReqPerHour       int64   `json:"req_per_hour"`
	ReqPerDay        int64   `json:"req_per_day"`
	Errors           int64   `json:"errors"`
	ErrorRate        float64 `json:"error_rate"`
}

// SummaryJSON returns the summary as JSON; on any failure it returns "{}"
// exactly like the original ("exceptions return {}").
func (s *SQLStore) SummaryJSON(window string) []byte {
	sum, err := s.Summary(window)
	if err != nil {
		return []byte("{}")
	}
	b, err := marshalNoEscape(sum)
	if err != nil {
		return []byte("{}")
	}
	return b
}

func marshalNoEscape(v interface{}) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// readLocked locks the database, applies pending writes (read-your-writes on
// the single connection) and checks that the store is open.
func (s *SQLStore) readLocked() error {
	if s.closed {
		return ErrClosed
	}
	s.drainLocked()
	return nil
}

func nf(v sql.NullFloat64) float64 {
	if v.Valid {
		return v.Float64
	}
	return 0
}

func ni(v sql.NullFloat64) int64 {
	if v.Valid {
		return int64(v.Float64)
	}
	return 0
}

// Summary aggregates the window (cached 5 s per window string).
func (s *SQLStore) Summary(window string) (Summary, error) {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if err := s.readLocked(); err != nil {
		return Summary{}, err
	}
	nowT := s.clock.Now()
	if c, ok := s.cache[window]; ok && nowT.Sub(c.at) < summaryTTL {
		return c.val, nil
	}
	ctx := context.Background()
	now := unixSeconds(nowT)
	since := now - float64(WindowSecs(window))

	var total sql.NullInt64
	var prompt, completion, cached, totalTok, avgLat, rl, retries, pacing, paced, streaming, avgTtft, errs sql.NullFloat64
	err := s.conn.QueryRowContext(ctx, `
                SELECT COUNT(*)               AS total_requests,
                       SUM(prompt_tokens)     AS prompt_tokens,
                       SUM(completion_tokens) AS completion_tokens,
                       SUM(cached_tokens)     AS cached_tokens,
                       SUM(total_tokens)      AS total_tokens,
                       AVG(latency_ms)        AS avg_latency_ms,
                       SUM(was_rate_limited)  AS rate_limited_count,
                       SUM(retries)           AS total_retries,
                       SUM(pacing_ms)         AS total_pacing_ms,
                       SUM(CASE WHEN pacing_ms > 0 THEN 1 ELSE 0 END) AS paced_requests,
                       SUM(streaming)         AS streaming_count,
                       AVG(CASE WHEN streaming = 1 AND ttft_ms > 0 THEN ttft_ms ELSE NULL END) AS avg_ttft_ms,
                       SUM(CASE WHEN status_code >= 400 THEN 1 ELSE 0 END) AS errors
                  FROM requests WHERE ts >= ?`, since).Scan(
		&total, &prompt, &completion, &cached, &totalTok, &avgLat, &rl, &retries, &pacing, &paced, &streaming, &avgTtft, &errs)
	if err != nil {
		return Summary{}, err
	}
	totalRequests := total.Int64
	totalTokens := ni(totalTok)
	cachedTokens := ni(cached)
	cachePct := 0.0
	if totalTokens != 0 {
		cachePct = round1(float64(cachedTokens) / float64(totalTokens) * 100)
	}

	var cnt int64
	if err := s.conn.QueryRowContext(ctx, "SELECT COUNT(*) AS c FROM requests WHERE ts >= ? AND latency_ms > 0", since).Scan(&cnt); err != nil {
		return Summary{}, err
	}
	pctl := func(p float64) (float64, error) {
		if cnt == 0 {
			return 0, nil
		}
		off := int64(float64(cnt) * p)
		if cnt-1 < off {
			off = cnt - 1
		}
		var v sql.NullFloat64
		err := s.conn.QueryRowContext(ctx,
			"SELECT latency_ms FROM requests WHERE ts >= ? AND latency_ms > 0 ORDER BY latency_ms LIMIT 1 OFFSET ?",
			since, off).Scan(&v)
		if err != nil {
			return 0, err
		}
		return nf(v), nil
	}
	p95, err := pctl(0.95)
	if err != nil {
		return Summary{}, err
	}
	p99, err := pctl(0.99)
	if err != nil {
		return Summary{}, err
	}
	reqSince := func(secs float64) (int64, error) {
		var c int64
		err := s.conn.QueryRowContext(ctx, "SELECT COUNT(*) AS c FROM requests WHERE ts >= ?", now-secs).Scan(&c)
		return c, err
	}
	var r1m, r5m, r1h, r24h int64
	if r1m, err = reqSince(60); err != nil {
		return Summary{}, err
	}
	if r5m, err = reqSince(300); err != nil {
		return Summary{}, err
	}
	if r1h, err = reqSince(3600); err != nil {
		return Summary{}, err
	}
	if r24h, err = reqSince(86400); err != nil {
		return Summary{}, err
	}

	res := Summary{
		Window:           window,
		TotalRequests:    totalRequests,
		PromptTokens:     ni(prompt),
		CompletionTokens: ni(completion),
		CachedTokens:     cachedTokens,
		TotalTokens:      totalTokens,
		CacheHitPct:      cachePct,
		P95LatencyMs:     round1(p95),
		P99LatencyMs:     round1(p99),
		RateLimitedCount: ni(rl),
		TotalRetries:     ni(retries),
		PacedRequests:    ni(paced),
		StreamingCount:   ni(streaming),
		ReqPerMin:        r1m,
		ReqPer5Min:       r5m,
		ReqPerHour:       r1h,
		ReqPerDay:        r24h,
		Errors:           ni(errs),
	}
	if avgLat.Valid && avgLat.Float64 != 0 {
		res.AvgLatencyMs = round1(avgLat.Float64)
	}
	if pacing.Valid && pacing.Float64 != 0 {
		res.TotalPacingMs = roundInt(pacing.Float64)
	}
	if avgTtft.Valid && avgTtft.Float64 != 0 {
		res.AvgTtftMs = round1(avgTtft.Float64)
	}
	if totalRequests != 0 {
		res.ErrorRate = roundN(float64(res.Errors)/float64(totalRequests), 4)
	}
	s.storeSummaryLocked(window, res)
	return res, nil
}

// ModelRow is one get_per_model row (original key order).
type ModelRow struct {
	Model             string  `json:"model"`
	Requests          int64   `json:"requests"`
	TotalTokens       int64   `json:"total_tokens"`
	PromptTokens      int64   `json:"prompt_tokens"`
	CompletionTokens  int64   `json:"completion_tokens"`
	CachedTokens      int64   `json:"cached_tokens"`
	AvgLatencyMs      float64 `json:"avg_latency_ms"`
	MaxLatencyMs      float64 `json:"max_latency_ms"`
	RateLimited       int64   `json:"rate_limited"`
	TotalRetries      int64   `json:"total_retries"`
	SuccessCount      int64   `json:"success_count"`
	ErrorCount        int64   `json:"error_count"`
	StreamingCount    int64   `json:"streaming_count"`
	KeysUsed          int64   `json:"keys_used"`
	LastTs            float64 `json:"last_ts"`
	FirstTs           float64 `json:"first_ts"`
	AvgTtftMs         float64 `json:"avg_ttft_ms"`
	NonStreamingCount int64   `json:"non_streaming_count"`
	SuccessRate       float64 `json:"success_rate"`
	AvgTotalTokens    int64   `json:"avg_total_tokens"`
	AvgOutputTokens   int64   `json:"avg_output_tokens"`
	CacheHitPct       float64 `json:"cache_hit_pct"`
}

// PerModel is get_per_model(window): ordered by requests desc.
func (s *SQLStore) PerModel(window string) ([]ModelRow, error) {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if err := s.readLocked(); err != nil {
		return []ModelRow{}, err
	}
	since := unixSeconds(s.clock.Now()) - float64(WindowSecs(window))
	rows, err := s.conn.QueryContext(context.Background(), `
                SELECT model,
                       COUNT(*)                AS requests,
                       SUM(total_tokens)       AS total_tokens,
                       SUM(prompt_tokens)      AS prompt_tokens,
                       SUM(completion_tokens)  AS completion_tokens,
                       SUM(cached_tokens)      AS cached_tokens,
                       ROUND(AVG(latency_ms),1) AS avg_latency_ms,
                       ROUND(MAX(latency_ms),1) AS max_latency_ms,
                       SUM(was_rate_limited)   AS rate_limited,
                       SUM(retries)            AS total_retries,
                       SUM(CASE WHEN status_code <  400 THEN 1 ELSE 0 END) AS success_count,
                       SUM(CASE WHEN status_code >= 400 THEN 1 ELSE 0 END) AS error_count,
                       SUM(streaming)          AS streaming_count,
                       COUNT(DISTINCT key_label) AS keys_used,
                       MAX(ts)                 AS last_ts,
                       MIN(ts)                 AS first_ts,
                       ROUND(AVG(CASE WHEN streaming = 1 AND ttft_ms > 0 THEN ttft_ms ELSE NULL END), 1) AS avg_ttft_ms
                  FROM requests WHERE ts >= ?
                 GROUP BY model ORDER BY requests DESC`, since)
	if err != nil {
		return []ModelRow{}, err
	}
	defer rows.Close()
	out := []ModelRow{}
	for rows.Next() {
		var model sql.NullString
		var reqs int64
		var tot, prm, cmp, cch, avgLat, maxLat, rl, retr, succ, errc, strm, keys, lastTs, firstTs, ttft sql.NullFloat64
		if err := rows.Scan(&model, &reqs, &tot, &prm, &cmp, &cch, &avgLat, &maxLat, &rl, &retr, &succ, &errc, &strm, &keys, &lastTs, &firstTs, &ttft); err != nil {
			return []ModelRow{}, err
		}
		d := ModelRow{
			Model: model.String, Requests: reqs, TotalTokens: ni(tot), PromptTokens: ni(prm),
			CompletionTokens: ni(cmp), CachedTokens: ni(cch), AvgLatencyMs: nf(avgLat), MaxLatencyMs: nf(maxLat),
			RateLimited: ni(rl), TotalRetries: ni(retr), SuccessCount: ni(succ), ErrorCount: ni(errc),
			StreamingCount: ni(strm), KeysUsed: ni(keys), LastTs: nf(lastTs), FirstTs: nf(firstTs), AvgTtftMs: nf(ttft),
		}
		d.NonStreamingCount = reqs - d.StreamingCount
		if reqs != 0 {
			d.SuccessRate = round1(float64(d.SuccessCount) / float64(reqs) * 100)
			d.AvgTotalTokens = roundInt(float64(d.TotalTokens) / float64(reqs))
			d.AvgOutputTokens = roundInt(float64(d.CompletionTokens) / float64(reqs))
		}
		if d.TotalTokens != 0 {
			d.CacheHitPct = round1(float64(d.CachedTokens) / float64(d.TotalTokens) * 100)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return []ModelRow{}, err
	}
	return out, nil
}

// KeyRow is one get_per_key row.
type KeyRow struct {
	KeyLabel         string  `json:"key_label"`
	Requests         int64   `json:"requests"`
	TotalTokens      int64   `json:"total_tokens"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CachedTokens     int64   `json:"cached_tokens"`
	AvgLatencyMs     float64 `json:"avg_latency_ms"`
	RateLimitedCount int64   `json:"rate_limited_count"`
	TotalRetries     int64   `json:"total_retries"`
}

// PerKey is get_per_key(window), excluding the 'none' and 'exhausted' labels.
func (s *SQLStore) PerKey(window string) ([]KeyRow, error) {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if err := s.readLocked(); err != nil {
		return []KeyRow{}, err
	}
	since := unixSeconds(s.clock.Now()) - float64(WindowSecs(window))
	rows, err := s.conn.QueryContext(context.Background(), `
                SELECT key_label,
                       COUNT(*)                 AS requests,
                       SUM(total_tokens)        AS total_tokens,
                       SUM(prompt_tokens)       AS prompt_tokens,
                       SUM(completion_tokens)   AS completion_tokens,
                       SUM(cached_tokens)       AS cached_tokens,
                       ROUND(AVG(latency_ms),1) AS avg_latency_ms,
                       SUM(was_rate_limited)    AS rate_limited_count,
                       SUM(retries)             AS total_retries
                  FROM requests
                  WHERE ts >= ? AND key_label NOT IN ('none', 'exhausted')
                  GROUP BY key_label ORDER BY requests DESC`, since)
	if err != nil {
		return []KeyRow{}, err
	}
	defer rows.Close()
	out := []KeyRow{}
	for rows.Next() {
		var label sql.NullString
		var reqs int64
		var tot, prm, cmp, cch, avgLat, rl, retr sql.NullFloat64
		if err := rows.Scan(&label, &reqs, &tot, &prm, &cmp, &cch, &avgLat, &rl, &retr); err != nil {
			return []KeyRow{}, err
		}
		out = append(out, KeyRow{
			KeyLabel: label.String, Requests: reqs, TotalTokens: ni(tot), PromptTokens: ni(prm),
			CompletionTokens: ni(cmp), CachedTokens: ni(cch), AvgLatencyMs: nf(avgLat),
			RateLimitedCount: ni(rl), TotalRetries: ni(retr),
		})
	}
	if err := rows.Err(); err != nil {
		return []KeyRow{}, err
	}
	return out, nil
}

// timeBucket is one chart bucket before it is shaped into the typed rows.
type timeBucket struct {
	Requests    int64
	TotalTokens int64
	RateLimited int64
	Ago         int
}

// HourPoint is a get_hourly_chart row (key order of the original).
type HourPoint struct {
	Requests    int64 `json:"requests"`
	TotalTokens int64 `json:"total_tokens"`
	RateLimited int64 `json:"rate_limited"`
	HourAgo     int   `json:"hour_ago"`
}

// DayPoint is a get_daily_chart row.
type DayPoint struct {
	Requests    int64 `json:"requests"`
	TotalTokens int64 `json:"total_tokens"`
	RateLimited int64 `json:"rate_limited"`
	DayAgo      int   `json:"day_ago"`
}

// ModelHourPoint is a get_model_timeseries row.
type ModelHourPoint struct {
	HourAgo     int   `json:"hour_ago"`
	Requests    int64 `json:"requests"`
	TotalTokens int64 `json:"total_tokens"`
	RateLimited int64 `json:"rate_limited"`
}

// bucketize reproduces the per-bucket window queries of the original with a
// single scan: bucket i (n..1) is [now-i*bs, now-(i-1)*bs).
func (s *SQLStore) bucketize(bucketSecs float64, n int, model *string) ([]timeBucket, error) {
	if n <= 0 {
		return []timeBucket{}, nil
	}
	if n > maxBuckets {
		return []timeBucket{}, ErrRange
	}
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if err := s.readLocked(); err != nil {
		return []timeBucket{}, err
	}
	now := unixSeconds(s.clock.Now())
	lo := now - float64(n)*bucketSecs
	q := "SELECT ts, total_tokens, was_rate_limited FROM requests WHERE ts >= ? AND ts < ?"
	args := []interface{}{lo, now}
	if model != nil {
		q = "SELECT ts, total_tokens, was_rate_limited FROM requests WHERE model = ? AND ts >= ? AND ts < ?"
		args = []interface{}{*model, lo, now}
	}
	out := make([]timeBucket, n)
	for k := 0; k < n; k++ {
		out[k].Ago = n - k
	}
	rows, err := s.conn.QueryContext(context.Background(), q, args...)
	if err != nil {
		return []timeBucket{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var ts float64
		var tok, rl sql.NullFloat64
		if err := rows.Scan(&ts, &tok, &rl); err != nil {
			return []timeBucket{}, err
		}
		i, ok := bucketIndex(now, bucketSecs, n, ts)
		if !ok {
			continue
		}
		b := &out[n-i]
		b.Requests++
		b.TotalTokens += ni(tok)
		b.RateLimited += ni(rl)
	}
	if err := rows.Err(); err != nil {
		return []timeBucket{}, err
	}
	return out, nil
}

// bucketIndex finds i in [1,n] with now-i*bs <= ts < now-(i-1)*bs using the
// same float expressions as the original queries.
func bucketIndex(now, bs float64, n int, ts float64) (int, bool) {
	est := int(math.Ceil((now - ts) / bs))
	for cand := est + 1; cand >= est-1; cand-- {
		if cand < 1 || cand > n {
			continue
		}
		start := now - float64(cand)*bs
		end := now - float64(cand-1)*bs
		if ts >= start && ts < end {
			return cand, true
		}
	}
	return 0, false
}

// HourlyChart is get_hourly_chart(hours).
func (s *SQLStore) HourlyChart(hours int) ([]HourPoint, error) {
	b, err := s.bucketize(3600, hours, nil)
	out := make([]HourPoint, 0, len(b))
	for _, x := range b {
		out = append(out, HourPoint{Requests: x.Requests, TotalTokens: x.TotalTokens, RateLimited: x.RateLimited, HourAgo: x.Ago})
	}
	return out, err
}

// DailyChart is get_daily_chart(days).
func (s *SQLStore) DailyChart(days int) ([]DayPoint, error) {
	b, err := s.bucketize(86400, days, nil)
	out := make([]DayPoint, 0, len(b))
	for _, x := range b {
		out = append(out, DayPoint{Requests: x.Requests, TotalTokens: x.TotalTokens, RateLimited: x.RateLimited, DayAgo: x.Ago})
	}
	return out, err
}

// ModelTimeseries is get_model_timeseries(model, hours).
func (s *SQLStore) ModelTimeseries(model string, hours int) ([]ModelHourPoint, error) {
	b, err := s.bucketize(3600, hours, &model)
	out := make([]ModelHourPoint, 0, len(b))
	for _, x := range b {
		out = append(out, ModelHourPoint{HourAgo: x.Ago, Requests: x.Requests, TotalTokens: x.TotalTokens, RateLimited: x.RateLimited})
	}
	return out, err
}

// TotalCounts is get_total_counts().
type TotalCounts struct {
	AllTimeRequests   int64 `json:"all_time_requests"`
	AllTimeTokens     int64 `json:"all_time_tokens"`
	AllTimeRLRequests int64 `json:"all_time_rl_requests"`
	AllTimeRLEvents   int64 `json:"all_time_rl_events"`
}

// TotalCounts returns all-time counters (zeros on error, like the original).
func (s *SQLStore) TotalCounts() TotalCounts {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.readLocked() != nil {
		return TotalCounts{}
	}
	ctx := context.Background()
	var r, t, rl sql.NullFloat64
	if err := s.conn.QueryRowContext(ctx, "SELECT COUNT(*) AS total_requests, COALESCE(SUM(total_tokens), 0) AS total_tokens, COALESCE(SUM(was_rate_limited), 0) AS total_rl_requests FROM requests").Scan(&r, &t, &rl); err != nil {
		return TotalCounts{}
	}
	var ev int64
	if err := s.conn.QueryRowContext(ctx, "SELECT COUNT(*) AS c FROM rate_limit_events").Scan(&ev); err != nil {
		return TotalCounts{}
	}
	return TotalCounts{AllTimeRequests: ni(r), AllTimeTokens: ni(t), AllTimeRLRequests: ni(rl), AllTimeRLEvents: ev}
}

// AvgLatency24h is avg_latency_24h(): CAST(AVG(latency_ms) AS INTEGER).
func (s *SQLStore) AvgLatency24h() int64 {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.readLocked() != nil {
		return 0
	}
	since := unixSeconds(s.clock.Now()) - 86400
	var v sql.NullInt64
	if err := s.conn.QueryRowContext(context.Background(), "SELECT CAST(AVG(latency_ms) AS INTEGER) AS avg FROM requests WHERE ts >= ?", since).Scan(&v); err != nil {
		return 0
	}
	return v.Int64
}

// ExhaustionCount24h is exhaustion_count_24h().
func (s *SQLStore) ExhaustionCount24h() int64 {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.readLocked() != nil {
		return 0
	}
	since := unixSeconds(s.clock.Now()) - 86400
	var v int64
	if err := s.conn.QueryRowContext(context.Background(), "SELECT COUNT(*) AS cnt FROM rate_limit_events WHERE ts >= ?", since).Scan(&v); err != nil {
		return 0
	}
	return v
}

// RateLimitSummary is rate_limit_summary(window).
type RateLimitSummary struct {
	KeyEvents   int64 `json:"key_events"`
	ModelEvents int64 `json:"model_events"`
	Total       int64 `json:"total"`
}

// RateLimitSummary counts events by scope inside the window.
func (s *SQLStore) RateLimitSummary(window string) RateLimitSummary {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.readLocked() != nil {
		return RateLimitSummary{}
	}
	since := unixSeconds(s.clock.Now()) - float64(WindowSecs(window))
	rows, err := s.conn.QueryContext(context.Background(),
		"SELECT COALESCE(scope,'key') AS scope, COUNT(*) AS n FROM rate_limit_events WHERE ts >= ? GROUP BY scope", since)
	if err != nil {
		return RateLimitSummary{}
	}
	defer rows.Close()
	res := map[string]int64{}
	for rows.Next() {
		var scope sql.NullString
		var n int64
		if err := rows.Scan(&scope, &n); err != nil {
			return RateLimitSummary{}
		}
		res[scope.String] = n
	}
	if rows.Err() != nil {
		return RateLimitSummary{}
	}
	return RateLimitSummary{KeyEvents: res["key"], ModelEvents: res["model"], Total: res["key"] + res["model"]}
}

// Row is a "SELECT *" row with the column order of the table (the original
// builds dicts from cursor.description, so a migrated database keeps its
// physical column order).
type Row struct {
	Cols []string
	Vals []interface{}
}

// MarshalJSON renders the row as a JSON object in column order.
func (r Row) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, c := range r.Cols {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := marshalNoEscape(c)
		b.Write(k)
		b.WriteByte(':')
		v, err := marshalNoEscape(r.Vals[i])
		if err != nil {
			return nil, err
		}
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Get returns a column value.
func (r Row) Get(col string) (interface{}, bool) {
	for i, c := range r.Cols {
		if c == col {
			return r.Vals[i], true
		}
	}
	return nil, false
}

func (s *SQLStore) selectRows(query string, args ...interface{}) ([]Row, error) {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if err := s.readLocked(); err != nil {
		return []Row{}, err
	}
	rows, err := s.conn.QueryContext(context.Background(), query, args...)
	if err != nil {
		return []Row{}, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return []Row{}, err
	}
	out := []Row{}
	for rows.Next() {
		vals := make([]interface{}, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return []Row{}, err
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		out = append(out, Row{Cols: cols, Vals: vals})
	}
	if err := rows.Err(); err != nil {
		return []Row{}, err
	}
	return out, nil
}

// RecentRequests is recent_requests(limit, offset): newest first.
func (s *SQLStore) RecentRequests(limit, offset int) []Row {
	rows, _ := s.selectRows("SELECT * FROM requests ORDER BY ts DESC LIMIT ? OFFSET ?", limit, offset)
	return rows
}

// RateLimitEvents is rate_limit_events(limit): newest first.
func (s *SQLStore) RateLimitEvents(limit int) []Row {
	rows, _ := s.selectRows("SELECT * FROM rate_limit_events ORDER BY ts DESC LIMIT ?", limit)
	return rows
}

// ModelStatusRow is one model_status row.
type ModelStatusRow struct {
	Model      string   `json:"model"`
	OK         *int64   `json:"ok"`
	LastStatus *int64   `json:"last_status"`
	Reason     *string  `json:"reason"`
	Endpoint   *string  `json:"endpoint"`
	CheckedAt  *float64 `json:"checked_at"`
}

// ModelStatus is get_model_status() in table order (empty on error).
func (s *SQLStore) ModelStatus() []ModelStatusRow {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.readLocked() != nil {
		return []ModelStatusRow{}
	}
	rows, err := s.conn.QueryContext(context.Background(), "SELECT model, ok, last_status, reason, endpoint, checked_at FROM model_status")
	if err != nil {
		return []ModelStatusRow{}
	}
	defer rows.Close()
	out := []ModelStatusRow{}
	for rows.Next() {
		var model sql.NullString
		var ok, ls sql.NullInt64
		var reason, ep sql.NullString
		var at sql.NullFloat64
		if err := rows.Scan(&model, &ok, &ls, &reason, &ep, &at); err != nil {
			return []ModelStatusRow{}
		}
		r := ModelStatusRow{Model: model.String}
		if ok.Valid {
			r.OK = &ok.Int64
		}
		if ls.Valid {
			r.LastStatus = &ls.Int64
		}
		if reason.Valid {
			r.Reason = &reason.String
		}
		if ep.Valid {
			r.Endpoint = &ep.String
		}
		if at.Valid {
			r.CheckedAt = &at.Float64
		}
		out = append(out, r)
	}
	return out
}

// UnavailableModels is get_unavailable_models(): models with ok=0.
func (s *SQLStore) UnavailableModels() map[string]struct{} {
	out := map[string]struct{}{}
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.readLocked() != nil {
		return out
	}
	rows, err := s.conn.QueryContext(context.Background(), "SELECT model FROM model_status WHERE ok=0")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var m sql.NullString
		if rows.Scan(&m) == nil {
			out[m.String] = struct{}{}
		}
	}
	return out
}

// UnavailableDetail is one get_unavailable_models_detailed row.
type UnavailableDetail struct {
	Model      string  `json:"model"`
	LastStatus *int64  `json:"last_status"`
	Reason     *string `json:"reason"`
}

// UnavailableModelsDetailed is get_unavailable_models_detailed().
func (s *SQLStore) UnavailableModelsDetailed() []UnavailableDetail {
	out := []UnavailableDetail{}
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.readLocked() != nil {
		return out
	}
	rows, err := s.conn.QueryContext(context.Background(), "SELECT model, last_status, reason FROM model_status WHERE ok=0")
	if err != nil {
		return []UnavailableDetail{}
	}
	defer rows.Close()
	for rows.Next() {
		var m, reason sql.NullString
		var ls sql.NullInt64
		if rows.Scan(&m, &ls, &reason) != nil {
			return []UnavailableDetail{}
		}
		d := UnavailableDetail{Model: m.String}
		if ls.Valid {
			d.LastStatus = &ls.Int64
		}
		if reason.Valid {
			d.Reason = &reason.String
		}
		out = append(out, d)
	}
	return out
}

// ErrRange is returned for chart requests beyond the bucket guard.
var ErrRange = errors.New("metrics: bucket count out of range")
