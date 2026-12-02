// Parity: common/model/contracts.py:1-228 | MODEL-018, MODEL-019, MODEL-026, MODEL-029, CONTRACT-010
package model

import (
	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// Global never-substitute invariants (MODEL-026). They are constants: no code path can turn them on, and every
// payload the registry service renders takes them from here.
const (
	ModelSubstitution    = false
	ProviderSubstitution = false
	KeyRotation          = true
	Transparent          = true
)

// DefaultAdapterVersion and DefaultModelField are the ProtocolProfile defaults.
const (
	DefaultAdapterVersion = "1"
	DefaultModelField     = "model"
	DefaultLifecycleState = "active"
)

// BoolPtr returns a pointer to b (nullable capability facts: nil means unknown, never "false").
func BoolPtr(b bool) *bool { return &b }

// I64 returns a pointer to v (nullable limits: nil means unknown).
func I64(v int64) *int64 { return &v }

// ModelRef is the identity a request resolves to. Alias resolution is name resolution, never substitution.
type ModelRef struct {
	RequestedName      string
	CanonicalID        string
	Provider           string
	ProviderModelID    string
	IsAlias            bool
	ResolutionRevision string
}

// AliasResolved mirrors the Python alias_resolved property.
func (r ModelRef) AliasResolved() bool { return r.IsAlias }

// ModelChanged is always false: alias resolution is not model substitution.
func (r ModelRef) ModelChanged() bool { return false }

// Obj renders ModelRef.to_dict() (dataclass field order, then alias_resolved and model_changed).
func (r ModelRef) Obj() *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("requested_name", r.RequestedName)
	_ = o.Set("canonical_id", r.CanonicalID)
	_ = o.Set("provider", r.Provider)
	_ = o.Set("provider_model_id", r.ProviderModelID)
	_ = o.Set("is_alias", r.IsAlias)
	_ = o.Set("resolution_revision", r.ResolutionRevision)
	_ = o.Set("alias_resolved", r.AliasResolved())
	_ = o.Set("model_changed", false)
	return o
}

// CapabilityProfile holds provider-declared capability facts. nil / empty means unknown; text-only is never
// assumed because a catalog omitted metadata.
type CapabilityProfile struct {
	InputModalities   []string
	OutputModalities  []string
	Streaming         *bool
	OpenAIChat        *bool
	OpenAIResponses   *bool
	AnthropicMessages interface{} // nil, bool or string (Python: str | bool | None)
	Embeddings        *bool
	Vision            *bool
	AudioInput        *bool
	AudioOutput       *bool
	ImageGeneration   *bool
	Tools             *bool
	ParallelTools     *bool
	StructuredOutput  *bool
	Reasoning         *bool
	Thinking          *bool
}

func setBool(o *jsonedit.Obj, k string, v *bool) {
	if v == nil {
		o.SetRaw(k, []byte("null"))
		return
	}
	_ = o.Set(k, *v)
}

func setInt(o *jsonedit.Obj, k string, v *int64) {
	if v == nil {
		o.SetRaw(k, []byte("null"))
		return
	}
	_ = o.Set(k, *v)
}

func modalities(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// Obj renders CapabilityProfile.to_dict() in dataclass order (unknown values are null, modality lists are []).
func (c CapabilityProfile) Obj() *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("input_modalities", modalities(c.InputModalities))
	_ = o.Set("output_modalities", modalities(c.OutputModalities))
	setBool(o, "streaming", c.Streaming)
	setBool(o, "openai_chat", c.OpenAIChat)
	setBool(o, "openai_responses", c.OpenAIResponses)
	switch v := c.AnthropicMessages.(type) {
	case nil:
		o.SetRaw("anthropic_messages", []byte("null"))
	case bool:
		_ = o.Set("anthropic_messages", v)
	case string:
		_ = o.Set("anthropic_messages", v)
	default:
		o.SetRaw("anthropic_messages", []byte("null"))
	}
	setBool(o, "embeddings", c.Embeddings)
	setBool(o, "vision", c.Vision)
	setBool(o, "audio_input", c.AudioInput)
	setBool(o, "audio_output", c.AudioOutput)
	setBool(o, "image_generation", c.ImageGeneration)
	setBool(o, "tools", c.Tools)
	setBool(o, "parallel_tools", c.ParallelTools)
	setBool(o, "structured_output", c.StructuredOutput)
	setBool(o, "reasoning", c.Reasoning)
	setBool(o, "thinking", c.Thinking)
	return o
}

// LimitProfile holds provider-observed numeric limits; nil means unknown.
type LimitProfile struct {
	ContextWindow        *int64
	MaxInputTokens       *int64
	MaxOutputTokens      *int64
	MaxTools             *int64
	MaxImages            *int64
	MaxRequestBytes      *int64
	MaxStreamDurationSec *int64
}

