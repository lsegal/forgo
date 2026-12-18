// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file looks up the qualified names that expansions of other packages'
// macros contain (see internal/fgoeval.Library), and what comptime functions
// refer to. go/types/forgo_qualified.go mirrors it.
package types2

import (
	"cmd/compile/internal/syntax"
	"go/constant"
	"go/token"
	"internal/fgoeval"
)

// lookupScope shadows environment.lookupScope to look up qualified names.
func (check *Checker) lookupScope(name string) (*Scope, Object) {
	if path, name, ok := fgoeval.SplitQualified(name); ok {
		if path == "" {
			return nil, Universe.Lookup(name)
		}
		if pkg := check.forgoPackage(path); pkg != nil {
			return nil, pkg.scope.Lookup(name)
		}
		return nil, nil
	}
	return check.environment.lookupScope(name)
}

// lookup is like lookupScope but it only returns the object (or nil).
func (check *Checker) lookup(name string) Object {
	_, obj := check.lookupScope(name)
	return obj
}

// forgoPackage returns the package with the given path if it is this
// package or one it depends on, or nil.
func (check *Checker) forgoPackage(path string) *Package {
	switch path {
	case "unsafe":
		return Unsafe
	case check.pkg.path:
		return check.pkg
	}
	seen := map[*Package]bool{}
	var find func(list []*Package) *Package
	find = func(list []*Package) *Package {
		for _, pkg := range list {
			if pkg.path == path {
				return pkg
			}
		}
		for _, pkg := range list {
			if !seen[pkg] {
				seen[pkg] = true
				if p := find(pkg.imports); p != nil {
					return p
				}
			}
		}
		return nil
	}
	return find(check.pkg.imports)
}

// forgoMemberPkg returns the package to look up field or method sel of T
// from. An unexported name in an expansion is qualified with the path of the
// macro's package, whose types have such fields and methods. A struct type
// in the expansion itself belongs to this package.
func (check *Checker) forgoMemberPkg(T Type, sel string) *Package {
	if path, name, ok := fgoeval.SplitQualified(sel); ok {
		if pkg := check.forgoPackage(path); pkg != nil {
			if obj, _, _ := lookupFieldOrMethod(T, true, pkg, name, false); obj != nil {
				return pkg
			}
		}
	}
	return check.pkg
}

// forgoFieldAccess reports whether this package, or the macro that typ is
// from, has access to fld. That is a field of a composite literal without
// keys of type expression typ, or the enum variant that typ names.
func (check *Checker) forgoFieldAccess(fld *Var, typ syntax.Expr) bool {
	if fld.Exported() || fld.pkg == check.pkg {
		return true
	}
	if ix, ok := typ.(*syntax.IndexExpr); ok {
		typ = ix.X
	}
	if n, ok := typ.(*syntax.Name); ok {
		path, _, ok := fgoeval.SplitQualified(n.Value)
		return ok && fld.pkg.path == path
	}
	return false
}

// forgoImported implements forgo.Interp's Import.
func (check *Checker) forgoImported(pos syntax.Pos, pkg, name string) string {
	for i, file := range check.files {
		if file.Pos().FileBase() != pos.FileBase() {
			continue
		}
		scope := check.pkg.scope.children[i] // see collectObjects
		if pkg == "" {
			if obj := scope.Lookup(name); obj != nil && obj.Pkg() != nil && obj.Pkg() != check.pkg {
				return fgoeval.Qualified(obj.Pkg().path, name)
			}
			return ""
		}
		if pname, ok := scope.Lookup(pkg).(*PkgName); ok {
			return fgoeval.Qualified(pname.imported.path, name)
		}
		return ""
	}
	return ""
}

// forgoConst implements forgo.Interp's Const.
func (check *Checker) forgoConst(name string, local bool) (constant.Value, fgoeval.Expr, bool) {
	var obj Object
	if _, _, ok := fgoeval.SplitQualified(name); ok || local {
		obj = check.lookup(name)
	} else {
		obj = check.pkg.scope.Lookup(name)
	}
	c, ok := obj.(*Const)
	if !ok || c.pkg == nil { // iota has no package
		return nil, nil, false
	}
	if c.typ == nil {
		check.objDecl(c)
	}
	return ForgoConst(c, check.pkg, forgoInterpreter(check).HasType)
}

// ForgoConst returns what forgo.Interp's Const does for c, whose type is
// known, in an interpreter for package self (nil if c is from another
// package). hasType is the interpreter's HasType.
func ForgoConst(c *Const, self *Package, hasType func(string) bool) (constant.Value, fgoeval.Expr, bool) {
	if c.val == nil || c.val.Kind() == constant.Unknown {
		return nil, nil, false
	}
	return c.val, forgoTypeExpr(c.typ, self, hasType), true
}

// forgoLocalType implements forgo.Interp's LocalType.
func (check *Checker) forgoLocalType(name string) bool {
	t, ok := check.lookup(name).(*TypeName)
	return ok && t.pkg == check.pkg && t.parent != check.pkg.scope
}

// forgoTypeExpr returns the expression for typ, the type of a constant,
// that the comptime interpreter knows it by, or nil if it is untyped or has
// no such expression.
func forgoTypeExpr(typ Type, self *Package, hasType func(string) bool) fgoeval.Expr {
	switch t := Unalias(typ).(type) {
	case *Basic:
		if t.info&IsUntyped == 0 {
			return &fgoeval.Name{Name: t.name}
		}
	case *Named:
		obj := t.Obj()
		if obj.pkg == nil || obj.parent != nil && obj.parent != obj.pkg.scope {
			break // a local type
		}
		n := &fgoeval.Name{Name: obj.name}
		if obj.pkg != self {
			n.Name = fgoeval.Qualified(obj.pkg.path, obj.name)
			if !hasType(n.Name) {
				return forgoTypeExpr(t.Underlying(), self, hasType)
			}
		}
		if t.TypeArgs().Len() == 0 {
			return n
		}
		x := &fgoeval.Index{X: n}
		for i := range t.TypeArgs().Len() {
			e := forgoTypeExpr(t.TypeArgs().At(i), self, hasType)
			if e == nil {
				return nil
			}
			x.Args = append(x.Args, e)
		}
		return x
	case *Slice:
		if e := forgoTypeExpr(t.elem, self, hasType); e != nil {
			return &fgoeval.ArrayType{Slice: true, Elem: e}
		}
	case *Array:
		if e := forgoTypeExpr(t.elem, self, hasType); e != nil {
			return &fgoeval.ArrayType{Len: &fgoeval.Lit{Val: constant.MakeInt64(t.len)}, Elem: e}
		}
	case *Map:
		k, e := forgoTypeExpr(t.key, self, hasType), forgoTypeExpr(t.elem, self, hasType)
		if k != nil && e != nil {
			return &fgoeval.MapType{Key: k, Elem: e}
		}
	case *Pointer:
		if e := forgoTypeExpr(t.base, self, hasType); e != nil {
			return &fgoeval.Unary{Op: token.MUL, X: e}
		}
	}
	return nil
}
