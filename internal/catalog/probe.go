// Parity: common/model/context_probe.py:23-357 | MODEL-057, RESPONSES-040, RESPONSES-034
package catalog

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smahud/wrappers-go/internal/jsonedit"
	"github.com/smahud/wrappers-go/internal/model"
)

// Outcome statuses of one probe request.
const (
	StatusAccepted = "accepted"
	StatusRejected = "rejected"
	StatusDead     = "dead"
	StatusError    = "error"
	StatusSkipped  = "skipped"
)

// Probe results (ProbeResult.outcome).
const (
	ResultRejectedExact      = "rejected_exact"
	ResultRejected           = "rejected"
	ResultDead               = "dead"
	ResultTimeout            = "timeout"
	ResultAdvertisedVerified = "advertised_verified"
	ResultAcceptedFloor      = "accepted_floor"
	ResultInconclusive       = "inconclusive"
)

// DefaultLadder is the default probe ladder in tokens.
var DefaultLadder = []int64{4096, 32768, 131072, 262144, 524288, 1048576}

// Evidence is the parsed content of a context rejection (parse_context_error): zero means absent.
type Evidence struct {
	ContextWindow   int64
	InputTokens     int64
	MaxOutputTokens int64
}

// Outcome is the answer of one probe request (ProbeOutcome). PromptTokens is the usage.prompt_tokens of an
// accepted response (0 when absent).
type Outcome struct {
	Status       string
	HTTPStatus   int
	PromptTokens int64
	Evidence     *Evidence
	Detail       string
}

// ProbeFn sends one probe payload through the wrapper's own request path (so key rotation, cooldowns, Retry-After
// and model-scoped 403 carve-outs apply) and reports the outcome. It must honour ctx (the per-request timeout).
// payload is {"model", "messages", "max_tokens": 16, "stream": false}.
type ProbeFn func(ctx context.Context, payload *jsonedit.Obj) Outcome

// RejectionParser is parse_context_error: it turns an HTTP 400/413/422 body into context evidence (nil when the
// body is not a context-length rejection).
type RejectionParser func(httpStatus int, body string) *Evidence

// ProbeStore is the persistence of the probe; *modelstore.StateStore implements it.
type ProbeStore interface {
	ContextObservations(modelID string) ([]model.ContextObservation, error)
	RecordContextLimit(modelID, credential, endpoint string, limits model.ContextLimits, ttlSec int64) error
}

// ProbeConfig holds the CONTEXT_PROBE_* tunables, with the original defaults and floors applied.
type ProbeConfig struct {
	TTLSec             int64   // CONTEXT_PROBE_TTL_SEC 21600 (>= 600)
	MaxPerCycle        int64   // CONTEXT_PROBE_MAX_PER_CYCLE 16 (>= 1)
	CycleSec           int64   // CONTEXT_PROBE_CYCLE_SEC 240 (>= 30)
	GapSec             int64   // CONTEXT_PROBE_GAP_SEC 3 (>= 0)
	TimeoutSec         int64   // CONTEXT_PROBE_TIMEOUT_SEC 240 (>= 10)
	Ladder             []int64 // CONTEXT_PROBE_LADDER
	FailureBackoffSec  int64   // CONTEXT_PROBE_FAILURE_BACKOFF_SEC 3600 (>= 60)
	DeadBackoffSec     int64   // CONTEXT_PROBE_DEAD_BACKOFF_SEC 86400 (>= 3600)
	DrainIntervalSec   int64   // CONTEXT_PROBE_DRAIN_INTERVAL_SEC 300 (>= 30)
	InitialCharsPerTok float64 // 4.0
}

