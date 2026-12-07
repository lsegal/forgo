// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"errors"
	"go/ast"
	"go/token"
	"internal/fgoeval"
	"maps"
	"reflect"
)

// evalQuote implements the Quote(func(){ ... }) builtin available inside
// //fgo:macro bodies. It captures the function literal's body as an AST
// template (without evaluating it), substitutes any Splice(x) call it finds
// for the NodeVal bound to x in the current macro scope, and returns the
// result as a NodeVal. A single-statement expression template unwraps to
// that expression, so the macro can be used in expression position.
func (in *Interp) evalQuote(sc scope, call *ast.CallExpr) Value {
	if len(call.Args) != 1 {
		fail("forgo: Quote takes exactly one func literal argument")
	}
	lit, ok := call.Args[0].(*ast.FuncLit)
	if !ok {
		fail("forgo: Quote's argument must be a func literal, e.g. Quote(func(){ ... })")
	}

	body := in.subst(sc, lit.Body).(*ast.BlockStmt)

	if len(body.List) == 1 {
		if es, ok := body.List[0].(*ast.ExprStmt); ok {
			return NodeVal{Node: es.X}
		}
		return NodeVal{Node: body.List[0]}
	}
	return NodeVal{Node: body}
}

// subst deep-clones n, replacing every Splice(x) call expression it finds
// with a copy of the syntax tree bound to local variable x (which must hold
// a NodeVal, i.e. be a macro parameter or a value derived from one).
func (in *Interp) subst(sc scope, n ast.Node) ast.Node {
	return in.copyTree(n, func(n ast.Node) ast.Node {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return nil
		}
		if name, ok := call.Fun.(*ast.Ident); !ok || name.Name != "Splice" {
			return nil
		}
		if len(call.Args) != 1 {
			fail("forgo: Splice takes exactly one argument")
		}
		argName, ok := call.Args[0].(*ast.Ident)
		if !ok {
			fail("forgo: Splice's argument must be a local variable bound to a macro parameter")
		}
		v, ok := sc.get(argName.Name)
		if !ok {
			fail("forgo: undefined: %s", argName.Name)
		}
		nv, ok := v.(NodeVal)
		if !ok {
			fail("forgo: Splice(%s): %s is not a quoted node", argName.Name, argName.Name)
		}
		return in.copyTree(nv.Node, nil)
	})
}

var (
	nodeType = reflect.TypeFor[ast.Node]()
	posType  = reflect.TypeFor[token.Pos]()
)

// copyTree deep copies syntax tree n. If replace is set n is a template:
// nodes for which replace returns a node are replaced by it, and what the
// parser resolved identifiers to is dropped, since they are resolved where
// the template is used. The copies of a template are at in.TemplatePos.
func (in *Interp) copyTree(n ast.Node, replace func(ast.Node) ast.Node) ast.Node {
	var cp func(v reflect.Value) reflect.Value
	cp = func(v reflect.Value) reflect.Value {
		switch v.Kind() {
		case reflect.Pointer:
			if v.IsNil() || !v.Type().Implements(nodeType) {
				return v
			}
			if replace != nil {
				if r := replace(v.Interface().(ast.Node)); r != nil {
					return reflect.ValueOf(r)
				}
			}
			c := reflect.New(v.Type().Elem())
			c.Elem().Set(v.Elem())
			for i := 0; i < c.Elem().NumField(); i++ {
				if f := c.Elem().Field(i); f.CanSet() {
					f.Set(cp(f))
				}
			}
			if id, ok := c.Interface().(*ast.Ident); ok && replace != nil {
				id.Obj = nil
			}
			if in.Copied != nil {
				in.Copied(c.Interface().(ast.Node), v.Interface().(ast.Node), replace != nil)
			}
			return c
		case reflect.Interface:
			if v.IsNil() {
				return v
			}
			e := cp(v.Elem())
			if !e.Type().AssignableTo(v.Type()) {
				fail("forgo: Splice used where a %s can't be", e.Type())
			}
			c := reflect.New(v.Type()).Elem()
			c.Set(e)
			return c
		case reflect.Slice:
			if v.IsNil() {
				return v
			}
			c := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			for i := 0; i < v.Len(); i++ {
				c.Index(i).Set(cp(v.Index(i)))
			}
			return c
		}
		if v.Type() == posType && v.Int() != 0 && replace != nil && in.TemplatePos.IsValid() {
			return reflect.ValueOf(in.TemplatePos)
		}
		return v
	}
	return cp(reflect.ValueOf(n)).Interface().(ast.Node)
}

