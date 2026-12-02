// Parity: dashboard/app.py:711; dashboard/systemd/wrapper-dashboard.service | DASHBOARD-001, DEPLOY-055

// Command dashboard is the unified read-only wrapper dashboard (port 9106).
package main

import (
	"os"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/svc/dashboardd"
)

func main() { os.Exit(app.Run(dashboardd.Spec())) }
