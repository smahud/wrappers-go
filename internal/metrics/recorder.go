// Parity: nvidia-python/src/metrics.py:29-208 ; openrouter/src/metrics.py:16-326 ; nous/src/main.py:2528-2812 | METRICS-009, METRICS-013, METRICS-016, CONTRACT-042
package metrics

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Profile selects the backend of a Recorder. The three wrappers keep the
// semantics of their original Metrics classes; one value picks the backend
// (no interface hierarchy).
type Profile string

const (
	// ProfileNvidia is the SQLite-backed store of nvidia-python (METRICS-009).
	ProfileNvidia Profile = "nvidia"
	// ProfileNous is the JSON-snapshot store of the nous wrapper (METRICS-016).
	ProfileNous Profile = "nous"
	// ProfileOpenRouter is the JSON-snapshot store of the openrouter wrapper (METRICS-013).
	ProfileOpenRouter Profile = "openrouter"
)

// ErrClosed is returned by queries after Close.
var ErrClosed = errors.New("metrics: closed")

// Config configures a Recorder.
type Config struct {
	Profile Profile
	// DBPath is the SQLite file (ProfileNvidia only).
	DBPath string
	// SnapshotPath is the JSON snapshot file (ProfileNous / ProfileOpenRouter).
	SnapshotPath string
	// PersistInterval is METRICS_PERSIST_SEC (default 60 s) for the JSON profiles.
	PersistInterval time.Duration
	// Clock defaults to RealClock.
	Clock Clock
	// QueueSize bounds the SQLite write queue (default 8192). A full queue
	// drops the newest write and counts it; Record never blocks.
	QueueSize int
	// OnRequest / OnRateLimit mirror Metrics.on_request / on_rate_limit
	// (ProfileNvidia). They run synchronously on the recording goroutine.
	OnRequest   func(RequestEvent)
	OnRateLimit func(RateLimitEvent)
	// Logf receives diagnostics (level is "info", "warn" or "error").
	Logf func(level, format string, args ...interface{})
}

// Request is one completed request (Metrics.record_request / record).
//
// Zero values follow the Python defaults: Method "" -> POST and Status 0 ->
// 200 on the SQLite profile; Status 0 -> 200 on the JSON profiles.
type Request struct {
	Method    string
	Path      string
	Model     string
	KeyLabel  string
	Streaming bool
	Status    int
	// LatencyMs: nil means "unknown" (JSON profiles keep null in the activity
	// row; the SQLite profile stores 0).
	LatencyMs        *float64
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64
	// TotalTokens: when 0 the SQLite profile stores prompt+completion.
	TotalTokens    int64
	WasRateLimited bool
	Retries        int64
	RequestBytes   int64
	PacingMs       float64
	TtftMs         float64
	// Error is the explicit error flag of the nous profile (record(error=...));
	// the OpenRouter profile derives it from Status >= 400 and the SQLite
	// profile does not use it.
	Error bool
}

// TokenUsage is end-of-stream usage (record_tokens / record_stream_usage): it
// never recounts the request.
type TokenUsage struct {
	Model            string
	KeyLabel         string
	PromptTokens     int64
	CompletionTokens int64
	LatencyMs        *float64
}

// Float returns a pointer to v for Request.LatencyMs / TokenUsage.LatencyMs.
func Float(v float64) *float64 { return &v }

// RequestEvent is the dict handed to the on_request hook (key order kept).
type RequestEvent struct {
	Ts               float64 `json:"ts"`
	Method           string  `json:"method"`
	Path             string  `json:"path"`
	Model            string  `json:"model"`
	KeyLabel         string  `json:"key_label"`
	Streaming        int     `json:"streaming"`
	StatusCode       int     `json:"status_code"`
	LatencyMs        float64 `json:"latency_ms"`
	TtftMs           float64 `json:"ttft_ms"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CachedTokens     int64   `json:"cached_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	WasRateLimited   int     `json:"was_rate_limited"`
	Retries          int64   `json:"retries"`
	RequestBytes     int64   `json:"request_bytes"`
	PacingMs         float64 `json:"pacing_ms"`
}

