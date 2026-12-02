// Parity: tests/test_streaming_response_cleanup.py:30-120, tests/test_nvidia_stream_ownership.py:195-282, tests/test_nous_stream_transport_cleanup.py:352-416, tests/e2e_runtime/soak.py:36-106 | STREAMING-038, STREAMING-039, STREAMING-014, STREAMING-015, CONTRACT-021
package pump

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/httpx"
	"github.com/smahud/wrappers-go/internal/testkit/fault"
	"github.com/smahud/wrappers-go/internal/testkit/inv"
)

// randSrc is an upstream that yields n chunks with small random delays, then ends with err (nil: EOF). A Read in
// progress is unblocked by Close, like a real response body.
type randSrc struct {
	rng    *rand.Rand
	seed   int64
	n      int // total chunks (generated lazily so an "endless" upstream costs nothing)
	i      int
	cur    string
	err    error
	closed chan struct{}
	once   sync.Once
	delay  int // max microseconds between chunks
}

func newRandSrc(seed int64, n int, err error) *randSrc {
	return &randSrc{rng: rand.New(rand.NewSource(seed)), seed: seed, n: n, err: err, closed: make(chan struct{}), delay: 300}
}

func chunkOf(seed int64, i int) string {
	return fmt.Sprintf("data: {\"i\":%d,\"s\":%q}\n\n", i, strings.Repeat("z", int((seed*31+int64(i)*17)%200)))
}

// wire is the whole upstream byte stream of a finite source.
func (s *randSrc) wire() string {
	var b strings.Builder
	for i := 0; i < s.n; i++ {
		b.WriteString(chunkOf(s.seed, i))
	}
	return b.String()
}

func (s *randSrc) Read(p []byte) (int, error) {
	if d := s.rng.Intn(s.delay + 1); d > 0 {
		select {
		case <-time.After(time.Duration(d) * time.Microsecond):
		case <-s.closed:
			return 0, io.ErrClosedPipe
		}
	}
	select {
	case <-s.closed:
		return 0, io.ErrClosedPipe
	default:
	}
	if s.cur == "" && s.i < s.n {
		s.cur = chunkOf(s.seed, s.i)
		s.i++
	}
	if s.cur != "" {
		n := copy(p, s.cur)
		s.cur = s.cur[n:]
		return n, nil
	}
	if s.err == nil {
		return 0, io.EOF
	}
	return 0, s.err
}

func (s *randSrc) close() { s.once.Do(func() { close(s.closed) }) }

// TestC_STREAMING_039_5000_concurrent_streams_random_aborts: 5000 streams (up to 3000 alive at the same time, native and translated) with
// random client aborts (context cancel, write failure), upstream failures and clean ends. Every stream releases
// its source exactly once, in_flight returns to 0, clean native streams are byte-identical to the upstream, and no
// goroutine survives (run under -race).
func TestC_STREAMING_039_5000_concurrent_streams_random_aborts(t *testing.T) {
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })
	const n = 5000
	var inFlight, closes, badCloses, finishes, clean, bytesMismatch int64
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3000) // up to 3000 live streams at once (6000 goroutines): the race detector aborts at 8128
	boom := errors.New("upstream reset")
	for i := 0; i < n; i++ {
		i := i
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			rng := rand.New(rand.NewSource(int64(i) * 7919))
			nChunks := 1 + rng.Intn(12)
			kind := rng.Intn(6)
			var upErr error
			if kind == 1 {
				upErr = boom
			}
			src := newRandSrc(int64(i), nChunks, upErr)
			wantWire := src.wire() // Read consumes the chunks, so capture the expected bytes first
			cancelAfter := time.Duration(rng.Intn(1500)) * time.Microsecond
			var calls int32
			atomic.AddInt64(&inFlight, 1)
			s := Source{Body: src, Close: func() {
				if atomic.AddInt32(&calls, 1) != 1 {
					atomic.AddInt64(&badCloses, 1)
				}
				atomic.AddInt64(&closes, 1)
				atomic.AddInt64(&inFlight, -1)
				src.close()
			}}
			rec := newRecW()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch kind {
			case 2: // client write failure after k writes
				rec.failAfter = rng.Intn(nChunks + 1)
			case 3: // context cancelled at a random moment
				go func() {
					time.Sleep(cancelAfter)
					cancel()
				}()
			case 4: // context already cancelled
				cancel()
			}
			o := Opts{Ctx: ctx, NoAbort: true, Usage: UsageMode(rng.Intn(3)), OnFinish: func(Outcome, error) { atomic.AddInt64(&finishes, 1) }}
			var out Outcome
			var err error
			translated := i%2 == 1
			if translated {
				out, err = Translated(hw(rec), 200, nil, s, &stubTx{echo: true, onEOF: "data: end\n\n"}, o)
			} else {
				out, err = Native(hw(rec), 200, nil, s, o)
			}
			if atomic.LoadInt32(&calls) != 1 {
				atomic.AddInt64(&badCloses, 1)
			}
			if kind == 0 || kind == 5 { // clean streams: bytes equal the upstream (native) or the echo plus terminal
				atomic.AddInt64(&clean, 1)
				want := wantWire
				if translated {
					want += "data: end\n\n"
				}
				if err != nil || out.End != EndEOF || string(rec.body()) != want {
					atomic.AddInt64(&bytesMismatch, 1)
				}
			}
		}()
	}
	wg.Wait()
	if atomic.LoadInt64(&inFlight) != 0 || atomic.LoadInt64(&closes) != n || atomic.LoadInt64(&badCloses) != 0 {
		t.Fatalf("in_flight %d closes %d (want %d) bad %d", inFlight, closes, n, badCloses)
	}
	if atomic.LoadInt64(&finishes) != n {
		t.Fatalf("OnFinish ran %d times for %d streams", finishes, n)
	}
	if clean == 0 || bytesMismatch != 0 {
		t.Fatalf("clean %d mismatches %d", clean, bytesMismatch)
	}
}

