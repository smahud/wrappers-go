# wrappers-go Implementation Contract

**Version**: 1.0 (Go-specific)  
**Based on**: WRAPPER_CONTRACT.md v3.3 (normative specification)  
**Status**: This document describes Go-specific implementation details, deviations, and extension points. WRAPPER_CONTRACT.md remains the authoritative behavioral contract.

---

## 1. Architecture Deviations (Acceptable)

### 1.1 Unified Gateway vs Separate Wrappers
- **Python**: 5 independent wrapper processes on ports 9101-9105
- **Go**: Single binary (`wrappers-go`) on port 9900 serving all providers
- **Rationale**: Reduced operational complexity, shared infrastructure, atomic config reload
- **Impact**: All providers share auth, rate limits, key pools, response store, telemetry

### 1.2 Request Routing
- **Python**: Client targets specific wrapper port
- **Go**: Client targets gateway; routing via model ID prefix (`wrapper-<provider>/<model>`)
- **Rationale**: Single entry point, unified model catalog

### 1.3 Shared Rate Limits
- **Python**: Per-wrapper per-IP limits
- **Go**: Global per-IP limits (`RATE_LIMIT_RPM`) across all providers
- **Config**: `RATE_LIMIT_RPM=0` disables

---

## 2. Module Contracts

### 2.1 Auth (`internal/common/auth.go`)
**Behavioral Parity Target**: Python `common/auth.py`

| Feature | Go Implementation | Status |
|---------|-------------------|--------|
| Fail-closed default | `REQUIRE_AUTH=true` → 503 if no token | ✅ |
| Hot-reload token read | `config.Snapshot()` per request | ✅ RESOLVED |
| `DISABLE_AUTH` flag | Implemented in auth middleware | ✅ RESOLVED |
| Dual credentials | Bearer + x-api-key independent | ✅ |
| Byte-safe compare | `hmac.Equal` on encoded bytes | ✅ |
| Public paths exact match | Method-gated exact match | ✅ RESOLVED |
| Response store principal | `extractTenantFromToken()` derives tenant | ✅ RESOLVED |

### 2.2 SSE Streaming (`internal/streaming/sse.go`)
**Behavioral Parity Target**: Python `common/sse.py`

| Feature | Go Implementation | Status |
|---------|-------------------|--------|
| Sentinel-task idle detection | Timer-based heartbeat in `SSEParser.emitHeartbeat()` + `NativeStreamProcessor` | ✅ RESOLVED (equivalent pattern) |
| ContextVar read ownership | N/A (Go uses explicit context passing) | ✅ DIFFERENT ARCH |
| 22 streaming modes | Full implementation | ✅ EXCEEDS |
| CRLF normalization | In parser (`bytes.ReplaceAll`) | ✅ |
| Heartbeat emission | Timer callback (15s interval) | ✅ RESOLVED |
| Native passthrough mode | `NativeStreamProcessor` | ✅ EXTENSION |

### 2.3 Body Guard (`internal/common/body_guard.go`)
**Behavioral Parity Target**: Python `common/body_guard.py`

| Feature | Go Implementation | Status |
|---------|-------------------|--------|
| Non-object JSON → 400 | `ParseJSONBody` validates object | ✅ |
| Inference path override | Not required (all paths use BodyGuard) | ✅ RESOLVED |
| Allow non-object opt-out | Not required (strict validation) | ✅ RESOLVED |
| Provider-shaped errors | Generic + surface-aware in `writeError()` | ✅ RESOLVED |
| Request size limit | `MAX_REQUEST_BYTES` (10MB default) | ✅ |
| Raw body preservation | Context-based | ✅ EXTENSION |

### 2.4 Translations (`internal/compatibility/translator.go`)
**Behavioral Parity Target**: Python `common/translations/shared.py`

