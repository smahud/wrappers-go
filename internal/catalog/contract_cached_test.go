// Parity: common/model_catalog.py:20-131; tests/test_catalog_reconciliation_new.py; tests/test_context_metadata.py:70-113,250-257,354-365 | MODEL-048, MODEL-050, RESPONSES-047, CONTRACT-043
package catalog

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/regclient"
)

func TestC_MODEL_048_concurrent_cold_reads_fetch_once_and_snapshot_is_a_deep_copy(t *testing.T) {
	quiesce(t)
	e := newEnv(t, "", nil, testSource, 60)
	f := &fetcher{gate: make(chan struct{}), docs: []string{`{"id":"vendor/model","context_length":1048576,"future":{"opaque":true}}`}}
	const n = 25
	var wg sync.WaitGroup
	res := make([][]*jsonedit.Obj, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res[i], errs[i] = e.cat.Get(context.Background(), f.fetch)
		}(i)
	}
	waitFor(t, "the one fetch to start", func() bool { return f.calls.Load() >= 1 })
	time.Sleep(30 * time.Millisecond) // let the other 24 pile up on the lock
	close(f.gate)
	wg.Wait()
	if c := f.calls.Load(); c != 1 {
		t.Fatalf("25 concurrent cold reads made %d fetches, want exactly 1", c)
	}
	if e.sink.n() != 1 {
		t.Fatalf("central sink scheduled %d times, want 1", e.sink.n())
	}
	for i := range res {
		if errs[i] != nil || len(res[i]) != 1 {
			t.Fatalf("caller %d: %v %v", i, res[i], errs[i])
		}
		if v, _ := res[i][0].Get("context_length"); string(v) != "1048576" {
			t.Fatalf("caller %d context_length = %s", i, v)
		}
	}
	// mutating a returned snapshot cannot corrupt the cache
	res[0][0].Delete("future")
	res[0][0].SetRaw("id", []byte(`"mutated"`))
	snap, _ := e.cat.Snapshot()
	if id, _ := snap[0].Str("id"); id != "vendor/model" {
		t.Fatalf("cache id corrupted: %s", id)
	}
	if fut, ok := snap[0].Obj("future"); !ok {
		t.Fatal("cache lost the unknown upstream field")
	} else if v, _ := fut.Get("opaque"); string(v) != "true" {
		t.Fatalf("future.opaque = %s", v)
	}
}

func TestC_MODEL_048_restart_uses_cache_registers_cached_catalog_and_does_not_refetch(t *testing.T) {
	quiesce(t)
	e1 := newEnv(t, "", nil, testSource, 3600)
	f := &fetcher{docs: []string{`{"id":"vendor/model","context_length":1048576}`}}
	if _, err := e1.cat.Get(context.Background(), f.fetch); err != nil {
		t.Fatal(err)
	}
	e1.cat.Close()
	e1.db.Close()

	e2 := newEnv(t, e1.path, e1.clk, testSource, 3600)
	got, err := e2.cat.Get(context.Background(), f.fetch)
	if err != nil || len(got) != 1 {
		t.Fatalf("restart Get = %v, %v", got, err)
	}
	if v, _ := got[0].Get("context_length"); string(v) != "1048576" {
		t.Fatalf("restart context_length = %s", v)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("restart refetched: %d calls", f.calls.Load())
	}
	// the cached rows were registered into the local registry
	if _, ok := e2.local.Profile("nous/vendor/model"); !ok {
		t.Fatal("cached catalog not registered in the local registry")
	}
}

