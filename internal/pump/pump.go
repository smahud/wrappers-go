// Parity: common/sse.py:42-152 (ClosingStreamingResponse, iter_chunks_with_idle), common/compat.py:270-338 (_chunks_with_heartbeat, passthrough_anthropic_sse), nvidia-python/src/main.py:4485-4531,4885-4922, nous/src/main.py:1732-1765, openrouter/src/main.py:1250-1371 | STREAMING-001, STREAMING-003, STREAMING-004, STREAMING-005, STREAMING-006, STREAMING-009, STREAMING-014, STREAMING-015, STREAMING-038, STREAMING-039, STREAMING-040, STREAMING-041, CONTRACT-020, CONTRACT-021

// Package pump moves an upstream SSE body to the client (design sections 3.1 step 8 and 3.2).
//
// There are two runners. Native relays the upstream bytes unmodified, one wire write and flush per upstream
// chunk, never parsing, never appending a terminator; it only watches the last four bytes written so that a
// heartbeat comment may be inserted between frames. Translated feeds the upstream bytes through an sse.Scanner
// into an sse.Translator and writes whatever the translator emits. The pump knows no terminal frame literal:
// terminals belong to translators (archlint R5).
//
// Ownership: the handler goroutine is the pump goroutine and the only writer to the ResponseWriter. One reader
// goroutine per stream (reader.go) runs Body.Read; it is always joined before Native/Translated return. The
// Source's Close is invoked exactly once, on every exit path (EOF, stop, upstream failure, client gone, panic),
// after the reader was told to leave and before it is joined; the proxy adapts a Result to a Source so that
// Close also cancels the attempt context and releases the key lease. The pump never imports proxy.
package pump

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"
)

// Source is the upstream body of one stream plus the single owner of its resources.
type Source struct {
	// Body is read by the pump's reader goroutine only. A nil Body is an empty stream.
	Body io.Reader
	// Close releases everything the stream owns (body, attempt context, lease). It must unblock a pending
	// Body.Read, and it may be nil. The pump calls it exactly once.
	Close func()
}

var (
	// ErrUpstreamMidBody reports that the upstream failed or went silent after the response head was written.
	// On a native stream the pump aborts the connection (see Native); on a translated one the translator's
	// Fail produced the terminal. Use errors.Is; the concrete error also carries the cause.
	ErrUpstreamMidBody = errors.New("pump: upstream failed mid-body")
	// ErrClientGone reports that the client disconnected, a write failed, or the request context ended.
	ErrClientGone = errors.New("pump: client gone")
	// ErrReadTimeout is the cause recorded when no upstream byte arrived within Opts.ReadTimeout.
	ErrReadTimeout = errors.New("pump: upstream read timeout")
)

// upstreamError wraps the cause of an upstream failure so errors.Is(err, ErrUpstreamMidBody) and the cause both work.
type upstreamError struct{ cause error }

func (e *upstreamError) Error() string { return ErrUpstreamMidBody.Error() + ": " + e.cause.Error() }

func (e *upstreamError) Unwrap() error { return e.cause }

func (e *upstreamError) Is(target error) bool { return target == ErrUpstreamMidBody }

// HeartbeatMode selects when idle ticks produce a heartbeat comment.
type HeartbeatMode int

const (
	// HeartbeatNone: no idle logic at all (Nous and OpenRouter native paths, Anthropic native with heartbeats off).
	HeartbeatNone HeartbeatMode = iota
	// HeartbeatBoundary: on an idle tick, only when the last bytes written end an SSE event (LF LF or CRLF CRLF,
	// initially true) and at least Interval passed since the last activity (STREAMING-005, NVIDIA, OpenRouter proxy).
	HeartbeatBoundary
	// HeartbeatEveryTick: on every idle tick with no boundary check (OpenRouter translators, STREAMING-008).
	HeartbeatEveryTick
	// HeartbeatPaced: on an idle tick and after every received chunk, when more than Interval passed since the
	// previous heartbeat (or the start); chunks do not reset the pace (Nous stream_with_heartbeat, STREAMING-007).
	HeartbeatPaced
)

