// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"fmt"
	"go/constant"
	"math"
	"sort"
	"strconv"
	"strings"

	"cmd/compile/internal/syntax"
)

// PTX returns the kernel f as PTX assembly for CUDA (ISA 7.0, sm_52 and
// later, 64-bit addressing), or "" when f is a shader.
//
// The entry point takes one .u64 parameter per buffer, a global pointer
// to its first element, in binding order, followed by the parameter
// block by value as a byte array with the same layout as in the other
// backends. Its .reqntid is the kernel's workgroup size, so a launch's
// block size must equal it; the grid is counted in workgroups, as in a
// Vulkan dispatch.
//
// Every value is held as its scalar components, one register each.
// Variables holding arrays or matrices live in local memory, laid out as
// in storage buffers, so they can be indexed at run time, and gpu.Shared
// variables live in .shared memory with the same layout. Helper
// functions are .func with their arguments and result passed as .param
// byte arrays in the same layout, followed by the global address and
// length of each entry point buffer the helper uses, then the texture
// objects it uses.
//
// Textures are CUDA texture objects (cudaTextureObject_t), which hold a
// sampler's state as well as the texels: the entry point takes one .u64
// texture object per texture and sampler pair that SampleLevel or
// SampleGrad reads with, and one per texture that Load or TextureSize
// reads, with point filtering at unnormalized coordinates and a zero
// border, after the buffers and before the parameter block. PTXTextures
// lists them in order.
func PTX(f *Func) string {
	if f.Stage != Kernel {
		return ""
	}
	p := &ptx{f: f, helperBufs: map[*Func][]*Var{}, helperTexs: map[*Func][]int{}, texIdx: map[ptxTex]int{}}
	for i, tx := range ptxTextures(f) {
		p.texIdx[tx] = i
	}
	// Helpers come callees first, so each callee's buffers are known
	// before its callers'.
	for _, h := range f.Helpers {
		p.helperBufs[h] = helperBuffers(h, p.helperBufs)
		p.helperTexs[h] = p.helperTextures(h)
	}
	p.line(".version 7.0")
	p.line(".target sm_52")
	p.line(".address_size 64")
	p.line("")
	for _, h := range f.Helpers {
		p.function(h)
	}
	p.function(f)
	return p.out.String()
}

// Register classes.
type ptxClass int

const (
	ptxPred ptxClass = iota
	ptxB32
	ptxF32
	ptxB64
)

var ptxRegPrefix = [...]string{ptxPred: "%p", ptxB32: "%r", ptxF32: "%f", ptxB64: "%rd"}
var ptxRegType = [...]string{ptxPred: ".pred", ptxB32: ".b32", ptxF32: ".f32", ptxB64: ".b64"}

func classOf(t *Type) ptxClass {
	switch t.Kind {
	case KBool:
		return ptxPred
	case KFloat:
		return ptxF32
	}
	return ptxB32
}

// ptxVar is where a variable lives: its component registers, or a
// local-memory symbol.
type ptxVar struct {
	regs  []string
	mem   string
	space string // mem's state space: local, or shared for a gpu.Shared
}

// ptxLoc is a location in memory: [base+off] in state space space. base
// is a symbol or a 64-bit register holding an address in that space.
type ptxLoc struct {
	space string // global, local or param
	base  string
	off   int
}

func (l ptxLoc) addr(off int) string {
	if n := l.off + off; n != 0 {
		return fmt.Sprintf("[%s+%d]", l.base, n)
	}
	return "[" + l.base + "]"
}

type ptx struct {
	f     *Func // the entry point
	out   strings.Builder
	label int // unique across the module

	// The function being emitted.
	cur  *Func
	b    strings.Builder
	nreg [4]int
	vars map[*Var]*ptxVar
	bufs map[*Var]string // buffer parameter: register holding its global address
	lens map[*Var]string // helpers: buffer parameter: register holding its length

	// helperBufs holds the entry point buffers each helper uses, directly
	// or through its callees, in binding order. A helper takes each one's
	// global address and length as extra parameters.
	helperBufs map[*Func][]*Var
	locals     []string

	// texIdx numbers the entry point's texture objects (see PTX), and
	// helperTexs holds those each helper uses, directly or through its
	// callees, in order; a helper takes each as an extra parameter.
	// texRegs holds the register with each texture object in the
	// function being emitted.
	texIdx     map[ptxTex]int
	helperTexs map[*Func][]int
	texRegs    map[int]string
	loops      [][2]string // innermost last: continue label, break label
}

func (p *ptx) line(format string, args ...any) {
	fmt.Fprintf(&p.out, format, args...)
	p.out.WriteByte('\n')
}

func (p *ptx) ins(format string, args ...any) {
	p.b.WriteByte('\t')
	fmt.Fprintf(&p.b, format, args...)
	p.b.WriteString(";\n")
}

func (p *ptx) reg(c ptxClass) string {
	p.nreg[c]++
	return ptxRegPrefix[c] + strconv.Itoa(p.nreg[c])
}

func (p *ptx) newLabel() string {
	p.label++
	return fmt.Sprintf("$Lfgo%d", p.label)
}

func (p *ptx) place(l string) { fmt.Fprintf(&p.b, "%s:\n", l) }

// local declares a local-memory array for a value of type t.
func (p *ptx) local(t *Type) string {
	size, align := layout(t)
	name := fmt.Sprintf("fgo_local%d", len(p.locals))
	p.locals = append(p.locals, fmt.Sprintf(".local .align %d .b8 %s[%d];", align, name, max(size, 1)))
	return name
}

// Types: components and their layout.

// scalars returns the scalar type of each component of t, in order.
func scalars(t *Type) []*Type {
	switch t.Kind {
	case KVec:
		return repeat(t.Elem, t.N)
	case KMat:
		return repeat(tFloat, t.N*t.N)
	case KArray:
		var out []*Type
		for range t.N {
			out = append(out, scalars(t.Elem)...)
		}
		return out
	case KStruct:
		var out []*Type
		for _, f := range t.Fields {
			out = append(out, scalars(f.Type)...)
		}
		return out
	}
	return []*Type{t}
}

func repeat(t *Type, n int) []*Type {
	out := make([]*Type, n)
	for i := range out {
		out[i] = t
	}
	return out
}

