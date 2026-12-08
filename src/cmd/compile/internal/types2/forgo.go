// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file implements forgo's //fgo:comptime const folding. It is called
// from exactly one place in decl.go (constDecl) and otherwise stays out of
// the way of the rest of the type checker: no Checker struct field is used
// (a side table keyed by *Checker holds the interpreter instead), so this
// feature can be added, changed, or removed without touching check.go.
package types2

import (
	"cmd/compile/internal/forgo"
	"cmd/compile/internal/syntax"
	"errors"
	"go/constant"
	"internal/fgoeval"
	. "internal/types/errors"
	"strconv"
)

var forgoInterpByChecker = map[*Checker]*forgo.Interp{}

// forgoInterpreter returns the (lazily built) interpreter used to evaluate
// //fgo:comptime function calls appearing in constant declarations.
func forgoInterpreter(check *Checker) *forgo.Interp {
	if in, ok := forgoInterpByChecker[check]; ok {
		return in
	}
	in := &forgo.Interp{Import: check.forgoImported, Const: check.forgoConst, LocalType: check.forgoLocalType}
	in.DeclareLibrary(&forgo.Imported)
	if m := check.conf.ForgoMacros; m != nil {
		in.Prepare = m.Prepare
	}
	for _, file := range check.files {
		for _, d := range file.DeclList {
			switch d := d.(type) {
			case *syntax.FuncDecl:
				fp, ok := d.Pragma.(syntax.ForgoPragma)
				in.DeclareFunc(d, ok && fp.ForgoComptime())
			case *syntax.TypeDecl:
				in.DeclareType(d)
			}
		}
	}
	forgoInterpByChecker[check] = in
	return in
}

// forgoEvalConstCall tries to evaluate init as a compile-time expression:
// a call to a //fgo:comptime function or method declared in this package
// (e.g. `f(...)` or `T{}.m(...)`), a call to one of forgo's native compile-time helpers (a
// package-qualified call, e.g. `embed.ReadFile(...)`, optionally
// generic-instantiated like `json.Unmarshal[Config](...)`), or a chain of
// field selection/indexing on top of one of those (e.g.
// `json.Unmarshal[Config](s).Name`). It reports whether it handled init at
// all; x is only updated to a constant operand on success.
func forgoEvalConstCall(check *Checker, x *operand, init syntax.Expr) bool {
	if m := check.conf.ForgoMacros; m != nil {
		init = m.Expanded(init) // see forgo_typed.go
	}
	if !forgoIsComptimeCall(check, init) {
		return false
	}
	in := forgoInterpreter(check)

	if cv, ok := forgoConstCache[init]; ok {
		x.mode_ = constant_
		x.val = cv
		return true
	}
	v, err := in.EvalExprValue(init)
	if err != nil {
		if errors.Is(err, fgoeval.ErrReported) {
			x.mode_ = invalid
			return true
		}
		at := forgo.ErrorNode(err, init)
		e := check.newError(InvalidConstInit)
		e.addf(at, "compile-time evaluation failed: %s", err)
		if at.Pos() != init.Pos() {
			e.addf(init, "evaluating this constant initializer")
		}
		e.report()
		x.mode_ = invalid
		return true
	}
	// v is either a scalar or a struct/map/slice composite (see
	// forgo.ToConstant); either way it folds into a real go/constant.Value
	// -- x.typ is already whatever check.expr inferred for init from the
	// real (possibly generic) function signatures involved, e.g. Schema
	// for json.Unmarshal[Schema](...), so it's left untouched here.
	cv, ok := forgo.ToConstant(v)
	if !ok {
		check.error(init, InvalidConstInit, "compile-time evaluation did not produce a usable constant value")
		x.mode_ = invalid
		return true
	}
	if forgoReportInterfaceConst(check, init, x.typ(), cv) || forgoReportMismatch(check, init, x.typ(), cv) {
		x.mode_ = invalid
		return true
	}

	forgoConstCache[init] = cv
	x.mode_ = constant_
	x.val = cv
	return true
}