// TestC_STREAMING_015_real_connections_random_aborts: many concurrent real connections to an httptest server, a
// third of them reset by the client mid-body and a third hit by an upstream failure mid-body (the server aborts the
// connection, the client sees a truncated chunked body). Every source is closed exactly once and nothing leaks.
func TestC_STREAMING_015_real_connections_random_aborts(t *testing.T) {
	chk := inv.Start()
	t.Cleanup(func() { chk.AssertQuiescent(t) })
	var inFlight, badCloses int64
	var handlers sync.WaitGroup
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		handlers.Add(1)
		defer handlers.Done()
		var seed int64
		fmt.Sscanf(r.URL.Query().Get("s"), "%d", &seed)
		mode := int(seed % 3) // 0 clean, 1 upstream failure mid-body, 2 endless (client aborts)
		var upErr error
		chunks := 6
		if mode == 1 {
			upErr = errors.New("reset by peer")
		}
		if mode == 2 {
			chunks = 100000
		}
		src := newRandSrc(seed, chunks, upErr)
		src.delay = 50
		var calls int32
		atomic.AddInt64(&inFlight, 1)
		s := Source{Body: src, Close: func() {
			if atomic.AddInt32(&calls, 1) != 1 {
				atomic.AddInt64(&badCloses, 1)
			}
			atomic.AddInt64(&inFlight, -1)
			src.close()
		}}
		_, _ = Native(httpx.NewWriter(rw), 200, nil, s, Opts{Ctx: r.Context()})
	}))
	t.Cleanup(srv.Close)
	const n = 300
	var wg sync.WaitGroup
	var bad int64
	sem := make(chan struct{}, 60)
	for i := 0; i < n; i++ {
		i := i
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			cl := fault.Client{Addr: srv.Listener.Addr().String()}
			o := fault.Options{}
			if i%3 == 2 {
				o = fault.Options{Abort: fault.AbortRST, AfterBytes: 500 + i}
			}
			resp, err := cl.Do("GET", fmt.Sprintf("/?s=%d", i), nil, nil, o)
			if err != nil {
				atomic.AddInt64(&bad, 1)
				return
			}
			switch i % 3 {
			case 0:
				if resp.TruncatedErr != nil || !strings.HasPrefix(string(resp.Body), "data: ") || resp.Status != 200 {
					atomic.AddInt64(&bad, 1)
				}
			case 1: // truncated: the chunked terminator never arrives
				if resp.TruncatedErr == nil {
					atomic.AddInt64(&bad, 1)
				}
			case 2:
				if !resp.Aborted {
					atomic.AddInt64(&bad, 1)
				}
			}
		}()
	}
	wg.Wait()
	deadline := time.Now().Add(10 * time.Second)
	for atomic.LoadInt64(&inFlight) != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	handlers.Wait()
	if atomic.LoadInt64(&bad) != 0 || atomic.LoadInt64(&inFlight) != 0 || atomic.LoadInt64(&badCloses) != 0 {
		t.Fatalf("client violations %d, in_flight %d, double closes %d", bad, inFlight, badCloses)
	}
}
