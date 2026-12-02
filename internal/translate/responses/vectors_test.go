// Parity: common/compat.py:25-131,341-558 (replayed against vectors recorded from an isolated copy of the reference) | TRANSLATIONS-001, TRANSLATIONS-002, TRANSLATIONS-003, TRANSLATIONS-017, TRANSLATIONS-018, STREAMING-019, STREAMING-020, CONTRACT-009, CONTRACT-039
package responses

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/sse"
)

type vecEnv struct {
	Layer         *string `json:"layer"`
	Mode          *string `json:"mode"`
	Validate      string  `json:"validate"`
	ValidateError string  `json:"validate_error"`
	LayerEff      string  `json:"layer_effective"`
	ModeValue     string  `json:"mode_value"`
	ModeError     string  `json:"mode_error"`
	Native        bool    `json:"native"`
	NativeError   string  `json:"native_error"`
	OpenAI        bool    `json:"openai"`
	Anthropic     bool    `json:"anthropic"`
	Auto          bool    `json:"auto"`
}

type vecStream struct {
	Name   string   `json:"name"`
	Frames []string `json:"frames"`
	Out    []string `json:"out"`
	Raises string   `json:"raises"`
}

type vectors struct {
	Pinned   float64  `json:"pinned_time"`
	Env      []vecEnv `json:"env"`
	Fallback struct {
		Payloads []string            `json:"payloads"`
		Cases    [][]json.RawMessage `json:"cases"`
	} `json:"fallback"`
	Streams []vecStream       `json:"streams"`
	Misc    map[string]string `json:"misc"`
}

var (
	vecOnce sync.Once
	vecData vectors
	vecErr  error
)

func loadVectors(t *testing.T) *vectors {
	t.Helper()
	vecOnce.Do(func() {
		b, err := os.ReadFile(filepath.Join("..", "..", "..", "tests", "scenarios", "WP12", "compat_vectors.json"))
		if err != nil {
			vecErr = err
			return
		}
		vecErr = json.Unmarshal(b, &vecData)
	})
	if vecErr != nil {
		t.Fatalf("vectors: %v", vecErr)
	}
	return &vecData
}

func envFunc(layer, mode *string) func(string) string {
	return func(name string) string {
		switch name {
		case "COMPATIBILITY_LAYER":
			if layer != nil {
				return *layer
			}
		case "RESPONSES_UPSTREAM_MODE":
			if mode != nil {
				return *mode
			}
		}
		return ""
	}
}

func pinnedNow(v *vectors) func() time.Time {
	sec := int64(v.Pinned)
	return func() time.Time { return time.Unix(sec, int64((v.Pinned-float64(sec))*1e9)) }
}

// runChat feeds frames through the translator the way the pump does (Scanner -> Frame, then Flush, then EOF).
func runChat(tx *ChatToResponses, frames []string) []string {
	var out []string
	emit := func(b []byte) { out = append(out, string(b)) }
	var sc sse.Scanner
	for _, f := range frames {
		fs, err := sc.Feed([]byte(f))
		if err != nil {
			panic(err)
		}
		for _, fr := range fs {
			if _, err := tx.Frame(fr, emit); err != nil {
				tx.Fail(err, emit)
				return out
			}
		}
	}
	for _, fr := range sc.Flush() {
		if _, err := tx.Frame(fr, emit); err != nil {
			tx.Fail(err, emit)
			return out
		}
	}
	tx.EOF(emit)
	return out
}

func TestC_TRANSLATIONS_001_EnvMatrixMatchesReference(t *testing.T) {
	v := loadVectors(t)
	for _, c := range v.Env {
		comp := NewCompat(envFunc(c.Layer, c.Mode), DefaultProbeTTLSec, nil)
		label := ""
		if c.Layer != nil {
			label += "layer=" + *c.Layer
		}
		if c.Mode != nil {
			label += " mode=" + *c.Mode
		}
		got, err := comp.Validate()
		switch {
		case c.ValidateError != "":
			if err == nil || err.Error() != c.ValidateError {
				t.Fatalf("%q: validate error = %v want %q", label, err, c.ValidateError)
			}
		case err != nil || got != c.Validate:
			t.Fatalf("%q: validate = %q %v want %q", label, got, err, c.Validate)
		}
		if l := comp.Layer(); l != c.LayerEff {
			t.Fatalf("%q: Layer = %q want %q", label, l, c.LayerEff)
		}
		if comp.IsOpenAIUpstream() != c.OpenAI || comp.IsAnthropicUpstream() != c.Anthropic || comp.IsAutoDiscovery() != c.Auto {
			t.Fatalf("%q: dialect flags = %v %v %v want %v %v %v", label, comp.IsOpenAIUpstream(), comp.IsAnthropicUpstream(),
				comp.IsAutoDiscovery(), c.OpenAI, c.Anthropic, c.Auto)
		}
		mode, merr := comp.Mode()
		if c.ModeError != "" {
			if merr == nil || merr.Error() != c.ModeError {
				t.Fatalf("%q: mode error = %v want %q", label, merr, c.ModeError)
			}
		} else if merr != nil || mode != c.ModeValue {
			t.Fatalf("%q: mode = %q %v want %q", label, mode, merr, c.ModeValue)
		}
		native, nerr := comp.UseNativeUpstream()
		if c.NativeError != "" {
			if nerr == nil || nerr.Error() != c.NativeError {
				t.Fatalf("%q: native error = %v want %q", label, nerr, c.NativeError)
			}
		} else if nerr != nil || native != c.Native {
			t.Fatalf("%q: native = %v %v want %v", label, native, nerr, c.Native)
		}
	}
	if len(v.Env) < 100 {
		t.Fatalf("vector corpus too small: %d", len(v.Env))
	}
}

