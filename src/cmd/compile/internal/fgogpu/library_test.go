// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu_test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// writeFiles writes files, by slash-separated path, under dir.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, src := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o666); err != nil {
			t.Fatal(err)
		}
	}
}

// libraryFiles is a module whose GPU functions call functions, methods,
// constants and types of a package of the same module (noise) and of
// another module (example.com/other), which has a function of the same
// name, generic functions of both its own package and noise, and a noise
// function that takes a matrix and uses the matrix functions.
var libraryFiles = map[string]string{
	"probe/go.mod": `module example.com/probe

go 1.27

require example.com/other v0.0.0

replace example.com/other => ../other
`,
	"other/go.mod": "module example.com/other\n\ngo 1.27\n",
	"other/other.fgo": `package other

import "fgo/gpu"

// Hash has the same name as noise.Hash.
func Hash(x float32) float32 { return x*3 + 1 }

// Vec is a struct type of this package, with a value-receiver method.
type Vec struct{ X, Y float32 }

func (v Vec) Len2() float32 { return v.X*v.X + v.Y*v.Y }

func Pair(x float32) Vec { return Vec{x, gpu.Abs(x)} }
`,
	"probe/noise/noise.fgo": `package noise

import (
	"example.com/other"
	"fgo/gpu"
)

const Scale = 78.5

type Params struct {
	Freq float32
	Amp  float32
}

func Hash(x float32) float32 { return gpu.Sin(x * Scale) }

func (p Params) Apply(x float32) float32 { return scaled(Hash(x*p.Freq), p.Amp) }

func scaled(x, a float32) float32 { return x * a }

func Twice[T gpu.Scalar](x T) T { return x + x }

func Lerp[T gpu.Float](a, b, t T) T { return a + (b-a)*t }

func Both(x float32) float32 { return other.Pair(x).Len2() + other.Hash(x) }

// Spin uses a matrix of each size, across the package boundary.
func Spin(m gpu.Mat3, v gpu.Vec3[float32]) float32 {
	f := gpu.Mat2{Cols: [2]gpu.Vec2[float32]{{1, 2}, {3, 4}}}
	return gpu.Inverse(m).MulVec(v).Z + gpu.Transpose(m).MulVec(v).Z + gpu.Determinant(m) + gpu.Transpose(f).Cols[0].Y
}

func Host() string { return "not GPU code" }

// Swirl and Mix3 use the vector operators and a swizzle.
func Swirl(v gpu.Vec2[float32]) gpu.Vec2[float32] { return v.YX()*2 - v + 0.5 }

func Mix3(p gpu.Vec3[uint32]) gpu.Vec3[uint32] { return p ^ p>>3 }
`,
	"probe/main.fgo": `package main

import (
	"fmt"
	"os"
	"strings"

	"example.com/other"
	"example.com/probe/noise"
	"fgo/gpu"
)

type Vary struct{ X float32 }

func sq[T gpu.Scalar](x T) T { return x * x }

//fgo:vertex
func vert(pos gpu.Vec2[float32]) (gpu.Vec4[float32], Vary) {
	return gpu.Vec4[float32]{X: pos.X, Y: pos.Y, W: 1}, Vary{noise.Hash(pos.X)}
}

//fgo:fragment
func frag(v Vary, p noise.Params) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{X: noise.Hash(v.X), Y: other.Hash(v.X), Z: p.Apply(v.X) + noise.Lerp(0, 1, v.X), W: noise.Scale / 100}
}

//fgo:kernel
func kern(out gpu.Buffer[float32], ns gpu.Buffer[int32]) {
	i := gpu.GlobalInvocationID.X
	if i >= uint32(len(out)) {
		return
	}
	x := float32(i) / 16
	m := gpu.Mat3{Cols: [3]gpu.Vec3[float32]{{2, 0, 0}, {0, 4, 0}, {x, 0, 1}}}
	s := noise.Swirl(gpu.Vec2[float32]{x, 1})
	out[i] = noise.Hash(x) + other.Hash(x) + noise.Both(x) + sq(x) + noise.Spin(m, gpu.Vec3[float32]{1, 2, 3}) + s.X - s.Y
	h := noise.Mix3(gpu.Vec3[uint32]{i, 7, 9})
	ns[i] = noise.Twice(ns[i]) + sq(ns[i]) + int32(h.X&1)
}

func check(cond bool, format string, args ...any) {
	if !cond {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		os.Exit(1)
	}
}

func dump(name, ext string, source func(gpu.Backend) (string, error)) {
	files := map[gpu.Backend]string{gpu.SPIRV: name + ".spv", gpu.MSL: name + ".metal", gpu.GLSL: name + "." + ext + ".glsl", gpu.WGSL: name + ".wgsl"}
	if ext == "comp" {
		files[gpu.OpenCL] = name + ".cl"
		files[gpu.PTX] = name + ".ptx"
	}
	for b, file := range files {
		src, err := source(b)
		check(err == nil && src != "", "%s: no %s source: %v", name, b, err)
		check(os.WriteFile(file, []byte(src), 0o666) == nil, "write %s", file)
	}
}

func run(dev *gpu.Device) (gpu.Buffer[float32], gpu.Buffer[int32]) {
	out, ns := gpu.NewBuffer[float32](64), gpu.NewBuffer[int32](64)
	for i := range ns {
		ns[i] = int32(i) - 9
	}
	err := gpu.Launch2(dev, gpu.Threads(64), kern, out, ns)
	check(err == nil, "%v: kern: %v", dev, err)
	return out, ns
}

func main() {
	cpuOut, cpuNs := run(gpu.CPU())
	for i, n := range cpuNs {
		m := int32(i) - 9
		check(n == 2*m+m*m+int32((uint32(i)^uint32(i)>>3)&1), "cpu: ns[%d] = %d", i, n)
	}
	// The kernel on each GPU device there is computes what it does on
	// the CPU, where it runs as Go.
	for _, d := range []struct {
		name string
		open func() (*gpu.Device, error)
	}{{"metal", gpu.Metal}, {"vulkan", gpu.Vulkan}, {"cuda", gpu.CUDA}} {
		dev, err := d.open()
		if err != nil {
			continue
		}
		out, ns := run(dev)
		for i := range out {
			diff := out[i] - cpuOut[i]
			check(diff < 1e-3 && diff > -1e-3, "%s: out[%d] = %v, want %v", d.name, i, out[i], cpuOut[i])
			check(ns[i] == cpuNs[i], "%s: ns[%d] = %d, want %d", d.name, i, ns[i], cpuNs[i])
		}
		fmt.Printf("%s: ok\n", d.name)
	}
	dump("kern", "comp", func(b gpu.Backend) (string, error) { return gpu.Source(kern, b) })
	dump("vert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(vert, b) })
	dump("frag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(frag, b) })
	wgsl, _ := gpu.Source(frag, gpu.WGSL)
	check(strings.Contains(wgsl, "fgo_noise_f_Hash") && strings.Contains(wgsl, "fgo_other_f_Hash"), "frag: two Hash functions expected:\n%s", wgsl)
	fmt.Println("ok")
}
`,
}

