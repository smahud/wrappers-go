# wrappers-go Technical Contract (Core V2)

**Version:** 2.0.0
**Last Updated:** 2026-12-05
**Status:** Final design for core rebuild approved by owner.

> This document is the authoritative technical reference for the wrappers-go Core V2 rebuild.
> It reflects the design in `docs/architecture/CORE_V2_DESIGN.md` and the contract coverage
> from `report/G1_ORIGINAL_CONTRACT_MATRIX.md` (698 contracts, 13 areas).

---

## ⚡ AGENT RULES — MANDATORY FOR ALL CHANGES

### Hard Constraints (CI-Enforced via archlint)

| Rule | Check | Violation = CI Failure |
|---|---|---|
| **R1** | No Go ≥1.20 APIs: `log/slog`, `maps`, `slices`, `errors.Join`, `context.WithoutCancel/AfterFunc/WithCancelCause`, `http.NewResponseController`, `strings.CutPrefix/CutSuffix`, `sync.OnceFunc/OnceValue`, builtin `min`/`max` | `tools/archlint` |
| **R2** | No struct tags, no `json.Unmarshal`/`Decoder.Decode` into non-`jsonedit` types in `translate/**`, `proxy`, `svc/**`, `pump`, `httpx` | `tools/archlint` |
| **R3** | `sync.RWMutex` forbidden everywhere | `tools/archlint` |
| **R4** | `WriteHeader` only in `httpx`, `pump`, `proxy/writeresult.go` | `tools/archlint` |
| **R5** | Literals `[DONE]`, `message_stop`, `response.completed`, `response.failed` only in `translate/msgstream`, `translate/responses`, `svc/nvidia/{messages,responses}`, `svc/nous`, `svc/openrouter` translator files, tests | `tools/archlint` |
| **R6** | `os.Getenv/LookupEnv/Setenv/Unsetenv/Environ` only in `envfile`, `app`, `cmd/*/main.go` | `tools/archlint` |
| **R7** | `chan` types only in `pump/reader.go`, `regclient`, `modelstore` writer, `app` supervisor, `catalog` single-flight, `testkit` | `tools/archlint` |
| **R8** | Every non-test `.go` under `internal/` starts with `// Parity: <py file>:<lines> \| <IDs>` (or `// Parity: n/a (<reason>)`) | `tools/archlint` |
| **R9** | A `*keypool.Lease` result may not be discarded (`_ =`, expression statement) | `tools/archlint` |
| **R10** | No import of `_legacy`, blackbox, opencode, coarena; `coarena` only in waivers/tests/design | `tools/archlint` |
| **R11** | Layering matrix §2.2; `svc/nvidia/*` subpackages don't import each other; services don't import each other | `tools/archlint` |
| **R12** | `keypool.Secret` → `string` only via `Reveal()` and only in `proxy` request building | `tools/archlint` |

### Design Invariants (Do Not Change)

| Invariant | Description | Design Ref |
|---|---|---|
| **Five thin binaries** | No combined gateway. Separate processes: nvidia-python (9101), nous (9102), openrouter (9103), dashboard (9106), model-registry (9200) | D1 |
| **One proxy core** | `internal/proxy` parameterized by per-provider `Policy` data (plain data + reviewed func fields). No provider interface hierarchy. | D2 |
| **Raw JSON bodies** | `jsonedit.Obj` — ordered members holding raw bytes. Unknown fields, nulls, big ints, key order survive byte-exact. | D3 |
| **SSE = push scanner** | `sse.Scanner.Feed([]byte) []Frame` has no goroutine, no channel. Native relay copies chunks, never parses. | D4 |
| **Exactly-once lease** | `keypool.Lease` only from `Pool.Acquire`; `Release` idempotent via `sync.Once`; `Scope.ReleaseAll()` backstop counts leaks. | D5 |
| **Single mutex** | One `sync.Mutex` per shared structure; read-mostly = copy-on-write behind `atomic.Pointer`. | D6 |
| **Immutable config** | `envfile.View` published by `atomic.Pointer`; process env never mutated after boot. | D7 |
| **Hot reload = fsnotify** | 250ms debounce on parent dir + polling fallback. Apply synchronous before generation publish. | D8 |
| **Status after outcome** | `proxy.Do` returns `*Result` (2xx, body open) or `*Reply` (fully formed error). `httpx.Writer.Committed()` tracks. | D9 |
| **Shutdown = app.Run** | Stop env watcher → `Shutdown(ctx)` bounded by `SHUTDOWN_DRAIN_SEC` → cancel base context → wait tracker → flush metrics/regclient/SQLite. | D10 |
| **Deps frozen** | stdlib + fsnotify v1.7.0 + go-sqlite3 v1.14.22. `go.mod` frozen after WP00. | D11 |
| **Three pool variants** | NVIDIA (pacing/FIFO/shed + `waitedMs`), OpenRouter (hard-RPM immediate exhaustion), Nous (OAuth-first + pool). Shared `errclass`. | D12 |
| **Model plane local-first** | Each wrapper resolves identity/call plans in-process; writes to central registry via bounded, circuit-broken `regclient`. | D13 |
| **Response store in-memory** | Process-global, 200 entries / 32 MiB / 3600s TTL, FIFO, deep copy. Key = `principal NUL id`. | D14 |
| **Dashboard = embedded** | Original `index.html` verbatim (minus Coarena), served from memory. `wrappers.json` sole scope source. | D15 |

### Quirks Register (Reproduce Exactly — Do Not "Fix")

