// Parity: common/nvidia_build_catalog.py | NVIDIA-041, NVIDIA-043, CONTRACT-056
package model

import "sync"

// BuildModelIDs is the list of model IDs from the NVIDIA Build catalog.
// This is populated from the embedded manifest or a cached file.
var BuildModelIDs []string

// BuildCatalogRetrieved is the timestamp when the Build catalog was retrieved.
var BuildCatalogRetrieved string

// BuildCatalogSource is the source URL of the Build catalog.
var BuildCatalogSource string

// BuildContracts maps model IDs to their Build contract information.
var BuildContracts = make(map[string]map[string]interface{})

// buildContractsMu protects BuildContracts.
var buildContractsMu sync.Mutex

// GetBuildContract returns the Build contract for a model ID, or nil if not found.
func GetBuildContract(modelID string) map[string]interface{} {
	buildContractsMu.Lock()
	defer buildContractsMu.Unlock()
	return BuildContracts[modelID]
}

// SetBuildContracts sets the Build contracts map (called on refresh).
func SetBuildContracts(contracts map[string]map[string]interface{}, modelIDs []string, retrieved, source string) {
	buildContractsMu.Lock()
	defer buildContractsMu.Unlock()
	BuildContracts = contracts
	BuildModelIDs = modelIDs
	BuildCatalogRetrieved = retrieved
	BuildCatalogSource = source
}

// GetBuildModelIDs returns the Build model IDs.
func GetBuildModelIDs() []string {
	buildContractsMu.Lock()
	defer buildContractsMu.Unlock()
	return append([]string(nil), BuildModelIDs...)
}

// GetBuildCatalogRetrieved returns the retrieval timestamp.
func GetBuildCatalogRetrieved() string {
	buildContractsMu.Lock()
	defer buildContractsMu.Unlock()
	return BuildCatalogRetrieved
}

// GetBuildCatalogSource returns the catalog source.
func GetBuildCatalogSource() string {
	buildContractsMu.Lock()
	defer buildContractsMu.Unlock()
	return BuildCatalogSource
}

// CuratedGENAI models (image/audio/video not in /v1/models).
var CuratedGENAI = []string{
	"nvidia/ai-synthetic-video-detector",
	"black-forest-labs/flux.1-dev",
	"black-forest-labs/flux.1-schnell",
	"black-forest-labs/flux.1-kontext-dev",
	"black-forest-labs/flux.1-canny-dev",
	"black-forest-labs/flux.1-depth-dev",
	"black-forest-labs/flux-3-image-klein",
	"black-forest-labs/flux.2-klein",
	"stabilityai/stable-diffusion-3.5-large",
	"qwen/qwen-image",
	"qwen/qwen-image-edit",
	"playgroundai/playground-v2.5-1024px-aesthetic",
	"consistory/consistory",
	"kandinsky-community/kandinsky-3",
	"nvidia/fugatto",
}

// CuratedCatalogMetadata provides additional metadata for curated models.
var CuratedCatalogMetadata = map[string]map[string]interface{}{
	"black-forest-labs/flux-3-image-klein": {
		"source":                    "nvidia_build.com",
		"build_access":              "downloadable",
		"provider_catalog_presence": "not_listed_at_reconciliation",
		"runtime_contract":          "explicit_native_genai_endpoint",
		"runtime_endpoint":          "https://ai.api.nvidia.com/v1/genai/{model}",
	},
}

// RetiredModels maps model IDs to their retirement reason.
var RetiredModels = map[string]string{}

// Base URLs for NVIDIA services.
const (
	BaseLLMURL   = "https://integrate.api.nvidia.com"
	BaseGENAIURL = "https://ai.api.nvidia.com"
	BaseNVCFURL  = "https://api.nvcf.nvidia.com"
	BaseNVCFGRPC = "grpc://grpc.nvcf.nvidia.com:443"
)

// Capability type constants.
const (
	CapabilityLLM           = "llm"
	CapabilityGENAI         = "genai"
	CapabilityNVCF          = "nvcf"
	CapabilityVideo         = "video"
	CapabilityImage         = "image"
	CapabilityChat          = "chat"
	CapabilityEmbedding     = "embedding"
	CapabilityRerank        = "rerank"
	CapabilityASR           = "asr"
	CapabilityTTS           = "tts"
	CapabilityAudio         = "audio"
	CapabilityOCR           = "ocr"
	CapabilityParse         = "parse"
	CapabilityStructured    = "structured"
	CapabilityClimate       = "climate"
	CapabilityVideoAnalysis = "video_analysis"
)

