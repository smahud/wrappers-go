// Parity: nvidia-python/src/main.py:651-693; nous/src/main.py:113-143; openrouter/src/main.py:313-343; common/compat.py:51-77 | AUTH-018, KEYPOOL-048, DEPLOY-031, HOT-032
package app

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
)

func view(kv ...string) *envfile.View {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return envfile.NewView(m)
}

func validate(t *testing.T, fn func(*envfile.View, *bytes.Buffer) error, v *envfile.View) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := fn(v, &out)
	return out.String(), err
}

func nvidia(v *envfile.View, b *bytes.Buffer) error     { return ValidateNvidia(v, b) }
func nous(v *envfile.View, b *bytes.Buffer) error       { return ValidateNous(v, b) }
func openrouter(v *envfile.View, b *bytes.Buffer) error { return ValidateOpenRouter(v, b) }

func TestC_AUTH_018_startup_validation_requires_bearer_token(t *testing.T) {
	const miss = "❌ ERROR: Missing required environment variables: "
	// NVIDIA: (NVIDIA_API_KEY or NVIDIA_API_KEY_<n>) and BEARER_TOKEN, no DISABLE_AUTH exemption.
	out, err := validate(t, nvidia, view("NVIDIA_API_KEY", "k"))
	if err == nil || out != miss+"BEARER_TOKEN\n" {
		t.Fatalf("nvidia without token: %q %v", out, err)
	}
	out, err = validate(t, nvidia, view("BEARER_TOKEN", "t"))
	if err == nil || out != miss+"NVIDIA_API_KEY(_N)?\n" {
		t.Fatalf("nvidia without key: %q %v", out, err)
	}
	out, err = validate(t, nvidia, view("DISABLE_AUTH", "true", "REQUIRE_AUTH", "false"))
	if err == nil || out != miss+"NVIDIA_API_KEY(_N)?, BEARER_TOKEN\n" {
		t.Fatalf("nvidia exemption must not exist: %q %v", out, err)
	}
	// Single key, indexed key (digits only), empty values do not count.
	for name, v := range map[string]*envfile.View{
		"single":   view("NVIDIA_API_KEY", "k", "BEARER_TOKEN", "t"),
		"indexed":  view("NVIDIA_API_KEY_7", "k", "BEARER_TOKEN", "t"),
		"ws token": view("NVIDIA_API_KEY", "k", "BEARER_TOKEN", "   "), // whitespace-only is still "set"
	} {
		out, err = validate(t, nvidia, v)
		if err != nil || out != "✅ Configuration validated successfully\n" {
			t.Fatalf("%s: %q %v", name, out, err)
		}
	}
	for name, v := range map[string]*envfile.View{
		"empty key":      view("NVIDIA_API_KEY", "", "BEARER_TOKEN", "t"),
		"non-digit idx":  view("NVIDIA_API_KEY_A", "k", "BEARER_TOKEN", "t"),
		"bare underline": view("NVIDIA_API_KEY_", "k", "BEARER_TOKEN", "t"),
		"empty indexed":  view("NVIDIA_API_KEY_1", "", "BEARER_TOKEN", "t"),
	} {
		if _, err = validate(t, nvidia, v); err == nil {
			t.Fatalf("%s must fail", name)
		}
	}

	// NOUS: NOUS_API_KEY_1 and BEARER_TOKEN, both unconditional.
	out, err = validate(t, nous, view("DISABLE_AUTH", "1"))
	if err == nil || out != miss+"NOUS_API_KEY_1, BEARER_TOKEN\n" {
		t.Fatalf("nous: %q %v", out, err)
	}
	out, err = validate(t, nous, view("NOUS_API_KEY", "k", "BEARER_TOKEN", "t")) // NOUS_API_KEY alone is not enough
	if err == nil || out != miss+"NOUS_API_KEY_1\n" {
		t.Fatalf("nous bare key: %q %v", out, err)
	}
	if out, err = validate(t, nous, view("NOUS_API_KEY_1", "k", "BEARER_TOKEN", "t")); err != nil || out != "" {
		t.Fatalf("nous valid prints nothing: %q %v", out, err)
	}

	// OPENROUTER: OPENROUTER_API_KEY_1 and BEARER_TOKEN, each waived when DISABLE_AUTH is any non-empty value.
	out, err = validate(t, openrouter, view())
	if err == nil || out != miss+"OPENROUTER_API_KEY_1, BEARER_TOKEN\n" {
		t.Fatalf("openrouter: %q %v", out, err)
	}
	for _, d := range []string{"1", "true", "false", "anything"} { // even "false" waives (non-empty)
		if out, err = validate(t, openrouter, view("DISABLE_AUTH", d)); err != nil || out != "" {
			t.Fatalf("DISABLE_AUTH=%q waives both requirements: %q %v", d, out, err)
		}
	}
	if _, err = validate(t, openrouter, view("DISABLE_AUTH", "")); err == nil {
		t.Fatal("empty DISABLE_AUTH is falsy")
	}

	// Port check 1024..65535 on LISTEN_PORT (defaults 9101/9102/9103); "Invalid port <n>" / "must be an integer".
	for _, c := range []struct {
		fn   func(*envfile.View, *bytes.Buffer) error
		base []string
	}{
		{nvidia, []string{"NVIDIA_API_KEY", "k", "BEARER_TOKEN", "t"}},
		{nous, []string{"NOUS_API_KEY_1", "k", "BEARER_TOKEN", "t"}},
		{openrouter, []string{"OPENROUTER_API_KEY_1", "k", "BEARER_TOKEN", "t"}},
	} {
		for port, want := range map[string]string{"80": "Invalid port 80", "1023": "Invalid port 1023", "65536": "Invalid port 65536", "-5": "Invalid port -5", "0": "Invalid port 0",
			"abc": "LISTEN_PORT must be an integer", "": "LISTEN_PORT must be an integer", "99.5": "LISTEN_PORT must be an integer"} {
			out, err = validate(t, c.fn, view(append([]string{"LISTEN_PORT", port}, c.base...)...))
			if err == nil || !strings.HasPrefix(out, "❌ ERROR: "+want+"\n") {
				t.Errorf("LISTEN_PORT=%q: out=%q err=%v, want %q", port, out, err, want)
			}
		}
		for _, port := range []string{"1024", "65535", " 9101 ", "+8080"} {
			if _, err = validate(t, c.fn, view(append([]string{"LISTEN_PORT", port}, c.base...)...)); err != nil {
				t.Errorf("LISTEN_PORT=%q must be valid: %v", port, err)
			}
		}
	}
	_, err = validate(t, nvidia, view())
	if e, ok := err.(*ConfigError); !ok || e.Msg == "" {
		t.Fatalf("error type %T %v", err, err)
	}
}

