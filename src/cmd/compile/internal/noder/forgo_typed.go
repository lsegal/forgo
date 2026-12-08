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
	macro     *syntax.FuncDecl
	file      *syntax.File
	at        syntax.Node // see forgoExpander.at
	depth     int         // see forgoExpander.depth
	outermost syntax.Pos
	state     forgoExpandState
	expr      syntax.Expr   // what it expands to
	stmts     []syntax.Stmt // what it expands to if it is a statement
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
		t = &forgoTypedCall{macro: macro, file: ex.file, at: ex.at, depth: ex.depth, outermost: ex.outermost}
		ex.typed[call] = t
	}
	return t
}

func forgoIsTyped(fd *syntax.FuncDecl) bool {
	p, ok := fd.Pragma.(syntax.ForgoPragma)
	return ok && p.ForgoTypedMacro()
}

// expandTyped expands the typed macro calls, if there are any. Like with other
// macros, bad expressions take the place of those that can't be expanded.
func (ex *forgoExpander) expandTyped(noders []*noder) {
	if len(ex.typed) == 0 {
		return
	}

	declare := func(f *syntax.File) {
		f.DeclList = append(f.DeclList, ex.added[f]...)
		delete(ex.added, f)
	}
	var files []*syntax.File
	for _, p := range noders {
		declare(p.file)
		files = append(files, p.file)
	}

	// The errors that typed macros ran into when asking for a type, which are
	// reported, all others, and those that are none for the macro that asked.
	var needed, errs, probeErrs []types2.Error
	otherFailed := forgoMacroFailed
	ctxt := types2.NewContext()
	conf := types2.Config{
		Context:            ctxt,
		GoVersion:          base.Flag.Lang,
		IgnoreBranchErrors: true,
		Importer:           &gcimports{ctxt: ctxt, packages: make(map[string]*types2.Package)},
		Sizes:              types2.SizesFor("gc", buildcfg.GOARCH),
		ForgoMacros:        ex,
		Error: func(err error) {
			p, asked := err.(fgoeval.ProbeError)
			if !asked {
				errs = append(errs, err.(types2.Error))
			} else if terr := p.Err.(types2.Error); !p.Needed {
				probeErrs = append(probeErrs, terr)
			} else if !otherFailed || !MayFollowMacro(terr.Code) {
				needed = append(needed, terr)
			}
		},
	}
	if base.Flag.ErrorURL {
		conf.ErrorURL = " [go.dev/e/%s]"
	}
	conf.Check(base.Ctxt.Pkgpath, files, new(types2.Info))
	for _, p := range types.PkgMap() {
		p.Direct = false
	}
	typecheck.Target.Imports = nil

	ex.finishing, ex.final = true, true
	clear(ex.states)
	for _, f := range files {
		ex.file = f
		declare(f) // what expansions added, which the checker has checked too
		for _, d := range f.DeclList {
			ex.decl(d)
		}
	}
	ex.finishing, ex.final = false, false
	if ex.typedFailed == 0 {
		return // any errors are found again
	}

	report := func(list []types2.Error) {
		for _, err := range list {
			if err.Code != UnusedVar && err.Code != UnusedImport && err.Code != MissingReturn {
				base.ErrorfAt(ex.m.makeXPos(err.Pos), err.Code, "%s", err.Msg)
			}
		}
	}
	report(needed)
	if base.Errors() == 0 {
		report(errs) // a type may be unknown because of one of those
	}
	if base.Errors() == 0 {
		report(probeErrs)
	}
	if base.Errors() == 0 {
		ex.errorf(ex.typedPos, "cannot expand macro call: types it depends on are not known")
	}
	forgoMacroFailed = true
}

// unreached returns what to use instead of call, a typed macro call that the
// type checker did not get to.
func (ex *forgoExpander) unreached(call *syntax.CallExpr) syntax.Expr {
	ex.failTyped(call)
	return forgoBad(call)
}

var _ forgo.TypedMacros = (*forgoExpander)(nil)

// IsTyped implements forgo.TypedMacros.
func (ex *forgoExpander) IsTyped(call *syntax.CallExpr) bool { return ex.typed[call] != nil }

