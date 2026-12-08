// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"cmp"
	"errors"
	"go/ast"
	"go/token"
	"internal/fgoeval"
)

// This file expands the calls of //fgo:macro typed functions, like
// cmd/compile/internal/noder/forgo_typed.go, which explains how.

// CheckTyped type-checks files as package path, and calls macros for the
// typed macro calls in it. It calls report with the errors it finds, except
// for things that are only unused. Probe is set for those that are only
// errors if what a macro asked about is part of an expansion. Conf is a
// *types.Config. Package go/types sets CheckTyped.
var CheckTyped func(conf any, path string, fset *token.FileSet, files []*ast.File, macros TypedMacros, report func(err error, probe bool))

// A typedCall is a call of a typed macro.
type typedCall struct {
	macro *ast.FuncDecl
	file  *ast.File
	at    ast.Node // see expander.at
	depth int      // see expander.depth
	state bodyState
	expr  ast.Expr   // what it expands to
	stmts []ast.Stmt // what it expands to if it is a statement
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
		t = &typedCall{macro: macro, file: ex.file, at: ex.at, depth: ex.depth}
		ex.typed[call] = t
	}
	return t
}

// expandTyped expands the typed macro calls in files, if there are any, with
// the type checker that ex.conf is the configuration of.
func (ex *expander) expandTyped(files []*ast.File) error {
	if len(ex.typed) == 0 {
		return nil
	}
	if ex.conf == nil || CheckTyped == nil {
		return errors.New("forgo: cannot expand typed macro calls without type information")
	}
	declare := func(f *ast.File) {
		f.Decls = append(f.Decls, ex.added[f]...)
		delete(ex.added, f)
	}
	for _, f := range files {
		declare(f)
	}
	var first, firstProbe error
	CheckTyped(ex.conf, ex.pkgPath, ex.fset, files, ex, func(err error, probe bool) {
		if probe {
			firstProbe = cmp.Or(firstProbe, err)
		} else {
			first = cmp.Or(first, err)
		}
	})

	if !ex.typedFailed {
		ex.finishing = true
		clear(ex.bodies)
		for _, f := range files {
			ex.file = f
			declare(f)
			for _, d := range f.Decls {
				ex.decl(d)
			}
		}
		ex.finishing = false
		for _, f := range files {
			if call := ex.hasTyped(f); call != nil {
				ex.failTyped(call, fgoeval.ErrReported) // the checker never got there
			}
		}
		if !ex.typedFailed {
			return nil // the caller finds any errors again
		}
	}
	return cmp.Or(ex.typedErr, first, firstProbe, ex.errorAt(ex.typedCall0.Pos(), "%v", fgoeval.ErrReported))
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
		if e, ok := n.(ast.Expr); ok {
			ex.depth++
			t.expr = ex.expr(e)
		} else {
			ex.misused(call, "macro %s expands to statements, so it can't be used as an expression", t.macro.Name.Name)
		}
	})
	return t.expr, decls
}

// ExpandStmt implements TypedMacros.
func (ex *expander) ExpandStmt(call *ast.CallExpr, host TypeHost, check func(ast.Expr)) ([]ast.Stmt, []ast.Decl) {
	t := ex.typed[call]
	decls := ex.expandTypedCall(t, call, host, check, func(n ast.Node) {
		t.stmts = ex.expandProduced(n)
	})
	return t.stmts, decls
}

// expandTypedCall runs the macro that call is a call of, unless it has run
// already, and calls use with the result. It returns the declarations to
// add to the package.
func (ex *expander) expandTypedCall(t *typedCall, call *ast.CallExpr, host TypeHost, check func(ast.Expr), use func(ast.Node)) (added []ast.Decl) {
	switch t.state {
	case bodyExpanded:
		return nil
	case bodyExpanding:
		ex.failTyped(call, ex.errorAt(call.Pos(), "macro %s: cyclic dependency: the types this call needs depend on what it expands to", t.macro.Name.Name))
		return nil
	}
	t.state = bodyExpanding

	for i, arg := range call.Args {
		if ex.hasTyped(arg) != nil {
			check(arg)
			call.Args[i] = ex.Expanded(arg)
			if ex.hasFailed(call.Args[i]) {
				t.state = bodyExpanded
				return nil
			}
		}
	}

	// The checker may get here while another macro asks it something.
	defer func(file *ast.File, at ast.Node, depth int, declared, decls []ast.Decl, types TypeHost) {
		ex.file, ex.at, ex.depth, ex.declared, ex.typedDecls, ex.interp.Types = file, at, depth, declared, decls, types
	}(ex.file, ex.at, ex.depth, ex.declared, ex.typedDecls, ex.interp.Types)
	ex.file, ex.at, ex.depth, ex.typedDecls = t.file, t.at, t.depth, nil

	defer func() {
		// Don't let an error end the type checking.
		t.state = bodyExpanded
		if r := recover(); r != nil {
			e, ok := r.(expandError)
			if !ok {
				panic(r)
			}
			ex.failTyped(call, e.err)
			added = ex.typedDecls
		}
	}()
	ex.interp.Types = host
	n := ex.evalMacroCall(t.macro, call)
	ex.interp.Types = nil
	use(n)
	return ex.typedDecls
}

// failTyped records that call could not be expanded, because of err.
func (ex *expander) failTyped(call *ast.CallExpr, err error) {
	if !ex.typedFailed {
		ex.typedFailed = true
		ex.typedCall0 = call
	}
	if ex.typedErr == nil && !errors.Is(err, fgoeval.ErrReported) {
		ex.typedErr = err
	}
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

// hasFailed reports whether n has typed macro calls that could not be
// expanded.
func (ex *expander) hasFailed(n ast.Node) bool {
	failed := false
	ast.Inspect(n, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if t := ex.typed[call]; t != nil && t.state == bodyExpanded {
				failed = true
			}
		}
		return !failed
	})
	return failed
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