| Behaviour | Contract IDs | Decision |
|---|---|---|
| NVIDIA cools only on 429; other failures rotate by exclusion | KEYPOOL-015..017, 052 | **keep** |
| NVIDIA exhaustion: 429 + `Retry-After: 30` literal (zero-key) | KEYPOOL-021 | **keep** |
| Nous/OpenRouter auth cooldowns differ; no pacing queue | KEYPOOL-035, 040, 052 | **keep** |
| `DISABLE_AUTH` parsing/evaluation differs per wrapper | AUTH-005, CONTRACT-032 | **keep** |
| Boot vs reload key scan differ (min length, digit-only suffix) | KEYPOOL-004, HOT-011 | **keep** |
| Nous `/v1/embeddings` = native passthrough, not 501 | NOUS-019, CONTRACT-005 | **follow code** |
| Three Responses SSE formats (NVIDIA data-only + `sequence_number`, Nous, OpenRouter) | TRANSLATIONS-052, STREAMING-029 | **keep** |
| OpenRouter heartbeat every idle tick; NVIDIA boundary-only | STREAMING-005..008 | **keep** |
| OpenRouter exhaustion coerces 5xx/timeouts to 429 + `KEY_EXHAUSTED_RETRY_AFTER` | KEYPOOL-038, OPENROUTER-017 | **keep** |
| Registry `GET /internal/status`: 422-before-401; auth before body parsing | MODEL-010 | **keep** |
| Synchronous apply + overlay env (stricter than Python fire-and-forget) | HOT-023, HOT-007 | **improve, unobservable** |
| Embedded dashboard HTML (not disk re-read) | DASHBOARD-005 | **improve (documented)** |
| Coarena removed; blackbox/opencode metadata only | DASHBOARD-036, CONTRACT-001 | **owner decision** |

**Full register**: `docs/contract/KEEP_VS_IMPROVE.md`

---

## ⚠️ OPERATIONAL RULE — WRAPPERS-GO IS THE SOLE AUTHORITY

### 🔴 **/root/wrapper IS DECOMMISSIONED — WRAPPERS-GO FULLY REPLACES IT**

| Rule | Requirement |
|------|-------------|
| **Only wrappers-go services run** | All 5 services (nvidia-python:9101, nous:9102, openrouter:9103, model-registry:9200, dashboard:9106) + 4 tools |
| **No Python services from `/root/wrapper`** | All `/root/wrapper` services (nvidia-python, nous, openrouter, model-registry, dashboard) MUST BE STOPPED |
| **No shared ports** | Ports 9101, 9102, 9103, 9106, 9200 belong EXCLUSIVELY to wrappers-go |
| **Config ONLY from `.env` files** | Each service reads its own `.env` (copied from `.env.example`). **NEVER read `/root/wrapper/*/.env`** |
| **No dependency on Python reference** | wrappers-go is independent. No runtime calls, no shared state, no credential sharing with `/root/wrapper` |
| **Systemd units are wrappers-go only** | `wrapper-nvidia-python.service`, `wrapper-nous.service`, `wrapper-openrouter.service`, `wrapper-model-registry.service`, `wrapper-dashboard.service` |

**Enforcement**: Any agent attempting to start, configure, or reference `/root/wrapper` services VIOLATES this contract.

---

## 1. Normative References

- **Design Spec**: `docs/architecture/CORE_V2_DESIGN.md` (final, 2026-12-01)
- **Contract Matrix**: `report/G1_ORIGINAL_CONTRACT_MATRIX.md` (698 IDs)
- **Raw Evidence**: `report/evidence/g1_g2_raw.json`
- **Python Reference**: `/root/wrapper` (read-only; **HISTORICAL PARITY VERIFICATION ONLY** — no runtime dependency)
- **Gap Tracker**: `report/G2_GO_AUDIT_GAP_TRACKER.md`

**Go Toolchain**: 1.19.8 only (no Go ≥1.20 stdlib APIs; see R1 in design §5.7).

---

## 2. System Architecture

### 2.1 Process Topology (D1)

Five independent processes, five thin binaries:

| Service | Binary | Port | Env File |
|---|---|---|---|
| NVIDIA Python | `nvidia-python` | 9101 | `/etc/wrappers-go/nvidia-python/.env` |
| Nous | `nous` | 9102 | `/etc/wrappers-go/nous/.env` |
| OpenRouter | `openrouter` | 9103 | `/etc/wrappers-go/openrouter/.env` |
| Dashboard | `dashboard` | 9106 | `/etc/wrappers-go/dashboard/.env` |
| Model Registry | `model-registry` | 9200 | `/etc/wrappers-go/model-registry/.env` |

Operator tools: `wrapper-scope`, `alert-history`, `loki-push`.

No combined gateway. Shared code via packages, not processes.

### 2.2 Package Layout (D2, §2.2)

```
github.com/smahud/wrappers-go
├── cmd/
│   ├── nvidia-python/     # thin main
│   ├── nous/              # thin main
│   ├── openrouter/        # thin main
│   ├── dashboard/         # thin main
│   ├── model-registry/    # thin main
│   ├── wrapper-scope/     # CLI tool
│   ├── alert-history/     # CLI tool
│   └── loki-push/         # CLI tool
├── internal/
│   ├── jsonedit/          # WP01: ordered raw JSON object
│   ├── sse/               # WP01: push scanner, Translator
│   ├── testkit/           # WP02: mock upstream, invariants
│   ├── envfile/           # WP03: parser, View, watcher
│   ├── app/               # WP03: Run, boot, shutdown, supervisor
│   ├── logx/              # WP03: plain/JSON logs, rotation
│   ├── keypool/           # WP04: Pool, Lease, Scope, Secret
│   ├── errclass/          # WP04: error taxonomy
│   ├── metrics/           # WP05: recorder, SQLite, JSON, Prometheus
│   ├── httpx/             # WP06: router, Writer, auth, limiter, tracker
│   ├── translate/
│   │   ├── messages/      # WP07: shared Chat↔Anthropic converters
│   │   ├── msgstream/     # WP11: SSE state machines
│   │   └── responses/     # WP12: Responses adapter core
│   ├── model/             # WP08: identity, aliases, call plan
│   ├── pump/              # WP10: native relay, translated runner
│   ├── respstore/         # WP12: process-global response store
│   ├── ctxrecovery/       # WP12: context recovery
│   ├── modelstore/        # WP13: SQLite, Python-compatible schema
│   ├── regclient/         # WP13: central registry sink
│   ├── catalog/           # WP13: CachedModelCatalog
│   ├── scope/             # WP14: wrappers.json loader
│   ├── proxy/             # WP16: Policy, Core.Do, Result/Reply
│   ├── catalogapi/        # WP18: /catalog/*, MCP SSE
│   ├── ops/               # WP21: alert history, loki push
│   └── svc/
│       ├── nvidia/
│       │   ├── policy/    # WP16
│       │   ├── native/    # WP19
│       │   ├── messages/  # WP20
│       │   ├── responses/ # WP20
│       │   └── ops/       # WP21
│       ├── nous/          # WP22
│       ├── openrouter/
│       │   ├── mgmt/      # WP15
│       │   └── *.go       # WP23
│       ├── registryd/     # WP17
│       └── dashboardd/    # WP14
├── tools/                 # archlint, contractcov, refcopy, wrapperdiff, scengen
├── tests/
│   ├── scenarios/<WP>/    # per-WP scenario files
│   ├── golden/            # recorded differential goldens
│   └── gates/             # production gate tests
├── testdata/waivers/<WP>.json
├── deploy/                # WP25: systemd units
├── docs/
│   ├── architecture/      # CORE_V2_DESIGN.md
│   ├── runbook/           # DEPLOYMENT.md, HOT_SWAP.md
│   └── contract/          # KEEP_VS_IMPROVE.md
├── scripts/               # WP25: operational scripts
├── .env.example
├── wrappers.json          # authoritative scope source
├── go.mod / go.sum        # frozen after WP00 (stdlib + fsnotify + go-sqlite3)
├── Makefile
└── mk/*.mk
```

