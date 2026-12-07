// Copyright 2026 The Fore Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/forgo"
	"cmd/compile/internal/syntax"
	"errors"
	"internal/fgoeval"
	"path"
	"strconv"
)

// forgoExpandMacros removes every //fgo:macro function declaration from the
// parsed package (macros are never type-checked or compiled as ordinary
// functions) and rewrites every call to one elsewhere in the package into
// the AST it expands to. It must run after parsing and before the package
// is handed to the type checker. Macros can call the package's
// //fgo:comptime functions.
func forgoExpandMacros(m posMap, noders []*noder) {
	macros := map[string]*syntax.FuncDecl{}
	comptime := map[string]*syntax.FuncDecl{}
	macrosIn := map[*syntax.File][]*syntax.FuncDecl{}
	for _, p := range noders {
		if p.file == nil {
			continue
		}
		kept := p.file.DeclList[:0]
		for _, d := range p.file.DeclList {
			if fd, ok := d.(*syntax.FuncDecl); ok && fd.Recv == nil {
				if fp, ok := fd.Pragma.(syntax.ForgoPragma); ok {
					if fp.ForgoMacro() {
						macros[fd.Name.Value] = fd
						macrosIn[p.file] = append(macrosIn[p.file], fd)
						continue
					}
					if fp.ForgoComptime() {
						comptime[fd.Name.Value] = fd
					}
				}
			}
			kept = append(kept, d)
		}
		p.file.DeclList = kept
	}

	if len(macros) == 0 {
		return
	}
	if base.SyntaxErrors() != 0 {
		base.ErrorExit() // don't run code that did not parse
	}

	ex := &forgoExpander{
		m:      m,
		macros: macros,
		bodies: map[*syntax.FuncDecl]forgoBodyState{},
	}
	ex.interp = &forgo.Interp{Funcs: comptime, BeforeCall: ex.beforeCall}
	for _, p := range noders {
		if p.file == nil {
			continue
		}
		for _, d := range p.file.DeclList {
			if fd, ok := d.(*syntax.FuncDecl); ok && fd.Body != nil {
				ex.funcBody(fd)
			}
		}
	}
	if base.Errors() > 0 {
		base.ErrorExit()
	}
	for _, p := range noders {
		if p.file != nil && len(macrosIn[p.file]) > 0 {
			forgoKeepMacroImports(p.file, macrosIn[p.file])
		}
	}
}

// forgoKeepMacroImports makes the imports of file that only its macros,
// which are gone by now, refer to blank ones, so that the type checker
// does not report them as unused.
func forgoKeepMacroImports(file *syntax.File, macros []*syntax.FuncDecl) {
	inMacros := map[string]bool{}
	for _, fd := range macros {
		forgoQualifiers(fd, inMacros)
	}
	inFile := map[string]bool{}
	for _, d := range file.DeclList {
		forgoQualifiers(d, inFile)
	}
	for _, d := range file.DeclList {
		imp, ok := d.(*syntax.ImportDecl)
		if !ok || imp.Path == nil || imp.Path.Bad {
			continue
		}
		pkgPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(pkgPath)
		if imp.LocalPkgName != nil {
			name = imp.LocalPkgName.Value
		}
		if inMacros[name] && !inFile[name] && !(pkgPath == "errors" && inFile["throw"]) {
			imp.LocalPkgName = syntax.NewName(imp.Path.Pos(), "_")
		}
	}
}

// forgoQualifiers adds to names every x in a selector x.f in n, and
// "throw" if n has a throw statement, which can use "errors".
func forgoQualifiers(n syntax.Node, names map[string]bool) {
	syntax.Inspect(n, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.SelectorExpr:
			if x, ok := n.X.(*syntax.Name); ok {
				names[x.Value] = true
			}
		case *syntax.ThrowStmt:
			names["throw"] = true
		}
		return true
	})
}

