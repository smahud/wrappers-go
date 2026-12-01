// Parity: nvidia-python/src/key_pool.py:176-204 (V-10 key-material exposure fix) | KEYPOOL-032, CONTRACT-015
package keypool

import (
	"fmt"
	"io"
)

// Secret is an API key that never renders itself. Every formatting verb,
// JSON and text marshalling print "***"; the raw value is available only
// through Reveal, which the proxy request builder (and tests) call.
type Secret string

// Redacted is what every rendering of a Secret prints.
const Redacted = "***"

// String implements fmt.Stringer.
func (s Secret) String() string { return Redacted }

// GoString implements fmt.GoStringer (%#v).
func (s Secret) GoString() string { return `keypool.Secret("` + Redacted + `")` }

// Format implements fmt.Formatter so that no verb can leak the value.
func (s Secret) Format(f fmt.State, verb rune) { _, _ = io.WriteString(f, Redacted) }

// MarshalJSON implements json.Marshaler.
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + Redacted + `"`), nil }

// MarshalText implements encoding.TextMarshaler.
func (s Secret) MarshalText() ([]byte, error) { return []byte(Redacted), nil }

// Reveal returns the raw credential. Only proxy request building may use it
// (archlint R12).
func (s Secret) Reveal() string { return string(s) }

// Prefix returns the only key material the pool ever exposes: the first six
// characters followed by "...", or "unknown" for an empty key.
func (s Secret) Prefix() string {
	if s == "" {
		return "unknown"
	}
	n := 0
	for i := range string(s) {
		if n == 6 {
			return string(s)[:i] + "..."
		}
		n++
	}
	return string(s) + "..."
}
