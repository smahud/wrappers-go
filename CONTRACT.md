# CONTRACT.md — Agent Patch/Fix/Upgrade Reference

> **Purpose:** Single source of truth for any agent performing patches, fixes, or upgrades.  
> **Authority:** This document governs all changes. Deviations require explicit justification.

---

## 1. Non-Negotiable Invariants

These invariants **must never be violated** by any change:

| # | Invariant | Location | Verification |
|---|-----------|----------|--------------|
| I-01 | `record()` and `increment_in_flight()` are separate calls | `keypool/pool.go:231,247` | Unit test `TestAcquire_ExactlyOnceAccounting` |
| I-02 | `isBlocked()` is side-effect-free (predicate only) | `keypool/pool.go:81-99` | No state mutation in function |
| I-03 | Exhaustion → 429, never 503 | `gateway/gateway.go:1615-1617` | `handleProviderError` preserves 429 |
| I-04 | Load shedding OFF by default | `config/config.go:271` | `LoadSheddingEnabled=false` default |
| I-04 | Single `http.Client` per provider | `providers/*/provider.go` | Verify in each provider |
| I-06 | Streaming: total timeout = none, sock_read timeout set | `config/config.go:257` | `StreamSockReadTimeout` |
| I-07 | Response store: bounded entries (200), bytes (32MB), TTL (1hr) | `storage/responsestore.go` | `maxEntries`, `maxBytes`, `ttl` |
| I-08 | Response store: tenant namespaced | `storage/responsestore.go:182` | `WHERE tenant = ?` |
| I-09 | Graceful shutdown drains in-flight | `gateway/gateway.go:559-583` | `WaitForDrain` + `drainWG` |
| I-10 | Background tasks in registry, awaited on shutdown | `gateway/gateway.go:585-592` | `taskRegistry` + `taskCancel` |
| I-11 | Response store async off hot path | `gateway/gateway.go:1798-1813` | Goroutine for `Store()` |
| I-12 | Unified SQLite store (no in-memory) | `storage/responsestore.go` | SQLite only |
| I-13 | `ON CONFLICT` updates `expires_at` | `storage/responsestore.go:149-152` | Upsert preserves TTL |
| I-14 | `previous_response_id` tenant lookup | `storage/responsestore.go:179` | `WHERE tenant = ? AND id = ?` |
| I-15 | Response store prunes on bounds | `storage/responsestore.go:133-141` | Pre-check before insert |

---

## 2. Streaming Contract (§3) — 22 Modes

All 22 modes **must pass** for each surface (chat, responses, messages):

| Mode | Description | Must Emit `[DONE]` | Must Handle |
|------|-------------|-------------------|-------------|
| normal | Standard streaming | ✅ | ✅ |
| nospace | `data:value` no space | ✅ | ✅ |
| keepalive | Bare `: \n\n` | ✅ | ✅ |
| crlf | `\r\n` line endings | ✅ | ✅ |
| tools | Tool call streaming | ✅ | ✅ |
| reasoning | Reasoning content | ✅ | ✅ |
| reasoning_only | Only reasoning blocks | ✅ | ✅ |
| nofinish | Missing `[DONE]` | ❌ | ✅ RECOVER |
| noterminator | Missing `\n\n` | ✅ | ✅ |
| midstream_error | Error mid-stream | ✅ | ✅ |
| usage_after | Usage after `[DONE]` | ✅ | ✅ |
| empty | Empty chunks | ✅ | ✅ |
| unicode | Unicode content | ✅ | ✅ |
| slow | Slow streaming | ✅ | ✅ |
| bigchunk | Large chunks | ✅ | ✅ |
| bytesplit | Split across writes | ✅ | ✅ |
| comments | `: comment` lines | ✅ | ✅ |
| dupfinish | Duplicate `[DONE]` | ✅ | ✅ DEDUP |
| nullcontent | `null` content | ✅ | ✅ |
| emptychoices | Empty choices array | ✅ | ✅ |
| toolnoid | Tool call no ID | ✅ | ✅ |
| longtool | Long tool arguments | ✅ | ✅ |

