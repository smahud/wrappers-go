// Parity: common/model/registry.py:100-124,165-185; model-registry/manifests/providers/{nvidia,nous,openrouter}.json | MODEL-024
package model

import (
	"embed"
	"io/fs"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// embeddedManifests holds provider manifests authored in-repo (copies of the reference manifests for the three
// active providers). The manifests of frozen/removed providers are intentionally not embedded: for them the
// registry uses the generic fallback adapters, exactly like any unknown provider name.
//
//go:embed manifests/providers/*.json
var embeddedManifests embed.FS

// EmbeddedManifests returns the embedded manifest tree (layout "manifests/providers/<provider>.json").
func EmbeddedManifests() fs.FS { return embeddedManifests }

// Adapter is one surface -> adapter-name entry of a provider manifest.
type Adapter struct {
	Surface string
	Name    string
}

// Manifest is the part of a provider manifest the model plane consumes. Adapters keep the manifest's key order
// because protocol profiles are produced in that order.
type Manifest struct {
	Provider        string
	CatalogURL      string
	DefaultEndpoint string
	Adapters        []Adapter
	// Fallback is true when the manifest was missing, corrupt or had no adapters and the generic adapters were
	// substituted (Python logs an error in that case).
	Fallback bool
}

// fallbackAdapters are used when a provider manifest is missing/corrupt/empty (MR-5).
func fallbackAdapters() []Adapter {
	return []Adapter{
		{"openai_chat", "chat_passthrough"},
		{"openai_responses", "chat_translate"},
		{"anthropic_messages", "chat_translate"},
	}
}

// LoadManifest reads manifests/providers/<provider>.json from fsys. Any read/parse problem, a non-object document
// or an empty adapters map yields the fallback adapters with an empty base URL.
func LoadManifest(fsys fs.FS, provider string) Manifest {
	m := Manifest{Provider: provider}
	var data *jsonedit.Obj
	if fsys != nil {
		if raw, err := fs.ReadFile(fsys, "manifests/providers/"+provider+".json"); err == nil {
			if o, perr := jsonedit.Parse(raw); perr == nil {
				data = o
			}
		}
	}
	if data != nil {
		if s, ok := data.Str("provider"); ok {
			m.Provider = s
		}
		if raw, ok := data.Get("catalog_url"); ok && PyTruthy(raw) {
			m.CatalogURL = PyStr(raw)
		}
		if raw, ok := data.Get("default_endpoint"); ok && PyTruthy(raw) {
			m.DefaultEndpoint = PyStr(raw)
		}
		if ad, ok := data.Obj("adapters"); ok {
			for _, mem := range ad.Members() {
				m.Adapters = append(m.Adapters, Adapter{Surface: mem.Key, Name: PyStr(mem.Raw)})
			}
		}
	}
	if len(m.Adapters) == 0 {
		m.Adapters = fallbackAdapters()
		m.Fallback = true
	}
	return m
}

// DefaultProtocols derives the protocol profiles from the manifest adapters (MODEL-024):
//
//	openai_chat        -> upstream openai_chat, /v1/chat/completions
//	openai_responses   -> openai_chat (/v1/chat/completions) when the adapter name contains "chat",
//	                      else openai_responses (/v1/responses)
//	anthropic_messages -> openai_chat (/v1/chat/completions) when the adapter name contains "chat",
//	                      else anthropic_messages (/v1/messages)
//
// Unknown surface keys are skipped; adapter_version is always "1"; base_url is the manifest default endpoint.
func (m Manifest) DefaultProtocols() []ProtocolProfile {
	out := make([]ProtocolProfile, 0, len(m.Adapters))
	for _, a := range m.Adapters {
		var upstream, path string
		switch a.Surface {
		case "openai_chat":
			upstream, path = "openai_chat", "/v1/chat/completions"
		case "openai_responses":
			if containsStr(a.Name, "chat") {
				upstream, path = "openai_chat", "/v1/chat/completions"
			} else {
				upstream, path = "openai_responses", "/v1/responses"
			}
		case "anthropic_messages":
			if containsStr(a.Name, "chat") {
				upstream, path = "openai_chat", "/v1/chat/completions"
			} else {
				upstream, path = "anthropic_messages", "/v1/messages"
			}
		default:
			continue
		}
		p := NewProtocol(a.Surface, upstream, path, a.Name)
		p.BaseURL = m.DefaultEndpoint
		out = append(out, p)
	}
	return out
}

func containsStr(s, sub string) bool { return strings.Contains(s, sub) }