// ExpandMacros is like ExpandMacrosImporting for packages that don't call
// macros of other packages.
func ExpandMacros(fset *token.FileSet, files []*ast.File) error {
	return ExpandMacrosImporting(fset, files, nil)
}

// ExpandMacrosImporting removes every //fgo:macro function declaration from
// files (macros are never type-checked as ordinary functions) and rewrites
// every call to one, or to one exported by an imported package, into the AST
// it expands to, the way the compiler does before type checking. files must
// have been parsed with comments, so the directives are visible, and without
// parser.SkipObjectResolution, which is how variables that shadow macros and
// imports are told from them. It mutates files in place.
//
// importPkg returns the package with the given import path (a
// *types.Package), or nil. The type checker will import the same ones, so
// it should remember them.
func ExpandMacrosImporting(fset *token.FileSet, files []*ast.File, importPkg func(path string) Package) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if re, ok := r.(fgoeval.Error); ok {
				err = re.Err
				return
			}
			panic(r)
		}
	}()

	return newExpander(fset).expand(files, importPkg)
}

func newExpander(fset *token.FileSet) *expander {
	return &expander{
		fset:     fset,
		macros:   map[string]*ast.FuncDecl{},
		shadowed: map[string]bool{},
		parsed:   map[string]bool{},
		interp:   &Interp{Funcs: map[string]*ast.FuncDecl{}, Fset: fset},
	}
}

// imports returns the imports of each of files, after adding the macros they
// make available to ex.macros.
func (ex *expander) imports(files []*ast.File, importPkg func(path string) Package) ([][]*fileImport, error) {
	imports := make([][]*fileImport, len(files))
	for i, f := range files {
		for _, spec := range f.Imports {
			imp := newFileImport(spec, importPkg)
			if imp == nil {
				continue
			}
			imports[i] = append(imports[i], imp)
			if imp.pkg == nil || PackageLibraries == nil {
				continue
			}
			macros, _, err := parseLibraries(ex.fset, PackageLibraries(imp.pkg), ex.parsed)
			if err != nil {
				return nil, err
			}
			maps.Copy(ex.macros, macros)
		}
	}
	return imports, nil
}

func (ex *expander) expand(files []*ast.File, importPkg func(path string) Package) error {
	imports, err := ex.imports(files, importPkg)
	if err != nil {
		return err
	}
	macros := make([][]ast.Node, len(files))
	for i, f := range files {
		kept := f.Decls[:0]
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && IsMacro(fd) {
				ex.macros[fd.Name.Name] = fd
				macros[i] = append(macros[i], fd)
				continue
			}
			kept = append(kept, d)
		}
		f.Decls = kept
	}

	if len(ex.macros) == 0 {
		return nil
	}

	for i, f := range files {
		for _, d := range f.Decls {
			ex.resolve(d, imports[i], false)
		}
		for _, d := range macros[i] {
			ex.resolve(d, imports[i], true)
		}
	}
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil && (ex.cp == nil || ex.cp.owns(fd)) {
				ex.block(fd.Body)
			}
		}
	}
	return nil
}

// resolve gives the calls of other packages' macros in n their qualified
// names, and marks the imports that are used by them, or by n if it is a
// macro itself.
func (ex *expander) resolve(n ast.Node, imports []*fileImport, macro bool) {
	writable := ex.cp == nil || ex.cp.owns(n)
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			if n.Obj != nil && fgoeval.IsPredeclared(n.Name) {
				ex.shadowed[n.Name] = true
			}
			if macro && n.Obj == nil {
				for _, imp := range imports {
					if imp.name == "." || imp.name == n.Name {
						imp.markUsed()
					}
				}
			}
		case *ast.CallExpr:
			if imp, key := ex.libraryMacro(n, imports); imp != nil && writable {
				imp.markUsed()
				n.Fun = &ast.Ident{NamePos: n.Fun.Pos(), Name: key}
			}
		}
		return true
	})
}

