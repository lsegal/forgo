// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package gpu runs GPU kernels and shaders written as ForGo functions.
//
// A directive marks a function as a GPU entry point:
//
//	//fgo:kernel workgroup(256)
//	func saxpy(out gpu.Buffer[float32], a float32, x, y gpu.Buffer[float32]) {
//		i := gpu.GlobalInvocationID.X
//		if i < uint32(len(out)) {
//			out[i] = a*x[i] + y[i]
//		}
//	}
//
// //fgo:kernel marks a compute kernel, //fgo:vertex a vertex shader and
// //fgo:fragment a fragment shader. The function is type checked as Go,
// then checked against the subset of Go that runs on a GPU, and the
// compiler lowers it to SPIR-V (Vulkan), MSL (Metal), GLSL (OpenGL),
// WGSL (WebGPU), for shaders GLSL ES 3.00 (WebGL 2) and, for kernels,
// OpenCL C and PTX (CUDA), which it embeds in the binary. Source returns them. No
// shader source is written by hand.
//
// Host code launches a kernel through the generic LaunchN functions,
// whose type parameters come from the kernel's own signature, so a
// missing, extra or mistyped argument is a compile error:
//
//	err := gpu.Launch4(dev, gpu.Threads(len(out)), saxpy, out, 2, x, y)
//
// # GPU code
//
// GPU functions, and the functions of their package they call, may use:
// bool, int32, uint32 and float32 (int and uint are 32 bits wide in GPU
// code), Vec2, Vec3, Vec4, Mat2, Mat3 and Mat4, arrays, and structs of
// those; local variables, if, for, switch (without fallthrough), break
// and continue (also with a label) and return; functions with several
// results; arithmetic, comparison and logical operators, conversions
// between numeric types, field selection and indexing; the vector and
// matrix operators (v*2 - w, m * v, p ^ p>>16; see Vec2), swizzles
// (v.ZYX()) and Vec and Mat methods; the functions of this package (Sqrt,
// Min, Smoothstep, Transpose, Inverse, Convert3, Splat4, Barrier,
// AtomicAdd, Sample, Discard, Dpdx, Fwidth, ...), whose math functions
// also work component by component on vectors; and the built-in inputs
// GlobalInvocationID, LocalInvocationID, WorkgroupID, VertexIndex,
// InstanceIndex, FragCoord and FrontFacing. Package constants are folded
// in.
//
// Texture2D parameters are read with Sample, SampleLevel, SampleGrad,
// Load and TextureSize. Sample picks the mip level from the derivatives
// of its coordinates between neighboring pixels, so only fragment
// shaders can call it, directly or through helpers; every other
// function works in every kind of GPU function, kernels included.
//
// Anything that needs the Go runtime is a compile error at the line that
// uses it: allocation (make, new, append, &x, slices other than Buffer),
// goroutines, channels, select, defer, maps, strings, interfaces, func
// values and closures, pointers, recursion, panics, package variables,
// 64-bit and narrow numeric types, and calls to other packages. Helper
// functions can take Buffer, Texture2D and Sampler parameters, but each
// such argument must be one of the entry point's parameters (or a
// parameter of the calling helper), passed through unchanged.
//
// Integer operators give Go's results on every backend: % takes the sign
// of its left operand, and a shift by 32 or more gives 0 (or -1 for >>
// of a negative number). Integer division or remainder by zero, and
// math.MinInt32 / -1, cannot panic on a GPU: their results depend on the
// backend and are best treated as garbage (WebGPU gives x / 0 = x and
// x % 0 = 0; the others leave them undefined). The CPU device runs
// kernels as Go, so there they panic.
//
// # Kernels
//
// A kernel takes Buffer parameters, bound in order, and value parameters
// (scalars, vectors, matrices and structs), which are passed in one
// read-only block together with the buffers' lengths. It returns
// nothing. It can also take Texture2D and Sampler parameters; such
// kernels run on the Metal, Vulkan, WebGPU, CUDA and CPU devices (see
// Source for their OpenCL C and PTX). workgroup(x[, y[, z]]) sets its workgroup size (default 64),
// which the compiler checks against the limits every backend supports:
// each dimension at least 1, x and y at most 1024, z at most 64, and at
// most 1024 invocations in total. A kernel can declare workgroup-shared
// variables of type Shared, which the invocations of a workgroup
// exchange data through around a Barrier.
//
// # Shaders
//
// A vertex shader's scalar and vector parameters are its vertex
// attributes (locations 0, 1, ... in order); its struct parameters are
// uniform blocks; Buffer, texture and sampler parameters are resources.
// It returns the clip-space position, a Vec4[float32], with z in [0, w]
// as in Metal, Vulkan and WebGPU (the GLSL and GLSL ES code converts it
// to OpenGL's [-w, w]), and optionally a struct of float32, int32 and
// uint32 fields and vectors of them, the varyings handed to the fragment
// shader (locations 0, 1, ... in field order). Integer varyings are flat:
// they are not interpolated, and every fragment of a triangle gets the
// value of the triangle's first vertex. A float varying whose field is
// tagged gpu:"flat" is flat as well.
//
// Clip space is the same on every device: x runs from -1 on the left to
// 1 on the right, y from -1 at the bottom to 1 at the top, and z from 0
// to w. That is Metal's and WebGPU's clip space. Vulkan's y points down,
// so the SPIR-V code negates the y of the position a vertex shader
// returns; Vulkan code that loads it (Source(vert, SPIRV)) draws the
// image the right way up with an ordinary viewport, and must not flip it
// again with a viewport of negative height.
//
// A fragment shader whose first parameter is a struct receives the
// varyings in it; its other struct parameters are uniform blocks. It
// returns the color, a Vec4[float32], or a struct of outputs: each
// Vec4[float32] field is a color output (locations 0, 1, ... in field
// order), and one float32 field tagged gpu:"depth" replaces the
// fragment's depth, which the pipeline's Depth test and write then use.
// A Target has one color, so Draw keeps the first color output and drops
// the others.
//
// A uniform struct is passed in a uniform buffer: var<uniform> in WGSL,
// a std140 uniform block in GLSL, the Uniform storage class in SPIR-V
// and a constant reference in MSL. Its layout there is std140's, the
// layout of WGSL's uniform address space: array elements and nested
// structs start at multiples of 16 bytes, so a [8]float32 takes 128
// bytes. Go types need no padding for it; host code packs the values
// field by field. A uniform struct larger than MaxUniformBufferSize
// (16 KiB, what Vulkan guarantees) is passed in a read-only storage
// buffer instead, with the std430 layout.
//
// By default a vertex shader's resources (uniform structs, Buffers,
// textures and samplers) are in bind group (descriptor set) 0 and a
// fragment shader's in bind group 1, at bindings 0, 1, ... in parameter
// order; in GLSL a fragment shader's bindings start at 8. The directive
// can place them: group(N) puts them all in group N, binding(N)
// numbers them from N, and group(p=N) and binding(p=N) place the
// parameter p, the parameters after it continuing from its binding:
//
//	//fgo:fragment group(0) binding(4) binding(shadow=9)
//
// Two resources in the same place are a compile error, and NewPipeline
// returns an error when its two shaders put resources in the same
// place. Drawing on Vulkan and WebGPU binds every group the shaders use. GLSL has no
// groups and uses only the binding. Bindings reports where every
// parameter ended up in a backend's code, with each uniform struct's
// size and field offsets, and Binding.Append packs a value into the
// buffer a uniform struct is read from, for programs that load the code
// from Source themselves.
//
// NewPipeline pairs a vertex shader with a fragment shader. The compiler
// checks the pair: the fragment shader's varyings must be exactly the
// vertex shader's, flat in both or in neither, so a mismatch is a compile
// error rather than a pipeline creation failure at run time.
//
// Pipeline.Draw draws triangles into a Target, an offscreen RGBA image
// in Go memory:
//
//	target := gpu.NewTarget(256, 256)
//	err := p.Draw(dev, target, len(positions),
//		gpu.VertexArgs(vert, positions, colors, transform),
//		gpu.FragmentArgs(frag, tex, gpu.Sampler{Filter: gpu.Linear}))
//
// VertexArgs and FragmentArgs bind a shader's parameters in order, and
// the compiler checks every argument: a vertex attribute of type T takes
// a Buffer[T] holding one T per vertex, and a uniform struct, Buffer,
// Texture2D (made by NewTexture2D) or Sampler parameter takes a value of
// exactly its type. A fragment shader's varyings take no argument.
// DrawInstances draws the vertices several times, and the vertex shader
// reads which instance it is drawing in InstanceIndex. Drawing runs on
// the Metal, Vulkan and WebGPU devices.
//
// Target.ClearDepth gives a target a depth buffer, and a Pipeline's
// Depth settings test and write it, so nearer triangles hide farther
// ones whatever order they are drawn in:
//
//	target.ClearDepth(1)
//	p.Depth = gpu.Depth{Test: true, Compare: gpu.Less, Write: true}
//
// Depth is the clip-space z divided by w, from 0 (near) to 1 (far) on
// every device.
//
// # Textures
//
// Shaders read five texture types: Texture2D, Texture2DArray,
// TextureCube, Texture3D and DepthTexture2D, made by NewTexture2D,
// NewTexture2DArray, NewTextureCube, NewTexture3D and NewDepthTexture2D.
// Sample, SampleArray, SampleCube and Sample3D pick the mipmap level from
// the derivatives of the coordinates, so only fragment shaders can call
// them; the SampleLevel, Load and Dimensions methods work in every
// shader. SampleCompare and SampleCompareLevel compare a reference value
// with the depths of a DepthTexture2D through a ComparisonSampler, which
// is a different type from Sampler, so passing the wrong kind of sampler
// is a compile error. A shader can either compare a DepthTexture2D
// parameter's depths or read them, not both. Pipeline.Draw binds every
// texture type and ComparisonSampler on the Metal, Vulkan and WebGPU
// devices. WebGPU cannot filter the depths a shader reads through a
// Sampler, so it reads the nearest depth there whatever the sampler's
// Filter, and it clamps a DepthTexture2D's depths to [0, 1].
//
// # Devices
//
// Metal runs kernels on Metal (darwin/arm64). Vulkan runs them on a
// Vulkan 1.1 device on Linux and Windows, loading the Vulkan loader the
// first time it is called; on Linux it needs cgo. WebGPU runs them
// through the browser's navigator.gpu on js/wasm. CUDA runs them, from
// their PTX, on an NVIDIA GPU through the CUDA driver on Linux and
// Windows, loading the driver the first time it is called; on Linux it,
// too, needs cgo. CPU runs them as plain
// Go. Default picks Metal, then Vulkan, then WebGPU, then the CPU
// device. Metal, Vulkan and WebGPU draw as well; CUDA and CPU only run
// kernels.
//
// WebGPU is asynchronous, so a launch on the WebGPU device waits for the
// browser, letting the JavaScript event loop run meanwhile. Launching
// from inside a js.FuncOf callback, which holds up the event loop until
// it returns, therefore deadlocks; launch from main or from a goroutine
// the callback starts.
package gpu

