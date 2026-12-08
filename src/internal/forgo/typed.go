// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"go/ast"
	"go/token"
	"internal/fgoeval"
)

// This file expands the calls of //fgo:macro typed functions, like
// cmd/compile/internal/noder/forgo_typed.go, which explains how.

// CheckTyped type-checks files as package path, and calls macros for the
// typed macro calls in it. It calls report with the errors it finds, except
// for things that are only unused. Conf is a *types.Config. Package go/types
// sets CheckTyped.
var CheckTyped func(conf any, path string, fset *token.FileSet, files []*ast.File, macros TypedMacros, report func(TypedError))

// A TypedError is an error that CheckTyped finds.
type TypedError struct {
	Pos       token.Pos
	Msg       string
	Asked     bool // it is in an expression that a typed macro asked about
	Needed    bool // and which had to be valid
	MayFollow bool // see ExpandMacrosImporting
}

// A typedCall is a call of a typed macro.
type typedCall struct {
	macro     *ast.FuncDecl
	file      *ast.File
	at        ast.Node // see expander.at
	depth     int      // see expander.depth
	outermost token.Pos
	state     expandState
	expr      ast.Expr   // what it expands to
	stmts     []ast.Stmt // what it expands to if it is a statement
}

// typedCallOf returns the state of call if it is a call of a typed macro,
// and nil if not.
func (ex *expander) typedCallOf(call *ast.CallExpr) *typedCall {
	t := ex.typed[call]
	if t == nil {
		macro, ok := ex.macroFor(call)
		if !ok || !IsTypedMacro(macro) {
			return nil
		}
		ex.exprs(call.Args)
		t = &typedCall{macro: macro, file: ex.file, at: ex.at, depth: ex.depth, outermost: ex.outermost}
		ex.typed[call] = t
	}
	return t
}

// expandTyped expands the typed macro calls in files, if there are any, with
// the type checker that ex.conf is the configuration of.
func (ex *expander) expandTyped(files []*ast.File) {
	if len(ex.typed) == 0 {
		return
	}
	declare := func(f *ast.File) {
		f.Decls = append(f.Decls, ex.added[f]...)
		delete(ex.added, f)
	}
	for _, f := range files {
		declare(f)
	}

	var needed, errs, probeErrs []TypedError
	if ex.conf != nil && CheckTyped != nil {
		otherFailed := ex.reported > 0
		CheckTyped(ex.conf, ex.pkgPath, ex.fset, files, ex, func(e TypedError) {
			switch {
			case !e.Asked:
				errs = append(errs, e)
			case !e.Needed:
				probeErrs = append(probeErrs, e)
			case !otherFailed || !e.MayFollow:
				needed = append(needed, e)
			}
		})
	}

	ex.finishing, ex.final = true, true
	clear(ex.states)
	for _, f := range files {
		ex.file = f
		declare(f) // what expansions added, which the checker has checked too
		for _, d := range f.Decls {
			if ex.cp == nil || !ex.cp.shared[d] {
				ex.decl(d)
			}
		}
	}
	ex.finishing, ex.final = false, false
	if ex.typedFailed == 0 {
		return // the caller finds any errors again
	}
	if ex.conf == nil || CheckTyped == nil {
		ex.fail(ex.typedPos, "cannot expand typed macro calls without type information")
		return
	}

	seen := map[TypedError]bool{}
	report := func(list []TypedError) {
		for _, e := range list {
			if !seen[e] {
				seen[e] = true
				ex.report(e.Pos, token.NoPos, e.Msg)
			}
		}
	}
	report(needed)
	if ex.reported == 0 {
		report(errs) // a type may be unknown because of one of those
	}
	if ex.reported == 0 {
		report(probeErrs)
	}
	if ex.reported == 0 {
		ex.fail(ex.typedPos, "cannot expand macro call: types it depends on are not known")
	}
}

// unreached returns what to use instead of call, a typed macro call that the
// type checker did not get to.
func (ex *expander) unreached(call *ast.CallExpr) ast.Expr {
	ex.failTyped(call)
	return ex.bad(call)
}

// TypedMacros expands the calls of //fgo:macro typed functions. See
// cmd/compile/internal/forgo's TypedMacros.
type TypedMacros interface {
	// IsTyped reports whether call is a call of a typed macro.
	IsTyped(call *ast.CallExpr) bool

	// ExpandExpr returns the expression that call expands to, and the
	// package-level declarations to add to the package. It returns the same
	// expression if it is called again, but no declarations. It returns nil
	// if the expansion failed. It calls check with the arguments that have
	// typed macro calls in them, which are expanded first.
	ExpandExpr(call *ast.CallExpr, host TypeHost, check func(ast.Expr)) (ast.Expr, []ast.Decl)

	// ExpandStmt is ExpandExpr for a call that is a statement.
	ExpandStmt(call *ast.CallExpr, host TypeHost, check func(ast.Expr)) ([]ast.Stmt, []ast.Decl)

	// Expanded returns e with the typed macro calls that have been expanded
	// replaced.
	Expanded(e ast.Expr) ast.Expr

	// Prepare readies a comptime function to be run. It fails if it has
	// typed macro calls that have not been expanded.
	Prepare(fd *ast.FuncDecl)
}

