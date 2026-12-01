// Parity: n/a (archlint fixture)
package errclass

func ShouldCooldownKey(status int) bool { return status == 429 }

func ClassifyUpstream(status int) int { return status / 100 }

func Parse(s string) string { return s }

func Classify(status int) int { return status }

func Default() int { return 0 }
