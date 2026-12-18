// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package types2

import (
	"go/constant"
	"go/token"
	"internal/fgoeval"
	"slices"
	"strings"
)

// This file implements comptime/ast's Type, which //fgo:macro typed
// functions ask about types with. See forgo_typed.go for how they expand.

// A forgoType is the value of a comptime/ast Type.
type forgoType struct {
	check *Checker
	scope *Scope // where the macro is called
	typ   Type
}

func (t forgoType) with(typ Type) fgoeval.Value {
	return forgoType{t.check, t.scope, Unalias(typ)}
}

// under returns the underlying type of t. It fails if it is not known yet,
// which is the case if the declaration of t has the macro call.
func (t forgoType) under() Type {
	if n := asNamed(t.typ); n != nil {
		obj := n.Origin().obj
		if _, declaring := t.check.objPathIdx[obj]; declaring {
			fgoeval.Fail("forgo: cyclic dependency: the declaration of type %s needs this macro call, which needs to know the type", obj.name)
		}
	}
	return t.typ.Underlying()
}

// kind returns the kind of t, see comptime/ast's Type.Kind.
func (t forgoType) kind() string {
	if isTypeParam(t.typ) {
		return "typeparam"
	}
	switch u := t.under().(type) {
	case *Basic:
		if u.kind == UnsafePointer {
			return "unsafe.Pointer"
		}
		return Typ[u.kind].name
	case *Array:
		return "array"
	case *Slice:
		return "slice"
	case *Struct:
		if forgoEnumOf(u) != nil {
			return "enum"
		}
		return "struct"
	case *Pointer:
		return "pointer"
	case *Tuple:
		return "tuple"
	case *Signature:
		return "func"
	case *Interface:
		return "interface"
	case *Map:
		return "map"
	case *Chan:
		return "chan"
	}
	return "invalid"
}

