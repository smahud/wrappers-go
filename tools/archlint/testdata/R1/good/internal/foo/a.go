// Parity: n/a (archlint fixture)
package foo

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
)

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func use(ctx context.Context) {
	_ = errors.New("x")
	_ = min(1, 2)
	_, cancel := context.WithCancel(ctx)
	cancel()
	_ = strings.TrimPrefix("ab", "a")
	var n atomic.Int64
	n.Add(1)
}
