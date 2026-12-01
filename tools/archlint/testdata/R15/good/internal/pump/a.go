// Parity: n/a (archlint fixture)
package pump

import (
	"context"
	"time"
)

func f(ctx context.Context) {
	t := time.NewTimer(time.Second)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
