// Parity: nvidia-python/src/main.py:1261-1292,4036-4084,4246-4262,4297,4360, nous/src/main.py:559-578,899,1073, openrouter/src/main.py:299-308,566-572,1194-1196,1467, common/compat.py:44-80 | STREAMING-052, STREAMING-006, STREAMING-009
package pump

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Flavor names the wrapper whose defaults and parsing rules apply: the three inference wrappers read the same
// variable names with different defaults and different Python conversions.
type Flavor string

const (
	FlavorNvidia     Flavor = "nvidia"
	FlavorNous       Flavor = "nous"
	FlavorOpenRouter Flavor = "openrouter"
)

// Lookup is os.environ.get with presence (envfile.View.Lookup has this shape); pump never reads the process
// environment itself (archlint R6).
type Lookup func(name string) (string, bool)

// StreamEnv is the streaming/timeout variable inventory of STREAMING-052 for one wrapper. A field a wrapper does
// not read keeps the zero value.
type StreamEnv struct {
	HeartbeatInterval time.Duration // HEARTBEAT_INTERVAL_MS (default 5000 ms)
	SockRead          time.Duration // STREAM_SOCK_READ_TIMEOUT_SEC (default 300 s; Nous floor 30 s)
	ConnectTimeout    time.Duration // CONNECT_TIMEOUT_SEC (default 30 s; NVIDIA uses a fixed 30 s)
	RequestTimeout    time.Duration // REQUEST_TIMEOUT_SEC (default 600 s; NVIDIA legacy alias REQUEST_TIMEOUT)

	StreamRequestTimeout time.Duration // STREAM_REQUEST_TIMEOUT_SEC (NVIDIA 600, Nous 900; unused for stream totals)
	StreamHeadersTimeout time.Duration // STREAM_HEADERS_TIMEOUT_SEC (NVIDIA 60 s; 0 disables)
	PreResponseTimeout   time.Duration // PRE_RESPONSE_TIMEOUT_MS (NVIDIA 300000)
	HeadersTimeout       time.Duration // HEADERS_TIMEOUT_MS (NVIDIA 120000)
	TTFTTimeout          time.Duration // TTFT_TIMEOUT_MS (NVIDIA 120000)
	AntiSilenceTimeout   time.Duration // ANTI_SILENCE_TIMEOUT_MS (NVIDIA 960000)
	GenTimeout           time.Duration // GEN_TIMEOUT_SEC (NVIDIA 900)
	NonStreamFloor       time.Duration // NONSTREAM_TIMEOUT_FLOOR_SEC (NVIDIA 120; 0 disables scaling)
	RetryWallclock       time.Duration // REQUEST_RETRY_WALLCLOCK_SEC (NVIDIA 600; 0 disables)

	QuietRetried429       int64 // QUIET_RETRIED_429 (NVIDIA 3, max retries)
	MaxConnections        int64 // MAX_CONNECTIONS (200)
	MaxConnectionsPerHost int64 // MAX_CONNECTIONS_PER_HOST (Nous/OpenRouter 100; NVIDIA equals MaxConnections)
	MaxConcurrentStreams  int64 // MAX_CONCURRENT_STREAMS (Nous 32)
	MaxStreamBufferKB     int64 // MAX_STREAM_BUFFER_KB (NVIDIA 512, defined but unreferenced)

	RetryBackoffBase       float64 // RETRY_BACKOFF_BASE_SEC (Nous 0.25)
	KeyExhaustedRetryAfter int64   // KEY_EXHAUSTED_RETRY_AFTER (OpenRouter 30)

	StreamUsageTelemetry bool // NVIDIA_STREAM_USAGE_TELEMETRY (NVIDIA, off; case-folded but not stripped)
	SyntheticThinking    bool // WRAPPER_SYNTHETIC_THINKING (NVIDIA, off)
	ForceUsage           bool // WRAPPER_FORCE_USAGE (NVIDIA, off; dead)

	ResponsesUpstreamMode    string // RESPONSES_UPSTREAM_MODE: auto, native or chat (default auto)
	CompatibilityLayer       string // COMPATIBILITY_LAYER: 1, 2 or 3 (default 1)
	NativeMessagesMode       string // NATIVE_MESSAGES_MODE: native or translate; anything else is native (Nous/OpenRouter)
	NativeProtocolValidation bool   // NATIVE_PROTOCOL_VALIDATION (Nous/OpenRouter, off)
	NousRequestTags          string // NOUS_REQUEST_TAGS (Nous)
}

