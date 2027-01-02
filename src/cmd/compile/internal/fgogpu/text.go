// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"fmt"
	"go/constant"
	"sort"
	"strconv"
	"strings"

	"cmd/compile/internal/syntax"
)

// The text backends (MSL, GLSL, WGSL, OpenCL C) share this emitter; lang selects
// each language's spelling.

type lang int

const (
	langMSL lang = iota
	langGLSL
	langWGSL
	langCL     // OpenCL C; see OpenCL
	langGLSLES // GLSL ES 3.00; see GLSLES
)

// MSL returns f as Metal Shading Language source.
func MSL(f *Func) string { return newText(langMSL, f).emit() }

// GLSL returns f as GLSL 4.50 source for OpenGL. Its entry point is
// main. Fragment shader resources are bound from 8 up, so they do not
// collide with the vertex shader's; Sampler parameters are not declared
// (OpenGL binds samplers to texture units), and Sample reads the
// texture with whatever sampler is bound to its unit.
// The vertex shader converts the position's z from the [0, w] range GPU
// functions return to OpenGL's [-w, w].
func GLSL(f *Func) string { return newText(langGLSL, f).emit() }

// GLSLES returns f as GLSL ES 3.00 source for WebGL 2 and OpenGL ES 3.0,
// or an error for what that language cannot express: a kernel (it has no
// compute shaders) or a shader with a Buffer parameter (it has no storage
// buffers). Its entry point is main.
//
// GLSL ES 3.00 has no binding qualifiers, so the host finds each resource
// by name. With S the stage prefix, fgo_vs for a vertex shader and fgo_fs
// for a fragment shader, and N the resource's binding (the index of the
// parameter among the shader's uniform struct, texture and sampler
// parameters, as in the other backends):
//
//   - a uniform struct is the std140 uniform block S_uniformN, whose one
//     member, data, holds the struct;
//   - a texture is the uniform S_texN: a sampler2D for a Texture2D, and
//     a sampler2DArray, samplerCube, sampler3D, or, for a DepthTexture2D,
//     a sampler2D or a sampler2DShadow when the shader compares its
//     depths, as in GLSL; Sampler and ComparisonSampler parameters are
//     not declared, as in GLSL, and the texture is read with whatever
//     sampler state is bound to its unit;
//   - vertex attribute N is fgo_attrN, at layout(location = N);
//   - varying field N is fgo_varyN in both stages, which match by name;
//     integer varyings and gpu:"flat" ones are flat;
//   - the fragment color is fgo_color, at layout(location = 0), or, for a
//     fragment shader that returns a struct, color N is fgo_colorN at
//     layout(location = N) and the depth is gl_FragDepth.
//
// Nested arrays are flattened, since GLSL ES 3.00 has no arrays of
// arrays; see flatArray.
//
// The stage prefix keeps the vertex and fragment shaders' uniforms apart,
// since a program's stages share one namespace for them. The vertex
// shader converts the position's z from the [0, w] range GPU functions
// return to OpenGL's [-w, w].
func GLSLES(f *Func) (string, error) {
	if f.Stage == Kernel {
		return "", fmt.Errorf("%s is a kernel; GLSL ES 3.00 has no compute shaders", f.GoName)
	}
	for _, r := range f.Resources {
		if r.Kind == RBuffer {
			return "", fmt.Errorf("%s is a %s shader with a gpu.Buffer parameter; GLSL ES 3.00 has no storage buffers", f.GoName, f.Stage)
		}
		if r.Kind == RUniform && r.Large {
			return "", fmt.Errorf("%s is a %s shader with a uniform struct larger than %d bytes, which is a storage buffer; GLSL ES 3.00 has no storage buffers", f.GoName, f.Stage, maxUniformBlock)
		}
	}
	return newText(langGLSLES, f).emit(), nil
}

// isGLSL reports whether t emits GLSL or GLSL ES.
func (t *text) isGLSL() bool { return t.lang == langGLSL || t.lang == langGLSLES }

// stagePrefix returns the prefix of the GLSL ES names of the entry
// point's resources; see GLSLES.
func (t *text) stagePrefix() string {
	if t.f.Stage == Fragment {
		return "fgo_fs"
	}
	return "fgo_vs"
}

// texName returns the name of the texture parameter v.
func (t *text) texName(v *Var) string {
	if t.lang == langGLSLES {
		return fmt.Sprintf("%s_tex%d", t.stagePrefix(), v.Res.Slot)
	}
	return resName(v)
}

// WGSL returns f as WGSL source for WebGPU.
func WGSL(f *Func) string { return newText(langWGSL, f).emit() }

type text struct {
	lang   lang
	f      *Func // the entry point
	cur    *Func // the function being emitted
	b      strings.Builder
	indent int
	atomic map[*Var]bool // WGSL: buffers used atomically
	math   []*Intrinsic  // one call of each math helper function f uses; see mathHelper
	tmp    int

	// MSL: the fragment shader can discard and write buffers. Metal may
	// run the code after discard_fragment and let its writes through, so
	// the shader tracks whether it discarded in fgo_discarded, which it
	// passes to every helper, and skips buffer writes after a discard,
	// as WebGPU requires of its backends.
	guard bool

	// MSL and OpenCL C: the entry point resources each helper uses, directly or
	// through its callees, which it takes as extra parameters because
	// MSL resources are entry point arguments rather than globals.
	helperRes map[*Func]*helperRes
}

// helperRes is what a helper needs from its entry point's arguments.
type helperRes struct {
	bufs   []*Var // buffer, texture and sampler parameters, by binding
	params bool   // the params block (for buffer lengths)
}

func newText(l lang, f *Func) *text {
	t := &text{lang: l, f: f, atomic: map[*Var]bool{}, helperRes: map[*Func]*helperRes{}}
	math := map[string]bool{}
	for _, g := range append(append([]*Func(nil), f.Helpers...), f) {
		walkFunc(g, func(e Expr) {
			in, ok := e.(*Intrinsic)
			if !ok {
				return
			}
			if in.Name == "AtomicAdd" {
				t.atomic[in.Args[0].(*Ref).V] = true
			}
			if name := t.mathHelper(in); name != "" && !math[name] {
				math[name] = true
				t.math = append(t.math, in)
			}
		})
	}
	sort.Slice(t.math, func(i, j int) bool { return t.mathHelper(t.math[i]) < t.mathHelper(t.math[j]) })
	if l == langMSL && f.Stage == Fragment {
		discards, stores := false, false
		for _, g := range append(append([]*Func(nil), f.Helpers...), f) {
			walkFunc(g, func(e Expr) {
				if in, ok := e.(*Intrinsic); ok && in.Name == "Discard" {
					discards = true
				}
			})
			walkStmts(g.Body, func(s Stmt) {
				if a, ok := s.(*Assign); ok && storesBuffer(a) {
					stores = true
				}
			})
		}
		t.guard = discards && stores
	}
	// Helpers come callees first, so each callee's set is complete
	// before its callers use it.
	for _, h := range f.Helpers {
		hr := &helperRes{}
		seen := map[*Var]bool{}
		add := func(v *Var) {
			if !seen[v] {
				seen[v] = true
				hr.bufs = append(hr.bufs, v)
			}
		}
		walkFunc(h, func(e Expr) {
			switch e := e.(type) {
			case *Ref:
				if r := e.V.Res; r != nil && (r.Kind == RBuffer || r.Kind == RTexture || r.Kind == RSampler) {
					add(e.V)
				}
			case *Len:
				add(e.Buf)
				hr.params = true
			case *Call:
				if cr := t.helperRes[e.Fn]; cr != nil {
					for _, v := range cr.bufs {
						add(v)
					}
					hr.params = hr.params || cr.params
				}
			}
		})
		sort.Slice(hr.bufs, func(i, j int) bool { return hr.bufs[i].Res.Slot < hr.bufs[j].Res.Slot })
		t.helperRes[h] = hr
	}
	return t
}

// resArgs returns the MSL or OpenCL C parameters (decl) or arguments
// (!decl) that pass the entry point resources helper g uses. Those
// languages bind resources as entry point arguments, not globals.
func (t *text) resArgs(g *Func, decl bool) []string {
	hr := t.helperRes[g]
	if (t.lang != langMSL && t.lang != langCL) || hr == nil {
		return nil
	}
	buf, params := "device %s* %s", "constant %s& fgo_params"
	samp := "sampler "
	if t.lang == langCL {
		buf, params = "__global %s* %s", "__global const %s* fgo_params"
		samp = "sampler_t "
	}
	var out []string
	for _, v := range hr.bufs {
		if decl {
			switch v.Res.Kind {
			case RTexture:
				if t.lang == langCL {
					// Kernels take only Texture2D.
					out = append(out, "read_only image2d_t "+resName(v))
				} else {
					out = append(out, mslTextureTypes[v.Type.Dim()]+" "+resName(v))
				}
			case RSampler:
				out = append(out, samp+resName(v))
			default:
				out = append(out, fmt.Sprintf(buf, t.typ(v.Res.Type), resName(v)))
			}
		} else {
			out = append(out, resName(v))
		}
	}
	if hr.params {
		if decl {
			out = append(out, fmt.Sprintf(params, t.f.Params_.Type.Name))
		} else {
			out = append(out, "fgo_params")
		}
	}
	if t.guard {
		if decl {
			out = append(out, "thread bool& fgo_discarded")
		} else {
			out = append(out, "fgo_discarded")
		}
	}
	return out
}