// TypeMethod implements fgoeval.TypeVal.
func (t forgoType) TypeMethod(m string, args []fgoeval.Value) fgoeval.Value {
	nargs := 0
	switch m {
	case "Identical", "AssignableTo", "ConvertibleTo", "Implements":
		nargs = 1
	}
	if len(args) != nargs {
		fgoeval.Fail("forgo: ast.Type's method %s takes %d argument(s), not %d", m, nargs, len(args))
	}
	bad := func() fgoeval.Value {
		fgoeval.Fail("forgo: cannot call %s on type %s, whose kind is %s", m, TypeString(t.typ, t.check.qualifier), t.kind())
		panic("unreachable")
	}

	switch m {
	case "String":
		return constant.MakeString(TypeString(t.typ, nil))
	case "Kind":
		return constant.MakeString(t.kind())

	case "Name", "PkgPath", "PkgName":
		var obj Object
		switch typ := t.typ.(type) {
		case *Basic:
			if m == "Name" && isTyped(typ) {
				return constant.MakeString(typ.name)
			}
		case *Named:
			obj = typ.obj
		case *TypeParam:
			obj = typ.obj
		}
		s := ""
		switch {
		case obj == nil:
		case m == "Name":
			s = obj.Name()
		case obj.Pkg() == nil: // error, comparable
		case m == "PkgPath":
			s = obj.Pkg().path
		default:
			s = obj.Pkg().name
		}
		return constant.MakeString(s)
	case "TypeArgs":
		var list []Type
		if n := asNamed(t.typ); n != nil {
			list = n.TypeArgs().list()
		}
		return t.types(list)

	case "Identical", "AssignableTo", "ConvertibleTo", "Implements":
		u, ok := args[0].(forgoType)
		if !ok {
			fgoeval.Fail("forgo: argument of %s is not an ast.Type", m)
		}
		if m == "Identical" {
			return constant.MakeBool(Identical(t.typ, u.typ))
		}
		t.under()
		iface, isInterface := u.under().(*Interface)
		switch m {
		case "AssignableTo":
			return constant.MakeBool(AssignableTo(t.typ, u.typ))
		case "ConvertibleTo":
			return constant.MakeBool(ConvertibleTo(t.typ, u.typ))
		}
		if !isInterface || isTypeParam(u.typ) {
			fgoeval.Fail("forgo: argument of Implements is %s, which is not an interface", TypeString(u.typ, t.check.qualifier))
		}
		return constant.MakeBool(Implements(t.typ, iface))
	case "Comparable":
		t.under()
		return constant.MakeBool(Comparable(t.typ))

	case "Underlying":
		return t.with(t.under())
	case "Default":
		return t.with(Default(t.typ))
	case "Pointer":
		if !isTyped(t.typ) || t.kind() == "tuple" {
			return bad()
		}
		return t.with(NewPointer(t.typ))
	case "Elem":
		switch u := t.under().(type) {
		case *Pointer:
			return t.with(u.base)
		case *Slice:
			return t.with(u.elem)
		case *Array:
			return t.with(u.elem)
		case *Map:
			return t.with(u.elem)
		case *Chan:
			return t.with(u.elem)
		}
		return bad()
	case "Key":
		if u, ok := t.under().(*Map); ok {
			return t.with(u.key)
		}
		return bad()
	case "Len":
		if u, ok := t.under().(*Array); ok && u.len >= 0 {
			return constant.MakeInt64(u.len)
		}
		return bad()

	case "Params", "Results", "Variadic":
		if u, ok := t.under().(*Tuple); ok && m == "Results" {
			return t.tuple(u)
		}
		sig, ok := t.under().(*Signature)
		switch {
		case !ok:
			return bad()
		case m == "Params":
			return t.tuple(sig.params)
		case m == "Results":
			return t.tuple(sig.results)
		}
		return constant.MakeBool(sig.variadic)

	case "Fields":
		u, ok := t.under().(*Struct)
		if !ok || t.kind() != "struct" {
			return bad()
		}
		var fields fgoeval.ArrayVal
		for i, f := range u.fields {
			fields.Elems = append(fields.Elems, fgoeval.ObjectVal{
				Keys: []string{"Name", "Type", "Tag", "Embedded", "Exported"},
				Fields: map[string]fgoeval.Value{
					"Name":     constant.MakeString(f.name),
					"Type":     t.with(f.typ),
					"Tag":      constant.MakeString(u.Tag(i)),
					"Embedded": constant.MakeBool(f.embedded),
					"Exported": constant.MakeBool(f.Exported()),
				},
			})
		}
		return fields
	case "Methods":
		t.under()
		var methods fgoeval.ArrayVal
		for _, f := range forgoMethodSet(t.typ) {
			methods.Elems = append(methods.Elems, fgoeval.ObjectVal{
				Keys: []string{"Name", "Type", "Exported"},
				Fields: map[string]fgoeval.Value{
					"Name":     constant.MakeString(f.name),
					"Type":     t.with(f.Signature()),
					"Exported": constant.MakeBool(f.Exported()),
				},
			})
		}
		return methods
	}
	fgoeval.Fail("forgo: ast.Type has no method %s", m)
	panic("unreachable")
}

func (t forgoType) types(list []Type) fgoeval.Value {
	var a fgoeval.ArrayVal
	for _, typ := range list {
		a.Elems = append(a.Elems, t.with(typ))
	}
	return a
}

func (t forgoType) tuple(tuple *Tuple) fgoeval.Value {
	var list []Type
	for i := range tuple.Len() {
		list = append(list, tuple.At(i).typ)
	}
	return t.types(list)
}

