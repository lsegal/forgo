// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"encoding/binary"
	"fmt"
	"go/constant"
	"math"
	"strings"

	"cmd/compile/internal/syntax"
)

// SPIRV returns f as a SPIR-V 1.3 module for Vulkan (little endian).
// Resources are in descriptor set 0, or 1 for a fragment shader.
//
// A vertex shader's clip space is the same on every backend: y points
// up, as in Metal, WebGPU and OpenGL, and z runs from 0 to w. Vulkan's y
// points down, so the SPIR-V negates the y of the position a vertex
// shader returns. Vulkan code that loads the module itself draws the
// image the right way up with an ordinary viewport, and must not also
// flip it with a viewport of negative height.
func SPIRV(f *Func) []byte {
	s := &spv{
		f:        f,
		next:     1,
		typeIDs:  map[string]uint32{},
		constIDs: map[string]uint32{},
		ptrIDs:   map[[2]uint32]uint32{},
		funcIDs:  map[*Func]uint32{},
		resVars:  map[*Resource]uint32{},
		builtins: map[string]uint32{},
		attrVars: map[int]uint32{},
		shared:   map[*Var]uint32{},
	}
	words := s.module()
	out := make([]byte, 4*len(words))
	for i, w := range words {
		binary.LittleEndian.PutUint32(out[4*i:], w)
	}
	return out
}

// SPIR-V opcodes, enumerants and GLSL.std.450 instructions used here.
const (
	opExtInst              = 12
	opExtInstImport        = 11
	opMemoryModel          = 14
	opEntryPoint           = 15
	opExecutionMode        = 16
	opCapability           = 17
	opTypeVoid             = 19
	opTypeBool             = 20
	opTypeInt              = 21
	opTypeFloat            = 22
	opTypeVector           = 23
	opTypeMatrix           = 24
	opTypeImage            = 25
	opTypeSampler          = 26
	opTypeSampledImage     = 27
	opTypeArray            = 28
	opTypeRuntimeArray     = 29
	opTypeStruct           = 30
	opTypePointer          = 32
	opTypeFunction         = 33
	opConstantTrue         = 41
	opConstantFalse        = 42
	opConstant             = 43
	opConstantNull         = 46
	opFunction             = 54
	opFunctionParameter    = 55
	opFunctionEnd          = 56
	opFunctionCall         = 57
	opVariable             = 59
	opLoad                 = 61
	opStore                = 62
	opAccessChain          = 65
	opDecorate             = 71
	opMemberDecorate       = 72
	opVectorShuffle        = 79
	opCompositeConstruct   = 80
	opCompositeExtract     = 81
	opCompositeInsert      = 82
	opSampledImage         = 86
	opImageSampleImplicit  = 87
	opImageSampleExplicit  = 88
	opImageSampleDrefImpl  = 89
	opImageSampleDrefExpl  = 90
	opImageFetch           = 95
	opImageQuerySizeLod    = 103
	opConvertFToU          = 109
	opConvertFToS          = 110
	opConvertSToF          = 111
	opConvertUToF          = 112
	opBitcast              = 124
	opSNegate              = 126
	opFNegate              = 127
	opIAdd                 = 128
	opFAdd                 = 129
	opISub                 = 130
	opFSub                 = 131
	opIMul                 = 132
	opFMul                 = 133
	opUDiv                 = 134
	opSDiv                 = 135
	opFDiv                 = 136
	opUMod                 = 137
	opSRem                 = 138
	opFMod                 = 141
	opVectorTimesScalar    = 142
	opTranspose            = 84
	opMatrixTimesVector    = 145
	opMatrixTimesMatrix    = 146
	opDot                  = 148
	opLogicalEqual         = 164
	opLogicalNotEqual      = 165
	opLogicalNot           = 168
	opSelect               = 169
	opIEqual               = 170
	opINotEqual            = 171
	opUGreaterThan         = 172
	opSGreaterThan         = 173
	opUGreaterThanEqual    = 174
	opSGreaterThanEqual    = 175
	opULessThan            = 176
	opSLessThan            = 177
	opULessThanEqual       = 178
	opSLessThanEqual       = 179
	opFOrdEqual            = 180
	opFUnordNotEqual       = 183
	opFOrdLessThan         = 184
	opFOrdGreaterThan      = 186
	opFOrdLessThanEqual    = 188
	opFOrdGreaterThanEqual = 190
	opShiftRightLogical    = 194
	opShiftRightArithmetic = 195
	opShiftLeftLogical     = 196
	opBitwiseOr            = 197
	opBitwiseXor           = 198
	opBitwiseAnd           = 199
	opNot                  = 200
	opControlBarrier       = 224
	opAtomicIAdd           = 234
	opPhi                  = 245
	opLoopMerge            = 246
	opSelectionMerge       = 247
	opLabel                = 248
	opBranch               = 249
	opBranchConditional    = 250
	opDPdx                 = 207
	opDPdy                 = 208
	opFwidth               = 209
	opKill                 = 252
	opReturn               = 253
	opReturnValue          = 254
	opUnreachable          = 255

	decBlock         = 2
	decColMajor      = 5
	decArrayStride   = 6
	decMatrixStride  = 7
	decBuiltIn       = 11
	decFlat          = 14
	decNonWritable   = 24
	decLocation      = 30
	decBinding       = 33
	decDescriptorSet = 34
	decOffset        = 35

	scUniformConstant = 0
	scInput           = 1
	scUniform         = 2
	scOutput          = 3
	scWorkgroup       = 4
	scFunction        = 7
	scStorageBuffer   = 12

	glslRoundEven     = 2
	glslTrunc         = 3
	glslFAbs          = 4
	glslSAbs          = 5
	glslFSign         = 6
	glslFloor         = 8
	glslCeil          = 9
	glslFract         = 10
	glslSin           = 13
	glslCos           = 14
	glslTan           = 15
	glslAsin          = 16
	glslAcos          = 17
	glslAtan          = 18
	glslSinh          = 19
	glslCosh          = 20
	glslTanh          = 21
	glslAtan2         = 25
	glslPow           = 26
	glslExp           = 27
	glslLog           = 28
	glslExp2          = 29
	glslLog2          = 30
	glslSqrt          = 31
	glslInverseSqrt   = 32
	glslDeterminant   = 33
	glslMatrixInverse = 34
	glslFMin          = 37
	glslUMin          = 38
	glslSMin          = 39
	glslFMax          = 40
	glslUMax          = 41
	glslSMax          = 42
	glslFClamp        = 43
	glslUClamp        = 44
	glslSClamp        = 45
	glslFMix          = 46
	glslStep          = 48
	glslLength        = 66
	glslDistance      = 67
	glslCross         = 68
	glslNormalize     = 69
	glslReflect       = 71
)

