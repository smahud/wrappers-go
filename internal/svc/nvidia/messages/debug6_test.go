package messages

import (
	"encoding/json"
	"github.com/smahud/wrappers-go/internal/jsonedit"
	"testing"
)

func TestDebug6(t *testing.T) {
	contentRaw := []byte(`"Additional instructions"`)

	// Test ParseStringOrArray
	if contentStr, err := jsonedit.ParseStringOrArray(contentRaw); err == nil {
		t.Logf("ParseStringOrArray result: '%s'", contentStr)
	} else {
		t.Logf("ParseStringOrArray error: %v", err)
	}

	// Test with json.Unmarshal directly
	var result string
	err := json.Unmarshal(contentRaw, &result)
	if err != nil {
		t.Logf("json.Unmarshal error: %v", err)
	} else {
		t.Logf("json.Unmarshal result: '%s'", result)
	}

	// Test with a simple string
	simpleRaw := []byte(`"hello"`)
	if contentStr, err := jsonedit.ParseStringOrArray(simpleRaw); err == nil {
		t.Logf("Simple ParseStringOrArray result: '%s'", contentStr)
	} else {
		t.Logf("Simple ParseStringOrArray error: %v", err)
	}
}