// offsets returns the memory offset of each component of t.
func offsets(t *Type) []int {
	switch t.Kind {
	case KVec:
		var out []int
		for i := range t.N {
			out = append(out, 4*i)
		}
		return out
	case KMat:
		var out []int
		for c := range t.N {
			for r := range t.N {
				out = append(out, c*stride(t.Elem)+4*r)
			}
		}
		return out
	case KArray:
		var out []int
		st := stride(t.Elem)
		for i := range t.N {
			for _, o := range offsets(t.Elem) {
				out = append(out, i*st+o)
			}
		}
		return out
	case KStruct:
		var out []int
		offs := fieldOffsets(t)
		for i, f := range t.Fields {
			for _, o := range offsets(f.Type) {
				out = append(out, offs[i]+o)
			}
		}
		return out
	}
	return []int{0}
}

// elemOf returns the element type of an indexable value type: for a
// matrix, its column type.
func elemOf(t *Type) *Type { return t.Elem }

// part returns the first component and the component count of t's
// field or vector component i.
func part(t *Type, i int) (first, n int) {
	if t.Kind == KVec {
		return i, 1
	}
	for j := range i {
		first += len(scalars(t.Fields[j].Type))
	}
	return first, len(scalars(t.Fields[i].Type))
}

// partOffset returns the memory offset of t's field or vector component i.
func partOffset(t *Type, i int) int {
	if t.Kind == KVec {
		return 4 * i
	}
	return fieldOffsets(t)[i]
}

// inMemory reports whether variables of type t live in local memory:
// those that can be indexed at run time.
func inMemory(t *Type) bool {
	switch t.Kind {
	case KArray, KMat:
		return true
	case KStruct:
		for _, f := range t.Fields {
			if inMemory(f.Type) {
				return true
			}
		}
	}
	return false
}

// Memory.

func (p *ptx) load(l ptxLoc, t *Type) []string {
	var out []string
	offs := offsets(t)
	for i, s := range scalars(t) {
		switch s.Kind {
		case KBool:
			tmp := p.reg(ptxB32)
			p.ins("ld.%s.u32 %s, %s", l.space, tmp, l.addr(offs[i]))
			r := p.reg(ptxPred)
			p.ins("setp.ne.u32 %s, %s, 0", r, tmp)
			out = append(out, r)
		case KFloat:
			r := p.reg(ptxF32)
			p.ins("ld.%s.f32 %s, %s", l.space, r, l.addr(offs[i]))
			out = append(out, r)
		default:
			r := p.reg(ptxB32)
			p.ins("ld.%s.u32 %s, %s", l.space, r, l.addr(offs[i]))
			out = append(out, r)
		}
	}
	return out
}

func (p *ptx) store(l ptxLoc, t *Type, vals []string) {
	offs := offsets(t)
	for i, s := range scalars(t) {
		switch s.Kind {
		case KBool:
			tmp := p.reg(ptxB32)
			p.ins("selp.u32 %s, 1, 0, %s", tmp, vals[i])
			p.ins("st.%s.u32 %s, %s", l.space, l.addr(offs[i]), tmp)
		case KFloat:
			p.ins("st.%s.f32 %s, %s", l.space, l.addr(offs[i]), vals[i])
		default:
			p.ins("st.%s.u32 %s, %s", l.space, l.addr(offs[i]), vals[i])
		}
	}
}

// copyRegs copies vals into fresh registers.
func (p *ptx) copyRegs(t *Type, vals []string) []string {
	var out []string
	for i, s := range scalars(t) {
		r := p.reg(classOf(s))
		p.mov(s, r, vals[i])
		out = append(out, r)
	}
	return out
}

func (p *ptx) mov(s *Type, dst, src string) {
	switch s.Kind {
	case KBool:
		p.ins("mov.pred %s, %s", dst, src)
	case KFloat:
		p.ins("mov.f32 %s, %s", dst, src)
	default:
		p.ins("mov.b32 %s, %s", dst, src)
	}
}

// index returns the address of element i of the array, matrix or buffer
// at l, whose elements have type elem.
func (p *ptx) index(l ptxLoc, elem *Type, i Expr) ptxLoc {
	st := stride(elem)
	if k, ok := i.(*Const); ok {
		n, _ := constant.Uint64Val(constant.ToInt(k.Val))
		l.off += int(n) * st
		return l
	}
	idx := p.expr(i)[0]
	off := p.reg(ptxB64)
	p.ins("mul.wide.u32 %s, %s, %d", off, idx, st)
	base := l.base
	if !strings.HasPrefix(base, "%") {
		base = p.reg(ptxB64)
		p.ins("mov.u64 %s, %s", base, l.base)
	}
	a := p.reg(ptxB64)
	p.ins("add.s64 %s, %s, %s", a, base, off)
	return ptxLoc{space: l.space, base: a, off: l.off}
}

// loc returns the memory location of e, if it has one. An array or
// matrix value indexed at run time is first stored in local memory.
func (p *ptx) loc(e Expr) (ptxLoc, bool) {
	switch e := e.(type) {
	case *Ref:
		if v := p.vars[e.V]; v != nil && v.mem != "" {
			return ptxLoc{space: v.space, base: v.mem}, true
		}
		if base, ok := p.bufs[e.V]; ok {
			return ptxLoc{space: "global", base: base}, true
		}
	case *FieldOf:
		if l, ok := p.loc(e.X); ok {
			l.off += partOffset(e.X.Type(), e.I)
			return l, true
		}
	case *Index:
		xt := e.X.Type()
		if xt.Kind == KBuffer {
			l, _ := p.loc(e.X)
			return p.index(l, xt.Elem, e.I), true
		}
		l, ok := p.loc(e.X)
		if !ok {
			if _, isConst := e.I.(*Const); isConst {
				return ptxLoc{}, false
			}
			l = ptxLoc{space: "local", base: p.local(xt)}
			p.store(l, xt, p.expr(e.X))
		}
		return p.index(l, elemOf(xt), e.I), true
	}
	return ptxLoc{}, false
}

// regs returns the registers holding the register-resident location e.
func (p *ptx) regs(e Expr) []string {
	switch e := e.(type) {
	case *Ref:
		return p.vars[e.V].regs
	case *FieldOf:
		first, n := part(e.X.Type(), e.I)
		return p.regs(e.X)[first : first+n]
	case *Index:
		k := e.I.(*Const)
		i, _ := constant.Uint64Val(constant.ToInt(k.Val))
		n := len(scalars(e.T))
		return p.regs(e.X)[int(i)*n : int(i+1)*n]
	}
	panic(fmt.Sprintf("fgogpu: cannot assign to %T", e))
}

// Functions.

func paramDecl(name string, t *Type) string {
	size, align := layout(t)
	return fmt.Sprintf(".param .align %d .b8 %s[%d]", align, name, max(size, 1))
}

