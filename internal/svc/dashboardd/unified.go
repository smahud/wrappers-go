// Parity: dashboard/app.py:246-272,711; dashboard/systemd/wrapper-dashboard.service | DASHBOARD-001, DEPLOY-055
package dashboardd

import (
	"context"
	"net/http"

	"github.com/smahud/wrappers-go/internal/app"
)

// Handler is the exported function for unified gateway to mount dashboard in-process.
// It returns the same handler as Spec().Build would, suitable for mounting at root path.
func Handler(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
	spec := Spec()
	return spec.Build(ctx, rt)
}