// ClassificationRule is one classification rule.
type ClassificationRule struct {
	Patterns  []string
	Type      string
	ExtraCaps []string
}

// ClassificationRules are the ordered classification rules.
var ClassificationRules = []ClassificationRule{
	{Patterns: []string{"ai-synthetic-video-detector"}, Type: "video_analysis"},
	{Patterns: []string{"llama-guard-4-12b"}, Type: "vision_chat"},
	{Patterns: []string{"vila", "neva", "-vision", "vision-", "paligemma", "kosmos", "llava", "florence", "phi-3-vision", "phi-3.5-vision", "phi-4-multimodal", "fuyu", "deplot", "pix2struct", "git-base", "git-large", "mm-reasoner", "qwen2-vl", "qwen-vl", "internvl", "cogvlm", "internlm-xcomposer", "gemma-3", "llama-3.2-vision", "pixtral", "molmo", "aria", "nemotron-3-vision", "nemotron-vision"}, Type: "vision_chat"},
	{Patterns: []string{"code", "codestral", "starcoder", "codegemma", "deepseek-coder", "qwen-coder"}, Type: "chat", ExtraCaps: []string{"code_generation", "code_completion"}},
	{Patterns: []string{"embed", "embedqa", "nv-embed", "nvclip", "bge-", "e5-", "gte-"}, Type: "embedding"},
	{Patterns: []string{"flux", "sdxl", "stable-diffusion", "sd3", "sd3.5", "stable-diffusion-3", "qwen-image", "consistory", "kandinsky", "shuttle", "playground", "kolors", "sana", "lumina"}, Type: "image"},
	{Patterns: []string{"rerank", "reranking", "nv-rerank", "bge-rerank"}, Type: "rerank"},
	{Patterns: []string{"parakeet", "canary", "whisper", "asr", "conformer", "citrinet", "nemo-asr"}, Type: "asr"},
	{Patterns: []string{"magpie-tts", "fastpitch", "radtts", "tts", "text-to-speech", "xtts", "bark", "valle", "nemo-tts"}, Type: "tts"},
	{Patterns: []string{"fugatto", "audiogen", "musicgen", "audio2", "audioldm", "musiclm", "audiocraft", "encodec"}, Type: "audio"},
	{Patterns: []string{"cosmos-reason", "cosmos-reason2"}, Type: "chat", ExtraCaps: []string{"reasoning"}},
	{Patterns: []string{"cosmos", "stable-video", "svd", "video", "ltx", "wan2", "mochi", "videocrafter", "modelscope", "videopoet", "phenaki", "make-a-video"}, Type: "video"},
	{Patterns: []string{"ocr", "ocdrnet", "ocrnet", "paddleocr", "trocr"}, Type: "ocr"},
	{Patterns: []string{"-parse", "retriever-parse", "layoutlm", "donut", "nougat"}, Type: "parse"},
	{Patterns: []string{}, Type: "chat"},
}

// CapabilityDefs maps capability types to their definitions.
type CapabilityDef struct {
	Type         string
	Input        []string
	Output       []string
	Capabilities []string
	Endpoints    []EndpointDef
	Streaming    bool
}

type EndpointDef struct {
	Path string
	Host string
	Kind string
}

