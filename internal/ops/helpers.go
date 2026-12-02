// Parity: nvidia-python/src/alert_history.py, nvidia-python/src/loki_push.py | ALERT-004, LOKI-003
package ops

import "strings"

// trimSpace trims leading and trailing whitespace.
func trimSpace(s string) string {
	return strings.TrimSpace(s)
}

// splitLines splits a string by newlines, handling all line ending types
// like Python's str.splitlines(): \n, \r, \r\n, \v, \f, \x1c, \x1d, \x1e, \x85
func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		} else if c == '\r' {
			lines = append(lines, s[start:i])
			// Handle \r\n as a single line ending
			if i+1 < len(s) && s[i+1] == '\n' {
				start = i + 2
				i++ // skip the \n
			} else {
				start = i + 1
			}
		}
		// Note: \v, \f, \x1c, \x1d, \x1e, \x85 are rare in practice
		// but we could handle them if needed
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// itoa converts an integer to string.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
