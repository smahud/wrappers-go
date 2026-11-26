// Package common provides shared utilities across all providers
package common

import (
	"strings"
)

// ShouldCooldownKey determines if an error should trigger key cooldown.
// Per contract: only retriable statuses (401,402,403,408,409,429,5xx)
// Model-capacity errors MUST NOT cool the credential.
func ShouldCooldownKey(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()

	retriableCodes := []string{
		"401", "402", "403", "408", "409", "429",
		"500", "501", "502", "503", "504",
	}

	for _, code := range retriableCodes {
		if strings.Contains(errStr, code) {
			if isModelCapacityError(errStr) {
				return false
			}
			return true
		}
	}
	return false
}

// isModelCapacityError checks if an error indicates model capacity issues.
// These should NOT trigger key cooldown per contract.
func isModelCapacityError(s string) bool {
	capacityIndicators := []string{
		"model_capacity", "capacity_exceeded", "model_overloaded",
		"insufficient_capacity", "model_unavailable", "no_capacity",
		"quota_exceeded", "rate_limit_exceeded", "too_many_requests",
	}
	lower := strings.ToLower(s)
	for _, ind := range capacityIndicators {
		if strings.Contains(lower, ind) {
			return true
		}
	}
	return false
}
