package messages

import (
	"encoding/json"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"testing"
)

func TestDebug3(t *testing.T) {
	input := `{"model": "claude-3-sonnet","max_tokens": 100,"system": "You are a helpful assistant","messages": [{"role": "developer", "content": "Additional instructions"},{"role": "user", "content": "Hello"}]}`

	obj, err := jsonedit.Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse error: %v", err)
	}

	// Check what obj.Get("system") returns - raw bytes
	sysRaw, _ := obj.Get("system")
	t.Logf("system raw: %v", sysRaw)
	t.Logf("system string: %s", string(sysRaw))

	// Try parsing with ParseStringOrArray
	if sysStr, err := jsonedit.ParseStringOrArray(sysRaw); err == nil {
		t.Logf("Parsed system string: '%s'", sysStr)
	} else {
		t.Logf("ParseStringOrArray error: %v", err)
	}

	// Also try parsing the raw bytes as a JSON string
	var sysStr string
	err2 := json.Unmarshal(sysRaw, &sysStr)
	if err2 != nil {
		t.Logf("json.Unmarshal error: %v", err2)
	} else {
		t.Logf("json.Unmarshal result: '%s'", sysStr)
	}
}
