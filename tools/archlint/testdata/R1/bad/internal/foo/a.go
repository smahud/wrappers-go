// Parity: n/a (archlint fixture)
package foo

import (
	"context"
	"errors"
	"log/slog" // want R1
	"strings"
)

func use(ctx context.Context) {
	_ = errors.Join(nil, nil)           // want R1
	_ = min(1, 2)                       // want R1
	_, _ = context.WithCancelCause(ctx) // want R1
	_, _ = strings.CutPrefix("ab", "a") // want R1
	_ = slog.Default
}
