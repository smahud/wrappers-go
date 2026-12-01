// Parity: common/model/errors.py:66-127; model-registry/manifests/errors/nvidia.json, nous.json | KEYPOOL-018, MODEL-058
package errclass

import (
	"encoding/json"
	"strings"
)

// Rule is one provider-manifest error rule. A rule without BodyContains is
// deliberately ignored by ClassifyProvider (the shared classifier has richer
// retry semantics), exactly as in the original.
type Rule struct {
	Status         int
	BodyContains   string
	State          string
	ReasonCode     string
	RetrySameModel bool
	RotateKey      bool
	HardBlock      bool
}

// Manifest is a provider error manifest (rules only; invariants are metadata).
type Manifest struct {
	Provider string
	Rules    []Rule
}

var nvidiaManifest = Manifest{Provider: "nvidia", Rules: []Rule{
	{Status: 401, State: "invalid_credential", RetrySameModel: true, RotateKey: true},
	{Status: 403, State: "account_forbidden", RetrySameModel: true, RotateKey: true},
	{Status: 404, BodyContains: "not found for account", State: "account_unavailable", ReasonCode: "NOT_DEPLOYED_FOR_ACCOUNT", RetrySameModel: true, RotateKey: true},
	{Status: 404, BodyContains: "specified function in account", State: "account_unavailable", ReasonCode: "NOT_DEPLOYED_FOR_ACCOUNT", RetrySameModel: true, RotateKey: true},
	{Status: 404, BodyContains: "page not found", State: "wrong_route"},
	{Status: 429, State: "key_rate_limited", RetrySameModel: true, RotateKey: true},
	{Status: 400, State: "capability_mismatch"},
	{Status: 422, State: "capability_mismatch"},
	{Status: 410, BodyContains: "end of life", State: "globally_retired", HardBlock: true},
}}

var nousManifest = Manifest{Provider: "nous", Rules: []Rule{
	{Status: 401, State: "invalid_credential", RetrySameModel: true, RotateKey: true},
	{Status: 403, State: "account_forbidden", RetrySameModel: true, RotateKey: true},
	{Status: 404, BodyContains: "not found for account", State: "account_unavailable", RetrySameModel: true, RotateKey: true},
	{Status: 404, BodyContains: "page not found", State: "wrong_route"},
	{Status: 429, State: "key_rate_limited", RetrySameModel: true, RotateKey: true},
	{Status: 400, State: "capability_mismatch"},
	{Status: 422, State: "capability_mismatch"},
	{Status: 410, BodyContains: "end of life", State: "globally_retired", HardBlock: true},
}}

// ManifestFor returns the built-in manifest of a provider; the zero Manifest
// (no rules) for providers with no manifest file such as openrouter.
func ManifestFor(provider string) Manifest {
	switch provider {
	case "nvidia":
		return nvidiaManifest
	case "nous":
		return nousManifest
	}
	return Manifest{Provider: provider}
}

// ParseManifest reads a manifest JSON document ({"rules":[...]}); a document
// that is not an object yields the empty manifest, like load_provider_error_manifest.
func ParseManifest(provider string, data []byte) Manifest {
	var doc struct {
		Rules []struct {
			Status         json.Number `json:"status"`
			BodyContains   *string     `json:"body_contains"`
			State          interface{} `json:"state"`
			ReasonCode     *string     `json:"reason_code"`
			RetrySameModel bool        `json:"retry_same_model"`
			RotateKey      bool        `json:"rotate_key"`
			HardBlock      bool        `json:"hard_block"`
		} `json:"rules"`
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return Manifest{Provider: provider}
	}
	m := Manifest{Provider: provider}
	for _, r := range doc.Rules {
		st := -1
		if r.Status != "" {
			if n, ok := pyIntString(r.Status.String()); ok {
				st = int(n)
			}
		}
		rule := Rule{Status: st, RetrySameModel: r.RetrySameModel, RotateKey: r.RotateKey, HardBlock: r.HardBlock}
		if r.BodyContains != nil {
			rule.BodyContains = *r.BodyContains
		}
		if s, ok := r.State.(string); ok {
			rule.State = s
		}
		if r.ReasonCode != nil {
			rule.ReasonCode = *r.ReasonCode
		}
		m.Rules = append(m.Rules, rule)
	}
	return m
}

// ClassifyProvider mirrors classify_provider_error: manifest rules with a
// non-empty body needle apply first (status equal and needle contained in the
// lowercased error text); otherwise the shared classifier decides.
func ClassifyProvider(m Manifest, status int, p Payload) Classification {
	text := strings.ToLower(p.ErrorText())
	for _, r := range m.Rules {
		if r.Status != status {
			continue
		}
		needle := strings.ToLower(r.BodyContains)
		if needle == "" {
			continue
		}
		if !strings.Contains(text, needle) {
			continue
		}
		if !validStates[State(r.State)] {
			continue
		}
		reason := r.ReasonCode
		if reason == "" {
			reason = r.State
		}
		if reason == "" {
			reason = "PROVIDER_RULE"
		}
		st := State(r.State)
		return Classification{
			State:          st,
			ReasonCode:     reason,
			RetrySameModel: r.RetrySameModel,
			RotateKey:      r.RotateKey,
			HardBlock:      r.HardBlock,
			AccountScoped:  st == StateAccountUnavailable || st == StateAccountForbidden,
		}
	}
	return ClassifyUpstream(status, p)
}
