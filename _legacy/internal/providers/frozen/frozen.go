package frozen

import (
	"context"
	"fmt"
	"net/http"

	"github.com/smahud/wrappers-go/internal/config"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/providers"
	"go.uber.org/zap"
)

// FrozenProvider is a placeholder for frozen/pending providers
// Per AGENTS.md and wrappers.json: BLACKBOX and OpenCode PROVIDER are PENDING/FROZEN
// DO NOT read, analyze, copy, import, probe, test, change, migrate or activate
type FrozenProvider struct {
	name   string
	logger *zap.Logger
}

// NewFrozenProvider creates a new frozen provider placeholder
func NewFrozenProvider(name string, logger *zap.Logger) *FrozenProvider {
	return &FrozenProvider{
		name:   name,
		logger: logger.Named("frozen").Named(name),
	}
}

func (p *FrozenProvider) Name() string { return p.name }

func (p *FrozenProvider) Capabilities() map[string]interface{} {
	return map[string]interface{}{
		"status": "frozen",
		"note":   "Provider is frozen pending owner reactivation. No inference endpoints available.",
	}
}

func (p *FrozenProvider) UpdateConfig(cfg *config.ProviderConfig) error {
	return nil
}

// All inference methods return frozen status error
func (p *FrozenProvider) frozenError() error {
	return &FrozenError{
		Provider: p.name,
		Message:  fmt.Sprintf("Provider %s is frozen pending owner reactivation. No inference endpoints available.", p.name),
	}
}

func (p *FrozenProvider) ChatCompletions(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) ChatCompletionsStream(ctx context.Context, key *keypool.Key, req *providers.ChatCompletionRequest, w http.ResponseWriter) error {
	return p.frozenError()
}

func (p *FrozenProvider) Responses(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest) (*providers.ResponsesResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) ResponsesStream(ctx context.Context, key *keypool.Key, req *providers.ResponsesRequest, w http.ResponseWriter) error {
	return p.frozenError()
}

func (p *FrozenProvider) GetResponse(ctx context.Context, key *keypool.Key, responseID string) (*providers.ResponsesResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) DeleteResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return p.frozenError()
}

func (p *FrozenProvider) CancelResponse(ctx context.Context, key *keypool.Key, responseID string) error {
	return p.frozenError()
}

func (p *FrozenProvider) Messages(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest) (*providers.MessagesResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) MessagesStream(ctx context.Context, key *keypool.Key, req *providers.MessagesRequest, w http.ResponseWriter) error {
	return p.frozenError()
}

func (p *FrozenProvider) CountTokens(ctx context.Context, key *keypool.Key, req *providers.CountTokensRequest) (*providers.CountTokensResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) Embeddings(ctx context.Context, key *keypool.Key, req *providers.EmbeddingsRequest) (*providers.EmbeddingsResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) Rerank(ctx context.Context, key *keypool.Key, req *providers.RerankRequest) (*providers.RerankResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) ImagesGenerations(ctx context.Context, key *keypool.Key, req *providers.ImagesGenerationsRequest) (*providers.ImagesGenerationsResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) ImagesEdits(ctx context.Context, key *keypool.Key, req *providers.ImagesEditsRequest) (*providers.ImagesEditsResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) ImagesVariations(ctx context.Context, key *keypool.Key, req *providers.ImagesVariationsRequest) (*providers.ImagesVariationsResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) Ranking(ctx context.Context, key *keypool.Key, req *providers.RankingRequest) (*providers.RankingResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) Engines(ctx context.Context, key *keypool.Key) (*providers.EnginesResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) Events(ctx context.Context, key *keypool.Key, w http.ResponseWriter) error {
	return p.frozenError()
}

func (p *FrozenProvider) Catalog(ctx context.Context, key *keypool.Key, path string) (interface{}, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) OpenRouterCreateKey(ctx context.Context, key *keypool.Key, req *providers.OpenRouterCreateKeyRequest) (*providers.OpenRouterKeyResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) OpenRouterListKeys(ctx context.Context, key *keypool.Key) (*providers.OpenRouterListKeysResponse, error) {
	return nil, p.frozenError()
}

func (p *FrozenProvider) OpenRouterDeleteKey(ctx context.Context, key *keypool.Key, keyID string) error {
	return p.frozenError()
}

func (p *FrozenProvider) MCP(ctx context.Context, key *keypool.Key, path string, w http.ResponseWriter) error {
	return p.frozenError()
}

// FrozenError represents an error for frozen providers
type FrozenError struct {
	Provider string
	Message  string
}

func (e *FrozenError) Error() string {
	return e.Message
}