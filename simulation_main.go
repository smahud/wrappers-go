package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var retriableCodes = []int{401, 402, 403, 408, 409, 429, 500, 501, 502, 503, 504}
var nonRetriableCodes = []int{400, 404, 405, 413, 415, 422}
var capacityIndicators = []string{
	"model_capacity", "capacity_exceeded", "model_overloaded",
	"insufficient_capacity", "model_unavailable", "no_capacity",
	"quota_exceeded", "rate_limit_exceeded", "too_many_requests",
}

func ShouldCooldownKey(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	for _, code := range retriableCodes {
		if strings.Contains(errStr, fmt.Sprintf("%d", code)) {
			if isModelCapacityError(errStr) {
				return false
			}
			return true
		}
	}
	return false
}

func isModelCapacityError(s string) bool {
	lower := strings.ToLower(s)
	for _, ind := range capacityIndicators {
		if strings.Contains(lower, ind) {
			return true
		}
	}
	return false
}

type RetryPolicy struct {
	RetriableCodes    []int
	NonRetriableCodes []int
}

func DefaultRetryPolicy() *RetryPolicy {
	return &RetryPolicy{
		RetriableCodes: []int{401, 402, 403, 408, 409, 429, 500, 501, 502, 503, 504},
		NonRetriableCodes: []int{400, 404, 405, 413, 415, 422},
	}
}

func (p *RetryPolicy) IsRetriable(err error, status int) bool {
	for _, code := range p.NonRetriableCodes {
		if code == status {
			return false
		}
	}
	for _, code := range p.RetriableCodes {
		if code == status {
			if IsModelCapacityError(err) {
				return false
			}
			return true
		}
	}
	return false
}

func IsModelCapacityError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	lower := strings.ToLower(errStr)
	for _, ind := range capacityIndicators {
		if strings.Contains(lower, ind) {
			return true
		}
	}
	return false
}

type KeyStatus int

const (
	KeyStatusAvailable KeyStatus = iota
	KeyStatusInFlight
	KeyStatusCooldown
	KeyStatusHardBlocked
)

type Key struct {
	ID            string
	Status        KeyStatus
	CooldownUntil time.Time
	InFlight      atomic.Int32
	mu            sync.Mutex
}

func (k *Key) incrementInFlight() {
	k.InFlight.Add(1)
}

func (k *Key) decrementInFlight() {
	k.InFlight.Add(-1)
}

func (k *Key) record(err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err != nil {
		if ShouldCooldownKey(err) {
			k.Status = KeyStatusCooldown
		} else {
			k.Status = KeyStatusAvailable
		}
	} else {
		k.Status = KeyStatusAvailable
	}
}

func (k *Key) isBlocked(now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch k.Status {
	case KeyStatusHardBlocked:
		return true
	case KeyStatusCooldown:
		return !k.CooldownUntil.IsZero() && now.Before(k.CooldownUntil)
	default:
		return false
	}
}

type TestResult struct {
	StatusCode        int
	NumKeys           int
	Retriable         bool
	ShouldCooldown    bool
	AllKeysExhausted  bool
	CooldownApplied   bool
	Passed            bool
	Error             string
	HasModelCapacity  bool
}

