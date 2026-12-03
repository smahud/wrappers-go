// Parity: nvidia-python/src/main.py:1366-1550 | NVIDIA-028, NVIDIA-029, TRANSLATIONS-023, TRANSLATIONS-035
package messages

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/smahud/wrappers-go/internal/jsonedit"
)

// ReasoningConfig represents a reasoning configuration for a model pattern.
type ReasoningConfig struct {
	Patterns              []string
	Mechanism             string
	Params                map[string]interface{}
	RequiresReasoning     bool
	Exclude               []string
	OptOutDefaultThinking bool
}

// reasoningConfigs mirrors Python's REASONING_CONFIGS (main.py:1366-1387).
var reasoningConfigs = []ReasoningConfig{
	{Patterns: []string{"deepseek-v4", "deepseek-r1", "deepseek-reasoner"}, Mechanism: "chat_template_kwargs", Params: map[string]interface{}{"enable_thinking": true, "thinking": true}, RequiresReasoning: true},
	{Patterns: []string{"deepseek-coder"}, Mechanism: "chat_template_kwargs", Params: map[string]interface{}{"enable_thinking": true}, RequiresReasoning: false},
	{Patterns: []string{"-reasoning", "reason"}, Mechanism: "chat_template_kwargs", Params: map[string]interface{}{"enable_thinking": true, "thinking": true}, RequiresReasoning: true},
	{Patterns: []string{"thinkingmachines", "inkling"}, Mechanism: "chat_template_kwargs", Params: map[string]interface{}{"enable_thinking": true}, RequiresReasoning: false},
	// Exclude non-chat qwen models
	{Patterns: []string{"qwen"}, Mechanism: "chat_template_kwargs", Params: map[string]interface{}{"enable_thinking": true}, RequiresReasoning: false, Exclude: []string{"qwen-image", "qwen-vl", "qwen2-vl"}},
	// GLM: opt_out_default_thinking = true
	{Patterns: []string{"glm"}, Mechanism: "chat_template_kwargs", Params: map[string]interface{}{"thinking": false}, RequiresReasoning: false, OptOutDefaultThinking: true},
	{Patterns: []string{"phi-4"}, Mechanism: "chat_template_kwargs", Params: map[string]interface{}{"enable_thinking": true}, RequiresReasoning: false},
	{Patterns: []string{"yi-"}, Mechanism: "chat_template_kwargs", Params: map[string]interface{}{"enable_thinking": true}, RequiresReasoning: false},
	{Patterns: []string{"llama-4", "llama-3.3-nemotron", "llama-3.1-nemotron"}, Mechanism: "chat_template_kwargs", Params: map[string]interface{}{"enable_thinking": true}, RequiresReasoning: false},
	{Patterns: []string{"gemma-3"}, Mechanism: "chat_template_kwargs", Params: map[string]interface{}{"enable_thinking": true}, RequiresReasoning: false},
	{Patterns: []string{"gpt-oss", "kimi", "mistral-"}, Mechanism: "reasoning_effort", Params: map[string]interface{}{"effort": "high"}, RequiresReasoning: false},
	{Patterns: []string{"nemotron-3-ultra", "nemotron-3-super", "nemotron-3-", "nemotron-4", "llama-3.1-nemotron-ultra", "llama-3.3-nemotron-super"}, Mechanism: "nemotron_chat_template", Params: map[string]interface{}{"enable_thinking": true, "force_nonempty_content": true}, RequiresReasoning: false},
	{Patterns: []string{"nemotron"}, Mechanism: "reasoning_effort", Params: map[string]interface{}{"effort": "high"}, RequiresReasoning: false},
}

// findReasoningConfig matches Python's find_reasoning_config (main.py:1435-1452).
func findReasoningConfig(modelID string) *ReasoningConfig {
	m := strings.ToLower(modelID)
	var best *ReasoningConfig
	bestLen := -1
	for i := range reasoningConfigs {
		cfg := &reasoningConfigs[i]
		maxLen := -1
		for _, p := range cfg.Patterns {
			if strings.Contains(m, strings.ToLower(p)) {
				if len(p) > maxLen {
					maxLen = len(p)
				}
			}
		}
		if maxLen > bestLen {
			// Check exclude patterns
			excluded := false
			for _, exc := range cfg.Exclude {
				if strings.Contains(m, strings.ToLower(exc)) {
					excluded = true
					break
				}
			}
			if excluded {
				continue
			}
			bestLen = maxLen
			best = cfg
		}
	}
	return best
}

