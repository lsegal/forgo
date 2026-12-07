// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"internal/fgoeval"
	"path"
	"path/filepath"
	"strconv"
)

// NodeVal is a syntax tree that a macro works on.
type NodeVal = fgoeval.NodeVal

// EvalMacro runs a //fgo:macro function, binding its parameters to the
// unevaluated argument syntax trees, and returns the syntax tree the macro
// expands to. It calls in.Declare with the package-level declarations the
// macro adds. None of it shares nodes with the arguments or the macro.
func (in *Interp) EvalMacro(fn *ast.FuncDecl, argNodes []ast.Node) (result ast.Node, err error) {
	// Nothing has type-checked the macro, or the comptime functions it
	// calls, so evaluating them can apply an operation to values it is not
	// defined for. That is the program's error, not the compiler's.
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(expandError); ok {
				panic(r) // from BeforeCall, already positioned
			}
			result = nil
			if e, ok := r.(fgoeval.Error); ok {
				err = e.Err
			} else {
				err = fmt.Errorf("forgo: invalid operation in macro evaluation: %v", r)
			}
		}
	}()
	if in.Names == nil {
		in.Names = new(fgoeval.Names)
	}
	outer := in.expansion // if a comptime function the macro calls is being expanded
	in.expansion = &fgoeval.Expansion{Names: in.Names}
	if in.Types != nil {
		in.expansion.Types = typeHost{in.Types}
	}
	defer func() { in.expansion = outer }()

	vargs := make([]Value, len(argNodes))
	for i, n := range argNodes {
		vargs[i] = NodeVal{Syntax: toNode(n)}
	}
	v, err := in.call(fn, vargs)
	if err != nil {
		return nil, err
	}
	nv, ok := v.(NodeVal)
	if !ok || nv.Syntax == nil {
		return nil, fmt.Errorf("macro %s did not return a quoted node", fn.Name.Name)
	}
	n, declNodes := in.expansion.Finish(nv.Syntax)
	var decls []ast.Decl
	for _, d := range declNodes {
		decls = append(decls, fromDecl(d))
	}
	if n.IsExpr() {
		result = fromExpr(n)
	} else {
		result = fromStmt(n)
	}
	for _, d := range decls {
		if in.Declare == nil {
			return nil, fmt.Errorf("forgo: ast.Declare cannot be used here")
		}
		in.Declare(d)
	}
	return result, nil
}

// evalQuote implements the Quote(func(){ ... }) builtin available inside
// //fgo:macro bodies. It captures the function literal's body as an AST
// template (without evaluating it), substitutes any Splice(x) call it finds
// for the value of x in the current macro scope (a syntax tree as it is, a
// computed scalar as a literal), and returns the result as a NodeVal. A
// single-statement expression template unwraps to that expression, so the
// macro can be used in expression position.
func (in *Interp) evalQuote(sc *scope, call *ast.CallExpr) Value {
	if len(call.Args) != 1 {
		fail("forgo: Quote takes exactly one func literal argument")
	}
	lit, ok := call.Args[0].(*ast.FuncLit)
	if !ok {
		fail("forgo: Quote's argument must be a func literal, e.g. Quote(func(){ ... })")
	}
	body := toNode(lit.Body)
	return fgoeval.Template(body, func(arg *node) Value {
		return in.eval(sc, arg.Src.(ast.Expr))
	})
}

// evalNodeCall evaluates a call of a function of comptime/ast, or of a
// method of a Node, reporting whether call was one.
func (in *Interp) evalNodeCall(sc *scope, call *ast.CallExpr) (Value, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	if isAST(sc, sel.X) {
		return fgoeval.NodeCall(in.expansion, call.Pos(), sel.Sel.Name, in.nodeArgs(sc, call)), true
	}
	if x, ok := sel.X.(*ast.Ident); ok {
		if _, isVar := sc.get(x.Name); !isVar {
			return nil, false // a package
		}
	}
	v := in.eval(sc, sel.X)
	if t, ok := v.(fgoeval.TypeVal); ok {
		return in.typeMethod(call.Pos(), t, sel.Sel.Name, in.nodeArgs(sc, call)), true
	}
	nv, ok := v.(NodeVal)
	if !ok {
		return nil, false
	}
	args := in.nodeArgs(sc, call)
	if v, ok := in.expansion.TypedMethod(nv, sel.Sel.Name, args); ok {
		return v, true
	}
	return fgoeval.NodeMethod(nodeHost{in.Fset}, nv, sel.Sel.Name, args), true
}

