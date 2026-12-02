// Parity: common/context_recovery.py:81-123 | RESPONSES-027
package ctxrecovery

import (
	"strings"
	"testing"
	"time"
)

func TestC_RESPONSES_027_AdversarialTextTerminatesQuickly(t *testing.T) {
	msg := "input length " + strings.Repeat("max_tokens context limit ", 600) + strings.Repeat("x", 100)
	start := time.Now()
	_, _ = ev(t, 400, `{"error":{"message":"`+msg+`"}}`)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("adversarial message took %v", d)
	}
}

func FuzzParseContextError(f *testing.F) {
	f.Add(400, []byte(ctxErrorBody))
	f.Add(422, []byte(`{"detail":[{"loc":["body","max_tokens"],"type":"less_than_equal","ctx":{"le":8192}}]}`))
	f.Add(400, []byte(`plain maximum context length is 1,234`))
	f.Fuzz(func(t *testing.T, status int, body []byte) {
		if e, ok := ParseContextError(status, body); ok {
			_ = e.JSON()
		}
	})
}