// isReasoningInjectionDisabled matches Python's _is_reasoning_injection_disabled (main.py:1809-1817).
func isReasoningInjectionDisabled(modelID string) bool {
	m := strings.ToLower(modelID)
	// CSV patterns from env or default
	patterns := csvPatterns("DISABLE_REASONING_INJECTION_PATTERNS", "moonshotai/kimi-k2.6,kimi-k2.6")
	for _, pat := range patterns {
		if strings.Contains(m, strings.ToLower(pat)) {
			return true
		}
	}
	return false
}

// csvPatterns parses a comma-separated list from environment variable.
func csvPatterns(envVar, defaultVal string) []string {
	val := os.Getenv(envVar)
	if val == "" {
		val = defaultVal
	}
	var result []string
	for _, p := range strings.Split(val, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	return result
}

// envTruthy checks if an environment variable is truthy (matches Python's _env_flag).
func envTruthy(key, defaultVal string) bool {
	val := os.Getenv(key)
	if val == "" {
		val = defaultVal
	}
	v := strings.ToLower(val)
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// ApplyDefaultReasoning matches Python's apply_default_reasoning (main.py:1550-1575).
// It mutates the oaiBody by adding default reasoning parameters when:
// - WRAPPER_AUTO_REASONING is truthy
// - No explicit reasoning params are present
// - Model has requires_reasoning=true in its config
func ApplyDefaultReasoning(oaiBody *jsonedit.Obj, modelID string) {
	if !envTruthy("WRAPPER_AUTO_REASONING", "0") {
		return
	}
	// Check for explicit reasoning params
	hasExplicit := false
	if _, ok := oaiBody.Get("chat_template_kwargs"); ok {
		hasExplicit = true
	}
	if _, ok := oaiBody.Get("reasoning_effort"); ok {
		hasExplicit = true
	}
	if ebRaw, ok := oaiBody.Get("extra_body"); ok && ebRaw != nil {
		var eb map[string]interface{}
		if json.Unmarshal(ebRaw, &eb) == nil {
			if _, ok := eb["chat_template_kwargs"]; ok {
				hasExplicit = true
			}
			if _, ok := eb["reasoning_effort"]; ok {
				hasExplicit = true
			}
			if _, ok := eb["reasoning_budget"]; ok {
				hasExplicit = true
			}
		}
	}
	if hasExplicit {
		return
	}
	if isReasoningInjectionDisabled(modelID) {
		return
	}
	cfg := findReasoningConfig(modelID)
	if cfg == nil || !cfg.RequiresReasoning {
		return
	}

	switch cfg.Mechanism {
	case "chat_template_kwargs":
		obj := make(map[string]interface{})
		for k, v := range cfg.Params {
			obj[k] = v
		}
		// Merge with existing chat_template_kwargs
		var existing map[string]interface{}
		if ctRaw, ok := oaiBody.Get("chat_template_kwargs"); ok && ctRaw != nil {
			json.Unmarshal(ctRaw, &existing)
		}
		if existing == nil {
			existing = make(map[string]interface{})
		}
		for k, v := range obj {
			existing[k] = v
		}
		oaiBody.Set("chat_template_kwargs", existing)
	case "reasoning_effort":
		if effort, ok := cfg.Params["effort"].(string); ok {
			oaiBody.Set("reasoning_effort", effort)
		}
	case "nemotron_chat_template":
		obj := make(map[string]interface{})
		for k, v := range cfg.Params {
			obj[k] = v
		}
		var existing map[string]interface{}
		if ctRaw, ok := oaiBody.Get("chat_template_kwargs"); ok && ctRaw != nil {
			json.Unmarshal(ctRaw, &existing)
		}
		if existing == nil {
			existing = make(map[string]interface{})
		}
		for k, v := range obj {
			existing[k] = v
		}
		oaiBody.Set("chat_template_kwargs", existing)
	}
}

// TranslateThinkingToNim matches Python's translate_thinking_to_nim (main.py:1504-1543).
// It mutates oaiBody by adding reasoning controls from Anthropic's thinking/output_config.
func TranslateThinkingToNim(oaiBody *jsonedit.Obj, modelID string, anthropicThinking json.RawMessage, anthropicOutputConfig json.RawMessage) error {
	if isReasoningInjectionDisabled(modelID) {
		return nil
	}
	cfg := findReasoningConfig(modelID)
	// Nemotron Super/Ultra cloud contract
	if cfg != nil && cfg.Mechanism == "nemotron_chat_template" {
		return translateNemotronSuperControls(oaiBody, anthropicThinking, anthropicOutputConfig)
	}
	if anthropicThinking == nil || len(anthropicThinking) == 0 {
		return nil
	}
	// Check if thinking is enabled
	var thinkingObj map[string]interface{}
	if err := json.Unmarshal(anthropicThinking, &thinkingObj); err != nil {
		// Could be a bare boolean
		var thinkingBool bool
		if err := json.Unmarshal(anthropicThinking, &thinkingBool); err == nil && thinkingBool {
			// thinking: true -> enabled
		} else {
			return nil
		}
	}
	enabled := false
	if thinkingObj != nil {
		if typ, ok := thinkingObj["type"].(string); ok && typ != "disabled" {
			enabled = true
		} else if typ == "" {
			// Bare true
			enabled = true
		}
	}
	if !enabled {
		return nil
	}
	if cfg == nil {
		// Log warning once per model (Python does this via function attribute)
		// In Go we skip the warning for simplicity
		return nil
	}

	switch cfg.Mechanism {
	case "chat_template_kwargs":
		obj := make(map[string]interface{})
		for k, v := range cfg.Params {
			// V3 fix: honor client intent - when client explicitly requests thinking,
			// config default-off values (e.g. GLM's {'thinking': False}) must not force it back off
			if v == false {
				obj[k] = true
			} else {
				obj[k] = v
			}
		}
		var existing map[string]interface{}
		if ctRaw, ok := oaiBody.Get("chat_template_kwargs"); ok && ctRaw != nil {
			json.Unmarshal(ctRaw, &existing)
		}
		if existing == nil {
			existing = make(map[string]interface{})
		}
		for k, v := range obj {
			existing[k] = v
		}
		oaiBody.Set("chat_template_kwargs", existing)
	case "reasoning_effort":
		if effort, ok := cfg.Params["effort"].(string); ok {
			oaiBody.Set("reasoning_effort", effort)
		}
	case "nemotron_chat_template":
		// Already handled above
	}
	return nil
}

// translateNemotronSuperControls matches Python's _translate_nemotron_super_controls (main.py:1455-1501).
func translateNemotronSuperControls(oaiBody *jsonedit.Obj, anthropicThinking json.RawMessage, anthropicOutputConfig json.RawMessage) error {
	var effort string
	if anthropicOutputConfig != nil && len(anthropicOutputConfig) > 0 {
		var oc map[string]interface{}
		if json.Unmarshal(anthropicOutputConfig, &oc) == nil {
			if e, ok := oc["effort"].(string); ok {
				effort = e
			}
		}
	}
	if (anthropicThinking == nil || len(anthropicThinking) == 0) && effort == "" {
		return nil
	}
	var thinkingObj map[string]interface{}
	if anthropicThinking != nil && len(anthropicThinking) > 0 {
		if err := json.Unmarshal(anthropicThinking, &thinkingObj); err != nil {
			return nil // Not an object, ignore
		}
		if thinkingObj != nil {
			if _, ok := thinkingObj["type"]; !ok {
				// Not a dict with type, ignore
				thinkingObj = nil
			}
		}
	}
	if thinkingObj != nil {
		if mode, ok := thinkingObj["type"].(string); ok {
			if mode != "disabled" && mode != "enabled" && mode != "adaptive" {
				return &jsonError{msg: "Nemotron Super supports thinking types disabled, enabled or adaptive"}
			}
		}
	}
	mappedEffort := "none"
	if thinkingObj != nil {
		if mode, ok := thinkingObj["type"].(string); ok {
			if mode == "disabled" {
				mappedEffort = "none"
			} else if effort != "" {
				if effort != "low" && effort != "high" {
					return &jsonError{msg: "Nemotron Super supports output_config.effort low or high; use thinking.type disabled to disable reasoning"}
				}
				mappedEffort = effort
			} else {
				mappedEffort = "high" // Documented provider default for enabled reasoning
			}
		}
	} else if effort != "" {
		if effort != "low" && effort != "high" {
			return &jsonError{msg: "Nemotron Super supports output_config.effort low or high; use thinking.type disabled to disable reasoning"}
		}
		mappedEffort = effort
	}

	// Get or create chat_template_kwargs
	var template map[string]interface{}
	if ctRaw, ok := oaiBody.Get("chat_template_kwargs"); ok && ctRaw != nil {
		json.Unmarshal(ctRaw, &template)
	}
	if template == nil {
		template = make(map[string]interface{})
	}
	template["force_nonempty_content"] = true
	template["enable_thinking"] = mappedEffort != "none"
	template["low_effort"] = mappedEffort == "low"
	oaiBody.Set("reasoning_effort", mappedEffort)

	// Handle budget_tokens
	if thinkingObj != nil {
		if budgetRaw, ok := thinkingObj["budget_tokens"]; ok {
			switch v := budgetRaw.(type) {
			case float64:
				if v != float64(int(v)) || v < 1 || v > 32768 {
					return &jsonError{msg: "Nemotron Super thinking.budget_tokens must be an integer from 1 to 32768"}
				}
				budget := int(v)
				maxTokens := 0
				if mtRaw, ok := oaiBody.Get("max_tokens"); ok && mtRaw != nil {
					var mt int64
					json.Unmarshal(mtRaw, &mt)
					maxTokens = int(mt)
				}
				if maxTokens > 0 && budget >= maxTokens {
					return &jsonError{msg: "thinking.budget_tokens must be smaller than max_tokens to leave room for the answer"}
				}
				oaiBody.Set("reasoning_budget", budget)
				template["reasoning_budget"] = budget
			case int:
				budget := v
				if budget < 1 || budget > 32768 {
					return &jsonError{msg: "Nemotron Super thinking.budget_tokens must be an integer from 1 to 32768"}
				}
				maxTokens := 0
				if mtRaw, ok := oaiBody.Get("max_tokens"); ok && mtRaw != nil {
					var mt int64
					json.Unmarshal(mtRaw, &mt)
					maxTokens = int(mt)
				}
				if maxTokens > 0 && budget >= maxTokens {
					return &jsonError{msg: "thinking.budget_tokens must be smaller than max_tokens to leave room for the answer"}
				}
				oaiBody.Set("reasoning_budget", budget)
				template["reasoning_budget"] = budget
			}
		}
	}
	oaiBody.Set("chat_template_kwargs", template)
	return nil
}

// jsonError is a simple error type for JSON validation errors.
type jsonError struct {
	msg string
}

func (e *jsonError) Error() string {
	return e.msg
}

// ClampMaxTokensForModel matches Python's clamp_max_tokens_for_model (main.py:1846-1862).
// It mutates oaiBody by clamping max_tokens and max_completion_tokens to the model's cap.
func ClampMaxTokensForModel(oaiBody *jsonedit.Obj, modelID string) {
	cap := modelOutputCap(modelID)
	if cap <= 0 {
		return
	}
	for _, key := range []string{"max_tokens", "max_completion_tokens"} {
		if raw, ok := oaiBody.Get(key); ok && raw != nil {
			var val int64
			if err := json.Unmarshal(raw, &val); err == nil {
				if val > int64(cap) {
					// Log warning (Python logs at warning level)
					// In Go we just clamp silently for now
					oaiBody.Set(key, cap)
				}
			}
		}
	}
}

// modelOutputCap matches Python's _model_output_cap (main.py:1820-1843).
// Returns the max output cap for a model from MODEL_MAX_TOKENS_CAPS env var.
func modelOutputCap(modelID string) int {
	m := strings.ToLower(modelID)
	caps := parseModelMaxTokensCaps()
	// Sort by pattern length descending (longest match first)
	type patternCap struct {
		pattern string
		cap     int
	}
	var sorted []patternCap
	for pat, cap := range caps {
		sorted = append(sorted, patternCap{pat, cap})
	}
	// Simple bubble sort by pattern length descending (small number of entries)
	for i := 0; i < len(sorted); i++ {
		for j := i + 1; j < len(sorted); j++ {
			if len(sorted[j].pattern) > len(sorted[i].pattern) {
				sorted[i], sorted[j] = sorted[j], sorted[i]
			}
		}
	}
	for _, pc := range sorted {
		if strings.Contains(m, strings.ToLower(pc.pattern)) {
			return pc.cap
		}
	}
	return 0
}

// parseModelMaxTokensCaps parses MODEL_MAX_TOKENS_CAPS env var (format: 'pattern:cap,other-pattern:cap').
func parseModelMaxTokensCaps() map[string]int {
	raw := os.Getenv("MODEL_MAX_TOKENS_CAPS")
	if raw == "" {
		return nil
	}
	result := make(map[string]int)
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		// rsplit on ':' to handle patterns that might contain ':'
		idx := strings.LastIndex(item, ":")
		if idx <= 0 {
			continue
		}
		pat := strings.TrimSpace(item[:idx])
		valStr := strings.TrimSpace(item[idx+1:])
		var cap int
		if _, err := fmt.Sscanf(valStr, "%d", &cap); err == nil && cap > 0 {
			result[pat] = cap
		}
	}
	return result
}
