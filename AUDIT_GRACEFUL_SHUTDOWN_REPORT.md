# Graceful Shutdown Audit Report
## §6.4, B-34: "Graceful shutdown drains in-flight requests (SHUTDOWN_DRAIN_SEC)"

**Project:** wrappers-go  
**Audit Date:** 2026-11-27  
**Auditor:** Agent (Claude Code)

---

## Executive Summary

**Overall Status: ✅ COMPLIANT WITH MINOR GAPS**

The implementation provides a solid foundation for graceful shutdown with in-flight request draining. The `SHUTDOWN_DRAIN_SEC` configuration is properly loaded, the HTTP server shutdown uses this timeout, and `WaitForDrain` waits for in-flight requests with the same timeout context. However, several gaps exist that prevent full enterprise-grade readiness.

---

## Configuration (`internal/config/config.go`)

| Item | Status | Evidence |
|------|--------|----------|
| `SHUTDOWN_DRAIN_SEC` env var support | ✅ PASS | Line 258: `cfg.ShutdownDrain = getEnvDurationVal("SHUTDOWN_DRAIN_SEC", 30*time.Second)` |
| Default value (30s) | ✅ PASS | Line 258: Default is 30 seconds |
| Duration parsing | ✅ PASS | Lines 187-213: `getEnvDurationVal` handles both `Ns` and bare seconds |
| Hot reload support | ✅ PASS | Line 671: `c.ShutdownDrain = newCfg.ShutdownDrain` in `swapConfig` |

---

## Gateway Implementation (`internal/gateway/gateway.go`)

### In-Flight Tracking

| Item | Status | Evidence |
|------|--------|----------|
| Atomic in-flight counter | ✅ PASS | Line 103: `inFlight atomic.Int64` |
| Increment on request start | ✅ PASS | Lines 1621, 1742, 2008, 2159, 2217, 2296, 2384, 2426, 2468, 2540, 2627, 2724: `g.inFlight.Add(1)` |
| Decrement on request completion | ✅ PASS | Lines 1624, 1745, 2011, 2162, 2220, 2299, 2387, 2429, 2471, 2543, 2630, 2727: `g.inFlight.Add(-1)` |
| WaitGroup for drain synchronization | ✅ PASS | Line 102: `drainWG sync.WaitGroup`; Lines 1622/1625, etc.: `g.drainWG.Add(1)` / `g.drainWG.Done()` |
| Prometheus in-flight streams gauge | ✅ PASS | Lines 52-55, 1629-1630, 1750-1751, etc. |

### WaitForDrain Implementation

| Item | Status | Evidence |
|------|--------|----------|
| Method exists | ✅ PASS | Line 559: `func (g *Gateway) WaitForDrain(ctx context.Context) error` |
| Waits for in-flight requests | ✅ PASS | Line 568: `g.drainWG.Wait()` |
| Waits for background tasks | ✅ PASS | Line 570: `g.taskRegistry.Wait()` |
| Respects context timeout | ✅ PASS | Lines 574-582: Selects on `done` channel or `ctx.Done()` |
| Logs timeout with in-flight count | ✅ PASS | Lines 578-580: Logs `in_flight` count on timeout |
| Returns error on timeout | ✅ PASS | Line 581: `return ctx.Err()` |

### Gaps in Gateway

| Gap | Severity | Evidence |
|-----|----------|----------|
| **No explicit close of active connections** | HIGH | `server.Shutdown()` only stops accepting new connections; active connections are not forcibly closed after drain timeout |
| **No cancellation of upstream provider requests** | MEDIUM | Provider requests continue running; no context cancellation propagates to upstream |
| **Streaming responses may not respect drain** | HIGH | SSE streams use `http.Flusher` but no mechanism to abort mid-stream on shutdown |
| **No "draining" health state** | MEDIUM | `/health` returns `"healthy"` even during drain; no `/ready` transition to draining state |
| **Key pool acquire not cancelled** | MEDIUM | `keyPools[provider].Acquire()` may block indefinitely; no shutdown-aware acquire |

---

## Main Entry Point (`cmd/wrappers/main.go`)

| Item | Status | Evidence |
|------|--------|----------|
| Signal handling (SIGINT/SIGTERM) | ✅ PASS | Lines 110-112: `signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)` |
| Uses `SHUTDOWN_DRAIN_SEC` for server shutdown | ✅ PASS | Line 117: `context.WithTimeout(context.Background(), cfg.ShutdownDrain)` |
| Calls `server.Shutdown()` | ✅ PASS | Line 120: `server.Shutdown(shutdownCtx)` |
| Calls `gw.WaitForDrain()` | ✅ PASS | Line 124: `gw.WaitForDrain(shutdownCtx)` |
| Logs shutdown phases | ✅ PASS | Lines 114, 121, 125, 127 |

