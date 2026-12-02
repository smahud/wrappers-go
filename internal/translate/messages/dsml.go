// Parity: common/translations/shared.py:35-105 | TRANSLATIONS-026, CONTRACT-053
package messages

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// specialTokens is _SPECIAL_TOKENS: provider control tokens removed from translated reasoning deltas.
var specialTokens = []string{
	"<|end_of_turn|>", "<|tool_call_begin|>", "<|tool_call_end|>",
	"<|tool_calls_section_begin|>", "<|tool_calls_section_end|>",
	"<|tool_call|>", "<|tool_calls|>",
	"❓", "回答", "<thinking>", "</thinking>",
}

// FilterSpecialTokens is _filter_special_tokens: provider control tokens never reach clients in reasoning text.
// CONTRACT-053.
func FilterSpecialTokens(text string) string {
	for _, tok := range specialTokens {
		text = strings.ReplaceAll(text, tok, "")
	}
	return text
}

// pySpaceClass is Python's \s for str patterns (Unicode whitespace), spelled out because RE2's \s is ASCII only.
const pySpaceClass = `[\t\n\v\f\r \x1c-\x1f\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}]`

var (
	dsmlInvokeRe = regexp.MustCompile(`\|DSML\|invoke` + pySpaceClass + `+name="([^"]+)"[^>]*>([\s\S]*?)</\|DSML\|invoke>`)
	dsmlParamRe  = regexp.MustCompile(`\|DSML\|parameter` + pySpaceClass + `+name="([^"]+)"[^>]*>([\s\S]*?)</\|DSML\|parameter>`)
)

const (
	dsmlOpen  = "|DSML|tool_calls>"
	dsmlClose = "</|DSML|tool_calls>"
)

// nowMillis and nowSecond are the only sources of time and randomness in the package (ids and `created`; random ids use crypto/rand). Tests replace
// them; production callers never do.
var (
	nowMillis = func() int64 { return time.Now().UnixNano() / int64(time.Millisecond) }
	nowSecond = func() int64 { return time.Now().Unix() }
)

// dsmlHash4 is `hash(name) % 10000` (Python's str hash is per-process random, so ids are only required to be
// time/hash based; tests normalise them).
func dsmlHash4(name string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(name); i++ {
		h ^= uint32(name[i])
		h *= 16777619
	}
	return h % 10000
}

// ParseDSMLFromText is parse_dsml_from_text: it splits MiniMax DSML tool markup leaked into content into the clean text
// and Anthropic tool_use blocks (ordered objects type, id, name, input). Fullwidth bars are normalised; an unterminated
// region stays in the clean text and yields no tool; parameter values are always strings. When the text holds no DSML
// tool_calls region the original text is returned unchanged. TRANSLATIONS-026, CONTRACT-053.
func ParseDSMLFromText(text string) (clean string, tools []*jsonedit.Obj) {
	if text == "" || !strings.Contains(strings.ReplaceAll(text, "｜", "|"), "DSML") {
		return text, nil
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "｜", "|"), "<|DSML|", "|DSML|")
	if !strings.Contains(normalized, dsmlOpen) {
		return text, nil
	}
	var parts []string
	cursor := 0
	for {
		s := strings.Index(normalized[cursor:], dsmlOpen)
		if s == -1 {
			parts = append(parts, normalized[cursor:])
			break
		}
		s += cursor
		if s > cursor {
			parts = append(parts, normalized[cursor:s])
		}
		e := strings.Index(normalized[s:], dsmlClose)
		if e == -1 {
			parts = append(parts, normalized[s:]) // incomplete DSML: keep the remainder as text, no tool
			break
		}
		e += s
		segment := normalized[s : e+len(dsmlClose)]
		for _, m := range dsmlInvokeRe.FindAllStringSubmatch(segment, -1) {
			name, inner := m[1], m[2]
			params := jsonedit.NewObj()
			for _, p := range dsmlParamRe.FindAllStringSubmatch(inner, -1) {
				_ = params.Set(p[1], p[2]) // dict(...) semantics: first position, last value
			}
			blk := jsonedit.NewObj()
			_ = blk.Set("type", "tool_use")
			_ = blk.Set("id", fmt.Sprintf("toolu_dsml_%d_%04x", nowMillis(), dsmlHash4(name)))
			_ = blk.Set("name", name)
			_ = blk.Set("input", params)
			tools = append(tools, blk)
		}
		cursor = e + len(dsmlClose)
	}
	return pyStrip(strings.Join(parts, "")), tools
}
