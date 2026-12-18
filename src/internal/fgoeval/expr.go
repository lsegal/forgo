// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"fmt"
	"go/constant"
	"go/token"
	"maps"
	"slices"
)

// This file evaluates expressions.

func (in *Interp) evalBool(sc *scope, e Expr) bool {
	cv, ok := in.eval(sc, e, nil).v.(constant.Value)
	if !ok || cv.Kind() != constant.Bool {
		in.fail(e, "condition is not a boolean constant")
	}
	return constant.BoolVal(cv)
}

func (in *Interp) evalInt(sc *scope, e Expr, ctx string) int64 {
	v := in.eval(sc, e, nil).v
	in.at = e.src()
	return ScalarInt(v, ctx)
}

// eval evaluates e. hint is the type of a composite literal that has none,
// if known. The result may share a variable's struct or array: whatever
// keeps it must copy it.
func (in *Interp) eval(sc *scope, e Expr, hint *Type) operand {
	in.at = e.src()
	switch x := e.(type) {
	case *Lit:
		return operand{v: x.Val, rune: x.Rune}

	case *Name, *Selector, *Index:
		v, _ := in.evalRef(sc, e, false)
		return v

	case *Unary:
		return in.unary(sc, x, hint)

	case *Binary:
		if x.Op == token.LAND || x.Op == token.LOR {
			b := in.evalBool(sc, x.X)
			if b == (x.Op == token.LAND) {
				b = in.evalBool(sc, x.Y)
			}
			return operand{v: constant.MakeBool(b)}
		}
		a := in.eval(sc, x.X, nil)
		a.v = copyValue(a.v)
		b := in.eval(sc, x.Y, nil)
		return in.binary(x, x.Op, a, b)

	case *Call:
		res := in.evalCall(sc, x)
		if len(res) != 1 {
			in.fail(x, "this call gives %d values where one is needed", len(res))
		}
		return res[0]

	case *TypeAssert:
		v, t, ok := in.assert(sc, x)
		switch {
		case ok:
			return asserted(v, t, in.kindOf(t))
		case isNil(v.v):
			in.fail(x, "type assertion failed in comptime evaluation: the value is nil, not %s", t)
		case in.kindOf(t) == interfaceType:
			in.fail(x, "type assertion failed in comptime evaluation: %s does not implement %s", v.v.(Iface).typ, t)
		}
		in.fail(x, "type assertion failed in comptime evaluation: the value is %s, not %s", v.v.(Iface).typ, t)

	case *Composite:
		return in.composite(sc, x, hint)

	case *SliceExpr:
		return in.slice(sc, x)

	case *FuncLit:
		f := &FuncVal{name: "function literal", fn: x.Type, body: x.Body, env: sc}
		return operand{v: f, t: in.funcSig(f)}

	case *Host:
		return operand{v: x.Eval(func(i int) Value {
			v := copyValue(in.eval(sc, x.Args[i], nil).v)
			in.at = x.src()
			return concrete(v)
		})}

	case *Bad:
		if x.What == BadMacro {
			in.at = x.src()
			panic(Error{Err: ErrReported})
		}
		in.fail(x, "%s are not supported in comptime functions", x.What)
	}
	in.fail(e, "a type cannot be used as a value in comptime functions")
	panic("unreachable")
}

// concrete returns the value in v if v is an interface value, or else v.
func concrete(v Value) Value {
	if i, ok := v.(Iface); ok {
		return i.V
	}
	return v
}

// constant returns the constant called name, if there is one.
func (in *Interp) constant(sc *scope, name string) (operand, bool) {
	if path, n, _ := SplitQualified(name); path == NodePackage {
		if c, ok := NodeConst(n); ok {
			return operand{v: c}, true
		}
	}
	if x, ok := in.consts[name]; ok && !sc.fold {
		return x, true
	}
	at := in.at
	if in.ConstDecl != nil {
		if d := in.ConstDecl(name); d != nil {
			x := in.packageConst(name, d)
			in.at = at
			in.keepConst(name, x)
			return x, true
		}
	}
	if in.Const == nil {
		return operand{}, false
	}
	cv, typ, ok := in.Const(name, sc.fold)
	in.at = at
	if !ok {
		return operand{}, false
	}
	x := operand{v: FromConstant(cv)}
	if typ != nil {
		x.t = in.resolve(newScope(nil), typ)
		x.v = in.assignable(operand{v: x.v}, x.t)
	}
	if !sc.fold {
		in.keepConst(name, x)
	}
	return x, true
}

func (in *Interp) keepConst(name string, x operand) {
	if in.consts == nil {
		in.consts = map[string]operand{}
	}
	in.consts[name] = x
}

// packageConst evaluates the constant called name, which d declares. Its
// value is the one the type checker will give it: one that a constant can
// have, read from the files of this package.
func (in *Interp) packageConst(name string, d *Const) operand {
	if in.pending[name] {
		Fail("forgo: constant %s depends on itself", name)
	}
	if in.pending == nil {
		in.pending = map[string]bool{}
	}
	in.pending[name] = true
	defer func(dir string, expansion *Expansion) {
		in.dir, in.Expansion = dir, expansion
		delete(in.pending, name)
	}(in.dir, in.Expansion)
	in.dir, in.Expansion = in.FileDir(d.src()), nil // it can't add declarations

	i := slices.Index(d.Names, name)
	if i < 0 || i >= len(d.Values) {
		in.fail(d, "missing init expr for constant %s", name)
	}
	sc := newScope(nil)
	sc.iota = constant.MakeInt64(int64(d.Iota))
	var t *Type
	if d.Type != nil {
		t = in.resolve(sc, d.Type)
	}
	x := in.eval(sc, d.Values[i], t)
	in.at = d.Values[i].src()
	cv, ok := ToConstant(Plain(x.v))
	if !ok {
		in.fail(d.Values[i], "the value of %s is not a constant", name)
	}
	x.v = FromConstant(cv)
	if t != nil {
		x.t, x.rune = t, false
	}
	if x.t != nil {
		x.v = in.assignable(operand{v: x.v}, x.t)
	}
	return x
}

