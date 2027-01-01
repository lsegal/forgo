// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"fmt"
	"go/constant"
	"strings"

	"cmd/compile/internal/syntax"
)

// Go defines two integer operations that GPU languages leave open or
// define differently:
//
//   - x % y on signed integers has the sign of x. WGSL, MSL, OpenCL C
//     and PTX agree, but SPIR-V's OpSRem (under Vulkan) and GLSL's %
//     are undefined when an operand is negative, and drivers differ. On
//     those two targets x % y is computed as x - x/y*y, whose signed
//     division truncates as Go's does.
//   - A shift by the width of the type or more gives 0, or -1 for >> of
//     a negative number. PTX clamps the count the same way; WGSL, MSL
//     and OpenCL C use only its low 5 bits, and SPIR-V and GLSL leave it
//     undefined. On those targets a shift whose count is not a constant
//     below 32 goes through a guard.
//
// Integer division by zero, and the overflowing math.MinInt32 / -1 and
// math.MinInt32 % -1, cannot panic on a GPU. Their results depend on the
// backend (WGSL defines x/0 = x and x%0 = 0; the others leave them
// undefined). gpu.CPU() runs kernels as Go and panics.

// Names of the functions the text backends emit for these operations.
// The compiler reserves them, so no user function takes one.
const (
	remIntName = "fgo_srem"
	shlIntName = "fgo_shl_i32"
	shlUinName = "fgo_shl_u32"
	shrIntName = "fgo_shr_i32"
	shrUinName = "fgo_shr_u32"
)

// Vector operands use a version of each function for their size, named
// with an x2, x3 or x4 suffix, which applies it to every component.
var intOpNames = func() []string {
	names := []string{remIntName, shlIntName, shlUinName, shrIntName, shrUinName}
	for n := 2; n <= 4; n++ {
		for _, name := range names[:5] {
			names = append(names, fmt.Sprintf("%sx%d", name, n))
		}
	}
	return names
}()

// splatOf returns the number a vector operand made from one number
// splats, or e itself.
func splatOf(e Expr) Expr {
	if in, ok := e.(*Intrinsic); ok && in.Name == "Splat" {
		return in.Args[0]
	}
	return e
}

// nonNegative reports whether e is known not to be negative.
func nonNegative(e Expr) bool {
	switch e := splatOf(e).(type) {
	case *Const:
		return constant.Sign(e.Val) >= 0
	case *Len:
		return true
	case *Conv:
		if c, ok := e.X.(*Const); ok {
			return constant.Sign(c.Val) >= 0
		}
	}
	return false
}

// remNeedsFix reports whether e is a signed remainder whose operands may
// be negative, so that SPIR-V and GLSL must compute it as x - x/y*y.
func remNeedsFix(e *Binary) bool {
	return e.Op == syntax.Rem && e.T.Scalar().Kind == KInt && e.T.Kind != KMat && !(nonNegative(e.X) && nonNegative(e.Y))
}

// shiftNeedsGuard reports whether e is a shift whose count may be 32 or
// more.
func shiftNeedsGuard(e *Binary) bool {
	if e.Op != syntax.Shl && e.Op != syntax.Shr {
		return false
	}
	y := splatOf(e.Y)
	if c, ok := y.(*Conv); ok {
		y = c.X
	}
	if c, ok := y.(*Const); ok {
		if n, exact := constant.Int64Val(constant.ToInt(c.Val)); exact && n >= 0 && n < 32 {
			return false
		}
	}
	return true
}

// intOpName returns the name of the function a text backend calls for
// e, or "" when it emits e as a plain operator.
func (t *text) intOpName(e *Binary) string {
	name := t.scalarIntOpName(e)
	if name != "" && e.T.Kind == KVec {
		name = fmt.Sprintf("%sx%d", name, e.T.N)
	}
	return name
}

func (t *text) scalarIntOpName(e *Binary) string {
	switch {
	case e.Op == syntax.Rem:
		if t.lang == langGLSL && remNeedsFix(e) {
			return remIntName
		}
	case shiftNeedsGuard(e):
		switch {
		case e.Op == syntax.Shl && e.T.Scalar().Kind == KInt:
			return shlIntName
		case e.Op == syntax.Shl:
			return shlUinName
		case e.T.Scalar().Kind == KInt:
			return shrIntName
		default:
			return shrUinName
		}
	}
	return ""
}

