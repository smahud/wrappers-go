// Parity: nvidia-python/src/key_pool.py:248-283; openrouter/src/key_pool.py:151-177; nous/src/main.py:263-280; common/env_reload.py:142-160 | KEYPOOL-001, KEYPOOL-002, KEYPOOL-003, KEYPOOL-004, HOT-010, HOT-011, CONTRACT-015
package keypool

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smahud/wrappers-go/internal/errclass"
)

// ScanSpec selects one of the six key-discovery algorithms. Boot scans read the
// process environment and differ per provider; reload scans read the watched
// .env snapshot with the shared digit-suffix pattern and a minimum length of 10
// (HOT-011: the two deliberately differ).
type ScanSpec struct {
	Provider errclass.Provider
	Reload   bool
}

// The six scan specs.
var (
	NvidiaBoot       = ScanSpec{Provider: errclass.ProviderNvidia}
	NvidiaReload     = ScanSpec{Provider: errclass.ProviderNvidia, Reload: true}
	OpenRouterBoot   = ScanSpec{Provider: errclass.ProviderOpenRouter}
	OpenRouterReload = ScanSpec{Provider: errclass.ProviderOpenRouter, Reload: true}
	NousBoot         = ScanSpec{Provider: errclass.ProviderNous}
	NousReload       = ScanSpec{Provider: errclass.ProviderNous, Reload: true}
)

func (s ScanSpec) prefix() string {
	switch s.Provider {
	case errclass.ProviderNvidia:
		return "NVIDIA_API_KEY"
	case errclass.ProviderOpenRouter:
		return "OPENROUTER_API_KEY"
	}
	return "NOUS_API_KEY"
}

// matchDigitSuffix mirrors re.match(r'^PREFIX(_\d+)?$', name): Python's $ also
// matches before one trailing newline and \d is any Unicode decimal digit.
func matchDigitSuffix(name, prefix string) bool {
	name = strings.TrimSuffix(name, "\n")
	if name == prefix {
		return true
	}
	if !strings.HasPrefix(name, prefix+"_") {
		return false
	}
	rest := name[len(prefix)+1:]
	if rest == "" {
		return false
	}
	for _, r := range rest {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

// ScanPoolKeys mirrors env_reload.scan_pool_keys: names matching the anchored
// pattern in plain lexicographic order, value stripped, kept when non-empty,
// at least minLength characters and not already seen.
func ScanPoolKeys(snapshot map[string]string, prefix string, minLength int) []KeyDef {
	names := sortedNames(snapshot)
	seen := map[string]struct{}{}
	var out []KeyDef
	for _, name := range names {
		if !matchDigitSuffix(name, prefix) {
			continue
		}
		v := errclass.PyStrip(snapshot[name])
		if v == "" || runeLen(v) < minLength {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, KeyDef{APIKey: Secret(v)})
	}
	return out
}

func sortedNames(m map[string]string) []string {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// Scan discovers credentials in env (the process environment for a boot spec,
// the .env snapshot for a reload spec). initErrors lists the NVIDIA boot
// "<name>: empty or too short, skipped" notes (_init_errors); it is empty for
// every other spec.
func Scan(env map[string]string, spec ScanSpec) (keys []KeyDef, initErrors []string) {
	if spec.Reload {
		return ScanPoolKeys(env, spec.prefix(), 10), nil
	}
	switch spec.Provider {
	case errclass.ProviderNvidia:
		return scanNvidiaBoot(env)
	case errclass.ProviderOpenRouter:
		return scanOpenRouterBoot(env), nil
	}
	return scanNousBoot(env), nil
}

// scanNvidiaBoot: length is checked on the UNstripped value, duplicates are
// detected on the raw value, the kept value is stripped (KEYPOOL-001).
func scanNvidiaBoot(env map[string]string) ([]KeyDef, []string) {
	seen := map[string]struct{}{}
	var out []KeyDef
	var errs []string
	for _, name := range sortedNames(env) {
		if !matchDigitSuffix(name, "NVIDIA_API_KEY") {
			continue
		}
		v := env[name]
		if v == "" || runeLen(v) < 10 {
			errs = append(errs, name+": empty or too short, skipped")
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, KeyDef{APIKey: Secret(errclass.PyStrip(v))})
	}
	return out, errs
}

// scanOpenRouterBoot: any name equal to OPENROUTER_API_KEY or starting with
// OPENROUTER_API_KEY_ (suffix unrestricted); length and dedupe on the stripped value.
func scanOpenRouterBoot(env map[string]string) []KeyDef {
	seen := map[string]struct{}{}
	var out []KeyDef
	for _, name := range sortedNames(env) {
		value := env[name]
		if value == "" || runeLen(errclass.PyStrip(value)) < 10 {
			continue
		}
		if name == "OPENROUTER_API_KEY" || strings.HasPrefix(name, "OPENROUTER_API_KEY_") {
			v := errclass.PyStrip(value)
			if _, dup := seen[v]; dup {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, KeyDef{APIKey: Secret(v)})
		}
	}
	return out
}

// scanNousBoot: NOUS_API_KEY first (stripped, any non-empty length), then the
// sorted NOUS_API_KEY_* names whose stripped value is longer than 10 characters.
func scanNousBoot(env map[string]string) []KeyDef {
	seen := map[string]struct{}{}
	var out []KeyDef
	if k := errclass.PyStrip(env["NOUS_API_KEY"]); k != "" {
		seen[k] = struct{}{}
		out = append(out, KeyDef{APIKey: Secret(k)})
	}
	for _, name := range sortedNames(env) {
		if !strings.HasPrefix(name, "NOUS_API_KEY_") || name == "NOUS_API_KEY" {
			continue
		}
		v := errclass.PyStrip(env[name])
		if v == "" || runeLen(v) <= 10 {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, KeyDef{APIKey: Secret(v)})
	}
	return out
}
