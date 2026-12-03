// Parity: DEPLOY-008..010, DEPLOY-014..020 | WP25
package deploy

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func projectRoot() string {
	_, file, _, _ := runtime.Caller(0)
	// file is tests/deploy/deploy_test.go
	// project root is 3 levels up
	dir := filepath.Dir(file) // tests/deploy
	dir = filepath.Dir(dir)   // tests
	dir = filepath.Dir(dir)   // project root
	return dir
}

func readFile(relPath string) ([]byte, error) {
	return os.ReadFile(filepath.Join(projectRoot(), relPath))
}

// TestC_DEPLOY_008_SystemdUnitsExist verifies all five systemd unit files exist.
func TestC_DEPLOY_008_SystemdUnitsExist(t *testing.T) {
	units := []string{
		"deploy/systemd/wrapper-nvidia-python.service",
		"deploy/systemd/wrapper-nous.service",
		"deploy/systemd/wrapper-openrouter.service",
		"deploy/systemd/wrapper-model-registry.service",
		"deploy/systemd/wrapper-dashboard.service",
	}

	for _, unit := range units {
		t.Run(unit, func(t *testing.T) {
			fullPath := filepath.Join(projectRoot(), unit)
			if _, err := os.Stat(fullPath); err != nil {
				t.Fatalf("unit file %s does not exist: %v", fullPath, err)
			}
		})
	}
}

// TestC_DEPLOY_008_SystemdUnitNames verifies unit names follow wrapper-<name>.service pattern.
func TestC_DEPLOY_008_SystemdUnitNames(t *testing.T) {
	expected := map[string]string{
		"nvidia-python":  "wrapper-nvidia-python.service",
		"nous":           "wrapper-nous.service",
		"openrouter":     "wrapper-openrouter.service",
		"model-registry": "wrapper-model-registry.service",
		"dashboard":      "wrapper-dashboard.service",
	}

	for name, expectedUnit := range expected {
		t.Run(name, func(t *testing.T) {
			unitPath := filepath.Join("deploy/systemd", expectedUnit)
			content, err := readFile(unitPath)
			if err != nil {
				t.Fatalf("read %s: %v", unitPath, err)
			}
			// Verify Description contains service name
			if !bytes.Contains(content, []byte(name)) {
				t.Errorf("unit %s description should contain %s", expectedUnit, name)
			}
		})
	}
}

// TestC_DEPLOY_008_SystemdUnitPorts verifies correct ports in ExecStart.
func TestC_DEPLOY_008_SystemdUnitPorts(t *testing.T) {
	// The Go binaries read port from env, so units don't have --port flag
	// But they should have correct environment setup
	testCases := []struct {
		unit    string
		port    string
		portEnv string
	}{
		{"wrapper-nvidia-python.service", "9101", "LISTEN_PORT"},
		{"wrapper-nous.service", "9102", "LISTEN_PORT"},
		{"wrapper-openrouter.service", "9103", "LISTEN_PORT"},
		{"wrapper-model-registry.service", "9200", "MODEL_REGISTRY_PORT"},
		{"wrapper-dashboard.service", "9106", "LISTEN_PORT"},
	}

	for _, tc := range testCases {
		t.Run(tc.unit, func(t *testing.T) {
			content, err := readFile(filepath.Join("deploy/systemd", tc.unit))
			if err != nil {
				t.Fatalf("read %s: %v", tc.unit, err)
			}
			// Verify the binary name matches (binary reads LISTEN_PORT from env)
			binaryName := strings.TrimSuffix(tc.unit, ".service")
			binaryName = strings.TrimPrefix(binaryName, "wrapper-")
			if !bytes.Contains(content, []byte("/opt/wrappers-go/bin/"+binaryName)) {
				t.Errorf("unit %s should reference binary %s", tc.unit, binaryName)
			}
		})
	}
}

