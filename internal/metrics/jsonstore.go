// Parity: openrouter/src/metrics.py:16-326 ; nous/src/main.py:2528-2812 | METRICS-013, METRICS-016, CONTRACT-042
package metrics

import (
	"math"
	"sort"
	"sync"
	"time"
)

const activityCap = 500 // deque(maxlen=500)

// omap is an insertion-ordered string map. The originals use Python dicts, and
// the stable sorts of per_model_summary / per_key_summary make ties depend on
// insertion order.
type omap[V any] struct {
	keys []string
	m    map[string]*V
}

func newOmap[V any]() *omap[V] { return &omap[V]{m: map[string]*V{}} }

func (o *omap[V]) get(k string) (*V, bool) {
	v, ok := o.m[k]
	return v, ok
}

// set inserts or replaces a value keeping the first insertion position.
func (o *omap[V]) set(k string, v *V) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

type modelCounters struct {
	Requests       int64    `json:"requests"`
	Errors         int64    `json:"errors"`
	SuccessCount   int64    `json:"success_count"`
	TokensIn       int64    `json:"tokens_in"`
	TokensOut      int64    `json:"tokens_out"`
	LatencyTotalMs float64  `json:"latency_total_ms"`
	LatencyCount   int64    `json:"latency_count"`
	LastLatencyMs  *float64 `json:"last_latency_ms"`
	MaxLatencyMs   float64  `json:"max_latency_ms"`
	FirstTs        float64  `json:"first_ts"`
	LastTs         float64  `json:"last_ts"`
	LastStatus     int64    `json:"last_status"`
}

type keyCounters struct {
	Requests    int64   `json:"requests"`
	Errors      int64   `json:"errors"`
	RateLimited int64   `json:"rate_limited"`
	TokensIn    int64   `json:"tokens_in"`
	TokensOut   int64   `json:"tokens_out"`
	LastUsedTs  float64 `json:"last_used_ts"`
}

type hourBucket struct {
	Requests    int64 `json:"requests"`
	Errors      int64 `json:"errors"`
	RateLimited int64 `json:"rate_limited"`
	Tokens      int64 `json:"tokens"`
}

// ActivityRow is one row of the 500-row recent-activity ring.
type ActivityRow struct {
	Ts               int64    `json:"ts"`
	ID               int64    `json:"id"`
	Model            string   `json:"model"`
	KeyLabel         string   `json:"key_label"`
	StatusCode       int64    `json:"status_code"`
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	LatencyMs        *float64 `json:"latency_ms"`
	Streaming        bool     `json:"streaming"`
	Path             string   `json:"path"`
}

// Totals is the global counter view: nous snapshot() and openrouter summary().
type Totals struct {
	UptimeSeconds int64   `json:"uptime_seconds"`
	TotalRequests int64   `json:"total_requests"`
	TotalTokens   int64   `json:"total_tokens"`
	InputTokens   int64   `json:"input_tokens"`
	OutputTokens  int64   `json:"output_tokens"`
	ErrorRate     float64 `json:"error_rate"`
}

// ModelSummary is one per_model_summary row.
type ModelSummary struct {
	Model            string   `json:"model"`
	Requests         int64    `json:"requests"`
	ErrorCount       int64    `json:"error_count"`
	SuccessCount     int64    `json:"success_count"`
	SuccessRate      float64  `json:"success_rate"`
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	TotalTokens      int64    `json:"total_tokens"`
	AvgLatencyMs     *float64 `json:"avg_latency_ms"`
	MaxLatencyMs     float64  `json:"max_latency_ms"`
	LastLatencyMs    *float64 `json:"last_latency_ms"`
	FirstTs          float64  `json:"first_ts"`
	LastTs           float64  `json:"last_ts"`
	LastStatus       int64    `json:"last_status"`
}

// KeySummary is one per_key_summary row.
type KeySummary struct {
	KeyLabel         string `json:"key_label"`
	Requests         int64  `json:"requests"`
	RateLimitedCount int64  `json:"rate_limited_count"`
	Errors           int64  `json:"errors"`
	PromptTokens     int64  `json:"prompt_tokens"`
	CompletionTokens int64  `json:"completion_tokens"`
	TotalTokens      int64  `json:"total_tokens"`
	LastUsedAgoS     *int64 `json:"last_used_ago_s"`
}