func (p *ptx) function(g *Func) {
	p.cur = g
	p.b.Reset()
	p.nreg = [4]int{}
	p.vars = map[*Var]*ptxVar{}
	p.bufs = map[*Var]string{}
	p.lens = map[*Var]string{}
	p.texRegs = map[int]string{}
	p.locals = nil

	var header string
	if g.Entry {
		var params []string
		for _, r := range g.Resources {
			if r.Kind != RBuffer {
				continue
			}
			name := fmt.Sprintf("fgo_buf%d", r.Binding)
			params = append(params, "\t.param .u64 "+name)
			a := p.reg(ptxB64)
			p.ins("ld.param.u64 %s, [%s]", a, name)
			ga := p.reg(ptxB64)
			p.ins("cvta.to.global.u64 %s, %s", ga, a)
			p.bufs[r.Var] = ga
		}
		for i := range len(p.texIdx) {
			params = append(params, fmt.Sprintf("\t.param .u64 fgo_tex%d", i))
			p.texRegs[i] = p.reg(ptxB64)
			p.ins("ld.param.u64 %s, [fgo_tex%d]", p.texRegs[i], i)
		}
		if pr := g.Params_; pr != nil {
			params = append(params, "\t"+paramDecl("fgo_params", pr.Type))
		}
		for _, v := range g.Shared {
			size, align := layout(v.Type)
			p.locals = append(p.locals, fmt.Sprintf(".shared .align %d .b8 %s[%d];", align, v.Name, max(size, 1)))
			p.vars[v] = &ptxVar{mem: v.Name, space: "shared"}
		}
		header = fmt.Sprintf(".visible .entry %s(\n%s\n)\n.reqntid %d, %d, %d", g.Name, strings.Join(params, ",\n"), g.Workgroup[0], g.Workgroup[1], g.Workgroup[2])
		offs := []int(nil)
		if g.Params_ != nil {
			offs = fieldOffsets(g.Params_.Type)
		}
		for _, in := range g.Inputs {
			p.declare(in.Var, p.load(ptxLoc{space: "param", base: "fgo_params", off: offs[in.Field]}, in.Var.Type))
		}
	} else {
		var params []string
		for i, v := range g.Params {
			params = append(params, paramDecl(fmt.Sprintf("fgo_arg%d", i), v.Type))
		}
		res := ""
		if g.Result != nil {
			res = "(" + paramDecl("fgo_ret", g.Result) + ") "
		}
		for _, v := range p.helperBufs[g] {
			b := v.Res.Binding
			params = append(params, fmt.Sprintf(".param .u64 fgo_buf%d", b), fmt.Sprintf(".param .b32 fgo_len%d", b))
		}
		for _, i := range p.helperTexs[g] {
			params = append(params, fmt.Sprintf(".param .u64 fgo_tex%d", i))
		}
		header = fmt.Sprintf(".func %s%s(%s)", res, g.Name, strings.Join(params, ", "))
		for i, v := range g.Params {
			p.declare(v, p.load(ptxLoc{space: "param", base: fmt.Sprintf("fgo_arg%d", i)}, v.Type))
		}
		for _, v := range p.helperBufs[g] {
			a := p.reg(ptxB64)
			p.ins("ld.param.u64 %s, [fgo_buf%d]", a, v.Res.Binding)
			p.bufs[v] = a
			n := p.reg(ptxB32)
			p.ins("ld.param.u32 %s, [fgo_len%d]", n, v.Res.Binding)
			p.lens[v] = n
		}
		for _, i := range p.helperTexs[g] {
			p.texRegs[i] = p.reg(ptxB64)
			p.ins("ld.param.u64 %s, [fgo_tex%d]", p.texRegs[i], i)
		}
	}
	p.stmts(g.Body)
	if n := len(g.Body); n == 0 || !isReturn(g.Body[n-1]) {
		p.ins("ret")
	}

	p.line("%s", header)
	p.line("{")
	for c, n := range p.nreg {
		if n > 0 {
			p.line("\t.reg %s %s<%d>;", ptxRegType[c], ptxRegPrefix[c], n+1)
		}
	}
	for _, l := range p.locals {
		p.line("\t%s", l)
	}
	p.out.WriteString(p.b.String())
	p.line("}")
	p.line("")
}

func isReturn(s Stmt) bool {
	_, ok := s.(*Return)
	return ok
}

// declare creates the variable v holding vals.
func (p *ptx) declare(v *Var, vals []string) {
	if inMemory(v.Type) {
		pv := &ptxVar{mem: p.local(v.Type), space: "local"}
		p.vars[v] = pv
		p.store(ptxLoc{space: "local", base: pv.mem}, v.Type, vals)
		return
	}
	p.vars[v] = &ptxVar{regs: p.copyRegs(v.Type, vals)}
}

// Statements.

func (p *ptx) stmts(list []Stmt) {
	for _, s := range list {
		p.stmt(s)
	}
}

func (p *ptx) stmt(s Stmt) {
	switch s := s.(type) {
	case *Decl:
		var vals []string
		if s.Init != nil {
			vals = p.expr(s.Init)
		} else {
			vals = p.zero(s.V.Type)
		}
		p.declare(s.V, vals)
	case *Assign:
		// The left side's index operands are evaluated first, as in Go.
		if l, ok := p.loc(s.LHS); ok {
			p.store(l, s.LHS.Type(), p.expr(s.RHS))
			return
		}
		dst := p.regs(s.LHS)
		src := p.expr(s.RHS)
		// The right side may read registers this assignment writes.
		in := map[string]bool{}
		for _, r := range dst {
			in[r] = true
		}
		for _, r := range src {
			if in[r] {
				src = p.copyRegs(s.LHS.Type(), src)
				break
			}
		}
		for i, sc := range scalars(s.LHS.Type()) {
			p.mov(sc, dst[i], src[i])
		}
	case *ExprStmt:
		p.expr(s.X)
	case *If:
		cond := p.expr(s.Cond)[0]
		end := p.newLabel()
		if len(s.Else) == 0 {
			p.ins("@!%s bra %s", cond, end)
			p.stmts(s.Then)
			p.place(end)
			return
		}
		els := p.newLabel()
		p.ins("@!%s bra %s", cond, els)
		p.stmts(s.Then)
		if !terminates(s.Then) {
			p.ins("bra %s", end)
		}
		p.place(els)
		p.stmts(s.Else)
		p.place(end)
	case *Loop:
		top, cont, end := p.newLabel(), p.newLabel(), p.newLabel()
		p.place(top)
		if s.Cond != nil {
			cond := p.expr(s.Cond)[0]
			p.ins("@!%s bra %s", cond, end)
		}
		p.loops = append(p.loops, [2]string{cont, end})
		p.stmts(s.Body)
		p.loops = p.loops[:len(p.loops)-1]
		p.place(cont)
		p.stmts(s.Post)
		p.ins("bra %s", top)
		p.place(end)
	case *Block:
		p.stmts(s.Body)
	case *Branch:
		l := p.loops[len(p.loops)-1]
		if s.Break {
			p.ins("bra %s", l[1])
		} else {
			p.ins("bra %s", l[0])
		}
	case *Return:
		if len(s.Results) > 0 && !p.cur.Entry {
			p.store(ptxLoc{space: "param", base: "fgo_ret"}, p.cur.Result, p.expr(s.Results[0]))
		}
		p.ins("ret")
	}
}