func runTestCase(statusCode int, errorMsg string, numKeys int, modelCapacityError bool, cooldownDur time.Duration) TestResult {
	var err error
	if errorMsg != "" {
		err = errors.New(fmt.Sprintf("upstream error %d: %s", statusCode, errorMsg))
	} else {
		err = errors.New(fmt.Sprintf("upstream error %d", statusCode))
	}
	hasModelCap := false
	if modelCapacityError {
		err = errors.New(err.Error() + " model_capacity_exceeded")
		hasModelCap = true
	}

	policy := DefaultRetryPolicy()
	retriable := policy.IsRetriable(err, statusCode)
	shouldCooldown := ShouldCooldownKey(err)

	keys := make([]*Key, numKeys)
	for i := 0; i < numKeys; i++ {
		keys[i] = &Key{ID: fmt.Sprintf("key-%d", i), Status: KeyStatusAvailable}
	}

	allExhausted := false
	cooldownApplied := false
	for attempt := 0; attempt < numKeys; attempt++ {
		var selectedKey *Key
		for _, k := range keys {
			if !k.isBlocked(time.Now()) {
				selectedKey = k
				break
			}
		}
		if selectedKey == nil {
			allExhausted = true
			break
		}
		selectedKey.incrementInFlight()
		selectedKey.mu.Lock()
		selectedKey.Status = KeyStatusInFlight
		selectedKey.mu.Unlock()
		selectedKey.decrementInFlight()
		selectedKey.record(err)
		if err != nil && ShouldCooldownKey(err) {
			selectedKey.mu.Lock()
			selectedKey.CooldownUntil = time.Now().Add(cooldownDur)
			selectedKey.mu.Unlock()
			cooldownApplied = true
		}
		if !retriable {
			break
		}
	}

	passedCase := true
	if retriable && numKeys > 1 {
		if !allExhausted && !cooldownApplied {
			passedCase = false
		}
	}
	if !retriable && numKeys > 1 {
		if allExhausted {
			passedCase = false
		}
	}
	if hasModelCap && shouldCooldown {
		passedCase = false
	}
	isNonRetriable := false
	for _, code := range nonRetriableCodes {
		if code == statusCode {
			isNonRetriable = true
			break
		}
	}
	if isNonRetriable && retriable {
		passedCase = false
	}
	isRetriableCode := false
	for _, code := range retriableCodes {
		if code == statusCode {
			isRetriableCode = true
			break
		}
	}
	if isRetriableCode && !hasModelCap && !retriable {
		passedCase = false
	}

	return TestResult{
		StatusCode:       statusCode,
		NumKeys:          numKeys,
		Retriable:        retriable,
		ShouldCooldown:   shouldCooldown,
		AllKeysExhausted: allExhausted,
		CooldownApplied:  cooldownApplied,
		Passed:           passedCase,
		HasModelCapacity: hasModelCap,
	}
}

