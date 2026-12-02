// Parity: dashboard/app.py:604-643; dashboard/index.html:880-980,1960-1993 | DASHBOARD-026, DASHBOARD-035

package dashboardd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/inv"
	webdash "github.com/smahud/wrappers-go/web/dashboard"
)

// sseReader reads the dashboard stream frame by frame.
type sseReader struct {
	br *bufio.Reader
}

// frame returns the bytes up to and including the next blank line.
func (s *sseReader) frame(t *testing.T) []byte {
	t.Helper()
	var out []byte
	for {
		line, err := s.br.ReadBytes('\n')
		out = append(out, line...)
		if err != nil {
			return out
		}
		if string(line) == "\n" {
			return out
		}
	}
}

func openStream(t *testing.T, url string, hdr ...string) (*http.Response, *sseReader, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	stop := func() { cancel(); res.Body.Close() }
	t.Cleanup(stop)
	return res, &sseReader{br: bufio.NewReader(res.Body)}, stop
}

func TestC_DASHBOARD_026_status_stream_wire_format_and_headers(t *testing.T) {
	chk := inv.Start()
	w := fixtureWrappers()
	w["alpha"].(map[string]any)["upstream"] = "Café ünïcode"
	e := newEnv(t, w, func(c *Config) { c.StreamInterval = 25 * time.Millisecond })
	healthyWrapper(e.net, 19811)
	healthyWrapper(e.net, 19812)
	ts := fakeServe(t, e)

	res, sr, cancel := openStream(t, ts.URL+"/api/status/stream")
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream; charset=utf-8" {
		t.Fatalf("content-type %q", ct)
	}
	// The handler's Cache-Control: no-cache is overridden by the global middleware (DASHBOARD-002).
	for k, want := range map[string]string{"Cache-Control": "no-store", "X-Accel-Buffering": "no", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer"} {
		if got := res.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if first := sr.frame(t); string(first) != "retry: 3000\n\n" {
		t.Fatalf("first chunk = %q", first)
	}
	f1 := sr.frame(t)
	if !bytes.HasPrefix(f1, []byte("event: status\ndata: ")) || !bytes.HasSuffix(f1, []byte("\n\n")) {
		t.Fatalf("status frame = %.120q", f1)
	}
	data := bytes.TrimSuffix(bytes.TrimPrefix(f1, []byte("event: status\ndata: ")), []byte("\n\n"))
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil || !bytes.Equal(compact.Bytes(), data) {
		t.Fatalf("payload is not compact JSON (separators , and :): %v", err)
	}
	if !bytes.Contains(data, []byte("Café ünïcode")) || bytes.Contains(data, []byte(`\u00`)) {
		t.Fatal("ensure_ascii=false: non-ASCII must be sent as UTF-8")
	}
	var snap map[string]any
	if err := json.Unmarshal(data, &snap); err != nil {
		t.Fatal(err)
	}
	if snap["read_only"] != true || snap["counts"].(map[string]any)["active"] != float64(2) {
		t.Fatalf("snapshot: %v", snap["counts"])
	}
	// The next frame comes from the shared cache (fixed clock): same snapshot, no new probes.
	f2 := sr.frame(t)
	if !bytes.Equal(f1, f2) {
		t.Fatalf("second frame differs from the cached snapshot")
	}
	if e.net.count() != probeSet {
		t.Fatalf("%d probes for two frames, want one set of %d", e.net.count(), probeSet)
	}
	cancel()
	waitUntil(t, 3*time.Second, "stream handler to finish", func() bool { return e.srv.Tracker().InFlight() == 0 })
	ts.Close()
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_026_many_viewers_share_the_cache_and_credentials_travel_by_header(t *testing.T) {
	chk := inv.Start()
	e := healthyEnv(t, func(c *Config) { c.StreamInterval = 20 * time.Millisecond })
	ts := fakeServe(t, e)
	var wg sync.WaitGroup
	var cancels []context.CancelFunc
	var mu sync.Mutex
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// The query string is ignored: credentials are header-only (EventSource cannot send them).
			_, sr, cancel := openStream(t, ts.URL+"/api/status/stream?token=nope&authorization=nope", "Authorization", "Bearer viewer")
			mu.Lock()
			cancels = append(cancels, cancel)
			mu.Unlock()
			if string(sr.frame(t)) != "retry: 3000\n\n" {
				t.Error("no retry preamble")
			}
			for j := 0; j < 2; j++ {
				if f := sr.frame(t); !bytes.HasPrefix(f, []byte("event: status\n")) {
					t.Errorf("frame %d = %.60q", j, f)
				}
			}
		}()
	}
	wg.Wait()
	if n := e.net.count(); n != probeSet {
		t.Fatalf("6 viewers x 2 frames produced %d probes, want one set (%d)", n, probeSet)
	}
	for _, c := range e.net.snapshot() {
		if c.Header["authorization"] == nil || c.Header["authorization"][0] != "Bearer viewer" {
			t.Fatalf("probe %d %s lacks the header credential", c.Port, c.Path)
		}
		if strings.Contains(c.Query, "nope") {
			t.Fatalf("query credential forwarded: %q", c.Query)
		}
	}
	for _, c := range cancels {
		c()
	}
	waitUntil(t, 3*time.Second, "all streams to finish", func() bool { return e.srv.Tracker().InFlight() == 0 })
	ts.Close()
	chk.AssertQuiescent(t)
}

