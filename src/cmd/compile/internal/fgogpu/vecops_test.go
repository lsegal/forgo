// Copyright 2027 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu_test

import (
	"bytes"
	"internal/testenv"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestGPUVecOps runs a kernel that uses every vector operator, swizzles,
// conversions and splats on the CPU device, where the operators are
// ordinary ForGo code, checks the results against the same arithmetic
// written part by part, and checks that every GPU device gives the same
// results. It also compiles the example of forgo issue #256, and
// validates the code every backend generates.
func TestGPUVecOps(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module vecops\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(vecOpsProgram), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" && os.Getenv("FORGO_GPU_REQUIRE_METAL") != "" && !bytes.Contains(out, []byte("metal: vecops ok")) {
		t.Errorf("Metal did not run")
	}
	if os.Getenv("FORGO_GPU_REQUIRE_VULKAN") != "" && !bytes.Contains(out, []byte("vulkan: vecops ok")) {
		t.Errorf("Vulkan did not run")
	}
	if os.Getenv("FORGO_GPU_REQUIRE_CUDA") != "" && !bytes.Contains(out, []byte("cuda: vecops ok")) {
		t.Errorf("CUDA did not run")
	}
	for _, n := range []struct{ name, stage string }{{"vecops", "comp"}, {"vert", "vert"}, {"frag", "frag"}} {
		validate(t, dir, "spirv-val", "--target-env", "vulkan1.1", n.name+".spv")
		validate(t, dir, "glslangValidator", n.name+"."+n.stage+".glsl")
		validate(t, dir, "naga", n.name+".wgsl")
		if n.stage != "comp" {
			validate(t, dir, "glslangValidator", n.name+"_es."+n.stage+".glsl")
		}
		if n.stage == "comp" {
			validateOpenCL(t, dir, n.name+".cl")
			validate(t, dir, "ptxas", "-arch=sm_75", "-o", os.DevNull, n.name+".ptx")
		}
		if runtime.GOOS == "darwin" {
			validate(t, dir, "xcrun", "-sdk", "macosx", "metal", "-c", n.name+".metal", "-o", os.DevNull)
		}
	}
}

