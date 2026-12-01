# Parity: docs/architecture/CORE_V2_DESIGN.md section 6.1/6.6 (WP00) | enabling WP, owns no contract IDs
# wrappers-go core v2 Makefile (minimal scaffold). Targets that later work packages extend use
# double-colon rules so mk/*.mk files can add recipes without editing this file.
# Deploy/install/docker targets are re-created by WP25.

.DEFAULT_GOAL := help

.PHONY: help build vet test race lint clean

help:
	@echo "wrappers-go core v2"
	@echo "  build  - go build ./... and the binaries of every cmd/* directory that has Go files"
	@echo "  vet    - go vet ./..."
	@echo "  test   - go test -count=1 ./..."
	@echo "  race   - go test -race -count=1 ./..."
	@echo "  lint   - gofmt check and go.mod freeze check (archlint R1-R12 is added by mk/test.mk)"
	@echo "  clean  - remove bin/"

build:: check-go
	$(GO) build ./...
	@mkdir -p $(BIN_DIR)
	@for c in $(CMDS); do \
	  if ls cmd/$$c/*.go >/dev/null 2>&1; then \
	    echo "building $$c"; $(GO) build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$$c ./cmd/$$c || exit 1; \
	  fi; \
	done

# go1.19 "go vet/test ./..." exit 1 ("no packages to ...") while the scaffold has no Go packages yet,
# so the three targets below run only when "go list ./..." finds packages.
define run_if_pkgs
@pk="$$($(GO) list ./... 2>/dev/null)"; \
if [ -z "$$pk" ]; then echo "$(1): no packages yet"; else echo "$(2)"; $(2) || exit 1; fi
endef

vet:: check-go
	$(call run_if_pkgs,go vet,$(GO) vet ./...)

test:: check-go
	$(call run_if_pkgs,go test,$(GO) test -count=1 ./...)

race:: check-go
	$(call run_if_pkgs,go test -race,$(GO) test -race -count=1 ./...)

lint:: check-go fmt-check mod-freeze

clean:
	rm -rf $(BIN_DIR)

-include mk/*.mk
