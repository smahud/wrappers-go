// Parity: common/model/metadata.py:118-193; common/model_state.py:36-41,415-463 | MODEL-055, MODEL-059, RESPONSES-039
package model

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// Observation source/scope labels of account-scoped context evidence.
const (
	ObservationSourceError = "upstream_context_error"
	ObservationScope       = "account_endpoint"
	ProbeSource            = "empirical_probe"
)

// CredentialFingerprint is the non-reversible stable account/credential scope id: "unknown" for an empty value,
// else the first 24 hex digits of sha256(utf-8) (MODEL-059).
func CredentialFingerprint(value string) string {
	if value == "" {
		return "unknown"
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:24]
}

// ContextLimits are positive-int numeric rejection/probe evidence; zero means absent.
type ContextLimits struct {
	ContextWindow   int64
	InputTokens     int64
	MaxOutputTokens int64
}

func pyIntOrNull(v int64) string {
	if v > 0 {
		return strconv.FormatInt(v, 10)
	}
	return "null"
}

// JSON is json.dumps({"context_window": .., "input_tokens": .., "max_output_tokens": ..}) as stored in
// model_context_observations.limits_json.
func (l ContextLimits) JSON() string {
	return `{"context_window": ` + pyIntOrNull(l.ContextWindow) + `, "input_tokens": ` + pyIntOrNull(l.InputTokens) +
		`, "max_output_tokens": ` + pyIntOrNull(l.MaxOutputTokens) + `}`
}

// ContextObservation is one account-scoped, endpoint-scoped, expiring piece of empirical context evidence.
type ContextObservation struct {
	ModelID      string
	AccountScope string
	Endpoint     string
	Limits       ContextLimits
	CheckedAt    float64
	ExpiresAt    float64
	Source       string
	Scope        string
}

// MinObservationTTLSec is the floor of the observation lifetime (max(60, ttl_sec)).
const MinObservationTTLSec = 60

// BuildContextObservation is the pure part of ModelStateStore.record_context_limit: the model id is validated
// (MODEL-013 rules), the endpoint loses its query/credentials, the credential is replaced by its fingerprint,
// non-positive limits are dropped, expires_at = now + max(60, ttlSec). ok is false (and nothing must be stored)
// when every limit is absent.
func BuildContextObservation(modelID, credential, endpoint string, limits ContextLimits, ttlSec int64, now float64) (obs ContextObservation, ok bool, err error) {
	if _, err = ValidateModelID(modelID); err != nil {
		return ContextObservation{}, false, err
	}
	safe, err := SafeEndpoint(endpoint)
	if err != nil {
		return ContextObservation{}, false, err
	}
	l := ContextLimits{}
	if limits.ContextWindow > 0 {
		l.ContextWindow = limits.ContextWindow
	}
	if limits.InputTokens > 0 {
		l.InputTokens = limits.InputTokens
	}
	if limits.MaxOutputTokens > 0 {
		l.MaxOutputTokens = limits.MaxOutputTokens
	}
	if l == (ContextLimits{}) {
		return ContextObservation{}, false, nil
	}
	ttl := ttlSec
	if ttl < MinObservationTTLSec {
		ttl = MinObservationTTLSec
	}
	return ContextObservation{
		ModelID: modelID, AccountScope: CredentialFingerprint(credential), Endpoint: safe, Limits: l,
		CheckedAt: now, ExpiresAt: now + float64(ttl), Source: ObservationSourceError, Scope: ObservationScope,
	}, true, nil
}

