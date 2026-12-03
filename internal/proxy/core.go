// Parity: nvidia-python/src/main.py:4305-4618,4722-4883; nvidia-python/src/key_pool.py:438-627 | AUTH-019, AUTH-020, AUTH-040, KEYPOOL-019, KEYPOOL-020, KEYPOOL-021, KEYPOOL-022, KEYPOOL-023, KEYPOOL-025, KEYPOOL-026, KEYPOOL-029, KEYPOOL-030, KEYPOOL-050, HOT-017, NVIDIA-015, NVIDIA-016, NVIDIA-025, NVIDIA-026, NVIDIA-027, NVIDIA-030, NVIDIA-031, NVIDIA-032, TRANSLATIONS-048, STREAMING-010, STREAMING-011, STREAMING-034, RESPONSES-029, RESPONSES-030, MODEL-044, MODEL-047, CONTRACT-008, CONTRACT-013, CONTRACT-034, CONTRACT-044, CONTRACT-047
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/smahud/wrappers-go/internal/ctxrecovery"
	"github.com/smahud/wrappers-go/internal/errclass"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/keypool"
	"github.com/smahud/wrappers-go/internal/metrics"
	"github.com/smahud/wrappers-go/internal/model"
	"github.com/smahud/wrappers-go/internal/pump"
)

// Core is the proxy core that executes the retry loop.
type Core struct {
	Policy *Policy
	Deps   *Deps

	// HTTP client for upstream requests
	Client *http.Client

	// Model state store for dead-model tracking (optional)
	ModelState interface {
		RecentNegativeScopes(model string, ttlSec float64) map[string]float64
		EffectiveStatusFor(model string) map[string]interface{}
		RecordObservation(modelID, credential, endpoint string, status int, reasonCode, reasonDetail string)
	}
}

// NewCore creates a new proxy core.
func NewCore(policy *Policy, deps *Deps, client *http.Client) *Core {
	if client == nil {
		// Configure transport with Python-like defaults:
		// Python: ClientTimeout(total=None, sock_connect=30, sock_read=300) for streaming; total=600 for non-stream
		// Go: We use per-attempt deadlines via context, but set connect/read idle timeouts on transport
		client = &http.Client{
			Timeout: 0, // No global timeout; per-attempt deadlines are enforced via context
			Transport: &http.Transport{
				DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				TLSHandshakeTimeout:   30 * time.Second,
				ResponseHeaderTimeout: 300 * time.Second, // sock_read equivalent
				IdleConnTimeout:       90 * time.Second,
				MaxIdleConns:          100,
				MaxIdleConnsPerHost:   10,
				DisableCompression:    false,
			},
		}
	}
	return &Core{
		Policy: policy,
		Deps:   deps,
		Client: client,
	}
}

