# wrappers-go Core V2 Design (final)

Status: FINAL design for the core rebuild approved by the owner on 2026-12-01.
Date: 2026-12-01. Go toolchain: **go1.19.8** (no Go >= 1.20 stdlib APIs; see rule R1 in section 5.7).
Scope: byte-faithful behavioural replacement of the Python reference at `/root/wrapper` (read-only) for the three inference wrappers (nvidia-python, nous, openrouter), the unified dashboard and the internal model-registry. Authoritative contract: `report/G1_ORIGINAL_CONTRACT_MATRIX.md` (698 contracts, 13 areas), gap tracker `report/G2_GO_AUDIT_GAP_TRACKER.md`, raw `report/evidence/g1_g2_raw.json`.

Owner decisions carried in: Coarena is excluded forever (removed entirely, including the dashboard card); blackbox and opencode are frozen (no code in any binary; they survive only as `pending` metadata in `wrappers.json`); the audit found 0/698 contracts at verified parity, so the existing core is rebuilt, not repaired.

How this design was derived: three proposals were judged (parity-first, minimal-core, risk-first). Minimal-core and risk-first tied on judged score; this document takes minimal-core's shared raw-JSON proxy core + explicit per-provider `Policy` data as the architecture, risk-first's lifecycle ownership types, harness-first work ordering and universal invariants as the safety net, and parity-first's traceability (Parity headers, `TestC_<ID>` names, waivers), fsnotify watcher and `waitedMs`-returning NVIDIA acquire. Every judge critique is resolved in section 1 (table "Judge critiques and resolution").

---

## 1. Decisions and rationale

| # | Decision | Rationale |
|---|---|---|
| D1 | **Five processes, five thin binaries**: `cmd/nvidia-python` (9101), `cmd/nous` (9102), `cmd/openrouter` (9103), `cmd/dashboard` (9106), `cmd/model-registry` (9200, internal). Plus operator tools `cmd/wrapper-scope`, `cmd/alert-history`, `cmd/loki-push`. No combined gateway. | CONTRACT-002/003 and the owner rules require separate services, each with its own unit, env file, routes, health/ready, metrics. Five mains also give disjoint file ownership per work package and independent restart/rollback (DEPLOY-019/022). Shared code is shared through packages, not through a process. |
| D2 | **One shared proxy core** (`internal/proxy`) parameterised by explicit per-provider `Policy` data; no provider interface hierarchy, no generic gateway. | The 698 contracts reduce to five mechanisms (raw proxy, key pool + retry, byte-exact SSE pump + translators, env hot reload, local model plane). Three hand-copied retry loops (parity-first) is where lease lifecycle bugs breed; one loop with data-driven differences is smaller and provably exactly-once. Provider-specific behaviour is visible in each provider package (`policy.go`) and in the keep-vs-improve register, never hidden in the core. |
| D3 | **No typed request/response structs for upstream payloads.** Bodies are `*jsonedit.Obj`: insertion-ordered members holding raw bytes; native paths edit only named fields (model alias, Nous `tags`, `stream_options`) and forward the rest byte-exact; translators build outputs with an ordered builder. | Kills "typed structs drop fields" structurally (CONTRACT-008, TRANSLATIONS-053): unknown fields, nulls, big ints and key order survive because they are never decoded. Archlint R2 bans struct tags / `Unmarshal` into structs in body-handling packages. |
| D4 | **SSE is a push scanner plus byte relay, not a channel pipeline.** `sse.Scanner.Feed([]byte) []Frame` has no goroutine, no channel and no frame cap. Native streams are copied chunk-by-chunk and never parsed for output. Translators implement `sse.Translator{Frame, EOF, Fail}`. | Removes the never-closed `Frames` channel deadlock and the 100-frame loss; makes synthetic `[DONE]`/`message_stop` impossible on native paths because the native relay has no API to emit them (STREAMING-014/015/016). |
| D5 | **Exactly-once reservation ownership by type**: `keypool.Lease` (only constructor `Pool.Acquire`; `Release` idempotent via `sync.Once`, floors at 0); `proxy.Result.Close` is the single owner of upstream body + per-attempt cancel + lease; a per-request `keypool.Scope` (carried in the context) records every lease and `defer ReleaseAll()` in `proxy.Wrap` is a backstop that also counts leaks. | Kills "discarded release funcs". Acquire returns `*Lease`, so there is nothing to discard; leaks on panic/cancel/disconnect are impossible to miss (counter `wrapper_lease_leaks_total`, strict-mode test failure). |
| D6 | **One `sync.Mutex` per shared structure; `sync.RWMutex` is banned (R3).** Pools, limiter, respstore, metrics keep all state under one mutex; read-mostly structures (model snapshot, env snapshot, catalog snapshot) are copy-on-write behind `atomic.Pointer`. | Kills "RLock/Unlock mismatch" and "unsynchronized maps on reload". `go test -race` is mandatory in every package. |
| D7 | **Config is an immutable `envfile.View` published by `atomic.Pointer`; the process environment is never mutated after boot.** Request code reads call-time variables via `envfile.Current().Get`; import-time settings are read once into a per-service immutable `Settings`. | Eliminates torn reads and `Setenv` races on reload. HOT-007 ownership/reconcile rules are implemented on the overlay and are observably equivalent (BEARER_TOKEN rotation is effective on the next request). Recorded as an equivalence in `testdata/waivers/WP03.json`. |
| D8 | **Hot reload = fsnotify on the parent directory + 0.25 s debounce, with a polling fallback**, watcher mode reported as `watchdog`/`polling`/`stopped`. Apply (`pool.Sync`) runs synchronously before the generation is published. | Matches HOT-024..030. Two judges kept fsnotify; both modules are in the offline module cache (verified). Synchronous apply is stricter than Python's fire-and-forget (HOT-023) and indistinguishable over HTTP. |
| D9 | **Status is committed only after the upstream outcome is known**: `proxy.Do` returns `*Result` (2xx, body open) or `*Reply` (fully formed error); `httpx.Writer` tracks `Committed()`; `WriteHeader` is legal only inside `httpx`, `pump` and `proxy/writeresult.go` (R4). | Kills "pre-first-byte errors return 200" (STREAMING-034..037). |
| D10 | **Graceful shutdown is owned by `app.Run` only**: stop env watcher -> `http.Server.Shutdown(ctx)` bounded by `SHUTDOWN_DRAIN_SEC` (default 30; Nous hard-coded) -> on timeout cancel the base context so remaining streams abort and release -> wait the request tracker and the supervised task group -> flush metrics/regclient/SQLite -> return the exit code. `main` is `os.Exit(app.Run(spec))`. | Kills "process exits before drain". Draining on `Shutdown` + tracker (not on pool in-flight counts) also covers streams running on retired keys. |
| D11 | **Dependencies after rebuild: stdlib + `github.com/fsnotify/fsnotify` v1.7.0 + `github.com/mattn/go-sqlite3` v1.14.22 (cgo; gcc present).** Dropped: gin, gin-contrib/cors, zap, prometheus client, godotenv, the prometheus `replace`. go.mod is frozen after WP00. | The original really uses SQLite (metrics.db for nvidia, model-state.db, registry-state.db: METRICS-009, MODEL-039), so no new infrastructure is introduced. gin's 404/405/HEAD/slash-redirect/CORS differ from Starlette (AUTH-011/016/036, DASHBOARD-006); Prometheus text and logs must be byte-parity (METRICS-008, LOG-001/002), so they are hand-rendered. |
| D12 | **Key pool = three variants over one mutex-guarded core** (NVIDIA with pacing/FIFO/saturation/load-shed returning `waitedMs`; OpenRouter; Nous), selected by `Config` data + small per-variant files; shared error taxonomy in `errclass`. | The three algorithms genuinely differ (KEYPOOL-006..013, 035/040, 052). One generic selector (the current Go code) is the source of wrong parity; three copies of the whole pool would duplicate the lease logic. |
| D13 | **Model plane is local-first**: each wrapper resolves identity/call plans in-process (`model.Local`, own `MODEL_STATE_DB`) and only *writes* to the central registry through a bounded, circuit-broken `regclient` (MODEL-040..043). The registry service owns `registry-state.db` with the Python schema v2 (MODEL-039). | A registry outage cannot affect inference; schema compatibility allows rollback to Python (verified against a fixture built from the recorded DDL, never from the real `*.db`). |
| D14 | **Response store is process-global, in-memory** (200 entries / 32 MiB / 3600 s TTL, FIFO, JSON round-trip copy in, deep copy out), key `principal NUL id`. | RESPONSES-001..005. The current SQLite store is wrong. |
| D15 | **Dashboard**: embed the original `index.html` verbatim (minus Coarena), serve from memory, `wrappers.json` is the sole scope source; blackbox/opencode appear only as pending cards from `wrappers.json`; Coarena removed (DASHBOARD-036 waiver). | The current dashboard is a placeholder. Embedding means no runtime file dependency; the one deviation from DASHBOARD-005 (disk re-read) is documented in WP14. |
| D16 | **Traceability and evidence**: every non-test file has a `// Parity: <py file>:<lines> | <IDs>` header; every contract test is `TestC_<ID>_<slug>` (or subtest `<ID>/...`); `tools/contractcov` joins the 698 IDs with `go test -json`, scenario verdicts and waivers. A contract is "verified parity" only when its scenario passes against the live Python reference run from an isolated copy, or a golden recorded from it, with zero unexplained diffs. | Turns "0/698" into a measurable number and prevents silent drift. |
| D17 | **Harness first**: WP02 (testkit, archlint, contractcov) is in wave 1, WP09 (differential runner + scenario generator) in wave 2, before any provider code. Every provider WP ships scenario files in its own `tests/scenarios/<WP>/`. | Every later WP is verified against the harness as it lands. |

### Judge critiques and resolution

| Critique | Resolution |
|---|---|
| Parity-first: heaviest design (about 40 packages), three retry engines, no ReleaseAll backstop, os.Setenv tearing, heavy go/parser archtests. | About 30 packages; one retry engine (`proxy.Do`); `keypool.Scope` backstop; env overlay (D7); archlint kept but small (12 rules, one Go program). Kept its Parity header, `TestC_<ID>`, waivers, fsnotify, `waitedMs`. |
| Minimal-core: poll-only watcher deviates from HOT-024..028; Policy can become a god-struct; keypool mixes atomics + per-entry mutex (race-prone); RWMutex in model; no ReleaseAll; lighter harness; WP05 serial bottleneck. | fsnotify + poll (D8); Policy is plain data with a reviewed short list of func fields (WP16 done-criteria; code-review rule: no provider branch inside `proxy` outside Policy); single mutex per pool and atomics only for snapshots (D6); `model.Local` is copy-on-write; ReleaseAll backstop (D5); harness first (D17); NVIDIA policy moved into WP16 and per-provider work split into parallel WPs so the proxy core is not a bottleneck for more than one wave. |
| Risk-first: copies Python tree and runs it (strains owner rule), drain polls pool in-flight and can cut retired-key streams, pump's bounded 5 s reader wait can stall, `os.Getenv` ban broad, many modules. | Python is run only from an **allow-list isolated copy** under `$TMPDIR` with fake credentials and temp state and a hard refusal for any path under `/root/wrapper` (section 5.3), plus recorded goldens so CI never needs Python; drain waits on `Shutdown` + tracker (D10); the pump never waits on a reader: `Close()` closes the body which unblocks `Read` and the reader exits on its own (leak checker asserts it; no bounded wait on the handler path); the Getenv ban is limited to non-boot code (R6). |
| Coverage gaps found by judges: AUTH-039, KEYPOOL-048, HOT-033..043, HOT-040, DASHBOARD-005 disk re-read. | All assigned explicitly in section 6.2 (AUTH-039 WP04, KEYPOOL-048 WP03, HOT-033..043 WP03/WP04/WP25, HOT-040 WP03); DASHBOARD-005 deviation documented (D15). The assignment is machine-checked: every one of the 698 IDs is in exactly one WP or in the exclusion list. |

---

## 2. Topology and package layout

### 2.1 Process topology

```
 client --> nvidia-python :9101 --+  each: own env file (.env), own process,
 client --> nous          :9102 --+--> upstreams (NIM / Nous / OpenRouter), per-service key pools,
 client --> openrouter    :9103 --+    own SQLite/JSON state, own /health /ready /metrics
                |  (write-only sink: POST /internal/catalog, /internal/observations; bounded queue + breaker)
                +----------------------------------------------> model-registry :9200 (internal, ADMIN_TOKEN, registry-state.db)
 browser --> dashboard :9106 --(probes /health /ready /stats|/metrics, GET-allowlist proxy, SSE)--> the 4 services above
             reads wrappers.json (sole scope source; blackbox/opencode = pending metadata only)
```

