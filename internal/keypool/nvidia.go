// Parity: nvidia-python/src/key_pool.py:207-440,631-670 | KEYPOOL-001, KEYPOOL-008, KEYPOOL-011, KEYPOOL-015, KEYPOOL-016, KEYPOOL-017, KEYPOOL-049, HOT-020
package keypool

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// recent429 is one _recent_429 record (label keyed, like the original).
type recent429 struct {
	ts       time.Time
	keyLabel string
	model    string
}

// NvidiaPool is the NVIDIA NIM key pool: soft-limit pacing with a FIFO
// admission queue, learned per-key-per-model saturation shed, 429 scope
// classification and cooldown on 429 only. Acquire returns the milliseconds
// spent waiting. One mutex guards everything and is never held across a wait.
type NvidiaPool struct {
	core
	set           NvidiaSettings
	admitInterval float64
	pacing        bool

	recent       []recent429
	modelTS      map[string][]time.Time // model -> timestamps
	modelTSByKey map[string][]time.Time // "label/model" -> timestamps
	modelLimit   map[string]int         // learned, per model
	keyModelLim  map[string]int         // learned, per "label/model"
	ticketSeq    int
	waiting      map[int]string // ticket -> model
	initErrors   []string

	// Model cache and metadata (for /health endpoint)
	modelCache      []string
	modelMetadata   map[string]map[string]interface{}
	onModelsRefresh func()

	// Metrics callbacks for Prometheus (set by ops.Mount when SQL metrics enabled)
	metricsAvgLatency24h func() int
	metricsExhaust24h    func() int
}

// NewNvidia builds an NVIDIA pool. initErrors are the boot scan notes (_init_errors).
func NewNvidia(cfg Config, set NvidiaSettings, keys []KeyDef, initErrors []string) *NvidiaPool {
	p := &NvidiaPool{
		set:           set,
		pacing:        true,
		modelTS:       map[string][]time.Time{},
		modelTSByKey:  map[string][]time.Time{},
		modelLimit:    map[string]int{},
		keyModelLim:   map[string]int{},
		waiting:       map[int]string{},
		initErrors:    append([]string(nil), initErrors...),
		modelCache:    []string{},
		modelMetadata: map[string]map[string]interface{}{},
	}
	p.core.cfg = cfg
	p.core.variant = variantNvidia
	p.core.failFn = p.failNvidia
	p.admitInterval = admitIntervalFor(set.QueueLimit)
	p.core.fill(keys)
	if len(keys) == 0 {
		cfg.log("warning", "[wrapper-nvidia] No NVIDIA_API_KEY* found in environment --- running in discovery-only mode. Inference requests will be rejected.")
	}
	cfg.log("info", fmt.Sprintf("[key_pool] Loaded %d key(s) | soft=%d hard=%d rpm", len(p.keys), set.SoftLimit, set.HardLimit))
	return p
}

func admitIntervalFor(queueLimit float64) float64 {
	if queueLimit > 0 {
		return 1.0 / queueLimit
	}
	return 0
}

// Limits is the optional update set of SyncLimits.
type Limits struct {
	Soft         *int
	Hard         *int
	QueueLimit   *float64
	MaxQueueSize *int
}

// SyncLimits applies changed limits (soft, hard, queue_limit, max_queue_size).
func (p *NvidiaPool) SyncLimits(l Limits) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if l.Soft != nil && *l.Soft != p.set.SoftLimit {
		p.cfg.log("info", fmt.Sprintf("[wrapper-nvidia] Soft limit synced: %d -> %d RPM", p.set.SoftLimit, *l.Soft))
		p.set.SoftLimit = *l.Soft
	}
	if l.Hard != nil && *l.Hard != p.set.HardLimit {
		p.cfg.log("info", fmt.Sprintf("[wrapper-nvidia] Hard limit synced: %d -> %d RPM", p.set.HardLimit, *l.Hard))
		p.set.HardLimit = *l.Hard
	}
	if l.QueueLimit != nil && *l.QueueLimit != p.set.QueueLimit {
		p.set.QueueLimit = *l.QueueLimit
		p.admitInterval = admitIntervalFor(*l.QueueLimit)
	}
	if l.MaxQueueSize != nil && *l.MaxQueueSize != p.set.MaxQueueSize {
		p.set.MaxQueueSize = *l.MaxQueueSize
	}
}

