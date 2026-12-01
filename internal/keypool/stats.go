// Parity: nvidia-python/src/key_pool.py:176-204,801-860; openrouter/src/key_pool.py:117-137,319-344; nous/src/main.py:132-217,411-418 | KEYPOOL-032, KEYPOOL-036, HOT-018, CONTRACT-015
package keypool

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// Num is a JSON number that renders the way Python's json.dumps renders the
// value the original computed: an int where the original produced an int
// (max(0, ...) returning the literal 0) and a float repr ("12.0") otherwise.
type Num struct {
	V     float64
	IsInt bool
}

// MarshalJSON implements json.Marshaler.
func (n Num) MarshalJSON() ([]byte, error) {
	if n.IsInt {
		return []byte(strconv.FormatInt(int64(n.V), 10)), nil
	}
	return []byte(pyFloat(n.V)), nil
}

func pyFloat(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e16 {
		return strconv.FormatFloat(v, 'f', 1, 64)
	}
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// round1 is Python round(x, 1) (correctly rounded, half to even on the exact value).
func round1(x float64) float64 { return roundN(x, 1) }

func roundN(x float64, n int) float64 {
	f, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', n, 64), 64)
	return f
}

// roundTenths is the NVIDIA round(x*10)/10 used for model_blocks and retry_s.
func roundTenths(x float64) float64 { return math.RoundToEven(x*10) / 10 }

// NvidiaKeyStats is the per-key stats shape of NVIDIA all_stats() ("live_keys").
// It carries the label and the 6-character prefix only, never key material.
type NvidiaKeyStats struct {
	Label                string         `json:"label"`
	KeyPrefix            string         `json:"key_prefix"`
	CurrentRPM           int            `json:"current_rpm"`
	InFlight             int            `json:"in_flight"`
	EffectiveLoad        int            `json:"effective_load"`
	ConfiguredSoft       int            `json:"configured_soft"`
	ConfiguredHard       int            `json:"configured_hard"`
	EffectiveSoft        int            `json:"effective_soft"`
	EffectiveHard        int            `json:"effective_hard"`
	DetectedLimit        *int           `json:"detected_limit"`
	UtilizationPct       Num            `json:"utilization_pct"`
	HardBlocked          bool           `json:"hard_blocked"`
	HardBlockedRemaining Num            `json:"hard_blocked_remaining_s"`
	ModelBlocks          map[string]Num `json:"model_blocks"`
	TotalRequests        int            `json:"total_requests"`
	Total429s            int            `json:"total_429s"`
	TotalKey429s         int            `json:"total_key_429s"`
	TotalModel429s       int            `json:"total_model_429s"`
	TotalRotations       int            `json:"total_rotations_caused"`
	LastUsedAgo          *Num           `json:"last_used_ago_s"`
	LastAdmitAgo         *Num           `json:"last_admit_ago_s"`
}

func (p *NvidiaPool) statsLocked(e *entry, now time.Time) NvidiaKeyStats {
	rpm := e.currentRPM(now)
	effHard := p.effHard(e)
	s := NvidiaKeyStats{
		Label:          e.label,
		KeyPrefix:      Secret(e.apiKey).Prefix(),
		CurrentRPM:     rpm,
		InFlight:       e.inFlight,
		EffectiveLoad:  rpm + e.inFlight,
		ConfiguredSoft: p.set.SoftLimit,
		ConfiguredHard: p.set.HardLimit,
		EffectiveSoft:  p.effSoft(e),
		EffectiveHard:  effHard,
		HardBlocked:    e.isHardBlocked(now),
		ModelBlocks:    map[string]Num{},
		TotalRequests:  e.totalRequests,
		Total429s:      e.total429s,
		TotalKey429s:   e.totalKey429s,
		TotalModel429s: e.totalModel429s,
		TotalRotations: e.totalRotations,
	}
	if e.detectedLimit != 0 {
		d := e.detectedLimit
		s.DetectedLimit = &d
	}
	if effHard != 0 {
		s.UtilizationPct = Num{V: round1(float64(rpm) / float64(effHard) * 100)}
	} else {
		s.UtilizationPct = Num{V: 0, IsInt: true}
	}
	rem := e.hardBlockedUntil.Sub(now).Seconds()
	if e.hardBlockedUntil.IsZero() || rem <= 0 {
		s.HardBlockedRemaining = Num{V: 0, IsInt: true}
	} else {
		s.HardBlockedRemaining = Num{V: round1(rem)}
	}
	for m, until := range e.modelBlocks {
		if rem := until.Sub(now).Seconds(); rem > 0 {
			s.ModelBlocks[m] = Num{V: roundTenths(rem)}
		}
	}
	if !e.lastUsed.IsZero() {
		v := Num{V: round1(now.Sub(e.lastUsed).Seconds())}
		s.LastUsedAgo = &v
	}
	if !e.lastAdmit.IsZero() {
		v := Num{V: roundN(now.Sub(e.lastAdmit).Seconds(), 2)}
		s.LastAdmitAgo = &v
	}
	return s
}

// Stats is all_stats(): one entry per live key, in pool order.
func (p *NvidiaPool) Stats() []NvidiaKeyStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	out := make([]NvidiaKeyStats, 0, len(p.keys))
	for _, e := range p.keys {
		out = append(out, p.statsLocked(e, now))
	}
	return out
}