// splitURL is the subset of urllib.parse.urlsplit that SafeEndpoint needs.
func splitURL(raw string) (scheme, netloc, path string) {
	url := strings.TrimLeftFunc(raw, func(r rune) bool { return r <= 0x20 })
	url = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(url)
	if i := strings.IndexByte(url, ':'); i > 0 {
		cand := url[:i]
		ok := (cand[0] >= 'a' && cand[0] <= 'z') || (cand[0] >= 'A' && cand[0] <= 'Z')
		for j := 1; ok && j < len(cand); j++ {
			c := cand[j]
			ok = (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
		}
		if ok {
			scheme = strings.ToLower(cand)
			url = url[i+1:]
		}
	}
	if strings.HasPrefix(url, "//") {
		end := len(url)
		for _, d := range "/?#" {
			if j := strings.IndexRune(url[2:], d); j >= 0 && j+2 < end {
				end = j + 2
			}
		}
		netloc = url[2:end]
		url = url[end:]
	}
	if j := strings.IndexByte(url, '#'); j >= 0 {
		url = url[:j]
	}
	if j := strings.IndexByte(url, '?'); j >= 0 {
		url = url[:j]
	}
	return scheme, netloc, url
}

// SafeEndpoint drops query, fragment and credentials from an endpoint: "https://route.test/v1/responses?secret=x"
// is stored as "https://route.test/v1/responses". Like Python (scheme://hostname[:port]path) the host is
// lower-cased; without a scheme only the path is kept. An unparsable port is a ValueError.
func SafeEndpoint(endpoint string) (string, error) {
	scheme, netloc, path := splitURL(endpoint)
	if scheme == "" {
		return path, nil
	}
	hostinfo := netloc
	if i := strings.LastIndexByte(hostinfo, '@'); i >= 0 {
		hostinfo = hostinfo[i+1:]
	}
	var host, port string
	if strings.Contains(hostinfo, "[") {
		l := strings.IndexByte(hostinfo, '[')
		r := strings.IndexByte(hostinfo, ']')
		if r > l {
			host = hostinfo[l+1 : r]
			rest := hostinfo[r+1:]
			if strings.HasPrefix(rest, ":") {
				port = rest[1:]
			}
		} else {
			host = hostinfo
		}
	} else if i := strings.IndexByte(hostinfo, ':'); i >= 0 {
		host, port = hostinfo[:i], hostinfo[i+1:]
	} else {
		host = hostinfo
	}
	host = PyLower(host)
	portText := ""
	if port != "" {
		if !isASCII(port) {
			return "", valueErr("Port could not be cast to integer value as " + PyReprStr(port))
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 0 || n > 65535 {
			return "", valueErr("Port could not be cast to integer value as " + PyReprStr(port))
		}
		if n != 0 {
			portText = ":" + strconv.Itoa(n)
		}
	}
	return scheme + "://" + host + portText + path, nil
}

type bestExact struct {
	contextWindow   int64
	checkedAt       float64
	expiresAt       float64
	maxOutputTokens int64
}

type bestFloor struct {
	inputTokens int64
	checkedAt   float64
	expiresAt   float64
}

// MergeObservedContext fills unknown context fields with account-scoped empirical evidence. Published catalog
// values always win and are never overridden (probe provenance is attached instead); without a published window an
// exact observation sets context_window (status "probe_verified") and a floor-only observation sets
// verified_context_window (status "observed_floor") but never context_window. Expired observations are ignored.
// entry is not modified; the returned object is a deep copy.
func MergeObservedContext(entry *jsonedit.Obj, observations []ContextObservation, now float64) *jsonedit.Obj {
	result := objOrEmpty(entry).Clone()
	if len(observations) == 0 {
		return result
	}
	meta := ContextMetadata(result, now)
	_, published := positiveMember(meta, "context_window")

	var exact *bestExact
	var floor *bestFloor
	for _, obs := range observations {
		if obs.ExpiresAt <= now {
			continue
		}
		checked := obs.CheckedAt
		if obs.Limits.ContextWindow > 0 && (exact == nil || checked > exact.checkedAt) {
			exact = &bestExact{contextWindow: obs.Limits.ContextWindow, checkedAt: checked, expiresAt: obs.ExpiresAt,
				maxOutputTokens: obs.Limits.MaxOutputTokens}
		}
		if obs.Limits.InputTokens > 0 && (floor == nil || obs.Limits.InputTokens > floor.inputTokens) {
			floor = &bestFloor{inputTokens: obs.Limits.InputTokens, checkedAt: checked, expiresAt: obs.ExpiresAt}
		}
	}
	if exact == nil && floor == nil {
		return result
	}
	var chosenChecked, chosenExpires float64
	if exact != nil {
		chosenChecked, chosenExpires = exact.checkedAt, exact.expiresAt
	} else {
		chosenChecked, chosenExpires = floor.checkedAt, floor.expiresAt
	}

	if published {
		probe := jsonedit.NewObj()
		if exact != nil {
			_ = probe.Set("observed_context_window", exact.contextWindow)
		}
		if floor != nil {
			_ = probe.Set("verified_context_window", floor.inputTokens)
		}
		_ = probe.Set("source", ProbeSource)
		_ = probe.Set("scope", ObservationScope)
		_ = probe.Set("checked_at", chosenChecked)
		_ = probe.Set("expires_at", chosenExpires)
		merged := meta.Clone()
		_ = merged.Set("probe", probe)
		_ = result.Set("context_metadata", merged)
		return result
	}

	merged := meta.Clone()
	if exact != nil {
		_ = merged.Set("context_window", exact.contextWindow)
		if exact.maxOutputTokens > 0 {
			if _, known := positiveMember(merged, "max_output_tokens"); !known {
				_ = merged.Set("max_output_tokens", exact.maxOutputTokens)
			}
		}
		_ = merged.Set("status", "probe_verified")
	} else {
		_ = merged.Set("verified_context_window", floor.inputTokens)
		_ = merged.Set("status", "observed_floor")
	}
	_ = merged.Set("source", ProbeSource)
	_ = merged.Set("scope", ObservationScope)
	_ = merged.Set("checked_at", chosenChecked)
	_ = merged.Set("expires_at", chosenExpires)
	_ = merged.Set("stale", false)
	_ = result.Set("context_metadata", merged)
	return result
}
