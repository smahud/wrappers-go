// Package common provides shared utilities across all providers
package common

import (
	"context"
	"reflect"
	"strings"
	"time"
)

// RetryPolicy defines retry behavior
type RetryPolicy struct {
	MaxAttempts       int           // Maximum retry attempts (default: all keys)
	BaseDelay         time.Duration // Base delay between retries
	MaxDelay          time.Duration // Maximum delay
	BackoffMultiplier float64       // Exponential backoff multiplier
	RetriableCodes    []int         // HTTP status codes that trigger retry
	NonRetriableCodes []int         // HTTP status codes that NEVER retry
}

// DefaultRetryPolicy returns sensible defaults per contract
func DefaultRetryPolicy() *RetryPolicy {
	return &RetryPolicy{
		MaxAttempts:       0, // 0 = use all available keys
		BaseDelay:         100 * time.Millisecond,
		MaxDelay:          5 * time.Second,
		BackoffMultiplier: 2.0,
		RetriableCodes: []int{
			401, 402, 403, 408, 409, 429,
			500, 501, 502, 503, 504,
		},
		NonRetriableCodes: []int{
			400, 404, 405, 413, 415, 422,
		},
	}
}

// RetryableError represents an error that can be retried
type RetryableError struct {
	Err       error
	Status    int
	Retriable bool
}

func (e *RetryableError) Error() string {
	return e.Err.Error()
}

// IsRetriable checks if an error/status is retriable per policy
func (p *RetryPolicy) IsRetriable(err error, status int) bool {
	// Check non-retriable first
	for _, code := range p.NonRetriableCodes {
		if code == status {
			return false
		}
	}

	// Check retriable
	for _, code := range p.RetriableCodes {
		if code == status {
			// But NOT model capacity errors
			if IsModelCapacityError(err) {
				return false
			}
			return true
		}
	}

	return false
}

// ExecuteWithRetry executes a function with retry logic
func (p *RetryPolicy) ExecuteWithRetry(ctx context.Context, fn func() error, getNextKey func() (interface{}, error)) error {
	maxAttempts := p.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 10 // Reasonable default
	}

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		lastErr = err

		// Check if retriable
		status := ExtractStatusCode(err)
		if !p.IsRetriable(err, status) {
			return err
		}

		// Try to get next key
		if getNextKey != nil {
			_, keyErr := getNextKey()
			if keyErr != nil {
				return err // No more keys
			}
		}

		// Wait with exponential backoff
		delay := p.BaseDelay
		for i := 0; i < attempt; i++ {
			delay = time.Duration(float64(delay) * p.BackoffMultiplier)
			if delay > p.MaxDelay {
				delay = p.MaxDelay
				break
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}

	return lastErr
}

// ExtractStatusCode extracts HTTP status code from error
func ExtractStatusCode(err error) int {
	if err == nil {
		return 0
	}
	// Try to extract from common error types
	type statusCoder interface {
		StatusCode() int
	}
	if sc, ok := err.(statusCoder); ok {
		return sc.StatusCode()
	}
	// Check for ProviderError pattern (has Status field)
	// Use reflection to check for Status field
	if v := reflect.ValueOf(err); v.Kind() == reflect.Ptr && !v.IsNil() {
		v = v.Elem()
		if v.Kind() == reflect.Struct {
			if f := v.FieldByName("Status"); f.IsValid() && f.Kind() == reflect.Int {
				return int(f.Int())
			}
		}
	}
	return 0
}

// IsModelCapacityError checks if error indicates model capacity issues
func IsModelCapacityError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	capacityIndicators := []string{
		"model_capacity", "capacity_exceeded", "model_overloaded",
		"insufficient_capacity", "model_unavailable", "no_capacity",
		"quota_exceeded", "rate_limit_exceeded", "too_many_requests",
	}
	lower := strings.ToLower(errStr)
	for _, ind := range capacityIndicators {
		if strings.Contains(lower, ind) {
			return true
		}
	}
	return false
}