type spv struct {
	f    *Func
	next uint32

	annot, types, funcs []uint32
	iface               []uint32
	glsl                uint32

	typeIDs  map[string]uint32
	constIDs map[string]uint32
	ptrIDs   map[[2]uint32]uint32
	funcIDs  map[*Func]uint32
	resVars  map[*Resource]uint32
	builtins map[string]uint32
	attrVars map[int]uint32
	varyVars []uint32
	posVar   uint32
	colorVar uint32
	outVars  []uint32 // the fragment Output's fields
	params   uint32   // the params block variable
	shared   map[*Var]uint32

	imageQuery bool // uses OpImageQuerySizeLod, which needs the ImageQuery capability

	// The function being emitted.
	cur        *Func
	vars       []uint32 // its OpVariable instructions
	body       []uint32
	label      uint32 // the current block
	terminated bool
	varPtr     map[*Var]uint32
	loops      []loopTarget
}

type loopTarget struct{ merge, cont uint32 }

func (s *spv) id() uint32 {
	n := s.next
	s.next++
	return n
}

func emit(buf *[]uint32, opcode int, operands ...uint32) {
	*buf = append(*buf, uint32(len(operands)+1)<<16|uint32(opcode))
	*buf = append(*buf, operands...)
}

func strWords(str string) []uint32 {
	b := append([]byte(str), 0)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	w := make([]uint32, len(b)/4)
	for i := range w {
		w[i] = binary.LittleEndian.Uint32(b[4*i:])
	}
	return w
}

// Types.

func (s *spv) typeOnce(key string, mk func(id uint32)) uint32 {
	if id, ok := s.typeIDs[key]; ok {
		return id
	}
	id := s.id()
	s.typeIDs[key] = id
	mk(id)
	return id
}

func (s *spv) void() uint32 {
	return s.typeOnce("void", func(id uint32) { emit(&s.types, opTypeVoid, id) })
}

// typ returns the plain type of t, for values and Function variables.
func (s *spv) typ(t *Type) uint32 { return s.typeIn(t, layPlain) }

// ltyp returns t's explicitly laid out type, for storage buffers.
func (s *spv) ltyp(t *Type) uint32 { return s.typeIn(t, lay430) }

// utyp returns t's type laid out by the std140 rules, for uniform
// buffers.
func (s *spv) utyp(t *Type) uint32 { return s.typeIn(t, lay140) }

// typeOf returns t's laid-out type (std430) if laid, else its plain type.
func (s *spv) typeOf(t *Type, laid bool) uint32 {
	if laid {
		return s.ltyp(t)
	}
	return s.typ(t)
}

// layMode is whether a SPIR-V type carries explicit layout decorations,
// and by which rules.
type layMode int

const (
	layPlain layMode = iota
	lay430
	lay140
)

func (m layMode) key() string { return [...]string{"", "laid ", "std140 "}[m] }

func (m layMode) rules() Rules {
	if m == lay140 {
		return Std140
	}
	return Std430
}

func (s *spv) typeIn(t *Type, m layMode) uint32 {
	switch t.Kind {
	case KBool:
		return s.typeOnce("bool", func(id uint32) { emit(&s.types, opTypeBool, id) })
	case KInt:
		return s.typeOnce("int", func(id uint32) { emit(&s.types, opTypeInt, id, 32, 1) })
	case KUint:
		return s.typeOnce("uint", func(id uint32) { emit(&s.types, opTypeInt, id, 32, 0) })
	case KFloat:
		return s.typeOnce("float", func(id uint32) { emit(&s.types, opTypeFloat, id, 32) })
	case KVec:
		elem := s.typ(t.Elem)
		return s.typeOnce(typeKey(t), func(id uint32) { emit(&s.types, opTypeVector, id, elem, uint32(t.N)) })
	case KMat:
		col := s.typ(t.Elem)
		return s.typeOnce(typeKey(t), func(id uint32) { emit(&s.types, opTypeMatrix, id, col, uint32(t.N)) })
	case KArray:
		elem := s.typeIn(t.Elem, m)
		n := s.constUint(uint32(t.N))
		key := m.key() + typeKey(t)
		return s.typeOnce(key, func(id uint32) {
			emit(&s.types, opTypeArray, id, elem, n)
			if m != layPlain {
				emit(&s.annot, opDecorate, id, decArrayStride, uint32(strideOf(t.Elem, m.rules())))
			}
		})
	case KStruct:
		key := m.key() + typeKey(t)
		var members []uint32
		for _, f := range t.Fields {
			members = append(members, s.typeIn(f.Type, m))
		}
		return s.typeOnce(key, func(id uint32) {
			emit(&s.types, opTypeStruct, append([]uint32{id}, members...)...)
			if m != layPlain {
				for i, off := range fieldOffsetsOf(t, m.rules()) {
					s.memberLayout(id, uint32(i), off, t.Fields[i].Type, m.rules())
				}
			}
		})
	case KTexture:
		f := s.typ(tFloat)
		// Dim 2D, 3D or Cube; Depth; Arrayed.
		dim, depth, arrayed := uint32(1), uint32(0), uint32(0)
		switch t.Dim() {
		case Tex2DArray:
			arrayed = 1
		case TexCube:
			dim = 3
		case Tex3D:
			dim = 2
		case TexDepth2D:
			depth = 1
		}
		return s.typeOnce(typeKey(t), func(id uint32) {
			// Sampled Type, Dim, Depth, Arrayed, MS 0, Sampled 1, Format Unknown
			emit(&s.types, opTypeImage, id, f, dim, depth, arrayed, 0, 1, 0)
		})
	case KSampler:
		return s.typeOnce("sampler", func(id uint32) { emit(&s.types, opTypeSampler, id) })
	}
	panic(fmt.Sprintf("fgogpu: no SPIR-V type for %v", t.Kind))
}

func (s *spv) memberLayout(st, i uint32, off int, t *Type, r Rules) {
	emit(&s.annot, opMemberDecorate, st, i, decOffset, uint32(off))
	inner := t
	for inner.Kind == KArray {
		inner = inner.Elem
	}
	if inner.Kind == KMat {
		emit(&s.annot, opMemberDecorate, st, i, decColMajor)
		emit(&s.annot, opMemberDecorate, st, i, decMatrixStride, uint32(matStride(inner, r)))
	}
}

func isAggregate(t *Type) bool { return t.Kind == KArray || t.Kind == KStruct }

func (s *spv) ptr(sc, t uint32) uint32 {
	k := [2]uint32{sc, t}
	if id, ok := s.ptrIDs[k]; ok {
		return id
	}
	id := s.id()
	s.ptrIDs[k] = id
	emit(&s.types, opTypePointer, id, sc, t)
	return id
}

// Constants.

func (s *spv) constOnce(key string, mk func(id uint32)) uint32 {
	if id, ok := s.constIDs[key]; ok {
		return id
	}
	id := s.id()
	s.constIDs[key] = id
	mk(id)
	return id
}

