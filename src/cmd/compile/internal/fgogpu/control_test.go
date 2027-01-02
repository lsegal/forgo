// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu_test

import (
	"encoding/binary"
	"internal/testenv"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestGPUControlErrors checks the errors and uniformity rules for
// switch, labeled break and continue, and helpers with several results.
func TestGPUControlErrors(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		expectErrors(t, `package main

import "fgo/gpu"

func two() (float32, float32) { return 1, 2 }

func sum(a, b float32) float32 { return a + b }

//fgo:kernel
func bad(out gpu.Buffer[float32], n int32) {
	i := gpu.GlobalInvocationID.X
	switch n {
	case 0:
		out[i] = 1
		fallthrough // ERROR "fallthrough is not supported in GPU code"
	case 1:
		out[i] = 2
	}
	out[i] = sum(two()) // ERROR "GPU code cannot pass the results of a call with several results as arguments"
	switch (gpu.Vec2[float32]{}) { // ERROR "a switch in GPU code can only compare bool, integer and float values, not vector values"
	}
	if n > 0 {
		goto done // ERROR "goto is not supported in GPU code"
	}
done: // ERROR "GPU code can only label for and switch statements"
	out[i] = 3
}

func main() {}
`)
	})

	t.Run("uniformity", func(t *testing.T) {
		t.Parallel()
		expectErrors(t, `package main

import "fgo/gpu"

//fgo:kernel workgroup(64)
func sw(out gpu.Buffer[float32], n uint32) {
	lid := gpu.LocalInvocationID.X
	switch lid % 2 {
	case 0:
		gpu.Barrier() // ERROR "non-uniform control flow: the switch at line 8 depends on gpu.LocalInvocationID"
	}
	switch {
	case n > 2:
	case out[0] > 0:
	default:
		gpu.Barrier() // ERROR "non-uniform control flow: the switch at line 12 depends on data read from a gpu.Buffer"
	}
	switch n {
	case 1:
		if lid == 0 {
			break
		}
		gpu.Barrier() // ERROR "non-uniform control flow: the switch at line 18 depends on a value assigned where the if at line 20 depends on gpu.LocalInvocationID"
	}
	gpu.Barrier() // ok: control flow reconverges after the switch
rows:
	for range 4 {
		for j := range n {
			if j == lid {
				break rows
			}
		}
		gpu.Barrier() // ERROR "non-uniform control flow: the for loop at line 27 depends on a value assigned where the if at line 29 depends on gpu.LocalInvocationID"
	}
	gpu.Barrier() // ok: control flow reconverges after the loop
	for k := range n {
		switch k {
		case 0:
			continue
		case lid:
			continue
		}
		gpu.Barrier() // ERROR "non-uniform control flow: the switch at line 37 depends on gpu.LocalInvocationID"
	}
	switch n % 3 {
	case 0, 1:
		gpu.Barrier() // ok: the tag is uniform
	default:
		for k := range n {
			if k > 2 {
				break
			}
			gpu.Barrier() // ok: the loop and its break are uniform
		}
	}
}

func main() {}
`)
	})
}

