// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"reflect"
	"strconv"
	"testing"
)

// Kernels themselves are tested in cmd/compile/internal/fgogpu, which
// builds and runs programs with GPU functions.

func TestParseProgram(t *testing.T) {
	var desc string
	for _, kv := range [][2]string{
		{"name", "saxpy"}, {"stage", "kernel"}, {"entry", "fgo_saxpy"}, {"workgroup", "256,1,1"},
		{"params", "16,3"}, {"args", "b0,4;u0/12/4;b1,4;b2,4"}, {"msl", "a\nb c\n"},
	} {
		desc += kv[0] + " " + strconv.Itoa(len(kv[1])) + " " + kv[1] + "\n"
	}
	p, err := parseProgram(desc)
	if err != nil {
		t.Fatal(err)
	}
	if p.name != "saxpy" || p.stage != "kernel" || p.entry != "fgo_saxpy" {
		t.Errorf("got %q %q %q", p.name, p.stage, p.entry)
	}
	if p.workgroup != [3]uint32{256, 1, 1} || p.params != 16 || p.paramsAt != 3 {
		t.Errorf("got workgroup %v, params %d at %d", p.workgroup, p.params, p.paramsAt)
	}
	want := []argLayout{
		{buffer: true, binding: 0, elemSize: 4},
		{segs: [][3]int{{0, 12, 4}}},
		{buffer: true, binding: 1, elemSize: 4},
		{buffer: true, binding: 2, elemSize: 4},
	}
	if !reflect.DeepEqual(p.args, want) {
		t.Errorf("args = %+v, want %+v", p.args, want)
	}
	if p.fields["msl"] != "a\nb c\n" {
		t.Errorf("msl = %q", p.fields["msl"])
	}
	for _, bad := range []string{"name", "name 5", "name 9 abc"} {
		if _, err := parseProgram(bad); err == nil {
			t.Errorf("parseProgram(%q) succeeded", bad)
		}
	}
}

func TestNotGPU(t *testing.T) {
	if _, err := Source(func() {}, MSL); err == nil {
		t.Errorf("Source of a plain function succeeded")
	}
	if err := Launch0(CPU(), Threads(1), func() {}); err == nil {
		t.Errorf("Launch0 of a plain function succeeded")
	}
}

func TestParseShaderArgs(t *testing.T) {
	desc := ""
	for _, kv := range [][2]string{
		{"name", "frag"}, {"stage", "fragment"}, {"entry", "fgo_frag"},
		{"args", "v;a2,u,3;c1,32,0/0/8,8/16/4;b0,16;t0;m1"},
		{"bind", ";;1;0;2;3"},
	} {
		desc += kv[0] + " " + strconv.Itoa(len(kv[1])) + " " + kv[1] + "\n"
	}
	p, err := parseProgram(desc)
	if err != nil {
		t.Fatal(err)
	}
	want := []argLayout{
		{kind: 'v'},
		{kind: 'a', location: 2, scalar: 'u', comps: 3},
		{kind: 'c', binding: 1, size: 32, segs: [][3]int{{0, 0, 8}, {8, 16, 4}}, bind: 1},
		{kind: 'b', buffer: true, binding: 0, elemSize: 16},
		{kind: 't', binding: 0, bind: 2},
		{kind: 'm', binding: 1, bind: 3},
	}
	if !reflect.DeepEqual(p.args, want) {
		t.Errorf("args = %+v, want %+v", p.args, want)
	}
}

func TestTargetAndTexture(t *testing.T) {
	tg := NewTarget(2, 1)
	tg.Fill(Vec4[float32]{1, 0.5, -1, 2})
	if want := []byte{255, 128, 0, 255, 255, 128, 0, 255}; !reflect.DeepEqual(tg.Pix, want) {
		t.Errorf("Pix = %v, want %v", tg.Pix, want)
	}
	if _, err := NewTexture2D(2, 2, make([]byte, 15)); err == nil {
		t.Errorf("NewTexture2D with too few texels succeeded")
	}
	if _, err := NewTexture2D(0, 1, nil); err == nil {
		t.Errorf("NewTexture2D(0, 1) succeeded")
	}
	tex, err := NewTexture2D(1, 2, make([]byte, 8))
	if w, h := tex.Size(); err != nil || w != 1 || h != 2 {
		t.Errorf("NewTexture2D(1, 2) = %d×%d, %v", w, h, err)
	}
	if w, h := (Texture2D{}).Size(); w != 0 || h != 0 {
		t.Errorf("zero Texture2D is %d×%d", w, h)
	}
	if err := (&Pipeline{}).Draw(CPU(), tg, 3, Args{}, Args{}); err == nil || err.Error() != "gpu: cpu cannot run shaders" {
		t.Errorf("Draw on the CPU device: %v", err)
	}
	if a := VertexArgs(func() {}); a.err == nil {
		t.Errorf("VertexArgs of a plain function succeeded")
	}
}

// TestBlendModes checks each blend mode's equations against the formulas
// its documentation gives, and that Draw rejects an unknown mode.
func TestBlendModes(t *testing.T) {
	factor := func(f blendFactor, srcA float64) float64 {
		switch f {
		case blendOne:
			return 1
		case blendSrcAlpha:
			return srcA
		case blendOneMinusSrcAlpha:
			return 1 - srcA
		}
		return 0
	}
	src, dst := [4]float64{0.4, 0.2, 0.1, 0.25}, [4]float64{0.1, 0.3, 0.6, 0.5}
	for _, tt := range []struct {
		mode BlendMode
		want [4]float64
	}{
		{BlendNone, src},
		{BlendAlpha, [4]float64{0.4*0.25 + 0.1*0.75, 0.2*0.25 + 0.3*0.75, 0.1*0.25 + 0.6*0.75, 0.25 + 0.5*0.75}},
		{BlendPremultiplied, [4]float64{0.4 + 0.1*0.75, 0.2 + 0.3*0.75, 0.1 + 0.6*0.75, 0.25 + 0.5*0.75}},
		{BlendAdd, [4]float64{0.5, 0.5, 0.7, 0.75}},
	} {
		if !tt.mode.valid() {
			t.Errorf("mode %d is not valid", tt.mode)
		}
		bs := tt.mode.state()
		if bs.enabled != (tt.mode != BlendNone) {
			t.Errorf("mode %d: enabled = %v", tt.mode, bs.enabled)
		}
		got := src
		if bs.enabled {
			for c := range 4 {
				sf, df := factor(bs.srcColor, src[3]), factor(bs.dstColor, src[3])
				if c == 3 {
					sf, df = factor(bs.srcAlpha, src[3]), factor(bs.dstAlpha, src[3])
				}
				got[c] = src[c]*sf + dst[c]*df
			}
		}
		for c := range 4 {
			if d := got[c] - tt.want[c]; d < -1e-9 || d > 1e-9 {
				t.Errorf("mode %d: blended %v, want %v", tt.mode, got, tt.want)
				break
			}
		}
	}
	drew := false
	dev := &Device{name: "fake", draw: func(*drawCall) error { drew = true; return nil }}
	for _, b := range []BlendMode{-1, BlendAdd + 1} {
		p := &Pipeline{Blend: b}
		err := p.Draw(dev, NewTarget(1, 1), 3, Args{}, Args{})
		if want := "gpu: unknown blend mode " + strconv.Itoa(int(b)); err == nil || err.Error() != want {
			t.Errorf("Draw with blend mode %d: %v, want %s", b, err, want)
		}
	}
	if drew {
		t.Errorf("Draw with an unknown blend mode drew")
	}
}