func main() {
	fmt.Println("═══════════════════════════════════════════════════════════════")
	fmt.Println("SIMULATION TEST: Error handling - retriable statuses × all-key retry × cooldown")
	fmt.Println("═══════════════════════════════════════════════════════════════")

	statusCodes := []int{400, 401, 402, 403, 404, 405, 408, 409, 413, 415, 422, 429, 500, 501, 502, 503, 504}
	errorMessages := []string{
		"", "quota exceeded", "rate limit exceeded", "model unavailable", "authentication failed",
		"internal error", "service unavailable", "capacity exceeded", "insufficient capacity",
		"no capacity", "model overloaded", "quota exceeded", "rate limit", "too many requests",
		"timeout", "connection refused", "dns error", "tls error", "bad gateway", "gateway timeout",
		"unauthorized", "forbidden", "payment required", "request timeout", "conflict",
		"payload too large", "unsupported media type", "unprocessable entity",
		"api key invalid", "token expired", "permission denied", "not found", "method not allowed",
	}
	keyCounts := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20,
		25, 30, 35, 40, 45, 50, 60, 70, 80, 90, 100, 150, 200, 250, 300, 400, 500, 600, 700, 800, 900, 1000}
	modelCapacityFlags := []bool{false, true}
	cooldownDurations := []time.Duration{1 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second, 300 * time.Second}

	totalCombinations := len(statusCodes) * len(errorMessages) * len(keyCounts) * len(modelCapacityFlags) * len(cooldownDurations)
	fmt.Printf("Total combinations to test: %d\n", totalCombinations)
	fmt.Println("═══════════════════════════════════════════════════════════════")

	results := make([]TestResult, 0, totalCombinations)
	passed := 0
	failed := 0
	startTime := time.Now()

	for _, statusCode := range statusCodes {
		for _, errMsg := range errorMessages {
			for _, numKeys := range keyCounts {
				for _, modelCap := range modelCapacityFlags {
					for _, cooldownDur := range cooldownDurations {
						result := runTestCase(statusCode, errMsg, numKeys, modelCap, cooldownDur)
						results = append(results, result)

						if result.Passed {
							passed++
						} else {
							failed++
						}
					}
				}
			}
		}
	}

	elapsed := time.Since(startTime)

	fmt.Println("═══════════════════════════════════════════════════════════════")
	fmt.Println("SIMULATION TEST RESULTS")
	fmt.Println("═══════════════════════════════════════════════════════════════")
	fmt.Printf("Total combinations: %d\n", totalCombinations)
	fmt.Printf("Passed: %d\n", passed)
	fmt.Printf("Failed: %d\n", failed)
	fmt.Printf("Pass rate: %.2f%%\n", float64(passed)/float64(totalCombinations)*100)
	fmt.Printf("Elapsed: %v\n", elapsed)
	fmt.Println("═══════════════════════════════════════════════════════════════")

	retriableTested := 0
	nonRetriableTested := 0
	modelCapTested := 0
	multiKeyTested := 0
	cooldownTested := 0
	for _, r := range results {
		if r.Retriable {
			retriableTested++
		} else {
			nonRetriableTested++
		}
		if r.HasModelCapacity {
			modelCapTested++
		}
		if r.NumKeys > 1 {
			multiKeyTested++
		}
		if r.CooldownApplied {
			cooldownTested++
		}
	}
	fmt.Println("\n--- Coverage Assessment ---")
	fmt.Printf("  Retriable statuses tested: %d combinations\n", retriableTested)
	fmt.Printf("  Non-retriable statuses tested: %d combinations\n", nonRetriableTested)
	fmt.Printf("  Model capacity errors tested: %d combinations\n", modelCapTested)
	fmt.Printf("  Multi-key scenarios tested: %d combinations\n", multiKeyTested)
	fmt.Printf("  Cooldown scenarios tested: %d combinations\n", cooldownTested)

	gaps := []string{}
	for _, code := range retriableCodes {
		found := false
		for _, r := range results {
			if r.StatusCode == code && !r.HasModelCapacity {
				found = true
				break
			}
		}
		if !found {
			gaps = append(gaps, fmt.Sprintf("Retriable status %d not tested without model capacity", code))
		}
	}
	for _, code := range nonRetriableCodes {
		found := false
		for _, r := range results {
			if r.StatusCode == code {
				found = true
				break
			}
		}
		if !found {
			gaps = append(gaps, fmt.Sprintf("Non-retriable status %d not tested", code))
		}
	}
	for _, code := range retriableCodes {
		multiKeyFound := false
		for _, r := range results {
			if r.StatusCode == code && r.NumKeys > 1 && !r.HasModelCapacity {
				multiKeyFound = true
				break
			}
		}
		if !multiKeyFound {
			gaps = append(gaps, fmt.Sprintf("Retriable status %d not tested with multiple keys", code))
		}
	}
	for _, code := range retriableCodes {
		modelCapFound := false
		for _, r := range results {
			if r.StatusCode == code && r.HasModelCapacity {
				modelCapFound = true
				break
			}
		}
		if !modelCapFound {
			gaps = append(gaps, fmt.Sprintf("Retriable status %d not tested with model capacity error", code))
		}
	}

	fmt.Println("\n--- Gap Analysis ---")
	if len(gaps) == 0 {
		fmt.Println("  No gaps found - full coverage achieved!")
	} else {
		fmt.Printf("  Found %d gaps:\n", len(gaps))
		for _, gap := range gaps {
			fmt.Printf("    - %s\n", gap)
		}
	}

	if failed > 0 {
		fmt.Println("\n❌ SIMULATION TEST FAILED")
	} else {
		fmt.Println("\n✅ SIMULATION TEST PASSED")
	}
}
