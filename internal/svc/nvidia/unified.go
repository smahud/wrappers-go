// Parity: nvidia-python/src/main.py:5335-5455 | NVIDIA-001, NVIDIA-002, NVIDIA-003, NVIDIA-004, NVIDIA-005, NVIDIA-006, NVIDIA-007, NVIDIA-048, NVIDIA-049, NVIDIA-050, DEPLOY-027, CONTRACT-004
package nvidia

import (
	"context"
	"net/http"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/model"
)

// Build is the exported function for unified gateway to mount NVIDIA in-process.
// It wraps Assemble with a minimal in-memory model.Local (no persistence) for gateway use.
func Build(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
	envView := rt.Env.Load()
	logger := rt.Logs.Logger("nvidia-gateway")

	// For the gateway, we use an in-memory model.Local without persistence
	// since the gateway's model registry handles persistence centrally
	_, err := model.NewLocal("nvidia", model.Options{
		Persister: nil, // in-memory only
		Logf:      logger.Errorf,
	})
	if err != nil {
		return nil, nil, err
	}

	// Assemble with nil metricsRecorder so it creates its own (in-memory for gateway)
	handler, tasks, _, err := Assemble(envView, logger, nil, false)
	if err != nil {
		return nil, nil, err
	}

	return handler, tasks, nil
}