const vecOpsProgram = `package main

import (
	"fmt"
	"os"

	"fgo/gpu"
)

// The example of forgo issue #256.

type Vary struct{ UV gpu.Vec2[float32] }

func hash(p gpu.Vec3[uint32]) gpu.Vec3[uint32] {
	p = p*1664525 + 1013904223
	p.X += p.Y * p.Z
	return p ^ p>>16
}

//fgo:fragment
func frag(v Vary) gpu.Vec4[float32] {
	p := v.UV*2 - 1
	p += .1 * p.YX()
	h := hash(gpu.Vec3[uint32]{X: uint32(p.X), Y: uint32(p.Y)})
	return gpu.Vec4[float32]{X: p.X, Y: p.Y, Z: float32(h.X), W: 1}
}

//fgo:vertex
func vert(pos gpu.Vec2[float32], u Params) (gpu.Vec4[float32], Vary) {
	p := u.M * gpu.Vec4[float32]{pos.X, pos.Y, 0, 1}
	return p, Vary{UV: (p.XY() + 1) / 2}
}

type Params struct {
	M gpu.Mat4
	K int32
}

const (
	nf = 25
	ni = 17
	nu = 13
)

// vecops computes, for invocation i, every operator on vectors a and b
// of float32s, c and d of int32s, and e and f of uint32s, the i'th of
// each input buffer. It writes nf, ni and nu results for each.
//
//fgo:kernel workgroup(4)
func vecops(fo gpu.Buffer[gpu.Vec4[float32]], io gpu.Buffer[gpu.Vec4[int32]], uo gpu.Buffer[gpu.Vec4[uint32]], fin gpu.Buffer[gpu.Vec4[float32]], iin gpu.Buffer[gpu.Vec4[int32]], uin gpu.Buffer[gpu.Vec4[uint32]], p Params) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(fin))/2 {
		return
	}
	a, b := fin[2*i], fin[2*i+1]
	c, d := iin[2*i], iin[2*i+1]
	e, f := uin[2*i], uin[2*i+1]
	o := i * nf
	fo[o+0] = a + b
	fo[o+1] = a - b
	fo[o+2] = a * b
	fo[o+3] = a / b
	fo[o+4] = a * 3
	fo[o+5] = .5 * a
	fo[o+6] = a + 1
	fo[o+7] = 1 - a
	fo[o+8] = a / 4
	fo[o+9] = 8 / b
	fo[o+10] = -a
	fo[o+11] = +a
	fo[o+12] = p.M * a
	fo[o+13] = p.M * p.M * a
	g := a
	g += b
	g *= 2
	g -= gpu.Splat4[float32](1)
	g /= b
	fo[o+14] = g
	xy := a.YX()
	zyx := a.ZYX() + b.XXY()
	fo[o+15] = gpu.Vec4[float32]{xy.X, xy.Y, zyx.X, zyx.Z}
	fo[o+16] = a.WZYX()
	fo[o+17] = a.XXYY() * b.WWZZ()
	fo[o+18] = gpu.Convert4[float32](c)
	fo[o+19] = gpu.Convert4[float32](e % 4096)
	fo[o+20] = gpu.Splat4(a.X) + gpu.Splat4[float32](2)
	q := a.XY()*2 - 1
	q += .25 * q.YX()
	fo[o+21] = gpu.Vec4[float32]{q.X, q.Y, 0, 0}
	fo[o+22] = (a - b) * (a + b) / 2
	fo[o+23] = gpu.Convert4[float32](gpu.Convert4[int32](a))
	m3 := gpu.Mat3{Cols: [3]gpu.Vec3[float32]{a.XYZ(), b.XYZ(), a.ZYX()}}
	m2 := gpu.Mat2{Cols: [2]gpu.Vec2[float32]{b.XY(), a.WZ()}}
	r3, r2 := m3*m3*b.XYZ(), m2*a.XY()
	fo[o+24] = gpu.Vec4[float32]{r3.X, r3.Y, r3.Z, r2.X + r2.Y}

	o = i * ni
	io[o+0] = c + d
	io[o+1] = c - d
	io[o+2] = c * d
	io[o+3] = c / d
	io[o+4] = c % d
	io[o+5] = c & d
	io[o+6] = c | d
	io[o+7] = c ^ d
	io[o+8] = c &^ d
	io[o+9] = c<<2 + c>>1
	io[o+10] = c << gpu.Convert4[int32](e%8)
	io[o+11] = ^c + -d
	io[o+12] = c >> p.K
	h := c
	h %= 7
	h <<= 1
	h |= d
	h ^= 3
	io[o+13] = h
	io[o+14] = gpu.Convert4[int32](a)
	io[o+15] = gpu.Convert4[int32](e)
	io[o+16] = c>>gpu.Convert4[int32](f%64) + c<<gpu.Convert4[int32](e%40)

	o = i * nu
	uo[o+0] = e + f
	uo[o+1] = e*1664525 + 1013904223
	uo[o+2] = e / f
	uo[o+3] = e % f
	uo[o+4] = e>>(f%32) | e<<3
	uo[o+5] = ^e &^ f
	h3 := hash(e.XYZ())
	uo[o+6] = gpu.Vec4[uint32]{h3.X, h3.Y, h3.Z, 0}
	uo[o+7] = gpu.Convert4[uint32](c)
	uo[o+8] = gpu.Convert4[uint32](b * b)
	k := e
	k *= f
	k >>= 3
	k &= 0xffff
	uo[o+9] = k
	uo[o+10] = 7 - e
	uo[o+11] = gpu.Splat4(e.W) ^ f.WZYX()
	uo[o+12] = e>>f | e<<(f%40)
}

// The same arithmetic, part by part.

func each4f(a, b gpu.Vec4[float32], f func(x, y float32) float32) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{f(a.X, b.X), f(a.Y, b.Y), f(a.Z, b.Z), f(a.W, b.W)}
}

func each4i(a, b gpu.Vec4[int32], f func(x, y int32) int32) gpu.Vec4[int32] {
	return gpu.Vec4[int32]{f(a.X, b.X), f(a.Y, b.Y), f(a.Z, b.Z), f(a.W, b.W)}
}

func each4u(a, b gpu.Vec4[uint32], f func(x, y uint32) uint32) gpu.Vec4[uint32] {
	return gpu.Vec4[uint32]{f(a.X, b.X), f(a.Y, b.Y), f(a.Z, b.Z), f(a.W, b.W)}
}

func mats(a, b gpu.Vec4[float32]) gpu.Vec4[float32] {
	m3 := gpu.Mat3{Cols: [3]gpu.Vec3[float32]{{a.X, a.Y, a.Z}, {b.X, b.Y, b.Z}, {a.Z, a.Y, a.X}}}
	m2 := gpu.Mat2{Cols: [2]gpu.Vec2[float32]{{b.X, b.Y}, {a.W, a.Z}}}
	r3 := m3.Mul(m3).MulVec(gpu.Vec3[float32]{b.X, b.Y, b.Z})
	r2 := m2.MulVec(gpu.Vec2[float32]{a.X, a.Y})
	return gpu.Vec4[float32]{r3.X, r3.Y, r3.Z, r2.X + r2.Y}
}

func hashPart(x, y, z uint32) (uint32, uint32, uint32) {
	x, y, z = x*1664525+1013904223, y*1664525+1013904223, z*1664525+1013904223
	x += y * z
	return x ^ x>>16, y ^ y>>16, z ^ z>>16
}

func want(a, b gpu.Vec4[float32], c, d gpu.Vec4[int32], e, f gpu.Vec4[uint32], p Params) (fs []gpu.Vec4[float32], is []gpu.Vec4[int32], us []gpu.Vec4[uint32]) {
	k := func(s float32) gpu.Vec4[float32] { return gpu.Vec4[float32]{s, s, s, s} }
	add := func(x, y float32) float32 { return x + y }
	sub := func(x, y float32) float32 { return x - y }
	mul := func(x, y float32) float32 { return x * y }
	div := func(x, y float32) float32 { return x / y }
	g := each4f(each4f(each4f(each4f(a, b, add), k(2), mul), k(1), sub), b, div)
	qx, qy := a.X*2-1, a.Y*2-1
	qx, qy = qx+.25*qy, qy+.25*qx
	fs = []gpu.Vec4[float32]{
		each4f(a, b, add), each4f(a, b, sub), each4f(a, b, mul), each4f(a, b, div),
		each4f(a, k(3), mul), each4f(k(.5), a, mul), each4f(a, k(1), add), each4f(k(1), a, sub),
		each4f(a, k(4), div), each4f(k(8), b, div), each4f(k(0), a, sub), a,
		p.M.MulVec(a), p.M.Mul(p.M).MulVec(a), g,
		{a.Y, a.X, a.Z + b.X, a.X + b.Y}, {a.W, a.Z, a.Y, a.X},
		{a.X * b.W, a.X * b.W, a.Y * b.Z, a.Y * b.Z},
		{float32(c.X), float32(c.Y), float32(c.Z), float32(c.W)},
		{float32(e.X % 4096), float32(e.Y % 4096), float32(e.Z % 4096), float32(e.W % 4096)},
		{a.X + 2, a.X + 2, a.X + 2, a.X + 2},
		{qx, qy, 0, 0},
		each4f(each4f(each4f(a, b, sub), each4f(a, b, add), mul), k(2), div),
		{float32(int32(a.X)), float32(int32(a.Y)), float32(int32(a.Z)), float32(int32(a.W))},
		mats(a, b),
	}
	ki := func(s int32) gpu.Vec4[int32] { return gpu.Vec4[int32]{s, s, s, s} }
	h := each4i(each4i(each4i(each4i(c, ki(7), func(x, y int32) int32 { return x % y }), ki(1), func(x, y int32) int32 { return x << y }), d, func(x, y int32) int32 { return x | y }), ki(3), func(x, y int32) int32 { return x ^ y })
	is = []gpu.Vec4[int32]{
		each4i(c, d, func(x, y int32) int32 { return x + y }),
		each4i(c, d, func(x, y int32) int32 { return x - y }),
		each4i(c, d, func(x, y int32) int32 { return x * y }),
		each4i(c, d, func(x, y int32) int32 { return x / y }),
		each4i(c, d, func(x, y int32) int32 { return x % y }),
		each4i(c, d, func(x, y int32) int32 { return x & y }),
		each4i(c, d, func(x, y int32) int32 { return x | y }),
		each4i(c, d, func(x, y int32) int32 { return x ^ y }),
		each4i(c, d, func(x, y int32) int32 { return x &^ y }),
		each4i(c, c, func(x, _ int32) int32 { return x<<2 + x>>1 }),
		each4i(c, gpu.Vec4[int32]{int32(e.X % 8), int32(e.Y % 8), int32(e.Z % 8), int32(e.W % 8)}, func(x, y int32) int32 { return x << y }),
		each4i(c, d, func(x, y int32) int32 { return ^x + -y }),
		each4i(c, c, func(x, _ int32) int32 { return x >> p.K }),
		h,
		{int32(a.X), int32(a.Y), int32(a.Z), int32(a.W)},
		{int32(e.X), int32(e.Y), int32(e.Z), int32(e.W)},
		each4i(each4i(c, gpu.Vec4[int32]{int32(f.X % 64), int32(f.Y % 64), int32(f.Z % 64), int32(f.W % 64)}, func(x, y int32) int32 { return x >> y }),
			each4i(c, gpu.Vec4[int32]{int32(e.X % 40), int32(e.Y % 40), int32(e.Z % 40), int32(e.W % 40)}, func(x, y int32) int32 { return x << y }),
			func(x, y int32) int32 { return x + y }),
	}
	hx, hy, hz := hashPart(e.X, e.Y, e.Z)
	us = []gpu.Vec4[uint32]{
		each4u(e, f, func(x, y uint32) uint32 { return x + y }),
		each4u(e, e, func(x, _ uint32) uint32 { return x*1664525 + 1013904223 }),
		each4u(e, f, func(x, y uint32) uint32 { return x / y }),
		each4u(e, f, func(x, y uint32) uint32 { return x % y }),
		each4u(e, f, func(x, y uint32) uint32 { return x>>(y%32) | x<<3 }),
		each4u(e, f, func(x, y uint32) uint32 { return ^x &^ y }),
		{hx, hy, hz, 0},
		{uint32(c.X), uint32(c.Y), uint32(c.Z), uint32(c.W)},
		{uint32(b.X * b.X), uint32(b.Y * b.Y), uint32(b.Z * b.Z), uint32(b.W * b.W)},
		each4u(e, f, func(x, y uint32) uint32 { return x * y >> 3 & 0xffff }),
		each4u(e, e, func(x, _ uint32) uint32 { return 7 - x }),
		each4u(gpu.Vec4[uint32]{e.W, e.W, e.W, e.W}, gpu.Vec4[uint32]{f.W, f.Z, f.Y, f.X}, func(x, y uint32) uint32 { return x ^ y }),
		each4u(e, f, func(x, y uint32) uint32 { return x>>y | x<<(y%40) }),
	}
	return
}

func check(cond bool, format string, args ...any) {
	if !cond {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		os.Exit(1)
	}
}

const n = 8

func inputs() (fin gpu.Buffer[gpu.Vec4[float32]], iin gpu.Buffer[gpu.Vec4[int32]], uin gpu.Buffer[gpu.Vec4[uint32]], p Params) {
	fin, iin, uin = gpu.NewBuffer[gpu.Vec4[float32]](2*n), gpu.NewBuffer[gpu.Vec4[int32]](2*n), gpu.NewBuffer[gpu.Vec4[uint32]](2*n)
	for i := range 2 * n {
		s := float32(i)
		// The b vectors are powers of two, so that division is exact on
		// every device.
		fin[i] = gpu.Vec4[float32]{s - 3.5, s * 1.25, 2 - s, s*s/4 + 1}
		if i%2 == 1 {
			fin[i] = gpu.Vec4[float32]{float32(int(1) << (i % 4)), 2, -4, .5}
		}
		iin[i] = gpu.Vec4[int32]{int32(i*37 - 100), int32(-i), int32(i * i * 1001), int32(5 - i)}
		if i%2 == 1 {
			iin[i] = gpu.Vec4[int32]{int32(i%5 + 1), -3, int32(i + 2), 7}
		}
		uin[i] = gpu.Vec4[uint32]{uint32(i) * 2654435761, uint32(i + 3), 0xdeadbeef ^ uint32(i), uint32(i * 100)}
		if i%2 == 1 {
			uin[i] = gpu.Vec4[uint32]{uint32(i%7 + 1), 5, uint32(i + 31), 1 << (i % 30)}
		}
	}
	for c := range 4 {
		p.M.Cols[c] = gpu.Vec4[float32]{float32(c + 1), 0, 1, float32(c % 2)}
		p.M.Cols[c].Y = 2
	}
	p.K = 3
	return
}

func run(dev *gpu.Device) (fo gpu.Buffer[gpu.Vec4[float32]], io gpu.Buffer[gpu.Vec4[int32]], uo gpu.Buffer[gpu.Vec4[uint32]]) {
	fin, iin, uin, p := inputs()
	fo, io, uo = gpu.NewBuffer[gpu.Vec4[float32]](n*nf), gpu.NewBuffer[gpu.Vec4[int32]](n*ni), gpu.NewBuffer[gpu.Vec4[uint32]](n*nu)
	err := gpu.Launch7(dev, gpu.Threads(n), vecops, fo, io, uo, fin, iin, uin, p)
	check(err == nil, "%s: vecops: %v", dev, err)
	return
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
	fo, io, uo := run(gpu.CPU())
	fin, iin, uin, p := inputs()
	for i := range n {
		fs, is, us := want(fin[2*i], fin[2*i+1], iin[2*i], iin[2*i+1], uin[2*i], uin[2*i+1], p)
		for j, w := range fs {
			check(fo[i*nf+j] == w, "cpu: invocation %d: float result %d = %v, want %v", i, j, fo[i*nf+j], w)
		}
		for j, w := range is {
			check(io[i*ni+j] == w, "cpu: invocation %d: int result %d = %v, want %v", i, j, io[i*ni+j], w)
		}
		for j, w := range us {
			check(uo[i*nu+j] == w, "cpu: invocation %d: uint result %d = %v, want %v", i, j, uo[i*nu+j], w)
		}
	}
	// The operators in ordinary code, outside GPU functions.
	h := hash(gpu.Vec3[uint32]{1, 2, 3})
	hx, hy, hz := hashPart(1, 2, 3)
	check(h == gpu.Vec3[uint32]{hx, hy, hz}, "hash = %v", h)
	_, err := gpu.NewPipeline(vert, frag)
	check(err == nil, "NewPipeline: %v", err)
	fmt.Println("cpu: vecops ok")

	for _, d := range []struct {
		name string
		open func() (*gpu.Device, error)
	}{{"metal", gpu.Metal}, {"vulkan", gpu.Vulkan}, {"webgpu", gpu.WebGPU}, {"cuda", gpu.CUDA}} {
		dev, err := d.open()
		if err != nil {
			fmt.Printf("%s: %v\n", d.name, err)
			continue
		}
		gfo, gio, guo := run(dev)
		for i := range fo {
			check(gfo[i] == fo[i], "%s: float result %d of invocation %d = %v, cpu %v", d.name, i%nf, i/nf, gfo[i], fo[i])
		}
		for i := range io {
			check(gio[i] == io[i], "%s: int result %d of invocation %d = %v, cpu %v", d.name, i%ni, i/ni, gio[i], io[i])
		}
		for i := range uo {
			check(guo[i] == uo[i], "%s: uint result %d of invocation %d = %v, cpu %v", d.name, i%nu, i/nu, guo[i], uo[i])
		}
		pl, err := gpu.NewPipeline(vert, frag)
		check(err == nil, "NewPipeline: %v", err)
		check(pl.Compile(dev) == nil, "%s: compiling the pipeline: %v", d.name, pl.Compile(dev))
		fmt.Printf("%s: vecops ok\n", d.name)
	}

	dump("vecops", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(vecops, b) })
	dump("vert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(vert, b) })
	dump("frag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(frag, b) })
}
`

