// Parity: tests/e2e_runtime/mock_upstream.py:181-199 | DEPLOY-049, CONTRACT-051
package fault

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func sample() []Segment {
	return []Segment{
		{Data: []byte("data: {\"a\": \"héllo \U0001F44B\"}\r\n\r\n")},
		{Data: []byte("data: {\"b\": \"x\\\"y\"}\n\n"), Delay: 5 * time.Millisecond},
		{Data: []byte("data: [DONE]\n\n")},
	}
}

func TestEveryPlanPreservesBytesAndDelays(t *testing.T) {
	want := Join(sample())
	for _, p := range All(3) {
		got := Apply(p, sample())
		if !bytes.Equal(Join(got), want) {
			t.Fatalf("plan %s altered the stream", p.Name)
		}
		var delays time.Duration
		off, delayOff := 0, -1
		for _, s := range got {
			if s.Delay > 0 {
				delays += s.Delay
				delayOff = off
			}
			off += len(s.Data)
		}
		if delays != 5*time.Millisecond || delayOff != len(sample()[0].Data) {
			t.Errorf("plan %s moved or lost the delay: total %v at %d", p.Name, delays, delayOff)
		}
		for _, s := range got {
			if len(s.Data) == 0 {
				t.Errorf("plan %s produced an empty write", p.Name)
			}
		}
	}
}

func TestPlanShapes(t *testing.T) {
	if n := len(Apply(Natural(), sample())); n != 3 {
		t.Errorf("natural: %d writes", n)
	}
	if n := len(Apply(Whole(), sample())); n != 2 {
		t.Errorf("whole keeps the delay boundary: %d writes", n)
	}
	if n := len(Apply(Bytes(), sample())); n != len(Join(sample())) {
		t.Errorf("bytes: %d writes", n)
	}
	for _, s := range Apply(Fixed(5), sample()) {
		if len(s.Data) > 5 {
			t.Errorf("fixed(5) write of %d bytes", len(s.Data))
		}
	}
	// crlf: a write ends in CR and the next starts with LF
	cr := false
	segs := Apply(InsideCRLF(), sample())
	for i := 0; i+1 < len(segs); i++ {
		if bytes.HasSuffix(segs[i].Data, []byte("\r")) && bytes.HasPrefix(segs[i+1].Data, []byte("\n")) {
			cr = true
		}
	}
	if !cr {
		t.Error("InsideCRLF never split a CRLF")
	}
	// rune: some write starts with a continuation byte
	rn := false
	for _, s := range Apply(InsideRune(), sample()) {
		if s.Data[0]&0xC0 == 0x80 {
			rn = true
		}
	}
	if !rn {
		t.Error("InsideRune never split a rune")
	}
	// json string: a write ends inside a quoted string (odd number of unescaped quotes so far)
	segs = Apply(InsideJSONString(), []Segment{{Data: []byte(`data: {"key": "a long string value"}` + "\n\n")}})
	if len(segs) < 3 {
		t.Errorf("InsideJSONString produced %d writes", len(segs))
	}
	// At and Random determinism
	if n := len(Apply(At(4, 9, 9999, -1), sample())); n != 5 {
		t.Errorf("At(4,9): %d writes", n)
	}
	a, b := Apply(Random(11, 6), sample()), Apply(Random(11, 6), sample())
	if len(a) != len(b) {
		t.Error("Random is not deterministic")
	}
	if Apply(Natural(), nil) != nil {
		t.Error("empty input")
	}
}

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close(); <-done })
	return l.Addr().String()
}

func TestClientReadsFullAndAbortsAndSlowReads(t *testing.T) {
	gone := make(chan struct{}, 4)
	addr := serve(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Echo", string(b))
		w.WriteHeader(200)
		for i := 0; i < 200; i++ {
			if _, err := w.Write(bytes.Repeat([]byte("z"), 100)); err != nil {
				gone <- struct{}{}
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				gone <- struct{}{}
				return
			case <-time.After(time.Millisecond):
			}
		}
	})
	c := Client{Addr: addr}
	r, err := c.Do("POST", "/x", http.Header{"X-A": {"1"}}, []byte("ping"), Options{})
	if err != nil || r.Status != 200 || len(r.Body) != 20000 || r.Header.Get("X-Echo") != "ping" || ContentLengthOf(r.Header) != -1 {
		t.Fatalf("full read: %v %+v", err, r)
	}
	for _, m := range []AbortMode{AbortFIN, AbortRST} {
		r, err = c.Do("POST", "/x", nil, []byte("p"), Options{Abort: m, AfterBytes: 250})
		if err != nil || !r.Aborted || len(r.Body) != 250 {
			t.Fatalf("abort %d: %v %+v", m, err, r)
		}
		select {
		case <-gone:
		case <-time.After(3 * time.Second):
			t.Fatalf("server never saw abort %d", m)
		}
	}
	start := time.Now()
	r, err = c.Do("POST", "/x", nil, []byte("p"), Options{Abort: AbortFIN, AfterBytes: 300, SlowChunk: 100, SlowEvery: 20 * time.Millisecond})
	if err != nil || len(r.Body) != 300 || time.Since(start) < 40*time.Millisecond {
		t.Errorf("slow read: %v len %d in %v", err, len(r.Body), time.Since(start))
	}
}
