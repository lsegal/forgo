// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu_test

import (
	"bytes"
	"encoding/binary"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"cmd/compile/internal/fgogpu"
)

func TestParseDirective(t *testing.T) {
	for _, tt := range []struct {
		text string
		wg   [3]int
		err  string
	}{
		{"fgo:kernel", [3]int{64, 1, 1}, ""},
		{"fgo:kernel workgroup(256)", [3]int{256, 1, 1}, ""},
		{"fgo:kernel workgroup(8, 8)", [3]int{8, 8, 1}, ""},
		{"fgo:kernel workgroup(4,4,4)", [3]int{4, 4, 4}, ""},
		{"fgo:kernel workgroup(0)", [3]int{}, "workgroup size x = 0 must be at least 1"},
		{"fgo:kernel workgroup(2048)", [3]int{}, "workgroup size x = 2048 exceeds the limit of 1024"},
		{"fgo:kernel workgroup(1, 1, 65)", [3]int{}, "workgroup size z = 65 exceeds the limit of 64"},
		{"fgo:kernel workgroup(64, 32)", [3]int{}, "workgroup has 2048 invocations, more than the limit of 1024"},
		{"fgo:kernel workgroup(1, 2, 3, 4)", [3]int{}, "at most 3 allowed"},
		{"fgo:kernel workgroup(n)", [3]int{}, `workgroup size "n" is not an integer`},
		{"fgo:kernel threads(4)", [3]int{}, "malformed //fgo:kernel directive"},
		{"fgo:vertex workgroup(4)", [3]int{}, "//fgo:vertex takes no workgroup size"},
		{"fgo:fragment group(0) binding(4)", [3]int{64, 1, 1}, ""},
		{"fgo:fragment binding(tex=3) group(u=2)", [3]int{64, 1, 1}, ""},
		{"fgo:fragment group(4)", [3]int{}, "group 4 is out of range; WebGPU and Vulkan guarantee groups 0 to 3"},
		{"fgo:fragment binding(1000)", [3]int{}, "binding 1000 is out of range"},
		{"fgo:fragment binding(-1)", [3]int{}, `binding "-1" is not a non-negative integer`},
		{"fgo:fragment group(0) group(1)", [3]int{}, "//fgo:fragment sets the group twice"},
		{"fgo:fragment binding(u=1) binding(u=2)", [3]int{}, "//fgo:fragment sets the binding of u twice"},
		{"fgo:vertex set(0)", [3]int{}, "malformed //fgo:vertex directive"},
		{"fgo:vertex group(0", [3]int{}, "malformed //fgo:vertex directive"},
		{"fgo:kernel group(0)", [3]int{}, "malformed //fgo:kernel directive"},
	} {
		d, ok, err := fgogpu.ParseDirective(tt.text)
		if !ok {
			t.Errorf("%q: not recognized", tt.text)
			continue
		}
		if tt.err != "" {
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("%q: error %v, want %q", tt.text, err, tt.err)
			}
			continue
		}
		if err != nil || d.Workgroup != tt.wg {
			t.Errorf("%q: got %v, %v; want %v", tt.text, d.Workgroup, err, tt.wg)
		}
	}
	d, _, err := fgogpu.ParseDirective("fgo:fragment group(0) binding(tex=3) binding(4) group(u=2)")
	if err != nil || d.Group != 0 || d.Binding != 4 || d.ParamBinding["tex"] != 3 || d.ParamGroup["u"] != 2 || len(d.ParamBinding) != 1 || len(d.ParamGroup) != 1 {
		t.Errorf("group and binding: got %+v, %v", d, err)
	}
	if d, _, _ := fgogpu.ParseDirective("fgo:vertex"); d.Group != -1 || d.Binding != -1 {
		t.Errorf("no group or binding: got %+v", d)
	}
	if _, ok, _ := fgogpu.ParseDirective("fgo:nogc"); ok {
		t.Errorf("fgo:nogc recognized as a GPU directive")
	}
}