// DefaultNousRequestTags is the NOUS_REQUEST_TAGS default.
const DefaultNousRequestTags = "product=wrapper-nous,client=wrapper-nous,user=wrapper-nous"

// StreamEnvNames lists the variables a wrapper reads for this inventory, in a stable order.
func StreamEnvNames(f Flavor) []string {
	common := []string{"HEARTBEAT_INTERVAL_MS", "STREAM_SOCK_READ_TIMEOUT_SEC", "REQUEST_TIMEOUT_SEC", "MAX_CONNECTIONS",
		"RESPONSES_UPSTREAM_MODE", "COMPATIBILITY_LAYER"}
	switch f {
	case FlavorNvidia:
		return append(common, "REQUEST_TIMEOUT", "STREAM_REQUEST_TIMEOUT_SEC", "STREAM_HEADERS_TIMEOUT_SEC", "PRE_RESPONSE_TIMEOUT_MS",
			"HEADERS_TIMEOUT_MS", "TTFT_TIMEOUT_MS", "ANTI_SILENCE_TIMEOUT_MS", "GEN_TIMEOUT_SEC", "NONSTREAM_TIMEOUT_FLOOR_SEC",
			"REQUEST_RETRY_WALLCLOCK_SEC", "QUIET_RETRIED_429", "MAX_STREAM_BUFFER_KB", "NVIDIA_STREAM_USAGE_TELEMETRY",
			"WRAPPER_SYNTHETIC_THINKING", "WRAPPER_FORCE_USAGE")
	case FlavorNous:
		return append(common, "CONNECT_TIMEOUT_SEC", "STREAM_REQUEST_TIMEOUT_SEC", "MAX_CONNECTIONS_PER_HOST", "MAX_CONCURRENT_STREAMS",
			"RETRY_BACKOFF_BASE_SEC", "NATIVE_MESSAGES_MODE", "NATIVE_PROTOCOL_VALIDATION", "NOUS_REQUEST_TAGS")
	case FlavorOpenRouter:
		return append(common, "CONNECT_TIMEOUT_SEC", "MAX_CONNECTIONS_PER_HOST", "KEY_EXHAUSTED_RETRY_AFTER",
			"NATIVE_MESSAGES_MODE", "NATIVE_PROTOCOL_VALIDATION")
	}
	return common
}

// envParser accumulates the first error, like a Python import that stops at the first bad int().
type envParser struct {
	get Lookup
	err error
}

func (p *envParser) fail(name, what string) {
	if p.err == nil {
		p.err = fmt.Errorf("%s: invalid %s", name, what) // the value is never echoed
	}
}

func (p *envParser) raw(name string) (string, bool) {
	if p.get == nil {
		return "", false
	}
	return p.get(name)
}

// integer is int(os.environ.get(name, def)): absent uses def; present (even empty) must convert.
func (p *envParser) integer(name string, def int64) int64 {
	s, ok := p.raw(name)
	if !ok {
		return def
	}
	v, ok := pyIntText(s)
	if !ok {
		p.fail(name, "integer")
		return def
	}
	return v
}

// integerOr0 is int(os.environ.get(name, def) or 0): an empty value counts as 0.
func (p *envParser) integerOr0(name string, def int64) int64 {
	s, ok := p.raw(name)
	if !ok {
		return def
	}
	if s == "" {
		return 0
	}
	return p.integer(name, def)
}

func (p *envParser) float(name string, def float64) float64 {
	s, ok := p.raw(name)
	if !ok {
		return def
	}
	f, ok := pyFloatText(s)
	if !ok {
		p.fail(name, "number")
		return def
	}
	return f
}

