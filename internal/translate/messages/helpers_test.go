// Parity: test helpers for the translate/messages contract tests | TRANSLATIONS-007
package messages

import (
	"encoding/base64"
	"regexp"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

func mo(t testing.TB, s string) *jsonedit.Obj {
	t.Helper()
	o, err := jsonedit.Parse([]byte(s))
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return o
}

func eq(t testing.TB, got *jsonedit.Obj, want string) {
	t.Helper()
	if got == nil {
		t.Fatalf("got nil, want %s", want)
	}
	if g := string(got.Bytes()); g != want {
		t.Fatalf("mismatch\n got: %s\nwant: %s", g, want)
	}
}

func eqStr(t testing.TB, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("mismatch\n got: %q\nwant: %q", got, want)
	}
}

// pinClock fixes the time sources for the duration of a test.
func pinClock(t testing.TB, ms, sec int64) {
	t.Helper()
	om, os := nowMillis, nowSecond
	nowMillis = func() int64 { return ms }
	nowSecond = func() int64 { return sec }
	t.Cleanup(func() { nowMillis, nowSecond = om, os })
}

func matches(t testing.TB, re, s string) {
	t.Helper()
	if !regexp.MustCompile(re).MatchString(s) {
		t.Fatalf("%q does not match %s", s, re)
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func collectFilter(chunks []string) (thinking, text string) {
	f := NewThinkTagStreamFilter()
	var th, tx strings.Builder
	add := func(ps []Piece) {
		for _, p := range ps {
			if p.Kind == Thinking {
				th.WriteString(p.Text)
			} else {
				tx.WriteString(p.Text)
			}
		}
	}
	for _, c := range chunks {
		add(f.Feed(c))
	}
	add(f.Close())
	return th.String(), tx.String()
}
