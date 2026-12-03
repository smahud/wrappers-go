// Parity: nvidia-python/src/main.py:4305-4618,4722-4883; nvidia-python/src/key_pool.py:438-627 | AUTH-019, AUTH-020, AUTH-040, KEYPOOL-019, KEYPOOL-020, KEYPOOL-021, KEYPOOL-022, KEYPOOL-023, KEYPOOL-025, KEYPOOL-026, KEYPOOL-029, KEYPOOL-030, KEYPOOL-050, HOT-017, NVIDIA-015, NVIDIA-016, NVIDIA-025, NVIDIA-026, NVIDIA-027, NVIDIA-030, NVIDIA-031, NVIDIA-032, TRANSLATIONS-048, STREAMING-010, STREAMING-011, STREAMING-034, RESPONSES-029, RESPONSES-030, MODEL-044, MODEL-047, CONTRACT-008, CONTRACT-013, CONTRACT-034, CONTRACT-044, CONTRACT-047
package proxy

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/pump"
	"github.com/smahud/wrappers-go/internal/respstore"
)

// Policy is the provider-specific configuration for the proxy core.
// It is plain data with a short, reviewed list of func fields (design D2).
type Policy struct {
	// Pool config
	PoolConfig func(*keypool.Config) *keypool.NvidiaSettings

	// KeyScan specs for boot and reload
	KeyScanBoot   func(*envfile.View) []keypool.KeyDef
	KeyScanReload func(*envfile.View) []keypool.KeyDef

	// Retry parameters
	RetryMaxAttempts    func(int) int
	RetryBackoff        func(int, time.Duration) time.Duration
	RetryWallClockSec   float64
	RetryHeaderDeadline func(bool, *jsonedit.Obj) time.Duration

	// Exhaustion response (zero-key included) - includes model_id per Python
	Exhausted func(int, int, string) *Reply

	// Fast-fail for dead models (R-DEAD1) - checks model state store
	FastFail func(string, interface {
		RecentNegativeScopes(model string, ttlSec float64) map[string]float64
		EffectiveStatusFor(model string) map[string]interface{}
		RecordObservation(modelID, credential, endpoint string, status int, reasonCode, reasonDetail string)
	}, int, float64) (string, bool)

	// FastFailTTL is the TTL for fast-fail negative scope tracking (seconds)
	FastFailTTL float64

	// Identity guard
	IdentityGuard func(*model.CallPlan, string) *Reply

	// BodyEdit edits the request body before upstream (model field, stream_options, etc.)
	BodyEdit func(*jsonedit.Obj, *model.CallPlan, *Policy) error

	// ForwardHeaders selects and sanitizes headers to forward upstream
	ForwardHeaders func(http.Header, string, string) http.Header

	// ErrorBody normalizes upstream error bodies per surface - surface is request path
	ErrorBody func(int, []byte, string) (int, []byte)

	// ResponsesMode selects the Responses adapter mode
	ResponsesMode func(*envfile.View) string

	// CompatLayer selects the COMPATIBILITY_LAYER
	CompatLayer func(*envfile.View) int

	// Heartbeat mode for native streams
	Heartbeat pump.HeartbeatMode

	// Provider name for metrics/classification
	Provider string
}

// Deps holds the shared dependencies for the proxy core.
type Deps struct {
	Core *Core
	Pool interface {
		Acquire(ctx context.Context, r keypool.AcquireReq) (*keypool.Lease, error)
		TotalKeys() int
	}
	Model   *model.Local
	Store   *respstore.Store
	Metrics *metrics.Recorder
	Observe func(model.Observation)
	Env     func(string) string
	Tracker *httpx.Tracker
}

// Request is the inbound request prepared by the handler.
type Request struct {
	Method      string
	Path        string
	RawQuery    string
	Header      http.Header
	Body        []byte
	Model       string
	Stream      bool
	TargetURL   string // For native surfaces that need to override upstream URL
	ReturnEarly func(status int, body []byte) bool
}

// Result is a successful upstream response (2xx). It owns the body, the
// per-attempt cancel function, and the key lease. Close is idempotent and
// releases all three.
type Result struct {
	Status   int
	Header   http.Header
	Body     io.ReadCloser
	Attempts int
	Lease    *keypool.Lease
	Cancel   context.CancelFunc
	Ctx      context.Context
	Src      pump.Source // For streaming responses
}

// Close releases the upstream body, cancels the attempt context, and releases the lease.
// It is idempotent and safe to call multiple times.
func (r *Result) Close() {
	if r.Cancel != nil {
		r.Cancel()
		r.Cancel = nil
	}
	if r.Body != nil {
		r.Body.Close()
		r.Body = nil
	}
	if r.Lease != nil {
		r.Lease.Release()
		r.Lease = nil
	}
}

// Reply is a fully formed error response (non-2xx or exhaustion).
type Reply struct {
	Status int
	Header http.Header
	Body   []byte
}
