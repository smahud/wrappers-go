// Parity: n/a (archlint fixture)
package foo

type resp struct{ Choices []int }

func f(choices []int, r resp) int {
	return r.Choices[0] // want R14
}

func g(choices []int) int {
	return choices[0] // want R14
}
