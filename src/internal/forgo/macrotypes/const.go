// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package macrotypes

import (
	"go/constant"
	"go/token"
	"go/types"
	"internal/fgoeval"
	"internal/forgo"
)

// This file finds the constants of imported packages that the code macros
// run uses. go/types/forgo_qualified.go does the same for comptime functions
// in constant initializers, but gopls can't use that.

func init() {
	forgo.PackageConst = packageConst
}

func packageConst(pkgs []forgo.Package, path, name string, hasType func(string) bool) (constant.Value, fgoeval.Expr, bool) {
	list := make([]*types.Package, len(pkgs))
	for i, pkg := range pkgs {
		list[i] = pkg.(*types.Package)
	}
	pkg := findPackage(list, path, map[*types.Package]bool{})
	if pkg == nil {
		return nil, nil, false
	}
	c, ok := pkg.Scope().Lookup(name).(*types.Const)
	if !ok || c.Val() == nil || c.Val().Kind() == constant.Unknown {
		return nil, nil, false
	}
	return c.Val(), typeExpr(c.Type(), hasType), true
}

// findPackage returns the package with the given path if it is in list or
// one that those depend on, or nil.
func findPackage(list []*types.Package, path string, seen map[*types.Package]bool) *types.Package {
	for _, pkg := range list {
		if pkg.Path() == path {
			return pkg
		}
	}
	for _, pkg := range list {
		if !seen[pkg] {
			seen[pkg] = true
			if p := findPackage(pkg.Imports(), path, seen); p != nil {
				return p
			}
		}
	}
	return nil
}

// typeExpr returns the expression for typ, the type of another package's
// constant, that the interpreter knows it by, or nil if it is untyped or has
// no such expression.
func typeExpr(typ types.Type, hasType func(string) bool) fgoeval.Expr {
	switch t := types.Unalias(typ).(type) {
	case *types.Basic:
		if t.Info()&types.IsUntyped == 0 {
			return &fgoeval.Name{Name: t.Name()}
		}
	case *types.Named:
		obj := t.Obj()
		if obj.Pkg() == nil || obj.Parent() != nil && obj.Parent() != obj.Pkg().Scope() {
			break // a local type
		}
		n := &fgoeval.Name{Name: fgoeval.Qualified(obj.Pkg().Path(), obj.Name())}
		if !hasType(n.Name) {
			return typeExpr(t.Underlying(), hasType)
		}
		if t.TypeArgs().Len() == 0 {
			return n
		}
		x := &fgoeval.Index{X: n}
		for i := range t.TypeArgs().Len() {
			e := typeExpr(t.TypeArgs().At(i), hasType)
			if e == nil {
				return nil
			}
			x.Args = append(x.Args, e)
		}
		return x
	case *types.Slice:
		if e := typeExpr(t.Elem(), hasType); e != nil {
			return &fgoeval.ArrayType{Slice: true, Elem: e}
		}
	case *types.Array:
		if e := typeExpr(t.Elem(), hasType); e != nil {
			return &fgoeval.ArrayType{Len: &fgoeval.Lit{Val: constant.MakeInt64(t.Len())}, Elem: e}
		}
	case *types.Map:
		k, e := typeExpr(t.Key(), hasType), typeExpr(t.Elem(), hasType)
		if k != nil && e != nil {
			return &fgoeval.MapType{Key: k, Elem: e}
		}
	case *types.Pointer:
		if e := typeExpr(t.Elem(), hasType); e != nil {
			return &fgoeval.Unary{Op: token.MUL, X: e}
		}
	}
	return nil
}