// evalRef evaluates e and returns the variable it denotes, if any. With
// lhs, the variable is about to be set, so it need not have a value.
func (in *Interp) evalRef(sc *scope, e Expr, lhs bool) (operand, *Value) {
	in.at = e.src()
	switch x := e.(type) {
	case *Name:
		if v := sc.lookup(x.Name); v != nil {
			if v.cell == nil {
				in.fail(x, "type %s cannot be used as a value", x.Name)
			}
			return operand{v: *v.cell, t: v.typ, rune: v.rune}, v.cell
		}
		name := in.global(sc, x)
		if fn := in.function(name); fn != nil {
			return in.funcOperand(in.declared(fn)), nil
		}
		switch predeclared := predeclaredName(name); predeclared {
		case "true", "false":
			return operand{v: constant.MakeBool(predeclared == "true")}, nil
		case "nil":
			return operand{v: Nil{}}, nil
		case "iota":
			if sc.iota != nil {
				return operand{v: sc.iota}, nil
			}
		}
		if c, ok := in.constant(sc, name); ok {
			return c, nil
		}
		in.fail(x, "undefined: %s", x.Name)

	case *Selector:
		return in.selector(sc, x, lhs)

	case *Index:
		return in.index(sc, x)

	case *Unary:
		if x.Op == token.MUL {
			cell, t := in.deref(x, in.eval(sc, x.X, nil))
			return operand{v: *cell, t: t}, cell
		}
	}
	return in.eval(sc, e, nil), nil
}

// funcOperand returns f with its type, if it has one yet.
func (in *Interp) funcOperand(f *FuncVal) operand {
	if len(f.tparams) > 0 {
		return operand{v: f}
	}
	return operand{v: f, t: in.funcSig(f)}
}

func (in *Interp) index(sc *scope, x *Index) (operand, *Value) {
	base := in.eval(sc, x.X, nil)
	if f, ok := base.v.(*FuncVal); ok { // instantiation
		if len(x.Args) > len(f.tparams) {
			in.fail(x, "too many type arguments for %s", f.name)
		}
		args := map[string]*Type{}
		for i, a := range x.Args {
			args[f.tparams[i].Name] = in.resolve(sc, a)
		}
		rest := f.tparams[len(x.Args):]
		f = in.instantiate(f, args)
		f.tparams = rest
		return in.funcOperand(f), nil
	}
	if len(x.Args) != 1 {
		in.fail(x, "cannot index this value in comptime evaluation")
	}
	switch b := base.v.(type) {
	case constant.Value:
		if b.Kind() != constant.String {
			in.fail(x, "cannot index a scalar value in comptime evaluation")
		}
		s := constant.StringVal(b)
		i := in.evalInt(sc, x.Args[0], "index expression")
		if i < 0 || i >= int64(len(s)) {
			in.fail(x, "index %d out of range in comptime evaluation (length %d)", i, len(s))
		}
		return operand{v: constant.MakeInt64(int64(s[i])), t: typeByte}, nil
	case ObjectVal:
		k := ScalarString(in.eval(sc, x.Args[0], nil).v, "index expression")
		v, ok := b.Fields[k]
		if !ok {
			in.fail(x, "no key %q in comptime evaluation", k)
		}
		return operand{v: v}, nil
	}
	if v, _, isMap := in.mapElem(sc, x, base); isMap {
		return v, nil
	}
	cell, t := in.elem(sc, x, base)
	return operand{v: *cell, t: t}, cell
}

// mapElem returns the element of base that x denotes, and whether there is
// one, if base is a map.
func (in *Interp) mapElem(sc *scope, x *Index, base operand) (v operand, ok, isMap bool) {
	if obj, isObj := base.v.(ObjectVal); isObj {
		v.v, ok = obj.Fields[ScalarString(in.eval(sc, x.Args[0], nil).v, "index expression")]
		if !ok {
			v.v = Unset{}
		}
		return v, ok, true
	}
	u := in.underlying(base.t)
	if u == nil || u.kind != mapType {
		return operand{}, false, false
	}
	k := in.mapKey(sc, x.Args[0], u)
	if m, isMap := base.v.(*MapVal); isMap && m.Elems[k] != nil {
		return operand{v: *m.Elems[k], t: u.elem}, true, true
	}
	return operand{v: in.zero(u.elem), t: u.elem}, false, true
}

// commaOK evaluates e as the right side of v, ok = e. It reports whether e
// can be that.
func (in *Interp) commaOK(sc *scope, e Expr) (v operand, ok, valid bool) {
	switch x := e.(type) {
	case *TypeAssert:
		v, t, ok := in.assert(sc, x)
		if ok {
			return asserted(v, t, in.kindOf(t)), true, true
		}
		return operand{v: in.zero(t), t: t}, false, true
	case *Index:
		if len(x.Args) == 1 {
			return in.mapElem(sc, x, in.eval(sc, x.X, nil))
		}
	}
	return operand{}, false, false
}

// mapKey evaluates a key of map type m.
func (in *Interp) mapKey(sc *scope, e Expr, m *Type) string {
	x := in.eval(sc, e, m.key)
	if v, ok := x.v.(constant.Value); !ok || v.Kind() != constant.String {
		in.fail(e, "only maps with string keys are supported in comptime functions")
	}
	return constant.StringVal(x.v.(constant.Value))
}

