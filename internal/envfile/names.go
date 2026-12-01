// Parity: WRAPPER_CONTRACT.md:290-324; nvidia-python/src/key_pool.py:273-286,379-460; openrouter/src/key_pool.py:166-170,210-285; nous/src/main.py:200-206,241-244,363-390 | CONTRACT-038, HOT-034, HOT-035, HOT-037
package envfile

import "sort"

// Kind is how the original parses a variable.
type Kind int

const (
	// KindString is read verbatim.
	KindString Kind = iota
	// KindInt is int(os.environ.get(name, default)): a bad value fails startup (or the request).
	KindInt
	// KindFloat is float(os.environ.get(name, default)).
	KindFloat
	// KindBool is a flag read through a truthy set.
	KindBool
)

// Reload says whether a file change takes effect without a restart.
type Reload int

const (
	// ReloadCall variables are read through the live environment at each use, so a reload changes
	// behaviour on the next request (HOT-033/HOT-034).
	ReloadCall Reload = iota
	// ReloadRestart variables are read once at import/boot into an immutable Settings; changing the
	// file does not change a running process (HOT-035).
	ReloadRestart
)

// VarSpec documents one shared environment variable of CONTRACT-038.
type VarSpec struct {
	Name string
	// Default is the value used when the variable is absent; HasDefault is false when the original has
	// none (BEARER_TOKEN, DISABLE_AUTH, ...).
	Default    string
	HasDefault bool
	Kind       Kind
	Reload     Reload
	// PerService overrides Default for a service (keys "nvidia-python", "nous", "openrouter").
	PerService map[string]string
}

// DefaultFor returns the default for service and whether one exists.
func (v VarSpec) DefaultFor(service string) (string, bool) {
	if d, ok := v.PerService[service]; ok {
		return d, true
	}
	return v.Default, v.HasDefault
}

func vdef(name, def string, k Kind, r Reload) VarSpec {
	return VarSpec{Name: name, Default: def, HasDefault: true, Kind: k, Reload: r}
}
func vnone(name string, k Kind, r Reload) VarSpec { return VarSpec{Name: name, Kind: k, Reload: r} }