// TestGPUVecOpErrors checks that operators on vectors of different sizes
// or element types, and the operators vectors and matrices do not have,
// are compile errors at the operator, in GPU code and elsewhere.
func TestGPUVecOpErrors(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()
	src := `package main

import "fgo/gpu"

//fgo:kernel
func k(out gpu.Buffer[gpu.Vec4[float32]]) {
	a := gpu.Vec4[float32]{1, 2, 3, 4}
	b := gpu.Vec3[float32]{1, 2, 3}
	i := gpu.Vec4[int32]{1, 2, 3, 4}
	var m gpu.Mat4
	_ = a + b // ERROR "mismatched types gpu.Vec4[float32] and gpu.Vec3[float32]"
	_ = a + i // ERROR "mismatched types gpu.Vec4[float32] and gpu.Vec4[int32]"
	_ = a * int32(2) // ERROR "mismatched types gpu.Vec4[float32] and int32"
	_ = i * 1.5 // ERROR "1.5 (untyped float constant) truncated to int32"
	_ = a % a // ERROR "operator % not defined on gpu.Vec4[float32]: its elements are not integers"
	_ = a << 1 // ERROR "operator << not defined on gpu.Vec4[float32]: its elements are not integers"
	_ = ^a // ERROR "operator ^ not defined on a (variable of struct type gpu.Vec4[float32])"
	_ = 1 << i // ERROR "cannot shift untyped int by a vector"
	_ = a * m // ERROR "gpu.Vec4[float32] * gpu.Mat4 is not defined; write the matrix first"
	_ = m + m // ERROR "operator + not defined on gpu.Mat4; only * is"
	_ = m * b // ERROR "mismatched types gpu.Mat4 and gpu.Vec3[float32]"
	_ = m * i // ERROR "mismatched types gpu.Mat4 and gpu.Vec4[int32]"
	_ = a < a // ERROR "operator < not defined on struct"
	a += b // ERROR "mismatched types gpu.Vec4[float32] and gpu.Vec3[float32]"
	a++ // ERROR "non-numeric type gpu.Vec4[float32]"
	out[0] = a
}

func main() {
	u := gpu.Vec2[uint32]{1, 2}
	v := gpu.Vec2[int]{1, 2}
	_ = u + v // ERROR "mismatched types gpu.Vec2[uint32] and gpu.Vec2[int]"
	_ = u >> -1 // ERROR "negative shift count"
}
`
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
			if strings.Contains(g, msg) {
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