// TestGPUErrors checks that GPU code using what a GPU cannot run, host
// code passing host values to GPU functions or using them as values, and
// mismatched shader stages are compile errors at the right lines.
func TestGPUErrors(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	t.Run("subset", func(t *testing.T) {
		t.Parallel()
		expectErrors(t, `package main

import (
	"fgo/gpu"
	"math"
)

type Node struct{ Next *Node }

var counter float32

type Shape interface{ Area() float32 }

func fact(n int) int {
	if n <= 1 {
		return 1
	}
	return n * fact(n-1) // ERROR "recursive call to fact: recursion is not supported in GPU code"
}

//fgo:kernel workgroup(64)
func bad(out gpu.Buffer[float32], ch chan int, s Shape) { // ERROR "parameter ch of GPU kernel bad: channels are not supported in GPU code"
	_ = s
}

//fgo:kernel
func body(out gpu.Buffer[float32], n int32) {
	i := gpu.GlobalInvocationID.X
	p := new(Node) // ERROR "allocation (new) is not supported in GPU code"
	_ = p
	xs := make([]float32, 4) // ERROR "allocation (make) is not supported in GPU code"
	_ = xs
	go func() {}() // ERROR "goroutines are not supported in GPU code"
	c := make(chan int) // ERROR "allocation (make) is not supported in GPU code"
	_ = c
	var sh Shape // ERROR "interfaces are not supported in GPU code"
	_ = sh
	_ = fact(int(n))
	f := fact // ERROR "func values are not supported in GPU code"
	_ = f
	out[i] = counter // ERROR "package variable counter cannot be used in GPU code"
	out[i] = float32(math.Pi) // ok: a constant
	v := float64(out[i]) // ERROR "float64 is not supported in GPU code (use float32)"
	_ = v
	s := "x" // ERROR "strings are not supported in GPU code"
	_ = s
	q := &Node{} // ERROR "allocation is not supported in GPU code"
	_ = q
	defer fact(1) // ERROR "defer is not supported in GPU code"
	m := map[int]int{} // ERROR "maps are not supported in GPU code"
	_ = m
	switch (gpu.Vec4[float32]{}) { // ERROR "a switch in GPU code can only compare bool, integer and float values, not vector values"
	}
	gpu.GlobalInvocationID.X = 1 // ERROR "gpu.GlobalInvocationID is read-only"
	out[i] = gpu.FragCoord.X // ERROR "gpu.FragCoord is only available in a fragment"
	panic("no") // ERROR "panic is not supported in GPU code"
}

type Vec3s struct{ V gpu.Vec3[float32] }

//fgo:kernel
func layouts(a gpu.Buffer[gpu.Vec3[float32]]) { // ERROR "a Vec3 takes 16 bytes in a GPU array but 12 in Go"
}

type Mixed struct {
	A float32
	B gpu.Vec2[float32]
}

//fgo:kernel
func layouts2(b gpu.Buffer[Mixed]) { // ERROR "field B is at offset 8 on the GPU but 4 in Go"
}

type Normals struct {
	N gpu.Mat3
	W float32
}

//fgo:kernel
func layouts3(a gpu.Buffer[gpu.Mat3]) { // ERROR "a Mat3 takes 48 bytes on the GPU but 36 in Go"
}

//fgo:kernel
func layouts4(a gpu.Buffer[Normals]) { // ERROR "a Mat3 takes 48 bytes on the GPU but 36 in Go"
}

//fgo:kernel
func layouts5(a gpu.Buffer[gpu.Mat2], b gpu.Buffer[gpu.Mat4]) {
	m := gpu.Mat3{}
	_ = m.Cols // ERROR "a gpu.Mat3's Cols can only be indexed in GPU code"
	var cols [2]gpu.Vec2[float32]
	_ = gpu.Mat2{Cols: cols} // ERROR "a gpu.Mat2 literal in GPU code must list its columns"
}

//fgo:kernel
func results() int { // ERROR "a GPU kernel cannot return results"
	return 0
}

//fgo:kernel workgroup(2048)
func toobig() {} // ERROR "workgroup size x = 2048 exceeds the limit of 1024"

func main() {}
`)
	})

	t.Run("uniformity", func(t *testing.T) {
		t.Parallel()
		expectErrors(t, `package main

import "fgo/gpu"

func sync() {
	gpu.Barrier() // ERROR "gpu.Barrier must be reached by every invocation of the workgroup, but it is in non-uniform control flow (in sync, called at line 113): the if at line 112 depends on gpu.LocalInvocationID"
}

func syncIf(n uint32) {
	if n > 2 {
		gpu.Barrier() // ERROR "(in syncIf, called at line 115): the if at line 10 depends on gpu.GlobalInvocationID"
	}
}

func syncReady() bool {
	gpu.Barrier() // ERROR "(in syncReady, called at line 116): the right operand of && at line 116 depends on gpu.LocalInvocationID"
	return true
}

func outer(n uint32) {
	inner(n)
}

func inner(n uint32) {
	for k := uint32(0); k < n; k++ {
		gpu.Barrier() // ERROR "(in inner, called at line 21) (in outer, called at line 119): the for loop at line 25 depends on data read from a gpu.Buffer"
	}
}

func first(b gpu.Buffer[float32]) float32 { return b[0] }

// twice returns a uniform value from a non-uniform argument.
func twice(x uint32) uint32 { return 2 }

//fgo:kernel workgroup(64)
func early(out gpu.Buffer[float32]) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(out)) {
		return
	}
	gpu.Barrier() // ERROR "non-uniform control flow: the if at line 38 depends on gpu.GlobalInvocationID"
}

//fgo:kernel workgroup(64)
func loopCond(out gpu.Buffer[float32]) {
	for j := gpu.LocalInvocationID.X; j < 64; j++ {
		gpu.Barrier() // ERROR "non-uniform control flow: the for loop at line 46 depends on gpu.LocalInvocationID"
	}
}

//fgo:kernel workgroup(64)
func loopRange(out gpu.Buffer[float32]) {
	for range gpu.LocalInvocationID.X {
		gpu.Barrier() // ERROR "non-uniform control flow: the for loop at line 53 depends on gpu.LocalInvocationID"
	}
}

//fgo:kernel workgroup(64)
func loopBreak(out gpu.Buffer[float32], n uint32) {
	for k := uint32(0); k < n; k++ {
		if k == gpu.LocalInvocationID.X {
			break
		}
		gpu.Barrier() // ERROR "non-uniform control flow: the if at line 61 depends on gpu.LocalInvocationID"
	}
}

//fgo:kernel workgroup(64)
func loopContinue(out gpu.Buffer[float32], n uint32) {
	for k := uint32(0); k < n; k++ {
		gpu.Barrier() // ERROR "non-uniform control flow: the if at line 72 depends on data read from a gpu.Buffer"
		if out[k] == 0 {
			continue
		}
		out[k] = 1
	}
}

//fgo:kernel workgroup(64)
func loopReturn(out gpu.Buffer[float32], n uint32) {
	for k := uint32(0); k < n; k++ {
		if out[k] == 0 {
			return
		}
	}
	gpu.Barrier() // ERROR "non-uniform control flow: the if at line 82 depends on data read from a gpu.Buffer"
}

//fgo:kernel workgroup(64)
func derived(out gpu.Buffer[float32], flags gpu.Buffer[uint32], n uint32) {
	lid := gpu.LocalInvocationID.X
	half := lid / 2
	if half+n > 3 {
		gpu.Barrier() // ERROR "the if at line 93 depends on gpu.LocalInvocationID"
	}
	if out[lid] > 0 {
		gpu.Barrier() // ERROR "the if at line 96 depends on data read from a gpu.Buffer"
	}
	m := uint32(0)
	if lid > 0 {
		m = 1
	}
	if m == 1 {
		gpu.Barrier() // ERROR "the if at line 103 depends on a value assigned where the if at line 100 depends on gpu.LocalInvocationID"
	}
	if first(out) > 0 {
		gpu.Barrier() // ERROR "the if at line 106 depends on data read from a gpu.Buffer"
	}
	if gpu.AtomicAdd(flags, 0, 1) == 0 {
		gpu.Barrier() // ERROR "the if at line 109 depends on gpu.AtomicAdd's result"
	}
	if lid < 2 {
		sync()
	}
	syncIf(gpu.GlobalInvocationID.X)
	if lid > 1 && syncReady() {
		out[0] = 1
	}
	outer(flags[0])
}

//fgo:kernel workgroup(64)
func uniform(out gpu.Buffer[float32], n uint32) {
	lid := gpu.LocalInvocationID.X
	wid := gpu.WorkgroupID.X
	if n > 4 || uint32(len(out)) < 64 || wid == 3 {
		gpu.Barrier() // ok: kernel parameters, lengths and the workgroup ID are uniform
	}
	if n == 0 {
		return // ok: a uniform early return
	}
	v := float32(0)
	if lid < uint32(len(out)) {
		v = out[lid]
	}
	gpu.Barrier() // ok: control flow reconverges after the if
	for k := uint32(0); k < n; k++ {
		if lid == k {
			v += 1
		}
		gpu.Barrier() // ok: the loop condition is uniform
	}
	for range 4 {
		gpu.Barrier()
	}
	for j := lid; j < uint32(len(out)); j += 64 {
		if out[j] < 0 {
			break
		}
		out[j] = 0
	}
	gpu.Barrier() // ok: control flow reconverges after a loop that cannot return
	if n > 1 {
		for range lid {
			v += 1
		}
	}
	gpu.Barrier()
	sync()
	syncIf(n)
	if twice(lid) > 2 {
		gpu.Barrier() // ok: twice's result does not depend on its argument
	}
	if wid == 0 && syncReady() {
		out[lid] = v
	}
}

func main() {}
`)
	})

	t.Run("sample uniformity", func(t *testing.T) {
		t.Parallel()
		expectErrors(t, `package main

import "fgo/gpu"

type Vary struct{ UV gpu.Vec2[float32] }

type Uni struct{ On uint32 }

// far returns a value as non-uniform as its argument.
func far(uv gpu.Vec2[float32]) bool { return uv.X > .9 }

//fgo:fragment
func frag(v Vary, t gpu.Texture2D, s gpu.Sampler) gpu.Vec4[float32] {
	if v.UV.X > .5 {
		return gpu.Sample(t, s, v.UV) // ERROR "gpu.Sample must be called in uniform control flow, where neighboring fragments run it too to pick the texture's mip level, but it is in non-uniform control flow: the if at line 14 depends on the fragment shader's varyings; call gpu.Sample before the condition and use its result there"
	}
	return gpu.Vec4[float32]{}
}

//fgo:fragment
func fragEarly(v Vary, t gpu.Texture2D, s gpu.Sampler) gpu.Vec4[float32] {
	uv := v.UV.Scale(2)
	if uv.Y < 0 {
		return gpu.Vec4[float32]{}
	}
	return gpu.Sample(t, s, v.UV) // ERROR "the if at line 23 depends on the fragment shader's varyings"
}

//fgo:fragment
func fragTexel(v Vary, t gpu.Texture2D, s gpu.Sampler, b gpu.Buffer[float32]) gpu.Vec4[float32] {
	c := gpu.Sample(t, s, v.UV)
	for i := float32(0); i < c.X; i++ {
		c = gpu.Sample(t, s, v.UV) // ERROR "the for loop at line 32 depends on a texel read with gpu.Sample"
	}
	if b[0] > 0 {
		c = gpu.Sample(t, s, v.UV) // ERROR "the if at line 35 depends on data read from a gpu.Buffer"
	}
	if gpu.FragCoord.X > 4 {
		c = gpu.Sample(t, s, v.UV) // ERROR "the if at line 38 depends on gpu.FragCoord"
	}
	if far(v.UV) {
		c = gpu.Sample(t, s, v.UV) // ERROR "the if at line 41 depends on the fragment shader's varyings"
	}
	return c
}

//fgo:fragment
func fragOK(v Vary, u Uni, t gpu.Texture2D, s gpu.Sampler) gpu.Vec4[float32] {
	c := gpu.Sample(t, s, v.UV) // ok: before the condition
	d := gpu.Sample(t, s, gpu.Vec2[float32]{v.UV.Y, v.UV.X})
	if u.On != 0 {
		c = gpu.Sample(t, s, gpu.Vec2[float32]{d.X, d.Y}) // ok: a uniform struct is uniform
	}
	if v.UV.X > .5 || far(v.UV) {
		c = d // ok: uses a result sampled before the condition
	}
	return c
}

func main() {}
`)
	})

	t.Run("host", func(t *testing.T) {
		t.Parallel()
		expectErrors(t, `package main

import "fgo/gpu"

//fgo:kernel
func saxpy(out gpu.Buffer[float32], a float32, x, y gpu.Buffer[float32]) {
	i := gpu.GlobalInvocationID.X
	if i < uint32(len(out)) {
		out[i] = a*x[i] + y[i]
	}
}

func notKernel(out gpu.Buffer[float32]) {}

func main() {
	host := make([]float32, 4)
	buf := gpu.NewBuffer[float32](4)
	dev := gpu.CPU()
	_ = gpu.Launch4(dev, gpu.Threads(4), saxpy, buf, 2, buf, buf) // ok
	_ = gpu.Launch4(dev, gpu.Threads(4), saxpy, host, 2, buf, buf) // ERROR "cannot pass a value of type []float32 as parameter out (gpu.Buffer[float32]) of GPU kernel saxpy; convert it with gpu.Buffer[float32](...)"
	_ = gpu.Launch1(dev, gpu.Threads(4), notKernel, buf) // ERROR "the kernel argument of gpu.Launch1 must be a //fgo:kernel function of this package"
	saxpy(buf, 1, buf, buf) // ERROR "GPU kernel saxpy can only be launched with gpu.LaunchN"
	f := saxpy // ERROR "GPU kernel saxpy can only be launched with gpu.LaunchN"
	_ = f
}
`)
	})

	t.Run("stages", func(t *testing.T) {
		t.Parallel()
		expectErrors(t, `package main

import "fgo/gpu"

type VaryingA struct{ Color gpu.Vec4[float32] }

type VaryingB struct{ UV gpu.Vec2[float32] }

type Bad struct{ N bool }

//fgo:vertex
func vertA(pos gpu.Vec3[float32]) (gpu.Vec4[float32], VaryingA) {
	return gpu.Vec4[float32]{pos.X, pos.Y, pos.Z, 1}, VaryingA{}
}

//fgo:vertex
func vertNone(pos gpu.Vec3[float32]) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{pos.X, pos.Y, pos.Z, 1}
}

//fgo:vertex
func vertBad(pos gpu.Vec3[float32]) (gpu.Vec4[float32], Bad) { // ERROR "varying N must be a float32, int32 or uint32, or a vector of them"
	return gpu.Vec4[float32]{}, Bad{}
}

//fgo:fragment
func fragB(v VaryingB) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{v.UV.X, v.UV.Y, 0, 1}
}

//fgo:fragment
func fragA(v VaryingA) gpu.Vec4[float32] {
	return v.Color
}

//fgo:fragment
func fragNoReturn(v VaryingA) float32 { // ERROR "a fragment shader returns its color, a gpu.Vec4[float32]"
	return 0
}

//fgo:fragment
func fragBarrier(v VaryingA) gpu.Vec4[float32] {
	gpu.Barrier() // ERROR "gpu.Barrier is only available in a kernel"
	return v.Color
}

type Uni struct{ Scale float32 }

//fgo:fragment
func fragU(v VaryingA, u Uni, tex gpu.Texture2D, samp gpu.Sampler) gpu.Vec4[float32] {
	return gpu.Sample(tex, samp, gpu.Vec2[float32]{u.Scale, 0}).Mul(v.Color)
}

//fgo:fragment binding(samp=0)
func fragClash(v VaryingA, u Uni, tex gpu.Texture2D, samp gpu.Sampler) gpu.Vec4[float32] { // ERROR "parameters u and samp of fragment shader fragClash both use group 1, binding 0"
	return v.Color
}

//fgo:fragment group(0) binding(nope=1)
func fragNope(v VaryingA) gpu.Vec4[float32] { // ERROR "the directive of fragment shader fragNope places nope, which is not one of its uniform struct, gpu.Buffer, texture or sampler parameters"
	return v.Color
}

//fgo:vertex binding(pos=1)
func vertAttrBinding(pos gpu.Vec3[float32]) gpu.Vec4[float32] { // ERROR "the directive of vertex shader vertAttrBinding places pos"
	return gpu.Vec4[float32]{pos.X, pos.Y, pos.Z, 1}
}

//fgo:fragment group(u=0) group(tex=0) binding(tex=0)
func fragGroups(v VaryingA, u Uni, tex gpu.Texture2D) gpu.Vec4[float32] { // ERROR "parameters u and tex of fragment shader fragGroups both use group 0, binding 0"
	return v.Color
}

//fgo:vertex
func vertInt(n gpu.Vec2[int]) gpu.Vec4[float32] { // ERROR "vertex attribute n takes 16 bytes in Go but 8 on the GPU"
	return gpu.Vec4[float32]{}
}

func main() {
	_, _ = gpu.NewPipeline(vertA, fragA) // ok
	_, _ = gpu.NewPipeline(vertA, fragB) // ERROR "vertex shader vertA writes varyings VaryingA, but fragment shader fragB reads VaryingB"
	_, _ = gpu.NewPipeline(vertNone, fragA) // ERROR "fragment shader fragA reads varyings VaryingA, but vertex shader vertNone writes none"
	_, _ = gpu.NewPipeline(fragA, vertA) // ERROR "the first argument of gpu.NewPipeline must be a //fgo:vertex function of this package"

	pos := gpu.NewBuffer[gpu.Vec3[float32]](3)
	host := make([]gpu.Vec3[float32], 3)
	var tex gpu.Texture2D
	_ = gpu.VertexArgs(vertA, pos) // ok
	_ = gpu.FragmentArgs(fragA) // ok
	_ = gpu.FragmentArgs(fragU, Uni{2}, tex, gpu.Sampler{Filter: gpu.Linear}) // ok
	_ = gpu.VertexArgs(vertA, host) // ERROR "vertex attribute pos (gpu.Vec3[float32]) of vertex shader vertA is bound to a gpu.Buffer[gpu.Vec3[float32]], not a value of type []gpu.Vec3[float32]"
	_ = gpu.VertexArgs(vertA, gpu.NewBuffer[gpu.Vec4[float32]](3)) // ERROR "not a value of type gpu.Buffer[gpu.Vec4[float32]]"
	_ = gpu.VertexArgs(vertA) // ERROR "gpu.VertexArgs(vertA, ...) needs 1 arguments after the shader, one for each of its parameters (pos), but has 0"
	_ = gpu.FragmentArgs(fragA, pos) // ERROR "needs 0 arguments after the shader"
	_ = gpu.FragmentArgs(fragU, tex, tex, gpu.Sampler{}) // ERROR "cannot bind a value of type gpu.Texture2D to parameter u (Uni) of GPU fragment shader fragU"
	_ = gpu.VertexArgs(fragA) // ERROR "the first argument of gpu.VertexArgs must be a //fgo:vertex function of this package"
	args := []any{pos}
	_ = gpu.VertexArgs(vertA, args...) // ERROR "gpu.VertexArgs needs the arguments of vertex shader vertA listed one by one"
	f := fragA // ERROR "GPU fragment shader fragA can only be passed to gpu.NewPipeline, gpu.VertexArgs, gpu.FragmentArgs"
	_ = f
}
`)
	})

	t.Run("fragment-only", func(t *testing.T) {
		t.Parallel()
		expectErrors(t, `package main

import "fgo/gpu"

type V struct{ T float32 }

// edge is lowered for fragOK first, then reused for vertEdge and
// kernEdge.
func edge(x float32) float32 { return gpu.Fwidth(x) } // ERROR "gpu.Fwidth is only available in a fragment shader"

func drop() {
	gpu.Discard() // ERROR "gpu.Discard is only available in a fragment shader"
}

func vertOnly(x float32) float32 {
	return gpu.Dpdy(x) // ERROR "gpu.Dpdy is only available in a fragment shader"
}

//fgo:fragment
func fragOK(v V) gpu.Vec4[float32] {
	w := edge(v.T)
	if v.T < 0 {
		drop()
	}
	return gpu.Vec4[float32]{X: w}
}

//fgo:vertex
func vertEdge(pos gpu.Vec2[float32]) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{X: pos.X + vertOnly(pos.Y)}
}

//fgo:vertex
func vertDirect(pos gpu.Vec2[float32]) gpu.Vec4[float32] {
	if pos.X < 0 {
		gpu.Discard() // ERROR "gpu.Discard is only available in a fragment shader"
	}
	return gpu.Vec4[float32]{X: gpu.Fwidth(pos.X)} // ERROR "gpu.Fwidth is only available in a fragment shader"
}

//fgo:vertex
func vertHelper(pos gpu.Vec2[float32]) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{X: edge(pos.X)}
}

//fgo:kernel
func kernEdge(out gpu.Buffer[float32]) {
	i := gpu.GlobalInvocationID.X
	out[i] = edge(out[i])
	drop()
}

//fgo:kernel
func kernDirect(out gpu.Buffer[float32]) {
	out[0] = gpu.Dpdx(out[0]) // ERROR "gpu.Dpdx is only available in a fragment shader"
	gpu.Discard() // ERROR "gpu.Discard is only available in a fragment shader"
}

func main() {}
`)
	})

	t.Run("textures", func(t *testing.T) {
		t.Parallel()
		expectErrors(t, `package main

import "fgo/gpu"

type Vary struct{ UV gpu.Vec2[float32] }

func sampleIt(t gpu.Texture2D, s gpu.Sampler, uv gpu.Vec2[float32]) gpu.Vec4[float32] {
	return gpu.Sample(t, s, uv) // ERROR "gpu.Sample is only available in a fragment shader, but sampleIt is called from the vertex shader vert (use gpu.SampleLevel)"
}

func sampleK(t gpu.Texture2D, s gpu.Sampler, uv gpu.Vec2[float32]) gpu.Vec4[float32] {
	return gpu.Sample(t, s, uv) // ERROR "gpu.Sample is only available in a fragment shader, but sampleK is called from the kernel kern (use gpu.SampleLevel)"
}

func level(t gpu.Texture2D, s gpu.Sampler, uv gpu.Vec2[float32]) gpu.Vec4[float32] {
	return gpu.SampleLevel(t, s, uv, 0)
}

func through(t gpu.Texture2D, s gpu.Sampler, uv gpu.Vec2[float32]) gpu.Vec4[float32] {
	return level(t, s, uv).Add(sampleIt(t, s, uv))
}

//fgo:fragment
func frag(v Vary, t gpu.Texture2D, s gpu.Sampler) gpu.Vec4[float32] {
	return sampleIt(t, s, v.UV) // ok: a fragment shader
}

//fgo:vertex
func vert(pos gpu.Vec2[float32], t gpu.Texture2D, s gpu.Sampler) gpu.Vec4[float32] {
	return through(t, s, pos)
}

func maybe(t gpu.Texture2D, s gpu.Sampler, uv gpu.Vec2[float32]) gpu.Vec4[float32] {
	if uv.X > .5 {
		return gpu.Sample(t, s, uv) // ERROR "gpu.Sample must be called in uniform control flow, where neighboring fragments run it too to pick the texture's mip level, but it is in non-uniform control flow (in maybe, called at"
	}
	return gpu.SampleLevel(t, s, uv, 0) // ok: an explicit level
}

//fgo:fragment
func fragMaybe(v Vary, t gpu.Texture2D, s gpu.Sampler) gpu.Vec4[float32] {
	return maybe(t, s, v.UV)
}

//fgo:vertex
func vertDirect(pos gpu.Vec2[float32], t gpu.Texture2D, s gpu.Sampler) gpu.Vec4[float32] {
	return gpu.Sample(t, s, pos) // ERROR "gpu.Sample is only available in a fragment shader (use gpu.SampleLevel)"
}

//fgo:kernel
func kern(out gpu.Buffer[gpu.Vec4[float32]], t gpu.Texture2D, s gpu.Sampler) {
	i := gpu.GlobalInvocationID.X
	size := gpu.TextureSize(t, 0)
	out[i] = gpu.Load(t, gpu.Vec2[int32]{int32(i) % size.X, 0}, 0).Add(level(t, s, gpu.Vec2[float32]{})).Add(sampleK(t, s, gpu.Vec2[float32]{}))
}

func main() {}
`)
	})

	t.Run("derivative-uniformity", func(t *testing.T) {
		t.Parallel()
		expectErrors(t, `package main

import "fgo/gpu"

type V struct {
	UV gpu.Vec2[float32]
	T  float32
}

type U struct{ K float32 }

func slope(x float32) float32 {
	return gpu.Fwidth(x) // ERROR "gpu.Fwidth takes a derivative from neighboring invocations, so it must be in uniform control flow, but it is not (in slope, called at line 26): the if at line 25 depends on gpu.FragCoord"
}

//fgo:fragment
func fragCond(v V, u U, tex gpu.Texture2D, samp gpu.Sampler) gpu.Vec4[float32] {
	a := gpu.Fwidth(v.T) // ok: uniform control flow
	if u.K > 0 {
		a += gpu.Dpdx(v.T) // ok: a uniform block is uniform
	}
	if v.T > .5 {
		a += gpu.Dpdx(v.UV.X) // ERROR "gpu.Dpdx takes a derivative from neighboring invocations, so it must be in uniform control flow, but it is not: the if at line 22 depends on the fragment shader's varyings; take the derivative before the condition and use its result there"
	}
	if gpu.FragCoord.X > 3 {
		a += slope(a)
	}
	for k := float32(0); k < v.T; k++ {
		a += gpu.Dpdy(a) // ERROR "the for loop at line 28 depends on the fragment shader's varyings"
	}
	if gpu.Sample(tex, samp, v.UV).X > 0 {
		a += gpu.Dpdy(a) // ERROR "the if at line 31 depends on a texel read with gpu.Sample"
	}
	return gpu.Vec4[float32]{X: a}
}

//fgo:fragment
func fragKill(v V, u U) gpu.Vec4[float32] {
	d := gpu.Dpdy(v.T) // ok: before the discard
	if u.K < 0 {
		gpu.Discard() // ok: a uniform discard
	}
	d += gpu.Dpdy(v.T)
	if v.T < 0 {
		gpu.Discard()
	}
	d += gpu.Fwidth(v.T) // ERROR "the gpu.Discard at line 45 may have stopped other invocations, because the if at line 44 depends on the fragment shader's varyings"
	return gpu.Vec4[float32]{X: d}
}

func main() {}
`)
	})

	t.Run("discard-is-not-return", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		src := "package main\n\nimport \"fgo/gpu\"\n\ntype V struct{ T float32 }\n\n//fgo:fragment\nfunc frag(v V) gpu.Vec4[float32] {\n\tgpu.Discard()\n}\n\nfunc main() {}\n"
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module errs\n\ngo 1.27\n"), 0o666); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(src), 0o666); err != nil {
			t.Fatal(err)
		}
		cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-o", os.DevNull, ".")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err == nil || !bytes.Contains(out, []byte("main.fgo:10:1: missing return")) {
			t.Errorf("build: %v, want a missing return error:\n%s", err, out)
		}
	})
}

