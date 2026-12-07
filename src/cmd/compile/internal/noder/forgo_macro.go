// Copyright 2026 The Fore Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"internal/fgoeval"
	"maps"

	"cmd/compile/internal/base"
	"cmd/compile/internal/forgo"
	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types"
)

// forgoExpandMacros removes every //fgo:macro function declaration from the
// parsed package (macros are never type-checked or compiled as ordinary
// functions) and rewrites every call to one, or to one exported by an
// imported package, into the AST it expands to. It must run after parsing
// and before the package is handed to the type checker.
//
// It first replaces the function of each macro call with its qualified name
// (see fgoeval.Library), which is when imports and what shadows them matter.
// The expansion then only looks for those.
func forgoExpandMacros(m posMap, noders []*noder) {
	imports := map[*syntax.File][]*forgoImport{}
	for _, p := range noders {
		imports[p.file] = forgoImports(p.file)
	}
	forgoExportLibrary(noders, imports)

	ex := &forgoExpander{
		m:        m,
		macros:   maps.Clone(forgoLibraryMacros),
		shadowed: map[string]bool{},
		interp:   &forgo.Interp{Funcs: map[string]*syntax.FuncDecl{}},
	}
	macros := map[*syntax.File][]*syntax.FuncDecl{}
	for _, p := range noders {
		kept := p.file.DeclList[:0]
		for _, d := range p.file.DeclList {
			if fd, ok := d.(*syntax.FuncDecl); ok && forgoIsMacro(fd) {
				macros[p.file] = append(macros[p.file], fd)
				ex.macros[fgoeval.Qualified(base.Ctxt.Pkgpath, fd.Name.Value)] = fd
				continue
			}
			kept = append(kept, d)
		}
		p.file.DeclList = kept
	}

	if len(ex.macros) == 0 {
		return
	}

	for _, p := range noders {
		ex.resolve(p.file, macros[p.file], imports[p.file])
	}
	for _, p := range noders {
		for _, d := range p.file.DeclList {
			if fd, ok := d.(*syntax.FuncDecl); ok && fd.Body != nil {
				ex.block(fd.Body)
			}
		}
	}
	base.ExitIfErrors()
}

// forgoExpansions has the position of the macro call that each position
// base in an expansion comes from. Errors are reported where the template
// is. The code is compiled as being where the call is, since a function's
// scopes must be in the order of their positions.
var forgoExpansions = map[*syntax.PosBase]syntax.Pos{}

// forgoCallPos returns the position of the macro call that pos is in an
// expansion of, or else pos.
func forgoCallPos(pos syntax.Pos) syntax.Pos {
	for {
		call, ok := forgoExpansions[pos.Base()]
		if !ok {
			return pos
		}
		pos = call
	}
}

// forgoMaxMacroDepth limits how deeply macro expansions may nest, so that a
// macro expanding to a call to itself is an error. internal/forgo has the
// same limit.
const forgoMaxMacroDepth = 1000

type forgoExpander struct {
	m      posMap
	macros map[string]*syntax.FuncDecl // by qualified name
	interp *forgo.Interp
	depth  int // nesting of macro calls produced by other macro calls

	// shadowed has the predeclared identifiers that the package declares
	// something else as, anywhere.
	shadowed map[string]bool
}