// HourlyPoint is one hourly_chart row.
type HourlyPoint struct {
	Ts          int64 `json:"ts"`
	HourAgo     int   `json:"hour_ago"`
	Requests    int64 `json:"requests"`
	Tokens      int64 `json:"tokens"`
	TotalTokens int64 `json:"total_tokens"`
	RateLimited int64 `json:"rate_limited"`
	Errors      int64 `json:"errors"`
}

// JSONStore is the in-memory metrics store of the nous and openrouter
// wrappers with JSON snapshot persistence. One mutex guards all counters; the
// snapshot file is written from the record path when the persist interval has
// elapsed (not by a timer), and on Close.
type JSONStore struct {
	profile  Profile
	clock    Clock
	logf     func(level, format string, args ...interface{})
	path     string
	interval time.Duration

	mu          sync.Mutex
	start       time.Time
	requests    int64
	tokensIn    int64
	tokensOut   int64
	errors      int64
	perModel    *omap[modelCounters]
	perKey      *omap[keyCounters]
	hourly      map[int64]*hourBucket
	hourlyOrder []int64
	// legacyHourly holds buckets loaded from a snapshot. The original keeps
	// them under string keys, so int lookups never match them (METRICS-016
	// quirk, replicated); they are only written back.
	legacyHourly *omap[hourBucket]
	activity     []ActivityRow
	lastPersist  time.Time
	seq          uint64

	fileMu      sync.Mutex
	writtenSeq  uint64
	persistErrs int64
	closed      bool
}

func newJSONStore(cfg Config) *JSONStore {
	j := &JSONStore{
		profile:      cfg.Profile,
		clock:        cfg.Clock,
		logf:         cfg.Logf,
		path:         cfg.SnapshotPath,
		interval:     cfg.PersistInterval,
		start:        cfg.Clock.Now(),
		perModel:     newOmap[modelCounters](),
		perKey:       newOmap[keyCounters](),
		hourly:       map[int64]*hourBucket{},
		legacyHourly: newOmap[hourBucket](),
	}
	if j.interval == 0 {
		j.interval = 60 * time.Second
	}
	j.lastPersist = j.start
	j.loadPersisted()
	return j
}

// PersistErrors counts swallowed snapshot write failures.
func (j *JSONStore) PersistErrors() int64 {
	j.fileMu.Lock()
	defer j.fileMu.Unlock()
	return j.persistErrs
}

// clampLatency mirrors max(0.0, float(latency_ms)).
func clampLatency(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	if !(v > 0) {
		v = 0
	}
	return &v
}

func hourBucketKey(now float64) int64 {
	return int64(math.Floor(now/3600)) * 3600
}

func (j *JSONStore) touchModel(model string, now float64, lastStatus int64) *modelCounters {
	if m, ok := j.perModel.get(model); ok {
		return m
	}
	m := &modelCounters{FirstTs: now, LastTs: now, LastStatus: lastStatus}
	j.perModel.set(model, m)
	return m
}

func (j *JSONStore) touchKey(label string, now float64) *keyCounters {
	if k, ok := j.perKey.get(label); ok {
		return k
	}
	k := &keyCounters{LastUsedTs: now}
	j.perKey.set(label, k)
	return k
}

func (j *JSONStore) touchHour(now float64) *hourBucket {
	b := hourBucketKey(now)
	if h, ok := j.hourly[b]; ok {
		return h
	}
	h := &hourBucket{}
	j.hourly[b] = h
	j.hourlyOrder = append(j.hourlyOrder, b)
	return h
}

func (j *JSONStore) addLatency(m *modelCounters, v float64) {
	m.LatencyTotalMs += v
	m.LatencyCount++
	lv := v
	m.LastLatencyMs = &lv
	if v > m.MaxLatencyMs {
		m.MaxLatencyMs = v
	}
}

func (j *JSONStore) appendActivity(row ActivityRow) {
	if len(j.activity) >= activityCap {
		copy(j.activity, j.activity[1:])
		j.activity = j.activity[:activityCap-1]
	}
	j.activity = append(j.activity, row)
}