func TestC_MODEL_048_cache_from_another_endpoint_or_without_provenance_is_refetched(t *testing.T) {
	quiesce(t)
	e := newEnv(t, "", nil, testSource, 3600)
	legacy := mustObj(t, `{"id":"legacy-guess","context_length":131072}`)
	other := model.AnnotateCatalog(mustObj(t, `{"id":"different-endpoint","context_length":1048576}`), "https://elsewhere/models", e.clk.Sec(), 3600, model.ScopeProviderCatalog)
	if _, err := e.store.UpsertCatalog([]model.CatalogEntry{model.ObjectEntry(legacy), model.ObjectEntry(other)}, "mixed", 3600, false); err != nil {
		t.Fatal(err)
	}
	snap, err := e.cat.Snapshot()
	if err != nil || len(snap) != 0 {
		t.Fatalf("legacy/other-endpoint rows must be ignored: %v %v", ids(snap), err)
	}
	f := &fetcher{docs: []string{`{"id":"actual","context_length":65536}`}}
	got, err := e.cat.Get(context.Background(), f.fetch)
	if err != nil || len(got) != 1 {
		t.Fatalf("Get = %v %v", got, err)
	}
	if v, _ := got[0].Get("context_length"); string(v) != "65536" || f.calls.Load() != 1 {
		t.Fatalf("context_length=%s calls=%d", v, f.calls.Load())
	}
}

func TestC_MODEL_048_cold_failures_are_throttled_and_outage_keeps_last_good_with_original_age(t *testing.T) {
	quiesce(t)
	e := newEnv(t, "", nil, testSource, 3600)
	fail := &fetcher{err: &net.OpError{Op: "dial", Err: errors.New("controlled outage")}}
	for i := 0; i < 5; i++ {
		got, err := e.cat.Get(context.Background(), fail.fetch)
		if err != nil || len(got) != 0 {
			t.Fatalf("cold failing Get = %v %v", got, err)
		}
	}
	if fail.calls.Load() != 1 {
		t.Fatalf("5 failed Gets made %d fetches, want 1 (throttled)", fail.calls.Load())
	}
	// after the throttle window (min(60, ttl)) a non-forced attempt fetches again
	e.clk.Advance(61 * time.Second)
	if _, err := e.cat.Get(context.Background(), fail.fetch); err != nil {
		t.Fatal(err)
	}
	if fail.calls.Load() != 2 {
		t.Fatalf("after the window: %d fetches, want 2", fail.calls.Load())
	}

	good := &fetcher{docs: []string{`{"id":"vendor/model","context_window":131072}`}}
	e.clk.Advance(time.Second)
	if _, err := e.cat.Refresh(context.Background(), good.fetch, true); err != nil {
		t.Fatal(err)
	}
	old, _ := e.cat.Snapshot()
	ageBefore, ok, _ := e.store.CatalogAgeSec()
	if !ok {
		t.Fatal("no catalog age after a success")
	}
	e.clk.Advance(100 * time.Second)
	if _, err := e.cat.Refresh(context.Background(), fail.fetch, true); err != nil {
		t.Fatal(err)
	}
	after, _ := e.cat.Snapshot()
	if len(after) != 1 || string(after[0].Bytes()) != string(old[0].Bytes()) {
		t.Fatalf("last-good changed by a failed refresh:\n%s\n%s", old[0].Bytes(), after[0].Bytes())
	}
	ageAfter, _, _ := e.store.CatalogAgeSec()
	if ageAfter < ageBefore+99 || ageAfter > ageBefore+101 {
		t.Fatalf("age %v -> %v: the failure must not refresh the original age", ageBefore, ageAfter)
	}
	st := e.cat.Status()
	if state, _ := st.Str("state"); state != "stale" {
		t.Fatalf("state = %s", st.Bytes())
	}
	if v, _ := st.Get("stale"); string(v) != "true" {
		t.Fatalf("stale = %s", v)
	}
	le, ok := st.Obj("last_error")
	if !ok {
		t.Fatalf("no last_error: %s", st.Bytes())
	}
	if code, _ := le.Str("code"); code != "OSError" {
		t.Fatalf("last_error.code = %q, want OSError", code)
	}
	// no fetched content is ever stored; sanitize_error_detail("") is the two-character JSON text "" (a quirk)
	if d, _ := le.Str("detail"); d != `""` {
		t.Fatalf("last_error.detail = %q, want the sanitised empty detail", d)
	}
}

