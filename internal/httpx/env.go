// Parity: nvidia-python/src/main.py:1165-1203; nous/src/main.py:688-700; openrouter/src/main.py:261-276 | AUTH-005, AUTH-035, CONTRACT-038
package httpx

import (
	"strconv"
)

// EnvIntOr reads an integer from env with a default. A malformed value returns the default.
func EnvIntOr(f func(string) string, name string, def int) int {
	v := f(name)
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return def
	}
	return int(n)
}

// EnvFloatOr reads a float from env with a default. A malformed value returns the default.
func EnvFloatOr(f func(string) string, name string, def float64) float64 {
	v := f(name)
	if v == "" {
		return def
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return def
	}
	return n
}