// Record is record_request (openrouter) / record (nous): it counts the
// request, tokens, errors and the per-model/per-key/hourly/activity views.
func (j *JSONStore) Record(req Request) {
	nowT := j.clock.Now()
	now := unixSeconds(nowT)
	status := int64(req.Status)
	if status == 0 {
		status = 200
	}
	isErr := req.Error
	if j.profile == ProfileOpenRouter {
		isErr = status >= 400
	}
	lat := clampLatency(req.LatencyMs)
	prompt, completion := req.PromptTokens, req.CompletionTokens

	j.mu.Lock()
	j.requests++
	j.tokensIn += prompt
	j.tokensOut += completion
	if isErr {
		j.errors++
	}
	if req.Model != "" {
		m := j.touchModel(req.Model, now, 200)
		m.Requests++
		if isErr {
			m.Errors++
		} else {
			m.SuccessCount++
		}
		m.TokensIn += prompt
		m.TokensOut += completion
		if lat != nil {
			j.addLatency(m, *lat)
		}
		m.LastTs = now
		m.LastStatus = status
	}
	if req.KeyLabel != "" {
		k := j.touchKey(req.KeyLabel, now)
		k.Requests++
		if isErr {
			k.Errors++
		}
		if status == 429 {
			k.RateLimited++
		}
		k.TokensIn += prompt
		k.TokensOut += completion
		k.LastUsedTs = now
	}
	h := j.touchHour(now)
	h.Requests++
	if isErr {
		h.Errors++
	}
	if status == 429 {
		h.RateLimited++
	}
	h.Tokens += prompt + completion
	model := req.Model
	if model == "" {
		model = "unknown"
	}
	label := req.KeyLabel
	if label == "" {
		label = "—"
	}
	j.appendActivity(ActivityRow{
		Ts: int64(now), ID: j.requests, Model: model, KeyLabel: label, StatusCode: status,
		PromptTokens: prompt, CompletionTokens: completion, LatencyMs: lat,
		Streaming: req.Streaming, Path: req.Path,
	})
	snap, seq := j.persistDueLocked(nowT)
	j.mu.Unlock()
	j.writeSnapshot(snap, seq, false)
}

// RecordTokens is record_tokens (openrouter) / record_stream_usage (nous): it
// adds end-of-stream usage and back-fills the latest matching activity row
// without recounting the request. The nous profile only back-fills streaming
// rows.
func (j *JSONStore) RecordTokens(u TokenUsage) {
	if u.PromptTokens <= 0 && u.CompletionTokens <= 0 && u.LatencyMs == nil {
		return
	}
	nowT := j.clock.Now()
	now := unixSeconds(nowT)
	lat := clampLatency(u.LatencyMs)

	j.mu.Lock()
	j.tokensIn += u.PromptTokens
	j.tokensOut += u.CompletionTokens
	if u.Model != "" {
		m := j.touchModel(u.Model, now, 200)
		m.TokensIn += u.PromptTokens
		m.TokensOut += u.CompletionTokens
		if lat != nil {
			j.addLatency(m, *lat)
		}
		m.LastTs = now
	}
	if u.KeyLabel != "" {
		k := j.touchKey(u.KeyLabel, now)
		k.TokensIn += u.PromptTokens
		k.TokensOut += u.CompletionTokens
	}
	h := j.touchHour(now)
	h.Tokens += u.PromptTokens + u.CompletionTokens
	wantedModel := u.Model
	if wantedModel == "" {
		wantedModel = "unknown"
	}
	wantedKey := u.KeyLabel
	if wantedKey == "" {
		wantedKey = "—"
	}
	for i := len(j.activity) - 1; i >= 0; i-- {
		row := &j.activity[i]
		if j.profile == ProfileNous && !row.Streaming {
			continue
		}
		if row.Model == wantedModel && row.KeyLabel == wantedKey && (row.PromptTokens == 0 || row.LatencyMs == nil) {
			if u.PromptTokens > 0 {
				row.PromptTokens = u.PromptTokens
			}
			if u.CompletionTokens > 0 {
				row.CompletionTokens = u.CompletionTokens
			}
			if lat != nil {
				v := *lat
				row.LatencyMs = &v
			}
			break
		}
	}
	snap, seq := j.persistDueLocked(nowT)
	j.mu.Unlock()
	j.writeSnapshot(snap, seq, false)
}

// RecordError is openrouter record_error: requests and errors only.
func (j *JSONStore) RecordError() {
	j.mu.Lock()
	j.errors++
	j.requests++
	j.mu.Unlock()
}

