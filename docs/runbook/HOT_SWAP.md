# Hot-Swap Runbook

This runbook covers the hot-swap (environment reload) procedures for wrappers-go services.

## Overview

Hot-swap allows updating API keys and configuration without restarting the service process. The `.env` file is watched for changes (fsnotify with 250ms debounce, polling fallback), and changes are applied synchronously before the new generation is published. **Measured reload bound: ≤5 seconds (5s bound)** (HOT-041). **atomic replace** (rename) triggers single synchronous apply.

## Triggering a Hot-Swap

### Method 1: Edit .env File Directly

```bash
# Edit the .env file for the service (project directory after install.sh substitution)
sudo vim /opt/wrappers-go/nvidia-python/.env

# Changes take effect within ~500ms (debounce + apply)
# Verify with:
curl -H "Authorization: Bearer $BEARER_TOKEN" http://127.0.0.1:9101/health
```

### Method 2: Atomic Replace (Recommended)

```bash
# Write new config to a temp file
cat > /tmp/nvidia-python.env.new <<'EOF'
NVIDIA_API_KEY_1=new-key-1
NVIDIA_API_KEY_2=new-key-2
BEARER_TOKEN=existing-token
EOF

# Atomic rename (triggers single reload event)
sudo mv /tmp/nvidia-python.env.new /opt/wrappers-go/nvidia-python/.env
sudo chmod 600 /opt/wrappers-go/nvidia-python/.env
```

## What Gets Reloaded

| Setting | Reload Behavior |
|---|---|
| API Keys (`NVIDIA_API_KEY_*`, `NOUS_API_KEY_*`, `OPENROUTER_API_KEY_*`) | Pool re-synced; retired keys finish in-flight, new keys available immediately |
| `BEARER_TOKEN` | Effective on next request (read per-request via env overlay) |
| Rate limits (`*_HARD_LIMIT_RPM`, `*_SOFT_LIMIT_RPM`) | Applied to new acquisitions |
| Timeouts, buffer sizes | Applied to new requests |
| `FREE_ONLY`, `COMPATIBILITY_LAYER` | Requires restart (read at boot) |

## Verification

### Check Current Keys

```bash
# NVIDIA
curl -H "Authorization: Bearer $BEARER_TOKEN" http://127.0.0.1:9101/health | jq '.live_keys'

# Nous
curl -H "Authorization: Bearer $BEARER_TOKEN" http://127.0.0.1:9102/health | jq '.live_keys'

# OpenRouter
curl -H "Authorization: Bearer $BEARER_TOKEN" http://127.0.0.1:9103/health | jq '.live_keys'
```

### Watch Reload Events

```bash
# Follow logs for reload messages (per-service log directory)
journalctl -u wrapper-nvidia-python -f | grep -i reload
# Or check log file directly
tail -f /opt/wrappers-go/nvidia-python/nvidia_py.log | grep -i reload
```

Expected log pattern:
```
[nvidia-python] [hot-reload] generation 2 -> 3 (trigger: fsnotify)
[nvidia-python] [hot-reload] pool synced: 3 keys (was 2)
[nvidia-python] [hot-reload] applied successfully
```

## Acceptance Scenarios (Gate 5b)

The following 11 scenarios are verified in the production gate suite (DEPLOY-048):

1. **boot_single_key** (Boot single key) — Service starts with one key, serves traffic
2. **add_1_to_2_to_many** (Add 1→2→many) — Keys added incrementally, all available
3. **remove_one_key** (Remove one key) — Key removed mid-flight, in-flight requests complete
4. **replace_reorder_duplicate** (Replace/reorder/duplicate) — Atomic replace with reordering, deduplication by api_key
5. **state_retained_across_reload** (State retained across reload) — Pool state (cooldowns, in-flight) preserved
6. **remove_last_key_then_recover** (Remove last key then recover) — Zero keys returns 401/429/503; recovery without restart
7. **retired_key_not_reselected** (Retired key not re-selected) — Retired key's in-flight completes, never re-acquired
8. **atomic_replace_applied** (Atomic replace applied) — Rename replace triggers single synchronous apply
9. **corrupt_file_keeps_last_known_good** (Corrupt file keeps last known good) — Malformed .env ignored, previous config retained
10. **stream_survives_key_removal** (Stream survives key removal) — Active SSE stream continues, PID unchanged
11. **restart_clean_boot** (Restart clean boot) — After full cycle, process restart works cleanly

**Scenario IDs** (used in test automation): boot_single_key, add_1_to_2_to_many, remove_one_key, replace_reorder_duplicate, state_retained_across_reload, remove_last_key_then_recover, retired_key_not_reselected, atomic_replace_applied, corrupt_file_keeps_last_known_good, stream_survives_key_removal, restart_clean_boot

## Troubleshooting

### Reload Not Triggering

1. Check fsnotify is working:
   ```bash
   # Verify watcher mode in /health
   curl http://127.0.0.1:9101/health | jq '.watchdog'
   ```

2. Force polling fallback:
   ```bash
   # Set env to disable fsnotify
   echo "WRAPPER_SKIP_DOTENV=false" >> /opt/wrappers-go/nvidia-python/.env
   # Restart to apply
   systemctl --user restart wrapper-nvidia-python
   ```

### Stale Keys After Reload

- In-flight requests on retired keys complete naturally (up to `SHUTDOWN_DRAIN_SEC`)
- New requests use new keys immediately
- Check `/health` for `live_keys` array

### Config Not Taking Effect

- `FREE_ONLY`, `COMPATIBILITY_LAYER`, `RESPONSES_UPSTREAM_MODE` require restart
- Only pool keys, rate limits, timeouts, and `BEARER_TOKEN` are hot-swappable

## Implementation Details

### Watcher Modes

- **watchdog** (default): fsnotify on parent directory, 250ms debounce
- **polling**: Content fingerprint comparison every 5s (fallback)
- **stopped**: `WRAPPER_SKIP_DOTENV=true` or watcher failed permanently

### Synchronous Apply

1. Parse new `.env` (grammar per HOT-005)
2. Reconcile ownership (HOT-007/008): OS env wins at boot; reload overlays don't override OS
3. Run `pool.Sync(Scan(view, ReloadSpec))` — add/remove/reorder by `api_key`
4. Publish new immutable `envfile.View` via `atomic.Pointer`
5. Increment generation counter (only on success)

### Retired Key Handling (HOT-021)

- Retired key's `Entry` remains valid for in-flight holders
- `Release()` floors at 0 without touching pool total
- No new acquisitions on retired keys

## Related Contracts

- HOT-001..009, 012..016, 023..035, 037..040, 043
- KEYPOOL-010, 011, 024, 027, 048, 049, 052
- DEPLOY-048 (Gate 5b acceptance table)