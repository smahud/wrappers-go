// Parity: tests/test_env_reload_hot_swap.py:106-110; nvidia-python/src/main.py:1158-1163; openrouter/src/main.py:251-259; nous/src/main.py:462-496 | HOT-002, HOT-003, HOT-004
package envfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestC_HOT_002_env_file_path_resolution(t *testing.T) {
	env := map[string]string{}
	get := func(n string) string { return env[n] }
	def := "/srv/provider/.env"

	if got := ResolvePath(get, def); got != def {
		t.Fatalf("unset -> default, got %q", got)
	}
	env["WRAPPER_ENV_FILE"] = ""
	if got := ResolvePath(get, def); got != def {
		t.Fatalf("empty counts as unset, got %q", got)
	}
	env["WRAPPER_ENV_FILE"] = " \t "
	if got := ResolvePath(get, def); got != def {
		t.Fatalf("whitespace-only counts as unset, got %q", got)
	}
	env["WRAPPER_ENV_FILE"] = "  /tmp/custom.env \n"
	if got := ResolvePath(get, def); got != "/tmp/custom.env" {
		t.Fatalf("override is stripped, got %q", got)
	}
	// Path.expanduser on the override.
	env["HOME"] = "/home/fake"
	env["WRAPPER_ENV_FILE"] = "~/conf/wrapper.env"
	if got := ResolvePath(get, def); got != "/home/fake/conf/wrapper.env" {
		t.Fatalf("expanduser, got %q", got)
	}
	env["WRAPPER_ENV_FILE"] = "~"
	if got := ResolvePath(get, def); got != "/home/fake" {
		t.Fatalf("bare ~, got %q", got)
	}
	// The same variable pins the boot load (HOT-003): see TestC_HOT_003.
}

func bootEnv(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		write(t, filepath.Join(dir, name), content)
	}
}

func TestC_HOT_003_boot_semantics_os_env_wins(t *testing.T) {
	dir := t.TempDir()
	bootEnv(t, dir, map[string]string{
		"service.env":  "FROM_FILE=file\nSHARED=file\nexport EXPORTED=1\n",
		"cwd.env":      "SHARED=cwd\nCWD_ONLY=cwd\n",
		"override.env": "ONLY_OVERRIDE=1\nSHARED=override\n",
	})
	service, cwd, override := filepath.Join(dir, "service.env"), filepath.Join(dir, "cwd.env"), filepath.Join(dir, "override.env")

	// nvidia: a real OS variable beats the file (setdefault); file-only variables are added.
	res := Boot([]string{"SHARED=os"}, BootSpec{Defaults: []string{service}})
	v := res.View
	if v.Get("SHARED") != "os" || v.Get("FROM_FILE") != "file" || v.Get("EXPORTED") != "1" {
		t.Fatalf("nvidia boot: SHARED=%q FROM_FILE=%q", v.Get("SHARED"), v.Get("FROM_FILE"))
	}
	if len(res.Loaded) != 1 || res.Skipped {
		t.Fatalf("loaded=%v skipped=%v", res.Loaded, res.Skipped)
	}

	// WRAPPER_ENV_FILE set: ONLY that file is loaded, the default files are not.
	res = Boot([]string{"WRAPPER_ENV_FILE=" + override}, BootSpec{Defaults: []string{service, cwd}})
	v = res.View
	if v.Get("ONLY_OVERRIDE") != "1" || v.Get("SHARED") != "override" {
		t.Fatalf("override boot: %q %q", v.Get("ONLY_OVERRIDE"), v.Get("SHARED"))
	}
	if _, ok := v.Lookup("FROM_FILE"); ok {
		t.Fatal("default files must not be loaded when WRAPPER_ENV_FILE is set")
	}
	// A blank override is unset.
	res = Boot([]string{"WRAPPER_ENV_FILE=  "}, BootSpec{Defaults: []string{service}})
	if res.View.Get("FROM_FILE") != "file" {
		t.Fatal("blank WRAPPER_ENV_FILE must fall back to the defaults")
	}
	// A missing override file loads nothing and is not an error.
	res = Boot([]string{"WRAPPER_ENV_FILE=" + filepath.Join(dir, "nope.env")}, BootSpec{Defaults: []string{service}})
	if len(res.Loaded) != 0 || len(res.Problems) != 0 || res.View.Len() != 1 {
		t.Fatalf("missing override: %+v", res)
	}

	// openrouter: service .env then the working-directory .env; both setdefault, earlier file wins.
	res = Boot(nil, BootSpec{Defaults: []string{service, cwd}})
	v = res.View
	if v.Get("SHARED") != "file" || v.Get("CWD_ONLY") != "cwd" || len(res.Loaded) != 2 {
		t.Fatalf("two-file boot: SHARED=%q CWD_ONLY=%q loaded=%v", v.Get("SHARED"), v.Get("CWD_ONLY"), res.Loaded)
	}

	// nous: private parser (no export handling), ".env" then "~/.env" with expanduser, setdefault each.
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	bootEnv(t, dir, map[string]string{"home/.env": "HOME_ONLY=h\nSHARED=home\nexport EXPORTED=x\n"})
	res = Boot([]string{"HOME=" + home}, BootSpec{Defaults: []string{service, "~/.env"}, Dialect: DialectNousBoot})
	v = res.View
	if v.Get("HOME_ONLY") != "h" || v.Get("SHARED") != "file" {
		t.Fatalf("nous boot: HOME_ONLY=%q SHARED=%q", v.Get("HOME_ONLY"), v.Get("SHARED"))
	}
	if _, ok := v.Lookup("EXPORTED"); ok {
		t.Fatal("nous private parser does not understand export; the name is 'export EXPORTED'")
	}
	if v.Get("export EXPORTED") != "1" {
		t.Fatal("nous: export prefix stays in the name")
	}

	// WRAPPER_SKIP_DOTENV skips the boot load only when lower() == 'true' exactly.
	for val, skipped := range map[string]bool{"true": true, "TRUE": true, "True": true, "1": false, "yes": false, "on": false, " true ": false, "": false} {
		res = Boot([]string{"WRAPPER_SKIP_DOTENV=" + val}, BootSpec{Defaults: []string{service}})
		if res.Skipped != skipped {
			t.Errorf("WRAPPER_SKIP_DOTENV=%q skipped=%v, want %v", val, res.Skipped, skipped)
		}
		if _, loaded := res.View.Lookup("FROM_FILE"); loaded == skipped {
			t.Errorf("WRAPPER_SKIP_DOTENV=%q file loaded=%v with skipped=%v", val, loaded, skipped)
		}
	}
	// The skip flag comes from the OS environment only: a flag inside the file cannot skip its own load.
	bootEnv(t, dir, map[string]string{"self.env": "WRAPPER_SKIP_DOTENV=true\nX=1\n"})
	res = Boot(nil, BootSpec{Defaults: []string{filepath.Join(dir, "self.env")}})
	if res.Skipped || res.View.Get("X") != "1" {
		t.Fatal("WRAPPER_SKIP_DOTENV is evaluated against the OS environment before the file load")
	}

	// A corrupt boot file is reported and skipped; it never fails boot.
	write(t, filepath.Join(dir, "bad.env"), "A=1\x00")
	res = Boot([]string{"K=v"}, BootSpec{Defaults: []string{filepath.Join(dir, "bad.env")}})
	if len(res.Problems) != 1 || res.View.Get("K") != "v" || res.View.Len() != 1 {
		t.Fatalf("corrupt boot file: %+v", res)
	}
	// The process environment is never touched.
	if _, ok := FromEnviron(ProcessEnviron()).Lookup("FROM_FILE"); ok {
		t.Fatal("boot must not mutate the process environment")
	}
}

