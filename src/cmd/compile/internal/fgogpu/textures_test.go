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
	"strings"
	"testing"
)

// textureProgram uses every texture type other than Texture2D: it
// writes the generated code of its shaders, among them the example of
// issue #252, to the current directory as NAME.spv, NAME.metal,
// NAME.EXT.glsl, NAME_es.EXT.glsl and NAME.wgsl, then draws with each
// texture type on the Metal device and checks the colors drawn.
const textureProgram = `package main

import (
	"fmt"
	"os"
	"strings"

	"fgo/gpu"
)

type Vary struct {
	UV     gpu.Vec2[float32]
	Normal gpu.Vec3[float32]
	Shadow gpu.Vec3[float32]
	Layer  float32
}

//fgo:vertex
func exampleVert(pos gpu.Vec3[float32]) (gpu.Vec4[float32], Vary) {
	return gpu.Vec4[float32]{pos.X, pos.Y, pos.Z, 1}, Vary{UV: gpu.Vec2[float32]{pos.X, pos.Y}, Normal: pos, Shadow: pos, Layer: 1}
}

//fgo:fragment
func frag(v Vary, layers gpu.Texture2DArray, sky gpu.TextureCube, fog gpu.Texture3D, shadow gpu.DepthTexture2D,
	s gpu.Sampler, compare gpu.ComparisonSampler) gpu.Vec4[float32] {
	color := gpu.SampleArray(layers, s, v.UV, int32(v.Layer))
	color = color.Add(gpu.SampleCube(sky, s, v.Normal))
	color = color.Add(gpu.Sample3D(fog, s, v.Normal))
	lit := gpu.SampleCompare(shadow, compare, gpu.Vec2[float32]{X: v.Shadow.X, Y: v.Shadow.Y}, v.Shadow.Z)
	return color.Scale(lit)
}

//fgo:vertex
func cover(pos gpu.Vec2[float32]) gpu.Vec4[float32] {
	return gpu.Vec4[float32]{pos.X, pos.Y, 0, 1}
}

//fgo:fragment
func arrayFrag(layers gpu.Texture2DArray, s gpu.Sampler) gpu.Vec4[float32] {
	a := gpu.SampleArray(layers, s, gpu.Vec2[float32]{0.75, 0.25}, 1)
	b := layers.Load(gpu.Vec2[int32]{0, 1}, 2, 0)
	c := layers.SampleLevel(s, gpu.Vec2[float32]{0.25, 0.75}, 0, 0)
	d := layers.Dimensions(0)
	n := layers.Layers()
	return gpu.Vec4[float32]{a.X, b.Z, c.Y + float32(d.X*10+d.Y+n)/255, 1}
}

// skyColor reads a cube map in a helper, which the shader passes its
// texture and sampler to.
func skyColor(sky gpu.TextureCube, s gpu.Sampler, dir gpu.Vec3[float32]) gpu.Vec4[float32] {
	return gpu.SampleCube(sky, s, dir)
}

//fgo:fragment
func cubeFrag(sky gpu.TextureCube, s gpu.Sampler) gpu.Vec4[float32] {
	x := skyColor(sky, s, gpu.Vec3[float32]{0, 0, 1})
	y := sky.SampleLevel(s, gpu.Vec3[float32]{-1, 0, 0}, 0)
	d := sky.Dimensions(0)
	return gpu.Vec4[float32]{x.X, y.X, x.Z + float32(d.X)/255, 1}
}

//fgo:fragment
func volFrag(fog gpu.Texture3D, s gpu.Sampler) gpu.Vec4[float32] {
	a := gpu.Sample3D(fog, s, gpu.Vec3[float32]{0.25, 0.75, 0.75})
	b := fog.Load(gpu.Vec3[int32]{1, 0, 0}, 0)
	c := fog.SampleLevel(s, gpu.Vec3[float32]{0.75, 0.25, 0.25}, 0)
	d := fog.Dimensions(0)
	return gpu.Vec4[float32]{a.X, b.Y + c.Y - c.Y, a.Z + float32(d.X+d.Y+d.Z)/255, 1}
}

//fgo:fragment
func shadowFrag(shadow gpu.DepthTexture2D, cs gpu.ComparisonSampler) gpu.Vec4[float32] {
	a := gpu.SampleCompare(shadow, cs, gpu.Vec2[float32]{0.25, 0.25}, 0.2)
	b := float32(1)
	if a > 0.5 {
		// SampleCompareLevel is allowed under a condition.
		b = gpu.SampleCompareLevel(shadow, cs, gpu.Vec2[float32]{0.75, 0.25}, 0.6)
	}
	c := shadow.SampleCompareLevel(cs, gpu.Vec2[float32]{0.25, 0.75}, 0.7)
	return gpu.Vec4[float32]{a, b, c * 0.5, 1}
}

//fgo:fragment
func depthFrag(d gpu.DepthTexture2D, s gpu.Sampler) gpu.Vec4[float32] {
	a := d.Sample(s, gpu.Vec2[float32]{0.75, 0.75})
	b := d.Load(gpu.Vec2[int32]{1, 0}, 0)
	c := d.SampleLevel(s, gpu.Vec2[float32]{0.25, 0.75}, 0)
	dim := d.Dimensions(0)
	return gpu.Vec4[float32]{a, b, c, float32(dim.X) / 4}
}

type Probe struct{ Color gpu.Vec4[float32] }

// probeVert reads every texture type in a vertex shader.
//
//fgo:vertex
func probeVert(pos gpu.Vec2[float32], layers gpu.Texture2DArray, sky gpu.TextureCube, fog gpu.Texture3D,
	shadow gpu.DepthTexture2D, cs gpu.ComparisonSampler, s gpu.Sampler) (gpu.Vec4[float32], Probe) {
	l := layers.SampleLevel(s, gpu.Vec2[float32]{0.75, 0.75}, 2, 0)
	k := sky.SampleLevel(s, gpu.Vec3[float32]{0, 1, 0}, 0)
	f := fog.Load(gpu.Vec3[int32]{1, 1, 1}, 0)
	c := shadow.SampleCompareLevel(cs, gpu.Vec2[float32]{0.75, 0.75}, 0.9)
	return gpu.Vec4[float32]{pos.X, pos.Y, 0, 1}, Probe{gpu.Vec4[float32]{l.X, k.Y, f.X, c}}
}

//fgo:fragment
func probeFrag(v Probe) gpu.Vec4[float32] { return v.Color }

func check(cond bool, format string, args ...any) {
	if !cond {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		os.Exit(1)
	}
}

func dump(name, ext string, source func(gpu.Backend) (string, error)) {
	files := map[gpu.Backend]string{gpu.SPIRV: name + ".spv", gpu.MSL: name + ".metal", gpu.GLSL: name + "." + ext + ".glsl", gpu.GLSLES: name + "_es." + ext + ".glsl", gpu.WGSL: name + ".wgsl"}
	for b, file := range files {
		src, err := source(b)
		check(err == nil && src != "", "%s: no %s source: %v", name, b, err)
		check(os.WriteFile(file, []byte(src), 0o666) == nil, "write %s", file)
	}
}

func main() {
	dump("exampleVert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(exampleVert, b) })
	dump("frag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(frag, b) })
	dump("cover", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(cover, b) })
	dump("arrayFrag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(arrayFrag, b) })
	dump("cubeFrag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(cubeFrag, b) })
	dump("volFrag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(volFrag, b) })
	dump("shadowFrag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(shadowFrag, b) })
	dump("depthFrag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(depthFrag, b) })
	dump("probeVert", "vert", func(b gpu.Backend) (string, error) { return gpu.Source(probeVert, b) })
	dump("probeFrag", "frag", func(b gpu.Backend) (string, error) { return gpu.Source(probeFrag, b) })

	var pix []byte
	for l := range 3 {
		for y := range 2 {
			for x := range 2 {
				pix = append(pix, byte(40*l+10), byte(60*x), byte(60*y), 255)
			}
		}
	}
	layers, err := gpu.NewTexture2DArray(2, 2, 3, pix)
	check(err == nil, "NewTexture2DArray: %v", err)
	w, h, n := layers.Size()
	check(w == 2 && h == 2 && n == 3, "Texture2DArray.Size = %d, %d, %d", w, h, n)
	_, err = gpu.NewTexture2DArray(2, 2, 3, pix[4:])
	check(err != nil, "NewTexture2DArray with too few texels succeeded")

	pix = nil
	for f := range 6 {
		pix = append(pix, byte(40*f), byte(255-40*f), 7, 255)
	}
	sky, err := gpu.NewTextureCube(1, pix)
	check(err == nil && sky.Size() == 1, "NewTextureCube: %d, %v", sky.Size(), err)
	_, err = gpu.NewTextureCube(1, pix[4:])
	check(err != nil, "NewTextureCube with five faces succeeded")

	pix = nil
	for z := range 2 {
		for y := range 2 {
			for x := range 2 {
				pix = append(pix, byte(100*z+20), byte(60*x), byte(60*y), 255)
			}
		}
	}
	fog, err := gpu.NewTexture3D(2, 2, 2, pix)
	check(err == nil, "NewTexture3D: %v", err)
	w, h, d := fog.Size()
	check(w == 2 && h == 2 && d == 2, "Texture3D.Size = %d, %d, %d", w, h, d)
	_, err = gpu.NewTexture3D(0, 2, 2, nil)
	check(err != nil, "NewTexture3D(0, 2, 2) succeeded")

	shadow, err := gpu.NewDepthTexture2D(2, 2, []float32{0.25, 0.5, 0.75, 1})
	check(err == nil, "NewDepthTexture2D: %v", err)
	w, h = shadow.Size()
	check(w == 2 && h == 2, "DepthTexture2D.Size = %d, %d", w, h)
	_, err = gpu.NewDepthTexture2D(2, 2, []float32{1})
	check(err != nil, "NewDepthTexture2D with too few depths succeeded")
	w, h = (gpu.DepthTexture2D{}).Size()
	check(w == 0 && h == 0, "zero DepthTexture2D is %d×%d", w, h)

	square := gpu.Buffer[gpu.Vec2[float32]]{{-1, -1}, {1, -1}, {1, 1}, {-1, -1}, {1, 1}, {-1, 1}}
	nearest := gpu.Sampler{Filter: gpu.Nearest}
	cs := gpu.ComparisonSampler{Compare: gpu.LessEqual}
	// Vulkan does not draw with these texture types yet; it says so.
	if vk, err := gpu.Vulkan(); err == nil {
		p, err := gpu.NewPipeline(cover, cubeFrag)
		check(err == nil, "NewPipeline: %v", err)
		err = p.Draw(vk, gpu.NewTarget(2, 2), len(square), gpu.VertexArgs(cover, square), gpu.FragmentArgs(cubeFrag, sky, nearest))
		check(err != nil && err.Error() == "gpu: drawing with a TextureCube is only supported on Metal so far, not on Vulkan", "vulkan: drawing with a cube map: %v", err)
		p, err = gpu.NewPipeline(cover, shadowFrag)
		check(err == nil, "NewPipeline: %v", err)
		err = p.Draw(vk, gpu.NewTarget(2, 2), len(square), gpu.VertexArgs(cover, square), gpu.FragmentArgs(shadowFrag, shadow, cs))
		check(err != nil && strings.Contains(err.Error(), "only supported on Metal so far"), "vulkan: drawing with a depth texture: %v", err)
		fmt.Println("vulkan: refuses textures ok")
	}

	dev, err := gpu.Metal()
	if err != nil {
		fmt.Println("metal:", err)
		return
	}
	draw := func(name string, p *gpu.Pipeline, v, f gpu.Args, want [4]byte) {
		target := gpu.NewTarget(2, 2)
		err := p.Draw(dev, target, len(square), v, f)
		check(err == nil, "metal: %s: %v", name, err)
		for i := 0; i < len(target.Pix); i += 4 {
			for c := range 4 {
				diff := int(target.Pix[i+c]) - int(want[c])
				check(diff >= -2 && diff <= 2, "metal: %s: pixel %d = %v, want %v", name, i/4, target.Pix[i:i+4], want)
			}
		}
	}
	pipe := func(p *gpu.Pipeline, err error) *gpu.Pipeline {
		check(err == nil, "NewPipeline: %v", err)
		return p
	}
	// The example of issue #252 compiles with Metal's own compiler.
	check(pipe(gpu.NewPipeline(exampleVert, frag)).Compile(dev) == nil, "metal: compiling exampleVert and frag")
	draw("arrayFrag", pipe(gpu.NewPipeline(cover, arrayFrag)), gpu.VertexArgs(cover, square), gpu.FragmentArgs(arrayFrag, layers, nearest), [4]byte{50, 60, 25, 255})
	draw("cubeFrag", pipe(gpu.NewPipeline(cover, cubeFrag)), gpu.VertexArgs(cover, square), gpu.FragmentArgs(cubeFrag, sky, nearest), [4]byte{160, 40, 8, 255})
	draw("volFrag", pipe(gpu.NewPipeline(cover, volFrag)), gpu.VertexArgs(cover, square), gpu.FragmentArgs(volFrag, fog, nearest), [4]byte{120, 60, 66, 255})
	draw("shadowFrag", pipe(gpu.NewPipeline(cover, shadowFrag)), gpu.VertexArgs(cover, square), gpu.FragmentArgs(shadowFrag, shadow, cs), [4]byte{255, 0, 128, 255})
	draw("depthFrag", pipe(gpu.NewPipeline(cover, depthFrag)), gpu.VertexArgs(cover, square), gpu.FragmentArgs(depthFrag, shadow, nearest), [4]byte{255, 128, 191, 128})
	draw("probe", pipe(gpu.NewPipeline(probeVert, probeFrag)), gpu.VertexArgs(probeVert, square, layers, sky, fog, shadow, cs, nearest), gpu.FragmentArgs(probeFrag), [4]byte{90, 175, 120, 255})
	// Greater fails where LessEqual passed.
	draw("shadowFrag Greater", pipe(gpu.NewPipeline(cover, shadowFrag)), gpu.VertexArgs(cover, square), gpu.FragmentArgs(shadowFrag, shadow, gpu.ComparisonSampler{Compare: gpu.Greater}), [4]byte{0, 255, 0, 255})

	err = pipe(gpu.NewPipeline(cover, cubeFrag)).Draw(dev, gpu.NewTarget(2, 2), len(square), gpu.VertexArgs(cover, square), gpu.FragmentArgs(cubeFrag, gpu.TextureCube{}, nearest))
	check(err != nil && err.Error() == "gpu: parameter 0 of cubeFrag needs a texture made by NewTextureCube", "draw without a cube map: %v", err)
	fmt.Println("textures: ok")
}
`

