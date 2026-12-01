package providers

import (
	"context"
	"fmt"
	"net/http"

	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/keypool"
)

// Provider defines the interface all providers must implement
type Provider interface {
	// Name returns the provider name
	Name() string

	// Capabilities returns provider capabilities
	Capabilities() map[string]interface{}

	// UpdateConfig updates provider configuration (hot reload)
	UpdateConfig(cfg *config.ProviderConfig) error

	// ChatCompletions handles OpenAI Chat Completions
	ChatCompletions(ctx context.Context, key *keypool.Key, req *ChatCompletionRequest) (*ChatCompletionResponse, error)

	// ChatCompletionsStream handles streaming Chat Completions
	ChatCompletionsStream(ctx context.Context, key *keypool.Key, req *ChatCompletionRequest, w http.ResponseWriter) error

	// Responses handles OpenAI Responses
	Responses(ctx context.Context, key *keypool.Key, req *ResponsesRequest) (*ResponsesResponse, error)

	// ResponsesStream handles streaming Responses
	ResponsesStream(ctx context.Context, key *keypool.Key, req *ResponsesRequest, w http.ResponseWriter) error

	// GetResponse retrieves a response by ID
	GetResponse(ctx context.Context, key *keypool.Key, responseID string) (*ResponsesResponse, error)

	// DeleteResponse deletes a response
	DeleteResponse(ctx context.Context, key *keypool.Key, responseID string) error

	// CancelResponse cancels a response
	CancelResponse(ctx context.Context, key *keypool.Key, responseID string) error

	// Messages handles Anthropic Messages
	Messages(ctx context.Context, key *keypool.Key, req *MessagesRequest) (*MessagesResponse, error)

	// MessagesStream handles streaming Messages
	MessagesStream(ctx context.Context, key *keypool.Key, req *MessagesRequest, w http.ResponseWriter) error

	// CountTokens handles token counting
	CountTokens(ctx context.Context, key *keypool.Key, req *CountTokensRequest) (*CountTokensResponse, error)

	// Embeddings handles embeddings
	Embeddings(ctx context.Context, key *keypool.Key, req *EmbeddingsRequest) (*EmbeddingsResponse, error)

	// Rerank handles rerank (NVIDIA)
	Rerank(ctx context.Context, key *keypool.Key, req *RerankRequest) (*RerankResponse, error)

	// ImagesGenerations handles image generations
	ImagesGenerations(ctx context.Context, key *keypool.Key, req *ImagesGenerationsRequest) (*ImagesGenerationsResponse, error)

	// ImagesEdits handles image edits
	ImagesEdits(ctx context.Context, key *keypool.Key, req *ImagesEditsRequest) (*ImagesEditsResponse, error)

	// ImagesVariations handles image variations
	ImagesVariations(ctx context.Context, key *keypool.Key, req *ImagesVariationsRequest) (*ImagesVariationsResponse, error)

	// Ranking handles ranking (NVIDIA)
	Ranking(ctx context.Context, key *keypool.Key, req *RankingRequest) (*RankingResponse, error)

	// Engines handles engines list (NVIDIA)
	Engines(ctx context.Context, key *keypool.Key) (*EnginesResponse, error)

	// Events handles events stream (NVIDIA)
	Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error

	// Catalog handles catalog (OpenRouter)
	Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error)

	// OpenRouterKeys handles OpenRouter key management
	OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *OpenRouterCreateKeyRequest) (*OpenRouterKeyResponse, error)
	OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*OpenRouterListKeysResponse, error)
	OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error

	// MCP handles MCP endpoints (OpenRouter)
	MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error
}

// ============================================================
// Request/Response Types
// ============================================================