// UsageMode selects the usage sniffer variant.
type UsageMode int

const (
	// UsageGeneric is the Nous/OpenRouter sniffer: max over input/prompt and output/completion tokens.
	UsageGeneric UsageMode = iota
	// UsageNvidia is the NVIDIA sniffer: first present of input/prompt, cached tokens, residual line at close.
	UsageNvidia
	// UsageOff disables sniffing.
	UsageOff
)

// HeartbeatComment is the heartbeat frame (a comment, so it never changes a non-comment byte).
const HeartbeatComment = ": heartbeat\n\n"

// DefaultHeartbeatInterval is HEARTBEAT_INTERVAL_MS=5000 (STREAMING-006).
const DefaultHeartbeatInterval = 5 * time.Second

// Opts tunes one stream. The zero value is a native-style stream with no heartbeat, no idle logic and a generic
// usage sniffer on the wall clock.
type Opts struct {
	// Ctx is the request context; its end is a client disconnect (or drain cancel). Nil means Background.
	Ctx context.Context
	// Heartbeat and Interval: with a mode other than HeartbeatNone and Interval > 0, an idle tick fires every
	// Interval of upstream silence (the pending read is kept) and the mode decides whether it becomes a heartbeat.
	Heartbeat HeartbeatMode
	Interval  time.Duration
	// ReadTimeout is the per-read idle timeout (aiohttp sock_read, STREAM_SOCK_READ_TIMEOUT_SEC): no upstream byte
	// for this long ends the stream as an upstream failure. Heartbeats do not reset it. 0 disables.
	ReadTimeout time.Duration
	// Clock replaces the wall clock (tests).
	Clock Clock
	// Usage selects the sniffer; the totals are reported in Outcome.Usage.
	Usage UsageMode
	// MaxFrame is the Translated scanner's frame ceiling (0: sse.DefaultMaxFrame).
	MaxFrame int
	// NoAbort makes Native return ErrUpstreamMidBody instead of panicking http.ErrAbortHandler.
	NoAbort bool
	// OnFinish, when set, is called exactly once per stream after the stream was closed and before Native
	// panics, on every path, with the same values the runner returns. Telemetry hangs here (STREAMING-041).
	OnFinish func(Outcome, error)
}

// End says how a stream ended.
type End string

const (
	EndEOF        End = "eof"         // upstream ended cleanly
	EndStopped    End = "stopped"     // the translator asked to stop
	EndClientGone End = "client_gone" // write failure, disconnect or context end
	EndUpstream   End = "upstream"    // upstream read failed or timed out after the head was written
	EndTranslator End = "translator"  // the translator or the scanner failed
)

// Outcome is what the pump measured about one stream.
type Outcome struct {
	Status     int
	End        End
	Chunks     int           // upstream chunks received
	BytesIn    int64         // upstream bytes received
	BytesOut   int64         // bytes written to the client, heartbeats included
	Heartbeats int           // heartbeat comments written
	FirstByte  time.Duration // from stream start to the first upstream chunk (0: none arrived)
	Usage      Usage         // totals seen by the sniffer
	Err        error         // the error the runner returned
}

// Usage is the token usage a sniffer accumulated (max over every frame seen).
type Usage struct {
	Prompt, Completion, Cached int64
}

// Total is Prompt + Completion.
func (u Usage) Total() int64 { return u.Prompt + u.Completion }

func (o Opts) ctx() context.Context {
	if o.Ctx == nil {
		return context.Background()
	}
	return o.Ctx
}

func (o Opts) clock() Clock {
	if o.Clock == nil {
		return wallClock{}
	}
	return o.Clock
}

// idleWindow is the idle tick period (0: no ticks).
func (o Opts) idleWindow() time.Duration {
	if o.Heartbeat == HeartbeatNone || o.Interval <= 0 {
		return 0
	}
	return o.Interval
}

func statusOr200(s int) int {
	if s == 0 {
		return http.StatusOK
	}
	return s
}
