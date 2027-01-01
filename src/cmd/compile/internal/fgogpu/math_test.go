// Copyright 2027 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// mathCalls are the calls of gpu math functions that mathProgram's kernel
// makes, each on float32 vectors and on each of their components as
// float32. In them, v and w are vectors with components below and above
// 0, p is a vector of positive components, s is v scaled so that its
// components lie between integers (away from halves), and splat(c) is a
// vector of c.
var mathCalls = []string{
	"gpu.Sqrt(p)", "gpu.InverseSqrt(p)",
	"gpu.Abs(v)", "gpu.Floor(s)", "gpu.Ceil(s)", "gpu.Trunc(s)", "gpu.Round(s)", "gpu.Fract(s)",
	"gpu.Mod(s, splat(0.7))", "gpu.Mod(s, splat(-0.7))", "gpu.Sign(v)", "gpu.Sign(v.Sub(v))",
	"gpu.Step(splat(0.1), v)", "gpu.Smoothstep(splat(-0.5), splat(0.5), v)",
	"gpu.Smoothstep(splat(0.5), splat(-0.5), v)",
	"gpu.Sin(s)", "gpu.Cos(s)", "gpu.Tan(v)", "gpu.Asin(v)", "gpu.Acos(v)", "gpu.Atan(s)",
	"gpu.Atan2(v, w)", "gpu.Sinh(s)", "gpu.Cosh(s)", "gpu.Tanh(s)",
	"gpu.Exp(s)", "gpu.Exp2(s)", "gpu.Log(p)", "gpu.Log2(p)", "gpu.Pow(p, w)",
	"gpu.Min(v, w)", "gpu.Max(v, w)", "gpu.Clamp(v, splat(-0.2), splat(0.3))", "gpu.Mix(v, w, 0.3)",
}

var mathVars = regexp.MustCompile(`\b[vwps]\b`)

// mathProgram returns a program that runs a kernel calling every gpu
// math function on scalars and on vectors, below and above 0, on the
// CPU and on each GPU device, and compares the results; it writes the
// kernel's and the fragment shader pattern's generated code out as
// runProgram does. pattern is the example of issue #255.
func mathProgram() string {
	var rows []string
	for _, c := range mathCalls {
		rows = append(rows, c)
		var comps []string
		for _, x := range []string{"X", "Y", "Z", "W"} {
			s := mathVars.ReplaceAllString(strings.ReplaceAll(c, "v.Sub(v)", "(v - v)"), "$0."+x)
			comps = append(comps, strings.ReplaceAll(s, "splat(", "float32("))
		}
		rows = append(rows, "gpu.Vec4[float32]{"+strings.Join(comps, ", ")+"}")
	}
	rows = append(rows,
		// Vector-only functions and other vector sizes.
		"gpu.Vec4[float32]{gpu.Distance(v, w), gpu.Length(v), gpu.Distance(xy(v), xy(w)), gpu.Distance(xyz(v), xyz(w))}",
		"gpu.Normalize(v)",
		"gpu.Reflect(v, gpu.Normalize(w))",
		"vec3(gpu.Reflect(xyz(v), gpu.Normalize(xyz(w))), gpu.Length(gpu.Fract(xy(s))))",
		"vec3(gpu.Cos(xyz(s)), gpu.Mix(v.X, w.X, 0.75))",
		"vec3(gpu.Mix(xyz(v), xyz(w), 0.25), gpu.Smoothstep(0.1, 0.9, gpu.Distance(xy(v), gpu.Floor(xy(s)))))",
		"vec2(gpu.Atan2(xy(v), xy(w)), gpu.Step(xy(w), xy(v)))",
		"vec2(gpu.Clamp(xy(v), gpu.Vec2[float32]{-0.1, -0.2}, gpu.Vec2[float32]{0.2, 0.1}), gpu.Pow(xy(p), xy(p)))",
		// Bits.
		"gpu.Vec4[float32]{gpu.Float32frombits(gpu.Float32bits(v.X) ^ 0x80000000), float32(gpu.Float32bits(v.Y) >> 20), float32(gpu.Float32bits(1) >> 8), gpu.Float32frombits(0x40490fdb)}",
		// Integer vectors and scalars.
		"fl(gpu.Abs(iv))",
		"fl(gpu.Min(iv, gpu.Vec4[int32]{2, -1, 0, 7}))",
		"fl(gpu.Max(iv, gpu.Vec4[int32]{2, -1, 0, 7}))",
		"fl(gpu.Clamp(iv, gpu.Vec4[int32]{-3, -3, -3, -3}, gpu.Vec4[int32]{4, 4, 4, 4}))",
		"gpu.Vec4[float32]{float32(gpu.Abs(iv.X)), float32(gpu.Min(iv.Y, 1)), float32(gpu.Max(iv.Z, -2)), float32(gpu.Clamp(iv.X, -1, 1))}",
		"flu(gpu.Min(uv, gpu.Vec4[uint32]{3, 3, 3, 3}).Add(gpu.Max(uv, gpu.Vec4[uint32]{5, 0, 9, 2})).Add(gpu.Abs(uv)))",
		"flu(gpu.Clamp(uv, gpu.Vec4[uint32]{2, 2, 2, 2}, gpu.Vec4[uint32]{6, 6, 6, 6}))",
		"gpu.Vec4[float32]{float32(gpu.Clamp(uv.X, 2, 6)), gpu.Sqrt(2), gpu.Mix(0, 1, 0.25), gpu.Round(2.5) + gpu.Round(-0.5)}",
	)
	var body strings.Builder
	for i, r := range rows {
		fmt.Fprintf(&body, "\tout[o+%d] = %s\n", i, r)
	}
	return strings.NewReplacer("ROWS", fmt.Sprint(len(rows)), "BODY", body.String()).Replace(mathProgramTemplate)
}