var _ TypedMacros = (*expander)(nil)

// IsTyped implements TypedMacros.
func (ex *expander) IsTyped(call *ast.CallExpr) bool { return ex.typed[call] != nil }

// ExpandExpr implements TypedMacros.
func (ex *expander) ExpandExpr(call *ast.CallExpr, host TypeHost, check func(ast.Expr)) (ast.Expr, []ast.Decl) {
	t := ex.typed[call]
	decls := ex.expandTypedCall(t, call, host, check, func(n ast.Node) {
		e, ok := n.(ast.Expr)
		if !ok {
			ex.fail(call.Pos(), "macro %s expands to statements, so it can't be used as an expression", t.macro.Name.Name)
			ex.failTyped(call)
			e = ex.bad(call)
		}
		ex.depth++
		t.expr = ex.expr(e)
	})
	return t.expr, decls
}

// ExpandStmt implements TypedMacros.
func (ex *expander) ExpandStmt(call *ast.CallExpr, host TypeHost, check func(ast.Expr)) ([]ast.Stmt, []ast.Decl) {
	t := ex.typed[call]
	decls := ex.expandTypedCall(t, call, host, check, func(n ast.Node) {
		t.stmts = append([]ast.Stmt{}, ex.expandProduced(n)...)
	})
	return t.stmts, decls
}

// expandTypedCall runs the macro that call is a call of, unless it has run
// already, and calls use with the result, which is a bad expression if it
// failed. It returns the declarations to add to the package.
func (ex *expander) expandTypedCall(t *typedCall, call *ast.CallExpr, host TypeHost, check func(ast.Expr), use func(ast.Node)) []ast.Decl {
	switch t.state {
	case expanded:
		return nil
	case expanding:
		ex.fail(call.Pos(), "macro %s: cyclic dependency: the types this call needs depend on what it expands to", t.macro.Name.Name)
		ex.failTyped(call)
		return nil
	}
	t.state = expanding
	defer func() { t.state = expanded }()

	// The checker may get here while another macro asks it something.
	defer func(file *ast.File, at ast.Node, depth int, outermost token.Pos, declared, added []ast.Decl, types TypeHost) {
		ex.file, ex.at, ex.depth, ex.outermost, ex.declared, ex.typedDecls, ex.interp.Types = file, at, depth, outermost, declared, added, types
	}(ex.file, ex.at, ex.depth, ex.outermost, ex.declared, ex.typedDecls, ex.interp.Types)

	failed := ex.typedFailed
	for i, arg := range call.Args {
		if ex.hasTyped(arg) != nil {
			check(arg)
			call.Args[i] = ex.Expanded(arg)
		}
	}
	ex.file, ex.at, ex.depth, ex.outermost, ex.typedDecls = t.file, t.at, t.depth, t.outermost, nil
	if ex.typedFailed > failed {
		use(ex.bad(call)) // because of one in its arguments
		return nil
	}

	ex.interp.Types = asker{host, ex}
	n := ex.evalMacroCall(t.macro, call)
	ex.interp.Types = nil
	if isBad(n) {
		ex.failTyped(call)
	}
	use(n)
	return ex.typedDecls
}

// asker is the TypeHost that a macro asks. What it asks about can have macro
// calls that are not expanded yet, in the holes of a string.
type asker struct {
	TypeHost
	ex *expander
}

func (h asker) Operand(e ast.Expr, probe bool) fgoeval.Operand {
	ex := h.ex
	declared, added, depth := ex.declared, ex.typedDecls, ex.depth
	ex.typedDecls, ex.interp.Types = nil, nil
	ex.depth++
	e = ex.expr(e)
	decls := ex.typedDecls
	ex.declared, ex.typedDecls, ex.depth, ex.interp.Types = declared, added, depth, h
	h.TypeHost.Declare(e.Pos(), decls)
	return h.TypeHost.Operand(e, probe)
}

// failTyped records that call could not be expanded.
func (ex *expander) failTyped(call *ast.CallExpr) {
	if ex.typedFailed == 0 {
		ex.typedPos = call.Pos()
	}
	ex.typedFailed++
}

// hasTyped returns a typed macro call in n, or nil if there is none.
func (ex *expander) hasTyped(n ast.Node) (found *ast.CallExpr) {
	ast.Inspect(n, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && found == nil && ex.typed[call] != nil {
			found = call
		}
		return found == nil
	})
	return found
}

// Expanded implements TypedMacros.
func (ex *expander) Expanded(e ast.Expr) ast.Expr {
	if ex.hasTyped(e) == nil {
		return e
	}
	defer func(finishing bool) { ex.finishing = finishing }(ex.finishing)
	ex.finishing = true
	return ex.expr(e)
}

// Prepare implements TypedMacros.
func (ex *expander) Prepare(fd *ast.FuncDecl) {
	if fd.Body == nil || ex.hasTyped(fd.Body) == nil {
		return
	}
	defer func(finishing bool) { ex.finishing = finishing }(ex.finishing)
	ex.finishing = true
	ex.block(fd.Body)
	if ex.hasTyped(fd.Body) != nil {
		fgoeval.Fail("forgo: cannot call %s before the typed macro calls in it are expanded", fd.Name.Name)
	}
}
