// Parity: openrouter/src/metrics.py:35-54 ; nous/src/main.py:2546-2565 ; nvidia-python/src/main.py:1257 | METRICS-009, METRICS-016, CONTRACT-042
package metrics

import (
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SnapshotPath resolves the JSON snapshot file the way the originals do:
// METRICS_SNAPSHOT_FILE (an explicit value fully isolates load and save from
// the deployed snapshot); otherwise openrouter derives it from the DB path
// (every ".db" becomes "-metrics.json") and both fall back to
// <wrapperDir>/metrics-snapshot.json. env is the process view supplied by
// app/envfile (this package never reads the environment).
func SnapshotPath(profile Profile, env func(string) string, dbPath, wrapperDir string) string {
	if v := env("METRICS_SNAPSHOT_FILE"); v != "" {
		return v
	}
	if profile == ProfileOpenRouter && dbPath != "" {
		return strings.ReplaceAll(dbPath, ".db", "-metrics.json")
	}
	return filepath.Join(wrapperDir, "metrics-snapshot.json")
}

// DBPath resolves METRICS_DB for the nvidia profile (default
// <wrapperDir>/metrics.db).
func DBPath(env func(string) string, wrapperDir string) string {
	if v := env("METRICS_DB"); v != "" {
		return v
	}
	return filepath.Join(wrapperDir, "metrics.db")
}

// PersistInterval parses METRICS_PERSIST_SEC (float seconds, default 60). A
// value that is not a number is an error, like float() raising at
// construction in the original.
func PersistInterval(env func(string) string) (time.Duration, error) {
	v := strings.TrimSpace(env("METRICS_PERSIST_SEC"))
	if v == "" {
		return 60 * time.Second, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) {
		return 0, fmt.Errorf("metrics: invalid METRICS_PERSIST_SEC %q", v)
	}
	if f > 1e9 {
		f = 1e9
	}
	if f < 0 {
		f = 0
	}
	d := time.Duration(f * float64(time.Second))
	if d == 0 {
		d = 1 // 0 means "persist at every record"; Config treats a zero Duration as the 60 s default
	}
	return d, nil
}
