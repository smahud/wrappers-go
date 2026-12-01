// Parity: /root/wrapper/WRAPPER_CONTRACT.md:128 (R-08), tests/test_sse_streaming_regressions.py:669-695 | CONTRACT-051
package main

import (
	"go/ast"
	"go/token"
	"strconv"
	"strings"
)

// R14 flags choices[0] indexing that no earlier check of the same function
// proves non-empty. The guard is flow-sensitive: a len() test only counts
//   - inside the then-branch of an `if` whose condition implies a non-empty
//     slice (len(x) > 0, != 0, >= 1, 0 < len(x), joined by &&),
//   - after an `if` whose condition is an emptiness test (len(x) == 0, < 1,
//     joined by ||) and whose body leaves the block (return, break, continue,
//     goto, panic),
//   - on the right side of && / || short circuits, in `for i < len(x)` and
//     `range x` bodies and in the clauses of a tagless switch.
// A guard that appears after the index, in a contradictory branch or on a
// different expression does not count. Simple aliases (ch := r.Choices) are
// followed, and a re-assignment drops the guard.

type r14State struct {
	c     *checkCtx
	f     *File
	alias map[string]string
}

type gset map[string]bool

func (g gset) with(names []string) gset {
	out := make(gset, len(g)+len(names))
	for k := range g {
		out[k] = true
	}
	for _, n := range names {
		if n != "" {
			out[n] = true
		}
	}
	return out
}

func unparen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

// exprText renders the access path of an expression ("" when it has none).
func exprText(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.ParenExpr:
		return exprText(x.X)
	case *ast.StarExpr:
		return exprText(x.X)
	case *ast.TypeAssertExpr:
		return exprText(x.X)
	case *ast.SelectorExpr:
		return exprText(x.X) + "." + x.Sel.Name
	case *ast.IndexExpr:
		if l, ok := x.Index.(*ast.BasicLit); ok && l.Kind == token.STRING {
			return exprText(x.X) + "[" + l.Value + "]"
		}
		return exprText(x.X) + "[]"
	case *ast.CallExpr:
		return exprText(x.Fun) + "()"
	}
	return ""
}

// tailName is the last name of an access path: the part that says what the
// value is (resp.Choices -> Choices, m["choices"] -> "choices").
func tailName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.ParenExpr:
		return tailName(x.X)
	case *ast.StarExpr:
		return tailName(x.X)
	case *ast.TypeAssertExpr:
		return tailName(x.X)
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.IndexExpr:
		if l, ok := x.Index.(*ast.BasicLit); ok && l.Kind == token.STRING {
			return l.Value
		}
		return tailName(x.X)
	case *ast.CallExpr:
		return tailName(x.Fun)
	}
	return ""
}

func mentionsChoices(s string) bool { return strings.Contains(strings.ToLower(s), "choices") }

// isChoicesSlice reports whether e names a choices slice (not one of its elements).
func isChoicesSlice(e ast.Expr) bool {
	e = unparen(e)
	if ix, ok := e.(*ast.IndexExpr); ok {
		if l, ok := ix.Index.(*ast.BasicLit); !ok || l.Kind != token.STRING {
			return false
		}
	}
	return mentionsChoices(tailName(e))
}

func (r *r14State) canon(e ast.Expr) string {
	t := exprText(e)
	if a, ok := r.alias[t]; ok {
		return a
	}
	return t
}

// lenCompare decomposes `len(x) <op> k` (either operand order) into x, op, k
// with len(x) on the left.
func (r *r14State) lenCompare(b *ast.BinaryExpr) (string, token.Token, int, bool) {
	isLen := func(e ast.Expr) (string, bool) {
		call, ok := unparen(e).(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return "", false
		}
		id, ok := call.Fun.(*ast.Ident)
		if !ok || id.Name != "len" {
			return "", false
		}
		return r.canon(call.Args[0]), true
	}
	num := func(e ast.Expr) (int, bool) {
		l, ok := unparen(e).(*ast.BasicLit)
		if !ok || l.Kind != token.INT {
			return 0, false
		}
		n, err := strconv.Atoi(l.Value)
		return n, err == nil
	}
	if name, ok := isLen(b.X); ok {
		if k, ok := num(b.Y); ok {
			return name, b.Op, k, true
		}
	}
	if name, ok := isLen(b.Y); ok {
		if k, ok := num(b.X); ok {
			flip := map[token.Token]token.Token{token.LSS: token.GTR, token.GTR: token.LSS, token.LEQ: token.GEQ, token.GEQ: token.LEQ, token.EQL: token.EQL, token.NEQ: token.NEQ}
			if op, ok := flip[b.Op]; ok {
				return name, op, k, true
			}
		}
	}
	return "", 0, 0, false
}

