// Copyright 2026 The Fore Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/forgo"
	"cmd/compile/internal/syntax"
	"cmd/internal/src"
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
		files:  map[*syntax.FuncDecl]*syntax.File{},
		added:  map[*syntax.File][]syntax.Decl{},
	}
	names := new(fgoeval.Names)
	ex.interp = &forgo.Interp{
		Funcs:      comptime,
		BeforeCall: ex.beforeCall,
		Names:      names,
		Declare:    func(d syntax.Decl) { ex.declared = append(ex.declared, d) },
	}
	for _, p := range noders {
		if p.file == nil {
			continue
		}
		syntax.Inspect(p.file, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.Name:
				names.Use(n.Value)
			case *syntax.BasicLit:
				if n.Kind == syntax.StringLit {
					names.UseHoles(n.Value)
				}
			}
			return true
		})
		for _, d := range p.file.DeclList {
			if fd, ok := d.(*syntax.FuncDecl); ok {
				ex.files[fd] = p.file
			}
		}
	}
	for _, p := range noders {
		if p.file == nil {
			continue
		}
		ex.file = p.file
		for _, d := range p.file.DeclList {
			ex.decl(d)
		}
	}
	for _, p := range noders {
		if p.file == nil {
			continue
		}
		p.file.DeclList = append(p.file.DeclList, ex.added[p.file]...)
		if forgoMacroFailed {
			continue // labels can be missing
		}
		syntax.ForgoCheckBranches(p.file, func(err error) {
			e := err.(syntax.Error)
			ex.errorf(e.Pos, "%s", e.Msg)
		})
	}
	if base.Errors() > 0 && !forgoMacroFailed {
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

// forgoMacroFailed is set if a macro call could not be expanded. The package
// is still type checked, to report what else is wrong with it, but errors
// that the missing expansion may have caused are not reported.
var forgoMacroFailed bool

type forgoExpander struct {
	m       posMap
	macros  map[string]*syntax.FuncDecl
	interp  *forgo.Interp
	bodies  map[*syntax.FuncDecl]forgoBodyState
	depth   int  // of macro calls expanding into macro calls
	aborted bool // expansion never ended; stop

	files    map[*syntax.FuncDecl]*syntax.File
	file     *syntax.File                   // being expanded
	declared []syntax.Decl                  // by the macro call just evaluated
	added    map[*syntax.File][]syntax.Decl // by macro calls in each file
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
	depth, file := ex.depth, ex.file
	if f := ex.files[fd]; f != nil {
		// Not one that a macro added, whose own expansion may not end.
		ex.depth, ex.file = 0, f
	}
	ex.block(fd.Body)
	ex.depth, ex.file = depth, file
	ex.bodies[fd] = forgoBodyExpanded
}

// decl expands the macro calls in d.
func (ex *forgoExpander) decl(d syntax.Decl) {
	switch d := d.(type) {
	case *syntax.VarDecl:
		d.Type = ex.exprOrNil(d.Type)
		d.Values = ex.exprOrNil(d.Values)
	case *syntax.ConstDecl:
		d.Type = ex.exprOrNil(d.Type)
		d.Values = ex.exprOrNil(d.Values)
	case *syntax.TypeDecl:
		ex.fields(d.TParamList)
		d.Type = ex.exprOrNil(d.Type)
	case *syntax.FuncDecl:
		if d.Recv != nil {
			d.Recv.Type = ex.expr(d.Recv.Type)
		}
		ex.fields(d.TParamList)
		ex.expr(d.Type)
		if d.Body != nil {
			ex.funcBody(d)
		}
	}
}

// fields expands the macro calls in the types of fields.
func (ex *forgoExpander) fields(list []*syntax.Field) {
	var from, to syntax.Expr
	for _, f := range list {
		// Names declared together share their type.
		if f.Type != from || from == nil {
			from, to = f.Type, ex.exprOrNil(f.Type)
		}
		f.Type = to
	}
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

// failed reports that the macro call at pos cannot be expanded.
func (ex *forgoExpander) failed(pos syntax.Pos, format string, args ...any) {
	forgoMacroFailed = true
	ex.errorf(pos, format, args...)
}

// report reports an error that a macro found in what is at pos. Two on one
// line are both reported even if the messages start with "syntax error".
func (ex *forgoExpander) report(pos syntax.Pos, msg string) {
	forgoMacroFailed = true
	xpos := ex.m.makeXPos(pos)
	where := base.FmtPos(xpos)
	// A src.XPos has no room for a column this large, which is common in
	// long strings.
	if pos.Base().IsFileBase() && pos.Col() > src.MaxColumn && base.Flag.C == 0 && base.Flag.L == 0 {
		where += ":" + strconv.FormatUint(uint64(pos.Col()), 10)
	}
	base.ForgoErrorAt(xpos, where, msg)
}

// forgoBad returns what is left of a macro call that could not be expanded.
// Nothing reports another error for it.
func forgoBad(call syntax.Node) syntax.Expr {
	bad := new(syntax.BadExpr)
	bad.SetPos(call.Pos())
	return bad
}

// evalMacroCall runs the macro and returns the (not yet further-expanded)
// node it produced. If that fails, it reports why and returns a bad
// expression.
func (ex *forgoExpander) evalMacroCall(fdecl *syntax.FuncDecl, call *syntax.CallExpr) syntax.Node {
	if ex.aborted {
		return forgoBad(call)
	}
	if ex.depth > fgoeval.MaxMacroDepth {
		ex.aborted = true
		ex.failed(syntax.StartPos(call), "macro %s: expansion does not end", fdecl.Name.Value)
		return forgoBad(call)
	}
	argNodes := make([]syntax.Node, len(call.ArgList))
	for i, a := range call.ArgList {
		argNodes[i] = a
	}
	bases := map[*syntax.PosBase]*syntax.PosBase{}
	templatePos := ex.interp.TemplatePos // of a macro that needs this one expanded first
	ex.interp.TemplatePos = func(pos syntax.Pos) syntax.Pos {
		b := bases[pos.Base()]
		if b == nil {
			b = pos.Base().ForgoCopy()
			bases[pos.Base()] = b
			forgoExpansions[b] = call.Pos()
		}
		return syntax.MakePos(b, pos.Line(), pos.Col())
	}
	ex.declared = nil
	node, err := ex.interp.EvalMacro(fdecl, argNodes)
	ex.interp.TemplatePos = templatePos
	if err != nil {
		pos := syntax.StartPos(call)
		if diags, ok := err.(fgoeval.Diags); ok {
			for _, d := range diags {
				if p, ok := d.Pos.(syntax.Pos); ok && p.IsKnown() {
					ex.report(p, d.Msg)
				} else {
					ex.report(pos, d.Msg)
				}
			}
			return forgoBad(call)
		}
		if err == fgoeval.ErrReported {
			return forgoBad(call)
		}
		var pe *forgo.PosError
		if errors.As(err, &pe) {
			pos = pe.Pos
		}
		ex.failed(pos, "macro %s: %v", fdecl.Name.Value, err)
		return forgoBad(call)
	}
	decls := ex.declared
	ex.added[ex.file] = append(ex.added[ex.file], decls...)
	ex.depth++
	for _, d := range decls {
		ex.decl(d)
	}
	ex.depth--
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
				ex.depth++
				defer func() { ex.depth-- }()
				return ex.expandProduced(node)
			}
		}
		x.X = ex.expr(x.X)
		return []syntax.Stmt{x}

	case *syntax.LabeledStmt:
		x.Stmt = ex.oneStmt(x.Stmt)
		return []syntax.Stmt{x}

	case *syntax.SendStmt:
		x.Chan = ex.expr(x.Chan)
		x.Value = ex.expr(x.Value)
		return []syntax.Stmt{x}

	case *syntax.CallStmt:
		x.Call = ex.expr(x.Call)
		if bad, ok := syntax.Unparen(x.Call).(*syntax.BadExpr); ok {
			// The type checker insists on a call here.
			call := &syntax.CallExpr{Fun: bad}
			call.SetPos(bad.Pos())
			x.Call = call
		}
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
		x.Stmt = ex.oneStmt(x.Stmt)
		return []syntax.Stmt{x}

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
			ex.decl(d)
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

// oneStmt expands s where only one statement can be.
func (ex *forgoExpander) oneStmt(s syntax.Stmt) syntax.Stmt {
	out := ex.stmt(s)
	if len(out) == 1 {
		return out[0]
	}
	b := &syntax.BlockStmt{List: out, Rbrace: s.Pos()}
	b.SetPos(s.Pos())
	return b
}

func (ex *forgoExpander) simpleStmt(s syntax.SimpleStmt) syntax.SimpleStmt {
	if s == nil {
		return nil
	}
	pos := syntax.StartPos(s)
	out := ex.stmt(s)
	if len(out) == 1 {
		if simp, ok := out[0].(syntax.SimpleStmt); ok {
			return simp
		}
	}
	ex.failed(pos, "macro call does not expand to a simple statement")
	bad := &syntax.ExprStmt{X: forgoBad(s)}
	bad.SetPos(s.Pos())
	return bad
}

func (ex *forgoExpander) exprOrNil(e syntax.Expr) syntax.Expr {
	if e == nil {
		return nil
	}
	return ex.expr(e)
}

func (ex *forgoExpander) exprs(list []syntax.Expr) {
	for i, e := range list {
		list[i] = ex.expr(e)
	}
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
		ex.exprs(x.ElemList)
		return x

	case *syntax.CompositeLit:
		x.Type = ex.exprOrNil(x.Type)
		ex.exprs(x.ElemList)
		return x

	case *syntax.KeyValueExpr:
		x.Key = ex.expr(x.Key)
		x.Value = ex.expr(x.Value)
		return x

	case *syntax.FuncLit:
		ex.expr(x.Type)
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
		x.Type = ex.expr(x.Type)
		return x

	case *syntax.ArrayType:
		x.Len = ex.exprOrNil(x.Len)
		x.Elem = ex.expr(x.Elem)
		return x

	case *syntax.SliceType:
		x.Elem = ex.expr(x.Elem)
		return x

	case *syntax.DotsType:
		x.Elem = ex.expr(x.Elem)
		return x

	case *syntax.MapType:
		x.Key = ex.expr(x.Key)
		x.Value = ex.expr(x.Value)
		return x

	case *syntax.ChanType:
		x.Elem = ex.expr(x.Elem)
		return x

	case *syntax.StructType:
		ex.fields(x.FieldList)
		return x

	case *syntax.InterfaceType:
		ex.fields(x.MethodList)
		return x

	case *syntax.FuncType:
		ex.fields(x.ParamList)
		ex.fields(x.ResultList)
		return x

	case *syntax.EnumType:
		for _, v := range x.VariantList {
			ex.fields(v.ParamList)
		}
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
			ex.failed(syntax.StartPos(x), "macro %s expands to statements, so it can't be used as an expression", fdecl.Name.Value)
			return forgoBad(x)
		}
		ex.exprs(x.ArgList)
		x.Fun = ex.expr(x.Fun)
		return x

	default:
		return e
	}
}
