package messages

import (
	"encoding/json"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"testing"
)

func TestDebugTranslation(t *testing.T) {
	input := `{"model": "claude-3-sonnet","max_tokens": 100,"system": "You are a helpful assistant","messages": [{"role": "developer", "content": "Additional instructions"},{"role": "user", "content": "Hello"}]}`

	obj, err := jsonedit.Parse([]byte(input))
	if err != nil {
		t.Fatalf("Parse error: %v", err)
	}

	translated, err := TranslateAnthropicToOpenAI(obj, "test-model")
	if err != nil {
		t.Fatalf("Translation error: %v", err)
	}

	t.Logf("Translated:\n%s", string(translated))

	// Check the first message
	oaiObj, err := jsonedit.Parse(translated)
	if err != nil {
		t.Fatalf("Parse translated error: %v", err)
	}

	msgsRaw, _ := oaiObj.Get("messages")
	var msgsArr []json.RawMessage
	json.Unmarshal(msgsRaw, &msgsArr)
	t.Logf("Number of messages: %d", len(msgsArr))
	if len(msgsArr) > 0 {
		firstMsg, _ := jsonedit.Parse(msgsArr[0])
		role, _ := firstMsg.Str("role")
		t.Logf("First message role: %s", role)
		content, _ := firstMsg.Str("content")
		t.Logf("First message content: %s", content)
	}
}
