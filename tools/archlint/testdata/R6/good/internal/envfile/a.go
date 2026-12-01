// Parity: n/a (archlint fixture)
package envfile

import "os"

func f() string { return os.Getenv("X") }