// storesBuffer reports whether a stores to a buffer parameter.
func storesBuffer(a *Assign) bool {
	x := a.LHS
	for {
		switch e := x.(type) {
		case *FieldOf:
			x = e.X
			continue
		case *Index:
			x = e.X
			continue
		case *Ref:
			return e.V.Res != nil && e.V.Res.Kind == RBuffer
		}
		return false
	}
}

func (t *text) line(format string, args ...any) {
	t.b.WriteString(strings.Repeat("    ", t.indent))
	fmt.Fprintf(&t.b, format, args...)
	t.b.WriteByte('\n')
}

func (t *text) glslBinding(r *Resource) int { return glslBinding(t.f, r) }

// Types.

func (t *text) scalarName(k Kind) string {
	switch t.lang {
	case langWGSL:
		return [...]string{KBool: "bool", KInt: "i32", KUint: "u32", KFloat: "f32"}[k]
	}
	return [...]string{KBool: "bool", KInt: "int", KUint: "uint", KFloat: "float"}[k]
}

func (t *text) typ(ty *Type) string {
	switch ty.Kind {
	case KBool, KInt, KUint, KFloat:
		return t.scalarName(ty.Kind)
	case KVec:
		switch t.lang {
		case langMSL, langCL:
			return t.scalarName(ty.Elem.Kind) + strconv.Itoa(ty.N)
		case langGLSL, langGLSLES:
			return map[Kind]string{KFloat: "", KInt: "i", KUint: "u", KBool: "b"}[ty.Elem.Kind] + "vec" + strconv.Itoa(ty.N)
		}
		return fmt.Sprintf("vec%d<%s>", ty.N, t.scalarName(ty.Elem.Kind))
	case KMat:
		switch t.lang {
		case langMSL:
			return fmt.Sprintf("float%[1]dx%[1]d", ty.N)
		case langCL:
			return matNames(ty.N)[0]
		case langGLSL, langGLSLES:
			return fmt.Sprintf("mat%d", ty.N)
		}
		return fmt.Sprintf("mat%[1]dx%[1]d<f32>", ty.N)
	case KArray:
		if t.lang == langCL {
			return t.clArrayName(ty)
		}
		if t.flatArray(ty) {
			n, leaf := arrayLeaves(ty)
			return fmt.Sprintf("%s[%d]", t.typ(leaf), n) // see flatArray
		}
		if t.isGLSL() {
			// The outermost dimension comes first: [2][3]T is T[2][3].
			dims := ""
			for ty.Kind == KArray {
				dims += fmt.Sprintf("[%d]", ty.N)
				ty = ty.Elem
			}
			return t.typ(ty) + dims
		}
		return fmt.Sprintf("array<%s, %d>", t.typ(ty.Elem), ty.N)
	case KStruct:
		return ty.Name
	}
	return "?"
}

// mslLayout returns the size and alignment of ty in an MSL struct whose
// three-component vectors are packed.
func mslLayout(ty *Type) (size, align int) {
	switch ty.Kind {
	case KBool:
		return 1, 1
	case KVec:
		if ty.N == 3 {
			return 12, 4
		}
	case KArray:
		s, a := mslLayout(ty.Elem)
		return ty.N * roundUp(s, a), a
	case KStruct:
		size, _ := layout(ty) // every MSL struct is padded to its std430 size
		_, a := layout(ty)
		return size, a
	}
	return layout(ty)
}

// Declarations.

func (t *text) structs() {
	for _, st := range t.f.Structs {
		switch t.lang {
		case langMSL:
			t.line("struct %s {", st.Name)
			t.indent++
			off := 0
			pad := 0
			for i, f := range st.Fields {
				want := fieldOffsets(st)[i]
				s, a := mslLayout(f.Type)
				off = roundUp(off, a)
				if off < want {
					t.line("char fgo_pad%d[%d];", pad, want-off)
					pad++
					off = want
				}
				ty := t.typ(f.Type)
				if f.Type.Kind == KVec && f.Type.N == 3 {
					ty = "packed_" + ty
				}
				t.line("%s %s;", ty, f.Name)
				off += s
			}
			if size, _ := layout(st); off < size {
				t.line("char fgo_pad%d[%d];", pad, size-off)
			}
			t.indent--
			t.line("};")
			// A constructor, since padding defeats aggregate initialization.
			var params, sets []string
			for i, f := range st.Fields {
				params = append(params, fmt.Sprintf("%s a%d", t.typ(f.Type), i))
				sets = append(sets, fmt.Sprintf("s.%s = a%d;", f.Name, i))
			}
			t.line("static inline %s %s_make(%s) { %s s = {}; %s return s; }", st.Name, st.Name, strings.Join(params, ", "), st.Name, strings.Join(sets, " "))
		case langGLSL, langGLSLES:
			t.line("struct %s {", st.Name)
			t.indent++
			for _, f := range st.Fields {
				t.line("%s %s;", t.typ(f.Type), f.Name)
			}
			t.indent--
			t.line("};")
		case langWGSL:
			t.line("struct %s {", st.Name)
			t.indent++
			for _, f := range st.Fields {
				t.line("%s: %s,", f.Name, t.typ(f.Type))
			}
			t.indent--
			t.line("};")
		}
		t.line("")
	}
}

// uniformType returns the name of the type a uniform buffer holding a
// ty is declared with: in WGSL and MSL, the std140 form of a struct.
func (t *text) uniformType(ty *Type) string {
	if n, ok := t.f.UNames[ty]; ok && n.Struct != "" {
		return n.Struct
	}
	return t.typ(ty)
}

// uniformStructs declares, in WGSL and MSL, the std140 forms of the
// structs the entry point's uniform buffers hold, the wrappers that
// give array elements their 16-byte stride, and the functions that
// convert a std140 struct to the plain one. GLSL and SPIR-V lay out the
// plain types themselves.
func (t *text) uniformStructs() {
	if t.lang != langWGSL && t.lang != langMSL || len(t.f.UNames) == 0 {
		return
	}
	// Wrappers first, then structs in dependency order.
	var wraps []*Type
	for ty, n := range t.f.UNames {
		if n.Wrap != "" {
			wraps = append(wraps, ty)
		}
	}
	sort.Slice(wraps, func(i, j int) bool { return t.f.UNames[wraps[i]].Wrap < t.f.UNames[wraps[j]].Wrap })
	for _, ty := range wraps {
		name := t.f.UNames[ty].Wrap
		if t.lang == langWGSL {
			t.line("struct %s {", name)
			t.line("    @size(16) v: %s,", t.typ(ty))
			t.line("};")
		} else {
			size, _ := layout(ty)
			t.line("struct %s {", name)
			t.line("    %s v;", t.typ(ty))
			t.line("    char fgo_pad[%d];", 16-size)
			t.line("};")
		}
		t.line("")
	}
	for _, st := range t.f.Structs {
		n, ok := t.f.UNames[st]
		if !ok || n.Struct == "" {
			continue
		}
		offs := fieldOffsetsOf(st, Std140)
		t.line("struct %s {", n.Struct)
		t.indent++
		switch t.lang {
		case langWGSL:
			for i, fl := range st.Fields {
				_, a := layoutOf(fl.Type, Std140)
				if i == 0 {
					// A std140 struct is aligned to 16 bytes, which
					// also rounds its size up to a multiple of 16.
					a = 16
				}
				t.line("@align(%d) %s: %s,", a, fl.Name, t.uniformField(fl.Type))
			}
		case langMSL:
			off, pad := 0, 0
			for i, fl := range st.Fields {
				s, _ := layoutOf(fl.Type, Std140)
				if fl.Type.Kind == KVec && fl.Type.N == 3 {
					s = 12
				}
				off = roundUp(off, t.mslUniformAlign(fl.Type))
				if off < offs[i] {
					t.line("char fgo_pad%d[%d];", pad, offs[i]-off)
					pad++
					off = offs[i]
				}
				t.line("%s;", t.mslUniformDecl(fl.Type, fl.Name))
				off += s
			}
			if size, _ := layoutOf(st, Std140); off < size {
				t.line("char fgo_pad%d[%d];", pad, size-off)
			}
		}
		t.indent--
		t.line("};")
		t.line("")
		// The conversion to the plain struct.
		if t.lang == langWGSL {
			t.line("fn %s(u: %s) -> %s {", n.Load, n.Struct, st.Name)
		} else {
			t.line("static inline %s %s(constant %s& u) {", st.Name, n.Load, n.Struct)
		}
		t.indent++
		if t.lang == langWGSL {
			t.line("var r: %s;", st.Name)
		} else {
			t.line("%s r = {};", st.Name)
		}
		for _, fl := range st.Fields {
			t.uniformCopy("r."+fl.Name, "u."+fl.Name, fl.Type, 0)
		}
		t.line("return r;")
		t.indent--
		t.line("}")
		t.line("")
	}
}

