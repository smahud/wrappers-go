// Parity: openrouter/src/main.py:3511-3629 | OPENROUTER-043, OPENROUTER-044, OPENROUTER-045
package mgmt

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

// TestConcurrentManagementTrafficIsQuiescent drives the mounted surface over a real loopback server from many
// goroutines (under -race), mixing routes, rejections and upstream failures, then asserts that no goroutine,
// descriptor or connection is left behind and that every request got the answer its route defines.
func TestConcurrentManagementTrafficIsQuiescent(t *testing.T) {
	chk := inv.Start()
	tr := &http.Transport{}
	client := &http.Client{Transport: tr}
	s := newSvc(t, func(d *Deps) { d.Client = client })
	s.prov.program(func(n int, r recorded) step {
		if r.Method == http.MethodPost {
			return jsonStep(201, `{"key":"fake-new","data":{"hash":"nh"}}`)
		}
		return jsonStep(200, `{"data":[]}`)
	})
	front := httptest.NewServer(s.h)
	chk.BeforeCheck(func() {
		tr.CloseIdleConnections()
		front.CloseClientConnections()
	})
	fc := &http.Client{Transport: &http.Transport{}}
	chk.BeforeCheck(func() { fc.Transport.(*http.Transport).CloseIdleConnections() })

	do := func(method, path, body, tok string) int {
		req, err := http.NewRequest(method, front.URL+path, strings.NewReader(body))
		if err != nil {
			t.Error(err)
			return 0
		}
		if body == "" {
			req, _ = http.NewRequest(method, front.URL+path, nil)
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := fc.Do(req)
		if err != nil {
			t.Error(err)
			return 0
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				switch (i + j) % 6 {
				case 0:
					if st := do(http.MethodPost, "/openrouter/keys/list", `{"offset": 3}`, fakeMgmtTok); st != 200 {
						t.Errorf("list = %d", st)
					}
				case 1:
					if st := do(http.MethodPost, "/openrouter/keys/rotate", `{"old_key_hash":"h"}`, fakeMgmtTok); st != 200 {
						t.Errorf("rotate = %d", st)
					}
				case 2:
					if st := do(http.MethodGet, "/openrouter/keys/h", "", fakeMgmtTok); st != 200 {
						t.Errorf("get = %d", st)
					}
				case 3:
					if st := do(http.MethodDelete, "/openrouter/keys/h", "", "wrong"); st != 401 {
						t.Errorf("wrong token = %d", st)
					}
				case 4:
					if st := do(http.MethodPost, "/openrouter/keys/create", `{"x":`, fakeMgmtTok); st != 500 {
						t.Errorf("bad json = %d", st)
					}
				case 5:
					if st := do(http.MethodPatch, "/openrouter/keys/h", `{"disabled": true}`, fakeMgmtTok); st != 200 {
						t.Errorf("patch = %d", st)
					}
				}
			}
		}()
	}
	wg.Wait()
	front.Close()
	s.prov.srv.Close()
	chk.AssertQuiescent(t)
}