// Expressions. expr returns the registers holding e's components.

func (p *ptx) zero(t *Type) []string {
	var out []string
	for _, s := range scalars(t) {
		out = append(out, p.scalarConst(s, constant.MakeInt64(0)))
	}
	return out
}

func (p *ptx) scalarConst(t *Type, v constant.Value) string {
	r := p.reg(classOf(t))
	switch t.Kind {
	case KBool:
		b := v.Kind() == constant.Bool && constant.BoolVal(v)
		p.ins("mov.pred %s, %d", r, map[bool]int{false: 0, true: 1}[b])
	case KFloat:
		f, _ := constant.Float64Val(constant.ToFloat(v))
		p.ins("mov.f32 %s, %s", r, ptxFloat(float32(f)))
	case KInt:
		n, _ := constant.Int64Val(constant.ToInt(v))
		p.ins("mov.s32 %s, %d", r, int32(n))
	default:
		n, _ := constant.Uint64Val(constant.ToInt(v))
		p.ins("mov.u32 %s, %d", r, uint32(n))
	}
	return r
}

func ptxFloat(f float32) string { return fmt.Sprintf("0f%08X", math.Float32bits(f)) }

// suffix returns the instruction type of scalar type t.
func suffix(t *Type) string {
	switch t.Kind {
	case KInt:
		return "s32"
	case KFloat:
		return "f32"
	}
	return "u32"
}

func (p *ptx) expr(e Expr) []string {
	switch e := e.(type) {
	case *Const:
		return []string{p.scalarConst(e.T, e.Val)}
	case *Ref:
		if l, ok := p.loc(e); ok {
			return p.load(l, e.V.Type)
		}
		return p.vars[e.V].regs
	case *Builtin:
		return p.builtin(e.Name)
	case *Unary:
		// A vector's components are separate registers.
		st := e.Type().Scalar()
		var out []string
		for _, x := range p.expr(e.X) {
			r := p.reg(classOf(st))
			switch e.Op {
			case syntax.Sub:
				p.ins("neg.%s %s, %s", suffix(st), r, x)
			case syntax.Not:
				p.ins("not.pred %s, %s", r, x)
			case syntax.Xor:
				p.ins("not.b32 %s, %s", r, x)
			}
			out = append(out, r)
		}
		return out
	case *Binary:
		if e.T.Kind == KVec {
			xs, ys := p.expr(e.X), p.expr(e.Y)
			var out []string
			for i := range xs {
				out = append(out, p.arith(e.Op, e.T.Elem, xs[i], ys[i]))
			}
			return out
		}
		return []string{p.binary(e)}
	case *Conv:
		if e.T.Kind == KVec {
			var out []string
			for _, x := range p.expr(e.X) {
				out = append(out, p.conv(e.T.Elem, e.X.Type().Elem, x))
			}
			return out
		}
		return []string{p.conv(e.T, e.X.Type(), p.expr(e.X)[0])}
	case *Swizzle:
		x := p.expr(e.X)
		var out []string
		for _, i := range e.Parts {
			out = append(out, x[i])
		}
		return out
	case *FieldOf:
		if l, ok := p.loc(e); ok {
			return p.load(l, e.T)
		}
		first, n := part(e.X.Type(), e.I)
		return p.expr(e.X)[first : first+n]
	case *Index:
		if l, ok := p.loc(e); ok {
			return p.load(l, e.T)
		}
		i, _ := constant.Uint64Val(constant.ToInt(e.I.(*Const).Val))
		n := len(scalars(e.T))
		return p.expr(e.X)[int(i)*n : int(i+1)*n]
	case *Len:
		return []string{p.length(e.Buf)}
	case *Call:
		return p.call(e)
	case *Intrinsic:
		return p.intrinsic(e)
	case *Composite:
		var out []string
		for _, x := range e.Elems {
			out = append(out, p.expr(x)...)
		}
		return out
	case *Zero:
		return p.zero(e.T)
	}
	panic(fmt.Sprintf("fgogpu: unexpected %T", e))
}

func (p *ptx) builtin(name string) []string {
	var sreg string
	switch name {
	case "LocalInvocationID":
		sreg = "%tid"
	case "WorkgroupID":
		sreg = "%ctaid"
	}
	var out []string
	for i, c := range components[:3] {
		r := p.reg(ptxB32)
		if sreg != "" {
			p.ins("mov.u32 %s, %s.%s", r, sreg, c)
		} else { // GlobalInvocationID = WorkgroupID * workgroup size + LocalInvocationID
			wid, lid := p.reg(ptxB32), p.reg(ptxB32)
			p.ins("mov.u32 %s, %%ctaid.%s", wid, c)
			p.ins("mov.u32 %s, %%tid.%s", lid, c)
			p.ins("mad.lo.u32 %s, %s, %d, %s", r, wid, p.f.Workgroup[i], lid)
		}
		out = append(out, r)
	}
	return out
}

var ptxCmp = map[syntax.Operator]string{
	syntax.Eql: "eq", syntax.Neq: "ne", syntax.Lss: "lt", syntax.Leq: "le", syntax.Gtr: "gt", syntax.Geq: "ge",
}

