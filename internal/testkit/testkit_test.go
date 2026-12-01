// Parity: docs/architecture/CORE_V2_DESIGN.md:277-282,305-308 | DEPLOY-049, CONTRACT-051
package testkit

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/fault"
	"github.com/smahud/wrappers-go/internal/testkit/inv"
	"github.com/smahud/wrappers-go/internal/testkit/mockup"
)

func TestHarnessProxyRoundTripIsQuiescent(t *testing.T) {
	h := New(t, mockup.Config{})
	keys := []string{"fake-nvidia-k1", "fake-nvidia-k2"}
	h.Secrets(keys...)
	h.Mock.OnCall(mockup.RateLimit("1"))
	// a toy proxy: retries once with the second key, forwarding the body unchanged
	proxy := h.Serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		for _, k := range keys {
			req, _ := http.NewRequest("POST", h.Mock.URL()+r.URL.Path, strings.NewReader(string(body)))
			req.Header.Set("Authorization", "Bearer "+k)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				w.WriteHeader(502)
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 429 {
				continue
			}
			w.WriteHeader(resp.StatusCode)
			w.Write(b)
			return
		}
		w.WriteHeader(429)
	}))
	r, err := fault.Client{Addr: proxy.Addr}.Do("POST", "/v1/chat/completions", http.Header{"Authorization": {"Bearer local-token"}},
		[]byte(`{"model": "mock/normal", "stream": false}`), fault.Options{})
	if err != nil || r.Status != 200 {
		t.Fatalf("%v %+v", err, r)
	}
	h.Local.AssertClean(t, "client response", r.Body)
	reqs := h.Mock.Inference()
	if len(reqs) != 2 || inv.DistinctKeys(reqs) != 2 {
		t.Fatalf("want two attempts with two keys, got %d", len(reqs))
	}
	inv.AssertRetryIdentical(t, reqs)
	inv.AssertExactModel(t, reqs, "mock/normal")
	inv.AssertNoLocalCredentials(t, reqs, "local-token")
	if err := proxy.Shutdown(time.Second); err != nil {
		t.Fatal(err)
	}
}