// uniformField returns the WGSL type of a field of type ty in a std140
// struct.
func (t *text) uniformField(ty *Type) string {
	switch ty.Kind {
	case KStruct:
		return t.f.UNames[ty].Struct
	case KArray:
		elem := t.uniformField(ty.Elem)
		if n := t.f.UNames[ty.Elem]; n.Wrap != "" {
			elem = n.Wrap
		}
		return fmt.Sprintf("array<%s, %d>", elem, ty.N)
	case KMat:
		if n := t.f.UNames[ty.Elem]; n.Wrap != "" && matStride(ty, Std430) < 16 {
			return fmt.Sprintf("array<%s, %d>", n.Wrap, ty.N)
		}
	}
	return t.typ(ty)
}

// mslUniformDecl declares the field name of type ty in an MSL std140
// struct. Arrays are C arrays, whose elements a constant reference
// can index.
func (t *text) mslUniformDecl(ty *Type, name string) string {
	dims := ""
	for ty.Kind == KArray {
		dims += fmt.Sprintf("[%d]", ty.N)
		if n := t.f.UNames[ty.Elem]; n.Wrap != "" {
			return n.Wrap + " " + name + dims
		}
		ty = ty.Elem
	}
	elem := t.typ(ty)
	switch {
	case ty.Kind == KMat && matStride(ty, Std430) < 16:
		elem = t.f.UNames[ty.Elem].Wrap
		dims += fmt.Sprintf("[%d]", ty.N)
	case ty.Kind == KStruct:
		elem = t.f.UNames[ty].Struct
	case ty.Kind == KVec && ty.N == 3:
		elem = "packed_" + elem
	}
	return elem + " " + name + dims
}

// mslUniformAlign returns the alignment MSL gives a field of type ty in
// a std140 struct (see mslUniformDecl).
func (t *text) mslUniformAlign(ty *Type) int {
	switch ty.Kind {
	case KArray:
		return t.mslUniformAlign(ty.Elem)
	case KStruct:
		a := 1
		for _, fl := range ty.Fields {
			a = max(a, t.mslUniformAlign(fl.Type))
		}
		return a
	}
	_, a := mslLayout(ty)
	return a
}

// uniformCopy stores src, a value of ty's std140 form, in dst, of type
// ty.
func (t *text) uniformCopy(dst, src string, ty *Type, depth int) {
	switch ty.Kind {
	case KMat:
		if matStride(ty, Std430) >= 16 {
			t.line("%s = %s;", dst, src)
			break
		}
		var cols []string
		for i := range ty.N {
			cols = append(cols, fmt.Sprintf("%s[%d].v", src, i))
		}
		t.line("%s = %s(%s);", dst, t.typ(ty), strings.Join(cols, ", "))
	case KStruct:
		t.line("%s = %s(%s);", dst, t.f.UNames[ty].Load, src)
	case KArray:
		i := fmt.Sprintf("i%d", depth)
		if t.lang == langWGSL {
			t.line("for (var %s = 0; %s < %d; %s++) {", i, i, ty.N, i)
		} else {
			t.line("for (int %s = 0; %s < %d; %s++) {", i, i, ty.N, i)
		}
		t.indent++
		s := src + "[" + i + "]"
		if t.f.UNames[ty.Elem].Wrap != "" {
			s += ".v"
		}
		t.uniformCopy(dst+"["+i+"]", s, ty.Elem, depth+1)
		t.indent--
		t.line("}")
	default:
		t.line("%s = %s;", dst, src)
	}
}

// The texture types of each TexDim in WGSL and MSL.
var (
	wgslTextureTypes = [...]string{Tex2D: "texture_2d<f32>", Tex2DArray: "texture_2d_array<f32>", TexCube: "texture_cube<f32>", Tex3D: "texture_3d<f32>", TexDepth2D: "texture_depth_2d"}
	mslTextureTypes  = [...]string{Tex2D: "texture2d<float>", Tex2DArray: "texture2d_array<float>", TexCube: "texturecube<float>", Tex3D: "texture3d<float>", TexDepth2D: "depth2d<float>"}
)

// glslSamplerTypes returns the GLSL type of the texture r.
func glslSamplerTypes(r *Resource) string {
	switch r.Var.Type.Dim() {
	case Tex2DArray:
		return "sampler2DArray"
	case TexCube:
		return "samplerCube"
	case Tex3D:
		return "sampler3D"
	case TexDepth2D:
		if r.Compare {
			return "sampler2DShadow"
		}
	}
	return "sampler2D"
}

func resName(v *Var) string { return "r" + strings.TrimPrefix(v.Name, "v") }

func (t *text) globals() {
	f := t.f
	switch t.lang {
	case langGLSL:
		for _, r := range f.Resources {
			switch r.Kind {
			case RBuffer:
				t.line("layout(std430, binding = %d) buffer fgo_buf%d { %s data[]; } %s;", t.glslBinding(r), r.Slot, t.typ(r.Type), resName(r.Var))
			case RUniform:
				if r.Large {
					t.line("layout(std430, binding = %d) readonly buffer fgo_uniform%d { %s data; } %s;", t.glslBinding(r), r.Slot, t.typ(r.Type), resName(r.Var))
				} else {
					t.line("layout(std140, binding = %d) uniform fgo_uniform%d { %s data; } %s;", t.glslBinding(r), r.Slot, t.typ(r.Type), resName(r.Var))
				}
			case RTexture:
				t.line("layout(binding = %d) uniform %s %s;", t.glslBinding(r), glslSamplerTypes(r), resName(r.Var))
			}
		}
		if p := f.Params_; p != nil {
			t.line("layout(std430, binding = %d) readonly buffer fgo_params_block {", t.glslBinding(p))
			for _, fl := range p.Type.Fields {
				t.line("    %s %s;", t.typ(fl.Type), fl.Name)
			}
			t.line("} fgo_params;")
		}
		for _, in := range f.Inputs {
			if in.Kind == InAttribute {
				t.line("layout(location = %d) in %s fgo_attr%d;", in.Location, t.typ(in.Var.Type), in.Location)
			}
		}
		if f.Varying != nil {
			dir := "out"
			if f.Stage == Fragment {
				dir = "in"
			}
			for i, fl := range f.Varying.Fields {
				t.line("layout(location = %d) %s%s %s fgo_vary%d;", i, t.flat(f, i), dir, t.typ(fl.Type), i)
			}
		}
		t.colorOutputs()
		for _, v := range f.Shared {
			t.line("shared %s %s;", t.typ(v.Type), v.Name)
		}
	case langGLSLES:
		for _, r := range f.Resources {
			switch r.Kind {
			case RUniform:
				t.line("layout(std140) uniform %s_uniform%d { %s data; } %s;", t.stagePrefix(), r.Slot, t.typ(r.Type), resName(r.Var))
			case RTexture:
				t.line("uniform %s %s;", glslSamplerTypes(r), t.texName(r.Var))
			}
		}
		for _, in := range f.Inputs {
			if in.Kind == InAttribute {
				t.line("layout(location = %d) in %s fgo_attr%d;", in.Location, t.typ(in.Var.Type), in.Location)
			}
		}
		if f.Varying != nil {
			dir := "out"
			if f.Stage == Fragment {
				dir = "in"
			}
			for i, fl := range f.Varying.Fields {
				t.line("%s%s %s fgo_vary%d;", t.flat(f, i), dir, t.typ(fl.Type), i)
			}
		}
		t.colorOutputs()
	case langWGSL:
		for _, r := range f.Resources {
			g := r.Group
			switch r.Kind {
			case RBuffer:
				elem := t.typ(r.Type)
				if t.atomic[r.Var] {
					elem = "atomic<" + elem + ">"
				}
				access := "read_write"
				if f.Stage == Vertex {
					access = "read" // WebGPU's only access mode for vertex shaders; see checkVertexStores
				}
				t.line("@group(%d) @binding(%d) var<storage, %s> %s: array<%s>;", g, r.Binding, access, resName(r.Var), elem)
			case RUniform:
				if r.Large {
					t.line("@group(%d) @binding(%d) var<storage, read> %s: %s;", g, r.Binding, resName(r.Var), t.typ(r.Type))
				} else {
					t.line("@group(%d) @binding(%d) var<uniform> %s: %s;", g, r.Binding, resName(r.Var), t.uniformType(r.Type))
				}
			case RTexture:
				t.line("@group(%d) @binding(%d) var %s: %s;", g, r.Binding, resName(r.Var), wgslTextureTypes[r.Var.Type.Dim()])
			case RSampler:
				samp := "sampler"
				if r.Var.Type.N == 1 {
					samp = "sampler_comparison"
				}
				t.line("@group(%d) @binding(%d) var %s: %s;", g, r.Binding, resName(r.Var), samp)
			}
		}
		if p := f.Params_; p != nil {
			t.line("@group(%d) @binding(%d) var<storage, read> fgo_params: %s;", p.Group, p.Binding, p.Type.Name)
		}
		for _, v := range f.Shared {
			t.line("var<workgroup> %s: %s;", v.Name, t.typ(v.Type))
		}
		if f.Stage == Vertex || f.Stage == Fragment {
			name := "fgo_vout"
			if f.Stage == Fragment {
				name = "fgo_fin"
			}
			t.line("struct %s {", name)
			t.line("    @builtin(position) position: vec4<f32>,")
			if f.Varying != nil {
				for i, fl := range f.Varying.Fields {
					t.line("    @location(%d) %svary%d: %s,", i, t.flat(f, i), i, t.typ(fl.Type))
				}
			}
			t.line("};")
			t.outputStruct(f)
		}
	case langMSL:
		if f.Stage == Vertex || f.Stage == Fragment {
			if f.Stage == Vertex {
				var attrs []*Input
				for _, in := range f.Inputs {
					if in.Kind == InAttribute {
						attrs = append(attrs, in)
					}
				}
				if len(attrs) > 0 {
					t.line("struct fgo_vin {")
					for _, in := range attrs {
						t.line("    %s attr%d [[attribute(%d)]];", t.typ(in.Var.Type), in.Location, in.Location)
					}
					t.line("};")
				}
			}
			name := "fgo_vout"
			if f.Stage == Fragment {
				name = "fgo_fin"
			}
			t.line("struct %s {", name)
			t.line("    float4 position [[position]];")
			if f.Varying != nil {
				for i, fl := range f.Varying.Fields {
					t.line("    %s vary%d [[user(locn%d)%s]];", t.typ(fl.Type), i, i, t.flat(f, i))
				}
			}
			t.line("};")
			t.outputStruct(f)
		}
	}
	t.line("")
}