func (p *ptx) binary(e *Binary) string {
	if e.Op == syntax.AndAnd || e.Op == syntax.OrOr {
		// Short-circuit: the right side runs only when it decides the result.
		r := p.reg(ptxPred)
		p.ins("mov.pred %s, %s", r, p.expr(e.X)[0])
		end := p.newLabel()
		if e.Op == syntax.AndAnd {
			p.ins("@!%s bra %s", r, end)
		} else {
			p.ins("@%s bra %s", r, end)
		}
		p.ins("mov.pred %s, %s", r, p.expr(e.Y)[0])
		p.place(end)
		return r
	}
	x, y := p.expr(e.X)[0], p.expr(e.Y)[0]
	at := e.X.Type()
	if cmp, ok := ptxCmp[e.Op]; ok {
		r := p.reg(ptxPred)
		switch {
		case at.Kind == KBool:
			p.ins("xor.pred %s, %s, %s", r, x, y)
			if e.Op == syntax.Eql {
				p.ins("not.pred %s, %s", r, r)
			}
		case at.Kind == KFloat && e.Op == syntax.Neq:
			p.ins("setp.neu.f32 %s, %s, %s", r, x, y) // true for NaN, as in Go
		default:
			p.ins("setp.%s.%s %s, %s, %s", cmp, suffix(at), r, x, y)
		}
		return r
	}
	return p.arith(e.Op, e.T, x, y)
}

// arith applies a scalar arithmetic or bitwise operator.
func (p *ptx) arith(op syntax.Operator, t *Type, x, y string) string {
	r := p.reg(classOf(t))
	s := suffix(t)
	switch op {
	case syntax.Add:
		p.ins("add.%s %s, %s, %s", s, r, x, y)
	case syntax.Sub:
		p.ins("sub.%s %s, %s, %s", s, r, x, y)
	case syntax.Mul:
		if t.Kind == KFloat {
			p.ins("mul.f32 %s, %s, %s", r, x, y)
		} else {
			p.ins("mul.lo.%s %s, %s, %s", s, r, x, y)
		}
	case syntax.Div:
		if t.Kind == KFloat {
			p.ins("div.rn.f32 %s, %s, %s", r, x, y)
		} else {
			p.ins("div.%s %s, %s, %s", s, r, x, y)
		}
	case syntax.Rem:
		p.ins("rem.%s %s, %s, %s", s, r, x, y)
	case syntax.And:
		p.ins("and.b32 %s, %s, %s", r, x, y)
	case syntax.Or:
		p.ins("or.b32 %s, %s, %s", r, x, y)
	case syntax.Xor:
		p.ins("xor.b32 %s, %s, %s", r, x, y)
	case syntax.AndNot:
		n := p.reg(ptxB32)
		p.ins("not.b32 %s, %s", n, y)
		p.ins("and.b32 %s, %s, %s", r, x, n)
	case syntax.Shl:
		// Counts of 32 or more give 0, as in Go.
		p.ins("shl.b32 %s, %s, %s", r, x, y)
	case syntax.Shr:
		// Counts of 32 or more give 0, or -1 for a negative signed x, as
		// in Go. rem above takes the sign of x, as in Go, too.
		p.ins("shr.%s %s, %s, %s", s, r, x, y)
	default:
		panic(fmt.Sprintf("fgogpu: unexpected operator %v", op))
	}
	return r
}

func (p *ptx) conv(to, from *Type, x string) string {
	r := p.reg(classOf(to))
	switch {
	case to.Kind == KFloat && from.Kind == KFloat:
		p.ins("mov.f32 %s, %s", r, x)
	case to.Kind == KFloat:
		p.ins("cvt.rn.f32.%s %s, %s", suffix(from), r, x)
	case from.Kind == KFloat:
		p.ins("cvt.rzi.%s.f32 %s, %s", suffix(to), r, x) // truncate, as in Go
	default:
		p.ins("mov.b32 %s, %s", r, x)
	}
	return r
}

func (p *ptx) call(e *Call) []string {
	// Evaluate the arguments first: they may contain calls, whose blocks
	// must not nest inside this one. The call's own .param names differ
	// from a helper's parameters, so helpers can call helpers.
	var vals [][]string
	for _, a := range e.Args {
		vals = append(vals, p.expr(a))
	}
	bufs := p.helperBufs[e.Fn]
	var lens []string
	for _, v := range bufs {
		lens = append(lens, p.length(v))
	}
	p.b.WriteString("\t{\n")
	var names []string
	for i := range e.Args {
		name := fmt.Sprintf("fgo_carg%d", i)
		p.ins("%s", paramDecl(name, e.Fn.Params[i].Type))
		p.store(ptxLoc{space: "param", base: name}, e.Fn.Params[i].Type, vals[i])
		names = append(names, name)
	}
	for i, v := range bufs {
		b := v.Res.Binding
		p.ins(".param .u64 fgo_cbuf%d", b)
		p.ins("st.param.u64 [fgo_cbuf%d], %s", b, p.bufs[v])
		p.ins(".param .b32 fgo_clen%d", b)
		p.ins("st.param.u32 [fgo_clen%d], %s", b, lens[i])
		names = append(names, fmt.Sprintf("fgo_cbuf%d", b), fmt.Sprintf("fgo_clen%d", b))
	}
	for _, i := range p.helperTexs[e.Fn] {
		p.ins(".param .u64 fgo_ctex%d", i)
		p.ins("st.param.u64 [fgo_ctex%d], %s", i, p.texRegs[i])
		names = append(names, fmt.Sprintf("fgo_ctex%d", i))
	}
	var out []string
	if e.Fn.Result != nil {
		p.ins("%s", paramDecl("fgo_cret", e.Fn.Result))
		p.ins("call (fgo_cret), %s, (%s)", e.Fn.Name, strings.Join(names, ", "))
		out = p.load(ptxLoc{space: "param", base: "fgo_cret"}, e.Fn.Result)
	} else {
		p.ins("call %s, (%s)", e.Fn.Name, strings.Join(names, ", "))
	}
	p.b.WriteString("\t}\n")
	return out
}

// length returns a register holding the length of the buffer parameter v.
func (p *ptx) length(v *Var) string {
	if n, ok := p.lens[v]; ok {
		return n
	}
	off := fieldOffsets(p.f.Params_.Type)[v.Res.Index]
	return p.load(ptxLoc{space: "param", base: "fgo_params", off: off}, tUint)[0]
}

