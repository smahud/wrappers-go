// Parity: common/model/central_client.py:152-236; nous/src/main.py:1011-1021; nvidia-python/src/main.py:4329-4336; openrouter/src/main.py:1139-1158 | MODEL-040, MODEL-037, CONTRACT-010
package model

import "github.com/smahud/wrappers-go/internal/jsonedit"

// Observation is one availability observation destined for the central registry's write-only sink
// (POST /internal/observations). ReasonDetail is always sanitized (NewObservation).
type Observation struct {
	Provider         string
	CanonicalModelID string
	AccountScopeHash string
	State            string
	HTTPStatus       int
	ReasonCode       string
	ReasonDetail     string
	Endpoint         string
}

// CanonicalModelID is "<provider>/<id>" unless id already carries the prefix (case-sensitive).
func CanonicalModelID(provider, id string) string {
	prefix := provider + "/"
	if len(id) >= len(prefix) && id[:len(prefix)] == prefix {
		return id
	}
	return prefix + id
}

// NewObservation builds the observation of ModelRegistryClient.schedule_observation: the model id is
// canonicalised and the reason detail is run through sanitize_error_detail before it can leave the process.
func NewObservation(provider, modelID, accountScopeHash, state string, status int, reasonCode, reasonDetail, endpoint string) Observation {
	return Observation{
		Provider:         provider,
		CanonicalModelID: CanonicalModelID(provider, modelID),
		AccountScopeHash: accountScopeHash,
		State:            state,
		HTTPStatus:       status,
		ReasonCode:       reasonCode,
		ReasonDetail:     SanitizeErrorDetail(reasonDetail, DefaultDetailChars),
		Endpoint:         endpoint,
	}
}

// Payload is the JSON body of POST /internal/observations in the client's key order.
func (o Observation) Payload() *jsonedit.Obj {
	p := jsonedit.NewObj()
	_ = p.Set("provider", o.Provider)
	_ = p.Set("canonical_model_id", o.CanonicalModelID)
	_ = p.Set("account_scope_hash", o.AccountScopeHash)
	_ = p.Set("state", o.State)
	_ = p.Set("http_status", o.HTTPStatus)
	_ = p.Set("reason_code", o.ReasonCode)
	_ = p.Set("reason_detail", o.ReasonDetail)
	_ = p.Set("endpoint", o.Endpoint)
	return p
}

// CatalogPayload is the JSON body of POST /internal/catalog: {"provider", "models", "revision"}.
func CatalogPayload(provider string, models []interface{}, revision string) *jsonedit.Obj {
	p := jsonedit.NewObj()
	_ = p.Set("provider", provider)
	_ = p.Set("models", models)
	_ = p.Set("revision", revision)
	return p
}

// Guard error codes of the call-plan identity guard (CONTRACT-010).
const (
	CodeModelIDMutation      = "MODEL_ID_MUTATION"
	CodeModelCallPlanInvalid = "MODEL_CALL_PLAN_INVALID"
)

// GuardError is a failed call-plan identity guard: Status 500 / code MODEL_ID_MUTATION when resolution changed
// the model identity, Status 400 / code MODEL_CALL_PLAN_INVALID when the call plan cannot be built. Callers render
// it in their own surface envelope (the key order differs per wrapper).
type GuardError struct {
	Status  int
	Type    string
	Code    string
	Message string
}

func (e *GuardError) Error() string { return e.Message }

// Guard runs the pre-spend identity guard of the wrappers: for a non-empty (stripped) model id it builds the call
// plan locally and fails when the plan's provider model id differs from the requested id
// (SameProviderModelID) or the plan is invalid. It performs no network I/O and never consults the central
// registry (MODEL-040). An empty model id is not checked (nil, nil).
func (l *Local) Guard(modelID, clientSurface string) (*CallPlan, *GuardError) {
	id := PyStrip(modelID)
	if id == "" {
		return nil, nil
	}
	plan, err := l.CallPlan(id, clientSurface, nil)
	if err != nil {
		if IsValueError(err) {
			return nil, &GuardError{Status: 400, Type: "invalid_request_error", Code: CodeModelCallPlanInvalid, Message: err.Error()}
		}
		return nil, &GuardError{Status: 500, Type: "server_error", Code: CodeModelCallPlanInvalid, Message: err.Error()}
	}
	if !SameProviderModelID(l.provider, plan.Model.ProviderModelID, id) {
		return nil, &GuardError{Status: 500, Type: "server_error", Code: CodeModelIDMutation,
			Message: "Model identity changed during call-plan resolution"}
	}
	return &plan, nil
}
