// Package common provides shared utilities across all providers
package common

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// BodyGuardConfig holds body guard configuration
type BodyGuardConfig struct {
	MaxBodySize     int64    // Maximum request body size (default: 10MB)
	AllowedTypes    []string // Allowed content types (default: application/json)
	RequireJSON     bool     // Require JSON content type
	PreserveRawBody bool     // Store raw body for debugging
}

// DefaultBodyGuardConfig returns sensible defaults
func DefaultBodyGuardConfig() *BodyGuardConfig {
	return &BodyGuardConfig{
		MaxBodySize:  10 * 1024 * 1024, // 10MB
		AllowedTypes: []string{"application/json"},
		RequireJSON:  true,
	}
}

// BodyGuard wraps an http.Handler to enforce body limits and content type
func BodyGuard(cfg *BodyGuardConfig, next http.Handler) http.Handler {
	if cfg == nil {
		cfg = DefaultBodyGuardConfig()
	}
	// If next is nil, use a no-op handler
	if next == nil {
		next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check content type
		if cfg.RequireJSON {
			ct := r.Header.Get("Content-Type")
			allowed := false
			for _, t := range cfg.AllowedTypes {
				if strings.HasPrefix(ct, t) {
					allowed = true
					break
				}
			}
			if !allowed && r.ContentLength > 0 {
				http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
				return
			}
		}

		// Limit body size
		if cfg.MaxBodySize > 0 {
			r.Body = io.NopCloser(io.LimitReader(r.Body, cfg.MaxBodySize))
		}

		// Optionally preserve raw body
		var rawBody []byte
		if cfg.PreserveRawBody && r.Body != nil {
			var err error
			rawBody, err = io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "Failed to read request body", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(rawBody))
			// Store for later use
			r = r.WithContext(WithRawBody(r.Context(), rawBody))
		}

		next.ServeHTTP(w, r)
	})
}

// BodyGuardMiddleware returns a gin middleware for body validation
func BodyGuardMiddleware(cfg *BodyGuardConfig) gin.HandlerFunc {
	if cfg == nil {
		cfg = DefaultBodyGuardConfig()
	}
	return func(c *gin.Context) {
		// Check content type
		if cfg.RequireJSON {
			ct := c.GetHeader("Content-Type")
			allowed := false
			for _, t := range cfg.AllowedTypes {
				if strings.HasPrefix(ct, t) {
					allowed = true
					break
				}
			}
			if !allowed && c.Request.ContentLength > 0 {
				c.AbortWithStatusJSON(http.StatusUnsupportedMediaType, gin.H{
					"error": gin.H{
						"type":    "invalid_content_type",
						"message": "Content-Type must be application/json",
					},
				})
				return
			}
		}

		// Limit body size
		if cfg.MaxBodySize > 0 {
			c.Request.Body = io.NopCloser(io.LimitReader(c.Request.Body, cfg.MaxBodySize))
		}

		// Optionally preserve raw body
		if cfg.PreserveRawBody && c.Request.Body != nil {
			rawBody, err := io.ReadAll(c.Request.Body)
			if err != nil {
				c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
					"error": gin.H{
						"type":    "body_read_error",
						"message": "Failed to read request body",
					},
				})
				return
			}
			c.Request.Body = io.NopCloser(bytes.NewReader(rawBody))
			// Store for later use
			c.Request = c.Request.WithContext(WithRawBody(c.Request.Context(), rawBody))
		}

		c.Next()
	}
}

// RawBodyKey is the context key for raw body
type RawBodyKey struct{}

// WithRawBody stores raw body in context
func WithRawBody(ctx context.Context, body []byte) context.Context {
	return context.WithValue(ctx, RawBodyKey{}, body)
}

// GetRawBody retrieves raw body from context
func GetRawBody(ctx context.Context) ([]byte, bool) {
	body, ok := ctx.Value(RawBodyKey{}).([]byte)
	return body, ok
}

// ParseJSONBody parses JSON request body into target struct
// Returns ErrInvalidJSON if body is not a JSON object (per WRAPPER_CONTRACT.md §4, R-01)
func ParseJSONBody(r *http.Request, target interface{}) error {
	if r.Body == nil {
		return ErrEmptyBody
	}
	defer r.Body.Close()

	// Read body (or use preserved raw body)
	var body []byte
	var err error
	if raw, ok := GetRawBody(r.Context()); ok {
		body = raw
	} else {
		body, err = io.ReadAll(r.Body)
		if err != nil {
			return err
		}
	}

	if len(body) == 0 {
		return ErrEmptyBody
	}

	// Validate JSON is an object (not array, string, number, null)
	var jsonCheck interface{}
	if err := json.Unmarshal(body, &jsonCheck); err != nil {
		return ErrInvalidJSON
	}
	if _, ok := jsonCheck.(map[string]interface{}); !ok {
		// Valid JSON but not an object - reject with shaped 4xx
		return ErrInvalidJSON
	}

	return json.Unmarshal(body, target)
}

// ParseJSONBodyMax parses JSON with size limit
// Returns ErrInvalidJSON if body is not a JSON object (per WRAPPER_CONTRACT.md §4, R-01)
func ParseJSONBodyMax(r *http.Request, target interface{}, maxSize int64) error {
	if r.ContentLength > maxSize {
		return ErrBodyTooLarge
	}
	r.Body = io.NopCloser(io.LimitReader(r.Body, maxSize))
	return ParseJSONBody(r, target)
}

// MarshalJSON marshals to JSON with error handling
func MarshalJSON(v interface{}) ([]byte, error) {
	return json.Marshal(v)
}

// MarshalJSONIndent marshals to indented JSON
func MarshalJSONIndent(v interface{}) ([]byte, error) {
	return json.MarshalIndent(v, "", "  ")
}

// Errors
var (
	ErrEmptyBody    = &BodyGuardError{Code: "empty_body", Message: "Request body is empty", Status: 400}
	ErrBodyTooLarge = &BodyGuardError{Code: "body_too_large", Message: "Request body exceeds maximum size", Status: 413}
	ErrInvalidJSON  = &BodyGuardError{Code: "invalid_json", Message: "Invalid JSON in request body", Status: 400}
)

// BodyGuardError represents a body guard error
type BodyGuardError struct {
	Code    string
	Message string
	Status  int
}

func (e *BodyGuardError) Error() string {
	return e.Message
}
