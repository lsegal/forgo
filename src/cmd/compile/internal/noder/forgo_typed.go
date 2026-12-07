// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"internal/buildcfg"
	"internal/fgoeval"
	. "internal/types/errors"

	"cmd/compile/internal/base"
	"cmd/compile/internal/forgo"
	"cmd/compile/internal/syntax"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/compile/internal/types2"
)

// This file expands the calls of //fgo:macro typed functions. The expander
// leaves them alone at first, apart from the other macro calls in their
// arguments. If there are any, the package is type-checked before anything
// is lowered, and the type checker calls the expander for each of them when
// it gets there (see types2/forgo_typed.go). Then the expander puts the
// expansions into the trees, and the compiler continues as usual. That
// checks the package again, which is when errors are reported, unless an
// expansion fails. internal/forgo/typed.go mirrors this file.

// A forgoTypedCall is a call of a typed macro.
type forgoTypedCall struct {
	macro *syntax.FuncDecl
	file  *syntax.File
	pos   syntax.Pos // see forgoExpander.pos
	depth int        // see forgoExpander.depth
	state forgoBodyState
	expr  syntax.Expr   // what it expands to
	stmts []syntax.Stmt // what it expands to if it is a statement
}

// typedCall returns the state of call if it is a call of a typed macro, and
// nil if not.
func (ex *forgoExpander) typedCall(call *syntax.CallExpr) *forgoTypedCall {
	t := ex.typed[call]
	if t == nil {
		macro, ok := ex.macroFor(call)
		if !ok || !forgoIsTyped(macro) {
			return nil
		}
		ex.exprs(call.ArgList)
		t = &forgoTypedCall{macro: macro, file: ex.file, pos: ex.pos, depth: ex.depth}
		ex.typed[call] = t
	}
	return t
}

func forgoIsTyped(fd *syntax.FuncDecl) bool {
	p, ok := fd.Pragma.(syntax.ForgoPragma)
	return ok && p.ForgoTypedMacro()
}

// expandTyped expands the typed macro calls, if there are any. Errors are
// reported, after which the caller must exit.
func (ex *forgoExpander) expandTyped(noders []*noder) {
	if len(ex.typed) == 0 {
		return
	}

	var files []*syntax.File
	for _, p := range noders {
		p.file.DeclList = append(p.file.DeclList, ex.added[p.file]...)
		delete(ex.added, p.file)
		files = append(files, p.file)
	}

	var errs, probeErrs []types2.Error
	ctxt := types2.NewContext()
	conf := types2.Config{
		Context:            ctxt,
		GoVersion:          base.Flag.Lang,
		IgnoreBranchErrors: true,
		Importer:           &gcimports{ctxt: ctxt, packages: make(map[string]*types2.Package)},
		Sizes:              types2.SizesFor("gc", buildcfg.GOARCH),
		ForgoMacros:        ex,
		Error: func(err error) {
			if p, ok := err.(fgoeval.ProbeError); ok {
				probeErrs = append(probeErrs, p.Err.(types2.Error))
			} else {
				errs = append(errs, err.(types2.Error))
			}
		},
	}
	ex.typedFailed = false
	conf.Check(base.Ctxt.Pkgpath, files, new(types2.Info))
	for _, p := range types.PkgMap() {
		p.Direct = false
	}
	typecheck.Target.Imports = nil

	if !ex.typedFailed {
		ex.finishing = true
		clear(ex.bodies)
		for _, p := range noders {
			ex.file = p.file
			// Declarations that expansions added are in ex.added, and the
			// checker has checked them too.
			p.file.DeclList = append(p.file.DeclList, ex.added[p.file]...)
			delete(ex.added, p.file)
			for _, d := range p.file.DeclList {
				ex.decl(d)
			}
		}
		ex.finishing = false
		for _, f := range files {
			if call := ex.hasTyped(f); call != nil {
				ex.failTyped(call) // the checker never got there
			}
		}
		if !ex.typedFailed {
			return // any errors are found again
		}
	}

	// Report what may be why, and what does not depend on the expansions.
	n := base.Errors()
	for _, list := range [][]types2.Error{errs, probeErrs} {
		for _, err := range list {
			if err.Code != UnusedVar && err.Code != UnusedImport {
				base.ErrorfAt(ex.m.makeXPos(err.Pos), err.Code, "%s", err.Msg)
			}
		}
		if base.Errors() > n {
			break
		}
	}
	if base.Errors() == 0 {
		ex.errorf(ex.typedPos, "%v", fgoeval.ErrReported)
	}
}

var _ forgo.TypedMacros = (*forgoExpander)(nil)

// IsTyped implements forgo.TypedMacros.
func (ex *forgoExpander) IsTyped(call *syntax.CallExpr) bool { return ex.typed[call] != nil }