// TestGPUStageIOErrors checks flat varyings, the InstanceIndex and
// FrontFacing built-ins and the struct results of fragment shaders.
func TestGPUStageIOErrors(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()
	// The source uses ' for the backquotes of struct tags.
	expectErrors(t, strings.ReplaceAll(`package main

import "fgo/gpu"

type Vary struct {
	N uint32
	K gpu.Vec2[int32]
	C gpu.Vec4[float32] 'gpu:"flat"'
	S gpu.Vec4[float32]
}

//fgo:vertex
func vert() (gpu.Vec4[float32], Vary) {
	return gpu.Vec4[float32]{}, Vary{N: gpu.InstanceIndex}
}

//fgo:fragment
func frag(v Vary) gpu.Vec4[float32] {
	return v.C
}

//fgo:vertex
func vertFlat() (gpu.Vec4[float32], struct{ C gpu.Vec4[float32] 'gpu:"flat"' }) {
	return gpu.Vec4[float32]{}, struct{ C gpu.Vec4[float32] 'gpu:"flat"' }{}
}

//fgo:fragment
func fragSmooth(v struct{ C gpu.Vec4[float32] }) gpu.Vec4[float32] {
	return v.C
}

type BadTag struct {
	C gpu.Vec4[float32] 'gpu:"smooth"'
}

//fgo:fragment
func fragBadTag(v BadTag) gpu.Vec4[float32] { // ERROR "varying C has tag gpu:"smooth"; the only tag a varying takes is gpu:"flat""
	return v.C
}

type Out struct {
	Color  gpu.Vec4[float32]
	Normal gpu.Vec4[float32]
	Depth  float32 'gpu:"depth"'
}

//fgo:fragment
func fragOut(v Vary) Out {
	if gpu.FrontFacing {
		return Out{Color: v.C, Depth: gpu.FragCoord.Z}
	}
	return Out{}
}

type TwoDepths struct {
	C gpu.Vec4[float32]
	A float32 'gpu:"depth"'
	B float32 'gpu:"depth"'
}

//fgo:fragment
func fragTwoDepths() TwoDepths { // ERROR "fragment outputs A and B are both the depth; a fragment has one depth"
	return TwoDepths{}
}

type IntDepth struct {
	C gpu.Vec4[float32]
	D uint32 'gpu:"depth"'
}

//fgo:fragment
func fragIntDepth() IntDepth { // ERROR "fragment output D is the depth, so it must be a float32, not uint32"
	return IntDepth{}
}

type Loose struct {
	C gpu.Vec4[float32]
	F float32
}

//fgo:fragment
func fragLoose() Loose { // ERROR "fragment output F must be a color, a gpu.Vec4[float32], or the depth, a float32 tagged gpu:"depth""
	return Loose{}
}

type BadOutTag struct {
	C gpu.Vec4[float32] 'gpu:"flat"'
}

//fgo:fragment
func fragBadOutTag() BadOutTag { // ERROR "fragment output C has tag gpu:"flat"; the only tag a fragment output takes is gpu:"depth""
	return BadOutTag{}
}

//fgo:fragment
func fragInstance() gpu.Vec4[float32] {
	return gpu.Vec4[float32]{X: float32(gpu.InstanceIndex)} // ERROR "gpu.InstanceIndex is only available in a vertex"
}

//fgo:vertex
func vertFacing() gpu.Vec4[float32] {
	if gpu.FrontFacing { // ERROR "gpu.FrontFacing is only available in a fragment"
		return gpu.Vec4[float32]{}
	}
	return gpu.Vec4[float32]{W: 1}
}

//fgo:vertex
func vertReads(places gpu.Buffer[gpu.Vec4[float32]]) gpu.Vec4[float32] {
	return places[gpu.InstanceIndex] // ok: vertex shaders read buffers
}

//fgo:vertex
func vertWrites(places gpu.Buffer[gpu.Vec4[float32]]) gpu.Vec4[float32] {
	places[gpu.VertexIndex] = gpu.Vec4[float32]{} // ERROR "vertex shader vertWrites cannot write to a gpu.Buffer (WebGPU only lets vertex shaders read buffers)"
	return places[0]
}

func store(b gpu.Buffer[float32], i uint32) {
	b[i] = 1 // ERROR "vertex shader vertHelperWrites cannot write to a gpu.Buffer"
}

//fgo:vertex
func vertSwitchWrites(b gpu.Buffer[float32]) gpu.Vec4[float32] {
	switch gpu.VertexIndex {
	case 0:
		b[0] = 1 // ERROR "vertex shader vertSwitchWrites cannot write to a gpu.Buffer"
	}
	return gpu.Vec4[float32]{W: 1}
}

//fgo:vertex
func vertHelperWrites(b gpu.Buffer[float32]) gpu.Vec4[float32] {
	store(b, gpu.VertexIndex)
	return gpu.Vec4[float32]{W: 1}
}

func main() {
	_, _ = gpu.NewPipeline(vert, frag) // ok
	_, _ = gpu.NewPipeline(vert, fragOut) // ok
	_, _ = gpu.NewPipeline(vertFlat, fragSmooth) // ERROR "varying C is flat in vertex shader vertFlat but interpolated in fragment shader fragSmooth; tag it gpu:"flat" in both"
}
`, "'", "`"))
}

// TestGPUSharedErrors checks that gpu.Shared is a compile error outside
// the top-level block of a kernel, and that its variables can only be
// used through V.
func TestGPUSharedErrors(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()
	expectErrors(t, `package main

import "fgo/gpu"

type Holder struct {
	S gpu.Shared[float32] // ERROR "gpu.Shared can only be used in a //fgo:kernel function"
}

func helper() float32 {
	var h gpu.Shared[float32] // ERROR "gpu.Shared can only be used in a //fgo:kernel function"
	return h.V
}

func sum(xs [4]float32) float32 { return xs[0] + xs[1] + xs[2] + xs[3] }

func take(s gpu.Shared[[4]float32]) {} // ERROR "gpu.Shared can only be used in a //fgo:kernel function"

//fgo:kernel workgroup(4)
func shared(out gpu.Buffer[float32], bad gpu.Buffer[gpu.Shared[float32]]) { // ERROR "parameter bad of GPU kernel shared: gpu.Shared can only be the type of a variable declared with var in the top-level block of a //fgo:kernel function"
}

//fgo:kernel workgroup(4)
func uses(out gpu.Buffer[float32]) {
	var tile gpu.Shared[[4]float32]
	lid := gpu.LocalInvocationID.X
	tile.V[lid] = out[lid]
	gpu.Barrier()
	out[lid] = sum(tile.V) // ok: a copy of the shared value
	copied := tile // ERROR "gpu.Shared variable tile can only be used through its V field"
	_ = copied
	if lid == 0 {
		var inner gpu.Shared[float32] // ERROR "gpu.Shared can only be the type of a variable declared with var in the top-level block of a //fgo:kernel function"
		inner.V = 1
	}
	var init gpu.Shared[float32] = gpu.Shared[float32]{} // ERROR "gpu.Shared variable init cannot have an initializer; its invocations write it"
	_ = init
	var slice gpu.Shared[[]float32] // ERROR "gpu.Shared variable slice: slices are not supported in GPU code"
	_ = slice
	_ = helper()
}

//fgo:kernel workgroup(4)
func sharedCond(out gpu.Buffer[float32]) {
	var flag gpu.Shared[uint32]
	if gpu.LocalInvocationID.X == 0 {
		flag.V = 1
	}
	gpu.Barrier()
	if flag.V == 1 {
		gpu.Barrier() // ERROR "gpu.Barrier must be reached by every invocation of the workgroup, but it is in non-uniform control flow: the if at line 49 depends on data read from gpu.Shared memory"
	}
}

//fgo:kernel workgroup(4)
func huge(out gpu.Buffer[float32]) {
	var a gpu.Shared[[4000]float32]
	var b gpu.Shared[[100]float32] // ERROR "gpu.Shared variable b makes kernel huge use 16400 bytes of workgroup memory; the limit is 16384"
	a.V[0] = b.V[0]
	out[0] = a.V[0]
}

//fgo:vertex
func vert(pos gpu.Vec3[float32]) gpu.Vec4[float32] {
	var v gpu.Shared[float32] // ERROR "gpu.Shared can only be the type of a variable declared with var in the top-level block of a //fgo:kernel function"
	_ = v.V
	return gpu.Vec4[float32]{pos.X, pos.Y, pos.Z, 1}
}

func main() {
	var s gpu.Shared[int32] // ERROR "gpu.Shared can only be used in a //fgo:kernel function"
	_ = s
	_ = Holder{}
	take(gpu.Shared[[4]float32]{}) // ERROR "gpu.Shared can only be used in a //fgo:kernel function"
}
`)
}

// expectErrors builds src, the main package, and checks that it fails
// with an error starting with "gpu: " and containing msg on each line
// marked // ERROR "msg", and with no errors on other lines.
func expectErrors(t *testing.T, src string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module errs\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(src), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-gcflags=-e", "-o", os.DevNull, ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("build succeeded, want errors:\n%s", out)
	}
	want := map[int]string{}
	for i, line := range strings.Split(src, "\n") {
		if _, msg, ok := strings.Cut(line, `// ERROR "`); ok {
			want[i+1] = strings.TrimSuffix(msg, `"`)
		}
	}
	got := map[int][]string{}
	re := regexp.MustCompile(`(?m)^\.[/\\]main\.fgo:(\d+):\d+: (.*?)\r?$`)
	for _, m := range re.FindAllStringSubmatch(string(out), -1) {
		line, _ := strconv.Atoi(m[1])
		got[line] = append(got[line], m[2])
	}
	for line, msg := range want {
		found := false
		for _, g := range got[line] {
			if strings.HasPrefix(g, "gpu: ") && strings.Contains(g, msg) {
				found = true
			}
		}
		if !found {
			t.Errorf("line %d: missing error %q; got %q", line, msg, got[line])
		}
	}
	for line, msgs := range got {
		if _, ok := want[line]; !ok {
			t.Errorf("line %d: unexpected errors %q", line, msgs)
		}
	}
	if t.Failed() {
		t.Logf("output:\n%s", out)
	}
}

