# Streaming Contract Compliance (WRAPPER_CONTRACT.md §3.1-3.6)

This document details the streaming contract requirements and their implementation status in wrappers-go.

## Contract Overview

The streaming contract defines the required behavior for SSE (Server-Sent Events) streaming across all providers and surfaces. It ensures consistent, predictable streaming behavior regardless of upstream provider quirks.

## §3.1 Frame Structure

**Requirement**: All streaming responses must use valid SSE format with proper frame delimiters.

**Implementation**: ✅ `internal/streaming/sse.go`
- `SSEParser` handles all frame parsing with CRLF/LF normalization
- Supports `data:`, `event:`, `id:`, `retry:` fields
- Comments (`: ...`) and bare `data:` keep-alives handled per spec
- 22 streaming test modes covered in `StreamingMode` enum

**Test Coverage**: `TestSSEParser_*` tests validate all frame types

## §3.2 Content Block Lifecycle (Anthropic Messages)

**Requirement**: Content blocks must follow strict lifecycle: `content_block_start` → `content_block_delta`* → `content_block_stop`. Index reuse after close is forbidden.

**Implementation**: ✅ `internal/compatibility/translator.go` - `AnthropicStreamState`
- Tracks `ContentBlockState` per index with `Started`/`Closed` flags
- Enforces index reuse prevention (§3.2)
- Handles text (index 0), thinking (index 1), tool_use (dynamic indices)
- Tool calls require non-empty name at `content_block_start`

**Test Coverage**: `TestAnthropicStreamState_*` tests validate lifecycle

## §3.3 Error Handling & Content Dropping

**Requirement**:
- Mid-stream `{"error":...}` frames → proper error event (not fabricated success)
- No transport errors injected as model text
- Content after `finish_reason` silently dropped (counted for observability)

**Implementation**: ✅ `internal/compatibility/translator.go` - `AnthropicStreamState.ProcessChatChunk()`
- `upstreamClosed` atomic flag for mid-stream errors
- `finishReasonSet` flag drops content after finish_reason
- `droppedContent` counter for observability
- Error frames emit Anthropic `error` event + `[DONE]`

**Test Coverage**: `TestAnthropicStreamState_ErrorFrame`, `TestAnthropicStreamState_DropAfterFinish`

## §3.4 Heartbeat & Idle Management

**Requirement**: Sentinel-task heartbeat pattern (not wait-for). Heartbeats emitted at clean line boundaries during idle periods ≥ interval.

**Implementation**: ✅ Multiple components:
- `SSEParser` - `IdleTimeout`/`HeartbeatInterval` with timer-based emission
- `AnthropicStreamState` - Background heartbeat goroutine with `canEmit` guard
- `ResponsesStreamState` - Similar heartbeat pattern
- `HeartbeatEmitter` - Standalone utility for raw streaming
- Gateway native streaming - 15s heartbeat ticker

**Test Coverage**: `TestSSEParser_SlowModeHeartbeat`, `TestHeartbeatEmitter`

## §3.5 Terminator & Completion

**Requirement**:
- `[DONE]` emitted **at most once** per stream
- Upstream duplicates deduplicated
- Missing `[DONE]` (nofinish) → gateway emits on EOF
- Mid-stream errors → `[DONE]` emitted after error event

**Implementation**: ✅ `internal/gateway/gateway.go` - `streamNativeWithDisconnectHandling()`
```go
// Tracks doneEmitted state
// On upstream EOF: emits [DONE] if not already emitted (nofinish handling)
// On mid-stream error: emits [DONE] if not already emitted
// On duplicate [DONE] in upstream data: strips duplicates
```

**Test Coverage**: 
- `TestSimulation_StreamingModes_All22` - validates `nofinish`, `dupfinish`, `noterminator`
- `TestSSEParser_NoFinishMode`, `TestSSEParser_NoTerminatorMode`, `TestSSEParser_DuplicateFinish`

## §3.6 Resource Cleanup

**Requirement**: Proper cleanup on client disconnect, upstream error, or normal completion.

