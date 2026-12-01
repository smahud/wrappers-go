// Parity: common/env_reload.py:115-139 (reconcile_snapshot), 142-160 (scan_pool_keys) | HOT-007, HOT-008, HOT-037, HOT-038, CONTRACT-037
package envfile

import (
	"fmt"
	"regexp"
	"sort"
	"unicode/utf8"
)

// Changes is the result of Reconcile: variables whose value actually differed from the environment
// (Set) and file-owned variables that were deleted (Removed, sorted).
type Changes struct {
	Set     map[string]string
	Removed []string
}

// Reconcile applies the ownership rules of HOT-007 to env (a private mutable map, never the process
// environment): every name of snapshot whose env value differs is overridden; every name of previous
// that snapshot no longer defines is deleted only while env still holds exactly previous[name]
// (a foreign owner that changed it keeps it); names in neither snapshot are never touched.
func Reconcile(env map[string]string, snapshot, previous Snapshot) Changes {
	ch := Changes{Set: map[string]string{}}
	for name, value := range snapshot {
		if cur, ok := env[name]; !ok || cur != value {
			env[name] = value
			ch.Set[name] = value
		}
	}
	for name, prev := range previous {
		if _, still := snapshot[name]; still {
			continue
		}
		if cur, ok := env[name]; ok && cur == prev {
			delete(env, name)
			ch.Removed = append(ch.Removed, name)
		}
	}
	sort.Strings(ch.Removed)
	return ch
}

// DefaultMinKeyLength is the minimum credential length enforced by the reload scan (HOT-037).
const DefaultMinKeyLength = 10

// ScanKeys is scan_pool_keys: the ordered, de-duplicated credential values whose variable name matches
// pattern (an anchored regexp such as `^NVIDIA_API_KEY(_\d+)?$`, matched from the start of the name
// like Python re.match). Order follows the sorted variable names; values are stripped; empty values and
// values shorter than minLength characters are ignored (truncated partial writes). The credential
// pool keeps its own boot/reload scan specs (KEYPOOL-004, HOT-011); this is the file-snapshot scan that
// HOT-008 requires (pool keys derive from the parsed FILE snapshot, never from the OS environment).
func ScanKeys(snapshot Snapshot, pattern string, minLength int) ([]string, error) {
	re, err := regexp.Compile(`\A(?:` + pattern + `)`)
	if err != nil {
		return nil, fmt.Errorf("envfile: bad key pattern: %w", err)
	}
	names := make([]string, 0, len(snapshot))
	for n := range snapshot {
		names = append(names, n)
	}
	sort.Strings(names)
	var keys []string
	seen := map[string]struct{}{}
	for _, n := range names {
		if !re.MatchString(n) {
			continue
		}
		v := pyStrip(snapshot[n])
		if v == "" || utf8.RuneCountInString(v) < minLength {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		keys = append(keys, v)
	}
	return keys, nil
}
