// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package fgogpu compiles ForGo GPU functions (//fgo:kernel,
// //fgo:vertex, //fgo:fragment) to GPU code.
//
// Lowering checks a type-checked function against the subset of Go that
// runs on a GPU and translates it, with every same-package function it
// calls, into one GPU IR (this file). Functions of other packages come
// from their export data, lowered once by the package that declares
// them (see library.go). Each backend (SPIR-V, MSL, GLSL,
// WGSL) is generated from that IR alone, so all of them see the same
// checked program.
package fgogpu

import (
	"go/constant"

	"cmd/compile/internal/syntax"
)

// Kind is the kind of a GPU type.
type Kind int

const (
	KBool    Kind = iota
	KInt          // 32-bit signed
	KUint         // 32-bit unsigned
	KFloat        // 32-bit float
	KVec          // Elem, N components
	KMat          // N×N float, by columns: N columns of type Elem
	KArray        // Elem, N elements
	KStruct       // Fields
	KBuffer       // storage buffer of Elem
	KTexture      // N: its TexDim
	KSampler      // N: 1 for a comparison sampler
)

// TexDim is the dimensionality of a texture type.
type TexDim int

const (
	Tex2D      TexDim = iota // gpu.Texture2D
	Tex2DArray               // gpu.Texture2DArray
	TexCube                  // gpu.TextureCube
	Tex3D                    // gpu.Texture3D
	TexDepth2D               // gpu.DepthTexture2D
)

// Type is a GPU type. Types are interned: equal types are the same
// pointer.
type Type struct {
	Kind   Kind
	Elem   *Type
	N      int
	Name   string // struct: the emitted name
	GoName string // struct: the Go name, for messages
	Key    string // struct: the fully qualified Go type, the same in every package
	Fields []*Field
}

// Field is a struct field.
type Field struct {
	Name string // the emitted name
	Type *Type
}

func (t *Type) IsScalar() bool { return t.Kind <= KFloat }
func (t *Type) IsNumeric() bool {
	return t.Kind == KInt || t.Kind == KUint || t.Kind == KFloat
}

// IsValue reports whether values of t can be held in variables.
func (t *Type) IsValue() bool { return t.Kind < KBuffer }

// Scalar returns t's scalar component type: t itself, or a vector's
// element type, or float for a matrix.
func (t *Type) Scalar() *Type {
	switch t.Kind {
	case KVec:
		return t.Elem
	case KMat:
		return tFloat
	}
	return t
}

var (
	tBool  = &Type{Kind: KBool}
	tInt   = &Type{Kind: KInt}
	tUint  = &Type{Kind: KUint}
	tFloat = &Type{Kind: KFloat}
	tTex   = &Type{Kind: KTexture, N: int(Tex2D)}
	tSamp  = &Type{Kind: KSampler}
	tCSamp = &Type{Kind: KSampler, N: 1}

	// texTypes holds the texture type of each TexDim.
	texTypes = [...]*Type{
		Tex2D:      tTex,
		Tex2DArray: {Kind: KTexture, N: int(Tex2DArray)},
		TexCube:    {Kind: KTexture, N: int(TexCube)},
		Tex3D:      {Kind: KTexture, N: int(Tex3D)},
		TexDepth2D: {Kind: KTexture, N: int(TexDepth2D)},
	}
)

// Dim returns the dimensionality of a texture type.
func (t *Type) Dim() TexDim { return TexDim(t.N) }

// Stage is the stage of a GPU entry point.
type Stage int

const (
	Kernel Stage = iota
	Vertex
	Fragment
)

func (s Stage) String() string {
	switch s {
	case Vertex:
		return "vertex"
	case Fragment:
		return "fragment"
	}
	return "kernel"
}

// Var is a local variable or parameter.
type Var struct {
	Name string // the emitted name, unique in its function
	Type *Type
	Res  *Resource // entry point resources (buffers, textures, samplers)

	// Shared marks a kernel's workgroup-shared variable (a gpu.Shared's
	// V). Its Name is unique in the module, because the SPIR-V, GLSL and
	// WGSL backends declare it at module scope.
	Shared bool
}

