// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"errors"
	"strconv"
)

// Texture2DArray is an array of two-dimensional RGBA textures of one
// size, its layers. GPU code reads a layer with SampleArray or the
// methods below, which read texels as float32 components. It can only be
// a parameter of a shader. Host code makes one with NewTexture2DArray;
// the zero Texture2DArray holds no texture.
type Texture2DArray struct {
	_   [0]func()
	tex *texture
}

// TextureCube is a cube map: six square RGBA faces read by a direction
// from the cube's center, with SampleCube or the methods below. It can
// only be a parameter of a shader. Host code makes one with
// NewTextureCube; the zero TextureCube holds no texture.
type TextureCube struct {
	_   [0]func()
	tex *texture
}

// Texture3D is a three-dimensional RGBA texture, read with Sample3D or
// the methods below. It can only be a parameter of a shader. Host code
// makes one with NewTexture3D; the zero Texture3D holds no texture.
type Texture3D struct {
	_   [0]func()
	tex *texture
}

// DepthTexture2D is a two-dimensional texture of depth values, such as a
// shadow map. GPU code reads a depth with its Sample, SampleLevel and
// Load methods, and compares depths with SampleCompare and
// SampleCompareLevel, which take a ComparisonSampler. It can only be a
// parameter of a shader. Host code makes one with NewDepthTexture2D; the
// zero DepthTexture2D holds no texture.
//
// OpenGL binds one kind of sampler to a depth texture, so a shader can
// either compare a DepthTexture2D parameter's depths or read them, not
// both; doing both is a compile error.
type DepthTexture2D struct {
	_   [0]func()
	tex *texture
}

// ComparisonSampler compares a reference value with the depths of a
// DepthTexture2D (see SampleCompare). It can only be a parameter of a
// shader. A ComparisonSampler and a Sampler are different types, so
// passing one where the other is needed is a compile error. The zero
// ComparisonSampler compares with LessEqual, reads the nearest texel
// and clamps coordinates to the texture's edges.
type ComparisonSampler struct {
	_ [0]func()
	// Compare is how the reference value is compared with a depth: a
	// texel passes when Compare(reference, depth) holds.
	Compare CompareFunc
	// Filter is how the results of the comparisons of neighboring
	// texels are filtered.
	Filter Filter
	// Address is what is read outside [0, 1], along both axes.
	Address AddressMode
}

// CompareFunc is how a ComparisonSampler compares a reference value with
// a depth.
type CompareFunc int

const (
	LessEqual    CompareFunc = iota // reference <= depth
	Less                            // reference < depth
	Greater                         // reference > depth
	GreaterEqual                    // reference >= depth
	Equal                           // reference == depth
	NotEqual                        // reference != depth
	Always                          // always passes
	Never                           // never passes
)

// texKind is the kind of a texture.
type texKind int

const (
	tex2D texKind = iota
	tex2DArray
	texCube
	tex3D
	texDepth2D
)

// NewTexture2DArray returns an array of layers w×h textures holding pix:
// 8-bit RGBA texels, each layer row by row from the top, layer after
// layer. The texels are copied.
func NewTexture2DArray(w, h, layers int, pix []byte) (Texture2DArray, error) {
	t, err := newTexture(tex2DArray, "texture array", w, h, layers, pix)
	return Texture2DArray{tex: t}, err
}

// NewTextureCube returns a cube map whose faces are size×size textures
// holding pix: 8-bit RGBA texels, each face row by row from the top, in
// the order +X, -X, +Y, -Y, +Z, -Z (the order of Metal, Vulkan, OpenGL
// and WebGPU). The texels are copied.
func NewTextureCube(size int, pix []byte) (TextureCube, error) {
	t, err := newTexture(texCube, "cube map", size, size, 6, pix)
	return TextureCube{tex: t}, err
}

// NewTexture3D returns a w×h×d texture holding pix: 8-bit RGBA texels,
// each slice row by row from the top, slice after slice. The texels are
// copied.
func NewTexture3D(w, h, d int, pix []byte) (Texture3D, error) {
	t, err := newTexture(tex3D, "3D texture", w, h, d, pix)
	return Texture3D{tex: t}, err
}

// NewDepthTexture2D returns a w×h depth texture holding depth, row by
// row from the top. Depths are 32-bit floats, normally in [0, 1]. The
// depths are copied.
func NewDepthTexture2D(w, h int, depth []float32) (DepthTexture2D, error) {
	if w <= 0 || h <= 0 {
		return DepthTexture2D{}, errors.New("gpu: a depth texture must be at least 1×1")
	}
	if len(depth) != w*h {
		return DepthTexture2D{}, errors.New("gpu: a " + strconv.Itoa(w) + "×" + strconv.Itoa(h) + " depth texture needs " + strconv.Itoa(w*h) + " depths, not " + strconv.Itoa(len(depth)))
	}
	return DepthTexture2D{tex: &texture{kind: texDepth2D, w: w, h: h, d: 1, depth: append([]float32(nil), depth...)}}, nil
}