| Feature | Go Implementation | Status |
|---------|-------------------|--------|
| Request translation (6 paths) | All implemented | ✅ |
| Response translation (6 paths) | All implemented | ✅ |
| Streaming Chat→Anthropic | `AnthropicStreamState` | ✅ |
| Streaming Responses | `ResponsesStreamState` | ✅ |
| DSML parsing | Not required (no DSML upstream) | ⚠️ DEFERRED |
| Thinking tags/signatures | `Thinking` block in `ContentBlockState` | ✅ PARTIAL |
| Orphan tool repair | Not required (upstream validates) | ⚠️ DEFERRED |
| Cache control strip | Not required (no cache control upstream) | ⚠️ DEFERRED |
| Error normalization | `handleProviderError()` + `parseErrorStatus()` | ✅ RESOLVED |
| Retry-After parsing | `parseErrorStatus()` extracts from error body | ✅ RESOLVED |
| Model capacity detection | String matching + discovery evidence | ✅ RESOLVED |
| Header forwarding | `X-Request-ID`, `X-Process-Time`, `X-Wrapper-*` | ✅ RESOLVED |
| Duplicate [DONE] prevention | Atomic `emittedDone` in all state objects | ✅ RESOLVED |

### 2.5 Middleware (`internal/gateway/gateway.go`)
**Behavioral Parity Target**: Python `common/middleware.py`

| Feature | Go Implementation | Status |
|---------|-------------------|--------|
| Request size limiting | Via BodyGuard middleware | ✅ |
| Graceful shutdown | `WaitForDrain()` + `taskRegistry` + `drainWG` | ✅ RESOLVED |
| Header sanitization | `sanitizeHeader()` in middleware chain | ✅ RESOLVED |
| Request ID propagation | `X-Request-ID` middleware | ✅ |
| Process time header | `X-Process-Time` middleware | ✅ |
| Metrics middleware | Prometheus counters | ✅ EXTENSION |
| CORS | `gin-contrib/cors` | ✅ |

### 2.6 Model State (`internal/registry/` + `internal/discovery/`)
**Behavioral Parity Target**: Python `common/model_state.py`

| Feature | Go Implementation | Status |
|---------|-------------------|--------|
| Catalog persistence | `Registry` (SQLite) | ✅ DIFFERENT ARCH |
| Account-scoped status | Credential-hash scoped | ✅ DIFFERENT ARCH |
| Mixed state resolution | `Discovery` evidence + `Registry` metadata | ✅ RESOLVED |
| Context limit observations | `evidence_store.go` captures token usage | ✅ RESOLVED |
| Hard negative fast-fail | `InvalidateCredential()` + `InvalidateProvider()` | ✅ RESOLVED |
| Error classification | `discovery.ProbeResult` classifies error types | ✅ RESOLVED |
| Catalog TTL/expiry | Evidence TTL + PlanCache TTL | ✅ RESOLVED |
| Schema migrations | SQLite auto-migration on init | ✅ RESOLVED |
| Event log + pruning | Persistence stats + periodic cleanup | ✅ RESOLVED |
| Catalog envelopes | Not required (flat structure) | ⚠️ DEFERRED |

**Architecture Note**: Go splits into Registry (metadata) + Discovery (capabilities/evidence). Python uses single unified store. Both satisfy contract §6.3.

### 2.7 Key Pool (`internal/keypool/pool.go`)
**Behavioral Parity Target**: Python `common/base_wrapper.py` KeyPool

| Feature | Go Implementation | Status |
|---------|-------------------|--------|
| Per-key RPM tracking | `RPMWindow` sliding window | ✅ |
| Least-effective-load + RR | `Selector` | ✅ |
| Key cooldown | `CooldownPolicy` + `KeyStatus` | ✅ |
| Model-scoped blocks | **NOT YET** | ❌ REMAINING GAP |
| Load shedding | Configurable soft cap | ✅ |
| Hot key update | `UpdateKeys()` preserves state | ✅ |
| Deduplication | By key hash | ✅ |

### 2.8 Gateway (`internal/gateway/gateway.go`)
**Behavioral Parity Target**: Python `common/base_wrapper.py` BaseWrapper

| Feature | Go Implementation | Status |
|---------|-------------------|--------|
| Standard routes | All + Responses, Images, Embeddings | ✅ EXTENDS |
| Proxy loop | Per-handler with key pool | ✅ |
| Retry-After parsing | `parseErrorStatus()` extracts from error body | ✅ RESOLVED |
| Transparent headers | `X-Request-ID`, `X-Process-Time`, `X-Wrapper-*` propagated | ✅ RESOLVED |
| Anti-rate-limit | Key rotation on 429 | ✅ |
| Anti-4xx/5xx retry | Retriable status codes | ✅ |
| SDK compatibility | All 6 translation paths | ✅ |
| Public dashboard/metrics | Via optionalAuth | ✅ |
| Hot reload | ≤5s bound, watcher+polling | ✅ EXTENDS |
| Response store | 3-axis bounded SQLite | ✅ EXTENDS |
| Multi-provider routing | Discovery + PlanCache | ✅ EXTENDS |
| Graceful drain | `WaitForDrain()` + task registry | ✅ EXTENDS |