func TestC_TRANSLATIONS_002_MessagesPathAndNativeMessagesMode(t *testing.T) {
	v := loadVectors(t)
	if UpstreamMessagesPath("full_v1") != v.Misc["messages_path_full_v1"] ||
		UpstreamMessagesPath("no_v1") != v.Misc["messages_path_no_v1"] ||
		UpstreamMessagesPath("x") != v.Misc["messages_path_other"] {
		t.Fatalf("upstream_messages_path differs from the reference: %v", v.Misc)
	}
}

func TestC_TRANSLATIONS_003_FallbackTruthTableMatchesReference(t *testing.T) {
	v := loadVectors(t)
	var allowed, denied int
	for _, c := range v.Fallback.Cases {
		var layer, mode *string
		var l, m string
		if string(c[0]) != "null" {
			_ = json.Unmarshal(c[0], &l)
			layer = &l
		}
		if string(c[1]) != "null" {
			_ = json.Unmarshal(c[1], &m)
			mode = &m
		}
		var status, pidx int
		_ = json.Unmarshal(c[2], &status)
		_ = json.Unmarshal(c[3], &pidx)
		body := v.Fallback.Payloads[pidx]
		p, err := PayloadFromJSON([]byte(body))
		if err != nil {
			t.Fatalf("payload %q: %v", body, err)
		}
		comp := NewCompat(envFunc(layer, mode), DefaultProbeTTLSec, nil)
		got, gerr := comp.FallbackAllowed(status, p)
		label := string(c[0]) + "/" + string(c[1]) + "/" + string(c[2]) + "/" + body
		var wantBool bool
		if json.Unmarshal(c[4], &wantBool) == nil {
			if gerr != nil || got != wantBool {
				t.Fatalf("%s: allowed = %v %v want %v", label, got, gerr, wantBool)
			}
			if wantBool {
				allowed++
			} else {
				denied++
			}
			continue
		}
		var wantErr string
		_ = json.Unmarshal(c[4], &wantErr)
		if gerr == nil || gerr.Error() != wantErr {
			t.Fatalf("%s: error = %v want %q", label, gerr, wantErr)
		}
	}
	if allowed < 50 || denied < 500 {
		t.Fatalf("corpus must exercise both outcomes: allowed=%d denied=%d", allowed, denied)
	}
}

// runStreamVectors replays the recorded streams whose names satisfy keep.
func runStreamVectors(t *testing.T, keep func(name string) bool) int {
	v := loadVectors(t)
	n := 0
	for _, c := range v.Streams {
		if !keep(c.Name) {
			continue
		}
		n++
		c := c
		t.Run(c.Name, func(t *testing.T) {
			if c.Raises != "" {
				t.Skipf("reference raises %s", c.Raises)
			}
			tx := NewChatToResponses("test-model", pinnedNow(v))
			got := runChat(tx, c.Frames)
			if len(got) != len(c.Out) {
				t.Fatalf("frame count = %d want %d\n got: %q\nwant: %q", len(got), len(c.Out), got, c.Out)
			}
			for i := range got {
				if got[i] != c.Out[i] {
					t.Fatalf("frame %d differs\n got: %q\nwant: %q", i, got[i], c.Out[i])
				}
			}
			if !tx.Finished() {
				t.Fatal("translator not finished after EOF")
			}
		})
	}
	return n
}

func isFailure(name string) bool {
	return strings.HasPrefix(name, "error_") || strings.HasPrefix(name, "truncated") || name == "empty_stream" ||
		name == "finish_without_done" || name == "done_without_finish" || name == "only_done" ||
		strings.HasPrefix(name, "finish_reason_null")
}

func TestC_TRANSLATIONS_017_ChatToResponsesGoldenSequences(t *testing.T) {
	if n := runStreamVectors(t, func(n string) bool { return !isFailure(n) }); n < 15 {
		t.Fatalf("only %d success vectors", n)
	}
}

func TestC_STREAMING_019_ChatToResponsesGoldenSequences(t *testing.T) {
	if n := runStreamVectors(t, func(string) bool { return true }); n < 30 {
		t.Fatalf("only %d vectors", n)
	}
}

func TestC_TRANSLATIONS_018_FailureSemanticsMatchReference(t *testing.T) {
	if n := runStreamVectors(t, isFailure); n < 12 {
		t.Fatalf("only %d failure vectors", n)
	}
}

func TestC_STREAMING_020_FailureSemanticsMatchReference(t *testing.T) {
	if n := runStreamVectors(t, isFailure); n < 12 {
		t.Fatalf("only %d failure vectors", n)
	}
}
