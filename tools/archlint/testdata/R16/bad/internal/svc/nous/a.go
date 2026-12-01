// Parity: n/a (archlint fixture)
package nous

func shouldCooldownKey(status int) bool { return status == 401 } // want R16

func _shouldCooldownKey(status int) bool { return status == 429 } // want R16

func classifyUpstream(status int) int { return status } // want R16