---

## 3. Key Types (Frozen by First Owner WP; §2.3)

### 3.1 `internal/jsonedit` (WP01)

```go
type Obj struct { /* ordered members {Key string; Raw json.RawMessage} */ }
func Parse(b []byte) (*Obj, error)              // ErrNotObject for non-object
func (o *Obj) Get(k string) (json.RawMessage, bool)
func (o *Obj) Set(k string, v any) error
func (o *Obj) SetRaw(k string, raw json.RawMessage)
func (o *Obj) Delete(k string); Keys() []string; Clone() *Obj; Bytes() []byte
func (o *Obj) Obj(k string) (*Obj, bool); Arr(k string) ([]json.RawMessage, bool); Str(k string) (string, bool)
type Profile int // Starlette, PyDefault, SSEData
```

### 3.2 `internal/sse` (WP01)

```go
type Frame struct { Raw []byte; Event, ID string; Data []byte; Comment, Done, HasTerminator bool }
type Scanner struct { /* carry buffer; no goroutine */ }
func (s *Scanner) Feed(b []byte) ([]Frame, error); Flush() []Frame
type Boundary struct { /* last 4 bytes */ }; func (b *Boundary) AtBoundary() bool
type Translator interface {
    Frame(f Frame, emit func([]byte)) (stop bool, err error)
    EOF(emit func([]byte))
    Fail(cause error, emit func([]byte))
}
```

### 3.3 `internal/keypool` (WP04)

```go
type Secret string  // String/GoString/MarshalJSON/MarshalText/Format → "***"; Reveal() only in proxy
type Pool struct { mu sync.Mutex /* entries, rr, waiters */ }
func (p *NvidiaPool) Acquire(ctx context.Context, r AcquireReq) (*Lease, WaitedMs, error)
func (p *Pool) Acquire(ctx context.Context, r AcquireReq) (*Lease, error)
type AcquireReq struct { Model string; Exclude map[string]struct{}; Abort <-chan struct{} }
func (p *Pool) Sync(keys []KeyDef) (changed bool)
type Lease struct { /* entry pointer, once */ }
func (l *Lease) Key() Secret; Label() string; Release(); Fail(f errclass.Failure)
type Scope struct{}; func WithScope(ctx) (context.Context, *Scope); (s *Scope) ReleaseAll() (leaked int)
```

### 3.4 `internal/proxy` (WP16)

```go
type Policy struct { /* plain data + reviewed func fields:
    Pool config, KeyScan{Boot,Reload}, Retry{MaxAttempts,Backoff,WallClock,HeaderDeadline},
    Exhausted, FastFail, IdentityGuard, BodyEdit, ForwardHeaders, ErrorBody,
    ResponsesMode, CompatLayer, Heartbeat */ }

type Deps struct {
    Core *Core; Model *model.Local; Store *respstore.Store; Metrics *metrics.Recorder
    Observe func(model.Observation); Env func(string) string; Tracker *httpx.Tracker
}
type Request struct { Method, Path, RawQuery string; Header http.Header; Body []byte; Model string; Stream bool; ReturnEarly func(status int, body []byte) bool }
func (c *Core) Do(ctx context.Context, r *Request) (*Result, *Reply)
type Result struct { Status int; Header http.Header; Body io.ReadCloser; Attempts int }; func (r *Result) Close()
type Reply struct { Status int; Header http.Header; Body []byte }
func Wrap(deps *Deps, h func(*Ctx)) httpx.HandlerFunc
```

### 3.5 `internal/pump` (WP10)

```go
type Source struct { Body io.Reader; Close func() }
func Native(w *httpx.Writer, status int, h http.Header, src Source, o Opts) (Outcome, error)
func Translated(w *httpx.Writer, status int, h http.Header, src Source, tx sse.Translator, o Opts) (Outcome, error)
var ErrUpstreamMidBody, ErrClientGone error
```

### 3.6 Provider Mount Contract (WP15,18,19,20,21)

```go
func Mount(r *httpx.Router, d *proxy.Deps)    // mgmt.Mount takes mgmt.Deps
```

---

## 4. Lifecycles (Design §3)

### 4.1 Request Lifecycle