// isAST reports whether x is the name of package comptime/ast.
func isAST(sc *scope, x ast.Expr) bool {
	n, ok := x.(*ast.Ident)
	if !ok || n.Name != "ast" {
		return false
	}
	_, isVar := sc.get("ast")
	return !isVar
}

func (in *Interp) nodeArgs(sc *scope, call *ast.CallExpr) []Value {
	var args []Value
	for i, a := range call.Args {
		if n, ok := a.(*ast.Ident); ok && n.Name == "nil" {
			args = append(args, nil)
			continue
		}
		v := in.eval(sc, a)
		if call.Ellipsis.IsValid() && i == len(call.Args)-1 {
			list, ok := v.(fgoeval.ArrayVal)
			if !ok {
				fail("forgo: cannot spread this value: it is not a slice")
			}
			args = append(args, list.Elems...)
			continue
		}
		args = append(args, v)
	}
	return args
}

// checkComptimeArg fails if v, argument i of comptime function fn, is
// syntax, unless that is what the function takes.
func (in *Interp) checkComptimeArg(fn *ast.FuncDecl, i int, v Value) {
	if _, ok := v.(NodeVal); !ok {
		return
	}
	for j, f := range fn.Type.Params.List {
		i -= max(len(f.Names), 1)
		if i < 0 || j == len(fn.Type.Params.List)-1 {
			if fgoeval.IsNodeType(toNode(f.Type)) {
				return
			}
			break
		}
	}
	fail("forgo: cannot pass unevaluated syntax to comptime function %s; use Literal(x) for the value of a literal macro argument", fn.Name.Name)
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
	if !ok || nv.Syntax == nil {
		fail("forgo: Literal's argument must be syntax, such as a macro parameter")
	}
	return fgoeval.NodeMethod(nodeHost{in.Fset}, nv, "Value", nil)
}

// typeMethod calls method m of a comptime/ast Type on t.
func (in *Interp) typeMethod(pos token.Pos, t fgoeval.TypeVal, m string, args []Value) Value {
	if m == "Node" && len(args) == 0 {
		return NodeVal{Syntax: t.TypeSyntax(pos)}
	}
	return t.TypeMethod(m, args)
}

// A TypeHost is the type checker in which a typed macro is called. See
// fgoeval.TypeHost.
type TypeHost interface {
	Operand(e ast.Expr, probe bool) fgoeval.Operand
	Declared(name string) bool
}

// typeHost implements fgoeval.TypeHost.
type typeHost struct{ TypeHost }

func (h typeHost) Operand(n *node, probe bool) fgoeval.Operand {
	return h.TypeHost.Operand(fromExpr(n), probe)
}

// nodeHost implements fgoeval.NodeHost.
type nodeHost struct{ fset *token.FileSet }

func (h nodeHost) Position(p any) (file string, line, col int) {
	if h.fset == nil {
		return "", 0, 0
	}
	pos := h.fset.Position(posOf(p))
	return filepath.Base(pos.Filename), pos.Line, pos.Column
}

func (nodeHost) FailAt(n *node, msg string) {
	panic(fgoeval.Error{Err: &PosError{Pos: posOf(n.Start().Pos), Msg: msg}})
}

// ExpandMacros removes every //fgo:macro function declaration from files
// (macros are never type-checked as ordinary functions) and rewrites every
// call to one elsewhere in the package into the AST it expands to, the way
// the compiler does before type checking. files must have been parsed with
// comments, so the directives are visible. Macros can call the package's
// //fgo:comptime functions. It mutates files in place.
//
// It fails if there are calls of //fgo:macro typed functions; see
// ExpandTypedMacros.
func ExpandMacros(fset *token.FileSet, files []*ast.File) error {
	return expandMacros(nil, "", fset, files)
}

// ExpandTypedMacros is like ExpandMacros, but expands calls of typed macros
// too. For that it needs the package's path, and conf, the *types.Config the
// package is going to be type-checked with. The program must have package
// go/types in it.
func ExpandTypedMacros(conf any, path string, fset *token.FileSet, files []*ast.File) error {
	return expandMacros(conf, path, fset, files)
}