// ExpandExpr implements forgo.TypedMacros.
func (ex *forgoExpander) ExpandExpr(call *syntax.CallExpr, host forgo.TypeHost, check func(syntax.Expr)) (syntax.Expr, []syntax.Decl) {
	t := ex.typed[call]
	decls := ex.expandTypedCall(t, call, host, check, func(n syntax.Node) {
		if e, ok := n.(syntax.Expr); ok {
			t.expr = ex.expr(e)
		} else {
			ex.notExpr(call, t.macro)
		}
	})
	return t.expr, decls
}

// ExpandStmt implements forgo.TypedMacros.
func (ex *forgoExpander) ExpandStmt(call *syntax.CallExpr, host forgo.TypeHost, check func(syntax.Expr)) ([]syntax.Stmt, []syntax.Decl) {
	t := ex.typed[call]
	decls := ex.expandTypedCall(t, call, host, check, func(n syntax.Node) {
		t.stmts = ex.expandProduced(n)
	})
	return t.stmts, decls
}

// expandTypedCall runs the macro that call is a call of, unless it has run
// already, and calls use with the result. It returns the declarations to
// add to the package.
func (ex *forgoExpander) expandTypedCall(t *forgoTypedCall, call *syntax.CallExpr, host forgo.TypeHost, check func(syntax.Expr), use func(syntax.Node)) []syntax.Decl {
	switch t.state {
	case forgoBodyExpanded:
		return nil
	case forgoBodyExpanding:
		ex.errorf(syntax.StartPos(call), "macro %s: cyclic dependency: the types this call needs depend on what it expands to", t.macro.Name.Value)
		ex.failTyped(call)
		return nil
	}
	t.state = forgoBodyExpanding

	for i, arg := range call.ArgList {
		if ex.hasTyped(arg) != nil {
			check(arg)
			call.ArgList[i] = ex.Expanded(arg)
			if ex.hasFailed(call.ArgList[i]) {
				t.state = forgoBodyExpanded
				return nil
			}
		}
	}

	// The checker may get here while another macro asks it something.
	defer func(file *syntax.File, pos syntax.Pos, depth int, declared, added []syntax.Decl, types forgo.TypeHost) {
		ex.file, ex.pos, ex.depth, ex.declared, ex.typedDecls, ex.interp.Types = file, pos, depth, declared, added, types
	}(ex.file, ex.pos, ex.depth, ex.declared, ex.typedDecls, ex.interp.Types)
	ex.file, ex.pos, ex.depth, ex.typedDecls = t.file, t.pos, t.depth, nil

	errs := base.Errors()
	ex.interp.Types = host
	n := ex.evalMacroCall(t.macro, call)
	ex.interp.Types = nil
	if n != nil {
		ex.depth++
		use(n)
	}
	t.state = forgoBodyExpanded
	if n == nil || base.Errors() > errs {
		ex.failTyped(call)
	}
	return ex.typedDecls
}

func (ex *forgoExpander) failTyped(call *syntax.CallExpr) {
	if !ex.typedFailed {
		ex.typedFailed = true
		ex.typedPos = syntax.StartPos(call)
	}
}

// hasTyped returns a typed macro call in n, or nil if there is none.
func (ex *forgoExpander) hasTyped(n syntax.Node) (found *syntax.CallExpr) {
	syntax.Inspect(n, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok && found == nil && ex.typed[call] != nil {
			found = call
		}
		return found == nil
	})
	return found
}

// hasFailed reports whether n has typed macro calls that could not be
// expanded.
func (ex *forgoExpander) hasFailed(n syntax.Node) bool {
	failed := false
	syntax.Inspect(n, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok {
			if t := ex.typed[call]; t != nil && t.state == forgoBodyExpanded {
				failed = true
			}
		}
		return !failed
	})
	return failed
}

// Expanded implements forgo.TypedMacros.
func (ex *forgoExpander) Expanded(e syntax.Expr) syntax.Expr {
	if ex.hasTyped(e) == nil {
		return e
	}
	defer func(finishing bool) { ex.finishing = finishing }(ex.finishing)
	ex.finishing = true
	return ex.expr(e)
}

// BeforeCall implements forgo.TypedMacros.
func (ex *forgoExpander) BeforeCall(fd *syntax.FuncDecl) {
	if fd.Body == nil || ex.hasTyped(fd.Body) == nil {
		return
	}
	defer func(finishing bool) { ex.finishing = finishing }(ex.finishing)
	ex.finishing = true
	ex.block(fd.Body)
	if ex.hasTyped(fd.Body) != nil {
		fgoeval.Fail("forgo: cannot call %s before the typed macro calls in it are expanded", fd.Name.Value)
	}
}