// Settings returns the current limits.
func (p *NvidiaPool) Settings() NvidiaSettings {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.set
}

// InitErrors returns the boot scan notes ("<name>: empty or too short, skipped").
func (p *NvidiaPool) InitErrors() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.initErrors...)
}

// ResetCounters zeroes the cumulative per-key counters and in_flight, and clears _recent_429.
func (p *NvidiaPool) ResetCounters() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.keys {
		e.totalRequests, e.total429s, e.totalKey429s, e.totalModel429s, e.totalRotations = 0, 0, 0, 0, 0
		e.inFlight = 0
	}
	p.recent = nil
	p.cfg.log("info", "[wrapper-nvidia] Per-key cumulative counters reset")
}

// ---- effective limits ------------------------------------------------------

func (p *NvidiaPool) effHard(e *entry) int {
	hard := p.set.HardLimit
	if hard == 0 {
		hard = 40
	}
	if e.detectedLimit != 0 && e.detectedLimit < hard {
		return e.detectedLimit
	}
	return hard
}

func (p *NvidiaPool) effSoft(e *entry) int {
	hard := p.effHard(e)
	soft := p.set.SoftLimit
	if soft == 0 {
		soft = 30
	}
	if hard-1 < soft {
		soft = hard - 1
	}
	if soft < 1 {
		soft = 1
	}
	return soft
}

// ---- per-model rate tracking ----------------------------------------------

func trimWindow(ts []time.Time, now time.Time, window time.Duration) []time.Time {
	out := ts[:0]
	for _, t := range ts {
		if now.Sub(t) < window {
			out = append(out, t)
		}
	}
	return out
}

func (p *NvidiaPool) recordModel(model, label string, now time.Time) {
	if model == "" {
		return
	}
	if label != "" {
		k := label + "/" + model
		p.modelTSByKey[k] = append(trimWindow(p.modelTSByKey[k], now, time.Minute), now)
	}
	p.modelTS[model] = append(trimWindow(p.modelTS[model], now, time.Minute), now)
}

func (p *NvidiaPool) modelRPM(model string, now time.Time) int {
	if model == "" {
		return 0
	}
	p.modelTS[model] = trimWindow(p.modelTS[model], now, time.Minute)
	return len(p.modelTS[model])
}

func (p *NvidiaPool) keyModelRPM(label, model string, now time.Time) int {
	if label == "" || model == "" {
		return 0
	}
	k := label + "/" + model
	p.modelTSByKey[k] = trimWindow(p.modelTSByKey[k], now, time.Minute)
	return len(p.modelTSByKey[k])
}

func (p *NvidiaPool) noteModel429(model string, observedRPM int, label string) {
	if model == "" {
		return
	}
	val := observedRPM
	if val < 1 {
		val = 1
	}
	if label != "" {
		k := label + "/" + model
		if cur, ok := p.keyModelLim[k]; ok && cur != 0 {
			if val < cur {
				p.keyModelLim[k] = val
			}
		} else {
			p.keyModelLim[k] = val
		}
	}
	if cur, ok := p.modelLimit[model]; ok && cur != 0 {
		if val < cur {
			p.modelLimit[model] = val
		}
	} else {
		p.modelLimit[model] = val
	}
}

// keyModelSaturated: a learned per-key-per-model limit exists and the key's
// 60 s model traffic reached max(1, int(limit*0.9)).
func (p *NvidiaPool) keyModelSaturated(label, model string, now time.Time) bool {
	kml, ok := p.keyModelLim[label+"/"+model]
	if !ok {
		return false
	}
	factor := 0.9
	thr := int(float64(kml) * factor)
	if thr < 1 {
		thr = 1
	}
	return p.keyModelRPM(label, model, now) >= thr
}