// helperBuffers returns the entry point buffers the helper h uses,
// directly or through the callees in done, in binding order.
func helperBuffers(h *Func, done map[*Func][]*Var) []*Var {
	seen := map[*Var]bool{}
	var out []*Var
	add := func(v *Var) {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	walkFunc(h, func(e Expr) {
		switch e := e.(type) {
		case *Ref:
			if e.V.Res != nil && e.V.Res.Kind == RBuffer {
				add(e.V)
			}
		case *Len:
			add(e.Buf)
		case *Call:
			for _, v := range done[e.Fn] {
				add(v)
			}
		}
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Res.Binding < out[j].Res.Binding })
	return out
}

// ptxTex is one of the kernel's texture objects: the texture tex read
// with the state of the sampler samp, or, when samp is nil, with point
// filtering at unnormalized coordinates and a zero border, for Load and
// TextureSize.
type ptxTex struct{ tex, samp *Var }

// ptxTextures returns the texture objects the PTX of the kernel f takes,
// in order: by texture binding, each texture's point-filtered object
// first, then its pairs by sampler binding.
func ptxTextures(f *Func) []ptxTex {
	used := map[ptxTex]bool{}
	for _, g := range append(append([]*Func(nil), f.Helpers...), f) {
		walkFunc(g, func(e Expr) {
			if tx, ok := texUse(e); ok {
				used[tx] = true
			}
		})
	}
	var out []ptxTex
	for tx := range used {
		out = append(out, tx)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.tex != b.tex {
			return a.tex.Res.Binding < b.tex.Res.Binding
		}
		if a.samp == nil || b.samp == nil {
			return a.samp == nil && b.samp != nil
		}
		return a.samp.Res.Binding < b.samp.Res.Binding
	})
	return out
}

// PTXTextures describes the texture objects the PTX of the kernel f
// takes, in order, for the CUDA device: "t,s" for each, with the
// binding of its texture and of its sampler (-1 for the point-filtered
// object), separated by semicolons.
func PTXTextures(f *Func) string {
	var out []string
	for _, tx := range ptxTextures(f) {
		s := -1
		if tx.samp != nil {
			s = tx.samp.Res.Binding
		}
		out = append(out, fmt.Sprintf("%d,%d", tx.tex.Res.Binding, s))
	}
	return strings.Join(out, ";")
}

// texUse returns the texture object e reads, if it reads a texture.
func texUse(e Expr) (ptxTex, bool) {
	in, ok := e.(*Intrinsic)
	if !ok {
		return ptxTex{}, false
	}
	switch in.Name {
	case "Sample", "SampleLevel", "SampleGrad":
		return ptxTex{in.Args[0].(*Ref).V, in.Args[1].(*Ref).V}, true
	case "Load", "TextureSize":
		return ptxTex{tex: in.Args[0].(*Ref).V}, true
	}
	return ptxTex{}, false
}

// helperTextures returns the texture objects the helper h uses, directly
// or through its callees, in order.
func (p *ptx) helperTextures(h *Func) []int {
	seen := map[int]bool{}
	walkFunc(h, func(e Expr) {
		if tx, ok := texUse(e); ok {
			seen[p.texIdx[tx]] = true
		}
		if c, ok := e.(*Call); ok {
			for _, i := range p.helperTexs[c.Fn] {
				seen[i] = true
			}
		}
	})
	var out []int
	for i := range seen {
		out = append(out, i)
	}
	sort.Ints(out)
	return out
}

// texture reads a texture: the intrinsic e is SampleLevel, SampleGrad,
// Load or TextureSize.
func (p *ptx) texture(e *Intrinsic) []string {
	tx, _ := texUse(e)
	obj := p.texRegs[p.texIdx[tx]]
	if e.Name == "TextureSize" {
		// Textures made by NewTexture2D have only level 0.
		w, h := p.reg(ptxB32), p.reg(ptxB32)
		p.ins("txq.width.b32 %s, [%s]", w, obj)
		p.ins("txq.height.b32 %s, [%s]", h, obj)
		return []string{w, h}
	}
	var u, v string
	lod := p.scalarConst(tFloat, constant.MakeInt64(0))
	switch e.Name {
	case "Load":
		// The object has unnormalized coordinates: texel (x, y) is
		// centered at (x+0.5, y+0.5). Outside the texture, its border
		// reads zero, as on the CPU device.
		xy := p.expr(e.Args[1])
		half := p.scalarConst(tFloat, constant.MakeFloat64(0.5))
		var c [2]string
		for i := range c {
			f := p.reg(ptxF32)
			p.ins("cvt.rn.f32.s32 %s, %s", f, xy[i])
			c[i] = p.reg(ptxF32)
			p.ins("add.f32 %s, %s, %s", c[i], f, half)
		}
		u, v = c[0], c[1]
	default:
		uv := p.expr(e.Args[2])
		u, v = uv[0], uv[1]
		if e.Name == "SampleLevel" {
			lod = p.expr(e.Args[3])[0]
		} else {
			// Textures made by NewTexture2D have only level 0, so the
			// gradients do not change which level is read.
			p.expr(e.Args[3])
			p.expr(e.Args[4])
		}
	}
	out := []string{p.reg(ptxF32), p.reg(ptxF32), p.reg(ptxF32), p.reg(ptxF32)}
	if e.Name == "Load" {
		p.ins("tex.2d.v4.f32.f32 {%s}, [%s, {%s, %s}]", strings.Join(out, ", "), obj, u, v)
	} else {
		p.ins("tex.level.2d.v4.f32.f32 {%s}, [%s, {%s, %s}], %s", strings.Join(out, ", "), obj, u, v, lod)
	}
	return out
}

// Intrinsics.