// runProgram is a program with GPU functions that runs its kernels on the
// CPU device and on each GPU device there is (Metal, Vulkan, WebGPU,
// CUDA), checks the results, and, except on js/wasm, writes every GPU
// function's generated code to the current directory as NAME.spv,
// NAME.metal, NAME.EXT.glsl, NAME.wgsl and, for kernels, NAME.cl.
const runProgram = `package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"

	"fgo/gpu"
)

const scale = 2

//fgo:kernel workgroup(64)
func saxpy(out gpu.Buffer[float32], a float32, x, y gpu.Buffer[float32]) {
	i := gpu.GlobalInvocationID.X
	if i < uint32(len(out)) {
		out[i] = a*x[i] + y[i]
	}
}

type Params struct {
	Offset gpu.Vec3[float32]
	Count  int32
	M      gpu.Mat4
}

type Item struct {
	V     gpu.Vec4[float32]
	A     [3]int32
	Flags uint32
}

func clampAdd(a, b int32) (r int32) {
	r = a + b
	if r > 100 {
		r = 100
	}
	return
}

func (it Item) sum() float32 { return it.V.X + it.V.Y + it.V.Z + it.V.W }

// mix exercises the rest of the subset: structs, arrays, loops, break,
// continue, short-circuit operators, integer ops, conversions, helpers
// with named results, methods, matrices, atomics and min/max.
//
//fgo:kernel workgroup(8, 2)
func mix(items gpu.Buffer[Item], counts gpu.Buffer[uint32], p Params, k uint32) {
	id := gpu.GlobalInvocationID
	i := id.Y*8 + id.X
	if i >= uint32(len(items)) || id.X >= 8 {
		return
	}
	it := items[i]
	acc := int32(0)
	for j := 0; j < 3; j++ {
		if it.A[j] < 0 {
			continue
		}
		if acc > 50 && j == 2 {
			break
		}
		acc = clampAdd(acc, it.A[j]*scale)
	}
	for n := range p.Count {
		acc += n % 3
	}
	acc = acc<<1>>1 ^ 0 &^ 0
	it.A[0] = acc
	it.A[1] = -it.A[1]
	it.A[2] = max(it.A[2], int32(k), 7)
	w := p.M.MulVec(it.V)
	it.V = w.Add(gpu.Vec4[float32]{p.Offset.X, p.Offset.Y, p.Offset.Z, 0}).Scale(0.5)
	it.V.W = it.sum() + float32(int32(gpu.Floor(1.75)))
	it.Flags = it.Flags | uint32(gpu.Min(acc, 3))
	items[i] = it
	gpu.AtomicAdd(counts, 0, 1)
	_ = gpu.AtomicAdd(counts, 1, it.Flags)
}

// misc covers the intrinsics and operators the other kernels don't. It
// calls Barrier, so the CPU device refuses it.
//
//fgo:kernel workgroup(4, 4, 1)
func misc(out gpu.Buffer[gpu.Vec4[float32]], ints gpu.Buffer[gpu.Vec4[int32]]) {
	lid := gpu.LocalInvocationID
	wid := gpu.WorkgroupID
	i := gpu.GlobalInvocationID.Y*4 + gpu.GlobalInvocationID.X + wid.X*0
	// Barrier must be reached by every invocation (WGSL rejects it
	// after the early return below).
	gpu.Barrier()
	if i >= uint32(len(out)) {
		return
	}
	v := ints[i]
	d := v.Dot(gpu.Vec4[int32]{1, 2, 3, 4})
	w := v.Scale(2).Sub(gpu.Vec4[int32]{1, 1, 1, 1}).Div(gpu.Vec4[int32]{1, 1, 1, 1}).Mul(v)
	u := uint32(gpu.Abs(d)) >> 1 << 2
	n := gpu.Normalize(gpu.Cross(gpu.Vec3[float32]{1, 0, 0}, gpu.Vec3[float32]{0, 1, 0}))
	f := gpu.Sqrt(float32(u)) + gpu.Ceil(0.5) + gpu.Sin(0) + gpu.Cos(0) + gpu.Exp(0) + gpu.Log(1) + gpu.Pow(2, 3) + gpu.Mix(0, 1, 0.5)
	if !(f > 0) || lid.Z != 0 {
		f = -f
	}
	ints[i] = w
	out[i] = gpu.Vec4[float32]{n.X, n.Y, n.Z + float32(d%5), f + float32(^u&7)}
}

// intops covers the integer operators whose results Go defines and GPU
// languages may not: % and %= with negative operands, and shifts by 32
// or more. Each invocation takes one value and one shift count.
//
//fgo:kernel workgroup(16)
func intops(out gpu.Buffer[int32], uout gpu.Buffer[uint32], a gpu.Buffer[int32], n gpu.Buffer[uint32]) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(a)) {
		return
	}
	x, c := a[i], n[i]
	r := x
	r %= -3
	out[6*i] = x % 5
	out[6*i+1] = r
	out[6*i+2] = x % (int32(c) - 20)
	out[6*i+3] = x << c
	out[6*i+4] = x >> c
	s := x
	s >>= c
	out[6*i+5] = s ^ x<<31 ^ x>>31
	uout[3*i] = uint32(x) << c
	uout[3*i+1] = uint32(x) >> c
	u := uint32(x)
	u <<= c
	uout[3*i+2] = u ^ uint32(x)%7
}

type pair struct {
	A, B gpu.Vec2[float32]
}

func swapped(p pair) pair {
	p.A, p.B = p.B, p.A
	return p
}

func noop(x int32) {
	if x < 0 {
		return
	}
}

func dbl(x int32) int32 { return 2 * x }

// regs covers the rest of the code generation paths: run-time indexes
// into local arrays, matrices and composite values, swaps between
// variables held in registers, comparisons of booleans, a helper
// returning a struct, one returning nothing, and nested calls.
//
//fgo:kernel workgroup(16)
func regs(out gpu.Buffer[float32], flags gpu.Buffer[uint32]) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(out)) {
		return
	}
	var a [4]float32
	for j := range 4 {
		a[j] = float32(j) * 2
	}
	k := i % 4
	a[k] = a[k] + 1
	var m gpu.Mat4
	m.Cols[k] = gpu.Vec4[float32]{1, 2, 3, 4}
	m = m.Mul(m)
	v := gpu.Vec2[float32]{float32(i), 1}
	v.X, v.Y = v.Y, v.X
	p := swapped(pair{A: v, B: gpu.Vec2[float32]{3, 4}})
	odd := i%2 == 1
	big := i > 7
	noop(dbl(dbl(int32(i))))
	f := a[k] + [3]float32{5, 6, 7}[k%3] + m.Cols[k].Y + p.A.X + p.B.X
	if odd == big || !(f != f) && (odd || big) {
		flags[i] = 1
	} else {
		flags[i] = 0
	}
	out[i] = f
}

// fill writes each element's index plus one, over a 3D grid.
//
//fgo:kernel workgroup(16, 4, 2)
func fill(grid gpu.Buffer[uint32]) {
	id := gpu.GlobalInvocationID
	if id.X < 40 && id.Y < 6 && id.Z < 3 {
		i := (id.Z*6+id.Y)*40 + id.X
		grid[i] = i + 1
	}
}

// load, store, axpy and tally take gpu.Buffer parameters. axpy passes
// its buffers on to other helpers, and bufhelp calls load with different
// buffers, so each backend gets one specialization per binding.
func load(b gpu.Buffer[float32], i uint32) float32 {
	if i >= uint32(len(b)) {
		return 0
	}
	return b[i]
}

func store(b gpu.Buffer[float32], i uint32, v float32) { b[i] = v }

func axpy(dst gpu.Buffer[float32], a float32, x, y gpu.Buffer[float32], i uint32) {
	store(dst, i, a*load(x, i)+load(y, i))
}

func tally(c gpu.Buffer[uint32], v float32) {
	if v > 10 {
		gpu.AtomicAdd(c, 0, 1)
	}
}

//fgo:kernel workgroup(64)
func bufhelp(out gpu.Buffer[float32], x, y gpu.Buffer[float32], counts gpu.Buffer[uint32], a float32) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(out)) {
		return
	}
	axpy(out, a, x, y, i)
	out[i] += load(y, i+1) - load(x, i+1)
	tally(counts, out[i])
}

func runBufhelp(dev *gpu.Device) (gpu.Buffer[float32], gpu.Buffer[uint32]) {
	const n = 100
	x, y, out := gpu.NewBuffer[float32](n), gpu.NewBuffer[float32](n), gpu.NewBuffer[float32](n)
	for i := range n {
		x[i], y[i] = float32(i), float32(3*i)
	}
	counts := gpu.NewBuffer[uint32](1)
	err := gpu.Launch5(dev, gpu.Threads(n), bufhelp, out, x, y, counts, 2)
	check(err == nil, "%s: bufhelp: %v", dev, err)
	return out, counts
}

type Stat struct {
	Sum, Max float32
}

// reduce sums and takes the maximum of each workgroup's 64 elements of in
// with tree reductions in workgroup-shared memory, and writes them to
// out[2*w] and out[2*w+1] for workgroup w.
//
//fgo:kernel workgroup(64)
func reduce(out, in gpu.Buffer[float32]) {
	var sums gpu.Shared[[64]float32]
	var maxes gpu.Shared[[64]float32]
	var stat gpu.Shared[Stat]
	lid := gpu.LocalInvocationID.X
	i := gpu.GlobalInvocationID.X
	v := float32(0)
	if i < uint32(len(in)) {
		v = in[i]
	}
	sums.V[lid] = v
	maxes.V[lid] = v
	gpu.Barrier()
	for s := uint32(32); s > 0; s >>= 1 {
		if lid < s {
			sums.V[lid] += sums.V[lid+s]
			maxes.V[lid] = gpu.Max(maxes.V[lid], maxes.V[lid+s])
		}
		gpu.Barrier()
	}
	if lid == 0 {
		stat.V = Stat{Sum: sums.V[0]}
		stat.V.Max = maxes.V[0]
	}
	gpu.Barrier()
	if lid == 1 {
		// Another invocation reads what invocation 0 wrote.
		st := stat.V
		all := maxes.V
		w := gpu.WorkgroupID.X
		out[2*w] = st.Sum
		out[2*w+1] = gpu.Min(st.Max, all[0])
	}
}

// scratch uses a shared scalar without Barrier, so only the shared
// memory makes the CPU device refuse it.
//
//fgo:kernel workgroup(1)
func scratch(out gpu.Buffer[uint32]) {
	var n gpu.Shared[uint32]
	n.V = 7
	out[gpu.GlobalInvocationID.X] = n.V
}

type Uniforms struct {
	MVP  gpu.Mat4
	Tint gpu.Vec4[float32]
}

type Varying struct {
	Color gpu.Vec4[float32]
	UV    gpu.Vec2[float32]
	Depth float32
}

//fgo:vertex
func vert(pos gpu.Vec3[float32], color gpu.Vec4[float32], uv gpu.Vec2[float32], u Uniforms) (gpu.Vec4[float32], Varying) {
	p := u.MVP.MulVec(gpu.Vec4[float32]{pos.X, pos.Y, pos.Z, 1})
	return p, Varying{Color: color.Mul(u.Tint), UV: uv, Depth: p.Z + float32(gpu.VertexIndex)*0}
}

//fgo:fragment
func frag(v Varying, tex gpu.Texture2D, samp gpu.Sampler) gpu.Vec4[float32] {
	c := gpu.Sample(tex, samp, v.UV).Mul(v.Color)
	if v.Depth > 1 || gpu.FragCoord.X < 0 {
		c.W = gpu.Clamp(c.W*gpu.Length(gpu.Vec3[float32]{1, 2, 2}), 0, 1)
	}
	return c
}

type Light struct {
	Pos gpu.Vec2[float32]
	K   float32
}

// Rich has every kind of field whose std140 offset differs from its
// std430 one.
type Rich struct {
	A float32
	C gpu.Vec3[float32]
	W [8]float32
	L [2]Light
	M gpu.Mat4
	P gpu.Mat2
	Q gpu.Mat3
}

// Big is too big for a uniform buffer.
type Big struct{ W [1100]gpu.Vec4[float32] }

//fgo:vertex
func uvert(pos gpu.Vec2[float32], r Rich) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{pos.X*r.A + r.W[7] + r.L[1].K + r.C.Z, pos.Y + r.M.Cols[3].W, 0, 1}
}

//fgo:fragment group(0) binding(4) binding(samp=9)
func ufrag(v Varying, r Rich, tex gpu.Texture2D, samp gpu.Sampler) gpu.Vec4[float32] {
	return gpu.Sample(tex, samp, v.UV).Scale(r.A + r.L[0].Pos.Y + r.P.Cols[1].Y + r.Q.Cols[2].Z)
}

// Grid has nested arrays, which GLSL ES flattens.
type Grid struct {
	G [2][3]uint32
	H [2][2]gpu.Vec4[float32]
	S float32
}

func flip(m [2][3]float32) [2][3]float32 { return [2][3]float32{m[1], m[0]} }

//fgo:vertex
func nestVert(pos gpu.Vec2[float32], g Grid) gpu.Vec4[float32] {
	var a [2][3]float32
	b := [2][3]float32{{1, 2, 3}, {4, 5, 6}}
	i := gpu.VertexIndex % 2
	a[i] = b[1-i]
	a[1][2] += float32(g.G[i][2])
	row := a[0]
	h := g.H[1]
	c := flip(b)
	return gpu.Vec4[float32]{row[i] + a[i][gpu.VertexIndex%3] + h[0].X + c[1][0] + g.S, pos.X, pos.Y, 1}
}

//fgo:fragment binding(4)
func bigFrag(v Varying, big Big) gpu.Vec4[float32] {
	return big.W[3]
}

func f32(b []byte, off int) float32 { return math.Float32frombits(binary.LittleEndian.Uint32(b[off:])) }

// checkBindings checks the layout Bindings reports for uvert and ufrag,
// and the bytes Append writes.
func checkBindings() {
	bs, err := gpu.Bindings(uvert, gpu.WGSL)
	check(err == nil && len(bs) == 2, "Bindings(uvert): %v, %v", bs, err)
	check(bs[0].Kind == gpu.VertexAttribute && bs[0].Name == "pos" && bs[0].Binding == 0, "uvert pos: %+v", bs[0])
	r := bs[1]
	check(r.Kind == gpu.UniformBuffer && r.Name == "r" && r.Group == 0 && r.Binding == 0 && r.Size == 336, "uvert r: %+v", r)
	offs := []int{0, 16, 32, 160, 192, 256, 288}
	check(len(r.Fields) == len(offs), "uvert r fields: %+v", r.Fields)
	for i, off := range offs {
		check(r.Fields[i].Offset == off, "field %s at %d, want %d", r.Fields[i].Name, r.Fields[i].Offset, off)
	}
	w, l, m := r.Fields[2], r.Fields[3], r.Fields[4]
	check(w.Name == "W" && w.Len == 8 && w.Stride == 16 && w.Size == 128, "W: %+v", w)
	check(l.Len == 2 && l.Stride == 16 && len(l.Fields) == 2 && l.Fields[1].Name == "K" && l.Fields[1].Offset == 8, "L: %+v", l)
	check(m.Name == "M" && m.Len == 0 && m.Size == 64, "M: %+v", m)
	check(r.Fields[5].Size == 32, "P (a Mat2) takes %d bytes, want 32", r.Fields[5].Size)

	v := Rich{A: 1.5, C: gpu.Vec3[float32]{2, 3, 4}, L: [2]Light{{K: 7}, {Pos: gpu.Vec2[float32]{5, 6}, K: 8}}}
	for i := range v.W {
		v.W[i] = float32(i) + 0.25
	}
	v.M.Cols[3] = gpu.Vec4[float32]{10, 11, 12, 13}
	v.P.Cols[1] = gpu.Vec2[float32]{14, 15}
	v.Q.Cols[2] = gpu.Vec3[float32]{16, 17, 18}
	buf, err := r.Append([]byte{0xff}, v)
	check(err == nil && len(buf) == 1+336, "Append: %d bytes, %v", len(buf), err)
	buf = buf[1:]
	check(f32(buf, 0) == 1.5 && f32(buf, 24) == 4 && f32(buf, 32+7*16) == 7.25 && f32(buf, 32+16) == 1.25, "Append: A, C, W wrong: % x", buf[:160])
	check(f32(buf, 4) == 0 && f32(buf, 36) == 0, "Append: padding not zero")
	check(f32(buf, 160+16) == 5 && f32(buf, 160+16+4) == 6 && f32(buf, 160+16+8) == 8, "Append: L wrong")
	check(f32(buf, 192+48) == 10 && f32(buf, 192+60) == 13, "Append: M wrong")
	check(f32(buf, 256+16) == 14 && f32(buf, 256+20) == 15 && f32(buf, 256+8) == 0, "Append: P wrong")
	check(f32(buf, 288+32) == 16 && f32(buf, 288+40) == 18, "Append: Q wrong")
	_, err = r.Append(nil, Light{})
	check(err != nil && err.Error() == "gpu: parameter r of uvert needs a value of type main.Rich", "Append(Light): %v", err)
	_, err = bs[0].Append(nil, v)
	check(err != nil, "Append to an attribute: %v", err)

	for _, tt := range []struct {
		b                  gpu.Backend
		rBind, texB, sampB int
	}{
		{gpu.WGSL, 4, 5, 9},
		{gpu.SPIRV, 4, 5, 9},
		{gpu.GLSL, 4, 5, 9},
		{gpu.MSL, 0, 0, 0},
		{gpu.GLSLES, 0, 1, 2},
	} {
		bs, err := gpu.Bindings(ufrag, tt.b)
		check(err == nil && len(bs) == 4, "Bindings(ufrag, %v): %v", tt.b, err)
		check(bs[0].Kind == gpu.Varyings, "ufrag v: %+v", bs[0])
		check(bs[1].Kind == gpu.UniformBuffer && bs[1].Binding == tt.rBind, "%v: ufrag r: %+v", tt.b, bs[1])
		check(bs[2].Kind == gpu.TextureBinding && bs[2].Binding == tt.texB, "%v: ufrag tex: %+v", tt.b, bs[2])
		check(bs[3].Kind == gpu.SamplerBinding && bs[3].Binding == tt.sampB, "%v: ufrag samp: %+v", tt.b, bs[3])
		for _, b := range bs {
			check(b.Group == 0, "%v: ufrag %s in group %d", tt.b, b.Name, b.Group)
		}
	}
	bs, err = gpu.Bindings(frag, gpu.GLSL)
	check(err == nil && bs[1].Binding == 8 && bs[2].Binding == 9, "Bindings(frag, GLSL): %+v, %v", bs, err)
	bs, err = gpu.Bindings(frag, gpu.WGSL)
	check(err == nil && bs[1].Group == 1 && bs[1].Binding == 0, "Bindings(frag, WGSL): %+v, %v", bs, err)
	_, err = gpu.Bindings(saxpy, gpu.WGSL)
	check(err != nil, "Bindings of a kernel: %v", err)

	wgsl, _ := gpu.Source(uvert, gpu.WGSL)
	check(strings.Contains(wgsl, "@group(0) @binding(0) var<uniform> r_r: "), "uvert WGSL has no uniform buffer:\n%s", wgsl)
	glsl, _ := gpu.Source(uvert, gpu.GLSL)
	check(strings.Contains(glsl, "layout(std140, binding = 0) uniform "), "uvert GLSL has no std140 block:\n%s", glsl)
	wgsl, _ = gpu.Source(ufrag, gpu.WGSL)
	check(strings.Contains(wgsl, "@group(0) @binding(4) var<uniform> r_r: "), "ufrag WGSL bindings:\n%s", wgsl)

	// A uniform struct too big for a uniform buffer is a read-only
	// storage buffer, which GLSL ES lacks.
	bs, err = gpu.Bindings(bigFrag, gpu.WGSL)
	check(err == nil && len(bs) == 2 && bs[1].Kind == gpu.ReadOnlyStorageBuffer && bs[1].Group == 1 && bs[1].Binding == 4 && bs[1].Size == 1100*16, "Bindings(bigFrag): %+v, %v", bs, err)
	wgsl, _ = gpu.Source(bigFrag, gpu.WGSL)
	check(strings.Contains(wgsl, "@group(1) @binding(4) var<storage, read> r_big: "), "bigFrag WGSL:\n%s", wgsl)
	glsl, _ = gpu.Source(bigFrag, gpu.GLSL)
	check(strings.Contains(glsl, "layout(std430, binding = 4) readonly buffer "), "bigFrag GLSL:\n%s", glsl)
	_, err = gpu.Source(bigFrag, gpu.GLSLES)
	check(err != nil && strings.Contains(err.Error(), "GLSL ES 3.00 has no storage buffers"), "bigFrag GLSL ES: %v", err)
	fmt.Println("bindings: ok")
}

type Vary struct{ UV gpu.Vec2[float32] }

// disk is 1 inside of a circle, with an edge one pixel wide.
func disk(uv gpu.Vec2[float32]) float32 {
	d := gpu.Length(uv) - .5
	return gpu.Clamp(.5-d/gpu.Fwidth(d), 0, 1)
}

// cut discards the fragment when a is 0, from a helper.
func cut(a float32) {
	if a == 0 {
		gpu.Discard()
	}
}

//fgo:fragment
func cutout(v Vary) gpu.Vec4[float32] {
	a := disk(v.UV)
	slope := gpu.Dpdx(v.UV.X) + gpu.Dpdy(v.UV.Y)
	w := gpu.Fwidth(v.UV).Add(gpu.Dpdx(gpu.Vec2[float32]{a, slope}))
	w3 := gpu.Dpdy(gpu.Vec3[float32]{a, 1, 2})
	w4 := gpu.Fwidth(gpu.Vec4[float32]{a, 1, 2, 3})
	if a == 0 {
		gpu.Discard()
	}
	cut(a - w.X)
	return gpu.Vec4[float32]{X: a, Y: slope + w.Y + w3.Z + w4.W, W: a}
}

func mark(marks gpu.Buffer[uint32], i uint32) { marks[i] = 1 }

// marked writes buffers after it may have discarded, which no backend
// lets through.
//
//fgo:fragment
func marked(v Vary, marks gpu.Buffer[uint32]) gpu.Vec4[float32] {
	cut(v.UV.X)
	marks[0] = 2
	mark(marks, 1)
	for i := uint32(2); i < 4; marks[i] = 3 {
		i++
	}
	return gpu.Vec4[float32]{X: v.UV.Y}
}

// bufFrag reads a Buffer, which GLSL ES 3.00 has no storage for.
//
//fgo:fragment
func bufFrag(v Varying, lut gpu.Buffer[float32]) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{lut[0], v.UV.X, 0, 1}
}

// Cond is a uniform block of fragCond.
type Cond struct{ Detail uint32 }

// fragCond samples under a condition on a uniform struct, and before a
// condition on the varyings, which WGSL's uniformity rules allow.
//
//fgo:fragment
func fragCond(v Varying, u Cond, tex gpu.Texture2D, samp gpu.Sampler) gpu.Vec4[float32] {
	c := gpu.Sample(tex, samp, v.UV)
	if u.Detail != 0 {
		c = c.Add(gpu.Sample(tex, samp, v.UV.Scale(4)))
	}
	if v.UV.X > .5 || gpu.FragCoord.Y < 2 {
		return c.Mul(v.Color)
	}
	return c
}

// The example of issue #254: flat integer varyings, the instance index,
// facing, and a fragment shader with two colors and a depth.
type IVary struct {
	Normal gpu.Vec3[float32]
	Kind   uint32
	Cell   gpu.Vec2[int32]
}

type IOut struct {
	Color  gpu.Vec4[float32]
	Normal gpu.Vec4[float32]
	Depth  float32 ` + "`gpu:\"depth\"`" + `
}

func corner(i uint32) gpu.Vec2[float32] {
	return gpu.Vec2[float32]{X: float32(i & 1), Y: float32(i >> 1)}
}

//fgo:vertex
func ivert(places gpu.Buffer[gpu.Vec4[float32]]) (gpu.Vec4[float32], IVary) {
	at := places[gpu.InstanceIndex]
	c := corner(gpu.VertexIndex)
	return gpu.Vec4[float32]{X: at.X + c.X, Y: at.Y + c.Y, Z: at.Z, W: 1}, IVary{Kind: gpu.InstanceIndex % 4, Cell: gpu.Vec2[int32]{int32(gpu.VertexIndex), -1}}
}

// ivertES is ivert without a gpu.Buffer, which GLSL ES 3.00 lacks.
//
//fgo:vertex
func ivertES() (gpu.Vec4[float32], IVary) {
	c := corner(gpu.VertexIndex)
	return gpu.Vec4[float32]{X: c.X + float32(gpu.InstanceIndex), Y: c.Y, W: 1}, IVary{Kind: gpu.InstanceIndex % 4, Cell: gpu.Vec2[int32]{int32(gpu.VertexIndex), -1}}
}

//fgo:fragment
func ifrag(v IVary) IOut {
	n := v.Normal
	if !gpu.FrontFacing {
		n = n.Scale(-1)
	}
	return IOut{
		Color:  gpu.Vec4[float32]{X: float32(v.Kind) / 3, Y: float32(v.Cell.X), W: 1},
		Normal: gpu.Vec4[float32]{X: n.X, Y: n.Y, Z: n.Z},
		Depth:  gpu.FragCoord.Z / 2,
	}
}

type TexVary struct{ UV gpu.Vec2[float32] }

// blur reads a texture passed down from the fragment shader.
func blur(t gpu.Texture2D, s gpu.Sampler, uv gpu.Vec2[float32]) gpu.Vec4[float32] {
	a := gpu.Sample(t, s, uv)
	b := gpu.Sample(t, s, uv.Add(gpu.Vec2[float32]{X: .01}))
	return a.Add(b).Scale(.5)
}

//fgo:fragment
func blurFrag(v TexVary, t gpu.Texture2D, s gpu.Sampler) gpu.Vec4[float32] {
	return blur(t, s, v.UV)
}

//fgo:vertex
func heightVert(pos gpu.Vec2[float32], heights gpu.Texture2D, s gpu.Sampler) (gpu.Vec4[float32], TexVary) {
	h := gpu.SampleLevel(heights, s, pos, 0)
	size := gpu.TextureSize(heights, 0)
	n := gpu.Load(heights, gpu.Vec2[int32]{X: int32(gpu.VertexIndex) % size.X}, 0)
	g := gpu.SampleGrad(heights, s, pos, gpu.Vec2[float32]{X: 1}, gpu.Vec2[float32]{Y: 1})
	return gpu.Vec4[float32]{X: pos.X, Y: pos.Y + h.X + n.X + g.Y, W: 1}, TexVary{pos}
}

// texel reads texel i of t, counting row by row.
func texel(t gpu.Texture2D, i int32) gpu.Vec4[float32] {
	size := gpu.TextureSize(t, 0)
	return gpu.Load(t, gpu.Vec2[int32]{i % size.X, i / size.X}, 0)
}

// graded reads t at uv with zero gradients, which picks level 0.
func graded(t gpu.Texture2D, s gpu.Sampler, uv gpu.Vec2[float32]) gpu.Vec4[float32] {
	return gpu.SampleGrad(t, s, uv, gpu.Vec2[float32]{}, gpu.Vec2[float32]{})
}

// texk writes, for each texel i of a, texel i of a, texel i of b, and a
// filtered read of a between texel i and its neighbors.
//
//fgo:kernel workgroup(4)
func texk(out gpu.Buffer[gpu.Vec4[float32]], a, b gpu.Texture2D, s gpu.Sampler) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(out))/3 {
		return
	}
	n := int32(i)
	out[3*i] = texel(a, n)
	out[3*i+1] = texel(b, n)
	size := gpu.TextureSize(a, 0)
	uv := gpu.Vec2[float32]{(float32(n%size.X) + 0.25) / float32(size.X), (float32(n/size.X) + 0.75) / float32(size.Y)}
	out[3*i+2] = (gpu.SampleLevel(a, s, uv, 0) + graded(a, s, uv)) * 0.5
}

// runTex runs texk over two 4×2 textures.
func runTex(dev *gpu.Device) (gpu.Buffer[gpu.Vec4[float32]], []byte, []byte, error) {
	pa, pb := make([]byte, 4*8), make([]byte, 4*8)
	for i := range pa {
		pa[i] = byte(i * 7)
		pb[i] = byte(255 - i*5)
	}
	a, err := gpu.NewTexture2D(4, 2, pa)
	check(err == nil, "NewTexture2D: %v", err)
	b, err := gpu.NewTexture2D(4, 2, pb)
	check(err == nil, "NewTexture2D: %v", err)
	out := gpu.NewBuffer[gpu.Vec4[float32]](3 * 8)
	err = gpu.Launch4(dev, gpu.Threads(8), texk, out, a, b, gpu.Sampler{Filter: gpu.Linear, Address: gpu.Repeat})
	return out, pa, pb, err
}

func near(x, y gpu.Vec4[float32]) bool {
	d := func(a, b float32) bool { return a-b < 0.01 && b-a < 0.01 }
	return d(x.X, y.X) && d(x.Y, y.Y) && d(x.Z, y.Z) && d(x.W, y.W)
}

func check(cond bool, format string, args ...any) {
	if !cond {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		os.Exit(1)
	}
}

// noGLSLES holds the shaders with Buffer parameters, which GLSL ES 3.00
// cannot compile.
var noGLSLES = map[string]bool{"marked": true, "ivert": true}

func dump(name, ext string, source func(gpu.Backend) (string, error)) {
	files := map[gpu.Backend]string{gpu.SPIRV: name + ".spv", gpu.MSL: name + ".metal", gpu.GLSL: name + "." + ext + ".glsl", gpu.WGSL: name + ".wgsl"}
	if ext == "tcomp" { // a kernel that takes textures
		files[gpu.GLSL] = name + ".comp.glsl"
		ext = "comp"
	}
	if ext == "comp" {
		files[gpu.OpenCL] = name + ".cl"
		src, err := source(gpu.GLSLES)
		check(err != nil && src == "" && strings.Contains(err.Error(), "GLSL ES 3.00 has no compute shaders"), "%s: GLSL ES source of a kernel: %q, %v", name, src, err)
	} else {
		_, err := source(gpu.OpenCL)
		check(err != nil && strings.Contains(err.Error(), "OpenCL runs only kernels"), "%s: OpenCL source of a shader: %v", name, err)
		if !noGLSLES[name] {
			files[gpu.GLSLES] = name + "_es." + ext + ".glsl"
		}
	}
	for b, file := range files {
		src, err := source(b)
		check(err == nil && src != "", "%s: no %s source: %v", name, b, err)
		check(os.WriteFile(file, []byte(src), 0o666) == nil, "write %s", file)
	}
	src, err := source(gpu.PTX)
	if ext != "comp" {
		check(err != nil && src == "", "%s: PTX for a shader: %q, %v", name, src, err)
		return
	}
	check(err == nil && strings.Contains(src, ".entry fgo_"+name+"("), "%s: no PTX source: %v", name, err)
	check(os.WriteFile(name+".ptx", []byte(src), 0o666) == nil, "write %s.ptx", name)
}

func runAll(dev *gpu.Device) (gpu.Buffer[float32], gpu.Buffer[Item], gpu.Buffer[uint32]) {
	const n = 1000
	x, y, out := gpu.NewBuffer[float32](n), gpu.NewBuffer[float32](n), gpu.NewBuffer[float32](n)
	for i := range n {
		x[i], y[i] = float32(i), float32(3*i)
	}
	err := gpu.Launch4(dev, gpu.Threads(n), saxpy, out, 2, x, y)
	check(err == nil, "%s: saxpy: %v", dev, err)

	items := gpu.NewBuffer[Item](13)
	for i := range items {
		items[i] = Item{V: gpu.Vec4[float32]{float32(i), 1, 2, 3}, A: [3]int32{int32(i), int32(-i), int32(i % 5)}, Flags: uint32(i) << 4}
	}
	counts := gpu.NewBuffer[uint32](2)
	var id gpu.Mat4
	for c := range 4 {
		var col gpu.Vec4[float32]
		switch c {
		case 0:
			col.X = 1
		case 1:
			col.Y = 2
		case 2:
			col.Z = 1
		case 3:
			col.W = 1
		}
		id.Cols[c] = col
	}
	p := Params{Offset: gpu.Vec3[float32]{1, 2, 3}, Count: 5, M: id}
	err = gpu.Launch4(dev, gpu.Size{8, 2, 1}, mix, items, counts, p, 9)
	check(err == nil, "%s: mix: %v", dev, err)
	return out, items, counts
}

// gpuDevices returns the GPU devices this machine has, by name.
func gpuDevices() (names []string, devs []*gpu.Device) {
	for _, d := range []struct {
		name string
		open func() (*gpu.Device, error)
	}{{"metal", gpu.Metal}, {"vulkan", gpu.Vulkan}, {"webgpu", gpu.WebGPU}, {"cuda", gpu.CUDA}} {
		dev, err := d.open()
		if err != nil {
			fmt.Printf("%s: %v\n", d.name, err)
			continue
		}
		names, devs = append(names, d.name), append(devs, dev)
	}
	return
}

func main() {
	out, items, counts := runAll(gpu.CPU())
	for i := range out {
		check(out[i] == float32(5*i), "cpu: out[%d] = %v", i, out[i])
	}
	check(counts[0] == 13, "cpu: counts[0] = %d", counts[0])
	bout, bcounts := runBufhelp(gpu.CPU())
	over := uint32(0)
	for i := range bout {
		want := float32(5 * i)
		if i+1 < len(bout) {
			want += float32(2 * (i + 1))
		}
		check(bout[i] == want, "cpu: bufhelp out[%d] = %v, want %v", i, bout[i], want)
		if want > 10 {
			over++
		}
	}
	check(bcounts[0] == over, "cpu: bufhelp counts[0] = %d, want %d", bcounts[0], over)
	_, err := gpu.NewPipeline(vert, frag)
	check(err == nil, "NewPipeline: %v", err)
	_, err = gpu.NewPipeline(ivert, ifrag)
	check(err == nil, "NewPipeline: %v", err)
	_, err = gpu.NewPipeline(ivertES, ifrag)
	check(err == nil, "NewPipeline: %v", err)
	mout, mints := gpu.NewBuffer[gpu.Vec4[float32]](16), gpu.NewBuffer[gpu.Vec4[int32]](16)
	err = gpu.Launch2(gpu.CPU(), gpu.Size{4, 4, 1}, misc, mout, mints)
	check(err != nil && err.Error() == "gpu: the CPU device cannot run misc, which calls Barrier", "CPU misc: %v", err)

	rout, rflags := gpu.NewBuffer[float32](16), gpu.NewBuffer[uint32](16)
	check(gpu.Launch2(gpu.CPU(), gpu.Threads(16), regs, rout, rflags) == nil, "cpu: regs")

	// Every sign of value with shift counts 0, 31, 32 and 40.
	ia, in_ := gpu.NewBuffer[int32](16), gpu.NewBuffer[uint32](16)
	for i := range ia {
		ia[i] = []int32{-42, -7, 7, 42}[i/4]
		in_[i] = []uint32{0, 31, 32, 40}[i%4]
	}
	iout, iuout := gpu.NewBuffer[int32](6*16), gpu.NewBuffer[uint32](3*16)
	check(gpu.Launch4(gpu.CPU(), gpu.Threads(16), intops, iout, iuout, ia, in_) == nil, "cpu: intops")
	check(iout[0] == -2 && iout[1] == 0 && iout[6*4+1] == -1 && iout[6*1+3] == 0 && iout[6*1+4] == -1 && iout[6*13+4] == 0, "cpu: intops = %v", iout)

	names, devs := gpuDevices()
	for d, dev := range devs {
		name := names[d]
		giout, giuout := gpu.NewBuffer[int32](6*16), gpu.NewBuffer[uint32](3*16)
		check(gpu.Launch4(dev, gpu.Threads(16), intops, giout, giuout, ia, in_) == nil, "%s: intops", name)
		for i := range iout {
			check(giout[i] == iout[i], "%s: intops out[%d] (a = %d, n = %d) = %d, cpu %d", name, i, ia[i/6], in_[i/6], giout[i], iout[i])
		}
		for i := range iuout {
			check(giuout[i] == iuout[i], "%s: intops uout[%d] (a = %d, n = %d) = %d, cpu %d", name, i, ia[i/3], in_[i/3], giuout[i], iuout[i])
		}
		gout2, gflags := gpu.NewBuffer[float32](16), gpu.NewBuffer[uint32](16)
		check(gpu.Launch2(dev, gpu.Threads(16), regs, gout2, gflags) == nil, "%s: regs", name)
		for i := range rout {
			check(gout2[i] == rout[i] && gflags[i] == rflags[i], "%s: regs[%d] = %v, %v; cpu %v, %v", name, i, gout2[i], gflags[i], rout[i], rflags[i])
		}
		// Concurrent launches. On Metal each one pushes and pops an
		// autorelease pool, which must happen on the same thread.
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				x, y, out := gpu.NewBuffer[float32](256), gpu.NewBuffer[float32](256), gpu.NewBuffer[float32](256)
				for range 50 {
					err := gpu.Launch4(dev, gpu.Threads(256), saxpy, out, float32(g), x, y)
					check(err == nil, "%s: concurrent saxpy: %v", name, err)
				}
			}()
		}
		wg.Wait()
		gout, gitems, gcounts := runAll(dev)
		for i := range out {
			check(gout[i] == out[i], "%s: out[%d] = %v, cpu %v", name, i, gout[i], out[i])
		}
		for i := range items {
			check(gitems[i] == items[i], "%s: items[%d] = %+v, cpu %+v", name, i, gitems[i], items[i])
		}
		check(gcounts[0] == counts[0] && gcounts[1] == counts[1], "%s: counts = %v, cpu %v", name, gcounts, counts)
		gbout, gbcounts := runBufhelp(dev)
		for i := range bout {
			check(gbout[i] == bout[i], "%s: bufhelp out[%d] = %v, cpu %v", name, i, gbout[i], bout[i])
		}
		check(gbcounts[0] == bcounts[0], "%s: bufhelp counts = %v, cpu %v", name, gbcounts, bcounts)
		pl, err := gpu.NewPipeline(vert, frag)
		check(err == nil, "NewPipeline: %v", err)
		check(pl.Compile(dev) == nil, "%s: compiling the pipeline: %v", name, pl.Compile(dev))
		pi, err := gpu.NewPipeline(ivert, ifrag)
		check(err == nil, "NewPipeline: %v", err)
		check(pi.Compile(dev) == nil, "%s: compiling ivert and ifrag: %v", name, pi.Compile(dev))
		pc, err := gpu.NewPipeline(vert, fragCond)
		check(err == nil, "NewPipeline: %v", err)
		check(pc.Compile(dev) == nil, "%s: compiling fragCond: %v", name, pc.Compile(dev))

		for i := range mints {
			mints[i] = gpu.Vec4[int32]{int32(i), -1, 2, 3}
		}
		err = gpu.Launch2(dev, gpu.Size{4, 4, 1}, misc, mout, mints)
		check(err == nil, "%s: misc: %v", name, err)
		// n = (0, 0, 1), d = i - 2 + 6 + 12 = i + 16.
		for i := range mout {
			d := int32(i) + 16
			check(mout[i].X == 0 && mout[i].Z == 1+float32(d%5) && mints[i] == gpu.Vec4[int32]{int32(i) * (2*int32(i) - 1), 3, 6, 15}, "%s: misc[%d] = %v, %v", name, i, mout[i], mints[i])
		}

		// Empty buffers, and a launch larger than one workgroup in every
		// dimension.
		empty := gpu.NewBuffer[float32](0)
		err = gpu.Launch4(dev, gpu.Threads(64), saxpy, empty, 2, empty, empty)
		check(err == nil, "%s: empty launch: %v", name, err)
		grid := gpu.NewBuffer[uint32](40 * 6 * 3)
		err = gpu.Launch1(dev, gpu.Size{40, 6, 3}, fill, grid)
		check(err == nil, "%s: fill: %v", name, err)
		for i, v := range grid {
			check(v == uint32(i)+1, "%s: grid[%d] = %d", name, i, v)
		}
		fmt.Printf("%s: ok\n", name)
	}

	const nin = 1000
	in, sums := gpu.NewBuffer[float32](nin), gpu.NewBuffer[float32](2*((nin+63)/64))
	for i := range in {
		in[i] = float32(i%37) - 5
	}
	err = gpu.Launch2(gpu.CPU(), gpu.Threads(nin), reduce, sums, in)
	check(err != nil && err.Error() == "gpu: the CPU device cannot run reduce, which calls Barrier", "CPU reduce: %v", err)
	err = gpu.Launch1(gpu.CPU(), gpu.Threads(1), scratch, gpu.NewBuffer[uint32](1))
	check(err != nil && err.Error() == "gpu: the CPU device cannot run scratch, which uses workgroup shared memory", "CPU scratch: %v", err)
	for d, dev := range devs {
		name := names[d]
		err = gpu.Launch2(dev, gpu.Threads(nin), reduce, sums, in)
		check(err == nil, "%s: reduce: %v", name, err)
		for w := range len(sums) / 2 {
			sum, mx := float32(0), float32(-5)
			for i := w * 64; i < min(nin, (w+1)*64); i++ {
				sum += in[i]
				mx = max(mx, in[i])
			}
			check(sums[2*w] == sum && sums[2*w+1] == mx, "%s: reduce group %d = %v, %v; want %v, %v", name, w, sums[2*w], sums[2*w+1], sum, mx)
		}
		sc := gpu.NewBuffer[uint32](3)
		err = gpu.Launch1(dev, gpu.Threads(3), scratch, sc)
		check(err == nil && sc[0] == 7 && sc[1] == 7 && sc[2] == 7, "%s: scratch = %v, %v", name, sc, err)
		fmt.Printf("%s: shared ok\n", name)
	}

	tout, pa, pb, err := runTex(gpu.CPU())
	check(err == nil, "cpu: texk: %v", err)
	for i := range 8 {
		c := func(p []byte) gpu.Vec4[float32] {
			return gpu.Vec4[float32]{float32(p[4*i]) / 255, float32(p[4*i+1]) / 255, float32(p[4*i+2]) / 255, float32(p[4*i+3]) / 255}
		}
		check(tout[3*i] == c(pa) && tout[3*i+1] == c(pb), "cpu: texk texel %d = %v, %v; want %v, %v", i, tout[3*i], tout[3*i+1], c(pa), c(pb))
	}
	for d, dev := range devs {
		name := names[d]
		gout, _, _, err := runTex(dev)
		check(err == nil, "%s: texk: %v", name, err)
		if name == "metal" {
			tp, err := gpu.NewPipeline(heightVert, blurFrag)
			check(err == nil, "NewPipeline: %v", err)
			check(tp.Compile(dev) == nil, "%s: compiling heightVert and blurFrag: %v", name, tp.Compile(dev))
		}
		for i := range tout {
			check(near(gout[i], tout[i]), "%s: texk[%d] = %v, cpu %v", name, i, gout[i], tout[i])
		}
		fmt.Printf("%s: textures ok\n", name)
	}

	if runtime.GOOS == "js" {
		// A browser has no file system to write the code to.
		fmt.Println("ok")
		return
	}
	dump("saxpy", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(saxpy, b) })
	dump("reduce", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(reduce, b) })
	dump("scratch", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(scratch, b) })
	dump("mix", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(mix, b) })
	dump("misc", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(misc, b) })
	dump("regs", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(regs, b) })
	dump("intops", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(intops, b) })
	dump("bufhelp", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(bufhelp, b) })
	dump("vert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(vert, b) })
	dump("frag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(frag, b) })
	dump("uvert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(uvert, b) })
	dump("ufrag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(ufrag, b) })
	checkBindings()
	dump("nestVert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(nestVert, b) })
	es, _ := gpu.Source(nestVert, gpu.GLSLES)
	check(strings.Contains(es, "uint[6] f0_G;") && strings.Contains(es, "vec4[4] f1_H;") && strings.Contains(es, "v_a[int(v_i) * 3 + 2] = v_b[int((1u - v_i)) * 3 + 2];") && !strings.Contains(es, "]["), "GLSL ES does not flatten nested arrays:\n%s", es)
	dump("ivert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(ivert, b) })
	dump("ivertES", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(ivertES, b) })
	dump("ifrag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(ifrag, b) })
	dump("texk", "tcomp", func(b gpu.Backend) (string, error) { return gpu.Source(texk, b) })
	dump("blurFrag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(blurFrag, b) })
	dump("heightVert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(heightVert, b) })
	dump("fragCond", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(fragCond, b) })
	dump("cutout", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(cutout, b) })
	dump("marked", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(marked, b) })
	// On the CPU, derivatives are 0 and Discard panics with gpu.Discarded.
	check(gpu.Dpdx(float32(3)) == 0 && gpu.Fwidth(gpu.Vec2[float32]{1, 2}) == gpu.Vec2[float32]{}, "cpu: derivatives are not 0")
	func() {
		defer func() {
			_, ok := recover().(gpu.Discarded)
			check(ok, "cpu: gpu.Discard did not panic with gpu.Discarded")
		}()
		cut(0)
		check(false, "cpu: gpu.Discard returned")
	}()
	src, err := gpu.Source(bufFrag, gpu.GLSLES)
	check(err != nil && src == "" && err.Error() == "gpu: bufFrag is a fragment shader with a gpu.Buffer parameter; GLSL ES 3.00 has no storage buffers", "GLSL ES source of a shader with a Buffer: %q, %v", src, err)
	for _, b := range []gpu.Backend{gpu.SPIRV, gpu.MSL, gpu.GLSL, gpu.WGSL} {
		src, err := gpu.Source(bufFrag, b)
		check(err == nil && src != "", "bufFrag: no %s source: %v", b, err)
	}
	es, _ = gpu.Source(vert, gpu.GLSLES)
	for _, want := range []string{"#version 300 es\nprecision highp float;\nprecision highp int;\nprecision highp sampler2D;\n", "layout(std140) uniform fgo_vs_uniform0 {", "layout(location = 2) in vec2 fgo_attr2;", "\nout vec4 fgo_vary0;", "gl_Position.z = 2.0 * gl_Position.z - gl_Position.w;"} {
		check(strings.Contains(es, want), "GLSL ES vertex shader lacks %q:\n%s", want, es)
	}
	es, _ = gpu.Source(frag, gpu.GLSLES)
	for _, want := range []string{"uniform sampler2D fgo_fs_tex0;", "\nin vec4 fgo_vary0;", "texture(fgo_fs_tex0, "} {
		check(strings.Contains(es, want), "GLSL ES fragment shader lacks %q:\n%s", want, es)
	}
	check(!strings.Contains(es, "binding") && !strings.Contains(es, "buffer"), "GLSL ES fragment shader has bindings or buffers:\n%s", es)
	entry, _ := gpu.EntryPoint(mix)
	check(entry == "fgo_mix", "entry point %q", entry)
	wx, wy, wz, _ := gpu.WorkgroupSize(mix)
	check(wx == 8 && wy == 2 && wz == 1, "workgroup size %d %d %d", wx, wy, wz)
	fmt.Println("ok")
}
`

