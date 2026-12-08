// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import "cmd/compile/internal/syntax"

// A forgoNames walks functions before they are type checked, telling the
// names that are declared inside them from the ones that come from the
// package, its imports or the universe. Macro calls are resolved with it,
// and so are the functions a package makes available to importing packages
// (see forgo_library.go). internal/forgo/names.go is a port to go/ast; keep
// the two in sync.
//
// The hooks may be nil. They are not called for labels, for the names of
// declared fields and methods, or for anything declared in the function.
type forgoNames struct {
	// use is called for each use of a name not declared in the function.
	// If name is the operand of a selector expression, sel is that
	// expression. It reports whether it resolved name, or all of sel.
	use func(name *syntax.Name, sel *syntax.SelectorExpr) bool

	// field is called for each selected field or method, and each key of
	// a struct literal.
	field func(name *syntax.Name)

	// call is called for each call before anything in it.
	call func(call *syntax.CallExpr)

	// lit is called for each string literal.
	lit func(lit *syntax.BasicLit)

	// declare is called for each name declared in the function.
	declare func(name *syntax.Name)

	// typeExpr returns the type that package-level type name is declared
	// as, or nil. It tells struct literals from map literals.
	typeExpr func(name string) syntax.Expr

	macro    bool // walking a macro: Quote and Splice are special
	template bool // walking the argument of Quote
	scopes   []map[string]bool
	outer    []map[string]bool // in a template, the scopes of the macro around it
}

// funcDecl walks fd, a function or a macro. The parameter and result types
// of macros are placeholders, and not walked.
func (w *forgoNames) funcDecl(fd *syntax.FuncDecl, macro bool) {
	w.macro = macro
	w.push()
	defer w.pop()
	if fd.Recv != nil {
		for _, n := range forgoRecvTParams(fd.Recv.Type) {
			w.def(n)
		}
		w.fields([]*syntax.Field{fd.Recv}, true)
	}
	w.tparams(fd.TParamList)
	w.funcType(fd.Type, !macro)
	if fd.Body != nil {
		w.stmts(fd.Body.List)
	}
}

// forgoRecvTParams returns the type parameters that receiver type t
// declares.
func forgoRecvTParams(t syntax.Expr) []*syntax.Name {
	t = syntax.Unparen(t)
	if op, ok := t.(*syntax.Operation); ok && op.Op == syntax.Mul && op.Y == nil {
		t = syntax.Unparen(op.X)
	}
	var names []*syntax.Name
	if ix, ok := t.(*syntax.IndexExpr); ok {
		for _, e := range syntax.UnpackListExpr(ix.Index) {
			if n, ok := e.(*syntax.Name); ok {
				names = append(names, n)
			}
		}
	}
	return names
}

func (w *forgoNames) push() { w.scopes = append(w.scopes, map[string]bool{}) }
func (w *forgoNames) pop()  { w.scopes = w.scopes[:len(w.scopes)-1] }

func (w *forgoNames) def(n *syntax.Name) {
	if n == nil || n.Value == "_" {
		return
	}
	w.scopes[len(w.scopes)-1][n.Value] = true
	if w.declare != nil {
		w.declare(n)
	}
}

// local reports whether name is declared in the function being walked.
func (w *forgoNames) local(name string) bool {
	for _, s := range w.scopes {
		if s[name] {
			return true
		}
	}
	return false
}

func (w *forgoNames) fields(list []*syntax.Field, types bool) {
	for _, f := range list {
		if types {
			w.expr(f.Type)
		}
		w.def(f.Name)
	}
}

func (w *forgoNames) tparams(list []*syntax.Field) {
	for _, f := range list {
		w.def(f.Name)
	}
	for _, f := range list {
		w.expr(f.Type)
	}
}

func (w *forgoNames) funcType(t *syntax.FuncType, types bool) {
	if types {
		// Parameters are not in scope in the types.
		for _, list := range [][]*syntax.Field{t.ParamList, t.ResultList} {
			for _, f := range list {
				w.expr(f.Type)
			}
		}
	}
	w.fields(t.ParamList, false)
	w.fields(t.ResultList, false)
}

func (w *forgoNames) block(b *syntax.BlockStmt) {
	if b == nil {
		return
	}
	w.push()
	w.stmts(b.List)
	w.pop()
}

func (w *forgoNames) stmts(list []syntax.Stmt) {
	for _, s := range list {
		w.stmt(s)
	}
}