const streamErrorFrame = "event: error\ndata: {\"message\":\"status stream unavailable\"}\n\n"

func TestC_DASHBOARD_026_failures_emit_one_generic_error_event_and_end_the_stream(t *testing.T) {
	chk := inv.Start()
	// An unusable wrappers.json is detected inside the generator: 200, the retry preamble, then the error event.
	e := healthyEnv(t, func(c *Config) { c.StreamInterval = 20 * time.Millisecond })
	writeRaw(t, e.dir, "{not json")
	ts := fakeServe(t, e)
	res, sr, stop1 := openStream(t, ts.URL+"/api/status/stream")
	if res.StatusCode != 200 {
		t.Fatalf("status %d (the original answers 200 and reports the failure in-band)", res.StatusCode)
	}
	if string(sr.frame(t)) != "retry: 3000\n\n" {
		t.Fatal("no preamble")
	}
	if f := sr.frame(t); string(f) != streamErrorFrame {
		t.Fatalf("error frame = %q", f)
	}
	if rest, _ := io.ReadAll(sr.br); len(rest) != 0 {
		t.Fatalf("stream continued after the error: %q", rest)
	}
	if strings.Contains(streamErrorFrame, "Authoritative") {
		t.Fatal("details leaked")
	}

	// The scope breaking mid-stream: one status frame, then the same single error event, then end of stream.
	writeWrappers(t, e.dir, fixtureWrappers(), nil)
	e.clk.Advance(time.Minute)
	_, sr2, stop2 := openStream(t, ts.URL+"/api/status/stream")
	sr2.frame(t)
	if f := sr2.frame(t); !bytes.HasPrefix(f, []byte("event: status\n")) {
		t.Fatalf("expected a status frame, got %.60q", f)
	}
	writeRaw(t, e.dir, `{"wrappers":{}}`)
	if f := sr2.frame(t); string(f) != streamErrorFrame {
		t.Fatalf("mid-stream failure frame = %q", f)
	}
	if rest, _ := io.ReadAll(sr2.br); len(rest) != 0 {
		t.Fatalf("stream continued after the error: %q", rest)
	}

	// A refresh that raises (non-integer registry port) is also reported without detail.
	w := fixtureWrappers()
	w["model-registry"] = map[string]any{"status": "pending", "port": "abc"}
	writeWrappers(t, e.dir, w, nil)
	_, sr3, stop3 := openStream(t, ts.URL+"/api/status/stream")
	sr3.frame(t)
	if f := sr3.frame(t); string(f) != streamErrorFrame {
		t.Fatalf("raising refresh frame = %q", f)
	}
	waitUntil(t, 3*time.Second, "streams to finish", func() bool { return e.srv.Tracker().InFlight() == 0 })
	stop1()
	stop2()
	stop3()
	ts.Close()
	chk.AssertQuiescent(t)
}

