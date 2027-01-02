// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"fmt"
	"path/filepath"

	"cmd/compile/internal/syntax"
)

// Uniformity analysis.
//
// Every invocation of a workgroup must reach the same gpu.Barrier, and
// gpu.Sample and the derivatives (gpu.Dpdx, gpu.Dpdy, gpu.Fwidth) need
// their neighboring fragments to run them too: gpu.Sample computes the
// texture's mip level from derivatives, which come from the neighbors. WGSL checks both statically
// with its uniformity analysis, and WebGPU rejects a shader that breaks
// the rules; on the other backends such a barrier is undefined behavior
// and such a sample or derivative reads undefined values. checkUniformity
// follows the WGSL rules over the IR, so that every kernel and fragment
// shader it accepts also passes Tint's and naga's checks:
//
//   - Values are uniform unless they derive from a per-invocation
//     source: gpu.GlobalInvocationID, gpu.LocalInvocationID,
//     gpu.FragCoord, gpu.FrontFacing, a fragment shader's varyings, data read from a
//     gpu.Buffer or gpu.Shared, gpu.AtomicAdd's result, or a texel read
//     with gpu.Sample. Kernel value parameters, uniform structs, buffer
//     lengths, gpu.WorkgroupID and constants are uniform. A variable assigned in non-uniform control flow becomes
//     non-uniform. Variables are tracked flow-insensitively: once
//     non-uniform, always non-uniform.
//   - Control flow becomes non-uniform inside an if or a for loop whose
//     condition is non-uniform (including the right operand of && and ||
//     after a non-uniform left operand). After an if, it is uniform again
//     when neither branch can return, break or continue; otherwise it
//     stays as non-uniform as either branch ends. Inside a loop, control
//     flow is as non-uniform as the loop's body ever ends (a non-uniform
//     break or continue makes the next iteration non-uniform). After the
//     loop it is uniform again unless the body can return.
//   - Unlike in WGSL, where discard makes an invocation a helper
//     invocation that goes on, control flow is non-uniform after a
//     gpu.Discard in non-uniform control flow, because Vulkan's OpKill
//     and OpenGL's discard stop the invocation.
//   - A helper is analyzed at each call, with its parameters as uniform
//     as the arguments and the caller's control flow; its result is
//     non-uniform when it returns a non-uniform value or returns from
//     non-uniform control flow.

// reason says why a value or the control flow is non-uniform; nil means
// uniform.
type reason struct {
	what string     // a value: its per-invocation source
	kind string     // control flow: "if" or "for loop"
	pos  syntax.Pos // control flow: the statement
	cond *reason    // control flow: why its condition is non-uniform
}

func join(rs ...*reason) *reason {
	for _, r := range rs {
		if r != nil {
			return r
		}
	}
	return nil
}

// behaviors is a set of ways a statement can end, as in WGSL.
type behaviors uint8

const (
	bNext behaviors = 1 << iota
	bBreak
	bContinue
	bReturn
)

type uniformity struct {
	c       *compiler
	taint   map[*Var]*reason // the current function's non-uniform variables
	ret     *reason          // why the current helper's result is non-uniform
	killed  *reason          // a gpu.Discard reached in non-uniform control flow
	changes int              // taint transitions in the current function
	calls   []uniformCall    // the helper calls being analyzed, outermost first
}

type uniformCall struct {
	fn  *Func
	pos syntax.Pos
}

// checkUniformity reports every gpu.Barrier, gpu.Sample or derivative
// the entry point f can reach in non-uniform control flow.
func (c *compiler) checkUniformity(f *Func) {
	u := &uniformity{c: c, taint: map[*Var]*reason{}}
	for _, in := range f.Inputs {
		if in.Kind == InVarying {
			u.taint[in.Var] = &reason{what: "the fragment shader's varyings"}
		}
	}
	u.stmts(f.Body, nil)
}

func (u *uniformity) mark(v *Var, r *reason) {
	if r != nil && u.taint[v] == nil {
		u.taint[v] = r
		u.changes++
	}
}

// stmts analyzes list entered with control flow cf, and returns the
// control flow after it and how it can end.
func (u *uniformity) stmts(list []Stmt, cf *reason) (*reason, behaviors) {
	beh := bNext
	for _, s := range list {
		var b behaviors
		cf, b = u.stmt(s, cf)
		// After a gpu.Discard in non-uniform control flow, only some
		// invocations go on on the backends where it stops them.
		cf = join(cf, u.killed)
		if beh&bNext != 0 {
			beh = beh&^bNext | b
		}
	}
	return cf, beh
}