// Do executes the request with retries across keys. It returns exactly one of
// *Result (2xx, body open) or *Reply (fully formed error). The caller must
// call Result.Close() on success.
func (c *Core) Do(ctx context.Context, r *Request) (*Result, *Reply) {
	// Wall-clock cap starts at the very beginning (matches Python's _req_t0 placement)
	reqStart := time.Now()

	if c.Policy == nil || c.Deps == nil {
		return nil, &Reply{Status: 500, Header: http.Header{}, Body: []byte(`{"error":{"message":"proxy not configured","type":"server_error"}}`)}
	}

	pool := c.Deps.Pool
	if pool == nil {
		return nil, &Reply{Status: 500, Header: http.Header{}, Body: []byte(`{"error":{"message":"key pool not configured","type":"server_error"}}`)}
	}

	// Parse body once
	var bodyObj *jsonedit.Obj
	if len(r.Body) > 0 {
		var err error
		bodyObj, err = jsonedit.Parse(r.Body)
		if err != nil {
			return nil, &Reply{Status: 400, Header: http.Header{}, Body: []byte(`{"error":{"message":"invalid JSON body","type":"invalid_request_error"}}`)}
		}
	} else {
		bodyObj = jsonedit.NewObj()
	}

	// Capture original requested model before resolution (for IdentityGuard)
	originalModel := r.Model

	// Resolve model through model.Local
	callPlan, modelErr := c.resolveModel(ctx, r, bodyObj, originalModel)
	if modelErr != nil {
		return nil, modelErr
	}

	// Apply body edits (model field, stream_options, etc.)
	if c.Policy.BodyEdit != nil {
		if err := c.Policy.BodyEdit(bodyObj, callPlan, c.Policy); err != nil {
			return nil, &Reply{Status: 400, Header: http.Header{}, Body: []byte(`{"error":{"message":"body edit failed","type":"invalid_request_error"}}`)}
		}
	}

	// Build the final request body bytes
	finalBody := bodyObj.Bytes()

	// Determine upstream URL
	targetURL := c.buildTargetURL(callPlan)
	if targetURL == "" {
		return nil, &Reply{Status: 500, Header: http.Header{}, Body: []byte(`{"error":{"message":"no upstream route","type":"server_error"}}`)}
	}

	// Prepare forward headers
	fwdHeaders := c.buildForwardHeaders(r.Header, finalBody, targetURL, r.Path)

	// Context recovery state - Python enables it unconditionally (default enabled=true)
	ctxRecovery := ctxrecovery.NewState(true)

	// Fast-fail check (R-DEAD1) before retry loop
	// Pass actual live key count from pool and policy's FastFailTTL
	if c.Policy.FastFail != nil && c.ModelState != nil && c.Deps.Pool != nil {
		liveKeyCount := c.Deps.Pool.TotalKeys()
		if reason, shouldFail := c.Policy.FastFail(callPlan.Model.ProviderModelID, c.ModelState, liveKeyCount, c.Policy.FastFailTTL); shouldFail {
			return nil, &Reply{
				Status: 404,
				Header: http.Header{"x-wrapper-fastfail": []string{"1"}},
				Body:   []byte(reason),
			}
		}
	}

	// Retry loop - pass actual key count from pool
	maxAttempts := c.Policy.RetryMaxAttempts(c.Deps.Pool.TotalKeys())
	if maxAttempts <= 0 {
		maxAttempts = 1
	}

	attempt := 0
	var triedKeys []string
	var miss404Count int
	var upstreamTries int
	var totalWaitedMs float64 // Accumulate pacing wait time across attempts

	for attempt < maxAttempts {
		// Wall-clock cap check BEFORE acquiring (attempt > 0)
		if attempt > 0 && c.Policy.RetryWallClockSec > 0 && time.Since(reqStart).Seconds() > c.Policy.RetryWallClockSec {
			elapsed := int(time.Since(reqStart).Seconds())
			// Python uses 1-based attempt count in message
			return nil, &Reply{
				Status: 504,
				Header: http.Header{"x-wrapper-attempts": []string{fmt.Sprintf("%d", attempt)}},
				Body:   []byte(fmt.Sprintf(`{"error":{"message":"Upstream timeout: model %s did not respond within %ds across %d attempt(s). The provider endpoint appears unresponsive right now.","type":"api_error","code":"UPSTREAM_WALLCLOCK"}}`, callPlan.Model.ProviderModelID, elapsed, attempt)),
			}
		}

		// Build exclude set from tried keys
		exclude := make(map[string]struct{}, len(triedKeys))
		for _, k := range triedKeys {
			exclude[k] = struct{}{}
		}

		// Acquire a key
		// Create abort channel that's closed when request context is cancelled
		// Matches Python's asyncio.Event signal passed to pool.acquire
		abort := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				close(abort)
			case <-abort:
			}
		}()

		// Acquire key and measure wait time for telemetry
		acquireStart := time.Now()
		lease, err := pool.Acquire(ctx, keypool.AcquireReq{
			Model:   callPlan.Model.ProviderModelID,
			Exclude: exclude,
			Abort:   abort,
		})
		waitedMs := time.Since(acquireStart)

		if err != nil {
			if errors.Is(err, keypool.ErrNoKey) {
				// Exhaustion response - include model_id per Python
				return nil, c.Policy.Exhausted(len(triedKeys), maxAttempts, callPlan.Model.ProviderModelID)
			}
			return nil, &Reply{Status: 500, Header: http.Header{}, Body: []byte(fmt.Sprintf(`{"error":{"message":"key acquire failed: %s","type":"server_error"}}`, err.Error()))}
		}

		if waitedMs > 0 {
			// Accumulate pacing wait time for telemetry (matches Python's use of waited_ms)
			totalWaitedMs += float64(waitedMs.Milliseconds())
		}

		attemptStart := time.Now()
		upstreamTries++

		// Build per-attempt context with cancel
		attemptCtx, cancel := context.WithCancel(ctx)

		// Header deadline via time.AfterFunc, stopped when headers received
		// Design §3.3: header deadline must not cancel the entire request context mid-stream
		var headerTimer *time.Timer
		headerDeadline := c.Policy.RetryHeaderDeadline(r.Stream, bodyObj)
		if headerDeadline > 0 {
			headerTimer = time.AfterFunc(headerDeadline, func() {
				cancel()
			})
		}

		// Context recovery: prepare payload for this attempt
		attemptBody := finalBody
		if ctxRecovery != nil {
			if prepared := ctxRecovery.Prepare(bodyObj); prepared != bodyObj {
				attemptBody = prepared.Bytes()
			}
		}

		// Prepare upstream request
		reqBody := bytes.NewReader(attemptBody)
		upReq, err := http.NewRequestWithContext(attemptCtx, r.Method, targetURL, reqBody)
		if err != nil {
			cancel()
			lease.Release()
			lease.Fail(errclass.Transport(errclass.Provider(c.Policy.Provider), "request_build", callPlan.Model.ProviderModelID))
			attempt++
			continue
		}

		// Set headers
		upReq.Header = fwdHeaders.Clone()
		upReq.Header.Set("Authorization", "Bearer "+lease.Key().Reveal())
		upReq.Header.Set("Content-Type", "application/json")

		// Execute upstream request
		resp, err := c.Client.Do(upReq)

		// Stop header deadline timer - headers have been received
		if headerTimer != nil {
			headerTimer.Stop()
		}

		if err != nil {
			cancel()
			// Transport failure - Python does NOT record model state observations for transport errors
			// (only records for actual HTTP responses with status codes)
			reason := "timeout"
			if !isTimeout(err) {
				errStr := err.Error()
				if len(errStr) > 100 {
					errStr = errStr[:100]
				}
				reason = errStr
			}
			lease.Fail(errclass.Transport(errclass.Provider(c.Policy.Provider), reason, callPlan.Model.ProviderModelID))
			lease.Release()

			// Retry backoff before next attempt
			if attempt < maxAttempts-1 {
				backoff := c.Policy.RetryBackoff(attempt, 0)
				if backoff > 0 {
					select {
					case <-time.After(backoff):
					case <-attemptCtx.Done():
						return nil, &Reply{Status: 499, Header: http.Header{}, Body: []byte(`{"error":{"message":"client disconnected during backoff","type":"client_error"}}`)}
					case <-ctx.Done():
						return nil, &Reply{Status: 499, Header: http.Header{}, Body: []byte(`{"error":{"message":"request cancelled during backoff","type":"client_error"}}`)}
					}
				}
			}

			attempt++
			continue
		}

		// Read response body (bounded for errors)
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1 MiB limit
		resp.Body.Close()

		// Record model state observation for every upstream response
		if c.ModelState != nil {
			reasonCode := ""
			reasonDetail := string(respBody)
			if len(reasonDetail) > 512 {
				reasonDetail = reasonDetail[:512]
			}
			c.ModelState.RecordObservation(callPlan.Model.ProviderModelID, lease.Key().Reveal(), targetURL, resp.StatusCode, reasonCode, reasonDetail)
		}
		if c.Deps.Observe != nil {
			c.Deps.Observe(model.Observation{
				Provider:         c.Policy.Provider,
				CanonicalModelID: callPlan.Model.ProviderModelID,
				AccountScopeHash: lease.Key().Reveal()[:12],
				State:            classificationStateFromStatus(resp.StatusCode),
				HTTPStatus:       resp.StatusCode,
				ReasonCode:       "",
				ReasonDetail:     string(respBody)[:min(512, len(respBody))],
				Endpoint:         targetURL,
			})
		}

		if resp.StatusCode == 429 {
			// Rate limited - retry. Use errclass.Classify to get proper Failure with body
			// for NVIDIA pool's detailed 429 classification (key vs model scope).
			classification := errclass.Classify(
				errclass.Provider(c.Policy.Provider),
				resp.StatusCode,
				resp.Header,
				respBody,
				callPlan.Model.ProviderModelID,
				time.Now(),
			)
			lease.Fail(classification)
			lease.Release()
			cancel()

			// Record metrics for NVIDIA
			retryAfter := classification.RetryAfter
			if c.Deps.Metrics != nil && c.Deps.Metrics.Profile() == metrics.ProfileNvidia {
				c.Deps.Metrics.SQL().RecordRateLimit(metrics.RateLimit{
					KeyLabel:    lease.Label(),
					Model:       callPlan.Model.ProviderModelID,
					RetryAfterS: int64(retryAfter),
					Scope:       "key", // Pool's failNvidia will classify as key/model and log appropriately
					ObservedRPM: nil,
				})
			}

			// Context recovery: observe 429 (not a context error, but track attempt)
			if ctxRecovery != nil {
				_, _ = ctxRecovery.Observe(bodyObj, resp.StatusCode, respBody)
			}

			attempt++
			continue
		}

		if resp.StatusCode >= 400 {
			// Error response
			classification := errclass.Classify(
				errclass.Provider(c.Policy.Provider),
				resp.StatusCode,
				resp.Header,
				respBody,
				callPlan.Model.ProviderModelID,
				time.Now(),
			)

			// Normalize error body per surface - pass the request path (surface)
			normStatus, normBody := c.Policy.ErrorBody(resp.StatusCode, respBody, r.Path)

			// R-DEAD3: track account-scoped 404 misses
			if classification.Class.State == "not_deployed_for_account" || classification.Class.State == "account_not_found" {
				miss404Count++
			}

			lease.Fail(classification)
			lease.Release()
			cancel()

			// Context recovery: observe error response
			var retryPayload *jsonedit.Obj
			if ctxRecovery != nil {
				retryPayload, _ = ctxRecovery.Observe(bodyObj, resp.StatusCode, respBody)
			}

			// ReturnEarly callback check
			if r.ReturnEarly != nil && r.ReturnEarly(resp.StatusCode, respBody) {
				// Merge context recovery headers if any
				var ctxHeaders map[string]string
				if ctxRecovery != nil {
					ctxHeaders = ctxRecovery.Headers()
				}
				hdr := FilterUpstreamResponseHeaders(resp.Header, ctxHeaders)
				return nil, &Reply{
					Status: normStatus,
					Header: hdr,
					Body:   normBody,
				}
			}

			retryable := classification.Class.Retryable()
			if attempt < maxAttempts-1 && retryable {
				// Retry backoff before next attempt
				backoff := c.Policy.RetryBackoff(attempt, 0)
				if backoff > 0 {
					select {
					case <-time.After(backoff):
					case <-attemptCtx.Done():
						return nil, &Reply{Status: 499, Header: http.Header{}, Body: []byte(`{"error":{"message":"client disconnected during backoff","type":"client_error"}}`)}
					case <-ctx.Done():
						return nil, &Reply{Status: 499, Header: http.Header{}, Body: []byte(`{"error":{"message":"request cancelled during backoff","type":"client_error"}}`)}
					}
				}

				// If context recovery has a retry payload, use it for next attempt
				if retryPayload != nil {
					bodyObj = retryPayload
					finalBody = bodyObj.Bytes()
				}
				attempt++
				continue
			}

			// R-DEAD3: if all attempts were account-scoped 404, synthesize clean 404
			if normStatus == 404 && upstreamTries > 0 && miss404Count == upstreamTries {
				var ctxHeaders map[string]string
				if ctxRecovery != nil {
					ctxHeaders = ctxRecovery.Headers()
				}
				hdr := FilterUpstreamResponseHeaders(http.Header{"x-wrapper-attempts": []string{fmt.Sprintf("%d", upstreamTries)}}, ctxHeaders)
				return nil, &Reply{
					Status: 404,
					Header: hdr,
					Body:   []byte(fmt.Sprintf(`{"error":{"message":"Model %s is not deployed on any configured account (%d distinct credentials just returned 404 Not Found in this request). It cannot be served by this endpoint — pick a model with available=true in /v1/models.","type":"not_found_error","code":"MODEL_NOT_DEPLOYED_ON_ANY_ACCOUNT"}}`, callPlan.Model.ProviderModelID, miss404Count)),
				}
			}

			var ctxHeaders map[string]string
			if ctxRecovery != nil {
				ctxHeaders = ctxRecovery.Headers()
			}
			hdr := FilterUpstreamResponseHeaders(resp.Header, ctxHeaders)
			return nil, &Reply{
				Status: normStatus,
				Header: hdr,
				Body:   normBody,
			}
		}

		// Success (2xx)
		if ctxRecovery != nil {
			_, _ = ctxRecovery.Observe(bodyObj, resp.StatusCode, respBody)
		}

		if r.Stream {
			// Streaming response: return Result with body open
			// Record metrics for stream start
			if c.Deps.Metrics != nil {
				// Metrics recorded at stream end in pump
			}

			// Adapt Result to pump.Source
			src := pump.Source{
				Body: resp.Body,
				Close: func() {
					resp.Body.Close()
					cancel()
					lease.Release()
				},
			}

			// Merge context recovery headers into response
			var ctxHeaders map[string]string
			if ctxRecovery != nil {
				ctxHeaders = ctxRecovery.Headers()
			}
			hdr := FilterUpstreamResponseHeaders(resp.Header, ctxHeaders)

			return &Result{
				Status:   resp.StatusCode,
				Header:   hdr,
				Body:     resp.Body,
				Attempts: attempt + 1,
				Lease:    lease,
				Cancel:   cancel,
				Ctx:      attemptCtx,
				Src:      src,
			}, nil
		}

		// Non-streaming: body already read
		cancel()
		lease.Release()

		// Record metrics
		if c.Deps.Metrics != nil {
			usage := extractUsage(respBody)
			c.Deps.Metrics.Record(metrics.Request{
				Method:           r.Method,
				Path:             r.Path,
				Model:            callPlan.Model.ProviderModelID,
				KeyLabel:         lease.Label(),
				Streaming:        false,
				Status:           resp.StatusCode,
				LatencyMs:        floatPtr(float64(time.Since(attemptStart).Milliseconds())),
				PromptTokens:     usage.Prompt,
				CompletionTokens: usage.Completion,
				CachedTokens:     usage.Cached,
				TotalTokens:      usage.Prompt + usage.Completion,
				RequestBytes:     int64(len(finalBody)),
				PacingMs:         totalWaitedMs,
				TtftMs:           0,
			})
		}

		// Merge context recovery headers into response
		var ctxHeaders map[string]string
		if ctxRecovery != nil {
			ctxHeaders = ctxRecovery.Headers()
		}
		hdr := FilterUpstreamResponseHeaders(resp.Header, ctxHeaders)

		return &Result{
			Status:   resp.StatusCode,
			Header:   hdr,
			Body:     io.NopCloser(bytes.NewReader(respBody)),
			Attempts: attempt + 1,
			Lease:    nil, // Already released
			Cancel:   nil,
			Ctx:      nil,
		}, nil
	}

	// Exhausted all attempts - include model_id per Python
	return nil, c.Policy.Exhausted(len(triedKeys), maxAttempts, callPlan.Model.ProviderModelID)
}

