// Parity: nvidia-python/src/anthropic_compat.py:1039-1071; openrouter/src/main.py:3155-3190; nous/src/main.py:1796-1838; common/translations/shared.py:772-790 | STREAMING-012, STREAMING-017, STREAMING-018
package msgstream

import (
	"bytes"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// lineBuf is the Python `buffer += chunk; lines = buffer.split("\n"); buffer = lines.pop()` accumulator. Every Python
// translator splits on LF only and strips each line; frame boundaries chosen by sse.Scanner are irrelevant, so the
// translators feed the raw bytes of each frame here and see exactly the lines the reference saw.
type lineBuf struct {
	b   []byte
	off int
}

func (l *lineBuf) write(p []byte) {
	if l.off > 0 && l.off == len(l.b) {
		l.b, l.off = l.b[:0], 0
	}
	l.b = append(l.b, p...)
}

// next returns the next complete line (without its LF), decoded with errors="replace".
func (l *lineBuf) next() (string, bool) {
	i := bytes.IndexByte(l.b[l.off:], '\n')
	if i < 0 {
		return "", false
	}
	line := l.b[l.off : l.off+i]
	l.off += i + 1
	return validUTF8(line), true
}

// rest is the unterminated tail left in the buffer.
func (l *lineBuf) rest() string { return validUTF8(l.b[l.off:]) }

// compact drops consumed bytes so the buffer never grows with the stream.
func (l *lineBuf) compact() {
	if l.off == 0 {
		return
	}
	n := copy(l.b, l.b[l.off:])
	l.b, l.off = l.b[:n], 0
}

// validUTF8 is bytes.decode("utf-8", errors="replace").
func validUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return strings.ToValidUTF8(string(b), "\ufffd")
}

// normalizeCR is OpenRouter's `_normalize_sse_newlines`: CRLF and lone CR both become LF.
func normalizeCR(b []byte) []byte {
	if bytes.IndexByte(b, '\r') < 0 {
		return b
	}
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(b, []byte("\r"), []byte("\n"))
}

// asciiStrip is bytes.strip(): ASCII whitespace only (Nous strips raw bytes, unlike the str-based translators).
func asciiStrip(b []byte) []byte {
	return bytes.Trim(b, " \t\n\r\v\f")
}

// parseData is `json.loads(data)`. ok is false when Python would raise JSONDecodeError (the line is then dropped).
// obj is non-nil for a JSON object; any other valid value is returned as the raw text in val.
func parseData(data string) (obj *jsonedit.Obj, val raw, ok bool) {
	o, err := jsonedit.Parse([]byte(data))
	if err == nil {
		return o, nil, true
	}
	if errors.Is(err, jsonedit.ErrNotObject) {
		return nil, raw(pyStrip(data)), true
	}
	return nil, nil, false
}