func (t *text) emit() string {
	f := t.f
	switch t.lang {
	case langMSL:
		t.line("#include <metal_stdlib>")
		t.line("using namespace metal;")
		t.line("")
	case langGLSL:
		t.line("#version 450")
		if f.Stage == Kernel {
			t.line("layout(local_size_x = %d, local_size_y = %d, local_size_z = %d) in;", f.Workgroup[0], f.Workgroup[1], f.Workgroup[2])
		}
		t.line("")
	case langGLSLES:
		t.line("#version 300 es")
		t.line("precision highp float;")
		t.line("precision highp int;")
		// Only sampler2D and samplerCube have default precisions; the
		// other sampler types need one to be declared at all.
		for _, st := range []string{"sampler2D", "sampler2DArray", "samplerCube", "sampler3D", "sampler2DShadow"} {
			t.line("precision highp %s;", st)
		}
		t.line("")
	case langCL:
		t.line("// OpenCL C 1.2")
		t.line("")
	}
	if t.lang == langCL {
		t.clDecls()
	} else {
		t.structs()
		t.uniformStructs()
		t.globals()
		if !t.isGLSL() {
			t.matDecls()
		}
	}
	t.mathHelpers()
	t.intOps()
	for _, h := range f.Helpers {
		t.function(h)
	}
	t.function(f)
	return t.b.String()
}

func (t *text) function(g *Func) {
	t.cur = g
	var params []string
	switch {
	case !g.Entry:
		for _, p := range g.Params {
			switch t.lang {
			case langWGSL:
				params = append(params, fmt.Sprintf("p%s: %s", p.Name, t.typ(p.Type)))
			default:
				params = append(params, fmt.Sprintf("%s %s", t.typ(p.Type), p.Name))
			}
		}
		params = append(params, t.resArgs(g, true)...)
		switch t.lang {
		case langWGSL:
			res := ""
			if g.Result != nil {
				res = " -> " + t.typ(g.Result)
			}
			t.line("fn %s(%s)%s {", g.Name, strings.Join(params, ", "), res)
		default:
			res := "void"
			if g.Result != nil {
				res = t.typ(g.Result)
			}
			t.line("%s %s(%s) {", res, g.Name, strings.Join(params, ", "))
		}
		t.indent++
		if t.lang == langWGSL {
			for _, p := range g.Params {
				t.line("var %s = p%s;", p.Name, p.Name)
			}
		}
	default:
		t.entryHeader(g)
		t.indent++
		if t.guard {
			t.line("bool fgo_discarded = false;")
		}
		switch t.lang {
		case langMSL, langCL:
			// MSL and OpenCL C declare workgroup memory in the kernel's
			// own scope.
			space := "threadgroup"
			if t.lang == langCL {
				space = "__local"
			}
			for _, v := range g.Shared {
				t.line("%s %s %s;", space, t.typ(v.Type), v.Name)
			}
		}
		t.prologue(g)
	}
	t.stmts(g.Body)
	t.indent--
	t.line("}")
	t.line("")
}

// mslSlots returns the Metal argument table index of each of f's
// resources: its buffer index for a buffer or uniform block, its texture
// index for a texture, and its sampler index for a sampler.
func mslSlots(f *Func) map[*Resource]int {
	slots := map[*Resource]int{}
	nbuf, ntex, nsamp := 0, 0, 0
	for _, r := range f.Resources {
		switch r.Kind {
		case RBuffer:
			slots[r] = r.Slot
			nbuf = max(nbuf, r.Slot+1)
		case RUniform:
			slots[r] = nbuf
			nbuf++
		case RTexture:
			slots[r] = ntex
			ntex++
		case RSampler:
			slots[r] = nsamp
			nsamp++
		}
	}
	return slots
}

func (t *text) entryHeader(f *Func) {
	switch t.lang {
	case langCL:
		t.clEntry(f)
	case langGLSL, langGLSLES:
		t.line("void main() {")
	case langMSL:
		var params []string
		slots := mslSlots(f)
		for _, r := range f.Resources {
			switch r.Kind {
			case RBuffer:
				params = append(params, fmt.Sprintf("device %s* %s [[buffer(%d)]]", t.typ(r.Type), resName(r.Var), slots[r]))
			case RUniform:
				params = append(params, fmt.Sprintf("constant %s& %s [[buffer(%d)]]", t.uniformType(r.Type), resName(r.Var), slots[r]))
			case RTexture:
				params = append(params, fmt.Sprintf("%s %s [[texture(%d)]]", mslTextureTypes[r.Var.Type.Dim()], resName(r.Var), slots[r]))
			case RSampler:
				params = append(params, fmt.Sprintf("sampler %s [[sampler(%d)]]", resName(r.Var), slots[r]))
			}
		}
		if p := f.Params_; p != nil {
			params = append(params, fmt.Sprintf("constant %s& fgo_params [[buffer(%d)]]", p.Type.Name, p.Binding))
		}
		switch f.Stage {
		case Kernel:
			for _, b := range [][3]string{
				{"GlobalInvocationID", "fgo_gid", "thread_position_in_grid"},
				{"LocalInvocationID", "fgo_lid", "thread_position_in_threadgroup"},
				{"WorkgroupID", "fgo_wid", "threadgroup_position_in_grid"},
			} {
				if f.Builtins[b[0]] {
					params = append(params, fmt.Sprintf("uint3 %s [[%s]]", b[1], b[2]))
				}
			}
			t.line("kernel void %s(%s) {", f.Name, strings.Join(params, ", "))
		case Vertex:
			for _, in := range f.Inputs {
				if in.Kind == InAttribute {
					params = append([]string{"fgo_vin fgo_in [[stage_in]]"}, params...)
					break
				}
			}
			if f.Builtins["VertexIndex"] {
				params = append(params, "uint fgo_vid [[vertex_id]]")
			}
			if f.Builtins["InstanceIndex"] {
				params = append(params, "uint fgo_iid [[instance_id]]")
			}
			t.line("vertex fgo_vout %s(%s) {", f.Name, strings.Join(params, ", "))
		case Fragment:
			params = append([]string{"fgo_fin fgo_in [[stage_in]]"}, params...)
			if f.Builtins["FrontFacing"] {
				params = append(params, "bool fgo_ff [[front_facing]]")
			}
			res := "float4"
			if f.Output != nil {
				res = "fgo_fout"
			}
			t.line("fragment %s %s(%s) {", res, f.Name, strings.Join(params, ", "))
		}
	case langWGSL:
		var params []string
		switch f.Stage {
		case Kernel:
			for _, b := range [][3]string{
				{"GlobalInvocationID", "fgo_gid", "global_invocation_id"},
				{"LocalInvocationID", "fgo_lid", "local_invocation_id"},
				{"WorkgroupID", "fgo_wid", "workgroup_id"},
			} {
				if f.Builtins[b[0]] {
					params = append(params, fmt.Sprintf("@builtin(%s) %s: vec3<u32>", b[2], b[1]))
				}
			}
			t.line("@compute @workgroup_size(%d, %d, %d)", f.Workgroup[0], f.Workgroup[1], f.Workgroup[2])
			t.line("fn %s(%s) {", f.Name, strings.Join(params, ", "))
		case Vertex:
			for _, in := range f.Inputs {
				if in.Kind == InAttribute {
					params = append(params, fmt.Sprintf("@location(%d) fgo_attr%d: %s", in.Location, in.Location, t.typ(in.Var.Type)))
				}
			}
			if f.Builtins["VertexIndex"] {
				params = append(params, "@builtin(vertex_index) fgo_vid: u32")
			}
			if f.Builtins["InstanceIndex"] {
				params = append(params, "@builtin(instance_index) fgo_iid: u32")
			}
			t.line("@vertex")
			t.line("fn %s(%s) -> fgo_vout {", f.Name, strings.Join(params, ", "))
		case Fragment:
			params = append(params, "fgo_in: fgo_fin")
			if f.Builtins["FrontFacing"] {
				params = append(params, "@builtin(front_facing) fgo_ff: bool")
			}
			res := "@location(0) vec4<f32>"
			if f.Output != nil {
				res = "fgo_fout"
			}
			t.line("@fragment")
			t.line("fn %s(%s) -> %s {", f.Name, strings.Join(params, ", "), res)
		}
	}
}

