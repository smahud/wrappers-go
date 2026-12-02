// Parity: common/context_recovery.py:19-23,81-123 (the _NUMBER lookarounds and the re.I patterns of _number) | RESPONSES-027
package ctxrecovery

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The Python patterns use lookbehind and lookahead around every number, which RE2 cannot express, and several use lazy
// quantifiers whose backtracking decides which candidate wins. So the patterns are transcribed as small
// continuation-passing matchers with the exact backtracking order of the reference. A matcher tries to match s at
// byte offset i and calls k with every possible end offset, in preference order, until k accepts.
type matcher func(st *state, i int, k func(int) bool) bool

// state carries the subject and the captured numbers of the match in progress.
type state struct {
	s    string
	caps [3][2]int
	// dead memoises the (lazyAny id, offset) pairs whose continuation already failed. The continuation of a lazy gap
	// depends only on the offset, so a second visit cannot succeed; without this the stacked .*? gaps of the
	// "input length ... max_tokens ... context limit ... : A + B > C" pattern are cubic in the message length.
	dead map[[2]int]struct{}
	// spent records, per lazyAny id, the [start, end] spans already scanned to the end of the line without a match.
	spent map[int][][2]int
}

// fold is the per-rune equivalence of re.IGNORECASE on a str pattern: simple lower-casing plus the two extra
// equivalences CPython adds (dotless i and long s). U+0130 and U+212A lower-case to i and k.
func fold(r rune) rune {
	switch r {
	case 0x131:
		return 'i'
	case 0x17f:
		return 's'
	}
	return unicode.ToLower(r)
}

// lit matches a literal case-insensitively.
func lit(text string) matcher {
	want := []rune(text)
	return func(st *state, i int, k func(int) bool) bool {
		j := i
		for _, w := range want {
			if j >= len(st.s) {
				return false
			}
			r, n := utf8.DecodeRuneInString(st.s[j:])
			if r != w && fold(r) != fold(w) {
				return false
			}
			j += n
		}
		return k(j)
	}
}

func seq(ms ...matcher) matcher {
	switch len(ms) {
	case 0:
		return func(_ *state, i int, k func(int) bool) bool { return k(i) }
	case 1:
		return ms[0]
	}
	head, rest := ms[0], seq(ms[1:]...)
	return func(st *state, i int, k func(int) bool) bool {
		return head(st, i, func(j int) bool { return rest(st, j, k) })
	}
}

func alt(ms ...matcher) matcher {
	return func(st *state, i int, k func(int) bool) bool {
		for _, m := range ms {
			if m(st, i, k) {
				return true
			}
		}
		return false
	}
}

// opt is the greedy (?:m)?.
func opt(m matcher) matcher {
	return func(st *state, i int, k func(int) bool) bool {
		return m(st, i, k) || k(i)
	}
}

// pySpace is the \s of a Python str pattern.
func pySpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

// run is a greedy run of runes satisfying pred with at least min repetitions (\s*, \s+, [...]*).
func run(pred func(rune) bool, min int) matcher {
	return func(st *state, i int, k func(int) bool) bool {
		ends := []int{i}
		j := i
		for j < len(st.s) {
			r, n := utf8.DecodeRuneInString(st.s[j:])
			if !pred(r) {
				break
			}
			j += n
			ends = append(ends, j)
		}
		for c := len(ends) - 1; c >= min; c-- {
			if k(ends[c]) {
				return true
			}
		}
		return false
	}
}

func spaces(min int) matcher { return run(pySpace, min) }

// oneOf matches one rune of the set.
func oneOf(set string) matcher {
	return func(st *state, i int, k func(int) bool) bool {
		if i >= len(st.s) {
			return false
		}
		r, n := utf8.DecodeRuneInString(st.s[i:])
		if !strings.ContainsRune(set, r) {
			return false
		}
		return k(i + n)
	}
}

var lazyIDs int

