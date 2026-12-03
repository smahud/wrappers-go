# Parity: docs/architecture/CORE_V2_DESIGN.md section 6.1/6.6 (WP25) | DEPLOY-008..010, DEPLOY-014..020, DEPLOY-042..060
# Deploy targets for WP25: systemd unit lint, install.sh lint, check_service_ready build, wrappers.json validation.
#
#   make deploy-lint          lint all deploy artifacts (systemd-analyze, shellcheck, go vet)
#   make deploy-build         build all binaries + check_service_ready
#   make deploy-test          run deploy unit tests (unit-file assertions, install.sh dry-run)
#   make wrappers-json-validate  validate wrappers.json against schema

DEPLOY_UNITS := \
	deploy/systemd/wrapper-nvidia-python.service \
	deploy/systemd/wrapper-nous.service \
	deploy/systemd/wrapper-openrouter.service \
	deploy/systemd/wrapper-model-registry.service \
	deploy/systemd/wrapper-dashboard.service

.PHONY: deploy-lint deploy-build deploy-test wrappers-json-validate

deploy-lint: check-go
	@echo "=== Linting systemd units ==="
	@for unit in $(DEPLOY_UNITS); do \
		echo "  checking $$unit"; \
		systemd-analyze verify "$$unit" 2>&1 || exit 1; \
	done
	@echo "=== Linting install.sh ==="
	@command -v shellcheck >/dev/null 2>&1 && shellcheck install.sh || echo "shellcheck not installed, skipping"
	@echo "=== Linting Go deploy binaries ==="
	@$(GO) vet ./cmd/check-service-ready/...
	@echo "=== Validating wrappers.json ==="
	@$(GO) run ./cmd/wrapper-scope --repo-dir . --format json > /dev/null

deploy-build: build
	@echo "=== Building check-service-ready ==="
	@$(GO) build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/check-service-ready ./cmd/check-service-ready

deploy-test: deploy-build
	@echo "=== Running deploy unit tests ==="
	@$(GO) test -race -count=1 ./tests/deploy/...

wrappers-json-validate: check-go
	@echo "=== Validating wrappers.json structure ==="
	@$(GO) run ./cmd/wrapper-scope --repo-dir . --format json | jq . > /dev/null