// resolve gives the macro calls in file, and in the macros that were
// declared in it, their qualified names, and marks the imports macros use.
func (ex *forgoExpander) resolve(file *syntax.File, macros []*syntax.FuncDecl, imports []*forgoImport) {
	declare := func(n *syntax.Name) {
		if fgoeval.IsPredeclared(n.Value) {
			ex.shadowed[n.Value] = true
		}
	}
	w := &forgoNames{declare: declare}
	w.call = func(call *syntax.CallExpr) {
		key := ""
		switch fun := call.Fun.(type) {
		case *syntax.Name:
			if w.local(fun.Value) {
				return
			}
			key = fgoeval.Qualified(base.Ctxt.Pkgpath, fun.Value)
			if ex.macros[key] != nil {
				break
			}
			for _, imp := range imports {
				k := fgoeval.Qualified(imp.path, fun.Value)
				if imp.name == "." && types.IsExported(fun.Value) && ex.macros[k] != nil {
					key = k
					imp.decl.ForgoUsed = true
				}
			}
		case *syntax.SelectorExpr:
			x, ok := fun.X.(*syntax.Name)
			if !ok || w.local(x.Value) || !types.IsExported(fun.Sel.Value) {
				return
			}
			for _, imp := range imports {
				k := fgoeval.Qualified(imp.path, fun.Sel.Value)
				if imp.name == x.Value && ex.macros[k] != nil {
					key = k
					imp.decl.ForgoUsed = true
				}
			}
		}
		if ex.macros[key] != nil {
			call.Fun = syntax.NewName(call.Fun.Pos(), key)
		}
	}

	for _, d := range file.DeclList {
		switch d := d.(type) {
		case *syntax.ConstDecl:
			for _, n := range d.NameList {
				declare(n)
			}
		case *syntax.VarDecl:
			for _, n := range d.NameList {
				declare(n)
			}
		case *syntax.TypeDecl:
			declare(d.Name)
		case *syntax.FuncDecl:
			if d.Recv == nil {
				declare(d.Name)
			}
			w.funcDecl(d, false)
		}
	}

	// An import may only be there for the file's macros, which are gone.
	w.use = func(n *syntax.Name, sel *syntax.SelectorExpr) bool {
		for _, imp := range imports {
			if imp.name == "." || sel != nil && imp.name == n.Value {
				imp.decl.ForgoUsed = true
			}
		}
		return false
	}
	for _, fd := range macros {
		w.funcDecl(fd, true)
	}
}

// evalMacroCall runs the macro and returns the (not yet further-expanded)
// node it produced, or nil if it failed.
func (ex *forgoExpander) evalMacroCall(fdecl *syntax.FuncDecl, call *syntax.CallExpr) syntax.Node {
	if ex.depth >= forgoMaxMacroDepth {
		base.ErrorfAt(ex.m.makeXPos(forgoCallPos(call.Pos())), 0, "macro %s: expansion nested too deeply (does the macro expand to itself?)", fdecl.Name.Value)
		base.ErrorExit() // the expansion may be exponentially large
	}
	argNodes := make([]syntax.Node, len(call.ArgList))
	for i, a := range call.ArgList {
		argNodes[i] = a
	}
	bases := map[*syntax.PosBase]*syntax.PosBase{}
	ex.interp.TemplatePos = func(pos syntax.Pos) syntax.Pos {
		b := bases[pos.Base()]
		if b == nil {
			b = pos.Base().ForgoCopy()
			bases[pos.Base()] = b
			forgoExpansions[b] = call.Pos()
		}
		return syntax.MakePos(b, pos.Line(), pos.Col())
	}
	node, err := ex.interp.EvalMacro(fdecl, argNodes)
	if err != nil {
		base.ErrorfAt(ex.m.makeXPos(call.Pos()), 0, "macro %s: %v", fdecl.Name.Value, err)
		return nil
	}
	// The library's predeclared identifiers are ordinary names again,
	// unless they mean something else here.
	syntax.Inspect(node, func(n syntax.Node) bool {
		if n, ok := n.(*syntax.Name); ok {
			if path, name, ok := fgoeval.SplitQualified(n.Value); ok && path == "" && !ex.shadowed[name] {
				n.Value = name
			}
		}
		return true
	})
	return node
}

func (ex *forgoExpander) block(b *syntax.BlockStmt) {
	b.List = ex.stmts(b.List)
}

