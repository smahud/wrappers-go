package coarena

import (
	"context"
	"net/http"

	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/providers"
	"go.uber.org/zap"
)

type CoarenaProvider struct {
	name   string
	logger *zap.Logger
	config *config.ProviderConfig
}

func NewCoarenaProvider(logger *zap.Logger, cfg *config.ProviderConfig) *CoarenaProvider {
	return &CoarenaProvider{
		name:   "coarena",
		logger: logger.Named("coarena"),
		config: cfg,
	}
}

func (p *CoarenaProvider) Name() string { return p.name }

func (p *CoarenaProvider) Capabilities() map[string]interface{} {
	return map[string]interface{}{
		"chat":      true,
		"responses": true,
		"messages":  true,
		"streaming": true,
	}
}

func (p *CoarenaProvider) UpdateConfig(cfg *config.ProviderConfig) error {
	p.config = cfg
	return nil
}

func (p *CoarenaProvider) ChatCompletions(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) ChatCompletionsStream(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest, w http.ResponseWriter) error {
	return nil
}

func (p *CoarenaProvider) Responses(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest) (*providers.ResponsesResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) ResponsesStream(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest, w http.ResponseWriter) error {
	return nil
}

func (p *CoarenaProvider) GetResponse(ctx context.Context, key *keypool.Key, responseID string) (*providers.ResponsesResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) DeleteResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return nil
}

func (p *CoarenaProvider) CancelResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return nil
}

func (p *CoarenaProvider) Messages(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest) (*providers.MessagesResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) MessagesStream(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest, w http.ResponseWriter) error {
	return nil
}

func (p *CoarenaProvider) CountTokens(ctx context.Context, key *keypool.Key, req *providers.CountTokensRequest) (*providers.CountTokensResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) Embeddings(ctx context.Context, key *keypool.Key, req *providers.EmbeddingsRequest) (*providers.EmbeddingsResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) Rerank(ctx context.Context, key *keypool.Key, req *providers.RerankRequest) (*providers.RerankResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) ImagesGenerations(ctx context.Context, key *keypool.Key, req *providers.ImagesGenerationsRequest) (*providers.ImagesGenerationsResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) ImagesEdits(ctx context.Context, key *keypool.Key, req *providers.ImagesEditsRequest) (*providers.ImagesEditsResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) ImagesVariations(ctx context.Context, key *keypool.Key, req *providers.ImagesVariationsRequest) (*providers.ImagesVariationsResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) Ranking(ctx context.Context, key *keypool.Key, req *providers.RankingRequest) (*providers.RankingResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) Engines(ctx context.Context, key *keypool.Key) (*providers.EnginesResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error {
	return nil
}

func (p *CoarenaProvider) Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error) {
	return nil, nil
}

func (p *CoarenaProvider) OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *providers.OpenRouterCreateKeyRequest) (*providers.OpenRouterKeyResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*providers.OpenRouterListKeysResponse, error) {
	return nil, nil
}

func (p *CoarenaProvider) OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error {
	return nil
}

func (p *CoarenaProvider) MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error {
	return nil
}

func (p *CoarenaProvider) DiscoverModels(ctx context.Context) ([]providers.Model, error) {
	return []providers.Model{}, nil
}

func (p *CoarenaProvider) GetModelMetadata(ctx context.Context, modelID string) (*providers.ModelMetadata, error) {
	return nil, nil
}

func (p *CoarenaProvider) GetOllamaTags(ctx context.Context) (interface{}, error) {
	return nil, nil
}

func (p *CoarenaProvider) GetCapabilities(ctx context.Context) (interface{}, error) {
	return nil, nil
}

func (p *CoarenaProvider) DynamicAliasTarget() string {
	return ""
}

func (p *CoarenaProvider) IsKnownModel(modelID string) bool {
	return false
}
