// Parity: n/a (archlint fixture)
package foo

func f() {
	done := make(chan struct{}) // archlint:allow R7 fixture shows the escape hatch with a reason
	_ = done
}