import (
	"errors"
	"internal/abi"
	"strconv"
	"strings"
	"sync"
	"unsafe"
)

// Backend names a form the compiler generates GPU code in.
type Backend int

const (
	SPIRV  Backend = iota // SPIR-V for Vulkan, as a binary module
	MSL                   // Metal Shading Language
	GLSL                  // GLSL 4.50 for OpenGL
	WGSL                  // WGSL for WebGPU
	OpenCL                // OpenCL C, for kernels only
	PTX                   // PTX for CUDA, for kernels only
	GLSLES                // GLSL ES 3.00 for WebGL 2 and OpenGL ES 3.0, for shaders only
)

var backendKeys = [...]string{SPIRV: "spirv", MSL: "msl", GLSL: "glsl", WGSL: "wgsl", OpenCL: "opencl", PTX: "ptx", GLSLES: "glsles"}

func (b Backend) String() string {
	switch b {
	case SPIRV:
		return "SPIR-V"
	case MSL:
		return "MSL"
	case GLSL:
		return "GLSL"
	case WGSL:
		return "WGSL"
	case OpenCL:
		return "OpenCL"
	case PTX:
		return "PTX"
	case GLSLES:
		return "GLSL ES"
	}
	return "Backend(" + strconv.Itoa(int(b)) + ")"
}

