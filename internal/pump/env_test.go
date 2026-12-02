// Parity: nvidia-python/src/main.py:1261-1292,4036-4084,4246-4262,4297,4360, nous/src/main.py:559-578, openrouter/src/main.py:299-308,1190-1197 | STREAMING-052, STREAMING-006, STREAMING-009
package pump

import (
	"strings"
	"testing"
	"time"
)

func lookupOf(m map[string]string) Lookup {
	return func(name string) (string, bool) { v, ok := m[name]; return v, ok }
}

func mustEnv(t *testing.T, f Flavor, m map[string]string) StreamEnv {
	t.Helper()
	e, err := ParseStreamEnv(f, lookupOf(m))
	if err != nil {
		t.Fatalf("%s: %v", f, err)
	}
	return e
}

// TestC_STREAMING_052_env_defaults: the names and defaults a port must honour, per wrapper.
func TestC_STREAMING_052_env_defaults(t *testing.T) {
	nv := mustEnv(t, FlavorNvidia, nil)
	if nv.HeartbeatInterval != 5*time.Second || nv.SockRead != 300*time.Second || nv.ConnectTimeout != 30*time.Second ||
		nv.RequestTimeout != 600*time.Second || nv.StreamRequestTimeout != 600*time.Second || nv.StreamHeadersTimeout != 60*time.Second ||
		nv.PreResponseTimeout != 300000*time.Millisecond || nv.HeadersTimeout != 120000*time.Millisecond ||
		nv.TTFTTimeout != 120000*time.Millisecond || nv.AntiSilenceTimeout != 960000*time.Millisecond ||
		nv.GenTimeout != 900*time.Second || nv.NonStreamFloor != 120*time.Second || nv.RetryWallclock != 600*time.Second ||
		nv.QuietRetried429 != 3 || nv.MaxConnections != 200 || nv.MaxConnectionsPerHost != 200 || nv.MaxStreamBufferKB != 512 ||
		nv.StreamUsageTelemetry || nv.SyntheticThinking || nv.ForceUsage ||
		nv.ResponsesUpstreamMode != "auto" || nv.CompatibilityLayer != "1" {
		t.Fatalf("nvidia defaults: %+v", nv)
	}
	no := mustEnv(t, FlavorNous, nil)
	if no.HeartbeatInterval != 5*time.Second || no.SockRead != 300*time.Second || no.ConnectTimeout != 30*time.Second ||
		no.RequestTimeout != 600*time.Second || no.StreamRequestTimeout != 900*time.Second || no.MaxConnections != 200 ||
		no.MaxConnectionsPerHost != 100 || no.MaxConcurrentStreams != 32 || no.RetryBackoffBase != 0.25 ||
		no.NousRequestTags != DefaultNousRequestTags || no.NativeMessagesMode != "native" || no.NativeProtocolValidation ||
		no.ResponsesUpstreamMode != "auto" || no.CompatibilityLayer != "1" {
		t.Fatalf("nous defaults: %+v", no)
	}
	or := mustEnv(t, FlavorOpenRouter, nil)
	if or.HeartbeatInterval != 5*time.Second || or.SockRead != 300*time.Second || or.ConnectTimeout != 30*time.Second ||
		or.RequestTimeout != 600*time.Second || or.MaxConnections != 200 || or.MaxConnectionsPerHost != 100 ||
		or.KeyExhaustedRetryAfter != 30 || or.NativeMessagesMode != "native" || or.NativeProtocolValidation {
		t.Fatalf("openrouter defaults: %+v", or)
	}
	if DefaultNousRequestTags != "product=wrapper-nous,client=wrapper-nous,user=wrapper-nous" {
		t.Fatalf("tags default %q", DefaultNousRequestTags)
	}
}

