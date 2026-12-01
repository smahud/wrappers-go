// Parity: nvidia-python/src/main.py:651-693; nous/src/main.py:113-143; openrouter/src/main.py:313-343; common/compat.py:51-77 | AUTH-018, KEYPOOL-048, DEPLOY-031, HOT-032, CONTRACT-036, CONTRACT-038
package app

import (
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/smahud/wrappers-go/internal/envfile"
)

// ConfigError is a startup validation failure: the validator already printed its "ERROR" line to the
// output stream, the process exits with code 1.
type ConfigError struct{ Msg string }

func (e *ConfigError) Error() string { return e.Msg }

func fail(out io.Writer, msg string) error {
	fmt.Fprintf(out, "❌ ERROR: %s\n", msg)
	return &ConfigError{Msg: msg}
}

// ValidateCompat is common.compat.validate_compat_layer: RESPONSES_UPSTREAM_MODE (auto, native, chat;
// empty means auto) is checked first, then COMPATIBILITY_LAYER (1, 2, 3 or empty). The messages carry
// the Python repr of the offending value.
func ValidateCompat(env *envfile.View) error {
	mode := strings.ToLower(envfile.PyStrip(env.Get("RESPONSES_UPSTREAM_MODE")))
	if mode == "" {
		mode = "auto"
	}
	if mode != "auto" && mode != "native" && mode != "chat" {
		return &ConfigError{Msg: "RESPONSES_UPSTREAM_MODE must be auto, native or chat, got " + envfile.PyRepr(mode) +
			". Auto prefers native Responses and permits Chat only for an unsupported endpoint."}
	}
	raw := envfile.PyStrip(env.Get("COMPATIBILITY_LAYER"))
	if raw == "" || raw == "1" || raw == "2" || raw == "3" {
		return nil
	}
	return &ConfigError{Msg: "COMPATIBILITY_LAYER must be 1 (OpenAI), 2 (Anthropic) or 3 (Auto), got " + envfile.PyRepr(raw) +
		". Set it explicitly or remove it (defaults to 1)."}
}

func compatStep(env *envfile.View, out io.Writer) error {
	if err := ValidateCompat(env); err != nil {
		return fail(out, err.Error())
	}
	return nil
}

func portStep(env *envfile.View, out io.Writer, portVar string, def int64) error {
	port, err := env.Int(portVar, def)
	if err != nil {
		return fail(out, "LISTEN_PORT must be an integer")
	}
	if port < 1024 || port > 65535 {
		return fail(out, fmt.Sprintf("Invalid port %d", port))
	}
	return nil
}

// ValidateCompatOnly is the part of startup validation every wrapper performs even when its
// validate_config() is not on the startup path (the compatibility initialiser re-validates it):
// an invalid COMPATIBILITY_LAYER or RESPONSES_UPSTREAM_MODE exits 1.
func ValidateCompatOnly(env *envfile.View, out io.Writer) error { return compatStep(env, out) }

// ValidateNvidia is nvidia validate_config(): compat layer; then NVIDIA_API_KEY or any
// NVIDIA_API_KEY_<digits> with a non-empty value, and a non-empty BEARER_TOKEN (no DISABLE_AUTH or
// REQUIRE_AUTH exemption; whitespace-only counts as present) else "Missing required environment
// variables: NVIDIA_API_KEY(_N)?, BEARER_TOKEN"; then LISTEN_PORT must be an integer in 1024..65535;
// on success it prints "✅ Configuration validated successfully" (only nvidia does).
func ValidateNvidia(env *envfile.View, out io.Writer) error {
	if err := compatStep(env, out); err != nil {
		return err
	}
	hasKey := env.Get("NVIDIA_API_KEY") != ""
	if !hasKey {
		for _, name := range env.Names() {
			if isNvidiaIndexedKey(name) && env.Get(name) != "" {
				hasKey = true
				break
			}
		}
	}
	var missing []string
	if !hasKey {
		missing = append(missing, "NVIDIA_API_KEY(_N)?")
	}
	if env.Get("BEARER_TOKEN") == "" {
		missing = append(missing, "BEARER_TOKEN")
	}
	if len(missing) > 0 {
		return fail(out, "Missing required environment variables: "+strings.Join(missing, ", "))
	}
	if err := portStep(env, out, "LISTEN_PORT", 9101); err != nil {
		return err
	}
	fmt.Fprintln(out, "✅ Configuration validated successfully")
	return nil
}

// isNvidiaIndexedKey is re.match(r'^NVIDIA_API_KEY_\d+$', name).
func isNvidiaIndexedKey(name string) bool {
	const p = "NVIDIA_API_KEY_"
	if !strings.HasPrefix(name, p) || len(name) == len(p) {
		return false
	}
	for _, r := range name[len(p):] {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// ValidateNous is nous validate_config(): compat layer; NOUS_API_KEY_1 and BEARER_TOKEN (both
// unconditional, plain truthiness); LISTEN_PORT (default 9102). The original never calls it on the
// uvicorn path, so the nous service wires ValidateCompatOnly into its Spec instead and boots with zero
// keys; this validator exists for the explicit configuration check and for tests (DEPLOY-031).
func ValidateNous(env *envfile.View, out io.Writer) error {
	if err := compatStep(env, out); err != nil {
		return err
	}
	var missing []string
	for _, v := range []string{"NOUS_API_KEY_1", "BEARER_TOKEN"} {
		if env.Get(v) == "" {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 {
		return fail(out, "Missing required environment variables: "+strings.Join(missing, ", "))
	}
	return portStep(env, out, "LISTEN_PORT", 9102)
}

// ValidateOpenRouter is openrouter validate_config(): compat layer; OPENROUTER_API_KEY_1 and
// BEARER_TOKEN, each waived when DISABLE_AUTH is ANY non-empty string (even "false"; the key
// requirement is waived too); LISTEN_PORT (default 9103). The original calls it only from main()
// (python -m), not from the systemd uvicorn path.
func ValidateOpenRouter(env *envfile.View, out io.Writer) error {
	if err := compatStep(env, out); err != nil {
		return err
	}
	disabled := env.Get("DISABLE_AUTH") != ""
	var missing []string
	for _, v := range []string{"OPENROUTER_API_KEY_1", "BEARER_TOKEN"} {
		if env.Get(v) == "" && !disabled {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 && !disabled {
		return fail(out, "Missing required environment variables: "+strings.Join(missing, ", "))
	}
	return portStep(env, out, "LISTEN_PORT", 9103)
}