// CapabilityDefs holds the capability definitions.
var CapabilityDefs = map[string]CapabilityDef{
	"chat": {
		Type:         "chat",
		Input:        []string{"text"},
		Output:       []string{"text"},
		Capabilities: []string{"chat", "completion"},
		Endpoints:    []EndpointDef{{Path: "/v1/chat/completions", Host: "LLM", Kind: "chat"}},
		Streaming:    true,
	},
	"vision_chat": {
		Type:         "vision_chat",
		Input:        []string{"text", "image"},
		Output:       []string{"text"},
		Capabilities: []string{"chat", "vision"},
		Endpoints:    []EndpointDef{{Path: "/v1/chat/completions", Host: "LLM", Kind: "chat"}},
		Streaming:    true,
	},
	"embedding": {
		Type:         "embedding",
		Input:        []string{"text"},
		Output:       []string{"vector"},
		Capabilities: []string{"embeddings"},
		Endpoints:    []EndpointDef{{Path: "/v1/embeddings", Host: "LLM", Kind: "embeddings"}},
		Streaming:    false,
	},
	"image": {
		Type:         "image",
		Input:        []string{"text", "image"},
		Output:       []string{"image"},
		Capabilities: []string{"image_generation", "image_to_image"},
		Endpoints:    []EndpointDef{{Path: "/v1/images/generations", Host: "GENAI", Kind: "openai_image"}, {Path: "/v1/infer", Host: "GENAI", Kind: "native_infer"}},
		Streaming:    false,
	},
	"rerank": {
		Type:         "rerank",
		Input:        []string{"text"},
		Output:       []string{"scores"},
		Capabilities: []string{"reranking"},
		Endpoints:    []EndpointDef{{Path: "/v1/ranking", Host: "LLM", Kind: "ranking"}},
		Streaming:    false,
	},
	"asr": {
		Type:         "asr",
		Input:        []string{"audio"},
		Output:       []string{"text"},
		Capabilities: []string{"speech_recognition"},
		Endpoints:    []EndpointDef{{Path: "/v1/audio/transcriptions", Host: "GENAI", Kind: "asr"}},
		Streaming:    true,
	},
	"tts": {
		Type:         "tts",
		Input:        []string{"text"},
		Output:       []string{"audio"},
		Capabilities: []string{"text_to_speech"},
		Endpoints:    []EndpointDef{{Path: "/v1/audio/speech", Host: "GENAI", Kind: "tts"}},
		Streaming:    true,
	},
	"audio": {
		Type:         "audio",
		Input:        []string{"text", "audio"},
		Output:       []string{"audio"},
		Capabilities: []string{"audio_generation", "music_generation"},
		Endpoints:    []EndpointDef{{Path: "/v1/genai", Host: "GENAI", Kind: "native_infer"}},
		Streaming:    false,
	},
	"video": {
		Type:         "video",
		Input:        []string{"text", "image"},
		Output:       []string{"video"},
		Capabilities: []string{"video_generation"},
		Endpoints:    []EndpointDef{{Path: "/v1/infer", Host: "GENAI", Kind: "native_infer_async"}},
		Streaming:    false,
	},
	"video_analysis": {
		Type:         "video_analysis",
		Input:        []string{"video"},
		Output:       []string{"classification"},
		Capabilities: []string{"video_analysis", "grpc", "nvidia_maxine"},
		Endpoints:    []EndpointDef{{Path: BaseNVCFGRPC, Host: "NVCF", Kind: "grpc"}},
		Streaming:    false,
	},
	"ocr": {
		Type:         "ocr",
		Input:        []string{"image"},
		Output:       []string{"text"},
		Capabilities: []string{"ocr"},
		Endpoints:    []EndpointDef{{Path: "/v1/infer", Host: "GENAI", Kind: "native_infer"}},
		Streaming:    false,
	},
	"parse": {
		Type:         "parse",
		Input:        []string{"image", "document"},
		Output:       []string{"text"},
		Capabilities: []string{"document_parsing", "vision"},
		Endpoints:    []EndpointDef{{Path: "/v1/chat/completions", Host: "LLM", Kind: "chat"}},
		Streaming:    true,
	},
	"structured": {
		Type:         "structured",
		Input:        []string{"tabular", "text"},
		Output:       []string{"json", "scores"},
		Capabilities: []string{"structured_prediction", "tabular"},
		Endpoints:    []EndpointDef{{Path: "/v1/native/{model}", Host: "GENAI", Kind: "native_structured"}},
		Streaming:    false,
	},
	"climate": {
		Type:         "climate",
		Input:        []string{"array", "weather"},
		Output:       []string{"array", "forecast"},
		Capabilities: []string{"weather_forecasting", "async_inference"},
		Endpoints:    []EndpointDef{{Path: "/v1/native/{model}", Host: "NVCF", Kind: "native_climate"}},
		Streaming:    false,
	},
}

