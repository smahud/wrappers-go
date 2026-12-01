// Parity: docs/architecture/CORE_V2_DESIGN.md:305-308 | KEYPOOL-045, CONTRACT-051
package inv

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/testkit/fault"
	"github.com/smahud/wrappers-go/internal/testkit/mockup"
)

// recorder is a TB that collects failures instead of failing the test.
type recorder struct{ errs []string }

func (r *recorder) Helper() {}
func (r *recorder) Errorf(f string, a ...interface{}) {
	r.errs = append(r.errs, fmt.Sprintf(f, a...))
}

func quick() *Checker { c := Start(); c.Settle = 150 * time.Millisecond; return c }

func has(vs []Violation, kind string) bool {
	for _, v := range vs {
		if v.Kind == kind {
			return true
		}
	}
	return false
}

func TestCleanSystemIsQuiescent(t *testing.T) {
	c := quick()
	var inflight int64
	c.InFlight("pool", func() int { return int(atomic.LoadInt64(&inflight)) })
	c.Counter("wrapper_lease_leaks_total", func() int64 { return 0 })
	rec := &recorder{}
	c.AssertQuiescent(rec)
	if len(rec.errs) != 0 {
		t.Fatalf("clean system reported: %v", rec.errs)
	}
}

func TestLeakedLeaseFails(t *testing.T) {
	c := quick()
	var inflight int64 = 1
	c.InFlight("nvidia pool", func() int { return int(atomic.LoadInt64(&inflight)) })
	var leaks int64 = 2
	c.Counter("wrapper_lease_leaks_total", func() int64 { return atomic.LoadInt64(&leaks) })
	rec := &recorder{}
	c.AssertQuiescent(rec)
	if len(rec.errs) != 2 || !strings.Contains(rec.errs[0], "nvidia pool in_flight") || !strings.Contains(rec.errs[1], "wrapper_lease_leaks_total") {
		t.Fatalf("leaked lease not reported: %v", rec.errs)
	}
	atomic.StoreInt64(&inflight, 0)
	atomic.StoreInt64(&leaks, 0)
	rec = &recorder{}
	c.AssertQuiescent(rec)
	if len(rec.errs) != 0 {
		t.Fatalf("after release: %v", rec.errs)
	}
}

func TestLeakedGoroutineFailsAndRecovers(t *testing.T) {
	c := quick()
	stop := make(chan struct{})
	go func() { <-stop }()
	v := c.Check()
	if !has(v, "goroutine") {
		t.Fatalf("leaked goroutine not detected: %v", v)
	}
	if !strings.Contains(v[0].Detail, "created by") {
		t.Errorf("detail lacks creator: %s", v[0].Detail)
	}
	close(stop)
	if v := c.Check(); len(v) != 0 {
		t.Fatalf("goroutine exited but still reported: %v", v)
	}
}

func TestLeakedMockConnectionFails(t *testing.T) {
	m, err := mockup.New(mockup.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	c := quick()
	c.WatchMock(m)
	conn, err := net.Dial("tcp", m.Addr())
	if err != nil {
		t.Fatal(err)
	}
	// an idle open connection (no request sent) is a leaked connection
	if !waitUntil(time.Second, func() bool { return m.Conns().Open == 1 }) {
		t.Fatal("mock never accepted the connection")
	}
	v := c.Check()
	if !has(v, "mock-conn") {
		t.Fatalf("leaked connection not detected: %v", v)
	}
	conn.Close()
	if v := c.Check(); has(v, "mock-conn") {
		t.Fatalf("closed connection still reported: %v", v)
	}
}

func waitUntil(d time.Duration, f func() bool) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if f() {
			return true
		}
		time.Sleep(2 * time.Millisecond)
	}
	return f()
}

func TestLeakedFileDescriptorFails(t *testing.T) {
	if fdCount() < 0 {
		t.Skip("no /proc/self/fd")
	}
	c := quick()
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	if v := c.Check(); !has(v, "fd") {
		t.Fatalf("leaked descriptor not detected: %v", v)
	}
	f.Close()
	if v := c.Check(); has(v, "fd") {
		t.Fatalf("closed descriptor still reported: %v", v)
	}
	c.FDSlack = 1
	f, _ = os.Open(os.DevNull)
	if v := c.Check(); has(v, "fd") {
		t.Fatalf("slack not honoured: %v", v)
	}
	f.Close()
}