func expandMacros(conf any, pkgPath string, fset *token.FileSet, files []*ast.File) (err error) {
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
		files:  map[*ast.FuncDecl]*ast.File{},
		added:  map[*ast.File][]ast.Decl{},
		typed:  map[*ast.CallExpr]*typedCall{},
	}
	names := new(fgoeval.Names)
	ex.interp = &Interp{
		Funcs:      comptime,
		Fset:       fset,
		BeforeCall: ex.beforeCall,
		Names:      names,
		Declare:    func(d ast.Decl) { ex.declared = append(ex.declared, d) },
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if n, ok := n.(*ast.Ident); ok {
				names.Use(n.Name)
			}
			return true
		})
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				ex.files[fd] = f
			}
		}
	}
	for _, f := range files {
		ex.file = f
		for _, d := range f.Decls {
			ex.decl(d)
		}
	}
	if err := ex.expandTyped(conf, pkgPath, files); err != nil {
		return err
	}
	for _, f := range files {
		f.Decls = append(f.Decls, ex.added[f]...)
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

	files    map[*ast.FuncDecl]*ast.File
	file     *ast.File                // being expanded
	declared []ast.Decl               // by the macro call just evaluated
	added    map[*ast.File][]ast.Decl // by macro calls in each file

	// See typed.go.
	typed       map[*ast.CallExpr]*typedCall
	finishing   bool          // replacing typed macro calls that have been expanded
	typedDecls  []ast.Decl    // added by the typed macro call being expanded
	typedFailed bool          // a typed macro call could not be expanded
	typedCall0  *ast.CallExpr // the first of those
	typedErr    error         // why, unless it is the type checker that reports it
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
	depth, file := ex.depth, ex.file
	if f := ex.files[fd]; f != nil {
		// Not one that a macro added, whose own expansion may not end.
		ex.depth, ex.file = 0, f
	}
	ex.block(fd.Body)
	ex.depth, ex.file = depth, file
	ex.bodies[fd] = bodyExpanded
}

// decl expands the macro calls in d.
func (ex *expander) decl(d ast.Decl) {
	switch d := d.(type) {
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch spec := spec.(type) {
			case *ast.ValueSpec:
				spec.Type = ex.exprOrNil(spec.Type)
				ex.exprs(spec.Values)
			case *ast.TypeSpec:
				ex.fields(spec.TypeParams)
				spec.Type = ex.exprOrNil(spec.Type)
			}
		}
	case *ast.FuncDecl:
		ex.fields(d.Recv)
		ex.expr(d.Type)
		if d.Body != nil {
			ex.funcBody(d)
		}
	}
}

// fields expands the macro calls in the types of fields.
func (ex *expander) fields(list *ast.FieldList) {
	if list != nil {
		for _, f := range list.List {
			f.Type = ex.exprOrNil(f.Type)
		}
	}
}

// beforeCall readies comptime function fd to be run by a macro: the macro
// calls in its own body must be expanded first.
func (ex *expander) beforeCall(fd *ast.FuncDecl) {
	if fd.Body == nil {
		return
	}
	ex.funcBody(fd)
	ex.BeforeCall(fd)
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
	ex.declared = nil
	node, err := ex.interp.EvalMacro(fdecl, argNodes)
	if errors.Is(err, fgoeval.ErrReported) {
		panic(expandError{err})
	}
	if err != nil {
		pos := call.Pos()
		var pe *PosError
		if errors.As(err, &pe) {
			pos = pe.Pos
		}
		ex.fail(pos, "macro %s: %v", fdecl.Name.Name, err)
	}
	decls := ex.declared
	ex.added[ex.file] = append(ex.added[ex.file], decls...)
	ex.typedDecls = append(ex.typedDecls, decls...)
	ex.depth++
	for _, d := range decls {
		ex.decl(d)
	}
	ex.depth--
	return node
}

// fail stops the expansion with an error at pos.
func (ex *expander) fail(pos token.Pos, format string, args ...any) {
	panic(expandError{ex.errorAt(pos, format, args...)})
}

func (ex *expander) errorAt(pos token.Pos, format string, args ...any) error {
	return fmt.Errorf("%v: %s", ex.fset.Position(pos), fmt.Sprintf(format, args...))
}

// An expandError is a positioned error ending the expansion. It is not an
// fgoeval.Error, so that it passes through the evaluation of a macro that
// needed a comptime function's body expanded.
type expandError struct{ err error }