// program is what the compiler generated for one GPU function.
type program struct {
	fields map[string]string

	name      string
	stage     string
	entry     string
	workgroup [3]uint32
	barrier   bool
	shared    bool     // uses workgroup-shared memory
	depth     bool     // a fragment shader that writes the depth
	textures  bool     // a kernel that takes textures or samplers
	ptxTex    [][2]int // the PTX's texture objects: texture and sampler bindings (-1: point-filtered)
	args      []argLayout
	params_   []*abi.Type // the function's parameter types
	params    int         // size of the parameter block, 0 if there is none
	paramsAt  int         // its binding index
}

// argLayout says how a kernel or shader argument reaches the device.
type argLayout struct {
	buffer   bool
	binding  int // a kernel argument's binding; a shader resource's Metal slot
	elemSize int
	segs     [][3]int // value arguments: {host offset, block offset, size}

	kind byte // 'a' attribute, 'c' uniform block, 'b' buffer, 't' texture, 'm' sampler, 'v' varyings (kernels: only 't' and 'm')
	slot int  // kernels, 't' and 'm': the Metal texture or sampler index

	// Shaders only.
	location   int     // 'a': the attribute's location
	scalar     byte    // 'a': 'f', 'i' or 'u'
	comps      int     // 'a': the number of components
	size       int     // 'c': the size of the block
	bind       int     // 'b', 'c', 't', 'm': the SPIR-V and WGSL binding in its group
	group      int     // 'b', 'c', 't', 'm': the SPIR-V descriptor set, WGSL bind group
	storage    bool    // 'c': a read-only storage buffer rather than a uniform buffer
	dim        texKind // 't': the kind of texture
	compare    bool    // 'm': a ComparisonSampler
	readsDepth bool    // 'm': a Sampler through which the shader reads a DepthTexture2D
}