// persistDueLocked implements `if now - last_persist >= interval`. It returns
// the serialised snapshot to write (outside the lock) or nil.
func (j *JSONStore) persistDueLocked(now time.Time) ([]byte, uint64) {
	if now.Sub(j.lastPersist) < j.interval {
		return nil, 0
	}
	j.lastPersist = now
	return j.marshalLocked()
}

// Totals is nous snapshot() / openrouter summary().
func (j *JSONStore) Totals() Totals {
	j.mu.Lock()
	defer j.mu.Unlock()
	denom := j.requests
	if denom < 1 {
		denom = 1
	}
	rate := roundN(float64(j.errors)/float64(denom), 4)
	if j.profile == ProfileOpenRouter && rate > 1.0 {
		rate = 1.0
	}
	return Totals{
		UptimeSeconds: int64(j.clock.Now().Sub(j.start).Seconds()),
		TotalRequests: j.requests,
		TotalTokens:   j.tokensIn + j.tokensOut,
		InputTokens:   j.tokensIn,
		OutputTokens:  j.tokensOut,
		ErrorRate:     rate,
	}
}

// Counters returns the raw global counters (requests, tokens_in, tokens_out, errors).
func (j *JSONStore) Counters() (requests, tokensIn, tokensOut, errors int64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.requests, j.tokensIn, j.tokensOut, j.errors
}

// PerModelSummary is per_model_summary(): last_ts descending, ties keep
// insertion order.
func (j *JSONStore) PerModelSummary() []ModelSummary {
	j.mu.Lock()
	rows := make([]ModelSummary, 0, len(j.perModel.keys))
	for _, name := range j.perModel.keys {
		m := j.perModel.m[name]
		rate := 100.0
		if m.Requests != 0 {
			rate = round1(100.0 * float64(m.SuccessCount) / float64(m.Requests))
		}
		var avg *float64
		if m.LatencyCount != 0 {
			v := m.LatencyTotalMs / float64(m.LatencyCount)
			avg = &v
		}
		var last *float64
		if m.LastLatencyMs != nil {
			v := *m.LastLatencyMs
			last = &v
		}
		rows = append(rows, ModelSummary{
			Model: name, Requests: m.Requests, ErrorCount: m.Errors, SuccessCount: m.SuccessCount,
			SuccessRate: rate, PromptTokens: m.TokensIn, CompletionTokens: m.TokensOut,
			TotalTokens: m.TokensIn + m.TokensOut, AvgLatencyMs: avg, MaxLatencyMs: m.MaxLatencyMs,
			LastLatencyMs: last, FirstTs: m.FirstTs, LastTs: m.LastTs, LastStatus: m.LastStatus,
		})
	}
	j.mu.Unlock()
	stableSort(rows, func(a, b ModelSummary) bool { return a.LastTs > b.LastTs })
	return rows
}

// PerKeySummary is per_key_summary(): requests descending, ties keep insertion order.
func (j *JSONStore) PerKeySummary() []KeySummary {
	now := unixSeconds(j.clock.Now())
	j.mu.Lock()
	rows := make([]KeySummary, 0, len(j.perKey.keys))
	for _, label := range j.perKey.keys {
		k := j.perKey.m[label]
		var ago *int64
		if k.LastUsedTs != 0 {
			v := int64(now - k.LastUsedTs)
			ago = &v
		}
		rows = append(rows, KeySummary{
			KeyLabel: label, Requests: k.Requests, RateLimitedCount: k.RateLimited, Errors: k.Errors,
			PromptTokens: k.TokensIn, CompletionTokens: k.TokensOut, TotalTokens: k.TokensIn + k.TokensOut,
			LastUsedAgoS: ago,
		})
	}
	j.mu.Unlock()
	stableSort(rows, func(a, b KeySummary) bool { return a.Requests > b.Requests })
	return rows
}

// RecentActivity is recent_activity(limit, offset): newest first, slice
// [offset, offset+max(1,limit)).
func (j *JSONStore) RecentActivity(limit, offset int) []ActivityRow {
	j.mu.Lock()
	n := len(j.activity)
	rows := make([]ActivityRow, n)
	for i, r := range j.activity {
		c := r
		if r.LatencyMs != nil {
			v := *r.LatencyMs
			c.LatencyMs = &v
		}
		rows[n-1-i] = c
	}
	j.mu.Unlock()
	start := offset
	if start < 0 {
		start = 0
	}
	if limit < 1 {
		limit = 1
	}
	end := start + limit
	if start > n {
		start = n
	}
	if end > n {
		end = n
	}
	return rows[start:end]
}