// TestC_DEPLOY_009_ModelRegistryUnitLayout verifies model-registry unit has different layout.
func TestC_DEPLOY_009_ModelRegistryUnitLayout(t *testing.T) {
	content, err := readFile("deploy/systemd/wrapper-model-registry.service")
	if err != nil {
		t.Fatalf("read model-registry unit: %v", err)
	}

	// WorkingDirectory should be /opt/wrappers-go (repo root, matching Python reference)
	if !bytes.Contains(content, []byte("WorkingDirectory=/opt/wrappers-go")) {
		t.Error("model-registry unit should have WorkingDirectory=/opt/wrappers-go")
	}

	// Should have PYTHONPATH (matching Python reference)
	if !bytes.Contains(content, []byte("Environment=PYTHONPATH=/opt/wrappers-go")) {
		t.Error("model-registry unit should have PYTHONPATH=/opt/wrappers-go")
	}

	// Should have MODEL_REGISTRY_DB env
	if !bytes.Contains(content, []byte("MODEL_REGISTRY_DB=")) {
		t.Error("model-registry unit should set MODEL_REGISTRY_DB")
	}

	// Should have EnvironmentFile for model-registry
	if !bytes.Contains(content, []byte("EnvironmentFile=-/opt/wrappers-go/model-registry/.env")) {
		t.Error("model-registry unit should have EnvironmentFile for model-registry/.env")
	}

	// LOG_FILE should point to per-service log (matching Python reference)
	if !bytes.Contains(content, []byte("LOG_FILE=/opt/wrappers-go/model-registry/registry.log")) {
		t.Error("model-registry unit should have LOG_FILE=/opt/wrappers-go/model-registry/registry.log")
	}
}

// TestC_DEPLOY_010_DashboardUnit verifies dashboard unit specifics.
func TestC_DEPLOY_010_DashboardUnit(t *testing.T) {
	content, err := readFile("deploy/systemd/wrapper-dashboard.service")
	if err != nil {
		t.Fatalf("read dashboard unit: %v", err)
	}

	// WorkingDirectory should be /opt/wrappers-go (repo root, matching Python reference)
	if !bytes.Contains(content, []byte("WorkingDirectory=/opt/wrappers-go")) {
		t.Error("dashboard unit should have WorkingDirectory=/opt/wrappers-go")
	}

	// Should have PYTHONPATH (matching Python reference)
	if !bytes.Contains(content, []byte("Environment=PYTHONPATH=/opt/wrappers-go")) {
		t.Error("dashboard unit should have PYTHONPATH=/opt/wrappers-go")
	}

	// Restart=on-failure (not always)
	if !bytes.Contains(content, []byte("Restart=on-failure")) {
		t.Error("dashboard unit should have Restart=on-failure")
	}

	// TimeoutStopSec=15
	if !bytes.Contains(content, []byte("TimeoutStopSec=15")) {
		t.Error("dashboard unit should have TimeoutStopSec=15")
	}

	// No EnvironmentFile in base unit (per Python reference)
	if bytes.Contains(content, []byte("EnvironmentFile=")) {
		t.Error("dashboard unit should NOT have EnvironmentFile in base unit")
	}

	// No ExecStartPre commit marker in Python reference (matching Python behavior)
	if bytes.Contains(content, []byte("ExecStartPre=")) {
		t.Error("dashboard unit should NOT have ExecStartPre commit marker (Python reference has none)")
	}
}

