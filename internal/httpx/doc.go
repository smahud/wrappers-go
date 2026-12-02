// Parity: starlette/applications.py middleware stack, common/auth.py, common/middleware.py, common/body_guard.py, per-wrapper auth middleware (nvidia-python/src/main.py:2740-2846, openrouter/src/main.py:831-1007, nous/src/main.py:3187-3269) | AUTH-001..009, AUTH-012, AUTH-013, AUTH-016, AUTH-021..038, AUTH-041, AUTH-044, STREAMING-002, RESPONSES-006, METRICS-017, METRICS-018, DEPLOY-037, DEPLOY-039..041, CONTRACT-022..025, CONTRACT-027..029, CONTRACT-031..033, CONTRACT-041

// Package httpx is the HTTP edge shared by every wrapper process: a Starlette-compatible router, the commit-tracking
// Writer, the error envelopes, authentication (call-time token, dual credential headers, per-wrapper public paths and
// DISABLE_AUTH/REQUIRE_AUTH rules), the per-IP sliding-window limiter, the request size limiter, the JSON body guard,
// CORS, request id / latency headers, panic recovery and the in-flight tracker.
//
// The order of the layers is data, not code (design D6/AUTH-029): NvidiaStack, OpenRouterStack and NousRoutePolicy.Stack
// each return a Stack whose Names() are the documented order, outermost first. Nous authenticates per route, through
// NousRoutePolicy.Authenticate and Limit, because the original has no auth middleware.
//
// Everything that depends on the process environment at call time (BEARER_TOKEN, REQUIRE_AUTH, DISABLE_AUTH where the
// original reads it per request) goes through an EnvFunc whose nil value is envfile.Current().Get; values the original
// reads once at import (RATE_LIMIT_RPM, MAX_REQUEST_BYTES, OpenRouter's DISABLE_AUTH/REQUIRE_AUTH/ALLOWED_ORIGINS,
// NATIVE_PROTOCOL_VALIDATION) are parsed once by the helpers in this package and passed in as plain values.
package httpx
