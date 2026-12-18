// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file implements forgo's //fgo:comptime const folding, mirroring
// cmd/compile/internal/types2/forgo.go so that tools built on go/types
// (cmd/vet in particular) see the same constants the compiler does. It is
// called from exactly one place in decl.go (constDecl) and otherwise stays
// out of the way of the rest of the type checker: no Checker struct field
// is used (a side table keyed by *Checker holds the interpreter instead).
//
// //fgo:comptime directives are read from function doc comments, so the
// files must have been parsed with parser.ParseComments. //fgo:macro calls
// are not handled here: like the compiler, callers expand them before type
// checking (see internal/forgo.ExpandMacrosImporting).
package types

import (
	"errors"
	"go/ast"
	"go/constant"
	"internal/fgoeval"
	"internal/forgo"
	. "internal/types/errors"
	"strconv"
	"sync"
)

func init() {
	forgo.ConfigInputs = func(conf any) **fgoeval.Inputs { return &conf.(*Config).forgoInputs }
}

var forgoInterpByChecker sync.Map // *Checker -> *forgo.Interp

// forgoInterpreter returns the (lazily built) interpreter used to evaluate
// //fgo:comptime function calls appearing in constant declarations.
func forgoInterpreter(check *Checker) *forgo.Interp {
	if in, ok := forgoInterpByChecker.Load(check); ok {
		return in.(*forgo.Interp)
	}
	in := &forgo.Interp{Fset: check.fset, Import: check.forgoImported, Const: check.forgoConst, LocalType: check.forgoLocalType, Inputs: check.conf.forgoInputs}
	if lib, err := forgo.ImportedLibrary(check.fset, check.pkg.imports); err != nil {
		check.errorf(atPos(nopos), InvalidConstInit, "%s", err)
	} else {
		in.DeclareLibrary(lib)
	}
	if m := check.conf.forgoMacros; m != nil {
		in.Prepare = m.Prepare
	}
	for _, file := range check.files {
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				in.DeclareFunc(d, forgo.IsComptime(d))
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						in.DeclareType(ts)
					}
				}
			}
		}
	}
	forgoInterpByChecker.Store(check, in)
	return in
}

// forgoForgetChecker drops check's interpreter, if any, once checking is
// done, so the side table does not keep every Checker alive.
func forgoForgetChecker(check *Checker) {
	forgoInterpByChecker.Delete(check)
}

// forgoEvalConstCall tries to evaluate init as a compile-time expression:
// a call to a //fgo:comptime function or method declared in this package
// (e.g. `f(...)` or `T{}.m(...)`), a call to one of forgo's native compile-time helpers (a
// package-qualified call, e.g. `embed.ReadFile(...)`, optionally
// generic-instantiated like `json.Unmarshal[Config](...)`), or a chain of
// field selection/indexing on top of one of those (e.g.
// `json.Unmarshal[Config](s).Name`). It reports whether it handled init at
// all; x is only updated to a constant operand on success.
func forgoEvalConstCall(check *Checker, x *operand, init ast.Expr) bool {
	if m := check.conf.forgoMacros; m != nil {
		init = m.Expanded(init) // see forgo_typed.go
	}
	if !forgoIsComptimeCall(check, init) {
		return false
	}
	in := forgoInterpreter(check)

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
func forgoReportInterfaceConst(check *Checker, init ast.Expr, typ Type, val constant.Value) bool {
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
func forgoReportMismatch(check *Checker, init ast.Expr, typ Type, val constant.Value) bool {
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
func (check *Checker) forgoUnfoldMapIndex(x *operand, e ast.Expr) {
	ix, _ := ast.Unparen(e).(*ast.IndexExpr)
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
		p, _ := e.(*ast.ParenExpr)
		if p == nil {
			return
		}
		e = p.X
	}
}

// forgoAssignsConstMap reports an error if x, the result of checking the
// left side lhs of an assignment, is an element of a constant map. It reports
// whether it did.
func (check *Checker) forgoAssignsConstMap(x *operand, lhs ast.Expr) bool {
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

// forgoIsComptimeCall reports whether e is a call to a comptime function or
// method or a native compile-time helper, or a chain of field selections,
// indexing and calls on top of one, e.g. `f(...).Field[0]`, so that
// forgoEvalConstCall can decline anything else and let normal type-checking
// report its own error.
func forgoIsComptimeCall(check *Checker, e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.SelectorExpr:
		return forgoIsComptimeCall(check, x.X)
	case *ast.IndexExpr:
		return forgoIsComptimeCall(check, x.X)
	case *ast.CallExpr:
		fun := ast.Unparen(x.Fun)
		switch ix := fun.(type) {
		case *ast.IndexExpr:
			fun = ix.X // generic instantiation, e.g. json.Unmarshal[Config]
		case *ast.IndexListExpr:
			fun = ix.X
		}
		switch f := fun.(type) {
		case *ast.Ident:
			return forgoIsComptimeFunc(check, check.lookup(f.Name))
		case *ast.SelectorExpr:
			if pkg, ok := f.X.(*ast.Ident); ok {
				if pname, ok := check.lookup(pkg.Name).(*PkgName); ok {
					return forgoIsComptimeFunc(check, pname.imported.scope.Lookup(f.Sel.Name))
				}
			}
			return forgoInterpreter(check).HasMethod(fgoeval.Unqualified(f.Sel.Name)) || forgoIsComptimeCall(check, f.X)
		case *ast.CallExpr:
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

// forgoUseErrorsImport marks the "errors" import of the file containing s,
// a `throw "..."` statement, as used: the compiler lowers that statement to
// a call to errors.New through the file's existing import (see
// cmd/compile/internal/noder/forgo_throw.go), so the import must not be
// reported as unused. Like the compiler, it reports an error if the file
// does not import "errors".
func forgoUseErrorsImport(check *Checker, s *ast.ThrowStmt) {
	file := check.fset.File(s.Pos())
	for _, pkgName := range check.imports {
		if pkgName.imported.path == "errors" && check.fset.File(pkgName.pos) == file {
			check.usedPkgNames[pkgName] = true
			return
		}
	}
	check.error(s, InvalidSyntaxTree, `forgo: throw "..." requires this file to already import "errors"`)
}
