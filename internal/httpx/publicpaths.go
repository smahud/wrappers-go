// Parity: nvidia-python/src/main.py:2775-2795,2822-2840; openrouter/src/main.py:875-921; common/auth.py:179-196 | AUTH-008, AUTH-009, AUTH-013, AUTH-041, DEPLOY-037, CONTRACT-028, CONTRACT-029
package httpx

import (
	"net/http"
	"strings"
)

// nvidiaPublicAny is the any-method public list of the NVIDIA middleware. On top of it, every path that starts
// with "/metrics/" or "/stats" is public for any method: POST /metrics/reset is therefore unauthenticated, a
// documented quirk of the reference (AUTH-009) that is reproduced, not fixed.
var nvidiaPublicAny = PathSet(
	"/health", "/ready", "/metrics", "/metrics/prom",
	"/metrics/models", "/metrics/models/timeseries", "/metrics/keys",
	"/metrics/activity", "/metrics/rate-limits", "/metrics/model-status",
	"/metrics/chart", "/stats", "/events", "/version", "/api/version",
	"/", "/favicon.ico", "/dashboard", "/dashboard.html",
)

// nvidiaPublicGet lists the GET-only public paths (exact).
var nvidiaPublicGet = PathSet(
	"/v1/models", "/v1/engines", "/version", "/api/version", "/api/tags",
	"/api/v1/models", "/models", "/props", "/v1/props",
	"/v1/capabilities", "/v1/capabilities/params", "/v1/nim/metadata",
)

// nvidiaPublicGetPrefixes are the GET-only public prefixes.
var nvidiaPublicGetPrefixes = []string{
	"/v1/models/", "/v1/engines/", "/v1/nim/metadata/", "/catalog/", "/mcp/",
}

// NvidiaIsPublic is the is_public computation of the NVIDIA auth middleware (AUTH-009).
func NvidiaIsPublic(path, method string) bool {
	if _, ok := nvidiaPublicAny[path]; ok {
		return true
	}
	if strings.HasPrefix(path, "/metrics/") || strings.HasPrefix(path, "/stats") {
		return true
	}
	return IsPublicPath(path, method, nil, nvidiaPublicGet, nvidiaPublicGetPrefixes)
}

// nvidiaKnownStems are the route stems whose unauthenticated requests get 401; any other path other than "/"
// gets the 404 "Unknown endpoint" mask (AUTH-008).
var nvidiaKnownStems = []string{
	"/v1/chat/completions", "/v1/completions", "/v1/embeddings",
	"/v1/models", "/v1/engines", "/v1/images", "/v1/audio",
	"/v1/moderations", "/v1/responses", "/v1/files", "/v1/genai",
	"/v1/fine_tuning", "/v1/batches", "/v1/ranking", "/v1/infer",
	"/v1/native", "/v1/messages", "/v1/messages/count_tokens",
	"/v1/capabilities", "/v1/capabilities/params", "/v1/nim",
	"/v2/", "/api/", "/v1/complete",
	"/dashboard", "/dashboard.html",
	"/metrics", "/metrics/prom", "/metrics/models",
	"/metrics/keys", "/metrics/activity", "/metrics/rate-limits",
	"/metrics/model-status", "/metrics/chart",
	"/stats", "/events", "/version", "/api/version",
	"/admin", "/catalog", "/mcp",
}

// NvidiaKnownPath reports whether path equals or starts with a known stem (stems ending in "/" also match
// without the slash). Prefix semantics are the reference's: "/v1/messagesXYZ" is known.
func NvidiaKnownPath(path string) bool {
	if path == "/" {
		return true
	}
	for _, s := range nvidiaKnownStems {
		if path == strings.TrimRight(s, "/") || strings.HasPrefix(path, s) {
			return true
		}
	}
	return false
}

var openRouterPublicAny = PathSet(
	"/health", "/ready", "/metrics", "/metrics/prom", "/dashboard", "/stats",
	"/catalog/health", "/catalog/ready", "/catalog/metrics",
)

var openRouterPublicGet = PathSet(
	"/api/tags", "/v1/models", "/v1/capabilities", "/v1/capabilities/params",
	"/version", "/mcp/sse", "/mcp",
	"/metrics/models", "/metrics/keys", "/metrics/activity",
	"/metrics/chart/hourly", "/metrics/chart/daily", "/metrics/tokens",
	"/metrics/rate-limits", "/metrics/model-status",
)

// OpenRouterIsPublic is _is_public_path of the OpenRouter middleware: exact matches, GET-gated, plus the
// GET prefixes "/v1/models/" and "/catalog/" (AUTH-013).
func OpenRouterIsPublic(path, method string) bool {
	return IsPublicPath(path, method, openRouterPublicAny, openRouterPublicGet, []string{"/v1/models/", "/catalog/"})
}

// OpenRouterManagementPrefix marks the loopback-only provisioning surface (AUTH-012, AUTH-014).
const OpenRouterManagementPrefix = "/openrouter/"

// IsLoopbackClient is _is_loopback_client: the peer host must be one of 127.0.0.1, ::1, localhost or
// testclient; a missing peer is not loopback (AUTH-014).
func IsLoopbackClient(r *http.Request) bool {
	if r.RemoteAddr == "" {
		return false
	}
	switch ClientIP(r) {
	case "127.0.0.1", "::1", "localhost", "testclient":
		return true
	}
	return false
}
