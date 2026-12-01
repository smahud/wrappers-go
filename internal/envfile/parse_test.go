// Parity: tests/test_env_reload_hot_swap.py:33-61 | HOT-005, HOT-006
package envfile

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestC_HOT_005_parser_line_grammar(t *testing.T) {
	// Port of test_parse_env_file_quotes_comments_export_and_missing.
	dir := t.TempDir()
	env := filepath.Join(dir, ".env")
	write(t, env, "# comment\n"+
		"PLAIN=value1\n"+
		"QUOTED=\"value 2\"\n"+
		"SINGLE='value3'\n"+
		"INLINE=value4 # trailing comment\n"+
		"export EXPORTED=value5\n"+
		"\n"+
		"NO_EQUALS_LINE\n")
	snap, err := ParseFile(env)
	if err != nil {
		t.Fatal(err)
	}
	want := Snapshot{"PLAIN": "value1", "QUOTED": "value 2", "SINGLE": "value3", "INLINE": "value4", "EXPORTED": "value5"}
	if !reflect.DeepEqual(snap, want) {
		t.Fatalf("snapshot = %v, want %v", map[string]string(snap), map[string]string(want))
	}

	table := []struct {
		name, in string
		want     Snapshot
	}{
		{"duplicate names overwrite", "A=1\nA=2\n", Snapshot{"A": "2"}},
		{"split on first equals", "A=b=c=d\n", Snapshot{"A": "b=c=d"}},
		{"unterminated quote kept", "A=\"abc\nB='x\n", Snapshot{"A": "\"abc", "B": "'x"}},
		{"uppercase EXPORT prefix", "EXPORT x=1\nExPoRt   y = 2\n", Snapshot{"x": "1", "y": "2"}},
		{"export needs the trailing space", "exportX=1\nexport\n", Snapshot{"exportX": "1"}},
		{"hash inside value kept", "A=a#b\nB=a #b\nC=a\t#b\n", Snapshot{"A": "a#b", "B": "a", "C": "a\t#b"}},
		{"quotes protect hash", "A=\"a #b\"\nB='a #b'\n", Snapshot{"A": "a #b", "B": "a #b"}},
		{"mismatched quotes stay", "A=\"a'\nB='a\"\n", Snapshot{"A": "\"a'", "B": "'a\""}},
		{"single quote char kept", "A='\nB=\"\n", Snapshot{"A": "'", "B": "\""}},
		{"empty quoted value", "A=\"\"\nB=''\n", Snapshot{"A": "", "B": ""}},
		{"empty value", "A=\nB= \n", Snapshot{"A": "", "B": ""}},
		{"empty name skipped", "=v\n  =w\nX=1\n", Snapshot{"X": "1"}},
		{"names are not validated", "my key=1\nA-B=2\n1=3\n", Snapshot{"my key": "1", "A-B": "2", "1": "3"}},
		{"comment line after indent", "   # indented comment\n\t#x=1\nA=1\n", Snapshot{"A": "1"}},
		{"no expansion", "A=$HOME\nB=${A}x\n", Snapshot{"A": "$HOME", "B": "${A}x"}},
		{"no escapes in quotes", "A=\"a\\nb\"\n", Snapshot{"A": "a\\nb"}},
		{"crlf and cr line ends", "A=1\r\nB=2\rC=3\n", Snapshot{"A": "1", "B": "2", "C": "3"}},
		{"unicode line separators split lines", "A=1\xe2\x80\xa8B=2\u0085C=3\x0bD=4\x0cE=5\x1cF=6\n", Snapshot{"A": "1", "B": "2", "C": "3", "D": "4", "E": "5", "F": "6"}},
		{"unicode whitespace strips", "\xc2\xa0A\xe3\x80\x80=\xc2\xa0v\xe3\x80\x80\n", Snapshot{"A": "v"}},
		{"export prefix then lstrip", "export    \t K=v\n", Snapshot{"K": "v"}},
		{"comment cut rstrips", "A=v   # c\n", Snapshot{"A": "v"}},
		{"value starting with hash is kept (no leading space after strip)", "A= # c\n", Snapshot{"A": "# c"}},
		{"no trailing newline", "A=1", Snapshot{"A": "1"}},
		{"empty file", "", Snapshot{}},
		{"comments only", "# a\n# b\n", Snapshot{}},
	}
	for _, c := range table {
		got := ParseText(c.in, DialectShared)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: ParseText(%q) = %v, want %v", c.name, c.in, map[string]string(got), map[string]string(c.want))
		}
	}

	// The nous boot loader has no "export " handling: the prefix stays part of the name.
	got := ParseText("export K=v\nA=1\n", DialectNousBoot)
	if !reflect.DeepEqual(got, Snapshot{"export K": "v", "A": "1"}) {
		t.Fatalf("nous dialect: %v", got)
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"A=1\n", "export A='b #c'\r\n", "\x00", "=\n", "A=\"", "\xff\xfe", "A= #\n# x\nB=\xe2\x80\xa8C=1"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		snap, err := ParseBytes(b, DialectShared)
		if err != nil {
			if snap != nil {
				t.Fatal("error with non-nil snapshot")
			}
			return
		}
		// Parsing never yields an empty name or a value that still has surrounding unmatched structure
		// the grammar would have stripped.
		for k, v := range snap {
			if k == "" || k != pyStrip(k) {
				t.Fatalf("bad name %q", k)
			}
			if strings.Contains(v, "\x00") {
				t.Fatal("NUL leaked")
			}
		}
		// Re-parsing the same bytes is deterministic.
		again, _ := ParseBytes(b, DialectShared)
		if !again.Equal(snap) {
			t.Fatal("non-deterministic parse")
		}
	})
}