**Current Status:** 40/44 passing (90.91%) — **FAILS** on `nofinish` (2) and `dupfinish` (2)

---

## 3. Shared Module Usage (§7)

All providers **must** use these shared modules — no shadows:

| Module | Function | Used By |
|--------|----------|---------|
| `internal/common/cooldown.go` | `ShouldCooldownKey(err)` | All providers |
| `internal/common/auth.go` | `AuthConfig`, `ConstantTimeCompare` | Gateway |
| `internal/common/body_guard.go` | `BodyGuardMiddleware` | Gateway |
| `internal/common/retry.go` | `RetryPolicy`, `ExecuteWithRetry` | All providers |

**Verification:** `grep -r "ShouldCooldownKey" internal/providers/` — must only call shared helper

---

## 4. Hot Swap Protocol (§9)

### Reload Flow
```
1. fsnotify event (Write/Create/Remove/Rename)
   ↓ 2s debounce
2. Signal via reloadCh → service event loop
   ↓ ≤5s bound (measured)
3. Config.Load() → Validate() → onConfigReload()
   ↓
4. Preserve: cooldowns, RPM windows, in-flight keys
   ↓
5. Atomic swap: config.mu.Lock() → swapConfig()
```

### State Preservation Requirements
| State | Preserved? | Mechanism |
|-------|------------|-----------|
| Key cooldowns | ✅ | `Key.Status`, `Key.CooldownUntil` unchanged |
| RPM windows | ✅ | `Key.RPMWindow.requests` unchanged |
| In-flight keys | ✅ | `Key.InFlight` atomic, release completes naturally |
| Response store | ✅ | SQLite persists across reload |
| Discovery cache | ⚠️ | **BUG: Plan cache not regenerated after invalidation** |

---

## 5. Provider Implementation Checklist

When adding/modifying a provider, verify:

- [ ] Implements all `providers.Provider` interface methods
- [ ] Uses `keypool.Key` for credential management
- [ ] Calls `common.ShouldCooldownKey(err)` for cooldown decisions
- [ ] Uses `common.RetryPolicy` for all-key retry
- [ ] Handles streaming per §3 contract (22 modes)
- [ ] Supports `previous_response_id` via `ResponseStoreInterface`
- [ ] Returns SDK-shaped errors (OpenAI/Anthropic format)
- [ ] Registers in `gateway.initProviders()`
- [ ] Adds config prefix in `config.Load()`
- [ ] Documents in `docs/providers/{name}.md`

---

## 6. Error Handling Standards

### Provider Errors → Gateway Mapping

| Provider Error | Gateway Response |
|----------------|------------------|
| `401/403/429/5xx` retriable | Retry next key, cooldown current |
| `model_capacity*` | **No cooldown**, retry next key |
| `400/404/422` non-retriable | Return to client immediately |
| Stream mid-error | Emit error event, then `[DONE]` |

### Response Formats

**OpenAI (default):**
```json
{"error": {"type": "error_type", "message": "details"}}
```

**Anthropic (Messages surface):**
```json
{"type": "error", "error": {"type": "api_error", "message": "details"}}
```

---

## 7. Testing Gates (§11)

| Gate | Description | Command | Required |
|------|-------------|---------|----------|
| 1 | Unit + Parity + Regression | `go test ./internal/...` | ✅ All pass |
| 2 | Live Agent-Traffic E2E (528 combos) | `tests/e2e/` | ❌ Not automated |
| 3 | SDK Compatibility | `tests/parity/` | ✅ |
| 4 | COMPATIBILITY_LAYER E2E | `tests/e2e/gates_test.go` | ⚠️ Partial |
| 5 | Full Matrix Audit (240 checks) | `tests/full_matrix_audit_test.go` | ❌ 90.91% |
| 6 | Soak Load Test | `tests/soak/run_soak.go` | ⚠️ Manual |
| 7 | Active Production Acceptance | `tests/active_production_acceptance_test.go` | ⚠️ Manual |