func TestC_HOT_004_skip_dotenv_truthy_set_vs_exact_true(t *testing.T) {
	for _, v := range []string{"1", "true", "yes", "on", "TRUE", " yes ", "On", "\tYES\n"} {
		if !SkipDotenvTruthy(v) {
			t.Errorf("service-level skip must be truthy for %q", v)
		}
	}
	for _, v := range []string{"", "0", "false", "no", "off", "y", "truee", "2"} {
		if SkipDotenvTruthy(v) {
			t.Errorf("service-level skip must be false for %q", v)
		}
	}
	// Wrappers test .lower() without strip before creating a service.
	if !SkipDotenvWrapperLevel("TRUE") || SkipDotenvWrapperLevel(" yes ") || !SkipDotenvWrapperLevel("on") {
		t.Fatal("wrapper-level check: lower() in truthy set, no strip")
	}
	// Boot: exactly "true" (any case, no strip).
	if !SkipDotenvBoot("True") || SkipDotenvBoot("1") || SkipDotenvBoot(" true") {
		t.Fatal("boot check: lower() == 'true' exactly")
	}

	// The service honours the stripped truthy set: Start returns false, no goroutine, mode disabled,
	// and Stop keeps it disabled.
	f := newFixture(t, "A=1\n")
	skip := true
	svc := f.service(nil, func(c *Config) { c.SkipDotenv = func() bool { return skip } })
	svc.Initialize()
	if svc.Start() {
		t.Fatal("Start must return false when WRAPPER_SKIP_DOTENV is truthy")
	}
	if st := svc.Status(); st.Watcher != WatcherDisabled {
		t.Fatalf("watcher = %q", st.Watcher)
	}
	if !f.logs.Has("[env-reload] WRAPPER_SKIP_DOTENV set; hot reload disabled") {
		t.Fatalf("log line missing: %q", f.logs.String())
	}
	write(t, f.path, "A=2\n")
	settle()
	if svc.Generation() != 0 {
		t.Fatal("a disabled service never reloads by itself")
	}
	svc.Stop()
	if st := svc.Status(); st.Watcher != WatcherDisabled {
		t.Fatalf("stop after disable keeps 'disabled', got %q", st.Watcher)
	}
	// Default SkipDotenv reads WRAPPER_SKIP_DOTENV from the store (stripped truthy set).
	f2 := newFixture(t, "")
	f2.store.Publish(NewView(map[string]string{"WRAPPER_SKIP_DOTENV": " yes "}))
	s2 := NewService(Config{Path: f2.path, Store: f2.store})
	if s2.Start() || s2.Status().Watcher != WatcherDisabled {
		t.Fatal("default skip check must read the store")
	}
}