func (p *envParser) floatOr0(name string, def float64) float64 {
	s, ok := p.raw(name)
	if !ok {
		return def
	}
	if s == "" {
		return 0
	}
	return p.float(name, def)
}

func (p *envParser) text(name, def string) string {
	if s, ok := p.raw(name); ok {
		return s
	}
	return def
}

// flag is value.strip().lower() in (1, true, yes, on) with the given default text.
func (p *envParser) flag(name string, strip bool) bool {
	s, _ := p.raw(name)
	if strip {
		s = strings.TrimSpace(s)
	}
	switch strings.ToLower(s) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func secs(n int64) time.Duration { return time.Duration(n) * time.Second }

func millis(n int64) time.Duration { return time.Duration(n) * time.Millisecond }

func secsF(f float64) time.Duration {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return time.Duration(f * float64(time.Second))
}

// ParseStreamEnv reads the STREAMING-052 inventory for wrapper f. Invalid numbers and an invalid
// RESPONSES_UPSTREAM_MODE or COMPATIBILITY_LAYER are errors (the originals fail at import or in validate_config);
// the error names the variable and never its value.
func ParseStreamEnv(f Flavor, get Lookup) (StreamEnv, error) {
	p := &envParser{get: get}
	var e StreamEnv
	switch f {
	case FlavorNvidia:
		e.HeartbeatInterval = time.Duration(p.float("HEARTBEAT_INTERVAL_MS", 5000) * float64(time.Millisecond))
		e.QuietRetried429 = p.integer("QUIET_RETRIED_429", 3)
		e.MaxConnections = p.integer("MAX_CONNECTIONS", 200)
		e.MaxConnectionsPerHost = e.MaxConnections
		e.HeadersTimeout = millis(p.integer("HEADERS_TIMEOUT_MS", 120000))
		e.PreResponseTimeout = millis(p.integer("PRE_RESPONSE_TIMEOUT_MS", 300000))
		e.TTFTTimeout = millis(p.integer("TTFT_TIMEOUT_MS", 120000))
		// REQUEST_TIMEOUT_SEC or the legacy REQUEST_TIMEOUT or 600; an empty value falls through.
		rt, _ := p.raw("REQUEST_TIMEOUT_SEC")
		if rt == "" {
			rt, _ = p.raw("REQUEST_TIMEOUT")
		}
		if rt == "" {
			rt = "600"
		}
		if v, ok := pyIntText(rt); ok {
			e.RequestTimeout = secs(v)
		} else {
			p.fail("REQUEST_TIMEOUT_SEC", "integer")
		}
		e.ConnectTimeout = 30 * time.Second
		e.StreamRequestTimeout = secs(p.integer("STREAM_REQUEST_TIMEOUT_SEC", 600))
		e.SockRead = secs(p.integer("STREAM_SOCK_READ_TIMEOUT_SEC", 300))
		e.GenTimeout = secs(p.integer("GEN_TIMEOUT_SEC", 900))
		e.AntiSilenceTimeout = millis(p.integer("ANTI_SILENCE_TIMEOUT_MS", 960000))
		e.MaxStreamBufferKB = p.integer("MAX_STREAM_BUFFER_KB", 512)
		e.NonStreamFloor = secs(p.integerOr0("NONSTREAM_TIMEOUT_FLOOR_SEC", 120))
		e.StreamHeadersTimeout = secsF(p.floatOr0("STREAM_HEADERS_TIMEOUT_SEC", 60))
		e.RetryWallclock = secsF(p.floatOr0("REQUEST_RETRY_WALLCLOCK_SEC", 600))
		e.StreamUsageTelemetry = p.flag("NVIDIA_STREAM_USAGE_TELEMETRY", false)
		e.SyntheticThinking = p.flag("WRAPPER_SYNTHETIC_THINKING", true)
		e.ForceUsage = p.flag("WRAPPER_FORCE_USAGE", true)
	case FlavorNous:
		e.HeartbeatInterval = millis(p.integer("HEARTBEAT_INTERVAL_MS", 5000))
		e.MaxConcurrentStreams = p.integer("MAX_CONCURRENT_STREAMS", 32)
		e.MaxConnections = p.integer("MAX_CONNECTIONS", 200)
		e.MaxConnectionsPerHost = p.integer("MAX_CONNECTIONS_PER_HOST", 100)
		e.ConnectTimeout = secs(p.integer("CONNECT_TIMEOUT_SEC", 30))
		e.RequestTimeout = secs(p.integer("REQUEST_TIMEOUT_SEC", 600))
		e.StreamRequestTimeout = secs(p.integer("STREAM_REQUEST_TIMEOUT_SEC", 900))
		sr := p.integer("STREAM_SOCK_READ_TIMEOUT_SEC", 300)
		if sr < 30 {
			sr = 30 // sock_read=max(30, STREAM_SOCK_READ_TIMEOUT_SEC)
		}
		e.SockRead = secs(sr)
		e.RetryBackoffBase = p.float("RETRY_BACKOFF_BASE_SEC", 0.25)
		e.NousRequestTags = p.text("NOUS_REQUEST_TAGS", DefaultNousRequestTags)
		p.nativeFlags(&e)
	case FlavorOpenRouter:
		e.HeartbeatInterval = millis(p.integer("HEARTBEAT_INTERVAL_MS", 5000))
		e.MaxConnections = p.integer("MAX_CONNECTIONS", 200)
		e.MaxConnectionsPerHost = p.integer("MAX_CONNECTIONS_PER_HOST", 100)
		e.RequestTimeout = secs(p.integer("REQUEST_TIMEOUT_SEC", 600))
		e.ConnectTimeout = secs(p.integer("CONNECT_TIMEOUT_SEC", 30))
		e.SockRead = secs(p.integer("STREAM_SOCK_READ_TIMEOUT_SEC", 300))
		e.KeyExhaustedRetryAfter = p.integer("KEY_EXHAUSTED_RETRY_AFTER", 30)
		p.nativeFlags(&e)
	default:
		return StreamEnv{}, fmt.Errorf("pump: unknown flavor %q", f)
	}
	// validate_config: responses_upstream_mode() first, then the layer.
	mode, _ := p.raw("RESPONSES_UPSTREAM_MODE")
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "auto"
	}
	switch mode {
	case "auto", "native", "chat":
		e.ResponsesUpstreamMode = mode
	default:
		p.fail("RESPONSES_UPSTREAM_MODE", "value (want auto, native or chat)")
	}
	layer, _ := p.raw("COMPATIBILITY_LAYER")
	layer = strings.TrimSpace(layer)
	switch layer {
	case "":
		e.CompatibilityLayer = "1"
	case "1", "2", "3":
		e.CompatibilityLayer = layer
	default:
		p.fail("COMPATIBILITY_LAYER", "value (want 1, 2 or 3)")
	}
	if p.err != nil {
		return StreamEnv{}, p.err
	}
	return e, nil
}

// nativeFlags reads NATIVE_MESSAGES_MODE (anything but translate is native) and NATIVE_PROTOCOL_VALIDATION.
func (p *envParser) nativeFlags(e *StreamEnv) {
	m, _ := p.raw("NATIVE_MESSAGES_MODE")
	m = strings.ToLower(strings.TrimSpace(m))
	if m != "translate" {
		m = "native"
	}
	e.NativeMessagesMode = m
	e.NativeProtocolValidation = p.flag("NATIVE_PROTOCOL_VALIDATION", true)
}

// pyFloatText is float(str) for decimal and exponent literals (underscores between digits allowed).
func pyFloatText(s string) (float64, bool) {
	t := strings.TrimSpace(s)
	if t == "" || strings.ContainsAny(t, "xXpP") {
		return 0, false
	}
	if strings.Contains(t, "_") {
		for i := 0; i < len(t); i++ {
			if t[i] == '_' && (i == 0 || i == len(t)-1 || t[i-1] < '0' || t[i-1] > '9' || t[i+1] < '0' || t[i+1] > '9') {
				return 0, false
			}
		}
		t = strings.ReplaceAll(t, "_", "")
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			return f, true
		}
		return 0, false
	}
	return f, true
}