// lazyAny is the lazy .*? : any run of non-newline runes, shortest first. Each instance has its own id for the memo.
// A scan that ran to the end of its line without its continuation succeeding exhausts every later start inside the
// same span, so repeated starts (one per "max_tokens" in the text) cost a lookup instead of another scan.
func lazyAny() matcher {
	lazyIDs++
	id := lazyIDs
	return func(st *state, i int, k func(int) bool) bool {
		for _, sp := range st.spent[id] {
			if sp[0] <= i && i <= sp[1] {
				return false
			}
		}
		j := i
		for {
			key := [2]int{id, j}
			if _, seen := st.dead[key]; !seen {
				if k(j) {
					return true
				}
				if st.dead == nil {
					st.dead = map[[2]int]struct{}{}
				}
				st.dead[key] = struct{}{}
			}
			if j >= len(st.s) || st.s[j] == '\n' {
				if st.spent == nil {
					st.spent = map[int][][2]int{}
				}
				st.spent[id] = append(st.spent[id], [2]int{i, j})
				return false
			}
			_, n := utf8.DecodeRuneInString(st.s[j:])
			j += n
		}
	}
}

// wordish is [0-9A-Za-z_] under re.I: the four non-ASCII letters that fold onto ASCII ones are members too.
func wordish(r rune) bool {
	switch {
	case r >= '0' && r <= '9', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r == '_':
		return true
	}
	return r == 0x130 || r == 0x131 || r == 0x17f || r == 0x212a
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// number is _NUMBER with its capture group n:
//
//	(?<![0-9A-Za-z_.])([0-9]{1,18}(?:,[0-9]{3}){0,5})(?![0-9A-Za-z_]|\.[0-9]|,[0-9])
func number(n int) matcher {
	return func(st *state, i int, k func(int) bool) bool {
		if i > 0 {
			if r, _ := utf8.DecodeLastRuneInString(st.s[:i]); wordish(r) || r == '.' {
				return false
			}
		}
		maxDigits := 0
		for i+maxDigits < len(st.s) && maxDigits < 18 && isDigit(st.s[i+maxDigits]) {
			maxDigits++
		}
		for nd := maxDigits; nd >= 1; nd-- {
			p := i + nd
			// comma groups are only possible after the full digit run (a shorter run is followed by a digit)
			groups := 0
			ends := []int{p}
			for groups < 5 {
				q := p + 4*groups
				if q+3 < len(st.s) && st.s[q] == ',' && isDigit(st.s[q+1]) && isDigit(st.s[q+2]) && isDigit(st.s[q+3]) {
					groups++
					ends = append(ends, p+4*groups)
					continue
				}
				break
			}
			for g := len(ends) - 1; g >= 0; g-- {
				end := ends[g]
				if !numberTail(st.s, end) {
					continue
				}
				st.caps[n] = [2]int{i, end}
				if k(end) {
					return true
				}
			}
		}
		return false
	}
}

// numberTail is the lookahead (?![0-9A-Za-z_]|\.[0-9]|,[0-9]).
func numberTail(s string, end int) bool {
	if end >= len(s) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(s[end:])
	if wordish(r) {
		return false
	}
	if (r == '.' || r == ',') && end+1 < len(s) && isDigit(s[end+1]) {
		return false
	}
	return true
}

// search is re.search: the leftmost start at which the matcher succeeds.
func search(m matcher, text string) (*state, bool) {
	st := &state{s: text}
	for i := 0; i <= len(text); {
		if m(st, i, func(int) bool { return true }) {
			return st, true
		}
		if i >= len(text) {
			break
		}
		_, n := utf8.DecodeRuneInString(text[i:])
		i += n
	}
	return nil, false
}

// capture returns group n of a successful search with its commas removed.
func (st *state) capture(n int) string {
	return strings.ReplaceAll(st.s[st.caps[n][0]:st.caps[n][1]], ",", "")
}