One worker per process (pools, cooldowns, response store and generations are in-process memory, DEPLOY-026). Units `wrapper-<name>.service` are rewritten in WP25. Wrappers never read from the registry over HTTP (MODEL-040).

### 2.2 Package layout (module `github.com/smahud/wrappers-go`)

```
cmd/
  nvidia-python/ nous/ openrouter/ dashboard/ model-registry/      thin mains: os.Exit(app.Run(spec))
  wrapper-scope/ alert-history/ loki-push/                          operator tools
internal/
  jsonedit/        ordered raw-member JSON object, encoder profiles          (WP01)
  sse/             Scanner (push), Frame, Boundary, Translator contract        (WP01)
  testkit/         mock upstream, isolation, invariants, fault injectors      (WP02)
  envfile/         parser, reconcile, View/Current(), fsnotify+poll Service    (WP03)
  app/             Run, boot, Supervisor, shutdown, build identity            (WP03)
  logx/            plain/JSON logs, rotation, redaction                        (WP03)
  keypool/         Pool core, Nvidia/OpenRouter/Nous variants, Lease, Scope, Secret (WP04)
  errclass/        error taxonomy, Retry-After, anti-bot, cooldown policy      (WP04)
  metrics/         Recorder, nvidia SQLite store, JSON snapshot, promtext      (WP05)
  httpx/           Router, Writer, envelopes, auth, limiter, guards, CORS, Tracker, stack presets (WP06)
  translate/messages/    shared Chat<->Anthropic converters, think tags, DSML   (WP07)
  model/           identity, aliases, call plan, manifests, catalog merge      (WP08)
  pump/            native relay, translated runner, idle/heartbeat, sniffer    (WP10)
  translate/msgstream/   Chat<->Anthropic SSE state machines                   (WP11)
  translate/responses/   common.compat Responses adapter + mode decisions      (WP12)
  respstore/  ctxrecovery/                                                      (WP12)
  modelstore/  regclient/  catalog/                                             (WP13)
  scope/           wrappers.json loader                                         (WP14)
  proxy/           Policy, Core.Do, Result/Reply, headers, ctx-recovery loop, Wrap (WP16)
  catalogapi/      /catalog/*, FREE_ONLY helpers, MCP SSE                        (WP18)
  ops/             alert history, loki push                                     (WP21)
  svc/
    nvidia/policy/ (WP16)  native/ (WP19)  messages/ responses/ (WP20)  ops/ (WP21)  *.go root assembly (WP24)
    nous/ (WP22)
    openrouter/mgmt/ (WP15)  openrouter/*.go (WP23)
    registryd/ (WP17)
    dashboardd/ (WP14)
tools/   archlint  contractcov  refcopy  wrapperdiff  scengen
tests/   scenarios/<WP>/   golden/   gates/
testdata/waivers/<WP>.json
_legacy/ build-ignored archive of the pre-rebuild tree (deleted by WP25 after final qualification)
```

Layering rule (R11, enforced by archlint): `jsonedit`, `sse` import nothing internal; `translate/*` import only `jsonedit`, `sse`, `translate/messages`; `pump` imports `httpx`, `sse`; `proxy` imports `keypool`, `errclass`, `httpx`, `pump`, `jsonedit`, `model`, `metrics`, `respstore`, `ctxrecovery`, `envfile`; `svc/nvidia/{native,messages,responses,ops}` import `proxy` and below but never each other; `svc/*` never import another service.

### 2.3 Key types (contracts between WPs; these signatures are frozen by the first WP that owns them)

```go
// internal/jsonedit (WP01)
type Obj struct{ /* ordered members {Key string; Raw json.RawMessage} */ }
func Parse(b []byte) (*Obj, error)               // ErrNotObject for non-object top level (CONTRACT-022)
func (o *Obj) Get(k string) (json.RawMessage, bool); Set(k string, v any) error; SetRaw(k string, raw json.RawMessage)
func (o *Obj) Delete(k string); Keys() []string; Clone() *Obj; Bytes() []byte   // Bytes: compact, no HTML escape, values byte-exact
func (o *Obj) Obj(k string) (*Obj, bool); Arr(k string) ([]json.RawMessage, bool); Str(k string) (string, bool) // lazy typed access
type Profile int // Starlette (compact, UTF-8), PyDefault (", " ": ", ensure_ascii), SSEData

// internal/sse (WP01)
type Frame struct{ Raw []byte; Event, ID string; Data []byte; Comment, Done, HasTerminator bool }
type Scanner struct{ /* carry buffer; no goroutine */ }
func (s *Scanner) Feed(b []byte) ([]Frame, error); Flush() []Frame          // frame ceiling error, never silent drop
type Boundary struct{ /* last 4 bytes */ }; func (b *Boundary) AtBoundary() bool // initial state true
type Translator interface {                                                    // the ONE interface of the stream path
    Frame(f Frame, emit func([]byte)) (stop bool, err error)
    EOF(emit func([]byte))                                                     // upstream ended with no terminator
    Fail(cause error, emit func([]byte))                                       // idle/transport/ctx: per-surface error terminal
}

// internal/keypool (WP04)
type Secret string                                                             // String/GoString/MarshalJSON/MarshalText/Format -> "***"; Reveal() used only by proxy request build
type Pool struct{ mu sync.Mutex /* entries, rr, waiters; ONE mutex */ }
func (p *NvidiaPool) Acquire(ctx context.Context, r AcquireReq) (*Lease, WaitedMs, error)   // guards, pacing, FIFO, shed (KEYPOOL-006..011)
func (p *Pool) Acquire(ctx context.Context, r AcquireReq) (*Lease, error)                    // OpenRouter/Nous variants
type AcquireReq struct{ Model string; Exclude map[string]struct{} /* by api_key, HOT-022 */ ; Abort <-chan struct{} }
func (p *Pool) Sync(keys []KeyDef) (changed bool)                              // identity by api_key; relabel key{i+1}; empty valid
type Lease struct{ /* entry pointer, once */ }
func (l *Lease) Key() Secret; Label() string; Release(); Fail(f errclass.Failure) // Release idempotent, floors at 0
type Scope struct{}; func WithScope(ctx) (context.Context, *Scope); (s *Scope) ReleaseAll() (leaked int)

// internal/proxy (WP16)
type Policy struct{ /* plain data + reviewed func fields: Pool config, KeyScan{Boot,Reload}, Retry{MaxAttempts,Backoff,WallClock,HeaderDeadline},
                       Exhausted, FastFail, IdentityGuard, BodyEdit, ForwardHeaders, ErrorBody, ResponsesMode, CompatLayer, Heartbeat */ }
type Deps struct{ Core *Core; Model *model.Local; Store *respstore.Store; Metrics *metrics.Recorder
                  Observe func(model.Observation); Env func(string) string; Tracker *httpx.Tracker }
type Request struct{ Method, Path, RawQuery string; Header http.Header; Body []byte; Model string; Stream bool; ReturnEarly func(status int, body []byte) bool }
func (c *Core) Do(ctx context.Context, r *Request) (*Result, *Reply)           // exactly one non-nil
type Result struct{ Status int; Header http.Header; Body io.ReadCloser; Attempts int }; func (r *Result) Close()   // idempotent; body+cancel+lease
type Reply struct{ Status int; Header http.Header; Body []byte }
func Wrap(deps *Deps, h func(*Ctx)) httpx.HandlerFunc                          // scope, ReleaseAll, tracker, abort-passthrough, 500 envelope

// internal/pump (WP10)
type Source struct{ Body io.Reader; Close func() }                             // proxy adapts Result -> Source (pump never imports proxy)
func Native(w *httpx.Writer, status int, h http.Header, src Source, o Opts) (Outcome, error)
func Translated(w *httpx.Writer, status int, h http.Header, src Source, tx sse.Translator, o Opts) (Outcome, error)
var ErrUpstreamMidBody, ErrClientGone error

// provider mount contract (WP15, WP18, WP19, WP20, WP21): each exports
func Mount(r *httpx.Router, d *proxy.Deps)    // mgmt.Mount takes mgmt.Deps
```

`proxy.Policy` knobs per provider (data, not code): NVIDIA: cooldown only on 429, pacing/saturation/shed, 600 s wall-clock -> 504 `UPSTREAM_WALLCLOCK`, exhaustion 429 + `Retry-After: 30`, dead-model fast-fail; OpenRouter: hard-RPM immediate exhaustion, class-based cooldowns (300 s auth), 5xx/timeouts coerced to 429 on exhaustion, heartbeat on every idle tick; Nous: OAuth token first then pool, jittered backoff `0.25*i + U(0,0.25)`, 65 s auth cooldown, aggregate failure message. Exact numbers are taken from the matrix rows named in each WP; this document does not restate them as authority.

---

## 3. Lifecycles

### 3.1 Request lifecycle (all three inference services)

1. `net/http.Server{ReadHeaderTimeout, IdleTimeout, no WriteTimeout}`; HTTP/1.1 only. `BaseContext` is the app root context (cancelled on drain timeout).
2. `httpx.Tracker` (outermost) increments the in-flight counter and `WaitGroup`; `httpx.Recover` converts panics to the surface error envelope and **re-panics `http.ErrAbortHandler`**.
3. Per-wrapper stack preset (AUTH-029) as data, e.g. NVIDIA: latency/request-id -> per-IP limiter -> auth (with unknown-path 404 masking) -> size limiter -> JSON guard -> CORS -> router; OpenRouter: auth -> size -> JSON guard -> CORS (management branch separate); Nous: size -> JSON guard -> limiter, with auth per route so 413/400 precede 401. BEARER_TOKEN is read per request through `envfile.Current()`.
4. `httpx.Router` (exact + `{name:path}` + catch-all where the wrapper has one; explicit method sets; no implicit HEAD; no slash redirect; Starlette 404/405 shapes or Nous `Unsupported:` envelope).
5. `proxy.Wrap` creates the `keypool.Scope`, binds it to the context, and `defer scope.ReleaseAll()`.
6. Handler: read body once -> `jsonedit.Parse` (400 per surface envelope) -> local guards (max_tokens bound, message shape, FREE_ONLY, call-plan identity guard) **before any upstream spend** -> alias resolution through `model.Local` (set `model` only when an alias resolved) -> `Policy.BodyEdit` -> `Core.Do`.
7. `Core.Do` (section 3.3) returns `*Result` or `*Reply`.
8. `writeResult`: `*Reply` -> write the final status/body (upstream status preserved; body normalised by `Policy.ErrorBody` per surface). `*Result` non-stream -> body already buffered, `Result.Close()` already ran inside Do, write it. `*Result` stream -> `pump.Native` or `pump.Translated`; `defer result.Close()`.
9. Defers run child-before-parent: pump reader closed, upstream body closed, per-attempt context cancelled, lease released, telemetry recorded (even on client disconnect, STREAMING-041), registry observation enqueued non-blockingly (CONTRACT-043).

### 3.2 Stream lifecycle

- One pump goroutine per stream: the handler goroutine itself; it is the only writer to the `ResponseWriter`. One reader goroutine owned by the pump runs `Body.Read` into a 32 KiB buffer and sends `{chunk, err}` into a 1-slot channel with a `select` against `done`; the pump loop selects on that channel, the idle timer, `ctx.Done()`. The pending read is retained across idle ticks (STREAMING-004). `Close()` closes the body, which unblocks `Read`; the reader always exits (leak checker asserts goroutine baseline). Channels are legal only in `pump/reader.go` (R7).
- Native: each upstream chunk is written and flushed unmodified (STREAMING-003). A `Boundary` tracker watches the last 4 bytes; a heartbeat comment `: heartbeat\n\n` is inserted only at a frame boundary and only on surfaces that have heartbeats (STREAMING-005/006); OpenRouter translated paths use every-idle-tick mode (STREAMING-008). A `Scanner` is fed a copy for usage sniffing only (STREAMING-041).
- Native upstream failure after the first byte: run the cleanup defers, then `panic(http.ErrAbortHandler)` so the client sees a truncated chunked response with no terminal (STREAMING-015). Client disconnect or write error: return `ErrClientGone`, no panic, cleanup, telemetry.
- Translated: chunk -> `Scanner.Feed` -> `Translator.Frame` -> write+flush each emitted frame; EOF/idle/transport/ctx -> `Translator.EOF` or `Translator.Fail` emits the per-surface terminal; terminals follow the STREAMING-016 matrix (Responses adapters: exactly one `[DONE]` after `response.completed` or `response.failed`; Anthropic streams: `message_stop` or `error` and never `[DONE]`; Nous translated: no `[DONE]`; chat-from-Anthropic: `[DONE]` only after `message_stop`).
- Pre-first-byte failure is never a stream: it is a `*Reply` with the real status (D9).

