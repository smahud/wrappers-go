// Parity: nvidia-python/src/metrics.py:362-459 | METRICS-009 (Python round() semantics for the summary math)
package metrics

import (
	"math"
	"strconv"
)

// roundN mirrors Python round(x, n) for floats: the closest decimal with n
// digits, ties resolved on the exact binary value (half-even for exact ties).
func roundN(v float64, n int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	s := strconv.FormatFloat(v, 'f', n, 64)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return v
	}
	return f
}

func round1(v float64) float64 { return roundN(v, 1) }

// roundInt mirrors Python round(x) (banker's rounding to an int).
func roundInt(v float64) int64 { return int64(math.RoundToEven(v)) }