**Release Requirement:** Gates 1, 3, 5 **must pass** (Gate 5 ≥ 98%)

---

## 8. Patch Procedure

### For Bug Fixes
```bash
# 1. Create minimal reproduction test
go test -mod=mod ./internal/<pkg> -run Test<Name> -v

# 2. Apply fix in relevant file
#    - keypool/pool.go for pool logic
#    - gateway/gateway.go for HTTP handlers
#    - providers/<name>/ for provider logic

# 3. Verify fix + no regressions
go test -mod=mod ./internal/... -count=1

# 4. Run simulation gate
go test -mod=mod ./internal/gateway -run TestSimulation_StreamingModes_All22

# 5. Update AUDIT_REPORT.md if gaps closed
```

### For New Features
```bash
# 1. Add contract checks to tests/full_matrix_audit_test.go
# 2. Implement behind feature flag (config)
# 3. Add provider support (all or documented subset)
# 4. Update README.md, docs/providers/
# 5. Run all gates
```

### For Upgrades (Go version, deps)
```bash
# 1. Update go.mod
go get -u ./...

# 2. Full test suite
go test -mod=mod ./... -count=1

# 3. Check for breaking changes in:
#    - gin-gonic/gin
#    - prometheus/client_golang
#    - uber-go/zap
#    - mattn/go-sqlite3 (CGO)
```

---

## 9. File Ownership Map

| File | Owner | Change Risk |
|------|-------|-------------|
| `keypool/pool.go` | Core | **HIGH** — In-flight accounting |
| `keypool/pool_test.go` | Core | HIGH — Contract verification |
| `gateway/gateway.go` | Core | HIGH — Request routing, translation |
| `internal/discovery/discovery.go` | Core | HIGH — Plan cache, invalidation |
| `internal/config/config.go` | Config | MEDIUM — Hot reload logic |
| `internal/common/cooldown.go` | Shared | **CRITICAL** — All providers depend |
| `internal/common/retry.go` | Shared | **CRITICAL** — Retry policy |
| `providers/*/provider.go` | Provider | MEDIUM — Per-provider logic |
| `storage/responsestore.go` | Storage | MEDIUM — SQLite operations |
| `streaming/*.go` | Streaming | **CRITICAL** — Contract compliance |

---

## 10. Emergency Rollback

If production deployment fails:

```bash
# 1. Revert config
cp .env.last_known_good .env

# 2. Restart service (triggers reload)
systemctl restart wrappers-go

# 3. Verify health
curl -f http://localhost:9900/ready

# 4. If binary issue, rollback binary
cp wrappers-go.last_known_good wrappers-go
systemctl restart wrappers-go
```

**Last Known Good** is automatically tracked in `config.Config.lastKnownGood`.

---

## 11. Known Issues (Do Not Fix Without Discussion)

| Issue | Location | Workaround |
|-------|----------|------------|
| nofinish streams missing `[DONE]` | `streaming/`, translation handlers | Client timeout handling |
| dupfinish duplicate `[DONE]` | `streaming/sse.go` parser | Dedupe in client |
| Plan cache not regenerated after invalidation | `discovery/discovery.go:800-820` | Manual refresh via `/admin/discovery/refresh` |
| Coarena provider missing | `config/config.go`, `gateway/gateway.go` | Disable `COARENA_ENABLED` |

---

## 12. Contact / Escalation

- **Architecture decisions:** Refer to `WRAPPER_CONTRACT.md` (source of truth)
- **Security issues:** Private disclosure only
- **Performance regression:** Compare `AUDIT_REPORT.md` baselines

---

*This contract is binding. Any agent modifying this codebase must read and acknowledge this document before making changes.*