// resolveModel resolves the requested model through model.Local and returns a CallPlan.
func (c *Core) resolveModel(ctx context.Context, r *Request, bodyObj *jsonedit.Obj, originalModel string) (*model.CallPlan, *Reply) {
	if c.Deps.Model == nil {
		return nil, &Reply{Status: 500, Header: http.Header{}, Body: []byte(`{"error":{"message":"model registry not configured","type":"server_error"}}`)}
	}

	// Determine client surface from path
	clientSurface := "openai_chat"
	if strings.Contains(r.Path, "/v1/messages") {
		clientSurface = "anthropic_messages"
	} else if strings.Contains(r.Path, "/v1/responses") {
		clientSurface = "openai_responses"
	}

	// Get scope chain from context (if any)
	var scopeChain []model.Scope
	// Scope chain extraction not implemented for NVIDIA (callPlan uses empty scopeChain)

	callPlan, err := c.Deps.Model.CallPlan(r.Model, clientSurface, scopeChain)
	if err != nil {
		// Model resolution failed - return error directly without IdentityGuard
		// (IdentityGuard should only run on successful resolution)
		return nil, &Reply{Status: 400, Header: http.Header{}, Body: []byte(fmt.Sprintf(`{"error":{"message":"%s","type":"invalid_request_error"}}`, err.Error()))}
	}

	// Identity guard - compare against original requested model
	if c.Policy.IdentityGuard != nil {
		if guardErr := c.Policy.IdentityGuard(&callPlan, originalModel); guardErr != nil {
			return nil, guardErr
		}
	}

	// Update request model to the resolved provider model ID
	r.Model = callPlan.Model.ProviderModelID

	return &callPlan, nil
}