// pos lists the expressions that are non-empty whenever cond is true.
func (r *r14State) pos(cond ast.Expr) []string {
	switch x := unparen(cond).(type) {
	case *ast.BinaryExpr:
		if x.Op == token.LAND {
			return append(r.pos(x.X), r.pos(x.Y)...)
		}
		if name, op, k, ok := r.lenCompare(x); ok {
			if (op == token.GTR && k >= 0) || (op == token.GEQ && k >= 1) || (op == token.NEQ && k == 0) || (op == token.EQL && k >= 1) {
				return []string{name}
			}
		}
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			return r.neg(x.X)
		}
	}
	return nil
}

// neg lists the expressions that are non-empty whenever cond is false.
func (r *r14State) neg(cond ast.Expr) []string {
	switch x := unparen(cond).(type) {
	case *ast.BinaryExpr:
		if x.Op == token.LOR {
			return append(r.neg(x.X), r.neg(x.Y)...)
		}
		if name, op, k, ok := r.lenCompare(x); ok {
			if (op == token.EQL && k == 0) || (op == token.LSS && k <= 1) || (op == token.LEQ && k <= 0) {
				return []string{name}
			}
		}
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			return r.pos(x.X)
		}
	}
	return nil
}

func terminates(s ast.Stmt) bool {
	switch x := s.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return x.Tok != token.FALLTHROUGH
	case *ast.ExprStmt:
		if call, ok := x.X.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "panic" {
				return true
			}
			if se, ok := call.Fun.(*ast.SelectorExpr); ok {
				if p, ok := se.X.(*ast.Ident); ok && p.Name == "os" && se.Sel.Name == "Exit" {
					return true
				}
			}
		}
	case *ast.BlockStmt:
		return len(x.List) > 0 && terminates(x.List[len(x.List)-1])
	case *ast.LabeledStmt:
		return terminates(x.Stmt)
	case *ast.IfStmt:
		return x.Else != nil && terminates(x.Body) && terminates(x.Else)
	}
	return false
}

func (r *r14State) checkIndex(ix *ast.IndexExpr, g gset) {
	if l, ok := ix.Index.(*ast.BasicLit); !ok || l.Value != "0" {
		return
	}
	if !mentionsChoices(tailName(ix.X)) && r.alias[exprText(ix.X)] == "" {
		return
	}
	name := r.canon(ix.X)
	if name != "" && g[name] {
		return
	}
	r.c.add(r.f.at(ix.Pos(), "R14", "unguarded "+exprText(ix.X)+"[0]; prove len("+exprText(ix.X)+") > 0 first (early return or enclosing if)"))
}

// expr checks every index expression under n with the guards g in force.
func (r *r14State) expr(n ast.Node, g gset) {
	if n == nil {
		return
	}
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if x.Op == token.LAND {
				r.expr(x.X, g)
				r.expr(x.Y, g.with(r.pos(x.X)))
				return false
			}
			if x.Op == token.LOR {
				r.expr(x.X, g)
				r.expr(x.Y, g.with(r.neg(x.X)))
				return false
			}
		case *ast.FuncLit:
			r.block(x.Body.List, g)
			return false
		case *ast.IndexExpr:
			r.checkIndex(x, g)
		}
		return true
	})
}

func (r *r14State) block(stmts []ast.Stmt, g gset) {
	g = g.with(nil)
	for _, s := range stmts {
		r.stmt(s, g)
	}
}

// assign records aliases and drops the guards of every re-assigned target.
func (r *r14State) assign(lhs, rhs []ast.Expr, g gset) {
	for i, l := range lhs {
		t := exprText(l)
		if t == "" {
			continue
		}
		delete(g, t)
		delete(r.alias, t)
		if id, ok := l.(*ast.Ident); ok && len(lhs) == len(rhs) && id.Name != "_" {
			if isChoicesSlice(rhs[i]) {
				r.alias[id.Name] = r.canon(rhs[i])
			}
		}
	}
}