// ---------------------------------------------------------------------------
// Fields and methods

// A member is a field or method found in a type.
type member struct {
	path  []int // fields to follow from the type
	fn    *Func // a method of recv, nil for the field at the end of path
	recv  *Type // the type that has the method
	ptr   bool  // fn has a pointer receiver
	iface bool  // a method of the interface at the end of path
}

// member finds field or method name of t, at the least depth of embedding.
// It returns nil if there are several at that depth.
func (in *Interp) member(t *Type, name string) *member {
	type level struct {
		t        *Type
		path     []int
		multiple bool // t is embedded several times at this depth
	}
	if u := in.underlying(t); u != nil && u.kind == pointerType {
		t = u.elem
	}
	seen := map[*Type]bool{}
	for list := []level{{t: t}}; len(list) > 0; {
		var next []level
		var found *member
		ambiguous := false
		add := func(l level, m *member) {
			ambiguous = ambiguous || found != nil || l.multiple
			found = m
		}
		for _, l := range list {
			if l.t == nil || seen[l.t] {
				continue
			}
			seen[l.t] = true
			if l.t.kind == namedType && in.Method != nil && in.typeDecl(l.t.name) == l.t.decl {
				if fn := in.Method(l.t.name, name); fn != nil {
					_, _, ptr := splitRecv(fn.Recv.Type)
					add(l, &member{path: l.path, fn: fn, recv: l.t, ptr: ptr})
					continue
				}
			}
			u := in.underlying(l.t)
			if u.kind == interfaceType && u.methods[name] != nil {
				add(l, &member{path: l.path, iface: true, recv: l.t})
				continue
			}
			for i, f := range u.fields {
				path := append(l.path[:len(l.path):len(l.path)], i)
				if f.name == name {
					add(l, &member{path: path})
					continue
				}
				if f.embedded {
					ft := f.typ
					if ft.kind == pointerType {
						ft = ft.elem
					}
					if i := slices.IndexFunc(next, func(l level) bool { return l.t == ft }); i >= 0 {
						next[i].multiple = true
						continue
					}
					next = append(next, level{ft, path, l.multiple})
				}
			}
		}
		if ambiguous {
			return nil
		}
		if found != nil {
			return found
		}
		list = next
	}
	return nil
}

// walk follows path from x, held in cell if not nil, through embedded
// structs and pointers.
func (in *Interp) walk(at Expr, x operand, cell *Value, path []int) (operand, *Value) {
	for _, i := range path {
		if in.kindOf(x.t) == pointerType {
			c, t := in.deref(at, x)
			x = operand{v: *c, t: t}
		}
		s, ok := x.v.(*StructVal)
		if !ok {
			in.fail(at, "cannot select a field of this value in comptime evaluation")
		}
		cell = &s.Fields[i]
		x = operand{v: *cell, t: in.underlying(x.t).fields[i].typ}
	}
	return x, cell
}

func (in *Interp) selector(sc *scope, x *Selector, lhs bool) (operand, *Value) {
	if name := in.global(sc, x); name != "" { // pkg.Sel
		if fn := in.function(name); fn != nil {
			return in.funcOperand(in.declared(fn)), nil
		}
		if c, ok := in.constant(sc, name); ok {
			return c, nil
		}
		in.fail(x, "%s.%s cannot be used at compile time", x.X.(*Name).Name, x.Sel)
	}
	if t := in.lookupType(sc, x.X); t != nil {
		return in.methodExpr(x, t), nil
	}
	base, cell := in.evalRef(sc, x.X, false)
	in.at = x.src()
	switch base.v.(type) {
	case NodeVal, TypeVal:
		return operand{v: nodeMethod{base.v, x.Sel}}, nil
	}
	if obj, ok := base.v.(ObjectVal); ok {
		v, ok := obj.Fields[x.Sel]
		if !ok {
			in.fail(x, "no field %q in comptime evaluation", x.Sel)
		}
		return operand{v: v}, nil
	}
	m := in.member(base.t, x.Sel)
	if m == nil {
		in.fail(x, "no field or method %q in comptime evaluation", x.Sel)
	}
	if m.fn != nil || m.iface {
		base, cell = in.walk(x, base, cell, m.path)
		return in.funcOperand(in.method(x, x.Sel, m, base, cell)), nil
	}
	v, cell := in.walk(x, base, cell, m.path)
	if _, unset := v.v.(Unset); unset && !lhs {
		in.fail(x, "no value for field %q in comptime evaluation", x.Sel)
	}
	return v, cell
}

// method returns method m bound to x, which has it directly and is held in
// cell if not nil.
func (in *Interp) method(at Expr, name string, m *member, x operand, cell *Value) *FuncVal {
	if m.iface {
		i, ok := x.v.(Iface)
		if !ok {
			in.fail(at, "nil pointer dereference in comptime evaluation")
		}
		x = operand{v: i.V, t: i.typ}
		m = in.member(x.t, name)
		if m == nil {
			in.fail(at, "no method %q in comptime evaluation", name)
		}
		cell = nil
		x, cell = in.walk(at, x, cell, m.path)
		return in.method(at, name, m, x, cell)
	}
	f := in.methodFunc(at, m)
	isPtr := in.kindOf(x.t) == pointerType
	switch {
	case m.ptr && !isPtr:
		if cell == nil {
			cell = new(Value)
			*cell = copyValue(x.v)
		}
		x = operand{v: Pointer{cell}, t: pointerTo(x.t)}
	case !m.ptr && isPtr:
		c, t := in.deref(at, x)
		x = operand{v: *c, t: t}
	}
	f.recv = m.fn.Recv.Name
	f.recvVal = copyValue(x.v)
	f.recvType = x.t
	return f
}