// PruneStaleEntries drops expired traffic windows and learned limits that saw
// no traffic (run after every model refresh). Learned keys split on the FIRST
// '/' only because model ids contain '/'.
func (p *NvidiaPool) PruneStaleEntries() {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	for m := range p.modelTS {
		p.modelTS[m] = trimWindow(p.modelTS[m], now, time.Minute)
		if len(p.modelTS[m]) == 0 {
			delete(p.modelTS, m)
		}
	}
	for k := range p.modelTSByKey {
		p.modelTSByKey[k] = trimWindow(p.modelTSByKey[k], now, time.Minute)
		if len(p.modelTSByKey[k]) == 0 {
			delete(p.modelTSByKey, k)
		}
	}
	p.recent = p.trimRecent(now, 60)
	for m := range p.modelLimit {
		live := 0
		for _, t := range p.modelTS[m] {
			if now.Sub(t) < 600*time.Second {
				live++
			}
		}
		if live == 0 {
			delete(p.modelLimit, m)
		}
	}
	for km := range p.keyModelLim {
		i := strings.IndexByte(km, '/')
		if i < 0 {
			delete(p.keyModelLim, km)
			continue
		}
		live := 0
		for _, t := range p.modelTSByKey[km[:i]+"/"+km[i+1:]] {
			if now.Sub(t) < 600*time.Second {
				live++
			}
		}
		if live == 0 {
			delete(p.keyModelLim, km)
		}
	}
}

func (p *NvidiaPool) trimRecent(now time.Time, windowSec int) []recent429 {
	out := p.recent[:0]
	for _, r := range p.recent {
		if now.Sub(r.ts) < time.Duration(windowSec)*time.Second {
			out = append(out, r)
		}
	}
	return out
}

// LearnedLimits returns copies of the learned model and key-model limits.
func (p *NvidiaPool) LearnedLimits() (model map[string]int, keyModel map[string]int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	model = make(map[string]int, len(p.modelLimit))
	for k, v := range p.modelLimit {
		model[k] = v
	}
	keyModel = make(map[string]int, len(p.keyModelLim))
	for k, v := range p.keyModelLim {
		keyModel[k] = v
	}
	return
}

// pickKey: least effective load; ties broken by (index - rr) mod n; the
// round-robin index advances to chosen+1 (KEYPOOL-011).
func (p *NvidiaPool) pickKey(ready []*entry, now time.Time) *entry {
	minLoad := ready[0].effectiveLoad(now)
	for _, e := range ready[1:] {
		if l := e.effectiveLoad(now); l < minLoad {
			minLoad = l
		}
	}
	var cands []*entry
	for _, e := range ready {
		if e.effectiveLoad(now) == minLoad {
			cands = append(cands, e)
		}
	}
	if len(cands) == 1 {
		return cands[0]
	}
	n := len(p.keys)
	idxOf := func(e *entry) int {
		for i, k := range p.keys {
			if k == e {
				return i
			}
		}
		return -1
	}
	dist := func(e *entry) int {
		i := idxOf(e)
		if i == -1 {
			return n
		}
		return pyMod(i-p.rr+n, n)
	}
	best := cands[0]
	bd := dist(best)
	for _, e := range cands[1:] {
		if d := dist(e); d < bd {
			best, bd = e, d
		}
	}
	if ci := idxOf(best); ci != -1 {
		p.rr = (ci + 1) % n
	} else {
		p.rr = 0
	}
	return best
}

func pyMod(a, n int) int {
	m := a % n
	if m < 0 {
		m += n
	}
	return m
}

// PeekKey returns an unreserved credential for model discovery: the first
// non-blocked key with in_flight < 5, else the first non-blocked, else the first key.
func (p *NvidiaPool) PeekKey() (key Secret, label string, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	for _, e := range p.keys {
		if !e.isHardBlocked(now) && e.inFlight < 5 {
			return Secret(e.apiKey), e.label, true
		}
	}
	for _, e := range p.keys {
		if !e.isHardBlocked(now) {
			return Secret(e.apiKey), e.label, true
		}
	}
	if len(p.keys) > 0 {
		return Secret(p.keys[0].apiKey), p.keys[0].label, true
	}
	return "", "", false
}

// Format renders the pool without any key material.
func (p *NvidiaPool) Format(f fmt.State, verb rune) {
	if p == nil {
		_, _ = io.WriteString(f, "<nil>")
		return
	}
	_, _ = io.WriteString(f, fmt.Sprintf("keypool.NvidiaPool{keys:%d}", p.TotalKeys()))
}
