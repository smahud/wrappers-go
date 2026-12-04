// Parity: docs/architecture/CORE_V2_DESIGN.md:309-324 (R1-R12), /root/wrapper/WRAPPER_CONTRACT.md:258-269 (R13-R17) | CONTRACT-051
package main

import (
	"go/ast"
	"go/token"
	"path"
	"strconv"
	"strings"
)

var allRules = []Rule{
	{"R1", "no Go >= 1.20 APIs (slog, maps, slices, errors.Join, context.WithCancelCause/WithoutCancel/AfterFunc, http.NewResponseController, strings.CutPrefix/CutSuffix, sync.OnceFunc/OnceValue(s), builtin min/max/clear)", ruleR1},
	{"R2", "no struct tags and no json.Unmarshal/Decode into non-jsonedit types in translate/**, proxy, svc/**, pump, httpx", ruleR2},
	{"R3", "sync.RWMutex is forbidden everywhere", ruleR3},
	{"R4", "WriteHeader( only in httpx, pump and proxy/writeresult.go", ruleR4},
	{"R5", "stream terminal literals only in translators; never in pump, proxy, svc/nvidia/native, httpx", ruleR5},
	{"R6", "os.Getenv/LookupEnv/Setenv/Unsetenv/Environ only in envfile, app and cmd/*/main.go", ruleR6},
	{"R7", "chan types only in the files that own concurrency", ruleR7},
	{"R8", "every non-test .go file under internal/ starts with a // Parity: header", ruleR8},
	{"R9", "a keypool Lease result may not be discarded", ruleR9},
	{"R10", "no import of _legacy, blackbox, opencode or coarena; the string coarena stays out of code", ruleR10},
	{"R11", "package layering matrix and service isolation", ruleR11},
	{"R12", "keypool.Secret reaches a string only through Reveal() and only in proxy", ruleR12},
	{"R13", "a loop variable may not shadow or overwrite a function parameter (WRAPPER_CONTRACT R-04)", ruleR13},
	{"R14", "no unguarded choices[0] indexing (WRAPPER_CONTRACT R-08)", ruleR14},
	{"R15", "pump idle handling uses a timer retaining the pending read, never read deadlines or context timeouts", ruleR15},
	{"R16", "a service package may not redeclare a helper exported by a shared package (no per-wrapper fork)", ruleR16},
	{"R17", "the reference BaseWrapper auth/limit middleware must not be revived (AUTH-043)", ruleR17},
}

func lit(n ast.Node) (string, bool) {
	bl, ok := n.(*ast.BasicLit)
	if !ok || bl.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(bl.Value)
	if err != nil {
		return "", false
	}
	return s, true
}

// ---------------- R1 ----------------

var r1Imports = map[string]string{"log/slog": "log/slog", "maps": "maps", "slices": "slices", "golang.org/x/exp/slices": "slices", "golang.org/x/exp/maps": "maps"}

var r1Selectors = map[string][]string{
	"errors":   {"Join"},
	"context":  {"WithCancelCause", "WithoutCancel", "AfterFunc", "Cause", "WithDeadlineCause", "WithTimeoutCause"},
	"net/http": {"NewResponseController"},
	"strings":  {"CutPrefix", "CutSuffix"},
	"bytes":    {"CutPrefix", "CutSuffix", "Clone"},
	"sync":     {"OnceFunc", "OnceValue", "OnceValues"},
	"time":     {"DateTime", "DateOnly", "TimeOnly"},
	"unsafe":   {"String", "StringData", "SliceData"},
}