// methodFunc returns method m without a receiver.
func (in *Interp) methodFunc(at Expr, m *member) *FuncVal {
	if !m.fn.Comptime {
		in.fail(at, "%s.%s is not a //fgo:comptime method and cannot be called at compile time", m.recv.name, m.fn.Name)
	}
	return in.unboundMethod(m)
}

func (in *Interp) unboundMethod(m *member) *FuncVal {
	f := *in.declared(m.fn)
	f.decl = nil
	if _, names, _ := splitRecv(m.fn.Recv.Type); len(names) > 0 {
		f.sig = nil
		f.env = newScope(nil)
		for i, n := range names {
			if i < len(m.recv.args) {
				f.env.defineType(n, m.recv.args[i])
			}
		}
	}
	return &f
}

// methodExpr evaluates T.m, a function whose first parameter is the
// receiver.
func (in *Interp) methodExpr(x *Selector, t *Type) operand {
	m := in.member(t, x.Sel)
	if m == nil || m.fn == nil || len(m.path) > 0 {
		in.fail(x, "no method %q declared for type %s in comptime evaluation", x.Sel, t)
	}
	f := in.methodFunc(x, m)
	recv := *m.fn.Recv
	if in.kindOf(t) != pointerType || m.ptr {
		ft := *f.fn
		ft.Params = append([]Param{recv}, ft.Params...)
		f.fn, f.sig = &ft, nil
		return in.funcOperand(f)
	}
	in.fail(x, "method expressions through a pointer to a value receiver are not supported in comptime functions")
	panic("unreachable")
}

// ---------------------------------------------------------------------------
// Type assertions

// assert evaluates x's operand and type, and reports whether the operand
// has that type.
func (in *Interp) assert(sc *scope, x *TypeAssert) (v operand, t *Type, ok bool) {
	v = nodeValue(in.eval(sc, x.X, nil))
	in.needInterface(x.X, v)
	t = in.resolve(sc, x.Type)
	return v, t, !isNil(v.v) && in.hasType(x, v.v.(Iface).typ, t)
}

// asserted returns interface value v, which has type t, as a t.
func asserted(v operand, t *Type, kind typeKind) operand {
	if kind == interfaceType {
		return operand{v: v.v, t: t}
	}
	return operand{v: v.v.(Iface).V, t: t}
}

// needInterface fails if v, the value of e, is not nil or an Iface.
func (in *Interp) needInterface(e Expr, v operand) {
	if _, ok := v.v.(Iface); !ok && !(isNil(v.v) && in.kindOf(v.t) == interfaceType) {
		in.fail(e, "this is not a value of a known interface type in comptime evaluation")
	}
}

// hasType reports whether a value whose dynamic type is dyn has type t, in
// a type assertion or case at node at.
func (in *Interp) hasType(at Expr, dyn, t *Type) bool {
	in.at = at.src()
	if dyn == nil {
		in.fail(at, "the dynamic type of this value is not known in comptime evaluation")
	}
	unknown := mentions(t, func(t *Type) bool { return t.kind == opaqueType && t.name == "?" })
	switch kind := in.kindOf(t); {
	case kind == interfaceType:
		return in.implements(at, dyn, t)
	case identical(dyn, t) && !unknown:
		return true
	case kind == opaqueType || unknown:
		// It may be an interface.
		in.fail(at, "type %s is not known in comptime evaluation", t)
	}
	return false
}

// implements reports whether t, which is not an interface, implements
// iface.
func (in *Interp) implements(at Expr, t, iface *Type) bool {
	u := in.underlying(iface)
	unknown := u.partial
	for _, name := range slices.Sorted(maps.Keys(u.methods)) {
		m := in.methodOf(t, name)
		switch {
		case m == nil:
			if !in.embedsOpaque(t, map[*Type]bool{}) {
				return false
			}
			unknown = true
		case m.iface:
			if !identical(in.underlying(m.recv).methods[name](), u.methods[name]()) {
				return false
			}
		case !m.fn.Comptime && m.fn.Body == nil:
			unknown = true // another package's, without its signature
		case !identical(in.funcSig(in.unboundMethod(m)), u.methods[name]()):
			return false
		}
	}
	if unknown {
		in.fail(at, "whether %s implements %s is not known in comptime evaluation", t, iface)
	}
	return true
}

// methodOf returns the method called name in t's method set, or nil.
func (in *Interp) methodOf(t *Type, name string) *member {
	ptr := t.kind == pointerType
	if ptr {
		t = t.elem
	}
	if k := in.kindOf(t); k == pointerType || ptr && k == interfaceType {
		return nil
	}
	m := in.member(t, name)
	if m == nil || m.fn == nil && !m.iface {
		return nil
	}
	for _, i := range m.path {
		t = in.underlying(t).fields[i].typ
		if t.kind == pointerType {
			t, ptr = t.elem, true
		}
	}
	if m.ptr && !ptr {
		return nil
	}
	return m
}