// ResKind is the kind of a Resource.
type ResKind int

const (
	RBuffer  ResKind = iota // storage buffer parameter
	RUniform                // read-only block holding one struct parameter
	RParams                 // a kernel's block of value parameters and buffer lengths
	RTexture
	RSampler
)

// Resource is something an entry point binds: a buffer, a uniform block,
// a texture or a sampler.
type Resource struct {
	Kind ResKind
	// Group and Binding are the descriptor set (bind group) and binding
	// number of the resource in SPIR-V and WGSL; GLSL uses Binding.
	Group, Binding int
	// Explicit reports whether the directive chose the binding, so
	// GLSL does not move a fragment shader's binding up by 8.
	Explicit bool
	// Slot is the resource's position among its entry point's
	// bindings, which the Metal argument table follows.
	Slot  int
	Var   *Var  // the parameter (nil for RParams)
	Type  *Type // RBuffer: element type; RUniform, RParams: block struct
	Index int   // RBuffer: its index among the buffers, for its length
	// Large marks a uniform struct too big for a uniform buffer
	// (maxUniformBlock), which is bound as a read-only storage buffer
	// with the std430 layout instead.
	Large bool

	// RTexture of a gpu.DepthTexture2D: whether the entry point compares
	// its depths (SampleCompare) or reads them. GLSL declares it as a
	// sampler2DShadow or a sampler2D accordingly, and it cannot be both.
	// Read of an RSampler: whether the entry point reads the depths of a
	// gpu.DepthTexture2D through it, which WebGPU allows only through a
	// non-filtering sampler.
	Compare, Read bool
}

// Std140 reports whether r is a uniform buffer with the std140 layout.
func (r *Resource) Std140() bool { return r.Kind == RUniform && !r.Large }

// Rules returns the layout rules of r's contents.
func (r *Resource) Rules() Rules {
	if r.Std140() {
		return Std140
	}
	return Std430
}

// InKind is the kind of an Input.
type InKind int

const (
	InParam     InKind = iota // a kernel value parameter: a field of the params block
	InUniform                 // a shader struct parameter: a uniform block
	InAttribute               // a vertex attribute
	InVarying                 // the fragment shader's varyings struct
)

// Input initializes an entry point's value parameter on entry.
type Input struct {
	Kind     InKind
	Var      *Var
	Location int       // InAttribute
	Field    int       // InParam: field index in the params block
	Res      *Resource // InUniform
}

// Func is a lowered function: an entry point or a helper it calls.
type Func struct {
	Name   string // the emitted name
	GoName string
	key    string // identifies the Go function (and type arguments) across packages
	pkg    string // the name of the Go function's package
	Params []*Var // helpers only
	Result *Type  // nil: no result
	Body   []Stmt

	// Entry points only.
	Entry     bool
	Stage     Stage
	Workgroup [3]int
	Inputs    []*Input
	Resources []*Resource
	Params_   *Resource // RParams, or nil
	Varying   *Type     // vertex: varyings it returns; fragment: varyings it reads
	Flat      []bool    // for each field of Varying, whether it is not interpolated
	Barrier   bool      // calls gpu.Barrier
	Shared    []*Var    // kernels: its workgroup-shared variables
	Helpers   []*Func   // every helper it reaches, callees first
	Structs   []*Type   // every struct type it uses, dependencies first
	Builtins  map[string]bool

	// Output is the struct a fragment shader returns, or nil when it
	// returns one color. Its gpu.Vec4[float32] fields are color outputs,
	// at locations 0, 1, ... in field order, and the field Depth, when
	// not -1, is the fragment's depth.
	Output *Type
	Depth  int
	// UNames names what the WGSL and MSL backends declare for the
	// std140 uniform buffers: the struct types with the std140
	// layout, by the struct they mirror, and the 16-byte wrappers
	// holding the elements of arrays whose stride is smaller.
	UNames map[*Type]UName
}

