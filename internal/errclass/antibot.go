// Parity: common/model/errors.py:31-63; common/translations/shared.py:370-464 | KEYPOOL-045, KEYPOOL-047
package errclass

import (
	"regexp"
	"strings"
)

var antiBotHTMLPrefixes = []string{"<!doctype", "<html", "<?xml"}

var antiBotMarkers = []string{
	"cloudflare", "cf-ray", "cf-chl", "cf-connecting-ip",
	"used cloudflare to restrict access", "access denied",
	"captcha", "just a moment", "security check", "verify you are human",
}

// Strongly identifying markers that suffice on their own.
var antiBotStrongMarkers = []string{
	"cf-ray", "cf-chl", "used cloudflare to restrict access",
	"anti-bot protection blocked the request",
}

// LooksAntiBot mirrors looks_anti_bot_challenge: HTML anti-bot pages are
// transient transport blocks, never credential failures.
func LooksAntiBot(p Payload) bool {
	text := PyLStrip(strings.ToLower(p.ErrorText()))
	for _, pre := range antiBotHTMLPrefixes {
		if strings.HasPrefix(text, pre) {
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

var modelCapacityMarkers = []string{
	"no deployments available", "selected model", "cooldown_list",
	"invalid model name", "model unavailable",
}

var modelScoped403Markers = []string{
	"only available on", "agentic harness", "not available in your region", "model is currently not",
}

var modelIDRe = regexp.MustCompile(`[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]+`)

// LooksModelScopedForbidden mirrors looks_model_scoped_forbidden.
func LooksModelScopedForbidden(p Payload) bool {
	blob := p.blob()
	if strings.Contains(blob, "your api key") || strings.Contains(blob, "your account") || strings.Contains(blob, "api key") {
		return false
	}
	for _, m := range modelScoped403Markers {
		if strings.Contains(blob, m) {
			return true
		}
	}
	if !strings.Contains(blob, "http") && modelIDRe.MatchString(blob) {
		return true
	}
	return false
}

// LooksModelCapacity mirrors looks_model_capacity_error.
func LooksModelCapacity(p Payload) bool {
	blob := p.blob()
	for _, m := range modelCapacityMarkers {
		if strings.Contains(blob, m) {
			return true
		}
	}
	return false
}