func (s *spv) constUint(v uint32) uint32 {
	t := s.typ(tUint)
	return s.constOnce(fmt.Sprintf("uint %d", v), func(id uint32) { emit(&s.types, opConstant, t, id, v) })
}

func (s *spv) constInt(v int32) uint32 {
	t := s.typ(tInt)
	return s.constOnce(fmt.Sprintf("int %d", v), func(id uint32) { emit(&s.types, opConstant, t, id, uint32(v)) })
}

func (s *spv) constBool(v bool) uint32 {
	t := s.typ(tBool)
	return s.constOnce(fmt.Sprint("bool ", v), func(id uint32) {
		if v {
			emit(&s.types, opConstantTrue, t, id)
		} else {
			emit(&s.types, opConstantFalse, t, id)
		}
	})
}

func (s *spv) constant(t *Type, v constant.Value) uint32 {
	switch t.Kind {
	case KBool:
		return s.constBool(constant.BoolVal(v))
	case KInt:
		n, _ := constant.Int64Val(constant.ToInt(v))
		return s.constInt(int32(n))
	case KUint:
		n, _ := constant.Uint64Val(constant.ToInt(v))
		return s.constUint(uint32(n))
	case KFloat:
		f, _ := constant.Float64Val(constant.ToFloat(v))
		bits := math.Float32bits(float32(f))
		ft := s.typ(tFloat)
		return s.constOnce(fmt.Sprintf("float %#x", bits), func(id uint32) { emit(&s.types, opConstant, ft, id, bits) })
	}
	panic("fgogpu: bad constant")
}

func (s *spv) null(t uint32) uint32 {
	return s.constOnce(fmt.Sprintf("null %d", t), func(id uint32) { emit(&s.types, opConstantNull, t, id) })
}

// Module.

func (s *spv) global(sc, t uint32) uint32 {
	id := s.id()
	emit(&s.types, opVariable, s.ptr(sc, t), id, sc)
	if sc == scInput || sc == scOutput {
		s.iface = append(s.iface, id)
	}
	return id
}

func (s *spv) module() []uint32 {
	f := s.f
	s.glsl = s.id()
	bind := func(v uint32, r *Resource) {
		emit(&s.annot, opDecorate, v, decDescriptorSet, uint32(r.Group))
		emit(&s.annot, opDecorate, v, decBinding, uint32(r.Binding))
	}
	for _, r := range f.Resources {
		switch r.Kind {
		case RBuffer:
			rt := s.id()
			elem := s.ltyp(r.Type)
			emit(&s.types, opTypeRuntimeArray, rt, elem)
			emit(&s.annot, opDecorate, rt, decArrayStride, uint32(stride(r.Type)))
			blk := s.id()
			emit(&s.types, opTypeStruct, blk, rt)
			emit(&s.annot, opDecorate, blk, decBlock)
			s.memberLayout(blk, 0, 0, r.Type, Std430)
			v := s.global(scStorageBuffer, blk)
			if f.Stage == Vertex {
				// Vertex shaders only read buffers (see checkVertexStores),
				// which Vulkan requires unless vertexPipelineStoresAndAtomics
				// is enabled.
				emit(&s.annot, opDecorate, v, decNonWritable)
			}
			bind(v, r)
			s.resVars[r] = v
		case RUniform:
			blk := s.id()
			if r.Large {
				emit(&s.types, opTypeStruct, blk, s.ltyp(r.Type))
			} else {
				emit(&s.types, opTypeStruct, blk, s.utyp(r.Type))
			}
			emit(&s.annot, opDecorate, blk, decBlock)
			s.memberLayout(blk, 0, 0, r.Type, r.Rules())
			var v uint32
			if r.Large {
				v = s.global(scStorageBuffer, blk)
				emit(&s.annot, opDecorate, v, decNonWritable)
			} else {
				v = s.global(scUniform, blk)
			}
			bind(v, r)
			s.resVars[r] = v
		case RTexture, RSampler:
			v := s.global(scUniformConstant, s.typ(r.Var.Type))
			bind(v, r)
			s.resVars[r] = v
		}
	}
	if p := f.Params_; p != nil {
		blk := s.id()
		var members []uint32
		for _, fl := range p.Type.Fields {
			members = append(members, s.ltyp(fl.Type))
		}
		emit(&s.types, opTypeStruct, append([]uint32{blk}, members...)...)
		emit(&s.annot, opDecorate, blk, decBlock)
		for i, off := range fieldOffsets(p.Type) {
			s.memberLayout(blk, uint32(i), off, p.Type.Fields[i].Type, Std430)
		}
		s.params = s.global(scStorageBuffer, blk)
		emit(&s.annot, opDecorate, s.params, decNonWritable)
		bind(s.params, p)
	}
	for _, in := range f.Inputs {
		switch in.Kind {
		case InAttribute:
			v := s.global(scInput, s.typ(in.Var.Type))
			emit(&s.annot, opDecorate, v, decLocation, uint32(in.Location))
			s.attrVars[in.Location] = v
		case InVarying:
			for i, fl := range f.Varying.Fields {
				v := s.global(scInput, s.typ(fl.Type))
				emit(&s.annot, opDecorate, v, decLocation, uint32(i))
				if f.Flat[i] {
					emit(&s.annot, opDecorate, v, decFlat)
				}
				s.varyVars = append(s.varyVars, v)
			}
		}
	}
	for _, v := range f.Shared {
		s.shared[v] = s.global(scWorkgroup, s.typ(v.Type))
	}
	vec4 := s.typ(&Type{Kind: KVec, Elem: tFloat, N: 4})
	switch f.Stage {
	case Vertex:
		s.posVar = s.global(scOutput, vec4)
		emit(&s.annot, opDecorate, s.posVar, decBuiltIn, 0) // Position
		if f.Varying != nil {
			for i, fl := range f.Varying.Fields {
				v := s.global(scOutput, s.typ(fl.Type))
				emit(&s.annot, opDecorate, v, decLocation, uint32(i))
				if f.Flat[i] {
					emit(&s.annot, opDecorate, v, decFlat)
				}
				s.varyVars = append(s.varyVars, v)
			}
		}
	case Fragment:
		if f.Output == nil {
			s.colorVar = s.global(scOutput, vec4)
			emit(&s.annot, opDecorate, s.colorVar, decLocation, 0)
			break
		}
		for i, fl := range f.Output.Fields {
			v := s.global(scOutput, s.typ(fl.Type))
			if n := f.colorLocation(i); n >= 0 {
				emit(&s.annot, opDecorate, v, decLocation, uint32(n))
			} else {
				emit(&s.annot, opDecorate, v, decBuiltIn, 22) // FragDepth
			}
			s.outVars = append(s.outVars, v)
		}
	}

	// Function ids first, so calls can refer to them.
	for _, h := range f.Helpers {
		s.funcIDs[h] = s.id()
	}
	s.funcIDs[f] = s.id()
	for _, h := range f.Helpers {
		s.function(h)
	}
	s.function(f)

	var head []uint32
	emit(&head, opCapability, 1) // Shader
	if s.imageQuery {
		emit(&head, opCapability, 50) // ImageQuery
	}
	emit(&head, opExtInstImport, append([]uint32{s.glsl}, strWords("GLSL.std.450")...)...)
	emit(&head, opMemoryModel, 0, 1) // Logical GLSL450
	model := map[Stage]uint32{Kernel: 5, Vertex: 0, Fragment: 4}[f.Stage]
	ep := append([]uint32{model, s.funcIDs[f]}, strWords(f.Name)...)
	emit(&head, opEntryPoint, append(ep, s.iface...)...)
	switch f.Stage {
	case Kernel:
		emit(&head, opExecutionMode, s.funcIDs[f], 17, uint32(f.Workgroup[0]), uint32(f.Workgroup[1]), uint32(f.Workgroup[2]))
	case Fragment:
		emit(&head, opExecutionMode, s.funcIDs[f], 7) // OriginUpperLeft
		if f.Depth >= 0 {
			emit(&head, opExecutionMode, s.funcIDs[f], 12) // DepthReplacing
		}
	}
	words := []uint32{0x07230203, 0x00010300, 0, s.next, 0}
	words = append(words, head...)
	words = append(words, s.annot...)
	words = append(words, s.types...)
	words = append(words, s.funcs...)
	return words
}

