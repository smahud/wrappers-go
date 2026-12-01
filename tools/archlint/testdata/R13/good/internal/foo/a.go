// Parity: n/a (archlint fixture)
package foo

func f(frame int, items []int) {
	for _, item := range items {
		_ = item + frame
	}
}
