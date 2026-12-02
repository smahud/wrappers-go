// Parity: common/model/call_plan.py:1-37; model-registry/service.py:307-313 | MODEL-023, MODEL-026, CONTRACT-010
package model

// BuildCallPlan builds one exact provider call plan from a profile (call_plan.build_call_plan). The failure order is
// the Python order: unsupported client surface, substitution-enabled policy flags, missing upstream surface.
func BuildCallPlan(profile ModelProfile, ref ModelRef, clientSurface string) (CallPlan, error) {
	protocol, ok := profile.ProtocolFor(clientSurface)
	if !ok {
		return CallPlan{}, &CallPlanError{Msg: "model " + profile.CanonicalID + " does not support client surface " + clientSurface}
	}
	policy := objOrEmpty(profile.Policy)
	if raw, ok := policy.Get("model_substitution"); ok && PyTruthy(raw) {
		return CallPlan{}, &CallPlanError{Msg: "invalid profile: model substitution is forbidden"}
	}
	if raw, ok := policy.Get("provider_substitution"); ok && PyTruthy(raw) {
		return CallPlan{}, &CallPlanError{Msg: "invalid profile: provider substitution is forbidden"}
	}
	if protocol.UpstreamSurface == "" {
		return CallPlan{}, &CallPlanError{Msg: "model " + profile.CanonicalID + " has no upstream surface"}
	}
	rules := objOrEmpty(profile.RequestRules)
	timeoutClass := "default"
	if raw, ok := rules.Get("timeout_class"); ok {
		timeoutClass = PyStr(raw)
	}
	keyRotation := true
	if raw, ok := policy.Get("key_rotation"); ok {
		keyRotation = PyTruthy(raw)
	}
	return CallPlan{
		Model:              ref,
		ClientSurface:      protocol.ClientSurface,
		UpstreamSurface:    protocol.UpstreamSurface,
		Path:               protocol.Path,
		AdapterName:        protocol.AdapterName,
		AdapterVersion:     protocol.AdapterVersion,
		ModelField:         protocol.ModelField,
		TimeoutClass:       timeoutClass,
		KeyRotationAllowed: keyRotation,
		ParameterRules:     rules.Clone(),
		BaseURL:            protocol.BaseURL,
	}, nil
}
