// Parity: openrouter/src/main.py:3787-3810; nvidia-python/cmd/wrapper-nvidia/main.go | DEPLOY-029
package main

import (
	"os"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/svc/openrouter"
)

var (
	version = "1.0.0"
	commit  = "unknown"
	dirty   = false
)

func main() {
	os.Exit(app.Run(app.Spec{
		Name:        "wrapper-openrouter",
		DefaultPort: 9103,
		Validate:    openrouter.ValidateConfig,
		Build:       openrouter.Build,
	}))
}
