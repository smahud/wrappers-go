# Live Test Summary - wrappers-go Production Services

## Test Date: 2026-12-03
## Environment: Sandbox (upstream API calls blocked)

## Services Status

| Service | Port | Status | Health Check | Notes |
|---------|------|--------|--------------|-------|
| Model Registry | 9200 | ✅ Running | ✅ Healthy | SQLite DB at `/data/registry.db` |
| NVIDIA | 9101 | ✅ Running | ✅ Healthy | 5 API keys loaded, key pool active |
| NOUS | 9102 | ⚠️ Running | ❌ Health 500 | Service runs, health endpoint has bug |
| OpenRouter | 9103 | ✅ Running | ✅ Healthy | Catalog refresh fails (network blocked) |
| Dashboard | 9106 | ✅ Running | ✅ Healthy | Shows all services |

## Service Details

### Model Registry (9200)
- SQLite database: `data/registry.db`
- Serves model metadata to other services
- Health: `{"status":"ok","service":"model-registry",...}`

### NVIDIA (9101)
- 5 API keys loaded (nvapi-* keys from Python wrapper)
- Key pool: soft=30, hard=60 RPM
- Free-only mode: false
- Compatibility layer: OpenAI (1)
- Upstream: integrate.api.nvidia.com (blocked by sandbox)

### NOUS (9102)
- 5 API keys loaded (sk-nous-* keys from Python wrapper)
- Free-only mode: true
- Model store DB: `data/nous-model-state.db`
- Catalog DB: `data/catalog.db`
- **Known Issue**: Health endpoint returns 500 Internal Server Error (bug in Health handler)
- Service runs and listens on 9102, but health check fails

### OpenRouter (9103)
- 1 API key loaded (sk-or-v1-* key from Python wrapper)
- Free-only mode: true
- Catalog DB: `data/catalog.db`
- Catalog refresh fails (network blocked by sandbox)
- Health shows: `{"catalog":false,"catalog_state":"unknown","free_only":false,...}`

### Dashboard (9106)
- Unified dashboard showing all services
- Shows NVIDIA, NOUS, OpenRouter status
- Polls services every 5 seconds
- Displays metrics, model catalogs, key status

## Configuration

All services use `/root/project/wrappers-go/.env` with:
- API keys copied from Python wrapper (`/root/wrapper/*/ .env` files)
- Free-only mode enabled for NOUS and OpenRouter
- BEARER_TOKEN: test-client-token-123
- ADMIN_TOKEN: admin-token-456
- Database paths in `/root/project/wrappers-go/data/`

## Known Issues

1. **NOUS Health Endpoint**: Returns 500 Internal Server Error (bug in Health handler - likely nil pointer in metricsRec or modelState)
2. **Upstream Network Calls**: Blocked by sandbox (expected in this environment)
3. **OpenRouter Catalog Refresh**: Fails due to network block (expected)

## Test Commands

```bash
# Health checks
curl -H "Authorization: Bearer test-client-token-123" http://127.0.0.1:9101/health
curl -H "Authorization: Bearer test-client-token-123" http://127.0.0.1:9102/health
curl -H "Authorization: Bearer test-client-token-123" http://127.0.0.1:9103/health
curl http://127.0.0.1:9106/api/status
curl http://127.0.0.1:9200/health

# Model listings (require upstream - blocked in sandbox)
curl -H "Authorization: Bearer test-client-token-123" http://127.0.0.1:9101/v1/models
curl -H "Authorization: Bearer test-client-token-123" http://127.0.0.1:9102/v1/models
curl -H "Authorization: Bearer test-client-token-123" http://127.0.0.1:9103/v1/models
```

## Service Management

```bash
# Start all services
cd /root/project/wrappers-go && ./start_all.sh

# Stop all services
pkill -f "model-registry|nvidia-python|nous|openrouter|dashboard"

# View logs
tail -f logs/nvidia.log
tail -f logs/nous.log
tail -f logs/or.log
tail -f logs/dashboard.log
tail -f logs/model-registry.log
```

## Next Steps

1. Fix NOUS health endpoint bug (nil pointer in metricsRec or modelState)
2. Run full integration tests when network access is available
3. Run differential tests against Python wrapper
4. Run load/soak tests
4. Complete G4-G11 gates
