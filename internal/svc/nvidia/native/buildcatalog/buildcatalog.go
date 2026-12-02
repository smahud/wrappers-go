// Parity: common/nvidia_build_catalog.py | NVIDIA-039
package buildcatalog

import (
	"embed"
	"strings"
	"sync"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// BuildContract represents a Build catalog entry.
// Parity: common/nvidia_build_catalog.py get_build_contract return structure
// Uses jsonedit.Obj for parsing to avoid struct tags and json.Unmarshal (R2).
type BuildContract struct {
	ID              string
	BuildURL        string
	Title           string
	Badges          []string
	Downloadable    bool
	FreeEndpoint    bool
	PartnerEndpoint bool
	DownloadAvail   bool
	Deprecated      bool
	HostedFunction  bool
	APIReference    string
	Docs            []string
	Contract        *jsonedit.Obj // Parsed contract object
	WebsiteListed   bool
	WebsiteSource   string
	AccessBadges    []string
}

var (
	buildContracts map[string]*BuildContract
	initOnce       sync.Once
)

//go:embed nvidia_build_contract_matrix.json
var matrixJSON embed.FS

// initBuildContracts loads the Build contract matrix from embedded JSON.
func initBuildContracts() {
	data, err := matrixJSON.ReadFile("nvidia_build_contract_matrix.json")
	if err != nil {
		// If parsing fails, leave buildContracts empty
		return
	}
	matrixObj, err := jsonedit.Parse(data)
	if err != nil {
		return
	}

	modelsArr, ok := matrixObj.Arr("models")
	if !ok {
		return
	}

	buildContracts = make(map[string]*BuildContract, len(modelsArr))
	for _, mRaw := range modelsArr {
		if len(mRaw) == 0 || mRaw[0] != '{' {
			continue
		}
		modelObj, err := jsonedit.Parse(mRaw)
		if err != nil {
			continue
		}
		id := modelObj.GetString("id", "")
		if id == "" {
			continue
		}
		contractRaw, _ := modelObj.Get("contract")
		var contractObj *jsonedit.Obj
		if len(contractRaw) > 0 && contractRaw[0] == '{' {
			contractObj, _ = jsonedit.Parse(contractRaw)
		}

		buildContracts[id] = &BuildContract{
			ID:              id,
			BuildURL:        modelObj.GetString("build_url", ""),
			Title:           modelObj.GetString("title", ""),
			Badges:          parseStringArray(modelObj, "badges"),
			Downloadable:    modelObj.GetBool("downloadable", false),
			FreeEndpoint:    modelObj.GetBool("free_endpoint", false),
			PartnerEndpoint: modelObj.GetBool("partner_endpoint", false),
			DownloadAvail:   modelObj.GetBool("download_available", false),
			Deprecated:      modelObj.GetBool("deprecated", false),
			HostedFunction:  modelObj.GetBool("hosted_function", false),
			APIReference:    modelObj.GetString("api_reference", ""),
			Docs:            parseStringArray(modelObj, "docs"),
			Contract:        contractObj,
			WebsiteListed:   modelObj.GetBool("website_listed", false),
			WebsiteSource:   modelObj.GetString("website_source", ""),
			AccessBadges:    parseStringArray(modelObj, "access_badges"),
		}
	}
}

func parseStringArray(obj *jsonedit.Obj, key string) []string {
	raw, ok := obj.Get(key)
	if !ok || len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	arr, ok := obj.Arr(key)
	if !ok {
		return nil
	}
	result := make([]string, 0, len(arr))
	for _, item := range arr {
		var s string
		// Try to unmarshal as string
		if err := unmarshalJSONString(item, &s); err == nil {
			result = append(result, s)
		}
	}
	return result
}

// unmarshalJSONString unmarshals a JSON string value.
// Uses a simple approach without encoding/json for R2 compliance.
func unmarshalJSONString(raw []byte, s *string) error {
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		// Simple unquote - for basic strings without escapes
		*s = string(raw[1 : len(raw)-1])
		return nil
	}
	return nil // Not a string, caller should handle
}