// ExpandExpr implements forgo.TypedMacros.
func (ex *forgoExpander) ExpandExpr(call *syntax.CallExpr, host forgo.TypeHost, check func(syntax.Expr)) (syntax.Expr, []syntax.Decl) {
	t := ex.typed[call]
	decls := ex.expandTypedCall(t, call, host, check, func(n syntax.Node) {
		e, ok := n.(syntax.Expr)
		if !ok {
			ex.failed(syntax.StartPos(call), "macro %s expands to statements, so it can't be used as an expression", t.macro.Name.Value)
			ex.failTyped(call)
			e = forgoBad(call)
		}
		ex.depth++
		t.expr = ex.expr(e)
	})
	return t.expr, decls
}

// ExpandStmt implements forgo.TypedMacros.
func (ex *forgoExpander) ExpandStmt(call *syntax.CallExpr, host forgo.TypeHost, check func(syntax.Expr)) ([]syntax.Stmt, []syntax.Decl) {
	t := ex.typed[call]
	decls := ex.expandTypedCall(t, call, host, check, func(n syntax.Node) {
		t.stmts = append([]syntax.Stmt{}, ex.expandProduced(n)...)
	})
	return t.stmts, decls
}

// expandTypedCall runs the macro that call is a call of, unless it has run
// already, and calls use with the result, which is a bad expression if it
// failed. It returns the declarations to add to the package.
func (ex *forgoExpander) expandTypedCall(t *forgoTypedCall, call *syntax.CallExpr, host forgo.TypeHost, check func(syntax.Expr), use func(syntax.Node)) []syntax.Decl {
	switch t.state {
	case forgoExpanded:
		return nil
	case forgoExpanding:
		ex.failed(syntax.StartPos(call), "macro %s: cyclic dependency: the types this call needs depend on what it expands to", t.macro.Name.Value)
		ex.failTyped(call)
		return nil
	}
	t.state = forgoExpanding
	defer func() { t.state = forgoExpanded }()

	// The checker may get here while another macro asks it something.
	defer func(file *syntax.File, at syntax.Node, depth int, outermost syntax.Pos, declared, added []syntax.Decl, types forgo.TypeHost) {
		ex.file, ex.at, ex.depth, ex.outermost, ex.declared, ex.typedDecls, ex.interp.Types = file, at, depth, outermost, declared, added, types
	}(ex.file, ex.at, ex.depth, ex.outermost, ex.declared, ex.typedDecls, ex.interp.Types)

	failed := ex.typedFailed
	for i, arg := range call.ArgList {
		if ex.hasTyped(arg) != nil {
			check(arg)
			call.ArgList[i] = ex.Expanded(arg)
		}
	}
	ex.file, ex.at, ex.depth, ex.outermost, ex.typedDecls = t.file, t.at, t.depth, t.outermost, nil
	if ex.typedFailed > failed {
		use(forgoBad(call)) // because of one in its arguments
		return nil
	}

	ex.interp.Types = forgoAsker{host, ex}
	n := ex.evalMacroCall(t.macro, call)
	ex.interp.Types = nil
	if _, bad := n.(*syntax.BadExpr); bad {
		ex.failTyped(call)
	}
	use(n)
	return ex.typedDecls
}

// forgoAsker is the TypeHost that a macro asks. What it asks about can have macro
// calls that are not expanded yet, in the holes of a string.
type forgoAsker struct {
	forgo.TypeHost
	ex *forgoExpander
}

func (h forgoAsker) Operand(e syntax.Expr, probe bool) fgoeval.Operand {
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
func (ex *forgoExpander) failTyped(call *syntax.CallExpr) {
	if ex.typedFailed == 0 {
		ex.typedPos = syntax.StartPos(call)
	}
	ex.typedFailed++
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

// Expanded implements forgo.TypedMacros.
func (ex *forgoExpander) Expanded(e syntax.Expr) syntax.Expr {
	if ex.hasTyped(e) == nil {
		return e
	}
	defer func(finishing bool) { ex.finishing = finishing }(ex.finishing)
	ex.finishing = true
	return ex.expr(e)
}

// Prepare implements forgo.TypedMacros.
func (ex *forgoExpander) Prepare(fd *syntax.FuncDecl) {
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
