package messages

import (
	"encoding/json"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"testing"
)

func TestDebug4(t *testing.T) {
	input := `{"model": "claude-3-sonnet","max_tokens": 100,"system": "You are a helpful assistant","messages": [{"role": "developer", "content": "Additional instructions"},{"role": "user", "content": "Hello"}]}`

	obj, err := jsonedit.Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse error: %v", err)
	}

	msgsRaw, _ := obj.Get("messages")
	var msgArr []json.RawMessage
	json.Unmarshal(msgsRaw, &msgArr)

	var systemTexts []string
	for _, m := range msgArr {
		mObj, err := jsonedit.Parse(m)
		if err != nil {
			t.Logf("Parse error: %v", err)
			continue
		}
		role, _ := mObj.Str("role")
		t.Logf("Message role: %s", role)
		if role == "system" || role == "developer" {
			contentRaw, _ := mObj.Get("content")
			t.Logf("Content raw: %s", string(contentRaw))
			if contentRaw != nil {
				if contentStr, err := jsonedit.ParseStringOrArray(contentRaw); err == nil {
					t.Logf("Parsed content: '%s'", contentStr)
				} else {
					t.Logf("ParseStringOrArray error")
				}
			}
		}
	}
	_ = systemTexts
}