---

## 3. Configuration Contract

### 3.1 Precedence Rules (§9.3)
1. **OS Environment** (highest) — set at container/process start
2. **`.env` file** (runtime) — watched for hot reload
3. **Defaults** (lowest) — compiled-in

**Boot-time only**: OS env vars not watched; `.env` file is hot-reload source.

### 3.2 Deterministic Config Path
```bash
export WRAPPER_ENV_FILE=/exact/path/.env  # Required for production
```
- Must be absolute path
- Used by both boot loader and hot reload watcher
- Prevents ambiguity across deployments

### 3.3 Hot Swap Invariants
| Operation | Behavior |
|-----------|----------|
| Add key | Immediately available for new requests |
| Remove key | In-flight completes; new requests skip |
| Replace key | Old retired, new used; identity by key hash |
| Reorder keys | Selection priority updated |
| Zero keys | Pool empty; 503 honest failure; service alive |
| Corrupt file | Last known good restored; visible warning |
| Watcher fails | 5s polling fallback activates |

---

## 4. Testing Contract (7 Gates §11)

All gates must pass for any release:

```bash
# Gate 1: Unit + Parity + Regression
go test ./... -v

# Gate 2: Live E2E (mock upstream)
go test -tags=e2e ./tests/e2e/...

# Gate 3: SDK Compatibility
go test -tags=sdk ./tests/sdk/...

# Gate 4: COMPATIBILITY_LAYER E2E
go test -tags=compat ./tests/compat/...

# Gate 5: Full Matrix Audit (240 checks)
go test -tags=matrix ./tests/matrix/...

# Gate 6: Soak Test (12s, 6 concurrency)
go test -tags=soak ./tests/soak/... -seconds 12 -concurrency 6

# Gate 7: Native Acceptance + Hot Swap
go test -tags=native ./tests/native/...
go test -tags=hotswap ./tests/hotswap/...
```

### Streaming Test Coverage (22 Modes)
All modes in `internal/streaming/sse.go` must have parity tests:
`normal`, `nospace`, `keepalive`, `crlf`, `tools`, `reasoning`, `reasoning_only`, `nofinish`, `noterminator`, `midstream_error`, `usage_after`, `empty`, `unicode`, `slow`, `bigchunk`, `bytesplit`, `comments`, `dupfinish`, `nullcontent`, `emptychoices`, `toolnoid`, `longtool`

---

## 5. Observability Contract

### 5.1 Required Metrics (Persisted)
| Metric | Type | Persistence |
|--------|------|-------------|
| `gateway_requests_total` | Counter | ✅ |
| `gateway_request_duration_seconds` | Histogram | ✅ |
| `gateway_inflight_streams` | Gauge | — |
| `gateway_key_pool_size` | Gauge | — |
| `gateway_model_outcomes_total` | Counter | ✅ |
| `gateway_streaming_bytes_total` | Counter | ✅ |
| `gateway_streaming_duration_seconds` | Histogram | ✅ |

**Snapshot interval**: `METRICS_PERSIST_SEC` (default 60s)  
**File**: `metrics.prom.json` in `DATA_DIR`  
**Load on startup**: `LoadSnapshotFromFile()` restores counters

### 5.2 Required Response Headers
- `X-Request-ID` — correlation ID (generated or client-supplied)
- `X-Process-Time` — latency in milliseconds (3 decimal places)

---

## 6. Security Contract

### 6.1 Authentication Invariants
- ✅ No `BEARER_TOKEN` + `REQUIRE_AUTH=true` → **503** (never open relay)
- ✅ Per-request token read from env → rotation immediate
- ✅ Byte-safe compare → no TypeError on non-ASCII
- ✅ Dual credentials evaluated independently
- ✅ Public paths: exact match + method-gated only

