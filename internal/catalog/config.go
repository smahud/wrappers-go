// Parity: nous/src/main.py:548-557,3080-3090; openrouter/src/main.py:284-293,649; nvidia-python/src/main.py:1258,1290; nvidia-python/src/key_pool.py:904,938,991; common/model_state.py:46-55 | MODEL-049, RESPONSES-047, MODEL-062
package catalog

import (
	"fmt"
	"strconv"
	"time"

	"github.com/smahud/wrappers-go/internal/model"
)

// Defaults of the catalog environment contract.
const (
	DefaultTTLSec        = 21600 // MODEL_CATALOG_TTL_SEC
	DefaultRefreshSec    = 86400 // MODEL_CATALOG_REFRESH_SEC (Nous, OpenRouter)
	DefaultNvidiaRefresh = 600   // MODEL_REFRESH_SEC (NVIDIA)
)

// Config is the catalog configuration of one wrapper.
type Config struct {
	// StateDB is MODEL_STATE_DB (the wrapper's own SQLite file).
	StateDB string
	// TTLSec is MODEL_CATALOG_TTL_SEC: how long a catalog stays fresh.
	TTLSec int64
	// RefreshSec is MODEL_CATALOG_REFRESH_SEC: cadence of the Nous/OpenRouter refresh loop.
	RefreshSec int64
	// NvidiaRefreshSec is MODEL_REFRESH_SEC: cadence of the NVIDIA key-pool refresh; its catalog TTL is
	// max(60, MODEL_REFRESH_SEC) (NvidiaCatalogTTL).
	NvidiaRefreshSec int64
}

// ConfigFromEnv reads MODEL_STATE_DB (defaultDB is the wrapper's "<wrapper dir>/model-state.db"),
// MODEL_CATALOG_TTL_SEC (21600), MODEL_CATALOG_REFRESH_SEC (86400) and MODEL_REFRESH_SEC (600) through env. A set
// value that is not an integer is a startup error (the original fails at import); an unset or empty value takes the
// default.
func ConfigFromEnv(env func(string) string, defaultDB string) (Config, error) {
	cfg := Config{StateDB: defaultDB, TTLSec: DefaultTTLSec, RefreshSec: DefaultRefreshSec, NvidiaRefreshSec: DefaultNvidiaRefresh}
	get := func(name string) string {
		if env == nil {
			return ""
		}
		return env(name)
	}
	if v := get("MODEL_STATE_DB"); v != "" {
		cfg.StateDB = v
	}
	for _, f := range []struct {
		name string
		dst  *int64
	}{
		{"MODEL_CATALOG_TTL_SEC", &cfg.TTLSec},
		{"MODEL_CATALOG_REFRESH_SEC", &cfg.RefreshSec},
		{"MODEL_REFRESH_SEC", &cfg.NvidiaRefreshSec},
	} {
		v := model.PyStrip(get(f.name))
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return cfg, fmt.Errorf("catalog: %s=%q is not an integer", f.name, v)
		}
		*f.dst = n
	}
	return cfg, nil
}

// Interval is the sleep between refreshes of the Nous/OpenRouter loop: max(60, min(REFRESH, TTL)) seconds.
func (c Config) Interval() time.Duration { return RefreshInterval(c.RefreshSec, c.TTLSec) }

// NvidiaCatalogTTL is the catalog TTL of NVIDIA entries: max(60, MODEL_REFRESH_SEC) seconds.
func (c Config) NvidiaCatalogTTL() int64 {
	if c.NvidiaRefreshSec < MinTTLSec {
		return MinTTLSec
	}
	return c.NvidiaRefreshSec
}

// Catalog source labels stored per wrapper (the "source" column of model_catalog and the provenance that
// CachedModelCatalog matches on restart).
func NousSource(base string) string       { return trimSlash(base) + "/v1/models" }
func OpenRouterSource(base string) string { return trimSlash(base) + "/models" }
func NvidiaSource(base string) string     { return trimSlash(base) + "/v1/models" }
func trimSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}

// Sources of the NVIDIA reconciled merges: retire_absent is NOT used for them because the sources are merged or
// partial.
const (
	NvidiaReconciledSource = "nvidia:reconciled-build-and-provider"
	NvidiaCachedSource     = "nvidia:cached-upstream-metadata"
)
