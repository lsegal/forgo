// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"go/ast"
	"go/token"
)

// names walks a function before it is type checked, telling the names that
// are declared inside it from the ones that come from the package, its
// imports or the universe. It is a port of forgoNames in
// cmd/compile/internal/noder/forgo_scope.go; keep the two in sync, down to
// the order in which names are visited. Unlike that one it can meet syntax
// trees with errors in them, where anything may be missing.
//
// The hooks are not called for labels, for the names of declared fields and
// methods, or for anything declared in the function.
type names struct {
	// use is called for each use of a name not declared in the function.
	// If name is the operand of a selector expression, sel is that
	// expression. It reports whether it resolved name, or all of sel.
	use func(name *ast.Ident, sel *ast.SelectorExpr) bool

	// field is called for each selected field or method, and each key of
	// a struct literal.
	field func(name *ast.Ident)

	// lit, if not nil, is called for each string literal.
	lit func(lit *ast.BasicLit)

	// typeExpr returns the type that package-level type name is declared
	// as, or nil. It tells struct literals from map literals.
	typeExpr func(name string) ast.Expr

	macro    bool // walking a macro: Quote and Splice are special
	template bool // walking the argument of Quote
	scopes   []map[string]bool
	outer    []map[string]bool // in a template, the scopes of the macro around it
}

// funcDecl walks fd, a function or a macro. The parameter and result types
// of macros are placeholders, and not walked.
func (w *names) funcDecl(fd *ast.FuncDecl, macro bool) {
	w.macro = macro
	w.push()
	defer w.pop()
	if fd.Recv != nil {
		for _, f := range fd.Recv.List {
			for _, n := range recvTParams(f.Type) {
				w.def(n)
			}
		}
		w.fieldTypes(fd.Recv)
		w.fieldNames(fd.Recv)
	}
	w.tparams(fd.Type.TypeParams)
	w.funcType(fd.Type, !macro)
	w.stmts(fd.Body.List)
}

// recvTParams returns the type parameters that receiver type t declares.
func recvTParams(t ast.Expr) []*ast.Ident {
	t = ast.Unparen(t)
	if star, ok := t.(*ast.StarExpr); ok {
		t = ast.Unparen(star.X)
	}
	var args []ast.Expr
	switch ix := t.(type) {
	case *ast.IndexExpr:
		args = []ast.Expr{ix.Index}
	case *ast.IndexListExpr:
		args = ix.Indices
	}
	var idents []*ast.Ident
	for _, e := range args {
		if n, ok := e.(*ast.Ident); ok {
			idents = append(idents, n)
		}
	}
	return idents
}

func (w *names) push() { w.scopes = append(w.scopes, map[string]bool{}) }
func (w *names) pop()  { w.scopes = w.scopes[:len(w.scopes)-1] }

func (w *names) def(n *ast.Ident) {
	if n != nil && n.Name != "_" {
		w.scopes[len(w.scopes)-1][n.Name] = true
	}
}

// local reports whether name is declared in the function being walked.
func (w *names) local(name string) bool {
	for _, s := range w.scopes {
		if s[name] {
			return true
		}
	}
	return false
}

func (w *names) fieldTypes(fields *ast.FieldList) {
	if fields != nil {
		for _, f := range fields.List {
			w.expr(f.Type)
		}
	}
}

func (w *names) fieldNames(fields *ast.FieldList) {
	if fields != nil {
		for _, f := range fields.List {
			for _, n := range f.Names {
				w.def(n)
			}
		}
	}
}

func (w *names) tparams(fields *ast.FieldList) {
	w.fieldNames(fields)
	w.fieldTypes(fields)
}

func (w *names) funcType(t *ast.FuncType, types bool) {
	if types {
		// Parameters are not in scope in the types.
		w.fieldTypes(t.Params)
		w.fieldTypes(t.Results)
	}
	w.fieldNames(t.Params)
	w.fieldNames(t.Results)
}

func (w *names) block(b *ast.BlockStmt) {
	if b == nil {
		return
	}
	w.push()
	w.stmts(b.List)
	w.pop()
}

func (w *names) stmts(list []ast.Stmt) {
	for _, s := range list {
		w.stmt(s)
	}
}

// lhs walks the left side of an assignment or range clause.
func (w *names) lhs(list []ast.Expr, define bool) {
	for _, l := range list {
		if n, ok := l.(*ast.Ident); ok && define {
			w.def(n)
		} else {
			w.expr(l)
		}
	}
}