func TestC_MODEL_048_successful_full_snapshot_retires_absent_rows_and_registers_everywhere(t *testing.T) {
	quiesce(t)
	e := newEnv(t, "", nil, testSource, 3600)
	f := &fetcher{docs: []string{`{"id":"vendor/a","context_length":4096}`, `{"id":"vendor/b"}`, `"not-an-object"`, `{"no":"id"}`, `{"id":""}`}}
	got, err := e.cat.Refresh(context.Background(), f.fetch, true)
	if err != nil {
		t.Fatal(err)
	}
	if a := ids(got); len(a) != 2 || a[0] != "vendor/a" || a[1] != "vendor/b" {
		t.Fatalf("ids = %v (only dict entries with a truthy id are kept)", a)
	}
	// entries are annotated with context_metadata using the catalog source
	cm, ok := got[0].Obj("context_metadata")
	if !ok {
		t.Fatalf("no context_metadata: %s", got[0].Bytes())
	}
	if s, _ := cm.Str("source"); s != testSource {
		t.Fatalf("context_metadata.source = %q", s)
	}
	if v, _ := cm.Get("context_window"); string(v) != "4096" {
		t.Fatalf("context_metadata.context_window = %s", v)
	}
	// registered into the local registry
	for _, id := range []string{"nous/vendor/a", "nous/vendor/b"} {
		if _, ok := e.local.Profile(id); !ok {
			t.Fatalf("%s not registered", id)
		}
	}
	// scheduled to the central sink with the full entries and the runtime revision
	if e.sink.n() != 1 || e.sink.calls[0].Provider != "nous" || e.sink.calls[0].Revision != "runtime-catalog" || len(e.sink.calls[0].Models) != 2 {
		t.Fatalf("sink calls = %+v", e.sink.calls)
	}
	e.clk.Advance(time.Second)
	f2 := &fetcher{docs: []string{`{"id":"vendor/a"}`}}
	if _, err := e.cat.Refresh(context.Background(), f2.fetch, true); err != nil {
		t.Fatal(err)
	}
	listed, _ := e.store.GetIDs(false)
	if len(listed) != 1 || listed[0] != "vendor/a" {
		t.Fatalf("listed after a successful smaller snapshot = %v, want only vendor/a", listed)
	}
	if st := e.cat.Status(); func() string { s, _ := st.Str("state"); return s }() != "fresh" {
		t.Fatalf("status after success = %s", st.Bytes())
	}
}

func TestC_MODEL_048_empty_and_invalid_fetches_fail_with_the_original_messages(t *testing.T) {
	quiesce(t)
	e := newEnv(t, "", nil, testSource, 3600)
	for _, tc := range []struct {
		name  string
		docs  []string
		wantE error
	}{
		{"empty list", nil, ErrNoModels},
		{"no valid records", []string{`"x"`, `{"nameless":1}`, `42`}, ErrNoValidModels},
	} {
		e.clk.Advance(time.Minute)
		f := &fetcher{docs: tc.docs}
		got, err := e.cat.Refresh(context.Background(), f.fetch, true)
		if err != nil || len(got) != 0 {
			t.Fatalf("%s: %v %v", tc.name, got, err)
		}
		if ErrorCode(tc.wantE) != "ValueError" {
			t.Fatalf("%s: code", tc.name)
		}
		le, _ := e.cat.Status().Obj("last_error")
		if le == nil {
			t.Fatalf("%s: no last_error", tc.name)
		}
		if code, _ := le.Str("code"); code != "ValueError" {
			t.Fatalf("%s: code = %q", tc.name, code)
		}
	}
	if ErrNoModels.Error() != "catalog contains no models" || ErrNoValidModels.Error() != "catalog contains no valid model records" {
		t.Fatal("error messages changed")
	}
	if e.sink.n() != 0 {
		t.Fatal("a failed refresh must not reach the central registry")
	}
	// the failure never destroyed anything and a later success clears the error
	e.clk.Advance(time.Minute)
	ok := &fetcher{docs: []string{`{"id":"vendor/a"}`}}
	if _, err := e.cat.Refresh(context.Background(), ok.fetch, true); err != nil {
		t.Fatal(err)
	}
	if le, _ := e.cat.Status().Obj("last_error"); le != nil {
		t.Fatal("last_error not cleared by a successful refresh")
	}
}

