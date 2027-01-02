// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"internal/abi"
	"strings"
	"testing"
)

const metalDoubleMSL = `#include <metal_stdlib>
using namespace metal;
kernel void fgo_double(device float* a [[buffer(0)]], uint i [[thread_position_in_grid]]) {
	a[i] *= 2;
}
`

const metalShaderMSL = `#include <metal_stdlib>
using namespace metal;
vertex float4 fgo_vert(uint i [[vertex_id]]) { return float4(0, 0, 0, 1); }
`

func metalDeviceForTest(t *testing.T) *metalDevice {
	t.Helper()
	if _, err := Metal(); err != nil {
		t.Skip(err)
	}
	defer autoreleasePool()()
	dev := ccall(abi.FuncPCABI0(fgo_gpu_MTLCreateSystemDefaultDevice_trampoline))
	return &metalDevice{dev: dev, queue: msg(dev, "newCommandQueue"), pipelines: map[*program]uintptr{}, renders: map[renderKey]uintptr{}, depths: map[Compare]uintptr{}}
}

// TestMetalErrorPaths checks the Metal device's error paths, which
// release what they made and drain their autorelease pools, and its
// success path, many times over, so a double release or a pool popped on
// the wrong thread crashes the test.
func TestMetalErrorPaths(t *testing.T) {
	m := metalDeviceForTest(t)
	bad := &program{name: "bad", stage: "kernel", entry: "fgo_bad", fields: map[string]string{"msl": "kernel void fgo_bad( {"}}
	noEntry := &program{name: "noentry", stage: "kernel", entry: "fgo_missing", fields: map[string]string{"msl": metalDoubleMSL}}
	good := &program{name: "double", stage: "kernel", entry: "fgo_double", workgroup: [3]uint32{4, 1, 1},
		args: []argLayout{{buffer: true, binding: 0, elemSize: 4}}, fields: map[string]string{"msl": metalDoubleMSL}}
	vert := &program{name: "vert", stage: "vertex", entry: "fgo_vert", fields: map[string]string{"msl": metalShaderMSL}}
	for i := 0; i < 20; i++ {
		if err := m.compile(bad); err == nil || !strings.Contains(err.Error(), "compiling bad for Metal") {
			t.Fatalf("compile(bad) = %v", err)
		}
		if err := m.run(bad, Threads(1), nil, nil); err == nil {
			t.Fatalf("run(bad) succeeded")
		}
		if err := m.compile(noEntry); err == nil || !strings.Contains(err.Error(), "no Metal function fgo_missing") {
			t.Fatalf("compile(noEntry) = %v", err)
		}
		if err := m.compile(good); err != nil {
			t.Fatal(err)
		}
		a := []float32{1, 2, 3, 4, 5, 6, 7, 8}
		if err := m.run(good, Size{2, 1, 1}, []arg{argOf(&a)}, nil); err != nil {
			t.Fatal(err)
		}
		for j, v := range a {
			if v != float32(2*(j+1)) {
				t.Fatalf("a = %v", a)
			}
		}
		// The vertex function compiles, then the fragment shader fails.
		if _, err := m.renderPipeline(&Pipeline{vertex: vert, fragment: bad}, i%2 == 0, BlendNone); err == nil {
			t.Fatalf("renderPipeline with a bad fragment shader succeeded")
		}
	}
}