func TestC_DASHBOARD_026_client_disconnect_stops_the_loop_and_releases_everything(t *testing.T) {
	chk := inv.Start()
	e := healthyEnv(t, func(c *Config) { c.StreamInterval = 15 * time.Millisecond })
	ts := fakeServe(t, e)
	_, sr, cancel := openStream(t, ts.URL+"/api/status/stream")
	sr.frame(t)
	sr.frame(t)
	cancel()
	waitUntil(t, 3*time.Second, "handler to observe the disconnect", func() bool { return e.srv.Tracker().InFlight() == 0 })
	// Nothing keeps producing snapshots for a viewer that is gone, even after the cache would expire.
	e.clk.Advance(time.Minute)
	n := e.net.count()
	time.Sleep(120 * time.Millisecond)
	if e.net.count() != n {
		t.Fatal("probes continued after the viewer disconnected")
	}
	if p, x, s := e.srv.SlotsFree(); p != 8 || x != 8 || s != 8 {
		t.Fatalf("slots = %d %d %d", p, x, s)
	}
	ts.Close()
	chk.AssertQuiescent(t)
}

// TestC_DASHBOARD_035_unchanged_page_matches_the_server_contract pins what the unchanged page relies on: the
// request paths, the frame format it parses, the storage keys it reads and the snapshot fields it consumes.
func TestC_DASHBOARD_035_unchanged_page_matches_the_server_contract(t *testing.T) {
	html := string(webdash.IndexHTML)
	for _, want := range []string{
		"fetch('/api/status',{headers:getAuthHeaders(),cache:'no-store'})",
		"fetch('/api/status/stream',{headers:getAuthHeaders(),cache:'no-store'})",
		"setTimeout(connectSSE,5000)",               // reconnect after 5 s
		"setInterval(refreshUnifiedFallback,15000)", // polling fallback every 15 s
		"'unified-dashboard-token'", "'wrapper-bearer'", "'wrapper-theme'",
		"function getAuthHeaders()", "function parseUnifiedSSE",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page no longer contains %q", want)
		}
	}
	if strings.Contains(html, "new EventSource") {
		t.Error("the page must use fetch streaming, not EventSource")
	}
	// The page splits frames on a blank line, reads `event:`/`data:` lines and acts on `status` and `error`.
	for _, want := range []string{"buffer.indexOf('\\n\\n')", "line.startsWith('event:')", "line.startsWith('data:')",
		"item.event==='status'", "item.event==='error'"} {
		if !strings.Contains(html, want) {
			t.Errorf("page lacks the frame handling %q", want)
		}
	}

	// The fields the page reads exist in the server's snapshot with the right shapes.
	e := healthyEnv(t, nil)
	e.net.body(19811, "/metrics/models", 200, map[string]any{"models": []any{map[string]any{"model": "m-1", "requests": 3}}})
	e.net.body(19811, "/metrics/activity", 200, map[string]any{"rows": []any{map[string]any{"model": "m-1"}}})
	e.net.body(19811, "/metrics/chart/hourly", 200, map[string]any{"data": []any{map[string]any{"hour": 1, "requests": 2}}})
	e.net.body(8787, "/models", 200, map[string]any{"models": []any{map[string]any{"id": "f-1"}}})
	snap := e.status()
	card := findCard(t, snap, "alpha")
	tel, ok := card["telemetry"].(map[string]any)
	if !ok {
		t.Fatal("no telemetry object")
	}
	for _, k := range []string{"usage", "models", "activity", "chart_hourly"} {
		if _, ok := tel[k]; !ok {
			t.Errorf("telemetry.%s missing", k)
		}
	}
	if _, ok := tel["models"].([]any); !ok {
		t.Error("telemetry.models must be an array")
	}
	if rows, _ := tel["activity"].(map[string]any)["rows"].([]any); len(rows) != 1 {
		t.Errorf("telemetry.activity.rows = %v", tel["activity"])
	}
	if pts, _ := tel["chart_hourly"].(map[string]any)["data"].([]any); len(pts) != 1 {
		t.Errorf("telemetry.chart_hourly.data = %v", tel["chart_hourly"])
	}
	mf := snap["model_planes"].(map[string]any)["model_fetcher"].(map[string]any)
	if ms, _ := mf["models"].([]any); len(ms) != 1 {
		t.Errorf("model_planes.model_fetcher.models = %v", mf["models"])
	}
	if _, ok := snap["counts"].(map[string]any); !ok {
		t.Error("counts missing")
	}
	// Every identifier the page dereferences on a snapshot is a field the server renders.
	for _, ident := range regexp.MustCompile(`snapshot\.(\w+)`).FindAllStringSubmatch(html, -1) {
		if _, ok := snap[ident[1]]; !ok {
			t.Errorf("the page reads snapshot.%s, which the server does not send", ident[1])
		}
	}
}
