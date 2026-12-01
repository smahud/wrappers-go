// Parity: nvidia-python/src/main.py (heartbeat only between frames, STREAMING-005/006 consumer: WP10); common/sse.py:155-164 | STREAMING-013
package sse

// Boundary tracks the last four bytes written to a client so a heartbeat comment is only inserted between frames.
// The zero value is at a boundary (nothing written yet). It never normalises or buffers anything. Writing an empty
// slice changes nothing (Python skips empty chunks).
type Boundary struct {
	tail [4]byte
	n    int // bytes seen, capped at 4
}

// Write records p (io.Writer shape so it can sit in an io.MultiWriter); it never fails.
func (b *Boundary) Write(p []byte) (int, error) {
	b.Observe(p)
	return len(p), nil
}

// Observe records the bytes that were just sent.
func (b *Boundary) Observe(p []byte) {
	if len(p) >= 4 {
		copy(b.tail[:], p[len(p)-4:])
		b.n = 4
		return
	}
	for _, c := range p {
		copy(b.tail[:3], b.tail[1:])
		b.tail[3] = c
		if b.n < 4 {
			b.n++
		}
	}
}

// at returns the byte i positions from the end (0 = last); callers must ensure i < b.n.
func (b *Boundary) at(i int) byte { return b.tail[3-i] }

// AtBoundary reports whether the stream is between frames: nothing has been written yet, or the last bytes written
// end with LF LF or CRLF CRLF. This is deliberately stricter than the Scanner's frame terminators (common/compat.py
// _chunks_with_heartbeat keeps a 4-byte tail and tests endswith(b"\n\n", b"\r\n\r\n")): a lone CR, a half CRLF
// ("\r\n\r") or a mixed "\n\r\n" tail is not a boundary, so a heartbeat never lands halfway through a delimiter.
func (b *Boundary) AtBoundary() bool {
	if b.n == 0 {
		return true
	}
	if b.n >= 2 && b.at(0) == '\n' && b.at(1) == '\n' {
		return true
	}
	return b.n >= 4 && b.at(0) == '\n' && b.at(1) == '\r' && b.at(2) == '\n' && b.at(3) == '\r'
}

// Reset returns the tracker to its initial state.
func (b *Boundary) Reset() { *b = Boundary{} }
