package deploy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readFile(path string) ([]byte, error) {
	return os.ReadFile(filepath.Join("..", "..", path))
}

// TestC_DEPLOY_008_UnitFiles verifies systemd unit files exist and are valid.
func TestC_DEPLOY_008_UnitFiles(t *testing.T) {
	units := []struct {
		path      string
		sections  []string
	}{
		{"deploy/systemd/wrappers-go.service", []string{"[Unit]", "[Service]", "[Install]"}},
		{"deploy/systemd/wrappers-go.target", []string{"[Unit]", "[Install]"}},
	}

	for _, unit := range units {
		content, err := readFile(unit.path)
		if err != nil {
			t.Errorf("missing unit file: %s", unit.path)
			continue
		}
		for _, req := range unit.sections {
			if !strings.Contains(string(content), req) {
				t.Errorf("%s missing section: %s", unit.path, req)
			}
		}
		if !strings.Contains(string(content), "WantedBy=") {
			t.Errorf("%s missing WantedBy", unit.path)
		}
	}
}

// TestC_DEPLOY_009_UnitFileContents verifies key fields in unit files.
func TestC_DEPLOY_009_UnitFileContents(t *testing.T) {
	content, err := readFile("deploy/systemd/wrappers-go.service")
	if err != nil {
		t.Fatalf("read wrappers-go.service: %v", err)
	}

	checks := []struct {
		name    string
		pattern string
	}{
		{"Description", "Wrappers-Go Unified Service"},
		{"Port", "9900"},
		{"ExecStart", "/opt/wrappers-go/bin/wrappers-go"},
		{"WorkingDirectory", "/opt/wrappers-go"},
		{"EnvironmentFile", "/opt/wrappers-go/.env"},
		{"Restart=always", "Restart=always"},
		{"TimeoutStopSec=120", "TimeoutStopSec=120"},
		{"StandardOutput append", "StandardOutput=append"},
		{"Log path", "/opt/wrappers-go/logs/wrappers-go.log"},
		{"ExecStartPre git commit", "git -C /opt/wrappers-go rev-parse HEAD"},
		{"WantedBy multi-user.target", "WantedBy=multi-user.target"},
	}

	for _, c := range checks {
		if !strings.Contains(string(content), c.pattern) {
			t.Errorf("wrappers-go.service missing %s: %s", c.name, c.pattern)
		}
	}
}

// TestC_DEPLOY_010_TargetFileContents verifies wrappers-go.target.
func TestC_DEPLOY_010_TargetFileContents(t *testing.T) {
	content, err := readFile("deploy/systemd/wrappers-go.target")
	if err != nil {
		t.Fatalf("read wrappers-go.target: %v", err)
	}

	checks := []struct {
		name    string
		pattern string
	}{
		{"Requires wrappers-go.service", "Requires=wrappers-go.service"},
		{"After wrappers-go.service", "After=wrappers-go.service"},
		{"WantedBy multi-user.target", "WantedBy=multi-user.target"},
	}

	for _, c := range checks {
		if !strings.Contains(string(content), c.pattern) {
			t.Errorf("wrappers-go.target missing %s: %s", c.name, c.pattern)
		}
	}
}