// TestGPULibrary checks that GPU code can call the functions, generic
// functions and methods of other packages, of its own module and of
// another one, and use their constants and types, and that the code of
// every backend passes its validator.
func TestGPULibrary(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	writeFiles(t, dir, libraryFiles)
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
		}
		if runtime.GOOS == "darwin" {
			validate(t, probe, "xcrun", "-sdk", "macosx", "metal", "-c", n.name+".metal", "-o", os.DevNull)
		}
	}
}

// TestGPULibraryErrors checks the errors of GPU code calling functions
// of other packages that cannot run on a GPU: each names the call and
// the line of the function that cannot run.
func TestGPULibraryErrors(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod": "module example.com/errs\n\ngo 1.27\n",
		"lib/lib.fgo": `package lib

import "fgo/gpu"

func Lookup(x float32) float32 {
	m := map[int]float32{}
	return m[0] + x
}

func Sync(x float32) float32 {
	gpu.Barrier()
	return x
}

func Deeper(x float32) float32 { return inner(x) }

func inner(x float32) float32 {
	var s string
	_ = s
	return x
}

type T struct{ X float32 }

func (t *T) Ptr() float32 { return t.X }

func Any[T any](x T) T { return x }

func Tex(t gpu.Texture2D, s gpu.Sampler) gpu.Vec4[float32] {
	return gpu.SampleLevel(t, s, gpu.Vec2[float32]{}, 0)
}
`,
		"main.fgo": `package main

import (
	"math"

	"example.com/errs/lib"
	"fgo/gpu"
)

type Vary struct{ X float32 }

//fgo:fragment
func frag(v Vary, tex gpu.Texture2D, samp gpu.Sampler) gpu.Vec4[float32] {
	a := lib.Lookup(v.X) // ERROR "GPU code cannot call lib.Lookup: LIB:6:COL: maps are not supported in GPU code"
	b := lib.Sync(v.X) // ERROR "GPU code cannot call lib.Sync in a fragment: it calls gpu.Barrier"
	c := lib.Deeper(v.X) // ERROR "GPU code cannot call lib.Deeper: LIB:18:COL: strings are not supported in GPU code"
	t := lib.T{X: 1}
	d := t.Ptr() // ERROR "GPU code cannot call Ptr, which has a pointer receiver"
	e := lib.Any(v.X) // ERROR "GPU code cannot call lib.Any: LIB:27:COL: Any is generic"
	f := float32(math.Float32bits(v.X)) // ERROR "calls to package math are not supported in GPU code"
	g := lib.Tex(tex, samp) // ERROR "GPU code cannot call lib.Tex: LIB:29:COL: parameter t of Tex, called from GPU code: functions of other packages cannot take gpu.Texture2D parameters"
	return gpu.Vec4[float32]{X: a + b + c + d + e + f + g.X}
}

func main() { _, _ = gpu.Source(frag, gpu.WGSL) }
`,
	})
	cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-gcflags=-e", "-o", os.DevNull, ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("build succeeded, want errors:\n%s", out)
	}
	src, _ := os.ReadFile(filepath.Join(dir, "main.fgo"))
	got := map[int][]string{}
	re := regexp.MustCompile(`(?m)^\.[/\\]main\.fgo:(\d+):\d+: (.*?)\r?$`)
	for _, m := range re.FindAllStringSubmatch(string(out), -1) {
		line, _ := strconv.Atoi(m[1])
		got[line] = append(got[line], m[2])
	}
	for i, line := range strings.Split(string(src), "\n") {
		_, msg, ok := strings.Cut(line, `// ERROR "`)
		if !ok {
			if len(got[i+1]) > 0 {
				t.Errorf("line %d: unexpected errors %q", i+1, got[i+1])
			}
			continue
		}
		want := regexp.QuoteMeta(strings.TrimSuffix(msg, `"`))
		want = strings.ReplaceAll(want, "LIB", `\S*lib[/\\]lib\.fgo`)
		want = strings.ReplaceAll(want, "COL", `\d+`)
		found := false
		for _, g := range got[i+1] {
			if ok, _ := regexp.MatchString(want, g); ok && strings.HasPrefix(g, "gpu: ") {
				found = true
			}
		}
		if !found {
			t.Errorf("line %d: missing error %q; got %q", i+1, want, got[i+1])
		}
	}
	if t.Failed() {
		t.Logf("output:\n%s", out)
	}
}

