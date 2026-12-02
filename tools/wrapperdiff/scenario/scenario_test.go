// Parity: docs/architecture/CORE_V2_DESIGN.md:297-306 (section 5.5 scenario record) | enabling WP09, owns no contract IDs
package scenario

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smahud/wrappers-go/tools/refcopy/refcopy"
)

const minimal = `{"service":"nous","keys":1,"requests":[{"path":"/health"}]}`

func TestParseFinalizesIDAndHashIsStable(t *testing.T) {
	a, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Parse([]byte(`{"requests":[{"path":"/health"}],"keys":1,"service":"nous"}`)) // member order differs
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != b.ID || !strings.HasPrefix(a.ID, "s-") || len(a.ID) != 18 {
		t.Fatalf("ids %q %q: same content must give the same 16 hex id", a.ID, b.ID)
	}
	if a.Hash() != b.Hash() || len(a.Hash()) != 64 {
		t.Fatal("hash must be a stable sha256 of the canonical JSON")
	}
	c, _ := Parse([]byte(`{"service":"nous","keys":2,"requests":[{"path":"/health"}]}`))
	if c.ID == a.ID || c.Hash() == a.Hash() {
		t.Fatal("different content must give a different id")
	}
	named, err := Parse([]byte(`{"id":"my-readable.id","service":"nous","requests":[{"path":"/x"}]}`))
	if err != nil || named.ID != "my-readable.id" {
		t.Fatalf("a readable id is kept: %v %v", named, err)
	}
	// the id is not part of the hash
	named2 := named.Clone()
	named2.ID = "other"
	if named.Hash() != named2.Hash() {
		t.Fatal("hash must not depend on the id")
	}
}