// HourlyChart is hourly_chart(hours). The openrouter profile clamps hours to
// 1..168; the nous profile only enforces >= 1 (its route clamps).
func (j *JSONStore) HourlyChart(hours int) []HourlyPoint {
	if j.profile == ProfileOpenRouter {
		if hours > 168 {
			hours = 168
		}
	}
	if hours < 1 {
		hours = 1
	}
	now := int64(unixSeconds(j.clock.Now()))
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]HourlyPoint, 0, hours)
	for ago := hours - 1; ago >= 0; ago-- {
		bucket := floorDiv(now-int64(ago)*3600, 3600) * 3600
		var h hourBucket
		if p, ok := j.hourly[bucket]; ok {
			h = *p
		}
		out = append(out, HourlyPoint{
			Ts: bucket, HourAgo: ago, Requests: h.Requests, Tokens: h.Tokens, TotalTokens: h.Tokens,
			RateLimited: h.RateLimited, Errors: h.Errors,
		})
	}
	return out
}

// Summary returns the metrics summary for the given window (e.g., "24h").
// This is a simplified version for the JSON store.
func (j *JSONStore) Summary(window string) (Summary, error) {
	j.mu.Lock()
	defer j.mu.Unlock()

	now := unixSeconds(j.clock.Now())
	since := now - float64(WindowSecs(window))

	var totalRequests, promptTokens, completionTokens, cachedTokens, totalTokens int64
	var latencies []float64
	var rateLimitedCount, totalRetries, totalPacingMs, pacedRequests, streamingCount int64
	var ttfts []float64
	var errors int64

	// Iterate through hourly buckets to aggregate
	for _, bucket := range j.hourlyOrder {
		if float64(bucket) < since {
			continue
		}
		h := j.hourly[bucket]
		if h == nil {
			continue
		}
		totalRequests += h.Requests
		// Note: JSONStore doesn't track all the detailed metrics that SQLStore does
		// This is a best-effort approximation
	}

	// Calculate derived metrics
	cachePct := 0.0
	if totalTokens != 0 {
		cachePct = round1(float64(cachedTokens) / float64(totalTokens) * 100)
	}

	avgLatencyMs := 0.0
	if len(latencies) > 0 {
		var sum float64
		for _, l := range latencies {
			sum += l
		}
		avgLatencyMs = sum / float64(len(latencies))
	}

	p95LatencyMs := 0.0
	p99LatencyMs := 0.0
	if len(latencies) > 0 {
		// Simple percentile calculation (not exact without all data)
		// For now return 0 as we don't store individual latencies
	}

	avgTtftMs := 0.0
	if len(ttfts) > 0 {
		var sum float64
		for _, t := range ttfts {
			sum += t
		}
		avgTtftMs = sum / float64(len(ttfts))
	}

	errorRate := 0.0
	if totalRequests > 0 {
		errorRate = round1(float64(errors) / float64(totalRequests) * 100)
	}

	return Summary{
		Window:           window,
		TotalRequests:    totalRequests,
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		CachedTokens:     cachedTokens,
		TotalTokens:      totalTokens,
		CacheHitPct:      cachePct,
		AvgLatencyMs:     avgLatencyMs,
		P95LatencyMs:     p95LatencyMs,
		P99LatencyMs:     p99LatencyMs,
		RateLimitedCount: rateLimitedCount,
		TotalRetries:     totalRetries,
		TotalPacingMs:    totalPacingMs,
		PacedRequests:    pacedRequests,
		StreamingCount:   streamingCount,
		AvgTtftMs:        avgTtftMs,
		ReqPerMin:        0,
		ReqPer5Min:       0,
		ReqPerHour:       0,
		ReqPerDay:        0,
		Errors:           errors,
		ErrorRate:        errorRate,
	}, nil
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// stableSort is an insertion-order-preserving sort (Python list.sort).
func stableSort[T any](s []T, less func(a, b T) bool) {
	sort.SliceStable(s, func(i, j int) bool { return less(s[i], s[j]) })
}
