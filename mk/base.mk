# Parity: docs/architecture/CORE_V2_DESIGN.md section 6.1 (WP00) | enabling WP, owns no contract IDs
# Shared variables and helper targets for the wrappers-go core v2 build.
# Later work packages add their own mk/*.mk files (mk/test.mk by WP02, deploy files by WP25);
# the top-level Makefile includes every mk/*.mk through "-include mk/*.mk".

GO        ?= go
GOCACHE   ?= $(CURDIR)/.tmp/gocache
export GOCACHE
export CGO_ENABLED ?= 1

# Binaries (D1): five thin services and three operator tools. Only directories that
# already contain Go files are built, so the target stays valid while the scaffold fills up.
BIN_DIR   ?= $(CURDIR)/bin
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT    ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS   ?= -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildTime=$(BUILD_TIME)
CMDS      := wrappers-go nvidia-python nous openrouter dashboard model-registry wrapper-scope alert-history loki-push check-service-ready

# R1: the toolchain is go1.19.x only; refuse anything else early.
.PHONY: check-go
check-go:
	@v="$$($(GO) env GOVERSION)"; case "$$v" in go1.19.*) ;; *) echo "wrappers-go requires go1.19.x, found $$v" >&2; exit 1;; esac

# gofmt gate used by "make lint" (archlint R1-R12 is added by WP02 through mk/test.mk).
.PHONY: fmt-check
fmt-check:
	@out="$$(find . -name '*.go' -not -path './_legacy/*' -not -path './.*' -print0 | xargs -0 -r gofmt -l)"; \
	if [ -n "$$out" ]; then echo "gofmt needed:" >&2; echo "$$out" >&2; exit 1; fi

# go.mod freeze check: the module may require only fsnotify, go-sqlite3 and x/sys (D11).
.PHONY: mod-freeze
mod-freeze:
	@bad="$$(awk '/^require *\(/{blk=1; next} blk && /^\)/{blk=0; next} blk && NF{print $$1; next} /^require [^(]/{print $$2}' go.mod | grep -vE '^(github.com/fsnotify/fsnotify|github.com/mattn/go-sqlite3|golang.org/x/sys)$$' || true)"; \
	if [ -n "$$bad" ]; then echo "go.mod is frozen (stdlib + fsnotify + go-sqlite3); unexpected: $$bad" >&2; exit 1; fi; \
	if grep -q '^replace' go.mod; then echo "go.mod must not contain replace" >&2; exit 1; fi
