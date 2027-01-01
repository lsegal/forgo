// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import "math"

// Reading textures.
//
// A texture made by NewTexture2D has one mip level, level 0. Reading it
// at another level reads level 0 on every device. On the CPU device
// these functions read the texels of the texture, filtered and
// addressed as the Sampler says; the GPU's own filtering works at a
// lower precision, so its results can differ in the last bits.

// Sample returns the texel of t at the normalized coordinates uv,
// filtered as s says. It picks the mip level from how uv changes between
// neighboring fragments, so only fragment shaders can call it, also
// through helpers; other GPU code uses SampleLevel or SampleGrad. For
// the same reason, call it only where control flow is uniform: not after
// a return, or inside an if or a loop, that depends on the varyings,
// FragCoord, or data read from a Buffer or with Sample. Uniform structs
// and constants are uniform. The compiler reports a Sample, called
// directly or through helpers, that is not in uniform control flow,
// following WGSL's uniformity rules; sample before the condition and use
// the result in it instead.
func Sample(t Texture2D, s Sampler, uv Vec2[float32]) Vec4[float32] {
	return t.sample(s, uv)
}

// SampleLevel returns the texel of t at the normalized coordinates uv,
// filtered as s says, read from mip level level. Every kind of GPU
// function can call it.
func SampleLevel(t Texture2D, s Sampler, uv Vec2[float32], level float32) Vec4[float32] {
	return t.sample(s, uv)
}

// SampleGrad returns the texel of t at the normalized coordinates uv,
// filtered as s says, with the mip level chosen from the derivatives dx
// and dy of uv along the x and y axes of the screen. Every kind of GPU
// function can call it.
func SampleGrad(t Texture2D, s Sampler, uv, dx, dy Vec2[float32]) Vec4[float32] {
	return t.sample(s, uv)
}

// Load returns the texel of t at column texel.X and row texel.Y of mip
// level level, with no sampler: no filtering, and no addressing mode.
// Every kind of GPU function can call it. Reading outside the texture
// gives no defined value on a GPU (the CPU device gives zero), so check
// texel against TextureSize first.
func Load(t Texture2D, texel Vec2[int32], level int32) Vec4[float32] {
	if t.tex == nil || texel.X < 0 || texel.Y < 0 || int(texel.X) >= t.tex.w || int(texel.Y) >= t.tex.h {
		return Vec4[float32]{}
	}
	return t.tex.texel(int(texel.X), int(texel.Y))
}

// TextureSize returns the width and height of mip level level of t, in
// texels. Every kind of GPU function can call it. Textures made by
// NewTexture2D have only level 0.
func TextureSize(t Texture2D, level int32) Vec2[int32] {
	if t.tex == nil {
		return Vec2[int32]{}
	}
	return Vec2[int32]{int32(t.tex.w), int32(t.tex.h)}
}

// texel returns the texel at column x and row y, which must be inside
// the texture.
func (t *texture) texel(x, y int) Vec4[float32] {
	p := t.pix[4*(y*t.w+x):]
	return Vec4[float32]{float32(p[0]) / 255, float32(p[1]) / 255, float32(p[2]) / 255, float32(p[3]) / 255}
}

// sample reads t at uv the way a GPU sampler does (Vulkan's texel
// filtering and wrapping rules).
func (t Texture2D) sample(s Sampler, uv Vec2[float32]) Vec4[float32] {
	if t.tex == nil {
		return Vec4[float32]{}
	}
	w, h := t.tex.w, t.tex.h
	u, v := float64(uv.X)*float64(w), float64(uv.Y)*float64(h)
	at := func(i, j int) Vec4[float32] {
		return t.tex.texel(wrap(i, w, s.Address), wrap(j, h, s.Address))
	}
	if s.Filter != Linear {
		return at(int(math.Floor(u)), int(math.Floor(v)))
	}
	u, v = u-0.5, v-0.5
	i0, j0 := int(math.Floor(u)), int(math.Floor(v))
	a, b := float32(u-math.Floor(u)), float32(v-math.Floor(v))
	lerp := func(x, y Vec4[float32], t float32) Vec4[float32] {
		return Vec4[float32]{x.X + (y.X-x.X)*t, x.Y + (y.Y-x.Y)*t, x.Z + (y.Z-x.Z)*t, x.W + (y.W-x.W)*t}
	}
	top := lerp(at(i0, j0), at(i0+1, j0), a)
	bottom := lerp(at(i0, j0+1), at(i0+1, j0+1), a)
	return lerp(top, bottom, b)
}

// wrap maps the texel index i of a texture n texels wide into [0, n) as
// the address mode m says.
func wrap(i, n int, m AddressMode) int {
	switch m {
	case Repeat:
		return ((i % n) + n) % n
	case MirrorRepeat:
		t := ((i%(2*n))+2*n)%(2*n) - n
		if t < 0 {
			t = -(1 + t)
		}
		return n - 1 - t
	}
	return min(max(i, 0), n-1)
}