// ChatCompletionRequest represents OpenAI Chat Completions request
type ChatCompletionRequest struct {
	Model       string                   `json:"model"`
	Messages    []ChatMessage            `json:"messages"`
	Temperature *float64                 `json:"temperature,omitempty"`
	TopP        *float64                 `json:"top_p,omitempty"`
	MaxTokens   *int                     `json:"max_tokens,omitempty"`
	Stream      bool                     `json:"stream,omitempty"`
	Tools       []Tool                   `json:"tools,omitempty"`
	ToolChoice  interface{}              `json:"tool_choice,omitempty"`
	StreamOptions *StreamOptions         `json:"stream_options,omitempty"`
	Extra       map[string]interface{}   `json:"-"` // For unknown fields
}

type ChatMessage struct {
	Role         string          `json:"role"`
	Content      interface{}     `json:"content"` // string or []ContentPart
	Name         string          `json:"name,omitempty"`
	ToolCalls    []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID   string          `json:"tool_call_id,omitempty"`
	FunctionCall *FunctionCall   `json:"function_call,omitempty"`
}

type ContentPart struct {
	Type     string      `json:"type"`
	Text     string      `json:"text,omitempty"`
	ImageURL *ImageURL   `json:"image_url,omitempty"`
}

type ImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type ToolCall struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function Function `json:"function"`
}

type Function struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type Tool struct {
	Type     string   `json:"type"`
	Function Function `json:"function"`
}

type StreamOptions struct {
	IncludeUsage bool `json:"include_usage,omitempty"`
}

// ChatCompletionResponse represents OpenAI Chat Completions response
type ChatCompletionResponse struct {
	ID      string            `json:"id"`
	Object  string            `json:"object"`
	Created int64             `json:"created"`
	Model   string            `json:"model"`
	Choices []ChatChoice      `json:"choices"`
	Usage   *Usage            `json:"usage,omitempty"`
	Extra   map[string]interface{} `json:"-"`
}

type ChatChoice struct {
	Index        int         `json:"index"`
	Message      ChatMessage `json:"message"`
	FinishReason string      `json:"finish_reason,omitempty"`
}

// Responses API types
type ResponsesRequest struct {
	Model            string                   `json:"model"`
	Input            interface{}              `json:"input"` // string or []ResponseInput
	Instructions     string                   `json:"instructions,omitempty"`
	Temperature      *float64                 `json:"temperature,omitempty"`
	TopP             *float64                 `json:"top_p,omitempty"`
	MaxOutputTokens  *int                     `json:"max_output_tokens,omitempty"`
	Stream           bool                     `json:"stream,omitempty"`
	Tools            []Tool                   `json:"tools,omitempty"`
	ToolChoice       interface{}              `json:"tool_choice,omitempty"`
	ParallelToolCalls *bool                   `json:"parallel_tool_calls,omitempty"`
	PreviousResponseID string                `json:"previous_response_id,omitempty"`
	StreamOptions    *StreamOptions           `json:"stream_options,omitempty"`
	Extra            map[string]interface{}   `json:"-"`
}

type ResponseInput struct {
	Type    string      `json:"type"`
	Content interface{} `json:"content"`
	Role    string      `json:"role,omitempty"`
}

type ResponsesResponse struct {
	ID        string              `json:"id"`
	Object    string              `json:"object"`
	CreatedAt int64               `json:"created_at"`
	Model     string              `json:"model"`
	Output    []ResponseOutput    `json:"output"`
	Usage     *Usage              `json:"usage,omitempty"`
	Status    string              `json:"status,omitempty"`
	Extra     map[string]interface{} `json:"-"`
}

type ResponseOutput struct {
	Type         string          `json:"type"`
	ID           string          `json:"id,omitempty"`
	Status       string          `json:"status,omitempty"`
	Content      interface{}     `json:"content,omitempty"`
	Role         string          `json:"role,omitempty"`
	Name         string          `json:"name,omitempty"`
	Arguments    string          `json:"arguments,omitempty"`
	CallID       string          `json:"call_id,omitempty"`
	Output       string          `json:"output,omitempty"`
}