type forgoExpander struct {
	m       posMap
	macros  map[string]*syntax.FuncDecl
	interp  *forgo.Interp
	bodies  map[*syntax.FuncDecl]forgoBodyState
	depth   int  // of macro calls expanding into macro calls
	aborted bool // expansion never ended; stop
}

// forgoBodyState tells how far the macro calls in a function's body are
// expanded.
type forgoBodyState int

const (
	forgoBodyUnexpanded forgoBodyState = iota
	forgoBodyExpanding
	forgoBodyExpanded
)

// funcBody expands the macro calls in fd's body, once.
func (ex *forgoExpander) funcBody(fd *syntax.FuncDecl) {
	if ex.bodies[fd] != forgoBodyUnexpanded {
		return
	}
	ex.bodies[fd] = forgoBodyExpanding
	depth := ex.depth
	ex.depth = 0
	ex.block(fd.Body)
	ex.depth = depth
	ex.bodies[fd] = forgoBodyExpanded
}

// beforeCall readies comptime function fd to be run by a macro: the macro
// calls in its own body must be expanded first.
func (ex *forgoExpander) beforeCall(fd *syntax.FuncDecl) {
	if fd.Body == nil {
		return
	}
	ex.funcBody(fd)
	if ex.bodies[fd] == forgoBodyExpanding {
		fgoeval.Fail("forgo: cannot call %s while expanding a macro call in its own body", fd.Name.Value)
	}
}

func (ex *forgoExpander) errorf(pos syntax.Pos, format string, args ...any) {
	base.ErrorfAt(ex.m.makeXPos(pos), 0, format, args...)
}

// evalMacroCall runs the macro and returns the (not yet further-expanded)
// node it produced. If that fails, it reports an error and returns nil.
func (ex *forgoExpander) evalMacroCall(fdecl *syntax.FuncDecl, call *syntax.CallExpr) syntax.Node {
	if ex.aborted {
		return nil
	}
	if ex.depth > fgoeval.MaxMacroDepth {
		ex.aborted = true
		ex.errorf(syntax.StartPos(call), "macro %s: expansion does not end", fdecl.Name.Value)
		return nil
	}
	argNodes := make([]syntax.Node, len(call.ArgList))
	for i, a := range call.ArgList {
		argNodes[i] = a
	}
	node, err := ex.interp.EvalMacro(fdecl, argNodes)
	if err != nil {
		pos := syntax.StartPos(call)
		var pe *forgo.PosError
		if errors.As(err, &pe) {
			pos = pe.Pos
		}
		ex.errorf(pos, "macro %s: %v", fdecl.Name.Value, err)
		return nil
	}
	return node
}

func (ex *forgoExpander) block(b *syntax.BlockStmt) {
	var out []syntax.Stmt
	for _, s := range b.List {
		out = append(out, ex.stmt(s)...)
	}
	b.List = out
}

// nodeToStmts flattens a macro expansion result for insertion into a
// statement list.
func nodeToStmts(n syntax.Node) []syntax.Stmt {
	switch x := n.(type) {
	case *syntax.BlockStmt:
		return x.List
	case syntax.Stmt:
		return []syntax.Stmt{x}
	case syntax.Expr:
		return []syntax.Stmt{&syntax.ExprStmt{X: x}}
	}
	base.Fatalf("forgo: macro expansion produced unsupported node %T", n)
	return nil
}