// UName names the std140 form of a type in a uniform buffer.
type UName struct {
	Struct string // a struct: its std140 form
	Load   string // a struct: the function converting that to the struct
	Wrap   string // an array element: the struct wrapping it
}

// Stmt is a statement.
type Stmt interface{ stmt() }

type (
	// Decl declares V, initialized to Init (or zero when nil).
	Decl struct {
		V    *Var
		Init Expr
	}
	// Assign stores RHS in the location LHS.
	Assign struct{ LHS, RHS Expr }
	// ExprStmt evaluates a call for its effects.
	ExprStmt struct{ X Expr }
	If       struct {
		Cond       Expr
		Then, Else []Stmt

		// kind names the Go statement the If comes from in uniformity
		// messages: "" for an if, "switch" for a switch's cases, and the
		// jumped-over statement for the guards structure adds.
		kind string
	}
	// Loop runs Body while Cond holds (always, when nil), then Post.
	// A continue runs Post.
	Loop struct {
		Cond Expr
		Post []Stmt
		Body []Stmt

		target *jumpTarget // the loop as a break or continue target
	}
	Block struct{ Body []Stmt }
	// Branch breaks out of or continues the innermost loop.
	Branch struct{ Break bool }
	// Return returns from the function. Vertex entry points return the
	// position and, when they have varyings, the varyings. Fragment
	// entry points return the color or their Output struct.
	Return struct{ Results []Expr }
)

func (*Decl) stmt()     {}
func (*Assign) stmt()   {}
func (*ExprStmt) stmt() {}
func (*If) stmt()       {}
func (*Loop) stmt()     {}
func (*Block) stmt()    {}
func (*Branch) stmt()   {}
func (*Return) stmt()   {}

// jump and switchRegion exist only while a function is lowered: lowering
// leaves a jump for every break and continue, and a switchRegion around
// each switch's cases, and structure (see control.go) rewrites them into
// the statements above before any backend sees the function.
type (
	// jump is a break (brk) or a continue of to.
	jump struct {
		to  *jumpTarget
		brk bool
	}
	// switchRegion is the lowered cases of the switch to, which a
	// break inside of them leaves.
	switchRegion struct {
		to   *jumpTarget
		Body []Stmt
	}
)

func (*jump) stmt()         {}
func (*switchRegion) stmt() {}

// Expr is an expression.
type Expr interface{ Type() *Type }

type (
	Const struct {
		T   *Type
		Val constant.Value // bool, int or float
	}
	Ref     struct{ V *Var }
	Builtin struct {
		Name string // GlobalInvocationID, LocalInvocationID, WorkgroupID, VertexIndex, InstanceIndex, FragCoord, FrontFacing
		T    *Type
	}
	Unary struct {
		Op syntax.Operator // Sub, Not, Xor
		X  Expr
	}
	Binary struct {
		Op   syntax.Operator
		X, Y Expr
		T    *Type
	}
	Conv struct {
		T *Type
		X Expr
	}
	// FieldOf selects a struct field or a vector component.
	// Swizzle reads the components Parts of the vector X, in order,
	// as a vector (v.ZYX()).
	Swizzle struct {
		X     Expr
		Parts []int
		T     *Type
	}
	FieldOf struct {
		X Expr
		I int
		T *Type
	}
	// Index indexes an array, a matrix's columns, or a buffer (X is a
	// Ref to the buffer parameter).
	Index struct {
		X, I Expr
		T    *Type
	}
	// Len is the length of a buffer parameter.
	Len  struct{ Buf *Var }
	Call struct {
		Fn   *Func
		Args []Expr
	}
	// Intrinsic is a gpu package function or a Vec or Mat method.
	Intrinsic struct {
		Name string
		Args []Expr
		T    *Type
	}
	// Composite builds a vector, matrix (from columns), array or struct
	// from all its elements.
	Composite struct {
		T     *Type
		Elems []Expr
	}
	Zero struct{ T *Type }
)