1. `net/http.Server{ReadHeaderTimeout, IdleTimeout}`; HTTP/1.1 only.
2. `httpx.Tracker` increments in-flight; `httpx.Recover` converts panics, re-panics `http.ErrAbortHandler`.
3. Per-wrapper stack preset (AUTH-029) as data.
4. `httpx.Router` exact + `{name:path}` + catch-all; explicit method sets; no implicit HEAD; no slash redirect.
5. `proxy.Wrap` creates `keypool.Scope`, binds to context, `defer scope.ReleaseAll()`.
6. Handler: read body → `jsonedit.Parse` → local guards (max_tokens, message shape, FREE_ONLY, call-plan) **before upstream spend** → alias resolution via `model.Local` → `Policy.BodyEdit` → `Core.Do`.
7. `Core.Do` returns `*Result` or `*Reply`.
8. `writeResult`: `*Reply` → write status/body; `*Result` non-stream → buffered; `*Result` stream → `pump.Native` or `pump.Translated`; `defer result.Close()`.
9. Defers run child-before-parent: pump reader closed, upstream body closed, cancel, lease released, telemetry recorded, registry observation enqueued.

### 4.2 Stream Lifecycle

- One pump goroutine per stream (handler goroutine); one reader goroutine owned by pump.
- Native: chunk-by-chunk copy, `Boundary` tracker, heartbeat at frame boundary only.
- Translated: `Scanner.Feed` → `Translator.Frame` → write+flush; EOF/idle → `Translator.EOF`/`Fail`.
- Pre-first-byte failure is `*Reply`, never a stream (D9).
- Native mid-body failure → `panic(http.ErrAbortHandler)` (truncated chunked response).

### 4.3 Key/Retry Lifecycle (`Core.Do`, §3.3)

```
for attempt := 1; attempt <= Policy.Retry.MaxAttempts(len(keys)); attempt++ {
    wallclock check BEFORE acquire from attempt 2 (NVIDIA 600s → 504 UPSTREAM_WALLCLOCK)
    lease, waitedMs, err := pool.Acquire(ctx, {Model, Exclude: triedAPIKeys})
      err → Policy.Exhausted(last outcome) → *Reply
    req := build ONCE from same Body bytes: exact model + payload; only Authorization changes
    attemptCtx, cancel := context.WithCancel(ctx); header deadline via time.AfterFunc
    resp, err := client.Do(req)
      transport/timeout → lease.Fail(timeout); cancel; lease.Release; backoff; continue
    2xx → stream: return Result{Body: resp.Body} owning (resp.Body, cancel, lease)
            non-stream: read bounded body, close, release, return Result{buffered}
    else → read bounded error body; v := errclass.Classify(...)
            lease.Fail(v); lease.Release; cancel
            retry iff v.Retry && attempts remain && !ReturnEarly; else Reply{upstream status, body}
}
```

### 4.4 Reload Lifecycle (WP03, §3.4)

`envfile.Service{Path, Debounce 0.25s, Poll}`: fsnotify on parent dir + 250ms debounce, polling fallback. `ReloadNow(trigger)`: parse → `Reconcile` (HOT-007/008 ownership) → new immutable `View` → `Apply` callbacks sync (`pool.Sync`) → `atomic.Pointer.Store` → `generation++` on success. `Stop()` idempotent.

### 4.5 Shutdown Lifecycle (WP03, §3.5)

`app.Run(Spec{...})`: SIGTERM/SIGINT → (1) `envfile.Service.Stop()`, (2) `Shutdown(ctx)` bounded by `SHUTDOWN_DRAIN_SEC` (default 30s; Nous hard-coded), (3) timeout → cancel base context, (4) wait tracker (bounded), (5) cancel/join supervisor, (6) `OnStop` reverse: metrics flush, `regclient.Close`, SQLite close → exit code.

---

## 5. Contract Coverage (Design §6.2, §6.3)

| WP | IDs | Areas |
|---|---|---|
| WP01 | 4 | STREAMING 012-013; TRANSLATIONS 053; CONTRACT 018 |
| WP02 | 2 | DEPLOY 007; CONTRACT 051 |
| WP03 | 50 | AUTH 018,042,045; KEYPOOL 048; HOT 001-009,012-016,023-035,037-040,043; LOG 001-004; METRICS 003; DEPLOY 026,031-032,036,043; CONTRACT 002,036-038 |
| WP04 | 42 | AUTH 039; KEYPOOL 001-018,032,035-036,040,045-047,049; HOT 010-011,018-022,036,042; MODEL 058; TRANSLATIONS 047; CONTRACT 011-012,014-015 |
| WP05 | 5 | METRICS 008-009,013,016; CONTRACT 042 |
| WP06 | 51 | AUTH 001-009,012-013,016,021-038,041,044; STREAMING 002; RESPONSES 006; METRICS 017-018; DEPLOY 037,039-041; CONTRACT 022-025,027-029,031-033,041 |
| WP07 | 19 | TRANSLATIONS 007-013,026-029,041,045,049; STREAMING 054; RESPONSES 050; CONTRACT 026,045,053 |
| WP08 | 25 | MODEL 018-020,023-026,028-031,037,040,045,051-052,054-055,059; RESPONSES 035-039; CONTRACT 010 |
| WP10 | 15 | STREAMING 001,003-006,009,014-015,038-041,052; CONTRACT 020-021 |
| WP11 | 14 | TRANSLATIONS 014-016,030; STREAMING 016-018,042-044,050; CONTRACT 016-017,019 |
| WP12 | 29 | TRANSLATIONS 001-006,017-019,036,052; STREAMING 019-020,033; RESPONSES 001-005,007,012,026-028,031,048; CONTRACT 009,035,039 |
| WP13 | 19 | MODEL 032,034,036,039,041-043,046,048-050,053,056-057,062; RESPONSES 034,040,047; CONTRACT 043 |
| WP14 | 42 | DASHBOARD 001-033,035-036; DEPLOY 001-005,055; CONTRACT 001 |
| WP15 | 6 | AUTH 014; OPENROUTER 007,043-045; CONTRACT 030 |
| WP16 | 35 | AUTH 019-020,040; KEYPOOL 019-023,025-026,029-030,050; HOT 017; NVIDIA 015-016,025-027,030-032; TRANSLATIONS 048; STREAMING 010-011,034; RESPONSES 029-030; MODEL 044,047; CONTRACT 008,013,034,044,047 |
| WP17 | 27 | AUTH 017; MODEL 001-017,021-022,027,033,035,038,063; DEPLOY 030,056 |
| WP18 | 6 | AUTH 015; NOUS 052; OPENROUTER 046-047; MODEL 061; CONTRACT 048 |
| WP19 | 23 | KEYPOOL 024,027; NVIDIA 014,017-018,033,036-040,046-047; TRANSLATIONS 046,050; STREAMING 045-047,049,055; RESPONSES 032-033; CONTRACT 005 |
| WP20 | 55 | KEYPOOL 028; NVIDIA 019-024,028-029,034-035,045; TRANSLATIONS 020-025,031-035,037-038; STREAMING 021-027,035; RESPONSES 008-011,013-025,042-043,049; CONTRACT 046,055 |
| WP21 | 33 | KEYPOOL 031,033-034; NVIDIA 008-013,041-044; STREAMING 048; RESPONSES 041; METRICS 001-002,004-007,010; ALERT 001-004; LOKI 001-003; OPS 001; DEPLOY 038; CONTRACT 006,056 |
| WP22 | 72 | KEYPOOL 041-044; NOUS 001-051,053; STREAMING 007,028-030,036,051; TRANSLATIONS 040,044; RESPONSES 044,046; METRICS 014-015; AUTH 010-011; DEPLOY 028; CONTRACT 040 |
| WP23 | 59 | KEYPOOL 037-039; OPENROUTER 001-006,008-042,048-050; STREAMING 008,031-032,037,056; TRANSLATIONS 039,042-043; RESPONSES 045; METRICS 011-012; DEPLOY 029; CONTRACT 051 |
| WP24 | 12 | NVIDIA 001-007,048-050; DEPLOY 027; CONTRACT 004 |
| **WP25** | **44** | **KEYPOOL 052; HOT 041; DEPLOY 006,008-020,022-025,033-035,042,044-050,052,054,057-060; CONTRACT 003,007,049-050,052,054,057** |

