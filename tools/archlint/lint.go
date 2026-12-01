// Parity: docs/architecture/CORE_V2_DESIGN.md:309-324 | CONTRACT-051
package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"strconv"
	"strings"
)

// Finding is one rule violation.
type Finding struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Col  int    `json:"col"`
	Rule string `json:"rule"`
	Msg  string `json:"message"`
	// Hard findings cannot be waived by an archlint:allow directive.
	Hard bool `json:"-"`
}

// File is one parsed source file.
type File struct {
	Rel     string // slash separated, relative to the root
	Dir     string // directory of Rel
	Base    string
	Test    bool
	Src     []byte
	Fset    *token.FileSet
	AST     *ast.File
	imports map[string]string // local package name -> import path
	allow   map[int]map[string]bool
	allowF  map[string]bool
	bad     []Finding // malformed directives
}

func parseFile(root, abs, rel string) (*File, *Finding) {
	src, err := os.ReadFile(abs)
	if err != nil {
		return nil, &Finding{File: rel, Line: 1, Col: 1, Rule: "PARSE", Msg: err.Error()}
	}
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, rel, src, parser.ParseComments)
	if err != nil {
		return nil, &Finding{File: rel, Line: 1, Col: 1, Rule: "PARSE", Msg: err.Error()}
	}
	f := &File{Rel: rel, Dir: path.Dir(rel), Base: path.Base(rel), Test: strings.HasSuffix(rel, "_test.go"),
		Src: src, Fset: fset, AST: af, imports: map[string]string{}, allow: map[int]map[string]bool{}, allowF: map[string]bool{}}
	for _, im := range af.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		name := path.Base(p)
		if im.Name != nil {
			name = im.Name.Name
		}
		f.imports[name] = p
	}
	f.collectDirectives()
	return f, nil
}

// collectDirectives reads "archlint:allow <rule> <reason>" (a line, or the
// line after it) and "archlint:allow-file <rule> <reason>" comments.
func (f *File) collectDirectives() {
	for _, cg := range f.AST.Comments {
		for _, c := range cg.List {
			text := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(c.Text, "//"), "/*"))
			text = strings.TrimSpace(strings.TrimSuffix(text, "*/"))
			var file bool
			switch {
			case strings.HasPrefix(text, "archlint:allow-file "):
				file = true
				text = strings.TrimPrefix(text, "archlint:allow-file ")
			case strings.HasPrefix(text, "archlint:allow "):
				text = strings.TrimPrefix(text, "archlint:allow ")
			default:
				continue
			}
			parts := strings.Fields(text)
			pos := f.Fset.Position(c.Pos())
			if len(parts) < 2 {
				f.bad = append(f.bad, Finding{File: f.Rel, Line: pos.Line, Col: pos.Column, Rule: "R0",
					Msg: "archlint:allow needs a rule id and a reason"})
				continue
			}
			rule := strings.ToUpper(parts[0])
			if file {
				f.allowF[rule] = true
				continue
			}
			for _, l := range []int{pos.Line, pos.Line + 1} {
				if f.allow[l] == nil {
					f.allow[l] = map[string]bool{}
				}
				f.allow[l][rule] = true
			}
		}
	}
}

// pkgOf resolves the import path behind a selector's package identifier.
func (f *File) pkgOf(x ast.Expr) (string, bool) {
	id, ok := x.(*ast.Ident)
	if !ok || id.Obj != nil {
		return "", false
	}
	p, ok := f.imports[id.Name]
	return p, ok
}

// sel matches pkg.Name selectors (pkg given by import path).
func (f *File) sel(n ast.Node, importPath string, names ...string) (string, bool) {
	se, ok := n.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	p, ok := f.pkgOf(se.X)
	if !ok || p != importPath {
		return "", false
	}
	if len(names) == 0 {
		return se.Sel.Name, true
	}
	for _, want := range names {
		if se.Sel.Name == want {
			return want, true
		}
	}
	return "", false
}

func (f *File) at(pos token.Pos, rule, msg string) Finding {
	p := f.Fset.Position(pos)
	return Finding{File: f.Rel, Line: p.Line, Col: p.Column, Rule: rule, Msg: msg}
}

// ---- path helpers ----

func under(rel string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasSuffix(p, "/") {
			if strings.HasPrefix(rel, p) {
				return true
			}
		} else if rel == p {
			return true
		}
	}
	return false
}

func isInternal(f *File) bool { return strings.HasPrefix(f.Rel, "internal/") }

func isProd(f *File) bool { return !f.Test }

const modulePath = "github.com/smahud/wrappers-go"

// internalKey maps an import path to its internal package key
// ("internal/proxy" -> "proxy"), or "" for anything else of this module.
func internalKey(imp string) string {
	if !strings.HasPrefix(imp, modulePath+"/internal/") {
		return ""
	}
	return strings.TrimPrefix(imp, modulePath+"/internal/")
}

// ---- package index (for the builtin and shared-helper rules) ----

type pkgIndex struct {
	decls map[string]map[string]bool // dir -> top-level names
	types map[string]map[string]ast.Expr
	funcs map[string]map[string]bool // dir -> exported top-level func names
}

func buildIndex(files []*File) *pkgIndex {
	ix := &pkgIndex{decls: map[string]map[string]bool{}, types: map[string]map[string]ast.Expr{}, funcs: map[string]map[string]bool{}}
	for _, f := range files {
		if ix.decls[f.Dir] == nil {
			ix.decls[f.Dir] = map[string]bool{}
			ix.types[f.Dir] = map[string]ast.Expr{}
			ix.funcs[f.Dir] = map[string]bool{}
		}
		for _, d := range f.AST.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					ix.decls[f.Dir][d.Name.Name] = true
					if !f.Test && d.Name.IsExported() {
						ix.funcs[f.Dir][d.Name.Name] = true
					}
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						ix.decls[f.Dir][s.Name.Name] = true
						ix.types[f.Dir][s.Name.Name] = s.Type
					case *ast.ValueSpec:
						for _, n := range s.Names {
							ix.decls[f.Dir][n.Name] = true
						}
					}
				}
			}
		}
	}
	return ix
}

// ---- rule registry ----

// Rule is one lint rule.
type Rule struct {
	ID    string
	Doc   string
	Check func(c *checkCtx, f *File)
}

type checkCtx struct {
	ix  *pkgIndex
	out *[]Finding
}

func (c *checkCtx) add(fd Finding) { *c.out = append(*c.out, fd) }

func check(files []*File, selected map[string]bool) []Finding {
	var out []Finding
	c := &checkCtx{ix: buildIndex(files), out: &out}
	for _, f := range files {
		for _, r := range allRules {
			if selected[r.ID] {
				r.Check(c, f)
			}
		}
		out = append(out, f.bad...)
	}
	// apply allow directives
	byFile := map[string]*File{}
	for _, f := range files {
		byFile[f.Rel] = f
	}
	kept := out[:0:0]
	for _, fd := range out {
		if f := byFile[fd.File]; f != nil && !fd.Hard && fd.Rule != "R0" {
			if f.allowF[fd.Rule] || f.allow[fd.Line][fd.Rule] {
				continue
			}
		}
		kept = append(kept, fd)
	}
	return kept
}
