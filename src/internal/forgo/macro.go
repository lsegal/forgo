// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"internal/fgoeval"
	"path"
	"strconv"
)

// evalQuote implements the Quote(func(){ ... }) builtin available inside
// //fgo:macro bodies. It captures the function literal's body as an AST
// template (without evaluating it), substitutes any Splice(x) call it finds
// for the value of x in the current macro scope, and returns the
// result as a NodeVal. A single-statement expression template unwraps to
// that expression, so the macro can be used in expression position.
func (in *Interp) evalQuote(sc *scope, call *ast.CallExpr) Value {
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
// with the value of x in the macro: a syntax tree (a macro parameter or
// something quoted) as it is, a computed scalar as a literal.
func (in *Interp) subst(sc *scope, n ast.Node) ast.Node {
	if n == nil {
		return nil
	}
	switch x := n.(type) {
	case *ast.Ident:
		nn := *x
		nn.Obj = nil
		return &nn

	case *ast.BasicLit:
		nn := *x
		return &nn

	case *ast.ParenExpr:
		nn := *x
		nn.X = in.substExpr(sc, x.X)
		return &nn

	case *ast.UnaryExpr:
		nn := *x
		nn.X = in.substExpr(sc, x.X)
		return &nn

	case *ast.BinaryExpr:
		nn := *x
		nn.X = in.substExpr(sc, x.X)
		nn.Y = in.substExpr(sc, x.Y)
		return &nn

	case *ast.SelectorExpr:
		nn := *x
		nn.X = in.substExpr(sc, x.X)
		nn.Sel = in.subst(sc, x.Sel).(*ast.Ident)
		return &nn

	case *ast.IndexExpr:
		nn := *x
		nn.X = in.substExpr(sc, x.X)
		nn.Index = in.substExpr(sc, x.Index)
		return &nn

	case *ast.CallExpr:
		if name, ok := x.Fun.(*ast.Ident); ok && name.Name == "Splice" {
			if len(x.Args) != 1 {
				fail("forgo: Splice takes exactly one argument")
			}
			v := in.eval(sc, x.Args[0])
			if nv, ok := v.(NodeVal); ok {
				return nv.Node
			}
			return literalNode(x.Pos(), v)
		}
		nn := *x
		nn.Fun = in.substExpr(sc, x.Fun)
		if x.Args != nil {
			args := make([]ast.Expr, len(x.Args))
			for i, a := range x.Args {
				args[i] = in.substExpr(sc, a)
			}
			nn.Args = args
		}
		return &nn

	case *ast.ExprStmt:
		nn := *x
		switch n := in.subst(sc, x.X).(type) {
		case ast.Expr:
			nn.X = n
		default:
			return n // Splice of a statement
		}
		return &nn

	case *ast.ReturnStmt:
		nn := *x
		nn.Results = in.substList(sc, x.Results)
		return &nn

	case *ast.AssignStmt:
		nn := *x
		nn.Lhs = in.substList(sc, x.Lhs)
		nn.Rhs = in.substList(sc, x.Rhs)
		return &nn

	case *ast.IncDecStmt:
		nn := *x
		nn.X = in.substExpr(sc, x.X)
		return &nn

	case *ast.IfStmt:
		nn := *x
		nn.Cond = in.substExpr(sc, x.Cond)
		nn.Body = in.subst(sc, x.Body).(*ast.BlockStmt)
		if x.Else != nil {
			nn.Else = in.subst(sc, x.Else).(ast.Stmt)
		}
		return &nn

	case *ast.BlockStmt:
		nn := *x
		list := make([]ast.Stmt, len(x.List))
		for i, s := range x.List {
			list[i] = in.subst(sc, s).(ast.Stmt)
		}
		nn.List = list
		return &nn

	default:
		// Node kinds not explicitly handled are returned unchanged; they
		// cannot contain a Splice(...) call created from macro parameters
		// in the templates forgo v1 supports.
		return n
	}
}

func (in *Interp) substList(sc *scope, list []ast.Expr) []ast.Expr {
	if list == nil {
		return nil
	}
	out := make([]ast.Expr, len(list))
	for i, e := range list {
		out[i] = in.substExpr(sc, e)
	}
	return out
}

// substExpr is subst where the template needs an expression.
func (in *Interp) substExpr(sc *scope, e ast.Expr) ast.Expr {
	x, ok := in.subst(sc, e).(ast.Expr)
	if !ok {
		fail("forgo: cannot splice a statement where an expression is needed")
	}
	return x
}

// checkComptimeArg fails if v, an argument of comptime function fn, is
// syntax: comptime functions take ordinary values.
func (in *Interp) checkComptimeArg(fn string, v Value) {
	if _, ok := v.(NodeVal); ok {
		fail("forgo: cannot pass unevaluated syntax to comptime function %s; use Literal(x) for the value of a literal macro argument", fn)
	}
}

// evalLiteral implements the Literal(x) builtin available inside
// //fgo:macro bodies: the value of the literal that x, a syntax tree,
// consists of. A number may have a sign. Anything else is an error at x's
// position.
func (in *Interp) evalLiteral(sc *scope, call *ast.CallExpr) Value {
	if len(call.Args) != 1 {
		fail("forgo: Literal takes exactly one argument")
	}
	nv, ok := in.eval(sc, call.Args[0]).(NodeVal)
	if !ok {
		fail("forgo: Literal's argument must be syntax, such as a macro parameter")
	}
	e, _ := nv.Node.(ast.Expr)
	if v := literalOf(e); v != nil {
		return v
	}
	panic(fgoeval.Error{Err: &PosError{Pos: nv.Node.Pos(), Msg: "argument must be a literal"}})
}

// literalOf returns the value of literal e, or nil if e is not one.
func literalOf(e ast.Expr) constant.Value {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return literalOf(x.X)
	case *ast.BasicLit:
		if x.Kind != token.IMAG {
			return constant.MakeFromLiteral(x.Value, x.Kind, 0)
		}
	case *ast.UnaryExpr:
		if x.Op != token.SUB && x.Op != token.ADD {
			return nil
		}
		v := literalOf(x.X)
		if v == nil || v.Kind() != constant.Int && v.Kind() != constant.Float {
			return nil
		}
		return constant.UnaryOp(x.Op, v, 0)
	}
	return nil
}