// Functions.

func (s *spv) function(g *Func) {
	s.cur = g
	s.vars = nil
	s.body = nil
	s.varPtr = map[*Var]uint32{}
	s.terminated = false
	res := s.void()
	if g.Result != nil {
		res = s.typ(g.Result)
	}
	var ptypes []uint32
	for _, p := range g.Params {
		ptypes = append(ptypes, s.typ(p.Type))
	}
	ft := s.typeOnce(fmt.Sprint("func ", res, ptypes), func(id uint32) {
		emit(&s.types, opTypeFunction, append([]uint32{id, res}, ptypes...)...)
	})
	var head []uint32
	emit(&head, opFunction, res, s.funcIDs[g], 0, ft)
	var pids []uint32
	for _, p := range g.Params {
		pid := s.id()
		pids = append(pids, pid)
		emit(&head, opFunctionParameter, s.typ(p.Type), pid)
	}
	entry := s.id()
	s.label = entry
	for i, p := range g.Params {
		emit(&s.body, opStore, s.local(p), pids[i])
	}
	if g.Entry {
		s.prologue(g)
	}
	s.stmts(g.Body)
	if !s.terminated {
		if g.Result == nil {
			emit(&s.body, opReturn)
		} else {
			emit(&s.body, opUnreachable)
		}
	}
	s.funcs = append(s.funcs, head...)
	emit(&s.funcs, opLabel, entry)
	s.funcs = append(s.funcs, s.vars...)
	s.funcs = append(s.funcs, s.body...)
	emit(&s.funcs, opFunctionEnd)
}

// local returns the Function variable holding v.
func (s *spv) local(v *Var) uint32 {
	if p, ok := s.varPtr[v]; ok {
		return p
	}
	p := s.id()
	emit(&s.vars, opVariable, s.ptr(scFunction, s.typ(v.Type)), p, scFunction)
	s.varPtr[v] = p
	return p
}

func (s *spv) temp(t *Type) uint32 { return s.local(&Var{Type: t}) }

func (s *spv) prologue(f *Func) {
	for _, in := range f.Inputs {
		var val uint32
		switch in.Kind {
		case InParam:
			fl := f.Params_.Type.Fields[in.Field]
			p := s.chain(scStorageBuffer, s.ltyp(fl.Type), s.params, s.constUint(uint32(in.Field)))
			val = s.fromLayout(s.load(s.ltyp(fl.Type), p), fl.Type)
		case InUniform:
			if in.Res.Large {
				p := s.chain(scStorageBuffer, s.ltyp(in.Var.Type), s.resVars[in.Res], s.constUint(0))
				val = s.fromLayout(s.load(s.ltyp(in.Var.Type), p), in.Var.Type)
				break
			}
			p := s.chain(scUniform, s.utyp(in.Var.Type), s.resVars[in.Res], s.constUint(0))
			val = s.relayout(s.load(s.utyp(in.Var.Type), p), in.Var.Type, lay140, layPlain)
		case InAttribute:
			val = s.load(s.typ(in.Var.Type), s.attrVars[in.Location])
		case InVarying:
			var parts []uint32
			for i, fl := range f.Varying.Fields {
				parts = append(parts, s.load(s.typ(fl.Type), s.varyVars[i]))
			}
			val = s.op(opCompositeConstruct, s.typ(f.Varying), parts...)
		}
		emit(&s.body, opStore, s.local(in.Var), val)
	}
}

// op emits an instruction with a result type and id, and returns the id.
func (s *spv) op(opcode int, typ uint32, operands ...uint32) uint32 {
	id := s.id()
	emit(&s.body, opcode, append([]uint32{typ, id}, operands...)...)
	return id
}

func (s *spv) load(t, p uint32) uint32 { return s.op(opLoad, t, p) }

func (s *spv) chain(sc, elem, base uint32, idx ...uint32) uint32 {
	return s.op(opAccessChain, s.ptr(sc, elem), append([]uint32{base}, idx...)...)
}

// fromLayout converts v, a value of t's laid-out type, to t's plain type.
func (s *spv) fromLayout(v uint32, t *Type) uint32 { return s.relayout(v, t, lay430, layPlain) }

// toLayout converts v, a value of t's plain type, to t's laid-out type.
func (s *spv) toLayout(v uint32, t *Type) uint32 { return s.relayout(v, t, layPlain, lay430) }

// relayout converts v, a value of t's type in mode from, to t's type in
// mode to.
func (s *spv) relayout(v uint32, t *Type, from, to layMode) uint32 {
	if !isAggregate(t) {
		return v
	}
	var parts []uint32
	switch t.Kind {
	case KArray:
		for i := range t.N {
			e := s.op(opCompositeExtract, s.typeIn(t.Elem, from), v, uint32(i))
			parts = append(parts, s.relayout(e, t.Elem, from, to))
		}
	case KStruct:
		for i, f := range t.Fields {
			e := s.op(opCompositeExtract, s.typeIn(f.Type, from), v, uint32(i))
			parts = append(parts, s.relayout(e, f.Type, from, to))
		}
	}
	return s.op(opCompositeConstruct, s.typeIn(t, to), parts...)
}

// Statements.

func (s *spv) newBlock(label uint32) {
	emit(&s.body, opLabel, label)
	s.label = label
	s.terminated = false
}