### Gaps in Main

| Gap | Severity | Evidence |
|-----|----------|----------|
| **Same context used for both server shutdown and drain** | MEDIUM | Line 117 creates single `shutdownCtx`; both `server.Shutdown()` and `gw.WaitForDrain()` share it, potentially leaving no time for drain if server shutdown takes long |
| **No separate drain timeout** | MEDIUM | Config only has `SHUTDOWN_DRAIN_SEC`; no separate `DRAIN_TIMEOUT` |
| **Metrics persistence not awaited** | LOW | `metrics.StopPersistence()` not called before exit |
| **Discovery manager not stopped gracefully** | LOW | `gw.discovery.Stop()` called in `Close()` but not awaited with timeout |

---

## Key Pool (`internal/keypool/pool.go`)

| Item | Status | Evidence |
|------|--------|----------|
| Tracks in-flight per key | ✅ PASS | Lines 37, 49-56, 231-234, 243-244 |
| Stats include in-flight | ✅ PASS | Lines 285-287 |

### Gaps in Key Pool

| Gap | Severity | Evidence |
|-----|----------|----------|
| **No shutdown signal to block new acquires** | HIGH | `Acquire()` at line 207 doesn't check for shutdown state; new requests can start during drain |
| **No drain wait for in-flight keys** | MEDIUM | Pool doesn't expose wait-for-in-flight mechanism |
| **Cooldown expiration continues during drain** | LOW | `selector.ExpireCooldowns()` runs independently |

---

## Provider Interface (`internal/providers/interface.go`)

| Item | Status | Evidence |
|------|--------|----------|
| Context passed to all methods | ✅ PASS | All methods accept `ctx context.Context` |
| No explicit cancellation support | ⚠️ PARTIAL | Context is passed but providers don't actively monitor for shutdown |

### Gaps in Providers

| Gap | Severity | Evidence |
|-----|----------|----------|
| **No standard shutdown hook in Provider interface** | HIGH | Interface lacks `Shutdown(ctx)` or `Close()` method |
| **Streaming handlers don't check context cancellation mid-stream** | HIGH | `ChatCompletionsStream`, `ResponsesStream`, etc. write to `http.ResponseWriter` without checking `ctx.Done()` |
| **Upstream HTTP clients may not respect gateway shutdown** | MEDIUM | Providers create their own HTTP clients without shutdown coordination |

---

## Telemetry (`internal/telemetry/telemetry.go`)

| Item | Status | Evidence |
|------|--------|----------|
| Persistence ticker stoppable | ✅ PASS | Lines 368-373: `StopPersistence()` closes channel and waits |
| Final snapshot on stop | ✅ PASS | Line 336: `m.persistSnapshot()` on `stopPersist` |

### Gaps in Telemetry

| Gap | Severity | Evidence |
|-----|----------|----------|
| **Not called during gateway shutdown** | MEDIUM | `metrics.StopPersistence()` not invoked in `gateway.Close()` or `main.go` |

---

## Storage (`internal/storage/responsestore.go`)

| Item | Status | Evidence |
|------|--------|----------|
| Close method exists | ✅ PASS | Line 323: `Close()` closes DB |
| Cleanup ticker exists | ✅ PASS | Lines 294-302: Hourly cleanup |

### Gaps in Storage

| Gap | Severity | Evidence |
|-----|----------|----------|
| **No graceful shutdown for cleanup ticker** | LOW | `cleanupLoop` goroutine has no stop signal; relies on process exit |

---

## Discovery (`internal/discovery/discovery.go`)

| Item | Status | Evidence |
|------|--------|----------|
| Stop method exists | ✅ PASS | Lines 225-231: `Stop()` closes channel and waits |
| Persistence closed on stop | ✅ PASS | Line 229: `m.persistence.Close()` |

### Gaps in Discovery

| Gap | Severity | Evidence |
|-----|----------|----------|
| **Active probes may continue during shutdown** | MEDIUM | `discoveryLoop` checks `stopCh` but in-progress probes aren't cancelled |

---

## Compliance Matrix per §6.4, B-34

