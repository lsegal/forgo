// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"fmt"
	"go/constant"
	"go/token"
	"maps"
	"strings"
)

type typeKind uint8

const (
	// opaqueType is a type the interpreter knows nothing about, such as
	// one of another package. Its values keep whatever shape they have.
	opaqueType typeKind = iota
	basicType
	namedType
	pointerType
	sliceType
	arrayType
	mapType
	funcType
	structType
	interfaceType
	paramType // a type parameter whose argument is being inferred
)

// A Type is a type as the interpreter sees it. A comptime function runs
// before its body is type checked, so the interpreter works out types
// itself, from declarations.
type Type struct {
	kind typeKind
	name string // basic, named, opaque and paramType
	elem *Type  // pointer, slice, array, map
	key  *Type  // map
	len  int64  // array

	fields   []field // struct
	params   []*Type // func; the last one is a slice if variadic
	results  []*Type
	variadic bool

	// For an interfaceType:
	methods map[string]func() *Type // signatures, resolved when needed
	partial bool                    // embeds a type that is not known

	// For a namedType:
	decl  *TypeDecl
	args  []*Type
	scope *scope // where decl's type is resolved
	under *Type  // resolved on demand
}

type field struct {
	name     string
	typ      *Type
	embedded bool
}

var (
	typeByte   = &Type{kind: basicType, name: "uint8"}
	typeRune   = &Type{kind: basicType, name: "int32"}
	typeString = &Type{kind: basicType, name: "string"}
	typeAny    = &Type{kind: interfaceType}
	typeError  = &Type{kind: interfaceType, methods: map[string]func() *Type{
		"Error": func() *Type { return &Type{kind: funcType, results: []*Type{typeString}} },
	}}

	// What encoding/json decodes to in an interface.
	typeJSONObject = &Type{kind: mapType, key: typeString, elem: typeAny}
	typeJSONArray  = &Type{kind: sliceType, elem: typeAny}

	// universe holds the predeclared types.
	universe = map[string]*Type{
		"any": typeAny, "comparable": typeAny, "error": typeError,
		"byte": typeByte, "uint8": typeByte, "rune": typeRune, "int32": typeRune,
	}
)

func init() {
	for name := range basicInts {
		if universe[name] == nil {
			universe[name] = &Type{kind: basicType, name: name}
		}
	}
	for _, name := range []string{"float32", "float64", "string", "bool"} {
		universe[name] = &Type{kind: basicType, name: name}
	}
}

// String returns t as it would be written in Go.
func (t *Type) String() string {
	if t == nil {
		return "untyped"
	}
	switch t.kind {
	case pointerType:
		return "*" + t.elem.String()
	case sliceType:
		return "[]" + t.elem.String()
	case arrayType:
		return fmt.Sprintf("[%d]%s", t.len, t.elem)
	case mapType:
		return fmt.Sprintf("map[%s]%s", t.key, t.elem)
	case funcType:
		return "func(" + typeList(t.params) + ") (" + typeList(t.results) + ")"
	case structType:
		var b strings.Builder
		for _, f := range t.fields {
			fmt.Fprintf(&b, "%s %s; ", f.name, f.typ)
		}
		return "struct{" + b.String() + "}"
	case interfaceType:
		return "interface"
	case namedType:
		if len(t.args) > 0 {
			return t.name + "[" + typeList(t.args) + "]"
		}
	}
	return t.name
}

func typeList(list []*Type) string {
	s := make([]string, len(list))
	for i, t := range list {
		s[i] = t.String()
	}
	return strings.Join(s, ", ")
}

// identical reports whether a and b are the same type.
func identical(a, b *Type) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || a.kind != b.kind {
		return false
	}
	switch a.kind {
	case namedType:
		return a.decl == b.decl && identicalList(a.args, b.args)
	case pointerType, sliceType:
		return identical(a.elem, b.elem)
	case arrayType:
		return a.len == b.len && identical(a.elem, b.elem)
	case mapType:
		return identical(a.key, b.key) && identical(a.elem, b.elem)
	case funcType:
		return a.variadic == b.variadic && identicalList(a.params, b.params) && identicalList(a.results, b.results)
	case structType:
		if len(a.fields) != len(b.fields) {
			return false
		}
		for i, f := range a.fields {
			if g := b.fields[i]; f.name != g.name || f.embedded != g.embedded || !identical(f.typ, g.typ) {
				return false
			}
		}
		return true
	case interfaceType:
		if len(a.methods) != len(b.methods) {
			return false
		}
		for name, sig := range a.methods {
			if b.methods[name] == nil || !identical(sig(), b.methods[name]()) {
				return false
			}
		}
		return a.partial == b.partial
	}
	return a.name == b.name
}