func newTexture(kind texKind, what string, w, h, d int, pix []byte) (*texture, error) {
	if w <= 0 || h <= 0 || d <= 0 {
		return nil, errors.New("gpu: a " + what + " must be at least 1×1×1")
	}
	if n := 4 * w * h * d; len(pix) != n {
		return nil, errors.New("gpu: a " + strconv.Itoa(w) + "×" + strconv.Itoa(h) + "×" + strconv.Itoa(d) + " " + what + " needs " + strconv.Itoa(n) + " bytes of RGBA texels, not " + strconv.Itoa(len(pix)))
	}
	return &texture{kind: kind, w: w, h: h, d: d, pix: append([]byte(nil), pix...)}, nil
}

// Size returns the width and height of t's layers and their number, or
// zeros for the zero Texture2DArray.
func (t Texture2DArray) Size() (w, h, layers int) { return t.tex.size() }

// Size returns the width (and height) of t's faces, or 0 for the zero
// TextureCube.
func (t TextureCube) Size() int {
	w, _, _ := t.tex.size()
	return w
}

// Size returns the width, height and depth of t, or zeros for the zero
// Texture3D.
func (t Texture3D) Size() (w, h, d int) { return t.tex.size() }

// Size returns the width and height of t, or 0, 0 for the zero
// DepthTexture2D.
func (t DepthTexture2D) Size() (w, h int) {
	w, h, _ = t.tex.size()
	return
}

func (t *texture) size() (w, h, d int) {
	if t == nil {
		return 0, 0, 0
	}
	return t.w, t.h, t.d
}

// textureOf returns the texture held in a texture value, or nil.
func textureOf(v any) *texture {
	switch t := v.(type) {
	case Texture2D:
		return t.tex
	case Texture2DArray:
		return t.tex
	case TextureCube:
		return t.tex
	case Texture3D:
		return t.tex
	case DepthTexture2D:
		return t.tex
	}
	return nil
}

// onlyTexture2D returns an error when the draw call dc binds a texture
// other than a Texture2D, or a ComparisonSampler, which the device
// (named for people) cannot draw with yet.
func onlyTexture2D(dc *drawCall, device string) error {
	for _, vals := range [][]any{dc.vertex, dc.fragment} {
		for _, v := range vals {
			what := ""
			switch v := v.(type) {
			case Texture2DArray, TextureCube, Texture3D, DepthTexture2D:
				what = "a " + textureTypeName(v)
			case ComparisonSampler:
				what = "a ComparisonSampler"
			}
			if what != "" {
				return errors.New("gpu: drawing with " + what + " is only supported on Metal so far, not on " + device)
			}
		}
	}
	return nil
}

// textureTypeName returns the name of the texture type of v.
func textureTypeName(v any) string {
	switch v.(type) {
	case Texture2DArray:
		return "Texture2DArray"
	case TextureCube:
		return "TextureCube"
	case Texture3D:
		return "Texture3D"
	}
	return "DepthTexture2D"
}

// textureMaker returns the name of the function that makes textures of
// the type of v.
func textureMaker(v any) string {
	switch v.(type) {
	case Texture2DArray:
		return "NewTexture2DArray"
	case TextureCube:
		return "NewTextureCube"
	case Texture3D:
		return "NewTexture3D"
	case DepthTexture2D:
		return "NewDepthTexture2D"
	}
	return "NewTexture2D"
}

// Reads of the texture types in GPU code. Their host implementations
// return zero values: only shaders read textures.

// SampleArray returns the texel of layer layer of t at the normalized
// coordinates uv, filtered as s says. Only fragment shaders can call it;
// use t.SampleLevel elsewhere.
func SampleArray(t Texture2DArray, s Sampler, uv Vec2[float32], layer int32) Vec4[float32] {
	return Vec4[float32]{}
}

// SampleCube returns the texel of t in the direction dir from the
// cube's center (dir need not be normalized), filtered as s says. Only
// fragment shaders can call it; use t.SampleLevel elsewhere.
func SampleCube(t TextureCube, s Sampler, dir Vec3[float32]) Vec4[float32] { return Vec4[float32]{} }

// Sample3D returns the texel of t at the normalized coordinates uvw,
// filtered as s says. Only fragment shaders can call it; use
// t.SampleLevel elsewhere.
func Sample3D(t Texture3D, s Sampler, uvw Vec3[float32]) Vec4[float32] { return Vec4[float32]{} }

