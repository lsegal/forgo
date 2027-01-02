// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"errors"
	"strconv"
	"unsafe"
)

// A Target is an offscreen render target: W×H pixels of 8-bit RGBA, held
// in Go memory. Pix stores them row by row from the top, 4*W bytes per
// row, the layout of image.RGBA's Pix. Drawing into a Target copies its
// pixels to the device, draws over them, and copies the result back, so
// successive draws accumulate.
//
// Depth, when not nil, is the target's depth buffer: one float32 per
// pixel, in the layout of Pix, holding the depth of what was drawn there
// (0 near, 1 far). Drawing with a Pipeline whose Depth settings test or
// write depth uses it, and draws copy it to the device and back the way
// they copy Pix. ClearDepth makes one. A target without a depth buffer
// ignores the pipeline's Depth settings.
type Target struct {
	W, H  int
	Pix   []byte
	Depth []float32
}

// NewTarget returns a w×h target whose pixels are all transparent black.
func NewTarget(w, h int) *Target {
	return &Target{W: max(w, 0), H: max(h, 0), Pix: make([]byte, 4*max(w, 0)*max(h, 0))}
}

// Fill sets every pixel of t to c, whose components are clamped to
// [0, 1].
func (t *Target) Fill(c Vec4[float32]) {
	px := [4]byte{unorm8(c.X), unorm8(c.Y), unorm8(c.Z), unorm8(c.W)}
	for i := 0; i+4 <= len(t.Pix); i += 4 {
		copy(t.Pix[i:i+4], px[:])
	}
}

// ClearDepth sets every depth value of t to d, giving t a W×H depth
// buffer first if it has none. ClearDepth(1) clears it to the far plane.
func (t *Target) ClearDepth(d float32) {
	if len(t.Depth) != max(t.W, 0)*max(t.H, 0) {
		t.Depth = make([]float32, max(t.W, 0)*max(t.H, 0))
	}
	for i := range t.Depth {
		t.Depth[i] = d
	}
}

// Compare is how a depth test compares a fragment's depth with the depth
// already in the target. The fragment passes when its depth, on the
// left, compares true.
type Compare int

const (
	Less         Compare = iota // passes if nearer
	LessEqual                   // passes if nearer or at the same depth
	Greater                     // passes if farther
	GreaterEqual                // passes if farther or at the same depth
	Equal                       // passes if at the same depth
	NotEqual                    // passes if not at the same depth
	Always                      // always passes
	Never                       // never passes
)

// Depth is a Pipeline's depth settings, which take effect when drawing
// into a Target with a depth buffer. The zero value turns depth off, so
// drawing ignores the depth buffer.
//
// A fragment's depth is the z of its clip-space position divided by w,
// which is in [0, 1] on every device: 0 on the near plane and 1 on the
// far one. Triangles outside that range are clipped.
type Depth struct {
	// Test discards a fragment unless Compare of its depth with the
	// target's depth at its pixel is true. Without Test, every fragment
	// passes.
	Test    bool
	Compare Compare
	// Write stores the depth of every fragment that passes in the
	// target's depth buffer.
	Write bool
}

// compareOps maps Compare to Metal's MTLCompareFunction and Vulkan's
// VkCompareOp, which number the comparisons the same way.
var compareOps = [...]uintptr{Never: 0, Less: 1, Equal: 2, LessEqual: 3, Greater: 4, NotEqual: 5, GreaterEqual: 6, Always: 7}

// key returns d reduced to what a device's depth state depends on: the
// zero Depth if d is off, or else a test with d's comparison (Always for
// no test) and d's write setting.
func (d Depth) key() Depth {
	if !d.on() {
		return Depth{}
	}
	return Depth{Test: true, Compare: d.compare(), Write: d.Write}
}

// on reports whether d uses the depth buffer at all.
func (d Depth) on() bool { return d.Test || d.Write }

// compare returns the comparison d makes, Always without a test.
func (d Depth) compare() Compare {
	if !d.Test || d.Compare < Less || d.Compare > Never {
		return Always
	}
	return d.Compare
}

func unorm8(v float32) byte {
	if !(v > 0) {
		return 0
	}
	if v >= 1 {
		return 255
	}
	return byte(v*255 + 0.5)
}

// NewTexture2D returns a w×h texture holding pix, 8-bit RGBA texels row
// by row from the top (the layout of image.RGBA's Pix and Target's Pix).
// Sample reads them as float32 components in [0, 1]. The texels are
// copied.
func NewTexture2D(w, h int, pix []byte) (Texture2D, error) {
	if w <= 0 || h <= 0 {
		return Texture2D{}, errors.New("gpu: a texture must be at least 1×1")
	}
	if len(pix) != 4*w*h {
		return Texture2D{}, errors.New("gpu: a " + strconv.Itoa(w) + "×" + strconv.Itoa(h) + " texture needs " + strconv.Itoa(4*w*h) + " bytes of RGBA texels, not " + strconv.Itoa(len(pix)))
	}
	return Texture2D{tex: &texture{kind: tex2D, w: w, h: h, d: 1, pix: append([]byte(nil), pix...)}}, nil
}

