// Parity: common/auth.py:32-212 | AUTH-001, AUTH-002, AUTH-003, AUTH-004, AUTH-005, AUTH-021, AUTH-041, AUTH-044, RESPONSES-006, CONTRACT-027, CONTRACT-032
package httpx

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/logx"
)

// EnvFunc reads a call-time environment variable. nil means the live process view, envfile.Current().Get, so
// a reload (BEARER_TOKEN rotation or revocation) is effective on the next request (AUTH-001, D7).
type EnvFunc func(name string) string

func (f EnvFunc) get(name string) string {
	if f == nil {
		return envfile.Current().Get(name)
	}
	return f(name)
}

// BearerToken is the configured client token, re-read on every call and stripped. Unset and whitespace-only
// both mean "no token configured" (AUTH-001).
func BearerToken(env EnvFunc, name string) string {
	if name == "" {
		name = "BEARER_TOKEN"
	}
	return pyStrip(env.get(name))
}

// AuthDisabledCommon is common.auth.auth_disabled: DISABLE_AUTH (stripped, lower-cased) in {1,true,yes,on,y}.
// Used by Nous and the MCP endpoints (AUTH-005, CONTRACT-032).
func AuthDisabledCommon(env EnvFunc) bool {
	switch asciiLower(pyStrip(env.get("DISABLE_AUTH"))) {
	case "1", "true", "yes", "on", "y":
		return true
	}
	return false
}

// AuthDisabledNvidia is the NVIDIA middleware test: os.environ.get('DISABLE_AUTH') truthiness, so ANY
// non-empty value (even "0" or "false") disables auth on non-public paths (AUTH-005, CONTRACT-032).
func AuthDisabledNvidia(env EnvFunc) bool { return env.get("DISABLE_AUTH") != "" }

// AuthDisabledOpenRouter is the OpenRouter rule: stripped, lower-cased value in {1,true,yes} (no "on", no "y").
// OpenRouter evaluates it once at import, so a service computes it once at boot and stores the result
// (AUTH-005); this function holds only the parsing rule.
func AuthDisabledOpenRouter(raw string) bool {
	switch asciiLower(pyStrip(raw)) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// RequireAuthCommon is common.auth.require_auth and the NVIDIA rule: only an explicit false value
// (0,false,no,off,n after strip and lower-case) turns REQUIRE_AUTH off; unset, empty or anything else is true.
func RequireAuthCommon(env EnvFunc) bool {
	switch asciiLower(pyStrip(env.get("REQUIRE_AUTH"))) {
	case "0", "false", "no", "off", "n":
		return false
	}
	return true
}

// RequireAuthOpenRouter is the OpenRouter import-time rule: the false list has no "n" and the default is "true".
func RequireAuthOpenRouter(raw string, set bool) bool {
	if !set {
		raw = "true"
	}
	switch asciiLower(pyStrip(raw)) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}

func hasBearerPrefix(s string) bool {
	if len(s) < 7 || s[6] != ' ' {
		return false
	}
	return asciiLower(s[:6]) == "bearer"
}

// ExtractClientTokens reads the two SDK credentials independently (AUTH-002): Authorization first (a value
// that starts with "bearer ", any case, has the scheme removed; any other value is used whole), then
// x-api-key. Each header is read as its FIRST occurrence, latin-1 decoded and stripped; empty values are
// skipped (AUTH-044). The returned strings are the decoded text (valid UTF-8).
func ExtractClientTokens(h http.Header) []string {
	var out []string
	auth := pyStrip(latin1(firstValue(h, "Authorization")))
	if auth != "" {
		if hasBearerPrefix(auth) {
			out = append(out, pyStrip(auth[7:]))
		} else {
			out = append(out, auth)
		}
	}
	if key := pyStrip(latin1(firstValue(h, "X-Api-Key"))); key != "" {
		out = append(out, key)
	}
	return out
}

func firstValue(h http.Header, name string) string {
	if vs := h[http.CanonicalHeaderKey(name)]; len(vs) > 0 {
		return vs[0]
	}
	return ""
}

// TokensMatch is common.auth.tokens_match: false when either side is empty, otherwise a constant-time
// comparison of the UTF-8 encodings. A token that is not valid UTF-8 (Python: UnicodeError) never matches.
// Because client tokens are latin-1 decoded first (ExtractClientTokens), a client sending the UTF-8 bytes of
// a non-ASCII token does NOT match the env token, exactly as in the reference (AUTH-003, owner decision
// recorded in the package tests: byte-faithful).
func TokensMatch(client, server string) bool {
	if client == "" || server == "" {
		return false
	}
	if !utf8.ValidString(client) || !utf8.ValidString(server) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(client), []byte(server)) == 1
}