// ProbeEnabled is the CONTEXT_PROBE_ENABLED flag: truthy set 1/true/yes/on, default on when unset. A set but
// falsy value (including the empty string) disables the probe, matching Python's _env_flag.
func ProbeEnabled(env func(string) string) bool {
	if env == nil {
		return true
	}
	v := env("CONTEXT_PROBE_ENABLED")
	// Python's _env_flag: os.environ.get(name, '1') returns "" for set-but-empty (falsy), "1" for unset.
	// An empty value means disabled, like any other falsy value.
	if v == "" {
		return false
	}
	switch strings.ToLower(model.PyStrip(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// ProbeEnabledLookup is ProbeEnabled for an environment that can tell "unset" from "set but empty": os.environ.get
// (name, '1') yields "" for a set-but-empty variable, which is falsy, so only an unset variable defaults to on.
// This matches ProbeEnabled behavior: empty string is falsy (disabled).
func ProbeEnabledLookup(lookup func(name string) (string, bool)) bool {
	if lookup == nil {
		return true
	}
	v, ok := lookup("CONTEXT_PROBE_ENABLED")
	if !ok {
		return true
	}
	if v == "" {
		return false
	}
	switch strings.ToLower(model.PyStrip(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// envInt is _env_int: max(lo, int(value)); a value that does not parse (or is empty) yields the default unchanged.
func envInt(env func(string) string, name string, def, lo int64) int64 {
	if env == nil {
		return def
	}
	v := model.PyStrip(env(name))
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return def
	}
	if n < lo {
		return lo
	}
	return n
}

// ParseLadder is _parse_ladder: comma separated positive integers in (0, 16_000_000], sorted and unique; an empty
// or entirely invalid value falls back to the default ladder.
func ParseLadder(raw string) []int64 {
	set := map[int64]struct{}{}
	for _, part := range strings.Split(raw, ",") {
		part = model.PyStrip(part)
		if part == "" {
			continue
		}
		ok := true
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil || n <= 0 || n > 16000000 {
			continue
		}
		set[n] = struct{}{}
	}
	if len(set) == 0 {
		return append([]int64(nil), DefaultLadder...)
	}
	out := make([]int64, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ProbeConfigFromEnv reads the CONTEXT_PROBE_* variables through env.
func ProbeConfigFromEnv(env func(string) string) ProbeConfig {
	ladder := ""
	if env != nil {
		ladder = env("CONTEXT_PROBE_LADDER")
	}
	return ProbeConfig{
		TTLSec:             envInt(env, "CONTEXT_PROBE_TTL_SEC", 21600, 600),
		MaxPerCycle:        envInt(env, "CONTEXT_PROBE_MAX_PER_CYCLE", 16, 1),
		CycleSec:           envInt(env, "CONTEXT_PROBE_CYCLE_SEC", 240, 30),
		GapSec:             envInt(env, "CONTEXT_PROBE_GAP_SEC", 3, 0),
		TimeoutSec:         envInt(env, "CONTEXT_PROBE_TIMEOUT_SEC", 240, 10),
		Ladder:             ParseLadder(ladder),
		FailureBackoffSec:  envInt(env, "CONTEXT_PROBE_FAILURE_BACKOFF_SEC", 3600, 60),
		DeadBackoffSec:     envInt(env, "CONTEXT_PROBE_DEAD_BACKOFF_SEC", 86400, 3600),
		DrainIntervalSec:   envInt(env, "CONTEXT_PROBE_DRAIN_INTERVAL_SEC", 300, 30),
		InitialCharsPerTok: 4.0,
	}
}

// probeFiller is the deterministic padding text: one token-ish per ~4 characters of stable ASCII words.
const probeFiller = "context verification probe filler text measuring maximum accepted prompt length with stable words "

// BuildProbeContent is the content of build_probe_messages: deterministic padding of
// max(64, int(targetTokens * charsPerToken)) characters (the trailing space of the last filler repetition is
// stripped, exactly like filler.strip()[:chars]).
func BuildProbeContent(targetTokens int64, charsPerToken float64) string {
	chars := int(float64(targetTokens) * charsPerToken)
	if chars < 64 {
		chars = 64
	}
	reps := chars/len(probeFiller) + 1
	filler := strings.Repeat(probeFiller, reps)[:chars]
	filler = strings.TrimSpace(filler)
	if len(filler) > chars {
		filler = filler[:chars]
	}
	return filler
}

// BuildProbePayload is the probe request body: {"model", "messages": [one user message of padding],
// "max_tokens": 16, "stream": false}.
func BuildProbePayload(modelID string, content string) *jsonedit.Obj {
	msg := jsonedit.NewObj()
	_ = msg.Set("role", "user")
	_ = msg.Set("content", content)
	p := jsonedit.NewObj()
	_ = p.Set("model", modelID)
	_ = p.Set("messages", []interface{}{msg})
	_ = p.Set("max_tokens", 16)
	_ = p.Set("stream", false)
	return p
}

// ProbeResult is the verdict of the ladder for one model.
type ProbeResult struct {
	ModelID         string
	VerifiedFloor   int64
	ContextWindow   int64
	MaxOutputTokens int64
	RungsAccepted   []int64
	Outcome         string
	CheckedAt       float64
}

// ProbeOptions configures NewProbe.
type ProbeOptions struct {
	// Busy reports live traffic (key-pool waiters): the probe never competes with it. May be nil.
	Busy func() bool
	// Credential is the credential-scope source of the recorded evidence (default: the provider name, never a key).
	Credential string
	// Endpoint is the upstream chat URL the evidence is scoped to.
	Endpoint string
	// Parser is parse_context_error for ParseRejection (optional).
	Parser RejectionParser
	// EnvLookup supplies CONTEXT_PROBE_ENABLED at every notify (the flag is read live, like os.environ.get in the
	// original). It must distinguish unset (returns ok=false) from set-but-empty (returns v="", ok=true), because
	// an empty value is falsy (disabled) while unset defaults to on.
	EnvLookup func(name string) (string, bool)
	// Now is the wall clock; Sleep waits for d or ctx (false when ctx ended). Tests inject both.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) bool
	// Logf receives diagnostics (model ids and counts only).
	Logf func(format string, args ...interface{})
}

type queued struct {
	id         string
	advertised int64
}

// Probe is ContextProbeService: a per-wrapper background context verifier. After each catalog refresh the wrapper
// calls NotifyCatalog; models whose context evidence is not fresh are probed one at a time, never while live
// traffic is waiting. An accepted rung proves a FLOOR (stored as input_tokens, never as context_window); only a
// parsed rejection may prove an exact window. It is disabled with CONTEXT_PROBE_ENABLED=0 and spends upstream
// credits only when started (Run), so wrappers start it only when the operator enabled it.
type Probe struct {
	provider string
	store    ProbeStore
	fn       ProbeFn
	cfg      ProbeConfig
	opts     ProbeOptions
	now      func() time.Time
	sleep    func(ctx context.Context, d time.Duration) bool
	logf     func(format string, args ...interface{})

	wake chan struct{}

	mu          sync.Mutex
	queue       []queued
	queuedSet   map[string]struct{}
	skipUntil   map[string]float64
	inflight    bool
	cpt         float64
	lastOutcome string
}

// NewProbe builds the service for provider.
func NewProbe(provider string, store ProbeStore, fn ProbeFn, cfg ProbeConfig, opts ProbeOptions) *Probe {
	if cfg.InitialCharsPerTok <= 0 {
		cfg.InitialCharsPerTok = 4.0
	}
	if len(cfg.Ladder) == 0 {
		cfg.Ladder = append([]int64(nil), DefaultLadder...)
	}
	p := &Probe{provider: provider, store: store, fn: fn, cfg: cfg, opts: opts, now: opts.Now, sleep: opts.Sleep, logf: opts.Logf,
		wake: make(chan struct{}, 1), queuedSet: map[string]struct{}{}, skipUntil: map[string]float64{}, cpt: cfg.InitialCharsPerTok}
	if p.now == nil {
		p.now = time.Now
	}
	if p.sleep == nil {
		p.sleep = sleepCtx
	}
	if p.logf == nil {
		p.logf = func(string, ...interface{}) {}
	}
	if p.opts.Credential == "" {
		p.opts.Credential = provider
	}
	return p
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (p *Probe) nowSec() float64 { return model.NowSec(p.now()) }

// Config is the effective configuration.
func (p *Probe) Config() ProbeConfig { return p.cfg }

// QueueLen is the number of queued models.
func (p *Probe) QueueLen() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queue)
}

// NotifyCatalog enqueues the models of a refreshed catalog that need context verification: every object entry
// with an id that has no unexpired observation carrying context_window or input_tokens, is not inside its skip
// window and is not already queued; the queue entry carries the advertised context_window (0 when unknown). It
// returns how many were added and wakes the drain loop. With CONTEXT_PROBE_ENABLED falsy it does nothing.
func (p *Probe) NotifyCatalog(entries []*jsonedit.Obj) int {
	if !ProbeEnabledLookup(p.opts.EnvLookup) {
		return 0
	}
	added := 0
	for _, e := range entries {
		if e == nil {
			continue
		}
		id := ""
		if raw, ok := e.Get("id"); ok && model.PyTruthy(raw) {
			id = model.PyStrip(model.PyStr(raw))
		}
		if id == "" {
			continue
		}
		var advertised int64
		if cm, ok := e.Obj("context_metadata"); ok {
			if raw, ok := cm.Get("context_window"); ok {
				if n, ok := model.PositiveInt(raw); ok {
					advertised = n
				}
			}
		}
		if p.probeFresh(id) {
			continue
		}
		p.mu.Lock()
		skip := p.nowSec() < p.skipUntil[id]
		_, dup := p.queuedSet[id]
		if !skip && !dup {
			p.queuedSet[id] = struct{}{}
			p.queue = append(p.queue, queued{id, advertised})
			added++
		}
		p.mu.Unlock()
	}
	if added > 0 {
		p.logf("[context-probe:%s] queued %d model(s) for background context verification (queue=%d)", p.provider, added, p.QueueLen())
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
	return added
}

// probeFresh is _probe_fresh: an unexpired observation with context_window or input_tokens means the model was
// verified recently. A store error counts as "not fresh".
func (p *Probe) probeFresh(id string) bool {
	obs, err := p.store.ContextObservations(id)
	if err != nil {
		return false
	}
	now := p.nowSec()
	for _, o := range obs {
		if (o.Limits.ContextWindow > 0 || o.Limits.InputTokens > 0) && o.ExpiresAt > now {
			return true
		}
	}
	return false
}

// ParseRejection parses a probe rejection body through the configured parser (nil when none is configured or the
// body is not a context rejection).
func (p *Probe) ParseRejection(httpStatus int, body string) *Evidence {
	if p.opts.Parser == nil {
		return nil
	}
	return p.opts.Parser(httpStatus, body)
}

// Run is the supervised background drain loop: it waits for NotifyCatalog, then drains the queue in cycles of at
// most MaxPerCycle models / CycleSec seconds, sleeping DrainIntervalSec between cycles while models remain. It
// returns when ctx ends and never panics the wrapper.
func (p *Probe) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		}
		p.drain(ctx)
		if ctx.Err() != nil {
			return
		}
	}
}

// Drain runs the persistent drain once (until the queue is empty or ctx ends); exposed for tests and for callers
// that own their scheduling.
func (p *Probe) Drain(ctx context.Context) { p.drain(ctx) }

func (p *Probe) drain(ctx context.Context) {
	p.mu.Lock()
	if p.inflight {
		p.mu.Unlock()
		return
	}
	p.inflight = true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.inflight = false
		p.mu.Unlock()
	}()
	defer func() {
		if r := recover(); r != nil { // never take the wrapper down
			p.logf("[context-probe:%s] drain error: panic", p.provider)
		}
	}()
	for p.QueueLen() > 0 {
		p.runCycle(ctx)
		if ctx.Err() != nil {
			return
		}
		if p.QueueLen() > 0 {
			if !p.sleep(ctx, time.Duration(p.cfg.DrainIntervalSec)*time.Second) {
				return
			}
		}
	}
}

func (p *Probe) pop() (queued, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.queue) == 0 {
		return queued{}, false
	}
	q := p.queue[0]
	p.queue = p.queue[1:]
	delete(p.queuedSet, q.id)
	return q, true
}

// runCycle is _run: probe up to MaxPerCycle models within CycleSec seconds; it returns early while live traffic
// is waiting.
func (p *Probe) runCycle(ctx context.Context) {
	started := p.now()
	probed := int64(0)
	for p.QueueLen() > 0 && probed < p.cfg.MaxPerCycle && p.now().Sub(started) < time.Duration(p.cfg.CycleSec)*time.Second {
		if ctx.Err() != nil {
			return
		}
		if p.opts.Busy != nil && p.opts.Busy() {
			return // never compete with live traffic
		}
		q, ok := p.pop()
		if !ok {
			break
		}
		result, cancelled := p.probeModel(ctx, q.id, q.advertised)
		if cancelled {
			return
		}
		probed++
		p.mu.Lock()
		last := p.lastOutcome
		p.mu.Unlock()
		switch {
		case result != nil:
			p.record(q.id, result)
			p.mu.Lock()
			delete(p.skipUntil, q.id)
			p.mu.Unlock()
		case last == ResultDead:
			// 404/410: terminally unavailable upstream: retry rarely.
			p.mu.Lock()
			p.skipUntil[q.id] = p.nowSec() + float64(p.cfg.DeadBackoffSec)
			p.mu.Unlock()
		default:
			// inconclusive (error/timeout/gated): negative backoff so unavailable models do not burn a request every
			// cycle.
			p.mu.Lock()
			p.skipUntil[q.id] = p.nowSec() + float64(p.cfg.FailureBackoffSec)
			p.mu.Unlock()
		}
		if p.cfg.GapSec > 0 && p.QueueLen() > 0 && probed < p.cfg.MaxPerCycle {
			if !p.sleep(ctx, time.Duration(p.cfg.GapSec)*time.Second) {
				return
			}
		}
	}
	p.logf("[context-probe:%s] drain cycle: probed=%d remaining=%d", p.provider, probed, p.QueueLen())
}

// SkipUntil reports the epoch second before which a model is not re-enqueued (0 when none).
func (p *Probe) SkipUntil(id string) float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.skipUntil[id]
}

// ProbeModel runs the ladder for one model (exposed for tests): ascending token targets until a rejection or the
// ladder top. With an advertised window the ladder starts at the highest rung at or below it (one accepted request
// verifies the advertised capacity as a floor) and keeps climbing to find the ceiling; an unknown window climbs the
// full ladder. A non-context error aborts without guessing. The result is nil when neither a floor nor an exact
// window was learned.
func (p *Probe) ProbeModel(ctx context.Context, modelID string, advertised int64) *ProbeResult {
	r, _ := p.probeModel(ctx, modelID, advertised)
	return r
}

func (p *Probe) probeModel(ctx context.Context, modelID string, advertised int64) (res *ProbeResult, cancelled bool) {
	result := &ProbeResult{ModelID: modelID, Outcome: "not_probed", CheckedAt: p.nowSec()}
	p.mu.Lock()
	ratio := p.cpt
	p.mu.Unlock()
	rungs := p.cfg.Ladder
	verifyMode := false
	start := 0
	if advertised > 0 {
		idx := -1
		for i, r := range rungs {
			if r <= advertised {
				idx = i
			}
		}
		if idx >= 0 {
			start = idx
			verifyMode = true
		}
	}
	var accepted int64
loop:
	for i := start; i < len(rungs); i++ {
		content := BuildProbeContent(rungs[i], ratio)
		payload := BuildProbePayload(modelID, content)
		tctx, cancel := context.WithTimeout(ctx, time.Duration(p.cfg.TimeoutSec)*time.Second)
		out := p.fn(tctx, payload)
		timedOut := tctx.Err() == context.DeadlineExceeded
		cancel()
		if ctx.Err() != nil {
			return nil, true
		}
		if timedOut {
			result.Outcome = ResultTimeout
			break
		}
		switch out.Status {
		case StatusAccepted:
			accepted = 0
			if out.PromptTokens > 0 {
				accepted = out.PromptTokens
				// self-calibration for the next rung
				ratio = float64(len(content)) / float64(accepted)
				p.mu.Lock()
				p.cpt = ratio
				p.mu.Unlock()
				result.RungsAccepted = append(result.RungsAccepted, accepted)
			}
			// after accepting the advertised rung keep climbing to find the true ceiling
			continue
		case StatusRejected:
			if ev := out.Evidence; ev != nil {
				if ev.ContextWindow > 0 {
					result.ContextWindow = ev.ContextWindow
				}
				if ev.MaxOutputTokens > 0 {
					result.MaxOutputTokens = ev.MaxOutputTokens
				}
			}
			if result.ContextWindow > 0 {
				result.Outcome = ResultRejectedExact
			} else {
				result.Outcome = ResultRejected
			}
			break loop
		case StatusDead:
			result.Outcome = ResultDead
			break loop
		default:
			// error / skipped: abort, do not guess.
			result.Outcome = out.Status
			break loop
		}
	}
	result.VerifiedFloor = accepted
	if result.Outcome == "not_probed" {
		switch {
		case verifyMode && accepted > 0:
			result.Outcome = ResultAdvertisedVerified
		case accepted > 0:
			result.Outcome = ResultAcceptedFloor
		default:
			result.Outcome = ResultInconclusive
		}
	}
	p.mu.Lock()
	p.lastOutcome = result.Outcome
	p.mu.Unlock()
	if result.VerifiedFloor > 0 || result.ContextWindow > 0 {
		return result, false
	}
	return nil, false
}

// record stores the evidence of a result: an exact window as context_window; a floor only as input_tokens (never as
// context_window); max_output_tokens when known. The row expires after CONTEXT_PROBE_TTL_SEC.
func (p *Probe) record(modelID string, r *ProbeResult) {
	var lim model.ContextLimits
	if r.ContextWindow > 0 {
		lim.ContextWindow = r.ContextWindow
	}
	if r.VerifiedFloor > 0 && r.ContextWindow == 0 {
		lim.InputTokens = r.VerifiedFloor
	}
	if r.MaxOutputTokens > 0 {
		lim.MaxOutputTokens = r.MaxOutputTokens
	}
	if lim == (model.ContextLimits{}) {
		return
	}
	if err := p.store.RecordContextLimit(modelID, p.opts.Credential, p.opts.Endpoint, lim, p.cfg.TTLSec); err != nil {
		p.logf("[context-probe:%s] store failed for %s", p.provider, modelID)
		return
	}
	p.logf("[context-probe:%s] %s recorded floor=%d window=%d", p.provider, modelID, r.VerifiedFloor, r.ContextWindow)
}