// limitField returns the address of the field named by its JSON key.
func (l *LimitProfile) limitField(key string) **int64 {
	switch key {
	case "context_window":
		return &l.ContextWindow
	case "max_input_tokens":
		return &l.MaxInputTokens
	case "max_output_tokens":
		return &l.MaxOutputTokens
	case "max_tools":
		return &l.MaxTools
	case "max_images":
		return &l.MaxImages
	case "max_request_bytes":
		return &l.MaxRequestBytes
	case "max_stream_duration_sec":
		return &l.MaxStreamDurationSec
	}
	return nil
}

// Obj renders LimitProfile.to_dict().
func (l LimitProfile) Obj() *jsonedit.Obj {
	o := jsonedit.NewObj()
	setInt(o, "context_window", l.ContextWindow)
	setInt(o, "max_input_tokens", l.MaxInputTokens)
	setInt(o, "max_output_tokens", l.MaxOutputTokens)
	setInt(o, "max_tools", l.MaxTools)
	setInt(o, "max_images", l.MaxImages)
	setInt(o, "max_request_bytes", l.MaxRequestBytes)
	setInt(o, "max_stream_duration_sec", l.MaxStreamDurationSec)
	return o
}

// ProtocolProfile maps one client surface onto one upstream surface/path/adapter.
type ProtocolProfile struct {
	ClientSurface   string
	UpstreamSurface string
	Path            string
	AdapterName     string
	AdapterVersion  string
	ModelField      string
	Streaming       *bool
	BaseURL         string
}

// NewProtocol builds a ProtocolProfile with the dataclass defaults (adapter_version "1", model_field "model").
func NewProtocol(clientSurface, upstreamSurface, path, adapterName string) ProtocolProfile {
	return ProtocolProfile{
		ClientSurface: clientSurface, UpstreamSurface: upstreamSurface, Path: path, AdapterName: adapterName,
		AdapterVersion: DefaultAdapterVersion, ModelField: DefaultModelField,
	}
}

// Obj renders ProtocolProfile.to_dict().
func (p ProtocolProfile) Obj() *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("client_surface", p.ClientSurface)
	_ = o.Set("upstream_surface", p.UpstreamSurface)
	_ = o.Set("path", p.Path)
	_ = o.Set("adapter_name", p.AdapterName)
	_ = o.Set("adapter_version", p.AdapterVersion)
	_ = o.Set("model_field", p.ModelField)
	setBool(o, "streaming", p.Streaming)
	_ = o.Set("base_url", p.BaseURL)
	return o
}

// DefaultPolicy is the policy every profile carries unless a stored one overrides it:
// {transparent: true, model_substitution: false, provider_substitution: false, key_rotation: true}.
func DefaultPolicy() *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("transparent", Transparent)
	_ = o.Set("model_substitution", ModelSubstitution)
	_ = o.Set("provider_substitution", ProviderSubstitution)
	_ = o.Set("key_rotation", KeyRotation)
	return o
}

// ModelProfile is one model's capability/limit/protocol knowledge. Values are immutable by convention: the Obj
// members (RequestRules, Policy, Provenance) are never modified in place after a profile is registered.
type ModelProfile struct {
	CanonicalID     string
	Provider        string
	ProviderModelID string
	LifecycleState  string
	ProfileRevision string
	CatalogRevision string
	Capabilities    CapabilityProfile
	Limits          LimitProfile
	Protocols       []ProtocolProfile
	RequestRules    *jsonedit.Obj
	Policy          *jsonedit.Obj
	Provenance      *jsonedit.Obj
}

// NewModelProfile builds a profile with the dataclass defaults (active, default policy, empty rules/provenance).
func NewModelProfile(canonicalID, provider, providerModelID string) ModelProfile {
	return ModelProfile{
		CanonicalID: canonicalID, Provider: provider, ProviderModelID: providerModelID,
		LifecycleState: DefaultLifecycleState,
		RequestRules:   jsonedit.NewObj(), Policy: DefaultPolicy(), Provenance: jsonedit.NewObj(),
	}
}

func objOrEmpty(o *jsonedit.Obj) *jsonedit.Obj {
	if o == nil {
		return jsonedit.NewObj()
	}
	return o
}

// ProtocolFor returns the protocol for a client surface (first match, like ModelProfile.protocol_for).
func (p ModelProfile) ProtocolFor(clientSurface string) (ProtocolProfile, bool) {
	for _, pr := range p.Protocols {
		if pr.ClientSurface == clientSurface {
			return pr, true
		}
	}
	return ProtocolProfile{}, false
}

// Obj renders ModelProfile.to_dict() (the persisted and served profile document).
func (p ModelProfile) Obj() *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("canonical_id", p.CanonicalID)
	_ = o.Set("provider", p.Provider)
	_ = o.Set("provider_model_id", p.ProviderModelID)
	_ = o.Set("lifecycle_state", p.LifecycleState)
	_ = o.Set("profile_revision", p.ProfileRevision)
	_ = o.Set("catalog_revision", p.CatalogRevision)
	_ = o.Set("capabilities", p.Capabilities.Obj())
	_ = o.Set("limits", p.Limits.Obj())
	prs := make([]any, len(p.Protocols))
	for i, pr := range p.Protocols {
		prs[i] = pr.Obj()
	}
	_ = o.Set("protocols", prs)
	_ = o.Set("request_rules", objOrEmpty(p.RequestRules))
	_ = o.Set("policy", objOrEmpty(p.Policy))
	_ = o.Set("provenance", objOrEmpty(p.Provenance))
	return o
}