### 3.3 Key / retry lifecycle (`Core.Do`)

```
for attempt := 1; attempt <= Policy.Retry.MaxAttempts(len(keys)); attempt++ {
    wallclock check BEFORE acquiring from attempt 2 (NVIDIA 600 s -> Reply 504 UPSTREAM_WALLCLOCK)
    lease, waitedMs, err := pool.Acquire(ctx, {Model, Exclude: triedAPIKeys})      // registered in the Scope
      err -> Policy.Exhausted(last outcome) -> *Reply   (zero-key included)
    req := build ONCE from the same Body bytes: exact model + payload; only Authorization changes (KEYPOOL-022)
    attemptCtx, cancel := context.WithCancel(ctx); header deadline via time.AfterFunc, stopped on headers
    resp, err := client.Do(req)
      transport/timeout -> lease.Fail(timeout); cancel; lease.Release; backoff (ctx-aware); continue
    2xx  -> stream: return Result{Body: resp.Body} owning (resp.Body, cancel, lease)
            non-stream: read bounded body, close, release, return Result{buffered}
    else -> read bounded error body (<= 1 MiB); v := errclass.Classify(provider, status, hdr, body)
            lease.Fail(v) (cooldown/model-block per policy; anti-bot never cools); lease.Release; cancel
            retry iff v.Retry && attempts remain && !ReturnEarly(status, body); else return Reply{upstream status, body}
}
```

Retry exclusion is by api_key, never label (HOT-022). A retired key's in-flight holder completes on its own `Entry` object and its `Release` floors at 0 without touching the pool total (HOT-021). NVIDIA `Acquire` waits outside the lock (timer + `ctx.Done`/abort select), tickets removed by `defer` (KEYPOOL-049). Responses native-first: a two-attempt wrapper in the handler, fallback to the Chat adapter only when the first attempt reports a qualifying 404/405/501 and nothing was committed (TRANSLATIONS-002/003).

### 3.4 Reload lifecycle

`envfile.Service{Path, Debounce 0.25 s, Poll}`: `Start` watches the parent directory (non-recursive) with fsnotify and filters by cleaned path for create/write/rename/remove (HOT-025); if the watcher cannot start, it polls by parsed-content fingerprint (HOT-027; a corrupt file is not reported failed by polling, HOT-028). One debounce goroutine, owned by the service, coalesces events (HOT-026). `ReloadNow(trigger)` holds one mutex: parse (HOT-005 grammar; missing file = empty snapshot; corrupt -> keep last-known-good, `last_result=failed`, auto-recover) -> `Reconcile` (ownership rules HOT-007/008) -> new immutable `View` -> `Apply` callbacks run synchronously (`pool.Sync(Scan(view, ReloadSpec))`, boot and reload scans are separate specs, HOT-011) -> `atomic.Pointer.Store` -> `generation++` only on success (HOT-014). `Stop()` is idempotent and joins goroutines; `WRAPPER_SKIP_DOTENV` (truthy set) disables the service. Pool change is effective within the 5 s bound (HOT-041).

### 3.5 Shutdown lifecycle

`app.Run(Spec{Name, DefaultPort, Validate, Build func(ctx, *Runtime) (http.Handler, []Task, error), Drain func(ctx) error, OnStop []func(ctx)})`: flags (`--host/--port`) -> boot env (OS wins, `WRAPPER_SKIP_DOTENV` exact `true` at boot, HOT-003/004) -> per-wrapper `Validate` (DEPLOY-031) -> `Build` -> env service Start after the pool exists (HOT-032) -> supervised tasks -> `Serve`. On SIGTERM/SIGINT: (1) `envfile.Service.Stop()` (HOT-031), (2) `Shutdown(ctx)` bounded by `SHUTDOWN_DRAIN_SEC`; streams in progress complete, (3) on timeout cancel the base context, then wait the tracker (bounded), (4) cancel and join the supervisor task group, (5) `OnStop` in reverse order: metrics final flush, `regclient.Close` drain, SQLite close, (6) return the exit code. A subprocess test opens a slow stream, sends SIGTERM and asserts the stream completes, exit code 0, elapsed < unit `TimeoutStopSec`.

### 3.6 Known critical defects and the structural fix

| Defect | Structural fix |
|---|---|
| Typed structs drop fields | D3 `jsonedit`; R2 |
| `range` over never-closed Frames channel | D4: no frame channels; R7 bans `chan` outside four files |
| SSE parser drops frames > 100 | `Scanner` has no count cap; native path does not parse; 200k-frame property test |
| Synthetic `[DONE]` | native relay has no emit API; terminals only in translators; R5 literal allow-list |
| Pre-first-byte errors return 200 | D9 `Reply`/`Writer.Committed`; R4 |
| Discarded key release funcs | D5 `*Lease` + `Scope.ReleaseAll`; R9 bans discarding a `*Lease` |
| Unsynchronised maps on reload | D7 immutable views + D6 one mutex; `-race` mandatory |
| RLock/Unlock mismatch | D6; R3 bans `sync.RWMutex` |
| Admin leaks keys | `keypool.Secret`, Stats DTO carries label + 6-char prefix only; R12; secret scanner in every test |
| Placeholder dashboard | D15, WP14 sha256 golden of the embedded original |
| Process exits before drain | D10 `app.Run` + tracker + supervisor |

---

## 4. Per-existing-package keep / rewrite / delete

Nothing from the current core is kept as code. The tree is not under git, so WP00 first writes a tarball backup, then moves everything to `_legacy/` (ignored by Go because of the underscore). Legacy test inputs may be mined as scenario ideas only (never imported), and each mined case must pass the differential runner before it counts.

| Existing path (src lines) | Decision | Replaced by | Reason |
|---|---|---|---|
| `internal/gateway` (5275) | DELETE | `proxy`, `svc/*`, `httpx` | Monolith with typed structs, discarded release funcs, RLock/Unlock mismatch, pre-first-byte 200s, key-leaking admin. Unified process contradicts CONTRACT-003. |
| `internal/streaming` (3078) | DELETE | `sse`, `pump`, `translate/msgstream` | Channel parser, 100-frame bound, deadlock, synthetic terminals, simulation modes. Cases from its tests become vectors. |
| `internal/compatibility` (1819 + `.fixed`) | DELETE | `translate/*`, `svc/*` | Typed structs drop unknown fields; heartbeat goroutines write concurrently. `longtool_*` scenarios re-expressed as `jsonedit` vectors. |
| `internal/providers` (4162; incl. frozen providers) | DELETE | per-service `policy.go` | Typed provider interface cannot preserve fields. blackbox/opencode code removed from the binary (frozen); Coarena removed entirely. Contents of the frozen providers are not read. |
| `internal/common` (555: auth, body_guard, cooldown, retry) | DELETE | `httpx`, `errclass` | Case-sensitive Bearer, no stripping, hard-coded public paths, no fail-closed 503, dependent on gin, cooldown by substring in error text. |
| `internal/config` (819) | DELETE | `envfile`, per-service `Settings` | getEnvBool inversions, snapshot swap source of reload races. Idea reused: fsnotify with polling fallback. |
| `internal/discovery` (3468) | DELETE | `catalog`, `translate/responses` (layer-3 probe) | Not an original module; evidence store/plan cache are scope creep. TRANSLATIONS-006 re-implemented minimally. |
| `internal/keypool` (505) | REWRITE | `internal/keypool` (WP04) | One generic selector, `Acquire` returns a release func that callers discard, RPM and cooldown semantics differ from KEYPOOL-006..017. New code at the same path after WP00. |
| `internal/registry` (479) | DELETE | `model`, `modelstore`, `svc/registryd` | Made-up schema, unauthenticated outcomes write, `MigrateFromPython` shortcut. MODEL-039 schema reimplemented from the recorded DDL. |
| `internal/storage` (336) | DELETE | `respstore` | SQLite and tenant/provider columns; original store is process-global in memory. |
| `internal/telemetry` (639) | DELETE | `metrics` | Prometheus client and a different metric set; METRICS-008 requires exact names/HELP/TYPE order. |
| `cmd/wrappers` (156) | DELETE | five thin mains | Unified gateway process. |
| `cmd/dashboard` (408) | REWRITE | WP14 | Placeholder. |
| `cmd/model-registry` (383) | REWRITE | WP17 | Does not match MODEL-001..063. |
| `tests/parity`, `tests/e2e`, `tests/soak`, `tests/*_acceptance_test.go`, `tests/full_matrix_audit_test.go` | DELETE (to `_legacy/`) | `tools/archlint`, `tests/gates`, `internal/testkit` | They import deleted packages. Ideas kept: soak runner/threshold concept (DEPLOY-049 nine payload modes) and acceptance scenario lists, rewritten against subprocess services. |
| `simulation_main.go`, `fresh_cache/`, `README.md.new`, `internal/*/*.fixed`, root `AUDIT_*`/`HOT_SWAP_*`/`*_REPORT.md` | MOVE to `_legacy/` | none | Obsolete claims that contradicted the audit. `report/` is KEPT untouched as evidence. |
| `deploy/systemd/*` (3 units) | REWRITE | WP25 | Must match DEPLOY-008..010 (per-service units, names, `TimeoutStopSec`, ExecStartPre marker). |
| `Makefile`, `Dockerfile`, `install.sh` | REWRITE | WP00 (minimal Makefile), WP25 | Five binaries, CGO_ENABLED=1, DEPLOY-015..019 behaviours. |
| `go.mod`, `go.sum` | PRUNE | WP00 | fsnotify v1.7.0 + go-sqlite3 v1.14.22 (+ x/sys indirect) only; drop gin, cors, zap, godotenv, prometheus, the `replace`. |
| `CONTRACT.md`, `README.md`, `docs/task01122026.md`, `report/**`, `LICENSE` | KEEP | WP25 updates CONTRACT.md/README | Contract and evidence. |

---


## 5. Test harness design

### 5.1 Layers

