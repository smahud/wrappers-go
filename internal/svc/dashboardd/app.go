// Parity: dashboard/app.py:246-272,711; dashboard/systemd/wrapper-dashboard.service | DASHBOARD-001, DASHBOARD-009, DEPLOY-055

package dashboardd

import (
	"context"
	"net/http"
	"os"

	"github.com/smahud/wrappers-go/internal/app"
)

// RepoEnv names the optional variable that points at the directory holding wrappers.json; without it the
// working directory is used (the original read <repo>/wrappers.json with the repo root fixed by the unit's
// WorkingDirectory). It is the dashboard's only configuration besides the bind flags.
const RepoEnv = "WRAPPER_REPO_DIR"

// drainSec is the graceful-shutdown window of the dashboard: the service is read-only and its SSE viewers never
// finish on their own, so the window is short enough to sit inside the unit's TimeoutStopSec=15; streams still open
// when it expires are aborted through the base context.
const drainSec = 5

// Spec is the process description handed to app.Run by cmd/dashboard: bind 127.0.0.1:9106 (flags win), no
// provider credentials (the boot environment file is not read at all: the dashboard only reads wrappers.json),
// the handler built by New, and a shutdown that cancels refreshes and closes the upstream client.
func Spec() app.Spec {
	spec := app.Dashboard()
	// The dashboard never loads provider .env files (DASHBOARD-001): its boot and reload env file is the empty
	// device, so no credential file in the working directory is ever parsed.
	spec.EnvFile = os.DevNull
	spec.DrainSec = drainSec
	var srv *Server
	spec.Build = func(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
		srv = New(Config{Repo: rt.Env.Load().Get(RepoEnv), Log: rt.Log})
		return srv.Handler(), nil, nil
	}
	spec.Drain = func(ctx context.Context) error { return srv.Tracker().Wait(ctx) }
	spec.InFlight = func() int { return srv.Tracker().InFlight() }
	spec.OnStop = []func(context.Context){func(context.Context) { srv.Close() }}
	return spec
}