// intOps emits the functions the entry point and its helpers call for
// remainders and shifts, in a fixed order.
func (t *text) intOps() {
	used := map[string]bool{}
	vecTypes := map[string]*Type{}
	for _, g := range append(append([]*Func(nil), t.f.Helpers...), t.f) {
		walkFunc(g, func(e Expr) {
			if b, ok := e.(*Binary); ok {
				if name := t.intOpName(b); name != "" {
					used[name] = true
					if b.T.Kind == KVec {
						used[t.scalarIntOpName(b)] = true // the vector version calls it
						vecTypes[name] = b.T
					}
				}
			}
		})
	}
	for _, name := range intOpNames {
		if !used[name] {
			continue
		}
		if vt := vecTypes[name]; vt != nil {
			t.vecIntOp(name, vt)
			continue
		}
		ty := "int"
		if name == shlUinName || name == shrUinName {
			ty = "uint"
		}
		var body string
		switch t.lang {
		case langGLSL:
			body = map[string]string{
				remIntName: "return a - a / b * b;",
				shlIntName: "return uint(b) >= 32u ? 0 : a << b;",
				shlUinName: "return b >= 32u ? 0u : a << b;",
				shrIntName: "return a >> min(uint(b), 31u);",
				shrUinName: "return b >= 32u ? 0u : a >> b;",
			}[name]
		case langWGSL:
			// WGSL shift counts are u32, and only their low 5 bits count.
			body = map[string]string{
				shlIntName: "return select(a << (b & 31u), 0, b >= 32u);",
				shlUinName: "return select(a << (b & 31u), 0u, b >= 32u);",
				shrIntName: "return a >> min(b, 31u);",
				shrUinName: "return select(a >> (b & 31u), 0u, b >= 32u);",
			}[name]
			wt := map[string]string{"int": "i32", "uint": "u32"}[ty]
			t.line("fn %s(a: %s, b: u32) -> %s { %s }", name, wt, wt, body)
			continue
		default: // MSL, OpenCL C
			// Left shifts go through uint: a signed left shift that
			// overflows is undefined in C and C++.
			body = map[string]string{
				shlIntName: "return (uint)b >= 32u ? 0 : (int)((uint)a << (uint)b);",
				shlUinName: "return b >= 32u ? 0u : a << b;",
				shrIntName: "return a >> min((uint)b, 31u);",
				shrUinName: "return b >= 32u ? 0u : a >> b;",
			}[name]
		}
		t.line("%s %s(%s a, %s b) { %s }", ty, name, ty, ty, body)
	}
	if len(used) > 0 {
		t.line("")
	}
}

// vecIntOp emits name, the version for vectors of type vt of the scalar
// function its name starts with, which applies that to each component.
func (t *text) vecIntOp(name string, vt *Type) {
	scalar := name[:len(name)-2]
	var parts []string
	for _, c := range components[:vt.N] {
		parts = append(parts, fmt.Sprintf("%s(a.%s, b.%s)", scalar, c, c))
	}
	result := t.typ(vt) + "(" + strings.Join(parts, ", ") + ")"
	if t.lang == langCL {
		result = "(" + t.typ(vt) + ")(" + strings.Join(parts, ", ") + ")"
	}
	if t.lang == langWGSL {
		count := vt
		if scalar != remIntName {
			count = &Type{Kind: KVec, Elem: tUint, N: vt.N}
		}
		t.line("fn %s(a: %s, b: %s) -> %s { return %s; }", name, t.typ(vt), t.typ(count), t.typ(vt), result)
		return
	}
	t.line("%s %s(%s a, %s b) { return %s; }", t.typ(vt), name, t.typ(vt), t.typ(vt), result)
}

// intOp returns the text of e as a call of the function intOpName names.
func (t *text) intOp(name string, e *Binary) string {
	x, y := t.expr(e.X), t.expr(e.Y)
	if t.lang == langWGSL && e.Op != syntax.Rem && e.Y.Type().Scalar().Kind != KUint {
		if yt := e.Y.Type(); yt.Kind == KVec {
			y = t.conv(&Type{Kind: KVec, Elem: tUint, N: yt.N}, y)
		} else {
			y = "u32(" + y + ")"
		}
	}
	return fmt.Sprintf("%s(%s, %s)", name, x, y)
}

// spvRem emits x % y for signed integers as x - x/y*y.
func (s *spv) spvRem(t, x, y uint32) uint32 {
	return s.op(opISub, t, x, s.op(opIMul, t, s.op(opSDiv, t, x, y), y))
}

// spvShift emits a shift whose count may be 32 or more: op's result for
// counts below 32, and otherwise 0, or x >> 31 for >> of a signed x.
func (s *spv) spvShift(e *Binary, op int, t, x, y uint32) uint32 {
	shifted := s.op(op, t, x, y)
	if e.T.Kind == KVec {
		// The same, for each component.
		n := e.T.N
		splat := func(c uint32) uint32 {
			parts := make([]uint32, n)
			for i := range parts {
				parts[i] = c
			}
			return s.op(opCompositeConstruct, s.typ(&Type{Kind: KVec, Elem: tUint, N: n}), parts...)
		}
		big := s.op(opUGreaterThanEqual, s.typ(&Type{Kind: KVec, Elem: tBool, N: n}), y, splat(s.constUint(32)))
		fill := s.null(t)
		if e.Op == syntax.Shr && e.T.Elem.Kind == KInt {
			fill = s.op(opShiftRightArithmetic, t, x, splat(s.constUint(31)))
		}
		return s.op(opSelect, t, big, fill, shifted)
	}
	big := s.op(opUGreaterThanEqual, s.typ(tBool), y, s.constUint(32))
	fill := s.constant(e.T, constant.MakeInt64(0))
	if e.Op == syntax.Shr && e.T.Kind == KInt {
		fill = s.op(opShiftRightArithmetic, t, x, s.constUint(31))
	}
	return s.op(opSelect, t, big, fill, shifted)
}