func ruleR1(c *checkCtx, f *File) {
	for _, im := range f.AST.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		if _, bad := r1Imports[p]; bad {
			c.add(f.at(im.Pos(), "R1", "import "+strconv.Quote(p)+" needs Go >= 1.20"))
		}
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if p, ok := f.pkgOf(x.X); ok {
				for _, name := range r1Selectors[p] {
					if x.Sel.Name == name {
						c.add(f.at(x.Pos(), "R1", path.Base(p)+"."+name+" needs Go >= 1.20"))
					}
				}
			}
		case *ast.CallExpr:
			id, ok := x.Fun.(*ast.Ident)
			if !ok || (id.Name != "min" && id.Name != "max" && id.Name != "clear") || id.Obj != nil {
				return true
			}
			if c.ix.decls[f.Dir][id.Name] {
				return true
			}
			c.add(f.at(id.Pos(), "R1", "builtin "+id.Name+" needs Go >= 1.21"))
		}
		return true
	})
}

// ---------------- R2 ----------------

var r2Scope = []string{"internal/translate/", "internal/proxy/", "internal/svc/", "internal/pump/", "internal/httpx/"}

func ruleR2(c *checkCtx, f *File) {
	if f.Test || !under(f.Rel, r2Scope...) {
		return
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		if st, ok := n.(*ast.StructType); ok {
			for _, fl := range st.Fields.List {
				if fl.Tag != nil {
					c.add(f.at(fl.Tag.Pos(), "R2", "struct tags are forbidden in body-handling packages (bodies are *jsonedit.Obj)"))
				}
			}
		}
		return true
	})
	for _, d := range f.AST.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var target ast.Expr
			if _, isJSON := f.sel(call.Fun, "encoding/json", "Unmarshal"); isJSON && len(call.Args) == 2 {
				target = call.Args[1]
			} else if se, ok := call.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == "Decode" && len(call.Args) == 1 {
				target = call.Args[0]
			}
			if target == nil {
				return true
			}
			if ok, why := c.targetAllowed(f, target); !ok {
				c.add(f.at(call.Pos(), "R2", "JSON decode into a non-jsonedit type ("+why+")"))
			}
			return true
		})
	}
}

// targetAllowed decides whether a decode target is a generic/jsonedit value.
func (c *checkCtx) targetAllowed(f *File, target ast.Expr) (bool, string) {
	for {
		if u, ok := target.(*ast.UnaryExpr); ok && u.Op == token.AND {
			target = u.X
			continue
		}
		if p, ok := target.(*ast.ParenExpr); ok {
			target = p.X
			continue
		}
		break
	}
	id, ok := target.(*ast.Ident)
	if !ok {
		return false, "target type cannot be determined; decode into a local var of a generic type"
	}
	typ := declaredType(id)
	if typ == nil {
		return false, "target " + id.Name + " has no determinable type"
	}
	return c.typeAllowed(f, typ)
}

func declaredType(id *ast.Ident) ast.Expr {
	if id.Obj == nil {
		return nil
	}
	switch d := id.Obj.Decl.(type) {
	case *ast.ValueSpec:
		if d.Type != nil {
			return d.Type
		}
		for i, n := range d.Names {
			if n.Name == id.Name && i < len(d.Values) {
				return exprType(d.Values[i])
			}
		}
	case *ast.AssignStmt:
		for i, l := range d.Lhs {
			if li, ok := l.(*ast.Ident); ok && li.Name == id.Name && i < len(d.Rhs) {
				return exprType(d.Rhs[i])
			}
		}
	case *ast.Field:
		return d.Type
	}
	return nil
}

func exprType(e ast.Expr) ast.Expr {
	switch x := e.(type) {
	case *ast.CompositeLit:
		return x.Type
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return exprType(x.X)
		}
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "new" && len(x.Args) == 1 {
			return x.Args[0]
		}
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "make" && len(x.Args) >= 1 {
			return x.Args[0]
		}
	}
	return nil
}