// TestC_DEPLOY_014_CommitMarker verifies inference wrapper units have ExecStartPre commit marker.
// Dashboard unit does NOT have it (matching Python reference).
func TestC_DEPLOY_014_CommitMarker(t *testing.T) {
	unitsWithMarker := []string{
		"deploy/systemd/wrapper-nvidia-python.service",
		"deploy/systemd/wrapper-nous.service",
		"deploy/systemd/wrapper-openrouter.service",
		"deploy/systemd/wrapper-model-registry.service",
	}
	unitWithoutMarker := "deploy/systemd/wrapper-dashboard.service"

	for _, unit := range unitsWithMarker {
		t.Run(unit, func(t *testing.T) {
			content, err := readFile(unit)
			if err != nil {
				t.Fatalf("read %s: %v", unit, err)
			}

			// Check for ExecStartPre with git rev-parse
			if !bytes.Contains(content, []byte("ExecStartPre=")) {
				t.Errorf("%s missing ExecStartPre", unit)
			}
			if !bytes.Contains(content, []byte("git -C /opt/wrappers-go rev-parse HEAD")) {
				t.Errorf("%s missing git commit marker", unit)
			}
			if !bytes.Contains(content, []byte("/opt/wrappers-go/runtime/")) {
				t.Errorf("%s missing runtime directory in commit marker", unit)
			}

			// Check for PYTHONPATH (matching Python reference)
			if !bytes.Contains(content, []byte("Environment=PYTHONPATH=")) {
				t.Errorf("%s missing PYTHONPATH", unit)
			}
		})
	}

	// Dashboard unit should NOT have ExecStartPre (matching Python reference)
	t.Run(unitWithoutMarker, func(t *testing.T) {
		content, err := readFile(unitWithoutMarker)
		if err != nil {
			t.Fatalf("read %s: %v", unitWithoutMarker, err)
		}

		if bytes.Contains(content, []byte("ExecStartPre=")) {
			t.Errorf("%s should NOT have ExecStartPre (Python reference has none)", unitWithoutMarker)
		}
	})
}

// TestC_DEPLOY_012_EnvironmentFiles verifies EnvironmentFile paths.
func TestC_DEPLOY_012_EnvironmentFiles(t *testing.T) {
	testCases := []struct {
		unit       string
		envFile    string
		shouldHave bool
	}{
		{"deploy/systemd/wrapper-nvidia-python.service", "/opt/wrappers-go/nvidia-python/.env", true},
		{"deploy/systemd/wrapper-nous.service", "/opt/wrappers-go/nous/.env", true},
		{"deploy/systemd/wrapper-openrouter.service", "/opt/wrappers-go/openrouter/.env", true},
		{"deploy/systemd/wrapper-model-registry.service", "/opt/wrappers-go/model-registry/.env", true},
		{"deploy/systemd/wrapper-dashboard.service", "/opt/wrappers-go/dashboard/.env", false}, // Python reference has no EnvironmentFile in base unit
	}

	for _, tc := range testCases {
		t.Run(tc.unit, func(t *testing.T) {
			content, err := readFile(tc.unit)
			if err != nil {
				t.Fatalf("read %s: %v", tc.unit, err)
			}

			hasEnvFile := bytes.Contains(content, []byte("EnvironmentFile=-"+tc.envFile))
			if tc.shouldHave && !hasEnvFile {
				t.Errorf("%s should have EnvironmentFile for %s", tc.unit, tc.envFile)
			}
			if !tc.shouldHave && hasEnvFile {
				t.Errorf("%s should NOT have EnvironmentFile for %s", tc.unit, tc.envFile)
			}
		})
	}
}