// TestC_DEPLOY_015_InstallShScopeValidation verifies install.sh validates scope.
func TestC_DEPLOY_015_InstallShScopeValidation(t *testing.T) {
	content, err := readFile("install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}

	checks := []string{
		`wrapper-scope`,
		`--repo-dir`,
		`--format install`,
		`scope validation failed`,
	}

	for _, c := range checks {
		if !strings.Contains(string(content), c) {
			t.Errorf("install.sh scope validation missing: %s", c)
		}
	}
}

// TestC_DEPLOY_016_InstallShStatusMode verifies status mode.
func TestC_DEPLOY_016_InstallShStatusMode(t *testing.T) {
	content, err := readFile("install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}

	checks := []string{
		`MODE="status"`,
		`systemctl is-active wrappers-go.service`,
		`systemctl is-enabled wrappers-go.service`,
		`systemctl show wrappers-go.service`,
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
		`systemctl daemon-reload`,
		`systemctl enable wrappers-go.service`,
		`/etc/systemd/system/wrappers-go.service`,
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
		`systemctl reset-failed wrappers-go.service`,
		`systemctl restart wrappers-go.service`,
		`check-service-ready`,
		`wrappers-go ready`,
		`unhealthy after restart`,
	}

	for _, c := range checks {
		if !strings.Contains(string(content), c) {
			t.Errorf("install.sh restart phase missing: %s", c)
		}
	}
}

// TestC_DEPLOY_020_CheckServiceReadyContract verifies check_service_ready binary contract.
func TestC_DEPLOY_020_CheckServiceReadyContract(t *testing.T) {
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
		t.Error("check_service_ready should not have --insecure-tls")
	}
}

// TestC_DEPLOY_027_NvidiaOnly verifies NVIDIA provider unit is absent (now unified).
func TestC_DEPLOY_027_NvidiaOnly(t *testing.T) {
	// Legacy per-provider units should not exist in deploy/systemd
	legacyUnits := []string{
		"deploy/systemd/wrapper-nvidia-python.service",
		"deploy/systemd/wrapper-nous.service",
		"deploy/systemd/wrapper-openrouter.service",
		"deploy/systemd/wrapper-dashboard.service",
		"deploy/systemd/wrapper-model-registry.service",
	}

	for _, unit := range legacyUnits {
		if _, err := os.Stat(filepath.Join("..", "..", unit)); err == nil {
			t.Errorf("legacy unit file should not exist: %s", unit)
		}
	}
}

// TestC_DEPLOY_030_ModelRegistryUnit verifies model-registry is embedded (no separate unit).
func TestC_DEPLOY_030_ModelRegistryUnit(t *testing.T) {
	// Model registry is now embedded in wrappers-go.service
	// Verify no separate model-registry unit exists
	if _, err := os.Stat(filepath.Join("..", "..", "deploy/systemd/wrapper-model-registry.service")); err == nil {
		t.Error("model-registry should be embedded, no separate unit file")
	}
}

// TestC_DEPLOY_031_InstallShDeps verifies install.sh handles deps correctly.
func TestC_DEPLOY_031_InstallShDeps(t *testing.T) {
	content, err := readFile("install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}

	checks := []string{
		`go mod download`,
		`make build`,
	}

	for _, c := range checks {
		if !strings.Contains(string(content), c) {
			t.Errorf("install.sh deps missing: %s", c)
		}
	}
}

// TestC_DEPLOY_032_InstallShNoRestartFlag verifies --no-restart flag.
func TestC_DEPLOY_032_InstallShNoRestartFlag(t *testing.T) {
	content, err := readFile("install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}

	if !strings.Contains(string(content), `--no-restart`) {
		t.Error("install.sh missing --no-restart flag")
	}
}

// TestC_DEPLOY_033_HealthContract verifies health endpoint contract.
func TestC_DEPLOY_033_HealthContract(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	fields := []string{
		`"status"`,
		`"version"`,
		`"git_commit"`,
		`"git_dirty"`,
		`"source_root"`,
		`"pid"`,
		`"providers"`,
		`"models_cached"`,
		`"uptime"`,
	}

	for _, f := range fields {
		if !strings.Contains(string(content), f) {
			t.Errorf("CONTRACT.md health contract missing field: %s", f)
		}
	}
}

// TestC_DEPLOY_034_ReadyContract verifies ready endpoint contract.
func TestC_DEPLOY_034_ReadyContract(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	fields := []string{
		`"ready"`,
		`"upstream_ok"`,
		`"providers"`,
	}

	for _, f := range fields {
		if !strings.Contains(string(content), f) {
			t.Errorf("CONTRACT.md ready contract missing field: %s", f)
		}
	}

	// HTTP 200 with ready: false is NORMAL
	if !strings.Contains(string(content), `ready: false`) && !strings.Contains(string(content), `ready:false`) {
		t.Error("CONTRACT.md should document that ready: false with HTTP 200 is normal")
	}
}

// TestC_DEPLOY_035_VersionContract verifies version endpoint contract.
func TestC_DEPLOY_035_VersionContract(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	fields := []string{
		`"version"`,
		`"git_commit"`,
		`"git_dirty"`,
		`"source_root"`,
		`"pid"`,
	}

	for _, f := range fields {
		if !strings.Contains(string(content), f) {
			t.Errorf("CONTRACT.md version contract missing field: %s", f)
		}
	}
}

// TestC_DEPLOY_036_DeployScript verifies deploy script.
func TestC_DEPLOY_036_DeployScript(t *testing.T) {
	// install.sh is the deploy script
	content, err := readFile("install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}

	if !strings.Contains(string(content), `#!/usr/bin/env bash`) {
		t.Error("install.sh missing shebang")
	}
}

// TestC_DEPLOY_043_InstallShSkipDepsFlag verifies --skip-deps flag.
func TestC_DEPLOY_043_InstallShSkipDepsFlag(t *testing.T) {
	content, err := readFile("install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}

	if !strings.Contains(string(content), `--skip-deps`) {
		t.Error("install.sh missing --skip-deps flag")
	}
}

// TestC_DEPLOY_044_RuntimeE2EGate verifies Gate 1 exists.
func TestC_DEPLOY_044_RuntimeE2EGate(t *testing.T) {
	content, err := readFile("tests/gates/gates_test.go")
	if err != nil {
		t.Fatalf("read gates_test.go: %v", err)
	}

	if !strings.Contains(string(content), "Gate 1") && !strings.Contains(string(content), "Runtime E2E") {
		t.Error("Gate 1 (Runtime E2E) not found in gates_test.go")
	}
}

// TestC_DEPLOY_045_SDKParseGate verifies Gate 2 exists.
func TestC_DEPLOY_045_SDKParseGate(t *testing.T) {
	content, err := readFile("tests/gates/gates_test.go")
	if err != nil {
		t.Fatalf("read gates_test.go: %v", err)
	}

	if !strings.Contains(string(content), "Gate 2") && !strings.Contains(string(content), "SDK Parse") {
		t.Error("Gate 2 (SDK Parse) not found in gates_test.go")
	}
}

// TestC_DEPLOY_046_CompatLayersGate verifies Gate 3/4 exists.
func TestC_DEPLOY_046_CompatLayersGate(t *testing.T) {
	content, err := readFile("tests/gates/gates_test.go")
	if err != nil {
		t.Fatalf("read gates_test.go: %v", err)
	}

	if !strings.Contains(string(content), "Gate 3") && !strings.Contains(string(content), "Compatibility Layer") {
		t.Error("Gate 3/4 (Compatibility Layers) not found in gates_test.go")
	}
}

// TestC_DEPLOY_047_FullMatrixGate verifies Gate 4/5 exists.
func TestC_DEPLOY_047_FullMatrixGate(t *testing.T) {
	content, err := readFile("tests/gates/gates_test.go")
	if err != nil {
		t.Fatalf("read gates_test.go: %v", err)
	}

	if !strings.Contains(string(content), "Gate 4") && !strings.Contains(string(content), "Full Matrix") {
		t.Error("Gate 4/5 (Full Matrix) not found in gates_test.go")
	}
}

// TestC_DEPLOY_048_HotSwapGate verifies Gate 5 exists.
func TestC_DEPLOY_048_HotSwapGate(t *testing.T) {
	content, err := readFile("tests/gates/gates_test.go")
	if err != nil {
		t.Fatalf("read gates_test.go: %v", err)
	}

	if !strings.Contains(string(content), "Gate 5") && !strings.Contains(string(content), "Hot-swap") {
		t.Error("Gate 5 (Hot-swap Acceptance) not found in gates_test.go")
	}
}

// TestC_DEPLOY_049_SoakGate verifies Gate 6 exists.
func TestC_DEPLOY_049_SoakGate(t *testing.T) {
	content, err := readFile("tests/gates/gates_test.go")
	if err != nil {
		t.Fatalf("read gates_test.go: %v", err)
	}

	if !strings.Contains(string(content), "Gate 6") && !strings.Contains(string(content), "Soak") {
		t.Error("Gate 6 (Soak/NFR) not found in gates_test.go")
	}
}

// TestC_DEPLOY_050_TransparencyGate verifies Gate 7 exists.
func TestC_DEPLOY_050_TransparencyGate(t *testing.T) {
	content, err := readFile("tests/gates/gates_test.go")
	if err != nil {
		t.Fatalf("read gates_test.go: %v", err)
	}

	if !strings.Contains(string(content), "Gate 7") && !strings.Contains(string(content), "Transparency") {
		t.Error("Gate 7 (Transparency) not found in gates_test.go")
	}
}

// TestC_DEPLOY_051_UnitSuiteGate verifies Gate 8 exists.
func TestC_DEPLOY_051_UnitSuiteGate(t *testing.T) {
	content, err := readFile("tests/gates/gates_test.go")
	if err != nil {
		t.Fatalf("read gates_test.go: %v", err)
	}

	if !strings.Contains(string(content), "Gate 8") && !strings.Contains(string(content), "Unit Suite") {
		t.Error("Gate 8 (Unit Suite) not found in gates_test.go")
	}
}

// TestC_DEPLOY_052_ProductionAuditGate verifies Gate 9 exists.
func TestC_DEPLOY_052_ProductionAuditGate(t *testing.T) {
	content, err := readFile("tests/gates/gates_test.go")
	if err != nil {
		t.Fatalf("read gates_test.go: %v", err)
	}

	if !strings.Contains(string(content), "Gate 9") && !strings.Contains(string(content), "Production Audit") {
		t.Error("Gate 9 (Production Audit) not found in gates_test.go")
	}
}

// TestC_DEPLOY_056_InstallShBuild verifies install.sh builds binaries.
func TestC_DEPLOY_056_InstallShBuild(t *testing.T) {
	content, err := readFile("install.sh")
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}

	if !strings.Contains(string(content), `make build`) {
		t.Error("install.sh missing make build")
	}
}

// TestC_DEPLOY_057_PortAllocation verifies port allocation in wrappers.json.
func TestC_DEPLOY_057_PortAllocation(t *testing.T) {
	content, err := readFile("wrappers.json")
	if err != nil {
		t.Fatalf("read wrappers.json: %v", err)
	}

	// Unified service on port 9900
	ports := map[string]int{
		"wrappers-go": 9900,
		"opencode":    9104,
		"blackbox":    9105,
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

	if !strings.Contains(string(content), "CORE_V2_DESIGN.md") {
		t.Error("CONTRACT.md should reference CORE_V2_DESIGN.md as authoritative")
	}
}

// TestC_CONTRACT_003_ProcessModel verifies single-process unified model.
func TestC_CONTRACT_003_ProcessModel(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	services := []string{
		"wrappers-go",
		"unified",
		"single process",
	}

	for _, svc := range services {
		if !strings.Contains(string(content), svc) {
			t.Errorf("CONTRACT.md missing unified service concept: %s", svc)
		}
	}
}

// TestC_CONTRACT_007_HealthReadyVersion verifies health/ready/version contract.
func TestC_CONTRACT_007_HealthReadyVersion(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	endpoints := []string{"/health", "/ready", "/version"}
	for _, ep := range endpoints {
		if !strings.Contains(string(content), ep) {
			t.Errorf("CONTRACT.md missing endpoint: %s", ep)
		}
	}
}

// TestC_CONTRACT_049_NineGates verifies nine verification gates.
func TestC_CONTRACT_049_NineGates(t *testing.T) {
	content, err := readFile("CONTRACT.md")
	if err != nil {
		t.Fatalf("read CONTRACT.md: %v", err)
	}

	gates := []string{
		"Runtime E2E",
		"SDK Parse",
		"Compatibility Layer",
		"Full Matrix",
		"Hot-swap",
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

// TestC_CONTRACT_052_SharedModules verifies shared module list.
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
		"model routing",
	}

	for _, m := range modules {
		if !strings.Contains(string(content), m) {
			t.Errorf("CONTRACT.md missing shared module: %s", m)
		}
	}
}