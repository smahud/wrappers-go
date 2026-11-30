# ============================================================
# wrappers-go Makefile
# ============================================================

.PHONY: help build test lint fmt vet clean install docker-build docker-push release

# Variables
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS = -ldflags="-s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildTime=$(BUILD_TIME)"
BIN_DIR = ./bin
INSTALL_DIR = /opt/wrappers-go

# Default target
help:
	@echo "wrappers-go Makefile"
	@echo ""
	@echo "Available targets:"
	@echo "  build              - Build all binaries"
	@echo "  build-gateway      - Build main gateway binary"
	@echo "  build-dashboard    - Build dashboard binary"
	@echo "  build-model-registry - Build model registry binary"
	@echo "  test               - Run all tests"
	@echo "  test-unit          - Run unit tests only"
	@echo "  test-integration   - Run integration tests"
	@echo "  test-simulation    - Run simulation tests (1M+ combinations)"
	@echo "  test-soak          - Run soak tests"
	@echo "  lint               - Run linters (golangci-lint)"
	@echo "  fmt                - Format code"
	@echo "  vet                - Run go vet"
	@echo "  clean              - Clean build artifacts"
	@echo "  install            - Install to system (requires root)"
	@echo "  docker-build       - Build Docker image"
	@echo "  docker-push        - Push Docker image"
	@echo "  run                - Run gateway locally"
	@echo "  run-dashboard      - Run dashboard locally"
	@echo "  run-model-registry - Run model registry locally"
	@echo "  generate           - Generate code (mocks, etc.)"
	@echo "  deps               - Download dependencies"
	@echo "  verify             - Verify build (build + test + lint)"

# Build all binaries
build: build-gateway build-dashboard build-model-registry

build-gateway:
	@echo "Building gateway..."
	@mkdir -p $(BIN_DIR)
	go build $(LDFLAGS) -o $(BIN_DIR)/wrappers-go ./cmd/wrappers

build-dashboard:
	@echo "Building dashboard..."
	@mkdir -p $(BIN_DIR)
	go build $(LDFLAGS) -o $(BIN_DIR)/wrappers-dashboard ./cmd/dashboard

build-model-registry:
	@echo "Building model registry..."
	@mkdir -p $(BIN_DIR)
	go build $(LDFLAGS) -o $(BIN_DIR)/wrappers-model-registry ./cmd/model-registry

# Test targets
test: test-unit test-integration

test-unit:
	@echo "Running unit tests..."
	go test -timeout 90s -race -count=1 ./internal/...

test-integration:
	@echo "Running integration tests..."
	go test -timeout 120s -race -count=1 ./tests/...

test-simulation:
	@echo "Running simulation tests (1M+ combinations)..."
	go test -timeout 30m -race -count=1 ./internal/gateway/... -run TestSimulation

test-soak:
	@echo "Running soak tests..."
	go test -timeout 10m -race -count=1 ./tests/soak/...

# Linting and formatting
lint:
	@echo "Running linters..."
	@which golangci-lint > /dev/null || (echo "golangci-lint not installed, skipping" && exit 0)
	golangci-lint run --timeout=5m

fmt:
	@echo "Formatting code..."
	go fmt ./...
	goimports -w .

vet:
	@echo "Running go vet..."
	go vet ./...

# Clean
clean:
	@echo "Cleaning build artifacts..."
	rm -rf $(BIN_DIR)
	go clean -cache -testcache -modcache

# Install to system
install:
	@echo "Installing to system..."
	./install.sh

# Docker targets
DOCKER_IMAGE ?= wrappers-go
DOCKER_TAG ?= $(VERSION)
DOCKER_REGISTRY ?= ghcr.io/smahud

docker-build:
	@echo "Building Docker image..."
	docker build -t $(DOCKER_REGISTRY)/$(DOCKER_IMAGE):$(DOCKER_TAG) .
	docker tag $(DOCKER_REGISTRY)/$(DOCKER_IMAGE):$(DOCKER_TAG) $(DOCKER_REGISTRY)/$(DOCKER_IMAGE):latest

docker-push:
	@echo "Pushing Docker image..."
	docker push $(DOCKER_REGISTRY)/$(DOCKER_IMAGE):$(DOCKER_TAG)
	docker push $(DOCKER_REGISTRY)/$(DOCKER_IMAGE):latest

# Run locally
run: build-gateway
	@echo "Starting gateway..."
	$(BIN_DIR)/wrappers-go --config .env

run-dashboard: build-dashboard
	@echo "Starting dashboard..."
	$(BIN_DIR)/wrappers-dashboard --config .env

run-model-registry: build-model-registry
	@echo "Starting model registry..."
	$(BIN_DIR)/wrappers-model-registry --config .env

# Generate code
generate:
	@echo "Generating code..."
	go generate ./...

# Download dependencies
deps:
	@echo "Downloading dependencies..."
	go mod download
	go mod tidy

# Verify build
verify: build test lint vet
	@echo "Verification complete!"

# Development helpers
dev-setup:
	@echo "Setting up development environment..."
	go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest
	go install golang.org/x/tools/cmd/goimports@latest
	go install github.com/vektra/mockery/v2@latest

# Run all gates (simulating CI)
ci: deps fmt vet test-unit lint
	@echo "CI checks passed!"

# Quick checks
check: fmt vet test-unit

# Show version
version:
	@echo "Version: $(VERSION)"
	@echo "Commit: $(COMMIT)"
	@echo "Build Time: $(BUILD_TIME)"