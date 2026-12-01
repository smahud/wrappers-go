# Parity: docs/architecture/CORE_V2_DESIGN.md section 6.1/6.6 (WP02) | DEPLOY-007, CONTRACT-051
# Test harness targets: archlint (R1-R17) wired into "make lint", and the contract coverage report.
#
#   make lint                      gofmt + go.mod freeze (mk/base.mk) + archlint R1-R17
#   make archlint                  archlint only
#   make contract-report           go test -json over every package, then contractcov (exit 1 on FAIL/UNCOVERED, on a
#                                  package that did not build, and on a go test exit status nothing else explains)
#   make contract-report WP=WP02   restrict the report (and the gate) to one or more work packages (WP=WP02,WP04)
#   make contract-report SUMMARY=1 per-WP totals only
#   make contract-report CC_TESTS='./internal/keypool/...'   run only these packages' tests

CC_DIR   ?= $(CURDIR)/.tmp/contract
CC_TESTS ?= ./...
CC_JSON  := $(CC_DIR)/test.json
CC_RESULTS := $(wildcard report/evidence/diff/*/results.json)

.PHONY: archlint contract-report

lint:: archlint

archlint: check-go
	$(GO) run ./tools/archlint -root .

contract-report: check-go
	@mkdir -p $(CC_DIR)
	@echo "go test -json $(CC_TESTS) > $(CC_JSON)"
	@st=0; $(GO) test -json -count=1 $(CC_TESTS) > $(CC_JSON) 2> $(CC_DIR)/test.stderr || st=$$?; \
	if [ $$st -ne 0 ]; then echo "(go test exited $$st; failing tests, build errors and the exit status are reported below, stderr: $(CC_DIR)/test.stderr)"; fi; \
	$(GO) run ./tools/contractcov -root . -test-json $(CC_JSON) -go-exit $$st -go-stderr $(CC_DIR)/test.stderr \
	  $(foreach r,$(CC_RESULTS),-results $(r)) \
	  $(if $(WP),-wp $(WP)) $(if $(SUMMARY),-summary)