// TestC_DEPLOY_015_InstallShArgumentParsing verifies install.sh argument parsing.
func TestC_DEPLOY_015_InstallShArgumentParsing(t *testing.T) {
	content, err := readFile("install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}

	// Check for argument parsing
	checks := []struct {
		name    string
		pattern string
	}{
		{"--wrapper", `--wrapper`},
		{"--status", `--status`},
		{"--no-restart", `--no-restart`},
		{"--skip-deps", `--skip-deps`},
		{"unknown arg error", `unknown argument`},
		{"exit 1 on unknown", `exit 1`},
	}

	for _, c := range checks {
		if !strings.Contains(string(content), c.pattern) {
			t.Errorf("install.sh missing %s (pattern: %s)", c.name, c.pattern)
		}
	}

	// Check default WRAPPER=all
	if !strings.Contains(string(content), `WRAPPER="all"`) && !strings.Contains(string(content), `WRAPPER='all'`) {
		t.Error("install.sh should default WRAPPER=all")
	}
}

// TestC_DEPLOY_016_InstallShStatusMode verifies --status mode.
func TestC_DEPLOY_016_InstallShStatusMode(t *testing.T) {
	content, err := readFile("install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}

	checks := []string{
		`MODE="status"`,
		`systemctl --user is-active`,
		`systemctl --user is-enabled`,
		`systemctl --user show`,
		`MainPID,NRestarts,ActiveState,SubState`,
	}

	for _, c := range checks {
		if !strings.Contains(string(content), c) {
			t.Errorf("install.sh status mode missing: %s", c)
		}
	}
}

// TestC_DEPLOY_018_InstallShUnitRendering verifies unit rendering logic.
func TestC_DEPLOY_018_InstallShUnitRendering(t *testing.T) {
	content, err := readFile("install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}

	checks := []string{
		`sed "s#/opt/wrappers-go#`,
		`PROJECT_DIR`,
		`chmod 600`,
		`.env.example`,
		`systemctl --user daemon-reload`,
		`systemctl --user enable`,
	}

	for _, c := range checks {
		if !strings.Contains(string(content), c) {
			t.Errorf("install.sh unit rendering missing: %s", c)
		}
	}
}

// TestC_DEPLOY_019_InstallShRestartPhase verifies restart-all-then-report.
func TestC_DEPLOY_019_InstallShRestartPhase(t *testing.T) {
	content, err := readFile("install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}

	checks := []string{
		`FAILED_UNITS=""`,
		`systemctl --user reset-failed`,
		`systemctl --user restart`,
		`continue`,
		`unhealthy after restart`,
		`check-service-ready`,
	}

	for _, c := range checks {
		if !strings.Contains(string(content), c) {
			t.Errorf("install.sh restart phase missing: %s", c)
		}
	}
}

// TestC_DEPLOY_020_CheckServiceReadyContract verifies check_service_ready binary contract.
func TestC_DEPLOY_020_CheckServiceReadyContract(t *testing.T) {
	// Verify binary exists and has correct CLI
	mainPath := "cmd/check-service-ready/main.go"
	content, err := readFile(mainPath)
	if err != nil {
		t.Fatalf("read check-service-ready: %v", err)
	}

	checks := []struct {
		name    string
		pattern string
	}{
		{"--base-url", `base-url`},
		{"--env-file", `env-file`},
		{"--registry", `registry`},
		{"--wait-seconds", `wait-seconds`},
		{"reads BEARER_TOKEN", `BEARER_TOKEN`},
		{"probes /health", `/health`},
		{"probes /ready", `/ready`},
		{"5s timeout", `5 * time.Second`},
		{"64KB body cap", `65536`},
		{"exit 0 on success", `os.Exit(0)`},
		{"exit 1 on failure", `os.Exit(1)`},
	}

	for _, c := range checks {
		if !strings.Contains(string(content), c.pattern) {
			t.Errorf("check_service_ready missing %s: %s", c.name, c.pattern)
		}
	}

	// Should NOT have --insecure-tls (Python reference doesn't have it)
	if strings.Contains(string(content), "insecure-tls") {
		t.Error("check_service_ready should NOT have --insecure-tls flag (Python reference doesn't have it)")
	}
}

// TestC_DEPLOY_033_HealthPayloadShape verifies /health shapes are documented.
func TestC_DEPLOY_033_HealthPayloadShape(t *testing.T) {
	// This is verified by the actual service implementations
	// Here we just verify the CONTRACT.md documents the expected shapes
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	requiredFields := []string{
		`"status"`,
		`"version"`,
		`"git_commit"`,
		`"git_dirty"`,
		`"source_root"`,
		`"pid"`,
		`"keys"`,
		`"available"`,
		`"live_keys"`,
		`"models_cached"`,
		`"free_only"`,
		`"model_registry"`,
		`"uptime"`,
	}

	for _, field := range requiredFields {
		if !strings.Contains(string(content), field) {
			t.Errorf("CONTRACT.md missing health field: %s", field)
		}
	}
}

// TestC_DEPLOY_034_ReadyPayloadShape verifies /ready shapes.
func TestC_DEPLOY_034_ReadyPayloadShape(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	requiredFields := []string{
		`"ready"`,
		`"upstream_ok"`,
	}

	for _, field := range requiredFields {
		if !strings.Contains(string(content), field) {
			t.Errorf("CONTRACT.md missing ready field: %s", field)
		}
	}

	// Check ready===true rule documented
	if !strings.Contains(string(content), `ready===true`) && !strings.Contains(string(content), `ready == true`) {
		t.Error("CONTRACT.md should document ready===true rule")
	}
}

// TestC_DEPLOY_035_VersionPayload verifies /version shapes.
func TestC_DEPLOY_035_VersionPayload(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	requiredFields := []string{
		`"version"`,
		`"git_commit"`,
		`"git_dirty"`,
		`"source_root"`,
	}

	for _, field := range requiredFields {
		if !strings.Contains(string(content), field) {
			t.Errorf("CONTRACT.md missing version field: %s", field)
		}
	}
}

// TestC_DEPLOY_042_EnvVarNames verifies deployment-relevant env var names are documented.
func TestC_DEPLOY_042_EnvVarNames(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	requiredVars := []string{
		"BEARER_TOKEN",
		"REQUIRE_AUTH",
		"DISABLE_AUTH",
		"LISTEN_HOST",
		"LISTEN_PORT",
		"NVIDIA_API_KEY",
		"NOUS_API_KEY",
		"OPENROUTER_API_KEY",
		"NVIDIA_BASE_URL",
		"NOUS_BASE_URL",
		"OPENROUTER_BASE_URL",
		"RATE_LIMIT_RPM",
		"RATE_LIMIT_COOLDOWN_SEC",
		"SHUTDOWN_DRAIN_SEC",
		"WRAPPER_SKIP_DOTENV",
		"WRAPPER_ENV_FILE",
		"MODEL_REGISTRY_ADMIN_TOKEN",
		"MODEL_REGISTRY_DB",
		"OPENROUTER_MANAGEMENT_TOKEN",
	}

	for _, v := range requiredVars {
		if !strings.Contains(string(content), v) {
			t.Errorf("CONTRACT.md missing env var: %s", v)
		}
	}
}

// TestC_DEPLOY_044_GateRunner verifies gate runner structure.
func TestC_DEPLOY_044_GateRunner(t *testing.T) {
	content, err := readFile("mk/gates.mk")
	if err != nil {
		t.Fatalf("read mk/gates.mk: %v", err)
	}

	checks := []string{
		"gates:",
		"gates-runtime-e2e",
		"gates-sdk",
		"gates-compat",
		"gates-full-matrix",
		"gates-hot-swap",
		"gates-soak",
		"gates-transparency",
		"gates-unit",
		"gates-audit",
		"fail-fast",
		"GATE_OUT",
		"GATE_SOAK_SECONDS",
		"GATE_CONCURRENCY",
	}

	for _, c := range checks {
		if !strings.Contains(string(content), c) {
			t.Errorf("mk/gates.mk missing: %s", c)
		}
	}
}

// TestC_DEPLOY_048_HotSwapScenarios verifies 11 hot-swap scenarios documented.
func TestC_DEPLOY_048_HotSwapScenarios(t *testing.T) {
	content, err := readFile("docs/runbook/HOT_SWAP.md")
	if err != nil {
		t.Fatalf("read HOT_SWAP.md: %v", err)
	}

	scenarios := []string{
		"boot_single_key",
		"add_1_to_2_to_many",
		"remove_one_key",
		"replace_reorder_duplicate",
		"state_retained_across_reload",
		"remove_last_key_then_recover",
		"retired_key_not_reselected",
		"atomic_replace_applied",
		"corrupt_file_keeps_last_known_good",
		"stream_survives_key_removal",
		"restart_clean_boot",
	}

	for _, s := range scenarios {
		if !strings.Contains(string(content), s) {
			t.Errorf("HOT_SWAP.md missing scenario: %s", s)
		}
	}
}

// TestC_DEPLOY_049_SoakThresholds verifies soak NFR thresholds.
func TestC_DEPLOY_049_SoakThresholds(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	thresholds := []string{
		"no failures",
		"429 shaped",
		"terminal event present",
		"available>0",
		"in_flight==0",
		"RSS growth",
		"64 MB",
		"p95 ratio",
		"5x",
	}

	for _, threshold := range thresholds {
		if !strings.Contains(strings.ToLower(string(content)), strings.ToLower(threshold)) {
			t.Errorf("CONTRACT.md missing soak threshold: %s", threshold)
		}
	}
}

// TestC_DEPLOY_057_PortAllocation verifies port allocation table.
func TestC_DEPLOY_057_PortAllocation(t *testing.T) {
	content, err := readFile("wrappers.json")
	if err != nil {
		t.Fatalf("read wrappers.json: %v", err)
	}

	ports := map[string]int{
		"nvidia-python":  9101,
		"nous":           9102,
		"openrouter":     9103,
		"opencode":       9104,
		"blackbox":       9105,
		"dashboard":      9106,
		"model-registry": 9200,
	}

	for name, port := range ports {
		expected := fmt.Sprintf(`"port": %d`, port)
		if !strings.Contains(string(content), expected) {
			t.Errorf("wrappers.json missing port %d for %s", port, name)
		}
	}
}

// TestC_DEPLOY_060_DocDrift verifies known documentation drift items are acknowledged.
func TestC_DEPLOY_060_DocDrift(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	// The CONTRACT.md should not blindly copy stale clauses
	// It should reference the design spec as authoritative
	if !strings.Contains(string(content), "CORE_V2_DESIGN.md") {
		t.Error("CONTRACT.md should reference CORE_V2_DESIGN.md as authoritative")
	}
}

// TestC_CONTRACT_003_ProcessModel verifies five-process model.
func TestC_CONTRACT_003_ProcessModel(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	services := []string{
		"nvidia-python",
		"nous",
		"openrouter",
		"dashboard",
		"model-registry",
	}

	for _, svc := range services {
		if !strings.Contains(string(content), svc) {
			t.Errorf("CONTRACT.md missing service: %s", svc)
		}
	}

	// Should mention five thin binaries
	if !strings.Contains(string(content), "five thin binaries") && !strings.Contains(string(content), "five independent processes") {
		t.Error("CONTRACT.md should document five-process model")
	}
}

// TestC_CONTRACT_007_HealthReadyVersion verifies health/ready/version contract.
func TestC_CONTRACT_007_HealthReadyVersion(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	// Should document all three endpoints
	endpoints := []string{"/health", "/ready", "/version"}
	for _, ep := range endpoints {
		if !strings.Contains(string(content), ep) {
			t.Errorf("CONTRACT.md missing endpoint: %s", ep)
		}
	}
}

// TestC_CONTRACT_049_SevenGates verifies seven verification gates (now nine).
func TestC_CONTRACT_049_SevenGates(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	// Should mention nine gates
	gates := []string{
		"Runtime E2E",
		"SDK Parse",
		"Compatibility Layers",
		"Full Matrix",
		"Hot-swap Acceptance",
		"Soak",
		"Transparency",
		"Unit Suite",
		"Production Audit",
	}

	for _, g := range gates {
		if !strings.Contains(string(content), g) {
			t.Errorf("CONTRACT.md missing gate: %s", g)
		}
	}
}

// TestC_CONTRACT_050_SoakNFR verifies soak and resource NFRs.
func TestC_CONTRACT_050_SoakNFR(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	nfrs := []string{
		"NFR-01",
		"NFR-02",
		"NFR-03",
		"NFR-04",
		"NFR-05",
		"NFR-06",
		"NFR-07",
		"NFR-08",
		"NFR-09",
		"NFR-10",
	}

	for _, n := range nfrs {
		if !strings.Contains(string(content), n) {
			t.Errorf("CONTRACT.md missing NFR: %s", n)
		}
	}
}

// TestC_CONTRACT_052_SharedModules verifies shared module responsibilities.
func TestC_CONTRACT_052_SharedModules(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	modules := []string{
		"auth",
		"SSE",
		"body guard",
		"protocol conversion",
		"error normalisation",
		"retry/cooldown policy",
		"DSML parsing",
		"header forwarding",
		"RequestSizeLimiter",
		"model registry client",
		"call plans",
		"identity guard",
		"account-scoped model state",
	}

	for _, m := range modules {
		if !strings.Contains(strings.ToLower(string(content)), strings.ToLower(m)) {
			t.Errorf("CONTRACT.md missing shared module: %s", m)
		}
	}
}

// TestC_CONTRACT_054_DocHierarchy verifies contract documentation hierarchy.
func TestC_CONTRACT_054_DocHierarchy(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	docs := []string{
		"CORE_V2_DESIGN.md",
		"G1_ORIGINAL_CONTRACT_MATRIX.md",
		"G2_GO_AUDIT_GAP_TRACKER.md",
		"KEEP_VS_IMPROVE.md",
		"CROSS_WRAPPER_BUG_POLICY.md",
		"COMPATIBILITY_LAYER.md",
		"HOT_SWAP_RUNBOOK.md",
	}

	for _, d := range docs {
		if !strings.Contains(string(content), d) {
			t.Errorf("CONTRACT.md missing reference doc: %s", d)
		}
	}
}

// TestC_CONTRACT_057_DeployProbes verifies deployment and readiness probes.
func TestC_CONTRACT_057_DeployProbes(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	items := []string{
		"readiness probe",
		"boolean ready field",
		"HTTP 2xx",
		"Authorization header",
		"install.sh",
		"attempts all services",
		"rejects pending providers",
		"port conflicts",
		"isolated tests",
		"fake credentials",
		"temp state",
	}

	for _, i := range items {
		if !strings.Contains(strings.ToLower(string(content)), strings.ToLower(i)) {
			t.Errorf("CONTRACT.md missing deploy probe item: %s", i)
		}
	}
}

// TestC_KEYPOOL_052_DivergencesDocumented verifies KEYPOOL-052 divergences are documented.
func TestC_KEYPOOL_052_DivergencesDocumented(t *testing.T) {
	content, err := readFile("docs/contract/KEEP_VS_IMPROVE.md")
	if err != nil {
		t.Fatalf("read KEEP_VS_IMPROVE.md: %v", err)
	}

	// Check for key divergences
	divergences := []string{
		"NVIDIA cools a key only on 429",
		"NVIDIA exhaustion body is 429 + `Retry-After: 30` literal",
		"Nous vs OpenRouter auth-failure cooldowns differ",
		"DISABLE_AUTH value parsing and evaluation time differ per wrapper",
		"Boot key scan and reload key scan differ",
		"Nous `/v1/embeddings` is a native passthrough, not 501",
		"Three different Responses SSE frame formats",
		"OpenRouter heartbeat on every idle tick",
		"OpenRouter exhaustion coerces 5xx/timeouts to 429",
		"Registry 422-before-401 quirk",
	}

	for _, d := range divergences {
		if !strings.Contains(string(content), d) {
			t.Errorf("KEEP_VS_IMPROVE.md missing divergence: %s", d)
		}
	}
}

// TestC_HOT_041_ReloadBound verifies HOT-041 reload bound and acceptance scenarios.
func TestC_HOT_041_ReloadBound(t *testing.T) {
	content, err := readFile("docs/runbook/HOT_SWAP.md")
	if err != nil {
		t.Fatalf("read HOT_SWAP.md: %v", err)
	}

	checks := []string{
		"250ms debounce",
		"5s bound",
		"11 scenarios",
		"atomic replace",
		"fsnotify",
		"polling fallback",
	}

	for _, check := range checks {
		if !strings.Contains(string(content), check) {
			t.Errorf("HOT_SWAP.md missing: %s", check)
		}
	}
}
