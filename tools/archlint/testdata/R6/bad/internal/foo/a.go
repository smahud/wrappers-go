// Parity: n/a (archlint fixture)
package foo

import "os"

func f() string {
	return os.Getenv("X") // want R6
}

func g() { os.Setenv("A", "b") } // want R6
