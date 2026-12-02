// Parity: common/model/routing.py:27-108 | MODEL-056
package catalog

import (
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// Route describes the wrapper route advertised for a model: the client-facing path, what kind of endpoint it is
// and the request field that carries the model id. The model is never substituted: routing metadata only states
// where the exact model id is sent.
type Route struct {
	ClientPath string
	Kind       string
	// NonStreaming marks a route that does not stream (the original's streaming=False); the zero value is the
	// default streaming=True.
	NonStreaming  bool
	ClientSurface string
	ModelField    string
}

// DefaultRoute is the chat-completions route of all three wrappers.
func DefaultRoute() Route {
	return Route{ClientPath: "/v1/chat/completions", Kind: "chat", ClientSurface: "openai_chat", ModelField: "model"}
}

func (r Route) withDefaults() Route {
	d := DefaultRoute()
	if r.ClientPath == "" {
		r.ClientPath = d.ClientPath
	}
	if r.Kind == "" {
		r.Kind = d.Kind
	}
	if r.ClientSurface == "" {
		r.ClientSurface = d.ClientSurface
	}
	if r.ModelField == "" {
		r.ModelField = d.ModelField
	}
	return r
}

// urlPath is urlsplit(raw).path.
func urlPath(raw string) string {
	s := raw
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '?'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, ':'); i > 0 {
		ok := (s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')
		for j := 1; ok && j < i; j++ {
			c := s[j]
			ok = (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
		}
		if ok {
			s = s[i+1:]
		}
	}
	if strings.HasPrefix(s, "//") {
		rest := s[2:]
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			return rest[i:]
		}
		return ""
	}
	return s
}

// JoinUpstreamURL joins a configured provider base to a wrapper API path exactly once: the base is trimmed and
// loses trailing slashes, the path gets one leading slash, an empty base yields the path, and when the base's own
// path ends in "/v1" a path starting with "/v1/" drops its "/v1" (https://openrouter.ai/api/v1 + /v1/chat/completions
// is https://openrouter.ai/api/v1/chat/completions; a host-only base keeps /v1).
func JoinUpstreamURL(baseURL, clientPath string) string {
	base := strings.TrimRight(model.PyStrip(baseURL), "/")
	path := "/" + strings.TrimLeft(clientPath, "/")
	if base == "" {
		return path
	}
	if strings.HasSuffix(strings.TrimRight(urlPath(base), "/"), "/v1") && strings.HasPrefix(path, "/v1/") {
		path = path[3:]
	}
	return base + path
}

// EndpointDescriptor is one exact, JSON-safe endpoint descriptor.
func EndpointDescriptor(provider, baseURL string, r Route) *jsonedit.Obj {
	r = r.withDefaults()
	base := strings.TrimRight(model.PyStrip(baseURL), "/")
	u := JoinUpstreamURL(base, r.ClientPath)
	up := urlPath(u)
	if up == "" {
		up = "/"
	}
	o := jsonedit.NewObj()
	_ = o.Set("path", r.ClientPath)
	_ = o.Set("client_path", r.ClientPath)
	_ = o.Set("upstream_path", up)
	_ = o.Set("url", u)
	_ = o.Set("base_url", base)
	_ = o.Set("host", provider)
	_ = o.Set("kind", r.Kind)
	_ = o.Set("protocol", "openai")
	_ = o.Set("client_surface", r.ClientSurface)
	_ = o.Set("model_field", r.ModelField)
	_ = o.Set("streaming", !r.NonStreaming)
	_ = o.Set("route_source", "wrapper_contract")
	_ = o.Set("route_confidence", "exact")
	return o
}

// EnrichOpenAICatalogEntry attaches exact wrapper route metadata while preserving provider facts. The input is
// never mutated. A non-empty native "endpoints" list is kept under "provider_endpoints" (set only when absent) and
// "wrapper_endpoints" = [descriptor]; otherwise "endpoints" and "wrapper_endpoints" are both [descriptor]. A
// "routing_metadata" object is always added.
func EnrichOpenAICatalogEntry(entry *jsonedit.Obj, provider, baseURL string, r Route) *jsonedit.Obj {
	r = r.withDefaults()
	result := jsonedit.NewObj()
	if entry != nil {
		result = entry.Clone()
	}
	desc := EndpointDescriptor(provider, baseURL, r)
	if arr, ok := result.Arr("endpoints"); ok && len(arr) > 0 {
		if !result.Has("provider_endpoints") {
			raw, _ := result.Get("endpoints")
			result.SetRaw("provider_endpoints", append([]byte(nil), raw...))
		}
		_ = result.Set("wrapper_endpoints", []interface{}{desc.Clone()})
	} else {
		_ = result.Set("endpoints", []interface{}{desc.Clone()})
		_ = result.Set("wrapper_endpoints", []interface{}{desc.Clone()})
	}
	url, _ := desc.Str("url")
	up, _ := desc.Str("upstream_path")
	rm := jsonedit.NewObj()
	_ = rm.Set("source", "wrapper_contract")
	_ = rm.Set("provider", provider)
	_ = rm.Set("client_surface", r.ClientSurface)
	_ = rm.Set("primary_endpoint", url)
	_ = rm.Set("client_path", r.ClientPath)
	_ = rm.Set("upstream_path", up)
	_ = rm.Set("model_field", r.ModelField)
	_ = rm.Set("model_identity_preserved", true)
	_ = rm.Set("route_confidence", "exact")
	_ = result.Set("routing_metadata", rm)
	return result
}
