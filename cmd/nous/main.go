// Parity: nous/src/main.py:3105-3180 | AUTH-010, AUTH-011, NOUS-001, NOUS-002, NOUS-003, NOUS-004, NOUS-004, NOUS-005, NOUS-006, NOUS-007, NOUS-008, NOUS-009, NOUS-010, NOUS-011, NOUS-012, NOUS-013, NOUS-014, NOUS-015, NOUS-016, NOUS-017, NOUS-018, NOUS-019, NOUS-020, NOUS-021, NOUS-022, NOUS-023, NOUS-024, NOUS-025, NOUS-026, NOUS-027, NOUS-028, NOUS-029, NOUS-030, NOUS-031, NOUS-032, NOUS-033, NOUS-034, NOUS-035, NOUS-036, NOUS-037, NOUS-038, NOUS-039, NOUS-040, NOUS-041, NOUS-042, NOUS-043, NOUS-044, NOUS-045, NOUS-046, NOUS-047, NOUS-048, NOUS-049, NOUS-050, NOUS-051, NOUS-053, STREAMING-007, STREAMING-028, STREAMING-029, STREAMING-030, STREAMING-036, STREAMING-051, TRANSLATIONS-040, TRANSLATIONS-044, RESPONSES-044, RESPONSES-046, METRICS-014, METRICS-015, DEPLOY-028, CONTRACT-040
package main

import (
	"os"
	"time"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/svc/nous"
)

var (
	version = "2.0.0"
	commit  = "unknown"
	dirty   = false
)

func main() {
	os.Exit(app.Run(app.Spec{
		Name:        "nous",
		Version:     version,
		DefaultHost: "127.0.0.1",
		DefaultPort: 9102,
		HostEnv:     "LISTEN_HOST",
		PortEnv:     "LISTEN_PORT",
		EnvFile:     ".env",
		Boot: envfile.BootSpec{
			Defaults: []string{".env"},
		},
		Log: app.LogSpec{
			Name:         "wrapper-nous",
			Label:        "[nous]",
			DefaultFile:  "/root/wrapper/nous/wrapper_nous.log",
			FallbackFile: "/tmp/wrapper-nous.log",
			Rotate:       true,
		},
		Validate: nous.ValidateConfig,
		Build:    nous.Build,
		Messages: app.Messages{
			Start:        "wrapper-nous v%s (%s) starting",
			Ready:        "wrapper-nous listening on %s:%d",
			Stopping:     "[lifecycle] wrapper-nous shutting down gracefully...",
			Drained:      "[lifecycle] all requests drained",
			DrainTimeout: "[lifecycle] drain timeout — %d request(s) still in flight",
			Complete:     "[lifecycle] wrapper-nous shutdown complete",
		},
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       75 * time.Second,
	}))
}