// forgoMethodSet returns the method set of typ, sorted by name.
func forgoMethodSet(typ Type) []*Func {
	// Collect what may be in it, and then look each up.
	found := map[string]*Func{} // by Id
	seen := map[*Named]bool{}
	var collect func(Type)
	collect = func(typ Type) {
		typ = Unalias(typ)
		if p, ok := typ.(*Pointer); ok {
			typ = Unalias(p.base)
		}
		if n := asNamed(typ); n != nil {
			if seen[n.Origin()] {
				return
			}
			seen[n.Origin()] = true
			for i := range n.NumMethods() {
				m := n.Method(i)
				found[m.Id()] = m
			}
		}
		switch u := typ.Underlying().(type) {
		case *Struct:
			for _, f := range u.fields {
				if f.embedded {
					collect(f.typ)
				}
			}
		case *Interface:
			for i := range u.NumMethods() {
				m := u.Method(i)
				found[m.Id()] = m
			}
		}
	}
	collect(typ)

	var set []*Func
	for _, m := range found {
		obj, _, _ := LookupFieldOrMethod(typ, false, m.pkg, m.name)
		if f, ok := obj.(*Func); ok {
			set = append(set, f)
		}
	}
	slices.SortFunc(set, func(a, b *Func) int {
		if c := strings.Compare(a.name, b.name); c != 0 {
			return c
		}
		return strings.Compare(a.Id(), b.Id())
	})
	return set
}

// TypeSyntax implements fgoeval.TypeVal.
func (t forgoType) TypeSyntax(pos any) *fgoeval.Syntax {
	w := &forgoTypeWriter{t: t, pos: pos}
	return w.typ(t.typ)
}

// A forgoTypeWriter turns types into syntax that denotes them where the
// macro is called.
type forgoTypeWriter struct {
	t   forgoType
	pos any
}

func (w *forgoTypeWriter) new(kind, text string, kids ...*fgoeval.Syntax) *fgoeval.Syntax {
	return &fgoeval.Syntax{Kind: kind, Text: text, Kids: kids, Pos: w.pos, End: w.pos}
}

func (w *forgoTypeWriter) ident(name string) *fgoeval.Syntax {
	return w.new(fgoeval.KindIdent, name)
}

func (w *forgoTypeWriter) int(n int64) *fgoeval.Syntax {
	return fgoeval.LiteralSyntax(w.pos, constant.MakeInt64(n))
}

func (w *forgoTypeWriter) lookup(name string) Object {
	for s := w.t.scope; s != nil; s = s.parent {
		if obj := s.Lookup(name); obj != nil {
			return obj
		}
	}
	return nil
}

func (w *forgoTypeWriter) fail(why string) {
	fgoeval.Fail("forgo: cannot refer to type %s here: %s", TypeString(w.t.typ, w.t.check.qualifier), why)
}

// object returns an expression that denotes type name obj.
func (w *forgoTypeWriter) object(obj Object) *fgoeval.Syntax {
	name := obj.Name()
	if w.lookup(name) == obj {
		return w.ident(name)
	}
	check, pkg := w.t.check, obj.Pkg()
	if pkg != nil && pkg != check.pkg && obj.Exported() {
		for s := w.t.scope; s != nil; s = s.parent {
			if s.parent != check.pkg.scope {
				continue
			}
			// s is the file's scope.
			for _, n := range s.Names() { // sorted
				if p, ok := s.Lookup(n).(*PkgName); ok && p.imported == pkg && w.lookup(n) == p {
					return w.new(fgoeval.KindSelector, "", w.ident(n), w.ident(name))
				}
			}
		}
	}

	// Package-level and predeclared types have a name that does not depend
	// on the scope.
	path := ""
	if pkg != nil {
		path = pkg.path
	}
	if q := fgoeval.Qualified(path, name); check.lookup(q) == obj {
		return w.ident(q)
	}
	w.fail(name + " is not in scope, or means something else")
	panic("unreachable")
}

