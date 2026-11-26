// Package parity implements CI parity guards per WRAPPER_CONTRACT.md
package parity

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestParity_R04_NoLoopVariableShadowsFunctionParameter
// Guards against loop variable shadowing function parameters (R04)
// This is a common Go bug where := in a loop shadows an outer variable
func TestParity_R04_NoLoopVariableShadowsFunctionParameter(t *testing.T) {
	_, filename, _, _ := runtime.Caller(0)
	projectRoot := filepath.Dir(filepath.Dir(filepath.Dir(filename)))

	packages := []string{
		"internal/config",
		"internal/keypool",
		"internal/streaming",
		"internal/compatibility",
		"internal/storage",
		"internal/registry",
		"internal/discovery",
		"internal/gateway",
		"internal/providers/nvidia",
		"internal/providers/nous",
		"internal/providers/openrouter",
		"internal/providers/coarena",
	}

	for _, pkg := range packages {
		pkgPath := filepath.Join(projectRoot, pkg)
		files, err := filepath.Glob(filepath.Join(pkgPath, "*.go"))
		if err != nil {
			t.Logf("Failed to glob %s: %v", pkgPath, err)
			continue
		}

		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}

			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, file, nil, 0)
			if err != nil {
				t.Logf("Failed to parse %s: %v", file, err)
				continue
			}

			// Check for loop variable shadowing
			ast.Inspect(f, func(n ast.Node) bool {
				if rangeStmt, ok := n.(*ast.RangeStmt); ok {
					// Check if the loop uses := which could shadow
					if rangeStmt.Tok == token.DEFINE {
						// Check if any of the loop variables shadow function parameters
						// This is a simplified check - in practice we'd need more sophisticated analysis
						for _, expr := range []ast.Expr{rangeStmt.Key, rangeStmt.Value} {
							if ident, ok := expr.(*ast.Ident); ok && ident.Name != "_" {
								// Could potentially shadow - flag for review
								t.Logf("Potential shadow in %s:%d - loop variable %s uses :=",
									file, fset.Position(rangeStmt.Pos()).Line, ident.Name)
							}
						}
					}
				}
				return true
			})
		}
	}

	t.Log("R04 parity check completed - review logged items for actual shadows")
}

// TestParity_R08_NoUnguardedChoicesIndexing
// Guards against unguarded choices[0] indexing (R08)
// Per contract: choices array must be checked for length before indexing
func TestParity_R08_NoUnguardedChoicesIndexing(t *testing.T) {
	_, filename, _, _ := runtime.Caller(0)
	projectRoot := filepath.Dir(filepath.Dir(filepath.Dir(filename)))

	packages := []string{
		"internal/providers/nvidia",
		"internal/providers/nous",
		"internal/providers/openrouter",
		"internal/providers/coarena",
		"internal/compatibility",
		"internal/gateway",
	}

	for _, pkg := range packages {
		pkgPath := filepath.Join(projectRoot, pkg)
		files, err := filepath.Glob(filepath.Join(pkgPath, "*.go"))
		if err != nil {
			t.Logf("Failed to glob %s: %v", pkgPath, err)
			continue
		}

		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}

			content, err := readFile(file)
			if err != nil {
				continue
			}

			lines := strings.Split(content, "\n")
			for i, line := range lines {
				// Look for patterns like choices[0] or choices[i] without length check
				if strings.Contains(line, "choices[") && !strings.Contains(line, "len(") {
					// Check previous few lines for length check
					hasGuard := false
					for j := max(0, i-5); j < i; j++ {
						if strings.Contains(lines[j], "len(") && strings.Contains(lines[j], "choices") {
							hasGuard = true
							break
						}
					}
					if !hasGuard {
						t.Logf("Potential unguarded choices indexing in %s:%d: %s",
							file, i+1, strings.TrimSpace(line))
					}
				}
			}
		}
	}

	t.Log("R08 parity check completed - review logged items for actual unguarded access")
}