func TestC_MODEL_048_stale_while_revalidate_serves_stale_immediately_with_one_background_refresh(t *testing.T) {
	quiesce(t)
	e := newEnv(t, "", nil, testSource, 3600)
	f := &fetcher{docs: []string{`{"id":"vendor/a"}`}}
	if _, err := e.cat.Get(context.Background(), f.fetch); err != nil {
		t.Fatal(err)
	}
	// fresh: no background refresh
	if _, err := e.cat.Get(context.Background(), f.fetch); err != nil || f.calls.Load() != 1 {
		t.Fatalf("fresh Get refetched: %d", f.calls.Load())
	}
	// age past the ttl: the stale snapshot comes back at once while ONE refresh runs
	e.clk.Advance(3601 * time.Second)
	slow := &fetcher{gate: make(chan struct{}), docs: []string{`{"id":"vendor/a"}`, `{"id":"vendor/new"}`}}
	start := time.Now()
	for i := 0; i < 10; i++ {
		got, err := e.cat.Get(context.Background(), slow.fetch)
		if err != nil || len(got) != 1 || ids(got)[0] != "vendor/a" {
			t.Fatalf("stale Get %d = %v %v", i, ids(got), err)
		}
	}
	if time.Since(start) > time.Second {
		t.Fatal("stale reads waited for the refresh")
	}
	waitFor(t, "background fetch", func() bool { return slow.calls.Load() >= 1 })
	if v, _ := e.cat.Status().Get("refreshing"); string(v) != "true" {
		t.Fatalf("refreshing = %s during the background refresh", v)
	}
	close(slow.gate)
	waitFor(t, "background refresh to publish", func() bool { s, _ := e.cat.Snapshot(); return len(s) == 2 })
	if c := slow.calls.Load(); c != 1 {
		t.Fatalf("10 stale reads started %d refreshes, want exactly 1", c)
	}
	waitFor(t, "refreshing to clear", func() bool { v, _ := e.cat.Status().Get("refreshing"); return string(v) == "false" })
}

func TestC_MODEL_048_close_cancels_the_background_refresh(t *testing.T) {
	quiesce(t)
	e := newEnv(t, "", nil, testSource, 60)
	f := &fetcher{docs: []string{`{"id":"vendor/a"}`}}
	if _, err := e.cat.Get(context.Background(), f.fetch); err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(2 * time.Hour)
	hang := &fetcher{gate: make(chan struct{})}
	if _, err := e.cat.Get(context.Background(), hang.fetch); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "background fetch", func() bool { return hang.calls.Load() == 1 })
	done := make(chan struct{})
	go func() { e.cat.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not cancel and join the background refresh")
	}
	// no refresh starts after Close
	e.clk.Advance(time.Hour)
	if _, err := e.cat.Get(context.Background(), hang.fetch); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if hang.calls.Load() != 1 {
		t.Fatal("a refresh started after Close")
	}
	e.cat.Close() // idempotent
}

func TestC_MODEL_048_status_unknown_when_the_store_cannot_answer(t *testing.T) {
	quiesce(t)
	e := newEnv(t, "", nil, testSource, 60)
	e.db.Close()
	st := e.cat.Status()
	if s, _ := st.Str("state"); s != "unknown" {
		t.Fatalf("status = %s", st.Bytes())
	}
	if v, _ := st.Get("stale"); string(v) != "true" {
		t.Fatalf("stale = %s", v)
	}
	if v, _ := st.Get("refreshing"); string(v) != "false" {
		t.Fatalf("refreshing = %s", v)
	}
}

func TestC_MODEL_048_ttl_is_floored_at_sixty_seconds(t *testing.T) {
	e := newEnv(t, "", nil, testSource, 5)
	if e.cat.TTLSec() != 60 {
		t.Fatalf("ttl = %v, want 60", e.cat.TTLSec())
	}
	if e.cat.Source() != testSource {
		t.Fatal("source")
	}
}