// prologue copies the entry point's value parameters into variables.
func (t *text) prologue(f *Func) {
	for _, in := range f.Inputs {
		var src string
		switch in.Kind {
		case InParam:
			fl := f.Params_.Type.Fields[in.Field]
			src = "fgo_params." + fl.Name
			if t.lang == langCL {
				src = "fgo_params->" + fl.Name
				if isVec3(fl.Type) {
					src = fmt.Sprintf("fgo_unpack_%s(%s)", t.typ(fl.Type), src)
				}
			}
		case InUniform:
			src = resName(in.Var)
			if t.isGLSL() {
				src += ".data"
			}
			if in.Res.Std140() && (t.lang == langWGSL || t.lang == langMSL) {
				src = fmt.Sprintf("%s(%s)", t.f.UNames[in.Var.Type].Load, src)
			}
		case InAttribute:
			src = fmt.Sprintf("fgo_attr%d", in.Location)
			if t.lang == langMSL {
				src = "fgo_in." + strings.TrimPrefix(src, "fgo_")
			}
		case InVarying:
			var fields []string
			for i := range f.Varying.Fields {
				switch t.lang {
				case langGLSL, langGLSLES:
					fields = append(fields, fmt.Sprintf("fgo_vary%d", i))
				default:
					fields = append(fields, fmt.Sprintf("fgo_in.vary%d", i))
				}
			}
			ctor := f.Varying.Name
			if t.lang == langMSL {
				ctor += "_make"
			}
			src = fmt.Sprintf("%s(%s)", ctor, strings.Join(fields, ", "))
		}
		t.decl(in.Var, src)
	}
}

func (t *text) decl(v *Var, init string) {
	if t.lang == langWGSL {
		t.line("var %s: %s = %s;", v.Name, t.typ(v.Type), init)
		return
	}
	t.line("%s %s = %s;", t.typ(v.Type), v.Name, init)
}

// Statements.

func (t *text) stmts(list []Stmt) {
	for _, s := range list {
		t.stmt(s)
	}
}

func (t *text) stmt(s Stmt) {
	switch s := s.(type) {
	case *Decl:
		init := ""
		if s.Init != nil {
			init = t.expr(s.Init)
		} else {
			init = t.zero(s.V.Type)
		}
		t.decl(s.V, init)
	case *Assign:
		if t.guard && storesBuffer(s) {
			t.line("if (!fgo_discarded) { %s; }", t.assign(s))
			return
		}
		t.line("%s;", t.assign(s))
	case *ExprStmt:
		if in, ok := s.X.(*Intrinsic); ok && in.Name == "Discard" {
			if t.lang == langMSL {
				if t.guard {
					t.line("fgo_discarded = true;")
				}
				t.line("discard_fragment();")
			} else {
				t.line("discard;")
			}
			return
		}
		if in, ok := s.X.(*Intrinsic); ok && in.Name == "Barrier" {
			switch t.lang {
			case langMSL:
				t.line("threadgroup_barrier(mem_flags::mem_device | mem_flags::mem_threadgroup);")
			case langGLSL:
				t.line("memoryBarrierBuffer();")
				if len(t.f.Shared) > 0 {
					t.line("memoryBarrierShared();")
				}
				t.line("barrier();")
			case langWGSL:
				t.line("storageBarrier();")
				t.line("workgroupBarrier();")
			case langCL:
				t.line("barrier(CLK_LOCAL_MEM_FENCE | CLK_GLOBAL_MEM_FENCE);")
			}
			return
		}
		if t.lang == langWGSL && s.X.Type() != nil {
			t.line("_ = %s;", t.expr(s.X))
			return
		}
		t.line("%s;", t.expr(s.X))
	case *If:
		cond := "(" + t.expr(s.Cond) + ")"
		if _, ok := s.Cond.(*Binary); ok && t.lang == langCL {
			// A binary expression is already parenthesized, and clang
			// rejects if ((a == b)) under -Werror.
			cond = t.expr(s.Cond)
		}
		t.line("if %s {", cond)
		t.indent++
		t.stmts(s.Then)
		t.indent--
		if len(s.Else) > 0 {
			t.line("} else {")
			t.indent++
			t.stmts(s.Else)
			t.indent--
		}
		t.line("}")
	case *Loop:
		if t.lang == langWGSL {
			t.line("loop {")
			t.indent++
			if s.Cond != nil {
				t.line("if (!(%s)) { break; }", t.expr(s.Cond))
			}
			t.stmts(s.Body)
			if len(s.Post) > 0 {
				t.line("continuing {")
				t.indent++
				t.stmts(s.Post)
				t.indent--
				t.line("}")
			}
			t.indent--
			t.line("}")
			return
		}
		cond := ""
		if s.Cond != nil {
			cond = t.expr(s.Cond)
		}
		var post []string
		for _, p := range s.Post {
			a := t.assign(p.(*Assign))
			if t.guard && storesBuffer(p.(*Assign)) {
				a = fmt.Sprintf("(fgo_discarded ? void() : void(%s))", a)
			}
			post = append(post, a)
		}
		t.line("for (; %s; %s) {", cond, strings.Join(post, ", "))
		t.indent++
		t.stmts(s.Body)
		t.indent--
		t.line("}")
	case *Block:
		t.line("{")
		t.indent++
		t.stmts(s.Body)
		t.indent--
		t.line("}")
	case *Branch:
		if s.Break {
			t.line("break;")
		} else {
			t.line("continue;")
		}
	case *Return:
		t.ret(s)
	}
}

func (t *text) assign(s *Assign) string {
	if t.lang == langCL {
		rhs := t.expr(s.RHS)
		if clPacked(s.LHS) {
			rhs = t.clStore(s.LHS.Type(), rhs)
		}
		return fmt.Sprintf("%s = %s", t.clPlace(s.LHS), rhs)
	}
	if t.inFlat(s.LHS) && s.LHS.Type().Kind == KArray {
		return t.flatAssign(s)
	}
	if ix, ok := s.LHS.(*Index); ok && t.lang == langWGSL {
		if r, ok := ix.X.(*Ref); ok && t.atomic[r.V] {
			return fmt.Sprintf("atomicStore(&%s[%s], %s)", resName(r.V), t.expr(ix.I), t.expr(s.RHS))
		}
	}
	return fmt.Sprintf("%s = %s", t.expr(s.LHS), t.expr(s.RHS))
}

func (t *text) ret(s *Return) {
	g := t.cur
	if !g.Entry {
		if len(s.Results) == 0 {
			t.line("return;")
		} else {
			t.line("return %s;", t.expr(s.Results[0]))
		}
		return
	}
	switch g.Stage {
	case Kernel:
		t.line("return;")
	case Fragment:
		if g.Output != nil {
			t.fragmentReturn(g, s.Results[0])
			return
		}
		if t.isGLSL() {
			t.line("{ fgo_color = %s; return; }", t.expr(s.Results[0]))
			return
		}
		t.line("return %s;", t.expr(s.Results[0]))
	case Vertex:
		t.line("{")
		t.indent++
		pos := t.expr(s.Results[0])
		vary := ""
		if g.Varying != nil {
			t.tmp++
			vary = fmt.Sprintf("fgo_ret%d", t.tmp)
			t.decl(&Var{Name: vary, Type: g.Varying}, t.expr(s.Results[1]))
		}
		switch t.lang {
		case langGLSL, langGLSLES:
			t.line("gl_Position = %s;", pos)
			// GPU functions return z in [0, w]; OpenGL's clip space has
			// it in [-w, w].
			t.line("gl_Position.z = 2.0 * gl_Position.z - gl_Position.w;")
			if g.Varying != nil {
				for i, fl := range g.Varying.Fields {
					t.line("fgo_vary%d = %s.%s;", i, vary, fl.Name)
				}
			}
			t.line("return;")
		default:
			if t.lang == langWGSL {
				t.line("var fgo_out: fgo_vout;")
			} else {
				t.line("fgo_vout fgo_out;")
			}
			t.line("fgo_out.position = %s;", pos)
			if g.Varying != nil {
				for i, fl := range g.Varying.Fields {
					t.line("fgo_out.vary%d = %s.%s;", i, vary, fl.Name)
				}
			}
			t.line("return fgo_out;")
		}
		t.indent--
		t.line("}")
	}
}

// Expressions.

func (t *text) zero(ty *Type) string {
	switch t.lang {
	case langCL:
		return t.clZero(ty)
	case langMSL:
		return t.typ(ty) + "{}"
	case langWGSL:
		return t.typ(ty) + "()"
	}
	switch ty.Kind {
	case KBool:
		return "false"
	case KInt:
		return "0"
	case KUint:
		return "0u"
	case KFloat:
		return "0.0"
	case KVec, KMat:
		return t.typ(ty) + "(" + t.zero(ty.Scalar()) + ")"
	case KArray:
		if t.flatArray(ty) {
			return t.typ(ty) + "(" + strings.Join(t.flatElems(&Zero{T: ty}), ", ") + ")"
		}
		var elems []string
		for range ty.N {
			elems = append(elems, t.zero(ty.Elem))
		}
		return t.typ(ty) + "(" + strings.Join(elems, ", ") + ")"
	case KStruct:
		var elems []string
		for _, f := range ty.Fields {
			elems = append(elems, t.zero(f.Type))
		}
		return ty.Name + "(" + strings.Join(elems, ", ") + ")"
	}
	return "?"
}