func (ex *forgoExpander) stmt(s syntax.Stmt) []syntax.Stmt {
	switch x := s.(type) {
	case *syntax.BlockStmt:
		ex.block(x)
		return []syntax.Stmt{x}

	case *syntax.ExprStmt:
		if call, ok := x.X.(*syntax.CallExpr); ok {
			if fdecl, ok := ex.macroFor(call); ok {
				node := ex.evalMacroCall(fdecl, call)
				if node == nil {
					return []syntax.Stmt{x}
				}
				ex.depth++
				defer func() { ex.depth-- }()
				return ex.expandProduced(node)
			}
		}
		x.X = ex.expr(x.X)
		return []syntax.Stmt{x}

	case *syntax.ReturnStmt:
		x.Results = ex.exprOrNil(x.Results)
		return []syntax.Stmt{x}

	case *syntax.AssignStmt:
		x.Lhs = ex.expr(x.Lhs)
		x.Rhs = ex.exprOrNil(x.Rhs)
		return []syntax.Stmt{x}

	case *syntax.IfStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Cond = ex.expr(x.Cond)
		ex.block(x.Then)
		switch e := x.Else.(type) {
		case *syntax.BlockStmt:
			ex.block(e)
		case *syntax.IfStmt:
			ex.stmt(e)
		}
		return []syntax.Stmt{x}

	case *syntax.ForStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Cond = ex.exprOrNil(x.Cond)
		x.Post = ex.simpleStmt(x.Post)
		ex.block(x.Body)
		return []syntax.Stmt{x}

	case *syntax.DeclStmt:
		for _, d := range x.DeclList {
			switch dd := d.(type) {
			case *syntax.VarDecl:
				dd.Values = ex.exprOrNil(dd.Values)
			case *syntax.ConstDecl:
				dd.Values = ex.exprOrNil(dd.Values)
			}
		}
		return []syntax.Stmt{x}

	default:
		return []syntax.Stmt{s}
	}
}

// expandProduced recursively expands a freshly produced macro-expansion
// node (which may itself contain further macro calls) and flattens it into
// a statement list.
func (ex *forgoExpander) expandProduced(n syntax.Node) []syntax.Stmt {
	switch x := n.(type) {
	case *syntax.BlockStmt:
		ex.block(x)
	case syntax.Stmt:
		return ex.stmt(x)
	case syntax.Expr:
		n = ex.expr(x)
	}
	return nodeToStmts(n)
}

func (ex *forgoExpander) simpleStmt(s syntax.SimpleStmt) syntax.SimpleStmt {
	if s == nil {
		return nil
	}
	out := ex.stmt(s)
	if len(out) == 1 {
		if simp, ok := out[0].(syntax.SimpleStmt); ok {
			return simp
		}
	}
	return s
}

func (ex *forgoExpander) exprOrNil(e syntax.Expr) syntax.Expr {
	if e == nil {
		return nil
	}
	return ex.expr(e)
}

func (ex *forgoExpander) macroFor(call *syntax.CallExpr) (*syntax.FuncDecl, bool) {
	name, ok := call.Fun.(*syntax.Name)
	if !ok {
		return nil, false
	}
	fdecl, ok := ex.macros[name.Value]
	return fdecl, ok
}

func (ex *forgoExpander) expr(e syntax.Expr) syntax.Expr {
	if e == nil {
		return nil
	}
	switch x := e.(type) {
	case *syntax.ParenExpr:
		x.X = ex.expr(x.X)
		return x

	case *syntax.Operation:
		x.X = ex.expr(x.X)
		x.Y = ex.exprOrNil(x.Y)
		return x

	case *syntax.SelectorExpr:
		x.X = ex.expr(x.X)
		return x

	case *syntax.IndexExpr:
		x.X = ex.expr(x.X)
		x.Index = ex.expr(x.Index)
		return x

	case *syntax.CallExpr:
		if fdecl, ok := ex.macroFor(x); ok {
			node := ex.evalMacroCall(fdecl, x)
			if node == nil {
				return x
			}
			if expr, ok := node.(syntax.Expr); ok {
				ex.depth++
				defer func() { ex.depth-- }()
				return ex.expr(expr)
			}
			// Leave the call in place: the type checker reports it.
			return x
		}
		for i, a := range x.ArgList {
			x.ArgList[i] = ex.expr(a)
		}
		x.Fun = ex.expr(x.Fun)
		return x

	default:
		return e
	}
}
