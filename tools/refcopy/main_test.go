// Parity: docs/architecture/CORE_V2_DESIGN.md:283-293 (section 5.3) | enabling WP09, owns no contract IDs
package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIGuardsAndScan(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"-dest", "/root/wrapper/copy"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "refusing") {
		t.Fatalf("a destination under the reference must exit 2, got %d %q", code, errb.String())
	}
	if code := run(nil, &out, &errb); code != 2 {
		t.Fatalf("missing -dest must exit 2, got %d", code)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.py"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run([]string{"-scan", dir}, &out, &errb); code != 0 || !strings.Contains(out.String(), "clean") {
		t.Fatalf("clean dir: %d %q", code, out.String())
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("K=v"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run([]string{"-scan", dir}, &out, &errb); code != 1 || !strings.Contains(out.String(), "DENIED .env") {
		t.Fatalf("planted .env must exit 1: %d %q", code, out.String())
	}
}

func TestParseMutation(t *testing.T) {
	m, err := parseMutation("common/auth.py:return 'a'=>return 'b'")
	if err != nil || m.File != "common/auth.py" || m.Old != "return 'a'" || m.New != "return 'b'" {
		t.Fatalf("%+v %v", m, err)
	}
	for _, bad := range []string{"nofile", "a.py:old", "=>x"} {
		if _, err := parseMutation(bad); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
}