func identicalList(a, b []*Type) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !identical(a[i], b[i]) {
			return false
		}
	}
	return true
}

func pointerTo(t *Type) *Type { return &Type{kind: pointerType, elem: t} }

// underlying returns t's underlying type, nil for an untyped value.
func (in *Interp) underlying(t *Type) *Type {
	for depth := 0; t != nil && t.kind == namedType; depth++ {
		if t.under == nil {
			t.under = in.resolve(t.scope, t.decl.Type)
		}
		t = t.under
		if depth > 1000 {
			Fail("forgo: invalid recursive type %s", t)
		}
	}
	return t
}

// kindOf returns the kind of t's underlying type.
func (in *Interp) kindOf(t *Type) typeKind {
	if u := in.underlying(t); u != nil {
		return u.kind
	}
	return opaqueType
}

// basicName returns the name of the basic type underlying t, or "".
func (in *Interp) basicName(t *Type) string {
	if u := in.underlying(t); u != nil && u.kind == basicType {
		return u.name
	}
	return ""
}

// resolve returns the type e denotes. Names it does not know are opaque
// types.
func (in *Interp) resolve(sc *scope, e Expr) *Type {
	if t := in.lookupType(sc, e); t != nil {
		return t
	}
	switch x := e.(type) {
	case *Name:
		return &Type{name: x.Name}
	case *Unary:
		if x.Op == token.MUL {
			return pointerTo(in.resolve(sc, x.X))
		}
	case *Selector: // pkg.T
		if pkg, ok := x.X.(*Name); ok {
			return &Type{name: pkg.Name + "." + x.Sel}
		}
	case *Index: // an instantiation of an unknown type
		t := in.resolve(sc, x.X)
		args := make([]*Type, len(x.Args))
		for i, a := range x.Args {
			args[i] = in.resolve(sc, a)
		}
		return &Type{name: t.name + "[" + typeList(args) + "]"}
	}
	return &Type{name: "?"}
}

// lookupType returns the type e denotes, or nil if e is not a type the
// interpreter knows.
func (in *Interp) lookupType(sc *scope, e Expr) *Type {
	switch x := e.(type) {
	case *Name:
		if v := sc.lookup(x.Name); v != nil {
			if v.cell != nil {
				return nil // a variable
			}
			return v.typ
		}
		if sc != nil && sc.fold && in.LocalType != nil && in.LocalType(x.Name) {
			return nil
		}
		name := in.global(sc, x)
		if d := in.typeDecl(name); d != nil {
			return in.instance(d, nil)
		}
		if t := nodeTypes[name]; t != nil {
			return t
		}
		if in.function(name) != nil {
			return nil
		}
		return universe[predeclaredName(name)]

	case *Selector: // pkg.T
		name := in.global(sc, x)
		if d := in.typeDecl(name); d != nil {
			return in.instance(d, nil)
		}
		if t := nodeTypes[name]; t != nil {
			return t
		}

	case *Unary:
		if x.Op == token.MUL {
			if t := in.lookupType(sc, x.X); t != nil {
				return pointerTo(t)
			}
		}

	case *Index:
		d := in.typeDecl(in.global(sc, x.X))
		if d == nil {
			return nil
		}
		args := make([]*Type, len(x.Args))
		for i, a := range x.Args {
			args[i] = in.resolve(sc, a)
		}
		if len(args) != len(d.TParams) {
			in.fail(x, "wrong number of type arguments for %s", d.Name)
		}
		return in.instance(d, args)

	case *ArrayType:
		if x.Slice {
			return &Type{kind: sliceType, elem: in.resolve(sc, x.Elem)}
		}
		t := &Type{kind: arrayType, len: -1, elem: in.resolve(sc, x.Elem)}
		if x.Len != nil {
			t.len = in.evalInt(sc, x.Len, "array length")
			if t.len < 0 || t.len > maxElems {
				in.fail(x.Len, "invalid array length")
			}
		}
		return t

	case *MapType:
		return &Type{kind: mapType, key: in.resolve(sc, x.Key), elem: in.resolve(sc, x.Elem)}

	case *FuncType:
		return in.signature(sc, x)

	case *StructType:
		t := &Type{kind: structType}
		for _, f := range x.Fields {
			fd := field{name: f.Name, typ: in.resolve(sc, f.Type)}
			if fd.name == "" {
				fd.embedded = true
				fd.name = embeddedName(f.Type)
			}
			t.fields = append(t.fields, fd)
		}
		return t

	case *InterfaceType:
		t := &Type{kind: interfaceType, methods: map[string]func() *Type{}}
		for _, m := range x.Methods {
			t.methods[m.Name] = func() *Type { return in.signature(sc, m.Type) }
		}
		for _, e := range x.Embeds {
			u := in.underlying(in.lookupType(sc, e))
			if u == nil || u.kind != interfaceType || u.partial {
				t.partial = true
			}
			if u != nil {
				maps.Copy(t.methods, u.methods)
			}
		}
		return t
	}
	return nil
}

