// Parity: n/a (archlint fixture)
package pump

import (
	"context"
	"net"
	"time"
)

func f(c net.Conn) {
	c.SetReadDeadline(time.Now())                                         // want R15
	ctx, cancel := context.WithTimeout(context.Background(), time.Second) // want R15
	_ = ctx
	cancel()
}