// TestGPUTextures builds and runs textureProgram, then checks the code it
// writes out with whichever of the backends' validators are installed.
func TestGPUTextures(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module gputextures\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(textureProgram), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" && os.Getenv("FORGO_GPU_REQUIRE_METAL") != "" && !bytes.Contains(out, []byte("textures: ok")) {
		t.Errorf("Metal did not draw")
	}
	if os.Getenv("FORGO_GPU_REQUIRE_VULKAN") != "" && !bytes.Contains(out, []byte("vulkan: refuses textures ok")) {
		t.Errorf("Vulkan did not run")
	}
	for _, n := range []struct{ name, stage string }{
		{"exampleVert", "vert"}, {"frag", "frag"}, {"cover", "vert"}, {"arrayFrag", "frag"}, {"cubeFrag", "frag"},
		{"volFrag", "frag"}, {"shadowFrag", "frag"}, {"depthFrag", "frag"}, {"probeVert", "vert"}, {"probeFrag", "frag"},
	} {
		validate(t, dir, "spirv-val", "--target-env", "vulkan1.1", n.name+".spv")
		validate(t, dir, "glslangValidator", n.name+"."+n.stage+".glsl")
		validate(t, dir, "glslangValidator", n.name+"_es."+n.stage+".glsl")
		validate(t, dir, "naga", n.name+".wgsl")
		if runtime.GOOS == "darwin" {
			validate(t, dir, "xcrun", "-sdk", "macosx", "metal", "-c", n.name+".metal", "-o", os.DevNull)
		}
	}
}

