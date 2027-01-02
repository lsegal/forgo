// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"errors"
	"strconv"
	"sync"
	"unsafe"
)

// Size is the number of kernel invocations a launch runs along each
// dimension. It is rounded up to whole workgroups, so a kernel checks
// its GlobalInvocationID against the size of its data.
type Size struct{ X, Y, Z uint32 }

// Threads returns a one-dimensional Size of n invocations.
func Threads(n int) Size { return Size{uint32(n), 1, 1} }

// A Device runs kernels, and on a GPU draws with pipelines.
type Device struct {
	name    string
	run     func(p *program, groups Size, args []arg, call func()) error
	compile func(p *program) error // nil: the device cannot run shaders
	draw    func(dc *drawCall) error

	// textures reports whether the device runs kernels that take
	// textures or samplers.
	textures bool
}

// String returns the device's name.
func (d *Device) String() string { return d.name }

// arg is one kernel argument: the address and size of its host value.
type arg struct {
	p    unsafe.Pointer
	size uintptr
}

func argOf[T any](v *T) arg { return arg{unsafe.Pointer(v), unsafe.Sizeof(*v)} }

// CPU returns a device that runs kernels on the host, one invocation at a
// time, by calling the kernel functions as ordinary Go. It needs no GPU,
// which makes it useful for testing; it cannot run kernels that call
// Barrier or use Shared memory.
func CPU() *Device { return cpuDevice }

var cpuDevice = &Device{name: "cpu", run: runCPU, textures: true}

var cpuMu sync.Mutex // the built-in inputs are package variables

func runCPU(p *program, groups Size, args []arg, call func()) error {
	if p.barrier {
		return errors.New("gpu: the CPU device cannot run " + p.name + ", which calls Barrier")
	}
	if p.shared {
		return errors.New("gpu: the CPU device cannot run " + p.name + ", which uses workgroup shared memory")
	}
	cpuMu.Lock()
	defer cpuMu.Unlock()
	wg := p.workgroup
	for gz := uint32(0); gz < groups.Z; gz++ {
		for gy := uint32(0); gy < groups.Y; gy++ {
			for gx := uint32(0); gx < groups.X; gx++ {
				WorkgroupID = Vec3[uint32]{gx, gy, gz}
				for lz := uint32(0); lz < wg[2]; lz++ {
					for ly := uint32(0); ly < wg[1]; ly++ {
						for lx := uint32(0); lx < wg[0]; lx++ {
							LocalInvocationID = Vec3[uint32]{lx, ly, lz}
							GlobalInvocationID = Vec3[uint32]{gx*wg[0] + lx, gy*wg[1] + ly, gz*wg[2] + lz}
							call()
						}
					}
				}
			}
		}
	}
	return nil
}

// Default returns the platform's GPU device when one is available: Metal
// on darwin/arm64, Vulkan on Linux and Windows, and WebGPU on js/wasm.
// Otherwise it returns the CPU device. On js/wasm it waits for the
// browser the first time, so the constraints of WebGPU apply.
func Default() *Device {
	if d, err := Metal(); err == nil {
		return d
	}
	if d, err := Vulkan(); err == nil {
		return d
	}
	if d, err := WebGPU(); err == nil {
		return d
	}
	return CPU()
}

func launch(d *Device, threads Size, k any, args []arg, call func()) error {
	p, err := lookup(k)
	if err != nil {
		return err
	}
	if p.stage != "kernel" {
		return errors.New("gpu: " + p.name + " is not a kernel")
	}
	if len(args) != len(p.args) {
		return errors.New("gpu: wrong argument count for " + p.name)
	}
	if p.textures && !d.textures {
		return errors.New("gpu: cannot run " + p.name + " on " + d.name + ": kernels that take textures or samplers run only on the Metal, Vulkan, WebGPU, CUDA and CPU devices")
	}
	ceil := func(n, d uint32) uint32 { return (n + d - 1) / d }
	groups := Size{ceil(max(threads.X, 1), p.workgroup[0]), ceil(max(threads.Y, 1), p.workgroup[1]), ceil(max(threads.Z, 1), p.workgroup[2])}
	if threads.X == 0 || threads.Y == 0 || threads.Z == 0 {
		return nil
	}
	return d.run(p, groups, args, call)
}

// Launch0 runs the kernel k, which has no parameters, on d.
func Launch0(d *Device, threads Size, k func()) error {
	return launch(d, threads, k, nil, k)
}

// Launch1 runs the kernel k on d with argument a.
func Launch1[A any](d *Device, threads Size, k func(A), a A) error {
	return launch(d, threads, k, []arg{argOf(&a)}, func() { k(a) })
}

// Launch2 runs the kernel k on d with arguments a and b.
func Launch2[A, B any](d *Device, threads Size, k func(A, B), a A, b B) error {
	return launch(d, threads, k, []arg{argOf(&a), argOf(&b)}, func() { k(a, b) })
}

// Launch3 runs the kernel k on d with arguments a, b and c.
func Launch3[A, B, C any](d *Device, threads Size, k func(A, B, C), a A, b B, c C) error {
	return launch(d, threads, k, []arg{argOf(&a), argOf(&b), argOf(&c)}, func() { k(a, b, c) })
}

// Launch4 runs the kernel k on d with arguments a to e.
func Launch4[A, B, C, E any](d *Device, threads Size, k func(A, B, C, E), a A, b B, c C, e E) error {
	return launch(d, threads, k, []arg{argOf(&a), argOf(&b), argOf(&c), argOf(&e)}, func() { k(a, b, c, e) })
}