// controlProgram runs kernels that use switch, labeled break and
// continue, and helpers with several results on the CPU device and on
// each GPU device there is, and checks that they agree. Except on
// js/wasm, it writes each GPU function's code to the current directory
// as runProgram does, including the issue #259 example shader.
const controlProgram = `package main

import (
	"fmt"
	"os"
	"runtime"

	"fgo/gpu"
)

type Vary struct {
	UV   gpu.Vec2[float32]
	Mode float32
}

func polar(p gpu.Vec2[float32]) (radius, slope float32) {
	return gpu.Length(p), p.Y / p.X
}

//fgo:fragment
func frag(v Vary) gpu.Vec4[float32] {
	r, s := polar(v.UV)
	switch int32(v.Mode) {
	case 0:
		r = 1 - r
	case 1, 2:
		r *= s
	default:
		r = 0
	}
rows:
	for i := range 4 {
		for j := range 4 {
			if r > float32(i*j) {
				break rows
			}
			r += .1
		}
	}
	return gpu.Vec4[float32]{X: r, Y: s, W: 1}
}

//fgo:vertex
func vert(pos gpu.Vec2[float32]) (gpu.Vec4[float32], Vary) {
	r, s := polar(pos)
	return gpu.Vec4[float32]{X: pos.X, Y: pos.Y, W: 1}, Vary{UV: pos, Mode: r + s}
}

func classify(v, lo, hi int32) int32 {
	switch {
	case v < lo:
		return -1
	case v > hi:
		return 1
	}
	return 0
}

// switches covers switch with and without a tag: several values in a
// case, default in the middle, cases that are not constants, break,
// continue of the loop around a switch, init statements, and bool and
// float tags. calls counts how often the tag and the case values that
// call gpu.AtomicAdd are evaluated.
//
//fgo:kernel workgroup(64)
func switches(out gpu.Buffer[int32], calls gpu.Buffer[uint32]) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(out)) {
		return
	}
	k := int32(i)
	r := int32(0)
	switch gpu.AtomicAdd(calls, i, 1) {
	case 0:
		r += 1
	case 1:
		r += 2
	}
	switch uint32(1) {
	case 0, gpu.AtomicAdd(calls, i, 1):
		r += 4
	case gpu.AtomicAdd(calls, i, 1):
		r += 8
	}
	switch m := k % 7; m {
	case 0, 3:
		r += 10
	default:
		r += 20
	case k % 5, 6:
		r += 30
		if k > 20 {
			break
		}
		r += 40
	case 1:
		r += 50
	}
	for j := range int32(6) {
		switch j % 3 {
		case 0:
			continue
		case 1:
			if k%2 == 0 {
				break
			}
			r += j
		}
		r += 7
	}
	switch f := float32(k) / 2; f {
	case 1.5:
		r += 500
	case 2, 10:
		r += 600
	}
	switch k > 30 {
	case true:
		r *= 2
	}
	switch {
	}
	r += 1000 * classify(k, 10, 40)
	out[i] = r
}

// labels covers labeled break and continue, out of two and three loops,
// and out of a switch.
//
//fgo:kernel workgroup(64)
func labels(out gpu.Buffer[int32]) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(out)) {
		return
	}
	k := int32(i)
	r := int32(0)
rows:
	for a := range int32(5) {
		for b := range int32(5) {
			if a*b > k%9 {
				break rows
			}
			if (a+b+k)%4 == 0 {
				continue rows
			}
			r += a*10 + b
		}
		r += 1000
	}
outer:
	for a := int32(0); a < 3; a++ {
		for b := range int32(3) {
			for c := range int32(3) {
				if c == b && (a+k)%2 == 0 {
					continue outer
				}
				if a+b+c > 2+k%4 {
					break outer
				}
				r += a + b*3 + c*9
			}
			r -= 1
		}
		r += 100
	}
sw:
	switch k % 3 {
	case 0, 1:
		for j := range int32(10) {
			if j*j > k {
				break sw
			}
			r += j
		}
		r += 10000
	default:
		r -= 5
	}
loop:
	for j := range int32(4) {
		switch {
		case j == k%4:
			continue loop
		case j > 2:
			break loop
		}
		r += 7
	}
	out[i] = r
}

func divmod(a, b int32) (int32, int32) { return a / b, a % b }

func named(a int32) (lo, hi int32) {
	lo = a & 15
	hi = a >> 4
	if lo > 8 {
		return
	}
	return hi, lo
}

func forward(a int32) (int32, int32) { return divmod(a+7, 3) }

func mixed(v gpu.Vec2[float32], n int32) (gpu.Vec2[float32], bool, float32) {
	return v.Scale(2), n%2 == 0, v.X + v.Y
}

func blank(a int32) (_ int32, b int32) {
	b = a * 2
	return
}

// multi covers helpers with several results, in :=, =, var and return
// f(), with named and blank results.
//
//fgo:kernel workgroup(64)
func multi(out gpu.Buffer[int32], fout gpu.Buffer[float32]) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(out)) {
		return
	}
	k := int32(i)
	q, m := divmod(k+10, 4)
	var a, b = named(k * 3)
	a, b = b, a
	c, d := forward(k)
	_, e := divmod(k, 5)
	v, even, s := mixed(gpu.Vec2[float32]{float32(k), 1}, k)
	x, y := blank(k)
	q, m = divmod(q+m, 3)
	r := q*1000 + m*100 + a*10 + b + c + d + e + x + y
	if even {
		r = -r
	}
	out[i] = r
	fout[i] = v.X + v.Y + s
}

func check(cond bool, format string, args ...any) {
	if !cond {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		os.Exit(1)
	}
}

type result struct {
	sw, lb, mi []int32
	mf         []float32
	calls      []uint32
}

const n = 100

func run(dev *gpu.Device) result {
	sw, calls := gpu.NewBuffer[int32](n), gpu.NewBuffer[uint32](n)
	err := gpu.Launch2(dev, gpu.Threads(n), switches, sw, calls)
	check(err == nil, "%s: switches: %v", dev, err)
	lb := gpu.NewBuffer[int32](n)
	err = gpu.Launch1(dev, gpu.Threads(n), labels, lb)
	check(err == nil, "%s: labels: %v", dev, err)
	mi, mf := gpu.NewBuffer[int32](n), gpu.NewBuffer[float32](n)
	err = gpu.Launch2(dev, gpu.Threads(n), multi, mi, mf)
	check(err == nil, "%s: multi: %v", dev, err)
	for i, c := range calls {
		check(c == 2, "%s: calls[%d] = %d, want 2", dev, i, c)
	}
	return result{sw, lb, mi, mf, calls}
}

func dump(name, ext string, source func(gpu.Backend) (string, error)) {
	files := map[gpu.Backend]string{gpu.SPIRV: name + ".spv", gpu.MSL: name + ".metal", gpu.GLSL: name + "." + ext + ".glsl", gpu.WGSL: name + ".wgsl"}
	if ext == "comp" {
		files[gpu.OpenCL] = name + ".cl"
		files[gpu.PTX] = name + ".ptx"
	} else {
		files[gpu.GLSLES] = name + "_es." + ext + ".glsl"
	}
	for b, file := range files {
		src, err := source(b)
		check(err == nil && src != "", "%s: no %s source: %v", name, b, err)
		check(os.WriteFile(file, []byte(src), 0o666) == nil, "write %s", file)
	}
}

func main() {
	want := run(gpu.CPU())
	for _, dev := range []func() (*gpu.Device, error){gpu.Metal, gpu.Vulkan, gpu.WebGPU, gpu.CUDA} {
		d, err := dev()
		if err != nil {
			fmt.Println(err)
			continue
		}
		got := run(d)
		for i := range n {
			check(got.sw[i] == want.sw[i], "%s: switches[%d] = %d, cpu %d", d, i, got.sw[i], want.sw[i])
			check(got.lb[i] == want.lb[i], "%s: labels[%d] = %d, cpu %d", d, i, got.lb[i], want.lb[i])
			check(got.mi[i] == want.mi[i] && got.mf[i] == want.mf[i], "%s: multi[%d] = %d, %v; cpu %d, %v", d, i, got.mi[i], got.mf[i], want.mi[i], want.mf[i])
		}
		fmt.Printf("%s: ok\n", d)
	}
	_, err := gpu.NewPipeline(vert, frag)
	check(err == nil, "NewPipeline: %v", err)
	if runtime.GOOS == "js" {
		fmt.Println("ok")
		return
	}
	dump("switches", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(switches, b) })
	dump("labels", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(labels, b) })
	dump("multi", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(multi, b) })
	dump("vert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(vert, b) })
	dump("frag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(frag, b) })
	fmt.Println("ok")
}
`