func (c *checkCtx) typeAllowed(f *File, t ast.Expr) (bool, string) {
	switch x := t.(type) {
	case nil:
		return false, "unknown type"
	case *ast.StarExpr:
		return c.typeAllowed(f, x.X)
	case *ast.MapType, *ast.ArrayType, *ast.InterfaceType:
		return true, ""
	case *ast.StructType:
		return false, "anonymous struct"
	case *ast.SelectorExpr:
		if p, ok := f.pkgOf(x.X); ok {
			if strings.HasSuffix(p, "/internal/jsonedit") || p == "encoding/json" {
				return true, ""
			}
			return false, path.Base(p) + "." + x.Sel.Name
		}
		return false, "selector type"
	case *ast.Ident:
		switch x.Name {
		case "any", "string", "bool", "int", "int64", "uint64", "float64", "byte":
			return true, ""
		}
		if u, ok := c.ix.types[f.Dir][x.Name]; ok {
			if _, isStruct := u.(*ast.StructType); isStruct {
				return false, "struct type " + x.Name
			}
			return true, ""
		}
		return false, "type " + x.Name
	}
	return false, "unsupported type expression"
}

// ---------------- R3 ----------------

func ruleR3(c *checkCtx, f *File) {
	ast.Inspect(f.AST, func(n ast.Node) bool {
		if _, ok := f.sel(n, "sync", "RWMutex"); ok {
			c.add(f.at(n.Pos(), "R3", "sync.RWMutex is forbidden; use one sync.Mutex per structure"))
		}
		return true
	})
}

// ---------------- R4 ----------------

func ruleR4(c *checkCtx, f *File) {
	if f.Test || !(isInternal(f) || strings.HasPrefix(f.Rel, "cmd/")) || under(f.Rel, "internal/testkit/", "internal/httpx/", "internal/pump/", "internal/proxy/writeresult.go") {
		return
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if se, ok := call.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == "WriteHeader" {
				c.add(f.at(call.Pos(), "R4", "WriteHeader( is legal only in httpx, pump and proxy/writeresult.go"))
			}
		}
		return true
	})
}

// ---------------- R5 ----------------

var r5Literals = []string{"[DONE]", "message_stop", "response.completed", "response.failed"}

func r5Allowed(rel string) bool {
	if under(rel, "internal/translate/msgstream/", "internal/translate/responses/", "internal/svc/nvidia/messages/", "internal/svc/nvidia/responses/", "internal/sse/") {
		return true
	}
	if under(rel, "internal/svc/nous/", "internal/svc/openrouter/") {
		b := strings.ToLower(path.Base(rel))
		return strings.Contains(b, "translat") || strings.Contains(b, "stream") || strings.Contains(b, "sse")
	}
	return false
}

func ruleR5(c *checkCtx, f *File) {
	if f.Test || !isInternal(f) || under(f.Rel, "internal/testkit/") {
		return
	}
	hard := under(f.Rel, "internal/pump/", "internal/proxy/", "internal/svc/nvidia/native/", "internal/httpx/")
	if r5Allowed(f.Rel) {
		return
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		if s, ok := lit(n); ok {
			for _, l := range r5Literals {
				if strings.Contains(s, l) {
					fd := f.at(n.Pos(), "R5", "stream terminal literal "+strconv.Quote(l)+" outside translators")
					fd.Hard = hard
					c.add(fd)
					break
				}
			}
		}
		return true
	})
}

// ---------------- R6 ----------------

func ruleR6(c *checkCtx, f *File) {
	if f.Test || !(isInternal(f) || strings.HasPrefix(f.Rel, "cmd/")) {
		return
	}
	if under(f.Rel, "internal/envfile/", "internal/app/") {
		return
	}
	if strings.HasPrefix(f.Rel, "cmd/") && f.Base == "main.go" && strings.Count(f.Rel, "/") == 2 {
		return
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		if name, ok := f.sel(n, "os", "Getenv", "LookupEnv", "Setenv", "Unsetenv", "Environ", "Clearenv", "ExpandEnv"); ok {
			c.add(f.at(n.Pos(), "R6", "os."+name+" is legal only in envfile, app and cmd/*/main.go (read config through envfile.Current())"))
		}
		return true
	})
}