func (s *spv) branch(to uint32) {
	if !s.terminated {
		emit(&s.body, opBranch, to)
		s.terminated = true
	}
}

func (s *spv) stmts(list []Stmt) {
	for _, st := range list {
		if s.terminated {
			return // unreachable
		}
		s.stmt(st)
	}
}

func (s *spv) stmt(st Stmt) {
	switch st := st.(type) {
	case *Decl:
		p := s.local(st.V)
		var v uint32
		if st.Init != nil {
			v = s.expr(st.Init)
		} else {
			v = s.null(s.typ(st.V.Type))
		}
		emit(&s.body, opStore, p, v)
	case *Assign:
		v := s.expr(st.RHS)
		p, sc := s.lvalue(st.LHS)
		if sc == scStorageBuffer {
			v = s.toLayout(v, st.LHS.Type())
		}
		emit(&s.body, opStore, p, v)
	case *ExprStmt:
		s.expr(st.X)
	case *Block:
		s.stmts(st.Body)
	case *If:
		c := s.expr(st.Cond)
		then, merge := s.id(), s.id()
		els := merge
		if len(st.Else) > 0 {
			els = s.id()
		}
		emit(&s.body, opSelectionMerge, merge, 0)
		emit(&s.body, opBranchConditional, c, then, els)
		s.terminated = true
		s.newBlock(then)
		s.stmts(st.Then)
		s.branch(merge)
		if len(st.Else) > 0 {
			s.newBlock(els)
			s.stmts(st.Else)
			s.branch(merge)
		}
		s.newBlock(merge)
		if !s.reachable(merge) {
			emit(&s.body, opUnreachable)
			s.terminated = true
		}
	case *Loop:
		header, body, cont, merge := s.id(), s.id(), s.id(), s.id()
		s.branch(header)
		s.newBlock(header)
		emit(&s.body, opLoopMerge, merge, cont, 0)
		if st.Cond != nil {
			cond := s.id()
			emit(&s.body, opBranch, cond)
			s.newBlock(cond)
			c := s.expr(st.Cond)
			emit(&s.body, opBranchConditional, c, body, merge)
		} else {
			emit(&s.body, opBranch, body)
		}
		s.terminated = true
		s.newBlock(body)
		s.loops = append(s.loops, loopTarget{merge, cont})
		s.stmts(st.Body)
		s.branch(cont)
		s.loops = s.loops[:len(s.loops)-1]
		s.newBlock(cont)
		s.stmts(st.Post)
		s.branch(header)
		s.newBlock(merge)
		if !s.reachable(merge) {
			emit(&s.body, opUnreachable)
			s.terminated = true
		}
	case *Branch:
		t := s.loops[len(s.loops)-1]
		if st.Break {
			s.branch(t.merge)
		} else {
			s.branch(t.cont)
		}
	case *Return:
		s.ret(st)
	}
}

// reachable reports whether any emitted branch targets label.
func (s *spv) reachable(label uint32) bool {
	b := s.body
	for i := 0; i < len(b); {
		n := int(b[i] >> 16)
		op := int(b[i] & 0xffff)
		if n == 0 {
			break
		}
		switch op {
		case opBranch:
			if b[i+1] == label {
				return true
			}
		case opBranchConditional:
			if b[i+2] == label || b[i+3] == label {
				return true
			}
		}
		i += n
	}
	return false
}

func (s *spv) ret(st *Return) {
	g := s.cur
	switch {
	case !g.Entry:
		if len(st.Results) == 0 {
			emit(&s.body, opReturn)
		} else {
			emit(&s.body, opReturnValue, s.expr(st.Results[0]))
		}
	case g.Stage == Vertex:
		pos := s.flipY(s.expr(st.Results[0]))
		var vary uint32
		if g.Varying != nil {
			vary = s.expr(st.Results[1])
		}
		emit(&s.body, opStore, s.posVar, pos)
		if g.Varying != nil {
			for i, fl := range g.Varying.Fields {
				emit(&s.body, opStore, s.varyVars[i], s.op(opCompositeExtract, s.typ(fl.Type), vary, uint32(i)))
			}
		}
		emit(&s.body, opReturn)
	case g.Stage == Fragment && g.Output != nil:
		out := s.expr(st.Results[0])
		for i, fl := range g.Output.Fields {
			emit(&s.body, opStore, s.outVars[i], s.op(opCompositeExtract, s.typ(fl.Type), out, uint32(i)))
		}
		emit(&s.body, opReturn)
	case g.Stage == Fragment:
		emit(&s.body, opStore, s.colorVar, s.expr(st.Results[0]))
		emit(&s.body, opReturn)
	default:
		emit(&s.body, opReturn)
	}
	s.terminated = true
}

// flipY returns the clip-space position pos, a vec4, with its y negated,
// turning the y-up clip space of the other backends into Vulkan's y-down
// one (see SPIRV).
func (s *spv) flipY(pos uint32) uint32 {
	f32 := s.typ(tFloat)
	y := s.op(opCompositeExtract, f32, pos, 1)
	return s.op(opCompositeInsert, s.typ(&Type{Kind: KVec, Elem: tFloat, N: 4}), s.op(opFNegate, f32, y), pos, 1)
}

// Expressions.

// lvalue returns a pointer to the location e and its storage class.
// Only StorageBuffer storage holds laid-out types.
func (s *spv) lvalue(e Expr) (uint32, uint32) {
	switch e := e.(type) {
	case *Ref:
		if e.V.Shared {
			return s.shared[e.V], scWorkgroup
		}
		return s.local(e.V), scFunction
	case *FieldOf:
		base, sc := s.lvalue(e.X)
		return s.chain(sc, s.typeOf(e.T, sc == scStorageBuffer), base, s.constUint(uint32(e.I))), sc
	case *Index:
		if r, ok := e.X.(*Ref); ok && r.V.Res != nil {
			i := s.expr(e.I)
			return s.chain(scStorageBuffer, s.ltyp(e.T), s.resVars[r.V.Res], s.constUint(0), i), scStorageBuffer
		}
		base, sc := s.lvalue(e.X)
		i := s.expr(e.I)
		return s.chain(sc, s.typeOf(e.T, sc == scStorageBuffer), base, i), sc
	}
	// Not addressable: materialize it.
	p := s.temp(e.Type())
	emit(&s.body, opStore, p, s.expr(e))
	return p, scFunction
}

func addressable(e Expr) bool {
	switch e := e.(type) {
	case *Ref:
		return true
	case *FieldOf:
		return addressable(e.X)
	case *Index:
		if r, ok := e.X.(*Ref); ok && r.V.Res != nil {
			return true
		}
		return addressable(e.X)
	}
	return false
}