func (e *Const) Type() *Type     { return e.T }
func (e *Ref) Type() *Type       { return e.V.Type }
func (e *Builtin) Type() *Type   { return e.T }
func (e *Unary) Type() *Type     { return e.X.Type() }
func (e *Binary) Type() *Type    { return e.T }
func (e *Conv) Type() *Type      { return e.T }
func (e *FieldOf) Type() *Type   { return e.T }
func (e *Swizzle) Type() *Type   { return e.T }
func (e *Index) Type() *Type     { return e.T }
func (e *Len) Type() *Type       { return tInt }
func (e *Call) Type() *Type      { return e.Fn.Result }
func (e *Intrinsic) Type() *Type { return e.T }
func (e *Composite) Type() *Type { return e.T }
func (e *Zero) Type() *Type      { return e.T }

// Rules is a set of rules for laying out values in GPU memory.
type Rules int

const (
	// Std430 is the layout of storage buffers: std430 in SPIR-V and
	// GLSL, the storage address space in WGSL. The MSL backend
	// reproduces it with packed types and explicit padding.
	Std430 Rules = iota
	// Std140 is the layout of uniform buffers: std140 in SPIR-V and
	// GLSL, the uniform address space in WGSL. Array elements and
	// structs start at multiples of 16 bytes.
	Std140
)

// layout returns the size and alignment of t in GPU memory under the
// std430 rules.
func layout(t *Type) (size, align int) { return layoutOf(t, Std430) }

// layoutOf returns the size and alignment of t in GPU memory under the
// rules r.
func layoutOf(t *Type, r Rules) (size, align int) {
	switch t.Kind {
	case KBool, KInt, KUint, KFloat:
		return 4, 4
	case KVec:
		switch t.N {
		case 2:
			return 8, 8
		case 3:
			return 12, 16
		}
		return 16, 16
	case KMat:
		_, a := layout(t.Elem)
		if r == Std140 {
			a = roundUp(a, 16)
		}
		return t.N * matStride(t, r), a
	case KArray:
		st := strideOf(t.Elem, r)
		_, a := layoutOf(t.Elem, r)
		if r == Std140 {
			a = roundUp(a, 16)
		}
		return t.N * st, a
	case KStruct:
		off, al := 0, 4
		if r == Std140 {
			al = 16
		}
		for _, f := range t.Fields {
			s, a := layoutOf(f.Type, r)
			off = roundUp(off, a) + s
			al = max(al, a)
		}
		return roundUp(off, al), al
	}
	return 0, 4
}

// fieldOffsets returns the std430 offsets of t's fields.
func fieldOffsets(t *Type) []int { return fieldOffsetsOf(t, Std430) }

// fieldOffsetsOf returns the offsets of t's fields under the rules r.
func fieldOffsetsOf(t *Type, r Rules) []int {
	var offs []int
	off := 0
	for _, f := range t.Fields {
		s, a := layoutOf(f.Type, r)
		off = roundUp(off, a)
		offs = append(offs, off)
		off += s
	}
	return offs
}

// stride returns the distance between consecutive elements of type t in
// an array or buffer, under the std430 rules.
func stride(t *Type) int { return strideOf(t, Std430) }

// strideOf returns the distance between consecutive elements of type t
// in an array under the rules r.
func strideOf(t *Type, r Rules) int {
	s, a := layoutOf(t, r)
	s = roundUp(s, a)
	if r == Std140 {
		s = roundUp(s, 16)
	}
	return s
}

// matStride returns the distance between the columns of the matrix
// type t under the rules r: std140 starts each column at a multiple of
// 16 bytes, so only a Mat2 differs.
func matStride(t *Type, r Rules) int {
	s := stride(t.Elem)
	if r == Std140 {
		s = roundUp(s, 16)
	}
	return s
}

func roundUp(n, a int) int { return (n + a - 1) / a * a }

// colorLocation returns the color output location of field i of f's
// Output struct, or -1 for its depth field.
func (f *Func) colorLocation(i int) int {
	if i == f.Depth {
		return -1
	}
	if f.Depth >= 0 && i > f.Depth {
		return i - 1
	}
	return i
}
