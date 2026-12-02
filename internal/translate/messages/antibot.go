// Parity: common/model/errors.py:17-63 | TRANSLATIONS-045, CONTRACT-045
package messages

import "strings"

// This is a private copy of errclass.LooksAntiBot: the layering rule (design section 2.2, R11) lets translate/* import
// only jsonedit, sse and translate/messages, so the detector used by NormalizeUpstreamError is repeated here. The marker
// lists are the Python tuples verbatim.

var antiBotHTMLPrefixes = []string{"<!doctype", "<html", "<?xml"}

var antiBotMarkers = []string{
	"cloudflare", "cf-ray", "cf-chl", "cf-connecting-ip",
	"used cloudflare to restrict access", "access denied",
	"captcha", "just a moment", "security check", "verify you are human",
}

var antiBotStrongMarkers = []string{
	"cf-ray", "cf-chl", "used cloudflare to restrict access",
	"anti-bot protection blocked the request",
}

// AntiBotMessage is the sanitised message that replaces a raw anti-bot HTML page.
const AntiBotMessage = "Upstream anti-bot protection blocked the request (transient transport block, not an authentication failure)"

// errorText is error_text(payload) for a raw value: a string is cut to 4000 code points, anything else is
// json.dumps(ensure_ascii=False) cut to 4000.
func errorText(r raw) string {
	if s, ok := decodeStr(r); ok {
		return truncRunes(s, 4000)
	}
	if s, ok := pyJSONDumpsUTF8(r); ok {
		return truncRunes(s, 4000)
	}
	return truncRunes(pyStr(r), 4000)
}

// looksAntiBot is looks_anti_bot_challenge over error_text.
func looksAntiBot(text string) bool {
	text = pyLStrip(strings.ToLower(text))
	for _, p := range antiBotHTMLPrefixes {
		if strings.HasPrefix(text, p) {
			return true
		}
	}
	for _, m := range antiBotStrongMarkers {
		if strings.Contains(text, m) {
			return true
		}
	}
	hits := 0
	for _, m := range antiBotMarkers {
		if strings.Contains(text, m) {
			hits++
		}
	}
	return hits >= 2
}