func (t *text) constant(ty *Type, v constant.Value) string {
	switch ty.Kind {
	case KBool:
		if constant.BoolVal(v) {
			return "true"
		}
		return "false"
	case KInt:
		n, _ := constant.Int64Val(constant.ToInt(v))
		s := strconv.FormatInt(n, 10)
		suffix := ""
		if t.lang == langWGSL {
			suffix = "i"
		}
		if n == -1<<31 {
			return "(-2147483647" + suffix + " - 1" + suffix + ")"
		}
		if n < 0 {
			return "(" + s + suffix + ")"
		}
		return s + suffix
	case KUint:
		n, _ := constant.Uint64Val(constant.ToInt(v))
		return strconv.FormatUint(n, 10) + "u"
	case KFloat:
		f, _ := constant.Float64Val(constant.ToFloat(v))
		s := strconv.FormatFloat(float64(float32(f)), 'g', -1, 32)
		if !strings.ContainsAny(s, ".e") {
			s += ".0"
		}
		if !t.isGLSL() {
			s += "f"
		}
		if f < 0 {
			return "(" + s + ")"
		}
		return s
	}
	return "?"
}

var opText = map[syntax.Operator]string{
	syntax.OrOr: "||", syntax.AndAnd: "&&",
	syntax.Eql: "==", syntax.Neq: "!=", syntax.Lss: "<", syntax.Leq: "<=", syntax.Gtr: ">", syntax.Geq: ">=",
	syntax.Add: "+", syntax.Sub: "-", syntax.Or: "|", syntax.Xor: "^",
	syntax.Mul: "*", syntax.Div: "/", syntax.Rem: "%", syntax.And: "&", syntax.Shl: "<<", syntax.Shr: ">>",
}

var components = [...]string{"x", "y", "z", "w"}

func (t *text) builtin(name string) string {
	switch t.lang {
	case langGLSL, langGLSLES:
		return map[string]string{
			"GlobalInvocationID": "gl_GlobalInvocationID",
			"LocalInvocationID":  "gl_LocalInvocationID",
			"WorkgroupID":        "gl_WorkGroupID",
			"VertexIndex":        "uint(gl_VertexID)",
			"InstanceIndex":      "uint(gl_InstanceID)",
			"FragCoord":          "gl_FragCoord",
			"FrontFacing":        "gl_FrontFacing",
		}[name]
	}
	return map[string]string{
		"GlobalInvocationID": "fgo_gid",
		"LocalInvocationID":  "fgo_lid",
		"WorkgroupID":        "fgo_wid",
		"VertexIndex":        "fgo_vid",
		"InstanceIndex":      "fgo_iid",
		"FragCoord":          "fgo_in.position",
		"FrontFacing":        "fgo_ff",
	}[name]
}

func (t *text) conv(ty *Type, x string) string {
	return t.typ(ty) + "(" + x + ")"
}

func (t *text) exprs(list []Expr) []string {
	var out []string
	for _, e := range list {
		out = append(out, t.expr(e))
	}
	return out
}

func (t *text) expr(e Expr) string {
	switch e := e.(type) {
	case *Const:
		return t.constant(e.T, e.Val)
	case *Ref:
		return e.V.Name
	case *Builtin:
		return t.builtin(e.Name)
	case *Unary:
		op := map[syntax.Operator]string{syntax.Sub: "-", syntax.Not: "!", syntax.Xor: "~"}[e.Op]
		return "(" + op + t.expr(e.X) + ")"
	case *Binary:
		if name := t.intOpName(e); name != "" {
			return t.intOp(name, e)
		}
		x, y := t.expr(e.X), t.expr(e.Y)
		if e.Op == syntax.AndNot {
			return fmt.Sprintf("(%s & ~%s)", x, y)
		}
		if (e.Op == syntax.Shl || e.Op == syntax.Shr) && t.lang == langWGSL && e.Y.Type().Scalar().Kind != KUint {
			if yt := e.Y.Type(); yt.Kind == KVec {
				y = t.conv(&Type{Kind: KVec, Elem: tUint, N: yt.N}, y) // WGSL shift counts are unsigned
			} else {
				y = "u32(" + y + ")"
			}
		}
		return fmt.Sprintf("(%s %s %s)", x, opText[e.Op], y)
	case *Conv:
		if t.lang == langCL {
			return t.clConv(e.T, e.X.Type(), t.expr(e.X))
		}
		return t.conv(e.T, t.expr(e.X))
	case *Swizzle:
		var parts string
		for _, i := range e.Parts {
			parts += components[i]
		}
		return "(" + t.expr(e.X) + ")." + parts
	case *FieldOf:
		if t.lang == langCL {
			return t.clRead(e)
		}
		x := t.expr(e.X)
		if xt := e.X.Type(); xt.Kind == KVec {
			return x + "." + components[e.I]
		} else {
			return x + "." + xt.Fields[e.I].Name
		}
	case *Index:
		if t.lang == langCL {
			return t.clPlace(e)
		}
		if t.inFlat(e) {
			return t.flatIndex(e)
		}
		if r, ok := e.X.(*Ref); ok && r.V.Res != nil {
			name := resName(r.V)
			idx := t.expr(e.I)
			switch {
			case t.isGLSL():
				return fmt.Sprintf("%s.data[%s]", name, idx)
			case t.lang == langWGSL && t.atomic[r.V]:
				return fmt.Sprintf("atomicLoad(&%s[%s])", name, idx)
			}
			return fmt.Sprintf("%s[%s]", name, idx)
		}
		return fmt.Sprintf("%s[%s]", t.expr(e.X), t.expr(e.I))
	case *Len:
		if t.lang == langCL {
			return fmt.Sprintf("((int)fgo_params->len%d)", e.Buf.Res.Index)
		}
		return t.conv(tInt, fmt.Sprintf("fgo_params.len%d", e.Buf.Res.Index))
	case *Call:
		return fmt.Sprintf("%s(%s)", e.Fn.Name, strings.Join(append(t.exprs(e.Args), t.resArgs(e.Fn, false)...), ", "))
	case *Intrinsic:
		return t.intrinsic(e)
	case *Composite:
		if t.lang == langCL {
			return t.clComposite(e)
		}
		if t.flatArray(e.T) {
			return t.typ(e.T) + "(" + strings.Join(t.flatElems(e), ", ") + ")"
		}
		elems := strings.Join(t.exprs(e.Elems), ", ")
		switch e.T.Kind {
		case KStruct:
			if t.lang == langMSL {
				return fmt.Sprintf("%s_make(%s)", e.T.Name, elems)
			}
			return fmt.Sprintf("%s(%s)", e.T.Name, elems)
		case KArray:
			if t.lang == langMSL {
				return fmt.Sprintf("%s{%s}", t.typ(e.T), elems)
			}
		}
		return fmt.Sprintf("%s(%s)", t.typ(e.T), elems)
	case *Zero:
		return t.zero(e.T)
	}
	return "?"
}