// forgoInterfaceValue looks for a part of val, a compile-time value of type
// typ, that is held in an interface (or has a type parameter's type). Go has
// no constants of such types, and val doesn't record the dynamic type that
// the interface would need. It also finds maps whose keys aren't strings,
// since val only records strings; for those, v is nil. It returns the path from val to the first such
// part (such as ".Ports[0]", or "" for val itself), its type and its value,
// or a nil type if there is none. Nil interfaces are not part of val: the
// interpreter leaves nil fields out, and rejects other nils.
func forgoInterfaceValue(typ Type, val constant.Value) (path string, t Type, v constant.Value) {
	var elem Type
	switch u := typ.Underlying().(type) {
	case *Interface: // also a type parameter's
		return "", typ, val
	case *Struct:
		for _, f := range u.fields {
			if fv, ok := constant.CompositeField(val, f.name); ok {
				if path, t, v := forgoInterfaceValue(f.typ, fv); t != nil {
					return "." + f.name + path, t, v
				}
			}
		}
		return "", nil, nil
	case *Map:
		if len(constant.CompositeKeys(val)) > 0 && !isString(u.key) {
			return "", typ, nil
		}
		for _, key := range constant.CompositeKeys(val) {
			kv, _ := constant.CompositeField(val, key)
			if path, t, v := forgoInterfaceValue(u.elem, kv); t != nil {
				return "[" + strconv.Quote(key) + "]" + path, t, v
			}
		}
		return "", nil, nil
	case *Array:
		elem = u.elem
	case *Slice:
		elem = u.elem
	default:
		return "", nil, nil
	}
	for i, ev := range constant.CompositeElems(val) {
		if path, t, v := forgoInterfaceValue(elem, ev); t != nil {
			return "[" + strconv.Itoa(i) + "]" + path, t, v
		}
	}
	return "", nil, nil
}

// forgoReportInterfaceConst reports an error at init, a const initializer of
// type typ that evaluated to val, if val can't be a constant because of a
// value in an interface or a map key. It reports whether it did.
func forgoReportInterfaceConst(check *Checker, init syntax.Expr, typ Type, val constant.Value) bool {
	path, t, v := forgoInterfaceValue(typ, val)
	if t == nil {
		return false
	}
	what := "compile-time value"
	if path != "" {
		what = path + " in compile-time value"
	}
	if v == nil {
		check.errorf(init, InvalidConstInit, "%s has type %s, but a constant map must have string keys", what, t)
		return true
	}
	if isTypeParam(t) {
		check.errorf(init, InvalidConstInit, "%s has type parameter type %s, which a constant can't have", what, t)
		return true
	}
	hint := "a concrete type"
	switch v.Kind() {
	case constant.Bool:
		hint += " such as bool"
	case constant.String:
		hint += " such as string"
	case constant.Int, constant.Float:
		// JSON numbers are Float values even if they are integers.
		if constant.ToInt(v).Kind() == constant.Int {
			hint += " such as int"
		} else {
			hint += " such as float64"
		}
	}
	check.errorf(init, InvalidConstInit, "%s has interface type %s, which a constant can't have (use %s instead)", what, t, hint)
	return true
}