// Vars is the CONTRACT-038 table of shared variable names and defaults, with the hot-reload class of
// HOT-034 (read at call time) and HOT-035 (restart required). Names whose reload behaviour the matrix
// does not state are classed by where the original reads them (call time vs import time).
var Vars = []VarSpec{
	// auth (re-read per request: HOT-033)
	vnone("BEARER_TOKEN", KindString, ReloadCall),
	vdef("REQUIRE_AUTH", "true", KindBool, ReloadCall),
	vnone("DISABLE_AUTH", KindBool, ReloadCall),
	// bind (LISTEN_* per service; defaults live in app presets)
	vnone("LISTEN_HOST", KindString, ReloadRestart),
	vnone("LISTEN_PORT", KindInt, ReloadRestart),
	// upstream base URLs
	{Name: "NOUS_BASE_URL", Default: "https://inference-api.nousresearch.com", HasDefault: true, Kind: KindString, Reload: ReloadRestart},
	vdef("OPENROUTER_BASE_URL", "https://openrouter.ai/api/v1", KindString, ReloadRestart),
	vdef("NVIDIA_BASE_URL", "https://integrate.api.nvidia.com", KindString, ReloadRestart),
	vdef("NVIDIA_GENAI_URL", "https://ai.api.nvidia.com", KindString, ReloadRestart),
	vdef("NVIDIA_NVCF_URL", "https://api.nvcf.nvidia.com", KindString, ReloadRestart),
	// pool limits (restart required: HOT-035)
	vdef("SOFT_LIMIT_RPM", "30", KindInt, ReloadRestart),
	{Name: "HARD_LIMIT_RPM", Default: "60", HasDefault: true, Kind: KindInt, Reload: ReloadRestart,
		PerService: map[string]string{"nvidia-python": "40"}},
	vdef("QUEUE_LIMIT", "4", KindFloat, ReloadRestart),
	vdef("MAX_QUEUE_SIZE", "500", KindInt, ReloadRestart),
	vdef("PACING_MAX_WAIT", "120", KindInt, ReloadRestart),
	vdef("RATE_LIMIT_RPM", "600", KindInt, ReloadRestart),
	// cooldowns and retry knobs (call time: HOT-034)
	vdef("RATE_LIMIT_COOLDOWN_SEC", "65", KindInt, ReloadCall),
	vdef("AUTH_KEY_COOLDOWN_SEC", "300", KindInt, ReloadCall),
	vdef("TRANSIENT_KEY_COOLDOWN_SEC", "15", KindInt, ReloadCall),
	vdef("KEY_COOLDOWN_MAX_SEC", "300", KindInt, ReloadCall),
	vdef("HEAL_INFLIGHT_THRESHOLD_SEC", "600", KindInt, ReloadCall),
	vdef("RETRY_BACKOFF_BASE_SEC", "0.25", KindFloat, ReloadCall),
	vdef("KEY_EXHAUSTED_RETRY_AFTER", "30", KindInt, ReloadCall),
	vdef("CORROBORATION_WINDOW_S", "60", KindInt, ReloadCall),
	vdef("KEY_LEVEL_RPM_RATIO", "0.8", KindFloat, ReloadCall),
	vdef("LOAD_SHEDDING_ENABLED", "false", KindBool, ReloadCall),
	vdef("INFLIGHT_SOFT_CAP", "500", KindInt, ReloadCall),
	vnone("KEY_429_HINTS", KindString, ReloadCall),
	vnone("MODEL_429_HINTS", KindString, ReloadCall),
	// timeouts (openrouter reads the first three per request; nvidia/nous at import)
	vdef("STREAM_SOCK_READ_TIMEOUT_SEC", "300", KindInt, ReloadCall),
	vdef("CONNECT_TIMEOUT_SEC", "30", KindInt, ReloadCall),
	vdef("REQUEST_TIMEOUT_SEC", "600", KindInt, ReloadCall),
	{Name: "STREAM_REQUEST_TIMEOUT_SEC", PerService: map[string]string{"nous": "900"}, Kind: KindInt, Reload: ReloadRestart},
	vdef("HEARTBEAT_INTERVAL_MS", "5000", KindInt, ReloadRestart),
	vdef("MAX_CONNECTIONS", "200", KindInt, ReloadRestart),
	vdef("MAX_REQUEST_BYTES", "10485760", KindInt, ReloadRestart),
	vdef("SHUTDOWN_DRAIN_SEC", "30", KindInt, ReloadRestart),
	// responses store
	vdef("RESPONSES_STORE_MAX_ENTRIES", "200", KindInt, ReloadRestart),
	vdef("RESPONSES_STORE_MAX_BYTES", "33554432", KindInt, ReloadRestart),
	vdef("RESPONSES_STORE_TTL_SEC", "3600", KindFloat, ReloadRestart),
	// metrics and state
	{Name: "METRICS_PERSIST_SEC", PerService: map[string]string{"nous": "60", "openrouter": "60"}, Kind: KindFloat, Reload: ReloadRestart},
	vnone("METRICS_SNAPSHOT_FILE", KindString, ReloadRestart),
	vnone("METRICS_DB", KindString, ReloadRestart),
	vnone("MODEL_STATE_DB", KindString, ReloadRestart),
	// model policy
	vdef("FREE_ONLY", "no", KindBool, ReloadCall),
	vnone("FREE_MODEL_ALLOWLIST", KindString, ReloadCall),
	vnone("DYNAMIC_ALIAS_TARGET", KindString, ReloadCall),
	vdef("COMPATIBILITY_LAYER", "1", KindString, ReloadRestart),
	vdef("COMPATIBILITY_PROBE_TTL_SEC", "300", KindFloat, ReloadRestart),
	vdef("RESPONSES_UPSTREAM_MODE", "auto", KindString, ReloadCall),
	vdef("NATIVE_PROTOCOL_VALIDATION", "false", KindBool, ReloadRestart),
	vdef("NATIVE_MESSAGES_MODE", "native", KindString, ReloadRestart),
	// misc
	vnone("OPENROUTER_MANAGEMENT_TOKEN", KindString, ReloadCall),
	vnone("MANAGEMENT_TOKEN", KindString, ReloadCall),
	vnone("ALLOWED_ORIGINS", KindString, ReloadRestart),
	vnone("WRAPPER_ENV_FILE", KindString, ReloadRestart),
	vnone("WRAPPER_SKIP_DOTENV", KindString, ReloadRestart),
	vnone("NVIDIA_STREAM_USAGE_TELEMETRY", KindBool, ReloadCall),
	vnone("NOUS_REQUEST_TAGS", KindString, ReloadCall),
	vnone("AUTH_PATH", KindString, ReloadRestart),
	vdef("READY_PROBE_MIN_INTERVAL_SEC", "60", KindInt, ReloadRestart),
	{Name: "UVICORN_WORKERS", Default: "1", HasDefault: true, Kind: KindInt, Reload: ReloadRestart},
	vnone("LOG_FILE", KindString, ReloadRestart),
	vdef("LOG_MAX_BYTES", "52428800", KindInt, ReloadRestart),
	vdef("LOG_BACKUP_COUNT", "3", KindInt, ReloadRestart),
	vnone("WRAPPER_JSON_LOG", KindString, ReloadRestart),
	vnone("VERIFY_CONCURRENCY", KindInt, ReloadRestart),
	vnone("VERIFY_INTERVAL", KindInt, ReloadRestart),
	vnone("VERIFY_ON_BOOT", KindBool, ReloadRestart),
	vnone("MODEL_REFRESH_SEC", KindInt, ReloadRestart),
	vnone("MAX_STREAM_BUFFER_KB", KindInt, ReloadRestart),
}

// LookupVar finds the table entry of name.
func LookupVar(name string) (VarSpec, bool) {
	for _, v := range Vars {
		if v.Name == name {
			return v, true
		}
	}
	return VarSpec{}, false
}

// NamesWhere returns the sorted names whose Reload class equals r.
func NamesWhere(r Reload) []string {
	var out []string
	for _, v := range Vars {
		if v.Reload == r {
			out = append(out, v.Name)
		}
	}
	sort.Strings(out)
	return out
}

// ValidateIntChains checks the `int(os.environ.get(A) or os.environ.get(B) or default)` import-time
// pattern: the first variable of the chain with a non-empty value is converted (an empty value is
// falsy and falls through to the next name, then to the default) and a malformed one is an error that
// names that variable. nvidia reads REQUEST_TIMEOUT_SEC this way with the legacy REQUEST_TIMEOUT as the
// fallback (nvidia-python/src/main.py:1274).
func ValidateIntChains(v *View, chains [][]string) error {
	for _, chain := range chains {
		for _, name := range chain {
			if s := v.Get(name); s != "" {
				if _, err := v.Int(name, 0); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

// ValidateNumbers converts the named variables the way the original does at import time (int() or
// float(), an absent variable is fine, a present-but-malformed one is an error) and returns the first
// failure; startup then exits non-zero (CONTRACT-038: invalid integer envs fail startup).
func ValidateNumbers(v *View, ints, floats []string) error {
	for _, name := range ints {
		if _, err := v.Int(name, 0); err != nil {
			return err
		}
	}
	for _, name := range floats {
		if _, err := v.Float(name, 0); err != nil {
			return err
		}
	}
	return nil
}
