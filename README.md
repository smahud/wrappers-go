# wrappers-go

Enterprise-grade multi-protocol AI gateway with native support for OpenAI Chat Completions, OpenAI Responses API, and Anthropic Messages API.

## Architecture

```
┌─────────────────────────────────────────────────────────────────┐
│                        wrappers-go Gateway                       │
├─────────────────────────────────────────────────────────────────┤
│  /v1/chat/completions    /v1/responses    /v1/messages          │
│         │                      │                    │           │
│         ▼                      ▼                    ▼           │
│  ┌─────────────────────────────────────────────────────────┐   │
│  │              Protocol Translation Layer                  │   │
│  │  Chat ↔ Responses ↔ Messages (6 translation paths)       │   │
│  └─────────────────────────────────────────────────────────┘   │
│         │                      │                    │           │
│         ▼                      ▼                    ▼           │
│  ┌──────────┐  ┌──────────┐  ┌──────────┐  ┌──────────┐       │
│  │  NVIDIA  │  │   Nous   │  │OpenRouter│  │ Coarena  │       │
│  └──────────┘  └──────────┘  └──────────┘  └──────────┘       │
└─────────────────────────────────────────────────────────────────┘
```

## Supported Protocols

| Client Protocol | Upstream Protocols | Translation |
|-----------------|-------------------|-------------|
| OpenAI Chat Completions | Chat, Responses, Messages | ✅ Full |
| OpenAI Responses API | Chat, Responses, Messages | ✅ Full |
| Anthropic Messages | Chat, Responses, Messages | ✅ Full |

## Streaming Support

All 22 streaming modes tested and compliant:
- Normal, NoSpace, KeepAlive, CRLF, Tools, Reasoning, ReasoningOnly
- NoFinish, NoTerminator, MidstreamError, UsageAfter, Empty
- Unicode, Slow, BigChunk, ByteSplit, Comments, DupFinish
- NullContent, EmptyChoices, ToolNoID, LongTool

## Contract Compliance

Implements WRAPPER_CONTRACT.md clauses:
- **B-05/B-06/B-07**: Streaming event handling, heartbeat, deduplication
- **B-12/B-13**: Error transparency, no fabricated success
- **R-02/R-03/R-05/R-06**: Request/response validation, error handling
- **§3.6**: Streaming translation with contract enforcement

## Quick Start

```bash
# Build
go build ./cmd/wrappers

# Run with config
./wrappers --config config.yaml
```

## Configuration

Key configuration options in `config.yaml`:

```yaml
providers:
  nvidia:
    enabled: true
    base_url: "https://integrate.api.nvidia.com/v1"
    api_keys: ["key1", "key2"]
    hard_limit_rpm: 10000
  nous:
    enabled: true
    base_url: "https://api.nousresearch.com/v1"
    api_keys: ["key1"]
  openrouter:
    enabled: true
    base_url: "https://openrouter.ai/api/v1"
    api_keys: ["key1"]
    management_token: "mgmt-token"

# Compatibility layer: 1=OpenAI, 2=Anthropic, 3=Auto
compatibility_layer: 1
compatibility_probe_ttl_sec: 300

# Response store for previous_response_id
responses_store_max_entries: 200
responses_store_max_bytes: 33554432
responses_store_ttl_sec: 3600

# Load shedding
load_shedding_enabled: true
in_flight_soft_cap: 1000
```

## API Endpoints

### OpenAI Compatible
- `POST /v1/chat/completions` - Chat completions
- `POST /v1/responses` - Responses API
- `GET /v1/responses/:id` - Get response
- `POST /v1/embeddings` - Embeddings

### Anthropic Compatible
- `POST /v1/messages` - Messages API
- `POST /v1/messages/count_tokens` - Token counting

### NVIDIA Specific
- `POST /v1/rerank` - NeMo Retriever rerank
- `POST /v1/ranking` - Ranking
- `GET /v1/engines` - Available engines
- `GET /events` - Server-sent events

### Admin
- `GET /admin/config` - View config
- `POST /admin/config/reload` - Hot reload
- `GET /admin/discovery` - Discovery status

## Translation Paths

| From → To | Request | Response | Streaming |
|-----------|---------|----------|-----------|
| Chat → Responses | ChatToResponses | ResponsesToChatResponse | streamChatToResponses |
| Chat → Messages | ChatToMessages | MessagesResponseToChat | streamChatToMessages |
| Responses → Chat | ResponsesToChat | ChatToResponsesResponse | streamResponsesToChat |
| Responses → Messages | ResponsesToMessages | ChatResponseToMessages + MessagesResponseToChat | streamResponsesToMessages |
| Messages → Chat | MessagesToChat | ChatResponseToMessages | streamMessagesToChat |
| Messages → Responses | MessagesToResponses | ResponsesToChatResponse + ChatToResponsesResponse | streamMessagesToResponses |

## Testing

```bash
# Unit tests
go test ./internal/...

# Compatibility tests
go test ./internal/compatibility/...

# Streaming tests (22 modes)
go test ./internal/streaming/...

# Simulation tests (1M combinations)
go test ./internal/gateway/... -run TestSimulation

# Discovery tests
go test ./internal/discovery/...

# Parity tests
go test ./tests/parity/...
```

## Project Structure

```
wrappers-go/
├── cmd/
│   ├── wrappers/          # Main gateway binary
│   ├── model-registry/    # Model catalog service
│   └── dashboard/         # Web dashboard
├── internal/
│   ├── compatibility/     # Protocol translation
│   ├── gateway/           # HTTP gateway & routing
│   ├── discovery/         # Protocol discovery
│   ├── keypool/           # API key management
│   ├── registry/          # Model registry
│   ├── streaming/         # SSE parsing & streaming
│   ├── storage/           # Response persistence
│   ├── providers/         # Provider implementations
│   ├── config/            # Configuration
│   ├── telemetry/         # Metrics & logging
│   └── common/            # Shared utilities
└── tests/
    ├── parity/            # Contract parity guards
    ├── e2e/               # End-to-end tests
    └── soak/              # Soak tests
```

## Requirements

- Go 1.19+
- SQLite3 (for response store)

## License

Enterprise license - see LICENSE file.