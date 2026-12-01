// Parity: tests/e2e_runtime/process_isolation.py:1-72 | DEPLOY-007, CONTRACT-051
// Package isolation keeps executable tests away from production credentials
// and state: allow-listed environments with fake keys and temp state, free
// loopback ports, a subprocess launcher and the frozen-provider scope guard.
package isolation

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// TempT is the part of *testing.T that NewEnv needs.
type TempT interface {
	Helper()
	TempDir() string
}

// Env is an isolated process environment: nothing is inherited from the
// parent, every state file lives in Dir, every credential is fake.
type Env struct {
	Dir  string
	vars map[string]string
}

// DefaultPath is the fixed PATH of isolated children (no parent value is read).
const DefaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// NewEnv creates an isolated environment in a fresh test temp directory.
func NewEnv(t TempT) *Env {
	t.Helper()
	return NewEnvDir(t.TempDir())
}

// NewEnvDir creates an isolated environment rooted at dir (created if absent).
func NewEnvDir(dir string) *Env {
	_ = os.MkdirAll(dir, 0o700)
	p := func(name string) string { return filepath.Join(dir, name) }
	return &Env{Dir: dir, vars: map[string]string{
		"PATH": DefaultPath, "HOME": dir, "TMPDIR": dir, "LANG": "C.UTF-8",
		"WRAPPER_SKIP_DOTENV": "true", "VERIFY_ON_BOOT": "false", "FREE_ONLY": "no",
		"VERIFY_PERIODIC_ENABLED": "false",
		"AUTH_PATH":               p("missing-auth.json"),
		"MODEL_REGISTRY_URL":      "", "MODEL_REGISTRY_ADMIN_TOKEN": "", "MODEL_REGISTRY_STRICT": "false",
		"MODEL_STATE_DB":    p("model-state.db"),
		"MODEL_REGISTRY_DB": p("registry.db"),
		"METRICS_DB":        p("metrics.db"),
		// pytest isolates METRICS_SNAPSHOT_FILE to a temp dir before collection (conftest.py).
		"METRICS_SNAPSHOT_FILE":        p("metrics-snapshot.json"),
		"CATALOG_DB":                   p("missing-catalog.db"),
		"LOG_FILE":                     p("wrapper.log"),
		"EVENTS_FILE":                  p("events.jsonl"),
		"ALERT_OUTPUT":                 p("alert-history.jsonl"),
		"LOKI_PUSH_URL":                "http://127.0.0.1:0/disabled-loki",
		"NGC_CONTEXT_CACHE_FILE":       p("ngc-context.json"),
		"NGC_FEATURED_MODELS_URL":      "http://127.0.0.1:0/disabled-ngc",
		"NVIDIA_BUILD_CONTEXT_ENABLED": "false",
	}}
}

// Set adds or overrides one variable and returns e.
func (e *Env) Set(k, v string) *Env { e.vars[k] = v; return e }

// SetAll overrides several variables.
func (e *Env) SetAll(m map[string]string) *Env {
	for k, v := range m {
		e.vars[k] = v
	}
	return e
}

// Get returns a variable of the isolated environment.
func (e *Env) Get(k string) string { return e.vars[k] }

// Map returns a copy of the variables.
func (e *Env) Map() map[string]string {
	out := make(map[string]string, len(e.vars))
	for k, v := range e.vars {
		out[k] = v
	}
	return out
}

// Environ renders KEY=VALUE pairs sorted by key, for exec.Cmd.Env.
func (e *Env) Environ() []string {
	keys := make([]string, 0, len(e.vars))
	for k := range e.vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+e.vars[k])
	}
	return out
}

// FakeKeys returns n fake credentials "fake-<provider>-k1".."fake-<provider>-kN".
func FakeKeys(provider string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("fake-%s-k%d", provider, i+1)
	}
	return out
}