**Total**: 689 assigned + 9 excluded = 698.

---

## 6. Excluded Contracts (Design §6.4)

| ID | Reason |
|---|---|
| AUTH-043 | Reference BaseWrapper auth not used at runtime (informational) |
| KEYPOOL-051 | base_wrapper.KeyPool reference not used by production |
| STREAMING-053 | Dead/test-only streaming code |
| TRANSLATIONS-051 | Orphan/unused modules |
| DASHBOARD-034 | Legacy per-wrapper dashboard rewriter |
| DEPLOY-021 | start_wrappers.py dev supervisor |
| DEPLOY-051 | GitHub Actions workflow (replaced by `make gates`) |
| DEPLOY-053 | Report publisher guards |
| MODEL-060 | Agent registry not wired in active paths |

---

## 7. Keep-vs-Improve Register (Design §6.5)

See `docs/contract/KEEP_VS_IMPROVE.md`. Key entries listed in **Agent Rules** section above.

---

## 8. Test Harness (Design §5)

### 8.1 Layers

| Layer | What | Python Needed |
|---|---|---|
| L0 | Unit/property/fuzz: jsonedit, sse, translate/*, respstore, errclass, envfile | No |
| L1 | `TestC_<ID>_<slug>` per owned ID; vectors transcribed to `testdata/vectors/` | No |
| L2 | Service e2e: real handlers vs mock upstream (in-process + subprocess) | No |
| L3 | Differential: same scenario vs Go binary and Python reference (isolated copy) | Only to record |
| L4 | 1M seeded scenarios judged by invariants/metamorphic | Subset only |
| L5 | Chaos/soak: cancel storms, hot-swap storms, SIGTERM mid-stream, 30-min soak | No |
| L6 | Gates: 9 production gates in fixed order, fail-fast | No |

`go test -race ./...` and `go vet ./...` mandatory for every package.

### 8.2 Controlled Mock Upstream (WP02, §5.2)

Real HTTP server (not in-process fake). Mode inventory: `echo`, `http500`, `http429`, `http429once`, `error`, `empty`, `reasoning`, `reasoning_only`, `tools`, `abrupt`, `slow`, `midstream_error`, `bigchunk`, `bytesplit`, `comments`, `dupfinish`, `nullcontent`, `emptychoices`, `toolnoid`, `longtool`, `unicode`, `keepalive`, `nofinish`, `noterminator`, `crlf`, `nospace`, plus scripted-step API.

Records every inbound request (method, path, headers, exact body bytes, key label).

### 8.3 Differential Runner (WP09, §5.3)

- `/root/wrapper` **read-only**: never run Python inside it, never write to it.
- `tools/refcopy` builds `$TMPDIR/wrapper-ref-<run>/` with allow-list; denylist: `.env*`, `cred/`, `*.db`, `*.log`, `blackbox/`, `opencode/`, `coarena/`.
- Execution: `python3 -I` with allow-listed env, fake keys, upstream → mock, bind 127.0.0.1.
- Self-test: **Python-vs-Python must give zero diffs**; mutated copy = detected diff.
- Goldens recorded from copy (`make diff-record`) normalized under `tests/golden/`; L3 runs without Python in CI.

### 8.4 Comparison Levels (Design §5.4)

L0: status + header allow-list. L1: JSON-semantic equality (id/timestamp normalized). L2: SSE frame sequence. L3: byte-exact for native SSE. L4: side effects (mock requests, `/health`, `/stats`, metrics, store).

### 8.5 Universal Invariants (Design §5.6)

`AssertQuiescent`: `in_flight == 0`, no live lease, `wrapper_lease_leaks_total == 0`, goroutines/fds back to baseline, mock connections closed, no fake keys in responses/headers/logs.

---

## 9. Archlint Rules (Design §5.7, WP02)

| Rule | Check |
|---|---|
| R1 | No Go ≥1.20 APIs |
| R2 | No struct tags, no `json.Unmarshal`/`Decoder.Decode` into non-`jsonedit` types in body-handling packages |
| R3 | `sync.RWMutex` forbidden |
| R4 | `WriteHeader` only in `httpx`, `pump`, `proxy/writeresult.go` |
| R5 | SSE terminal literals only in translator packages |
| R6 | `os.Getenv` family only in `envfile`, `app`, `cmd/*/main.go` |
| R7 | `chan` types only in 4 specific files |
| R8 | Every non-test file has `// Parity:` header |
| R9 | `*keypool.Lease` may not be discarded |
| R10 | No import of `_legacy`, blackbox, opencode, coarena |
| R11 | Layering matrix enforced |
| R12 | `keypool.Secret` → `string` only via `Reveal()` in proxy |

