// Parity: nvidia-python/src/main.py:4087-4120,4429-4466; openrouter/src/main.py:1215-1250; nous/src/main.py:972-1110 | KEYPOOL-015, KEYPOOL-017, KEYPOOL-018, KEYPOOL-035, KEYPOOL-040, CONTRACT-011
package errclass

import (
	"encoding/json"
	"net/http"
	"time"
)

// Provider names the upstream whose error semantics apply.
type Provider string

// The three inference providers.
const (
	ProviderNvidia     Provider = "nvidia"
	ProviderOpenRouter Provider = "openrouter"
	ProviderNous       Provider = "nous"
)

// Failure is the pool-facing outcome of one failed upstream attempt. It is
// built by Classify (or Transport) from the response and consumed by
// keypool.Lease.Fail, which applies the provider's cooldown policy.
type Failure struct {
	Provider Provider
	// Status is the upstream HTTP status; 0 marks a transport failure or timeout.
	Status int
	// Reason labels a transport failure ("timeout" or the first 100 characters of the error).
	Reason string
	// RetryAfter is the cooldown the original handed to mark_failure in the
	// normal branch; 0 means "None". NVIDIA: the value parsed by
	// ParseRetryAfterNvidia for a 429 (0 is meaningful there).
	RetryAfter int
	// CapacityRetryAfter is the Nous model-capacity branch value (default 15).
	CapacityRetryAfter int
	// Model is the requested upstream model id ("" when unknown).
	Model string
	// ModelScoped marks a Nous model-capacity failure (blocks key+model only).
	ModelScoped bool
	// CoolKey reports that the provider's policy lets this failure cool a
	// credential (should_cooldown_key and, for Nous, retriability).
	CoolKey bool
	// Retry reports whether the caller should try the next credential.
	Retry bool
	// Class is the taxonomy verdict.
	Class Classification
	// Body is the upstream body text (NVIDIA 429 scope classification reads it).
	Body string
}

// Classify builds the Failure for an upstream error response. hdr are the
// upstream response headers, body the (already size-bounded) body bytes.
func Classify(p Provider, status int, hdr http.Header, body []byte, model string, now time.Time) Failure {
	f := Failure{Provider: p, Status: status, Model: model}
	switch p {
	case ProviderNvidia:
		payload := PayloadFromText(string(body))
		f.Body = string(body)
		f.Class = ClassifyProvider(ManifestFor("nvidia"), status, payload)
		if status == 429 {
			val, ok := "", false
			if vals := hdr.Values("Retry-After"); len(vals) > 0 {
				val, ok = vals[0], true
			}
			f.RetryAfter = ParseRetryAfterNvidia(val, ok, now)
			f.Retry = true
			return f
		}
		f.Retry = f.Class.Retryable()
	case ProviderOpenRouter:
		payload := PayloadFromOpenRouterBody(body, status)
		f.Class = ClassifyUpstream(status, payload)
		if status == 429 {
			f.RetryAfter = ParseRetryAfter(hdr, payload, DefaultRetryAfter, now)
		}
		f.CoolKey = ShouldCooldownKey(status, payload)
		f.Retry = IsRetriableStatus(status) || f.Class.RetrySameModel
	case ProviderNous:
		payload := PayloadFromBody(body)
		f.Class = ClassifyUpstream(status, payload)
		f.Retry = f.Class.RetrySameModel
		f.RetryAfter = ParseRetryAfter(hdr, payload, DefaultRetryAfter, now)
		f.CapacityRetryAfter = ParseRetryAfter(hdr, payload, 15, now)
		if f.Retry {
			if ShouldCooldownKey(status, payload) {
				f.CoolKey = true
			} else if LooksModelCapacity(payload) && model != "" {
				f.ModelScoped = true
			}
		}
	}
	return f
}

// Transport builds the Failure of a transport error or timeout (no HTTP
// response). reason is "timeout" or the first 100 characters of the error text.
// The model argument is accepted for call-site symmetry; what it means depends
// on the provider, and both rules come from the original call sites.
//
// OpenRouter: the timeout and exception paths (openrouter/src/main.py:1442 and
// :1449) call pool.mark_failure(key, reason=..., available_keys=...) WITHOUT
// model=, so the cooldown is always a whole-key 15 s block labelled with the
// reason, even when the request named a model. The Failure therefore carries
// no model.
//
// Nous: post_nous turns every timeout or connection error into a synthetic 502
// {"error":{"type":"api_error","code":"upstream_connection_error"}}
// (nous/src/main.py:963-966); post_nous_with_retries treats that as a retriable
// status that should_cooldown_key accepts and calls
// mark_failure(entry, 502, retry_after=65, model_id=model_id) (main.py:1086-1100).
// The Failure is exactly Classify(ProviderNous, 502, nil, <that body>, model):
// a 65 s model_transient block with a model, a 65 s whole-key transient block
// without one. (The matrix text "no cooldown on the main path" for KEYPOOL-040
// is contradicted by the source; the source wins.)
//
// NVIDIA: status 0, retriable, never cools (KEYPOOL-015/016).
func Transport(p Provider, reason, model string) Failure {
	reason = truncRunes(reason, 100)
	switch p {
	case ProviderNous:
		body, _ := json.Marshal(map[string]interface{}{"error": map[string]string{
			"type":    "api_error",
			"message": "Upstream connection error: " + reason,
			"code":    "upstream_connection_error",
		}})
		f := Classify(ProviderNous, http.StatusBadGateway, nil, body, model, time.Time{})
		f.Reason = reason
		return f
	case ProviderOpenRouter:
		model = ""
	}
	f := Failure{Provider: p, Status: 0, Reason: reason, Model: model, Retry: true}
	f.Class = ClassifyUpstream(0, Payload{})
	return f
}