func (w *names) stmt(s ast.Stmt) {
	switch s := s.(type) {
	case *ast.BlockStmt:
		w.block(s)
	case *ast.LabeledStmt:
		w.stmt(s.Stmt)
	case *ast.ExprStmt:
		w.expr(s.X)
	case *ast.SendStmt:
		w.expr(s.Chan)
		w.expr(s.Value)
	case *ast.DeclStmt:
		if d, ok := s.Decl.(*ast.GenDecl); ok {
			w.decl(d)
		}
	case *ast.IncDecStmt:
		w.expr(s.X)
	case *ast.AssignStmt:
		w.exprs(s.Rhs)
		w.lhs(s.Lhs, s.Tok == token.DEFINE)
	case *ast.GoStmt:
		w.expr(s.Call)
	case *ast.DeferStmt:
		w.expr(s.Call)
	case *ast.ReturnStmt:
		w.exprs(s.Results)
	case *ast.ThrowStmt:
		w.expr(s.X)
	case *ast.WithStmt:
		w.expr(s.Value)
		w.push()
		w.def(s.Name)
		w.block(s.Body)
		w.pop()
	case *ast.PostfixIfStmt:
		w.expr(s.Cond)
		w.stmt(s.Stmt)
	case *ast.IfStmt:
		w.push()
		w.stmt(s.Init)
		w.expr(s.Cond)
		w.block(s.Body)
		w.stmt(s.Else)
		w.pop()
	case *ast.ForStmt:
		w.push()
		w.stmt(s.Init)
		w.expr(s.Cond)
		w.stmt(s.Post)
		w.block(s.Body)
		w.pop()
	case *ast.RangeStmt:
		w.push()
		w.expr(s.X)
		w.lhs([]ast.Expr{s.Key, s.Value}, s.Tok == token.DEFINE)
		w.block(s.Body)
		w.pop()
	case *ast.SwitchStmt:
		w.push()
		w.stmt(s.Init)
		w.expr(s.Tag)
		w.clauses(s.Body, nil)
		w.pop()
	case *ast.TypeSwitchStmt:
		w.push()
		w.stmt(s.Init)
		var name *ast.Ident
		switch a := s.Assign.(type) {
		case *ast.ExprStmt:
			w.expr(a.X)
		case *ast.AssignStmt:
			w.exprs(a.Rhs)
			if len(a.Lhs) == 1 {
				name, _ = a.Lhs[0].(*ast.Ident)
			}
		}
		w.clauses(s.Body, name)
		w.pop()
	case *ast.SelectStmt:
		w.clauses(s.Body, nil)
	}
}

// clauses walks the clauses of a switch or select statement, each of which
// declares name if it is not nil.
func (w *names) clauses(body *ast.BlockStmt, name *ast.Ident) {
	if body == nil {
		return
	}
	for _, c := range body.List {
		switch c := c.(type) {
		case *ast.CaseClause:
			w.exprs(c.List)
			w.push()
			w.def(name)
			w.stmts(c.Body)
			w.pop()
		case *ast.CommClause:
			w.push()
			w.stmt(c.Comm)
			w.stmts(c.Body)
			w.pop()
		}
	}
}

func (w *names) decl(d *ast.GenDecl) {
	for _, spec := range d.Specs {
		switch spec := spec.(type) {
		case *ast.ValueSpec:
			w.expr(spec.Type)
			w.exprs(spec.Values)
			for _, n := range spec.Names {
				w.def(n)
			}
		case *ast.TypeSpec:
			w.def(spec.Name)
			w.push()
			w.tparams(spec.TypeParams)
			w.expr(spec.Type)
			w.pop()
		}
	}
}

func (w *names) exprs(list []ast.Expr) {
	for _, e := range list {
		w.expr(e)
	}
}