// libraryMacro returns the qualified name of the macro of another package
// that call is a call of, and the import it comes from, or nil.
func (ex *expander) libraryMacro(call *ast.CallExpr, imports []*fileImport) (*fileImport, string) {
	pkg := "."
	var name *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		if fun.Obj != nil || ex.macros[fun.Name] != nil {
			return nil, ""
		}
		name = fun
	case *ast.SelectorExpr:
		x, ok := fun.X.(*ast.Ident)
		if !ok || x.Obj != nil {
			return nil, ""
		}
		pkg, name = x.Name, fun.Sel
	default:
		return nil, ""
	}
	for _, imp := range imports {
		if imp.pkg == nil || imp.name != pkg || !name.IsExported() {
			continue
		}
		if key := fgoeval.Qualified(imp.pkg.Path(), name.Name); ex.macros[key] != nil {
			return imp, key
		}
	}
	return nil, ""
}

// maxMacroDepth limits how deeply macro expansions may nest, so that a
// macro expanding to a call to itself is an error. The compiler's expander
// (cmd/compile/internal/noder/forgo_macro.go) has the same limit.
const maxMacroDepth = 1000

var errMacroDepth = errors.New("expansion nested too deeply (does the macro expand to itself?)")

type expander struct {
	fset   *token.FileSet
	macros map[string]*ast.FuncDecl // by name, or qualified name for those of other packages
	parsed map[string]bool          // libraries in macros, by path
	interp *Interp
	depth  int         // nesting of macro calls produced by other macro calls
	cp     *copyExpand // if set, expand for ExpandCopy

	// shadowed has the predeclared identifiers that the package declares
	// something else as, anywhere.
	shadowed map[string]bool
}

// evalMacroCall runs the macro and returns the (not yet further-expanded)
// node it produced.
func (ex *expander) evalMacroCall(fdecl *ast.FuncDecl, call *ast.CallExpr) ast.Node {
	node, err := ex.runMacro(fdecl, call)
	if err != nil && ex.cp != nil {
		return ex.cp.failed(call, "macro %s: %v", fdecl.Name.Name, err)
	}
	if err != nil {
		fail("%v: macro %s: %v", ex.fset.Position(call.Pos()), fdecl.Name.Name, err)
	}
	// The library's predeclared identifiers are ordinary names again,
	// unless they mean something else here.
	ast.Inspect(node, func(n ast.Node) bool {
		if n, ok := n.(*ast.Ident); ok {
			if path, name, ok := fgoeval.SplitQualified(n.Name); ok && path == "" && !ex.shadowed[name] {
				n.Name = name
			}
		}
		return true
	})
	return node
}

func (ex *expander) runMacro(fdecl *ast.FuncDecl, call *ast.CallExpr) (_ ast.Node, err error) {
	if ex.cp != nil {
		if err := ex.cp.start(ex, fdecl, call); err != nil {
			return nil, err
		}
		defer ex.cp.recover(&err)
	}
	if ex.depth >= maxMacroDepth {
		return nil, errMacroDepth
	}
	argNodes := make([]ast.Node, len(call.Args))
	for i, a := range call.Args {
		argNodes[i] = a
	}
	return ex.interp.EvalMacro(fdecl, argNodes)
}

// misused reports a call of a macro whose expansion does not fit where the
// call is. It returns what to use instead of the call.
func (ex *expander) misused(call *ast.CallExpr, format string, args ...any) *ast.CallExpr {
	if ex.cp == nil {
		fail("%v: "+format, append([]any{ex.fset.Position(call.Pos())}, args...)...)
	}
	return ex.cp.failed(call, format, args...)
}

func (ex *expander) block(b *ast.BlockStmt) {
	if b != nil { // it can be in source that doesn't parse
		b.List = ex.stmts(b.List)
	}
}

func (ex *expander) stmts(list []ast.Stmt) []ast.Stmt {
	var out []ast.Stmt
	for _, s := range list {
		out = append(out, ex.stmt(s)...)
	}
	return out
}