// CapabilityParams maps capability types to their supported parameters.
var CapabilityParams = map[string]map[string]interface{}{
	"chat": {
		"required": []string{"model", "messages"},
		"optional": []string{"temperature", "top_p", "max_tokens", "max_completion_tokens", "frequency_penalty", "presence_penalty", "stop", "stream", "stream_options", "seed", "logprobs", "top_logprobs", "logit_bias", "response_format", "tools", "tool_choice", "tool_instances", "n", "user"},
		"nvidia":   []string{"top_k", "repetition_penalty", "length_penalty", "min_p", "frequency_penalty", "presence_penalty", "guided_decoding_backend", "guided_json", "guided_regex", "guided_choice", "guided_grammar", "guided_whitespace_pattern"},
		"defaults": map[string]interface{}{"temperature": 1.0, "top_p": 1.0, "max_tokens": 1024},
	},
	"embedding": {
		"required": []string{"model", "input", "input_type"},
		"optional": []string{"encoding_format", "dimensions", "truncate"},
		"nvidia":   []string{"input_type", "truncate"},
		"defaults": map[string]interface{}{"input_type": "query", "encoding_format": "float"},
	},
	"vision_chat": {
		"required": []string{"model", "messages"},
		"optional": []string{"temperature", "top_p", "max_tokens", "max_completion_tokens", "frequency_penalty", "presence_penalty", "stop", "stream", "stream_options", "seed", "logprobs", "top_logprobs", "response_format", "tools", "tool_choice", "n", "user", "detail"},
		"nvidia":   []string{"top_k", "repetition_penalty", "length_penalty", "min_p", "guided_decoding_backend", "guided_json"},
		"defaults": map[string]interface{}{"temperature": 1.0, "top_p": 1.0, "max_tokens": 1024, "detail": "auto"},
	},
	"parse": {
		"required": []string{"model", "messages"},
		"optional": []string{"temperature", "top_p", "max_tokens", "stream", "stream_options", "seed"},
		"nvidia":   []string{"top_k", "repetition_penalty"},
		"defaults": map[string]interface{}{"temperature": 0.0, "max_tokens": 4096},
	},
	"image": {
		"required": []string{"model", "prompt"},
		"optional": []string{"negative_prompt", "n", "response_format", "size", "width", "height", "seed"},
		"nvidia":   []string{"steps", "guidance_scale", "strength", "num_images", "prompt_strength", "cfg_scale", "sampler", "scheduler"},
		"defaults": map[string]interface{}{"width": 1024, "height": 1024, "steps": 30, "guidance_scale": 7.5, "n": 1},
	},
	"rerank": {
		"required": []string{"model", "query", "documents"},
		"optional": []string{"top_n", "return_documents"},
		"nvidia":   []string{"top_n", "return_documents"},
		"defaults": map[string]interface{}{"top_n": 10, "return_documents": true},
	},
	"asr": {
		"required": []string{"model", "file"},
		"optional": []string{"language", "response_format", "temperature", "prompt"},
		"nvidia":   []string{"language", "response_format"},
		"defaults": map[string]interface{}{"language": "en", "response_format": "json"},
	},
	"tts": {
		"required": []string{"model", "input", "voice"},
		"optional": []string{"response_format", "speed"},
		"nvidia":   []string{"response_format", "speed"},
		"defaults": map[string]interface{}{"response_format": "mp3", "speed": 1.0},
	},
	"video": {
		"required": []string{"model"},
		"optional": []string{"prompt", "image", "seed", "duration", "fps", "width", "height"},
		"nvidia":   []string{"duration", "fps", "width", "height", "cfg_scale", "steps", "seed"},
		"defaults": map[string]interface{}{"duration": 4, "fps": 8, "width": 512, "height": 512},
	},
	"video_analysis": {
		"required": []string{"model", "video"},
		"optional": []string{"threshold", "output_format"},
		"nvidia":   []string{"protobuf_method", "video_codec"},
		"defaults": map[string]interface{}{"output_format": "json"},
	},
	"audio": {
		"required": []string{"model", "prompt"},
		"optional": []string{"duration", "seed", "output_format"},
		"nvidia":   []string{"duration", "output_format", "seed"},
		"defaults": map[string]interface{}{"duration": 10, "output_format": "wav"},
	},
	"ocr": {
		"required": []string{"model", "image"},
		"optional": []string{"language", "output_format"},
		"nvidia":   []string{"language", "bounding_boxes"},
		"defaults": map[string]interface{}{"language": "en"},
	},
}

// GetCapabilityParams returns supported params for a capability type.
func GetCapabilityParams(capType string) map[string]interface{} {
	if params, ok := CapabilityParams[capType]; ok {
		return params
	}
	return CapabilityParams["chat"]
}
