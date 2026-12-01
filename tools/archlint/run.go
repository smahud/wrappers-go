// Parity: docs/architecture/CORE_V2_DESIGN.md:309-324, conftest.py:1-125 (frozen guard) | DEPLOY-007, CONTRACT-051
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/smahud/wrappers-go/internal/testkit/isolation"
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("archlint", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "repository root; paths in findings and rule scopes are relative to it")
	rulesArg := fs.String("rules", "", "comma separated rule ids to run (default: all)")
	asJSON := fs.Bool("json", false, "print findings as JSON")
	list := fs.Bool("list", false, "list the rules and exit")
	repo := fs.String("repo-dir", "", "directory holding wrappers.json for the frozen-provider guard (default: -root)")
	var wrappers listFlag
	fs.Var(&wrappers, "wrapper", "scope guard: a wrapper this run is about; frozen/unknown wrappers exit 2 before any work")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *list {
		for _, r := range allRules {
			fmt.Fprintf(stdout, "%s\t%s\n", r.ID, r.Doc)
		}
		return 0
	}
	absRoot, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintf(stderr, "archlint: %v\n", err)
		return 2
	}
	// Frozen-provider pre-flight: nothing below runs before this (DEPLOY-007).
	repoDir := *repo
	if repoDir == "" {
		repoDir = absRoot
	}
	var scope *isolation.Scope
	if len(wrappers) > 0 {
		if code := isolation.GuardCLI(repoDir, wrappers, stderr); code != 0 {
			return code
		}
	}
	if s, err := isolation.LoadScope(repoDir); err == nil {
		scope = s
		if err := s.CheckArgs(absAll(fs.Args())); err != nil {
			fmt.Fprintf(stderr, "[wrapper-scope][ERROR] %s\n", err)
			return 2
		}
	}
	selected, err := selectRules(*rulesArg)
	if err != nil {
		fmt.Fprintf(stderr, "archlint: %v\n", err)
		return 2
	}
	only := fs.Args()
	findings, err := lint(absRoot, only, scope, selected)
	if err != nil {
		fmt.Fprintf(stderr, "archlint: %v\n", err)
		return 2
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if findings == nil {
			findings = []Finding{}
		}
		_ = enc.Encode(findings)
	} else {
		for _, f := range findings {
			fmt.Fprintf(stdout, "%s:%d:%d: %s: %s\n", f.File, f.Line, f.Col, f.Rule, f.Msg)
		}
		if len(findings) > 0 {
			fmt.Fprintf(stderr, "archlint: %d finding(s)\n", len(findings))
		}
	}
	if len(findings) > 0 {
		return 1
	}
	return 0
}

func absAll(in []string) []string {
	out := make([]string, len(in))
	for i, p := range in {
		parts := strings.SplitN(p, "::", 2)
		if a, err := filepath.Abs(parts[0]); err == nil {
			parts[0] = a
		}
		out[i] = strings.Join(parts, "::")
	}
	return out
}

func selectRules(arg string) (map[string]bool, error) {
	sel := map[string]bool{}
	if strings.TrimSpace(arg) == "" {
		for _, r := range allRules {
			sel[r.ID] = true
		}
		return sel, nil
	}
	known := map[string]bool{}
	for _, r := range allRules {
		known[r.ID] = true
	}
	for _, id := range strings.Split(arg, ",") {
		id = strings.ToUpper(strings.TrimSpace(id))
		if !known[id] {
			return nil, fmt.Errorf("unknown rule %q", id)
		}
		sel[id] = true
	}
	return sel, nil
}

var skipDirs = map[string]bool{"_legacy": true, ".git": true, ".tmp": true, "vendor": true, "bin": true, "node_modules": true}

// lint parses every Go file under root (or the given sub paths) and applies the selected rules.
func lint(root string, only []string, scope *isolation.Scope, selected map[string]bool) ([]Finding, error) {
	var files []*File
	var perr []Finding
	starts := []string{root}
	if len(only) > 0 {
		starts = nil
		for _, o := range only {
			a, _ := filepath.Abs(strings.SplitN(o, "::", 2)[0])
			starts = append(starts, a)
		}
	}
	seen := map[string]bool{}
	for _, start := range starts {
		err := filepath.Walk(start, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() {
				name := info.Name()
				if path != root && path != start && (skipDirs[name] || strings.HasPrefix(name, ".") || name == "testdata") {
					return filepath.SkipDir
				}
				if path != root && skipDirs[name] {
					return filepath.SkipDir
				}
				if scope != nil && scope.IgnoreDir(path) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || seen[path] {
				return nil
			}
			seen[path] = true
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			f, pf := parseFile(root, path, filepath.ToSlash(rel))
			if pf != nil {
				perr = append(perr, *pf)
				return nil
			}
			files = append(files, f)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	findings := append([]Finding(nil), perr...)
	findings = append(findings, check(files, selected)...)
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Rule < b.Rule
	})
	return findings, nil
}
