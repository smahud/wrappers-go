# Implementation Plan: Make wrappers-go Production-Ready End-to-End

## Overview
This plan covers all gaps identified between the Python wrapper (`/root/wrapper`) and the Go wrapper (`/root/project/wrappers-go`) to achieve production-ready, enterprise-grade status.

## Phase 1: Core Missing Services

### 1.1 Coarena Provider
- [ ] Create `internal/providers/coarena/coarena.go`
- [ ] Add Coarena to config.go provider prefixes
- [ ] Implement all Provider interface methods (chat, responses, messages, embeddings)
- [ ] Capability discovery with free tier support (30 rpm / 2 concurrent per key)

### 1.2 Unified Dashboard Service (Port 9106)
- [ ] Create `cmd/dashboard/main.go` 
- [ ] Implement dashboard HTML with real-time metrics
- [ ] SSE streaming from gateway metrics
- [ ] Provider status, key pool, in-flight, latency views

### 1.3 Model Registry Service (Port 9200)
- [ ] Complete `cmd/model-registry/main.go`
- [ ] SQLite persistence for model registry
- [ ] Call plan management
- [ ] Catalog sync from providers
- [ ] Health/readiness endpoints

### 1.4 Frozen Providers (Mock Only)
- [ ] `internal/providers/blackbox/blackbox.go` - mock implementation
- [ ] `internal/providers/opencode/opencode.go` - mock implementation
- [ ] Ensure they return 501 for unsupported endpoints per contract

## Phase 2: Production Infrastructure

### 2.1 Install Script
- [ ] Create `install.sh` matching Python project structure
- [ ] System user creation
- [ ] Directory structure setup
- [ ] systemd service installation
- [ ] Log rotation setup

### 2.2 systemd Service Files
- [ ] `productions/systemd/wrappers.service` - main gateway (port 9900)
- [ ] `productions/systemd/dashboard.service` - dashboard (port 9106)
- [ ] `productions/systemd/model-registry.service` - model registry (port 9200)
- [ ] Environment file loading
- [ ] Restart policies, resource limits

### 2.3 Dockerfile
- [ ] Multi-stage build (builder + runtime)
- [ ] Non-root user
- [ ] Health checks
- [ ] Config via env file

### 2.4 Makefile
- [ ] build, test, lint, fmt targets
- [ ] docker build/push
- [ ] install/uninstall
- [ ] test gates

### 2.5 LICENSE File
- [ ] MIT or Apache-2.0 license

### 2.6 CI/CD Pipeline
- [ ] `.github/workflows/ci.yml` - unit tests, lint, build
- [ ] `.github/workflows/e2e.yml` - runtime tests (adapted from Python)
- [ ] `.github/workflows/release.yml` - docker publish

## Phase 3: Testing Infrastructure

### 3.1 Adapt Python E2E Tests to Go
- [ ] `tests/e2e_runtime/run_runtime_e2e.py` → Go integration test
- [ ] `tests/e2e_runtime/sdk_codex_compat.py` → Go SDK compatibility test
- [ ] `tests/e2e_runtime/compat_layer_e2e.py` → Go compatibility layer test
- [ ] `tests/e2e_runtime/full_matrix_audit.py` → Go full matrix test
- [ ] `tests/e2e_runtime/soak.py` → Go soak test with timeout fix
- [ ] `tests/e2e_runtime/active_production_acceptance.py` → Go acceptance test
- [ ] `tests/e2e_runtime/hot_swap_acceptance.py` → Go hot swap test

### 3.2 NFR Verification Tests
- [ ] NFR-01: p99 latency < 10ms automated test
- [ ] NFR-02: 1000 concurrent streams test
- [ ] NFR-05: GOMEMLIMIT enforcement test
- [ ] NFR-06: Circuit breaker test
- [ ] NFR-10: Streaming per-read timeout test

## Phase 4: Security Hardening

### 4.1 CORS Configuration
- [ ] Review and harden CORS defaults
- [ ] Configurable allowed origins

### 4.2 Security Scanning
- [ ] Add gosec to CI
- [ ] Add govulncheck to CI
- [ ] Dependency scanning

## Phase 5: Observability

### 5.1 Dashboard Implementation
- [ ] Real-time metrics dashboard
- [ ] Provider health views
- [ ] Key pool status
- [ ] Latency distributions

### 5.2 Loki/Grafana Integration
- [ ] Structured logging for Loki
- [ ] Grafana dashboard templates

## Phase 6: Configuration Parity

### 6.1 Port Allocation Documentation
- [ ] Document port mapping (Python → Go)
- [ ] Support per-wrapper ports if needed

### 6.2 Environment Variable Mapping
- [ ] Complete mapping table in docs
- [ ] Validate all Python env vars work in Go

## Phase 7: Circuit Breaker & NFR Compliance

### 7.1 Circuit Breaker Implementation
- [ ] Add circuit breaker per provider
- [ ] Configurable thresholds
- [ ] Integration with key pool

### 7.2 Memory Limits
- [ ] Add GOMEMLIMIT support in main.go
- [ ] Runtime memory monitoring

### 7.3 Streaming Timeout
- [ ] Implement per-read timeout (StreamSockReadTimeout)
- [ ] Remove total timeout for streaming

## Phase 8: Final Validation

### 8.1 All 7 Gates Pass
- [ ] Gate 1: Unit + parity + regression
- [ ] Gate 2: Live E2E
- [ ] Gate 3: SDK compatibility
- [ ] Gate 4: COMPATIBILITY_LAYER E2E
- [ ] Gate 5: Full matrix audit (240 checks)
- [ ] Gate 6: Soak test
- [ ] Gate 7: Production acceptance + hot swap

### 8.2 Simulation Test ≥98%
- [ ] Run simulation with adequate timeout
- [ ] Fix nofinish and dupfinish modes

### 8.3 End-to-End Verification
- [ ] Deploy via install.sh
- [ ] Test all 5 wrappers via single gateway
- [ ] Verify hot swap works
- [ ] Verify graceful shutdown
- [ ] Verify response store continuity