func (p *ptx) intrinsic(e *Intrinsic) []string {
	if _, ok := texUse(e); ok {
		return p.texture(e)
	}
	if e.Name == "Barrier" {
		p.ins("bar.sync 0")
		return nil
	}
	if e.Name == "AtomicAdd" {
		buf := e.Args[0].(*Ref)
		l, _ := p.loc(buf)
		l = p.index(l, buf.V.Type.Elem, e.Args[1])
		v := p.expr(e.Args[2])[0]
		r := p.reg(ptxB32)
		p.ins("atom.global.add.%s %s, %s, %s", suffix(e.T), r, l.addr(0), v)
		return []string{r}
	}
	var args [][]string
	for _, a := range e.Args {
		args = append(args, p.expr(a))
	}
	at := e.Args[0].Type()
	st := at.Scalar()
	if ptxComponentwise[e.Name] {
		// Apply the scalar operation to each component, broadcasting
		// scalar arguments (Mix's t).
		var out []string
		for i := range args[0] {
			comp := func(j int) string {
				if len(args[j]) == 1 {
					return args[j][0]
				}
				return args[j][i]
			}
			out = append(out, p.scalarMath(e.Name, st, comp))
		}
		return out
	}
	switch e.Name {
	case "Distance":
		var d []string
		for i := range args[0] {
			d = append(d, p.arith(syntax.Sub, tFloat, args[0][i], args[1][i]))
		}
		return []string{p.unaryFloat("Sqrt", p.dot(st, d, d))}
	case "Reflect": // v - 2*dot(n, v)*n
		d := p.arith(syntax.Mul, tFloat, p.dot(st, args[1], args[0]), ptxFloat(2))
		var out []string
		for i, v := range args[0] {
			out = append(out, p.arith(syntax.Sub, tFloat, v, p.arith(syntax.Mul, tFloat, d, args[1][i])))
		}
		return out
	case "Length":
		return []string{p.unaryFloat("Sqrt", p.dot(st, args[0], args[0]))}
	case "Normalize":
		n := p.unaryFloat("Sqrt", p.dot(st, args[0], args[0]))
		var out []string
		for _, c := range args[0] {
			out = append(out, p.arith(syntax.Div, tFloat, c, n))
		}
		return out
	case "Cross":
		a, b := args[0], args[1]
		var out []string
		for i := range 3 {
			j, k := (i+1)%3, (i+2)%3
			x := p.arith(syntax.Mul, tFloat, a[j], b[k])
			y := p.arith(syntax.Mul, tFloat, a[k], b[j])
			out = append(out, p.arith(syntax.Sub, tFloat, x, y))
		}
		return out
	case "Splat":
		return repeatReg(args[0][0], e.T.N)
	case "Vec.Add", "Vec.Sub", "Vec.Mul", "Vec.Div":
		op := map[string]syntax.Operator{"Vec.Add": syntax.Add, "Vec.Sub": syntax.Sub, "Vec.Mul": syntax.Mul, "Vec.Div": syntax.Div}[e.Name]
		var out []string
		for i := range args[0] {
			out = append(out, p.arith(op, st, args[0][i], args[1][i]))
		}
		return out
	case "Vec.Scale":
		var out []string
		for _, c := range args[0] {
			out = append(out, p.arith(syntax.Mul, st, c, args[1][0]))
		}
		return out
	case "Vec.Dot":
		return []string{p.dot(st, args[0], args[1])}
	case "Mat.MulVec":
		return p.mulVec(args[0], args[1])
	case "Mat.Mul":
		n := e.T.N
		var out []string
		for c := range n {
			out = append(out, p.mulVec(args[0], args[1][n*c:n*c+n])...)
		}
		return out
	case "Transpose":
		n := e.T.N
		var out []string
		for c := range n {
			for r := range n {
				out = append(out, args[0][n*r+c])
			}
		}
		return out
	case "Determinant", "Inverse":
		n := e.Args[0].Type().N
		m := make([][]string, n)
		for c := range m {
			m[c] = args[0][n*c : n*c+n]
		}
		x := newMatExpander(m, func(op syntax.Operator, a, b string) string { return p.arith(op, tFloat, a, b) })
		if e.Name == "Determinant" {
			return []string{x.determinant()}
		}
		one := p.scalarConst(tFloat, constant.MakeInt64(1))
		minusOne := p.scalarConst(tFloat, constant.MakeInt64(-1))
		var out []string
		for _, col := range x.inverse(one, minusOne) {
			out = append(out, col...)
		}
		return out
	}
	panic("fgogpu: no PTX for intrinsic " + e.Name)
}

// ptxComponentwise are the intrinsics that apply a scalar operation to
// each component of their arguments.
var ptxComponentwise = map[string]bool{
	"Sqrt": true, "InverseSqrt": true, "Abs": true, "Floor": true, "Ceil": true, "Trunc": true,
	"Round": true, "Fract": true, "Sign": true, "Sin": true, "Cos": true, "Tan": true,
	"Asin": true, "Acos": true, "Atan": true, "Sinh": true, "Cosh": true, "Tanh": true,
	"Exp": true, "Exp2": true, "Log": true, "Log2": true, "Atan2": true, "Pow": true,
	"Mod": true, "Step": true, "Min": true, "Max": true, "Clamp": true, "Mix": true,
	"Smoothstep": true, "Float32bits": true, "Float32frombits": true,
}

// scalarMath computes the componentwise intrinsic name for one component
// of scalar type t, whose arguments are arg(0), arg(1), ...
func (p *ptx) scalarMath(name string, t *Type, arg func(int) string) string {
	f := func(op syntax.Operator, x, y string) string { return p.arith(op, tFloat, x, y) }
	switch name {
	case "Abs":
		r := p.reg(classOf(t))
		if t.Kind == KUint {
			p.ins("mov.b32 %s, %s", r, arg(0))
		} else {
			p.ins("abs.%s %s, %s", suffix(t), r, arg(0))
		}
		return r
	case "Min", "Max":
		return p.minMax(strings.ToLower(name), t, arg(0), arg(1))
	case "Clamp":
		return p.minMax("min", t, p.minMax("max", t, arg(0), arg(1)), arg(2))
	case "Pow": // 2^(y*log2(x))
		return p.unaryFloat("Exp2", f(syntax.Mul, p.unaryFloat("Log2", arg(0)), arg(1)))
	case "Mix": // x*(1-t) + y*t
		u := f(syntax.Sub, ptxFloat(1), arg(2))
		return f(syntax.Add, f(syntax.Mul, arg(0), u), f(syntax.Mul, arg(1), arg(2)))
	case "Mod": // x - y*floor(x/y)
		return f(syntax.Sub, arg(0), f(syntax.Mul, arg(1), p.unaryFloat("Floor", f(syntax.Div, arg(0), arg(1)))))
	case "Fract":
		return f(syntax.Sub, arg(0), p.unaryFloat("Floor", arg(0)))
	case "Sign": // keeps 0 and NaN
		gt, lt := p.reg(ptxPred), p.reg(ptxPred)
		p.ins("setp.gt.f32 %s, %s, 0f00000000", gt, arg(0))
		p.ins("setp.lt.f32 %s, %s, 0f00000000", lt, arg(0))
		u, r := p.reg(ptxF32), p.reg(ptxF32)
		p.ins("selp.f32 %s, %s, %s, %s", u, ptxFloat(1), arg(0), gt)
		p.ins("selp.f32 %s, %s, %s, %s", r, ptxFloat(-1), u, lt)
		return r
	case "Step":
		lt, r := p.reg(ptxPred), p.reg(ptxF32)
		p.ins("setp.lt.f32 %s, %s, %s", lt, arg(1), arg(0))
		p.ins("selp.f32 %s, %s, %s, %s", r, ptxFloat(0), ptxFloat(1), lt)
		return r
	case "Smoothstep": // t = clamp((x-a)/(b-a), 0, 1); t*t*(3-2t)
		q := f(syntax.Div, f(syntax.Sub, arg(2), arg(0)), f(syntax.Sub, arg(1), arg(0)))
		u := p.minMax("min", tFloat, p.minMax("max", tFloat, q, ptxFloat(0)), ptxFloat(1))
		return f(syntax.Mul, f(syntax.Mul, u, u), f(syntax.Sub, ptxFloat(3), f(syntax.Mul, ptxFloat(2), u)))
	case "Tan":
		return f(syntax.Div, p.unaryFloat("Sin", arg(0)), p.unaryFloat("Cos", arg(0)))
	case "Sinh", "Cosh": // (e^x ∓ e^-x)/2
		a := p.unaryFloat("Exp", arg(0))
		b := f(syntax.Div, ptxFloat(1), a)
		op := syntax.Sub
		if name == "Cosh" {
			op = syntax.Add
		}
		return f(syntax.Mul, f(op, a, b), ptxFloat(0.5))
	case "Tanh": // 1 - 2/(e^2x + 1), which stays finite for large |x|
		e := p.unaryFloat("Exp", f(syntax.Mul, arg(0), ptxFloat(2)))
		return f(syntax.Sub, ptxFloat(1), f(syntax.Div, ptxFloat(2), f(syntax.Add, e, ptxFloat(1))))
	case "Atan":
		return p.atan2(arg(0), ptxFloat(1))
	case "Atan2":
		return p.atan2(arg(0), arg(1))
	case "Asin": // atan2(x, sqrt(1-x*x))
		return p.atan2(arg(0), p.unaryFloat("Sqrt", f(syntax.Sub, ptxFloat(1), f(syntax.Mul, arg(0), arg(0)))))
	case "Acos": // atan2(sqrt(1-x*x), x)
		return p.atan2(p.unaryFloat("Sqrt", f(syntax.Sub, ptxFloat(1), f(syntax.Mul, arg(0), arg(0)))), arg(0))
	case "Float32bits", "Float32frombits":
		c := ptxB32
		if name == "Float32frombits" {
			c = ptxF32
		}
		r := p.reg(c)
		p.ins("mov.b32 %s, %s", r, arg(0))
		return r
	}
	return p.unaryFloat(name, arg(0))
}

