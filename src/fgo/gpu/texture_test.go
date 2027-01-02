// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"reflect"
	"strconv"
	"testing"
)

// gray returns a w×1 texture whose texel i has red component 10*i.
func gray(t *testing.T, w int) Texture2D {
	pix := make([]byte, 4*w)
	for i := range w {
		pix[4*i] = byte(10 * i)
		pix[4*i+3] = 255
	}
	tex, err := NewTexture2D(w, 1, pix)
	if err != nil {
		t.Fatal(err)
	}
	return tex
}

func TestTextureReads(t *testing.T) {
	tex := gray(t, 4)
	red := func(i float32) Vec4[float32] { return Vec4[float32]{X: 10 * i / 255, W: 1} }
	for _, c := range []struct {
		s    Sampler
		u    float32
		want Vec4[float32]
	}{
		{Sampler{}, 0.3, red(1)},
		{Sampler{}, -0.1, red(0)},
		{Sampler{}, 1.2, red(3)},
		{Sampler{Address: Repeat}, 1.3, red(1)},
		{Sampler{Address: Repeat}, -0.1, red(3)},
		{Sampler{Address: MirrorRepeat}, 1.1, red(3)},
		{Sampler{Address: MirrorRepeat}, 1.6, red(1)},
		{Sampler{Address: MirrorRepeat}, -0.1, red(0)},
		{Sampler{Filter: Linear}, 0.25, red(0.5)},               // halfway between texels 0 and 1
		{Sampler{Filter: Linear}, 0.5, red(1.5)},                // between 1 and 2
		{Sampler{Filter: Linear}, 0.0625, red(0)},               // clamped to texel 0
		{Sampler{Filter: Linear, Address: Repeat}, 0, red(1.5)}, // between 3 and 0
	} {
		uv := Vec2[float32]{c.u, 0.5}
		for _, got := range []Vec4[float32]{Sample(tex, c.s, uv), SampleLevel(tex, c.s, uv, 2), SampleGrad(tex, c.s, uv, Vec2[float32]{}, Vec2[float32]{})} {
			if d := got.Sub(c.want); d.Dot(d) > 1e-10 {
				t.Errorf("sampling at %v with %+v = %v, want %v", c.u, c.s, got, c.want)
			}
		}
	}
	for i := range int32(4) {
		if got := Load(tex, Vec2[int32]{i, 0}, 0); got != red(float32(i)) {
			t.Errorf("Load(%d) = %v, want %v", i, got, red(float32(i)))
		}
	}
	for _, p := range []Vec2[int32]{{-1, 0}, {4, 0}, {0, 1}, {0, -1}} {
		if got := Load(tex, p, 0); got != (Vec4[float32]{}) {
			t.Errorf("Load(%v) outside the texture = %v, want zero", p, got)
		}
	}
	if got := TextureSize(tex, 0); got != (Vec2[int32]{4, 1}) {
		t.Errorf("TextureSize = %v", got)
	}
	var none Texture2D
	if Sample(none, Sampler{}, Vec2[float32]{}) != (Vec4[float32]{}) || TextureSize(none, 0) != (Vec2[int32]{}) || Load(none, Vec2[int32]{}, 0) != (Vec4[float32]{}) {
		t.Errorf("reading the zero Texture2D is not zero")
	}
}

func TestParseTextureKernel(t *testing.T) {
	var desc string
	for _, kv := range [][2]string{
		{"name", "k"}, {"stage", "kernel"}, {"textures", "1"}, {"args", "b0,16;t1,0;t2,1;m3,0"},
	} {
		desc += kv[0] + " " + strconv.Itoa(len(kv[1])) + " " + kv[1] + "\n"
	}
	p, err := parseProgram(desc)
	if err != nil {
		t.Fatal(err)
	}
	want := []argLayout{
		{buffer: true, binding: 0, elemSize: 16},
		{kind: 't', binding: 1, slot: 0},
		{kind: 't', binding: 2, slot: 1},
		{kind: 'm', binding: 3, slot: 0},
	}
	if !p.textures || !reflect.DeepEqual(p.args, want) {
		t.Errorf("got textures %v, args %+v", p.textures, p.args)
	}
}
