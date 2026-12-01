// Parity: n/a (archlint fixture)
package foo

import (
	_ "github.com/smahud/wrappers-go/_legacy/gateway"     // want R10
	_ "github.com/smahud/wrappers-go/internal/blackbox/x" // want R10
)