// forgoMismatch looks for a part of val, a compile-time value of type typ,
// that isn't a value of its type. The interpreter checks what it decodes from
// JSON, but it doesn't know every type, such as those of other packages and
// local ones, or the size of an int. forgoMismatch returns the path from val
// to the first such part (see forgoInterfaceValue), its type and its value,
// or a nil type if there is none.
func (check *Checker) forgoMismatch(typ Type, val constant.Value) (path string, t Type, v constant.Value) {
	if !isValid(typ) {
		return "", nil, nil
	}
	composite := val.Kind() == constant.Composite
	isArray := composite && constant.CompositeIsArray(val)
	var elem Type
	switch u := typ.Underlying().(type) {
	case *Basic:
		if !composite && val.Kind() != constant.Unknown && representableConst(val, check, u, nil) {
			return "", nil, nil
		}
		return "", typ, val
	case *Struct:
		if !composite || isArray {
			return "", typ, val
		}
		for _, f := range u.fields {
			if fv, ok := constant.CompositeField(val, f.name); ok {
				if path, t, v := check.forgoMismatch(f.typ, fv); t != nil {
					return "." + f.name + path, t, v
				}
			}
		}
		return "", nil, nil
	case *Map:
		// The interpreter makes empty values of types it doesn't know
		// either shape.
		if !composite || len(constant.CompositeElems(val)) > 0 {
			return "", typ, val
		}
		for _, key := range constant.CompositeKeys(val) {
			kv, _ := constant.CompositeField(val, key)
			if path, t, v := check.forgoMismatch(u.elem, kv); t != nil {
				return "[" + strconv.Quote(key) + "]" + path, t, v
			}
		}
		return "", nil, nil
	case *Array:
		elem = u.elem
	case *Slice:
		elem = u.elem
	default:
		return "", typ, val
	}
	if !composite || len(constant.CompositeKeys(val)) > 0 {
		return "", typ, val
	}
	for i, ev := range constant.CompositeElems(val) {
		if path, t, v := check.forgoMismatch(elem, ev); t != nil {
			return "[" + strconv.Itoa(i) + "]" + path, t, v
		}
	}
	return "", nil, nil
}

// forgoReportMismatch reports an error at init, a const initializer of type
// typ that evaluated to val, if a part of val isn't a value of its type. It
// reports whether it did.
func forgoReportMismatch(check *Checker, init syntax.Expr, typ Type, val constant.Value) bool {
	path, t, v := check.forgoMismatch(typ, val)
	if t == nil {
		return false
	}
	what := "compile-time value"
	if path != "" {
		what = path + " in compile-time value"
	}
	var kind string
	switch v.Kind() {
	case constant.Bool:
		kind = "a bool"
	case constant.String:
		kind = "a string"
	case constant.Int, constant.Float:
		kind = "the number " + v.String()
	case constant.Composite:
		kind = "a struct or map"
		if constant.CompositeIsArray(v) {
			kind = "an array or slice"
		}
	default:
		kind = "null"
	}
	check.errorf(init, InvalidConstInit, "%s is %s, which doesn't fit type %s", what, kind, t)
	return true
}

// forgoMapIndex sets the mode and value of x, a map of type typ, to those of
// x[key]. Indexing a constant map with a constant key is a constant, the
// element's zero value if the map doesn't have the key. Any other element is
// looked up at run time, and x.val is the map if it is constant, or nil.
func (check *Checker) forgoMapIndex(x *operand, typ *Map, key *operand) {
	isConst := x.mode() == constant_
	x.mode_ = mapindex
	if !isConst {
		x.val = nil
		return
	}
	if key.mode() != constant_ || key.val.Kind() != constant.String {
		return
	}
	elem, ok := constant.CompositeField(x.val, constant.StringVal(key.val))
	if !ok {
		b, _ := typ.elem.Underlying().(*Basic)
		switch {
		case b == nil:
			return
		case b.info&IsBoolean != 0:
			elem = constant.MakeBool(false)
		case b.info&IsString != 0:
			elem = constant.MakeString("")
		case b.info&IsNumeric != 0:
			elem = constant.MakeInt64(0)
		default:
			return
		}
	}
	x.mode_ = constant_
	x.val = elem
}