func (t *text) intrinsic(e *Intrinsic) string {
	a := t.exprs(e.Args)
	if t.lang == langCL {
		switch e.Name {
		case "Abs":
			switch e.T.Scalar().Kind {
			case KFloat:
				return fmt.Sprintf("fabs(%s)", a[0])
			case KUint:
				return a[0]
			}
			return fmt.Sprintf("as_%s(abs(%s))", t.typ(e.T), a[0])
		case "Mat.MulVec", "Mat.Mul", "Transpose", "Determinant", "Inverse":
			i := map[string]int{"Mat.MulVec": 1, "Mat.Mul": 2, "Transpose": 3, "Determinant": 4, "Inverse": 5}[e.Name]
			return fmt.Sprintf("%s(%s)", matNames(e.Args[0].Type().N)[i], strings.Join(a, ", "))
		case "AtomicAdd":
			return fmt.Sprintf("atomic_add(&%s[%s], %s)", resName(e.Args[0].(*Ref).V), a[1], a[2])
		}
	}
	if name := t.mathHelper(e); name != "" {
		return fmt.Sprintf("%s(%s)", name, strings.Join(a, ", "))
	}
	switch e.Name {
	case "Abs":
		if e.T.Scalar().Kind == KUint {
			return a[0]
		}
	case "Mix":
		if t.lang == langMSL && e.T.Kind == KVec {
			a[2] = fmt.Sprintf("%s(%s)", t.typ(e.T), a[2]) // MSL's mix takes no scalar t for vectors
		}
	case "Atan2":
		if t.isGLSL() {
			return fmt.Sprintf("atan(%s, %s)", a[0], a[1])
		}
	case "InverseSqrt":
		switch t.lang {
		case langWGSL:
			return fmt.Sprintf("inverseSqrt(%s)", a[0])
		case langGLSL, langGLSLES:
			return fmt.Sprintf("inversesqrt(%s)", a[0])
		}
		return fmt.Sprintf("rsqrt(%s)", a[0])
	case "Round":
		switch t.lang {
		case langWGSL:
			return fmt.Sprintf("round(%s)", a[0]) // rounds halves to even
		case langGLSL, langGLSLES:
			return fmt.Sprintf("roundEven(%s)", a[0])
		}
		return fmt.Sprintf("rint(%s)", a[0])
	case "Float32bits", "Float32frombits":
		to := t.typ(e.T)
		switch t.lang {
		case langWGSL:
			return fmt.Sprintf("bitcast<%s>(%s)", to, a[0])
		case langGLSL, langGLSLES:
			if e.Name == "Float32bits" {
				return fmt.Sprintf("floatBitsToUint(%s)", a[0])
			}
			return fmt.Sprintf("uintBitsToFloat(%s)", a[0])
		case langMSL:
			return fmt.Sprintf("as_type<%s>(%s)", to, a[0])
		}
		return fmt.Sprintf("as_%s(%s)", to, a[0])
	}
	switch e.Name {
	case "Sqrt", "Abs", "Floor", "Ceil", "Trunc", "Fract", "Sign", "Sin", "Cos", "Tan", "Asin", "Acos", "Atan",
		"Atan2", "Sinh", "Cosh", "Tanh", "Exp", "Exp2", "Log", "Log2", "Pow", "Mod", "Step", "Min", "Max",
		"Clamp", "Mix", "Length", "Normalize", "Cross", "Distance", "Reflect", "Transpose", "Determinant":
		return fmt.Sprintf("%s(%s)", strings.ToLower(e.Name), strings.Join(a, ", "))
	case "Splat":
		if t.lang == langCL {
			return fmt.Sprintf("((%s)(%s))", t.typ(e.T), a[0])
		}
		return t.conv(e.T, a[0])
	case "Inverse":
		if t.isGLSL() {
			return fmt.Sprintf("inverse(%s)", a[0])
		}
		return fmt.Sprintf("%s(%s)", matNames(e.T.N)[5], a[0])
	case "Vec.Add":
		return fmt.Sprintf("(%s + %s)", a[0], a[1])
	case "Vec.Sub":
		return fmt.Sprintf("(%s - %s)", a[0], a[1])
	case "Mat.MulVec":
		if t.lang == langMSL {
			// A Vec3 struct field is a packed_float3, which MSL does
			// not multiply by a matrix.
			a[1] = t.typ(e.Args[1].Type()) + "(" + a[1] + ")"
		}
		return fmt.Sprintf("(%s * %s)", a[0], a[1])
	case "Vec.Mul", "Vec.Scale", "Mat.Mul":
		return fmt.Sprintf("(%s * %s)", a[0], a[1])
	case "Vec.Div":
		return fmt.Sprintf("(%s / %s)", a[0], a[1])
	case "Vec.Dot":
		if e.T.Kind == KFloat {
			return fmt.Sprintf("dot(%s, %s)", a[0], a[1])
		}
		var terms []string
		for i := range e.Args[0].Type().N {
			terms = append(terms, fmt.Sprintf("%s.%s * %s.%s", a[0], components[i], a[1], components[i]))
		}
		return "(" + strings.Join(terms, " + ") + ")"
	case "AtomicAdd":
		buf := resName(e.Args[0].(*Ref).V)
		switch t.lang {
		case langMSL:
			at := "atomic_uint"
			if e.T.Kind == KInt {
				at = "atomic_int"
			}
			return fmt.Sprintf("atomic_fetch_add_explicit((device %s*)&%s[%s], %s, memory_order_relaxed)", at, buf, a[1], a[2])
		case langGLSL:
			return fmt.Sprintf("atomicAdd(%s.data[%s], %s)", buf, a[1], a[2])
		}
		return fmt.Sprintf("atomicAdd(&%s[%s], %s)", buf, a[1], a[2])
	case "Dpdx", "Dpdy", "Fwidth":
		names := map[lang][3]string{
			langMSL:  {"dfdx", "dfdy", "fwidth"},
			langWGSL: {"dpdx", "dpdy", "fwidth"},
		}[t.lang]
		if t.isGLSL() {
			names = [3]string{"dFdx", "dFdy", "fwidth"}
		}
		fn := names[map[string]int{"Dpdx": 0, "Dpdy": 1, "Fwidth": 2}[e.Name]]
		if e.Name == "Dpdy" && t.isGLSL() {
			// OpenGL's window y axis points up; the others' points down.
			return fmt.Sprintf("(-%s(%s))", fn, a[0])
		}
		return fmt.Sprintf("%s(%s)", fn, a[0])
	case "Sample":
		tex := t.texName(e.Args[0].(*Ref).V)
		samp := resName(e.Args[1].(*Ref).V)
		switch t.lang {
		case langMSL:
			return fmt.Sprintf("%s.sample(%s, %s)", tex, samp, a[2])
		case langGLSL, langGLSLES:
			return fmt.Sprintf("texture(%s, %s)", tex, a[2])
		}
		return fmt.Sprintf("textureSample(%s, %s, %s)", tex, samp, a[2])
	case "SampleLevel":
		tex := t.texName(e.Args[0].(*Ref).V)
		samp := resName(e.Args[1].(*Ref).V)
		switch t.lang {
		case langMSL:
			return fmt.Sprintf("%s.sample(%s, %s, level(%s))", tex, samp, a[2], a[3])
		case langGLSL, langGLSLES:
			return fmt.Sprintf("textureLod(%s, %s, %s)", tex, a[2], a[3])
		case langCL:
			// OpenCL C 1.2 images have no mip levels: read level 0,
			// the only level NewTexture2D makes.
			return fmt.Sprintf("read_imagef(%s, %s, %s)", tex, samp, a[2])
		}
		return fmt.Sprintf("textureSampleLevel(%s, %s, %s, %s)", tex, samp, a[2], a[3])
	case "SampleGrad":
		tex := t.texName(e.Args[0].(*Ref).V)
		samp := resName(e.Args[1].(*Ref).V)
		switch t.lang {
		case langMSL:
			return fmt.Sprintf("%s.sample(%s, %s, gradient2d(%s, %s))", tex, samp, a[2], a[3], a[4])
		case langGLSL, langGLSLES:
			return fmt.Sprintf("textureGrad(%s, %s, %s, %s)", tex, a[2], a[3], a[4])
		case langCL:
			return fmt.Sprintf("read_imagef(%s, %s, %s)", tex, samp, a[2])
		}
		return fmt.Sprintf("textureSampleGrad(%s, %s, %s, %s, %s)", tex, samp, a[2], a[3], a[4])
	case "Load":
		tex := t.texName(e.Args[0].(*Ref).V)
		switch t.lang {
		case langMSL:
			return fmt.Sprintf("%s.read(uint2(%s), uint(%s))", tex, a[1], a[2])
		case langGLSL, langGLSLES:
			return fmt.Sprintf("texelFetch(%s, %s, %s)", tex, a[1], a[2])
		case langCL:
			return fmt.Sprintf("read_imagef(%s, %s)", tex, a[1])
		}
		return fmt.Sprintf("textureLoad(%s, %s, %s)", tex, a[1], a[2])
	case "TextureSize":
		tex := t.texName(e.Args[0].(*Ref).V)
		switch t.lang {
		case langMSL:
			return fmt.Sprintf("int2(int(%s.get_width(uint(%s))), int(%s.get_height(uint(%s))))", tex, a[1], tex, a[1])
		case langGLSL, langGLSLES:
			return fmt.Sprintf("textureSize(%s, %s)", tex, a[1])
		case langCL:
			return fmt.Sprintf("(int2)(get_image_width(%s), get_image_height(%s))", tex, tex)
		}
		return fmt.Sprintf("vec2<i32>(textureDimensions(%s, %s))", tex, a[1])
	}
	if strings.HasPrefix(e.Name, "Tex.") {
		return t.texRead(e, a)
	}
	return "?"
}

