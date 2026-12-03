// Parity: n/a (test utility) | NVIDIA-001
package nvidia

// noopRegistryClient provides a no-op implementation for registry clients.
// Shared between nvidia.go assembly and ops package for tests.
type noopRegistryClient struct{}

func (n *noopRegistryClient) Stats() map[string]interface{} {
	return map[string]interface{}{"enabled": false}
}
func (n *noopRegistryClient) Status() map[string]interface{} {
	return map[string]interface{}{"enabled": false}
}
