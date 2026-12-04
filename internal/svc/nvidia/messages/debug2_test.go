package messages

import (
	"encoding/json"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"testing"
)

func TestDebug2(t *testing.T) {
	input := `{"model": "claude-3-sonnet","max_tokens": 100,"system": "You are a helpful assistant","messages": [{"role": "developer", "content": "Additional instructions"},{"role": "user", "content": "Hello"}]}`

	obj, err := jsonedit.Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse error: %v", err)
	}

	// Check what obj.Get("system") returns
	sysRaw, ok := obj.Get("system")
	t.Logf("system raw: %s, ok: %v", string(sysRaw), ok)
	if sysRaw != nil {
		if sysStr, err := jsonedit.ParseStringOrArray(sysRaw); err == nil {
			t.Logf("system string: %s", sysStr)
		}
	}

	// Check messages
	msgsRaw, ok := obj.Get("messages")
	t.Logf("messages raw: %s, ok: %v", string(msgsRaw), ok)

	var msgArr []json.RawMessage
	if err := json.Unmarshal(msgsRaw, &msgArr); err != nil {
		t.Fatalf("Unmarshal error: %v", err)
	}
	t.Logf("Number of messages in array: %d", len(msgArr))
	for i, m := range msgArr {
		t.Logf("Message %d: %s", i, string(m))
		mObj, err := jsonedit.Parse(m)
		if err != nil {
			t.Logf("Message %d parse error: %v", i, err)
			continue
		}
		role, _ := mObj.Str("role")
		t.Logf("Message %d role: %s", i, role)
	}
}
