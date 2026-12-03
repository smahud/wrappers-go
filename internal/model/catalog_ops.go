// Parity: nvidia-python/src/capabilities.py:506-765; nvidia-python/src/main.py:3127-3330 | NVIDIA-041, NVIDIA-042, NVIDIA-043, CONTRACT-056
package model

import (
	"fmt"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// BuildCatalog builds the reconciled NVIDIA catalog from cached model IDs.
// This mirrors capabilities.py build_catalog().
func (l *Local) BuildCatalog(cachedIDs []string) []map[string]interface{} {
	supplied := make([]string, 0, len(cachedIDs))
	for _, x := range cachedIDs {
		if x != "" {
			supplied = append(supplied, x)
		}
	}
	useBuild := len(BuildModelIDs) > 0
	var ids []string
	if useBuild {
		ids = make([]string, len(BuildModelIDs))
		copy(ids, BuildModelIDs)
		// Add provider/backend models that aren't in Build
		for _, x := range supplied {
			found := false
			for _, b := range BuildModelIDs {
				if b == x {
					found = true
					break
				}
			}
			if !found {
				ids = append(ids, x)
			}
		}
	} else {
		ids = supplied
		ids = append(ids, CuratedGENAI...)
	}

	seen := make(map[string]bool)
	out := make([]map[string]interface{}, 0, len(ids))
	for _, mid := range ids {
		if mid == "" || seen[mid] {
			continue
		}
		seen[mid] = true
		d := l.Describe(mid)
		if retired, ok := RetiredModels[mid]; ok {
			d["availability"] = retired
		}
		out = append(out, d)
	}
	return out
}

// Describe returns the full model descriptor with the exact Build/NIM route when known.
// This mirrors capabilities.py describe().
func (l *Local) Describe(modelID string) map[string]interface{} {
	buildRow := GetBuildContract(modelID)
	buildContract := map[string]interface{}{}
	if buildRow != nil {
		if bc, ok := buildRow["contract"].(map[string]interface{}); ok {
			buildContract = bc
		}
	}
	if buildRow != nil &&
		(buildContract["verification"] == "contract_unverified" || buildContract["kind"] == "website_catalog") {
		return l.unverifiedBuildDescriptor(modelID, buildRow)
	}
	buildDesc := l.buildContractDescriptor(modelID, BaseLLMURL, BaseGENAIURL)
	result := buildDesc
	if result == nil {
		result = l.resolveHosts(l.Classify(modelID), BaseLLMURL, BaseGENAIURL)
	}
	if meta, ok := CuratedCatalogMetadata[modelID]; ok {
		result["catalog_metadata"] = meta
	} else if modelID == "black-forest-labs/flux-3-image-klein" {
		result["catalog_metadata"] = map[string]interface{}{
			"source":                    "nvidia_build.com",
			"build_access":              "downloadable",
			"provider_catalog_presence": "not_listed_at_reconciliation",
			"runtime_contract":          "explicit_native_genai_endpoint",
			"runtime_endpoint":          "https://ai.api.nvidia.com/v1/genai/{model}",
		}
	}
	return result
}

// Classify classifies a model by its ID.
// This mirrors capabilities.py classify().
func (l *Local) Classify(modelID string) map[string]interface{} {
	if modelID == "" {
		return map[string]interface{}{
			"id":               "",
			"source":           "heuristic",
			"type":             "chat",
			"input":            []string{"text"},
			"output":           []string{"text"},
			"capabilities":     []string{"chat", "completion"},
			"endpoints":        []map[string]interface{}{{"path": "/v1/chat/completions", "host": "LLM", "kind": "chat"}},
			"streaming":        true,
			"supported_params": GetCapabilityParams("chat"),
		}
	}

	mid := strings.ToLower(modelID)

	for _, rule := range ClassificationRules {
		patterns := rule.Patterns
		mtype := rule.Type
		extraCaps := rule.ExtraCaps

		if len(patterns) == 0 || containsPattern(mid, patterns) {
			baseDef, ok := CapabilityDefs[mtype]
			if !ok {
				baseDef = CapabilityDefs["chat"]
			}
			result := map[string]interface{}{
				"id":               modelID,
				"source":           "heuristic",
				"type":             baseDef.Type,
				"input":            baseDef.Input,
				"output":           baseDef.Output,
				"capabilities":     baseDef.Capabilities,
				"endpoints":        copyEndpoints(baseDef.Endpoints),
				"streaming":        baseDef.Streaming,
				"supported_params": GetCapabilityParams(mtype),
			}

			if extraCaps != nil {
				caps := make([]string, 0, len(result["capabilities"].([]string))+len(extraCaps))
				caps = append(caps, result["capabilities"].([]string)...)
				caps = append(caps, extraCaps...)
				// deduplicate
				seen := make(map[string]bool)
				unique := make([]string, 0, len(caps))
				for _, c := range caps {
					if !seen[c] {
						seen[c] = true
						unique = append(unique, c)
					}
				}
				result["capabilities"] = unique
			}

			// Add code capabilities if model name indicates code
			if containsPattern(mid, []string{"code", "coder", "codestral", "starcoder"}) {
				caps := result["capabilities"].([]string)
				for _, c := range []string{"code_generation", "code_completion"} {
					found := false
					for _, ex := range caps {
						if ex == c {
							found = true
							break
						}
					}
					if !found {
						caps = append(caps, c)
					}
				}
				result["capabilities"] = caps
			}

			return result
		}
	}

	// Fallback
	baseDef := CapabilityDefs["chat"]
	return map[string]interface{}{
		"id":               modelID,
		"source":           "heuristic",
		"type":             baseDef.Type,
		"input":            baseDef.Input,
		"output":           baseDef.Output,
		"capabilities":     baseDef.Capabilities,
		"endpoints":        copyEndpoints(baseDef.Endpoints),
		"streaming":        baseDef.Streaming,
		"supported_params": GetCapabilityParams("chat"),
	}
}

func containsPattern(haystack string, patterns []string) bool {
	for _, p := range patterns {
		if strings.Contains(haystack, p) {
			return true
		}
	}
	return false
}

func copyEndpoints(src []EndpointDef) []map[string]interface{} {
	out := make([]map[string]interface{}, len(src))
	for i, ep := range src {
		m := map[string]interface{}{
			"path": ep.Path,
			"host": ep.Host,
			"kind": ep.Kind,
		}
		out[i] = m
	}
	return out
}

// GetCapabilityParams returns supported params for a capability type.
func (l *Local) GetCapabilityParams(capType string) map[string]interface{} {
	return GetCapabilityParams(capType)
}

// AllCapabilityParams returns all capability params.
func (l *Local) AllCapabilityParams() map[string]interface{} {
	result := make(map[string]interface{}, len(CapabilityParams))
	for k, v := range CapabilityParams {
		result[k] = v
	}
	return result
}

// IsBuildContract checks if a model has a Build contract.
func (l *Local) IsBuildContract(modelID string) bool {
	return GetBuildContract(modelID) != nil
}

// GetBuildModelIDs returns the Build model IDs.
func (l *Local) GetBuildModelIDs() []string {
	return BuildModelIDs
}

// enrichModelMetadata merges status info into a model descriptor.
func (l *Local) EnrichModelMetadata(modelID string, desc map[string]interface{}, statusList map[string]map[string]interface{}) map[string]interface{} {
	if st, ok := statusList[modelID]; ok {
		for k, v := range st {
			desc[k] = v
		}
	}
	if _, ok := desc["availability_state"]; !ok {
		desc["availability_state"] = "unknown"
	}
	return desc
}

// SummarizeCatalog summarizes a catalog by type.
func (l *Local) SummarizeCatalog(models []map[string]interface{}) map[string]interface{} {
	byType := make(map[string]int)
	for _, m := range models {
		if t, ok := m["type"].(string); ok {
			byType[t]++
		}
	}
	return map[string]interface{}{
		"total":   len(models),
		"by_type": byType,
	}
}

// FilterAvailableModels filters models by availability.
func (l *Local) FilterAvailableModels(models []map[string]interface{}, visibility string) []map[string]interface{} {
	if visibility == "all" || visibility == "catalog" {
		return models
	}
	filtered := make([]map[string]interface{}, 0)
	for _, m := range models {
		if state, ok := m["availability_state"].(string); ok && state == "available" {
			if avail, ok := m["available"].(bool); !ok || avail {
				filtered = append(filtered, m)
			}
		}
	}
	return filtered
}

// FilterAccessModels filters models by NVIDIA Build access filter.
func (l *Local) FilterAccessModels(models []map[string]interface{}, filter string) []map[string]interface{} {
	filtered := make([]map[string]interface{}, 0)
	for _, m := range models {
		badges := m["badges"]
		var badgeList []string
		if b, ok := badges.([]interface{}); ok {
			for _, badge := range b {
				if s, ok := badge.(string); ok {
					badgeList = append(badgeList, s)
				}
			}
		}
		match := false
		switch filter {
		case "free_endpoint":
			for _, b := range badgeList {
				if b == "Free Endpoint" {
					match = true
					break
				}
			}
		case "partner_endpoint":
			for _, b := range badgeList {
				if b == "Partner Endpoint" {
					match = true
					break
				}
			}
		case "download_available":
			for _, b := range badgeList {
				if b == "Download Available" {
					match = true
					break
				}
			}
		}
		if match {
			filtered = append(filtered, m)
		}
	}
	return filtered
}

// unverifiedBuildDescriptor describes a newly listed website row without inventing an endpoint.
func (l *Local) unverifiedBuildDescriptor(modelID string, row map[string]interface{}) map[string]interface{} {
	contract := map[string]interface{}{}
	if c, ok := row["contract"].(map[string]interface{}); ok {
		contract = c
	}
	website := map[string]interface{}{}
	if w, ok := row["website"].(map[string]interface{}); ok {
		website = w
	}
	return map[string]interface{}{
		"id":               modelID,
		"source":           "nvidia_build.com",
		"type":             "unknown",
		"input":            []string{},
		"output":           []string{},
		"capabilities":     []string{},
		"endpoints":        []map[string]interface{}{},
		"streaming":        nil,
		"supported_params": map[string]interface{}{},
		"build_metadata": map[string]interface{}{
			"build_url":             row["build_url"],
			"title":                 row["title"],
			"badges":                row["badges"],
			"website_badges":        row["website_badges"],
			"free_endpoint":         row["free_endpoint"],
			"partner_endpoint":      row["partner_endpoint"],
			"download_available":    row["download_available"],
			"downloadable":          row["downloadable"],
			"contract_kind":         contract["kind"],
			"contract_verification": contract["verification"],
			"contract_source":       row["build_url"],
			"website_listed":        row["website_listed"],
			"website_metadata":      website,
		},
	}
}

// buildContractDescriptor builds a descriptor from a Build contract.
func (l *Local) buildContractDescriptor(modelID, baseLLM, baseGENAI string) map[string]interface{} {
	row := GetBuildContract(modelID)
	if row == nil {
		return nil
	}
	contract := map[string]interface{}{}
	if c, ok := row["contract"].(map[string]interface{}); ok {
		contract = c
	}
	kind := ""
	if k, ok := contract["kind"].(string); ok {
		kind = k
	}
	documentedHost := ""
	if h, ok := contract["host"].(string); ok {
		documentedHost = h
	}

	var url string
	if documentedHost != "" && strings.HasPrefix(documentedHost, "http") {
		url = l.joinContractURL(documentedHost, getString(contract, "path"))
	} else if contract["host_class"] == "llm" {
		url = l.joinContractURL(baseLLM, getString(contract, "path"))
	} else if contract["host_class"] == "genai" {
		url = l.joinContractURL(baseGENAI, getString(contract, "path"))
	} else if contract["host_class"] == "ai" {
		url = l.joinContractURL(baseGENAI, getString(contract, "path"))
	} else if contract["host_class"] == "health" {
		url = l.joinContractURL("https://health.api.nvidia.com/v1", getString(contract, "path"))
	} else if contract["nvcf_function_id"] != nil {
		fid := fmt.Sprintf("%v", contract["nvcf_function_id"])
		url = l.joinContractURL("https://"+fid+".invocation.api.nvcf.nvidia.com", getString(contract, "path"))
	} else if contract["host_class"] == "climate" {
		url = l.joinContractURL("https://climate.api.nvidia.com/v1", getString(contract, "path"))
	} else if contract["host_class"] == "optimize" {
		url = l.joinContractURL("https://optimize.api.nvidia.com/v1", getString(contract, "path"))
	}

	path := getString(contract, "path")
	lowerPath := strings.ToLower(path)
	var mtype, clientPath, endpointKind string
	if kind == "grpc" {
		mtype = "video_analysis"
		clientPath = "/v1/native/{model}"
		endpointKind = "grpc"
	} else if kind == "riva" {
		if strings.Contains(lowerPath, "/speech") || strings.Contains(strings.ToLower(modelID), "tts") ||
			strings.Contains(strings.ToLower(modelID), "chatterbox") || strings.Contains(strings.ToLower(modelID), "magpie") {
			mtype = "tts"
		} else if strings.Contains(lowerPath, "translation") || strings.Contains(lowerPath, "translate") || strings.Contains(strings.ToLower(modelID), "megatron") {
			mtype = "chat"
		} else {
			mtype = "asr"
		}
		clientPath = path
		endpointKind = "native_audio"
	} else if kind == "visual_nim" {
		if containsPattern(strings.ToLower(modelID), []string{"wan2", "cosmos", "video"}) {
			mtype = "video"
		} else {
			mtype = "image"
		}
		clientPath = "/v1/native/{model}"
		endpointKind = "native_infer"
	} else if kind == "native_multipart" {
		mtype = "video"
		clientPath = "/v1/native/{model}"
		endpointKind = "native_multipart"
	} else if strings.Contains(lowerPath, "embedding") {
		mtype = "embedding"
		clientPath = "/v1/embeddings"
		endpointKind = "embeddings"
	} else if strings.Contains(lowerPath, "retrieval") || strings.Contains(strings.ToLower(modelID), "rerank") {
		mtype = "rerank"
		clientPath = "/v1/ranking"
		endpointKind = "ranking"
	} else if strings.Contains(lowerPath, "structured-data/") {
		mtype = "structured"
		clientPath = "/v1/native/{model}"
		endpointKind = "native_structured"
	} else if strings.Contains(strings.ToLower(documentedHost), "climate.api") || strings.Contains(strings.ToLower(modelID), "fourcastnet") {
		mtype = "climate"
		clientPath = "/v1/native/{model}"
		endpointKind = "native_climate"
	} else if strings.Contains(lowerPath, "/cosmos/") {
		mtype = "video"
		clientPath = "/v1/native/{model}"
		endpointKind = "native_cosmos"
	} else if strings.Contains(lowerPath, "genai/") {
		if containsPattern(strings.ToLower(modelID), []string{"flux", "image", "trellis", "stable-diffusion"}) {
			mtype = "image"
		} else {
			mtype = "video"
		}
		clientPath = "/v1/images/generations"
		if mtype == "video" {
			clientPath = "/v1/native/{model}"
		}
		endpointKind = "native_genai"
	} else if strings.Contains(lowerPath, "/chat/completions") {
		if containsPattern(strings.ToLower(modelID), []string{"vision", "vl-", "super-vl", "paligemma", "diffusiongemma", "parse"}) {
			mtype = "vision_chat"
		} else {
			mtype = "chat"
		}
		clientPath = "/v1/chat/completions"
		endpointKind = "chat"
	} else if strings.Contains(lowerPath, "/embeddings") {
		mtype = "embedding"
		clientPath = "/v1/embeddings"
		endpointKind = "embeddings"
	} else if strings.Contains(lowerPath, "/cv/") {
		mtype = "ocr"
		clientPath = "/v1/native/{model}"
		endpointKind = "native_cv"
	} else if strings.Contains(lowerPath, "/biology/") || strings.Contains(lowerPath, "/molecular-docking/") {
		mtype = "chat"
		clientPath = "/v1/native/{model}"
		endpointKind = "native_biology"
	} else if strings.Contains(lowerPath, "/security/") {
		mtype = "chat"
		clientPath = "/v1/native/{model}"
		endpointKind = "native_security"
	} else {
		mtype = "chat"
		clientPath = "/v1/native/{model}"
		endpointKind = "native_nim"
	}

	endpoint := map[string]interface{}{
		"path":             clientPath,
		"host":             "NVCF",
		"kind":             endpointKind,
		"client_path":      clientPath,
		"upstream_path":    path,
		"route_source":     "nvidia_build_contract",
		"route_confidence": "exact",
		"model_field":      nil,
		"nvcf_function_id": contract["nvcf_function_id"],
	}

	if mtype == "chat" || mtype == "embedding" || mtype == "rerank" {
		endpoint["model_field"] = "model"
	}
	if url != "" {
		endpoint["url"] = url
	}
	if kind == "grpc" {
		endpoint["url"] = "grpc://grpc.nvcf.nvidia.com:443"
		endpoint["protocol"] = "grpc"
		endpoint["client"] = "NVIDIA native gRPC client"
		endpoint["grpc_method"] = contract["grpc_method"]
	}
	if strings.Contains(clientPath, "{model}") {
		endpoint["url_template"] = url
	}
	if strings.Contains(lowerPath, "genai/") {
		endpoint["url_template"] = "https://ai.api.nvidia.com/v1/genai/{model}"
	}

	baseDef, ok := CapabilityDefs[mtype]
	if !ok {
		baseDef = CapabilityDefs["chat"]
	}

	return map[string]interface{}{
		"id":               modelID,
		"source":           "nvidia_build.com",
		"type":             mtype,
		"input":            baseDef.Input,
		"output":           baseDef.Output,
		"capabilities":     baseDef.Capabilities,
		"endpoints":        []map[string]interface{}{endpoint},
		"streaming":        baseDef.Streaming,
		"supported_params": GetCapabilityParams(mtype),
		"build_metadata": map[string]interface{}{
			"build_url":             row["build_url"],
			"title":                 row["title"],
			"badges":                row["badges"],
			"downloadable":          row["downloadable"],
			"free_endpoint":         row["free_endpoint"],
			"deprecated":            row["deprecated"],
			"hosted_function":       row["hosted_function"],
			"api_reference":         row["api_reference"],
			"contract_kind":         kind,
			"hosted_path":           contract["path"],
			"deployment_path":       contract["deployment_path"],
			"contract_verification": contract["verification"],
			"contract_source":       row["api_reference"],
			"catalog_retrieved":     BuildCatalogRetrieved,
		},
	}
}

func (l *Local) joinContractURL(host, path string) string {
	host = strings.TrimRight(host, "/")
	path = strings.TrimLeft(path, "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if strings.HasSuffix(host, "/v1") && strings.HasPrefix(path, "/v1/") {
		path = path[3:]
	}
	return host + path
}

func getString(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// resolveHosts resolves exact wrapper/upstream route metadata from host labels.
func (l *Local) resolveHosts(desc map[string]interface{}, baseLLM, baseGENAI string) map[string]interface{} {
	hosts := map[string]string{
		"LLM":   strings.TrimRight(baseLLM, "/"),
		"GENAI": strings.TrimRight(baseGENAI, "/"),
	}
	if eps, ok := desc["endpoints"].([]map[string]interface{}); ok {
		for _, ep := range eps {
			hostLabel := "LLM"
			if h, ok := ep["host"].(string); ok {
				hostLabel = h
			}
			base := hosts[hostLabel]
			if base == "" {
				base = hosts["LLM"]
			}
			ep["base_url"] = base
			clientPath := getString(ep, "path")
			ep["client_path"] = clientPath
			ep["upstream_path"] = clientPath
			ep["route_source"] = "wrapper_contract"
			ep["route_confidence"] = "exact"
			ep["model_field"] = "model"
			kind := getString(ep, "kind")
			if kind == "openai_image" {
				ep["upstream_path_template"] = "/v1/genai/{model}"
				ep["url_template"] = base + "/v1/genai/{model}"
			} else {
				ep["url"] = base + clientPath
			}
		}
	}
	return desc
}

// GetDynamicAliasTarget returns the dynamic alias target from environment.
func (l *Local) GetDynamicAliasTarget() string {
	// This is a placeholder - the actual value comes from env
	return ""
}

// WebsiteCatalogStatus returns the website catalog status.
func (l *Local) WebsiteCatalogStatus() map[string]interface{} {
	return map[string]interface{}{
		"enabled": false,
		"source":  "https://build.nvidia.com/models",
		"entries": 0,
	}
}

// NIMMetadataRegistryStatus returns the NIM metadata registry status.
func (l *Local) NIMMetadataRegistryStatus() map[string]interface{} {
	return map[string]interface{}{
		"enabled": false,
		"source":  "ngc_nim_metadata_api",
		"entries": 0,
	}
}

// NIMFullMetadata returns full NIM metadata with profiles.
func (l *Local) NIMFullMetadata(modelID string) map[string]interface{} {
	desc := l.Describe(modelID)
	desc["profiles"] = map[string]interface{}{}
	return desc
}

// NIMDescriptorMetadata returns NIM descriptor metadata.
func (l *Local) NIMDescriptorMetadata(modelID string) map[string]interface{} {
	return l.Describe(modelID)
}

// FastfailDeadModelReason checks for recent negative scopes.
func (l *Local) FastfailDeadModelReason(modelID string) string {
	// Check model_status table for recent failures
	if l.persister == nil {
		return ""
	}
	status, _, err := l.persister.GetModelStatus(modelID, "", "")
	if err != nil || status == nil {
		return ""
	}
	// Check if status indicates failure (state != "available")
	if state, ok := status.Str("state"); ok && state != "available" {
		if lastStatus, ok := status.Int("last_status"); ok && lastStatus >= 400 {
			// Check if failure is recent (within TTL)
			if checkedAt, ok := status.Int("checked_at"); ok && time.Since(time.Unix(int64(checkedAt), 0)).Seconds() < 300 {
				return "fastfail"
			}
		}
	}
	return ""
}

// AdvertDeadModelReason checks if model is advertised as unavailable.
func (l *Local) AdvertDeadModelReason(modelID string) string {
	if l.persister == nil {
		return ""
	}
	status, _, err := l.persister.GetModelStatus(modelID, "", "")
	if err != nil || status == nil {
		return ""
	}
	if state, ok := status.Str("state"); ok && state != "available" {
		return "advertised"
	}
	return ""
}

// RecentNegativeScopes returns recent negative scopes for fast-fail.
func (l *Local) RecentNegativeScopes(modelID string, ttlSec float64) (map[string]float64, error) {
	if l.persister == nil {
		return nil, nil
	}
	return l.persister.GetRecentNegativeScopes(modelID, ttlSec), nil
}

// EffectiveStatusFor returns effective status for a model.
func (l *Local) EffectiveStatusFor(model string) (*jsonedit.Obj, error) {
	if l.persister == nil {
		return nil, nil
	}
	status, _, err := l.persister.GetEffectiveStatus(model, "")
	return status, err
}

// EffectiveStatusMap returns the effective status map for all models.
func (l *Local) EffectiveStatusMap(accountScope, endpoint string) (map[string]*jsonedit.Obj, error) {
	if l.persister == nil {
		return nil, nil
	}
	return l.persister.EffectiveStatusMap(accountScope, endpoint)
}

// ContextObservationsMap returns the context observations map for all models.
func (l *Local) ContextObservationsMap() (map[string][]ContextObservation, error) {
	if l.persister == nil {
		return nil, nil
	}
	return l.persister.ContextObservationsMap()
}

// RecordObservation records a model observation.
func (l *Local) RecordObservation(modelID, credential, endpoint string, status int, reasonCode, reasonDetail string) error {
	if l.persister == nil {
		return nil
	}
	return l.persister.RecordObservation(modelID, credential, endpoint, status, reasonCode, reasonDetail)
}