func (w *forgoNames) stmt(s syntax.Stmt) {
	switch s := s.(type) {
	case nil:
	case *syntax.BlockStmt:
		w.block(s)
	case *syntax.LabeledStmt:
		w.stmt(s.Stmt)
	case *syntax.ExprStmt:
		w.expr(s.X)
	case *syntax.SendStmt:
		w.expr(s.Chan)
		w.expr(s.Value)
	case *syntax.DeclStmt:
		w.decls(s.DeclList)
	case *syntax.AssignStmt:
		w.expr(s.Rhs)
		if s.Op != syntax.Def {
			w.expr(s.Lhs)
			return
		}
		for _, l := range syntax.UnpackListExpr(s.Lhs) {
			if n, ok := l.(*syntax.Name); ok {
				w.def(n)
			} else {
				w.expr(l)
			}
		}
	case *syntax.RangeClause:
		w.expr(s.X)
		for _, l := range syntax.UnpackListExpr(s.Lhs) {
			if n, ok := l.(*syntax.Name); ok && s.Def {
				w.def(n)
			} else {
				w.expr(l)
			}
		}
	case *syntax.CallStmt:
		w.expr(s.Call)
	case *syntax.ReturnStmt:
		w.expr(s.Results)
	case *syntax.ThrowStmt:
		w.expr(s.X)
	case *syntax.WithStmt:
		w.expr(s.Value)
		w.push()
		w.def(s.Name)
		w.block(s.Body)
		w.pop()
	case *syntax.PostfixIfStmt:
		w.expr(s.Cond)
		w.stmt(s.Stmt)
	case *syntax.IfStmt:
		w.push()
		w.simple(s.Init)
		w.expr(s.Cond)
		w.block(s.Then)
		w.stmt(s.Else)
		w.pop()
	case *syntax.ForStmt:
		w.push()
		w.simple(s.Init)
		w.expr(s.Cond)
		w.simple(s.Post)
		w.block(s.Body)
		w.pop()
	case *syntax.SwitchStmt:
		w.push()
		w.simple(s.Init)
		guard, _ := s.Tag.(*syntax.TypeSwitchGuard)
		if guard != nil {
			w.expr(guard.X)
		} else {
			w.expr(s.Tag)
		}
		for _, c := range s.Body {
			w.expr(c.Cases)
			w.push()
			if guard != nil {
				w.def(guard.Lhs)
			}
			w.stmts(c.Body)
			w.pop()
		}
		w.pop()
	case *syntax.SelectStmt:
		for _, c := range s.Body {
			w.push()
			w.simple(c.Comm)
			w.stmts(c.Body)
			w.pop()
		}
	}
}

func (w *forgoNames) simple(s syntax.SimpleStmt) {
	if s != nil {
		w.stmt(s)
	}
}

func (w *forgoNames) decls(list []syntax.Decl) {
	for _, d := range list {
		switch d := d.(type) {
		case *syntax.ConstDecl:
			w.expr(d.Type)
			w.expr(d.Values)
			for _, n := range d.NameList {
				w.def(n)
			}
		case *syntax.VarDecl:
			w.expr(d.Type)
			w.expr(d.Values)
			for _, n := range d.NameList {
				w.def(n)
			}
		case *syntax.TypeDecl:
			w.def(d.Name)
			w.push()
			w.tparams(d.TParamList)
			w.expr(d.Type)
			w.pop()
		}
	}
}

func (w *forgoNames) exprs(list []syntax.Expr) {
	for _, e := range list {
		w.expr(e)
	}
}

