// Parity: docs/architecture/CORE_V2_DESIGN.md:309-324 (archlint rules R1-R12), /root/wrapper/WRAPPER_CONTRACT.md:258-269 | DEPLOY-007, CONTRACT-051
// Command archlint is the go/parser based architecture linter run by "make lint".
//
// Usage: archlint [-root DIR] [-rules R1,R4] [-json] [-list] [-repo-dir DIR] [-wrapper NAME]... [PATH...]
//
// Exit status: 0 clean, 1 findings, 2 usage error or a frozen provider
// selected (before any file is read).
package main

import (
	"os"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
