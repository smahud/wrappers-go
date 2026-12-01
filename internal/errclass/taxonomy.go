// Parity: common/model/errors.py:66-216; common/model/contracts.py:10-30,196-230 | KEYPOOL-018, MODEL-058, CONTRACT-011
//
// Tables in this file (state names, reason codes, status rules) were authored from the G1 matrix rows
// KEYPOOL-018, KEYPOOL-035, KEYPOOL-040, KEYPOOL-045, KEYPOOL-046, KEYPOOL-047, MODEL-058,
// TRANSLATIONS-047, CONTRACT-011, CONTRACT-012.
// checksum sha256(id TAB expected_behavior, newline-joined, in that order) =
// a9f0aea0d891294c2a4f37edd1efbfb897930743a68fd1e03d65f3fc7400ccd9
package errclass

import "strings"

// State mirrors common.model.contracts.ErrorState values.
type State string

// The complete ErrorState enumeration (a manifest rule naming any other state is skipped).
const (
	StateAvailable          State = "available"
	StateCatalogListed      State = "catalog_listed"
	StateUnknown            State = "unknown"
	StateNativeProtocol     State = "native_protocol"
	StateDeploymentRequired State = "deployment_required"
	StateContractUnverified State = "contract_unverified"
	StateAccountUnavailable State = "account_unavailable"
	StateAccountForbidden   State = "account_forbidden"
	StateInvalidCredential  State = "invalid_credential"
	StateKeyRateLimited     State = "key_rate_limited"
	StateModelRateLimited   State = "model_rate_limited"
	StateUpstreamCapacity   State = "upstream_capacity"
	StateWrongRoute         State = "wrong_route"
	StateCapabilityMismatch State = "capability_mismatch"
	StateInvalidParameter   State = "invalid_parameter"
	StateTransientFailure   State = "transient_failure"
	StateNetworkTimeout     State = "network_timeout"
	StateGloballyRetired    State = "globally_retired"
	StateDeprecated         State = "deprecated"
)

var validStates = map[State]bool{
	StateAvailable: true, StateCatalogListed: true, StateUnknown: true, StateNativeProtocol: true,
	StateDeploymentRequired: true, StateContractUnverified: true, StateAccountUnavailable: true,
	StateAccountForbidden: true, StateInvalidCredential: true, StateKeyRateLimited: true,
	StateModelRateLimited: true, StateUpstreamCapacity: true, StateWrongRoute: true,
	StateCapabilityMismatch: true, StateInvalidParameter: true, StateTransientFailure: true,
	StateNetworkTimeout: true, StateGloballyRetired: true, StateDeprecated: true,
}

// Classification mirrors common.model.contracts.ErrorClassification.
type Classification struct {
	State          State
	ReasonCode     string
	RetrySameModel bool
	RotateKey      bool
	HardBlock      bool
	AccountScoped  bool
}

// Retryable mirrors nvidia-python _classify_retry: the explicit retry flag, else
// a state that may change with time or key.
func (c Classification) Retryable() bool {
	if c.RetrySameModel {
		return true
	}
	switch c.State {
	case StateKeyRateLimited, StateModelRateLimited, StateTransientFailure,
		StateAccountForbidden, StateNetworkTimeout:
		return true
	}
	return false
}

// ClassifyUpstream mirrors classify_upstream_error: the shared taxonomy with no
// provider manifest. The retry dimension is a credential only.
func ClassifyUpstream(status int, p Payload) Classification {
	lower := strings.ToLower(p.ErrorText())

	if status >= 200 && status < 300 {
		return Classification{State: StateAvailable, ReasonCode: "OK"}
	}
	switch status {
	case 401:
		return Classification{State: StateInvalidCredential, ReasonCode: "INVALID_CREDENTIAL",
			RetrySameModel: true, RotateKey: true, AccountScoped: true}
	case 402:
		if LooksAntiBot(p) {
			return Classification{State: StateTransientFailure, ReasonCode: "ANTI_BOT_CHALLENGE", RetrySameModel: true}
		}
		return Classification{State: StateAccountUnavailable, ReasonCode: "ACCOUNT_QUOTA_EXHAUSTED",
			RetrySameModel: true, RotateKey: true, AccountScoped: true}
	case 403:
		if LooksAntiBot(p) {
			return Classification{State: StateTransientFailure, ReasonCode: "ANTI_BOT_CHALLENGE", RetrySameModel: true}
		}
		return Classification{State: StateAccountForbidden, ReasonCode: "AUTH_OR_PERMISSION",
			RetrySameModel: true, RotateKey: true, AccountScoped: true}
	case 404:
		if strings.Contains(lower, "not found for account") ||
			(strings.Contains(lower, "function") && strings.Contains(lower, "for account")) {
			return Classification{State: StateAccountUnavailable, ReasonCode: "NOT_DEPLOYED_FOR_ACCOUNT",
				RetrySameModel: true, RotateKey: true, AccountScoped: true}
		}
		if strings.Contains(lower, "page not found") || strings.Contains(lower, "route") {
			return Classification{State: StateWrongRoute, ReasonCode: "UPSTREAM_ROUTE_NOT_FOUND"}
		}
		return Classification{State: StateUnknown, ReasonCode: "MODEL_NOT_FOUND_OR_UNAVAILABLE"}
	case 410:
		for _, term := range []string{"end of life", "eol", "retired", "deprecated", "sunset"} {
			if strings.Contains(lower, term) {
				return Classification{State: StateGloballyRetired, ReasonCode: "PROVIDER_EOL", HardBlock: true}
			}
		}
		return Classification{State: StateUnknown, ReasonCode: "HTTP_410_UNCONFIRMED"}
	case 429:
		for _, term := range []string{"model", "deployment", "capacity"} {
			if strings.Contains(lower, term) {
				return Classification{State: StateModelRateLimited, ReasonCode: "MODEL_OR_DEPLOYMENT_RATE_LIMIT",
					RetrySameModel: true, RotateKey: true}
			}
		}
		return Classification{State: StateKeyRateLimited, ReasonCode: "KEY_RATE_LIMIT",
			RetrySameModel: true, RotateKey: true, AccountScoped: true}
	}
	if status == 408 || status == 425 || status == 0 {
		st := StateTransientFailure
		if status == 0 || status == 408 {
			st = StateNetworkTimeout
		}
		return Classification{State: st, ReasonCode: "NETWORK_OR_TIMEOUT", RetrySameModel: true, RotateKey: true}
	}
	if status >= 500 {
		return Classification{State: StateTransientFailure, ReasonCode: "UPSTREAM_TRANSIENT",
			RetrySameModel: true, RotateKey: true}
	}
	if status == 400 || status == 422 {
		return Classification{State: StateCapabilityMismatch, ReasonCode: "INVALID_REQUEST_OR_PARAMETER"}
	}
	return Classification{State: StateUnknown, ReasonCode: "HTTP_" + itoa(status)}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
