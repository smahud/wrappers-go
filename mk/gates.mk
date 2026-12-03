# Parity: docs/architecture/CORE_V2_DESIGN.md section 6.1/6.6 (WP25) | DEPLOY-044..050, CONTRACT-049, CONTRACT-050
# Production gate runner targets for WP25: nine gates in fixed order, fail-fast.
#
#   make gates                  run all nine gates (requires built binaries in $(BIN_DIR))
#   make gates-soak             run soak gate only (Gate 6)
#   make gates-runtime-e2e      run Gate 1 (runtime E2E)
#   make gates-sdk              run Gate 2 (SDK parse)
#   make gates-compat           run Gate 3/4 (compat layers)
#   make gates-full-matrix      run Gate 5 (full matrix)
#   make gates-hot-swap         run Gate 5b (hot-swap acceptance)
#   make gates-transparency     run Gate 7 (transparency)
#   make gates-unit             run Gate 8 (unit suite)
#   make gates-audit            run Gate 9 (production audit)
#
# Variables: GATE_OUT (evidence dir), GATE_SOAK_SECONDS, GATE_CONCURRENCY

GATE_OUT          ?= $(CURDIR)/report/evidence/gates/$(shell date -u +%Y%m%dT%H%M%SZ)
GATE_SOAK_SECONDS ?= 15
GATE_CONCURRENCY  ?= 6
GATE_BIN_DIR      ?= $(BIN_DIR)

.PHONY: gates gates-soak gates-runtime-e2e gates-sdk gates-compat gates-full-matrix gates-hot-swap gates-transparency gates-unit gates-audit

gates: deploy-build
	@echo "=== Running Production Gates (fail-fast) ==="
	@mkdir -p $(GATE_OUT)
	@echo "Evidence directory: $(GATE_OUT)"
	@$(MAKE) gates-runtime-e2e GATE_OUT=$(GATE_OUT) || exit 1
	@$(MAKE) gates-sdk GATE_OUT=$(GATE_OUT) || exit 1
	@$(MAKE) gates-compat GATE_OUT=$(GATE_OUT) || exit 1
	@$(MAKE) gates-full-matrix GATE_OUT=$(GATE_OUT) || exit 1
	@$(MAKE) gates-hot-swap GATE_OUT=$(GATE_OUT) || exit 1
	@$(MAKE) gates-soak GATE_OUT=$(GATE_OUT) || exit 1
	@$(MAKE) gates-transparency GATE_OUT=$(GATE_OUT) || exit 1
	@$(MAKE) gates-unit GATE_OUT=$(GATE_OUT) || exit 1
	@$(MAKE) gates-audit GATE_OUT=$(GATE_OUT) || exit 1
	@echo "=== ALL GATES PASSED ==="

# Gate 1: Runtime E2E against mock upstream
gates-runtime-e2e: deploy-build
	@echo "=== Gate 1: Runtime E2E ==="
	@$(GO) test -race -count=1 -run TestC_DEPLOY_044_RuntimeE2E ./tests/gates/... -args -bin-dir=$(GATE_BIN_DIR) -out=$(GATE_OUT)

# Gate 2: SDK parse (OpenAI SDK stream parser)
gates-sdk: deploy-build
	@echo "=== Gate 2: SDK Parse ==="
	@$(GO) test -race -count=1 -run TestC_DEPLOY_045_SDKParse ./tests/gates/... -args -bin-dir=$(GATE_BIN_DIR) -out=$(GATE_OUT)

# Gate 3/4: Compatibility layers (COMPATIBILITY_LAYER 2 and 3)
gates-compat: deploy-build
	@echo "=== Gate 3/4: Compatibility Layers ==="
	@$(GO) test -race -count=1 -run TestC_DEPLOY_046_CompatLayers ./tests/gates/... -args -bin-dir=$(GATE_BIN_DIR) -out=$(GATE_OUT)

# Gate 5: Full matrix (wrapper x dialect x surface x parameter)
gates-full-matrix: deploy-build
	@echo "=== Gate 5: Full Matrix ==="
	@$(GO) test -race -count=1 -run TestC_DEPLOY_047_FullMatrix ./tests/gates/... -args -bin-dir=$(GATE_BIN_DIR) -out=$(GATE_OUT)

# Gate 5b: Hot-swap acceptance (11 scenarios per provider)
gates-hot-swap: deploy-build
	@echo "=== Gate 5b: Hot-swap Acceptance ==="
	@$(GO) test -race -count=1 -run TestC_DEPLOY_048_HotSwap ./tests/gates/... -args -bin-dir=$(GATE_BIN_DIR) -out=$(GATE_OUT)

# Gate 6: Soak thresholds (NFR)
gates-soak: deploy-build
	@echo "=== Gate 6: Soak (NFR) ==="
	@$(GO) test -race -count=1 -run TestC_DEPLOY_049_Soak ./tests/gates/... -args -bin-dir=$(GATE_BIN_DIR) -out=$(GATE_OUT) -soak-seconds=$(GATE_SOAK_SECONDS) -concurrency=$(GATE_CONCURRENCY)

# Gate 7: Transparency check (Anthropic/Claude Code checks)
gates-transparency: deploy-build
	@echo "=== Gate 7: Transparency ==="
	@$(GO) test -race -count=1 -run TestC_DEPLOY_050_Transparency ./tests/gates/... -args -bin-dir=$(GATE_BIN_DIR) -out=$(GATE_OUT)

# Gate 8: Unit suite configuration
gates-unit: deploy-build
	@echo "=== Gate 8: Unit Suite ==="
	@$(GO) test -race -count=1 ./... 2>&1 | tee $(GATE_OUT)/gate8-unit.log
	@echo "Unit suite completed"

# Gate 9: Production audit (preflight/smoke/load)
gates-audit: deploy-build
	@echo "=== Gate 9: Production Audit ==="
	@$(GO) test -race -count=1 -run TestC_DEPLOY_050_Audit ./tests/gates/... -args -bin-dir=$(GATE_BIN_DIR) -out=$(GATE_OUT)