// Launch5 runs the kernel k on d with arguments a to f.
func Launch5[A, B, C, E, F any](d *Device, threads Size, k func(A, B, C, E, F), a A, b B, c C, e E, f F) error {
	return launch(d, threads, k, []arg{argOf(&a), argOf(&b), argOf(&c), argOf(&e), argOf(&f)}, func() { k(a, b, c, e, f) })
}

// Launch6 runs the kernel k on d with arguments a to g.
func Launch6[A, B, C, E, F, G any](d *Device, threads Size, k func(A, B, C, E, F, G), a A, b B, c C, e E, f F, g G) error {
	return launch(d, threads, k, []arg{argOf(&a), argOf(&b), argOf(&c), argOf(&e), argOf(&f), argOf(&g)}, func() { k(a, b, c, e, f, g) })
}

// Launch7 runs the kernel k on d with arguments a to h.
func Launch7[A, B, C, E, F, G, H any](d *Device, threads Size, k func(A, B, C, E, F, G, H), a A, b B, c C, e E, f F, g G, h H) error {
	return launch(d, threads, k, []arg{argOf(&a), argOf(&b), argOf(&c), argOf(&e), argOf(&f), argOf(&g), argOf(&h)}, func() { k(a, b, c, e, f, g, h) })
}

// Launch8 runs the kernel k on d with arguments a to i.
func Launch8[A, B, C, E, F, G, H, I any](d *Device, threads Size, k func(A, B, C, E, F, G, H, I), a A, b B, c C, e E, f F, g G, h H, i I) error {
	return launch(d, threads, k, []arg{argOf(&a), argOf(&b), argOf(&c), argOf(&e), argOf(&f), argOf(&g), argOf(&h), argOf(&i)}, func() { k(a, b, c, e, f, g, h, i) })
}

// A Pipeline is a vertex shader paired with a fragment shader. Draw draws
// with it:
//
//	p, err := gpu.NewPipeline(vert, frag)
//	target := gpu.NewTarget(256, 256)
//	err = p.Draw(dev, target, len(positions),
//		gpu.VertexArgs(vert, positions, colors, transform),
//		gpu.FragmentArgs(frag, tex, gpu.Sampler{Filter: gpu.Linear}))
//
// Set Depth to test and write the depth buffer of a Target, so nearer
// triangles hide farther ones whatever order they are drawn in:
//
//	p.Depth = gpu.Depth{Test: true, Compare: gpu.Less, Write: true}
//	target.ClearDepth(1)
//
// Set Blend to blend what the fragment shader writes with the target's
// pixels instead of replacing them:
//
//	p.Blend = gpu.BlendAlpha
type Pipeline struct {
	vertex, fragment *program

	// Depth is the depth test and write settings for drawing into a
	// Target with a depth buffer. The zero value turns them off.
	Depth Depth

	// Blend is how a draw combines the fragment shader's color with the
	// target pixel underneath. The zero value, BlendNone, replaces the
	// pixel.
	Blend BlendMode
}

// NewPipeline pairs the vertex shader vertex with the fragment shader
// fragment. The compiler checks both arguments: each must name a GPU
// function of the right stage, and the fragment shader's varyings must
// be the vertex shader's.
func NewPipeline(vertex, fragment any) (*Pipeline, error) {
	v, err := lookup(vertex)
	if err != nil {
		return nil, err
	}
	f, err := lookup(fragment)
	if err != nil {
		return nil, err
	}
	if v.stage != "vertex" || f.stage != "fragment" {
		return nil, errors.New("gpu: NewPipeline needs a vertex and a fragment shader")
	}
	p := &Pipeline{vertex: v, fragment: f}
	used := map[[2]int]bool{}
	for _, l := range v.args {
		if l.isResource() {
			used[[2]int{l.group, l.bind}] = true
		}
	}
	for _, l := range f.args {
		if l.isResource() && used[[2]int{l.group, l.bind}] {
			return nil, errors.New("gpu: vertex shader " + v.name + " and fragment shader " + f.name + " both bind group " + strconv.Itoa(l.group) + ", binding " + strconv.Itoa(l.bind))
		}
	}
	return p, nil
}

// isResource reports whether l is a shader argument with a binding: a
// uniform struct, Buffer, texture or sampler.
func (l argLayout) isResource() bool {
	return l.kind == 'b' || l.kind == 'c' || l.kind == 't' || l.kind == 'm'
}

// groups returns how many bind groups (descriptor sets) the pipeline's
// layout has: every group its shaders use, and at least 0 and 1.
func (p *Pipeline) groups() int {
	n := 2
	for _, s := range []*program{p.vertex, p.fragment} {
		for _, l := range s.args {
			if l.isResource() {
				n = max(n, l.group+1)
			}
		}
	}
	return n
}

// Compile compiles the pipeline's shaders for d, reporting whatever the
// device's own shader compiler rejects. The CPU device cannot run
// shaders.
func (p *Pipeline) Compile(d *Device) error {
	if d.compile == nil {
		return errors.New("gpu: " + d.name + " cannot run shaders")
	}
	if err := d.compile(p.vertex); err != nil {
		return err
	}
	return d.compile(p.fragment)
}

// VertexSource returns the vertex shader's code in backend b.
func (p *Pipeline) VertexSource(b Backend) string { return p.vertex.fields[backendKeys[b]] }

// FragmentSource returns the fragment shader's code in backend b.
func (p *Pipeline) FragmentSource(b Backend) string { return p.fragment.fields[backendKeys[b]] }