func (s *spv) expr(e Expr) uint32 {
	switch e := e.(type) {
	case *Const:
		return s.constant(e.T, e.Val)
	case *Zero:
		return s.null(s.typ(e.T))
	case *Ref:
		p, _ := s.lvalue(e)
		return s.load(s.typ(e.V.Type), p)
	case *Builtin:
		return s.builtin(e)
	case *FieldOf:
		if !addressable(e) {
			return s.op(opCompositeExtract, s.typ(e.T), s.expr(e.X), uint32(e.I))
		}
		return s.loadLvalue(e)
	case *Index:
		return s.loadLvalue(e)
	case *Len:
		p := s.chain(scStorageBuffer, s.typ(tUint), s.params, s.constUint(uint32(e.Buf.Res.Index)))
		return s.op(opBitcast, s.typ(tInt), s.load(s.typ(tUint), p))
	case *Unary:
		x := s.expr(e.X)
		t := s.typ(e.Type())
		switch e.Op {
		case syntax.Sub:
			if e.Type().Scalar().Kind == KFloat {
				return s.op(opFNegate, t, x)
			}
			return s.op(opSNegate, t, x)
		case syntax.Not:
			return s.op(opLogicalNot, t, x)
		case syntax.Xor:
			return s.op(opNot, t, x)
		}
	case *Binary:
		return s.binary(e)
	case *Conv:
		return s.conv(e.T, e.X.Type(), s.expr(e.X))
	case *Swizzle:
		x := s.expr(e.X)
		operands := []uint32{x, x}
		for _, i := range e.Parts {
			operands = append(operands, uint32(i))
		}
		return s.op(opVectorShuffle, s.typ(e.T), operands...)
	case *Call:
		var args []uint32
		for _, a := range e.Args {
			args = append(args, s.expr(a))
		}
		res := s.void()
		if e.Fn.Result != nil {
			res = s.typ(e.Fn.Result)
		}
		return s.op(opFunctionCall, res, append([]uint32{s.funcIDs[e.Fn]}, args...)...)
	case *Composite:
		var parts []uint32
		for _, el := range e.Elems {
			parts = append(parts, s.expr(el))
		}
		return s.op(opCompositeConstruct, s.typ(e.T), parts...)
	case *Intrinsic:
		return s.intrinsic(e)
	}
	panic(fmt.Sprintf("fgogpu: no SPIR-V for %T", e))
}

func (s *spv) loadLvalue(e Expr) uint32 {
	p, sc := s.lvalue(e)
	laid := sc == scStorageBuffer
	v := s.load(s.typeOf(e.Type(), laid), p)
	if laid {
		v = s.fromLayout(v, e.Type())
	}
	return v
}

func (s *spv) builtin(e *Builtin) uint32 {
	t := s.typ(e.T)
	vt := t
	if e.Name == "VertexIndex" || e.Name == "InstanceIndex" {
		vt = s.typ(tInt)
	}
	v, ok := s.builtins[e.Name]
	if !ok {
		v = s.global(scInput, vt)
		b := map[string]uint32{"GlobalInvocationID": 28, "LocalInvocationID": 27, "WorkgroupID": 26, "VertexIndex": 42, "InstanceIndex": 43, "FragCoord": 15, "FrontFacing": 17}[e.Name]
		emit(&s.annot, opDecorate, v, decBuiltIn, b)
		s.builtins[e.Name] = v
	}
	x := s.load(vt, v)
	if vt != t {
		x = s.op(opBitcast, t, x)
	}
	return x
}

func (s *spv) conv(to, from *Type, x uint32) uint32 {
	t := s.typ(to)
	// Vector conversions convert each component, with the same opcodes.
	tk, fk := to.Scalar().Kind, from.Scalar().Kind
	switch {
	case tk == fk:
		return x
	case tk == KFloat && fk == KInt:
		return s.op(opConvertSToF, t, x)
	case tk == KFloat && fk == KUint:
		return s.op(opConvertUToF, t, x)
	case tk == KInt && fk == KFloat:
		return s.op(opConvertFToS, t, x)
	case tk == KUint && fk == KFloat:
		return s.op(opConvertFToU, t, x)
	}
	return s.op(opBitcast, t, x)
}

func (s *spv) binary(e *Binary) uint32 {
	if e.Op == syntax.AndAnd || e.Op == syntax.OrOr {
		return s.logical(e)
	}
	x := s.expr(e.X)
	y := s.expr(e.Y)
	k := e.X.Type().Scalar().Kind
	t := s.typ(e.T)
	pick := func(i, u, f int) int {
		switch k {
		case KFloat:
			return f
		case KUint:
			return u
		}
		return i
	}
	var op int
	switch e.Op {
	case syntax.Add:
		op = pick(opIAdd, opIAdd, opFAdd)
	case syntax.Sub:
		op = pick(opISub, opISub, opFSub)
	case syntax.Mul:
		op = pick(opIMul, opIMul, opFMul)
	case syntax.Div:
		op = pick(opSDiv, opUDiv, opFDiv)
	case syntax.Rem:
		if remNeedsFix(e) {
			return s.spvRem(t, x, y)
		}
		op = pick(opSRem, opUMod, 0)
	case syntax.And:
		op = opBitwiseAnd
	case syntax.Or:
		op = opBitwiseOr
	case syntax.Xor:
		op = opBitwiseXor
	case syntax.AndNot:
		return s.op(opBitwiseAnd, t, x, s.op(opNot, t, y))
	case syntax.Shl, syntax.Shr:
		op = opShiftLeftLogical
		if e.Op == syntax.Shr {
			op = pick(opShiftRightArithmetic, opShiftRightLogical, 0)
		}
		if shiftNeedsGuard(e) {
			return s.spvShift(e, op, t, x, y)
		}
	case syntax.Eql:
		if k == KBool {
			op = opLogicalEqual
		} else {
			op = pick(opIEqual, opIEqual, opFOrdEqual)
		}
	case syntax.Neq:
		if k == KBool {
			op = opLogicalNotEqual
		} else {
			op = pick(opINotEqual, opINotEqual, opFUnordNotEqual)
		}
	case syntax.Lss:
		op = pick(opSLessThan, opULessThan, opFOrdLessThan)
	case syntax.Leq:
		op = pick(opSLessThanEqual, opULessThanEqual, opFOrdLessThanEqual)
	case syntax.Gtr:
		op = pick(opSGreaterThan, opUGreaterThan, opFOrdGreaterThan)
	case syntax.Geq:
		op = pick(opSGreaterThanEqual, opUGreaterThanEqual, opFOrdGreaterThanEqual)
	}
	return s.op(op, t, x, y)
}

// logical emits && and || with short-circuit evaluation.
func (s *spv) logical(e *Binary) uint32 {
	x := s.expr(e.X)
	from := s.label
	rhs, merge := s.id(), s.id()
	emit(&s.body, opSelectionMerge, merge, 0)
	short := s.constBool(e.Op == syntax.OrOr)
	if e.Op == syntax.AndAnd {
		emit(&s.body, opBranchConditional, x, rhs, merge)
	} else {
		emit(&s.body, opBranchConditional, x, merge, rhs)
	}
	s.terminated = true
	s.newBlock(rhs)
	y := s.expr(e.Y)
	rhsEnd := s.label
	s.branch(merge)
	s.newBlock(merge)
	return s.op(opPhi, s.typ(tBool), short, from, y, rhsEnd)
}