func (w *forgoNames) expr(e syntax.Expr) {
	switch e := e.(type) {
	case nil:
	case *syntax.Name:
		if e.Value != "_" && !w.local(e.Value) && w.use != nil {
			w.use(e, nil)
		}
	case *syntax.BasicLit:
		if e.Kind == syntax.StringLit && w.lit != nil {
			w.lit(e)
		}
	case *syntax.CompositeLit:
		w.expr(e.Type)
		w.literal(e, e.Type)
	case *syntax.KeyValueExpr:
		w.expr(e.Key)
		w.expr(e.Value)
	case *syntax.FuncLit:
		w.push()
		w.funcType(e.Type, true)
		w.stmts(e.Body.List)
		w.pop()
	case *syntax.ParenExpr:
		w.expr(e.X)
	case *syntax.TryExpr:
		w.expr(e.X)
	case *syntax.SelectorExpr:
		if n, ok := e.X.(*syntax.Name); ok {
			if n.Value != "_" && !w.local(n.Value) && w.use != nil && w.use(n, e) {
				return
			}
		} else {
			w.expr(e.X)
		}
		if w.field != nil {
			w.field(e.Sel)
		}
	case *syntax.IndexExpr:
		w.expr(e.X)
		w.expr(e.Index)
	case *syntax.SliceExpr:
		w.expr(e.X)
		w.exprs(e.Index[:])
	case *syntax.AssertExpr:
		w.expr(e.X)
		w.expr(e.Type)
	case *syntax.TypeSwitchGuard:
		w.expr(e.X)
	case *syntax.Operation:
		w.expr(e.X)
		w.expr(e.Y)
	case *syntax.CallExpr:
		if w.macro && w.quote(e) {
			return
		}
		if w.call != nil {
			w.call(e)
		}
		w.expr(e.Fun)
		w.exprs(e.ArgList)
	case *syntax.ListExpr:
		w.exprs(e.ElemList)
	case *syntax.ArrayType:
		w.expr(e.Len)
		w.expr(e.Elem)
	case *syntax.SliceType:
		w.expr(e.Elem)
	case *syntax.DotsType:
		w.expr(e.Elem)
	case *syntax.StructType:
		for _, f := range e.FieldList {
			w.expr(f.Type)
		}
	case *syntax.EnumType:
		for _, v := range e.VariantList {
			for _, f := range v.ParamList {
				w.expr(f.Type)
			}
		}
	case *syntax.InterfaceType:
		for _, f := range e.MethodList {
			w.expr(f.Type)
		}
	case *syntax.FuncType:
		for _, list := range [][]*syntax.Field{e.ParamList, e.ResultList} {
			for _, f := range list {
				w.expr(f.Type)
			}
		}
	case *syntax.MapType:
		w.expr(e.Key)
		w.expr(e.Value)
	case *syntax.ChanType:
		w.expr(e.Elem)
	}
}

// quote walks call if it is a call of Quote, Splice or Literal in a macro.
// Only what Quote's function literal declares is in scope in a template: it
// is not part of the macro's body. Splice's argument is, and is evaluated.
func (w *forgoNames) quote(call *syntax.CallExpr) bool {
	n, ok := call.Fun.(*syntax.Name)
	if !ok {
		return false
	}
	switch n.Value {
	case "Splice":
		if !w.template {
			return false
		}
		scopes, outer := w.scopes, w.outer
		w.scopes, w.outer, w.template = outer, nil, false
		for _, a := range call.ArgList {
			w.expr(a)
		}
		w.scopes, w.outer, w.template = scopes, outer, true
		return true
	case "Literal":
		if w.template {
			return false
		}
		for _, a := range call.ArgList {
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
		for _, a := range call.ArgList {
			if lit, ok := a.(*syntax.FuncLit); ok {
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
func (w *forgoNames) literal(lit *syntax.CompositeLit, typ syntax.Expr) {
	typ = w.declared(typ)
	_, isStruct := typ.(*syntax.StructType)
	var key, elem syntax.Expr
	switch t := typ.(type) {
	case *syntax.ArrayType:
		elem = t.Elem
	case *syntax.SliceType:
		elem = t.Elem
	case *syntax.MapType:
		key, elem = t.Key, t.Value
	}
	element := func(e, typ syntax.Expr) {
		if l, ok := e.(*syntax.CompositeLit); ok && l.Type == nil {
			if op, ok := typ.(*syntax.Operation); ok && op.Y == nil && op.Op == syntax.Mul {
				typ = op.X
			}
			w.literal(l, typ)
			return
		}
		w.expr(e)
	}
	for _, e := range lit.ElemList {
		kv, ok := e.(*syntax.KeyValueExpr)
		if !ok {
			element(e, elem)
			continue
		}
		n, isName := kv.Key.(*syntax.Name)
		switch {
		case isName && isStruct:
			if w.field != nil {
				w.field(n)
			}
		case isName && typ == nil && !w.local(n.Value):
			// A field or a key. If it names a declaration it may be
			// either, which the type checker sorts out.
			if (w.use == nil || !w.use(n, nil)) && w.field != nil {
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
func (w *forgoNames) declared(typ syntax.Expr) syntax.Expr {
	for range 100 { // type declarations may be cyclic
		switch t := typ.(type) {
		case *syntax.ParenExpr:
			typ = t.X
		case *syntax.IndexExpr:
			typ = t.X // a generic type
		case *syntax.Name:
			if w.typeExpr == nil || w.local(t.Value) {
				return nil
			}
			typ = w.typeExpr(t.Value)
		case *syntax.SelectorExpr:
			return nil
		default:
			return typ
		}
	}
	return nil
}