// TestGPURun builds and runs runProgram, then checks the code it writes
// out with whichever of the backends' own validators are installed:
// spirv-val, glslangValidator, the Metal compiler, naga, clang for
// OpenCL C and ptxas for PTX.
func TestGPURun(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module gpurun\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(runProgram), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "js" && !bytes.Contains(out, []byte("bindings: ok")) {
		t.Errorf("the bindings were not checked")
	}
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" && os.Getenv("FORGO_GPU_REQUIRE_METAL") != "" {
		if !bytes.Contains(out, []byte("metal: ok")) || !bytes.Contains(out, []byte("metal: shared ok")) {
			t.Errorf("Metal did not run")
		}
	}
	if os.Getenv("FORGO_GPU_REQUIRE_VULKAN") != "" && (!bytes.Contains(out, []byte("vulkan: ok")) || !bytes.Contains(out, []byte("vulkan: shared ok")) || !bytes.Contains(out, []byte("vulkan: textures ok"))) {
		t.Errorf("Vulkan did not run")
	}
	if os.Getenv("FORGO_GPU_REQUIRE_CUDA") != "" && (!bytes.Contains(out, []byte("cuda: ok")) || !bytes.Contains(out, []byte("cuda: shared ok")) || !bytes.Contains(out, []byte("cuda: textures ok"))) {
		t.Errorf("CUDA did not run")
	}

	names := []struct{ name, stage string }{{"saxpy", "comp"}, {"mix", "comp"}, {"misc", "comp"}, {"regs", "comp"}, {"intops", "comp"}, {"bufhelp", "comp"}, {"reduce", "comp"}, {"scratch", "comp"}, {"vert", "vert"}, {"frag", "frag"}, {"uvert", "vert"}, {"ufrag", "frag"}, {"nestVert", "vert"}, {"fragCond", "frag"}, {"cutout", "frag"}, {"marked", "frag"}, {"texk", "tcomp"}, {"blurFrag", "frag"}, {"heightVert", "vert"}, {"ivert", "vert"}, {"ivertES", "vert"}, {"ifrag", "frag"}}
	// Metal may let writes after discard_fragment through, so marked
	// skips them itself.
	if msl, err := os.ReadFile(filepath.Join(dir, "marked.metal")); err != nil || bytes.Count(msl, []byte("if (!fgo_discarded) {")) != 2 || !bytes.Contains(msl, []byte("(fgo_discarded ? void() : void(")) {
		t.Errorf("marked.metal does not skip buffer writes after a discard: %v\n%s", err, msl)
	}
	// texk passes its textures and sampler, and the helpers texel and
	// graded take them: OpenCL C as images and samplers, PTX as texture
	// objects, one for Load and TextureSize of each texture and one for
	// a read with s.
	for file, want := range map[string][]string{
		"texk.cl": {
			"void fgo_texk(__global float4* r_out, read_only image2d_t r_a, read_only image2d_t r_b, sampler_t r_s, __global const",
			"(int2)(get_image_width(r_a), get_image_height(r_a))",
			"read_imagef(r_a, r_s, v_uv)",
			"read_imagef(r_b, (int2)(",
			"fgo_f_graded(float2 v_uv, read_only image2d_t r_a, sampler_t r_s)",
		},
		"texk.ptx": {
			".param .u64 fgo_tex0,\n\t.param .u64 fgo_tex1,\n\t.param .u64 fgo_tex2,",
			"txq.width.b32",
			"txq.height.b32",
			"tex.2d.v4.f32.f32",
			"tex.level.2d.v4.f32.f32",
			"st.param.u64 [fgo_ctex1]",
		},
	} {
		src, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if !bytes.Contains(src, []byte(w)) {
				t.Errorf("%s does not contain %q:\n%s", file, w, src)
			}
		}
	}
	for _, n := range names {
		spv, err := os.ReadFile(filepath.Join(dir, n.name+".spv"))
		if err != nil {
			t.Fatal(err)
		}
		if len(spv) < 20 || binary.LittleEndian.Uint32(spv) != 0x07230203 {
			t.Errorf("%s.spv is not a SPIR-V module", n.name)
		}
		validate(t, dir, "spirv-val", "--target-env", "vulkan1.1", n.name+".spv")
		glsl := n.stage
		if glsl == "tcomp" {
			glsl = "comp"
		}
		validate(t, dir, "glslangValidator", n.name+"."+glsl+".glsl")
		if n.stage != "comp" && n.stage != "tcomp" && n.name != "marked" && n.name != "ivert" { // they read or write a Buffer, which GLSL ES 3.00 lacks
			validate(t, dir, "glslangValidator", n.name+"_es."+n.stage+".glsl")
		}
		validate(t, dir, "naga", n.name+".wgsl")
		if n.stage == "comp" || n.stage == "tcomp" {
			validateOpenCL(t, dir, n.name+".cl")
			validate(t, dir, "ptxas", "-arch=sm_75", "-o", os.DevNull, n.name+".ptx")
		}
		if runtime.GOOS == "darwin" {
			if _, err := exec.LookPath("xcrun"); err == nil {
				validate(t, dir, "xcrun", "-sdk", "macosx", "metal", "-c", n.name+".metal", "-o", os.DevNull)
			}
		}
	}
}

