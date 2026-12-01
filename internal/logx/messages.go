// Parity: common/auth.py:160-169; nvidia-python/src/main.py:2806,2809; openrouter/src/main.py:947,964-975; common/body_guard.py:127-129 | AUTH-045, LOG-004
package logx

import "fmt"

// The auth and body-guard operational log lines (no response impact). None of them takes a token or a
// header value: client credentials are never logged by construction (AUTH-045, LOG-004). The em dash
// is the character the original source uses. WP06 and WP15 emit these through a Logger.

// AuthUnsetRefusing is the ERROR line of common.auth.check_auth when no token is configured and
// REQUIRE_AUTH is on; surface may be empty.
func AuthUnsetRefusing(envVar, surface string) string {
	to := ""
	if surface != "" {
		to = " to " + surface
	}
	return fmt.Sprintf("[auth] %s is unset and REQUIRE_AUTH=true — refusing request%s. Configure %s or set REQUIRE_AUTH=false to serve open.",
		envVar, to, envVar)
}

// AuthUnsetOpen is the WARNING line when no token is configured and REQUIRE_AUTH is off.
func AuthUnsetOpen(envVar, surface string) string {
	s := ""
	if surface != "" {
		s = " " + surface
	}
	return fmt.Sprintf("[auth] %s unset and REQUIRE_AUTH=false — serving%s OPEN (insecure)", envVar, s)
}

// AuthNvidiaRefusing is the nvidia middleware ERROR line (BEARER_TOKEN unset, REQUIRE_AUTH on).
func AuthNvidiaRefusing(path string) string {
	return fmt.Sprintf("[auth] BEARER_TOKEN unset and REQUIRE_AUTH=true — refusing %s", path)
}

// AuthNvidiaOpen is the nvidia middleware WARNING line (BEARER_TOKEN unset, REQUIRE_AUTH off).
func AuthNvidiaOpen(path string) string {
	return fmt.Sprintf("[auth] BEARER_TOKEN unset and REQUIRE_AUTH=false — serving %s OPEN (insecure)", path)
}

// AuthOpenRouterRefusing is the openrouter ERROR line; management selects the management-token wording.
func AuthOpenRouterRefusing(management bool, path string) string {
	kind, suffix := "bearer", " and REQUIRE_AUTH=true"
	if management {
		kind, suffix = "management", " (management never fails open)"
	}
	return fmt.Sprintf("[auth] no %s token configured%s — refusing request to %s", kind, suffix, path)
}

// AuthOpenRouterOpen is the openrouter WARNING line (token unset, REQUIRE_AUTH off).
func AuthOpenRouterOpen(path string) string {
	return fmt.Sprintf("[auth] token unset and REQUIRE_AUTH=false — serving %s OPEN (insecure)", path)
}

// AuthNonLoopbackManagement is the openrouter WARNING line for a management request from a remote
// host; host is the remote address, or "None" when it is unknown.
func AuthNonLoopbackManagement(host, path string) string {
	if host == "" {
		host = "None"
	}
	return fmt.Sprintf("[auth] rejecting non-loopback management request from %s to %s", host, path)
}

// BodyGuardReject is the body guard WARNING line; typeName is the Python type name of the rejected
// JSON value (list, str, int, float, bool; "NoneType" for null).
func BodyGuardReject(path, typeName string) string {
	return fmt.Sprintf("[body-guard] rejecting non-object JSON body on %s (%s)", path, typeName)
}