// embedsOpaque reports whether t may have methods the interpreter does not
// know, because it is or embeds an opaque type.
func (in *Interp) embedsOpaque(t *Type, seen map[*Type]bool) bool {
	if t.kind == pointerType {
		t = t.elem
	}
	if t.kind == opaqueType || seen[t] {
		return t.kind == opaqueType
	}
	seen[t] = true
	u := in.underlying(t)
	if u.partial {
		return true
	}
	for _, f := range u.fields {
		if f.embedded && in.embedsOpaque(f.typ, seen) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Operators

func (in *Interp) unary(sc *scope, x *Unary, hint *Type) operand {
	switch x.Op {
	case token.AND:
		if c, ok := x.X.(*Composite); ok {
			if u := in.underlying(hint); u != nil && u.kind == pointerType {
				hint = u.elem
			}
			v := in.eval(sc, c, hint)
			cell := new(Value)
			*cell = v.v
			return operand{v: Pointer{cell}, t: pointerTo(v.t)}
		}
		v, cell := in.evalRef(sc, x.X, true)
		if cell == nil {
			in.fail(x, "cannot take the address of this value in comptime functions")
		}
		return operand{v: Pointer{cell}, t: pointerTo(v.t)}

	case token.MUL:
		v, _ := in.evalRef(sc, x, false)
		return v
	}

	v := in.eval(sc, x.X, nil)
	in.at = x.src()
	c := Scalar(v.v, "unary operand")
	t := in.basicName(v.t)
	switch k := c.Kind(); {
	case x.Op == token.NOT && k == constant.Bool:
		v.v = constant.MakeBool(!constant.BoolVal(c))
		return v
	case x.Op == token.ADD && isNumeric(k):
		return v
	case x.Op == token.SUB && isNumeric(k), x.Op == token.XOR && k == constant.Int:
		v.v = Convert(constant.UnaryOp(x.Op, c, 0), t)
		return v
	}
	in.fail(x, "unsupported unary operator in comptime function")
	panic("unreachable")
}

func isNumeric(k constant.Kind) bool {
	return k == constant.Int || k == constant.Float || k == constant.Complex
}

// binary evaluates x op y, for an operator other than && and ||.
func (in *Interp) binary(at Expr, op token.Token, x, y operand) operand {
	in.at = at.src()
	if op == token.EQL || op == token.NEQ {
		return operand{v: constant.MakeBool(in.equal(at, x, y) == (op == token.EQL))}
	}
	a, b := Scalar(x.v, "operand"), Scalar(y.v, "operand")
	if op == token.SHL || op == token.SHR {
		if !isInt(a) || !isInt(b) {
			in.fail(at, "invalid shift in comptime evaluation")
		}
		x.v = BinaryOp(a, op, b, in.basicName(x.t))
		return x
	}
	a, b, t := in.match(at, x, y)
	compare := op == token.LSS || op == token.LEQ || op == token.GTR || op == token.GEQ
	ok := isNumeric(a.Kind())
	switch {
	case a.Kind() == constant.String:
		ok = compare || op == token.ADD
	case op == token.REM || op == token.AND || op == token.OR || op == token.XOR || op == token.AND_NOT:
		ok = isInt(a) && isInt(b)
		if ok {
			a, b = constant.ToInt(a), constant.ToInt(b)
		}
	}
	if !ok {
		in.fail(at, "invalid operands of %s in comptime evaluation", op)
	}
	if compare {
		return operand{v: constant.MakeBool(constant.Compare(a, op, b))}
	}
	return operand{v: BinaryOp(a, op, b, in.basicName(t)), t: t, rune: x.rune || y.rune}
}

func isInt(v constant.Value) bool {
	return isNumeric(v.Kind()) && constant.ToInt(v).Kind() == constant.Int
}

// match returns scalars x and y converted to the type of their operation,
// and that type.
func (in *Interp) match(at Expr, x, y operand) (a, b constant.Value, t *Type) {
	a, b = Scalar(x.v, "operand"), Scalar(y.v, "operand")
	t = x.t
	if t == nil {
		t = y.t
	}
	if a.Kind() != b.Kind() && !(isNumeric(a.Kind()) && isNumeric(b.Kind())) {
		in.fail(at, "mismatched operands in comptime evaluation")
	}
	if n := in.basicName(t); n != "string" {
		a, b = Convert(a, n), Convert(b, n)
	}
	return a, b, t
}

// equal reports whether x == y.
func (in *Interp) equal(at Expr, x, y operand) bool {
	// A value compared with an interface is converted to it.
	xi, yi := in.kindOf(x.t) == interfaceType, in.kindOf(y.t) == interfaceType
	if xi != yi {
		if xi {
			y = operand{v: in.assignable(y, x.t), t: x.t}
		} else {
			x = operand{v: in.assignable(x, y.t), t: y.t}
		}
	}
	if isNil(x.v) || isNil(y.v) {
		return isNil(x.v) && isNil(y.v)
	}
	var elem *Type
	u := in.underlying(x.t)
	if u != nil {
		elem = u.elem
	}
	switch a := x.v.(type) {
	case constant.Value:
		if _, ok := y.v.(constant.Value); !ok {
			break
		}
		a, b, _ := in.match(at, x, y)
		return constant.Compare(a, token.EQL, b)
	case Pointer:
		if b, ok := y.v.(Pointer); ok {
			return a == b
		}
	case Iface:
		if b, ok := y.v.(Iface); ok {
			return identical(a.typ, b.typ) && in.equal(at, operand{v: a.V, t: a.typ}, operand{v: b.V, t: b.typ})
		}
	case *StructVal:
		if b, ok := y.v.(*StructVal); ok && len(a.Fields) == len(b.Fields) {
			for i, f := range a.typ.fields {
				if f.name != "_" && !in.equal(at, operand{v: a.Fields[i], t: f.typ}, operand{v: b.Fields[i], t: f.typ}) {
					return false
				}
			}
			return true
		}
	case *FixedVal:
		if b, ok := y.v.(*FixedVal); ok && len(a.Elems) == len(b.Elems) {
			for i := range a.Elems {
				if !in.equal(at, operand{v: a.Elems[i], t: elem}, operand{v: b.Elems[i], t: elem}) {
					return false
				}
			}
			return true
		}
	}
	in.fail(at, "cannot compare these values in comptime evaluation")
	panic("unreachable")
}

// slice evaluates s[i:j] (or s[i:j:k]) of a string, slice or array.
func (in *Interp) slice(sc *scope, x *SliceExpr) operand {
	base := in.eval(sc, x.X, nil)
	idx := [3]int64{0, -1, -1}
	for i, e := range []Expr{x.Lo, x.Hi, x.Full} {
		if e != nil {
			if idx[i] = in.evalInt(sc, e, "slice index"); idx[i] < 0 {
				in.fail(e, "negative slice index in comptime evaluation")
			}
		}
	}
	in.at = x.src()
	lo, hi, max := idx[0], idx[1], idx[2]
	if in.kindOf(base.t) == pointerType { // to an array
		cell, t := in.deref(x, base)
		base = operand{v: *cell, t: t}
	}
	var elems []Value
	switch b := base.v.(type) {
	case constant.Value:
		if b.Kind() != constant.String {
			in.fail(x, "cannot slice a non-string scalar in comptime evaluation")
		}
		s := constant.StringVal(b)
		if hi < 0 {
			hi = int64(len(s))
		}
		if hi < lo || hi > int64(len(s)) {
			in.fail(x, "slice bounds [%d:%d] out of range in comptime evaluation (length %d)", lo, hi, len(s))
		}
		base.v = constant.MakeString(s[lo:hi])
		return base
	case ArrayVal:
		elems = b.Elems
	case *FixedVal:
		elems = b.Elems
		base.t = &Type{kind: sliceType, elem: in.underlying(base.t).elem}
	default:
		in.fail(x, "cannot slice this value in comptime evaluation")
	}
	n := int64(cap(elems))
	if hi < 0 {
		hi = int64(len(elems))
	}
	if max < 0 {
		max = n
	}
	if hi < lo || max < hi || max > n {
		in.fail(x, "slice bounds [%d:%d:%d] out of range in comptime evaluation (capacity %d)", lo, hi, max, n)
	}
	// Elements past the length have no value yet if append made them.
	if u := in.underlying(base.t); u != nil {
		for i, v := range elems[:hi] {
			if v == nil {
				elems[:hi][i] = in.zero(u.elem)
			}
		}
	}
	base.v = ArrayVal{elems[lo:hi:max]}
	return base
}

// ---------------------------------------------------------------------------
// Composite literals

func (in *Interp) composite(sc *scope, x *Composite, hint *Type) operand {
	t := hint
	if x.Type != nil {
		t = in.resolve(sc, x.Type)
	}
	u := in.underlying(t)
	in.at = x.src()
	if u == nil {
		in.fail(x, "the type of this composite literal is not known in comptime evaluation")
	}
	if x.Type == nil && u.kind == pointerType { // {...} for &T{...}
		v := in.composite(sc, x, u.elem)
		cell := new(Value)
		*cell = v.v
		return operand{v: Pointer{cell}, t: t}
	}
	elem := func(e Expr, t *Type) Value { return in.assignable(in.eval(sc, e, t), t) }

	switch u.kind {
	case structType:
		s := in.zero(u).(*StructVal)
		for i, e := range x.Elems {
			if e.Key != nil {
				i = -1
				if n, ok := e.Key.(*Name); ok {
					for j, f := range u.fields {
						if f.name == Unqualified(n.Name) {
							i = j
						}
					}
				}
			}
			if i < 0 || i >= len(u.fields) {
				in.fail(e.Value, "no such field in %s", t)
			}
			s.Fields[i] = elem(e.Value, u.fields[i].typ)
		}
		return operand{v: s, t: t}

	case sliceType, arrayType:
		elems := make([]Value, 0, len(x.Elems))
		i := int64(0)
		for _, e := range x.Elems {
			if e.Key != nil {
				if i = in.evalInt(sc, e.Key, "index"); i < 0 || i >= maxElems {
					in.fail(e.Key, "invalid index in composite literal")
				}
			}
			for int64(len(elems)) <= i {
				elems = append(elems, nil)
			}
			elems[i] = elem(e.Value, u.elem)
			i++
		}
		if u.kind == arrayType {
			if u.len < 0 { // [...]T
				u = &Type{kind: arrayType, len: int64(len(elems)), elem: u.elem}
				t = u
			}
			if int64(len(elems)) > u.len {
				in.fail(x, "too many elements in array literal")
			}
			for int64(len(elems)) < u.len {
				elems = append(elems, nil)
			}
		}
		for i := range elems {
			if elems[i] == nil {
				elems[i] = in.zero(u.elem)
			}
		}
		elems = elems[:len(elems):len(elems)]
		if u.kind == arrayType {
			return operand{v: &FixedVal{elems}, t: t}
		}
		return operand{v: ArrayVal{elems}, t: t}

	case mapType:
		m := &MapVal{Elems: map[string]*Value{}}
		for _, e := range x.Elems {
			if e.Key == nil {
				in.fail(e.Value, "missing key in map literal")
			}
			k := in.mapKey(sc, e.Key, u)
			m.set(k, elem(e.Value, u.elem))
		}
		return operand{v: m, t: t}

	case opaqueType:
		return operand{v: in.opaqueLit(sc, x), t: t}
	}
	in.fail(x, "invalid composite literal type %s", t)
	panic("unreachable")
}

// opaqueLit evaluates a literal of a type the interpreter does not know:
// one with keys makes an ObjectVal, one without an ArrayVal.
func (in *Interp) opaqueLit(sc *scope, x *Composite) Value {
	if len(x.Elems) == 0 {
		return ObjectVal{Fields: map[string]Value{}}
	}
	if x.Elems[0].Key == nil {
		a := ArrayVal{}
		for _, e := range x.Elems {
			a.Elems = append(a.Elems, Plain(in.eval(sc, e.Value, nil).v))
		}
		return a
	}
	obj := ObjectVal{Fields: map[string]Value{}}
	for _, e := range x.Elems {
		n, ok := e.Key.(*Name)
		if !ok {
			in.fail(x, "unsupported composite literal in comptime functions")
		}
		name := Unqualified(n.Name)
		obj.Keys = append(obj.Keys, name)
		obj.Fields[name] = Plain(in.eval(sc, e.Value, nil).v)
	}
	return obj
}

// ---------------------------------------------------------------------------
// Calls

func (in *Interp) evalCall(sc *scope, x *Call) []operand {
	in.at = x.src()
	fun := x.Fun
	var targs []Expr
	if ix, ok := fun.(*Index); ok {
		fun, targs = ix.X, ix.Args
	}
	global := in.global(sc, fun)
	if path, name, ok := SplitQualified(global); ok {
		if path == NodePackage && nodeTypes[global] == nil {
			return in.nodeFunc(sc, x, name)
		}
		if pkg := NativePackage(path); pkg != "" && HasNative(pkg, name) {
			return []operand{in.native(sc, x, pkg, name, targs)}
		}
	}
	if t := in.lookupType(sc, x.Fun); t != nil {
		if len(x.Args) != 1 {
			in.fail(x, "a conversion takes one argument")
		}
		v := in.eval(sc, x.Args[0], nil)
		in.at = x.src()
		return []operand{in.convert(x, v, t)}
	}
	if global != "" && in.function(global) == nil {
		name := global
		switch fun := fun.(type) {
		case *Name:
			if v, ok := in.builtin(sc, predeclaredName(global), x); ok {
				return []operand{v}
			}
			name = fun.Name
		case *Selector:
			name = fun.X.(*Name).Name + "." + fun.Sel
		}
		in.fail(x, "%s is not a //fgo:comptime function and cannot be called at compile time", name)
	}
	f := in.eval(sc, x.Fun, nil)
	in.at = x.src()
	if m, ok := f.v.(nodeMethod); ok {
		return in.callNodeMethod(sc, x, m)
	}
	fv, ok := f.v.(*FuncVal)
	if !ok {
		if isNil(f.v) {
			in.fail(x, "call of a nil function in comptime evaluation")
		}
		in.fail(x, "cannot call this value in comptime evaluation")
	}
	return in.callValue(sc, x, fv)
}

// native calls one of the library functions evaluated natively.
func (in *Interp) native(sc *scope, x *Call, pkg, fn string, targs []Expr) operand {
	args := make([]Value, len(x.Args))
	if x.Dots {
		in.fail(x, "calls of %s.%s with ... are not supported in comptime functions", pkg, fn)
	}
	for i, a := range x.Args {
		v := in.eval(sc, a, nil)
		in.at = a.src()
		if f := in.stringer(a, v); f != nil && pkg == "fmt" {
			args[i] = f
		} else {
			args[i] = Plain(v.v)
		}
	}
	in.at = x.src()
	v, ok := in.Inputs.NativeCall(in.dirFor(x.src()), pkg, fn, args)
	for _, a := range args {
		if f, ok := a.(*stringerArg); ok && f.err != nil {
			panic(f.err)
		}
	}
	if !ok {
		in.fail(x, "%s.%s cannot be called at compile time", pkg, fn)
	}
	var t *Type
	if len(targs) == 1 { // json.Unmarshal[T]
		t = in.resolve(sc, targs[0])
		if path, bad, what := in.mismatch(v, t); bad != nil {
			if path != "" {
				path += " of type "
			}
			in.fail(x, "json.Unmarshal: cannot decode JSON %s into %s%s", what, path, bad)
		}
		return operand{v: in.decoded(v, t), t: t}
	}
	if cv, ok := v.(constant.Value); ok {
		t = universe[DefaultType(cv)]
	}
	return operand{v: v, t: t}
}

// stringer returns a fmt.Formatter for x if it has an Error or String
// method, which the fmt package uses.
func (in *Interp) stringer(at Expr, x operand) *stringerArg {
	if i, ok := x.v.(Iface); ok {
		x = operand{v: i.V, t: i.typ}
	}
	for _, name := range []string{"Error", "String"} {
		m := in.member(x.t, name)
		if m == nil || m.fn == nil || m.ptr && in.kindOf(x.t) != pointerType {
			continue
		}
		if m.fn.Comptime && (len(m.fn.Type.Params) != 0 || len(m.fn.Type.Results) != 1) {
			continue
		}
		return &stringerArg{
			v: x.v,
			str: func() string {
				recv, cell := in.walk(at, x, nil, m.path)
				res := in.call(at, in.method(at, name, m, recv, cell), nil)
				return ScalarString(res[0].v, name)
			},
		}
	}
	return nil
}

// stringerArg formats as a value with a String method does.
type stringerArg struct {
	v   Value
	str func() string
	err any // a failure, which the fmt package must not recover
}

func (a *stringerArg) Format(s fmt.State, verb rune) {
	defer func() {
		if r := recover(); r != nil {
			a.err = r
		}
	}()
	var v any
	switch verb {
	case 'v', 's', 'x', 'X', 'q':
		if !s.Flag('#') || verb != 'v' {
			v = a.str()
			break
		}
		fallthrough
	default:
		v = Native(Scalar(Plain(a.v), "fmt.Sprintf"))
	}
	fmt.Fprintf(s, fmt.FormatString(s, verb), v)
}

// convert converts x to t.
func (in *Interp) convert(at Expr, x operand, t *Type) operand {
	u := in.underlying(t)
	var elem string
	if xu := in.underlying(x.t); xu != nil && xu.kind == sliceType {
		elem = in.basicName(xu.elem)
	}
	switch {
	case u.kind == basicType:
		if a, ok := x.v.(ArrayVal); ok && u.name == "string" {
			var b []byte
			for _, e := range a.Elems {
				c, _ := constant.Int64Val(Scalar(e, "string conversion"))
				switch elem {
				case "uint8":
					b = append(b, byte(c))
				case "int32":
					b = append(b, string(rune(c))...)
				default:
					in.fail(at, "invalid conversion to string in comptime evaluation")
				}
			}
			return operand{v: constant.MakeString(string(b)), t: t}
		}
		v := Convert(Scalar(x.v, u.name+" conversion"), u.name)
		return operand{v: v, t: t}

	case u.kind == sliceType:
		s, ok := x.v.(constant.Value)
		if !ok || s.Kind() != constant.String {
			break
		}
		elems := []Value{}
		switch str := constant.StringVal(s); in.basicName(u.elem) {
		case "uint8":
			for i := range len(str) {
				elems = append(elems, constant.MakeInt64(int64(str[i])))
			}
		case "int32":
			for _, r := range str {
				elems = append(elems, constant.MakeInt64(int64(r)))
			}
		default:
			in.fail(at, "invalid conversion of a string in comptime evaluation")
		}
		return operand{v: ArrayVal{elems}, t: t}
	}
	v := in.assignable(x, t)
	if s, ok := v.(*StructVal); ok && u.kind == structType && len(s.Fields) == len(u.fields) {
		s.typ = u
	}
	return operand{v: v, t: t}
}

// builtin evaluates a call of a predeclared function, reporting whether
// name is one it knows.
func (in *Interp) builtin(sc *scope, name string, x *Call) (operand, bool) {
	intOp := func(n int) (operand, bool) {
		return operand{v: constant.MakeInt64(int64(n)), t: universe["int"]}, true
	}
	switch name {
	case "len", "cap":
		if len(x.Args) != 1 {
			in.fail(x, "%s takes one argument", name)
		}
		a := in.eval(sc, x.Args[0], nil)
		if in.kindOf(a.t) == pointerType { // to an array
			cell, t := in.deref(x, a)
			a = operand{v: *cell, t: t}
		}
		switch v := a.v.(type) {
		case constant.Value:
			if v.Kind() == constant.String && name == "len" {
				return intOp(len(constant.StringVal(v)))
			}
		case ArrayVal:
			if name == "cap" {
				return intOp(cap(v.Elems))
			}
			return intOp(len(v.Elems))
		case *FixedVal:
			return intOp(len(v.Elems))
		case *MapVal:
			return intOp(len(v.Keys))
		case ObjectVal:
			return intOp(len(v.Fields))
		case Nil:
			if in.kindOf(a.t) == mapType {
				return intOp(0)
			}
		}
		in.fail(x, "invalid argument to %s in comptime evaluation", name)

	case "append":
		if len(x.Args) == 0 {
			in.fail(x, "append needs a slice")
		}
		s := in.eval(sc, x.Args[0], nil)
		a, ok := s.v.(ArrayVal)
		if !ok {
			in.fail(x, "first argument to append must be a slice")
		}
		var elem *Type
		if u := in.underlying(s.t); u != nil {
			elem = u.elem
		}
		if !x.Dots {
			vals := make([]Value, 0, len(x.Args)-1)
			for _, e := range x.Args[1:] {
				vals = append(vals, in.assignable(in.eval(sc, e, elem), elem))
			}
			s.v = ArrayVal{append(a.Elems, vals...)}
			return s, true
		}
		if len(x.Args) != 2 {
			in.fail(x, "append with ... takes two arguments")
		}
		switch v := in.eval(sc, x.Args[1], nil).v.(type) {
		case ArrayVal:
			s.v = ArrayVal{append(a.Elems, copyValues(v.Elems)...)}
			return s, true
		case Nil:
			return s, true
		case constant.Value:
			if v.Kind() == constant.String {
				for _, c := range []byte(constant.StringVal(v)) {
					a.Elems = append(a.Elems, constant.MakeInt64(int64(c)))
				}
				s.v = a
				return s, true
			}
		}
		in.fail(x, "cannot append this value in comptime evaluation")

	case "make":
		if len(x.Args) == 0 {
			in.fail(x, "make needs a type")
		}
		t := in.resolve(sc, x.Args[0])
		u := in.underlying(t)
		var size [2]int64
		for i, e := range x.Args[1:] {
			if i < len(size) {
				size[i] = in.evalInt(sc, e, "make")
			}
		}
		in.at = x.src()
		n, c := size[0], size[1]
		if len(x.Args) < 3 {
			c = n
		}
		switch {
		case u.kind == mapType:
			return operand{v: &MapVal{Elems: map[string]*Value{}}, t: t}, true
		case u.kind != sliceType || len(x.Args) < 2:
			in.fail(x, "make needs a map type, or a slice type and a length, in comptime evaluation")
		case n < 0 || c < n || c > maxElems:
			in.fail(x, "invalid make length or capacity in comptime evaluation")
		}
		elems := make([]Value, n, c)
		for i := range elems {
			elems[i] = in.zero(u.elem)
		}
		return operand{v: ArrayVal{elems}, t: t}, true

	case "new":
		if len(x.Args) != 1 {
			in.fail(x, "new takes one argument")
		}
		cell := new(Value)
		t := in.lookupType(sc, x.Args[0])
		if t != nil {
			*cell = in.zero(t)
		} else {
			v := in.eval(sc, x.Args[0], nil)
			t = defaultType(v)
			*cell = in.assignable(v, t)
		}
		return operand{v: Pointer{cell}, t: pointerTo(t)}, true
	}
	return operand{}, false
}
