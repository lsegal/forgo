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
)

var forgoInterpByChecker = map[*Checker]*forgo.Interp{}

// forgoInterpreter returns the (lazily built) interpreter used to evaluate
// //fgo:comptime function calls appearing in constant declarations.
func forgoInterpreter(check *Checker) *forgo.Interp {
	if in, ok := forgoInterpByChecker[check]; ok {
		return in
	}
	in := &forgo.Interp{Import: check.forgoImported, Const: check.forgoConst}
	in.DeclareLibrary(&forgo.Imported)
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

	forgoConstCache[init] = cv
	x.mode_ = constant_
	x.val = cv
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