| Layer | What | Where | Python needed |
|---|---|---|---|
| L0 unit/property/fuzz | Pure packages: jsonedit, sse, translate/*, respstore, errclass, envfile parser, `TokensMatch`, think-tag filter. | each package | no |
| L1 contract tests | `TestC_<ID>_<slug>` (or subtest `<ID>/...`) per owned ID; vectors transcribed (not executed) from the reference tests named in the matrix rows into `testdata/vectors/<area>/*.json`. | each package | no |
| L2 service e2e | Real handlers/`app.Run` against the controlled mock upstream, in process (`testkit.Boot`, parallel-safe, injected env) and as subprocesses for signal/shutdown/hot-swap tests. | `tests/scenarios/<WP>/` | no |
| L3 differential | The same scenario replayed against the Go binary and the Python reference run from an isolated copy (section 5.3), compared at five levels (5.4). `make diff-record` stores normalised goldens so CI runs L3 without Python. | `tools/wrapperdiff`, `tests/golden/` | only to record |
| L4 large-scale generator | Seeded scenario generator (5.5): 1,000,000 Go-only scenarios judged by invariant/metamorphic oracles, plus a 20,000-scenario stratified subset judged differentially. | `tools/scengen` | subset only |
| L5 chaos/soak | Cancel storms, hot-swap storms, SIGTERM mid-stream, 30-minute soak with random aborts and key swaps (DEPLOY-049 thresholds). | `tests/gates` | no |
| L6 gates | Go port of the nine production gates in fixed order, fail-fast (DEPLOY-044..050). | `tests/gates` | no |

`go test -race ./...` and `go vet ./...` are mandatory for every package (cgo/gcc is available). Fuzz targets (native Go fuzzing): `sse.Scanner`, `jsonedit.Parse`, `envfile.Parse`, `ThinkTagStreamFilter` chunk splits, `TokensMatch`, translators.

### 5.2 Controlled mock upstream (`internal/testkit/mockup`, WP02)

A real HTTP server (not an in-process fake) so wire behaviour is tested. It is a Go port of the mode inventory of the reference `tests/e2e_runtime/mock_upstream.py` (read for specification only; model-name-selected modes): `echo http500 http429 http429once error empty reasoning reasoning_only tools abrupt slow midstream_error bigchunk bytesplit comments dupfinish nullcontent emptychoices toolnoid longtool unicode keepalive nofinish usage_after noterminator crlf nospace` (this includes the nine DEPLOY-049 soak payload modes), plus a scripted-step API: per-call programs of status, headers, chunk-by-chunk body with delays and 1-byte plans, `Reset()` (TCP RST via Hijack), `Stall()`, half-close, never-send-headers, 401/quota/invalid-key bodies, Cloudflare challenge page, `Retry-After` variants, per-key response sequences (keyed by `sha256(Authorization)[:12]`). It serves chat, completions, messages, responses, embeddings, models, catalog and provisioning paths for all three dialects.

It records every inbound request (method, path, headers, exact body bytes, key label) so tests can assert byte-identical retry bodies, exact-model retries, only-Authorization-differs, no leaked local credentials, and it counts open/closed connections to prove disconnect propagation.

### 5.3 Differential runner against an ISOLATED COPY of the Python reference (WP09)

Hard rules (the runner enforces them; violations abort the run):

1. `/root/wrapper` is read-only: **no Python is ever run inside it**, nothing is written into it, no `__pycache__` is created in it. The runner refuses any working directory, `PYTHONPATH` entry or argument that resolves (after `EvalSymlinks`) under `/root/wrapper`.
2. `tools/refcopy` builds `$TMPDIR/wrapper-ref-<run>/` with an **allow-list** (`rsync --include`): the service source directories (`common/`, `nvidia-python/`, `nous/`, `openrouter/`, `dashboard/`, `model-registry/`) and a generated `wrappers.json` listing only the fake ports. Denylist applied inside the allow-list: `.env`, `.env.*`, `cred/`, `*.db`, `*.db-*`, `*.log`, `blackbox/`, `opencode/`, `coarena/`, `runtime/`, `__pycache__`, `*.bak*`, `.git`. The script never opens excluded files; after copying it scans **file names only** for denied patterns and aborts if any exist.
3. Execution uses `python3 -I` with an allow-listed environment (port of the reference `process_isolation.py`): `PATH`, `HOME`/`TMPDIR` in the run directory, `WRAPPER_SKIP_DOTENV=true`, per-run `WRAPPER_ENV_FILE`, `MODEL_STATE_DB`, `METRICS_DB`, `LOG_FILE`, registry/Loki/alert disabled or pointed at temp, **fake keys** (`fake-nvidia-k1..kN` etc.), upstream base URLs pointing at the mock, bind `127.0.0.1` on free ports. Required packages are already installed on this host (fastapi 0.136.1, starlette 1.0.0, aiohttp 3.13.5, uvicorn 0.46.0, checked in design).
4. Self-test before use: **Python-vs-Python must give zero diffs**, and a deliberately mutated copy must give a diff that the shrinker minimises. A diff tool that cannot detect a known mutation is not trusted.
5. Goldens recorded from the copy (`make diff-record`) are normalised and committed under `tests/golden/`; L3 then runs without Python in CI. The owner can add captures recorded out-of-band from the live services in the same format; no agent touches live services or credentials.

### 5.4 Comparison levels

L0 status code and header allow-list (case-insensitive: Go canonicalises names; volatile `x-request-id`, `x-process-time`, `date`, `server` normalised). L1 body JSON-semantic equality after id/timestamp normalisers (key order compared only where the matrix fixes it). L2 SSE frame sequence (event name + data JSON). L3 byte-exact equality for native SSE and for bodies the matrix fixes. L4 side effects: requests observed by the mock, `/health` and `/stats` pool state (`in_flight`), metric counters, store contents. Anything not in `tests/diff/allowed_diffs.yaml` (each entry has contract ID + justification + owner-approved reference) fails the run. Output: `report/evidence/diff/<run>/results.json` mapping contract IDs to PASS/FAIL.

### 5.5 Large-scale scenario generator (`tools/scengen`, WP09)

- A scenario is a JSON record: provider, surface, stream flag, auth state (valid / invalid / missing / `x-api-key` / DISABLE_AUTH), env flags (FREE_ONLY, heartbeat, COMPATIBILITY_LAYER 1/2/3, RESPONSES_UPSTREAM_MODE auto/native/chat), key state (zero / 1 / 3 / 10 keys, pre-cooled, model-blocked), upstream mock program (any mode of 5.2 or a multi-step program, per attempt), chunking plan (whole / 1-byte / random / split inside CRLF, UTF-8 and JSON string), fault (none, client abort at byte N, slow reader, upstream RST mid-body, header timeout), body shape (unknown fields, nulls, big ints, unicode, long tool args, size near the limit, malformed JSON), header set (x-stainless, anthropic-beta, hop-by-hop, credentials), reload event (none, rotate, remove key mid-stream, corrupt file, delete file).
- Deterministic from `--seed`: scenario id = hash of canonical JSON; the space is enumerated by pairwise coverage first, then seeded random sampling, filtered by a per-provider/surface validity table; `--shard i/n` partitions it exactly once; output is JSONL.
- Target volume: **1,000,000 distinct scenarios** in-process against the mock (design throughput 2-5k scenarios/s/core, 8 cores -> tens of minutes), and a **20,000 stratified subset** (at least N scenarios per contract ID per surface, always including every WP scenario file) for differential replay against the Python copy.
- Oracles (a scenario is judged by all that apply): O1 differential against Python/golden; O2 invariants: quiescence (`in_flight == 0`, no live lease, goroutines/fds back to baseline, mock connections closed), no fake key in any body or log, native SSE bytes equal the bytes the mock sent (so no synthetic terminal), retries carry identical body and exact model with only Authorization changed, exactly one `WriteHeader`, a pre-first-byte upstream failure is never 200, terminal-matrix compliance per STREAMING-016; O3 metamorphic: re-chunking invariance, upstream key-order permutation does not change outcome class, replay determinism.
- Failures are minimised by a delta-debug shrinker to a replay file under `tests/scenarios/regress/` that becomes a permanent L2 test; results JSONL carries scenario id, contract IDs touched, verdict.

### 5.6 Universal invariants and chaos (run after every scenario, `testkit/inv`)

`AssertQuiescent`: every pool at `in_flight == 0` and no live lease; `wrapper_lease_leaks_total == 0`; goroutine stack snapshot back to baseline within 2 s; fd count back to baseline; mock open connections == closed; secret scanner finds none of the injected fake keys in any response body, header or log line. Chaos: cancel storm (1000 iterations, random cancel point: before acquire, during header wait, mid-stream, during backoff); hot-swap storm (100 reloads while 200 streams run: every retired key's stream completes and releases once); chunk-split replay of every mock mode; SIGTERM mid-stream against a real binary.

### 5.7 archlint rules (`tools/archlint`, go/parser based, WP02; run by `make lint`, failing CI)

| Rule | Check |
|---|---|
| R1 | No Go >= 1.20 APIs: `log/slog`, `maps`, `slices`, `errors.Join`, `context.WithCancelCause`, `context.WithoutCancel`, `context.AfterFunc`, `http.NewResponseController`, `strings.CutPrefix/CutSuffix`, `sync.OnceFunc/OnceValue(s)`, builtin `min`/`max`. (`atomic.Pointer`, `atomic.Int64`, generics are allowed in 1.19.) |
| R2 | No struct tags and no `json.Unmarshal`/`Decoder.Decode` into non-`jsonedit` types in `translate/**`, `proxy`, `svc/**`, `pump`, `httpx`. |
| R3 | `sync.RWMutex` forbidden everywhere. |
| R4 | `WriteHeader(` only in `httpx`, `pump`, `proxy/writeresult.go`. |
| R5 | Literals `[DONE]`, `message_stop`, `response.completed`, `response.failed` only in `translate/msgstream`, `translate/responses`, `svc/nvidia/{messages,responses}`, `svc/nous`, `svc/openrouter` translator files, tests; never in `pump`, `proxy`, `svc/nvidia/native`, `httpx`. |
| R6 | `os.Getenv/LookupEnv/Setenv/Unsetenv/Environ` only in `envfile`, `app`, `cmd/*/main.go`. |
| R7 | `chan` types only in `pump/reader.go`, `regclient`, `modelstore` writer, `app` supervisor, `catalog` single-flight, `testkit`. |
| R8 | Every non-test `.go` file under `internal/` starts with `// Parity: <py file>:<lines> | <IDs>` (or `// Parity: n/a (<reason>)`). |
| R9 | A `*keypool.Lease` result may not be discarded (`_ =`, expression statement). |
| R10 | No import of `_legacy`, blackbox, opencode, coarena; the string `coarena` appears only in waivers, tests and this design. |
| R11 | Layering matrix of section 2.2; `svc/nvidia/*` subpackages do not import each other; services do not import each other. |
| R12 | `keypool.Secret` is converted to `string` only through `Reveal()` and only in `proxy` request building. |

### 5.8 Traceability and the evidence rule

`tools/contractcov` reads the 698 IDs, `go test -json`, scenario results and `testdata/waivers/*.json`; per ID it prints PASS / FAIL / UNCOVERED / WAIVED / EXCLUDED and per WP totals. CI fails on UNCOVERED or FAIL. A waiver needs ID, reason, and an owner-approval reference; it is visible in the gap tracker. "Verified parity" in `G2_GO_AUDIT_GAP_TRACKER.md` is set only from contractcov output backed by an L3 pass.

### 5.9 Rules of engagement for every implementing agent

- Reading allowed: `/root/wrapper` source files (`common/`, `nvidia-python/`, `nous/`, `openrouter/`, `dashboard/`, `model-registry/`, `tests/`, `AGENTS.md`) to transcribe behaviour; never run Python inside `/root/wrapper`.
- Never read `.env`, `.env.*`, `cred/*.db`, `*.log`, `blackbox/`, `opencode/`, `coarena/` (in the reference or in `_legacy/`). Never put credentials, user or project names in outbound requests.
- Go 1.19.8 only (R1). go.mod is frozen after WP00.
- Edit only owned paths (section 6.1) plus `tests/scenarios/<WP>/**` and `testdata/waivers/<WP>.json`; a needed change in another WP's API is raised to the orchestrator as an interface request, never made in place.
- Follow the matrix row and observed Python behaviour; do not "fix" quirks (register in 6.5). A deviation needs an owner-approved waiver.

---


## 6. Work packages

### 6.1 Work package table (ids, owned paths, dependencies)

Owned paths are disjoint across all WPs (machine-checked when this document was generated). In addition, every WP owns `tests/scenarios/<WP>/**` and `testdata/waivers/<WP>.json` (disjoint by construction). `WP02` (testkit, archlint, contractcov) is an implicit dependency of every WP from wave 2 on, and `WP09` of every service/provider WP from wave 5 on; they are listed explicitly where they are not already transitive. WP00 runs alone in wave 0: its "owned paths" are the one-time move of the pre-existing tree, after which the same directories are re-created and owned by the later WPs.

