// Parity: common/compat.py:25-131; nvidia-python/src/main.py:656; nous/src/main.py:118,559-561; openrouter/src/main.py:299-301,318 | TRANSLATIONS-001, TRANSLATIONS-002, TRANSLATIONS-005, CONTRACT-039
//
// Package responses is the common.compat Responses adapter core: the COMPATIBILITY_LAYER / RESPONSES_UPSTREAM_MODE
// decisions, the native-first fallback predicate, the auto-discovery probe, the Chat-SSE -> Responses-SSE translator
// (an sse.Translator) with its per-wrapper frame Styles, the terminal-persistence hook and the layer-2 helpers.
// It has no goroutine and no channel; the only I/O is the credential-free probe in probe.go.
package responses

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Layers of COMPATIBILITY_LAYER.
const (
	LayerOpenAI    = "1"
	LayerAnthropic = "2"
	LayerAuto      = "3"
)

// Modes of RESPONSES_UPSTREAM_MODE.
const (
	ModeAuto   = "auto"
	ModeNative = "native"
	ModeChat   = "chat"
)

// ErrInvalidLayer is wrapped by the validation error of a bad COMPATIBILITY_LAYER.
var ErrInvalidLayer = errors.New("invalid COMPATIBILITY_LAYER")

// ErrInvalidMode is wrapped by the validation error of a bad RESPONSES_UPSTREAM_MODE.
var ErrInvalidMode = errors.New("invalid RESPONSES_UPSTREAM_MODE")

// ValueError carries the exact Python ValueError text; Unwrap yields ErrInvalidLayer or ErrInvalidMode.
type ValueError struct {
	Msg  string
	Kind error
}

func (e *ValueError) Error() string { return e.Msg }

// Unwrap returns the sentinel of the failing variable.
func (e *ValueError) Unwrap() error { return e.Kind }

// DefaultProbeTTLSec is COMPATIBILITY_PROBE_TTL_SEC when unset.
const DefaultProbeTTLSec = 300.0

// Compat is the per-process view of the upstream dialect. Env is read at call time (the wrapper passes
// envfile.Current().Get), exactly like the Python accessors read os.environ on every call; the resolved auto-discovery
// layer and the probe cache are the only state. It is safe for concurrent use.
type Compat struct {
	env func(name string) string
	// OnInvalid, when set, receives the validation error that Layer swallows (the Python logger.error).
	OnInvalid func(err error)

	resolved atomic.Value // string: the auto-discovered layer, "1" until a probe resolves it

	probeTTL float64
	now      func() time.Time
	pmu      sync.Mutex // serialises probes (the asyncio lock); held across the probe I/O
	cmu      sync.Mutex // guards cache; never held across I/O
	cache    map[string]probeEntry
}

type probeEntry struct {
	at    time.Time
	layer string
}

// NewCompat builds a Compat. env may be nil (every variable unset). probeTTLSec is COMPATIBILITY_PROBE_TTL_SEC read
// once at boot (the caller turns a non-numeric value into a startup error); now may be nil.
func NewCompat(env func(name string) string, probeTTLSec float64, now func() time.Time) *Compat {
	if env == nil {
		env = func(string) string { return "" }
	}
	if now == nil {
		now = time.Now
	}
	c := &Compat{env: env, probeTTL: probeTTLSec, now: now, cache: map[string]probeEntry{}}
	c.resolved.Store(LayerOpenAI)
	return c
}

// RawLayer is compat_layer_raw: the stripped, not lower-cased value of COMPATIBILITY_LAYER.
func (c *Compat) RawLayer() string { return pyStrip(c.env("COMPATIBILITY_LAYER")) }

// Mode is responses_upstream_mode: stripped, lower-cased, default auto. An invalid value is a ValueError.
func (c *Compat) Mode() (string, error) {
	mode := ModeAuto
	if v := c.env("RESPONSES_UPSTREAM_MODE"); v != "" { // (env or 'auto'): a blank-but-set value is kept and then fails
		mode = strings.ToLower(pyStrip(v))
	}
	switch mode {
	case ModeAuto, ModeNative, ModeChat:
		return mode, nil
	}
	return "", &ValueError{Kind: ErrInvalidMode, Msg: "RESPONSES_UPSTREAM_MODE must be auto, native or chat, got " + pyStrRepr(mode) +
		". Auto prefers native Responses and permits Chat only for an unsupported endpoint."}
}

// Validate is validate_compat_layer: the Responses mode is validated first, then the layer. Each wrapper calls it from
// its startup validation so an invalid value fails startup.
func (c *Compat) Validate() (string, error) {
	if _, err := c.Mode(); err != nil {
		return "", err
	}
	raw := c.RawLayer()
	if raw == "" {
		return LayerOpenAI, nil
	}
	switch raw {
	case LayerOpenAI, LayerAnthropic, LayerAuto:
		return raw, nil
	}
	return "", &ValueError{Kind: ErrInvalidLayer, Msg: "COMPATIBILITY_LAYER must be 1 (OpenAI), 2 (Anthropic) or 3 (Auto), got " +
		pyStrRepr(raw) + ". Set it explicitly or remove it (defaults to 1)."}
}

// Layer is compat_layer: the validated layer; any validation failure (including an invalid RESPONSES_UPSTREAM_MODE,
// because Validate checks it first) falls back to 1 and is reported through OnInvalid.
func (c *Compat) Layer() string {
	l, err := c.Validate()
	if err != nil {
		if c.OnInvalid != nil {
			c.OnInvalid(err)
		}
		return LayerOpenAI
	}
	return l
}

// effective is the dialect in force: the resolved auto layer when the configured layer is 3.
func (c *Compat) effective() string {
	l := c.Layer()
	if l == LayerAuto {
		return c.resolved.Load().(string)
	}
	return l
}

// IsOpenAIUpstream is is_openai_upstream.
func (c *Compat) IsOpenAIUpstream() bool { return c.effective() == LayerOpenAI }

// IsAnthropicUpstream is is_anthropic_upstream.
func (c *Compat) IsAnthropicUpstream() bool { return c.effective() == LayerAnthropic }

// IsAutoDiscovery is is_auto_discovery: the configured layer is 3 even after the probe resolved it.
func (c *Compat) IsAutoDiscovery() bool { return c.Layer() == LayerAuto }

// Resolved is the auto-discovered layer ("1" until a probe resolves it).
func (c *Compat) Resolved() string { return c.resolved.Load().(string) }

// UseNativeUpstream is responses_use_native_upstream: mode auto|native AND an OpenAI dialect upstream. An invalid
// mode is the ValueError the Python raises (a request-time 500 there).
func (c *Compat) UseNativeUpstream() (bool, error) {
	mode, err := c.Mode()
	if err != nil {
		return false, err
	}
	return (mode == ModeAuto || mode == ModeNative) && c.IsOpenAIUpstream(), nil
}

// NativeMessagesMode is the import-time NATIVE_MESSAGES_MODE of Nous and OpenRouter: stripped, lower-cased, default
// native, any value other than native|translate coerced to native. The caller passes os.environ.get(name, "native"),
// so a variable that is set but empty is the empty string here and also becomes native.
func NativeMessagesMode(value string) string {
	v := strings.ToLower(pyStrip(value))
	if v != "native" && v != "translate" {
		return "native"
	}
	return v
}

// UpstreamMessagesPath is upstream_messages_path: the upstream Anthropic Messages path for a base-URL style.
func UpstreamMessagesPath(style string) string {
	if style == "full_v1" {
		return "messages"
	}
	return "v1/messages"
}