func TestC_DEPLOY_031_validation_differs_per_wrapper(t *testing.T) {
	// Shared: invalid COMPATIBILITY_LAYER or RESPONSES_UPSTREAM_MODE -> "❌ ERROR: <msg>", with Python repr.
	for name, fn := range map[string]func(*envfile.View, *bytes.Buffer) error{"nvidia": nvidia, "nous": nous, "openrouter": openrouter,
		"compat-only": func(v *envfile.View, b *bytes.Buffer) error { return ValidateCompatOnly(v, b) }} {
		out, err := validate(t, fn, view("COMPATIBILITY_LAYER", "9"))
		want := "❌ ERROR: COMPATIBILITY_LAYER must be 1 (OpenAI), 2 (Anthropic) or 3 (Auto), got '9'. Set it explicitly or remove it (defaults to 1).\n"
		if err == nil || out != want {
			t.Fatalf("%s: %q %v", name, out, err)
		}
	}
	// RESPONSES_UPSTREAM_MODE is checked first, lower-cased in the message, stripped; empty means auto.
	out, err := validate(t, nvidia, view("RESPONSES_UPSTREAM_MODE", "  BOGUS ", "COMPATIBILITY_LAYER", "9"))
	want := "❌ ERROR: RESPONSES_UPSTREAM_MODE must be auto, native or chat, got 'bogus'. Auto prefers native Responses and permits Chat only for an unsupported endpoint.\n"
	if err == nil || out != want {
		t.Fatalf("mode check first: %q %v", out, err)
	}
	for _, ok := range []string{"", "auto", "NATIVE", " chat "} {
		if err := ValidateCompat(view("RESPONSES_UPSTREAM_MODE", ok)); err != nil {
			t.Errorf("RESPONSES_UPSTREAM_MODE=%q valid: %v", ok, err)
		}
	}
	for _, ok := range []string{"", "1", "2", "3", " 2 "} {
		if err := ValidateCompat(view("COMPATIBILITY_LAYER", ok)); err != nil {
			t.Errorf("COMPATIBILITY_LAYER=%q valid: %v", ok, err)
		}
	}
	for _, bad := range []string{"0", "4", "openai", "1.0"} {
		if err := ValidateCompat(view("COMPATIBILITY_LAYER", bad)); err == nil {
			t.Errorf("COMPATIBILITY_LAYER=%q must be invalid", bad)
		}
	}
	// The success line is printed only by nvidia.
	out, err = validate(t, nvidia, view("NVIDIA_API_KEY", "k", "BEARER_TOKEN", "t"))
	if err != nil || out != "✅ Configuration validated successfully\n" {
		t.Fatalf("nvidia success: %q %v", out, err)
	}
	// nous / openrouter validate_config are NOT on the uvicorn path: the presets only run the compat check,
	// so those services boot with zero keys and no token.
	if Nous().Validate == nil || Nvidia().Validate == nil {
		t.Fatal("presets must define validators")
	}
	for name, spec := range map[string]Spec{"nous": Nous(), "openrouter": OpenRouter()} {
		out, err = validate(t, func(v *envfile.View, b *bytes.Buffer) error { return spec.Validate(v, b) }, view())
		if err != nil || out != "" {
			t.Fatalf("%s preset must boot with zero keys and no token: %q %v", name, out, err)
		}
	}
	// openrouter main() path: the full validator exists for the python -m style start.
	if out, err = validate(t, openrouter, view()); err == nil {
		t.Fatalf("openrouter main() validator: %q", out)
	}
}