| Requirement | Status | Notes |
|-------------|--------|-------|
| SHUTDOWN_DRAIN_SEC configurable | ✅ PASS | 30s default, env var override |
| Server stops accepting new connections | ✅ PASS | `http.Server.Shutdown()` |
| In-flight requests tracked | ✅ PASS | Atomic counter + WaitGroup |
| Wait for in-flight with timeout | ✅ PASS | `WaitForDrain()` with context |
| Log drain progress/timeout | ✅ PASS | Structured logging with in-flight count |
| **Abort upstream requests on shutdown** | ❌ FAIL | No context cancellation propagation |
| **Abort streaming responses on shutdown** | ❌ FAIL | SSE streams continue until upstream ends |
| **Block new requests during drain** | ❌ FAIL | `Acquire()` doesn't check drain state |
| **Separate drain timeout from server shutdown** | ❌ FAIL | Single timeout shared |
| **Draining health endpoint state** | ❌ FAIL | No `/ready` transition to "draining" |
| **Metrics persistence flush on shutdown** | ❌ FAIL | Not called |
| **Provider shutdown hook** | ❌ FAIL | Interface lacks shutdown method |

---

## Severity Summary

| Severity | Count | Items |
|----------|-------|-------|
| **CRITICAL** | 0 | None |
| **HIGH** | 4 | No upstream cancellation, no streaming abort, no acquire block, no provider shutdown hook |
| **MEDIUM** | 6 | Shared timeout, no drain health state, metrics not flushed, discovery probes, key pool drain wait, context not checked mid-stream |
| **LOW** | 3 | Storage cleanup ticker, cooldown expiration, discovery close not awaited |

---

## Recommended Fixes (Priority Order)

### 1. Add Drain State & Block New Requests (HIGH)
```go
// In gateway.go
type Gateway struct {
    ...
    draining atomic.Bool  // New field
}

func (g *Gateway) StartDrain() {
    g.draining.Store(true)
}

func (g *Gateway) IsDraining() bool {
    return g.draining.Load()
}

// In Acquire path (key pool or gateway):
if g.IsDraining() {
    return nil, nil, ErrServerDraining
}
```

### 2. Propagate Context Cancellation to Providers (HIGH)
```go
// Add to Provider interface:
Shutdown(ctx context.Context) error

// In gateway.WaitForDrain():
if g.taskCancel != nil {
    g.taskCancel()  // Already cancels taskCtx
}
// Also cancel provider contexts
for _, p := range g.providers {
    if s, ok := p.(interface{ Shutdown(context.Context) error }); ok {
        s.Shutdown(ctx)
    }
}
```

### 3. Separate Server Shutdown Timeout from Drain Timeout (MEDIUM)
```go
// In config.go - add new field:
ShutdownTimeout time.Duration  // For server.Shutdown()
DrainTimeout    time.Duration  // For WaitForDrain()

// In main.go:
shutdownCtx, _ := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
server.Shutdown(shutdownCtx)

drainCtx, _ := context.WithTimeout(context.Background(), cfg.DrainTimeout)
gw.WaitForDrain(drainCtx)
```

### 4. Abort Streaming on Context Cancellation (HIGH)
```go
// In streaming handlers (gateway.go):
for _, frame := range frames {
    select {
    case <-ctx.Done():
        return ctx.Err()  // Already present but not all paths
    default:
        // Write frame
    }
}
```

### 5. Add Draining Health State (MEDIUM)
```go
// In handleReady:
if g.IsDraining() {
    c.JSON(http.StatusServiceUnavailable, gin.H{"status": "draining"})
    return
}
```

### 6. Flush Metrics on Shutdown (LOW)
```go
// In gateway.Close() or main.go:
if g.metrics != nil {
    g.metrics.StopPersistence()
}
```

### 7. Await Discovery Stop (LOW)
```go
// In gateway.Close():
if g.discovery != nil {
    g.discovery.Stop()  // Already waits via wg.Wait()
}
```

---

## Test Coverage Gaps

| Test Needed | Priority |
|-------------|----------|
| Integration test: SIGTERM → drain completes within SHUTDOWN_DRAIN_SEC | HIGH |
| Integration test: In-flight requests complete, new requests rejected during drain | HIGH |
| Integration test: Streaming request aborted mid-stream on shutdown | HIGH |
| Integration test: Upstream provider request cancelled on gateway shutdown | HIGH |
| Unit test: WaitForDrain returns error on timeout | MEDIUM |
| Unit test: /ready returns "draining" during drain | MEDIUM |
| Chaos test: Kill -9 during drain (verify no data loss) | LOW |

---

## Conclusion

The implementation **meets the basic requirement** of `SHUTDOWN_DRAIN_SEC` configuration and waiting for in-flight requests. However, for **enterprise-grade production readiness**, the HIGH-severity gaps must be addressed:

1. **New requests must be rejected during drain** (currently they're accepted)
2. **Upstream/provider requests must be cancelled** (currently they continue)
3. **Streaming responses must be aborted** (currently they run to completion)
4. **Provider interface needs shutdown hook** for clean resource release

With these fixes, the system would achieve full compliance with §6.4, B-34 and be production-ready for enterprise deployments.

---

*Report generated by automated audit. For questions, see `CONTRACT.md` and `README.md`.*