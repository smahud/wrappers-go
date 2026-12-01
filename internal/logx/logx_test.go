// Parity: common/logging_utils.py:20-86; common/middleware.py:124-139; nvidia-python/src/key_pool.py:183-185 | LOG-001, LOG-002, LOG-003, LOG-004, AUTH-045, HOT-040
package logx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var fixed = time.Date(2026, 12, 1, 10, 11, 12, 345_000_000, time.UTC)

func fixedNow() time.Time { return fixed }

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

func TestC_LOG_001_plain_format_and_level(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "sub", "w.log")
	var stdout bytes.Buffer

	// nvidia style: bracket text is the record's logger name; file and stdout both receive the line.
	root := Setup(Config{File: logFile, Stdout: &stdout, Now: fixedNow})
	root.Logger("wrapper-nvidia").Infof("hello %s %d", "world", 7)
	root.Logger("wrapper.env_reload").Warnf("careful")
	root.Logger("wrapper-nvidia").Debugf("dropped at INFO root level")
	_ = root.Close()

	want := fixed.Local().Format("2006-01-02 15:04:05") + ",345"
	exp := want + " [wrapper-nvidia] hello world 7\n" + want + " [wrapper.env_reload] careful\n"
	if got := stdout.String(); got != exp {
		t.Fatalf("stdout = %q, want %q", got, exp)
	}
	if got := readFile(t, logFile); got != exp {
		t.Fatalf("file = %q, want %q", got, exp)
	}

	// nous/openrouter style: fixed label overrides the logger name for every record.
	stdout.Reset()
	root = Setup(Config{Label: "nous", File: filepath.Join(dir, "n.log"), Stdout: &stdout, Now: fixedNow})
	root.Logger("wrapper-nous").Infof("x")
	root.Logger("wrapper.env_reload").Infof("y")
	_ = root.Close()
	if got := stdout.String(); got != want+" [nous] x\n"+want+" [nous] y\n" {
		t.Fatalf("labelled stdout = %q", got)
	}

	// asctime shape with the real clock: 'YYYY-MM-DD HH:MM:SS,mmm [name] msg'.
	stdout.Reset()
	root = Setup(Config{Stdout: &stdout})
	root.Logger("wrapper-openrouter").Infof("shape")
	re := regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2},\d{3} \[wrapper-openrouter\] shape\n$`)
	if !re.MatchString(stdout.String()) {
		t.Fatalf("line %q does not match the asctime format", stdout.String())
	}

	// A nil logger discards without panicking.
	Discard().Infof("nothing")
}

func TestC_LOG_002_json_mode(t *testing.T) {
	if !JSONEnabled("1") || !JSONEnabled("true") || !JSONEnabled("YES") || !JSONEnabled("True") {
		t.Fatal("1/true/yes (any case) must enable JSON mode")
	}
	for _, v := range []string{"", "0", "false", "on", " true", "y"} {
		if JSONEnabled(v) {
			t.Fatalf("%q must not enable JSON mode (lower() in (1,true,yes), no strip)", v)
		}
	}

	dir := t.TempDir()
	logFile := filepath.Join(dir, "j.log")
	var stdout bytes.Buffer
	root := Setup(Config{JSON: true, File: logFile, Stdout: &stdout, Now: fixedNow})
	root.Logger("wrapper-nvidia").Infof("héllo \"quoted\" ✓\nline2\t%d", 5)
	root.Logger("wrapper.env_reload").Warnf("w")
	root.Logger("x").Errorf("e")
	_ = root.Close()

	golden := `{"ts": "2026-12-01T10:11:12Z", "level": "INFO", "logger": "wrapper-nvidia", "msg": "héllo \"quoted\" ✓\nline2\t5"}` + "\n" +
		`{"ts": "2026-12-01T10:11:12Z", "level": "WARNING", "logger": "wrapper.env_reload", "msg": "w"}` + "\n" +
		`{"ts": "2026-12-01T10:11:12Z", "level": "ERROR", "logger": "x", "msg": "e"}` + "\n"
	if stdout.String() != golden || readFile(t, logFile) != golden {
		t.Fatalf("json output differs from golden:\nstdout=%q\nfile=%q", stdout.String(), readFile(t, logFile))
	}
	// Every line parses as one JSON object with the key order ts, level, logger, msg; non-ASCII is raw.
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		var m map[string]interface{}
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not JSON: %q: %v", line, err)
		}
		ts := strings.Index(line, `"ts"`)
		lv := strings.Index(line, `"level"`)
		lg := strings.Index(line, `"logger"`)
		ms := strings.Index(line, `"msg"`)
		if !(ts < lv && lv < lg && lg < ms) {
			t.Fatalf("key order wrong in %q", line)
		}
	}
	if !strings.Contains(stdout.String(), "✓") || strings.Contains(stdout.String(), "\\u2713") {
		t.Fatal("ensure_ascii=False: non-ASCII must pass through unescaped")
	}
	// JSON mode ignores the plain label.
	stdout.Reset()
	root = Setup(Config{JSON: true, Label: "nous", Stdout: &stdout, Now: fixedNow})
	root.Logger("wrapper-nous").Infof("z")
	if !strings.Contains(stdout.String(), `"logger": "wrapper-nous"`) {
		t.Fatalf("json logger name must be the record's: %q", stdout.String())
	}
	// Control characters use \u00XX like json.dumps.
	if got := FormatJSON(fixed, Info, "n", "a\x01b\x7f"); !strings.Contains(got, `"a\u0001b`+"\x7f"+`"`) {
		t.Fatalf("control escape: %q", got)
	}
}

func TestC_LOG_003_file_location_rotation_fallbacks(t *testing.T) {
	dir := t.TempDir()

	// Parent directory is created automatically.
	deep := filepath.Join(dir, "a", "b", "c.log")
	r := Setup(Config{File: deep, Stdout: nil, Now: fixedNow})
	r.Logger("x").Infof("hi")
	if r.FilePath() != deep || !strings.Contains(readFile(t, deep), "[x] hi") {
		t.Fatalf("log file not created under a new parent dir (path=%q)", r.FilePath())
	}
	_ = r.Close()

	// Unwritable LOG_FILE: a regular file blocks the directory, so the fallback path is used.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fallback := filepath.Join(dir, "fallback.log")
	var out bytes.Buffer
	r = Setup(Config{File: filepath.Join(blocker, "x.log"), FallbackFile: fallback, Stdout: &out, Now: fixedNow})
	r.Logger("x").Infof("to fallback")
	if r.FilePath() != fallback || r.FileErr() != nil {
		t.Fatalf("expected fallback %q, got %q err=%v", fallback, r.FilePath(), r.FileErr())
	}
	if !strings.Contains(readFile(t, fallback), "to fallback") || !strings.Contains(out.String(), "to fallback") {
		t.Fatal("fallback file and stdout must both receive the record")
	}
	_ = r.Close()

	// Neither path writable: no crash, stdout only, error is reported.
	out.Reset()
	r = Setup(Config{File: filepath.Join(blocker, "x.log"), FallbackFile: filepath.Join(blocker, "y.log"), Stdout: &out, Now: fixedNow})
	r.Logger("x").Infof("stdout only")
	if r.FilePath() != "" || r.FileErr() == nil || !strings.Contains(out.String(), "stdout only") {
		t.Fatalf("unwritable log must degrade to stdout (path=%q err=%v out=%q)", r.FilePath(), r.FileErr(), out.String())
	}
	_ = r.Close()

	// Rotation (RotatingFileHandler): bounded size, backupCount files, oldest dropped.
	rot := filepath.Join(dir, "rot.log")
	r = Setup(Config{File: rot, Rotate: true, MaxBytes: 200, BackupCount: 2, Now: fixedNow})
	for i := 0; i < 30; i++ {
		r.Logger("rot").Infof("record number %02d padding padding", i)
	}
	_ = r.Close()
	for _, p := range []string{rot, rot + ".1", rot + ".2"} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatalf("expected %s: %v", p, err)
		}
		if st.Size() > 200 {
			t.Fatalf("%s is %d bytes, rotation bound is 200", p, st.Size())
		}
	}
	if _, err := os.Stat(rot + ".3"); err == nil {
		t.Fatal("backupCount=2 must not keep a third backup")
	}
	if !strings.Contains(readFile(t, rot), "record number 29") {
		t.Fatal("the newest record must be in the live file")
	}

	// nvidia: plain FileHandler without rotation grows past any bound.
	plain := filepath.Join(dir, "plain.log")
	r = Setup(Config{File: plain, Rotate: false, MaxBytes: 50, BackupCount: 2, Now: fixedNow})
	for i := 0; i < 10; i++ {
		r.Logger("p").Infof("record number %02d padding padding", i)
	}
	_ = r.Close()
	if _, err := os.Stat(plain + ".1"); err == nil {
		t.Fatal("non-rotating handler created a backup")
	}
	if st, _ := os.Stat(plain); st.Size() <= 50 {
		t.Fatal("non-rotating handler must keep growing")
	}
	if DefaultMaxBytes != 52428800 || DefaultBackupCount != 3 {
		t.Fatal("rotation defaults must be 50 MiB and 3 backups")
	}
}

func TestC_LOG_004_hygiene_helpers(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"plain", "plain"},
		{"a\r\nb", "ab"},
		{"x\x00y\x1fz\x7f", "xyz"},
		{"  padded \t", "padded"},
		{"Bearer abc\r\nX-Injected: 1", "Bearer abcX-Injected: 1"},
		{"héllo", "héllo"},
	}
	for _, c := range cases {
		if got := SanitizeHeaderValue(c.in); got != c.want {
			t.Errorf("SanitizeHeaderValue(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := KeyPrefix("nvapi-secret-key-material"); got != "nvapi-..." {
		t.Fatalf("KeyPrefix = %q", got)
	}
	if KeyPrefix("") != "unknown" || KeyPrefix("abc") != "abc..." || KeyPrefix("ééééééé") != "éééééé..." {
		t.Fatal("KeyPrefix edge cases")
	}

	// Canary: formatting through the logger never adds anything that was not in the message, and the
	// helpers expose at most 6 characters of key material.
	const canary = "CANARY-SECRET-TOKEN-0123456789"
	var out bytes.Buffer
	root := Setup(Config{Stdout: &out, Now: fixedNow})
	l := root.Logger("wrapper-test")
	l.Infof("request %s %s", "POST", "/v1/chat/completions")
	l.Warnf("%s", KeyPrefix(canary))
	if strings.Contains(out.String(), canary) || strings.Contains(out.String(), canary[:7]) {
		t.Fatalf("canary leaked into log output: %q", out.String())
	}
}

// AUTH-045 is covered here only for its message-text half: the exact log lines of the auth/guard events
// and the guarantee that logx adds no token. The half that proves a failing request actually emits these
// lines belongs to the middleware owners (WP06 httpx auth/body guard, WP15 openrouter management, WP22,
// WP23, WP24) and is recorded as a partial waiver in testdata/waivers/WP03.json. The name deliberately
// does not claim the whole ID.
func TestAUTH_045_message_text_half_log_lines_carry_no_secrets(t *testing.T) {
	cases := []struct{ got, want string }{
		{AuthUnsetRefusing("BEARER_TOKEN", "/v1/models"),
			"[auth] BEARER_TOKEN is unset and REQUIRE_AUTH=true — refusing request to /v1/models. Configure BEARER_TOKEN or set REQUIRE_AUTH=false to serve open."},
		{AuthUnsetRefusing("BEARER_TOKEN", ""),
			"[auth] BEARER_TOKEN is unset and REQUIRE_AUTH=true — refusing request. Configure BEARER_TOKEN or set REQUIRE_AUTH=false to serve open."},
		{AuthUnsetOpen("BEARER_TOKEN", "/v1/models"), "[auth] BEARER_TOKEN unset and REQUIRE_AUTH=false — serving /v1/models OPEN (insecure)"},
		{AuthUnsetOpen("BEARER_TOKEN", ""), "[auth] BEARER_TOKEN unset and REQUIRE_AUTH=false — serving OPEN (insecure)"},
		{AuthNvidiaRefusing("/v1/chat/completions"), "[auth] BEARER_TOKEN unset and REQUIRE_AUTH=true — refusing /v1/chat/completions"},
		{AuthNvidiaOpen("/v1/chat/completions"), "[auth] BEARER_TOKEN unset and REQUIRE_AUTH=false — serving /v1/chat/completions OPEN (insecure)"},
		{AuthOpenRouterRefusing(false, "/v1/models"), "[auth] no bearer token configured and REQUIRE_AUTH=true — refusing request to /v1/models"},
		{AuthOpenRouterRefusing(true, "/api/v1/keys"), "[auth] no management token configured (management never fails open) — refusing request to /api/v1/keys"},
		{AuthOpenRouterOpen("/v1/models"), "[auth] token unset and REQUIRE_AUTH=false — serving /v1/models OPEN (insecure)"},
		{AuthNonLoopbackManagement("203.0.113.9", "/api/v1/keys"), "[auth] rejecting non-loopback management request from 203.0.113.9 to /api/v1/keys"},
		{AuthNonLoopbackManagement("", "/api/v1/keys"), "[auth] rejecting non-loopback management request from None to /api/v1/keys"},
		{BodyGuardReject("/v1/messages", "list"), "[body-guard] rejecting non-object JSON body on /v1/messages (list)"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("got  %q\nwant %q", c.got, c.want)
		}
	}
	// The builders take no token argument; a token used in a request cannot appear in any line.
	const token = "sk-client-token-SHOULD-NEVER-APPEAR"
	var out bytes.Buffer
	root := Setup(Config{Stdout: &out, Now: fixedNow})
	l := root.Logger("wrapper")
	l.Errorf("%s", AuthUnsetRefusing("BEARER_TOKEN", "/v1/models"))
	l.Warnf("%s", AuthNonLoopbackManagement("10.0.0.1", "/x"))
	l.Warnf("%s", BodyGuardReject("/x", "str"))
	if strings.Contains(out.String(), token) || strings.Contains(fmt.Sprint(cases), token) {
		t.Fatal("token leaked")
	}
	// The plain format prints no level token (so no line can be mistaken for another level) and keeps
	// the three events as three lines in order.
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "[wrapper] [auth] BEARER_TOKEN is unset") ||
		!strings.Contains(lines[1], "[auth] rejecting non-loopback") || !strings.Contains(lines[2], "[body-guard] rejecting") {
		t.Fatalf("unexpected plain output: %q", out.String())
	}
	// The JSON format carries the severity: the refusal is an ERROR, the two rejections are WARNINGs.
	var jout bytes.Buffer
	jl := Setup(Config{JSON: true, Stdout: &jout, Now: fixedNow}).Logger("wrapper")
	jl.Errorf("%s", AuthUnsetRefusing("BEARER_TOKEN", "/v1/models"))
	jl.Warnf("%s", AuthNonLoopbackManagement("10.0.0.1", "/x"))
	jl.Warnf("%s", BodyGuardReject("/x", "str"))
	jlines := strings.Split(strings.TrimRight(jout.String(), "\n"), "\n")
	if len(jlines) != 3 || !strings.Contains(jlines[0], `"level": "ERROR"`) ||
		!strings.Contains(jlines[1], `"level": "WARNING"`) || !strings.Contains(jlines[2], `"level": "WARNING"`) {
		t.Fatalf("unexpected json severities: %q", jout.String())
	}
	if strings.Contains(jout.String(), token) {
		t.Fatal("token leaked into the json log")
	}
}
