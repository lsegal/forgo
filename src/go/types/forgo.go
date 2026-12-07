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
	"internal/fgoeval"
	"internal/forgo"
	. "internal/types/errors"
	"sync"
)

var forgoInterpByChecker sync.Map // *Checker -> *forgo.Interp

// forgoInterpreter returns the (lazily built) interpreter used to evaluate
// //fgo:comptime function calls appearing in constant declarations.
func forgoInterpreter(check *Checker) *forgo.Interp {
	if in, ok := forgoInterpByChecker.Load(check); ok {
		return in.(*forgo.Interp)
	}
	in := &forgo.Interp{Fset: check.fset, Import: check.forgoImported, Const: check.forgoConst}
	if lib, err := forgo.ImportedLibrary(check.fset, check.pkg.imports); err != nil {
		check.errorf(atPos(nopos), InvalidConstInit, "%s", err)
	} else {
		in.DeclareLibrary(lib)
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

	x.mode_ = constant_
	x.val = cv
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