// embeddedName returns the name of a field embedding type e.
func embeddedName(e Expr) string {
	switch x := e.(type) {
	case *Name:
		return Unqualified(x.Name)
	case *Unary:
		return embeddedName(x.X)
	case *Index:
		return embeddedName(x.X)
	case *Selector:
		return x.Sel
	}
	return "?"
}

// signature returns the type of a function declared as ft.
func (in *Interp) signature(sc *scope, ft *FuncType) *Type {
	t := &Type{kind: funcType, variadic: ft.Variadic}
	for i, p := range ft.Params {
		pt := in.resolve(sc, p.Type)
		if ft.Variadic && i == len(ft.Params)-1 {
			pt = &Type{kind: sliceType, elem: pt}
		}
		t.params = append(t.params, pt)
	}
	for _, r := range ft.Results {
		t.results = append(t.results, in.resolve(sc, r.Type))
	}
	return t
}

func (in *Interp) typeDecl(name string) *TypeDecl {
	if in.Type == nil || name == "" {
		return nil
	}
	return in.Type(name)
}

func (in *Interp) function(name string) *Func {
	if in.Func == nil || name == "" {
		return nil
	}
	return in.Func(name)
}

// global returns the name of the package-level declaration or predeclared
// identifier that e refers to: a qualified name if it is another package's.
// It returns "" if e refers to something else.
func (in *Interp) global(sc *scope, e Expr) string {
	switch x := e.(type) {
	case *Name:
		if sc.lookup(x.Name) != nil {
			return ""
		}
		if x.global == "" {
			x.global = x.Name
			if _, _, ok := SplitQualified(x.Name); !ok && x.src() != nil && in.Import != nil && in.function(x.Name) == nil && in.typeDecl(x.Name) == nil {
				if q := in.Import(x.src(), "", x.Name); q != "" {
					x.global = q
				}
			}
		}
		return x.global
	case *Selector:
		pkg, ok := x.X.(*Name)
		if !ok || in.Import == nil || sc.lookup(pkg.Name) != nil {
			return ""
		}
		if !x.resolved {
			x.resolved = true
			x.global = in.Import(x.src(), pkg.Name, x.Sel)
		}
		return x.global
	}
	return ""
}

// predeclaredName returns the name that predeclared identifier name has in
// source (see Library).
func predeclaredName(name string) string { return strings.TrimPrefix(name, ".") }

// instance returns package-level type d, instantiated with args if it is
// generic.
func (in *Interp) instance(d *TypeDecl, args []*Type) *Type {
	for _, t := range in.instances[d] {
		if identicalList(t.args, args) {
			return t
		}
	}
	sc := newScope(nil)
	for i, p := range d.TParams {
		if i < len(args) {
			sc.defineType(p.Name, args[i])
		}
	}
	var t *Type
	if d.Alias {
		t = in.resolve(sc, d.Type)
	} else {
		t = &Type{kind: namedType, name: d.Name, decl: d, args: args, scope: sc}
	}
	if in.instances == nil {
		in.instances = map[*TypeDecl][]*Type{}
	}
	if !d.Alias {
		in.instances[d] = append(in.instances[d], t)
	}
	return t
}

