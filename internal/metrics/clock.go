// Parity: n/a (injectable wall clock so commit/persist/prune cadences are testable with a fake clock; the originals call time.time() inline)
package metrics

import "time"

// Clock is the only time source used by the package. Production code passes
// nil (RealClock); tests pass a fake.
type Clock interface {
	Now() time.Time
}

// RealClock reads the wall clock.
type RealClock struct{}

// Now returns time.Now().
func (RealClock) Now() time.Time { return time.Now() }

// unixSeconds mirrors Python time.time(): float seconds since the epoch.
func unixSeconds(t time.Time) float64 {
	return float64(t.UnixNano()) / 1e9
}