// Anthropic Messages types
type MessagesRequest struct {
	Model          string              `json:"model"`
	Messages       []AnthropicMessage  `json:"messages"`
	System         interface{}         `json:"system,omitempty"` // string or []SystemContent
	MaxTokens      int                 `json:"max_tokens"`
	Temperature    *float64            `json:"temperature,omitempty"`
	TopP           *float64            `json:"top_p,omitempty"`
	Stream         bool                `json:"stream,omitempty"`
	StreamOptions  *StreamOptions      `json:"stream_options,omitempty"`
	Tools          []AnthropicTool     `json:"tools,omitempty"`
	ToolChoice     *AnthropicToolChoice `json:"tool_choice,omitempty"`
	Metadata       *MessageMetadata    `json:"metadata,omitempty"`
	Extra          map[string]interface{} `json:"-"`
}

type AnthropicMessage struct {
	Role    string              `json:"role"`
	Content interface{}         `json:"content"` // string or []AnthropicContent
}

type AnthropicContent struct {
	Type        string          `json:"type"`
	Text        string          `json:"text,omitempty"`
	Source      *ImageSource    `json:"source,omitempty"`
	ToolUse     *ToolUse        `json:"tool_use,omitempty"`
	ToolResult  *ToolResult     `json:"tool_result,omitempty"`
	Thinking    *ThinkingBlock  `json:"thinking,omitempty"`
}

type ImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type ToolUse struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Input     map[string]interface{} `json:"input"`
}

type ToolResult struct {
	ToolUseID string      `json:"tool_use_id"`
	Content   interface{} `json:"content"`
	IsError   bool        `json:"is_error,omitempty"`
}

type ThinkingBlock struct {
	Type       string `json:"type"`
	Thinking   string `json:"thinking"`
	Signature  string `json:"signature,omitempty"`
}

type AnthropicTool struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	InputSchema map[string]interface{} `json:"input_schema"`
}

type AnthropicToolChoice struct {
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
}

type MessageMetadata struct {
	UserID string `json:"user_id,omitempty"`
}

type MessagesResponse struct {
	ID           string            `json:"id"`
	Type         string            `json:"type"`
	Role         string            `json:"role"`
	Content      []AnthropicContent `json:"content"`
	Model        string            `json:"model"`
	StopReason   string            `json:"stop_reason,omitempty"`
	StopSequence string            `json:"stop_sequence,omitempty"`
	Usage        *Usage            `json:"usage,omitempty"`
	Extra        map[string]interface{} `json:"-"`
}

type CountTokensRequest struct {
	Model    string             `json:"model"`
	Messages []AnthropicMessage `json:"messages"`
	System   interface{}        `json:"system,omitempty"`
	Tools    []AnthropicTool    `json:"tools,omitempty"`
}

type CountTokensResponse struct {
	InputTokens int `json:"input_tokens"`
}

// Embeddings
type EmbeddingsRequest struct {
	Model          string   `json:"model"`
	Input          interface{} `json:"input"` // string or []string
	EncodingFormat string   `json:"encoding_format,omitempty"`
	Dimensions     *int     `json:"dimensions,omitempty"`
	User           string   `json:"user,omitempty"`
}

type EmbeddingsResponse struct {
	Object string         `json:"object"`
	Data   []EmbeddingData `json:"data"`
	Model  string         `json:"model"`
	Usage  *Usage         `json:"usage"`
}

type EmbeddingData struct {
	Object    string    `json:"object"`
	Embedding []float64 `json:"embedding"`
	Index     int       `json:"index"`
}

// Rerank
type RerankRequest struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      *int     `json:"top_n,omitempty"`
}

type RerankResponse struct {
	Results []RerankResult `json:"results"`
	Usage   *Usage         `json:"usage,omitempty"`
}

type RerankResult struct {
	Index          int     `json:"index"`
	RelevanceScore float64 `json:"relevance_score"`
	Document       string  `json:"document,omitempty"`
}

// Images
type ImagesGenerationsRequest struct {
	Prompt         string  `json:"prompt"`
	Model          string  `json:"model,omitempty"`
	N              *int    `json:"n,omitempty"`
	Size           string  `json:"size,omitempty"`
	ResponseFormat string  `json:"response_format,omitempty"`
	User           string  `json:"user,omitempty"`
}