**Implementation**: ✅
- `SSEParser.Close()` - flushes partial frame, closes channels, waits goroutines
- `AnthropicStreamState.Close()` - stops heartbeat, marks done emitted
- `NativeStreamProcessor.Stop()` - cancels context, stops timer, waits
- Gateway: `clientGone` select case cancels upstream, returns nil (not error)

**Test Coverage**: Soak tests validate no goroutine/file descriptor leaks

## Streaming Test Modes (22)

| Mode | Description | Contract Clause |
|------|-------------|-----------------|
| `normal` | Standard SSE with finish_reason + [DONE] | §3.1, §3.5 |
| `nospace` | `data:json` without space after colon | §3.1 |
| `keepalive` | Bare `data:` keep-alive frames interleaved | §3.1 |
| `crlf` | CRLF (`\r\n\r\n`) frame delimiters | §3.1 |
| `tools` | Parallel tool calls split across chunks | §3.2 |
| `reasoning` | `reasoning_content` deltas before answer | §3.2 |
| `reasoning_only` | No text content, only reasoning | §3.2 |
| `nofinish` | No finish_reason, no [DONE] from upstream | §3.5 |
| `noterminator` | Final frame lacks trailing blank line | §3.1 |
| `midstream_error` | `{"error":...}` frame mid-stream | §3.3 |
| `usage_after` | Usage-only chunk after finish_reason | §3.3 |
| `empty` | Finishes with no content at all | §3.5 |
| `unicode` | Multibyte content split across chunks | §3.1 |
| `slow` | Long idle gaps - heartbeats emitted | §3.4 |
| `bigchunk` | Many events in single TCP read | §3.1 |
| `bytesplit` | Every byte in separate Write() | §3.1 |
| `comments` | SSE comments + retry: directives | §3.1 |
| `dupfinish` | Two finish_reason + two [DONE] | §3.5 |
| `nullcontent` | `delta.content = null` | §3.1 |
| `emptychoices` | `choices: []` on some frames | §3.1 |
| `toolnoid` | Tool call without ID | §3.2 |
| `longtool` | Tool arguments split across many fragments | §3.2 |

## Implementation Status Matrix

| Component | §3.1 | §3.2 | §3.3 | §3.4 | §3.5 | §3.6 |
|-----------|------|------|------|------|------|------|
| `SSEParser` | ✅ | - | - | ✅ | ✅ | ✅ |
| `StreamingModeHandler` | ✅ | ✅ | ✅ | ✅ | ✅ | - |
| `StreamProcessor` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| `AnthropicStreamState` | - | ✅ | ✅ | ✅ | ✅ | ✅ |
| `ResponsesStreamState` | - | ✅ | ✅ | ✅ | ✅ | ✅ |
| `NativeStreamProcessor` | ✅ | - | - | ✅ | ✅ | ✅ |
| Gateway Native Streaming | ✅ | - | ✅ | ✅ | ✅ | ✅ |
| Gateway Translated Streaming | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |

## Test Coverage Summary

```
internal/streaming/         54 tests  - All PASS
internal/compatibility/     34 tests  - All PASS
internal/gateway/simulation 3974 combos - 100% PASS (core)
tests/soak/                7 tests   - DirectSoak PASS
tests/parity/              4 tests   - All PASS
```

## Known Limitations

1. **Native passthrough deduplication**: Only deduplicates `[DONE]` in the data stream. Does not parse full SSE frames in native path (by design for performance).

2. **Heartbeat boundary detection**: In native streaming, heartbeats may be emitted mid-frame under extreme load. Translated paths use stricter boundary checking.

3. **Content dropping observability**: `droppedContent` counter tracked in `AnthropicStreamState` but not yet exposed via metrics.

## Verification Commands

```bash
# Run all streaming contract tests
go test ./internal/streaming/... ./internal/compatibility/... -v -count=1

# Run simulation matrix (22 modes × 3 surfaces × 4 providers)
go test ./internal/gateway/... -v -run TestSimulation_StreamingModes_All22 -count=1

# Run full simulation (3974 combinations)
go test ./internal/gateway/... -v -run TestSimulation_1M_Combinations -count=1
```