var (
	progMu sync.Mutex
	progs  = map[uintptr]*program{}
)

// Register records the code the compiler generated for the GPU function
// fn. The compiler calls it from package initialization; it is not meant
// to be called by hand.
func Register(fn any, desc string) bool {
	p, err := parseProgram(desc)
	if err != nil {
		panic("gpu: bad program for " + p.name + ": " + err.Error())
	}
	p.params_ = paramTypes(fn)
	progMu.Lock()
	progs[funcPC(fn)] = p
	progMu.Unlock()
	return true
}

// funcPC returns the code address of the func value held in fn.
func funcPC(fn any) uintptr {
	type eface struct {
		typ, data unsafe.Pointer
	}
	fv := (*eface)(unsafe.Pointer(&fn)).data
	if fv == nil {
		return 0
	}
	return *(*uintptr)(fv)
}

func lookup(fn any) (*program, error) {
	progMu.Lock()
	p := progs[funcPC(fn)]
	progMu.Unlock()
	if p == nil {
		return nil, errors.New("gpu: not a GPU function")
	}
	return p, nil
}

// Source returns the code the compiler generated for the GPU function fn
// in backend b. For SPIRV it is the binary module.
//
// OpenCL runs only kernels. Its source is OpenCL C 1.2 whose kernel takes
// the kernel's bindings in order as arguments: a __global pointer to each
// buffer, a read_only image2d_t for each Texture2D (CL_RGBA, CL_UNORM_INT8)
// and a sampler_t for each Sampler (with normalized coordinates, and the
// Sampler's filter and addressing), then a __global const pointer to the
// parameter block. OpenCL C 1.2 images have no mip levels, so SampleLevel
// and SampleGrad read level 0, the only level NewTexture2D makes; an
// OpenCL 3.0 device needs its optional image support to run such a
// kernel. Source returns an error for a shader's OpenCL code.
//
// PTX, too, is generated for kernels only; for a shader, Source returns
// an error. Its entry point takes a .u64 global pointer to each buffer in
// binding order, then CUDA texture objects (.u64 cudaTextureObject_t),
// then the parameter block by value. A texture object holds a texture
// together with a sampler's state: there is one for each Texture2D and
// Sampler pair that SampleLevel or SampleGrad reads with, ordered by the
// texture's binding and then the sampler's, and, first among a texture's
// objects, one for the texture alone when Load or TextureSize reads it,
// with point filtering, unnormalized coordinates and a zero border.
//
// GLSLES is GLSL ES 3.00, for WebGL 2 and OpenGL ES 3.0. That language
// has no compute shaders and no storage buffers, so Source returns an
// error for a kernel's GLSL ES code and for a shader with a Buffer
// parameter or a uniform struct larger than MaxUniformBufferSize. It has
// no binding qualifiers either, so the host looks each resource up by
// name. With S the stage prefix, fgo_vs for a vertex shader and fgo_fs
// for a fragment shader, and N the resource's index among the shader's
// uniform struct, Texture2D and Sampler parameters (the default binding,
// which a directive's binding(...) does not change; Bindings reports
// it):
//
//   - a uniform struct is the std140 uniform block S_uniformN, whose one
//     member, data, holds the struct;
//   - a Texture2D is the sampler2D uniform S_texN; Sampler parameters are
//     not declared, so set the sampler state on the texture's unit;
//   - vertex attribute N is fgo_attrN, at layout(location = N);
//   - varying N (field N of the varyings struct) is fgo_varyN in both
//     stages, which match by name; integer varyings are flat;
//   - the fragment color is fgo_color, at layout(location = 0).
//
// GLSL ES 3.00 has no arrays of arrays either, so nested arrays are
// flattened: an [A][B]T is a T[A*B] whose element i*B + j is [i][j], and
// likewise for more dimensions. In a uniform block the flattened array
// has the same std140 layout as the nested one, since each element takes
// a multiple of 16 bytes either way, so the host writes the same bytes.
//
// Floats, integers and samplers are highp. As in GLSL, the vertex shader
// converts the position's z from [0, w] to OpenGL's [-w, w].
func Source(fn any, b Backend) (string, error) {
	p, err := lookup(fn)
	if err != nil {
		return "", err
	}
	if b < 0 || int(b) >= len(backendKeys) {
		return "", errors.New("gpu: unknown backend " + b.String())
	}
	src, ok := p.fields[backendKeys[b]]
	if msg, bad := p.fields[backendKeys[b]+".err"]; !ok && bad {
		return "", errors.New("gpu: " + msg)
	}
	if !ok {
		if b == OpenCL {
			return "", errors.New("gpu: " + p.name + " is a " + p.stage + " shader; OpenCL runs only kernels")
		}
		return "", errors.New("gpu: " + p.name + " is a " + p.stage + " shader; " + b.String() + " is only generated for kernels")
	}
	return src, nil
}

