// Parity: docs/architecture/CORE_V2_DESIGN.md:297-306, 491 (section 5.5, 6.6 WP09: make scen-gen SEED=.. N=.., make scen-run SHARD=i/n) | enabling WP09, owns no contract IDs
package main

import (
	"bytes"
	"sort"
	"strings"
	"testing"
)

func runCLI(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return out.String(), errb.String(), code
}

func TestCLISameSeedSameBytesAndShardsPartition(t *testing.T) {
	a, _, code := runCLI(t, "-seed", "5", "-n", "120")
	if code != 0 || strings.Count(a, "\n") != 120 {
		t.Fatalf("exit %d, %d lines", code, strings.Count(a, "\n"))
	}
	b, _, _ := runCLI(t, "-seed", "5", "-n", "120")
	if a != b {
		t.Fatal("the same seed and N must give byte-identical output")
	}
	if c, _, _ := runCLI(t, "-seed", "6", "-n", "120"); c == a {
		t.Fatal("a different seed must differ")
	}
	var parts []string
	for _, sh := range []string{"1/3", "2/3", "3/3"} {
		s, _, code := runCLI(t, "-seed", "5", "-n", "120", "-shard", sh)
		if code != 0 {
			t.Fatalf("shard %s exit %d", sh, code)
		}
		parts = append(parts, strings.Split(strings.TrimSpace(s), "\n")...)
	}
	whole := strings.Split(strings.TrimSpace(a), "\n")
	sort.Strings(parts)
	sort.Strings(whole)
	if strings.Join(parts, "\n") != strings.Join(whole, "\n") {
		t.Fatal("the three shards must cover the sequence exactly once")
	}
}

func TestCLIDimsAndBadFlags(t *testing.T) {
	out, _, code := runCLI(t, "-dims")
	if code != 0 || !strings.Contains(out, "provider") || !strings.Contains(out, "unconstrained space") {
		t.Fatalf("-dims: %d %q", code, out)
	}
	if _, errb, code := runCLI(t, "-shard", "4/3"); code != 2 || !strings.Contains(errb, "shard") {
		t.Fatalf("a bad shard must exit 2: %d %q", code, errb)
	}
	if _, _, code := runCLI(t, "-bogus"); code != 2 {
		t.Fatalf("an unknown flag must exit 2, got %d", code)
	}
}