func TestC_RESPONSES_047_ten_concurrent_forced_refreshes_make_one_call(t *testing.T) {
	quiesce(t)
	e := newEnv(t, "", nil, testSource, 60)
	f := &fetcher{gate: make(chan struct{}), docs: []string{`{"id":"vendor/model","context_length":1048576}`}}
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.cat.Refresh(context.Background(), f.fetch, true); err != nil {
				t.Error(err)
			}
		}()
	}
	waitFor(t, "fetch start", func() bool { return f.calls.Load() >= 1 })
	time.Sleep(30 * time.Millisecond)
	close(f.gate)
	wg.Wait()
	if f.calls.Load() != 1 {
		t.Fatalf("10 concurrent forced refreshes made %d calls, want 1", f.calls.Load())
	}
}

func TestC_RESPONSES_047_openrouter_catalog_preserves_top_provider_and_top_level_limits_win(t *testing.T) {
	quiesce(t)
	orSource := OpenRouterSource("https://openrouter.ai/api/v1/")
	if orSource != "https://openrouter.ai/api/v1/models" {
		t.Fatalf("source = %q", orSource)
	}
	e := newEnv(t, "", nil, orSource, 21600)
	f := &fetcher{docs: []string{
		`{"id":"a/m","context_length":2000000,"top_provider":{"context_length":1000,"max_completion_tokens":512},"future":{"x":1}}`,
		`{"id":"b/m","top_provider":{"context_length":131072,"max_completion_tokens":4096}}`,
	}}
	got, err := e.cat.Refresh(context.Background(), f.fetch, true)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	// the original catalog entry is preserved (top_provider and unknown fields stay)
	if _, ok := got[0].Obj("top_provider"); !ok {
		t.Fatalf("top_provider dropped: %s", got[0].Bytes())
	}
	if _, ok := got[0].Obj("future"); !ok {
		t.Fatalf("future dropped: %s", got[0].Bytes())
	}
	// explicit top-level limit wins over the nested one; nested fills only when no top-level limit exists
	cm0, _ := got[0].Obj("context_metadata")
	if v, _ := cm0.Get("context_window"); string(v) != "2000000" {
		t.Fatalf("a/m context_window = %s, want the top-level 2000000", v)
	}
	cm1, _ := got[1].Obj("context_metadata")
	if v, _ := cm1.Get("context_window"); string(v) != "131072" {
		t.Fatalf("b/m context_window = %s, want nested top_provider 131072", v)
	}
	if v, _ := cm1.Get("max_output_tokens"); string(v) != "4096" {
		t.Fatalf("b/m max_output_tokens = %s", v)
	}
}

func TestC_MODEL_048_error_codes_follow_the_exception_class_names(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{ErrNoModels, "ValueError"},
		{context.DeadlineExceeded, "TimeoutError"},
		{&net.OpError{Op: "dial", Err: errors.New("x")}, "OSError"},
		{errors.New("whatever"), "Exception"},
		{&NamedError{Name: "KeyError", Msg: "k"}, "KeyError"},
	} {
		if got := ErrorCode(tc.err); got != tc.want {
			t.Errorf("ErrorCode(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// A registry outage (hung central registry) never delays the catalog refresh or discovery reads: the sink is the
// bounded, non-blocking regclient.
func TestC_CONTRACT_043_registry_outage_never_delays_catalog_refresh(t *testing.T) {
	quiesce(t)
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-gate:
		case <-r.Context().Done():
		}
	}))
	defer func() { close(gate); srv.CloseClientConnections(); srv.Close() }()
	rc := regclient.New(regclient.Config{BaseURL: srv.URL, Timeout: 30 * time.Second, DrainTimeout: 20 * time.Millisecond, QueueLimit: 10})
	defer rc.Close(context.Background())

	clk := newClock()
	e := newEnv(t, "", clk, testSource, 60)
	e.cat = New(e.store, e.local, rc, testSource, 60, Options{Now: clk.Now})
	defer e.cat.Close()
	f := &fetcher{docs: []string{`{"id":"vendor/a"}`}}
	start := time.Now()
	for i := 0; i < 50; i++ {
		clk.Advance(time.Minute)
		if got, err := e.cat.Refresh(context.Background(), f.fetch, true); err != nil || len(got) != 1 {
			t.Fatal(got, err)
		}
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Fatalf("50 refreshes against a hung registry took %v", el)
	}
	if st := rc.Stats(); st.QueueDepth > 10 {
		t.Fatalf("queue bound exceeded: %+v", st)
	}
}