// TestC_STREAMING_052_env_overrides: overrides are honoured with the per-wrapper conversions (float for the NVIDIA
// heartbeat, int elsewhere; Nous sock_read floor 30 s; REQUEST_TIMEOUT legacy alias; zero disables).
func TestC_STREAMING_052_env_overrides(t *testing.T) {
	nv := mustEnv(t, FlavorNvidia, map[string]string{
		"HEARTBEAT_INTERVAL_MS": "250.5", "STREAM_SOCK_READ_TIMEOUT_SEC": "45", "REQUEST_TIMEOUT": "77",
		"STREAM_HEADERS_TIMEOUT_SEC": "0", "NONSTREAM_TIMEOUT_FLOOR_SEC": "", "REQUEST_RETRY_WALLCLOCK_SEC": "12.5",
		"NVIDIA_STREAM_USAGE_TELEMETRY": "true", "WRAPPER_SYNTHETIC_THINKING": " YES ", "QUIET_RETRIED_429": "7",
		"RESPONSES_UPSTREAM_MODE": " Native ", "COMPATIBILITY_LAYER": " 2 ",
	})
	if nv.HeartbeatInterval != 250500*time.Microsecond || nv.SockRead != 45*time.Second || nv.RequestTimeout != 77*time.Second ||
		nv.StreamHeadersTimeout != 0 || nv.NonStreamFloor != 0 || nv.RetryWallclock != 12500*time.Millisecond ||
		!nv.StreamUsageTelemetry || !nv.SyntheticThinking || nv.QuietRetried429 != 7 ||
		nv.ResponsesUpstreamMode != "native" || nv.CompatibilityLayer != "2" {
		t.Fatalf("nvidia overrides: %+v", nv)
	}
	// REQUEST_TIMEOUT_SEC wins over the legacy name; an empty REQUEST_TIMEOUT_SEC falls through
	if e := mustEnv(t, FlavorNvidia, map[string]string{"REQUEST_TIMEOUT_SEC": "10", "REQUEST_TIMEOUT": "20"}); e.RequestTimeout != 10*time.Second {
		t.Fatalf("REQUEST_TIMEOUT_SEC precedence: %v", e.RequestTimeout)
	}
	if e := mustEnv(t, FlavorNvidia, map[string]string{"REQUEST_TIMEOUT_SEC": "", "REQUEST_TIMEOUT": "20"}); e.RequestTimeout != 20*time.Second {
		t.Fatalf("empty REQUEST_TIMEOUT_SEC: %v", e.RequestTimeout)
	}
	// NVIDIA flag is case-folded but not stripped (the original has no .strip() for it)
	if e := mustEnv(t, FlavorNvidia, map[string]string{"NVIDIA_STREAM_USAGE_TELEMETRY": " true"}); e.StreamUsageTelemetry {
		t.Fatal("NVIDIA_STREAM_USAGE_TELEMETRY must not be stripped")
	}
	no := mustEnv(t, FlavorNous, map[string]string{
		"STREAM_SOCK_READ_TIMEOUT_SEC": "5", "HEARTBEAT_INTERVAL_MS": "1000", "NATIVE_MESSAGES_MODE": "Translate",
		"NATIVE_PROTOCOL_VALIDATION": "on", "NOUS_REQUEST_TAGS": "a=b", "MAX_CONCURRENT_STREAMS": "4",
	})
	if no.SockRead != 30*time.Second || no.HeartbeatInterval != time.Second || no.NativeMessagesMode != "translate" ||
		!no.NativeProtocolValidation || no.NousRequestTags != "a=b" || no.MaxConcurrentStreams != 4 {
		t.Fatalf("nous overrides: %+v", no)
	}
	if e := mustEnv(t, FlavorNous, map[string]string{"STREAM_SOCK_READ_TIMEOUT_SEC": "120"}); e.SockRead != 120*time.Second {
		t.Fatalf("nous sock_read above the floor: %v", e.SockRead)
	}
	// an invalid NATIVE_MESSAGES_MODE is native
	if e := mustEnv(t, FlavorOpenRouter, map[string]string{"NATIVE_MESSAGES_MODE": "bogus", "KEY_EXHAUSTED_RETRY_AFTER": "9"}); e.NativeMessagesMode != "native" || e.KeyExhaustedRetryAfter != 9 {
		t.Fatalf("openrouter: %+v", e)
	}
}