// NvidiaKeyDetails is key_details(): the /metrics/keys "live" view.
type NvidiaKeyDetails struct {
	Label         string  `json:"label"`
	SoftRPM       int     `json:"soft_rpm"`
	HardRPM       int     `json:"hard_rpm"`
	SoftUsed      int     `json:"soft_used"`
	HardUsed      int     `json:"hard_used"`
	SoftAvailable bool    `json:"soft_available"`
	HardAvailable bool    `json:"hard_available"`
	Ready         bool    `json:"ready"`
	PacingReady   bool    `json:"pacing_ready"`
	CooldownUntil *string `json:"cooldown_until"`
	Exhaustions   int     `json:"exhaustions"`
	TotalRequests int     `json:"total_requests"`
}

// KeyDetails mirrors key_details().
func (p *NvidiaPool) KeyDetails() []NvidiaKeyDetails {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	out := make([]NvidiaKeyDetails, 0, len(p.keys))
	for _, e := range p.keys {
		d := NvidiaKeyDetails{
			Label:         e.label,
			SoftRPM:       e.softRPM,
			HardRPM:       e.hardRPM,
			SoftUsed:      e.currentRPM(now),
			HardUsed:      e.currentRPM(now),
			SoftAvailable: e.effectiveLoad(now) < p.effSoft(e),
			HardAvailable: e.effectiveLoad(now) < p.effHard(e),
			Ready:         !e.isHardBlocked(now),
			PacingReady:   e.admitReady(p.admitInterval, now),
			Exhaustions:   e.totalKey429s,
			TotalRequests: e.totalRequests,
		}
		if !e.hardBlockedUntil.IsZero() {
			s := time.Unix(e.hardBlockedUntil.Unix(), 0).UTC().Format("2006-01-02T15:04:05Z")
			d.CooldownUntil = &s
		}
		out = append(out, d)
	}
	return out
}

// BlockedModel is one blocked_models() aggregate.
type BlockedModel struct {
	Keys   []string `json:"keys"`
	RetryS Num      `json:"retry_s"`
}

// BlockedModels mirrors blocked_models(): model -> labels and the smallest remaining seconds.
func (p *NvidiaPool) BlockedModels() map[string]BlockedModel {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.blockedModelsLocked(p.cfg.now())
}

func (p *NvidiaPool) blockedModelsLocked(now time.Time) map[string]BlockedModel {
	rem := map[string]float64{}
	keys := map[string][]string{}
	for _, e := range p.keys {
		for m, until := range e.modelBlocks {
			r := until.Sub(now).Seconds()
			if r <= 0 {
				continue
			}
			if cur, ok := rem[m]; !ok || r < cur {
				rem[m] = r
			}
			keys[m] = append(keys[m], e.label)
		}
	}
	out := make(map[string]BlockedModel, len(rem))
	for m, r := range rem {
		out[m] = BlockedModel{Keys: keys[m], RetryS: Num{V: roundTenths(r)}}
	}
	return out
}

// NvidiaSummary mirrors summary().
type NvidiaSummary struct {
	TotalKeys         int                     `json:"total_keys"`
	AvailableKeys     int                     `json:"available_keys"`
	BlockedModels     map[string]BlockedModel `json:"blocked_models"`
	LearnedModelLimit map[string]int          `json:"learned_model_limits"`
	LearnedKeyModel   map[string]int          `json:"learned_key_model_limits"`
}

