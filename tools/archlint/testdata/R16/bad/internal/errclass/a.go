// Parity: n/a (archlint fixture)
package errclass

func ShouldCooldownKey(status int) bool { return status == 429 }

func ClassifyUpstream(status int) int { return status / 100 }