func (u *uniformity) stmt(s Stmt, cf *reason) (*reason, behaviors) {
	switch s := s.(type) {
	case *Decl:
		r := cf
		if s.Init != nil {
			r = join(u.expr(s.Init, cf), cf)
		}
		u.mark(s.V, r)
	case *Assign:
		r := u.expr(s.RHS, cf)
		if v, idx := u.lvalue(s.LHS, cf); v != nil {
			u.mark(v, join(r, idx, cf))
		}
	case *ExprStmt:
		u.expr(s.X, cf)
	case *Block:
		return u.stmts(s.Body, cf)
	case *If:
		v := cf
		if r := u.expr(s.Cond, cf); r != nil && cf == nil {
			kind := s.kind
			if kind == "" {
				kind = "if"
			}
			v = &reason{kind: kind, pos: u.c.pos[s], cond: r}
		}
		cf1, b1 := u.stmts(s.Then, v)
		cf2, b2 := u.stmts(s.Else, v)
		b := b1 | b2
		if b == bNext {
			return cf, b
		}
		return join(cf, cf1, cf2), b
	case *Loop:
		head := cf
		var beh behaviors
		for {
			n := u.changes
			body := head
			if s.Cond != nil {
				if r := u.expr(s.Cond, head); r != nil && head == nil {
					body = &reason{kind: "for loop", pos: u.c.pos[s], cond: r}
				}
			}
			end, b := u.stmts(s.Body, body)
			end, _ = u.stmts(s.Post, end)
			beh = b
			next := join(head, end)
			if next == head && u.changes == n {
				break
			}
			head = next
		}
		if beh&bReturn == 0 {
			// Invocations that left the loop wait for the others.
			return cf, bNext
		}
		return join(cf, head), bNext | bReturn
	case *Branch:
		if s.Break {
			return cf, bBreak
		}
		return cf, bContinue
	case *Return:
		for _, r := range s.Results {
			u.ret = join(u.ret, u.expr(r, cf))
		}
		u.ret = join(u.ret, cf)
		return cf, bReturn
	}
	return cf, bNext
}

// lvalue analyzes the location x is assigned to. It returns the local
// variable that holds it, or nil for buffer and shared memory, and why
// the indexes used to reach it are non-uniform.
func (u *uniformity) lvalue(x Expr, cf *reason) (*Var, *reason) {
	switch x := x.(type) {
	case *Ref:
		if x.V.Shared || x.V.Res != nil {
			return nil, nil
		}
		return x.V, nil
	case *FieldOf:
		return u.lvalue(x.X, cf)
	case *Index:
		v, r := u.lvalue(x.X, cf)
		return v, join(r, u.expr(x.I, cf))
	}
	u.expr(x, cf)
	return nil, nil
}

// expr analyzes e, evaluated in control flow cf, and returns why its
// value is non-uniform.
func (u *uniformity) expr(e Expr, cf *reason) *reason {
	switch e := e.(type) {
	case nil, *Const, *Len, *Zero:
		return nil
	case *Ref:
		if e.V.Shared {
			return &reason{what: "data read from gpu.Shared memory"}
		}
		return u.taint[e.V]
	case *Builtin:
		switch e.Name {
		case "WorkgroupID":
			return nil
		}
		return &reason{what: "gpu." + e.Name}
	case *Unary:
		return u.expr(e.X, cf)
	case *Binary:
		x := u.expr(e.X, cf)
		if e.Op == syntax.AndAnd || e.Op == syntax.OrOr {
			// The right operand is evaluated only when the left one
			// does not decide the result.
			y := cf
			if x != nil && cf == nil {
				y = &reason{kind: "right operand of " + e.Op.String(), pos: u.c.pos[e], cond: x}
			}
			return join(x, u.expr(e.Y, y))
		}
		return join(x, u.expr(e.Y, cf))
	case *Conv:
		return u.expr(e.X, cf)
	case *Swizzle:
		return u.expr(e.X, cf)
	case *FieldOf:
		return u.expr(e.X, cf)
	case *Index:
		x := u.expr(e.X, cf)
		i := u.expr(e.I, cf)
		if r, ok := e.X.(*Ref); ok && r.V.Res != nil && r.V.Res.Kind == RBuffer {
			x = &reason{what: "data read from a gpu.Buffer"}
		}
		return join(x, i)
	case *Composite:
		var r *reason
		for _, x := range e.Elems {
			r = join(r, u.expr(x, cf))
		}
		return r
	case *Intrinsic:
		var r *reason
		for _, x := range e.Args {
			r = join(r, u.expr(x, cf))
		}
		switch e.Name {
		case "Barrier":
			if cf != nil {
				u.report(e, cf)
			}
			return nil
		case "Sample":
			if cf != nil {
				u.report(e, cf)
			}
			return &reason{what: "a texel read with gpu.Sample"}
		case "Tex.Sample", "Tex.SampleCompare":
			// SampleArray, SampleCube, Sample3D, SampleCompare and the
			// texture types' Sample and SampleCompare methods.
			if cf != nil {
				u.report(e, cf)
			}
			return &reason{what: "a texel read with an implicit mip level"}
		case "Dpdx", "Dpdy", "Fwidth":
			if cf != nil {
				u.report(e, cf)
			}
		case "Discard":
			if cf != nil && u.killed == nil {
				u.killed = &reason{kind: "gpu.Discard", pos: u.c.pos[e], cond: cf}
				u.changes++
			}
			return nil
		case "AtomicAdd":
			return &reason{what: "gpu.AtomicAdd's result"}
		}
		return r
	case *Call:
		args := make([]*reason, len(e.Args))
		for i, x := range e.Args {
			args[i] = u.expr(x, cf)
		}
		return u.call(e, args, cf)
	}
	return nil
}