// validateOpenCL checks the OpenCL C file with clang for OpenCL C 1.2 and
// 3.0 and, when the SPIR-V translator is installed, compiles it to an
// OpenCL SPIR-V module and checks that with spirv-val. Images are
// optional in OpenCL C 3.0, so the check assumes a device that has them,
// as kernels that take textures need.
func validateOpenCL(t *testing.T, dir, file string) {
	t.Helper()
	for _, std := range []string{"CL1.2", "CL3.0"} {
		validate(t, dir, "clang", "-x", "cl", "-cl-std="+std, "-Xclang", "-cl-ext=+__opencl_c_images", "-Xclang", "-finclude-default-header", "-fsyntax-only", "-Werror", file)
	}
	if _, err := exec.LookPath("llvm-spirv"); err != nil {
		return
	}
	if _, err := exec.LookPath("spirv-val"); err != nil {
		return
	}
	validate(t, dir, "clang", "-x", "cl", "-cl-std=CL2.0", "-Xclang", "-finclude-default-header", "--target=spirv64", "-c", "-o", file+".spv", file)
	validate(t, dir, "spirv-val", "--target-env", "opencl2.2", file+".spv")
}

// validate runs a validator when it is installed.
func validate(t *testing.T, dir, tool string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath(tool); err != nil {
		t.Logf("%s not installed; skipping %v", tool, args)
		return
	}
	cmd := exec.Command(tool, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		if bytes.Contains(out, []byte("missing Metal Toolchain")) {
			t.Logf("%s: the Metal toolchain is not installed; skipping %v", tool, args)
			return
		}
		src, _ := os.ReadFile(filepath.Join(dir, args[len(args)-1]))
		if strings.HasSuffix(args[len(args)-1], ".spv") || args[len(args)-1] == os.DevNull {
			src = nil
		}
		t.Errorf("%s %v: %v\n%s\n%s", tool, args, err, out, src)
	}
}