// texRead returns a read of a texture other than a Texture2D: the
// intrinsic e, whose arguments are a.
func (t *text) texRead(e *Intrinsic, a []string) string {
	for i, arg := range e.Args {
		switch arg.Type().Kind {
		case KTexture:
			a[i] = t.texName(arg.(*Ref).V)
		case KSampler:
			a[i] = resName(arg.(*Ref).V)
		}
	}
	dim := e.Args[0].Type().Dim()
	tex := a[0]
	op := strings.TrimPrefix(e.Name, "Tex.")
	switch t.lang {
	case langWGSL:
		switch op {
		case "Sample", "SampleCompare", "SampleCompareLevel":
			// textureSample(t, s, coords[, layer][, ref]), the same
			// order as the Go arguments.
			return fmt.Sprintf("texture%s(%s)", op, strings.Join(a, ", "))
		case "SampleLevel":
			return fmt.Sprintf("textureSampleLevel(%s)", strings.Join(a, ", "))
		case "Load":
			return fmt.Sprintf("textureLoad(%s)", strings.Join(a, ", "))
		case "Dimensions":
			return fmt.Sprintf("%s(textureDimensions(%s, %s))", t.typ(e.T), tex, a[1])
		case "Layers":
			return fmt.Sprintf("i32(textureNumLayers(%s))", tex)
		}
	case langMSL:
		switch op {
		case "Sample":
			if dim == Tex2DArray {
				return fmt.Sprintf("%s.sample(%s, %s, uint(%s))", tex, a[1], a[2], a[3])
			}
			return fmt.Sprintf("%s.sample(%s, %s)", tex, a[1], a[2])
		case "SampleLevel":
			switch dim {
			case Tex2DArray:
				return fmt.Sprintf("%s.sample(%s, %s, uint(%s), level(%s))", tex, a[1], a[2], a[3], a[4])
			case TexDepth2D:
				return fmt.Sprintf("%s.sample(%s, %s, level(float(%s)))", tex, a[1], a[2], a[3])
			}
			return fmt.Sprintf("%s.sample(%s, %s, level(%s))", tex, a[1], a[2], a[3])
		case "SampleCompare":
			return fmt.Sprintf("%s.sample_compare(%s, %s, %s)", tex, a[1], a[2], a[3])
		case "SampleCompareLevel":
			return fmt.Sprintf("%s.sample_compare(%s, %s, %s, level(0))", tex, a[1], a[2], a[3])
		case "Load":
			switch dim {
			case Tex2DArray:
				return fmt.Sprintf("%s.read(uint2(%s), uint(%s), uint(%s))", tex, a[1], a[2], a[3])
			case Tex3D:
				return fmt.Sprintf("%s.read(uint3(%s), uint(%s))", tex, a[1], a[2])
			}
			return fmt.Sprintf("%s.read(uint2(%s), uint(%s))", tex, a[1], a[2])
		case "Dimensions":
			lod := fmt.Sprintf("uint(%s)", a[1])
			if dim == Tex3D {
				return fmt.Sprintf("int3(int(%[1]s.get_width(%[2]s)), int(%[1]s.get_height(%[2]s)), int(%[1]s.get_depth(%[2]s)))", tex, lod)
			}
			return fmt.Sprintf("int2(int(%[1]s.get_width(%[2]s)), int(%[1]s.get_height(%[2]s)))", tex, lod)
		case "Layers":
			return fmt.Sprintf("int(%s.get_array_size())", tex)
		}
	case langGLSL, langGLSLES:
		// OpenGL binds samplers to texture units, so the sampler
		// arguments are not passed. A texture array's layer is a float
		// coordinate, and so is a shadow sampler's reference value.
		coord := func() string {
			switch {
			case dim == Tex2DArray:
				return fmt.Sprintf("vec3(%s, float(%s))", a[2], a[3])
			case op == "SampleCompare" || op == "SampleCompareLevel":
				return fmt.Sprintf("vec3(%s, %s)", a[2], a[3])
			}
			return a[2]
		}
		depth := ""
		if dim == TexDepth2D {
			depth = ".x"
		}
		switch op {
		case "Sample":
			return fmt.Sprintf("texture(%s, %s)%s", tex, coord(), depth)
		case "SampleCompare":
			return fmt.Sprintf("texture(%s, %s)", tex, coord())
		case "SampleCompareLevel":
			return fmt.Sprintf("textureLod(%s, %s, 0.0)", tex, coord())
		case "SampleLevel":
			level := a[len(a)-1]
			if dim == TexDepth2D {
				level = "float(" + level + ")"
			}
			return fmt.Sprintf("textureLod(%s, %s, %s)%s", tex, coord(), level, depth)
		case "Load":
			if dim == Tex2DArray {
				return fmt.Sprintf("texelFetch(%s, ivec3(%s, %s), %s)", tex, a[1], a[2], a[3])
			}
			return fmt.Sprintf("texelFetch(%s, %s, %s)%s", tex, a[1], a[2], depth)
		case "Dimensions":
			if dim == Tex2DArray {
				return fmt.Sprintf("textureSize(%s, %s).xy", tex, a[1])
			}
			return fmt.Sprintf("textureSize(%s, %s)", tex, a[1])
		case "Layers":
			return fmt.Sprintf("textureSize(%s, 0).z", tex)
		}
	}
	return "?"
}

// flat returns the qualifier that keeps varying i of f from being
// interpolated, or "" when it is interpolated. MSL qualifies only the
// fragment shader's input.
func (t *text) flat(f *Func, i int) string {
	if !f.Flat[i] {
		return ""
	}
	switch t.lang {
	case langGLSL, langGLSLES:
		return "flat "
	case langWGSL:
		return "@interpolate(flat) "
	case langMSL:
		if f.Stage == Fragment {
			return ", flat"
		}
	}
	return ""
}

// colorOutputs declares a GLSL or GLSL ES fragment shader's color
// outputs: fgo_color, or fgo_colorN for each color of its Output struct.
func (t *text) colorOutputs() {
	f := t.f
	if f.Stage != Fragment {
		return
	}
	if f.Output == nil {
		t.line("layout(location = 0) out vec4 fgo_color;")
		return
	}
	for i := range f.Output.Fields {
		if n := f.colorLocation(i); n >= 0 {
			t.line("layout(location = %d) out vec4 fgo_color%d;", n, n)
		}
	}
}

// outputStruct declares fgo_fout, the outputs of a fragment shader that
// returns a struct, in WGSL or MSL.
func (t *text) outputStruct(f *Func) {
	if f.Stage != Fragment || f.Output == nil {
		return
	}
	t.line("struct fgo_fout {")
	for i := range f.Output.Fields {
		n := f.colorLocation(i)
		switch {
		case t.lang == langWGSL && n < 0:
			t.line("    @builtin(frag_depth) out%d: f32,", i)
		case t.lang == langWGSL:
			t.line("    @location(%d) out%d: vec4<f32>,", n, i)
		case n < 0:
			t.line("    float out%d [[depth(any)]];", i)
		default:
			t.line("    float4 out%d [[color(%d)]];", i, n)
		}
	}
	t.line("};")
}

// fragmentReturn returns res, of g's Output type, from the fragment
// shader g.
func (t *text) fragmentReturn(g *Func, res Expr) {
	t.line("{")
	t.indent++
	t.tmp++
	out := fmt.Sprintf("fgo_ret%d", t.tmp)
	t.decl(&Var{Name: out, Type: g.Output}, t.expr(res))
	switch t.lang {
	case langGLSL, langGLSLES:
		for i, fl := range g.Output.Fields {
			if n := g.colorLocation(i); n >= 0 {
				t.line("fgo_color%d = %s.%s;", n, out, fl.Name)
			} else {
				t.line("gl_FragDepth = %s.%s;", out, fl.Name)
			}
		}
		t.line("return;")
	default:
		if t.lang == langWGSL {
			t.line("var fgo_out: fgo_fout;")
		} else {
			t.line("fgo_fout fgo_out;")
		}
		for i, fl := range g.Output.Fields {
			t.line("fgo_out.out%d = %s.%s;", i, out, fl.Name)
		}
		t.line("return fgo_out;")
	}
	t.indent--
	t.line("}")
}

// mathHelper returns the name of the function this backend defines for
// the math intrinsic e, because its language has no built-in function
// with the same meaning, or "" when it has one. Smoothstep is always a
// helper, because the languages' smoothstep is undefined for a falling
// edge.
func (t *text) mathHelper(e *Intrinsic) string {
	switch e.Name {
	case "Smoothstep":
	case "Mod": // WGSL's %, MSL's fmod and OpenCL C's fmod truncate
		if t.isGLSL() {
			return ""
		}
	case "Fract", "Reflect": // OpenCL C's fract also returns the floor; it has no reflect
		if t.lang != langCL {
			return ""
		}
	default:
		return ""
	}
	n := 1
	if e.T.Kind == KVec {
		n = e.T.N
	}
	return fmt.Sprintf("fgo_%s%d", strings.ToLower(e.Name), n)
}

// mathHelpers defines the math helper functions f uses.
func (t *text) mathHelpers() {
	for _, e := range t.math {
		ty := t.typ(e.T)
		lit := func(v float64) string { return t.constant(tFloat, constant.MakeFloat64(v)) }
		var params []string
		var body []string
		switch e.Name {
		case "Mod":
			params = []string{"x", "y"}
			body = []string{"x - y * floor(x / y)"}
		case "Fract":
			params = []string{"x"}
			body = []string{"x - floor(x)"}
		case "Reflect":
			params = []string{"v", "n"}
			body = []string{fmt.Sprintf("v - %s * dot(n, v) * n", lit(2))}
		case "Smoothstep":
			params = []string{"a", "b", "x"}
			q := "(x - a) / (b - a)"
			switch t.lang {
			case langWGSL, langMSL:
				q = "saturate(" + q + ")"
			default:
				q = fmt.Sprintf("clamp(%s, %s, %s)", q, lit(0), lit(1))
			}
			body = []string{q, fmt.Sprintf("t * t * (%s - %s * t)", lit(3), lit(2))}
		}
		name := t.mathHelper(e)
		if t.lang == langWGSL {
			var ps []string
			for _, p := range params {
				ps = append(ps, p+": "+ty)
			}
			t.line("fn %s(%s) -> %s {", name, strings.Join(ps, ", "), ty)
		} else {
			var ps []string
			for _, p := range params {
				ps = append(ps, ty+" "+p)
			}
			t.line("%s %s(%s) {", ty, name, strings.Join(ps, ", "))
		}
		t.indent++
		if len(body) == 2 {
			if t.lang == langWGSL {
				t.line("let t = %s;", body[0])
			} else {
				t.line("%s t = %s;", ty, body[0])
			}
		}
		t.line("return %s;", body[len(body)-1])
		t.indent--
		t.line("}")
		t.line("")
	}
}