// literalNode returns a new literal at pos with scalar value v.
func literalNode(pos token.Pos, v Value) ast.Expr {
	text, kind, neg := fgoeval.LiteralText(v)
	if kind == token.IDENT {
		return &ast.Ident{NamePos: pos, Name: text}
	}
	lit := &ast.BasicLit{ValuePos: pos, Kind: kind, Value: text}
	if !neg {
		return lit
	}
	return &ast.UnaryExpr{OpPos: pos, Op: token.SUB, X: lit}
}

// ExpandMacros removes every //fgo:macro function declaration from files
// (macros are never type-checked as ordinary functions) and rewrites every
// call to one elsewhere in the package into the AST it expands to, the way
// the compiler does before type checking. files must have been parsed with
// comments, so the directives are visible. Macros can call the package's
// //fgo:comptime functions. It mutates files in place.
func ExpandMacros(fset *token.FileSet, files []*ast.File) (err error) {
	macros := map[string]*ast.FuncDecl{}
	comptime := map[string]*ast.FuncDecl{}
	macrosIn := map[*ast.File][]*ast.FuncDecl{}
	for _, f := range files {
		kept := f.Decls[:0]
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
				if IsMacro(fd) {
					macros[fd.Name.Name] = fd
					macrosIn[f] = append(macrosIn[f], fd)
					continue
				}
				if IsComptime(fd) {
					comptime[fd.Name.Name] = fd
				}
			}
			kept = append(kept, d)
		}
		f.Decls = kept
	}

	if len(macros) == 0 {
		return nil
	}

	defer func() {
		if r := recover(); r != nil {
			switch r := r.(type) {
			case expandError:
				err = r.err
			case fgoeval.Error:
				err = r.Err
			default:
				panic(r)
			}
		}
	}()
	ex := &expander{
		fset:   fset,
		macros: macros,
		bodies: map[*ast.FuncDecl]bodyState{},
	}
	ex.interp = &Interp{Funcs: comptime, Fset: fset, BeforeCall: ex.beforeCall}
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				ex.funcBody(fd)
			}
		}
	}
	for _, f := range files {
		if len(macrosIn[f]) > 0 {
			keepMacroImports(f, macrosIn[f])
		}
	}
	return nil
}