// renderProgram draws two quads into a 32×32 target on every device that
// draws (Metal, Vulkan and WebGPU), each from the same unit-square vertex
// buffer moved by a vertex shader uniform: on the left, vertex colors
// interpolated across the quad and tinted by a fragment shader uniform;
// on the right, a 4×4 texture sampled with a repeating, nearest-texel
// sampler. It compares every pixel against a reference image computed
// on the host from the same scene, so an image upside down on one
// device fails. It then draws the same scene from several goroutines at
// once, which moves the drawing goroutines between OS threads. It prints
// "<device>: render ok" for each device that drew the image.
const renderProgram = `package main

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"

	"fgo/gpu"
)

type Transform struct {
	Scale  gpu.Vec2[float32]
	Offset gpu.Vec2[float32]
}

type Tint struct{ Color gpu.Vec4[float32] }

type Shaded struct{ Color gpu.Vec3[float32] }

type Textured struct{ UV gpu.Vec2[float32] }

func place(pos gpu.Vec2[float32], xf Transform) gpu.Vec4[float32] {
	p := pos.Mul(xf.Scale).Add(xf.Offset)
	return gpu.Vec4[float32]{p.X, p.Y, 0, 1}
}

//fgo:vertex
func shadedVert(pos gpu.Vec2[float32], color gpu.Vec3[float32], xf Transform) (gpu.Vec4[float32], Shaded) {
	return place(pos, xf), Shaded{color}
}

//fgo:fragment
func shadedFrag(v Shaded, t Tint) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{v.Color.X, v.Color.Y, v.Color.Z, 1}.Mul(t.Color)
}

type Light struct {
	Pos gpu.Vec2[float32]
	K   float32
}

// Rich is laid out differently in a uniform buffer than in Go.
type Rich struct {
	A float32
	C gpu.Vec3[float32]
	D float32
	W [8]float32
	L [2]Light
	N [2][3]uint32
	P gpu.Mat2
	E float32
}

// richFrag is green when it reads the values of richValue, else red.
//
//fgo:fragment group(0) binding(3)
func richFrag(v Shaded, r Rich) gpu.Vec4[float32] {
	ok := r.A == 1.5 && r.C.X == 2 && r.C.Y == 3 && r.C.Z == 4 && r.D == 4.5
	for i := 0; i < 8; i++ {
		if r.W[i] != float32(i)+0.25 {
			ok = false
		}
	}
	ok = ok && r.L[0].Pos.X == 5 && r.L[0].Pos.Y == 6 && r.L[0].K == 7 && r.L[1].K == 8
	ok = ok && r.N[0][0] == 1 && r.N[1][2] == 9
	ok = ok && r.P.Cols[0].X == 10 && r.P.Cols[1].X == 12 && r.P.Cols[1].Y == 13 && r.E == 14
	if ok {
		return gpu.Vec4[float32]{0, 1, 0, 1}
	}
	return gpu.Vec4[float32]{1, 0, 0, 1}
}

// clashFrag's uniform is in the place of shadedVert's.
//
//fgo:fragment group(0) binding(0)
func clashFrag(v Shaded, t Tint) gpu.Vec4[float32] {
	return t.Color
}

func richValue() Rich {
	r := Rich{A: 1.5, C: gpu.Vec3[float32]{2, 3, 4}, D: 4.5}
	for i := range r.W {
		r.W[i] = float32(i) + 0.25
	}
	r.L[0] = Light{Pos: gpu.Vec2[float32]{5, 6}, K: 7}
	r.L[1].K = 8
	r.N[0][0], r.N[1][2] = 1, 9
	r.P = gpu.Mat2{Cols: [2]gpu.Vec2[float32]{{10, 11}, {12, 13}}}
	r.E = 14
	return r
}

//fgo:vertex
func texVert(pos gpu.Vec2[float32], uv gpu.Vec2[float32], xf Transform) (gpu.Vec4[float32], Textured) {
	return place(pos, xf), Textured{uv}
}

//fgo:fragment
func texFrag(v Textured, tex gpu.Texture2D, samp gpu.Sampler) gpu.Vec4[float32] {
	return gpu.Sample(tex, samp, v.UV)
}

type Numbered struct {
	N uint32
	F float32 ` + "`gpu:\"flat\"`" + `
}

type NumberedOut struct {
	Color gpu.Vec4[float32]
	Extra gpu.Vec4[float32]
	Depth float32 ` + "`gpu:\"depth\"`" + `
}

// numVert draws instance 0 into the left half of the target and
// instance 1, mirrored so its triangles face away, into the right half.
//
//fgo:vertex
func numVert(pos gpu.Vec2[float32]) (gpu.Vec4[float32], Numbered) {
	x := pos.X - 1
	if gpu.InstanceIndex == 1 {
		x = 1 - pos.X
	}
	return gpu.Vec4[float32]{x, 2*pos.Y - 1, 0, 1}, Numbered{N: gpu.VertexIndex + 10*gpu.InstanceIndex, F: 2 * float32(gpu.VertexIndex)}
}

//fgo:fragment
func numFrag(v Numbered) NumberedOut {
	facing := float32(0)
	if gpu.FrontFacing {
		facing = 1
	}
	return NumberedOut{
		Color: gpu.Vec4[float32]{float32(v.N) / 255, v.F / 255, facing, 1},
		Extra: gpu.Vec4[float32]{1, 1, 1, 1},
		Depth: 0.5,
	}
}

type Inst struct{ N uint32 }

// instVert draws a half-size unit square at the offset of its instance,
// numbering it in a flat varying.
//
//fgo:vertex
func instVert(pos gpu.Vec2[float32], offsets gpu.Buffer[gpu.Vec2[float32]]) (gpu.Vec4[float32], Inst) {
	p := pos.Scale(0.5).Add(offsets[gpu.InstanceIndex])
	return gpu.Vec4[float32]{p.X, p.Y, 0, 1}, Inst{gpu.InstanceIndex}
}

//fgo:fragment
func instFrag(v Inst) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{float32(50*(v.N+1)) / 255, 0, 0, 1}
}

type Vary struct{ UV gpu.Vec2[float32] }

// fullVert and fullFrag are the shaders of the program in issue #275: a
// triangle covering the target, drawn in a .25 red.
//
//fgo:vertex
func fullVert() (gpu.Vec4[float32], Vary) {
	p := gpu.Vec2[float32]{X: float32(gpu.VertexIndex&1)*4 - 1, Y: float32(gpu.VertexIndex>>1)*4 - 1}
	return gpu.Vec4[float32]{X: p.X, Y: p.Y, W: 1}, Vary{UV: p}
}

//fgo:fragment
func fullFrag(v Vary) gpu.Vec4[float32] { return gpu.Vec4[float32]{X: .25, W: 1} }

type Disk struct{ UV gpu.Vec2[float32] }

//fgo:vertex
func diskVert(pos gpu.Vec2[float32], xf Transform) (gpu.Vec4[float32], Disk) {
	return place(pos, xf), Disk{pos.Sub(gpu.Vec2[float32]{0.5, 0.5})}
}

// diskFrag draws a disk of radius 0.4 and discards the fragments outside
// of it. Its color holds the derivatives of the UV, scaled so that one
// pixel's change is 0.25 around 0.5.
//
//fgo:fragment
func diskFrag(v Disk) gpu.Vec4[float32] {
	dx := gpu.Dpdx(v.UV.X) * size / 4
	dy := gpu.Dpdy(v.UV.Y) * size / 4
	w := gpu.Fwidth(v.UV.X) * size / 4
	if gpu.Length(v.UV) > 0.4 {
		gpu.Discard()
	}
	return gpu.Vec4[float32]{0.5 + dx, 0.5 + dy, w, 1}
}

const size = 32

func check(cond bool, format string, args ...any) {
	if !cond {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		os.Exit(1)
	}
}

func texel(tx, ty int) [4]byte {
	return [4]byte{byte(60 * tx), byte(60 * ty), byte(255 * ((tx + ty) % 2)), 255}
}

func unorm(v float64) byte { return byte(v*255 + 0.5) }

// reference returns the expected color of pixel (x, y).
func reference(x, y int) [4]byte {
	if x < size/2 {
		// The left quad spans 16 pixels from red to green, tinted by
		// (1, 0.5, 1, 1).
		u := (float64(x) + 0.5) / (size / 2)
		return [4]byte{unorm(1 - u), unorm(0.5 * u), 0, 255}
	}
	// The right quad's u runs from 0 to 2 across it and its v from 0 at
	// the top to 1, over a 4×4 texture that repeats.
	u := 2 * (float64(x-size/2) + 0.5) / (size / 2)
	v := (float64(y) + 0.5) / size
	return texel(int(u*4)%4, int(v*4))
}

// instances draws four instances of a square, one in each quadrant of
// the target, each placed by an offset read at InstanceIndex and
// colored by it, and checks that every pixel holds the right instance.
// It then draws two instances of the triangle of issue #275, without
// blending and then with additive blending.
func instances(dev *gpu.Device) error {
	p, err := gpu.NewPipeline(instVert, instFrag)
	if err != nil {
		return err
	}
	square := gpu.Buffer[gpu.Vec2[float32]]{{0, 0}, {1, 0}, {1, 1}, {0, 0}, {1, 1}, {0, 1}}
	// Top left, top right, bottom left, bottom right, with y up.
	offsets := gpu.Buffer[gpu.Vec2[float32]]{{-0.75, 0.25}, {0.25, 0.25}, {-0.75, -0.75}, {0.25, -0.75}}
	target := gpu.NewTarget(size, size)
	if err := p.DrawInstances(dev, target, len(square), len(offsets), gpu.VertexArgs(instVert, square, offsets), gpu.FragmentArgs(instFrag)); err != nil {
		return err
	}
	for y := range size {
		for x := range size {
			// The square of instance n covers the clip-space square from
			// offsets[n] to offsets[n] + 0.5, which is 8×8 whole pixels.
			cx := (float32(x)+0.5)/(size/2) - 1
			cy := 1 - (float32(y)+0.5)/(size/2)
			want := [4]byte{}
			for n, o := range offsets {
				if cx > o.X && cx < o.X+0.5 && cy > o.Y && cy < o.Y+0.5 {
					want = [4]byte{byte(50 * (n + 1)), 0, 0, 255}
				}
			}
			got := [4]byte(target.Pix[4*(y*size+x):][:4])
			if got != want {
				return fmt.Errorf("instance pixel (%d, %d) = %v, want %v", x, y, got, want)
			}
		}
	}

	// Without blending the second instance replaces the first.
	full, err := gpu.NewPipeline(fullVert, fullFrag)
	if err != nil {
		return err
	}
	t := gpu.NewTarget(4, 4)
	if err := full.DrawInstances(dev, t, 3, 2, gpu.VertexArgs(fullVert), gpu.FragmentArgs(fullFrag)); err != nil {
		return err
	}
	for i := 0; i < len(t.Pix); i += 4 {
		if got := [4]byte(t.Pix[i:][:4]); got != [4]byte{64, 0, 0, 255} {
			return fmt.Errorf("two instances of the full triangle: pixel %d = %v, want [64 0 0 255]", i/4, got)
		}
	}
	// With additive blending the two instances of .25 add up to .5, the
	// 128 of issue #275; alpha 1 + 1 clamps to 1.
	full.Blend = gpu.BlendAdd
	t = gpu.NewTarget(4, 4)
	if err := full.DrawInstances(dev, t, 3, 2, gpu.VertexArgs(fullVert), gpu.FragmentArgs(fullFrag)); err != nil {
		return err
	}
	for i := 0; i < len(t.Pix); i += 4 {
		if got := [4]byte(t.Pix[i:][:4]); got != [4]byte{128, 0, 0, 255} {
			return fmt.Errorf("two additive instances of the full triangle: pixel %d = %v, want [128 0 0 255]", i/4, got)
		}
	}
	return nil
}

func main() {
	shaded, err := gpu.NewPipeline(shadedVert, shadedFrag)
	check(err == nil, "NewPipeline: %v", err)
	textured, err := gpu.NewPipeline(texVert, texFrag)
	check(err == nil, "NewPipeline: %v", err)

	// Two triangles covering the unit square, with y up.
	square := gpu.Buffer[gpu.Vec2[float32]]{{0, 0}, {1, 0}, {1, 1}, {0, 0}, {1, 1}, {0, 1}}
	colors := gpu.NewBuffer[gpu.Vec3[float32]](len(square))
	uvs := gpu.NewBuffer[gpu.Vec2[float32]](len(square))
	for i, p := range square {
		colors[i] = gpu.Vec3[float32]{1 - p.X, p.X, 0}
		uvs[i] = gpu.Vec2[float32]{2 * p.X, 1 - p.Y}
	}
	var pix []byte
	for ty := range 4 {
		for tx := range 4 {
			c := texel(tx, ty)
			pix = append(pix, c[:]...)
		}
	}
	tex, err := gpu.NewTexture2D(4, 4, pix)
	check(err == nil, "NewTexture2D: %v", err)

	left := Transform{Scale: gpu.Vec2[float32]{1, 2}, Offset: gpu.Vec2[float32]{-1, -1}}
	right := Transform{Scale: gpu.Vec2[float32]{1, 2}, Offset: gpu.Vec2[float32]{0, -1}}
	// scene draws both quads on dev into a new target.
	scene := func(dev *gpu.Device) (*gpu.Target, error) {
		target := gpu.NewTarget(size, size)
		target.Fill(gpu.Vec4[float32]{0, 0, 1, 1})
		err := shaded.Draw(dev, target, len(square),
			gpu.VertexArgs(shadedVert, square, colors, left),
			gpu.FragmentArgs(shadedFrag, Tint{gpu.Vec4[float32]{1, 0.5, 1, 1}}))
		if err != nil {
			return nil, fmt.Errorf("drawing the shaded quad: %w", err)
		}
		err = textured.Draw(dev, target, len(square),
			gpu.VertexArgs(texVert, square, uvs, right),
			gpu.FragmentArgs(texFrag, tex, gpu.Sampler{Filter: gpu.Nearest, Address: gpu.Repeat}))
		if err != nil {
			return nil, fmt.Errorf("drawing the textured quad: %w", err)
		}
		return target, nil
	}
	// differing returns how many pixels of target differ from the
	// reference, printing the first few if verbose.
	differing := func(target *gpu.Target, verbose bool) int {
		bad := 0
		for y := range size {
			for x := range size {
				want := reference(x, y)
				got := target.Pix[4*(y*size+x):][:4]
				for c := range 4 {
					if d := int(got[c]) - int(want[c]); d < -2 || d > 2 {
						if verbose && bad < 10 {
							fmt.Fprintf(os.Stderr, "pixel (%d, %d) = %v, want %v\n", x, y, got, want)
						}
						bad++
						break
					}
				}
			}
		}
		return bad
	}

	rich, err := gpu.NewPipeline(shadedVert, richFrag)
	check(err == nil, "NewPipeline: %v", err)
	_, err = gpu.NewPipeline(shadedVert, clashFrag)
	check(err != nil && err.Error() == "gpu: vertex shader shadedVert and fragment shader clashFrag both bind group 0, binding 0", "NewPipeline with clashing bindings: %v", err)
	// numberedOK checks flat varyings on dev: each triangle keeps the
	// values of its first vertex, with no blend between its vertices.
	// The two triangles of each half are numbered 0 and 3, plus 10 times
	// the instance; the right half's instance is mirrored to face away.
	numbered, err := gpu.NewPipeline(numVert, numFrag)
	check(err == nil, "NewPipeline: %v", err)
	numberedDepth, err := gpu.NewPipeline(numVert, numFrag)
	check(err == nil, "NewPipeline: %v", err)
	numberedDepth.Depth = gpu.Depth{Test: true, Compare: gpu.Less, Write: true}
	numberedOK := func(name string, dev *gpu.Device) {
		target := gpu.NewTarget(size, size)
		err := numbered.DrawInstances(dev, target, len(square), 2, gpu.VertexArgs(numVert, square), gpu.FragmentArgs(numFrag))
		check(err == nil, "%s: drawing numbered triangles: %v", name, err)
		for y := range size {
			for x := range size {
				inst, u := 0, (float64(x)+0.5)/(size/2)
				if x >= size/2 {
					inst, u = 1, 1-(float64(x-size/2)+0.5)/(size/2)
				}
				v := 1 - (float64(y)+0.5)/size
				if d := u - v; d > -0.05 && d < 0.05 {
					continue // on the shared edge
				}
				first := 3
				if v < u {
					first = 0
				}
				want := [4]byte{byte(first + 10*inst), byte(2 * first), byte(255 * (1 - inst)), 255}
				got := [4]byte(target.Pix[4*(y*size+x):][:4])
				check(got == want, "%s: numbered pixel (%d, %d) = %v, want %v", name, x, y, got, want)
			}
		}
		// The depth numFrag writes, 0.5, replaces the triangles' own
		// depth, 0, in the depth test and the depth buffer.
		target = gpu.NewTarget(size, size)
		target.ClearDepth(1)
		err = numberedDepth.DrawInstances(dev, target, len(square), 2, gpu.VertexArgs(numVert, square), gpu.FragmentArgs(numFrag))
		check(err == nil, "%s: drawing numbered triangles with depth: %v", name, err)
		for i, d := range target.Depth {
			check(d == 0.5, "%s: numbered depth at (%d, %d) = %v, want 0.5", name, i%size, i/size, d)
		}
	}

	var drew *gpu.Device
	for _, d := range []struct {
		name string
		open func() (*gpu.Device, error)
	}{{"metal", gpu.Metal}, {"vulkan", gpu.Vulkan}, {"webgpu", gpu.WebGPU}} {
		dev, err := d.open()
		if err != nil {
			fmt.Printf("%s: %v\n", d.name, err)
			continue
		}
		target, err := scene(dev)
		if err != nil && strings.HasSuffix(err.Error(), "cannot run shaders") {
			fmt.Printf("%s: %v\n", d.name, err)
			continue
		}
		check(err == nil, "%s: %v", d.name, err)
		bad := differing(target, true)
		check(bad == 0, "%s: %d of %d pixels differ from the reference", d.name, bad, size*size)

		// A uniform struct whose std140 layout pads its arrays, structs
		// and Mat2 reaches the shader intact, in a fragment shader whose
		// resources share bind group 0 with the vertex shader's.
		richTarget := gpu.NewTarget(size, size)
		err = rich.Draw(dev, richTarget, len(square), gpu.VertexArgs(shadedVert, square, colors, left), gpu.FragmentArgs(richFrag, richValue()))
		check(err == nil, "%s: drawing with the rich uniform: %v", d.name, err)
		got := richTarget.Pix[4*(size/2*size+size/4):][:4]
		check(got[0] == 0 && got[1] == 255 && got[2] == 0, "%s: the rich uniform reached the shader wrong: pixel %v", d.name, got)
		// A round cutout: the pixels outside the disk keep the target's
		// color. The quad's v grows upward, and the window's y axis points
		// down, so Dpdy of v is negative.
		cutout, err := gpu.NewPipeline(diskVert, diskFrag)
		check(err == nil, "NewPipeline: %v", err)
		disk := gpu.NewTarget(size, size)
		disk.Fill(gpu.Vec4[float32]{0, 0, 1, 1})
		err = cutout.Draw(dev, disk, len(square),
			gpu.VertexArgs(diskVert, square, Transform{Scale: gpu.Vec2[float32]{2, 2}, Offset: gpu.Vec2[float32]{-1, -1}}),
			gpu.FragmentArgs(diskFrag))
		check(err == nil, "%s: drawing the disk: %v", d.name, err)
		inside, outside := 0, 0
		for y := range size {
			for x := range size {
				u, v := (float64(x)+0.5)/size-0.5, 0.5-(float64(y)+0.5)/size
				got := disk.Pix[4*(y*size+x):][:4]
				want := [4]byte{0, 0, 255, 255}
				switch r := math.Hypot(u, v); {
				case r < 0.38:
					want = [4]byte{unorm(0.75), unorm(0.25), unorm(0.25), 255}
					inside++
				case r > 0.42:
					outside++
				default:
					continue // the edge
				}
				for c := range 4 {
					diff := int(got[c]) - int(want[c])
					check(diff >= -2 && diff <= 2, "%s: disk pixel (%d, %d) = %v, want %v", d.name, x, y, got, want)
				}
			}
		}
		check(inside > 300 && outside > 300, "%s: disk: %d pixels inside, %d outside", d.name, inside, outside)

		// A Metal draw holds an Objective-C autorelease pool, which
		// belongs to an OS thread. Draw from several goroutines at once,
		// yielding between draws, so drawing goroutines move between
		// threads, and so draws on every device contend for it.
		var wg sync.WaitGroup
		failures := make(chan string, 8)
		for range 8 {
			wg.Go(func() {
				for range 25 {
					target, err := scene(dev)
					if err != nil {
						failures <- err.Error()
						return
					}
					if bad := differing(target, false); bad != 0 {
						failures <- fmt.Sprintf("%d of %d pixels differ from the reference", bad, size*size)
						return
					}
					runtime.Gosched()
				}
			})
		}
		wg.Wait()
		close(failures)
		for f := range failures {
			check(false, "%s: concurrent draw: %s", d.name, f)
		}
		numberedOK(d.name, dev)
		fmt.Printf("%s: render ok\n", d.name)
		err = instances(dev)
		check(err == nil, "%s: instances: %v", d.name, err)
		fmt.Printf("%s: instances ok\n", d.name)
		if drew == nil {
			drew = dev
		}
	}
	if drew == nil {
		return
	}

	dev := drew
	target := gpu.NewTarget(size, size)
	err = shaded.Draw(gpu.CPU(), target, 3, gpu.VertexArgs(shadedVert, square, colors, left), gpu.FragmentArgs(shadedFrag, Tint{}))
	check(err != nil && err.Error() == "gpu: cpu cannot run shaders", "CPU draw: %v", err)
	err = shaded.Draw(dev, target, 3, gpu.VertexArgs(texVert, square, uvs, left), gpu.FragmentArgs(shadedFrag, Tint{}))
	check(err != nil && err.Error() == "gpu: arguments for texVert passed to a pipeline whose vertex shader is shadedVert", "mismatched draw: %v", err)
	err = shaded.Draw(dev, target, 9, gpu.VertexArgs(shadedVert, square, colors, left), gpu.FragmentArgs(shadedFrag, Tint{}))
	check(err != nil && err.Error() == "gpu: vertex attribute buffer 0 of shadedVert holds 6 elements, fewer than the 9 vertices drawn", "short draw: %v", err)
	err = textured.Draw(dev, target, 6, gpu.VertexArgs(texVert, square, uvs, right), gpu.FragmentArgs(texFrag, gpu.Texture2D{}, gpu.Sampler{}))
	check(err != nil && err.Error() == "gpu: parameter 1 of texFrag needs a texture made by NewTexture2D", "draw without a texture: %v", err)

	err = numbered.DrawInstances(dev, target, len(square), -1, gpu.VertexArgs(numVert, square), gpu.FragmentArgs(numFrag))
	check(err != nil && err.Error() == "gpu: negative instance count", "negative instances: %v", err)
	fmt.Println("render: ok")
}
`