// GetBuildContract returns the Build contract for the given model ID, or nil if not found.
// Parity: common/nvidia_build_catalog.py get_build_contract
func GetBuildContract(modelID string) *BuildContract {
	initOnce.Do(initBuildContracts)
	if buildContracts == nil {
		return nil
	}
	return buildContracts[modelID]
}

// ContractKind returns the contract kind (e.g., "openapi", "grpc", "riva").
func (b *BuildContract) ContractKind() string {
	if b.Contract == nil {
		return ""
	}
	return b.Contract.GetString("kind", "")
}

// ContractPath returns the contract path.
func (b *BuildContract) ContractPath() string {
	if b.Contract == nil {
		return ""
	}
	return b.Contract.GetString("path", "")
}

// ContractHost returns the contract host.
func (b *BuildContract) ContractHost() string {
	if b.Contract == nil {
		return ""
	}
	return b.Contract.GetString("host", "")
}

// ContractDeploymentPath returns the contract deployment_path.
func (b *BuildContract) ContractDeploymentPath() string {
	if b.Contract == nil {
		return ""
	}
	return b.Contract.GetString("deployment_path", "")
}

// ContractGRPCMethod returns the contract grpc_method.
func (b *BuildContract) ContractGRPCMethod() string {
	if b.Contract == nil {
		return ""
	}
	return b.Contract.GetString("grpc_method", "")
}

// ContractHostClass returns the contract host_class.
func (b *BuildContract) ContractHostClass() string {
	if b.Contract == nil {
		return ""
	}
	return b.Contract.GetString("host_class", "")
}

// ContractVerification returns the contract verification.
func (b *BuildContract) ContractVerification() string {
	if b.Contract == nil {
		return ""
	}
	return b.Contract.GetString("verification", "")
}

// ContractRequestSchema returns the contract request schema properties.
func (b *BuildContract) ContractRequestSchema() map[string]interface{} {
	if b.Contract == nil {
		return nil
	}
	reqRaw, ok := b.Contract.Get("request")
	if !ok || len(reqRaw) == 0 {
		return nil
	}
	reqObj, err := jsonedit.Parse(reqRaw)
	if err != nil {
		return nil
	}
	propsRaw, ok := reqObj.Get("properties")
	if !ok || len(propsRaw) == 0 {
		return nil
	}
	propsObj, err := jsonedit.Parse(propsRaw)
	if err != nil {
		return nil
	}
	// Convert to map[string]interface{}
	result := make(map[string]interface{})
	for _, key := range propsObj.Keys() {
		valRaw, _ := propsObj.Get(key)
		var val interface{}
		if len(valRaw) > 0 {
			// Try to parse as JSON value
			if valRaw[0] == '{' {
				if obj, err := jsonedit.Parse(valRaw); err == nil {
					val = obj
				} else {
					val = string(valRaw)
				}
			} else if valRaw[0] == '[' {
				val = string(valRaw)
			} else if valRaw[0] == '"' {
				var s string
				_ = unmarshalJSONString(valRaw, &s)
				val = s
			} else {
				val = string(valRaw)
			}
		}
		result[key] = val
	}
	return result
}

// ContractProbeURL returns the contract probe URL for hosted functions.
// Parity: common/nvidia_build_catalog.py _contract_probe_url
func (b *BuildContract) ContractProbeURL() string {
	if b.Contract == nil {
		return ""
	}
	if !b.Contract.GetBool("hosted_function", false) {
		return ""
	}
	host := b.Contract.GetString("host", "")
	if host == "" {
		return ""
	}
	path := b.Contract.GetString("path", "")
	if path == "" {
		path = "/v1/infer"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return strings.TrimRight(host, "/") + path
}
