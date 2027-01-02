// Copyright 2027 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"errors"
	"internal/abi"
	"strconv"
	"strings"
	"unsafe"
)

// BindingKind is how a shader parameter reaches the shader.
type BindingKind int

const (
	// VertexAttribute is a vertex shader's scalar or vector parameter.
	// Binding is its location.
	VertexAttribute BindingKind = iota
	// Varyings is a fragment shader's first, varyings, parameter, which
	// is not bound.
	Varyings
	// UniformBuffer is a uniform struct in a uniform buffer, laid out by
	// the std140 rules (WGSL's uniform address space): array elements
	// and nested structs start at multiples of 16 bytes.
	UniformBuffer
	// ReadOnlyStorageBuffer is a uniform struct larger than
	// MaxUniformBufferSize, held in a read-only storage buffer and laid
	// out by the std430 rules (WGSL's storage address space).
	ReadOnlyStorageBuffer
	// StorageBuffer is a Buffer parameter. Size is its element stride.
	StorageBuffer
	// TextureBinding is a Texture2D parameter.
	TextureBinding
	// SamplerBinding is a Sampler parameter.
	SamplerBinding
)

// MaxUniformBufferSize is the size, in bytes, of the largest uniform
// struct a shader receives in a uniform buffer: the smallest
// maxUniformBufferRange Vulkan guarantees. A larger one is bound as a
// read-only storage buffer.
const MaxUniformBufferSize = 16384

func (k BindingKind) String() string {
	switch k {
	case VertexAttribute:
		return "vertex attribute"
	case Varyings:
		return "varyings"
	case UniformBuffer:
		return "uniform buffer"
	case ReadOnlyStorageBuffer:
		return "read-only storage buffer"
	case StorageBuffer:
		return "storage buffer"
	case TextureBinding:
		return "texture"
	case SamplerBinding:
		return "sampler"
	}
	return "BindingKind(" + strconv.Itoa(int(k)) + ")"
}

// A Binding says where one parameter of a shader is bound in the code
// of one backend, for programs that load that code themselves.
type Binding struct {
	Name string // the parameter's name
	Kind BindingKind
	// Group is the descriptor set (SPIR-V) or bind group (WGSL). It is
	// 0 for GLSL, which has none, and MSL.
	Group int
	// Binding is the binding number: for GLSL the binding of the
	// uniform block, storage block or sampler2D; for MSL the index in
	// the buffer, texture or sampler argument table; for GLSL ES, which
	// has no binding qualifiers, the N of the resource's name
	// (S_uniformN, S_texN; see Source); for a vertex attribute its
	// location.
	Binding int
	// Size is the size in bytes of a uniform struct's buffer, or the
	// element stride of a Buffer.
	Size int
	// Fields are a uniform struct's fields, in order.
	Fields []Field

	prog   *program
	index  int    // the parameter's index
	goType string // a uniform struct's Go type, for messages
}

// A Field is a field of a uniform struct as it is laid out in its
// buffer.
type Field struct {
	Name   string
	Offset int // from the start of the enclosing struct, or array element
	Size   int
	// Len and Stride are the length of an array field and the distance
	// between its elements; both are 0 for other fields.
	Len, Stride int
	// Fields are the fields of a struct field, or of the elements of an
	// array of structs, with offsets relative to it or to the element.
	Fields []Field
}

