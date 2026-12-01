// Parity: common/translations/shared.py:299-367; nvidia-python/src/main.py:1983-2007 | KEYPOOL-015, KEYPOOL-046, TRANSLATIONS-047, CONTRACT-012
package errclass

import (
	"net/http"
	"time"
)

// DefaultRetryAfter is the fallback used by every provider (seconds).
const DefaultRetryAfter = 65

// IsRetriableStatus mirrors shared.is_retriable_status.
func IsRetriableStatus(status int) bool {
	return status == 429 || status >= 500 || status == 408 || status == 409
}

var retryAfterKeys = []string{"retry_after", "retry_after_seconds", "retry-after"}

// ParseRetryAfter mirrors shared.parse_retry_after: header (integer seconds or
// HTTP-date) > JSON body keys (top level or inside "error") > default; always
// at least 1. now is the clock for HTTP-date deltas.
func ParseRetryAfter(h http.Header, body Payload, def int, now time.Time) int {
	if h != nil {
		if ra := h.Get("Retry-After"); ra != "" {
			if n, ok := pyIntString(ra); ok {
				return clampMin1(n)
			}
			if t, aware, ok := parseRFC2822(ra); ok && aware {
				delta := t.Sub(now).Seconds()
				if delta > 0 {
					return clampMin1(truncToInt64(delta))
				}
			}
		}
	}
	if body.root != nil {
		if errObj := body.errObject(); errObj != nil {
			for _, k := range retryAfterKeys {
				v, ok := errObj.get(k)
				if !ok || v.kind == kNull {
					continue
				}
				if secs, ok := nodeSeconds(v); ok {
					return clampMin1(secs)
				}
			}
		}
	}
	return clampMin1(int64(def))
}

// nodeSeconds mirrors int(float(v)) for the JSON value kinds float() accepts.
func nodeSeconds(v *node) (int64, bool) {
	switch v.kind {
	case kNumber:
		f, ok := pyFloatString(v.num)
		if !ok {
			return 0, false
		}
		return truncToInt64(f), true
	case kString:
		f, ok := pyFloatString(v.str)
		if !ok {
			return 0, false
		}
		return truncToInt64(f), true
	case kBool:
		if v.b {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func clampMin1(n int64) int {
	if n < 1 {
		return 1
	}
	if n > 1<<30 {
		return 1 << 30
	}
	return int(n)
}

// ParseRetryAfterNvidia mirrors nvidia-python _parse_retry_after(value, 65):
// a missing or blank header yields 65, an integer yields max(0, n), a date
// yields max(0, seconds-until), anything unparseable yields 65. Unlike the
// shared parser a zero is meaningful: the pool then cools for 8 s.
func ParseRetryAfterNvidia(value string, present bool, now time.Time) int {
	if !present {
		return DefaultRetryAfter
	}
	s := PyStrip(value)
	if s == "" {
		return DefaultRetryAfter
	}
	if n, ok := pyIntString(s); ok {
		if n < 0 {
			return 0
		}
		if n > 1<<30 {
			return 1 << 30
		}
		return int(n)
	}
	if t, _, ok := parseRFC2822(s); ok {
		d := t.Sub(now).Seconds()
		if d < 0 {
			return 0
		}
		return int(truncToInt64(d))
	}
	return DefaultRetryAfter
}
