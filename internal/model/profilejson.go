// Parity: common/model/profile_store.py:116-167 | MODEL-029, MODEL-025
package model

import (
	"encoding/json"
	"errors"
	"strconv"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

func profileErr(msg string) error { return errors.New("model: invalid stored profile: " + msg) }

func objOr(o *jsonedit.Obj, key string) (*jsonedit.Obj, error) {
	raw, ok := o.Get(key)
	if !ok || !PyTruthy(raw) {
		return jsonedit.NewObj(), nil
	}
	inner, ok := o.Obj(key)
	if !ok {
		return nil, profileErr(key + " is not an object")
	}
	return inner, nil
}

func reqString(o *jsonedit.Obj, key string) (string, error) {
	raw, ok := o.Get(key)
	if !ok {
		return "", profileErr("missing " + key)
	}
	s, ok := decodeJSONString(raw)
	if !ok {
		return "", profileErr(key + " is not a string")
	}
	return s, nil
}

func optString(o *jsonedit.Obj, key, def string) (string, error) {
	raw, ok := o.Get(key)
	if !ok {
		return def, nil
	}
	s, ok := decodeJSONString(raw)
	if !ok {
		return "", profileErr(key + " is not a string")
	}
	return s, nil
}

func optBool(raw json.RawMessage) (*bool, error) {
	switch string(raw) {
	case "null":
		return nil, nil
	case "true":
		return BoolPtr(true), nil
	case "false":
		return BoolPtr(false), nil
	}
	return nil, profileErr("expected boolean or null")
}

func optInt(raw json.RawMessage) (*int64, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	if !isIntLiteral(raw) {
		return nil, profileErr("expected integer or null")
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return nil, profileErr("integer out of range")
	}
	return &n, nil
}

func parseCapabilities(o *jsonedit.Obj) (CapabilityProfile, error) {
	var c CapabilityProfile
	for _, m := range o.Members() {
		var err error
		switch m.Key {
		case "input_modalities", "output_modalities":
			var list []string
			if string(m.Raw) != "null" {
				holder := jsonedit.NewObj()
				holder.SetRaw("v", m.Raw)
				elems, ok := holder.Arr("v")
				if !ok {
					return c, profileErr(m.Key + " is not a list")
				}
				list = make([]string, 0, len(elems))
				for _, e := range elems {
					s, ok := decodeJSONString(e)
					if !ok {
						return c, profileErr(m.Key + " holds a non-string")
					}
					list = append(list, s)
				}
			}
			if m.Key == "input_modalities" {
				c.InputModalities = list
			} else {
				c.OutputModalities = list
			}
		case "anthropic_messages":
			switch {
			case string(m.Raw) == "null":
				c.AnthropicMessages = nil
			case string(m.Raw) == "true":
				c.AnthropicMessages = true
			case string(m.Raw) == "false":
				c.AnthropicMessages = false
			default:
				s, ok := decodeJSONString(m.Raw)
				if !ok {
					return c, profileErr("anthropic_messages has an unsupported type")
				}
				c.AnthropicMessages = s
			}
		case "streaming":
			c.Streaming, err = optBool(m.Raw)
		case "openai_chat":
			c.OpenAIChat, err = optBool(m.Raw)
		case "openai_responses":
			c.OpenAIResponses, err = optBool(m.Raw)
		case "embeddings":
			c.Embeddings, err = optBool(m.Raw)
		case "vision":
			c.Vision, err = optBool(m.Raw)
		case "audio_input":
			c.AudioInput, err = optBool(m.Raw)
		case "audio_output":
			c.AudioOutput, err = optBool(m.Raw)
		case "image_generation":
			c.ImageGeneration, err = optBool(m.Raw)
		case "tools":
			c.Tools, err = optBool(m.Raw)
		case "parallel_tools":
			c.ParallelTools, err = optBool(m.Raw)
		case "structured_output":
			c.StructuredOutput, err = optBool(m.Raw)
		case "reasoning":
			c.Reasoning, err = optBool(m.Raw)
		case "thinking":
			c.Thinking, err = optBool(m.Raw)
		default:
			return c, profileErr("unexpected capability " + m.Key) // CapabilityProfile(**data) TypeError
		}
		if err != nil {
			return c, err
		}
	}
	return c, nil
}

func parseLimits(o *jsonedit.Obj) (LimitProfile, error) {
	var l LimitProfile
	for _, m := range o.Members() {
		f := l.limitField(m.Key)
		if f == nil {
			return l, profileErr("unexpected limit " + m.Key)
		}
		v, err := optInt(m.Raw)
		if err != nil {
			return l, err
		}
		*f = v
	}
	return l, nil
}

func parseProtocol(o *jsonedit.Obj) (ProtocolProfile, error) {
	p := NewProtocol("", "", "", "")
	seen := map[string]bool{}
	for _, m := range o.Members() {
		var err error
		switch m.Key {
		case "client_surface":
			p.ClientSurface, err = reqString(o, m.Key)
		case "upstream_surface":
			p.UpstreamSurface, err = reqString(o, m.Key)
		case "path":
			p.Path, err = reqString(o, m.Key)
		case "adapter_name":
			p.AdapterName, err = reqString(o, m.Key)
		case "adapter_version":
			p.AdapterVersion, err = reqString(o, m.Key)
		case "model_field":
			p.ModelField, err = reqString(o, m.Key)
		case "base_url":
			p.BaseURL, err = reqString(o, m.Key)
		case "streaming":
			p.Streaming, err = optBool(m.Raw)
		default:
			return p, profileErr("unexpected protocol field " + m.Key)
		}
		if err != nil {
			return p, err
		}
		seen[m.Key] = true
	}
	for _, req := range []string{"client_surface", "upstream_surface", "path", "adapter_name"} {
		if !seen[req] {
			return p, profileErr("protocol missing " + req)
		}
	}
	return p, nil
}

// ParseProfile decodes a persisted profile document (ModelProfileStore.load). Like Python, a document with a
// missing identity key, an unknown capability/limit/protocol key or a wrong type is rejected; callers skip such
// rows. request_rules / policy / provenance default to {} when absent or empty (policy is NOT defaulted to the
// transparent policy: BuildCallPlan reads missing flags as "not enabled").
func ParseProfile(doc []byte) (ModelProfile, error) {
	o, err := jsonedit.Parse(doc)
	if err != nil {
		return ModelProfile{}, err
	}
	var p ModelProfile
	if p.CanonicalID, err = reqString(o, "canonical_id"); err != nil {
		return ModelProfile{}, err
	}
	if p.Provider, err = reqString(o, "provider"); err != nil {
		return ModelProfile{}, err
	}
	if p.ProviderModelID, err = reqString(o, "provider_model_id"); err != nil {
		return ModelProfile{}, err
	}
	if p.LifecycleState, err = optString(o, "lifecycle_state", DefaultLifecycleState); err != nil {
		return ModelProfile{}, err
	}
	if p.ProfileRevision, err = optString(o, "profile_revision", ""); err != nil {
		return ModelProfile{}, err
	}
	if p.CatalogRevision, err = optString(o, "catalog_revision", ""); err != nil {
		return ModelProfile{}, err
	}
	caps, err := objOr(o, "capabilities")
	if err != nil {
		return ModelProfile{}, err
	}
	if p.Capabilities, err = parseCapabilities(caps); err != nil {
		return ModelProfile{}, err
	}
	lims, err := objOr(o, "limits")
	if err != nil {
		return ModelProfile{}, err
	}
	if p.Limits, err = parseLimits(lims); err != nil {
		return ModelProfile{}, err
	}
	if raw, ok := o.Get("protocols"); ok && PyTruthy(raw) {
		elems, ok := o.Arr("protocols")
		if !ok {
			return ModelProfile{}, profileErr("protocols is not a list")
		}
		for _, e := range elems {
			holder := jsonedit.NewObj()
			holder.SetRaw("v", e)
			po, ok := holder.Obj("v")
			if !ok {
				return ModelProfile{}, profileErr("protocol is not an object")
			}
			pr, err := parseProtocol(po)
			if err != nil {
				return ModelProfile{}, err
			}
			p.Protocols = append(p.Protocols, pr)
		}
	}
	if p.RequestRules, err = objOr(o, "request_rules"); err != nil {
		return ModelProfile{}, err
	}
	if p.Policy, err = objOr(o, "policy"); err != nil {
		return ModelProfile{}, err
	}
	if p.Provenance, err = objOr(o, "provenance"); err != nil {
		return ModelProfile{}, err
	}
	return p, nil
}
