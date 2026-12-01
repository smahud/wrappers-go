// Parity: common/env_reload.py:58-68; nvidia-python/src/main.py:1158-1163; openrouter/src/main.py:251-259; nous/src/main.py:462-496 | HOT-002, HOT-003, HOT-004
package envfile

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
)

// Environment variable names owned by the env-file machinery.
const (
	VarEnvFile    = "WRAPPER_ENV_FILE"
	VarSkipDotenv = "WRAPPER_SKIP_DOTENV"
)

// SkipDotenvTruthy is common.env_reload.skip_dotenv_requested: value.strip().lower() in
// (1, true, yes, on). It governs the reload SERVICE (HOT-004).
func SkipDotenvTruthy(v string) bool {
	switch strings.ToLower(pyStrip(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// SkipDotenvWrapperLevel is the check the per-wrapper start_env_watcher performs before it creates a
// service: value.lower() in (1, true, yes, on) WITHOUT strip (so " yes " reaches the service, whose own
// stripped check then disables it).
func SkipDotenvWrapperLevel(v string) bool {
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// SkipDotenvBoot is the boot-time check: the boot load is skipped only when the value lower-cased is
// exactly "true" (no strip, not the truthy set; HOT-003/HOT-004).
func SkipDotenvBoot(v string) bool { return strings.ToLower(v) == "true" }

// ExpandUser is pathlib.Path.expanduser for "~" and "~/..." (HOME, then the user database) and
// "~name/...". Anything else, or an expansion that cannot be resolved, is returned unchanged.
func ExpandUser(home func() string, p string) string {
	if !strings.HasPrefix(p, "~") {
		return p
	}
	sep := strings.IndexByte(p, '/')
	var name, rest string
	if sep < 0 {
		name, rest = p[1:], ""
	} else {
		name, rest = p[1:sep], p[sep:]
	}
	var base string
	if name == "" {
		if home != nil {
			base = home()
		}
		if base == "" {
			if u, err := user.Current(); err == nil {
				base = u.HomeDir
			}
		}
	} else if u, err := user.Lookup(name); err == nil {
		base = u.HomeDir
	}
	if base == "" {
		return p
	}
	return strings.TrimRight(base, "/") + rest
}

// ResolvePath is resolve_env_path(default): WRAPPER_ENV_FILE (stripped, expanduser) when set and
// non-blank, otherwise the provider default (HOT-002). get reads the environment being resolved.
func ResolvePath(get func(string) string, def string) string {
	if o := pyStrip(get(VarEnvFile)); o != "" {
		return filepath.Clean(ExpandUser(func() string { return get("HOME") }, o))
	}
	return filepath.Clean(def)
}

// BootSpec describes the boot-time .env load of one wrapper (HOT-003).
type BootSpec struct {
	// Defaults are the files loaded in order when WRAPPER_ENV_FILE is unset: nvidia the service .env,
	// openrouter the service .env then the working-directory .env, nous ".env" (cwd) then "~/.env".
	Defaults []string
	// Dialect selects the line grammar: DialectDotenv for nvidia and openrouter (python-dotenv
	// load_dotenv), DialectNousBoot for nous, DialectShared otherwise.
	Dialect Dialect
}

// BootResult reports what the boot load did.
type BootResult struct {
	// View is the effective boot environment (OS values win over file values, setdefault semantics).
	View *View
	// Skipped is true when WRAPPER_SKIP_DOTENV was exactly "true" in the OS environment.
	Skipped bool
	// Loaded lists the files that existed and were parsed.
	Loaded []string
	// Problems lists files that could not be parsed (corrupt/unreadable); they are skipped, never fatal.
	Problems []error
}

// Boot builds the boot environment from the OS environment ("NAME=value" entries) and the dotenv
// files: a real OS variable always wins over the file (setdefault). WRAPPER_ENV_FILE (when set and
// non-blank) replaces the default file list. WRAPPER_SKIP_DOTENV is evaluated against the OS
// environment only and skips the load when it lower-cases to exactly "true".
func Boot(environ []string, spec BootSpec) BootResult {
	base := FromEnviron(environ)
	env := base.Map()
	res := BootResult{}
	if SkipDotenvBoot(env[VarSkipDotenv]) {
		res.Skipped = true
		res.View = &View{vars: env}
		return res
	}
	get := func(n string) string { return env[n] }
	var files []string
	if o := pyStrip(get(VarEnvFile)); o != "" {
		files = []string{ExpandUser(func() string { return get("HOME") }, o)}
	} else {
		for _, d := range spec.Defaults {
			files = append(files, ExpandUser(func() string { return get("HOME") }, d))
		}
	}
	// Variables present in the OS environment are never overridden, but variables set by an earlier
	// file in this same loop are also "already set" for later files (os.environ.setdefault).
	for _, f := range files {
		if _, err := os.Stat(f); err != nil {
			continue
		}
		snap, err := ParseFileEnv(f, spec.Dialect, func(n string) (string, bool) { v, ok := env[n]; return v, ok })
		if err != nil {
			res.Problems = append(res.Problems, err)
			continue
		}
		res.Loaded = append(res.Loaded, f)
		for k, v := range snap {
			if _, ok := env[k]; !ok {
				env[k] = v
			}
		}
	}
	res.View = &View{vars: env}
	return res
}