func TestIdleClientConnectionsAreClosedBeforeChecking(t *testing.T) {
	m, err := mockup.New(mockup.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	c := quick()
	c.WatchMock(m)
	resp, err := http.Get(m.URL() + "/v1/models") // keep-alive connection returns to the default transport
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if v := c.Check(); len(v) != 0 {
		t.Fatalf("idle keep-alive connection reported as leak: %v", v)
	}
}

func TestSecretScannerFindsInjectedKeyInResponseAndLog(t *testing.T) {
	const key = "fake-nvidia-k1-SECRETVALUE"
	sc := NewScanner(key)
	// a response body that leaks the key
	m, err := mockup.New(mockup.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.OnCall(mockup.Respond(200, `{"error":{"message":"bad key `+key+`"}}`))
	r, err := fault.Client{Addr: m.Addr()}.Do("POST", "/v1/chat/completions", http.Header{}, []byte(`{"model":"m"}`), fault.Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	sc.AssertClean(rec, "response body", r.Body)
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "response body") {
		t.Fatalf("response leak not found: %v", rec.errs)
	}
	if strings.Contains(rec.errs[0], key) {
		t.Fatal("the finding message itself leaks the secret")
	}
	// a log line
	log := "2026-12-01 INFO started\n2026-12-01 WARN upstream said Authorization: Bearer " + key + "\n"
	fs := sc.ScanLines("log", strings.NewReader(log))
	if len(fs) == 0 || fs[0].Offset != 2 {
		t.Fatalf("log leak not found on line 2: %+v", fs)
	}
	// header
	h := http.Header{}
	h.Set("X-Debug", key)
	rec = &recorder{}
	sc.AssertHeaderClean(rec, "response", h)
	if len(rec.errs) != 1 {
		t.Fatalf("header leak not found: %v", rec.errs)
	}
	// clean data passes
	rec = &recorder{}
	sc.AssertClean(rec, "body", []byte(`{"ok": true, "key": "fak***"}`))
	if len(rec.errs) != 0 {
		t.Fatalf("false positive: %v", rec.errs)
	}
}

func TestSecretScannerEncodingsAndShapes(t *testing.T) {
	const key = "fake/key+with=odd\"chars"
	sc := NewScanner(key, "  ", "")
	for name, data := range map[string]string{
		"json-escaped": `{"k":"fake\/key+with=odd\"chars"}`,
		"url-escaped":  "k=fake%2Fkey%2Bwith%3Dodd%22chars",
		"raw":          "x " + key + " y",
		"base64":       "Zg==" + "ZmFrZS9rZXkrd2l0aD1vZGQiY2hhcnM=",
	} {
		if len(sc.Scan(name, []byte(data))) == 0 {
			t.Errorf("%s form not detected", name)
		}
	}
	for _, shaped := range []string{"nvapi-abcdefghijklmnopqrstuvwxyz0123", "sk-or-v1-0123456789abcdef0123", "sk-abcdefghijklmnopqrstuvwxyz"} {
		fs := NewScanner().Scan("body", []byte("leak "+shaped))
		if len(fs) == 0 || fs[0].Form != "pattern" || strings.Contains(fs[0].Masked, shaped) {
			t.Errorf("shape %s: %+v", shaped, fs)
		}
	}
	if len(NewScanner().Scan("body", []byte("fake-nvidia-k1 sk-short"))) != 0 {
		t.Error("fake keys and short strings must not match the real-key shapes")
	}
}

func req(seq int, key, model, body string, extra ...string) mockup.Request {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+key)
	h.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(extra); i += 2 {
		h.Set(extra[i], extra[i+1])
	}
	return mockup.Request{Seq: seq, Method: "POST", Path: "/v1/chat/completions", Header: h, Body: []byte(body), Model: model, KeyLabel: mockup.KeyLabel(key)}
}

func TestRetryInvariant(t *testing.T) {
	ok := []mockup.Request{req(1, "k1", "m", "{a}"), req(2, "k2", "m", "{a}"), req(3, "k3", "m", "{a}")}
	if v := RetryViolations(ok); len(v) != 0 {
		t.Fatalf("clean retries flagged: %v", v)
	}
	if DistinctKeys(ok) != 3 {
		t.Error("DistinctKeys")
	}
	bad := []mockup.Request{req(1, "k1", "m", "{a}"), req(2, "k2", "other", "{a }", "X-Extra", "1")}
	v := strings.Join(RetryViolations(bad), "|")
	for _, want := range []string{"body bytes differ", "model", "header X-Extra differs"} {
		if !strings.Contains(v, want) {
			t.Errorf("missing %q in %s", want, v)
		}
	}
	if v := RetryViolations(bad[:1]); v != nil {
		t.Error("single attempt")
	}
	if v := RetryViolations(bad, "x-extra"); strings.Contains(strings.Join(v, "|"), "X-Extra") {
		t.Error("ignored header still reported")
	}
	rec := &recorder{}
	AssertRetryIdentical(rec, bad)
	AssertExactModel(rec, bad, "m")
	if len(rec.errs) < 4 {
		t.Errorf("assertions did not fail: %v", rec.errs)
	}
}

func TestLocalCredentialLeakDetection(t *testing.T) {
	ok := []mockup.Request{req(1, "fake-upstream-k1", "m", `{"messages":[]}`)}
	if v := LocalCredentialLeaks(ok, "local-bearer-token"); len(v) != 0 {
		t.Fatalf("flagged: %v", v)
	}
	leak := []mockup.Request{req(1, "fake-upstream-k1", "m", `{"note":"local-bearer-token"}`, "X-Forwarded-Authorization", "Bearer local-bearer-token")}
	v := LocalCredentialLeaks(leak, "local-bearer-token")
	if len(v) != 2 {
		t.Fatalf("want header and body leak, got %v", v)
	}
	rec := &recorder{}
	AssertNoLocalCredentials(rec, leak, "local-bearer-token")
	if len(rec.errs) != 2 {
		t.Errorf("assert: %v", rec.errs)
	}
	for _, e := range rec.errs {
		if strings.Contains(e, "local-bearer-token") {
			t.Error("finding leaks the credential")
		}
	}
}