// nodeToStmts flattens a macro expansion result for insertion into a
// statement list.
func nodeToStmts(n ast.Node) []ast.Stmt {
	switch x := n.(type) {
	case *ast.BlockStmt:
		return x.List
	case ast.Stmt:
		return []ast.Stmt{x}
	case ast.Expr:
		return []ast.Stmt{&ast.ExprStmt{X: x}}
	}
	fail("forgo: macro expansion produced unsupported node %T", n)
	return nil
}

func (ex *expander) stmt(s ast.Stmt) []ast.Stmt {
	switch x := s.(type) {
	case *ast.BlockStmt:
		ex.block(x)
		return []ast.Stmt{x}

	case *ast.ExprStmt:
		if call, ok := x.X.(*ast.CallExpr); ok {
			if fdecl, ok := ex.macroFor(call); ok {
				node := ex.evalMacroCall(fdecl, call)
				return ex.expandProduced(node)
			}
		}
		x.X = ex.expr(x.X)
		return []ast.Stmt{x}

	case *ast.LabeledStmt:
		if out := ex.stmt(x.Stmt); len(out) == 1 {
			x.Stmt = out[0]
		} else {
			x.Stmt = &ast.BlockStmt{Lbrace: x.Stmt.Pos(), List: out, Rbrace: x.Stmt.End()}
		}
		return []ast.Stmt{x}

	case *ast.SendStmt:
		x.Chan = ex.expr(x.Chan)
		x.Value = ex.expr(x.Value)
		return []ast.Stmt{x}

	case *ast.GoStmt:
		x.Call = ex.callStmt(x.Call)
		return []ast.Stmt{x}

	case *ast.DeferStmt:
		x.Call = ex.callStmt(x.Call)
		return []ast.Stmt{x}

	case *ast.ThrowStmt:
		x.X = ex.expr(x.X)
		return []ast.Stmt{x}

	case *ast.WithStmt:
		x.Value = ex.expr(x.Value)
		ex.block(x.Body)
		return []ast.Stmt{x}

	case *ast.PostfixIfStmt:
		x.Cond = ex.expr(x.Cond)
		if out := ex.stmt(x.Stmt); len(out) == 1 {
			x.Stmt = out[0]
			return []ast.Stmt{x}
		} else {
			body := &ast.BlockStmt{Lbrace: x.Pos(), List: out, Rbrace: x.End()}
			return []ast.Stmt{&ast.IfStmt{If: x.Pos(), Cond: x.Cond, Body: body}}
		}

	case *ast.SwitchStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Tag = ex.exprOrNil(x.Tag)
		ex.clauses(x.Body)
		return []ast.Stmt{x}

	case *ast.TypeSwitchStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Assign = ex.simpleStmt(x.Assign)
		ex.clauses(x.Body)
		return []ast.Stmt{x}

	case *ast.SelectStmt:
		ex.clauses(x.Body)
		return []ast.Stmt{x}

	case *ast.ReturnStmt:
		ex.exprs(x.Results)
		return []ast.Stmt{x}

	case *ast.AssignStmt:
		ex.exprs(x.Lhs)
		ex.exprs(x.Rhs)
		return []ast.Stmt{x}

	case *ast.IncDecStmt:
		x.X = ex.expr(x.X)
		return []ast.Stmt{x}

	case *ast.IfStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Cond = ex.expr(x.Cond)
		ex.block(x.Body)
		switch e := x.Else.(type) {
		case *ast.BlockStmt:
			ex.block(e)
		case *ast.IfStmt:
			ex.stmt(e)
		}
		return []ast.Stmt{x}

	case *ast.ForStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Cond = ex.exprOrNil(x.Cond)
		x.Post = ex.simpleStmt(x.Post)
		ex.block(x.Body)
		return []ast.Stmt{x}

	case *ast.RangeStmt:
		x.Key = ex.exprOrNil(x.Key)
		x.Value = ex.exprOrNil(x.Value)
		x.X = ex.expr(x.X)
		ex.block(x.Body)
		return []ast.Stmt{x}

	case *ast.DeclStmt:
		if gd, ok := x.Decl.(*ast.GenDecl); ok {
			for _, spec := range gd.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					ex.exprs(vs.Values)
				}
			}
		}
		return []ast.Stmt{x}

	default:
		return []ast.Stmt{s}
	}
}