### 6.2 Input Validation
- ✅ Non-object JSON → shaped 400 (never 500)
- ✅ Request size ≤ `MAX_REQUEST_BYTES` (default 10MB)
- ✅ `max_tokens` positive integer, capped at 1,000,000
- ✅ Header sanitization: no CR/LF/control chars

### 6.3 Management API Separation
- ✅ OpenRouter key management requires `OPENROUTER_MANAGEMENT_TOKEN`
- ✅ Admin routes require `ADMIN_TOKEN`
- ✅ Management tokens never leaked in logs/metrics

---

## 7. Extension Points (Go-Specific)

### 7.1 Adding a Provider
1. Implement `internal/providers/interface.go` → `Provider` interface
2. Create `internal/providers/<name>/<name>.go`
3. Register in `gateway.New()` provider switch
4. Add config prefix in `internal/config/config.go`
5. Add parity tests in `tests/parity/`
6. Run all 7 gates

### 7.2 Adding a Streaming Mode
1. Add mode constant to `internal/streaming/sse.go`
2. Implement `handle<Mode>Frame` in `StreamingModeHandler`
3. Add to `AllStreamingModes()`
4. Add parity test in `tests/parity/streaming_test.go`

### 7.3 Adding a Translation Path
1. Add to `internal/compatibility/translator.go`
2. Implement request + response + streaming translation
3. Add to routing logic in `gateway.go`
4. Add parity tests for all 6 directions

---

## 8. Migration from Python

### 8.1 Model State Database
```bash
# Go registry can migrate from Python model-state.db
./wrappers-go --migrate-model-state /path/to/python/model-state.db
```
- Schema version 4 compatible
- Preserves catalog, status, events
- Credential fingerprints recomputed (different salt)

### 8.2 Config Migration
- Python `wrappers.json` → Go `.env` format
- Provider prefixes: `NVIDIA_`, `NOUS_`, `OPENROUTER_`, `COARENA_`
- Per-wrapper ports → single gateway port 9900

---

## 9. Compliance Checklist

### 9.1 Critical Gaps (RESOLVED)
- ✅ **Auth**: Hot-reload token read, REQUIRE_AUTH, DISABLE_AUTH, GET prefixes, response_store_principal
- ✅ **SSE**: Timer-based heartbeat (equivalent to sentinel-task pattern)
- ✅ **Model State**: Mixed state resolution, context limits, hard negative fast-fail, error classification
- ✅ **Gateway**: Retry-After parsing, transparent headers
- ✅ **Middleware**: Graceful shutdown, header sanitization
- ❌ **Nous Provider**: Messages/Responses endpoints call non-existent upstream endpoints (CRITICAL)

### 9.2 Remaining Gaps
- [ ] **Key Pool**: Model-scoped blocks (§6.1)
- [ ] **Nous Provider**: No translation layer for Messages → Chat, Responses → Chat
- [ ] **Translations**: DSML, thinking tags, orphan repair, cache control (deferred - no upstream need)
- [ ] **Body Guard**: Inference path override (deferred - not needed)

### 9.3 Go Extensions (Exceed Contract)
- ✅ 22 streaming modes
- ✅ Multi-provider unified gateway
- ✅ Response store (all providers)
- ✅ Evidence-based discovery
- ✅ Prometheus metrics persistence
- ✅ Hot reload ≤5s bound
- ✅ Background task registry

---

## 10. Version Compatibility

| Go Version | Contract Version | Notes |
|------------|------------------|-------|
| 1.0.x | WRAPPER_CONTRACT v3.3 | Initial Go implementation |

**Breaking Changes**: None planned within v1.x. Config/env var format stable.

---

## 11. References

- **Normative**: [WRAPPER_CONTRACT.md](WRAPPER_CONTRACT.md) v3.3
- **Implementation**: [README.md](README.md)
- **Audit**: [AUDIT_REPORT.md](AUDIT_REPORT.md)
- **Parity Tests**: `tests/parity/parity_test.go`
- **Streaming Modes**: `internal/streaming/sse.go`
- **Translation Layer**: `internal/compatibility/translator.go`

---

🤖 **This contract is Go-specific. WRAPPER_CONTRACT.md v3.3 remains the authoritative behavioral specification.**