// RateLimit is the input of record_rate_limit_event.
type RateLimit struct {
	KeyLabel      string
	Model         string
	RetryAfterS   int64
	DetectedLimit *int64
	RotatedTo     *string
	// Scope "" means the default 'key'.
	Scope       string
	ObservedRPM *int64
}

// RateLimitEvent is the dict handed to the on_rate_limit hook.
type RateLimitEvent struct {
	Ts            float64 `json:"ts"`
	KeyLabel      string  `json:"key_label"`
	Model         string  `json:"model"`
	RetryAfterS   int64   `json:"retry_after_s"`
	DetectedLimit *int64  `json:"detected_limit"`
	RotatedTo     *string `json:"rotated_to"`
	Scope         string  `json:"scope"`
	ObservedRPM   *int64  `json:"observed_rpm"`
}

// Recorder is the single recording API used by the proxy and the services.
type Recorder struct {
	profile Profile
	sql     *SQLStore
	js      *JSONStore
}

// New builds the backend selected by cfg.Profile.
func New(cfg Config) (*Recorder, error) {
	if cfg.Clock == nil {
		cfg.Clock = RealClock{}
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, string, ...interface{}) {}
	}
	r := &Recorder{profile: cfg.Profile}
	switch cfg.Profile {
	case ProfileNvidia:
		s, err := openSQLStore(cfg)
		if err != nil {
			return nil, err
		}
		r.sql = s
	case ProfileNous, ProfileOpenRouter:
		r.js = newJSONStore(cfg)
	default:
		return nil, fmt.Errorf("metrics: unknown profile %q", string(cfg.Profile))
	}
	return r, nil
}

// Profile returns the backend profile.
func (r *Recorder) Profile() Profile { return r.profile }

// SQL returns the SQLite store (nil unless ProfileNvidia).
func (r *Recorder) SQL() *SQLStore { return r.sql }

// JSON returns the JSON-snapshot store (nil for ProfileNvidia).
func (r *Recorder) JSON() *JSONStore { return r.js }

// Record logs one completed request. It never blocks on disk: the SQLite
// profile only appends to a bounded queue (false when the write was dropped).
func (r *Recorder) Record(req Request) bool {
	if r == nil {
		return false
	}
	if r.sql != nil {
		return r.sql.Record(req)
	}
	r.js.Record(req)
	return true
}

// RecordTokens adds stream-end usage without recounting the request (JSON
// profiles only; the SQLite profile records the request once at stream end).
func (r *Recorder) RecordTokens(u TokenUsage) {
	if r == nil || r.js == nil {
		return
	}
	r.js.RecordTokens(u)
}

// RecordError counts a locally generated error (openrouter record_error):
// requests and errors only. It reports whether the profile supports it.
func (r *Recorder) RecordError() bool {
	if r == nil || r.js == nil || r.profile != ProfileOpenRouter {
		return false
	}
	r.js.RecordError()
	return true
}

// Flush forces a commit (SQLite) or a snapshot write (JSON).
func (r *Recorder) Flush() error {
	if r == nil {
		return nil
	}
	if r.sql != nil {
		return r.sql.Flush()
	}
	return r.js.Persist()
}

// Run owns the store's flusher goroutine body: the caller (app.Supervisor)
// starts it in one goroutine and cancels ctx at shutdown. The SQLite profile
// drains its queue and applies the 30 s commit and the daily prune; the JSON
// profiles persist from the record path (no timer), so Run only waits.
// It returns after the final flush.
func (r *Recorder) Run(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if r.sql != nil {
		return r.sql.Run(ctx)
	}
	<-ctx.Done()
	return r.js.Persist()
}

// Close performs the final flush and releases the backend. Idempotent.
func (r *Recorder) Close() error {
	if r == nil {
		return nil
	}
	if r.sql != nil {
		return r.sql.Close()
	}
	return r.js.Close()
}
