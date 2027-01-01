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
type Target struct {
	W, H int
	Pix  []byte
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
	return Texture2D{tex: &texture{w: w, h: h, pix: append([]byte(nil), pix...)}}, nil
}

type texture struct {
	w, h int
	pix  []byte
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

// A renderKey names a device's render pipeline: a Pipeline's shaders
// with the blend mode it draws with. Setting Pipeline.Blend between
// draws selects another one.
type renderKey struct {
	p     *Pipeline
	blend BlendMode
}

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
// parameter (a uniform struct, Buffer, Texture2D or Sampler) takes a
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
	pipe     *Pipeline
	blend    BlendMode // pipe.Blend when Draw was called
	target   *Target
	vertices int
	vertex   []any // one per p.vertex.args entry; nil for varyings
	fragment []any // likewise for p.fragment.args
}

// Draw draws vertices vertices, as a list of triangles, with the pipeline
// on device d into the target t. v binds the vertex shader's parameters
// and f the fragment shader's (see VertexArgs and FragmentArgs). Every
// vertex attribute buffer must hold at least vertices elements. The CPU
// device cannot draw.
func (p *Pipeline) Draw(d *Device, t *Target, vertices int, v, f Args) error {
	if d.draw == nil {
		return errors.New("gpu: " + d.name + " cannot run shaders")
	}
	if t == nil || t.W <= 0 || t.H <= 0 || len(t.Pix) != 4*t.W*t.H {
		return errors.New("gpu: Draw needs a target of at least 1×1 pixels whose Pix holds 4*W*H bytes")
	}
	if vertices < 0 {
		return errors.New("gpu: negative vertex count")
	}
	if !p.Blend.valid() {
		return errors.New("gpu: unknown blend mode " + strconv.Itoa(int(p.Blend)))
	}
	dc := &drawCall{pipe: p, blend: p.Blend, target: t, vertices: vertices}
	var err error
	if dc.vertex, err = bindArgs(p.vertex, v, vertices); err != nil {
		return err
	}
	if dc.fragment, err = bindArgs(p.fragment, f, vertices); err != nil {
		return err
	}
	if vertices == 0 {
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
			if tex, ok := val.(Texture2D); !ok || tex.tex == nil {
				return nil, errors.New("gpu: parameter " + strconv.Itoa(i) + " of " + s.name + " needs a texture made by NewTexture2D")
			}
		case 'm':
			if _, ok := val.(Sampler); !ok {
				return nil, errors.New("gpu: parameter " + strconv.Itoa(i) + " of " + s.name + " needs a Sampler")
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
