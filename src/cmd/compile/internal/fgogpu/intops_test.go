// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"encoding/binary"
	"go/constant"
	"strings"
	"testing"

	"cmd/compile/internal/syntax"
)

// intOpKernel returns a kernel whose one helper returns a op b, for a
// and b of type t; when count >= 0, b is that constant instead of a
// parameter.
func intOpKernel(op syntax.Operator, t *Type, count int64) *Func {
	a, b := &Var{Name: "v_a", Type: t}, &Var{Name: "v_b", Type: t}
	var y Expr = &Ref{V: b}
	if count >= 0 {
		y = &Const{T: t, Val: constant.MakeInt64(count)}
	}
	h := &Func{
		Name: "fgo_f_op", Params: []*Var{a, b}, Result: t,
		Body: []Stmt{&Return{Results: []Expr{&Binary{Op: op, X: &Ref{V: a}, Y: y, T: t}}}},
	}
	return &Func{
		Name: "fgo_k", Entry: true, Stage: Kernel, Workgroup: [3]int{1, 1, 1},
		Helpers: []*Func{h}, Builtins: map[string]bool{},
	}
}

// spvOpcodes returns the opcodes of a SPIR-V module's instructions.
func spvOpcodes(mod []byte) map[int]int {
	ops := map[int]int{}
	for i := 20; i+4 <= len(mod); {
		w := binary.LittleEndian.Uint32(mod[i:])
		ops[int(w&0xffff)]++
		n := int(w >> 16)
		if n == 0 {
			break
		}
		i += 4 * n
	}
	return ops
}

// TestIntOps checks that signed remainders and shifts by counts that may
// be 32 or more are emitted with Go's semantics where a backend does not
// promise them, and as plain operators where it does or the operands
// make it unnecessary.
func TestIntOps(t *testing.T) {
	for _, tc := range []struct {
		name  string
		op    syntax.Operator
		t     *Type
		count int64
		// The function the text backends call, or "" for the plain
		// operator, in GLSL and in WGSL, MSL and OpenCL C.
		glsl, other string
		// SPIR-V: the opcode that must be absent, and the one that
		// must be present.
		spvNot, spvHas int
	}{
		{"rem int", syntax.Rem, tInt, -1, remIntName, "", opSRem, opSDiv},
		{"rem int const", syntax.Rem, tInt, 5, remIntName, "", opSRem, opSDiv},
		{"rem uint", syntax.Rem, tUint, -1, "", "", opSDiv, opUMod},
		{"shl int", syntax.Shl, tInt, -1, shlIntName, shlIntName, 0, opSelect},
		{"shl uint", syntax.Shl, tUint, -1, shlUinName, shlUinName, 0, opSelect},
		{"shr int", syntax.Shr, tInt, -1, shrIntName, shrIntName, 0, opSelect},
		{"shr uint", syntax.Shr, tUint, -1, shrUinName, shrUinName, 0, opSelect},
		{"shl const 31", syntax.Shl, tInt, 31, "", "", opSelect, opShiftLeftLogical},
		{"shr const 0", syntax.Shr, tInt, 0, "", "", opSelect, opShiftRightArithmetic},
		{"shl const 32", syntax.Shl, tUint, 32, shlUinName, shlUinName, 0, opSelect},
		{"shr const 40", syntax.Shr, tInt, 40, shrIntName, shrIntName, 0, opSelect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := intOpKernel(tc.op, tc.t, tc.count)
			for _, src := range []struct {
				lang, src, want string
			}{
				{"GLSL", GLSL(f), tc.glsl},
				{"WGSL", WGSL(f), tc.other},
				{"MSL", MSL(f), tc.other},
				{"OpenCL", OpenCL(f), tc.other},
			} {
				for _, name := range intOpNames {
					calls := strings.Contains(src.src, name+"(v_a")
					if calls != (name == src.want) {
						t.Errorf("%s: calls %s: %v, want %v\n%s", src.lang, name, calls, !calls, src.src)
					}
				}
			}
			ops := spvOpcodes(SPIRV(f))
			if tc.spvNot != 0 && ops[tc.spvNot] != 0 {
				t.Errorf("SPIR-V has opcode %d", tc.spvNot)
			}
			if ops[tc.spvHas] == 0 {
				t.Errorf("SPIR-V lacks opcode %d", tc.spvHas)
			}
		})
	}
	// A remainder of operands known not to be negative stays plain.
	h := intOpKernel(syntax.Rem, tInt, 3)
	h.Helpers[0].Body[0].(*Return).Results[0].(*Binary).X = &Const{T: tInt, Val: constant.MakeInt64(7)}
	if src := GLSL(h); strings.Contains(src, remIntName) {
		t.Errorf("GLSL: 7 %% 3 calls %s\n%s", remIntName, src)
	}
	if ops := spvOpcodes(SPIRV(h)); ops[opSRem] == 0 {
		t.Errorf("SPIR-V: 7 %% 3 does not use OpSRem")
	}
}
