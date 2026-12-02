// Parity: docs/architecture/CORE_V2_DESIGN.md:295 (section 5.4 observation levels L0-L4) | enabling WP09, owns no contract IDs
// Package diff holds everything the differential runner decides without
// starting a process: the recorded Observation of one scenario, the five
// comparison levels of design section 5.4, the allowed-diff list, the results
// file and the delta-debug shrinker.
package diff

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

// Blob is a byte string that marshals as a JSON string when it is valid UTF-8
// and as {"b64": "..."} otherwise, so goldens stay readable and lossless.
type Blob []byte

// MarshalJSON implements json.Marshaler.
func (b Blob) MarshalJSON() ([]byte, error) {
	if utf8.Valid(b) {
		return json.Marshal(string(b))
	}
	return json.Marshal(map[string]string{"b64": base64.StdEncoding.EncodeToString(b)})
}

// UnmarshalJSON implements json.Unmarshaler.
func (b *Blob) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '{' {
		var m struct {
			B64 string `json:"b64"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			return err
		}
		d, err := base64.StdEncoding.DecodeString(m.B64)
		if err != nil {
			return err
		}
		*b = d
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	*b = Blob(s)
	return nil
}

// Resp is what a client request returned.
type Resp struct {
	Name   string              `json:"name,omitempty"`
	Status int                 `json:"status"`
	Header map[string][]string `json:"header,omitempty"` // lower-case names, hop-by-hop headers removed
	Body   Blob                `json:"body,omitempty"`
	// Truncated holds the read error that ended the body early ("" = clean end).
	Truncated string `json:"truncated,omitempty"`
	// Aborted is true when the client closed the socket on purpose.
	Aborted bool `json:"aborted,omitempty"`
	// Error is set when no response was obtained (refused, timeout before headers).
	Error string `json:"error,omitempty"`
}

// Up is one request the mock upstream received.
type Up struct {
	Seq    int                 `json:"seq"`
	Method string              `json:"method"`
	Path   string              `json:"path"`
	Query  string              `json:"query,omitempty"`
	Key    string              `json:"key,omitempty"` // "k1".."kN", "k?" for an unknown credential, "" for none
	Header map[string][]string `json:"header,omitempty"`
	Body   Blob                `json:"body,omitempty"`
	Mode   string              `json:"mode,omitempty"`
	Status int                 `json:"status,omitempty"`
	// ClientGone: the wrapper closed the upstream connection before the response ended.
	ClientGone bool `json:"client_gone,omitempty"`
}

// Observation is everything recorded for one scenario on one target.
type Observation struct {
	Responses []Resp `json:"responses"`
	Upstream  []Up   `json:"upstream,omitempty"`
	Probes    []Resp `json:"probes,omitempty"`
	// Leaks lists fake credentials found in response bodies or headers (invariant O2).
	Leaks []string `json:"leaks,omitempty"`
	// NativeExpect holds the bytes the mock upstream sends for the first upstream
	// request of a native-sse scenario (fetched by replaying that request
	// directly against the mock); the oracle compares the client's stream to it.
	NativeExpect Blob `json:"native_expect,omitempty"`
}

// Diff is one difference between two observations.
type Diff struct {
	Level string `json:"level"` // L0 status/headers, L1 JSON body, L2 SSE frames, L3 bytes, L4 side effects, O2 invariant
	Where string `json:"where"` // "response[1:chat]", "upstream[0]", "probe[/health]"
	Field string `json:"field"` // "status", "header:content-type", "body$.choices[0].message", ...
	A     string `json:"a"`
	B     string `json:"b"`
}

func (d Diff) String() string {
	return fmt.Sprintf("%s %s %s: %s != %s", d.Level, d.Where, d.Field, d.A, d.B)
}

// clip shortens a rendered value for reports.
func clip(s string) string {
	const max = 160
	if len(s) <= max {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
