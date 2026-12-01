// Parity: WRAPPER_CONTRACT.md:279-288,297; wrappers.json; nvidia-python/src/main.py:1251-1253; nous/src/main.py:564-566; openrouter/src/main.py:279-280; model-registry/service.py:454-461 | CONTRACT-002, DEPLOY-032, AUTH-042
package app

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/logx"
)

// Service names and the port plan (CONTRACT-002): 9100 belongs to the unrelated model-fetcher MCP server
// and must never be used; 9104-9105 are reserved for the frozen providers.
const (
	NameNvidia     = "nvidia-python"
	NameNous       = "nous"
	NameOpenRouter = "openrouter"
	NameRegistry   = "model-registry"
	NameDashboard  = "dashboard"
)

// Ports is the authoritative port plan.
var Ports = map[string]int{
	NameNvidia:     9101,
	NameNous:       9102,
	NameOpenRouter: 9103,
	NameDashboard:  9106,
	NameRegistry:   9200,
}

// Task is a supervised background goroutine; Run must return when ctx is cancelled.
type Task struct {
	Name string
	Run  func(ctx context.Context) error
}

// LogSpec configures the root logger of a service (LOG-001..003).
type LogSpec struct {
	// Name is the Python logger name of the service ("wrapper-nvidia").
	Name string
	// Label is the fixed bracket text of the plain format; empty uses each record's logger name.
	Label string
	// DefaultFile is the LOG_FILE default, FallbackFile the /tmp fallback. Empty DefaultFile means stdout only.
	DefaultFile  string
	FallbackFile string
	// Rotate selects RotatingFileHandler (nous, openrouter); nvidia writes a plain file.
	Rotate bool
}

// Messages are the lifecycle log lines of one wrapper. Empty strings are not logged.
type Messages struct {
	Start        string // args: version, commit
	Ready        string // args: host, port
	Stopping     string
	Drained      string
	DrainTimeout string // arg: remaining in-flight count
	Complete     string
}

// Spec describes one process for Run (design section 3.5).
type Spec struct {
	Name    string
	Version string

	// Bind: the --host/--port flags win over HostEnv/PortEnv (default LISTEN_HOST/LISTEN_PORT), which
	// win over the defaults (AUTH-042, DEPLOY-032).
	DefaultHost string
	DefaultPort int
	HostEnv     string
	PortEnv     string

	// EnvFile is the reload/boot default env file (WRAPPER_ENV_FILE overrides it; HOT-002). Boot
	// describes the boot-time dotenv load; its Defaults fall back to {EnvFile}.
	EnvFile string
	Boot    envfile.BootSpec

	Log LogSpec

	// Validate runs before Build (DEPLOY-031); nil means no startup validation. It prints its own
	// "ERROR" lines to out and returns a non-nil error to exit 1.
	Validate func(env *envfile.View, out io.Writer) error
	// IntVars/FloatVars are import-time numeric variables parsed like Python int()/float(); a malformed
	// value fails startup (CONTRACT-038). The port variable is always checked.
	IntVars, FloatVars []string
	// IntChains are `int(env.get(A) or env.get(B) or default)` import-time reads: only the first
	// non-empty name of a chain is converted (envfile.ValidateIntChains).
	IntChains [][]string

	// Build constructs the handler once the environment and logging are ready. Credential pools must be
	// created here: the env watcher starts after Build returns (HOT-032). Reload callbacks are registered
	// with rt.OnReload.
	Build func(ctx context.Context, rt *Runtime) (http.Handler, []Task, error)
	// Drain waits for the request tracker after the base context was cancelled (httpx.Tracker.Wait).
	Drain func(ctx context.Context) error
	// OnStop runs in reverse order after the supervisor joined (metrics flush, regclient drain, SQLite).
	OnStop []func(ctx context.Context)
	// InFlight reports the remaining in-flight requests for the drain-timeout warning (optional).
	InFlight func() int

	// DrainSec fixes the drain window in seconds (nous hard-codes 30); 0 reads SHUTDOWN_DRAIN_SEC
	// (default 30). DrainGrace bounds the tracker wait after the base context was cancelled (default 5 s).
	DrainSec   int
	DrainGrace time.Duration

	Messages Messages

	// Server timeouts (defaults: ReadHeaderTimeout 30 s, IdleTimeout 75 s; no WriteTimeout, streams are long).
	ReadHeaderTimeout time.Duration
	IdleTimeout       time.Duration
}

// Runtime is handed to Spec.Build.
type Runtime struct {
	Spec Spec
	// Ctx is the base context of every request; it is cancelled only when the drain window expires (or at the very end).
	Ctx  context.Context
	Env  *envfile.Store
	Logs *logx.Root
	// Log is the service logger (Spec.Log.Name).
	Log   *logx.Logger
	Host  string
	Port  int
	Out   io.Writer
	Tasks *Supervisor

	reload  *envfile.CallbackSet
	service atomic.Pointer[envfile.Service]
}

// Logger returns a named logger on the shared root (for example "wrapper.env_reload").
func (rt *Runtime) Logger(name string) *logx.Logger { return rt.Logs.Logger(name) }

// OnReload registers an env-reload callback (pool sync). Callbacks run synchronously inside a reload
// in registration order; a failing callback is logged and never fails the reload (HOT-023).
func (rt *Runtime) OnReload(fn envfile.ApplyFunc) { rt.reload.Register(fn) }

// ReloadStatus is the env reload service status (HOT-013); the zero Status when no service runs.
func (rt *Runtime) ReloadStatus() envfile.Status {
	if s := rt.service.Load(); s != nil {
		return s.Status()
	}
	return envfile.Status{Watcher: envfile.WatcherStopped, LastResult: envfile.ResultNotRun}
}

// Reload forces a reload (test and tooling hook; there is no HTTP route or signal for it, HOT-001).
func (rt *Runtime) Reload(trigger string) bool {
	if s := rt.service.Load(); s != nil {
		return s.ReloadNow(trigger)
	}
	return false
}

func lifecycleDefaults(name string) Messages {
	return Messages{
		Stopping:     "[lifecycle] " + name + " shutting down gracefully...",
		Drained:      "[lifecycle] all requests drained",
		DrainTimeout: "[lifecycle] drain timeout — %d request(s) still in flight",
	}
}
