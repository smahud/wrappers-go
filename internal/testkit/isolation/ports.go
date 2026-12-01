// Parity: tests/e2e_runtime/process_isolation.py:50-60 (assert_ports_free) | DEPLOY-007, CONTRACT-051
package isolation

import (
	"fmt"
	"net"
)

// ReservedLow and ReservedHigh bound the service port range 9100-9200 that
// tests never bind (owner resolution Q1: ports outside 9100-9200).
const (
	ReservedLow  = 9100
	ReservedHigh = 9200
)

// FreePort returns an unused loopback TCP port outside 9100-9200. The port is
// free at return time; callers bind it promptly.
func FreePort() (int, error) {
	for i := 0; i < 50; i++ {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
		port := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		if port < ReservedLow || port > ReservedHigh {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free port outside %d-%d", ReservedLow, ReservedHigh)
}

// AssertPortsFree fails when a requested port is reserved or already bound
// (an existing service is left untouched).
func AssertPortsFree(ports ...int) error {
	for _, p := range ports {
		if p >= ReservedLow && p <= ReservedHigh {
			return fmt.Errorf("test port %d is inside the reserved service range %d-%d", p, ReservedLow, ReservedHigh)
		}
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			return fmt.Errorf("test port %d is already in use; existing service left untouched: %v", p, err)
		}
		_ = l.Close()
	}
	return nil
}
