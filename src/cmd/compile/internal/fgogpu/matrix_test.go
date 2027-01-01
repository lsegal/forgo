// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu_test

import (
	"bytes"
	"internal/testenv"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// matrixProgram multiplies a Mat2, a Mat3 and a Mat4 by their inverses
// in a kernel, on the CPU device and on every GPU device the machine
// has, and checks that the products are identities. The matrices reach
// the kernel in its parameter block, with the Mat3 followed by a
// float32. On Metal it also draws with a vertex shader that uses
// Inverse and Transpose and a fragment shader whose uniform block holds
// a Mat3 followed by a float32, and checks the color. It writes out the
// code of every GPU function, including the vertex shader of the
// example in issue #257, for the backends' validators.
const matrixProgram = `package main

import (
	"fmt"
	"os"
	"strings"

	"fgo/gpu"
)

type Camera struct {
	View   gpu.Mat4
	Normal gpu.Mat3
}

type Vary struct{ Normal gpu.Vec3[float32] }

//fgo:vertex
func vert(pos gpu.Vec4[float32], normal gpu.Vec3[float32], c Camera) (gpu.Vec4[float32], Vary) {
	eye := gpu.Inverse(c.View).MulVec(gpu.Vec4[float32]{W: 1})
	n := gpu.Transpose(c.Normal).MulVec(normal)
	return c.View.MulVec(pos.Sub(eye)), Vary{Normal: n}
}

//fgo:fragment
func frag(v Vary) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{v.Normal.X, v.Normal.Y, v.Normal.Z, 1}
}

type Tone struct {
	M gpu.Mat3
	S float32
}

//fgo:vertex
func toneVert(pos gpu.Vec2[float32], normal gpu.Vec3[float32], c Camera) (gpu.Vec4[float32], Vary) {
	p := gpu.Inverse(c.View).MulVec(gpu.Vec4[float32]{pos.X, pos.Y, 0, 1})
	return p, Vary{Normal: gpu.Transpose(c.Normal).MulVec(normal)}
}

//fgo:fragment
func toneFrag(v Vary, t Tone) gpu.Vec4[float32] {
	c := t.M.MulVec(v.Normal).Scale(t.S)
	return gpu.Vec4[float32]{c.X, c.Y, c.Z, 1}
}

type Mats struct {
	A3 gpu.Mat3
	S  float32
	A2 gpu.Mat2
	A4 gpu.Mat4
}

// results is the number of values inverses writes.
const results = 2*2 + 3*3 + 4*4 + 10

func put3(out gpu.Buffer[float32], at uint32, m gpu.Mat3) {
	for c := 0; c < 3; c++ {
		col := m.Cols[c]
		out[at+uint32(3*c)] = col.X
		out[at+uint32(3*c)+1] = col.Y
		out[at+uint32(3*c)+2] = col.Z
	}
}

//fgo:kernel workgroup(1)
func inverses(out gpu.Buffer[float32], m Mats) {
	i2 := m.A2.Mul(gpu.Inverse(m.A2))
	i4 := gpu.Inverse(m.A4).Mul(m.A4)
	for c := 0; c < 2; c++ {
		out[2*c] = i2.Cols[c].X
		out[2*c+1] = i2.Cols[c].Y
	}
	put3(out, 4, m.A3.Mul(gpu.Inverse(m.A3)))
	for c := 0; c < 4; c++ {
		col := i4.Cols[c]
		out[13+4*c] = col.X
		out[13+4*c+1] = col.Y
		out[13+4*c+2] = col.Z
		out[13+4*c+3] = col.W
	}
	n := 29
	out[n] = m.S
	out[n+1] = gpu.Determinant(m.A2)
	out[n+2] = gpu.Determinant(m.A3)
	out[n+3] = gpu.Determinant(m.A4)
	out[n+4] = gpu.Transpose(m.A2).Cols[1].X
	out[n+5] = gpu.Transpose(m.A3).Cols[0].Z
	out[n+6] = gpu.Transpose(m.A4).Cols[3].Y
	lit := gpu.Mat2{Cols: [2]gpu.Vec2[float32]{{1, 2}, {3, 4}}}
	v := lit.MulVec(gpu.Vec2[float32]{1, 1})
	out[n+7] = v.X
	out[n+8] = v.Y
	out[n+9] = m.A3.MulVec(gpu.Vec3[float32]{1, 2, 3}).Z
}

func check(cond bool, format string, args ...any) {
	if !cond {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		os.Exit(1)
	}
}

func near(got, want float32) bool {
	d := got - want
	return d > -1e-4*max(1, gpu.Abs(want)) && d < 1e-4*max(1, gpu.Abs(want))
}

func mats() Mats {
	var m Mats
	m.A2.Cols = [2]gpu.Vec2[float32]{{3, 1}, {2, 4}}
	m.A3.Cols = [3]gpu.Vec3[float32]{{2, 0, 1}, {1, 3, 0}, {0, 1, 4}}
	m.S = 0.625
	m.A4.Cols = [4]gpu.Vec4[float32]{{4, 1, 0, 2}, {1, 5, 1, 0}, {0, 2, 6, 1}, {1, 0, 1, 3}}
	return m
}

func run(name string, dev *gpu.Device) {
	m := mats()
	out := gpu.NewBuffer[float32](results)
	check(gpu.Launch2(dev, gpu.Threads(1), inverses, out, m) == nil, "%s: inverses", name)
	at := 0
	for _, n := range []int{2, 3, 4} {
		for c := range n {
			for r := range n {
				want := float32(0)
				if r == c {
					want = 1
				}
				check(near(out[at], want), "%s: Mat%d times its inverse: [%d][%d] = %v, want %v", name, n, c, r, out[at], want)
				at++
			}
		}
	}
	want := []float32{
		m.S,
		10, gpu.Determinant(m.A3), gpu.Determinant(m.A4),
		m.A2.Cols[0].Y, m.A3.Cols[2].X, m.A4.Cols[1].W,
		4, 6,
		m.A3.Cols[0].Z + 2*m.A3.Cols[1].Z + 3*m.A3.Cols[2].Z,
	}
	for i, w := range want {
		check(near(out[at+i], w), "%s: out[%d] = %v, want %v", name, at+i, out[at+i], w)
	}
	fmt.Printf("%s: matrices ok\n", name)
}

func render() {
	dev, err := gpu.Metal()
	if err != nil {
		fmt.Println("metal:", err)
		return
	}
	pl, err := gpu.NewPipeline(toneVert, toneFrag)
	check(err == nil, "NewPipeline: %v", err)
	// A square from -2 to 2, which the inverse of View scales to the
	// whole target.
	square := gpu.Buffer[gpu.Vec2[float32]]{{-2, -2}, {2, -2}, {2, 2}, {-2, -2}, {2, 2}, {-2, 2}}
	normal := gpu.Vec3[float32]{0.5, 0.25, 1}
	normals := gpu.NewBuffer[gpu.Vec3[float32]](len(square))
	for i := range normals {
		normals[i] = normal
	}
	var cam Camera
	cam.View.Cols = [4]gpu.Vec4[float32]{{2, 0, 0, 0}, {0, 2, 0, 0}, {0, 0, 1, 0}, {0, 0, 0, 1}}
	cam.Normal.Cols = [3]gpu.Vec3[float32]{{0.5, 0, 0.25}, {0, 1, 0}, {0.25, 0, 0.5}}
	var tone Tone
	tone.M.Cols = [3]gpu.Vec3[float32]{{1, 0, 0}, {0, 0.5, 0}, {0.25, 0, 0.5}}
	tone.S = 0.8
	const size = 4
	target := gpu.NewTarget(size, size)
	err = pl.Draw(dev, target, len(square), gpu.VertexArgs(toneVert, square, normals, cam), gpu.FragmentArgs(toneFrag, tone))
	check(err == nil, "metal: draw: %v", err)
	c := tone.M.MulVec(gpu.Transpose(cam.Normal).MulVec(normal)).Scale(tone.S)
	want := [4]float32{c.X, c.Y, c.Z, 1}
	for p := range size * size {
		for i := range 4 {
			got := float32(target.Pix[4*p+i]) / 255
			check(got > want[i]-0.01 && got < want[i]+0.01, "metal: pixel %d component %d = %v, want %v", p, i, got, want[i])
		}
	}
	fmt.Println("metal: render ok")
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
	if ext == "comp" {
		src, _ := source(gpu.MSL)
		check(strings.Contains(src, "fgo_mat4_inverse("), "%s: MSL does not write out the inverse", name)
	}
}

func main() {
	run("cpu", gpu.CPU())
	for _, d := range []struct {
		name string
		open func() (*gpu.Device, error)
	}{{"metal", gpu.Metal}, {"vulkan", gpu.Vulkan}, {"cuda", gpu.CUDA}} {
		dev, err := d.open()
		if err != nil {
			fmt.Printf("%s: %v\n", d.name, err)
			continue
		}
		run(d.name, dev)
	}
	render()
	dump("inverses", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(inverses, b) })
	dump("vert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(vert, b) })
	dump("frag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(frag, b) })
	dump("toneVert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(toneVert, b) })
	dump("toneFrag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(toneFrag, b) })
	fmt.Println("ok")
}
`

// TestGPUMatrices builds and runs matrixProgram, then checks the code it
// writes out with the backends' validators.
func TestGPUMatrices(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module gpumat\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(matrixProgram), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("cpu: matrices ok")) || !bytes.Contains(out, []byte("\nok\n")) {
		t.Fatalf("the program did not finish")
	}
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" && os.Getenv("FORGO_GPU_REQUIRE_METAL") != "" {
		if !bytes.Contains(out, []byte("metal: matrices ok")) || !bytes.Contains(out, []byte("metal: render ok")) {
			t.Errorf("Metal did not run")
		}
	}
	if os.Getenv("FORGO_GPU_REQUIRE_VULKAN") != "" && !bytes.Contains(out, []byte("vulkan: matrices ok")) {
		t.Errorf("Vulkan did not run")
	}
	if os.Getenv("FORGO_GPU_REQUIRE_CUDA") != "" && !bytes.Contains(out, []byte("cuda: matrices ok")) {
		t.Errorf("CUDA did not run")
	}
	for _, n := range []struct{ name, stage string }{{"inverses", "comp"}, {"vert", "vert"}, {"frag", "frag"}, {"toneVert", "vert"}, {"toneFrag", "frag"}} {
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