// ---------------- R7 ----------------

var r7Allowed = []string{"internal/pump/reader.go", "internal/regclient/", "internal/modelstore/", "internal/app/", "internal/catalog/",
	"internal/testkit/", "internal/keypool/", "internal/envfile/", "internal/proxy/"}

func ruleR7(c *checkCtx, f *File) {
	if f.Test || !isInternal(f) || under(f.Rel, r7Allowed...) {
		return
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		if ct, ok := n.(*ast.ChanType); ok {
			c.add(f.at(ct.Pos(), "R7", "chan types are legal only in pump/reader.go, regclient, modelstore, app, catalog, keypool, envfile, proxy and testkit"))
		}
		return true
	})
}

// ---------------- R8 ----------------

func ruleR8(c *checkCtx, f *File) {
	if f.Test || !isInternal(f) {
		return
	}
	first := strings.SplitN(strings.TrimPrefix(string(f.Src), "\xef\xbb\xbf"), "\n", 2)[0]
	first = strings.TrimRight(first, "\r")
	const pfx = "// Parity:"
	fd := Finding{File: f.Rel, Line: 1, Col: 1, Rule: "R8"}
	if !strings.HasPrefix(first, pfx) {
		fd.Msg = "first line must be a \"// Parity: <py file>:<lines> | <IDs>\" header (or \"// Parity: n/a (<reason>)\")"
		c.add(fd)
		return
	}
	body := strings.TrimSpace(strings.TrimPrefix(first, pfx))
	if strings.HasPrefix(body, "n/a") {
		rest := strings.TrimSpace(strings.TrimPrefix(body, "n/a"))
		if !strings.HasPrefix(rest, "(") || !strings.Contains(rest, ")") || len(rest) < 4 {
			fd.Msg = "\"// Parity: n/a\" needs a parenthesised reason"
			c.add(fd)
		}
		return
	}
	i := strings.Index(body, "|")
	if i <= 0 || strings.TrimSpace(body[:i]) == "" || strings.TrimSpace(body[i+1:]) == "" {
		fd.Msg = "Parity header must read \"<py file>:<lines> | <IDs>\""
		c.add(fd)
	}
}

// ---------------- R9 ----------------

func isAcquire(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	se, ok := call.Fun.(*ast.SelectorExpr)
	return ok && se.Sel.Name == "Acquire"
}

func ruleR9(c *checkCtx, f *File) {
	// Tests are exempt: expected-failure acquisitions (_, _, err := p.Acquire) hold no lease;
	// leaks in tests are caught by the quiescence invariant instead.
	if f.Test || under(f.Rel, "internal/keypool/") {
		return
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ExprStmt:
			if isAcquire(x.X) {
				c.add(f.at(x.Pos(), "R9", "result of Acquire (a *keypool.Lease) is discarded"))
			}
		case *ast.GoStmt:
			if isAcquire(x.Call) {
				c.add(f.at(x.Pos(), "R9", "result of Acquire (a *keypool.Lease) is discarded"))
			}
		case *ast.DeferStmt:
			if isAcquire(x.Call) {
				c.add(f.at(x.Pos(), "R9", "result of Acquire (a *keypool.Lease) is discarded"))
			}
		case *ast.AssignStmt:
			if len(x.Rhs) == 1 && isAcquire(x.Rhs[0]) && len(x.Lhs) >= 1 {
				if id, ok := x.Lhs[0].(*ast.Ident); ok && id.Name == "_" {
					c.add(f.at(x.Pos(), "R9", "the *keypool.Lease returned by Acquire is assigned to _"))
				}
			}
			if len(x.Lhs) == 1 && len(x.Rhs) == 1 {
				if l, ok := x.Lhs[0].(*ast.Ident); ok && l.Name == "_" {
					if r, ok := x.Rhs[0].(*ast.Ident); ok && strings.HasSuffix(strings.ToLower(r.Name), "lease") {
						c.add(f.at(x.Pos(), "R9", "a lease ("+r.Name+") is discarded with _ ="))
					}
				}
			}
		}
		return true
	})
}