// JSON renders the profile document in profile prof. ModelStateStore persists it as
// json.dumps(..., ensure_ascii=False) which is jsonedit.SSEData.
func (p ModelProfile) JSON(prof jsonedit.Profile) ([]byte, error) {
	return p.Obj().Encode(prof)
}

// CallPlan is the one exact provider call a request will make. ModelSubstitutionAllowed is a method that always
// returns false, so no code path can construct a plan that allows substitution.
type CallPlan struct {
	Model              ModelRef
	ClientSurface      string
	UpstreamSurface    string
	Path               string
	AdapterName        string
	AdapterVersion     string
	ModelField         string
	TimeoutClass       string
	KeyRotationAllowed bool
	ParameterRules     *jsonedit.Obj
	BaseURL            string
}

// ModelSubstitutionAllowed is the constant false of CallPlan.model_substitution_allowed.
func (c CallPlan) ModelSubstitutionAllowed() bool { return false }

// Obj renders CallPlan.to_dict().
func (c CallPlan) Obj() *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("model", c.Model.Obj())
	_ = o.Set("client_surface", c.ClientSurface)
	_ = o.Set("upstream_surface", c.UpstreamSurface)
	_ = o.Set("path", c.Path)
	_ = o.Set("adapter_name", c.AdapterName)
	_ = o.Set("adapter_version", c.AdapterVersion)
	_ = o.Set("model_field", c.ModelField)
	_ = o.Set("timeout_class", c.TimeoutClass)
	_ = o.Set("key_rotation_allowed", c.KeyRotationAllowed)
	_ = o.Set("model_substitution_allowed", false)
	_ = o.Set("parameter_rules", objOrEmpty(c.ParameterRules))
	_ = o.Set("base_url", c.BaseURL)
	return o
}

// DefaultAliasSource is the AliasBinding.source default.
const DefaultAliasSource = "manifest"

// AliasBinding binds an alias name to one canonical target inside one scope.
type AliasBinding struct {
	ScopeType       string
	ScopeID         string
	Alias           string
	CanonicalTarget string
	Revision        string
	Source          string
}

// ScopeKey is "<scope_type>:<scope_id>".
func (a AliasBinding) ScopeKey() string { return a.ScopeType + ":" + a.ScopeID }

// Obj renders AliasBinding.to_dict().
func (a AliasBinding) Obj() *jsonedit.Obj {
	o := jsonedit.NewObj()
	_ = o.Set("scope_type", a.ScopeType)
	_ = o.Set("scope_id", a.ScopeID)
	_ = o.Set("alias", a.Alias)
	_ = o.Set("canonical_target", a.CanonicalTarget)
	_ = o.Set("revision", a.Revision)
	_ = o.Set("source", a.Source)
	_ = o.Set("scope_key", a.ScopeKey())
	return o
}

// Scope is one (type, id) entry of a scope chain.
type Scope struct {
	Type string
	ID   string
}

// ErrorState values (common/model/contracts.py ErrorState).
const (
	StateAvailable          = "available"
	StateCatalogListed      = "catalog_listed"
	StateUnknown            = "unknown"
	StateNativeProtocol     = "native_protocol"
	StateDeploymentRequired = "deployment_required"
	StateContractUnverified = "contract_unverified"
	StateAccountUnavailable = "account_unavailable"
	StateAccountForbidden   = "account_forbidden"
	StateInvalidCredential  = "invalid_credential"
	StateKeyRateLimited     = "key_rate_limited"
	StateModelRateLimited   = "model_rate_limited"
	StateUpstreamCapacity   = "upstream_capacity"
	StateWrongRoute         = "wrong_route"
	StateCapabilityMismatch = "capability_mismatch"
	StateInvalidParameter   = "invalid_parameter"
	StateTransientFailure   = "transient_failure"
	StateNetworkTimeout     = "network_timeout"
	StateGloballyRetired    = "globally_retired"
	StateDeprecated         = "deprecated"
)

// ErrorStates lists every ErrorState value in declaration order.
var ErrorStates = []string{
	StateAvailable, StateCatalogListed, StateUnknown, StateNativeProtocol, StateDeploymentRequired,
	StateContractUnverified, StateAccountUnavailable, StateAccountForbidden, StateInvalidCredential,
	StateKeyRateLimited, StateModelRateLimited, StateUpstreamCapacity, StateWrongRoute, StateCapabilityMismatch,
	StateInvalidParameter, StateTransientFailure, StateNetworkTimeout, StateGloballyRetired, StateDeprecated,
}
