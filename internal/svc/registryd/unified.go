// Parity: model-registry/service.py | AUTH-017, MODEL-001..017, MODEL-021, MODEL-022, MODEL-027, MODEL-033, MODEL-035, MODEL-038, MODEL-063, DEPLOY-030, DEPLOY-056
package registryd

import (
	"context"
	"net/http"
	"strings"

	"github.com/smahud/wrappers-go/internal/app"
)

// Handler is the exported function for unified gateway to mount model-registry in-process.
// It creates the registry service and applies admin token from env, exactly as cmd/model-registry/main.go does.
func Handler(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
	// MODEL-001/002: Read admin token from runtime environment (after .env loading)
	adminToken := strings.TrimSpace(rt.Env.Load().Get("MODEL_REGISTRY_ADMIN_TOKEN"))
	SetAdminToken(adminToken)

	handler, tasks, err := NewService(ctx, rt)
	if err != nil {
		return nil, nil, err
	}
	return handler, tasks, nil
}
