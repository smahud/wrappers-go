# Differential runner and scenario generator (WP09)

Implements design sections 5.3 to 5.5 (`docs/architecture/CORE_V2_DESIGN.md`). Three tools and one shared record:

| Tool | Path | Purpose |
|---|---|---|
| `refcopy` | `tools/refcopy` | Builds the isolated allow-list copy of the Python reference and scans it (file names only) for denied names. |
| `wrapperdiff` | `tools/wrapperdiff` | `selftest`, `record`, `run`, `oracle`, `check`. Drives scenarios through a controlled mock upstream against a Go binary, an isolated Python copy, or recorded goldens, and compares them at levels L0-L4. |
| `scengen` | `tools/scengen` | Seeded scenario generator: pairwise rows first, then seeded random rows, constraint filter, exact shard partition, contract-stratified subsets. |
| scenario record | `tools/wrapperdiff/scenario` | One JSON record shared by the generator, the runner and the hand-written scenario files of every WP. |

## Hard rules (enforced in code)

1. `/root/wrapper` is read-only. `wrapperdiff` and `refcopy` refuse to start when their working directory, any `PYTHONPATH` entry, a destination, a state directory, a binary, or any path flag (`-out`, `-golden`, `-shrink`, `-copy`, `-scenarios`, `-allowed`, `-bin-dir`, and the `-out/-run` join) resolves (after `EvalSymlinks`) under `/root/wrapper`; `Results.Write` re-checks its directory as defence in depth. `-source` alone may name the reference: it is the tree `refcopy` reads from. Python is never run inside it and nothing is written to it.
2. The Python reference runs only from `$TMPDIR/wrapper-ref-*/copy`, built by `refcopy` from an allow-list (`common/`, `nvidia-python/src`, `nous/src`, `openrouter/src`, `dashboard`, `model-registry`) with a deny-list inside it (`.env*`, `cred`, `*.db*`, `*.log*`, `blackbox`, `opencode`, the removed provider, `runtime`, caches, `*.bak*`, `.git*`, key material). No excluded file is opened. After the copy, a scan over file names fails the run if any denied name is present.
3. Processes start through `internal/testkit/isolation` (`python3 -I -B`, allow-listed environment, fake keys `fake-<provider>-k<N>`, temp state, loopback ephemeral ports, `WRAPPER_SKIP_DOTENV=true` unless a scenario tests hot reload). Upstream base URLs point at the loopback mock (`internal/testkit/mockup`). The launcher also isolates the Python from host state: `GIT_DIR` names a non-existent run-directory path (plus `GIT_OPTIONAL_LOCKS=0`, `GIT_CONFIG_NOSYSTEM=1`, empty global config), so the git calls of the reference's build identity fail at once and never read or touch any repository (`git_commit` is `unknown` on every host); `CATALOG_REPO` is an empty run-directory path and an import guard refuses any module that would load from outside the copy and the interpreter installation (a host `model_fetcher` checkout is never imported, so catalog and MCP routes are absent on every host); the launcher writes an import report that the runner verifies (`VerifyImportReport`) and the self-test asserts.
4. A scenario may not set a credential, a base URL, a port, a path variable or the dotenv switch; every API key in an env file must be a `fake-` value.

## Commands (see `mk/diff.mk`)

```
make diff-ref-selftest                 # prove the harness (Python needed): writes report/evidence/diff/selftest/summary.json
make diff-record                       # record goldens of DIFF_SCEN into DIFF_GOLDEN from a fresh isolated Python copy
make diff-go                           # Go binaries (make build) vs goldens (DIFF_REF=golden) or live Python copy (DIFF_REF=pyref)
make diff-check                        # validate tests/diff/allowed_diffs.yaml
make scen-gen SEED=1 N=1000            # seeded JSONL, byte-identical for the same SEED/N; SHARD=i/n for one shard
make scen-stratified SEED=1 K=3        # at least K scenarios per contract id (scenario files under tests/scenarios included)
make scen-run SHARD=i/n                # Go-only invariant/metamorphic oracles on SCEN_FILE (META=1 adds O3)
make scen-diff SHARD=i/n               # differential replay of SCEN_FILE (goldens or pyref)
```