func TestFinalizeSortsAndDedupesContractsAndTags(t *testing.T) {
	s, err := Parse([]byte(`{"service":"nous","contracts":["B-002","A-001","B-002"],"tags":["z","a","a"],"requests":[{"path":"/x"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(s.Contracts, ",") != "A-001,B-002" || strings.Join(s.Tags, ",") != "a,z" {
		t.Fatalf("%v %v", s.Contracts, s.Tags)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := map[string]string{
		"unknown field":      `{"service":"nous","bogus":1,"requests":[{"path":"/x"}]}`,
		"unknown service":    `{"service":"dashboard","requests":[{"path":"/x"}]}`,
		"no requests":        `{"service":"nous","requests":[]}`,
		"relative path":      `{"service":"nous","requests":[{"path":"x"}]}`,
		"negative keys":      `{"service":"nous","keys":-1,"requests":[{"path":"/x"}]}`,
		"too many keys":      `{"service":"nous","keys":65,"requests":[{"path":"/x"}]}`,
		"bad contract id":    `{"service":"nous","contracts":["auth-1"],"requests":[{"path":"/x"}]}`,
		"credential env":     `{"service":"nous","env":{"NOUS_API_KEY_1":"k"},"requests":[{"path":"/x"}]}`,
		"token env":          `{"service":"nous","env":{"BEARER_TOKEN":"k"},"requests":[{"path":"/x"}]}`,
		"base url env":       `{"service":"nous","env":{"NOUS_BASE_URL":"http://x"},"requests":[{"path":"/x"}]}`,
		"pythonpath env":     `{"service":"nous","env":{"PYTHONPATH":"/root/wrapper"},"requests":[{"path":"/x"}]}`,
		"real key in file":   `{"service":"nous","env_file":{"NOUS_API_KEY_1":"sk-real"},"requests":[{"path":"/x"}]}`,
		"real key in event":  `{"service":"nous","env_file":{"A":"1"},"events":[{"after":0,"op":"write","file":{"NOUS_API_KEY_1":"nvapi-real"}}],"requests":[{"path":"/x"}]}`,
		"base url in file":   `{"service":"nous","env_file":{"NOUS_BASE_URL":"http://x"},"requests":[{"path":"/x"}]}`,
		"two bodies":         `{"service":"nous","requests":[{"path":"/x","json":{},"body":"x"}]}`,
		"invalid json body":  `{"service":"nous","requests":[{"path":"/x","json":}]}`,
		"event no file":      `{"service":"nous","requests":[{"path":"/x"}],"events":[{"after":0,"op":"delete"}]}`,
		"event bad op":       `{"service":"nous","env_file":{"A":"1"},"requests":[{"path":"/x"}],"events":[{"after":0,"op":"burn"}]}`,
		"event out of range": `{"service":"nous","env_file":{"A":"1"},"requests":[{"path":"/x"}],"events":[{"after":3,"op":"delete"}]}`,
		"bad fault":          `{"service":"nous","requests":[{"path":"/x"}],"upstream":[{"fault":"melt"}]}`,
		"bad id":             `{"id":"has space","service":"nous","requests":[{"path":"/x"}]}`,
		"trailing data":      minimal + ` {}`,
		// design 5.3 rule 1: a scenario may not point the service into the read-only reference tree
		"log file in ref":     `{"service":"nous","env":{"LOG_FILE":"/root/wrapper/x.log"},"requests":[{"path":"/x"}]}`,
		"db in ref":           `{"service":"nous","env":{"MODEL_STATE_DB":"/root/wrapper/runtime/m.db"},"requests":[{"path":"/x"}]}`,
		"tmpdir in ref":       `{"service":"nous","env":{"TMPDIR":"/root/wrapper"},"requests":[{"path":"/x"}]}`,
		"cache file in ref":   `{"service":"nous","env":{"NVIDIA_NIM_METADATA_CACHE_FILE":"/root/wrapper/c.json"},"requests":[{"path":"/x"}]}`,
		"path list in ref":    `{"service":"nous","env":{"EXTRA_DIRS":"/tmp/a:/root/wrapper/common"},"requests":[{"path":"/x"}]}`,
		"url names ref":       `{"service":"nous","env":{"X_URL":"file:///root/wrapper/a"},"requests":[{"path":"/x"}]}`,
		"dotdot path var":     `{"service":"nous","env":{"ALERT_OUTPUT_PATH":"../../../root/wrapper/a"},"requests":[{"path":"/x"}]}`,
		"env file in ref":     `{"service":"nous","env_file":{"EVENTS_FILE":"/root/wrapper/e.jsonl"},"requests":[{"path":"/x"}]}`,
		"event file in ref":   `{"service":"nous","env_file":{"A":"1"},"events":[{"after":0,"op":"write","file":{"AUTH_PATH":"/root/wrapper/auth"}}],"requests":[{"path":"/x"}]}`,
		"event raw names ref": `{"service":"nous","env_file":{"A":"1"},"events":[{"after":0,"op":"raw","raw":"LOG_FILE=/root/wrapper/l\n"}],"requests":[{"path":"/x"}]}`,
	}
	for name, body := range cases {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: must be rejected", name)
		}
	}
}

func TestEnvFileMayCarryFakeCredentials(t *testing.T) {
	s, err := Parse([]byte(`{"service":"nous","env_file":{"NOUS_API_KEY_1":"fake-nous-k1","BEARER_TOKEN":"t"},"requests":[{"path":"/x"}],
	 "events":[{"after":0,"op":"write","file":{"NOUS_API_KEY_1":"fake-nous-r1"}}]}`))
	if err != nil || s.EnvFile["NOUS_API_KEY_1"] != "fake-nous-k1" {
		t.Fatalf("%v %v", s, err)
	}
}

func TestTokenValue(t *testing.T) {
	s, _ := Parse([]byte(minimal))
	if s.TokenValue() != DefaultToken {
		t.Fatal("default token")
	}
	empty := ""
	s.Token = &empty
	if s.TokenValue() != "" {
		t.Fatal("an empty token means unset")
	}
}

func TestLoadPathsDirectoryWalkAndDuplicates(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.scn.json", `{"id":"one","service":"nous","requests":[{"path":"/x"}]}`)
	write("sub/b.scn.json", `[{"id":"two","service":"nous","requests":[{"path":"/x"}]},{"id":"three","service":"openrouter","requests":[{"path":"/y"}]}]`)
	write("sub/c.scn.jsonl", `{"id":"four","service":"nvidia-python","requests":[{"path":"/z"}]}`+"\n\n"+`{"id":"five","service":"nous","requests":[{"path":"/z"}]}`+"\n")
	write("selftest/s.scn.json", `{"id":"selftest-only","service":"nous","requests":[{"path":"/x"}]}`)
	write("vectors.json", `{"not":"a scenario"}`)
	write("notes.txt", `x`)
	ss, err := LoadPaths(dir)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range ss {
		ids = append(ids, s.ID)
	}
	if strings.Join(ids, ",") != "one,two,three,four,five" {
		t.Fatalf("ids %v (files without the .scn.json suffix are not scenarios)", ids)
	}
	// the self-test directory is loaded only when it is named explicitly
	if ss, err := LoadPaths(filepath.Join(dir, "selftest")); err != nil || len(ss) != 1 || ss[0].ID != "selftest-only" {
		t.Fatalf("an explicit self-test directory must load: %v %v", ss, err)
	}
	write("dup.scn.json", `{"id":"one","service":"nous","requests":[{"path":"/q"}]}`)
	if _, err := LoadPaths(dir); err == nil || !strings.Contains(err.Error(), "duplicate scenario id one") {
		t.Fatalf("duplicate ids must be an error, got %v", err)
	}
	write("bad.scn.json", `{"service":"nope"}`)
	_ = os.Remove(filepath.Join(dir, "dup.scn.json"))
	if _, err := LoadPaths(dir); err == nil {
		t.Fatal("a scenario file that fails to parse must be an error, not skipped")
	}
	// an explicit file is always loaded, whatever its name
	if ss, err := LoadPaths(filepath.Join(dir, "a.scn.json")); err != nil || len(ss) != 1 {
		t.Fatalf("%v %v", ss, err)
	}
}

func TestMarshalLineRoundTrip(t *testing.T) {
	s, _ := Parse([]byte(`{"service":"nous","keys":2,"env":{"A":"<&>"},"requests":[{"path":"/x","json":{"k":"<&>"}}]}`))
	line, err := MarshalLine(s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(string(line), "\n") || !strings.Contains(string(line), "<&>") {
		t.Fatalf("one line, no HTML escaping: %s", line)
	}
	back, err := Parse(line)
	if err != nil || back.ID != s.ID || back.Hash() != s.Hash() {
		t.Fatalf("round trip: %v %v", back, err)
	}
}

func TestEnvValuesMayUseTempPathsAndNeighbours(t *testing.T) {
	for _, body := range []string{
		`{"service":"nous","env":{"LOG_FILE":"/tmp/x/svc.log","MODEL_STATE_DB":"state.db","EXTRA":"/root/wrappers-go/x:/root/wrapper2"},"requests":[{"path":"/x"}]}`,
		`{"service":"nous","env":{"AUTH_PATH":"sub/dir/auth.json"},"requests":[{"path":"/x"}]}`,
	} {
		if _, err := Parse([]byte(body)); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// A symlink in a temp dir that points into the reference tree is caught by resolving the value.
func TestEnvValueSymlinkIntoReferenceIsRejected(t *testing.T) {
	if _, err := os.Stat(refcopy.Reference); err != nil {
		t.Skip("reference tree not present")
	}
	link := filepath.Join(t.TempDir(), "sneaky")
	if err := os.Symlink(refcopy.Reference, link); err != nil {
		t.Skip(err)
	}
	if err := CheckEnvValue("LOG_DIR", filepath.Join(link, "logs")); err == nil {
		t.Fatal("a path that resolves into the reference tree must be rejected")
	}
}