func (ex *forgoExpander) stmts(list []syntax.Stmt) []syntax.Stmt {
	var out []syntax.Stmt
	for _, s := range list {
		out = append(out, ex.stmt(s)...)
	}
	return out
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
		s := &syntax.ExprStmt{X: x}
		s.SetPos(x.Pos())
		return []syntax.Stmt{s}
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
					return nil
				}
				return ex.expandProduced(node)
			}
		}
		x.X = ex.expr(x.X)
		return []syntax.Stmt{x}

	case *syntax.LabeledStmt:
		if out := ex.stmt(x.Stmt); len(out) == 1 {
			x.Stmt = out[0]
		} else {
			x.Stmt = &syntax.BlockStmt{List: out, Rbrace: x.Pos()}
			x.Stmt.SetPos(x.Pos())
		}
		return []syntax.Stmt{x}

	case *syntax.SendStmt:
		x.Chan = ex.expr(x.Chan)
		x.Value = ex.expr(x.Value)
		return []syntax.Stmt{x}

	case *syntax.CallStmt:
		x.Call = ex.expr(x.Call)
		return []syntax.Stmt{x}

	case *syntax.ReturnStmt:
		x.Results = ex.exprOrNil(x.Results)
		return []syntax.Stmt{x}

	case *syntax.ThrowStmt:
		x.X = ex.expr(x.X)
		return []syntax.Stmt{x}

	case *syntax.WithStmt:
		x.Value = ex.expr(x.Value)
		ex.block(x.Body)
		return []syntax.Stmt{x}

	case *syntax.PostfixIfStmt:
		x.Cond = ex.expr(x.Cond)
		if out := ex.stmt(x.Stmt); len(out) == 1 {
			x.Stmt = out[0]
			return []syntax.Stmt{x}
		} else {
			then := &syntax.BlockStmt{List: out, Rbrace: x.Pos()}
			then.SetPos(x.Pos())
			s := &syntax.IfStmt{Cond: x.Cond, Then: then}
			s.SetPos(x.Pos())
			return []syntax.Stmt{s}
		}

	case *syntax.AssignStmt:
		x.Lhs = ex.expr(x.Lhs)
		x.Rhs = ex.exprOrNil(x.Rhs)
		return []syntax.Stmt{x}

	case *syntax.RangeClause:
		x.Lhs = ex.exprOrNil(x.Lhs)
		x.X = ex.expr(x.X)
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

	case *syntax.SwitchStmt:
		x.Init = ex.simpleStmt(x.Init)
		if guard, ok := x.Tag.(*syntax.TypeSwitchGuard); ok {
			guard.X = ex.expr(guard.X)
		} else {
			x.Tag = ex.exprOrNil(x.Tag)
		}
		for _, c := range x.Body {
			c.Cases = ex.exprOrNil(c.Cases)
			c.Body = ex.stmts(c.Body)
		}
		return []syntax.Stmt{x}

	case *syntax.SelectStmt:
		for _, c := range x.Body {
			c.Comm = ex.simpleStmt(c.Comm)
			c.Body = ex.stmts(c.Body)
		}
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
	ex.depth++
	defer func() { ex.depth-- }()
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

	case *syntax.TryExpr:
		x.X = ex.expr(x.X)
		return x

	case *syntax.ListExpr:
		for i, e := range x.ElemList {
			x.ElemList[i] = ex.expr(e)
		}
		return x

	case *syntax.CompositeLit:
		for i, e := range x.ElemList {
			x.ElemList[i] = ex.expr(e)
		}
		return x

	case *syntax.KeyValueExpr:
		x.Key = ex.expr(x.Key)
		x.Value = ex.expr(x.Value)
		return x

	case *syntax.FuncLit:
		ex.block(x.Body)
		return x

	case *syntax.SliceExpr:
		x.X = ex.expr(x.X)
		for i, e := range x.Index {
			x.Index[i] = ex.exprOrNil(e)
		}
		return x

	case *syntax.AssertExpr:
		x.X = ex.expr(x.X)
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
			if expr, ok := node.(syntax.Expr); ok {
				ex.depth++
				defer func() { ex.depth-- }()
				return ex.expr(expr)
			}
			if node != nil {
				base.ErrorfAt(ex.m.makeXPos(x.Pos()), 0, "macro %s expands to statements, so it can't be used as an expression", fdecl.Name.Value)
			}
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
