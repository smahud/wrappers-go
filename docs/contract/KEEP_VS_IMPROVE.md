# Keep-vs-Improve Register (Quirks a Drop-in Must Reproduce)

This document records behavioural quirks where the Python reference implementation deviates from its own documentation or from "clean" design. The Go replacement **must reproduce these exactly**; nobody "fixes" them. Each row cites the authoritative contract IDs.

| Behaviour | Contract IDs | Decision | Owner WP |
|---|---|---|---|
| NVIDIA cools a key only on 429; other failures rotate by exclusion only | KEYPOOL-015..017, 052 | keep | WP04/WP16 |
| NVIDIA exhaustion body is 429 + `Retry-After: 30` literal, zero-key included | KEYPOOL-021 | keep | WP16 |
| Nous vs OpenRouter auth-failure cooldowns differ; OpenRouter/Nous have no pacing queue | KEYPOOL-035, 040, 052 | keep | WP04 |
| DISABLE_AUTH value parsing and evaluation time differ per wrapper | AUTH-005, CONTRACT-032 | keep | WP06 |
| Boot key scan and reload key scan differ (min length, digit-only suffix) | KEYPOOL-004, HOT-011 | keep | WP04 |
| Nous `/v1/embeddings` is a native passthrough, not 501 (contract text stale) | NOUS-019, CONTRACT-005 | follow code | WP22 |
| Three different Responses SSE frame formats (NVIDIA data-only with `sequence_number`, Nous, OpenRouter) | TRANSLATIONS-052, STREAMING-029 | keep | WP12/WP20/WP22/WP23 |
| OpenRouter heartbeat on every idle tick with no frame-boundary check; NVIDIA heartbeat boundary-only | STREAMING-005..008 | keep | WP10/WP23 |
| OpenRouter exhaustion coerces 5xx/timeouts to 429 with `KEY_EXHAUSTED_RETRY_AFTER` | KEYPOOL-038, OPENROUTER-017 | keep | WP23 |
| Registry `GET /internal/status`: 422-before-401 quirk; auth before body parsing on internal POSTs | MODEL-010 | keep | WP17 |
| Registry 422-before-401 quirk | MODEL-010 | keep | WP17 |
| Synchronous apply before generation publish; overlay env instead of `os.environ` | HOT-023, HOT-007 | improve, unobservable | WP03 |
| Embedded dashboard HTML instead of disk re-read | DASHBOARD-005 | improve (documented) | WP14 |
| Coarena removed; blackbox/opencode metadata only | DASHBOARD-036, CONTRACT-001 | owner decision | WP14/WP25 |

---

## Source

Derived from `docs/architecture/CORE_V2_DESIGN.md` section 6.5 (Keep-vs-improve register).
Generated as part of WP25 final qualification evidence.