// SampleCompare compares ref with the depths of t around the normalized
// coordinates uv, as s says, and returns the filtered result: 0 where
// every comparison fails, 1 where every one passes, and a value between
// at the edges of a shadow with linear filtering. Only fragment shaders
// can call it; use SampleCompareLevel elsewhere and under conditions.
func SampleCompare(t DepthTexture2D, s ComparisonSampler, uv Vec2[float32], ref float32) float32 {
	return 0
}

// SampleCompareLevel is SampleCompare reading level 0 of t. Unlike
// SampleCompare, any shader can call it, also under a condition that
// differs between fragments.
func SampleCompareLevel(t DepthTexture2D, s ComparisonSampler, uv Vec2[float32], ref float32) float32 {
	return 0
}

// Sample is SampleArray(t, s, uv, layer).
func (t Texture2DArray) Sample(s Sampler, uv Vec2[float32], layer int32) Vec4[float32] {
	return Vec4[float32]{}
}

// SampleLevel returns the texel of layer layer of t at the normalized
// coordinates uv, read from mipmap level level, filtered as s says. Any
// shader can call it.
func (t Texture2DArray) SampleLevel(s Sampler, uv Vec2[float32], layer int32, level float32) Vec4[float32] {
	return Vec4[float32]{}
}

// Load returns the texel of layer layer of t at the integer coordinates
// xy of mipmap level level, unfiltered. Coordinates outside the texture
// give an undefined value.
func (t Texture2DArray) Load(xy Vec2[int32], layer, level int32) Vec4[float32] {
	return Vec4[float32]{}
}

// Dimensions returns the width and height of mipmap level level of t.
func (t Texture2DArray) Dimensions(level int32) Vec2[int32] { return Vec2[int32]{} }

// Layers returns the number of layers of t.
func (t Texture2DArray) Layers() int32 { return 0 }

// Sample is SampleCube(t, s, dir).
func (t TextureCube) Sample(s Sampler, dir Vec3[float32]) Vec4[float32] { return Vec4[float32]{} }

// SampleLevel returns the texel of t in the direction dir, read from
// mipmap level level, filtered as s says. Any shader can call it.
func (t TextureCube) SampleLevel(s Sampler, dir Vec3[float32], level float32) Vec4[float32] {
	return Vec4[float32]{}
}

// Dimensions returns the width and height of the faces of mipmap level
// level of t.
func (t TextureCube) Dimensions(level int32) Vec2[int32] { return Vec2[int32]{} }

// Sample is Sample3D(t, s, uvw).
func (t Texture3D) Sample(s Sampler, uvw Vec3[float32]) Vec4[float32] { return Vec4[float32]{} }

// SampleLevel returns the texel of t at the normalized coordinates uvw,
// read from mipmap level level, filtered as s says. Any shader can call
// it.
func (t Texture3D) SampleLevel(s Sampler, uvw Vec3[float32], level float32) Vec4[float32] {
	return Vec4[float32]{}
}

// Load returns the texel of t at the integer coordinates xyz of mipmap
// level level, unfiltered. Coordinates outside the texture give an
// undefined value.
func (t Texture3D) Load(xyz Vec3[int32], level int32) Vec4[float32] { return Vec4[float32]{} }

// Dimensions returns the width, height and depth of mipmap level level
// of t.
func (t Texture3D) Dimensions(level int32) Vec3[int32] { return Vec3[int32]{} }

// Sample returns the depth of t at the normalized coordinates uv,
// filtered as s says. Only fragment shaders can call it.
func (t DepthTexture2D) Sample(s Sampler, uv Vec2[float32]) float32 { return 0 }

// SampleLevel returns the depth of t at the normalized coordinates uv,
// read from mipmap level level, filtered as s says. Any shader can call
// it.
func (t DepthTexture2D) SampleLevel(s Sampler, uv Vec2[float32], level int32) float32 { return 0 }

// Load returns the depth of t at the integer coordinates xy of mipmap
// level level. Coordinates outside the texture give an undefined value.
func (t DepthTexture2D) Load(xy Vec2[int32], level int32) float32 { return 0 }

// Dimensions returns the width and height of mipmap level level of t.
func (t DepthTexture2D) Dimensions(level int32) Vec2[int32] { return Vec2[int32]{} }

// SampleCompare is SampleCompare(t, s, uv, ref).
func (t DepthTexture2D) SampleCompare(s ComparisonSampler, uv Vec2[float32], ref float32) float32 {
	return 0
}

// SampleCompareLevel is SampleCompareLevel(t, s, uv, ref).
func (t DepthTexture2D) SampleCompareLevel(s ComparisonSampler, uv Vec2[float32], ref float32) float32 {
	return 0
}