// TestGPURender builds and runs renderProgram, which draws with two
// vertex/fragment pipelines on each of the Metal and Vulkan devices there
// are and compares the image against a reference. FORGO_GPU_REQUIRE_METAL
// (on darwin/arm64) and FORGO_GPU_REQUIRE_VULKAN make a device that did
// not draw an error. TestGPURenderWebGPU runs it on WebGPU.
func TestGPURender(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module gpurender\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(renderProgram), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" && os.Getenv("FORGO_GPU_REQUIRE_METAL") != "" && (!bytes.Contains(out, []byte("metal: render ok")) || !bytes.Contains(out, []byte("metal: instances ok"))) {
		t.Errorf("Metal did not render")
	}
	if os.Getenv("FORGO_GPU_REQUIRE_VULKAN") != "" && (!bytes.Contains(out, []byte("vulkan: render ok")) || !bytes.Contains(out, []byte("vulkan: instances ok"))) {
		t.Errorf("Vulkan did not render")
	}
	if !bytes.Contains(out, []byte("render: ok")) {
		t.Skipf("no device draws: %s", out)
	}
}

// depthProgram draws a near quad over the left half of a 16×16 target
// and a far quad over all of it, in both orders, on every device that
// draws (Metal, Vulkan and WebGPU). It
// checks that with a depth buffer and a depth test the near quad hides
// the far one whatever the order, and that without a depth buffer, or
// with depth off, the later quad covers the earlier one as before. It
// also checks the depth values written, and a test without writes and
// writes without a test. It prints "<device>: depth ok" for each device
// that drew.
const depthProgram = `package main

import (
	"fmt"
	"os"
	"strings"

	"fgo/gpu"
)

type Flat struct{ Color gpu.Vec3[float32] }

//fgo:vertex
func depthVert(pos gpu.Vec3[float32], color gpu.Vec3[float32]) (gpu.Vec4[float32], Flat) {
	return gpu.Vec4[float32]{pos.X, pos.Y, pos.Z, 1}, Flat{color}
}

//fgo:fragment
func depthFrag(v Flat) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{v.Color.X, v.Color.Y, v.Color.Z, 1}
}

const size = 16

func check(cond bool, format string, args ...any) {
	if !cond {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		os.Exit(1)
	}
}

// quad returns the two triangles covering clip-space x from x0 to x1 and
// all of y at depth z, and their color c.
func quad(x0, x1, z float32, c gpu.Vec3[float32]) (gpu.Buffer[gpu.Vec3[float32]], gpu.Buffer[gpu.Vec3[float32]]) {
	pos := gpu.Buffer[gpu.Vec3[float32]]{{x0, -1, z}, {x1, -1, z}, {x1, 1, z}, {x0, -1, z}, {x1, 1, z}, {x0, 1, z}}
	colors := gpu.NewBuffer[gpu.Vec3[float32]](len(pos))
	for i := range colors {
		colors[i] = c
	}
	return pos, colors
}

var (
	red   = [4]byte{255, 0, 0, 255}
	green = [4]byte{0, 255, 0, 255}
	blue  = [4]byte{0, 0, 255, 255}
)

func main() {
	for _, d := range []struct {
		name string
		open func() (*gpu.Device, error)
	}{{"metal", gpu.Metal}, {"vulkan", gpu.Vulkan}, {"webgpu", gpu.WebGPU}} {
		dev, err := d.open()
		if err != nil {
			fmt.Printf("%s: %v\n", d.name, err)
			continue
		}
		if !depthOn(d.name, dev) {
			continue
		}
		fmt.Printf("%s: depth ok\n", d.name)
	}
}

// depthOn runs the checks on dev, reporting false if it cannot draw.
func depthOn(devName string, dev *gpu.Device) bool {
	p, err := gpu.NewPipeline(depthVert, depthFrag)
	check(err == nil, "NewPipeline: %v", err)
	nearPos, nearColors := quad(-1, 0, 0.25, gpu.Vec3[float32]{1, 0, 0})
	farPos, farColors := quad(-1, 1, 0.75, gpu.Vec3[float32]{0, 1, 0})
	near := func(t *gpu.Target) error {
		return p.Draw(dev, t, 6, gpu.VertexArgs(depthVert, nearPos, nearColors), gpu.FragmentArgs(depthFrag))
	}
	far := func(t *gpu.Target) error {
		return p.Draw(dev, t, 6, gpu.VertexArgs(depthVert, farPos, farColors), gpu.FragmentArgs(depthFrag))
	}
	if err := near(gpu.NewTarget(1, 1)); err != nil && strings.HasSuffix(err.Error(), "cannot run shaders") {
		fmt.Printf("%s: %v\n", devName, err)
		return false
	}
	// draw draws the quads in the given order into a new target, with a
	// depth buffer cleared to clear unless clear is negative.
	draw := func(name string, clear float32, order ...func(*gpu.Target) error) *gpu.Target {
		t := gpu.NewTarget(size, size)
		t.Fill(gpu.Vec4[float32]{0, 0, 1, 1})
		if clear >= 0 {
			t.ClearDepth(clear)
		}
		for _, f := range order {
			err := f(t)
			check(err == nil, "%s: %s: %v", devName, name, err)
		}
		return t
	}
	// expect checks that the left half of t is left and the right half
	// right, in color and, when t has a depth buffer, in depth.
	expect := func(name string, t *gpu.Target, left, right [4]byte, leftDepth, rightDepth float32) {
		for y := range size {
			for x := range size {
				want, wantDepth := left, leftDepth
				if x >= size/2 {
					want, wantDepth = right, rightDepth
				}
				i := y*size + x
				got := [4]byte(t.Pix[4*i:][:4])
				check(got == want, "%s: %s: pixel (%d, %d) = %v, want %v", devName, name, x, y, got, want)
				if t.Depth != nil {
					d := t.Depth[i] - wantDepth
					check(d > -1e-6 && d < 1e-6, "%s: %s: depth (%d, %d) = %v, want %v", devName, name, x, y, t.Depth[i], wantDepth)
				}
			}
		}
	}

	p.Depth = gpu.Depth{Test: true, Compare: gpu.Less, Write: true}
	expect("near then far", draw("near then far", 1, near, far), red, green, 0.25, 0.75)
	expect("far then near", draw("far then near", 1, far, near), red, green, 0.25, 0.75)
	expect("no depth buffer, near then far", draw("no depth buffer", -1, near, far), green, green, 0, 0)
	expect("no depth buffer, far then near", draw("no depth buffer", -1, far, near), red, green, 0, 0)
	p.Depth.Compare = gpu.Greater
	expect("greater, near then far", draw("greater", 0, near, far), green, green, 0.75, 0.75)
	expect("greater, far then near", draw("greater", 0, far, near), green, green, 0.75, 0.75)
	expect("greater than the far plane", draw("greater than 1", 1, near, far), blue, blue, 1, 1)
	p.Depth.Compare = gpu.Less
	p.Depth.Write = false
	expect("test without write", draw("test without write", 0.5, near, far), red, blue, 0.5, 0.5)
	p.Depth = gpu.Depth{Write: true}
	expect("write without test", draw("write without test", 1, near, far), green, green, 0.75, 0.75)
	p.Depth = gpu.Depth{}
	expect("depth off", draw("depth off", 1, far, near), red, green, 1, 1)
	expect("depth off", draw("depth off", 1, near, far), green, green, 1, 1)

	t := gpu.NewTarget(size, size)
	t.Depth = make([]float32, 3)
	err = near(t)
	check(err != nil && err.Error() == "gpu: Draw needs a target whose Depth is nil or holds W*H values", "%s: short depth buffer: %v", devName, err)
	return true
}
`

// TestGPUDepth builds and runs depthProgram, which draws with a depth
// buffer and depth settings on each of the Metal and Vulkan devices there
// are. FORGO_GPU_REQUIRE_METAL (on darwin/arm64) and
// FORGO_GPU_REQUIRE_VULKAN make a device that did not draw an error.
// TestGPUDepthWebGPU runs it on WebGPU.
func TestGPUDepth(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module gpudepth\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(depthProgram), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" && os.Getenv("FORGO_GPU_REQUIRE_METAL") != "" && !bytes.Contains(out, []byte("metal: depth ok")) {
		t.Errorf("Metal did not draw with depth")
	}
	if os.Getenv("FORGO_GPU_REQUIRE_VULKAN") != "" && !bytes.Contains(out, []byte("vulkan: depth ok")) {
		t.Errorf("Vulkan did not draw with depth")
	}
	if !bytes.Contains(out, []byte("depth ok")) {
		t.Skipf("no device draws: %s", out)
	}
}

// blendProgram draws a full-target quad of a uniform color with each
// blend mode, on every device that can draw, and checks the pixels
// against values computed from the modes' formulas. Each mode is set on
// the same pipeline in turn, so a device must not reuse the state it
// built for another mode. It prints "<device>: blend ok" for each device
// that passes and "<device>: <error>" for each one it cannot open or
// draw with.
const blendProgram = `package main

import (
	"fmt"
	"os"
	"strings"

	"fgo/gpu"
)

type Fill struct{ Color gpu.Vec4[float32] }

type Pos struct{ P gpu.Vec2[float32] }

//fgo:vertex
func quadVert(pos gpu.Vec2[float32]) (gpu.Vec4[float32], Pos) {
	return gpu.Vec4[float32]{pos.X, pos.Y, 0, 1}, Pos{pos}
}

//fgo:fragment
func fillFrag(v Pos, f Fill) gpu.Vec4[float32] {
	return f.Color
}

func check(cond bool, format string, args ...any) {
	if !cond {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		os.Exit(1)
	}
}

func main() {
	p, err := gpu.NewPipeline(quadVert, fillFrag)
	check(err == nil, "NewPipeline: %v", err)
	quad := gpu.Buffer[gpu.Vec2[float32]]{{-1, -1}, {1, -1}, {1, 1}, {-1, -1}, {1, 1}, {-1, 1}}
	blue := gpu.Vec4[float32]{0, 0, 1, 1}
	for _, d := range []struct {
		name string
		open func() (*gpu.Device, error)
	}{{"metal", gpu.Metal}, {"vulkan", gpu.Vulkan}, {"webgpu", gpu.WebGPU}} {
		dev, err := d.open()
		if err != nil {
			fmt.Printf("%s: %v\n", d.name, err)
			continue
		}
		// draw fills a 4×4 target with under, then draws each color in
		// colors over it with the blend mode, and returns the pixel at
		// (1, 2).
		draw := func(mode gpu.BlendMode, under gpu.Vec4[float32], colors ...gpu.Vec4[float32]) ([4]byte, error) {
			target := gpu.NewTarget(4, 4)
			target.Fill(under)
			p.Blend = mode
			for _, c := range colors {
				if err := p.Draw(dev, target, len(quad), gpu.VertexArgs(quadVert, quad), gpu.FragmentArgs(fillFrag, Fill{c})); err != nil {
					return [4]byte{}, err
				}
			}
			for i := 0; i < len(target.Pix); i += 4 {
				check(string(target.Pix[i:i+4]) == string(target.Pix[:4]), "%s: blend mode %d: pixel %d is %v, pixel 0 %v", d.name, mode, i/4, target.Pix[i:i+4], target.Pix[:4])
			}
			return [4]byte(target.Pix[4*(2*4+1):]), nil
		}
		if _, err := draw(gpu.BlendNone, blue, blue); err != nil {
			if !strings.Contains(err.Error(), "cannot run shaders") {
				check(false, "%s: %v", d.name, err)
			}
			fmt.Printf("%s: %v\n", d.name, err)
			continue
		}
		for _, tt := range []struct {
			mode   gpu.BlendMode
			under  gpu.Vec4[float32]
			colors []gpu.Vec4[float32]
			want   [4]byte
		}{
			// Two additive draws of .25 over transparent black give .5.
			{gpu.BlendAdd, gpu.Vec4[float32]{}, []gpu.Vec4[float32]{{0.25, 0.25, 0.25, 0.25}, {0.25, 0.25, 0.25, 0.25}}, [4]byte{128, 128, 128, 128}},
			// Additive results clamp at 1.
			{gpu.BlendAdd, gpu.Vec4[float32]{0.5, 0, 1, 1}, []gpu.Vec4[float32]{{0.75, 0.25, 0.25, 0.25}}, [4]byte{255, 64, 255, 255}},
			// Red at alpha .25 over opaque blue: .25 red, .75 blue.
			{gpu.BlendAlpha, blue, []gpu.Vec4[float32]{{1, 0, 0, 0.25}}, [4]byte{64, 0, 191, 255}},
			// The same over transparent black keeps alpha .25.
			{gpu.BlendAlpha, gpu.Vec4[float32]{}, []gpu.Vec4[float32]{{1, 0, 0, 0.25}}, [4]byte{64, 0, 0, 64}},
			// Premultiplied red .4 at alpha .25 over opaque blue: the
			// color is not scaled by alpha again.
			{gpu.BlendPremultiplied, blue, []gpu.Vec4[float32]{{0.4, 0, 0, 0.25}}, [4]byte{102, 0, 191, 255}},
			// No blending replaces the pixel, alpha included.
			{gpu.BlendNone, blue, []gpu.Vec4[float32]{{0.4, 0, 0, 0.25}}, [4]byte{102, 0, 0, 64}},
		} {
			got, err := draw(tt.mode, tt.under, tt.colors...)
			check(err == nil, "%s: blend mode %d: %v", d.name, tt.mode, err)
			for c := range 4 {
				diff := int(got[c]) - int(tt.want[c])
				check(diff >= -1 && diff <= 1, "%s: blend mode %d of %v over %v gives %v, want %v", d.name, tt.mode, tt.colors, tt.under, got, tt.want)
			}
		}
		fmt.Printf("%s: blend ok\n", d.name)
	}
}
`

// TestGPUBlend builds and runs blendProgram on the devices this machine
// can draw with.
func TestGPUBlend(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module gpublend\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(blendProgram), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" && os.Getenv("FORGO_GPU_REQUIRE_METAL") != "" && !bytes.Contains(out, []byte("metal: blend ok")) {
		t.Errorf("Metal did not blend")
	}
	if os.Getenv("FORGO_GPU_REQUIRE_VULKAN") != "" && !bytes.Contains(out, []byte("vulkan: blend ok")) {
		t.Errorf("Vulkan did not blend")
	}
}
