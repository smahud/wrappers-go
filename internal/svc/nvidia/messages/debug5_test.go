package messages

import (
	"encoding/json"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"testing"
)

func TestDebug5(t *testing.T) {
	contentRaw := []byte(`"Additional instructions"`)
	t.Logf("Content raw bytes: %v", contentRaw)
	t.Logf("Content raw string: %s", string(contentRaw))

	if contentStr, err := jsonedit.ParseStringOrArray(contentRaw); err == nil {
		t.Logf("Parsed content: '%s'", contentStr)
	} else {
		t.Logf("ParseStringOrArray error: %v", err)
	}

	// Also try with json.Unmarshal
	var result string
	err := json.Unmarshal(contentRaw, &result)
	if err != nil {
		t.Logf("json.Unmarshal error: %v", err)
	} else {
		t.Logf("json.Unmarshal result: '%s'", result)
	}
}