| WP | Wave | Title | Owned paths | depends_on |
|---|---|---|---|---|
| WP00 | 0 | Reset: backup, move legacy tree to _legacy/, prune go.mod, scaffold | `go.mod`<br>`go.sum`<br>`Makefile`<br>`mk/base.mk`<br>`.gitignore`<br>`_legacy/**`<br>(one-time move of every pre-existing path: internal/**, cmd/**, tests/**, deploy/systemd/**, simulation_main.go, fresh_cache/**, README.md.new, root AUDIT_*/HOT_SWAP_*/*_REPORT.md) | - |
| WP01 | 1 | jsonedit (ordered raw JSON object) + sse (push scanner, Translator contract) | `internal/jsonedit/**`<br>`internal/sse/**` | WP00 |
| WP02 | 1 | Test harness core: testkit (mock upstream, isolation, invariants, fault injectors), archlint, contractcov | `internal/testkit/**`<br>`tools/archlint/**`<br>`tools/contractcov/**`<br>`mk/test.mk` | WP00 |
| WP03 | 1 | Runtime shell: envfile (parser, reconcile, EnvView, watcher), app (Run, boot, shutdown, supervisor, build identity), logx | `internal/envfile/**`<br>`internal/app/**`<br>`internal/logx/**` | WP00 |
| WP04 | 1 | keypool (three pool variants, Lease, Scope, Secret) + errclass (taxonomy, Retry-After, anti-bot, cooldown policy) | `internal/keypool/**`<br>`internal/errclass/**` | WP00 |
| WP05 | 1 | metrics: recorder, nvidia SQLite store, JSON snapshot store, summary math, Prometheus text | `internal/metrics/**` | WP00 |
| WP06 | 2 | httpx: router, committed Writer, envelopes, auth, per-IP limiter, size/JSON guards, CORS, request-id, recover, tracker, per-wrapper stack presets | `internal/httpx/**` | WP01 |
| WP07 | 2 | translate/messages: shared Chat<->Anthropic converters, think tags, DSML, thinking signature, orphan repair, error normalisation | `internal/translate/messages/**` | WP01 |
| WP08 | 2 | model core: identity, aliases, call plan, manifests (embedded), catalog ingest/merge, context metadata, sanitisation, local registry | `internal/model/**` | WP01 |
| WP09 | 2 | Differential runner (isolated Python copy + recorded goldens) and large-scale scenario generator | `tools/refcopy/**`<br>`tools/wrapperdiff/**`<br>`tools/scengen/**`<br>`tests/scenarios/_shared/**`<br>`tests/golden/**`<br>`mk/diff.mk` | WP02 |
| WP10 | 3 | pump: byte-exact native relay, translated-stream runner, idle/heartbeat, usage sniffer, abort semantics | `internal/pump/**` | WP01, WP06 |
| WP11 | 3 | translate/msgstream: Chat-SSE->Anthropic-SSE and Anthropic-SSE->Chat-SSE state machines, terminal matrix | `internal/translate/msgstream/**` | WP01, WP07 |
| WP12 | 3 | Responses adapter core (common.compat), COMPATIBILITY_LAYER/RESPONSES_UPSTREAM_MODE decisions, respstore, ctxrecovery | `internal/translate/responses/**`<br>`internal/respstore/**`<br>`internal/ctxrecovery/**` | WP01, WP07 |
| WP13 | 3 | modelstore (SQLite, Python-compatible schema), regclient (central sink), catalog (CachedModelCatalog, builders, context probe) | `internal/modelstore/**`<br>`internal/regclient/**`<br>`internal/catalog/**` | WP08 |
| WP14 | 3 | Unified dashboard service + wrapper scope loader/CLI (embedded original UI) | `internal/svc/dashboardd/**`<br>`internal/scope/**`<br>`cmd/dashboard/**`<br>`cmd/wrapper-scope/**`<br>`web/dashboard/**` | WP03, WP06 |
| WP15 | 3 | OpenRouter management API (loopback-only, separate token, provisioning plumbing) | `internal/svc/openrouter/mgmt/**` | WP06 |
| WP16 | 4 | proxy core: Policy, Core.Do retry engine, Result/Reply, header forwarding, context-recovery loop, native handler constructors, request wrapper; NVIDIA policy | `internal/proxy/**`<br>`internal/svc/nvidia/policy/**` | WP04, WP05, WP06, WP08, WP10, WP12 |
| WP17 | 4 | model-registry service (HTTP surface, internal auth, lazy per-provider load) | `internal/svc/registryd/**`<br>`cmd/model-registry/**` | WP03, WP06, WP08, WP13 |
| WP18 | 4 | catalogapi: /catalog/* routes, FREE_ONLY helpers, MCP SSE transport (shared by openrouter and nous) | `internal/catalogapi/**` | WP06, WP08, WP13 |
| WP19 | 5 | NVIDIA native surfaces: chat, completions, embeddings, ranking, images, native, catch-all, stream guard, alias, context recovery enablement | `internal/svc/nvidia/native/**` | WP16, WP10, WP06, WP09 |
| WP20 | 5 | NVIDIA protocol surfaces: /v1/messages (+count_tokens, thinking), /v1/responses adapter, layer-2 | `internal/svc/nvidia/messages/**`<br>`internal/svc/nvidia/responses/**` | WP16, WP07, WP11, WP12, WP10, WP09 |
| WP21 | 5 | NVIDIA ops: health/ready/version/stats/metrics endpoints, models/capabilities/catalog, verify sweeps, 410 dashboards, alert-history and loki-push tools | `internal/svc/nvidia/ops/**`<br>`internal/ops/**`<br>`cmd/alert-history/**`<br>`cmd/loki-push/**` | WP16, WP05, WP13, WP04, WP09 |
| WP22 | 5 | Nous service: routes, honest tags, OAuth-first + pool retry, translate/native/chat modes, Responses adapter, models/capabilities, metrics, main | `internal/svc/nous/**`<br>`cmd/nous/**` | WP03, WP04, WP05, WP07, WP09, WP11, WP12, WP13, WP16, WP18 |
| WP23 | 5 | OpenRouter service core: routes (no catch-all), native + adapter paths, key pool retry, models/capabilities, metrics, main (mounts mgmt + catalogapi) | `internal/svc/openrouter/*.go`<br>`cmd/openrouter/**` | WP03, WP04, WP05, WP07, WP09, WP11, WP12, WP13, WP15, WP16, WP18 |
| WP24 | 6 | NVIDIA assembly: server wiring, stack, route table, lifespan, tasks, main | `internal/svc/nvidia/*.go`<br>`cmd/nvidia-python/**` | WP03, WP04, WP13, WP16, WP19, WP20, WP21 |
| WP25 | 7 | Deploy, gates, docs, final qualification evidence | `deploy/**`<br>`install.sh`<br>`Dockerfile`<br>`.env.example`<br>`wrappers.json`<br>`scripts/**`<br>`tests/gates/**`<br>`docs/runbook/**`<br>`docs/contract/**`<br>`CONTRACT.md`<br>`README.md`<br>`mk/gates.mk`<br>`mk/deploy.mk` | WP02, WP09, WP14, WP17, WP22, WP23, WP24 |

### 6.2 G1 contract coverage per work package (primary owner of each ID)

Each of the 698 contract IDs appears in exactly one row below or in the exclusion table (6.4). The owner WP must make the ID pass (`TestC_<ID>_*` or a scenario) and is accountable for its gap-tracker row; other WPs may verify the same ID through scenarios (for example the stack-order IDs AUTH-024/029 are implemented by WP06 as presets and re-verified by each service). WP00 and WP09 own no IDs by design (reset and harness); WP09 produces the evidence for all of them.

| WP | # | G1 contract IDs (prefix: ranges) |
|---|---|---|
| WP00 | 0 | enabling WP (no owned IDs) |
| WP01 | 4 | STREAMING 012-013; TRANSLATIONS 053; CONTRACT 018 |
| WP02 | 2 | DEPLOY 007; CONTRACT 051 |
| WP03 | 50 | AUTH 018, 042, 045; KEYPOOL 048; HOT 001-009, 012-016, 023-035, 037-040, 043; LOG 001-004; METRICS 003; DEPLOY 026, 031-032, 036, 043; CONTRACT 002, 036-038 |
| WP04 | 42 | AUTH 039; KEYPOOL 001-018, 032, 035-036, 040, 045-047, 049; HOT 010-011, 018-022, 036, 042; MODEL 058; TRANSLATIONS 047; CONTRACT 011-012, 014-015 |
| WP05 | 5 | METRICS 008-009, 013, 016; CONTRACT 042 |
| WP06 | 51 | AUTH 001-009, 012-013, 016, 021-038, 041, 044; STREAMING 002; RESPONSES 006; METRICS 017-018; DEPLOY 037, 039-041; CONTRACT 022-025, 027-029, 031-033, 041 |
| WP07 | 19 | TRANSLATIONS 007-013, 026-029, 041, 045, 049; STREAMING 054; RESPONSES 050; CONTRACT 026, 045, 053 |
| WP08 | 25 | MODEL 018-020, 023-026, 028-031, 037, 040, 045, 051-052, 054-055, 059; RESPONSES 035-039; CONTRACT 010 |
| WP09 | 0 | enabling WP (no owned IDs) |
| WP10 | 15 | STREAMING 001, 003-006, 009, 014-015, 038-041, 052; CONTRACT 020-021 |
| WP11 | 14 | TRANSLATIONS 014-016, 030; STREAMING 016-018, 042-044, 050; CONTRACT 016-017, 019 |
| WP12 | 29 | TRANSLATIONS 001-006, 017-019, 036, 052; STREAMING 019-020, 033; RESPONSES 001-005, 007, 012, 026-028, 031, 048; CONTRACT 009, 035, 039 |
| WP13 | 19 | MODEL 032, 034, 036, 039, 041-043, 046, 048-050, 053, 056-057, 062; RESPONSES 034, 040, 047; CONTRACT 043 |
| WP14 | 42 | DASHBOARD 001-033, 035-036; DEPLOY 001-005, 055; CONTRACT 001 |
| WP15 | 6 | AUTH 014; OPENROUTER 007, 043-045; CONTRACT 030 |
| WP16 | 35 | AUTH 019-020, 040; KEYPOOL 019-023, 025-026, 029-030, 050; HOT 017; NVIDIA 015-016, 025-027, 030-032; TRANSLATIONS 048; STREAMING 010-011, 034; RESPONSES 029-030; MODEL 044, 047; CONTRACT 008, 013, 034, 044, 047 |
| WP17 | 27 | AUTH 017; MODEL 001-017, 021-022, 027, 033, 035, 038, 063; DEPLOY 030, 056 |
| WP18 | 6 | AUTH 015; NOUS 052; OPENROUTER 046-047; MODEL 061; CONTRACT 048 |
| WP19 | 23 | KEYPOOL 024, 027; NVIDIA 014, 017-018, 033, 036-040, 046-047; TRANSLATIONS 046, 050; STREAMING 045-047, 049, 055; RESPONSES 032-033; CONTRACT 005 |
| WP20 | 55 | KEYPOOL 028; NVIDIA 019-024, 028-029, 034-035, 045; TRANSLATIONS 020-025, 031-035, 037-038; STREAMING 021-027, 035; RESPONSES 008-011, 013-025, 042-043, 049; CONTRACT 046, 055 |
| WP21 | 33 | KEYPOOL 031, 033-034; NVIDIA 008-013, 041-044; STREAMING 048; RESPONSES 041; METRICS 001-002, 004-007, 010; ALERT 001-004; LOKI 001-003; OPS 001; DEPLOY 038; CONTRACT 006, 056 |
| WP22 | 72 | KEYPOOL 041-044; NOUS 001-051, 053; STREAMING 007, 028-030, 036, 051; TRANSLATIONS 040, 044; RESPONSES 044, 046; METRICS 014-015; AUTH 010-011; DEPLOY 028; CONTRACT 040 |
| WP23 | 59 | KEYPOOL 037-039; OPENROUTER 001-006, 008-042, 048-050; STREAMING 008, 031-032, 037, 056; TRANSLATIONS 039, 042-043; RESPONSES 045; METRICS 011-012; DEPLOY 029 |
| WP24 | 12 | NVIDIA 001-007, 048-050; DEPLOY 027; CONTRACT 004 |
| WP25 | 44 | KEYPOOL 052; HOT 041; DEPLOY 006, 008-020, 022-025, 033-035, 042, 044-050, 052, 054, 057-060; CONTRACT 003, 007, 049-050, 052, 054, 057 |

Totals: 689 IDs assigned to WPs + 9 explicitly excluded = 698 = 698.

### 6.3 Coverage of the 13 G1 areas

| # | Area | Prefixes | IDs | WPs that own IDs in the area | Excluded IDs |
|---|---|---|---|---|---|
| 1 | auth-guard-middleware | AUTH | 45 | WP03, WP04, WP06, WP15, WP16, WP17, WP18, WP22 | AUTH-043 |
| 2 | keypool-retry-cooldown | KEYPOOL | 52 | WP03, WP04, WP16, WP19, WP20, WP21, WP22, WP23, WP25 | KEYPOOL-051 |
| 3 | hot-swap-env-reload | HOT | 43 | WP03, WP04, WP16, WP25 | - |
| 4 | nvidia-endpoints | NVIDIA | 50 | WP16, WP19, WP20, WP21, WP24 | - |
| 5 | nous-endpoints | NOUS | 53 | WP18, WP22 | - |
| 6 | openrouter-endpoints | OPENROUTER | 50 | WP15, WP18, WP23 | - |
| 7 | translations | TRANSLATIONS | 53 | WP01, WP04, WP07, WP11, WP12, WP16, WP19, WP20, WP22, WP23 | TRANSLATIONS-051 |
| 8 | streaming-sse | STREAMING | 56 | WP01, WP06, WP07, WP10, WP11, WP12, WP16, WP19, WP20, WP21, WP22, WP23 | STREAMING-053 |
| 9 | responses-store-context | RESPONSES | 50 | WP06, WP07, WP08, WP12, WP13, WP16, WP19, WP20, WP21, WP22, WP23 | - |
| 10 | model-registry-identity | MODEL | 63 | WP04, WP08, WP13, WP16, WP17, WP18 | MODEL-060 |
| 11 | dashboard-metrics-ops | DASHBOARD, METRICS, LOG, ALERT, LOKI, OPS | 66 | WP03, WP05, WP06, WP14, WP21, WP22, WP23 | DASHBOARD-034 |
| 12 | deploy-lifecycle | DEPLOY | 60 | WP02, WP03, WP06, WP14, WP17, WP21, WP22, WP23, WP24, WP25 | DEPLOY-021, DEPLOY-051, DEPLOY-053 |
| 13 | contract-doc-nfr | CONTRACT | 57 | WP01, WP02, WP03, WP04, WP05, WP06, WP07, WP08, WP10, WP11, WP12, WP13, WP14, WP15, WP16, WP18, WP19, WP20, WP21, WP22, WP24, WP25 | - |

### 6.4 Contracts explicitly excluded, and partial waivers

Excluded (informational, or tooling that is not product behaviour):

| ID | Reason |
|---|---|
| AUTH-043 | Reference BaseWrapper auth/limit middleware is not used at runtime (informational). A negative archlint rule forbids reviving it. |
| KEYPOOL-051 | base_wrapper.KeyPool reference implementation is not used by production wrappers (informational). |
| STREAMING-053 | Dead / test-only streaming code, explicitly "must NOT be treated as contract". |
| TRANSLATIONS-051 | Orphan/unused modules and legacy paths that must not be accidentally revived (informational). |
| DASHBOARD-034 | bridge_html legacy per-wrapper dashboard rewriter; per-wrapper dashboards are 410 (NVIDIA-008/CONTRACT-006). |
| DEPLOY-021 | start_wrappers.py development supervisor; superseded by systemd units and Makefile targets. |
| DEPLOY-051 | GitHub Actions workflow file; replaced by `make gates` (WP25). The gate semantics (DEPLOY-044) are covered. |
| DEPLOY-053 | Report publisher guards for the Python tooling; not product behaviour. Go gate reports follow DEPLOY-059. |
| MODEL-060 | Agent registry (advisory client detection) is not wired into active paths in the original. |

Owner-decision waivers on contracts that stay in scope (recorded in `testdata/waivers/<WP>.json`, visible in contractcov):

| ID | Waiver | WP |
|---|---|---|
| DASHBOARD-036 | Coarena entry and Coarena card removed (owner decision: excluded forever); active-set rules for model-registry and production-flagged wrappers are kept. | WP14 |
| DASHBOARD-019 | blackbox/opencode shown only as pending cards from `wrappers.json`; no probes, no code. | WP14 |
| DASHBOARD-005 | `index.html` is embedded and served from memory instead of re-read from disk (update requires redeploy). | WP14 |
| HOT-023 | Apply hook is synchronous before the generation is published (stricter than the Python fire-and-forget; observably indistinguishable). | WP03 |
| HOT-007 / CONTRACT-037 | Ownership reconcile is implemented on an immutable env overlay instead of mutating `os.environ`; same observable behaviour (next-request rotation). | WP03 |
| HOT-025 / HOT-026 | Debounce and event filtering follow the contract; any difference between watchdog and polling modes (for example comment-only edits) is kept as in the original. | WP03 |

### 6.5 Keep-vs-improve register (quirks a drop-in must reproduce; nobody "fixes" these)

Rows cited are the authority. The owning WP re-reads the row and the Python code before encoding the behaviour, and the differential runner will catch a "fix".

| Behaviour | Rows | Decision | WP |
|---|---|---|---|
| NVIDIA cools a key only on 429; other failures rotate by exclusion only | KEYPOOL-015..017, 052 | keep | WP04/WP16 |
| NVIDIA exhaustion body is 429 + `Retry-After: 30` literal, zero-key included | KEYPOOL-021 | keep | WP16 |
| Nous vs OpenRouter auth-failure cooldowns differ; OpenRouter/Nous have no pacing queue | KEYPOOL-035, 040, 052 | keep | WP04 |
| DISABLE_AUTH value parsing and evaluation time differ per wrapper | AUTH-005, CONTRACT-032 | keep | WP06 |
| Boot key scan and reload key scan differ (min length, digit-only suffix) | KEYPOOL-004, HOT-011 | keep | WP04 |
| Nous /v1/embeddings is a native passthrough, not 501 (contract text stale) | NOUS-019, CONTRACT-005 | follow code | WP22 |
| Three different Responses SSE frame formats (NVIDIA data-only with sequence_number, Nous, OpenRouter) | TRANSLATIONS-052, STREAMING-029 | keep | WP12/WP20/WP22/WP23 |
| OpenRouter heartbeat on every idle tick with no frame-boundary check; NVIDIA heartbeat boundary-only | STREAMING-005..008 | keep | WP10/WP23 |
| OpenRouter exhaustion coerces 5xx/timeouts to 429 with KEY_EXHAUSTED_RETRY_AFTER | KEYPOOL-038, OPENROUTER-017 | keep | WP23 |
| Registry `GET /internal/status`: 422-before-401 quirk; auth before body parsing on internal POSTs | MODEL-010 | keep | WP17 |
| Synchronous apply before generation publish; overlay env instead of os.environ | HOT-023, HOT-007 | improve, unobservable | WP03 |
| Embedded dashboard HTML instead of disk re-read | DASHBOARD-005 | improve (documented) | WP14 |
| Coarena removed; blackbox/opencode metadata only | DASHBOARD-036, CONTRACT-001 | owner decision | WP14/WP25 |

### 6.6 Per-WP required tests and done-criteria

Baseline done-criteria for every WP (not repeated below): `go build`, `go vet`, `go test -race` green for owned packages under go1.19.8; `make lint` (archlint R1-R12) clean; every owned ID has a `TestC_<ID>_*` test or scenario that contractcov reports PASS (or an owner-approved waiver); scenario files in `tests/scenarios/<WP>/`; every non-test file has its `Parity:` header; no goroutine, fd, lease or secret leak after any test (`AssertQuiescent`); owned paths only; Parity/contract evidence appended to `report/evidence/diff/` where L3 applies.

| WP | Required tests | Done-criteria (in addition to baseline) |
|---|---|---|
| WP00 Reset | `go build ./...` and `go vet ./...` on the empty scaffold with go1.19.8; `GOFLAGS=-mod=mod GOPROXY=off go mod tidy` succeeds (proves the offline module cache holds fsnotify v1.7.0, go-sqlite3 v1.14.22, golang.org/x/sys v0.20.0); `go list ./...` ignores `_legacy/`; tarball sha256 recorded. | Tarball `/root/project/wrappers-go-legacy-20261201.tar.gz` exists outside the module tree and its sha256 is written to `docs/architecture/legacy-backup.sha256`; `_legacy/` holds the old tree untouched; go.mod requires only fsnotify, go-sqlite3 (+ indirect x/sys) and has no `replace`; empty package skeleton directories exist for every package in section 2; `Makefile` has `build vet test race lint` targets and `-include mk/*.mk`; go.mod is FROZEN afterwards (any dependency change needs owner approval). |
| WP01 jsonedit (ordered raw JSON object) + sse (push scanner | jsonedit: byte-exact round trip of values (big ints, `1.0`, `1e5`, nulls, unicode, escaped `/`, unknown nested fields), duplicate-key rule = Python `json.loads` (last value wins, first position), insertion order, non-object top level -> `ErrNotObject`, encoder profiles (Starlette compact UTF-8; Python `json.dumps` default separators + `ensure_ascii`), `SetEscapeHTML(false)`; fuzz `Parse`. sse: property test (any chunking of any corpus yields the same frames; concatenated `Frame.Raw` equals the input), LF/CRLF/CR/mixed, comments, id/retry, multi-line data, unterminated tail via `Flush`, 200k frames (never dropped), frame-size ceiling returns an error (never silent drop); fuzz `Feed`. | Public API frozen as in section 2.2; zero goroutines and zero channels in either package (archlint); every non-test file carries a `Parity:` header; `Translator` interface and `Frame`/`Boundary` types published for WP10/WP11/WP12. |
| WP02 Test harness core | testkit self-tests: every mock mode of section 5.2 emits exact bytes under every chunking plan; request recorder captures raw bodies; `inv.AssertQuiescent` fails on a deliberately leaked lease/goroutine/connection; secret scanner finds an injected fake key in a response and in a log line; subprocess launcher boots a trivial dummy binary on a random port with temp state. archlint: one failing fixture per rule. contractcov: unit tests against a fixture matrix and fixture `go test -json`. | `make lint`, `make race`, `make contract-report` work; contractcov reads `report/evidence/g1_g2_raw.json` (698 IDs), `testdata/waivers/*.json` and `go test -json`, prints per-ID PASS/FAIL/UNCOVERED/WAIVED per WP and exits non-zero on UNCOVERED or FAIL; archlint rules R1-R12 of section 5.7 are enforced in `make lint`; the mock upstream is a Go port of the mode inventory of the reference `mock_upstream.py` (read-only reading, never executed). |
| WP03 Runtime shell | Env grammar vectors from HOT-005; ownership reconcile table (HOT-007 incl. foreign-changed variable untouched, first reload overrides OS values, OS-only credentials ignored); missing file = valid empty snapshot; corrupt keeps last-known-good then auto-recovers; generation counting; apply failure leaves generation unchanged; debounce coalescing (events during the wait merge); fsnotify path and forced polling path; reload bound < 5 s; Stop idempotent and joins goroutines; Snapshot atomicity under `-race` with 64 readers and a 200-reload storm; `app.Run` integration with a dummy handler: SIGTERM with an open slow stream completes the stream, exit code 0, process alive until drain ends; drain-timeout cancels base context and still returns 0/1 per contract; supervisor goroutines joined; WRAPPER_SKIP_DOTENV exact-vs-truthy; plain/JSON log golden; `Secret` masking in fmt/JSON. | `envfile.Current()` is the only way for non-boot code to read env (archlint R6); `os.Setenv/Unsetenv` appear nowhere; `app.Run` is the only caller of `os.Exit` input path; build identity (`git_commit`, `git_dirty`, `source_root`, ldflags + `runtime/<name>.commit` marker) exposed as `app.Build()`; HOT-023 waiver (`testdata/waivers/WP03.json`) records synchronous apply and overlay-instead-of-os.environ as owner-visible equivalences. |
| WP04 keypool (three pool variants | Concurrency: 10 000 concurrent Acquire/Release under `-race` -> `total_requests == acquires`, `in_flight == 0`; Lease double Release is one decrement; floor at 0; retired-entry release leaves pool total untouched (HOT-021); `Scope.ReleaseAll` releases leaked leases and counts them; Sync add/remove/reorder keeps state by api_key, relabels `key{i+1}`, empty list valid, identical list returns false; exclusion by api_key survives reorder; NVIDIA guards a..g of KEYPOOL-006 (returns `waitedMs`), pacing (80% admit interval), FIFO rank, saturation shed, max wait, abort; cancelled waiter leaves no ticket and no held lock; least-effective-load + round-robin tie-break index arithmetic (KEYPOOL-011); OpenRouter/Nous hard-RPM immediate exhaustion; cooldown duration tables per provider/class; anti-bot never cools; Retry-After int/date/default vectors; boot-vs-reload `Scan` specs (NOUS_API_KEY first, min-length variants, digit-only suffix); `fmt %v/%+v/%#v/json` of every exported type never reveals key material beyond the 6-char prefix. | Single `sync.Mutex` per pool (no RWMutex, archlint R3); `Acquire` returns `*Lease` (no release func exists); Stats DTO contains labels and prefix only; errclass tables carry a checksum comment naming the matrix rows they were authored from. |
| WP05 metrics | Summary math goldens (nearest-rank p95/p99, cache_hit_pct, windows 1m..30d, unknown window -> 24h, req_per_*); SQLite DDL golden vs METRICS-009 + `ADD COLUMN` migration of a fixture DB built from the recorded DDL (never from the real `*.db`); commit cadence 30 s / 50 writes with fake clock; 30-day prune; JSON snapshot round trip with atomic tmp+rename; 500-row ring; `record_tokens` does not recount requests; Prometheus text golden per wrapper (names, HELP/TYPE order, content type); concurrent Record under `-race`; writer goroutine never blocks a request (full queue drops and counts). | Three backends behind one `Recorder` API (nvidia SQLite, nous JSON, openrouter JSON) selected by profile value, not by interface hierarchy; no prometheus client library; one flusher goroutine per store owned by `app.Supervisor`. |
| WP06 httpx | Table tests per AUTH row (header casing, `bearer ` handling, raw token without scheme, non-ASCII token, empty token, DISABLE_AUTH any-nonempty vs truthy set per wrapper, REQUIRE_AUTH=false, 503/401 envelopes with nous key order, NVIDIA unknown-path 404 masking before auth, public-path matrices with exact match + method gating, OPTIONS bypass); stack-order matrix per wrapper (401 vs 413 vs 400 vs 429 ordering, AUTH-024/029); limiter with fake clock (60 s sliding window, rejected not recorded, spoofed X-Forwarded-For ignored, <=0 disables, bounded map); size limiter (declared, counted, chunked, disconnect); JSON guard replay; CORS preflight (1000-request run); Starlette 404/405 shapes + `Allow`; no HEAD, no trailing-slash redirect; `Writer`: WriteHeader exactly once, `Committed()` flips only on first byte, `Fail` illegal after commit; `Recover` re-panics `http.ErrAbortHandler`, turns other panics into the surface 500 envelope; `Tracker` drain accounting; 200 concurrent requests under `-race`. | Per-wrapper presets `NvidiaStack`, `OpenRouterStack`, `NousRoutePolicy` encode AUTH-029 as data; BEARER_TOKEN read per request through `envfile.Current()`; `Principal(req)` derives the response-store principal (AUTH-021/RESPONSES-006); no gin, no third-party router. |
| WP07 translate/messages | Golden pairs transcribed (not executed) from the reference tests named in the matrix rows: system/developer handling, role merge, tool_result/tool_use ids, multimodal blocks, tools/tool_choice, max_tokens default, dropped fields, strip_cache_control; ThinkTagStreamFilter fed split at every byte offset equals single-shot (property); DSML leakage; thinking signature constant; orphan tool repair; normalize_upstream_error status table (404 text, non-JSON, 2000-char cap); unknown-field boundary tests (dropped only where the matrix says so); input never mutated; fuzz: translators never panic on arbitrary JSON. | Pure functions over `jsonedit` values, no I/O, no goroutines; exported API documented with the matrix row each function implements; NVIDIA-specific `anthropic_compat` conversions stay OUT of this package (WP20). |
| WP08 model core | Resolve/call-plan tables (exact concrete id for an uncatalogued model, alias scope precedence, case-insensitive alias key, last-write-wins, never `model_substitution`/`provider_substitution`); manifest-derived protocol/adapter table for nvidia/nous/openrouter (coarena/blackbox/opencode manifests are not embedded); snapshot stability across catalog refresh; catalog limits and capability extraction only from provider-declared facts; context-limit extraction never from names/rounded labels; expiry/stale computation; endpoint-vs-published-vs-empirical precedence; `sanitize_error_detail` redaction vectors; account-scope fingerprinting; concurrent resolve/ingest under `-race` with a fake `Persister`. | `model.Local` is copy-on-write (`atomic.Pointer` snapshot, writes under one `sync.Mutex`, no RWMutex); the only interface is `Persister`; manifests embedded with `go:embed` from copies authored in-repo. |
| WP09 Differential runner (isolated Python copy + recorded goldens) and large-scale scenario generator | Self-tests that need no Go service: refcopy produces an allow-list copy and its post-copy denylist scan fails when a planted `.env`/`x.db`/`x.log`/`coarena/` file is present; the runner refuses any cwd or path that resolves under `/root/wrapper`; **Python-vs-Python run yields zero diffs**; a deliberately mutated Python copy yields a diff and the shrinker minimises it; scengen determinism (same seed -> byte-identical JSONL), constraint filter (no invalid provider/surface combos), stratification (>= N scenarios per contract ID), shard partition covers the space exactly once; golden record/replay round trip. | `make diff-ref-selftest`, `make diff-record`, `make diff-go`, `make scen-gen SEED=.. N=..`, `make scen-run SHARD=i/n` documented; results written to `report/evidence/diff/<run>/results.json` mapping contract IDs to PASS/FAIL; allowed diffs live in `tests/diff/allowed_diffs.yaml` with ID + justification (owned by WP09, edited only via owner-approved PR); see section 5 for rules. |
| WP10 pump | Native relay byte equality for every comment/CRLF/id/retry/multi-line/unknown-event/unterminated `[DONE]`/literal `[DONE]`-in-JSON fixture split at every byte offset and at 1/7/whole chunking; nofinish/noterminator/midstream_error: output equals upstream bytes, nothing appended; upstream mid-body failure aborts the connection (client sees a truncated chunked body, no terminator) and the lease is released once; heartbeat only at a frame boundary (never inside a frame or CRLF pair) with a fake timer; read retained across idle ticks (late chunk delivered); client disconnect before header write, at first write, mid-stream, during idle read -> goroutines and in_flight back to baseline; child-before-parent close order; usage sniffer across chunk splits and residual frame; translated runner with a stub `Translator`: `Frame`/`EOF`/`Fail` invoked exactly once, `stop` halts reading; 5000 concurrent streams with random aborts under `-race`. | Exactly one reader goroutine per stream, owned by the pump and always joined; no `[DONE]`/`message_stop`/`response.completed` literal in this package (archlint R5); the only `panic` is `http.ErrAbortHandler` on native mid-body failure; the pump never imports `proxy`. |
| WP11 translate/msgstream | Golden event sequences (reasoning-only, thinking+text+parallel tools, usage-less, usage-after-finish, duplicate finish, post-finish chunks, DSML chunks dropped, empty stream, tool args split across chunks, error frame vs EOF vs transport failure); property: output invariant under random upstream chunk splits; table test of the STREAMING-016 `[DONE]` matrix (exactly one `[DONE]` only where listed, never after error, none on Anthropic or Nous translated); Style flags `Nvidia/Nous/OpenRouter` variants; Anthropic error-event wire shape and type mapping (STREAMING-044); fuzz no-panic; 1 MB benchmark. | Implements `sse.Translator` (`Frame`, `EOF`, `Fail`); per-wrapper stream translators in WP20/WP22/WP23 compose these, they do not re-implement terminal rules. |
| WP12 Responses adapter core (common.compat) | `FallbackAllowed` truth table (404/405/501 qualifying only; 400/401/403/408/409/429/5xx/malformed stream never); `previous_response_not_found` 400 before any upstream request; Chat-SSE->Responses-SSE order/ids/usage, failure -> `response.failed` then exactly one `[DONE]`, never fabricated success; Style table for the three per-wrapper frame formats; store: TTL strictly `>`, FIFO eviction with 200 entries / 32 MiB, oversized rejection, deep-copy immutability both ways, tenant isolation (foreign principal == unknown id), `[]` vs missing, MAX_ENTRIES=2 sequence one,two,one,three, 100 writers/readers under `-race`; persistence only on completed turn and before `response.completed`; context-limit pattern/number-syntax table, recovery decision table, payload never mutated; layer-3 auto-discovery probe against the mock. | Store is process-global in memory, key `principal+"\x00"+id` (no SQLite); env names read once at boot, non-numeric -> startup error; ctxrecovery is pure (the retry loop lives in WP16). |
| WP13 modelstore (SQLite | Schema DDL golden vs MODEL-039 (tables, columns, meta v4, schema v2, WAL); refuse newer schema; reopen persistence; fixture DB created from the recorded DDL opens and round-trips both ways; write throttle; single writer goroutine under concurrent writes (`-race`); regclient: bounded queue (default 1000, drop-newest, counted), breaker (3 failures / 30 s cooldown, half-open), one worker, `Close(ctx)` drains within MODEL_REGISTRY_DRAIN_TIMEOUT_SEC and counts leftovers, never blocks the caller, send-after-close cannot panic; catalog: single-flight (N callers, one fetch), SWR, last-good retained on failure, empty catalog handling, unknown upstream fields preserved in list output, FREE_ONLY filter, limit aliases, alias entries and routing metadata in discovery lists; context probe disabled by default; registry outage never delays inference. | The wrapper reads profiles locally from its own `MODEL_STATE_DB`; `regclient` is write-only (POST /internal/catalog, /internal/observations); background goroutines started via `app.Supervisor`. |
| WP14 Unified dashboard service + wrapper scope loader/CLI (embedded original UI) | Fake wrapper backends (httptest) + `wrappers.json` variants: invalid name/empty/missing -> 503 `{"detail":"Authoritative wrapper scope is unavailable"}`; status filtering and (port,name) ordering; pending cards never probed; exact 22-field status object; readiness/status derivation; key_summary openrouter quirk; FREE_ONLY block; `public_json` redaction/bounding; credential forwarding limited to Authorization/X-API-Key with scope hash; per-scope 5 s cache with fake clock and hand-rolled single-flight (N concurrent -> one probe set, probe I/O outside the mutex); wrappers.json edit invalidates cache; `/api/status/stream` SSE; proxy gating order/codes (404/409/410/405), exact GET-only allowlist, query-credential stripping, 4 forwarded headers, slot limits 503/502, SSE passthrough cleanup on disconnect; scope loader fail-closed + CLI formats/exit codes; embedded `index.html` sha256 golden and a test that it is not the placeholder; `-race`. | `index.html` is copied once from the reference dashboard directory (reading allowed) with ONLY coarena card/entries removed (owner decision, DASHBOARD-036 waiver in `testdata/waivers/WP14.json`), embedded with `go:embed`, and served from memory (documented deviation from DASHBOARD-005 disk re-read: restart or redeploy updates the page); wrappers.json is the sole scope source; no import of any inference package. |
| WP15 OpenRouter management API (loopback-only | Loopback-only 403, then separate token (OPENROUTER_MANAGEMENT_TOKEN, MANAGEMENT_TOKEN, BEARER_TOKEN order per matrix) never failing open and ignoring DISABLE_AUTH; 503 when unconfigured; list/create/get/update/delete/usage mapping and `keys/rotate` against a fake Provisioning API (recorded requests); error mapping; `-race`. | `mgmt.Mount(r *httpx.Router, d mgmt.Deps)` exported with the signature fixed in section 2.9 so WP23 can wire it. |
| WP16 proxy core | httptest/mock upstream: rotation keeps byte-identical body and exact model, only Authorization differs; 401/402/403/404-account/408/5xx/429 rotate, 400/422/409/410 do not; last attempt returns the upstream status; NVIDIA exhaustion 429 + Retry-After 30 (incl. zero-key), 504 `UPSTREAM_WALLCLOCK`, per-attempt header deadline, transport error counts as an attempt; dead-model fast-fail (R-DEAD1) and synthesized 404 (R-DEAD3); `ReturnEarly`; ctx cancel during acquire / header wait / backoff leaves `in_flight == 0` (1000 random cancel points, `-race`, goroutine baseline); 1000 concurrent requests; forwarded-header golden (x-stainless, anthropic-beta, never authorization/x-api-key/hop-by-hop/host/content-length); response header filter; one-shot context recovery bound and payload never mutated; `writeResult`: upstream 429/502 before first byte is that status (never 200); native passthrough preserves unknown fields/nulls/big ints/key order; `Wrap`: panic before response -> JSON 500 and zero leaks, panic after commit aborts, lease leak counted and failing strict mode. | `Do` returns exactly one of `*Result` or `*Reply`; `Result.Close` is the single owner of body + cancel + lease (idempotent); `writeResult` is the only `WriteHeader` site outside `httpx`/`pump` (archlint R4); Policy is plain data with a short, reviewed list of func fields; `internal/svc/nvidia/policy` exposes `Settings`, `Policy()`, dead-model state and exhaustion bodies for WP19-WP24. |
| WP17 model-registry service (HTTP surface | Endpoint-by-endpoint contract tests with exact JSON key sets and validation order; 503 when MODEL_REGISTRY_ADMIN_TOKEN empty (even with a header), 401, `Authorization` only (x-api-key ignored), `Bearer ` and raw token accepted, non-ASCII token 401, auth before body parsing, 422-before-401 quirk on `GET /internal/status`, provider-name and scope_chain validation, 413 cap, framework 404/405 envelope, lazy provider load without blocking other requests, additive catalog persistence across restart on a temp registry-state.db, fixture DB from recorded MODEL-039 DDL, observation throttle/sanitisation; subprocess boot test; SIGTERM closes DB after drain. | The old unauthenticated `/v1/outcomes` is gone; self-loads `model-registry/.env` without overriding existing env (MODEL-002); shutdown follows DEPLOY-030. |
| WP18 catalogapi | Route availability (404 when the catalog repository is absent), FREE_ONLY filtering helpers table, MCP SSE handshake (scenario of the reference `mcp_handshake.py` re-expressed as a Go test) and 503 "MCP not available", MCP auth per wrapper (AUTH-015), `-race`. | `catalogapi.Mount(r, d)` and `catalogapi.FreeOnly(...)` exported for WP22/WP23; MCP and `/catalog/*` are LOW priority and cuttable per owner answer Q6 without blocking other WPs (mount becomes a no-op). |
| WP19 NVIDIA native surfaces | Scenario-driven against the mock NIM and the isolated Python copy: byte-exact native SSE, `stream_options` only when telemetry env is truthy, embeddings/ranking/images/native/catch-all semantics (`_proxy_post`), non-chat stream guard, alias resolution (sonnet/haiku/opus) without substitution, deprecated-model 410 opt-in, error normalisation on non-chat surfaces, `Accept` gating, stream result diagnostic headers, wire-level pre-first-byte statuses, context recovery enablement per surface, MODEL_MAX_TOKENS_CAPS; goroutine/in_flight baseline after every scenario. | `native.Mount(r, d *proxy.Deps)` exported; handlers compile against `proxy` only (no import of `messages`, `responses`, `ops`). |
| WP20 NVIDIA protocol surfaces | Validation order and exact error JSON for /v1/messages; request translation vectors (system, roles, content blocks, tools, tool_choice, extensions); thinking/output_config -> NIM controls incl. Nemotron effort rule; stream lifecycle order, block management, stop_reason, usage in message_delta, empty-stream handling, error terminals vs abort; count_tokens estimator vectors; Responses adapter input conversion, data-only SSE with `sequence_number`, history replay with tool calls, instructions re-prepended, `previous_response_id` known/unknown/foreign, `response.failed` terminal with `[DONE]` last, persistence only for completed turns; layer-2 chain (Responses -> Chat -> Anthropic upstream); native-first Responses with fallback only on 404/405/501-class; differential vs Python for every mock mode; SDK-parse fixtures. | `messages.Mount` and `responses.Mount` exported; NVIDIA Responses SSE frame format kept distinct from Nous/OpenRouter (TRANSLATIONS-052). |
| WP21 NVIDIA ops | Black-box payload shapes for /health /ready /version /stats /metrics /metrics/* /events against golden payloads (probe-critical fields, `pid`, `model_registry`, `live_keys`, build identity); 410 dashboard routes; /v1/models, /v1/models/{id}, /v1/engines, /api/tags, /props, /v1/capabilities(+params), /v1/nim/metadata; model discovery sweep and background catalog refresh as supervised tasks with ctx cancellation; admin heal-in-flight and metrics reset; telemetry routes unauthenticated, mutating routes protected; SQLite metrics round trip with Python-created fixture schema; events JSONL hook; alert classification precedence/dedupe/file format; loki payload format, retry/drop, auth-disable, daemon/once modes; no key material in any admin body (secret scanner). | `ops.Mount(r, d)` exported; alert/loki are LOW priority (cuttable per Q6) but the code compiles into the nvidia unit tooling only. |
| WP22 Nous service | Per-route auth coverage/ordering (AUTH-010) and HTTPException envelopes (AUTH-011) incl. 413/400 before 401; tags: absent -> honest default injected, caller tags preserved exactly (empty/null/invalid too), NOUS_REQUEST_TAGS override parsing, none on count_tokens, body otherwise byte-equal; native chat/messages/responses/completions/embeddings (passthrough, not 501) / count_tokens; OAuth AUTH_PATH token first then static pool with jittered backoff, aggregate failure message, last status, zero-key default; translate-mode Messages stream through the dict-based state machine (no `[DONE]`, heartbeat only on translated streams); Responses fallback and store; FREE_ONLY across endpoints; catalog-empty curated list; /health /healthz /ready /version; no `/stats` route; exactly-once cleanup for the seven stream modes incl. a cancelled scope; 100 concurrent requests -> `in_flight == 0`; SIGTERM with open stream; differential vs Python per route. | `cmd/nous` boots through `app.Run`; Nous divergences from NVIDIA/OpenRouter are explicit in `policy.go` (cooldown classes, 65 s auth cooldown, embeddings native, hard-coded drain window) and listed in the keep-vs-improve register. |
| WP23 OpenRouter service core | Route inventory with no catch-all (unknown POST -> 404 after auth); wrapper injects no routing metadata; native passthrough for chat/completions/responses/messages/count_tokens/embeddings/images/model endpoints; native-first Responses with Chat-adapter fallback only on confirmed unsupported route; opt-in translate-mode Messages; heartbeat on EVERY idle tick (no boundary check); exhaustion envelope (5xx/timeouts coerced to 429 + KEY_EXHAUSTED_RETRY_AFTER per matrix) ; key-scoped vs model-scoped 429 blocks and `total_429s`; 300 s auth cooldown; immediate exhaustion at hard RPM; /v1/models pagination/ordering/filtering; /health /ready /metrics and /metrics/prom identical; hot key swap; FREE_ONLY; bounded response store; management API and catalog/MCP mounted and reachable; differential vs Python per route; graceful drain. | `cmd/openrouter` boots through `app.Run`; management API mounted only on loopback-bound requests per OPENROUTER-007. |
| WP24 NVIDIA assembly | Endpoint inventory test (every route and method of NVIDIA-007 gives its documented status incl. 410s and 404 masking before auth); middleware order and per-IP limit before auth; CORS; hot-swap e2e (11 scenarios of the DEPLOY-048 table, process PID unchanged, key removed mid-stream completes, next request uses new key); startup validation and lifespan order; SIGTERM with open native and translated streams; all WP19-WP21 scenario directories run against the assembled binary; `AssertQuiescent` after every scenario. | `cmd/nvidia-python` binary built; NVIDIA pool apply hook wired to `envfile.Service`; all tasks (verify sweep, catalog refresh, heal-in-flight ticker, metrics flusher) run under `app.Supervisor`. |
| WP25 Deploy | Unit rendering and lint of the five systemd units (names, ports, `TimeoutStopSec` 120 for wrappers and registry, 15 for the dashboard (DEPLOY-008..010), `Restart` policies, EnvironmentFile, `ExecStartPre` commit marker); install.sh argument parsing, exit codes, `--status`, dependency transaction, `.env` bootstrap, restart-all-then-report against stub `systemctl` on a throwaway root; `check_service_ready` contract; gate runner executes the nine DEPLOY-044 gates in order, fail-fast, with isolated env and port allocation; soak thresholds (DEPLOY-049: nine payload modes, 15 s, concurrency 6, RSS growth, p95 ratio, `in_flight == 0` at end); 30-minute soak with random client aborts and key hot swaps; boot all five binaries against the mock and run the 1M-scenario Go-only run plus the 20k-scenario differential subset; `tools/contractcov` proves every one of the 698 IDs is PASS, WAIVED (owner-approved) or EXCLUDED. | `make gates` green; `report/evidence/diff/<run>/results.json` shows zero unexplained diffs; G2_GO_AUDIT_GAP_TRACKER.md updated from contractcov output (only then is a contract "verified parity"); `_legacy/` removed only after the final differential run passes and the owner confirms; keep-vs-improve register published at `docs/contract/KEEP_VS_IMPROVE.md`; coarena absent from every artifact. |

### 6.7 Execution waves

Within a wave all WPs run in parallel (disjoint owned paths, dependencies only on earlier waves). A WP lands when its done-criteria hold; the next wave starts when every WP it depends on has landed (waves are the latest-safe schedule; a WP whose dependencies all landed may start early).

| Wave | WPs (parallel) | Unblocks |
|---|---|---|
| 0 | WP00 | everything |
| 1 | WP01, WP02, WP03, WP04, WP05 | httpx, translate, model, differential runner |
| 2 | WP06, WP07, WP08, WP09 | pump, msgstream, responses, modelstore, dashboard, OR mgmt |
| 3 | WP10, WP11, WP12, WP13, WP14, WP15 | proxy core, registry, catalogapi |
| 4 | WP16, WP17, WP18 | all provider surfaces and services |
| 5 | WP19, WP20, WP21, WP22, WP23 | NVIDIA assembly |
| 6 | WP24 | deploy, gates, final qualification |
| 7 | WP25 | release evidence |

Wave detail and notes:

- Wave 0: WP00 (Reset).
- Wave 1: WP01 (jsonedit); WP02 (Test harness core); WP03 (Runtime shell); WP04 (keypool); WP05 (metrics).
- Wave 2: WP06 (httpx); WP07 (translate/messages); WP08 (model core); WP09 (Differential runner).
- Wave 3: WP10 (pump); WP11 (translate/msgstream); WP12 (Responses adapter core); WP13 (modelstore); WP14 (Unified dashboard service + wrapper scope loader/CLI); WP15 (OpenRouter management API).
- Wave 4: WP16 (proxy core); WP17 (model-registry service); WP18 (catalogapi).
- Wave 5: WP19 (NVIDIA native surfaces); WP20 (NVIDIA protocol surfaces); WP21 (NVIDIA ops); WP22 (Nous service); WP23 (OpenRouter service core).
- Wave 6: WP24 (NVIDIA assembly).
- Wave 7: WP25 (Deploy).

Critical path: WP00 -> WP01 -> WP07 -> WP12 -> WP16 -> WP20 -> WP24 -> WP25. The proxy core (WP16) is the only WP that gates all provider work; it is deliberately a single wave-4 package with a frozen `Policy`/`Deps`/`Do` API (section 2.3) so WP19-WP23 can be written against the published signatures. Widest parallelism: wave 5 (five WPs: WP19, WP20, WP21, WP22, WP23). If a provider WP runs long, split along its package seams (WP22: oauth/translate/responses; WP20: messages vs responses; WP21: ops vs alert/loki) without changing contracts.

### 6.8 Integration protocol

- Every WP merges only when its done-criteria are met; contractcov output for its IDs is attached.
- Provider WPs (WP19-WP23) develop against `proxy.Deps` and the `Mount` signatures of section 2.3. NVIDIA assembly (WP24) is the only place that imports `policy`, `native`, `messages`, `responses`, `ops` together; their scenario directories run against the assembled binary there and again in WP25.
- API change requests between WPs go to the orchestrator as an "interface request"; the owning WP changes its own API and bumps the affected WPs. No WP edits another WP path.
- After WP00 the build is intentionally narrow: `go build ./...` covers only landed packages; agents build and test only `./internal/<pkg>/...` for their own packages until WP24/WP25.
- Scenario results (`results.json`) are produced by WP09 tooling; the gap tracker is regenerated from contractcov in WP25, never edited by hand.

## 7. Open questions for the owner

- **Q1 Python reference runs**: Approve running the Python reference from the allow-list isolated copy (fake credentials, temp state, localhost only, never inside `/root/wrapper`) to obtain byte-parity evidence. Without approval the project falls back to transcribed vectors plus owner-captured goldens, which is weaker evidence.
- **Q2 Five binaries**: Confirm five thin binaries (recommended) instead of one multi-call binary with sub-commands.
- **Q3 wrappers.json**: Confirm: keep blackbox/opencode as pending metadata cards, remove the Coarena entry and card (DASHBOARD-036 waiver).
- **Q4 Dependencies / cgo**: Confirm fsnotify v1.7.0 and go-sqlite3 v1.14.22 (cgo, gcc at build, `CGO_ENABLED=1` in Dockerfile/install).
- **Q5 Env overlay and synchronous apply**: Accept the overlay-instead-of-os.environ and synchronous-apply equivalences (HOT-007, HOT-023).
- **Q6 Low-priority scope**: Confirm scope for MCP SSE transport, `/catalog/*` routes, the context probe (spends credits; disabled by default) and the alert-history / loki-push tools: planned as in scope but cuttable without blocking anything (WP18, WP21).
- **Q7 Quirks register**: Confirm the "keep" decisions of section 6.5 (they look like bugs but are contract).
- **Q8 Matrix contradictions**: Confirm "follow observed code" where the matrix disagrees with itself or with docs (CONTRACT-005 vs NOUS-019; DEPLOY-011 live bind vs repo units; DEPLOY-060 doc drift).
- **Q9 Live qualification**: G9/G10 live qualification needs real keys and owner-run capture sessions; agents never read credentials. Schedule an owner-run capture (same golden format) before G9.
- **Q10 Version control**: The tree is not a git repository, so WP00 is destructive (tarball backup first). Recommend `git init` and a baseline commit before WP00 so each WP lands as a reviewable change; confirm when `_legacy/` may be deleted (WP25).

---
Generated structure check at authoring time: 698 contract IDs partitioned across 26 work packages plus 9 explicit exclusions; owned paths pairwise disjoint; every dependency points to an earlier wave.

## 8. Resolutions (primary agent, 2026-12-01)

- **Q1** Approved. The task brief (§1.1) explicitly authorizes running the original from a safe isolated copy. Copy lives under `$TMPDIR`/scratch only, fake credentials, temp state, loopback ports outside 9100-9200, `PYTHONDONTWRITEBYTECODE=1`. The existing reference venv under `/root/wrapper/runtime/venvs` may be *executed read-only* as the interpreter (sandbox denies writes to `/root/wrapper`); nothing is installed into it.
- **Q2** Five thin binaries: confirmed.
- **Q3** Confirmed. Coarena is removed from every Go-side artifact (owner: "off forever, remove it entirely"). blackbox/opencode stay as pending metadata cards only.
- **Q4** Confirmed (fsnotify v1.7.0, go-sqlite3 v1.14.22, CGO_ENABLED=1).
- **Q5** Accepted, documented as equivalences, not deviations in external behavior.
- **Q6** In scope, cuttable last; any cut is reported as an exception in the gap tracker, never silently.
- **Q7** Confirmed: the quirks register is contract.
- **Q8** Follow observed code (the original implementation is the authoritative behavior).
- **Q9** Live qualification runs the Go binaries against the existing configuration mechanism (the services load their env files themselves); no agent reads, prints or forwards credential values. Free-tier only.
- **Q10** Premise was wrong: `/root/project/wrappers-go` is a git repository (branch `release/parity-20261201`). WP00 uses `git mv` into `_legacy/` (ignored by the go tool because of the leading underscore); git history is the backup. `_legacy/` is deleted in WP25.
