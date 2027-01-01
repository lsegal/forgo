// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"fmt"
	"strings"

	"cmd/compile/internal/syntax"
)

// Written-out matrix functions.
//
// SPIR-V (GLSL.std.450) and GLSL have a matrix inverse; WGSL and MSL
// have only the determinant, and OpenCL C and PTX have no matrices at
// all. Where a backend lacks a function it computes it from the matrix's
// elements with the expansions below, which only need scalar
// arithmetic, so the text backends and PTX share them.

// matNames returns the names the backends give the n×n matrix type and
// the functions they write out for it. The compiler reserves them, so no
// struct or helper takes them.
func matNames(n int) []string {
	p := fmt.Sprintf("fgo_mat%d", n)
	return []string{p, p + "_mulvec", p + "_mul", p + "_transpose", p + "_determinant", p + "_inverse"}
}

// matExpander computes determinants and inverses of a matrix whose
// element in column c and row r is m[c][r], with op, which returns the
// value of a binary operation (Add, Sub, Mul or Div) on two values.
// Values are whatever the backend computes with: a variable or register
// name.
type matExpander struct {
	op   func(op syntax.Operator, x, y string) string
	m    [][]string
	memo map[[2]uint]string
}

func newMatExpander(m [][]string, op func(op syntax.Operator, x, y string) string) *matExpander {
	return &matExpander{op: op, m: m, memo: map[[2]uint]string{}}
}

// minor returns the determinant of the matrix left when the rows and
// columns in the bit sets rows and cols are removed, expanded along its
// first column. It returns "" for the empty matrix, whose determinant is
// 1. Each minor is computed once, so the 2×2 minors a 4×4 inverse needs
// again and again are shared.
func (x *matExpander) minor(rows, cols uint) string {
	n := len(x.m)
	c := 0
	for c < n && cols&(1<<c) != 0 {
		c++
	}
	if c == n {
		return ""
	}
	key := [2]uint{rows, cols}
	if v, ok := x.memo[key]; ok {
		return v
	}
	det := ""
	neg := false
	for r := range n {
		if rows&(1<<r) != 0 {
			continue
		}
		term := x.m[c][r]
		if sub := x.minor(rows|1<<r, cols|1<<c); sub != "" {
			term = x.op(syntax.Mul, term, sub)
		}
		switch {
		case det == "":
			det = term
		case neg:
			det = x.op(syntax.Sub, det, term)
		default:
			det = x.op(syntax.Add, det, term)
		}
		neg = !neg
	}
	x.memo[key] = det
	return det
}

// determinant returns the determinant of the matrix.
func (x *matExpander) determinant() string { return x.minor(0, 0) }

// inverse returns the columns of the inverse of the matrix: its
// adjugate, the transpose of its cofactors, divided by its determinant.
// one and minusOne are the constants 1 and -1.
func (x *matExpander) inverse(one, minusOne string) [][]string {
	n := len(x.m)
	det := x.determinant()
	inv := x.op(syntax.Div, one, det)
	ninv := x.op(syntax.Div, minusOne, det)
	out := make([][]string, n)
	for c := range n {
		out[c] = make([]string, n)
		for r := range n {
			// The element in row r and column c of the inverse is the
			// cofactor of the element in row c and column r.
			f := inv
			if (r+c)%2 != 0 {
				f = ninv
			}
			out[c][r] = x.op(syntax.Mul, x.minor(1<<c, 1<<r), f)
		}
	}
	return out
}

// inverses returns the sizes of the matrices whose inverse the functions
// of f compute.
func inverses(f *Func) map[int]bool {
	sizes := map[int]bool{}
	for _, g := range append(append([]*Func(nil), f.Helpers...), f) {
		walkFunc(g, func(e Expr) {
			if in, ok := e.(*Intrinsic); ok && in.Name == "Inverse" {
				sizes[in.T.N] = true
			}
		})
	}
	return sizes
}