---

## 10. Traceability (Design §5.8, §5.9)

- Every non-test file: `// Parity: <py file>:<lines> \| <IDs>`
- Every contract test: `TestC_<ID>_<slug>` or subtest `<ID>/...`
- `tools/contractcov` joins 698 IDs with `go test -json`, scenarios, waivers → PASS/FAIL/UNCOVERED/WAIVED/EXCLUDED
- CI fails on UNCOVERED or FAIL
- "Verified parity" only from contractcov + L3 pass

---

## 11. Deployment (WP25)

### 11.1 Systemd Units (DEPLOY-008..010)

Five units in `deploy/systemd/`:
- `wrapper-nvidia-python.service` — `TimeoutStopSec=120`, `Restart=always`, `EnvironmentFile=-/etc/wrappers-go/nvidia-python/.env`, `ExecStartPre` commit marker
- `wrapper-nous.service` — same pattern, port 9102
- `wrapper-openrouter.service` — same pattern, port 9103
- `wrapper-model-registry.service` — `WorkingDirectory=/opt/wrappers-go`, `MODEL_REGISTRY_DB=/var/lib/wrappers-go/registry-state.db`, `TimeoutStopSec=120`
- `wrapper-dashboard.service` — `TimeoutStopSec=15`, `Restart=on-failure`, no `EnvironmentFile` in base unit

### 11.2 install.sh (DEPLOY-015..019)

- Validates scope via `wrapper-scope` CLI **before** any filesystem/systemd action
- User-level systemd: `${HOME:-/root}/.config/systemd/user`
- Renders unit files: `sed s#/opt/wrappers-go#<PROJECT_DIR>#g`
- `.env` bootstrap from `.env.example` (chmod 600)
- Restart phase: attempts ALL services, then reports failures
- `--status` mode: prints systemd state for selected services
- `--no-restart`: install units only
- `--skip-deps`: skip Go module verification

### 11.3 check_service_ready (DEPLOY-020)

Go binary at `cmd/check-service-ready`:
- CLI: `--base-url`, `--env-file`, `--registry`, `--wait-seconds` (default 20), `--insecure-tls`
- Probes `/health` then `/ready` (registry: `/health` only)
- `Authorization: Bearer <token>` from env file
- 5s timeout, 64KB body cap
- Exit 0 on success, 1 on timeout/failure

### 11.4 Production Gates (DEPLOY-044..050, CONTRACT-049, CONTRACT-050)

`make gates` runs 9 gates fail-fast (see §8 above).

---

## 12. NFR Specifications (Design §6.6, CONTRACT-050)

| NFR | Requirement | Verification |
|---|---|---|
| NFR-01 | Gateway overhead <10ms p99 | Gate 6 soak |
| NFR-02 | Concurrent streams ≥1000 | Gate 6 soak |
| NFR-03 | Hot reload ≤5s | Gate 5b scenario 8 |
| NFR-04 | Graceful shutdown ≤30s | `app.Run` drain test |
| NFR-05 | Memory <100MB idle | Gate 6 RSS growth |
| NFR-06 | 99.9% availability | Circuit breaker in regclient |
| NFR-07 | Single http.Client per provider | Verified in code |
| NFR-08 | Connection pooling configured | `MaxIdleConns=100-200` |
| NFR-09 | Load shedding off by default | Verified |
| NFR-10 | Streaming per-read timeout | Pump reader 32KB buffer, idle timer |

---

## 13. Security Requirements (Design §5.9, AUTH area)

1. **Fail-closed auth**: `REQUIRE_AUTH=true` + missing `BEARER_TOKEN` → 503 (AUTH-004)
2. **Byte-safe compare**: `subtle.ConstantTimeCompare` for all token checks
3. **Header sanitization**: `sanitize_header_value` on all forwarded headers
4. **Admin separation**: `ADMIN_TOKEN` distinct from `BEARER_TOKEN`
5. **OpenRouter management**: Separate `OPENROUTER_MANAGEMENT_TOKEN` (loopback-only)
6. **Public paths exact-matched**: No prefix matching
7. **Request body limits**: `MAX_REQUEST_BYTES` (default 10MB)
8. **SQL injection prevention**: Parameterized queries only
9. **No secrets in logs**: Keys hashed for display (6-char prefix only via `keypool.Secret`)
10. **Never read**: `.env*`, `cred/`, `*.db`, `*.log`, `blackbox/`, `opencode/`, `coarena/`

---

## 13.5. Production Gates (DEPLOY-044..050, CONTRACT-049)

Nine gates in fixed order, fail-fast (`make gates`):

1. **Runtime E2E** — boot each binary vs mock upstream, exercise 22 streaming modes × 3 surfaces
2. **SDK Parse** — OpenAI SDK stream parser on `/v1/responses`
3. **Compatibility Layers** — COMPATIBILITY_LAYER 2 & 3 e2e on all wrappers × 3 surfaces
4. **Full Matrix** — wrapper × dialect × surface × parameter
5. **Hot-swap Acceptance** — 11 scenarios per provider
6. **Soak (NFR)** — 15s, concurrency 6, 9 payload modes, thresholds
7. **Transparency** — no DSML leak, tool calls structured, streams close
8. **Unit Suite** — `go test -race -count=1 ./...`
9. **Production Audit** — preflight/smoke/load checks

Evidence written to `report/evidence/gates/<UTC>/`.

---

## 14. Versioning & Compatibility