// ---------------- R10 ----------------

var r10Words = []string{"_legacy", "blackbox", "opencode", "coarena"}

func ruleR10(c *checkCtx, f *File) {
	for _, im := range f.AST.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		for _, seg := range strings.Split(strings.ToLower(p), "/") {
			for _, w := range r10Words {
				if seg == w {
					fd := f.at(im.Pos(), "R10", "import of "+strconv.Quote(p)+" (frozen, removed or legacy code)")
					fd.Hard = true
					c.add(fd)
				}
			}
		}
	}
	if f.Test || under(f.Rel, "tools/archlint/") {
		return
	}
	low := strings.ToLower(string(f.Src))
	if i := strings.Index(low, "coar"+"ena"); i >= 0 {
		line := 1 + strings.Count(low[:i], "\n")
		c.add(Finding{File: f.Rel, Line: line, Col: 1, Rule: "R10", Msg: "the removed provider name may appear only in waivers, tests and the design document", Hard: true})
	}
}

// ---------------- R11 ----------------

var lowerLayer = []string{"jsonedit", "sse", "keypool", "errclass", "metrics", "httpx", "envfile", "logx", "model", "modelstore",
	"regclient", "respstore", "ctxrecovery", "translate", "pump", "scope", "catalog"}

var upperLayer = []string{"proxy", "svc", "catalogapi", "app"}

func keyIn(key string, set ...string) bool {
	for _, s := range set {
		if key == s || strings.HasPrefix(key, s+"/") {
			return true
		}
	}
	return false
}

func ruleR11(c *checkCtx, f *File) {
	if f.Test || !isInternal(f) {
		return
	}
	self := strings.TrimPrefix(f.Dir, "internal/")
	for _, im := range f.AST.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		if strings.HasPrefix(p, modulePath+"/cmd") || strings.HasPrefix(p, modulePath+"/tools") {
			c.add(f.at(im.Pos(), "R11", "internal code may not import "+strconv.Quote(p)))
			continue
		}
		key := internalKey(p)
		if key == "" {
			continue
		}
		msg := ""
		switch {
		case keyIn(key, "testkit") && !keyIn(self, "testkit"):
			msg = "production code may not import testkit"
		case keyIn(self, "jsonedit", "sse") && key != self:
			msg = self + " imports nothing internal"
		case keyIn(self, "translate"):
			if !(key == "jsonedit" || key == "sse" || key == "translate/messages" || key == self) {
				msg = "translate/* may import only jsonedit, sse and translate/messages"
			}
		case keyIn(self, "pump"):
			if !(key == "httpx" || key == "sse" || key == "jsonedit" || key == self) {
				msg = "pump may import only httpx, sse and jsonedit"
			}
		case keyIn(self, "proxy"):
			ok := false
			for _, a := range []string{"keypool", "errclass", "httpx", "pump", "jsonedit", "sse", "model", "metrics", "respstore", "ctxrecovery", "envfile", "logx", "proxy"} {
				ok = ok || key == a
			}
			if !ok {
				msg = "proxy may import only keypool, errclass, httpx, pump, jsonedit, sse, model, metrics, respstore, ctxrecovery, envfile and logx"
			}
		case keyIn(self, "svc"):
			if a, b := svcOf(self), svcOf(key); keyIn(key, "svc") && a != "" && b != "" && a != b {
				msg = "services never import another service (" + a + " -> " + b + ")"
			} else if keyIn(key, "svc/nvidia") && keyIn(self, "svc/nvidia") {
				if sa, sb := nvidiaSub(self), nvidiaSub(key); sa != "" && sb != "" && sa != sb {
					msg = "svc/nvidia subpackages never import each other (" + sa + " -> " + sb + ")"
				}
			}
		case keyIn(self, lowerLayer...):
			if keyIn(key, upperLayer...) {
				msg = self + " is a lower layer and may not import " + key
			}
		}
		if msg == "" && keyIn(self, "app") && keyIn(key, "svc", "proxy") {
			msg = "app may not import services or proxy"
		}
		if msg != "" {
			c.add(f.at(im.Pos(), "R11", msg))
		}
	}
}