// matFuncs writes out the n×n matrix functions the language lacks:
// every one for OpenCL C, which has no matrix type; the inverse for MSL
// and WGSL.
func (t *text) matFuncs(n int) {
	names := matNames(n)
	mat, vec := t.typ(&Type{Kind: KMat, N: n}), t.typ(&Type{Kind: KVec, Elem: tFloat, N: n})
	elem := func(c, r int) string { return fmt.Sprintf("m[%d][%d]", c, r) }
	if t.lang == langCL {
		elem = func(c, r int) string { return fmt.Sprintf("m.c[%d].%s", c, components[r]) }
	}
	// fn starts a function; WGSL spells declarations differently.
	fn := func(name, result string, params ...string) {
		if t.lang == langWGSL {
			for i, p := range params {
				f := strings.Fields(p)
				params[i] = f[1] + ": " + f[0]
			}
			t.line("fn %s(%s) -> %s {", name, strings.Join(params, ", "), result)
		} else {
			t.line("%s %s(%s) {", result, name, strings.Join(params, ", "))
		}
		t.indent++
	}
	end := func() {
		t.indent--
		t.line("}")
	}
	vecOf := func(elems []string) string {
		if t.lang == langCL {
			return fmt.Sprintf("(%s)(%s)", vec, strings.Join(elems, ", "))
		}
		return fmt.Sprintf("%s(%s)", vec, strings.Join(elems, ", "))
	}
	matOf := func(cols [][]string) string {
		var vs []string
		for _, col := range cols {
			vs = append(vs, vecOf(col))
		}
		if t.lang == langCL {
			return fmt.Sprintf("(%s){{%s}}", mat, strings.Join(vs, ", "))
		}
		return fmt.Sprintf("%s(%s)", mat, strings.Join(vs, ", "))
	}
	expander := func() *matExpander {
		m := make([][]string, n)
		for c := range n {
			m[c] = make([]string, n)
			for r := range n {
				m[c][r] = elem(c, r)
			}
		}
		tmp := 0
		return newMatExpander(m, func(op syntax.Operator, x, y string) string {
			v := fmt.Sprintf("t%d", tmp)
			tmp++
			decl := "float"
			if t.lang == langWGSL {
				decl = "let"
			}
			t.line("%s %s = %s %s %s;", decl, v, x, opText[op], y)
			return v
		})
	}
	one, minusOne := "1.0f", "-1.0f"
	if t.lang == langWGSL {
		one, minusOne = "1.0", "-1.0"
	}

	if t.lang == langCL {
		t.line("typedef struct { %s c[%d]; } %s;", vec, n, mat)
		var terms []string
		for c := range n {
			terms = append(terms, fmt.Sprintf("m.c[%d] * v.%s", c, components[c]))
		}
		t.line("%s %s(%s m, %s v) { return %s; }", vec, names[1], mat, vec, strings.Join(terms, " + "))
		t.line("%s %s(%s a, %s b) { %s r; for (int i = 0; i < %d; i++) { r.c[i] = %s(a, b.c[i]); } return r; }", mat, names[2], mat, mat, mat, n, names[1])
		tr := make([][]string, n)
		for c := range n {
			for r := range n {
				tr[c] = append(tr[c], elem(r, c))
			}
		}
		t.line("%s %s(%s m) { return %s; }", mat, names[3], mat, matOf(tr))
		fn(names[4], "float", mat+" m")
		t.line("return %s;", expander().determinant())
		end()
	}
	fn(names[5], mat, mat+" m")
	t.line("return %s;", matOf(expander().inverse(one, minusOne)))
	end()
	t.line("")
}

// matDecls writes out the inverses MSL and WGSL lack for f.
func (t *text) matDecls() {
	sizes := inverses(t.f)
	for n := 2; n <= 4; n++ {
		if sizes[n] {
			t.matFuncs(n)
		}
	}
}