// clauses expands macros in the clauses of a switch or select statement.
func (ex *expander) clauses(body *ast.BlockStmt) {
	if body == nil {
		return
	}
	for _, c := range body.List {
		switch c := c.(type) {
		case *ast.CaseClause:
			ex.exprs(c.List)
			c.Body = ex.stmts(c.Body)
		case *ast.CommClause:
			c.Comm = ex.simpleStmt(c.Comm)
			c.Body = ex.stmts(c.Body)
		}
	}
}

// callStmt expands macros in the call of a go or defer statement.
func (ex *expander) callStmt(call *ast.CallExpr) *ast.CallExpr {
	c, ok := ast.Unparen(ex.expr(call)).(*ast.CallExpr)
	if !ok {
		return ex.misused(call, "macro call in go or defer statement does not expand to a call")
	}
	return c
}

// expandProduced recursively expands a freshly produced macro-expansion
// node (which may itself contain further macro calls) and flattens it into
// a statement list.
func (ex *expander) expandProduced(n ast.Node) []ast.Stmt {
	ex.depth++
	defer func() { ex.depth-- }()
	switch x := n.(type) {
	case *ast.BlockStmt:
		ex.block(x)
	case ast.Stmt:
		return ex.stmt(x)
	case ast.Expr:
		n = ex.expr(x)
	}
	return nodeToStmts(n)
}

func (ex *expander) simpleStmt(s ast.Stmt) ast.Stmt {
	if s == nil {
		return nil
	}
	if out := ex.stmt(s); len(out) == 1 {
		return out[0]
	}
	if es, ok := s.(*ast.ExprStmt); ok && ex.cp != nil {
		if call, ok := es.X.(*ast.CallExpr); ok {
			return &ast.ExprStmt{X: ex.misused(call, "macro call does not expand to a single statement")}
		}
	}
	return s
}

func (ex *expander) exprOrNil(e ast.Expr) ast.Expr {
	if e == nil {
		return nil
	}
	return ex.expr(e)
}

func (ex *expander) exprs(list []ast.Expr) {
	for i, e := range list {
		list[i] = ex.expr(e)
	}
}

func (ex *expander) macroFor(call *ast.CallExpr) (*ast.FuncDecl, bool) {
	return macroFor(ex.macros, call)
}

func macroFor(macros map[string]*ast.FuncDecl, call *ast.CallExpr) (*ast.FuncDecl, bool) {
	name, ok := call.Fun.(*ast.Ident)
	if !ok || name.Obj != nil && name.Obj.Kind != ast.Fun {
		return nil, false
	}
	fdecl, ok := macros[name.Name]
	return fdecl, ok
}

func (ex *expander) expr(e ast.Expr) ast.Expr {
	if e == nil {
		return nil
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.UnaryExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.BinaryExpr:
		x.X = ex.expr(x.X)
		x.Y = ex.expr(x.Y)
		return x

	case *ast.SelectorExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.IndexExpr:
		x.X = ex.expr(x.X)
		x.Index = ex.expr(x.Index)
		return x

	case *ast.TryExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.StarExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.CompositeLit:
		ex.exprs(x.Elts)
		return x

	case *ast.KeyValueExpr:
		x.Key = ex.expr(x.Key)
		x.Value = ex.expr(x.Value)
		return x

	case *ast.FuncLit:
		ex.block(x.Body)
		return x

	case *ast.SliceExpr:
		x.X = ex.expr(x.X)
		x.Low = ex.exprOrNil(x.Low)
		x.High = ex.exprOrNil(x.High)
		x.Max = ex.exprOrNil(x.Max)
		return x

	case *ast.TypeAssertExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.CallExpr:
		if fdecl, ok := ex.macroFor(x); ok {
			node := ex.evalMacroCall(fdecl, x)
			if expr, ok := node.(ast.Expr); ok {
				ex.depth++
				expr = ex.expr(expr)
				ex.depth--
				if ex.cp != nil {
					ex.cp.expanded(x, expr)
				}
				return expr
			}
			return ex.misused(x, "macro %s expands to statements, so it can't be used as an expression", fdecl.Name.Name)
		}
		ex.exprs(x.Args)
		x.Fun = ex.expr(x.Fun)
		return x

	default:
		return e
	}
}
