// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"fmt"
	"strings"
)

// OpenCL returns the kernel f as OpenCL C source (OpenCL C 1.2, which
// later OpenCL C versions also accept), or "" when f is a shader:
// OpenCL runs only kernels.
//
// The kernel's arguments are its bindings in order: a __global pointer
// to each buffer, a read_only image2d_t for each texture and a sampler_t
// for each sampler, then a __global const pointer to the parameter
// block, laid out exactly as for the other backends. Its work-group size
// is fixed with reqd_work_group_size. OpenCL C 1.2 images have no mip
// levels, so SampleLevel and SampleGrad read level 0 with read_imagef,
// as do Load and TextureSize. Images are optional in OpenCL C 3.0
// (__opencl_c_images), so a kernel that takes textures needs a device
// that has them.
//
// OpenCL C differs from the other languages in ways the emitter hides:
// arrays are not values, so each array type is wrapped in a struct; a
// three-component vector takes 16 bytes, so struct fields of that type
// are stored as packed three-float structs and padding is explicit, as
// for MSL; and there is no matrix type, so a matrix is a struct of its
// columns with functions written out for its operations.
func OpenCL(f *Func) string {
	if f.Stage != Kernel {
		return ""
	}
	return newText(langCL, f).emit()
}

// clTypes returns the struct, array and matrix types f uses,
// dependencies first, and the three-component vector types stored as
// struct fields.
func clTypes(f *Func) (order []*Type, packed []*Type) {
	seen := map[*Type]bool{}
	var add func(t *Type)
	add = func(t *Type) {
		if t == nil || seen[t] {
			return
		}
		switch t.Kind {
		case KBuffer, KVec:
			add(t.Elem)
		case KArray:
			add(t.Elem)
			seen[t] = true
			order = append(order, t)
		case KMat:
			seen[t] = true
			order = append(order, t)
		case KStruct:
			seen[t] = true
			for _, fl := range t.Fields {
				add(fl.Type)
				if isVec3(fl.Type) && !seen[fl.Type] {
					seen[fl.Type] = true
					packed = append(packed, fl.Type)
				}
			}
			order = append(order, t)
		}
	}
	for _, st := range f.Structs {
		add(st)
	}
	for _, r := range f.Resources {
		add(r.Type)
	}
	for _, g := range append(append([]*Func(nil), f.Helpers...), f) {
		add(g.Result)
		for _, p := range g.Params {
			add(p.Type)
		}
		walkFunc(g, func(e Expr) { add(e.Type()) })
		walkStmts(g.Body, func(s Stmt) {
			if d, ok := s.(*Decl); ok {
				add(d.V.Type)
			}
		})
	}
	for _, in := range f.Inputs {
		add(in.Var.Type)
	}
	return order, packed
}

func isVec3(t *Type) bool { return t.Kind == KVec && t.N == 3 }

// clLayout returns the size and alignment OpenCL C gives the emitted
// type of t. Struct fields that are three-component vectors are packed
// (12 bytes, 4-byte aligned); see clFieldLayout.
func clLayout(t *Type) (size, align int) {
	switch t.Kind {
	case KBool:
		return 1, 1
	case KArray:
		s, a := clLayout(t.Elem)
		return t.N * s, a
	case KStruct:
		size, _ = layout(t) // every emitted struct is padded to its std430 size
		align = 1
		for _, f := range t.Fields {
			_, a := clFieldLayout(f.Type)
			align = max(align, a)
		}
		return size, align
	}
	s, a := layout(t)
	return roundUp(s, a), a // a float3 takes 16 bytes
}

func clFieldLayout(t *Type) (size, align int) {
	if isVec3(t) {
		return 12, 4
	}
	return clLayout(t)
}

// clDecls declares f's helper types: matrices, packed vectors, structs
// and array wrappers.
func (t *text) clDecls() {
	order, packed := clTypes(t.f)
	for _, ty := range order {
		if ty.Kind == KMat {
			t.matFuncs(ty.N)
		}
	}
	for _, v := range packed {
		s := t.scalarName(v.Elem.Kind)
		t.line("typedef struct { %s x, y, z; } fgo_packed_%s3;", s, s)
		t.line("%s3 fgo_unpack_%s3(fgo_packed_%s3 p) { return (%s3)(p.x, p.y, p.z); }", s, s, s, s)
		t.line("fgo_packed_%s3 fgo_pack_%s3(%s3 v) { fgo_packed_%s3 p = {v.x, v.y, v.z}; return p; }", s, s, s, s)
		t.line("")
	}
	for _, ty := range order {
		switch ty.Kind {
		case KArray:
			t.line("typedef struct { %s a[%d]; } %s;", t.typ(ty.Elem), ty.N, t.typ(ty))
			t.line("")
		case KStruct:
			t.line("typedef struct {")
			t.indent++
			off, pad := 0, 0
			offs := fieldOffsets(ty)
			for i, f := range ty.Fields {
				s, a := clFieldLayout(f.Type)
				off = roundUp(off, a)
				if off < offs[i] {
					t.line("char fgo_pad%d[%d];", pad, offs[i]-off)
					pad++
					off = offs[i]
				}
				t.line("%s %s;", t.clFieldType(f.Type), f.Name)
				off += s
			}
			if size, _ := layout(ty); off < size {
				t.line("char fgo_pad%d[%d];", pad, size-off)
			}
			t.indent--
			t.line("} %s;", ty.Name)
			t.line("")
		}
	}
}

