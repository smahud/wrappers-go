// Parity: n/a (archlint fixture)
package foo

func f(frame int, items []int) {
	for _, frame := range items { // want R13
		_ = frame
	}
	for frame = 0; frame < 3; frame++ { // want R13
	}
	for i, frame := 0, 1; i < 1; i++ { // want R13
		_ = frame
	}
	g := func(x int) {
		for x := range items { // want R13
			_ = x
		}
	}
	g(1)
}