// TestGPUControlRun builds and runs controlProgram, then checks the code
// it writes out with whichever backend validators are installed.
func TestGPUControlRun(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module gpucontrol\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(controlProgram), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []struct{ name, stage string }{{"switches", "comp"}, {"labels", "comp"}, {"multi", "comp"}, {"vert", "vert"}, {"frag", "frag"}} {
		spv, err := os.ReadFile(filepath.Join(dir, n.name+".spv"))
		if err != nil {
			t.Fatal(err)
		}
		if len(spv) < 20 || binary.LittleEndian.Uint32(spv) != 0x07230203 {
			t.Errorf("%s.spv is not a SPIR-V module", n.name)
		}
		validate(t, dir, "spirv-val", "--target-env", "vulkan1.1", n.name+".spv")
		validate(t, dir, "glslangValidator", n.name+"."+n.stage+".glsl")
		validate(t, dir, "naga", n.name+".wgsl")
		if n.stage == "comp" {
			validateOpenCL(t, dir, n.name+".cl")
			validate(t, dir, "ptxas", "-arch=sm_75", "-o", os.DevNull, n.name+".ptx")
		} else {
			validate(t, dir, "glslangValidator", n.name+"_es."+n.stage+".glsl")
		}
		if runtime.GOOS == "darwin" {
			validate(t, dir, "xcrun", "-sdk", "macosx", "metal", "-c", n.name+".metal", "-o", os.DevNull)
		}
	}
}