type ImagesGenerationsResponse struct {
	Created int64              `json:"created"`
	Data    []ImageData        `json:"data"`
}

type ImageData struct {
	URL           string `json:"url,omitempty"`
	B64JSON       string `json:"b64_json,omitempty"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

type ImagesEditsRequest struct {
	Prompt         string `json:"prompt"`
	Image          string `json:"image"` // base64 or URL
	Mask           string `json:"mask,omitempty"`
	Model          string `json:"model,omitempty"`
	N              *int   `json:"n,omitempty"`
	Size           string `json:"size,omitempty"`
	ResponseFormat string `json:"response_format,omitempty"`
	User           string `json:"user,omitempty"`
}

type ImagesEditsResponse = ImagesGenerationsResponse

type ImagesVariationsRequest struct {
	Image          string `json:"image"`
	Model          string `json:"model,omitempty"`
	N              *int   `json:"n,omitempty"`
	Size           string `json:"size,omitempty"`
	ResponseFormat string `json:"response_format,omitempty"`
	User           string `json:"user,omitempty"`
}

type ImagesVariationsResponse = ImagesGenerationsResponse

// Ranking (NVIDIA)
type RankingRequest struct {
	Model    string   `json:"model"`
	Query    string   `json:"query"`
	Passages []string `json:"passages"`
	TopN     *int     `json:"top_n,omitempty"`
}

type RankingResponse struct {
	Results []RankingResult `json:"results"`
	Usage   *Usage          `json:"usage,omitempty"`
}

type RankingResult struct {
	Index          int     `json:"index"`
	RelevanceScore float64 `json:"relevance_score"`
	Passage        string  `json:"passage"`
}

// Engines (NVIDIA)
type EnginesResponse struct {
	Data []EngineInfo `json:"data"`
}

type EngineInfo struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	OwnedBy string `json:"owned_by"`
	Ready   bool   `json:"ready"`
}

// OpenRouter key management
type OpenRouterCreateKeyRequest struct {
	Name        string `json:"name"`
	Label       string `json:"label,omitempty"`
	Limit       *int   `json:"limit,omitempty"`
	RateLimit   *int   `json:"rate_limit,omitempty"`
	Models      []string `json:"models,omitempty"`
}

type OpenRouterKeyResponse struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	Label      string `json:"label"`
	Limit      int    `json:"limit"`
	RateLimit  int    `json:"rate_limit"`
	Models     []string `json:"models"`
	CreatedAt  string `json:"created_at"`
	Hash       string `json:"hash"`
}

type OpenRouterListKeysResponse struct {
	Data []OpenRouterKeyResponse `json:"data"`
}

// Usage
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	PromptTokensDetails *PromptTokensDetails `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *CompletionTokensDetails `json:"completion_tokens_details,omitempty"`
}

type PromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens,omitempty"`
}

type CompletionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
}

var ErrUnknownProvider = fmt.Errorf("unknown provider")
// Model represents a model from a provider
type Model struct {
	ID          string                 `json:"id"`
	Object      string                 `json:"object"`
	Created     int64                  `json:"created"`
	OwnedBy     string                 `json:"owned_by"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	Capabilities []string              `json:"capabilities,omitempty"`
	Streaming   bool                   `json:"streaming,omitempty"`
	Endpoints   []string               `json:"endpoints,omitempty"`
}

// ModelMetadata represents detailed model metadata
type ModelMetadata struct {
	ID            string                 `json:"id"`
	Object        string                 `json:"object"`
	Created       int64                  `json:"created"`
	OwnedBy       string                 `json:"owned_by"`
	Metadata      map[string]interface{} `json:"metadata,omitempty"`
	Capabilities  []string               `json:"capabilities,omitempty"`
	Streaming     bool                   `json:"streaming,omitempty"`
	Endpoints     []string               `json:"endpoints,omitempty"`
}
