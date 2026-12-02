// Parity: docs/architecture/CORE_V2_DESIGN.md:284-286, 491 (section 5.3 rule 1; section 6.6 WP09: the runner refuses any cwd or path under the reference tree) | enabling WP09, owns no contract IDs
package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
)

// TestRunnerRefusesWorkingDirectoryUnderTheReference starts every subcommand
// with the working directory inside /root/wrapper (only a chdir, nothing is read
// or run there) and expects exit status 2 before any work happens.
func TestRunnerRefusesWorkingDirectoryUnderTheReference(t *testing.T) {
	if st, err := os.Stat(refcopy.Reference); err != nil || !st.IsDir() {
		t.Skip("reference tree not present on this machine")
	}
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(refcopy.Reference); err != nil {
		t.Skipf("cannot enter the reference tree: %v", err)
	}
	for _, cmd := range []string{"selftest", "record", "run", "oracle", "check"} {
		var out, errb bytes.Buffer
		if code := run([]string{cmd}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "refusing") {
			t.Errorf("%s from inside the reference tree: exit %d, stderr %q", cmd, code, errb.String())
		}
	}
}

// TestRunnerRefusesSymlinkedWorkingDirectory proves the guard resolves symlinks:
// a directory in the temp dir that points into the reference is refused too.
func TestRunnerRefusesSymlinkedWorkingDirectory(t *testing.T) {
	if st, err := os.Stat(refcopy.Reference); err != nil || !st.IsDir() {
		t.Skip("reference tree not present on this machine")
	}
	link := filepath.Join(t.TempDir(), "ref-link")
	if err := os.Symlink(refcopy.Reference, link); err != nil {
		t.Skipf("cannot symlink: %v", err)
	}
	old, _ := os.Getwd()
	defer os.Chdir(old)
	if err := os.Chdir(link); err != nil {
		t.Skipf("cannot enter the link: %v", err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"check"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "refusing") {
		t.Errorf("a symlinked cwd into the reference must be refused: exit %d, stderr %q", code, errb.String())
	}
}

func TestUsageAndUnknownSubcommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(nil, &out, &errb); code != 2 || !strings.Contains(errb.String(), "usage") {
		t.Fatalf("no args: %d %q", code, errb.String())
	}
	errb.Reset()
	if code := run([]string{"bogus"}, &out, &errb); code != 2 {
		t.Fatalf("unknown subcommand: %d", code)
	}
}

// TestRunnerRefusesOutputUnderTheReference proves rule 1 for every path
// argument that is written or read: -out of run/oracle/selftest, -golden of
// run/record, -shrink, -copy and -scenarios are refused (exit 2, nothing
// created in the reference tree), also through a symlink into it. Only stat
// calls touch the reference tree here.
func TestRunnerRefusesOutputUnderTheReference(t *testing.T) {
	if st, err := os.Stat(refcopy.Reference); err != nil || !st.IsDir() {
		t.Skip("reference tree not present on this machine")
	}
	link := filepath.Join(t.TempDir(), "ref-link")
	if err := os.Symlink(refcopy.Reference, link); err != nil {
		t.Skipf("cannot symlink: %v", err)
	}
	fresh := func(base string) string { return filepath.Join(base, "wrapperdiff-guard-probe-"+t.Name()) }
	cases := []struct {
		name string
		args []string
		leak string
	}{
		{"selftest-out", []string{"selftest", "-scenarios", t.TempDir(), "-out", fresh(refcopy.Reference)}, fresh(refcopy.Reference)},
		{"selftest-out-link", []string{"selftest", "-scenarios", t.TempDir(), "-out", fresh(link)}, fresh(refcopy.Reference)},
		{"run-out", []string{"run", "-scenarios", t.TempDir(), "-out", fresh(refcopy.Reference)}, fresh(refcopy.Reference)},
		{"run-out-link", []string{"run", "-scenarios", t.TempDir(), "-out", fresh(link)}, fresh(refcopy.Reference)},
		{"run-name-escapes", []string{"run", "-scenarios", t.TempDir(), "-out", t.TempDir(), "-run", filepath.Join("..", "..", "..", "..", "..", "..", "..", "..", "..", "..", refcopy.Reference[1:], "x")}, ""},
		{"run-golden", []string{"run", "-scenarios", t.TempDir(), "-golden", fresh(refcopy.Reference)}, fresh(refcopy.Reference)},
		{"run-shrink", []string{"run", "-scenarios", t.TempDir(), "-shrink", fresh(link)}, fresh(refcopy.Reference)},
		{"run-copy", []string{"run", "-scenarios", t.TempDir(), "-ref", "pyref", "-copy", refcopy.Reference}, ""},
		{"run-scenarios", []string{"run", "-scenarios", refcopy.Reference}, ""},
		{"run-allowed", []string{"run", "-scenarios", t.TempDir(), "-allowed", filepath.Join(refcopy.Reference, "x.yaml")}, ""},
		{"oracle-out", []string{"oracle", "-scenarios", t.TempDir(), "-out", fresh(refcopy.Reference)}, fresh(refcopy.Reference)},
		{"oracle-out-link", []string{"oracle", "-scenarios", t.TempDir(), "-out", fresh(link)}, fresh(refcopy.Reference)},
		{"record-golden-link", []string{"record", "-scenarios", t.TempDir(), "-golden", fresh(link)}, fresh(refcopy.Reference)},
		{"record-copy", []string{"record", "-scenarios", t.TempDir(), "-copy", link}, ""},
		{"check-allowed", []string{"check", "-allowed", filepath.Join(refcopy.Reference, "x.yaml")}, ""},
	}
	for _, c := range cases {
		var out, errb bytes.Buffer
		code := run(c.args, &out, &errb)
		if code != 2 || !strings.Contains(errb.String(), "refusing path inside the read-only reference tree") {
			t.Errorf("%s: exit %d, stderr %q", c.name, code, errb.String())
		}
		if c.leak != "" {
			if _, err := os.Lstat(c.leak); err == nil {
				t.Errorf("%s: the reference tree was written to (%s)", c.name, c.leak)
			}
		}
	}
}
