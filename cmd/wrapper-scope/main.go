// Parity: common/wrapper_scope.py:105-143 | DEPLOY-005, CONTRACT-001

// Command wrapper-scope prints the services that wrappers.json enables (names, install lines or JSON).
package main

import (
	"os"

	"github.com/smahud/wrappers-go/internal/scope"
)

func main() {
	repo := "."
	if exe, err := os.Getwd(); err == nil {
		repo = exe
	}
	os.Exit(scope.Main(os.Args[1:], repo, os.Stdout, os.Stderr))
}
