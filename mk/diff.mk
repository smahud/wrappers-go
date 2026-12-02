# Parity: docs/architecture/CORE_V2_DESIGN.md:283-306, 491 (sections 5.3-5.5, 6.6 WP09) | enabling WP09, owns no contract IDs
# Differential runner and scenario generator targets (WP09).
#
# The Python reference is only ever run from an isolated allow-list copy under the system temp directory
# (tools/refcopy) with fake credentials, temp state and loopback ports; nothing is run inside or written to
# /root/wrapper (wrapperdiff refuses to start from, or with a PYTHONPATH into, that tree). Details: tools/wrapperdiff/README.md.
#
#   make diff-ref-selftest            prove the harness: refcopy hygiene, Python-vs-Python zero diffs, golden round trip,
#                                     a mutated copy is detected, the shrinker minimises the failing scenario.
#                                     Writes report/evidence/diff/selftest/summary.json. Needs python3 + fastapi/uvicorn.
#   make diff-record                  record goldens of DIFF_SCEN (default tests/scenarios, the self-test dir excluded)
#                                     from a fresh isolated Python copy into DIFF_GOLDEN (default tests/golden/default).
#   make diff-go                      replay DIFF_SCEN against the Go binaries in BIN_DIR (make build first) and compare with
#                                     the goldens (DIFF_REF=golden, default; no Python needed) or with a live isolated Python
#                                     copy (DIFF_REF=pyref). Writes report/evidence/diff/<RUN>/results.json mapping contract
#                                     ids to PASS/FAIL; exit 1 on any unexplained diff. Allowed diffs: tests/diff/allowed_diffs.yaml.
#   make diff-check                   validate tests/diff/allowed_diffs.yaml.
#   make scen-gen SEED=1 N=1000       write N seeded scenarios as JSONL to SCEN_FILE (default .tmp/scen/seed-SEED-n-N.jsonl);
#                                     the same SEED and N give byte-identical output; SHARD=i/n writes shard i of n.
#   make scen-stratified SEED=1 K=3   at least K scenarios per contract id (the scenario files under tests/scenarios always
#                                     included), the 20k-class subset for differential replay.
#   make scen-run SHARD=i/n           judge SCEN_FILE (default: the file scen-gen writes) on the Go binaries by the invariant
#                                     oracles O2 (META=1 adds the metamorphic oracles O3); shard i of n of the file. Writes
#                                     report/evidence/diff/<RUN>/oracle.json (never parity evidence by itself).
#   make scen-diff SHARD=i/n          replay SCEN_FILE differentially (goldens or a live Python copy, as diff-go). Generated
#                                     scenarios carry contracts_touched, never contracts: a passing generated run
#                                     labels ids but writes no PASS for them into results.json (design 5.8).
#
# Variables: DIFF_SCEN DIFF_GOLDEN DIFF_REF DIFF_OUT RUN WORKERS SEED N K SHARD SCEN_FILE META SHRINK

DIFF_TOOLS  ?= $(CURDIR)/.tmp/tools
DIFF_OUT    ?= report/evidence/diff
DIFF_SCEN   ?= tests/scenarios
DIFF_GOLDEN ?= tests/golden/default
DIFF_REF    ?= golden
WORKERS     ?= 4
SEED        ?= 1
N           ?= 1000
K           ?= 3
SCEN_DIR    ?= $(CURDIR)/.tmp/scen
SCEN_FILE   ?= $(SCEN_DIR)/seed-$(SEED)-n-$(N).jsonl
RUN_FLAG    := $(if $(RUN),-run $(RUN))
SHARD_FLAG  := $(if $(SHARD),-shard $(SHARD))

.PHONY: diff-tools diff-ref-selftest diff-record diff-go diff-check scen-gen scen-stratified scen-run scen-diff

diff-tools: check-go
	@mkdir -p $(DIFF_TOOLS)
	$(GO) build -o $(DIFF_TOOLS)/wrapperdiff ./tools/wrapperdiff
	$(GO) build -o $(DIFF_TOOLS)/scengen ./tools/scengen
	$(GO) build -o $(DIFF_TOOLS)/refcopy ./tools/refcopy

diff-ref-selftest: diff-tools
	$(DIFF_TOOLS)/wrapperdiff selftest -scenarios tests/scenarios/_shared/selftest -out $(DIFF_OUT)/selftest

diff-record: diff-tools
	$(DIFF_TOOLS)/wrapperdiff record -scenarios $(DIFF_SCEN) -golden $(DIFF_GOLDEN) -workers $(WORKERS) $(SHARD_FLAG)

diff-go: diff-tools
	$(DIFF_TOOLS)/wrapperdiff run -scenarios $(DIFF_SCEN) -bin-dir $(BIN_DIR) -ref $(DIFF_REF) -golden $(DIFF_GOLDEN) \
	  -out $(DIFF_OUT) -workers $(WORKERS) $(RUN_FLAG) $(SHARD_FLAG) $(if $(SHRINK),-shrink $(SHRINK))

diff-check: diff-tools
	$(DIFF_TOOLS)/wrapperdiff check

scen-gen: diff-tools
	@mkdir -p $(dir $(SCEN_FILE))
	$(DIFF_TOOLS)/scengen -seed $(SEED) -n $(N) $(SHARD_FLAG) -out $(SCEN_FILE)

scen-stratified: diff-tools
	@mkdir -p $(dir $(SCEN_FILE))
	$(DIFF_TOOLS)/scengen -seed $(SEED) -stratified $(K) -include tests/scenarios $(SHARD_FLAG) -out $(SCEN_FILE)

scen-run: diff-tools
	@test -f $(SCEN_FILE) || { echo "$(SCEN_FILE) not found: run make scen-gen SEED=$(SEED) N=$(N) first"; exit 1; }
	$(DIFF_TOOLS)/wrapperdiff oracle -scenarios $(SCEN_FILE) -bin-dir $(BIN_DIR) -out $(DIFF_OUT) -workers $(WORKERS) \
	  $(RUN_FLAG) $(SHARD_FLAG) $(if $(META),-meta)

scen-diff: diff-tools
	@test -f $(SCEN_FILE) || { echo "$(SCEN_FILE) not found: run make scen-gen SEED=$(SEED) N=$(N) first"; exit 1; }
	$(DIFF_TOOLS)/wrapperdiff run -scenarios $(SCEN_FILE) -bin-dir $(BIN_DIR) -ref $(DIFF_REF) -golden $(DIFF_GOLDEN) \
	  -out $(DIFF_OUT) -workers $(WORKERS) $(RUN_FLAG) $(SHARD_FLAG)