func svcOf(key string) string {
	if !strings.HasPrefix(key, "svc/") {
		return ""
	}
	return strings.Split(key, "/")[1]
}

func nvidiaSub(key string) string {
	parts := strings.Split(key, "/")
	if len(parts) >= 3 && parts[0] == "svc" && parts[1] == "nvidia" {
		return parts[2]
	}
	return ""
}

// ---------------- R12 ----------------

// secretish recognises expressions that hold a keypool.Secret: the Key()/Secret()
// accessors of a lease or key entry, a .Secret field, or an identifier declared
// with the type keypool.Secret.
func secretish(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.CallExpr:
		if se, ok := x.Fun.(*ast.SelectorExpr); ok {
			return se.Sel.Name == "Key" || se.Sel.Name == "Secret"
		}
	case *ast.SelectorExpr:
		return x.Sel.Name == "Secret"
	case *ast.Ident:
		if se, ok := declaredType(x).(*ast.SelectorExpr); ok {
			return se.Sel.Name == "Secret"
		}
	}
	return false
}

func ruleR12(c *checkCtx, f *File) {
	if f.Test || under(f.Rel, "internal/keypool/") {
		return
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if se, ok := call.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == "Reveal" && len(call.Args) == 0 && !under(f.Rel, "internal/proxy/") {
			c.add(f.at(call.Pos(), "R12", "Secret.Reveal() is legal only inside proxy request building"))
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Obj == nil && id.Name == "string" && len(call.Args) == 1 && secretish(call.Args[0]) {
			c.add(f.at(call.Pos(), "R12", "convert a keypool.Secret to string only through Reveal()"))
		}
		if at, ok := call.Fun.(*ast.ArrayType); ok && at.Len == nil && len(call.Args) == 1 && secretish(call.Args[0]) {
			if id, ok := at.Elt.(*ast.Ident); ok && id.Name == "byte" {
				c.add(f.at(call.Pos(), "R12", "convert a keypool.Secret to bytes only through Reveal()"))
			}
		}
		return true
	})
}

// ---------------- R13 ----------------

func paramNames(ft *ast.FuncType) map[string]bool {
	out := map[string]bool{}
	if ft.Params != nil {
		for _, p := range ft.Params.List {
			for _, n := range p.Names {
				if n.Name != "_" {
					out[n.Name] = true
				}
			}
		}
	}
	return out
}

func ruleR13(c *checkCtx, f *File) {
	if f.Test || !(isInternal(f) || strings.HasPrefix(f.Rel, "cmd/") || strings.HasPrefix(f.Rel, "tools/")) {
		return
	}
	var walk func(body ast.Node, params map[string]bool)
	walk = func(body ast.Node, params map[string]bool) {
		ast.Inspect(body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				inner := map[string]bool{}
				for k := range params {
					inner[k] = true
				}
				for k := range paramNames(x.Type) {
					inner[k] = true
				}
				walk(x.Body, inner)
				return false
			case *ast.RangeStmt:
				for _, e := range []ast.Expr{x.Key, x.Value} {
					if id, ok := e.(*ast.Ident); ok && params[id.Name] {
						c.add(f.at(id.Pos(), "R13", "loop variable "+id.Name+" shadows or overwrites a function parameter"))
					}
				}
			case *ast.ForStmt:
				if as, ok := x.Init.(*ast.AssignStmt); ok {
					for _, l := range as.Lhs {
						if id, ok := l.(*ast.Ident); ok && params[id.Name] {
							c.add(f.at(id.Pos(), "R13", "loop variable "+id.Name+" shadows or overwrites a function parameter"))
						}
					}
				}
			}
			return true
		})
	}
	for _, d := range f.AST.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			walk(fd.Body, paramNames(fd.Type))
		}
	}
}