// EntryPoint returns the name of the entry point of the GPU function fn in
// the generated code, the same in every backend.
func EntryPoint(fn any) (string, error) {
	p, err := lookup(fn)
	if err != nil {
		return "", err
	}
	return p.entry, nil
}

// WorkgroupSize returns the workgroup size of the kernel fn.
func WorkgroupSize(fn any) (x, y, z int, err error) {
	p, err := lookup(fn)
	if err != nil {
		return 0, 0, 0, err
	}
	return int(p.workgroup[0]), int(p.workgroup[1]), int(p.workgroup[2]), nil
}

// parseProgram decodes the compiler's description of a GPU function: a
// sequence of "key len value\n" records.
func parseProgram(desc string) (p *program, err error) {
	p = &program{fields: map[string]string{}}
	for desc != "" {
		sp := strings.IndexByte(desc, ' ')
		if sp < 0 {
			return p, errors.New("missing key")
		}
		key := desc[:sp]
		desc = desc[sp+1:]
		sp = strings.IndexByte(desc, ' ')
		if sp < 0 {
			return p, errors.New("missing length")
		}
		n, err := strconv.Atoi(desc[:sp])
		if err != nil || n < 0 || sp+1+n > len(desc) {
			return p, errors.New("bad length")
		}
		p.fields[key] = desc[sp+1 : sp+1+n]
		desc = desc[sp+1+n:]
		if desc != "" && desc[0] == '\n' {
			desc = desc[1:]
		}
	}
	p.name = p.fields["name"]
	p.stage = p.fields["stage"]
	p.entry = p.fields["entry"]
	p.barrier = p.fields["barrier"] == "1"
	p.shared = p.fields["shared"] != ""
	p.depth = p.fields["depth"] == "1"
	p.textures = p.fields["textures"] == "1"
	if s := p.fields["ptxtex"]; s != "" {
		for _, o := range strings.Split(s, ";") {
			t, m, _ := strings.Cut(o, ",")
			var b [2]int
			b[0], _ = strconv.Atoi(t)
			b[1], _ = strconv.Atoi(m)
			p.ptxTex = append(p.ptxTex, b)
		}
	}
	if wg := p.fields["workgroup"]; wg != "" {
		for i, s := range strings.Split(wg, ",") {
			if i < 3 {
				v, _ := strconv.Atoi(s)
				p.workgroup[i] = uint32(v)
			}
		}
	}
	if s := p.fields["params"]; s != "" {
		f := strings.Split(s, ",")
		p.params, _ = strconv.Atoi(f[0])
		if len(f) > 1 {
			p.paramsAt, _ = strconv.Atoi(f[1])
		}
	}
	if s := p.fields["args"]; s != "" && p.stage != "kernel" {
		for _, a := range strings.Split(s, ";") {
			p.args = append(p.args, parseShaderArg(a))
		}
		for i, b := range strings.Split(p.fields["bind"], ";") {
			if i < len(p.args) && b != "" {
				f := strings.Split(b, ".")
				p.args[i].group, _ = strconv.Atoi(f[0])
				if len(f) > 1 {
					p.args[i].bind, _ = strconv.Atoi(f[1])
				}
				p.args[i].storage = len(f) > 2 && f[2] == "s"
			}
		}
	} else if s != "" {
		for _, a := range strings.Split(s, ";") {
			var l argLayout
			switch {
			case a == "":
			case a[0] == 't' || a[0] == 'm':
				f := strings.Split(a[1:], ",")
				l.kind = a[0]
				l.binding, _ = strconv.Atoi(f[0])
				if len(f) > 1 {
					l.slot, _ = strconv.Atoi(f[1])
				}
			case a[0] == 'b':
				f := strings.Split(a[1:], ",")
				l.buffer = true
				l.binding, _ = strconv.Atoi(f[0])
				if len(f) > 1 {
					l.elemSize, _ = strconv.Atoi(f[1])
				}
			case a[0] == 'u':
				for _, seg := range strings.Split(a[1:], ",") {
					if seg == "" {
						continue
					}
					var s [3]int
					for i, v := range strings.Split(seg, "/") {
						if i < 3 {
							s[i], _ = strconv.Atoi(v)
						}
					}
					l.segs = append(l.segs, s)
				}
			}
			p.args = append(p.args, l)
		}
	}
	return p, nil
}

// parseShaderArg decodes one shader argument of the compiler's
// description (see fgogpu's shaderArgs).
func parseShaderArg(a string) argLayout {
	var l argLayout
	if a == "" {
		return l
	}
	l.kind = a[0]
	f := strings.Split(a[1:], ",")
	num := func(i int) int {
		if i >= len(f) {
			return 0
		}
		n, _ := strconv.Atoi(f[i])
		return n
	}
	switch l.kind {
	case 'a':
		l.location = num(0)
		if len(f) > 1 && f[1] != "" {
			l.scalar = f[1][0]
		}
		l.comps = num(2)
	case 'c':
		l.binding, l.size = num(0), num(1)
		for _, seg := range f[min(2, len(f)):] {
			var s [3]int
			for i, v := range strings.Split(seg, "/") {
				if i < 3 {
					s[i], _ = strconv.Atoi(v)
				}
			}
			l.segs = append(l.segs, s)
		}
	case 'b':
		l.buffer = true
		l.binding, l.elemSize = num(0), num(1)
	case 't':
		l.binding, l.dim = num(0), texKind(num(1))
	case 'm':
		l.binding = num(0)
		l.compare, l.readsDepth = num(1) == 1, num(1) == 2
	}
	return l
}
