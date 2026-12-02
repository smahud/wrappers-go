// Parity: dashboard/app.py:24,235-243,247-270,298-319,678-706 | DASHBOARD-009, DASHBOARD-010, DASHBOARD-011, DASHBOARD-031

package dashboardd

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

// Limits of the shared upstream client (DASHBOARD-009/010/031).
const (
	maxBody        = 4 * 1024 * 1024 // MAX_BODY for proxied bodies
	probeLimit     = 1024 * 1024     // default per-probe body cap
	modelsLimit    = 2 * 1024 * 1024 // /v1/models and /v1/capabilities
	activityLimit  = 512 * 1024      // /metrics/activity and /metrics/chart/hourly
	fetcherLimit   = 4 * 1024 * 1024 // model-fetcher /models
	readChunk      = 64 * 1024
	connectTimeout = 1500 * time.Millisecond
)

// timeouts is an aiohttp ClientTimeout: total bounds the whole exchange (0 = none), sockRead bounds the wait for
// response headers and the gap between body chunks.
type timeouts struct {
	total    time.Duration
	sockRead time.Duration
}

// Timeouts of the original: status probes 4 s / 3 s, proxy 8 s / 5 s, /events none / 45 s.
type Timeouts struct {
	ProbeTotal, ProbeSockRead time.Duration
	ProxyTotal, ProxySockRead time.Duration
	EventsSockRead            time.Duration
}

func defaultTimeouts() Timeouts {
	return Timeouts{
		ProbeTotal: 4 * time.Second, ProbeSockRead: 3 * time.Second,
		ProxyTotal: 8 * time.Second, ProxySockRead: 5 * time.Second,
		EventsSockRead: 45 * time.Second,
	}
}

// newClient builds the process-wide upstream client: no proxy environment, redirects never followed, no
// transparent compression (the proxy path forwards only four request headers, so no Accept-Encoding is sent).
func newClient(rt http.RoundTripper) *http.Client {
	if rt == nil {
		rt = &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: connectTimeout}).DialContext,
			MaxIdleConns:        24,
			MaxIdleConnsPerHost: 24,
			IdleConnTimeout:     30 * time.Second,
			DisableCompression:  true,
			ForceAttemptHTTP2:   false,
		}
	}
	return &http.Client{
		Transport:     rt,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// exchange is one in-flight upstream GET: the response, the context that bounds it and the idle (sock_read)
// timer. Close releases all three exactly once.
type exchange struct {
	resp   *http.Response
	cancel context.CancelFunc
	timer  *time.Timer
	idle   time.Duration
}

var errUpstream = errors.New("dashboardd: upstream unavailable")

// get performs GET url with exactly the headers in hdr (names are sent as given, so the lower-case names of the
// original survive). The returned exchange must be closed.
func (s *Server) get(ctx context.Context, url string, hdr map[string]string, to timeouts) (*exchange, error) {
	var cancel context.CancelFunc
	if to.total > 0 {
		ctx, cancel = context.WithTimeout(ctx, to.total)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header = http.Header{"User-Agent": {""}} // an empty value suppresses net/http's default agent
	for k, v := range hdr {
		req.Header[k] = []string{v}
	}
	ex := &exchange{cancel: cancel, idle: to.sockRead}
	if to.sockRead > 0 {
		ex.timer = time.AfterFunc(to.sockRead, cancel)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		ex.Close()
		return nil, err
	}
	ex.resp = resp
	ex.touch()
	return ex, nil
}

// touch restarts the sock_read timer (called after headers and after every chunk).
func (e *exchange) touch() {
	if e.timer != nil {
		e.timer.Reset(e.idle)
	}
}

// Close stops the timer, closes the body and cancels the exchange context.
func (e *exchange) Close() {
	if e.timer != nil {
		e.timer.Stop()
	}
	if e.resp != nil {
		_ = e.resp.Body.Close()
	}
	e.cancel()
}

// errTooLarge marks a body that exceeded its cap.
var errTooLarge = errors.New("dashboardd: upstream body exceeds limit")

// readBounded is bounded_read: 64 KiB chunks, error when the total exceeds limit.
func (e *exchange) readBounded(limit int) ([]byte, error) {
	var out []byte
	buf := make([]byte, readChunk)
	for {
		n, err := e.resp.Body.Read(buf)
		if n > 0 {
			e.touch()
			if len(out)+n > limit {
				return nil, errTooLarge
			}
			out = append(out, buf[:n]...)
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// probeResult is the (status, body) pair of one probe; reached is false when the endpoint is unreachable.
type probeResult struct {
	code    int
	reached bool
	body    body
}

func (p probeResult) codeRaw() []byte {
	if !p.reached {
		return []byte("null")
	}
	return []byte(strconv.Itoa(p.code))
}

// probe is probe(): one GET http://127.0.0.1:<port><path> under a poll slot, redirects not followed, JSON body
// capped at limit; any failure maps to "unreachable".
func (s *Server) probe(ctx context.Context, port int, path string, fwd map[string]string, limit int) probeResult {
	release, err := s.poll.Acquire(ctx)
	if err != nil {
		return probeResult{body: emptyBody()}
	}
	defer release()
	hdr := map[string]string{"Accept": "application/json", "X-Wrapper-Dashboard": "1"}
	for k, v := range fwd {
		hdr[k] = v
	}
	ex, err := s.get(ctx, s.upstreamURL(port, path), hdr, timeouts{total: s.cfg.Timeouts.ProbeTotal, sockRead: s.cfg.Timeouts.ProbeSockRead})
	if err != nil {
		return probeResult{body: emptyBody()}
	}
	defer ex.Close()
	raw, err := ex.readBounded(limit)
	if err != nil {
		return probeResult{body: emptyBody()}
	}
	return probeResult{code: ex.resp.StatusCode, reached: true, body: parseBody(raw)}
}

func (s *Server) upstreamURL(port int, pathAndQuery string) string {
	return "http://" + net.JoinHostPort(s.cfg.ProbeHost, strconv.Itoa(port)) + pathAndQuery
}