// forgoUnfoldMapIndex undoes what forgoMapIndex did to x, the result of
// checking e, if e indexes a constant map, for uses of e that aren't of its
// value: v, ok = m[k] and m[k] = v.
func (check *Checker) forgoUnfoldMapIndex(x *operand, e syntax.Expr) {
	ix, _ := syntax.Unparen(e).(*syntax.IndexExpr)
	if ix == nil || x.mode() != constant_ {
		return
	}
	var m operand
	check.expr(nil, &m, ix.X)
	if !m.isValid() {
		return
	}
	if _, ok := m.typ().Underlying().(*Map); !ok {
		return
	}
	x.mode_ = mapindex
	x.val = m.val
	for {
		check.recordTypeAndValue(e, mapindex, x.typ(), nil)
		p, _ := e.(*syntax.ParenExpr)
		if p == nil {
			return
		}
		e = p.X
	}
}

// forgoAssignsConstMap reports an error if x, the result of checking the
// left side lhs of an assignment, is an element of a constant map. It reports
// whether it did.
func (check *Checker) forgoAssignsConstMap(x *operand, lhs syntax.Expr) bool {
	check.forgoUnfoldMapIndex(x, lhs)
	if x.mode() != mapindex || x.val == nil {
		return false
	}
	check.errorf(x, UnassignableOperand, "cannot assign to %s (element of a constant map)", x.expr)
	return true
}

// forgoModifiesConst reports an error if x, the first argument of the
// builtin called name, which modifies it, is a constant. It reports whether
// it did.
func (check *Checker) forgoModifiesConst(x *operand, name string, code Code) bool {
	if x.mode() != constant_ {
		return false
	}
	check.errorf(x, code, invalidArg+"%s cannot modify constant %s", name, x.expr)
	return true
}

// forgoConstCache keeps the value each const initializer folded to, so
// that checking the package again (as the noder does to add the nogc
// copies of functions) does not run the comptime calls again.
var forgoConstCache = map[syntax.Expr]constant.Value{}

// forgoIsComptimeCall reports whether e is a call to a comptime function or
// method or a native compile-time helper, or a chain of field selections,
// indexing and calls on top of one, e.g. `f(...).Field[0]`, so that
// forgoEvalConstCall can decline anything else and let normal type-checking
// report its own error.
func forgoIsComptimeCall(check *Checker, e syntax.Expr) bool {
	switch x := syntax.Unparen(e).(type) {
	case *syntax.SelectorExpr:
		return forgoIsComptimeCall(check, x.X)
	case *syntax.IndexExpr:
		return forgoIsComptimeCall(check, x.X)
	case *syntax.CallExpr:
		fun := syntax.Unparen(x.Fun)
		if ix, ok := fun.(*syntax.IndexExpr); ok {
			fun = ix.X // generic instantiation, e.g. json.Unmarshal[Config]
		}
		switch f := fun.(type) {
		case *syntax.Name:
			return forgoIsComptimeFunc(check, check.lookup(f.Value))
		case *syntax.SelectorExpr:
			if pkg, ok := f.X.(*syntax.Name); ok {
				if pname, ok := check.lookup(pkg.Value).(*PkgName); ok {
					return forgoIsComptimeFunc(check, pname.imported.scope.Lookup(f.Sel.Value))
				}
			}
			return forgoInterpreter(check).HasMethod(fgoeval.Unqualified(f.Sel.Value)) || forgoIsComptimeCall(check, f.X)
		case *syntax.CallExpr:
			return forgoIsComptimeCall(check, f)
		}
	}
	return false
}

// forgoIsComptimeFunc reports whether obj is a comptime function or a native
// compile-time helper, declared in a package.
func forgoIsComptimeFunc(check *Checker, obj Object) bool {
	// (check.expr has marked the imports used.)
	fn, ok := obj.(*Func)
	if !ok || fn.pkg == nil {
		return false
	}
	in := forgoInterpreter(check)
	if fn.pkg == check.pkg {
		return in.Funcs[fn.name] != nil
	}
	pkg := fgoeval.NativePackage(fn.pkg.path)
	return in.Funcs[fgoeval.Qualified(fn.pkg.path, fn.name)] != nil || pkg != "" && in.HasNative(pkg, fn.name)
}
