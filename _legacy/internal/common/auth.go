// Package common provides shared utilities across all providers
package common

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
)

// AuthConfig holds authentication configuration
type AuthConfig struct {
	BearerToken string              // Required bearer token (fail closed if empty)
	APIKeys     []string            // Accepted API keys (x-api-key header)
	PublicPaths map[string][]string // path -> allowed methods (exact match)
}

// NewAuthConfig creates auth config from environment
func NewAuthConfig(bearerToken string, apiKeys []string) *AuthConfig {
	return &AuthConfig{
		BearerToken: bearerToken,
		APIKeys:     apiKeys,
		PublicPaths: map[string][]string{
			"/health":       {"GET"},
			"/ready":        {"GET"},
			"/version":      {"GET"},
			"/metrics":      {"GET"},
			"/metrics/prom": {"GET"},
			"/dashboard":    {"GET"},
			"/api/tags":     {"GET"},
		},
	}
}

// IsPublicPath checks if a path/method is public (no auth required)
func (a *AuthConfig) IsPublicPath(path, method string) bool {
	if methods, ok := a.PublicPaths[path]; ok {
		for _, m := range methods {
			if m == method || m == "*" {
				return true
			}
		}
	}
	return false
}

// Authenticate validates the request authentication
// Returns (principal, error). Principal is the tenant identifier.
// Fail closed: returns error if no valid credentials.
func (a *AuthConfig) Authenticate(r *http.Request) (string, error) {
	// Check Authorization: Bearer <token>
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") {
		token := strings.TrimPrefix(auth, "Bearer ")
		if a.VerifyToken(token) {
			return "bearer:" + HashToken(token), nil
		}
		return "", ErrInvalidToken
	}

	// Check x-api-key header
	apiKey := r.Header.Get("x-api-key")
	if apiKey != "" {
		if a.VerifyAPIKey(apiKey) {
			return "apikey:" + HashToken(apiKey), nil
		}
		return "", ErrInvalidAPIKey
	}

	// No credentials
	return "", ErrMissingCredentials
}

// VerifyToken does byte-safe comparison using hmac.Equal
func (a *AuthConfig) VerifyToken(token string) bool {
	if a.BearerToken == "" {
		return false // Fail closed: no token configured
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(a.BearerToken)) == 1
}

// VerifyAPIKey checks if API key is in allowed list
func (a *AuthConfig) VerifyAPIKey(key string) bool {
	for _, allowed := range a.APIKeys {
		if subtle.ConstantTimeCompare([]byte(key), []byte(allowed)) == 1 {
			return true
		}
	}
	return false
}

// HashToken creates a stable non-secret identifier for logging/metrics
func HashToken(token string) string {
	h := hmac.New(sha256.New, []byte("wrappers-go-token-hash"))
	h.Write([]byte(token))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// OPTIONS preflight requires no auth
func IsPreflight(r *http.Request) bool {
	return r.Method == "OPTIONS"
}

// Errors
var (
	ErrMissingCredentials = &AuthError{Code: "missing_credentials", Message: "Authentication required", Status: 401}
	ErrInvalidToken       = &AuthError{Code: "invalid_token", Message: "Invalid bearer token", Status: 401}
	ErrInvalidAPIKey      = &AuthError{Code: "invalid_api_key", Message: "Invalid API key", Status: 401}
)

// AuthError represents an authentication error
type AuthError struct {
	Code    string
	Message string
	Status  int
}

func (e *AuthError) Error() string {
	return e.Message
}