// zero returns the zero value of t.
func (in *Interp) zero(t *Type) Value {
	u := in.underlying(t)
	if u == nil {
		return Unset{}
	}
	switch u.kind {
	case basicType:
		switch {
		case IsIntType(u.name):
			return constant.MakeInt64(0)
		case IsFloatType(u.name):
			return constant.ToFloat(constant.MakeInt64(0))
		case u.name == "string":
			return constant.MakeString("")
		}
		return constant.MakeBool(false)
	case sliceType:
		return ArrayVal{}
	case arrayType:
		a := &FixedVal{Elems: make([]Value, u.len)}
		for i := range a.Elems {
			a.Elems[i] = in.zero(u.elem)
		}
		return a
	case structType:
		s := &StructVal{typ: u, Fields: make([]Value, len(u.fields))}
		for i, f := range u.fields {
			s.Fields[i] = in.zero(f.typ)
		}
		return s
	case pointerType, mapType, funcType, interfaceType:
		return Nil{}
	}
	if isNodeType(u) {
		return NodeVal{}
	}
	return Unset{}
}

// An inference works out the type arguments of a call to a generic
// function.
type inference struct {
	in   *Interp
	args map[string]*Type
}

// unify matches parameter type p, which may mention type parameters, with
// type a, recording the type arguments that make them match.
func (inf *inference) unify(p, a *Type) {
	if p == nil || a == nil {
		return
	}
	if p.kind == paramType {
		if _, ok := inf.args[p.name]; ok && inf.args[p.name] == nil {
			inf.args[p.name] = a
		}
		return
	}
	if p.kind == namedType {
		if a.kind == namedType && a.decl == p.decl {
			inf.unifyList(p.args, a.args)
		}
		return
	}
	a = inf.in.underlying(a)
	if a == nil || a.kind != p.kind {
		return
	}
	inf.unify(p.elem, a.elem)
	inf.unify(p.key, a.key)
	inf.unifyList(p.params, a.params)
	inf.unifyList(p.results, a.results)
	if len(p.fields) == len(a.fields) {
		for i := range p.fields {
			inf.unify(p.fields[i].typ, a.fields[i].typ)
		}
	}
}

func (inf *inference) unifyList(p, a []*Type) {
	if len(p) == len(a) {
		for i := range p {
			inf.unify(p[i], a[i])
		}
	}
}

// constraints infers from the type parameters' constraints: in
// [S ~[]E, E any], S's argument gives E's, and the other way around.
func (inf *inference) constraints(env *scope, tparams []Param) {
	for range tparams {
		for _, p := range tparams {
			core := coreTerm(p.Type)
			if core == nil {
				continue
			}
			if a := inf.args[p.Name]; a != nil {
				inf.unify(inf.in.resolve(inf.scope(env), core), a)
			} else if sc := inf.scope(env); inf.in.lookupType(sc, core) != nil {
				if t := inf.in.resolve(sc, core); !hasParam(t) {
					inf.args[p.Name] = t
				}
			}
		}
	}
}

// coreTerm returns the type of a constraint with a single type term, or
// nil.
func coreTerm(e Expr) Expr {
	switch x := e.(type) {
	case *Unary:
		if x.Op == token.TILDE {
			return x.X
		}
		return x // *T
	case *InterfaceType:
		if len(x.Embeds) == 1 {
			return coreTerm(x.Embeds[0])
		}
	case *ArrayType, *MapType, *FuncType, *StructType:
		return x
	}
	return nil
}

// scope returns a scope in env holding the type parameters, as the
// arguments known so far.
func (inf *inference) scope(env *scope) *scope {
	sc := newScope(env)
	for name, t := range inf.args {
		if t == nil {
			t = &Type{kind: paramType, name: name}
		}
		sc.defineType(name, t)
	}
	return sc
}

// hasParam reports whether t mentions a type parameter being inferred.
func hasParam(t *Type) bool {
	return mentions(t, func(t *Type) bool { return t.kind == paramType })
}

// mentions reports whether f holds for t or a type that it is written with.
func mentions(t *Type, f func(*Type) bool) bool {
	if t == nil {
		return false
	}
	if f(t) || mentions(t.elem, f) || mentions(t.key, f) {
		return true
	}
	for _, list := range [][]*Type{t.args, t.params, t.results} {
		for _, t := range list {
			if mentions(t, f) {
				return true
			}
		}
	}
	for _, fd := range t.fields {
		if mentions(fd.typ, f) {
			return true
		}
	}
	return false
}
