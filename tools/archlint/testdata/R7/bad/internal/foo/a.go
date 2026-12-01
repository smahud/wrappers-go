// Parity: n/a (archlint fixture)
package foo

func f() {
	c := make(chan int) // want R7
	_ = c
}