// clFieldType is the type a struct field of type ty is stored as.
func (t *text) clFieldType(ty *Type) string {
	if isVec3(ty) {
		return "fgo_packed_" + t.typ(ty)
	}
	return t.typ(ty)
}

// clArrayName names the struct wrapping an array type.
func (t *text) clArrayName(ty *Type) string {
	return fmt.Sprintf("fgo_arr_%s_%d", t.typ(ty.Elem), ty.N)
}

// clEntry emits the kernel's signature and its built-in variables.
func (t *text) clEntry(f *Func) {
	all := append([]*Resource(nil), f.Resources...)
	if f.Params_ != nil {
		all = append(all, f.Params_)
	}
	var params []string
	for b := 0; len(params) < len(all); b++ {
		for _, r := range all {
			if r.Binding != b {
				continue
			}
			switch r.Kind {
			case RParams:
				params = append(params, fmt.Sprintf("__global const %s* fgo_params", r.Type.Name))
			case RTexture:
				params = append(params, "read_only image2d_t "+resName(r.Var))
			case RSampler:
				params = append(params, "sampler_t "+resName(r.Var))
			default:
				params = append(params, fmt.Sprintf("__global %s* %s", t.typ(r.Type), resName(r.Var)))
			}
		}
	}
	t.line("__kernel __attribute__((reqd_work_group_size(%d, %d, %d))) void %s(%s) {", f.Workgroup[0], f.Workgroup[1], f.Workgroup[2], f.Name, strings.Join(params, ", "))
	for _, b := range [][3]string{
		{"GlobalInvocationID", "fgo_gid", "get_global_id"},
		{"LocalInvocationID", "fgo_lid", "get_local_id"},
		{"WorkgroupID", "fgo_wid", "get_group_id"},
	} {
		if f.Builtins[b[0]] {
			t.line("    uint3 %s = (uint3)((uint)%s(0), (uint)%s(1), (uint)%s(2));", b[1], b[2], b[2], b[2])
		}
	}
}

// clPlace returns e as an OpenCL C lvalue when it is one, with a packed
// vector field left packed.
func (t *text) clPlace(e Expr) string {
	switch e := e.(type) {
	case *FieldOf:
		x := t.clPlace(e.X)
		if xt := e.X.Type(); xt.Kind == KVec {
			return x + "." + components[e.I]
		} else {
			return x + "." + xt.Fields[e.I].Name
		}
	case *Index:
		if r, ok := e.X.(*Ref); ok && r.V.Res != nil {
			return fmt.Sprintf("%s[%s]", resName(r.V), t.expr(e.I))
		}
		sel := ".a"
		if e.X.Type().Kind == KMat {
			sel = ".c"
		}
		return fmt.Sprintf("%s%s[%s]", t.clPlace(e.X), sel, t.expr(e.I))
	case *Ref:
		return e.V.Name
	}
	return "(" + t.expr(e) + ")"
}

// clPacked reports whether e is a struct field stored packed.
func clPacked(e Expr) bool {
	fo, ok := e.(*FieldOf)
	return ok && fo.X.Type().Kind == KStruct && isVec3(fo.T)
}

// clRead returns the value of e, unpacking a packed field.
func (t *text) clRead(e Expr) string {
	if clPacked(e) {
		return fmt.Sprintf("fgo_unpack_%s(%s)", t.typ(e.Type()), t.clPlace(e))
	}
	return t.clPlace(e)
}

// clStore returns the OpenCL C value to store v, of type ty, in a struct
// field.
func (t *text) clStore(ty *Type, v string) string {
	if isVec3(ty) {
		return fmt.Sprintf("fgo_pack_%s(%s)", t.typ(ty), v)
	}
	return v
}

func (t *text) clZero(ty *Type) string {
	switch ty.Kind {
	case KBool:
		return "false"
	case KInt:
		return "0"
	case KUint:
		return "0u"
	case KFloat:
		return "0.0f"
	case KVec:
		return "(" + t.typ(ty) + ")(" + t.clZero(ty.Elem) + ")"
	}
	return "(" + t.typ(ty) + "){0}"
}

func (t *text) clConv(to, from *Type, x string) string {
	if to.Kind == KVec {
		// OpenCL C has no casts between vector types: as_ reinterprets
		// between int and uint, as Go's conversions do, and convert_
		// converts to and from float, truncating toward zero as Go does.
		switch {
		case to.Elem.Kind == from.Elem.Kind:
			return x
		case to.Elem.Kind != KFloat && from.Elem.Kind != KFloat:
			return "as_" + t.typ(to) + "(" + x + ")"
		}
		return "convert_" + t.typ(to) + "(" + x + ")"
	}
	switch {
	case to.Kind == from.Kind:
		return x
	case to.Kind == KInt && from.Kind == KUint:
		return "as_int(" + x + ")"
	case to.Kind == KUint && from.Kind == KInt:
		return "as_uint(" + x + ")"
	}
	return "((" + t.typ(to) + ")(" + x + "))"
}

func (t *text) clComposite(e *Composite) string {
	elems := t.exprs(e.Elems)
	switch e.T.Kind {
	case KStruct:
		for i, f := range e.T.Fields {
			elems[i] = "." + f.Name + " = " + t.clStore(f.Type, elems[i])
		}
		return fmt.Sprintf("(%s){%s}", e.T.Name, strings.Join(elems, ", "))
	case KArray, KMat:
		return fmt.Sprintf("(%s){{%s}}", t.typ(e.T), strings.Join(elems, ", "))
	}
	return fmt.Sprintf("(%s)(%s)", t.typ(e.T), strings.Join(elems, ", "))
}