// call analyzes the helper call e, with arguments as non-uniform as
// args, in control flow cf, and returns why its result is non-uniform.
func (u *uniformity) call(e *Call, args []*reason, cf *reason) *reason {
	taint, ret, changes := u.taint, u.ret, u.changes
	u.taint, u.ret = map[*Var]*reason{}, nil
	for i, p := range e.Fn.Params {
		if args[i] != nil {
			u.taint[p] = args[i]
		}
	}
	u.calls = append(u.calls, uniformCall{e.Fn, u.c.pos[e]})
	u.stmts(e.Fn.Body, cf)
	u.calls = u.calls[:len(u.calls)-1]
	r := u.ret
	u.taint, u.ret, u.changes = taint, ret, changes
	if e.Fn.Result == nil {
		return nil
	}
	return r
}

// report reports the gpu.Barrier, gpu.Sample or derivative call in, in
// non-uniform control flow cf.
func (u *uniformity) report(in *Intrinsic, cf *reason) {
	pos := u.c.pos[in]
	msg := "gpu.Barrier must be reached by every invocation of the workgroup, but it is in non-uniform control flow"
	hint := ""
	switch {
	case in.Name == "Sample":
		msg = "gpu.Sample must be called in uniform control flow, where neighboring fragments run it too to pick the texture's mip level, but it is in non-uniform control flow"
		hint = "; call gpu.Sample before the condition and use its result there"
	case in.Name == "Tex.Sample" || in.Name == "Tex.SampleCompare":
		msg = "this texture read picks its mip level from neighboring fragments, so it must be called in uniform control flow, but it is in non-uniform control flow"
		hint = "; read before the condition and use the result there, or read an explicit level with SampleLevel or SampleCompareLevel"
	case in.Name != "Barrier":
		msg = "gpu." + in.Name + " takes a derivative from neighboring invocations, so it must be in uniform control flow, but it is not"
		hint = "; take the derivative before the condition and use its result there"
	}
	for i := len(u.calls) - 1; i >= 0; i-- {
		msg += fmt.Sprintf(" (in %s, called at %s)", u.calls[i].fn.GoName, where(u.calls[i].pos, pos))
	}
	u.c.errorf(pos, "%s: %s%s", msg, explain(cf, pos, 0), hint)
}

// explain explains cf, a non-uniform control flow, in a message about
// something at rel.
func explain(cf *reason, rel syntax.Pos, depth int) string {
	if cf.kind == "gpu.Discard" {
		return fmt.Sprintf("the gpu.Discard at %s may have stopped other invocations, because %s", where(cf.pos, rel), explain(cf.cond, rel, depth+1))
	}
	s := fmt.Sprintf("the %s at %s depends on ", cf.kind, where(cf.pos, rel))
	switch {
	case cf.cond.kind == "":
		s += cf.cond.what
	case depth >= 4:
		s += "a value assigned in non-uniform control flow"
	default:
		s += "a value assigned where " + explain(cf.cond, rel, depth+1)
	}
	return s
}

// where describes pos for a message about something at rel.
func where(pos, rel syntax.Pos) string {
	if !pos.IsKnown() {
		return "an unknown position"
	}
	if rel.IsKnown() && pos.RelFilename() == rel.RelFilename() {
		return fmt.Sprintf("line %d", pos.RelLine())
	}
	return fmt.Sprintf("%s:%d", filepath.Base(pos.RelFilename()), pos.RelLine())
}