Results: `report/evidence/diff/<RUN>/results.json` (differential, contract ID to `PASS`/`FAIL`, the only file `make contract-report` reads as parity evidence), `oracle.json` (Go-only oracle run, never parity evidence), `summary.json` (self-test).
A contract is `PASS` only when every scenario that touches it passed; any `FAIL` or `ERROR` makes it `FAIL`.

## Self-test (design 5.3 rule 4)

`wrapperdiff selftest` does, with real Python processes and no Go service: refcopy allow-list and clean post-copy scan; a planted `.env` is detected; the runner refuses the reference tree; **Python against Python yields zero diffs** with every service's import report proving that no code came from outside the copy; golden record/replay round trip and stale-golden detection; a deliberately mutated copy (`common/auth.py` 401 message) yields a diff; the shrinker reduces the failing scenario to its core. A runner that cannot see the mutation is not trusted.

## Comparison levels (design 5.4)

L0 status and header allow-list (volatile `x-request-id`, `x-process-time`, `date`, `server` normalised); L1 JSON-semantic body equality after id/timestamp normalisers (integer and float spellings stay distinct, `1.0` is never `1`, while `1.0`, `1.00` and `1e0` are the same float) (member order only with `compare.key_order`); L2 SSE frame sequence; L3 byte equality (`compare.byte_exact` for any scenario; and for every scenario tagged `native-sse`, whose clean 200 event streams are compared reference against candidate byte for byte, CRLF, comment frames and framing included, while the candidate stream is also checked against the bytes the mock upstream sent, in `run` as well as `oracle`; hand-written STREAMING-014 scenarios carry the tag and use a single streaming request); L4 upstream requests seen by the mock (body, key index, headers) and probes (`/health`). Masking: generated ids (`chatcmpl-...`, uuids) are masked, but any identifier the scenario itself supplies (a client `tool_use`/`tool_call` id, a scripted upstream id) is compared verbatim, hex fingerprints and clock members (`created`, `ts`, `uptime`, `expires_at`...) are masked in response bodies only and never in L4 upstream request bodies, and `compare.raw_ids` / `compare.raw_times` switch masking off for a scenario. Only a scenario's `contracts` (asserted by a hand-written scenario) become PASS in `results.json`; the `contracts_touched` of generated scenarios label results but are never evidence. A fake key in a service log fails the scenario (fresh process) or the run (`run/log-leaks`). A scenario `env` value that names `/root/wrapper`, resolves into it, or climbs out of the service directory in a path variable is rejected. A difference not matched by `tests/diff/allowed_diffs.yaml` fails; an entry needs a contract ID, a field glob, a justification and an owner approval reference.

## Scenario files

`tests/scenarios/<WP>/*.scn.json` (one scenario or an array) or `*.scn.jsonl`. Other JSON files in those directories (unit vectors, recorders) are not scenarios. `tests/scenarios/_shared/selftest` holds the harness self-test scenarios and is never loaded by a directory walk (name it explicitly). Goldens live in `tests/golden/<set>/<scenario id>.json` and carry the scenario hash; a scenario edited after recording makes its golden stale and the run an `ERROR`.

## Generator (design 5.5)

Twelve dimensions (provider, surface, stream, auth, flags, key pool state, upstream program, chunking plan, client fault, body shape, header set, reload event), a validity table that removes impossible combinations, pairwise coverage of every feasible pair first, then seeded random rows. The scenario id is the hash of its canonical JSON, a shard is `hash(id) mod n`, so `scen-run SHARD=1/n .. n/n` covers the sequence exactly once. Throughput of generation is about 2,000 scenarios per second per core.