func (r *r14State) stmt(s ast.Stmt, g gset) {
	switch x := s.(type) {
	case nil:
	case *ast.BlockStmt:
		r.block(x.List, g)
	case *ast.LabeledStmt:
		r.stmt(x.Stmt, g)
	case *ast.IfStmt:
		inner := g.with(nil)
		if x.Init != nil {
			r.stmt(x.Init, inner)
		}
		r.expr(x.Cond, inner)
		r.block(x.Body.List, inner.with(r.pos(x.Cond)))
		if x.Else != nil {
			r.stmt(x.Else, inner.with(r.neg(x.Cond)))
		}
		if terminates(x.Body) {
			for _, n := range r.neg(x.Cond) {
				g[n] = true
			}
		}
		if x.Else != nil && terminates(x.Else) {
			for _, n := range r.pos(x.Cond) {
				g[n] = true
			}
		}
	case *ast.ForStmt:
		inner := g.with(nil)
		if x.Init != nil {
			r.stmt(x.Init, inner)
		}
		var bodyGuards []string
		if x.Cond != nil {
			r.expr(x.Cond, inner)
			bodyGuards = r.pos(x.Cond)
			if b, ok := unparen(x.Cond).(*ast.BinaryExpr); ok && (b.Op == token.LSS || b.Op == token.LEQ) {
				// i < len(x): the body only runs while x has an element.
				if call, ok := unparen(b.Y).(*ast.CallExpr); ok && len(call.Args) == 1 {
					if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "len" {
						bodyGuards = append(bodyGuards, r.canon(call.Args[0]))
					}
				}
			}
		}
		r.block(x.Body.List, inner.with(bodyGuards))
		if x.Post != nil {
			r.stmt(x.Post, inner)
		}
	case *ast.RangeStmt:
		r.expr(x.X, g)
		r.block(x.Body.List, g.with([]string{r.canon(x.X)}))
	case *ast.SwitchStmt:
		inner := g.with(nil)
		if x.Init != nil {
			r.stmt(x.Init, inner)
		}
		r.expr(x.Tag, inner)
		for _, cl := range x.Body.List {
			cc := cl.(*ast.CaseClause)
			cg := inner
			for _, e := range cc.List {
				r.expr(e, inner)
			}
			if x.Tag == nil && len(cc.List) == 1 {
				cg = inner.with(r.pos(cc.List[0]))
			}
			r.block(cc.Body, cg)
		}
	case *ast.TypeSwitchStmt:
		inner := g.with(nil)
		if x.Init != nil {
			r.stmt(x.Init, inner)
		}
		r.stmt(x.Assign, inner)
		for _, cl := range x.Body.List {
			r.block(cl.(*ast.CaseClause).Body, inner)
		}
	case *ast.SelectStmt:
		for _, cl := range x.Body.List {
			cc := cl.(*ast.CommClause)
			inner := g.with(nil)
			if cc.Comm != nil {
				r.stmt(cc.Comm, inner)
			}
			r.block(cc.Body, inner)
		}
	case *ast.AssignStmt:
		for _, e := range x.Rhs {
			r.expr(e, g)
		}
		for _, e := range x.Lhs {
			r.expr(e, g)
		}
		r.assign(x.Lhs, x.Rhs, g)
	case *ast.DeclStmt:
		if gd, ok := x.Decl.(*ast.GenDecl); ok {
			for _, sp := range gd.Specs {
				if vs, ok := sp.(*ast.ValueSpec); ok {
					for _, v := range vs.Values {
						r.expr(v, g)
					}
					lhs := make([]ast.Expr, len(vs.Names))
					for i, n := range vs.Names {
						lhs[i] = n
					}
					r.assign(lhs, vs.Values, g)
				}
			}
		}
	default:
		r.expr(s, g)
	}
}

func ruleR14(c *checkCtx, f *File) {
	if f.Test || !isInternal(f) {
		return
	}
	for _, d := range f.AST.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			r := &r14State{c: c, f: f, alias: map[string]string{}}
			r.block(fd.Body.List, gset{})
		}
	}
}
