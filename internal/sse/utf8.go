// Parity: nvidia-python/src/responses_compat.py:641-668 (line.decode('utf-8', errors='replace')); common/translations/shared.py chunk decode | STREAMING-012
package sse

import "unicode/utf8"

// ToValidUTF8 returns b with every invalid UTF-8 sequence replaced by U+FFFD exactly the way Python's
// bytes.decode('utf-8', errors='replace') does (one replacement per maximal invalid subpart, so a truncated
// three-byte sequence yields one U+FFFD, not two). The input is returned unchanged (no copy) when already valid.
// Translators that mirror the Python 'replace' decode of an upstream line call this on Frame payloads.
func ToValidUTF8(b []byte) []byte {
	if utf8.Valid(b) {
		return b
	}
	i := 0
	for i < len(b) && b[i] < 0x80 {
		i++
	}
	out := make([]byte, 0, len(b)+8)
	out = append(out, b[:i]...)
	for i < len(b) {
		c := b[i]
		if c < 0x80 {
			out = append(out, c)
			i++
			continue
		}
		n := 0
		lo, hi := byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			n = 2
		case c == 0xE0:
			n, lo = 3, 0xA0
		case c >= 0xE1 && c <= 0xEC, c == 0xEE, c == 0xEF:
			n = 3
		case c == 0xED:
			n, hi = 3, 0x9F
		case c == 0xF0:
			n, lo = 4, 0x90
		case c >= 0xF1 && c <= 0xF3:
			n = 4
		case c == 0xF4:
			n, hi = 4, 0x8F
		default:
			out = append(out, "�"...)
			i++
			continue
		}
		k := 1
		for ; k < n; k++ {
			if i+k >= len(b) {
				break
			}
			d := b[i+k]
			l, h := byte(0x80), byte(0xBF)
			if k == 1 {
				l, h = lo, hi
			}
			if d < l || d > h {
				break
			}
		}
		if k == n {
			out = append(out, b[i:i+n]...)
			i += n
		} else {
			out = append(out, "�"...)
			i += k
		}
	}
	return out
}