func (ex *expander) block(b *ast.BlockStmt) {
	b.List = ex.stmts(b.List)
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
			if t := ex.typedCallOf(call); t != nil {
				if !ex.finishing || t.state != bodyExpanded {
					return []ast.Stmt{x}
				}
				t.stmts = ex.stmts(t.stmts)
				return t.stmts
			}
			if fdecl, ok := ex.macroFor(call); ok {
				node := ex.evalMacroCall(fdecl, call)
				ex.depth++
				defer func() { ex.depth-- }()
				return ex.expandProduced(node)
			}
		}
		x.X = ex.expr(x.X)
		return []ast.Stmt{x}

	case *ast.LabeledStmt:
		x.Stmt = ex.oneStmt(x.Stmt)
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
		x.Stmt = ex.oneStmt(x.Stmt)
		return []ast.Stmt{x}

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
		ex.decl(x.Decl)
		return []ast.Stmt{x}

	default:
		return []ast.Stmt{s}
	}
}

// clauses expands the macro calls in the clauses of a switch or select
// statement.
func (ex *expander) clauses(body *ast.BlockStmt) {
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

// callStmt expands the macro calls in the call of a go or defer statement.
func (ex *expander) callStmt(call *ast.CallExpr) *ast.CallExpr {
	c, ok := ast.Unparen(ex.expr(call)).(*ast.CallExpr)
	if !ok {
		ex.fail(call.Pos(), "macro call in go or defer statement does not expand to a call")
	}
	return c
}

// oneStmt expands s where only one statement can be.
func (ex *expander) oneStmt(s ast.Stmt) ast.Stmt {
	pos, end := s.Pos(), s.End()
	out := ex.stmt(s)
	if len(out) == 1 {
		return out[0]
	}
	return &ast.BlockStmt{Lbrace: pos, List: out, Rbrace: end}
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
	pos := s.Pos()
	out := ex.stmt(s)
	if len(out) != 1 || !isSimple(out[0]) {
		ex.fail(pos, "macro call does not expand to a simple statement")
	}
	return out[0]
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

// notExpr fails because call, a call of macro, is not an expression.
func (ex *expander) notExpr(call *ast.CallExpr, macro *ast.FuncDecl) {
	ex.fail(call.Pos(), "macro %s expands to statements, so it can't be used as an expression", macro.Name.Name)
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

	case *ast.StarExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.CompositeLit:
		x.Type = ex.exprOrNil(x.Type)
		ex.exprs(x.Elts)
		return x

	case *ast.KeyValueExpr:
		x.Key = ex.expr(x.Key)
		x.Value = ex.expr(x.Value)
		return x

	case *ast.FuncLit:
		ex.expr(x.Type)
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
		x.Type = ex.exprOrNil(x.Type)
		return x

	case *ast.IndexListExpr:
		x.X = ex.expr(x.X)
		ex.exprs(x.Indices)
		return x

	case *ast.ArrayType:
		x.Len = ex.exprOrNil(x.Len)
		x.Elt = ex.expr(x.Elt)
		return x

	case *ast.Ellipsis:
		x.Elt = ex.exprOrNil(x.Elt)
		return x

	case *ast.MapType:
		x.Key = ex.expr(x.Key)
		x.Value = ex.expr(x.Value)
		return x

	case *ast.ChanType:
		x.Value = ex.expr(x.Value)
		return x

	case *ast.StructType:
		ex.fields(x.Fields)
		return x

	case *ast.InterfaceType:
		ex.fields(x.Methods)
		return x

	case *ast.FuncType:
		ex.fields(x.TypeParams)
		ex.fields(x.Params)
		ex.fields(x.Results)
		return x

	case *ast.EnumType:
		for _, v := range x.Variants {
			ex.fields(v.Params)
		}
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
		if t := ex.typedCallOf(x); t != nil {
			if !ex.finishing || t.expr == nil {
				return x
			}
			t.expr = ex.expr(t.expr)
			return t.expr
		}
		if fdecl, ok := ex.macroFor(x); ok {
			node := ex.evalMacroCall(fdecl, x)
			if expr, ok := node.(ast.Expr); ok {
				ex.depth++
				defer func() { ex.depth-- }()
				return ex.expr(expr)
			}
			ex.notExpr(x, fdecl)
		}
		ex.exprs(x.Args)
		x.Fun = ex.expr(x.Fun)
		return x

	default:
		return e
	}
}