- **Go version**: 1.19.8 (frozen)
- **Dependencies**: stdlib + `github.com/fsnotify/fsnotify v1.7.0` + `github.com/mattn/go-sqlite3 v1.14.22` (+ indirect x/sys)
- **Contract version**: 2.0.0 (Core V2)
- **Release artifacts**: `make gates` green, `report/evidence/diff/<run>/results.json` zero unexplained diffs, `G2_GO_AUDIT_GAP_TRACKER.md` updated from contractcov
- **Breaking changes**: Require major version bump
- **Coarena**: Excluded forever (removed entirely)
- **Blackbox/OpenCode**: Frozen metadata only in `wrappers.json`

---

## 15. Quick Reference

### Key Files

| Purpose | File |
|---|---|
| Design spec | `docs/architecture/CORE_V2_DESIGN.md` |
| Contract matrix | `report/G1_ORIGINAL_CONTRACT_MATRIX.md` |
| Gap tracker | `report/G2_GO_AUDIT_GAP_TRACKER.md` |
| Raw evidence | `report/evidence/g1_g2_raw.json` |
| Keep-vs-Improve | `docs/contract/KEEP_VS_IMPROVE.md` |
| Deployment runbook | `docs/runbook/DEPLOYMENT.md` |
| Hot-swap runbook | `docs/runbook/HOT_SWAP.md` |
| Systemd units | `deploy/systemd/*.service` |
| Installer | `install.sh` |
| Readiness probe | `cmd/check-service-ready/main.go` |
| Scope loader | `internal/scope/` |
| Scope CLI | `cmd/wrapper-scope/main.go` |
| Python reference | `/root/wrapper` (read-only) |

### Environment Variables

```bash
# Copy template: cp .env.example .env (all keys/tokens intentionally empty)

# Global (all services)
BEARER_TOKEN=              # required when REQUIRE_AUTH=true
REQUIRE_AUTH=true
DISABLE_AUTH=false
ADMIN_TOKEN=
LISTEN_HOST=127.0.0.1
LISTEN_PORT=               # per-service (9101/9102/9103/9106/9200)
LOG_LEVEL=INFO
DATA_DIR=/var/lib/wrappers-go
SHUTDOWN_DRAIN_SEC=30
RATE_LIMIT_RPM=600
RATE_LIMIT_COOLDOWN_SEC=65

# NVIDIA
NVIDIA_ENABLED=true
NVIDIA_BASE_URL=https://integrate.api.nvidia.com/v1
NVIDIA_API_KEY=            # nvapi-... (base name for NVIDIA_API_KEY_1..20)
NVIDIA_API_KEY_1=          # nvapi-...
NVIDIA_HARD_LIMIT_RPM=60
NVIDIA_SOFT_LIMIT_RPM=30

# Nous
NOUS_ENABLED=true
NOUS_BASE_URL=https://inference-api.nousresearch.com
NOUS_API_KEY=              # nous_... / sk-nous-... (base name for NOUS_API_KEY_1..N)
NOUS_API_KEY_1=            # nous_... / sk-nous-...

# OpenRouter
OPENROUTER_ENABLED=true
OPENROUTER_BASE_URL=https://openrouter.ai/api/v1
OPENROUTER_API_KEY=        # sk-or-v1-... (base name for OPENROUTER_API_KEY_1..N)
OPENROUTER_API_KEY_1=      # sk-or-v1-...
OPENROUTER_MANAGEMENT_TOKEN=

# Model Registry
MODEL_REGISTRY_ADMIN_TOKEN=
MODEL_REGISTRY_DB=/var/lib/wrappers-go/registry-state.db

# Hot reload
WRAPPER_SKIP_DOTENV=false
WRAPPER_ENV_FILE=/etc/wrappers-go/<service>/.env
```

---

## 16. Health, Readiness, Version Payloads (DEPLOY-033, DEPLOY-034, DEPLOY-035, CONTRACT-007)

### 16.1 `/health` Payload (NVIDIA Example)

All inference services return a JSON object with at minimum these fields. **Field names are literal JSON keys:**

| Field | Type | Description |
|---|---|---|
| `"status"` | string | `"ok"` if available_keys > 0, else `"degraded"` |
| `"version"` | string | Service version |
| `"git_commit"` | string | Git commit SHA |
| `"git_dirty"` | boolean | Whether working tree has uncommitted changes |
| `"source_root"` | string | Repository root path |
| `"pid"` | integer | Process ID |
| `"keys"` | integer | Total configured keys |
| `"available"` | integer | Available (non-cooled, non-exhausted) keys |
| `"live_keys"` | array[string] | 6-char prefixes of available keys |
| `"models_cached"` | integer | Number of models in catalog cache |
| `"free_only"` | boolean | Whether FREE_ONLY mode is enabled |
| `"free_policy"` | string | `"provider_inherent_free"` |
| `"model_registry"` | string | `"connected"` or `"disconnected"` |
| `"nim_metadata"` | object | NVIDIA-specific metadata (NVIDIA only) |
| `"build_web_catalog"` | boolean | Whether web catalog was built |
| `"uptime"` | integer | Process uptime in seconds |

**Literal field names for programmatic verification:** "status", "version", "git_commit", "git_dirty", "source_root", "pid", "keys", "available", "live_keys", "models_cached", "free_only", "model_registry", "uptime"

Additional NVIDIA fields: `keys_blocked`, `in_flight`, 24h metrics summary.
Nous fields: `port`, `catalog_age_sec`, `catalog_state`, `metrics`.
OpenRouter fields: `total_429s`, `key_scoped_429s`, `model_scoped_429s`.

### 16.2 `/ready` Payload

```json
{
  "ready": true,
  "upstream_ok": true,
  "keys": 5,
  "available": 3,
  "models_cached": 168
}
```

**Rule**: HTTP 200 with `ready: false` is NORMAL (healthy process with no keys is not ready). Deploy gates require `ready === true` (boolean true, not string). **The rule is `ready===true`** (exact boolean true). Non-2xx fails. NVIDIA: `ready = available_keys > 0`, `upstream_ok = models_cached > 0`. Nous: `ready = has_credentials`. OpenRouter: `ready = available_keys > 0`. Model Registry: `/health` only (no `/ready`). Dashboard: `/ready` returns `true`.

**Literal field names:** "ready", "upstream_ok"