func (w *names) expr(e ast.Expr) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING && w.lit != nil {
			w.lit(e)
		}
	case *ast.Ident:
		if e.Name != "_" && !w.local(e.Name) {
			w.use(e, nil)
		}
	case *ast.CompositeLit:
		w.expr(e.Type)
		w.literal(e, e.Type)
	case *ast.KeyValueExpr:
		w.expr(e.Key)
		w.expr(e.Value)
	case *ast.FuncLit:
		w.push()
		w.funcType(e.Type, true)
		if e.Body != nil {
			w.stmts(e.Body.List)
		}
		w.pop()
	case *ast.ParenExpr:
		w.expr(e.X)
	case *ast.TryExpr:
		w.expr(e.X)
	case *ast.SelectorExpr:
		if n, ok := e.X.(*ast.Ident); ok {
			if n.Name != "_" && !w.local(n.Name) && w.use(n, e) {
				return
			}
		} else {
			w.expr(e.X)
		}
		w.field(e.Sel)
	case *ast.IndexExpr:
		w.expr(e.X)
		w.expr(e.Index)
	case *ast.IndexListExpr:
		w.expr(e.X)
		w.exprs(e.Indices)
	case *ast.SliceExpr:
		w.expr(e.X)
		w.expr(e.Low)
		w.expr(e.High)
		w.expr(e.Max)
	case *ast.TypeAssertExpr:
		w.expr(e.X)
		w.expr(e.Type)
	case *ast.StarExpr:
		w.expr(e.X)
	case *ast.UnaryExpr:
		w.expr(e.X)
	case *ast.BinaryExpr:
		w.expr(e.X)
		w.expr(e.Y)
	case *ast.CallExpr:
		if w.macro && w.quote(e) {
			return
		}
		w.expr(e.Fun)
		w.exprs(e.Args)
	case *ast.ArrayType:
		w.expr(e.Len)
		w.expr(e.Elt)
	case *ast.Ellipsis:
		w.expr(e.Elt)
	case *ast.StructType:
		w.fieldTypes(e.Fields)
	case *ast.EnumType:
		for _, v := range e.Variants {
			w.fieldTypes(v.Params)
		}
	case *ast.InterfaceType:
		w.fieldTypes(e.Methods)
	case *ast.FuncType:
		w.fieldTypes(e.Params)
		w.fieldTypes(e.Results)
	case *ast.MapType:
		w.expr(e.Key)
		w.expr(e.Value)
	case *ast.ChanType:
		w.expr(e.Value)
	}
}

// quote walks call if it is a call of Quote, Splice or Literal in a macro.
// Only what Quote's function literal declares is in scope in a template: it
// is not part of the macro's body. Splice's argument is, and is evaluated.
func (w *names) quote(call *ast.CallExpr) bool {
	n, ok := call.Fun.(*ast.Ident)
	if !ok {
		return false
	}
	switch n.Name {
	case "Splice":
		if !w.template {
			return false
		}
		scopes, outer := w.scopes, w.outer
		w.scopes, w.outer, w.template = outer, nil, false
		for _, a := range call.Args {
			w.expr(a)
		}
		w.scopes, w.outer, w.template = scopes, outer, true
		return true
	case "Literal":
		if w.template {
			return false
		}
		for _, a := range call.Args {
			w.expr(a)
		}
		return true
	case "Quote":
		if w.template {
			return false
		}
		outer := w.scopes
		w.scopes, w.outer, w.template = nil, outer, true
		w.push()
		for _, a := range call.Args {
			if lit, ok := a.(*ast.FuncLit); ok && lit.Body != nil {
				w.stmts(lit.Body.List)
			}
		}
		w.scopes, w.outer, w.template = outer, nil, false
		return true
	}
	return false
}

// literal walks the elements of a composite literal of type typ, which is
// nil if it is not known.
func (w *names) literal(lit *ast.CompositeLit, typ ast.Expr) {
	typ = w.declared(typ)
	_, isStruct := typ.(*ast.StructType)
	var key, elem ast.Expr
	switch t := typ.(type) {
	case *ast.ArrayType:
		elem = t.Elt
	case *ast.MapType:
		key, elem = t.Key, t.Value
	}
	element := func(e, typ ast.Expr) {
		if l, ok := e.(*ast.CompositeLit); ok && l.Type == nil {
			if star, ok := typ.(*ast.StarExpr); ok {
				typ = star.X
			}
			w.literal(l, typ)
			return
		}
		w.expr(e)
	}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			element(e, elem)
			continue
		}
		n, isName := kv.Key.(*ast.Ident)
		switch {
		case isName && isStruct:
			w.field(n)
		case isName && typ == nil && !w.local(n.Name):
			// A field or a key. If it names a declaration it may be
			// either, which the type checker sorts out.
			if !w.use(n, nil) {
				w.field(n)
			}
		default:
			element(kv.Key, key)
		}
		element(kv.Value, elem)
	}
}

// declared returns what type expression typ stands for, looking through
// the package's type declarations, or nil if it is not declared here.
func (w *names) declared(typ ast.Expr) ast.Expr {
	for range 100 { // type declarations may be cyclic
		switch t := typ.(type) {
		case *ast.ParenExpr:
			typ = t.X
		case *ast.IndexExpr:
			typ = t.X // a generic type
		case *ast.IndexListExpr:
			typ = t.X
		case *ast.Ident:
			if w.local(t.Name) {
				return nil
			}
			typ = w.typeExpr(t.Name)
		case *ast.SelectorExpr:
			return nil
		default:
			return typ
		}
	}
	return nil
}