// keepMacroImports makes the imports of file that only its macros, which
// are gone by now, refer to blank ones, so that the type checker does not
// report them as unused.
func keepMacroImports(file *ast.File, macros []*ast.FuncDecl) {
	inMacros := map[string]bool{}
	for _, fd := range macros {
		qualifiers(fd, inMacros)
	}
	inFile := map[string]bool{}
	for _, d := range file.Decls {
		qualifiers(d, inFile)
	}
	for _, imp := range file.Imports {
		pkgPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(pkgPath)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if inMacros[name] && !inFile[name] && !(pkgPath == "errors" && inFile["throw"]) {
			imp.Name = &ast.Ident{NamePos: imp.Path.Pos(), Name: "_"}
		}
	}
}

// qualifiers adds to names every x in a selector x.f in n, and "throw" if
// n has a throw statement, which can use "errors".
func qualifiers(n ast.Node, names map[string]bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok {
				names[x.Name] = true
			}
		case *ast.ThrowStmt:
			names["throw"] = true
		}
		return true
	})
}

type expander struct {
	fset   *token.FileSet
	macros map[string]*ast.FuncDecl
	interp *Interp
	bodies map[*ast.FuncDecl]bodyState
	depth  int // of macro calls expanding into macro calls
}

// bodyState tells how far the macro calls in a function's body are
// expanded.
type bodyState int

const (
	bodyUnexpanded bodyState = iota
	bodyExpanding
	bodyExpanded
)

// funcBody expands the macro calls in fd's body, once.
func (ex *expander) funcBody(fd *ast.FuncDecl) {
	if ex.bodies[fd] != bodyUnexpanded {
		return
	}
	ex.bodies[fd] = bodyExpanding
	depth := ex.depth
	ex.depth = 0
	ex.block(fd.Body)
	ex.depth = depth
	ex.bodies[fd] = bodyExpanded
}

// beforeCall readies comptime function fd to be run by a macro: the macro
// calls in its own body must be expanded first.
func (ex *expander) beforeCall(fd *ast.FuncDecl) {
	if fd.Body == nil {
		return
	}
	ex.funcBody(fd)
	if ex.bodies[fd] == bodyExpanding {
		fgoeval.Fail("forgo: cannot call %s while expanding a macro call in its own body", fd.Name.Name)
	}
}

// evalMacroCall runs the macro and returns the (not yet further-expanded)
// node it produced.
func (ex *expander) evalMacroCall(fdecl *ast.FuncDecl, call *ast.CallExpr) ast.Node {
	if ex.depth > fgoeval.MaxMacroDepth {
		ex.fail(call.Pos(), "macro %s: expansion does not end", fdecl.Name.Name)
	}
	argNodes := make([]ast.Node, len(call.Args))
	for i, a := range call.Args {
		argNodes[i] = a
	}
	node, err := ex.interp.EvalMacro(fdecl, argNodes)
	if err != nil {
		pos := call.Pos()
		var pe *PosError
		if errors.As(err, &pe) {
			pos = pe.Pos
		}
		ex.fail(pos, "macro %s: %v", fdecl.Name.Name, err)
	}
	return node
}

// fail stops the expansion with an error at pos.
func (ex *expander) fail(pos token.Pos, format string, args ...any) {
	panic(expandError{fmt.Errorf("%v: %s", ex.fset.Position(pos), fmt.Sprintf(format, args...))})
}

// An expandError is a positioned error ending the expansion. It is not an
// fgoeval.Error, so that it passes through the evaluation of a macro that
// needed a comptime function's body expanded.
type expandError struct{ err error }

func (ex *expander) block(b *ast.BlockStmt) {
	var out []ast.Stmt
	for _, s := range b.List {
		out = append(out, ex.stmt(s)...)
	}
	b.List = out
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
				ex.depth++
				defer func() { ex.depth-- }()
				return ex.expandProduced(node)
			}
		}
		x.X = ex.expr(x.X)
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

// expandProduced recursively expands a freshly produced macro-expansion
// node (which may itself contain further macro calls) and flattens it into
// a statement list.
func (ex *expander) expandProduced(n ast.Node) []ast.Stmt {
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
	name, ok := call.Fun.(*ast.Ident)
	if !ok {
		return nil, false
	}
	fdecl, ok := ex.macros[name.Name]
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

	case *ast.CallExpr:
		if fdecl, ok := ex.macroFor(x); ok {
			node := ex.evalMacroCall(fdecl, x)
			if expr, ok := node.(ast.Expr); ok {
				ex.depth++
				defer func() { ex.depth-- }()
				return ex.expr(expr)
			}
			// Leave the call in place: the type checker reports it.
			return x
		}
		ex.exprs(x.Args)
		x.Fun = ex.expr(x.Fun)
		return x

	default:
		return e
	}
}