func TestC_HOT_006_missing_valid_corrupt_rejected(t *testing.T) {
	dir := t.TempDir()

	// Missing file: valid empty snapshot, not nil.
	snap, err := ParseFile(filepath.Join(dir, "absent.env"))
	if err != nil || snap == nil || len(snap) != 0 {
		t.Fatalf("missing file: %v %v", snap, err)
	}
	// A path below a regular file (ENOTDIR) also reads as missing.
	write(t, filepath.Join(dir, "file"), "x")
	if snap, err = ParseFile(filepath.Join(dir, "file", "child.env")); err != nil || snap == nil || len(snap) != 0 {
		t.Fatalf("ENOTDIR path: %v %v", snap, err)
	}
	// Empty and comments-only files are valid empty snapshots.
	write(t, filepath.Join(dir, "empty"), "")
	write(t, filepath.Join(dir, "comments"), "# only\n\n")
	for _, n := range []string{"empty", "comments"} {
		if snap, err = ParseFile(filepath.Join(dir, n)); err != nil || snap == nil || len(snap) != 0 {
			t.Fatalf("%s: %v %v", n, snap, err)
		}
	}

	// NUL byte -> binary/corrupt; the NUL check precedes the UTF-8 check.
	write(t, filepath.Join(dir, "nul"), "NVIDIA_API_KEY=x\x00\xff\xfebinary")
	snap, err = ParseFile(filepath.Join(dir, "nul"))
	if snap != nil || err == nil || err.Error() != "binary/corrupt content (NUL byte)" {
		t.Fatalf("NUL file: %v %v", snap, err)
	}
	// Non-UTF-8 without NUL.
	write(t, filepath.Join(dir, "bin"), "A=\xff\xfe\n")
	snap, err = ParseFile(filepath.Join(dir, "bin"))
	if snap != nil || err == nil || err.Error() != "undecodable content (non-UTF-8)" {
		t.Fatalf("non-UTF-8 file: %v %v", snap, err)
	}
	// Read error: a directory cannot be read as a file.
	snap, err = ParseFile(dir)
	if snap != nil || err == nil || !strings.HasPrefix(err.Error(), "read error: ") {
		t.Fatalf("directory: %v %v", snap, err)
	}
	// A UTF-8 BOM is not stripped: the first name carries U+FEFF.
	write(t, filepath.Join(dir, "bom"), "\xef\xbb\xbfFIRST=1\nSECOND=2\n")
	snap, err = ParseFile(filepath.Join(dir, "bom"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := snap["FIRST"]; ok || snap["\xef\xbb\xbfFIRST"] != "1" || snap["SECOND"] != "2" {
		t.Fatalf("BOM handling: %q", snap)
	}
}
