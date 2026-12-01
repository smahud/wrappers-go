// Parity: nvidia-python/src/key_pool.py:587-627 | KEYPOOL-010, KEYPOOL-049
package keypool

import (
	"context"
	"time"
)

// Abort is the optional abort signal of an NVIDIA acquire (the asyncio.Event
// "signal" of the original). A closed channel aborts the wait. This file holds
// every channel-typed declaration of the package.
type Abort = <-chan struct{}

// SleepFunc blocks for d, or until ctx is done (returning ctx.Err()), or until
// abort fires (returning aborted=true). Tests inject a fake that advances a
// fake clock instead of sleeping.
type SleepFunc func(ctx context.Context, d time.Duration, abort Abort) (aborted bool, err error)

func realSleep(ctx context.Context, d time.Duration, abort Abort) (bool, error) {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-abort:
			return true, nil
		default:
			return false, nil
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	case <-abort:
		return true, nil
	}
}

func abortSet(a Abort) bool {
	if a == nil {
		return false
	}
	select {
	case <-a:
		return true
	default:
		return false
	}
}
