// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file writes uses of compile-time constants that are or contain maps.
// The back end lays out other composite constants in static data (see
// staticdata.CompositeConstExpr), which it can't do for maps, so each use of
// such a constant is written as the equivalent composite literal, which
// makes new maps each time it is evaluated.

package noder

import (
	"go/constant"
	"internal/pkgbits"

	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types2"
)

// forgoHasMap reports whether val, a constant of type typ, is or contains a
// (non-nil) map.
func forgoHasMap(typ types2.Type, val constant.Value) bool {
	if val.Kind() != constant.Composite {
		return false
	}
	var elem types2.Type
	switch u := typ.Underlying().(type) {
	case *types2.Map:
		return true
	case *types2.Struct:
		for i := range u.NumFields() {
			f := u.Field(i)
			if fv, ok := constant.CompositeField(val, f.Name()); ok && forgoHasMap(f.Type(), fv) {
				return true
			}
		}
		return false
	case *types2.Array:
		elem = u.Elem()
	case *types2.Slice:
		elem = u.Elem()
	default:
		return false
	}
	for _, ev := range constant.CompositeElems(val) {
		if forgoHasMap(elem, ev) {
			return true
		}
	}
	return false
}

// forgoMapConst writes expr, or a part of it, whose constant value is val of
// type typ, as a composite literal if it is or contains a map. It reports
// whether it did. The format is that of writer.compLit.
func (w *writer) forgoMapConst(expr syntax.Expr, typ types2.Type, val constant.Value) bool {
	if !forgoHasMap(typ, val) {
		return false
	}

	assert(w.Version().Has(pkgbits.CompactCompLiterals))
	w.Code(exprCompLit)
	w.Sync(pkgbits.SyncCompLit)
	w.pos(expr)
	w.typ(typ)

	var elem types2.Type
	switch u := typ.Underlying().(type) {
	case *types2.Map:
		w.rtype(typ)
		keys := constant.CompositeKeys(val)
		w.Int(-len(keys))
		for _, k := range keys {
			w.pos(expr)
			w.forgoConstPart(expr, u.Key(), constant.MakeString(k))
			ev, _ := constant.CompositeField(val, k)
			w.forgoConstPart(expr, u.Elem(), ev)
		}
		return true

	case *types2.Struct:
		var fields []int // the others are zero
		for i := range u.NumFields() {
			if _, ok := constant.CompositeField(val, u.Field(i).Name()); ok {
				fields = append(fields, i)
			}
		}
		w.Int(-len(fields))
		for _, i := range fields {
			w.pos(expr)
			w.Int(i)
			fv, _ := constant.CompositeField(val, u.Field(i).Name())
			w.forgoConstPart(expr, u.Field(i).Type(), fv)
		}
		return true

	case *types2.Array:
		elem = u.Elem()
	case *types2.Slice:
		elem = u.Elem()
	}
	elems := constant.CompositeElems(val)
	w.Int(len(elems))
	for _, ev := range elems {
		w.forgoConstPart(expr, elem, ev)
	}
	return true
}

// forgoConstPart writes val, a part of the constant expr, of type typ.
func (w *writer) forgoConstPart(expr syntax.Expr, typ types2.Type, val constant.Value) {
	if w.forgoMapConst(expr, typ, val) {
		return
	}
	w.Code(exprConst)
	w.pos(expr)
	w.typ(typ)
	w.Value(val)
}
