// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestOpenCLLayout checks that the OpenCL C structs have the std430
// layout the host packs buffers and parameter blocks in, including a
// Vec3 followed by a scalar, matrices of each size followed by a
// scalar, an array and a nested struct, by compiling offset checks with
// clang.
func TestOpenCLLayout(t *testing.T) {
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang not installed")
	}
	vec3 := &Type{Kind: KVec, Elem: tFloat, N: 3}
	vec2 := &Type{Kind: KVec, Elem: tFloat, N: 2}
	vec4 := &Type{Kind: KVec, Elem: tFloat, N: 4}
	mat2 := &Type{Kind: KMat, Elem: vec2, N: 2}
	mat3 := &Type{Kind: KMat, Elem: vec3, N: 3}
	mat4 := &Type{Kind: KMat, Elem: vec4, N: 4}
	arr := &Type{Kind: KArray, Elem: tInt, N: 3}
	inner := &Type{Kind: KStruct, Name: "fgo_Inner", Fields: []*Field{
		{Name: "f0_P", Type: vec3},
		{Name: "f1_W", Type: tFloat},
	}}
	item := &Type{Kind: KStruct, Name: "fgo_Item", Fields: []*Field{
		{Name: "f0_A", Type: tFloat},
		{Name: "f1_In", Type: inner},
		{Name: "f2_V", Type: vec2},
		{Name: "f3_Arr", Type: arr},
	}}
	params := &Type{Kind: KStruct, Name: "fgo_k_params", Fields: []*Field{
		{Name: "len0", Type: tUint},
		{Name: "p_off1", Type: vec3},
		{Name: "p_n2", Type: tInt},
		{Name: "p_m3", Type: mat4},
		{Name: "p_u4", Type: tUint},
		{Name: "p_a5", Type: mat3},
		{Name: "p_b6", Type: tFloat},
		{Name: "p_c7", Type: mat2},
		{Name: "p_d8", Type: tFloat},
	}}
	buf := &Var{Name: "v_items", Type: &Type{Kind: KBuffer, Elem: item}}
	res := &Resource{Kind: RBuffer, Binding: 0, Var: buf, Type: item}
	buf.Res = res
	f := &Func{
		Name: "fgo_k", Entry: true, Stage: Kernel, Workgroup: [3]int{64, 1, 1},
		Resources: []*Resource{res},
		Params_:   &Resource{Kind: RParams, Binding: 1, Type: params},
		Structs:   []*Type{inner, item, params},
		Builtins:  map[string]bool{},
	}
	src := OpenCL(f)
	var b strings.Builder
	b.WriteString(src)
	n := 0
	want := func(cond string) {
		fmt.Fprintf(&b, "typedef char fgo_check%d[(%s) ? 1 : -1];\n", n, cond)
		n++
	}
	for _, st := range []*Type{inner, item, params} {
		for i, off := range fieldOffsets(st) {
			want(fmt.Sprintf("__builtin_offsetof(%s, %s) == %d", st.Name, st.Fields[i].Name, off))
		}
		size, _ := layout(st)
		want(fmt.Sprintf("sizeof(%s) == %d", st.Name, size))
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "layout.cl")
	if err := os.WriteFile(file, []byte(b.String()), 0o666); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(clang, "-x", "cl", "-cl-std=CL1.2", "-Xclang", "-finclude-default-header", "-fsyntax-only", "-Werror", file).CombinedOutput()
	if err != nil {
		t.Fatalf("clang: %v\n%s\n%s", err, out, b.String())
	}
	if !strings.Contains(src, "__kernel __attribute__((reqd_work_group_size(64, 1, 1))) void fgo_k(__global fgo_Item* r_items, __global const fgo_k_params* fgo_params)") {
		t.Errorf("kernel signature not found in\n%s", src)
	}
}

// TestOpenCLShader checks that shaders have no OpenCL code.
func TestOpenCLShader(t *testing.T) {
	if src := OpenCL(&Func{Name: "fgo_v", Entry: true, Stage: Vertex}); src != "" {
		t.Errorf("OpenCL(vertex shader) = %q, want none", src)
	}
}