// classificationStateFromStatus maps HTTP status to model observation state.
func classificationStateFromStatus(status int) string {
	switch {
	case status == 429:
		return "key_rate_limited"
	case status == 401 || status == 403:
		return "account_forbidden"
	case status >= 500:
		return "transient_failure"
	case status == 404:
		return "not_deployed_for_account"
	case status == 408:
		return "network_timeout"
	default:
		return "other"
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// buildTargetURL constructs the upstream URL from the call plan.
func (c *Core) buildTargetURL(callPlan *model.CallPlan) string {
	if callPlan.BaseURL != "" && callPlan.Path != "" {
		base := strings.TrimSuffix(callPlan.BaseURL, "/")
		path := callPlan.Path
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		return base + path
	}
	return ""
}

// buildForwardHeaders builds the headers to forward upstream.
func (c *Core) buildForwardHeaders(clientHeader http.Header, body []byte, targetURL string, requestPath string) http.Header {
	if c.Policy.ForwardHeaders != nil {
		return c.Policy.ForwardHeaders(clientHeader, targetURL, requestPath)
	}

	// Default: use shared build_forward_headers logic
	return buildForwardHeaders(clientHeader, nil, targetURL, requestPath)
}

// extractUsage extracts token usage from response body.
func extractUsage(body []byte) struct{ Prompt, Completion, Cached int64 } {
	var usage struct{ Prompt, Completion, Cached int64 }
	if len(body) == 0 {
		return usage
	}
	obj, err := jsonedit.Parse(body)
	if err != nil {
		return usage
	}
	if u, ok := obj.Obj("usage"); ok {
		if p, ok := u.Get("prompt_tokens"); ok {
			usage.Prompt = parseInt64(p)
		}
		if c, ok := u.Get("completion_tokens"); ok {
			usage.Completion = parseInt64(c)
		}
		if c, ok := u.Get("cached_tokens"); ok {
			usage.Cached = parseInt64(c)
		}
	}
	return usage
}

func parseInt64(raw json.RawMessage) int64 {
	var v int64
	s := string(raw)
	s = strings.Trim(s, `"`)
	fmt.Sscanf(s, "%d", &v)
	return v
}

func floatPtr(f float64) *float64 {
	return &f
}

func isTimeout(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "timeout") || strings.Contains(err.Error(), "deadline exceeded"))
}

func parseRetryAfter(hdr string, now time.Time) int {
	if hdr == "" {
		return 65 // Python default
	}
	var secs int
	if _, err := fmt.Sscanf(hdr, "%d", &secs); err == nil {
		return secs
	}
	if t, err := http.ParseTime(hdr); err == nil {
		return int(math.Max(0, t.Sub(now).Seconds()))
	}
	return 65 // Python default
}