func TestC_KEYPOOL_048_startup_validation_vs_zero_key_runtime(t *testing.T) {
	dir := t.TempDir()
	envPath := dir + "/.env"
	writeEnv(t, envPath, "NVIDIA_API_KEY=fake-key-aaaaaaaaaaaaaaaaaa\nBEARER_TOKEN=tok\n")

	// nvidia: invalid startup configuration exits 1 with the message; nothing listens.
	spec := Nvidia()
	spec.Log.DefaultFile = ""
	spec.Build = okHandler()
	code, out := runToExit(t, spec, []string{"WRAPPER_ENV_FILE=" + dir + "/missing.env", "LISTEN_PORT=19999"})
	if code != 1 || !strings.Contains(out, "❌ ERROR: Missing required environment variables: NVIDIA_API_KEY(_N)?, BEARER_TOKEN") {
		t.Fatalf("nvidia startup: code=%d out=%q", code, out)
	}

	// nvidia with a valid configuration validates, serves, and a hot-reload to ZERO keys keeps the process
	// up (validate_config is boot-only and never re-run on reload; HOT-032).
	var poolMu sync.Mutex
	var pool []string
	setPool := func(k []string) { poolMu.Lock(); pool = k; poolMu.Unlock() }
	getPool := func() []string { poolMu.Lock(); defer poolMu.Unlock(); return pool }
	spec = Nvidia()
	spec.Log.DefaultFile = ""
	var zeroKeyCalls atomic.Int64
	var rtp atomic.Pointer[Runtime]
	base := okHandler()
	spec.Build = func(ctx context.Context, r *Runtime) (http.Handler, []Task, error) {
		rtp.Store(r)
		keys, _ := envfile.ScanKeys(envfile.Snapshot(r.Env.Load().Map()), `^NVIDIA_API_KEY(_\d+)?$`, 10)
		setPool(keys)
		r.OnReload(func(s envfile.Snapshot, v *envfile.View) error {
			k, _ := envfile.ScanKeys(s, `^NVIDIA_API_KEY(_\d+)?$`, 10)
			if len(k) == 0 {
				zeroKeyCalls.Add(1)
			}
			setPool(k)
			return nil
		})
		return base(ctx, r)
	}
	run := startApp(t, spec, []string{"WRAPPER_ENV_FILE=" + envPath}, "--host", "127.0.0.1", "--port", "0")
	run.waitListening()
	if !run.out.Has("✅ Configuration validated successfully") {
		t.Fatalf("nvidia success line missing: %q", run.out.String())
	}
	if len(getPool()) != 1 {
		t.Fatalf("boot pool = %v", getPool())
	}
	rt := rtp.Load()
	writeEnv(t, envPath, "# zero keys, token removed\n")
	waitFor(t, 5*time.Second, "zero-key reload", func() bool { return rt.ReloadStatus().Generation >= 1 })
	if len(getPool()) != 0 || zeroKeyCalls.Load() != 1 {
		t.Fatalf("pool after reload: %v", getPool())
	}
	if code, body := get(t, run.url("/")); code != 200 || body != "ok" {
		t.Fatalf("process must stay up and serve after a zero-key reload: %d %q", code, body)
	}
	if run.done.Load() {
		t.Fatal("process exited on a zero-key reload")
	}
	if st := rt.ReloadStatus(); st.LastResult != "ok" || st.Generation < 1 {
		t.Fatalf("status %+v", st)
	}

	// nous: boots with zero keys and no token (validate_config is never called on the uvicorn path).
	ns := Nous()
	ns.Log.DefaultFile = ""
	ns.Build = okHandler()
	nr := startApp(t, ns, []string{"WRAPPER_ENV_FILE=" + dir + "/none.env"}, "--host", "127.0.0.1", "--port", "0")
	if code, _ := get(t, nr.url("/")); code != 200 {
		t.Fatalf("nous zero-key boot: %d", code)
	}
}