func (w *forgoTypeWriter) typ(typ Type) *fgoeval.Syntax {
	switch typ := Unalias(typ).(type) {
	case *Basic:
		switch {
		case typ.kind == UnsafePointer:
			return w.object(Unsafe.scope.Lookup("Pointer"))
		case !isTyped(typ):
			w.fail("it is the type of untyped constants; use Default")
		}
		return w.object(Universe.Lookup(typ.name))
	case *Named:
		n := w.object(typ.Origin().obj)
		if args := typ.TypeArgs().list(); len(args) > 0 {
			n = w.new(fgoeval.KindIndex, "", n)
			for _, a := range args {
				n.Kids = append(n.Kids, w.typ(a))
			}
		}
		return n
	case *TypeParam:
		return w.object(typ.obj)
	case *Pointer:
		return w.new(fgoeval.KindUnary, "*", w.typ(typ.base))
	case *Slice:
		return w.new(fgoeval.KindSliceType, "", w.typ(typ.elem))
	case *Array:
		return w.new(fgoeval.KindArrayType, "", w.int(typ.len), w.typ(typ.elem))
	case *Map:
		return w.new(fgoeval.KindMapType, "", w.typ(typ.key), w.typ(typ.elem))
	case *Chan:
		dir := "chan"
		switch typ.dir {
		case SendOnly:
			dir = "chan<-"
		case RecvOnly:
			dir = "<-chan"
		}
		return w.new(fgoeval.KindChanType, dir, w.typ(typ.elem))
	case *Signature:
		if typ.TypeParams().Len() > 0 {
			w.fail("it is generic")
		}
		return w.new(fgoeval.KindFuncType, "", w.params(typ.params, typ.variadic), w.params(typ.results, false))
	case *Struct:
		if forgoEnumOf(typ) != nil {
			w.fail("it is an enum without a name")
		}
		n := w.new(fgoeval.KindStructType, "")
		for i, f := range typ.fields {
			if !f.Exported() && f.pkg != w.t.check.pkg {
				w.fail("it has fields that are not exported")
			}
			var name, tag *fgoeval.Syntax
			if !f.embedded {
				name = w.ident(f.name)
			}
			if s := typ.Tag(i); s != "" {
				tag = fgoeval.LiteralSyntax(w.pos, constant.MakeString(s))
			}
			n.Kids = append(n.Kids, w.new(fgoeval.KindField, "", name, w.typ(f.typ), tag))
		}
		return n
	case *Interface:
		n := w.new(fgoeval.KindInterfaceType, "")
		for i := range typ.NumExplicitMethods() {
			m := typ.ExplicitMethod(i)
			if !m.Exported() && m.pkg != w.t.check.pkg {
				w.fail("it has methods that are not exported")
			}
			n.Kids = append(n.Kids, w.new(fgoeval.KindField, "", w.ident(m.name), w.typ(m.typ), nil))
		}
		for i := range typ.NumEmbeddeds() {
			n.Kids = append(n.Kids, w.new(fgoeval.KindField, "", nil, w.typ(typ.EmbeddedType(i)), nil))
		}
		return n
	case *Union:
		var n *fgoeval.Syntax
		for i := range typ.Len() {
			term := typ.Term(i)
			x := w.typ(term.typ)
			if term.tilde {
				x = w.new(fgoeval.KindUnary, token.TILDE.String(), x)
			}
			if n == nil {
				n = x
			} else {
				n = w.new(fgoeval.KindBinary, token.OR.String(), n, x)
			}
		}
		return n
	case *Tuple:
		w.fail("it is the type of several values")
	}
	w.fail("it is not a valid type")
	panic("unreachable")
}

func (w *forgoTypeWriter) params(tuple *Tuple, variadic bool) *fgoeval.Syntax {
	if tuple.Len() == 0 {
		return nil
	}
	l := w.new(fgoeval.KindList, "")
	for i, v := range tuple.vars {
		t := w.typ
		if variadic && i == tuple.Len()-1 {
			t = func(typ Type) *fgoeval.Syntax {
				if s, ok := typ.(*Slice); ok {
					typ = s.elem
				}
				return w.new(fgoeval.KindVariadic, "", w.typ(typ))
			}
		}
		l.Kids = append(l.Kids, w.new(fgoeval.KindField, "", nil, t(v.typ), nil))
	}
	return l
}
