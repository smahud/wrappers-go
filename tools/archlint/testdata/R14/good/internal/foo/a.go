// Parity: n/a (archlint fixture)
package foo

func g(choices []int) int {
	if len(choices) == 0 {
		return 0
	}
	return choices[0]
}