// Bindings returns where each parameter of the vertex or fragment shader
// fn is bound in backend b's code (see Source), in parameter order.
//
// The compiler chooses the bindings. By default a vertex shader's
// resources are in bind group (descriptor set) 0 and a fragment
// shader's in 1, at bindings 0, 1, ... in parameter order; in GLSL a
// fragment shader's bindings start at 8. A directive chooses them:
// //fgo:fragment group(0) binding(4) numbers the resources from 4 in
// group 0, and group(p=N) and binding(p=N) place the parameter p.
func Bindings(fn any, b Backend) ([]Binding, error) {
	p, err := lookup(fn)
	if err != nil {
		return nil, err
	}
	switch b {
	case SPIRV, MSL, GLSL, WGSL, GLSLES:
	default:
		return nil, errors.New("gpu: no bindings for backend " + b.String())
	}
	if p.stage == "kernel" {
		return nil, errors.New("gpu: " + p.name + " is a kernel; Bindings describes shaders")
	}
	var out []Binding
	for i, rec := range strings.Split(p.fields["layout"], ";") {
		f := strings.Split(rec, "|")
		if len(f) < 2 {
			continue
		}
		num := func(i int) int {
			if i >= len(f) {
				return 0
			}
			n, _ := strconv.Atoi(f[i])
			return n
		}
		bd := Binding{Name: f[1], prog: p, index: i}
		switch f[0] {
		case "a":
			bd.Kind, bd.Binding = VertexAttribute, num(2)
		case "v":
			bd.Kind = Varyings
		default:
			bd.Kind = map[string]BindingKind{"u": UniformBuffer, "s": ReadOnlyStorageBuffer, "b": StorageBuffer, "t": TextureBinding, "m": SamplerBinding}[f[0]]
			switch b {
			case SPIRV, WGSL:
				bd.Group, bd.Binding = num(2), num(3)
			case GLSL:
				bd.Binding = num(4)
			case MSL:
				bd.Binding = num(5)
			case GLSLES:
				bd.Binding = num(6)
			}
			bd.Size = num(7)
			if len(f) > 8 && f[8] != "" {
				bd.Fields, _ = parseFields(strings.Split(f[8], ","), 0)
			}
			if len(f) > 9 {
				bd.goType = f[9]
			}
		}
		out = append(out, bd)
	}
	return out, nil
}

// parseFields decodes the fields at depth from recs, the compiler's
// name/offset/size/stride/len/depth records, and returns the records
// that follow them.
func parseFields(recs []string, depth int) ([]Field, []string) {
	var out []Field
	for len(recs) > 0 {
		f := strings.Split(recs[0], "/")
		if len(f) != 6 {
			recs = recs[1:]
			continue
		}
		n := func(i int) int { v, _ := strconv.Atoi(f[i]); return v }
		if n(5) < depth {
			break
		}
		recs = recs[1:]
		fl := Field{Name: f[0], Offset: n(1), Size: n(2), Stride: n(3), Len: n(4)}
		fl.Fields, recs = parseFields(recs, depth+1)
		out = append(out, fl)
	}
	return out, recs
}

// Append appends to dst the contents of the buffer for the uniform
// struct parameter b, holding v, laid out the way the shader reads it,
// and returns the extended slice. v must have exactly the parameter's
// type. It appends b.Size bytes, with zeros in the padding.
func (b Binding) Append(dst []byte, v any) ([]byte, error) {
	if b.Kind != UniformBuffer && b.Kind != ReadOnlyStorageBuffer {
		return dst, errors.New("gpu: parameter " + b.Name + " is a " + b.Kind.String() + ", not a uniform struct")
	}
	if b.prog == nil || b.index >= len(b.prog.args) || b.index >= len(b.prog.params_) {
		return dst, errors.New("gpu: Append needs a Binding returned by Bindings")
	}
	if want := b.prog.params_[b.index]; want != nil && efaceType(v) != want {
		return dst, errors.New("gpu: parameter " + b.Name + " of " + b.prog.name + " needs a value of type " + b.goType)
	}
	start := len(dst)
	dst = append(dst, make([]byte, b.Size)...)
	block := dst[start:]
	src := efaceData(v)
	for _, sg := range b.prog.args[b.index].segs {
		copy(block[sg[1]:sg[1]+sg[2]], unsafe.Slice((*byte)(unsafe.Add(src, sg[0])), sg[2]))
	}
	return dst, nil
}

// efaceType returns the dynamic type of v.
func efaceType(v any) *abi.Type {
	return (*abi.EmptyInterface)(unsafe.Pointer(&v)).Type
}

// paramTypes returns the types of the parameters of the function held
// in fn.
func paramTypes(fn any) []*abi.Type {
	t := efaceType(fn)
	if t == nil || t.Kind() != abi.Func {
		return nil
	}
	return t.FuncType().InSlice()
}
