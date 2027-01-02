// Copyright 2027 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"fmt"
	"go/constant"
	"strconv"
	"strings"
)

// GLSL ES 3.00 has no arrays of arrays, so it gets nested arrays
// flattened: [A][B]T is T[A*B], whose element i*B + j is [i][j]. A
// std140 T[A*B] has the same layout as T[A][B], since every array
// element there is padded to 16 bytes either way.
//
// An index into a flattened array adds its index times its element's
// leaf count to the offset, and a partial index, whose value is itself
// an array, reads or writes that many leaves from the offset on. This
// repeats index expressions, which is safe in GLSL ES: it has no
// buffers or pointers, so its expressions have no effects.

// flatArray reports whether t writes ty, a nested array, flattened.
func (t *text) flatArray(ty *Type) bool {
	return t.lang == langGLSLES && ty.Kind == KArray && ty.Elem.Kind == KArray
}

// arrayLeaves returns the number of non-array elements in ty and their
// type: 1 and ty itself when ty is not an array.
func arrayLeaves(ty *Type) (int, *Type) {
	n := 1
	for ty.Kind == KArray {
		n *= ty.N
		ty = ty.Elem
	}
	return n, ty
}

// inFlat reports whether e indexes into a flattened array.
func (t *text) inFlat(e Expr) bool {
	ix, ok := e.(*Index)
	return ok && (t.flatArray(ix.X.Type()) || t.inFlat(ix.X))
}

// flatPlace returns the flattened array e indexes into and the offset,
// in leaves, of e's first leaf; e is an Index for which inFlat holds.
// The offset is a sum of int terms, or "" for 0.
func (t *text) flatPlace(e *Index) (base, off string) {
	if x, ok := e.X.(*Index); ok && t.inFlat(x) {
		base, off = t.flatPlace(x)
	} else {
		base = t.expr(e.X)
	}
	stride, _ := arrayLeaves(e.T)
	var term string
	if c, ok := e.I.(*Const); ok {
		i, _ := constant.Int64Val(constant.ToInt(c.Val))
		if i == 0 {
			return base, off
		}
		term = strconv.FormatInt(i*int64(stride), 10)
	} else {
		// GLSL ES converts nothing implicitly, and an index may be a
		// uint, so the terms are ints.
		term = "int(" + t.expr(e.I) + ")"
		if stride != 1 {
			term += " * " + strconv.Itoa(stride)
		}
	}
	if off == "" {
		return base, term
	}
	return base, off + " + " + term
}

// flatLeaf returns leaf k of the flattened array e indexes into.
func (t *text) flatLeaf(base, off string, k int) string {
	switch {
	case off == "":
		return fmt.Sprintf("%s[%d]", base, k)
	case k == 0:
		return fmt.Sprintf("%s[%s]", base, off)
	}
	return fmt.Sprintf("%s[%s + %d]", base, off, k)
}

// flatIndex returns e, an Index for which inFlat holds: a leaf of the
// flattened array, or, for a partial index, an array of its leaves.
func (t *text) flatIndex(e *Index) string {
	if e.T.Kind != KArray {
		base, off := t.flatPlace(e)
		if off == "" {
			off = "0"
		}
		return fmt.Sprintf("%s[%s]", base, off)
	}
	return t.typ(e.T) + "(" + strings.Join(t.flatElems(e), ", ") + ")"
}

// flatElems returns the leaves of e, an array, in flattened order.
func (t *text) flatElems(e Expr) []string {
	n, leaf := arrayLeaves(e.Type())
	var out []string
	switch e := e.(type) {
	case *Composite:
		for _, el := range e.Elems {
			if el.Type().Kind == KArray {
				out = append(out, t.flatElems(el)...)
			} else {
				out = append(out, t.expr(el))
			}
		}
		return out
	case *Zero:
		z := t.zero(leaf)
		for range n {
			out = append(out, z)
		}
		return out
	case *Index:
		if t.inFlat(e) {
			base, off := t.flatPlace(e)
			for k := range n {
				out = append(out, t.flatLeaf(base, off, k))
			}
			return out
		}
	}
	x := t.expr(e)
	for k := range n {
		out = append(out, fmt.Sprintf("%s[%d]", x, k))
	}
	return out
}

// flatAssign stores RHS through s.LHS, a partial index into a flattened
// array, one leaf at a time.
func (t *text) flatAssign(s *Assign) string {
	base, off := t.flatPlace(s.LHS.(*Index))
	var out []string
	for k, v := range t.flatElems(s.RHS) {
		out = append(out, t.flatLeaf(base, off, k)+" = "+v)
	}
	return strings.Join(out, ", ")
}