// controlLibraryFiles is a module whose GPU code calls helpers of another
// package that have several results, use switch, and break out of loops
// with a label, and a helper of its own that returns an imported
// helper's results with return f().
var controlLibraryFiles = map[string]string{
	"probe/go.mod": "module example.com/probe\n\ngo 1.27\n",
	"probe/ctl/ctl.fgo": `package ctl

import "fgo/gpu"

func DivMod(a, b int32) (int32, int32) { return a / b, a % b }

func Forward(a int32) (q, r int32) {
	q, r = DivMod(a+7, 3)
	return
}

func Polar(p gpu.Vec2[float32]) (radius, slope float32) {
	return gpu.Length(p), p.Y / p.X
}

// Pick uses switch and a labeled break.
func Pick(mode int32, x float32) float32 {
	switch mode % 3 {
	case 0:
		x = 1 - x
	case 1, 2:
		x *= 2
	}
rows:
	for i := range int32(4) {
		for j := range int32(4) {
			if x > float32(i*j) {
				break rows
			}
			x += .5
		}
	}
	return x
}
`,
	"probe/main.fgo": `package main

import (
	"fmt"
	"os"

	"example.com/probe/ctl"
	"fgo/gpu"
)

// local returns the results of an imported helper.
func local(a int32) (int32, int32) { return ctl.DivMod(a, 4) }

type Vary struct{ UV gpu.Vec2[float32] }

//fgo:vertex
func vert(pos gpu.Vec2[float32]) (gpu.Vec4[float32], Vary) {
	return gpu.Vec4[float32]{X: pos.X, Y: pos.Y, W: 1}, Vary{pos}
}

//fgo:fragment
func frag(v Vary) gpu.Vec4[float32] {
	r, s := ctl.Polar(v.UV)
	return gpu.Vec4[float32]{X: r, Y: s, Z: ctl.Pick(int32(r), s), W: 1}
}

//fgo:kernel
func kern(out gpu.Buffer[int32], fout gpu.Buffer[float32]) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(out)) {
		return
	}
	k := int32(i)
	q, m := ctl.DivMod(k+10, 4)
	var a, b = ctl.Forward(k)
	c, d := local(k * 3)
	out[i] = q*1000 + m*100 + a*10 + b + c + d
	r, s := ctl.Polar(gpu.Vec2[float32]{float32(k) + 1, 2})
	fout[i] = r + s + ctl.Pick(k, float32(k)/8)
}

func check(cond bool, format string, args ...any) {
	if !cond {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		os.Exit(1)
	}
}

func run(dev *gpu.Device) (gpu.Buffer[int32], gpu.Buffer[float32]) {
	out, fout := gpu.NewBuffer[int32](64), gpu.NewBuffer[float32](64)
	err := gpu.Launch2(dev, gpu.Threads(64), kern, out, fout)
	check(err == nil, "%v: kern: %v", dev, err)
	return out, fout
}

func dump(name, ext string, source func(gpu.Backend) (string, error)) {
	files := map[gpu.Backend]string{gpu.SPIRV: name + ".spv", gpu.MSL: name + ".metal", gpu.GLSL: name + "." + ext + ".glsl", gpu.WGSL: name + ".wgsl"}
	if ext == "comp" {
		files[gpu.OpenCL] = name + ".cl"
		files[gpu.PTX] = name + ".ptx"
	} else {
		files[gpu.GLSLES] = name + "_es." + ext + ".glsl"
	}
	for b, file := range files {
		src, err := source(b)
		check(err == nil && src != "", "%s: no %s source: %v", name, b, err)
		check(os.WriteFile(file, []byte(src), 0o666) == nil, "write %s", file)
	}
}

func main() {
	out, fout := run(gpu.CPU())
	for i := range out {
		k := int32(i)
		want := (k+10)/4*1000 + (k+10)%4*100 + (k+7)/3*10 + (k+7)%3 + 3*k/4 + 3*k%4
		check(out[i] == want, "cpu: out[%d] = %d, want %d", i, out[i], want)
	}
	for _, d := range []struct {
		name string
		open func() (*gpu.Device, error)
	}{{"metal", gpu.Metal}, {"vulkan", gpu.Vulkan}, {"cuda", gpu.CUDA}} {
		dev, err := d.open()
		if err != nil {
			continue
		}
		gout, gfout := run(dev)
		for i := range out {
			diff := gfout[i] - fout[i]
			check(gout[i] == out[i] && diff < 1e-4 && diff > -1e-4, "%s: [%d] = %d, %v; cpu %d, %v", d.name, i, gout[i], gfout[i], out[i], fout[i])
		}
		fmt.Printf("%s: ok\n", d.name)
	}
	dump("kern", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(kern, b) })
	dump("vert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(vert, b) })
	dump("frag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(frag, b) })
	fmt.Println("ok")
}
`,
}

// TestGPUControlLibrary checks helpers with several results, switch and
// labeled break across the package boundary, on every device there is
// and with every backend's validator.
func TestGPUControlLibrary(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	writeFiles(t, dir, controlLibraryFiles)
	probe := filepath.Join(dir, "probe")
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = probe
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []struct{ name, stage string }{{"kern", "comp"}, {"vert", "vert"}, {"frag", "frag"}} {
		validate(t, probe, "spirv-val", "--target-env", "vulkan1.1", n.name+".spv")
		validate(t, probe, "glslangValidator", n.name+"."+n.stage+".glsl")
		validate(t, probe, "naga", n.name+".wgsl")
		if n.stage == "comp" {
			validateOpenCL(t, probe, n.name+".cl")
			validate(t, probe, "ptxas", "-arch=sm_75", "-o", os.DevNull, n.name+".ptx")
		} else {
			validate(t, probe, "glslangValidator", n.name+"_es."+n.stage+".glsl")
		}
		if runtime.GOOS == "darwin" {
			validate(t, probe, "xcrun", "-sdk", "macosx", "metal", "-c", n.name+".metal", "-o", os.DevNull)
		}
	}
}