// texture is the data of a texture of any kind.
type texture struct {
	kind    texKind
	w, h, d int       // d: layers (2D array), 6 (cube), depth (3D), else 1
	pix     []byte    // RGBA texels
	depth   []float32 // texDepth2D: the depths
}

// Size returns the width and height of t, or 0, 0 for the zero
// Texture2D, which holds no texture.
func (t Texture2D) Size() (w, h int) {
	if t.tex == nil {
		return 0, 0
	}
	return t.tex.w, t.tex.h
}

// Filter is how a Sampler filters texels.
type Filter int

const (
	Nearest Filter = iota // the nearest texel
	Linear                // a bilinear blend of the four nearest texels
)

// AddressMode is what a Sampler reads outside the [0, 1] range of
// texture coordinates.
type AddressMode int

const (
	ClampToEdge  AddressMode = iota // the texel at the edge
	Repeat                          // the texture, repeated
	MirrorRepeat                    // the texture, repeated and mirrored every other time
)

// BlendMode is how Pipeline.Draw combines the color src that the
// fragment shader writes with the target pixel dst underneath it. Each
// mode computes the pixel's new color and alpha, with components in
// [0, 1], from src and dst, and clamps the result to [0, 1].
type BlendMode int

const (
	// BlendNone replaces dst with src.
	BlendNone BlendMode = iota
	// BlendAlpha draws src, whose color is not multiplied by its alpha,
	// over dst: color = src.rgb*src.a + dst.rgb*(1-src.a) and
	// alpha = src.a + dst.a*(1-src.a).
	BlendAlpha
	// BlendPremultiplied draws src, whose color is already multiplied by
	// its alpha, over dst: color = src.rgb + dst.rgb*(1-src.a) and
	// alpha = src.a + dst.a*(1-src.a).
	BlendPremultiplied
	// BlendAdd adds src to dst: color = src.rgb + dst.rgb and
	// alpha = src.a + dst.a.
	BlendAdd
)

// blendFactor is a factor of a blend equation, which every device
// spells its own way.
type blendFactor int

const (
	blendZero blendFactor = iota
	blendOne
	blendSrcAlpha
	blendOneMinusSrcAlpha
)

// blendState is a blend mode as blend equations for the devices: each
// of color and alpha is src*src factor + dst*dst factor.
type blendState struct {
	enabled            bool
	srcColor, dstColor blendFactor
	srcAlpha, dstAlpha blendFactor
}

// state returns the blend equations of b, which must be valid.
func (b BlendMode) state() blendState {
	switch b {
	case BlendAlpha:
		return blendState{true, blendSrcAlpha, blendOneMinusSrcAlpha, blendOne, blendOneMinusSrcAlpha}
	case BlendPremultiplied:
		return blendState{true, blendOne, blendOneMinusSrcAlpha, blendOne, blendOneMinusSrcAlpha}
	case BlendAdd:
		return blendState{true, blendOne, blendOne, blendOne, blendOne}
	}
	return blendState{}
}

func (b BlendMode) valid() bool { return b >= BlendNone && b <= BlendAdd }

// Args binds values to the parameters of a vertex or fragment shader for
// Pipeline.Draw. Make one with VertexArgs or FragmentArgs.
type Args struct {
	prog *program
	vals []any
	err  error
}

// VertexArgs binds args to the parameters of the vertex shader vertex, in
// order. The compiler checks every argument: a vertex attribute of type
// T takes a Buffer[T] holding one T per vertex, and every other
// parameter (a uniform struct, Buffer, texture or sampler) takes a
// value of exactly its type.
func VertexArgs(vertex any, args ...any) Args { return shaderArgs(vertex, "vertex", args) }

// FragmentArgs binds args to the parameters of the fragment shader
// fragment, in order, leaving out its varyings parameter. The compiler
// checks that every argument has exactly its parameter's type.
func FragmentArgs(fragment any, args ...any) Args {
	return shaderArgs(fragment, "fragment", args)
}

func shaderArgs(fn any, stage string, args []any) Args {
	p, err := lookup(fn)
	if err == nil && p.stage != stage {
		err = errors.New("gpu: " + p.name + " is not a " + stage + " shader")
	}
	return Args{prog: p, vals: args, err: err}
}

// drawCall is one Pipeline.Draw for a device to run.
type drawCall struct {
	pipe      *Pipeline
	target    *Target
	vertices  int
	instances int
	depth     Depth     // the pipeline's depth settings; zero without a depth buffer
	blend     BlendMode // the pipeline's Blend when Draw was called
	vertex    []any     // one per p.vertex.args entry; nil for varyings
	fragment  []any     // likewise for p.fragment.args
}