const mathProgramTemplate = `package main

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"

	"fgo/gpu"
)

const rows = ROWS

func splat(c float32) gpu.Vec4[float32] { return gpu.Vec4[float32]{c, c, c, c} }

func xy(v gpu.Vec4[float32]) gpu.Vec2[float32]  { return gpu.Vec2[float32]{v.X, v.Y} }
func xyz(v gpu.Vec4[float32]) gpu.Vec3[float32] { return gpu.Vec3[float32]{v.X, v.Y, v.Z} }

func vec3(a gpu.Vec3[float32], w float32) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{a.X, a.Y, a.Z, w}
}

func vec2(a, b gpu.Vec2[float32]) gpu.Vec4[float32] { return gpu.Vec4[float32]{a.X, a.Y, b.X, b.Y} }

func fl(a gpu.Vec4[int32]) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{float32(a.X), float32(a.Y), float32(a.Z), float32(a.W)}
}

func flu(a gpu.Vec4[uint32]) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{float32(a.X), float32(a.Y), float32(a.Z), float32(a.W)}
}

//fgo:kernel workgroup(16)
func shadermath(out gpu.Buffer[gpu.Vec4[float32]], in gpu.Buffer[gpu.Vec4[float32]]) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(in)) {
		return
	}
	v := in[i]
	w := gpu.Vec4[float32]{v.W, v.X*0.5 + 0.2, -v.Y, v.Z - 0.3}
	p := gpu.Max(gpu.Abs(v), splat(0.1))
	s := v.Scale(2.7)
	n := int32(i)
	iv := gpu.Vec4[int32]{n - 8, 3 - n, 2*n - 15, 5}
	uv := gpu.Vec4[uint32]{i, 15 - i, i * 3, 4}
	o := i * rows
BODY}

type Vary struct{ UV gpu.Vec2[float32] }

func palette(t float32) gpu.Vec3[float32] {
	return gpu.Cos(gpu.Vec3[float32]{X: t, Y: t + .33, Z: t + .67})
}

//fgo:fragment
func pattern(v Vary) gpu.Vec4[float32] {
	cell := gpu.Floor(v.UV)
	p := gpu.Fract(v.UV)
	angle := gpu.Atan2(p.Y, p.X) + gpu.Mod(cell.X, 2)
	edge := gpu.Smoothstep(.1, .9, gpu.Distance(p, cell)) * gpu.Step(.5, p.X)
	c := gpu.Mix(palette(angle), palette(gpu.Tanh(angle)), edge)
	return gpu.Vec4[float32]{X: c.X, Y: c.Y, Z: c.Z, W: gpu.Exp2(-gpu.Sign(p.Y))}
}

func check(cond bool, format string, args ...any) {
	if !cond {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		os.Exit(1)
	}
}

func run(dev *gpu.Device) gpu.Buffer[gpu.Vec4[float32]] {
	// Inputs whose components, and the vectors the kernel derives from
	// them, stay clear of the points where the functions jump (integers,
	// halves, edges) and of the ends of Asin's and Acos's domain.
	in := gpu.Buffer[gpu.Vec4[float32]]{
		{-0.07, 0.62, 0.24, 0.65}, {0.59, -0.69, 0.62, -0.84}, {0.24, -0.31, 0.47, -0.4}, {0.47, 0.24, -0.04, 0.66},
		{0.43, -0.05, -0.84, 0.7}, {-0.69, -0.49, 0.6, -0.8}, {-0.23, -0.82, -0.3, 0.24}, {0.61, 0.85, -0.05, 0.84},
		{0.07, -0.04, 0.5, 0.14}, {0.71, 0.13, 0.65, -0.23}, {0.06, 0.41, -0.05, 0.5}, {-0.1, 0.45, 0.59, 0.05},
		{0.59, -0.4, -0.11, 0.8}, {-0.82, -0.29, 0.62, 0.7}, {0.82, -0.49, 0.82, -0.13}, {0.46, 0.5, 0.49, -0.64},
	}
	out := gpu.NewBuffer[gpu.Vec4[float32]](len(in) * rows)
	err := gpu.Launch2(dev, gpu.Threads(len(in)), shadermath, out, in)
	check(err == nil, "%s: shadermath: %v", dev, err)
	return out
}

func main() {
	want := run(gpu.CPU())
	// A few values the CPU must get exactly.
	last := want[rows-1]
	check(last.Y == float32(math.Sqrt(2)) && last.Z == 0.25 && last.W == 2, "cpu: untyped constants: %v", last)
	for _, m := range []gpu.Vec4[float32]{want[2*8], want[2*9]} {
		// Mod(s, 0.7), then Mod(s, -0.7): the sign of y.
		check(m.X >= 0 && m.X < 0.7 && m.Y >= 0 && m.Y < 0.7 && m.Z >= 0 && m.Z < 0.7 && m.W >= 0 && m.W < 0.7 || m.X <= 0 && m.X > -0.7 && m.Y <= 0 && m.Y > -0.7 && m.Z <= 0 && m.Z > -0.7 && m.W <= 0 && m.W > -0.7, "cpu: Mod = %v", m)
	}
	check(want[2*8].X >= 0 && want[2*9].X <= 0, "cpu: Mod signs %v, %v", want[2*8], want[2*9])
	// A falling Smoothstep mirrors the rising one.
	sum := want[2*13].Add(want[2*14])
	check(math.Abs(float64(sum.X+sum.Y+sum.Z+sum.W-4)) < 1e-5 && want[2*14].Y == 0, "cpu: Smoothstep %v, %v", want[2*13], want[2*14])
	for i, v := range want {
		for _, c := range []float32{v.X, v.Y, v.Z, v.W} {
			check(!math.IsNaN(float64(c)) && !math.IsInf(float64(c), 0), "cpu: out[%d] = %v", i, v)
		}
	}
	for _, d := range []struct {
		name string
		open func() (*gpu.Device, error)
	}{{"metal", gpu.Metal}, {"vulkan", gpu.Vulkan}, {"webgpu", gpu.WebGPU}, {"cuda", gpu.CUDA}} {
		dev, err := d.open()
		if err != nil {
			fmt.Printf("%s: %v\n", d.name, err)
			continue
		}
		got := run(dev)
		for i := range want {
			g, w := got[i], want[i]
			gs, ws := []float32{g.X, g.Y, g.Z, g.W}, []float32{w.X, w.Y, w.Z, w.W}
			for c := range gs {
				diff := math.Abs(float64(gs[c] - ws[c]))
				check(diff <= 2e-3*max(1, math.Abs(float64(ws[c]))), "%s: invocation %d, row %d: %v, cpu %v", d.name, i/rows, i%rows, g, w)
			}
		}
		fmt.Printf("%s: math ok\n", d.name)
	}
	if runtime.GOOS == "js" {
		fmt.Println("ok")
		return
	}
	for _, b := range []gpu.Backend{gpu.SPIRV, gpu.MSL, gpu.GLSL, gpu.WGSL, gpu.OpenCL, gpu.PTX} {
		src, err := gpu.Source(shadermath, b)
		check(err == nil && src != "", "shadermath: no %s source: %v", b, err)
		ext := map[gpu.Backend]string{gpu.SPIRV: ".spv", gpu.MSL: ".metal", gpu.GLSL: ".comp.glsl", gpu.WGSL: ".wgsl", gpu.OpenCL: ".cl", gpu.PTX: ".ptx"}[b]
		check(os.WriteFile("shadermath"+ext, []byte(src), 0o666) == nil, "write")
		if b == gpu.OpenCL || b == gpu.PTX {
			continue
		}
		src, err = gpu.Source(pattern, b)
		check(err == nil && src != "", "pattern: no %s source: %v", b, err)
		ext = strings.Replace(ext, "comp", "frag", 1)
		check(os.WriteFile("pattern"+ext, []byte(src), 0o666) == nil, "write")
	}
	src, err := gpu.Source(pattern, gpu.GLSLES)
	check(err == nil && src != "", "pattern: no GLSL ES source: %v", err)
	check(os.WriteFile("pattern_es.frag.glsl", []byte(src), 0o666) == nil, "write")
	fmt.Println("ok")
}
`

// TestGPUMath builds and runs mathProgram, then checks the code it
// writes out with the backends' validators, as TestGPURun does.
func TestGPUMath(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	src := mathProgram()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module gpumath\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(src), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	for _, env := range []struct{ name, dev string }{{"FORGO_GPU_REQUIRE_VULKAN", "vulkan"}, {"FORGO_GPU_REQUIRE_CUDA", "cuda"}} {
		if os.Getenv(env.name) != "" && !bytes.Contains(out, []byte(env.dev+": math ok")) {
			t.Errorf("%s did not run", env.dev)
		}
	}
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" && os.Getenv("FORGO_GPU_REQUIRE_METAL") != "" && !bytes.Contains(out, []byte("metal: math ok")) {
		t.Errorf("Metal did not run")
	}
	for _, n := range []struct{ name, stage string }{{"shadermath", "comp"}, {"pattern", "frag"}} {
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