// splat returns the scalar x as a value of type t: x itself for a
// scalar t, a vector of copies of it for a vector t.
func (s *spv) splat(t *Type, x uint32) uint32 {
	if t.Kind != KVec {
		return x
	}
	elems := make([]uint32, t.N)
	for i := range elems {
		elems[i] = x
	}
	return s.op(opCompositeConstruct, s.typ(t), elems...)
}

func (s *spv) ext(t uint32, inst uint32, args ...uint32) uint32 {
	return s.op(opExtInst, t, append([]uint32{s.glsl, inst}, args...)...)
}

func (s *spv) intrinsic(e *Intrinsic) uint32 {
	if e.Name == "Barrier" {
		// Execution and memory scope Workgroup; AcquireRelease |
		// UniformMemory | WorkgroupMemory.
		w := s.constUint(2)
		emit(&s.body, opControlBarrier, w, w, s.constUint(0x148))
		return 0
	}
	if e.Name == "Discard" {
		// OpKill ends the invocation; the code after it is unreachable.
		emit(&s.body, opKill)
		s.terminated = true
		return 0
	}
	if op, ok := map[string]int{"Dpdx": opDPdx, "Dpdy": opDPdy, "Fwidth": opFwidth}[e.Name]; ok {
		return s.op(op, s.typ(e.T), s.expr(e.Args[0]))
	}
	if e.Name == "AtomicAdd" {
		buf := e.Args[0].(*Ref).V
		i := s.expr(e.Args[1])
		v := s.expr(e.Args[2])
		p := s.chain(scStorageBuffer, s.typ(e.T), s.resVars[buf.Res], s.constUint(0), i)
		return s.op(opAtomicIAdd, s.typ(e.T), p, s.constUint(1), s.constUint(0), v)
	}
	switch e.Name {
	case "Sample", "SampleLevel", "SampleGrad":
		tex := e.Args[0].(*Ref).V
		samp := e.Args[1].(*Ref).V
		img := s.load(s.typ(tTex), s.resVars[tex.Res])
		smp := s.load(s.typ(tSamp), s.resVars[samp.Res])
		si := s.typeOnce("sampledimage", func(id uint32) { emit(&s.types, opTypeSampledImage, id, s.typ(tTex)) })
		combined := s.op(opSampledImage, si, img, smp)
		uv := s.expr(e.Args[2])
		switch e.Name {
		case "SampleLevel":
			return s.op(opImageSampleExplicit, s.typ(e.T), combined, uv, 0x2, s.expr(e.Args[3])) // Lod
		case "SampleGrad":
			dx, dy := s.expr(e.Args[3]), s.expr(e.Args[4])
			return s.op(opImageSampleExplicit, s.typ(e.T), combined, uv, 0x4, dx, dy) // Grad
		}
		return s.op(opImageSampleImplicit, s.typ(e.T), combined, uv)
	case "Load":
		img := s.load(s.typ(tTex), s.resVars[e.Args[0].(*Ref).V.Res])
		coord, lod := s.expr(e.Args[1]), s.expr(e.Args[2])
		return s.op(opImageFetch, s.typ(e.T), img, coord, 0x2, lod) // Lod
	case "TextureSize":
		s.imageQuery = true
		img := s.load(s.typ(tTex), s.resVars[e.Args[0].(*Ref).V.Res])
		return s.op(opImageQuerySizeLod, s.typ(e.T), img, s.expr(e.Args[1]))
	}
	if strings.HasPrefix(e.Name, "Tex.") {
		return s.texRead(e)
	}
	var args []uint32
	for _, a := range e.Args {
		args = append(args, s.expr(a))
	}
	t := s.typ(e.T)
	k := e.Args[0].Type().Scalar().Kind
	pick := func(i, u, f uint32) uint32 {
		switch k {
		case KFloat:
			return f
		case KUint:
			return u
		}
		return i
	}
	switch e.Name {
	case "Splat":
		splat := make([]uint32, e.T.N)
		for i := range splat {
			splat[i] = args[0]
		}
		return s.op(opCompositeConstruct, t, splat...)
	case "Sqrt":
		return s.ext(t, glslSqrt, args...)
	case "Abs":
		if k == KUint {
			return args[0]
		}
		return s.ext(t, pick(glslSAbs, 0, glslFAbs), args...)
	case "Floor":
		return s.ext(t, glslFloor, args...)
	case "Ceil":
		return s.ext(t, glslCeil, args...)
	case "Sin":
		return s.ext(t, glslSin, args...)
	case "Cos":
		return s.ext(t, glslCos, args...)
	case "Exp":
		return s.ext(t, glslExp, args...)
	case "Log":
		return s.ext(t, glslLog, args...)
	case "Pow":
		return s.ext(t, glslPow, args...)
	case "Min":
		return s.ext(t, pick(glslSMin, glslUMin, glslFMin), args...)
	case "Max":
		return s.ext(t, pick(glslSMax, glslUMax, glslFMax), args...)
	case "Clamp":
		return s.ext(t, pick(glslSClamp, glslUClamp, glslFClamp), args...)
	case "Mix":
		if e.T.Kind == KVec {
			args[2] = s.splat(e.T, args[2])
		}
		return s.ext(t, glslFMix, args...)
	case "InverseSqrt":
		return s.ext(t, glslInverseSqrt, args...)
	case "Trunc":
		return s.ext(t, glslTrunc, args...)
	case "Round":
		return s.ext(t, glslRoundEven, args...)
	case "Fract":
		return s.ext(t, glslFract, args...)
	case "Sign":
		return s.ext(t, glslFSign, args...)
	case "Tan":
		return s.ext(t, glslTan, args...)
	case "Asin":
		return s.ext(t, glslAsin, args...)
	case "Acos":
		return s.ext(t, glslAcos, args...)
	case "Atan":
		return s.ext(t, glslAtan, args...)
	case "Sinh":
		return s.ext(t, glslSinh, args...)
	case "Cosh":
		return s.ext(t, glslCosh, args...)
	case "Tanh":
		return s.ext(t, glslTanh, args...)
	case "Atan2":
		return s.ext(t, glslAtan2, args...)
	case "Exp2":
		return s.ext(t, glslExp2, args...)
	case "Log2":
		return s.ext(t, glslLog2, args...)
	case "Step":
		return s.ext(t, glslStep, args...)
	case "Mod":
		return s.op(opFMod, t, args...)
	case "Smoothstep":
		// t = clamp((x-a)/(b-a), 0, 1); t*t*(3-2t), written out so that
		// a > b is defined too.
		a, b, x := args[0], args[1], args[2]
		c := func(v float64) uint32 { return s.splat(e.T, s.constant(tFloat, constant.MakeFloat64(v))) }
		q := s.op(opFDiv, t, s.op(opFSub, t, x, a), s.op(opFSub, t, b, a))
		u := s.ext(t, glslFClamp, q, c(0), c(1))
		return s.op(opFMul, t, s.op(opFMul, t, u, u), s.op(opFSub, t, c(3), s.op(opFMul, t, c(2), u)))
	case "Distance":
		return s.ext(t, glslDistance, args...)
	case "Reflect":
		return s.ext(t, glslReflect, args...)
	case "Float32bits", "Float32frombits":
		return s.op(opBitcast, t, args...)
	case "Length":
		return s.ext(t, glslLength, args...)
	case "Normalize":
		return s.ext(t, glslNormalize, args...)
	case "Cross":
		return s.ext(t, glslCross, args...)
	case "Vec.Add":
		return s.op(int(pick(opIAdd, opIAdd, opFAdd)), t, args...)
	case "Vec.Sub":
		return s.op(int(pick(opISub, opISub, opFSub)), t, args...)
	case "Vec.Mul":
		return s.op(int(pick(opIMul, opIMul, opFMul)), t, args...)
	case "Vec.Div":
		return s.op(int(pick(opSDiv, opUDiv, opFDiv)), t, args...)
	case "Vec.Scale":
		if k == KFloat {
			return s.op(opVectorTimesScalar, t, args...)
		}
		splat := make([]uint32, e.T.N)
		for i := range splat {
			splat[i] = args[1]
		}
		return s.op(opIMul, t, args[0], s.op(opCompositeConstruct, t, splat...))
	case "Vec.Dot":
		if k == KFloat {
			return s.op(opDot, t, args...)
		}
		n := e.Args[0].Type().N
		var sum uint32
		for i := range n {
			a := s.op(opCompositeExtract, t, args[0], uint32(i))
			b := s.op(opCompositeExtract, t, args[1], uint32(i))
			m := s.op(opIMul, t, a, b)
			if i == 0 {
				sum = m
			} else {
				sum = s.op(opIAdd, t, sum, m)
			}
		}
		return sum
	case "Mat.MulVec":
		return s.op(opMatrixTimesVector, t, args...)
	case "Mat.Mul":
		return s.op(opMatrixTimesMatrix, t, args...)
	case "Transpose":
		return s.op(opTranspose, t, args...)
	case "Determinant":
		return s.ext(t, glslDeterminant, args...)
	case "Inverse":
		return s.ext(t, glslMatrixInverse, args...)
	}
	panic("fgogpu: no SPIR-V for intrinsic " + e.Name)
}