// ---------------- R15 ----------------

func ruleR15(c *checkCtx, f *File) {
	if f.Test || !under(f.Rel, "internal/pump/") {
		return
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if se, ok := call.Fun.(*ast.SelectorExpr); ok && (se.Sel.Name == "SetReadDeadline" || se.Sel.Name == "SetDeadline") {
				c.add(f.at(call.Pos(), "R15", se.Sel.Name+" cancels a pending read on idle; keep the read and use a timer in the select"))
			}
			if _, ok := f.sel(call.Fun, "context", "WithTimeout", "WithDeadline"); ok {
				c.add(f.at(call.Pos(), "R15", "context timeouts cancel a pending upstream read; keep the read and use a timer in the select"))
			}
		}
		return true
	})
}

// ---------------- R16 ----------------

var sharedPkgs = []string{"errclass", "keypool", "httpx", "proxy", "pump", "jsonedit", "sse", "metrics", "model", "respstore", "ctxrecovery", "envfile", "logx", "translate/messages"}

// policyKey folds a function name for the R16 comparison: case-insensitive and
// without underscores, so the reference defect "_should_cooldown_key" and its Go
// spellings shouldCooldownKey / _shouldCooldownKey all meet ShouldCooldownKey.
func policyKey(name string) string {
	return strings.ToLower(strings.ReplaceAll(name, "_", ""))
}

// policyHelpers are the cooldown / retry / classification helpers whose
// behaviour must not diverge per wrapper (WRAPPER_CONTRACT B-21). Ordinary
// private names such as parse, new or default are deliberately not here.
var policyHelpers = map[string]bool{
	"shouldcooldownkey": true, "parseretryafter": true, "parseretryafternvidia": true,
	"isretriablestatus": true, "clampcooldown": true, "backoffseconds": true,
}

// isPolicyHelper reports whether a shared exported function belongs to the
// cooldown/classification family: the curated names above and Classify<X>
// (a bare Classify is too generic a word to reserve in every service).
func isPolicyHelper(name string) bool {
	k := policyKey(name)
	return policyHelpers[k] || (strings.HasPrefix(k, "classify") && len(k) > len("classify"))
}

func ruleR16(c *checkCtx, f *File) {
	if f.Test || !under(f.Rel, "internal/svc/") {
		return
	}
	shared := map[string]string{}
	for _, p := range sharedPkgs {
		for name := range c.ix.funcs["internal/"+p] {
			if isPolicyHelper(name) {
				shared[policyKey(name)] = p + "." + name
			}
		}
	}
	for _, d := range f.AST.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
			if orig, ok := shared[policyKey(fd.Name.Name)]; ok {
				c.add(f.at(fd.Name.Pos(), "R16", fd.Name.Name+" shadows the shared helper "+orig+"; improve the shared helper instead of forking it"))
			}
		}
	}
}

// ---------------- R17 ----------------

func ruleR17(c *checkCtx, f *File) {
	if f.Test || !(isInternal(f) || strings.HasPrefix(f.Rel, "cmd/")) {
		return
	}
	norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, "_", "")) }
	for _, im := range f.AST.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		if strings.Contains(norm(p), "basewrapper") {
			c.add(f.at(im.Pos(), "R17", "import of the reference BaseWrapper middleware (AUTH-043 is informational, not product)"))
		}
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && norm(id.Name) == "basewrapper" {
			c.add(f.at(id.Pos(), "R17", "identifier "+id.Name+" revives the reference BaseWrapper auth/limit middleware (AUTH-043)"))
		}
		return true
	})
}