// Summary mirrors summary().
func (p *NvidiaPool) Summary() NvidiaSummary {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	s := NvidiaSummary{
		TotalKeys:         len(p.keys),
		AvailableKeys:     p.availableLocked(now),
		BlockedModels:     p.blockedModelsLocked(now),
		LearnedModelLimit: map[string]int{},
		LearnedKeyModel:   map[string]int{},
	}
	for k, v := range p.modelLimit {
		s.LearnedModelLimit[k] = v
	}
	for k, v := range p.keyModelLim {
		s.LearnedKeyModel[k] = v
	}
	return s
}

func (p *NvidiaPool) availableLocked(now time.Time) int {
	n := 0
	for _, e := range p.keys {
		if !e.isHardBlocked(now) && e.currentRPM(now) < p.effHard(e) {
			n++
		}
	}
	return n
}

// AvailableKeys counts keys that are not hard-blocked and below their effective hard limit.
func (p *NvidiaPool) AvailableKeys() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.availableLocked(p.cfg.now())
}

// BlockedKeys counts hard-blocked keys.
func (p *NvidiaPool) BlockedKeys() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	n := 0
	for _, e := range p.keys {
		if e.isHardBlocked(now) {
			n++
		}
	}
	return n
}

// TotalSoftCapacity is the sum over keys of max(0, effective_soft - current_rpm).
func (p *NvidiaPool) TotalSoftCapacity() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	n := 0
	for _, e := range p.keys {
		if v := p.effSoft(e) - e.currentRPM(now); v > 0 {
			n += v
		}
	}
	return n
}

// KeyStats is the OpenRouter / Nous per-key stats shape. SoftRPM and HardRPM
// are present for OpenRouter only (the Nous shape ends at total_failures).
type KeyStats struct {
	Label                string         `json:"label"`
	CurrentRPM           int            `json:"current_rpm"`
	InFlight             int            `json:"in_flight"`
	EffectiveLoad        int            `json:"effective_load"`
	HardBlocked          bool           `json:"hard_blocked"`
	HardBlockedRemaining Num            `json:"hard_blocked_remaining_s"`
	BlockReason          *string        `json:"block_reason"`
	ModelBlocks          map[string]Num `json:"model_blocks"`
	TotalRequests        int            `json:"total_requests"`
	Total429s            int            `json:"total_429s"`
	TotalFailures        int            `json:"total_failures"`
	SoftRPM              *int           `json:"soft_rpm,omitempty"`
	HardRPM              *int           `json:"hard_rpm,omitempty"`
}

// Stats is all_stats(): one entry per live key, in pool order.
func (p *Pool) Stats() []KeyStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.now()
	out := make([]KeyStats, 0, len(p.keys))
	for _, e := range p.keys {
		rpm := e.currentRPM(now)
		s := KeyStats{
			Label:         e.label,
			CurrentRPM:    rpm,
			InFlight:      e.inFlight,
			EffectiveLoad: rpm + e.inFlight,
			HardBlocked:   e.isHardBlocked(now),
			ModelBlocks:   map[string]Num{},
			TotalRequests: e.totalRequests,
			Total429s:     e.total429s,
			TotalFailures: e.totalFailures,
		}
		if rem := round1(e.hardBlockedUntil.Sub(now).Seconds()); e.hardBlockedUntil.IsZero() || rem <= 0 {
			s.HardBlockedRemaining = Num{V: 0, IsInt: true}
		} else {
			s.HardBlockedRemaining = Num{V: rem}
		}
		if e.blockReason != "" {
			r := e.blockReason
			s.BlockReason = &r
		}
		for m, until := range e.modelBlocks {
			if until.After(now) {
				s.ModelBlocks[m] = Num{V: round1(until.Sub(now).Seconds())}
			}
		}
		if p.variant == variantOpenRouter {
			soft, hard := e.softRPM, e.hardRPM
			if soft == 0 {
				soft = p.soft
			}
			if hard == 0 {
				hard = p.hard
			}
			s.SoftRPM, s.HardRPM = &soft, &hard
		}
		out = append(out, s)
	}
	return out
}

// OpenRouterHealth mirrors OpenRouter health_json().
type OpenRouterHealth struct {
	Status        string     `json:"status"`
	TotalKeys     int        `json:"total_keys"`
	AvailableKeys int        `json:"available_keys"`
	Keys          []KeyStats `json:"keys"`
}

// Health mirrors health_json(): "ok" iff at least one key is available.
func (p *Pool) Health() OpenRouterHealth {
	avail := p.AvailableKeys()
	h := OpenRouterHealth{Status: "degraded", TotalKeys: p.TotalKeys(), AvailableKeys: avail, Keys: p.Stats()}
	if avail > 0 {
		h.Status = "ok"
	}
	return h
}
