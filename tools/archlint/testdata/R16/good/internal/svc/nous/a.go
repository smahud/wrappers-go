// Parity: n/a (archlint fixture)
package nous

import "github.com/smahud/wrappers-go/internal/errclass"

func authCooldown(status int) bool { return errclass.ShouldCooldownKey(status) }

// ordinary private names that merely coincide with a shared exported name are fine
func parse(s string) string   { return s }
func classify(status int) int { return status }
func defaultValue() int       { return 1 }
func newThing() int           { return 2 }
func _parse(s string) string  { return s }