// Draw draws vertices vertices, as a list of triangles, with the pipeline
// on device d into the target t. v binds the vertex shader's parameters
// and f the fragment shader's (see VertexArgs and FragmentArgs). Every
// vertex attribute buffer must hold at least vertices elements. When t
// has a depth buffer, p.Depth says how the draw tests and writes it.
// p.Blend says how the fragment shader's color combines with the
// target's pixels. The CPU device cannot draw.
func (p *Pipeline) Draw(d *Device, t *Target, vertices int, v, f Args) error {
	return p.DrawInstances(d, t, vertices, 1, v, f)
}

// DrawInstances is like Draw, but draws the vertices instances times.
// The vertex shader reads the number of the instance it is drawing, from
// 0, in InstanceIndex. Vertex attributes advance per vertex, not per
// instance, so per-instance values come from a Buffer indexed by
// InstanceIndex.
func (p *Pipeline) DrawInstances(d *Device, t *Target, vertices, instances int, v, f Args) error {
	if d.draw == nil {
		return errors.New("gpu: " + d.name + " cannot run shaders")
	}
	if t == nil || t.W <= 0 || t.H <= 0 || len(t.Pix) != 4*t.W*t.H {
		return errors.New("gpu: Draw needs a target of at least 1×1 pixels whose Pix holds 4*W*H bytes")
	}
	if t.Depth != nil && len(t.Depth) != t.W*t.H {
		return errors.New("gpu: Draw needs a target whose Depth is nil or holds W*H values")
	}
	if vertices < 0 {
		return errors.New("gpu: negative vertex count")
	}
	if instances < 0 {
		return errors.New("gpu: negative instance count")
	}
	if !p.Blend.valid() {
		return errors.New("gpu: unknown blend mode " + strconv.Itoa(int(p.Blend)))
	}
	dc := &drawCall{pipe: p, target: t, vertices: vertices, instances: instances, depth: p.Depth, blend: p.Blend}
	if t.Depth == nil {
		dc.depth = Depth{}
	}
	var err error
	if dc.vertex, err = bindArgs(p.vertex, v, vertices); err != nil {
		return err
	}
	if dc.fragment, err = bindArgs(p.fragment, f, vertices); err != nil {
		return err
	}
	if vertices == 0 || instances == 0 {
		return nil
	}
	return d.draw(dc)
}

// bindArgs matches a's values to the parameters of the shader s.
func bindArgs(s *program, a Args, vertices int) ([]any, error) {
	if a.err != nil {
		return nil, a.err
	}
	if a.prog != s {
		return nil, errors.New("gpu: arguments for " + a.prog.name + " passed to a pipeline whose " + s.stage + " shader is " + s.name)
	}
	out := make([]any, len(s.args))
	rest := a.vals
	for i, l := range s.args {
		if l.kind == 'v' {
			continue
		}
		if len(rest) == 0 {
			return nil, errors.New("gpu: too few arguments for " + s.name)
		}
		val := rest[0]
		rest = rest[1:]
		switch l.kind {
		case 'a':
			if _, n := bufferOf(val); n < vertices {
				return nil, errors.New("gpu: vertex attribute buffer " + strconv.Itoa(l.location) + " of " + s.name + " holds " + strconv.Itoa(n) + " elements, fewer than the " + strconv.Itoa(vertices) + " vertices drawn")
			}
		case 't':
			if textureOf(val) == nil {
				return nil, errors.New("gpu: parameter " + strconv.Itoa(i) + " of " + s.name + " needs a texture made by " + textureMaker(val))
			}
		case 'm':
			switch val.(type) {
			case Sampler, ComparisonSampler:
			default:
				return nil, errors.New("gpu: parameter " + strconv.Itoa(i) + " of " + s.name + " needs a Sampler or ComparisonSampler")
			}
		}
		out[i] = val
	}
	if len(rest) > 0 {
		return nil, errors.New("gpu: too many arguments for " + s.name)
	}
	return out, nil
}

type sliceHeader struct {
	data unsafe.Pointer
	len  int
	cap  int
}

// efaceData returns the address of the value held in v, which must not
// be of a pointer-shaped type (GPU parameter types never are).
func efaceData(v any) unsafe.Pointer {
	type eface struct {
		typ, data unsafe.Pointer
	}
	return (*eface)(unsafe.Pointer(&v)).data
}

// bufferOf returns the data and length of the Buffer held in v.
func bufferOf(v any) (unsafe.Pointer, int) {
	h := (*sliceHeader)(efaceData(v))
	if h == nil {
		return nil, 0
	}
	return h.data, h.len
}