// atan2 returns the angle of the point (x, y), as math.Atan2 does, from a
// polynomial approximation of atan on [0, 1] (Abramowitz and Stegun
// 4.4.49, error below 1e-5).
func (p *ptx) atan2(y, x string) string {
	f := func(op syntax.Operator, a, b string) string { return p.arith(op, tFloat, a, b) }
	ax, ay := p.reg(ptxF32), p.reg(ptxF32)
	p.ins("abs.f32 %s, %s", ax, x)
	p.ins("abs.f32 %s, %s", ay, y)
	lo := p.minMax("min", tFloat, ax, ay)
	hi := p.minMax("max", tFloat, ax, ay)
	a := f(syntax.Div, lo, hi)
	zero, a0 := p.reg(ptxPred), p.reg(ptxF32)
	p.ins("setp.eq.f32 %s, %s, 0f00000000", zero, hi) // atan2(0, 0) = 0
	p.ins("selp.f32 %s, 0f00000000, %s, %s", a0, a, zero)
	s := f(syntax.Mul, a0, a0)
	r := ptxFloat(0.0208351)
	for _, c := range []float32{-0.0851330, 0.1801410, -0.3302995, 0.9998660} {
		r = f(syntax.Add, f(syntax.Mul, r, s), ptxFloat(c))
	}
	r = f(syntax.Mul, r, a0)
	steep, r1 := p.reg(ptxPred), p.reg(ptxF32)
	p.ins("setp.gt.f32 %s, %s, %s", steep, ay, ax)
	p.ins("selp.f32 %s, %s, %s, %s", r1, f(syntax.Sub, ptxFloat(math.Pi/2), r), r, steep)
	neg, r2 := p.reg(ptxPred), p.reg(ptxF32)
	p.ins("setp.lt.f32 %s, %s, 0f00000000", neg, x)
	p.ins("selp.f32 %s, %s, %s, %s", r2, f(syntax.Sub, ptxFloat(math.Pi), r1), r1, neg)
	out := p.reg(ptxF32)
	p.ins("copysign.f32 %s, %s, %s", out, y, r2)
	return out
}

func repeatReg(r string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = r
	}
	return out
}

func (p *ptx) unaryFloat(name, x string) string {
	r := p.reg(ptxF32)
	switch name {
	case "Sqrt":
		p.ins("sqrt.rn.f32 %s, %s", r, x)
	case "Floor":
		p.ins("cvt.rmi.f32.f32 %s, %s", r, x)
	case "Ceil":
		p.ins("cvt.rpi.f32.f32 %s, %s", r, x)
	case "Sin":
		p.ins("sin.approx.f32 %s, %s", r, x)
	case "Cos":
		p.ins("cos.approx.f32 %s, %s", r, x)
	case "Exp": // 2^(x*log2(e))
		t := p.reg(ptxF32)
		p.ins("mul.f32 %s, %s, %s", t, x, ptxFloat(float32(math.Log2E)))
		p.ins("ex2.approx.f32 %s, %s", r, t)
	case "InverseSqrt":
		p.ins("rsqrt.approx.f32 %s, %s", r, x)
	case "Trunc":
		p.ins("cvt.rzi.f32.f32 %s, %s", r, x)
	case "Round":
		p.ins("cvt.rni.f32.f32 %s, %s", r, x)
	case "Exp2":
		p.ins("ex2.approx.f32 %s, %s", r, x)
	case "Log2":
		p.ins("lg2.approx.f32 %s, %s", r, x)
	case "Log": // log2(x)*ln(2)
		t := p.reg(ptxF32)
		p.ins("lg2.approx.f32 %s, %s", t, x)
		p.ins("mul.f32 %s, %s, %s", r, t, ptxFloat(float32(math.Ln2)))
	}
	return r
}

func (p *ptx) minMax(op string, t *Type, x, y string) string {
	r := p.reg(classOf(t))
	p.ins("%s.%s %s, %s, %s", op, suffix(t), r, x, y)
	return r
}

func (p *ptx) dot(t *Type, a, b []string) string {
	sum := p.arith(syntax.Mul, t, a[0], b[0])
	for i := 1; i < len(a); i++ {
		sum = p.arith(syntax.Add, t, sum, p.arith(syntax.Mul, t, a[i], b[i]))
	}
	return sum
}

// mulVec multiplies the matrix m, whose components are its columns in
// order, by the vector v.
func (p *ptx) mulVec(m, v []string) []string {
	n := len(v)
	var out []string
	for row := range n {
		var col []string
		for c := range n {
			col = append(col, m[n*c+row])
		}
		out = append(out, p.dot(tFloat, col, v))
	}
	return out
}
