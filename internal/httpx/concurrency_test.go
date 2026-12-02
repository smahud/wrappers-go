// Parity: n/a (concurrency, drain and quiescence tests of the httpx stacks; contract tests are TestC_*)
package httpx

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

// 200 concurrent requests through each full stack: right outcomes, no data race, tracker back to zero and no
// goroutine or descriptor leak afterwards.
func TestStacks_200_concurrent_requests_leave_no_residue(t *testing.T) {
	chk := inv.Start()
	chk.FDSlack = 4
	apps := map[string]http.Handler{}
	var trackers []*Tracker
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	a.Limiter.rpm = 0
	apps["nvidia"] = a.H
	trackers = append(trackers, a.Tracker)
	o := newOpenRouter(t, defaultOR(), "BEARER_TOKEN", "tok")
	o.Limiter.rpm = 0
	apps["openrouter"] = o.H
	trackers = append(trackers, o.Tracker)
	n := newNous(t, "BEARER_TOKEN", "tok")
	n.Limiter.rpm = 0
	apps["nous"] = n.H
	trackers = append(trackers, n.Tracker)
	chk.InFlight("tracker", func() int {
		s := 0
		for _, tr := range trackers {
			s += tr.InFlight()
		}
		return s
	})
	var servers []interface{ Close() }
	for name, h := range apps {
		srv := listen(t, h)
		servers = append(servers, srv)
		var wg sync.WaitGroup
		var bad int32
		for i := 0; i < 200; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				var body string
				auth := "Bearer tok"
				want := 200
				switch i % 4 {
				case 1:
					auth, want = "Bearer nope", 401
				case 2:
					body, want = "[1]", 400
				case 3:
					body, want = strings.Repeat("x", 1200), 413
				}
				if body == "" {
					body = `{"model":"m"}`
				}
				req, _ := http.NewRequest("POST", srv.URL+"/v1/chat/completions", strings.NewReader(body))
				req.Header.Set("Authorization", auth)
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					atomic.AddInt32(&bad, 1)
					return
				}
				_, _ = io.Copy(io.Discard, res.Body)
				res.Body.Close()
				if res.StatusCode != want {
					atomic.AddInt32(&bad, 1)
				}
			}(i)
		}
		wg.Wait()
		if bad != 0 {
			t.Errorf("%s: %d of 200 requests had an unexpected outcome", name, bad)
		}
	}
	for _, s := range servers {
		s.Close()
	}
	chk.AssertQuiescent(t)
}

// A client that disconnects mid-stream leaves nothing behind and the tracker drains.
func TestStacks_client_abort_mid_stream_drains(t *testing.T) {
	chk := inv.Start()
	chk.FDSlack = 4
	a := newNvidia(t, "BEARER_TOKEN", "tok")
	chk.InFlight("tracker", a.Tracker.InFlight)
	srv := listen(t, a.H)
	for i := 0; i < 20; i++ {
		req, _ := http.NewRequest("POST", srv.URL+"/stream", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer tok")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 16)
		_, _ = res.Body.Read(buf)
		res.Body.Close() // abort
	}
	deadline := time.Now().Add(3 * time.Second)
	for a.Tracker.InFlight() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if a.Tracker.InFlight() != 0 {
		t.Fatalf("tracker still holds %d requests after the clients left", a.Tracker.InFlight())
	}
	srv.Close()
	chk.AssertQuiescent(t)
}