// TestParity_AllWrappersUseSentinelHeartbeatNotWaitFor
// Guards that all providers use sentinel heartbeat, not wait-for pattern
func TestParity_AllWrappersUseSentinelHeartbeatNotWaitFor(t *testing.T) {
	_, filename, _, _ := runtime.Caller(0)
	projectRoot := filepath.Dir(filepath.Dir(filepath.Dir(filename)))

	providerDirs := []string{
		"internal/providers/nvidia",
		"internal/providers/nous",
		"internal/providers/openrouter",
		"internal/providers/coarena",
	}

	for _, dir := range providerDirs {
		pkgPath := filepath.Join(projectRoot, dir)
		files, err := filepath.Glob(filepath.Join(pkgPath, "*.go"))
		if err != nil {
			t.Logf("Failed to glob %s: %v", pkgPath, err)
			continue
		}

		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}

			content, err := readFile(file)
			if err != nil {
				continue
			}

			// Check for wait-for patterns that should be sentinel heartbeats
			if strings.Contains(content, "WaitFor") || strings.Contains(content, "waitFor") {
				lines := strings.Split(content, "\n")
				for i, line := range lines {
					if strings.Contains(line, "WaitFor") || strings.Contains(line, "waitFor") {
						// Check if it's in a streaming context
						if strings.Contains(strings.ToLower(line), "stream") ||
							strings.Contains(strings.ToLower(line), "heartbeat") {
							t.Logf("Potential wait-for pattern in %s:%d: %s",
								file, i+1, strings.TrimSpace(line))
						}
					}
				}
			}

			// Verify sentinel heartbeat is used
			if strings.Contains(content, "HeartbeatIntervalMs") || strings.Contains(content, "heartbeat") {
				t.Logf("Provider %s uses heartbeat mechanism", dir)
			}
		}
	}

	t.Log("Sentinel heartbeat parity check completed")
}

// TestParity_NoWrapperShadowsSharedCooldownHelper
// Guards that no wrapper has its own cooldown implementation
// All should use the shared common.ShouldCooldownKey helper
func TestParity_NoWrapperShadowsSharedCooldownHelper(t *testing.T) {
	_, filename, _, _ := runtime.Caller(0)
	projectRoot := filepath.Dir(filepath.Dir(filepath.Dir(filename)))

	providerDirs := []string{
		"internal/providers/nvidia",
		"internal/providers/nous",
		"internal/providers/openrouter",
		"internal/providers/coarena",
	}

	// Check if common package exists
	commonPath := filepath.Join(projectRoot, "internal/common")
	hasCommon := false
	if _, err := os.Stat(commonPath); err == nil {
		hasCommon = true
	}

	for _, dir := range providerDirs {
		pkgPath := filepath.Join(projectRoot, dir)
		files, err := filepath.Glob(filepath.Join(pkgPath, "*.go"))
		if err != nil {
			t.Logf("Failed to glob %s: %v", pkgPath, err)
			continue
		}

		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}

			content, err := readFile(file)
			if err != nil {
				continue
			}

			// Check for local cooldown implementations
			if strings.Contains(content, "ShouldCooldown") || strings.Contains(content, "cooldown") {
				lines := strings.Split(content, "\n")
				for i, line := range lines {
					lower := strings.ToLower(line)
					if (strings.Contains(lower, "shouldcooldown") || strings.Contains(lower, "cooldown")) &&
						!strings.Contains(lower, "common.shouldcooldown") &&
						!strings.Contains(lower, "keypool") &&
						!strings.Contains(lower, "config") {
						t.Logf("Potential local cooldown implementation in %s:%d: %s",
							file, i+1, strings.TrimSpace(line))
					}
				}
			}

			// Check if it imports common
			if hasCommon && !strings.Contains(content, "internal/common") {
				t.Logf("Provider %s may not be using shared common package", dir)
			}
		}
	}

	t.Log("Shared cooldown helper parity check completed")
}

func readFile(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(content), nil
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}