// TestC_STREAMING_052_env_invalid_values: startup validation. A bad number, an invalid RESPONSES_UPSTREAM_MODE or
// an invalid COMPATIBILITY_LAYER is an error that names the variable and never echoes the value.
func TestC_STREAMING_052_env_invalid_values(t *testing.T) {
	for _, tc := range []struct {
		f    Flavor
		name string
		val  string
	}{
		{FlavorNvidia, "QUIET_RETRIED_429", "three"},
		{FlavorNvidia, "STREAM_SOCK_READ_TIMEOUT_SEC", "1.5"},
		{FlavorNvidia, "HEARTBEAT_INTERVAL_MS", "fast"},
		{FlavorNous, "HEARTBEAT_INTERVAL_MS", "5000.5"},
		{FlavorNous, "STREAM_SOCK_READ_TIMEOUT_SEC", ""},
		{FlavorOpenRouter, "CONNECT_TIMEOUT_SEC", "abc"},
		{FlavorOpenRouter, "RESPONSES_UPSTREAM_MODE", "sideways"},
		{FlavorNous, "COMPATIBILITY_LAYER", "4"},
	} {
		_, err := ParseStreamEnv(tc.f, lookupOf(map[string]string{tc.name: tc.val}))
		if err == nil {
			t.Fatalf("%s %s=%q: want an error", tc.f, tc.name, tc.val)
		}
		if !strings.Contains(err.Error(), tc.name) || (tc.val != "" && strings.Contains(err.Error(), tc.val)) {
			t.Fatalf("error %q must name %s and not echo the value", err, tc.name)
		}
	}
	if _, err := ParseStreamEnv(Flavor("bogus"), nil); err == nil {
		t.Fatal("unknown flavor accepted")
	}
	if got := StreamEnvNames(FlavorNous); len(got) == 0 || got[0] != "HEARTBEAT_INTERVAL_MS" {
		t.Fatalf("names %v", got)
	}
}

// TestC_STREAMING_006_heartbeat_interval_env: HEARTBEAT_INTERVAL_MS drives the interval (default 5000 ms, float
// seconds = value / 1000, no validation beyond the conversion) and feeds Opts directly.
func TestC_STREAMING_006_heartbeat_interval_env(t *testing.T) {
	for f, want := range map[Flavor]time.Duration{FlavorNvidia: 5 * time.Second, FlavorNous: 5 * time.Second, FlavorOpenRouter: 5 * time.Second} {
		if e := mustEnv(t, f, nil); e.HeartbeatInterval != want {
			t.Fatalf("%s default %v", f, e.HeartbeatInterval)
		}
		if e := mustEnv(t, f, map[string]string{"HEARTBEAT_INTERVAL_MS": "1500"}); e.HeartbeatInterval != 1500*time.Millisecond {
			t.Fatalf("%s override %v", f, e.HeartbeatInterval)
		}
	}
	// zero or negative is accepted (no validation); the pump treats a non-positive interval as "no idle logic"
	e := mustEnv(t, FlavorOpenRouter, map[string]string{"HEARTBEAT_INTERVAL_MS": "0"})
	o := Opts{Heartbeat: HeartbeatBoundary, Interval: e.HeartbeatInterval}
	if o.idleWindow() != 0 {
		t.Fatalf("idle window %v", o.idleWindow())
	}
}

// TestC_STREAMING_009_sock_read_env: the per-read idle timeout comes from STREAM_SOCK_READ_TIMEOUT_SEC (300 s
// default in all three wrappers) and is what Opts.ReadTimeout carries; Opts has no total-stream deadline at all.
func TestC_STREAMING_009_sock_read_env(t *testing.T) {
	for _, f := range []Flavor{FlavorNvidia, FlavorNous, FlavorOpenRouter} {
		if e := mustEnv(t, f, nil); e.SockRead != 300*time.Second {
			t.Fatalf("%s sock_read %v", f, e.SockRead)
		}
	}
	if (Opts{}).idleWindow() != 0 {
		t.Fatal("the zero Opts must have no idle logic")
	}
}
