// Parity: model-registry/service.py:454-466 | MODEL-001, MODEL-002, DEPLOY-030, DEPLOY-056
package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/smahud/wrappers-go/internal/app"
	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/svc/registryd"
)

func main() {
	// MODEL-002: Self-load model-registry/.env at startup (existing env wins)
	// app.Run with EnvFile and BootSpec.Defaults handles .env loading from working directory
	// MODEL-001: Git commit and source root - compute dynamically like Python
	sourceRoot := resolveSourceRoot()
	gitCommit := resolveGitCommit(sourceRoot)
	registryd.SetGitCommit(gitCommit)
	registryd.SetSourceRoot(sourceRoot)

	os.Exit(app.Run(app.Spec{
		Name:        "model-registry",
		Version:     "0.1.0",
		DefaultHost: "127.0.0.1",
		DefaultPort: 9200,
		HostEnv:     "MODEL_REGISTRY_HOST",
		PortEnv:     "MODEL_REGISTRY_PORT",
		EnvFile:     "model-registry/.env",
		Boot: envfile.BootSpec{
			Defaults: []string{"model-registry/.env"},
		},
		Log: app.LogSpec{
			Name:         "model-registry",
			Label:        "[model-registry]",
			DefaultFile:  "model-registry.log",
			FallbackFile: "/tmp/model-registry.log",
			Rotate:       false,
		},
		Validate: validateConfig,
		IntVars: []string{
			"MODEL_REGISTRY_PORT",
			"MAX_REQUEST_BYTES",
		},
		Build: buildService,
		Messages: app.Messages{
			Start:        "[lifecycle] model-registry %s (%s) starting",
			Ready:        "[lifecycle] model-registry listening on %s:%d",
			Stopping:     "[lifecycle] model-registry shutting down gracefully...",
			Drained:      "[lifecycle] all requests drained",
			DrainTimeout: "[lifecycle] drain timeout — %d request(s) still in flight",
			Complete:     "[lifecycle] model-registry stopped",
		},
	}))
}

// resolveSourceRoot computes the source root dynamically like Python's Path(__file__).resolve().parents[1]
// Uses git rev-parse --show-toplevel to find the repository root.
func resolveSourceRoot() string {
	// Try git rev-parse --show-toplevel from the binary's directory
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	cmd.Dir = getBinaryDir()
	output, err := cmd.Output()
	if err == nil {
		return strings.TrimSpace(string(output))
	}
	// Fallback: try from current working directory
	cmd = exec.Command("git", "rev-parse", "--show-toplevel")
	output, err = cmd.Output()
	if err == nil {
		return strings.TrimSpace(string(output))
	}
	// Final fallback: use the binary's directory's parent (for when binary is in repo root)
	// This matches Python's Path(__file__).resolve().parents[1] when __file__ is in cmd/model-registry/
	binDir := getBinaryDir()
	// If binary is in repo_root/cmd/model-registry/, parent's parent is repo_root
	return filepath.Dir(filepath.Dir(binDir))
}

func getBinaryDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

// resolveGitCommit runs git rev-parse HEAD at startup like Python's _resolve_git_commit
func resolveGitCommit(sourceRoot string) string {
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = sourceRoot
	output, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(output))
}

func validateConfig(env *envfile.View, out io.Writer) error {
	// Validate MODEL_REGISTRY_ADMIN_TOKEN presence (warn only, not fail)
	token := strings.TrimSpace(env.Get("MODEL_REGISTRY_ADMIN_TOKEN"))
	if token == "" {
		_, _ = out.Write([]byte("WARNING: MODEL_REGISTRY_ADMIN_TOKEN not set; internal endpoints will return 503\n"))
	}
	return nil
}

func buildService(ctx context.Context, rt *app.Runtime) (http.Handler, []app.Task, error) {
	// MODEL-001/002: Read admin token from runtime environment (after .env loading)
	adminToken := strings.TrimSpace(rt.Env.Load().Get("MODEL_REGISTRY_ADMIN_TOKEN"))
	registryd.SetAdminToken(adminToken)

	handler, tasks, err := registryd.NewService(ctx, rt)
	if err != nil {
		return nil, nil, err
	}
	// Register DB close on shutdown via Spec.OnStop (not Task)
	db := registryd.GetDBForClose()
	if db != nil {
		// We need to add OnStop to the spec, but Build doesn't have access to Spec.
		// Instead, return a Task that closes the DB on context cancellation.
		tasks = append(tasks, app.Task{
			Name: "db-close",
			Run: func(ctx context.Context) error {
				<-ctx.Done()
				db.Close()
				return nil
			},
		})
	}
	return handler, tasks, nil
}