// TestGPUTextureErrors checks the compile errors about the texture types
// other than Texture2D.
func TestGPUTextureErrors(t *testing.T) {
	t.Run("gpu", func(t *testing.T) {
		t.Parallel()
		expectErrors(t, `package main

import "fgo/gpu"

//fgo:vertex
func vert(pos gpu.Vec2[float32], layers gpu.Texture2DArray, sky gpu.TextureCube, s gpu.Sampler) gpu.Vec4[float32] {
	a := gpu.SampleArray(layers, s, pos, 0) // ERROR "gpu.SampleArray is only available in a fragment shader"
	b := sky.Sample(s, gpu.Vec3[float32]{1, 0, 0}) // ERROR "the TextureCube method Sample is only available in a fragment shader"
	return a.Add(b)
}

func cubeHelper(sky gpu.TextureCube, s gpu.Sampler) gpu.Vec4[float32] {
	return gpu.SampleCube(sky, s, gpu.Vec3[float32]{1, 0, 0}) // ERROR "gpu.SampleCube is only available in a fragment shader"
}

//fgo:vertex
func vertHelper(pos gpu.Vec2[float32], sky gpu.TextureCube, s gpu.Sampler) gpu.Vec4[float32] {
	return cubeHelper(sky, s)
}

//fgo:vertex
func vertShadow(pos gpu.Vec2[float32], d gpu.DepthTexture2D, cs gpu.ComparisonSampler) gpu.Vec4[float32] {
	c := gpu.SampleCompare(d, cs, pos, 0.5) // ERROR "gpu.SampleCompare is only available in a fragment shader"
	return gpu.Vec4[float32]{c, c, c, 1}
}

//fgo:fragment
func both(d gpu.DepthTexture2D, s gpu.Sampler, cs gpu.ComparisonSampler) gpu.Vec4[float32] {
	c := gpu.SampleCompare(d, cs, gpu.Vec2[float32]{0, 0}, 0.5)
	r := d.Sample(s, gpu.Vec2[float32]{0, 0}) // ERROR "the DepthTexture2D method Sample: shader both both compares and reads the depths of d;"
	return gpu.Vec4[float32]{c, r, 0, 1}
}

//fgo:fragment
func shadowed(d gpu.DepthTexture2D, cs gpu.ComparisonSampler) gpu.Vec4[float32] {
	c := d.SampleCompare(cs, gpu.Vec2[float32]{0, 0}, 0.5)
	return gpu.Vec4[float32]{c, c, c, 1}
}

type V struct{ X float32 }

//fgo:fragment
func cond(v V, sky gpu.TextureCube, d gpu.DepthTexture2D, s gpu.Sampler, cs gpu.ComparisonSampler) gpu.Vec4[float32] {
	c := gpu.Vec4[float32]{}
	if v.X > 0 {
		c = gpu.SampleCube(sky, s, gpu.Vec3[float32]{1, 0, 0}) // ERROR "this texture read picks its mip level from neighboring fragments, so it must be called in uniform control flow"
		c.X = d.SampleCompareLevel(cs, gpu.Vec2[float32]{0, 0}, 0.5) // ok
		c.Y = gpu.SampleCompare(d, cs, gpu.Vec2[float32]{0, 0}, 0.5) // ERROR "or read an explicit level with SampleLevel or SampleCompareLevel"
	}
	return c
}

//fgo:kernel
func kern(out gpu.Buffer[float32], fog gpu.Texture3D) { // ERROR "parameter fog: a kernel can take a gpu.Texture2D and a gpu.Sampler, but not a gpu.Texture3D yet"
}

func main() {
	var d gpu.DepthTexture2D
	_ = gpu.FragmentArgs(shadowed, d, gpu.ComparisonSampler{}) // ok
	_ = gpu.FragmentArgs(shadowed, d, gpu.Sampler{}) // ERROR "cannot bind a value of type gpu.Sampler to parameter cs (gpu.ComparisonSampler)"
	_ = gpu.FragmentArgs(shadowed, gpu.Texture2D{}, gpu.ComparisonSampler{}) // ERROR "cannot bind a value of type gpu.Texture2D to parameter d (gpu.DepthTexture2D)"
}
`)
	})

	// Passing a comparison sampler to a plain read, or the other way
	// around, is a type error.
	t.Run("samplers", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		src := `package main

import "fgo/gpu"

//fgo:fragment
func mixed(d gpu.DepthTexture2D, sky gpu.TextureCube, s gpu.Sampler, cs gpu.ComparisonSampler) gpu.Vec4[float32] {
	a := gpu.SampleCompare(d, s, gpu.Vec2[float32]{0, 0}, 0.5)
	b := d.Sample(cs, gpu.Vec2[float32]{0, 0})
	c := gpu.SampleCube(sky, cs, gpu.Vec3[float32]{1, 0, 0})
	return c.Scale(a + b)
}

func main() {}
`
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
			t.Fatalf("build succeeded, want errors")
		}
		for _, want := range []string{
			"main.fgo:7:28: cannot use s (variable of struct type gpu.Sampler) as gpu.ComparisonSampler value",
			"main.fgo:8:16: cannot use cs (variable of struct type gpu.ComparisonSampler) as gpu.Sampler value",
			"main.fgo:9:27: cannot use cs (variable of struct type gpu.ComparisonSampler) as gpu.Sampler value",
		} {
			if !strings.Contains(string(out), want) {
				t.Errorf("missing error %q", want)
			}
		}
		if t.Failed() {
			t.Logf("output:\n%s", out)
		}
	})
}
