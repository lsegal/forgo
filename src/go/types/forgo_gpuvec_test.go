// Copyright 2027 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package types_test

import (
	"strings"
	"testing"

	"go/ast"
	"go/token"
	. "go/types"
)

// forgoGPUSrc stands in for package fgo/gpu: the operators only look at
// the package path and the type names.
const forgoGPUSrc = `package gpu

type Scalar interface{ ~int32 | ~uint32 | ~float32 | ~int | ~uint }

type Vec2[T Scalar] struct{ X, Y T }
type Vec3[T Scalar] struct{ X, Y, Z T }
type Vec4[T Scalar] struct{ X, Y, Z, W T }
type Mat2 struct{ Cols [2]Vec2[float32] }
type Mat3 struct{ Cols [3]Vec3[float32] }
type Mat4 struct{ Cols [4]Vec4[float32] }
`

type forgoGPUImporter struct{ gpu *Package }

func (imp forgoGPUImporter) Import(path string) (*Package, error) { return imp.gpu, nil }

// TestForgoGPUVecOps checks the types of the operators on fgo/gpu vectors
// and matrices, and the errors for the operators they do not have.
// types2 has the same test.
func TestForgoGPUVecOps(t *testing.T) {
	fset := token.NewFileSet()
	gpu, err := new(Config).Check("fgo/gpu", fset, []*ast.File{mustParse(fset, forgoGPUSrc)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const header = `package p

import "fgo/gpu"

var (
	a, b gpu.Vec4[float32]
	v3   gpu.Vec3[float32]
	u    gpu.Vec3[uint32]
	i    gpu.Vec4[int32]
	m    gpu.Mat4
	m3   gpu.Mat3
	f    float32
	k    int8
)

`
	for _, test := range []struct {
		expr string
		want string // the type of expr, or an error
	}{
		{"a + b", "fgo/gpu.Vec4[float32]"},
		{"a*2 - 1", "fgo/gpu.Vec4[float32]"},
		{".5 * a / f", "fgo/gpu.Vec4[float32]"},
		{"-a", "fgo/gpu.Vec4[float32]"},
		{"+a", "fgo/gpu.Vec4[float32]"},
		{"u*1664525 + 1013904223", "fgo/gpu.Vec3[uint32]"},
		{"u ^ u>>16", "fgo/gpu.Vec3[uint32]"},
		{"u << k", "fgo/gpu.Vec3[uint32]"},
		{"u % u &^ 3 | 1", "fgo/gpu.Vec3[uint32]"},
		{"^i", "fgo/gpu.Vec4[int32]"},
		{"m * a", "fgo/gpu.Vec4[float32]"},
		{"m * m", "fgo/gpu.Mat4"},
		{"m3 * v3", "fgo/gpu.Vec3[float32]"},
		{"m3 * m3 * v3", "fgo/gpu.Vec3[float32]"},
		{"m3 * m", "invalid operation: m3 * m (mismatched types gpu.Mat3 and gpu.Mat4)"},
		{"m3 * a", "invalid operation: m3 * a (mismatched types gpu.Mat3 and gpu.Vec4[float32])"},
		{"v3 * m3", "invalid operation: v3 * m3 (gpu.Vec3[float32] * gpu.Mat3 is not defined; write the matrix first)"},
		{"a == b", "bool"},
		{"a + v3", "invalid operation: a + v3 (mismatched types gpu.Vec4[float32] and gpu.Vec3[float32])"},
		{"a + i", "invalid operation: a + i (mismatched types gpu.Vec4[float32] and gpu.Vec4[int32])"},
		{"u * f", "invalid operation: u * f (mismatched types gpu.Vec3[uint32] and float32)"},
		{"u * 1.5", "1.5 (untyped float constant) truncated to uint32"},
		{"a % b", "invalid operation: a % b (operator % not defined on gpu.Vec4[float32]: its elements are not integers)"},
		{"^a", "invalid operation: operator ^ not defined on a"},
		{"1 << u", "invalid operation: 1 << u (cannot shift untyped int by a vector)"},
		{"u >> -1", "invalid operation: negative shift count -1"},
		{"a * m", "invalid operation: a * m (gpu.Vec4[float32] * gpu.Mat4 is not defined; write the matrix first)"},
		{"m + m", "invalid operation: m + m (operator + not defined on gpu.Mat4; only * is)"},
		{"m * i", "invalid operation: m * i (mismatched types gpu.Mat4 and gpu.Vec4[int32])"},
		{"-m", "invalid operation: operator - not defined on m"},
		{"a < b", "invalid operation: a < b (operator < not defined on struct)"},
	} {
		var errs []string
		conf := &Config{
			Importer: forgoGPUImporter{gpu},
			Error:    func(err error) { errs = append(errs, err.Error()) },
		}
		pkg, _ := typecheck(header+"var x = "+test.expr, conf, nil)
		var got string
		if len(errs) > 0 {
			got = errs[0]
		} else {
			got = pkg.Scope().Lookup("x").Type().String()
		}
		if !strings.Contains(got, test.want) {
			t.Errorf("%s: got %q, want %q", test.expr, got, test.want)
		}
	}

	// Assignment operations.
	for _, test := range []struct {
		stmt string
		err  string
	}{
		{"a += b", ""},
		{"a *= 2", ""},
		{"u >>= 3", ""},
		{"a += v3", "mismatched types"},
		{"a %= b", "its elements are not integers"},
		{"a++", "non-numeric type"},
	} {
		var errs []string
		conf := &Config{
			Importer: forgoGPUImporter{gpu},
			Error:    func(err error) { errs = append(errs, err.Error()) },
		}
		typecheck(header+"func _() { "+test.stmt+" }", conf, nil)
		switch {
		case test.err == "" && len(errs) > 0:
			t.Errorf("%s: unexpected error %s", test.stmt, errs[0])
		case test.err != "" && (len(errs) == 0 || !strings.Contains(errs[0], test.err)):
			t.Errorf("%s: got errors %q, want %q", test.stmt, errs, test.err)
		}
	}
}
