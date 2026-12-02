// Parity: nous/src/main.py:548-557,3080-3090; openrouter/src/main.py:284-293,649; nvidia-python/src/main.py:1258,1290; nvidia-python/src/key_pool.py:904,938,991; common/model_state.py:46-55 | MODEL-049, RESPONSES-047
package catalog

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

func envMap(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestC_MODEL_049_env_names_and_defaults(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(nil), "/srv/wrapper/model-state.db")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StateDB != "/srv/wrapper/model-state.db" || cfg.TTLSec != 21600 || cfg.RefreshSec != 86400 || cfg.NvidiaRefreshSec != 600 {
		t.Fatalf("defaults = %+v", cfg)
	}
	if cfg.Interval() != 6*time.Hour {
		t.Fatalf("default interval = %v, want min(86400, 21600) = 6h", cfg.Interval())
	}
	if cfg.NvidiaCatalogTTL() != 600 {
		t.Fatalf("nvidia ttl = %d", cfg.NvidiaCatalogTTL())
	}

	cfg, err = ConfigFromEnv(envMap(map[string]string{
		"MODEL_STATE_DB": "/data/m.db", "MODEL_CATALOG_TTL_SEC": " 7200 ", "MODEL_CATALOG_REFRESH_SEC": "300", "MODEL_REFRESH_SEC": "10",
	}), "/x/model-state.db")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StateDB != "/data/m.db" || cfg.TTLSec != 7200 || cfg.RefreshSec != 300 || cfg.NvidiaRefreshSec != 10 {
		t.Fatalf("env = %+v", cfg)
	}
	if cfg.Interval() != 300*time.Second {
		t.Fatalf("interval = %v", cfg.Interval())
	}
	if cfg.NvidiaCatalogTTL() != 60 {
		t.Fatalf("nvidia ttl = max(60, MODEL_REFRESH_SEC) = %d, want 60", cfg.NvidiaCatalogTTL())
	}
	// an unparsable number fails startup like the original's int() at import
	if _, err := ConfigFromEnv(envMap(map[string]string{"MODEL_CATALOG_TTL_SEC": "soon"}), "x"); err == nil {
		t.Fatal("non-integer MODEL_CATALOG_TTL_SEC must be a startup error")
	}
}

func TestC_MODEL_049_refresh_interval_is_max_60_min_refresh_ttl(t *testing.T) {
	for _, tc := range []struct{ refresh, ttl, want int64 }{
		{86400, 21600, 21600}, {100, 21600, 100}, {5, 21600, 60}, {86400, 10, 60}, {0, 0, 60}, {-5, 100, 60},
	} {
		if got := RefreshInterval(tc.refresh, tc.ttl); got != time.Duration(tc.want)*time.Second {
			t.Errorf("RefreshInterval(%d,%d) = %v, want %ds", tc.refresh, tc.ttl, got, tc.want)
		}
	}
}

func TestC_MODEL_049_catalog_source_labels_per_wrapper(t *testing.T) {
	if got := NousSource("https://inference-api.nousresearch.com/"); got != "https://inference-api.nousresearch.com/v1/models" {
		t.Fatalf("nous = %q", got)
	}
	if got := OpenRouterSource("https://openrouter.ai/api/v1"); got != "https://openrouter.ai/api/v1/models" {
		t.Fatalf("openrouter = %q", got)
	}
	if got := NvidiaSource("https://integrate.api.nvidia.com"); got != "https://integrate.api.nvidia.com/v1/models" {
		t.Fatalf("nvidia = %q", got)
	}
	if NvidiaReconciledSource != "nvidia:reconciled-build-and-provider" || NvidiaCachedSource != "nvidia:cached-upstream-metadata" {
		t.Fatal("reconciled NVIDIA source labels changed")
	}
}

// The refresh loop forces a refresh, hands the models to the probe hook, then sleeps max(60, min(REFRESH, TTL)).
func TestC_MODEL_049_refresh_loop_timing_with_a_fake_clock(t *testing.T) {
	quiesce(t)
	clk := newClock()
	e := newEnv(t, "", clk, testSource, 21600)
	var mu sync.Mutex
	var sleeps []time.Duration
	hook := 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cat := New(e.store, e.local, e.sink, testSource, 21600, Options{Now: clk.Now, Sleep: func(c context.Context, d time.Duration) bool {
		mu.Lock()
		sleeps = append(sleeps, d)
		n := len(sleeps)
		mu.Unlock()
		clk.Advance(d)
		if n >= 3 {
			cancel()
			return false
		}
		return c.Err() == nil
	}})
	defer cat.Close()
	f := &fetcher{docs: []string{`{"id":"vendor/a"}`}}
	done := make(chan struct{})
	go func() {
		_ = cat.RunLoop(ctx, f.fetch, 100, 21600, func(models []*jsonedit.Obj) { hook++ })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunLoop did not return")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sleeps) != 3 || sleeps[0] != 100*time.Second || sleeps[1] != 100*time.Second {
		t.Fatalf("sleeps = %v, want 100s each (max(60, min(100, 21600)))", sleeps)
	}
	if f.calls.Load() != 3 || hook != 3 {
		t.Fatalf("fetches=%d hooks=%d, want 3 forced refreshes each followed by the hook", f.calls.Load(), hook)
	}
}

// Models listed in /v1/models refresh the in-memory known-model set atomically (a new set is built, then swapped),
// and curated entries are listed only as discovery.
func TestC_MODEL_049_known_set_is_built_new_and_includes_curated_only_as_discovery(t *testing.T) {
	up := []*jsonedit.Obj{mustObj(t, `{"id":"vendor/a"}`), mustObj(t, `{"id":"vendor/b"}`)}
	cur := []*jsonedit.Obj{mustObj(t, `{"id":"curated/c"}`), mustObj(t, `{"nope":1}`)}
	k := KnownIDs(up, cur)
	if len(k) != 3 {
		t.Fatalf("known = %v", k)
	}
	for _, id := range []string{"vendor/a", "vendor/b", "curated/c"} {
		if _, ok := k[id]; !ok {
			t.Fatalf("%s missing", id)
		}
	}
	k2 := KnownIDs(up[:1], nil)
	if len(k2) != 1 || len(k) != 3 {
		t.Fatal("KnownIDs must return a fresh set each time (build new, then swap)")
	}
}
