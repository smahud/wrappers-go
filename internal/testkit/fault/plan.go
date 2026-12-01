// Parity: tests/e2e_runtime/mock_upstream.py:181-199 (bytesplit/bigchunk/unicode writes) | DEPLOY-049, CONTRACT-051 (harness chunking plans of design 5.5/5.6)
// Package fault holds the fault injectors of the test harness: chunking plans
// that re-cut a response body without changing a single byte, and a raw HTTP
// client that can abort or slow-read a response.
package fault

import (
	"bytes"
	"math/rand"
	"sort"
	"time"
)

// Segment is one upstream write. Delay is applied before Data is written.
type Segment struct {
	Data  []byte
	Delay time.Duration
}

// Plan decides where a byte stream is cut into separate writes. A plan never
// alters, drops or reorders bytes; it only adds write boundaries.
type Plan struct {
	// Name is a stable label used in test names and failure messages.
	Name string
	// Merge removes the natural boundaries that carry no delay before the
	// plan's own cuts are added (the "whole" plan: one write per delay group).
	Merge bool
	// Cuts returns offsets in (0, len(stream)) at which the stream is split.
	Cuts func(stream []byte) []int
}

// Natural keeps the write boundaries the mode itself chose.
func Natural() Plan { return Plan{Name: "natural"} }

// Whole merges every delay-free run of writes into a single write.
func Whole() Plan { return Plan{Name: "whole", Merge: true} }

// Bytes cuts between every pair of bytes (the harshest framing test).
func Bytes() Plan {
	return Plan{Name: "bytes", Cuts: func(s []byte) []int {
		out := make([]int, 0, len(s))
		for i := 1; i < len(s); i++ {
			out = append(out, i)
		}
		return out
	}}
}

// Fixed cuts every n bytes.
func Fixed(n int) Plan {
	if n < 1 {
		n = 1
	}
	return Plan{Name: "fixed", Cuts: func(s []byte) []int {
		var out []int
		for i := n; i < len(s); i += n {
			out = append(out, i)
		}
		return out
	}}
}

// Random cuts the stream into pieces of 1..max bytes, deterministically from seed.
func Random(seed int64, max int) Plan {
	if max < 1 {
		max = 1
	}
	return Plan{Name: "random", Cuts: func(s []byte) []int {
		r := rand.New(rand.NewSource(seed))
		var out []int
		for i := 0; ; {
			i += 1 + r.Intn(max)
			if i >= len(s) {
				return out
			}
			out = append(out, i)
		}
	}}
}

// At cuts at the given absolute offsets (offsets outside the stream are ignored).
func At(offsets ...int) Plan {
	return Plan{Name: "at", Cuts: func(s []byte) []int {
		var out []int
		for _, o := range offsets {
			if o > 0 && o < len(s) {
				out = append(out, o)
			}
		}
		return out
	}}
}

// InsideCRLF cuts between the CR and the LF of every CRLF pair.
func InsideCRLF() Plan {
	return Plan{Name: "inside-crlf", Cuts: func(s []byte) []int {
		var out []int
		for i := 0; i+1 < len(s); i++ {
			if s[i] == '\r' && s[i+1] == '\n' {
				out = append(out, i+1)
			}
		}
		return out
	}}
}

// InsideRune cuts before every UTF-8 continuation byte, so every multibyte
// rune is delivered in as many writes as it has bytes.
func InsideRune() Plan {
	return Plan{Name: "inside-rune", Cuts: func(s []byte) []int {
		var out []int
		for i := 1; i < len(s); i++ {
			if s[i]&0xC0 == 0x80 {
				out = append(out, i)
			}
		}
		return out
	}}
}

// InsideJSONString cuts in the middle of every JSON string literal and between
// a backslash and the character it escapes.
func InsideJSONString() Plan {
	return Plan{Name: "inside-json-string", Cuts: func(s []byte) []int {
		var out []int
		in := false
		start := 0
		for i := 0; i < len(s); i++ {
			c := s[i]
			if in && c == '\\' {
				if i+1 < len(s) {
					out = append(out, i+1)
				}
				i++
				continue
			}
			if c == '"' {
				if !in {
					in, start = true, i
				} else {
					in = false
					if i-start >= 3 {
						out = append(out, start+(i-start)/2)
					}
				}
			}
		}
		return out
	}}
}

// All returns every plan used by the "every chunking plan" self-tests.
func All(seed int64) []Plan {
	return []Plan{Natural(), Whole(), Bytes(), Fixed(3), Fixed(7), Random(seed, 11),
		InsideCRLF(), InsideRune(), InsideJSONString()}
}

// Apply re-cuts segs according to p. Delays stay attached to the byte offset
// where they occurred, so a plan never moves a pause across payload bytes.
func Apply(p Plan, segs []Segment) []Segment {
	var stream []byte
	delays := map[int]time.Duration{}
	bounds := map[int]struct{}{}
	for _, s := range segs {
		if len(s.Data) == 0 {
			continue
		}
		off := len(stream)
		if s.Delay > 0 {
			delays[off] += s.Delay
		}
		if !p.Merge || s.Delay > 0 || off == 0 {
			bounds[off] = struct{}{}
		}
		stream = append(stream, s.Data...)
	}
	if len(stream) == 0 {
		return nil
	}
	bounds[0] = struct{}{}
	if p.Cuts != nil {
		for _, c := range p.Cuts(stream) {
			if c > 0 && c < len(stream) {
				bounds[c] = struct{}{}
			}
		}
	}
	offs := make([]int, 0, len(bounds))
	for o := range bounds {
		offs = append(offs, o)
	}
	sort.Ints(offs)
	out := make([]Segment, 0, len(offs))
	for i, o := range offs {
		end := len(stream)
		if i+1 < len(offs) {
			end = offs[i+1]
		}
		out = append(out, Segment{Data: append([]byte(nil), stream[o:end]...), Delay: delays[o]})
	}
	return out
}

// Join concatenates the data of segs (delays ignored).
func Join(segs []Segment) []byte {
	var b bytes.Buffer
	for _, s := range segs {
		b.Write(s.Data)
	}
	return b.Bytes()
}