// TestGPULibraryRebuild checks that a changed function of another package
// shows up in the GPU code of a package that calls it after a plain build.
func TestGPULibraryRebuild(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/rebuild\n\ngo 1.27\n",
		"noise/noise.fgo": `package noise

import "fgo/gpu"

func Hash(x float32) float32 { return gpu.Sin(x * 11.25) }
`,
		"main.fgo": `package main

import (
	"fmt"

	"example.com/rebuild/noise"
	"fgo/gpu"
)

type Vary struct{ X float32 }

//fgo:fragment
func frag(v Vary) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{X: noise.Hash(v.X), W: 1}
}

func main() {
	src, err := gpu.Source(frag, gpu.WGSL)
	if err != nil {
		panic(err)
	}
	fmt.Print(src)
}
`,
	}
	writeFiles(t, dir, files)
	source := func() string {
		cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-o", "probe.exe", ".")
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build: %v\n%s", err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "probe.exe")).CombinedOutput()
		if err != nil {
			t.Fatalf("run: %v\n%s", err, out)
		}
		return string(out)
	}
	if src := source(); !strings.Contains(src, "11.25") {
		t.Fatalf("WGSL does not have 11.25:\n%s", src)
	}
	writeFiles(t, dir, map[string]string{"noise/noise.fgo": strings.Replace(files["noise/noise.fgo"], "11.25", "7.5", 1)})
	if src := source(); !strings.Contains(src, "7.5") || strings.Contains(src, "11.25") {
		t.Fatalf("WGSL does not have the changed body of Hash:\n%s", src)
	}
}
