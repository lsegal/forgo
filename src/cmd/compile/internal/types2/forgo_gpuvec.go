// Copyright 2027 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file implements forgo's operators on the vector and matrix types
// of package fgo/gpu (gpu.Vec2, gpu.Vec3, gpu.Vec4 and gpu.Mat4), which
// GPU code is mostly written with:
//
//   - + - * / on two vectors of the same type work part by part, and so
//     do they on a vector and a number of its element type, in either
//     order;
//   - % & | ^ &^ << >> do too on vectors of an integer element type; a
//     shift count is a vector of the same type or any integer;
//   - unary - and + on vectors, and unary ^ on integer vectors;
//   - a matrix (gpu.Mat2, gpu.Mat3 or gpu.Mat4) times a float32 vector of
//     its size is m.MulVec(v), and a matrix times a matrix of the same
//     size is m.Mul(n).
//
// Anything else with a vector or matrix operand, such as vectors of
// different sizes or element types, or Vec4 * Mat4, is an error at the
// operator. == and != keep their Go meaning.
//
// The GPU compiler (cmd/compile/internal/fgogpu) lowers the operators to
// the shading languages' own vector operators; the noder rewrites them
// for the CPU (see noder/forgo_gpuvec.go).
package types2

import (
	"cmd/compile/internal/syntax"
	"go/constant"
	. "internal/types/errors"
)

// forgoGPUPkg is the import path of the package whose vector types have
// operators.
const forgoGPUPkg = "fgo/gpu"

// ForgoGPUVec reports whether t is a vector or matrix type of package
// fgo/gpu: n is the vector's size (or 0 for a matrix), and elem is its
// element type (float32 for a matrix).
func ForgoGPUVec(t Type) (n int, elem Type, ok bool) {
	nt, _ := Unalias(t).(*Named)
	if nt == nil || nt.Obj().Pkg() == nil || nt.Obj().Pkg().Path() != forgoGPUPkg {
		return 0, nil, false
	}
	switch nt.Obj().Name() {
	case "Vec2":
		n = 2
	case "Vec3":
		n = 3
	case "Vec4":
		n = 4
	case "Mat2", "Mat3", "Mat4":
		return 0, Typ[Float32], true
	default:
		return 0, nil, false
	}
	if nt.TypeArgs().Len() != 1 {
		return 0, nil, false
	}
	return n, nt.TypeArgs().At(0), true
}

// forgoVecBinary checks the binary operation x op y (e, or lhs op= rhs
// when e is nil) when x or y is a gpu vector or matrix, and reports
// whether it did. It leaves x as the result.
func (check *Checker) forgoVecBinary(x, y *operand, e, lhs, rhs syntax.Expr, op syntax.Operator) bool {
	xn, xe, xok := ForgoGPUVec(x.typ())
	yn, ye, yok := ForgoGPUVec(y.typ())
	if !xok && !yok || isComparison(op) {
		return false
	}
	fail := func(format string, args ...any) bool {
		why := check.sprintf(format, args...)
		if e != nil {
			check.errorf(e, MismatchedTypes, invalidOp+"%s (%s)", e, why)
		} else {
			check.errorf(x, MismatchedTypes, invalidOp+"%s %s= %s (%s)", lhs, op, rhs, why)
		}
		x.invalidate()
		return true
	}
	mismatched := func() bool {
		return fail("mismatched types %s and %s", x.typ(), y.typ())
	}
	result := func(t Type) bool {
		x.mode_ = value
		x.typ_ = t
		x.expr = e
		return true
	}

	// Matrices only multiply vectors and matrices of their size.
	if xok && xn == 0 || yok && yn == 0 {
		xm, ym := forgoGPUMatSize(x.typ()), forgoGPUMatSize(y.typ())
		switch {
		case op != syntax.Mul:
			return fail("operator %s not defined on %s; only * is", op, forgoPickOperand(xm > 0, x, y).typ())
		case xm > 0 && ym > 0 && xm == ym:
			return result(x.typ())
		case xm > 0 && yok && yn == xm && Identical(ye, Typ[Float32]):
			return result(y.typ())
		case ym > 0 && xok && xn > 0:
			return fail("%s * %s is not defined; write the matrix first", x.typ(), y.typ())
		}
		return mismatched()
	}

	integer := false
	switch op {
	case syntax.Add, syntax.Sub, syntax.Mul, syntax.Div:
	case syntax.Rem, syntax.And, syntax.Or, syntax.Xor, syntax.AndNot, syntax.Shl, syntax.Shr:
		integer = true
	default:
		return fail("operator %s not defined on %s", op, forgoPickOperand(xok, x, y).typ())
	}
	elem := xe
	if !xok {
		elem = ye
	}
	if integer && !allInteger(elem) {
		return fail("operator %s not defined on %s: its elements are not integers", op, forgoPickOperand(xok, x, y).typ())
	}

	if isShift(op) && xok && !yok {
		// v << s: any integer count.
		if y.mode() == constant_ {
			if yval := constant.ToInt(y.val); yval.Kind() == constant.Int && constant.Sign(yval) < 0 {
				check.errorf(y, InvalidShiftCount, invalidOp+"negative shift count %s", y)
				x.invalidate()
				return true
			}
		}
		if y.isUntyped() {
			check.convertUntyped(y, Typ[Uint])
			if !y.isValid() {
				x.invalidate()
				return true
			}
		}
		if !allInteger(y.typ()) {
			check.errorf(y, InvalidShiftCount, invalidOp+"shift count %s must be integer", y)
			x.invalidate()
			return true
		}
		return result(x.typ())
	}
	if isShift(op) && !xok {
		return fail("cannot shift %s by a vector", x.typ())
	}

	if xok && yok {
		if !Identical(x.typ(), y.typ()) {
			return mismatched()
		}
		return result(x.typ())
	}

	// A vector and a number of its element type, in either order.
	vec, num := x, y
	if !xok {
		vec, num = y, x
	}
	if num.isUntyped() {
		check.convertUntyped(num, elem)
		if !num.isValid() {
			x.invalidate()
			return true
		}
	}
	if !Identical(num.typ(), elem) {
		return mismatched()
	}
	return result(vec.typ())
}

// forgoGPUMatSize returns the size of t when it is gpu.Mat2, gpu.Mat3 or
// gpu.Mat4, and 0 otherwise.
func forgoGPUMatSize(t Type) int {
	if n, _, ok := ForgoGPUVec(t); !ok || n != 0 {
		return 0
	}
	return int(Unalias(t).(*Named).Obj().Name()[3] - '0')
}

// forgoVecUnary checks the unary operation op x when x is a gpu vector or
// matrix, and reports whether it did.
func (check *Checker) forgoVecUnary(x *operand, e *syntax.Operation, op syntax.Operator) bool {
	n, elem, ok := ForgoGPUVec(x.typ())
	if !ok {
		return false
	}
	switch {
	case op == syntax.Add && n > 0, op == syntax.Sub && n > 0, op == syntax.Xor && n > 0 && allInteger(elem):
		x.mode_ = value
		x.expr = e
		return true
	}
	check.errorf(x, UndefinedOp, invalidOp+"operator %s not defined on %s", op, x)
	x.invalidate()
	return true
}

func forgoPickOperand(first bool, a, b *operand) *operand {
	if first {
		return a
	}
	return b
}