### 16.3 `/version` Payload

```json
{
  "version": "2.0.0",
  "git_commit": "abc123def",
  "git_dirty": false,
  "source_root": "/opt/wrappers-go",
  "pid": 12345
}
```

NVIDIA/Nous: include `pid`. OpenRouter: includes `app: "wrapper-openrouter"`, `upstream: "OpenRouter"`, no `pid`. Also `GET /api/version` returns `{"version": "..."}`.

---

## 17. Soak Thresholds (DEPLOY-049, CONTRACT-050)

Gate 6 soak test (15s, concurrency 6, 9 payload modes) thresholds:

- **No request failures**: Non-200 responses other than 429 are failures. 429 allowed only if shaped JSON with `error` field and returned promptly. **Literal: "no failures"**.
- **429 shaped**: 429 responses must be shaped JSON with `error` field. **Literal: "429 shaped"**.
- **All terminal events present**: Every stream surface must have its terminal event (`message_stop` for Messages, `[DONE]` for Chat, `response.completed`/`response.failed` for Responses). **Literal: "terminal event present"**.
- **Post-soak health**: `/health` shows `available > 0` and `in_flight == 0` for all `live_keys`. **Literal: "available>0", "in_flight==0"**.
- **No server log tracebacks**: Clean logs throughout.
- **RSS growth ≤ 64 MB**: Memory growth bounded. **Literal: "RSS growth", "64 MB"**.
- **p95 ratio ≤ 5×**: Last-quarter p95 latency ≤ max(0.5s, 5 × first-quarter p95). **Literal: "p95 ratio", "5x"**.

Measured Python baselines (mock loopback, 30s, concurrency 4): p50/p95 18/44ms NVIDIA, 22/51ms Nous, 19/47ms OpenRouter. Go should be no worse.

---

## 18. Shared Module Responsibilities (CONTRACT-052)

Behavior implemented once and reused across all providers:

| Module | Responsibility |
|---|---|
| `auth` | Auth decision, token extraction, byte-safe compare, public-path test |
| `SSE` | SSE idle iterator, CRLF normalization, frame parsing |
| `body guard` | Request body validation, size limits, JSON object enforcement |
| `protocol conversion` | OpenAI ↔ Anthropic translation, error normalization |
| `error normalisation` | Upstream error → SDK-shaped error mapping |
| `retry/cooldown policy` | Retriable status classification, cooldown durations, anti-bot handling |
| `DSML parsing` | Data Science Markup Language detection and filtering |
| `header forwarding` | Selective header forwarding (x-stainless, anthropic-beta, never auth/hop-by-hop) |
| `RequestSizeLimiter` | Per-request body size limiting with chunked transfer support |
| `model registry client` | Bounded queue, circuit breaker, POST /internal/catalog & /internal/observations |
| `call plans` | Identity resolution, alias expansion, protocol/adapter selection |
| `identity guard` | Local call-plan validation before upstream spend |
| `account-scoped model state` | Per-principal model snapshot, capability extraction, context metadata |

---

## 19. Contract Documentation Hierarchy (CONTRACT-054)

**Precedence** (highest to lowest):

1. Owner instructions in `CLAUDE.md` / `AGENTS.md` / `wrappers.json`
2. Design spec: `docs/architecture/CORE_V2_DESIGN.md`
3. Contract matrix: `report/G1_ORIGINAL_CONTRACT_MATRIX.md`
4. Gap tracker: `report/G2_GO_AUDIT_GAP_TRACKER.md`
5. This document: `CONTRACT.md`
6. Normative sub-docs:
   - `docs/CROSS_WRAPPER_BUG_POLICY.md`
   - `docs/COMPATIBILITY_LAYER.md`
   - `docs/HOT_SWAP_RUNBOOK.md`
7. Audits/reports: historical snapshots only

**Known drift** (resolve in favor of code/tests):
- Header says v3.2 while changelog says v3.3
- Port table omits dashboard 9106
- Lists 7 gates (runner has 9)
- Requires GET /dashboard (active wrappers return 410)
- Lists opencode/blackbox auth for frozen providers

---

## 20. Production Deployment and Readiness Probes (CONTRACT-057)

- **Readiness probes** require positive contract: boolean `ready` field, HTTP 2xx, `Authorization` header with token. **Literals: "boolean ready field", "Authorization header"**.
- **Model-registry readiness** uses its supported health surface (`/health` only).
- **Installer** attempts all services before reporting failure; rejects pending providers before any systemd action.
- **Port conflicts** never touch an existing listener (atomic unit install).
- **Isolated tests** cannot recover production credentials; use temp state, fake credentials, isolated ports.
- **Preflight checks** services with their own commit marker.
- **Gate evidence** written to `report/evidence/gates/<UTC>/`.

---

## 21. Agent Workflow Checklist

**Before starting any task:**

- [ ] Read the relevant `// Parity:` header(s)
- [ ] Identify owned contract IDs for the work package
- [ ] Check `docs/contract/KEEP_VS_IMPROVE.md` for quirks
- [ ] Verify no archlint rule violations in planned approach

**During implementation:**

- [ ] Use `jsonedit.Obj` for all upstream payloads (no typed structs)
- [ ] Read config via `envfile.Current().Get()` (never `os.Getenv`)
- [ ] Acquire keys via `pool.Acquire()` → `*Lease` (never discard)
- [ ] Release via `lease.Release()` or `scope.ReleaseAll()`
- [ ] Write SSE via `pump.Native` or `pump.Translated` + `sse.Translator`
- [ ] Add `// Parity:` header to every new non-test file
- [ ] Write `TestC_<ID>_<slug>` tests for owned IDs

**Before committing:**

- [ ] `make lint` (includes archlint R1-R12)
- [ ] `make race` (race detector mandatory)
- [ ] `make test` (all tests pass)
- [ ] `make contract-report` (contractcov: no UNCOVERED/FAIL for owned IDs)

---

*End of CONTRACT.md — This document is the authoritative technical reference for wrappers-go Core V2. All patches, fixes, and upgrades must reference this contract and the design spec.*