// AuthenticatedClientToken is common.auth.authenticated_client_token: the first credential that matches the
// configured token (so a stale secondary header cannot change the principal), else the first credential, else "".
func AuthenticatedClientToken(h http.Header, configured string) string {
	cands := ExtractClientTokens(h)
	for _, c := range cands {
		if TokensMatch(c, configured) {
			return c
		}
	}
	if len(cands) > 0 {
		return cands[0]
	}
	return ""
}

// AuthResult is the outcome of CheckAuth.
type AuthResult struct {
	OK      bool
	Status  int // 401 or 503 when not OK
	Message string
}

var authOK = AuthResult{OK: true}

// CheckAuth is common.auth.check_auth, the canonical decision of Nous and the MCP endpoints: DISABLE_AUTH
// (common parsing) allows; no token configured gives 503 "Server auth not configured" while REQUIRE_AUTH
// is not an explicit false value, else the request is served open; with a token, ANY credential of
// ExtractClientTokens that matches authorises. envVar defaults to BEARER_TOKEN; surface is used only in
// the log lines.
func CheckAuth(h http.Header, env EnvFunc, envVar, surface string, log *logx.Logger) AuthResult {
	if AuthDisabledCommon(env) {
		return authOK
	}
	if envVar == "" {
		envVar = "BEARER_TOKEN"
	}
	server := BearerToken(env, envVar)
	if server == "" {
		if RequireAuthCommon(env) {
			log.Errorf("%s", logx.AuthUnsetRefusing(envVar, surface))
			return AuthResult{Status: http.StatusServiceUnavailable, Message: "Server auth not configured"}
		}
		log.Warnf("%s", logx.AuthUnsetOpen(envVar, surface))
		return authOK
	}
	for _, c := range ExtractClientTokens(h) {
		if TokensMatch(c, server) {
			return authOK
		}
	}
	return AuthResult{Status: http.StatusUnauthorized, Message: "Unauthorized"}
}

// IsPublicPath is common.auth.is_public_path: an exact match in publicAny (any method), or for GET an exact
// match in publicGet or a prefix match against getPrefixes. The path is compared exactly: case-sensitive,
// trailing slash significant, no query string; HEAD is not GET (AUTH-041).
func IsPublicPath(path, method string, publicAny, publicGet map[string]struct{}, getPrefixes []string) bool {
	if _, ok := publicAny[path]; ok {
		return true
	}
	if method == http.MethodGet {
		if _, ok := publicGet[path]; ok {
			return true
		}
		for _, p := range getPrefixes {
			if len(path) >= len(p) && path[:len(p)] == p {
				return true
			}
		}
	}
	return false
}

// PathSet builds a lookup set for IsPublicPath.
func PathSet(paths ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		m[p] = struct{}{}
	}
	return m
}

// PrincipalStyle selects the response-store principal derivation of a wrapper (AUTH-021, RESPONSES-006).
type PrincipalStyle int

const (
	// PrincipalNvidia (also Nous): sha256(token)[:24]; without a token the client host is hashed the same way;
	// without either the literal "anonymous".
	PrincipalNvidia PrincipalStyle = iota
	// PrincipalOpenRouter: sha256(token)[:16]; no IP fallback; the literal "anon" without a token.
	PrincipalOpenRouter
	// PrincipalCommon is common.auth.response_store_principal: sha256(token)[:24] else sha256("anon|<ip>")[:24]
	// (ip "unknown" when there is no client).
	PrincipalCommon
)

func shaHex(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:n]
}

// Principal derives the tenant principal that namespaces stored responses. The raw credential is never used
// as a key. The configured token is read through env on every call (nil = live process view).
func Principal(style PrincipalStyle, r *http.Request, env EnvFunc) string {
	tok := AuthenticatedClientToken(r.Header, BearerToken(env, "BEARER_TOKEN"))
	switch style {
	case PrincipalOpenRouter:
		if tok == "" {
			return "anon"
		}
		return shaHex(tok, 16)
	case PrincipalCommon:
		if tok != "" {
			return shaHex(tok, 24)
		}
		return shaHex("anon|"+ClientIP(r), 24)
	default:
		if tok == "" && r.RemoteAddr != "" {
			if ip := ClientIP(r); ip != "unknown" {
				tok = ip
			}
		}
		if tok == "" {
			return "anonymous"
		}
		return shaHex(tok, 24)
	}
}
