// Parity: n/a (archlint fixture)
package foo

import "sync"

type S struct {
	mu sync.RWMutex // want R3
}