// texRead returns a read of a texture other than a Texture2D, the
// intrinsic e.
func (s *spv) texRead(e *Intrinsic) uint32 {
	tt := e.Args[0].Type()
	img := s.load(s.typ(tt), s.resVars[e.Args[0].(*Ref).V.Res])
	op := strings.TrimPrefix(e.Name, "Tex.")
	vec := func(n int, elem *Type) *Type { return &Type{Kind: KVec, Elem: elem, N: n} }
	lodOperand := uint32(0x2) // ImageOperands Lod
	switch op {
	case "Dimensions", "Layers":
		s.imageQuery = true
		n := 2
		if tt.Dim() == Tex3D || tt.Dim() == Tex2DArray {
			n = 3
		}
		lod := s.constInt(0)
		if op == "Dimensions" {
			lod = s.expr(e.Args[1])
		}
		size := s.op(opImageQuerySizeLod, s.typ(vec(n, tInt)), img, lod)
		switch {
		case op == "Layers":
			return s.op(opCompositeExtract, s.typ(tInt), size, 2)
		case tt.Dim() == Tex2DArray:
			x := s.op(opCompositeExtract, s.typ(tInt), size, 0)
			y := s.op(opCompositeExtract, s.typ(tInt), size, 1)
			return s.op(opCompositeConstruct, s.typ(e.T), x, y)
		}
		return size
	case "Load":
		coord := s.expr(e.Args[1])
		level := s.expr(e.Args[len(e.Args)-1])
		if tt.Dim() == Tex2DArray {
			x := s.op(opCompositeExtract, s.typ(tInt), coord, 0)
			y := s.op(opCompositeExtract, s.typ(tInt), coord, 1)
			coord = s.op(opCompositeConstruct, s.typ(vec(3, tInt)), x, y, s.expr(e.Args[2]))
		}
		texel := s.op(opImageFetch, s.typ(vec(4, tFloat)), img, coord, lodOperand, level)
		if tt.Dim() == TexDepth2D {
			return s.op(opCompositeExtract, s.typ(tFloat), texel, 0)
		}
		return texel
	}
	// The sampling reads combine the image with its sampler.
	smp := s.load(s.typ(e.Args[1].Type()), s.resVars[e.Args[1].(*Ref).V.Res])
	imgType := s.typ(tt)
	si := s.typeOnce("sampled "+typeKey(tt), func(id uint32) { emit(&s.types, opTypeSampledImage, id, imgType) })
	combined := s.op(opSampledImage, si, img, smp)
	coord := s.expr(e.Args[2])
	if tt.Dim() == Tex2DArray {
		// The layer is the last coordinate, as a float.
		x := s.op(opCompositeExtract, s.typ(tFloat), coord, 0)
		y := s.op(opCompositeExtract, s.typ(tFloat), coord, 1)
		layer := s.op(opConvertSToF, s.typ(tFloat), s.expr(e.Args[3]))
		coord = s.op(opCompositeConstruct, s.typ(vec(3, tFloat)), x, y, layer)
	}
	switch op {
	case "SampleCompare":
		return s.op(opImageSampleDrefImpl, s.typ(tFloat), combined, coord, s.expr(e.Args[3]))
	case "SampleCompareLevel":
		zero := s.constant(tFloat, constant.MakeFloat64(0))
		return s.op(opImageSampleDrefExpl, s.typ(tFloat), combined, coord, s.expr(e.Args[3]), lodOperand, zero)
	}
	var texel uint32
	if op == "SampleLevel" {
		level := s.expr(e.Args[len(e.Args)-1])
		if tt.Dim() == TexDepth2D {
			level = s.op(opConvertSToF, s.typ(tFloat), level)
		}
		texel = s.op(opImageSampleExplicit, s.typ(vec(4, tFloat)), combined, coord, lodOperand, level)
	} else {
		texel = s.op(opImageSampleImplicit, s.typ(vec(4, tFloat)), combined, coord)
	}
	if tt.Dim() == TexDepth2D {
		return s.op(opCompositeExtract, s.typ(tFloat), texel, 0)
	}
	return texel
}
