// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"fmt"
	"go/constant"
	"strings"

	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types2"
)

// Structured jumps.
//
// GPU code is structured: SPIR-V can only leave the innermost loop, and
// WGSL, GLSL and MSL have no labels and no goto. Lowering leaves a jump
// for every break and continue, naming the statement it leaves: a for
// loop or a switch, whose cases lower to a chain of ifs inside a
// switchRegion. structure then rewrites each jump that does not simply
// break or continue the innermost loop into a flag: the jump sets its
// target's flag (1 for break, 2 for continue) and breaks out of the
// loops between it and the target; the statements it jumps over run
// only while the flag is clear; and after each of those loops, the
// flag breaks out of the next one, until the target's own loop breaks
// or continues. The flag is declared, clear, just before its target.

// jumpTarget is a statement that break or continue can leave.
type jumpTarget struct {
	label string // "" when the statement has no label
	loop  *Loop  // nil for a switch
	loops int    // the loops around its body, counting loop itself
	pos   syntax.Pos

	what string // "for loop" or "switch", for uniformity messages

	flag      *Var // created for the first jump that needs it
	brk, cont bool // a jump sets flag to break or to continue
}

// jumpBreak and jumpContinue are the values a jump stores in its
// target's flag.
const (
	jumpBreak    = 1
	jumpContinue = 2
)

// structure rewrites the jumps and switch regions in body. See above.
func (l *fn) structure(body []Stmt) []Stmt {
	out, _ := l.structList(body, 0)
	return out
}

// structList rewrites list, with loops loops around it, and returns the
// targets of the jumps that can leave it through a flag.
func (l *fn) structList(list []Stmt, loops int) (out []Stmt, pending []*jumpTarget) {
	for i, s := range list {
		o, p := l.structStmt(s, loops)
		out = append(out, o...)
		if len(o) > 0 {
			if _, ok := o[len(o)-1].(*Branch); ok {
				// The rest of list cannot run.
				return out, union(pending, p)
			}
		}
		if len(p) > 0 && i+1 < len(list) {
			rest, rp := l.structList(list[i+1:], loops)
			if len(rest) > 0 {
				out = append(out, l.guard(p, rest))
			}
			return out, union(p, rp)
		}
		pending = union(pending, p)
	}
	return out, pending
}

// guard returns an If that runs list only when no jump to a target in p
// has set its flag.
func (l *fn) guard(p []*jumpTarget, list []Stmt) Stmt {
	var cond Expr
	for _, t := range p {
		c := &Binary{Op: syntax.Eql, X: &Ref{V: t.flag}, Y: intConst(0), T: tBool}
		if cond == nil {
			cond = c
			continue
		}
		and := &Binary{Op: syntax.AndAnd, X: cond, Y: c, T: tBool}
		l.c.pos[and] = p[0].pos
		cond = and
	}
	g := &If{Cond: cond, Then: list, kind: p[0].what}
	l.c.pos[g] = p[0].pos
	return g
}

func (l *fn) structStmt(s Stmt, loops int) ([]Stmt, []*jumpTarget) {
	switch s := s.(type) {
	case *jump:
		t := s.to
		if t.loop != nil && t.loops == loops {
			return []Stmt{&Branch{Break: s.brk}}, nil
		}
		if t.flag == nil {
			t.flag = l.newVar("jump", tInt)
		}
		code := jumpContinue
		if s.brk {
			code = jumpBreak
			t.brk = true
		} else {
			t.cont = true
		}
		out := []Stmt{&Assign{LHS: &Ref{V: t.flag}, RHS: intConst(int64(code))}}
		if loops > t.loops {
			out = append(out, &Branch{Break: true})
		}
		return out, []*jumpTarget{t}
	case *If:
		var p1, p2 []*jumpTarget
		s.Then, p1 = l.structList(s.Then, loops)
		s.Else, p2 = l.structList(s.Else, loops)
		return []Stmt{s}, union(p1, p2)
	case *Block:
		var p []*jumpTarget
		s.Body, p = l.structList(s.Body, loops)
		return []Stmt{s}, p
	case *switchRegion:
		body, p := l.structList(s.Body, loops)
		p = without(p, s.to)
		if s.to.flag != nil {
			body = append([]Stmt{&Decl{V: s.to.flag, Init: intConst(0)}}, body...)
		}
		return []Stmt{&Block{Body: body}}, p
	case *Loop:
		var p []*jumpTarget
		s.Body, p = l.structList(s.Body, loops+1)
		var out []Stmt
		if t := s.target; t != nil && t.flag != nil {
			out = append(out, &Decl{V: t.flag, Init: intConst(0)})
		}
		out = append(out, s)
		// Each pending jump has left this loop. Finish the ones whose
		// target is the loop around it, and leave that loop for the
		// others that are in a loop further out.
		var rest []*jumpTarget
		for _, t := range p {
			flag := &Ref{V: t.flag}
			if t.loop != nil && t.loops == loops {
				if t.brk {
					out = append(out, l.check(t, jumpBreak, &Branch{Break: true}))
				}
				if t.cont {
					out = append(out, l.check(t, jumpContinue, &Assign{LHS: flag, RHS: intConst(0)}, &Branch{}))
				}
				continue
			}
			if t.loops < loops {
				out = append(out, l.check(t, 0, &Branch{Break: true}))
			}
			rest = append(rest, t)
		}
		return out, rest
	}
	return []Stmt{s}, nil
}

// check returns an If that runs then when t's flag is code, or when it
// is set at all for code 0.
func (l *fn) check(t *jumpTarget, code int64, then ...Stmt) Stmt {
	op := syntax.Eql
	if code == 0 {
		op = syntax.Neq
	}
	s := &If{Cond: &Binary{Op: op, X: &Ref{V: t.flag}, Y: intConst(code), T: tBool}, Then: then, kind: t.what}
	l.c.pos[s] = t.pos
	return s
}

func intConst(n int64) Expr { return &Const{T: tInt, Val: constant.MakeInt64(n)} }

// union returns the targets in a or b, in order.
func union(a, b []*jumpTarget) []*jumpTarget {
	a = append([]*jumpTarget(nil), a...)
	for _, t := range b {
		if !contains(a, t) {
			a = append(a, t)
		}
	}
	return a
}

func contains(list []*jumpTarget, t *jumpTarget) bool {
	for _, u := range list {
		if u == t {
			return true
		}
	}
	return false
}

func without(list []*jumpTarget, t *jumpTarget) []*jumpTarget {
	var out []*jumpTarget
	for _, u := range list {
		if u != t {
			out = append(out, u)
		}
	}
	return out
}

// jumpTarget returns the loop or switch the break or continue s leaves.
func (l *fn) jumpTarget(s *syntax.BranchStmt) *jumpTarget {
	for i := len(l.targets) - 1; i >= 0; i-- {
		t := l.targets[i]
		switch {
		case s.Label != nil:
			if t.label == s.Label.Value {
				return t
			}
		case s.Tok == syntax.Break || t.loop != nil:
			return t
		}
	}
	l.c.errorf(s.Pos(), "%s outside a for loop or switch is not supported in GPU code", s.Tok)
	return nil
}

// switchStmt lowers the switch s, labeled label, to a chain of ifs: the
// tag is evaluated once, then each case's values are compared with it
// from top to bottom, and the default case runs when none matches.
func (l *fn) switchStmt(s *syntax.SwitchStmt, label string) []Stmt {
	c := l.c
	var out []Stmt
	if s.Init != nil {
		out = append(out, l.stmt(s.Init)...)
	}
	var tag *Var
	if s.Tag != nil {
		if _, ok := s.Tag.(*syntax.TypeSwitchGuard); ok {
			c.errorf(s.Pos(), "type switches are not supported in GPU code")
			return nil
		}
		e := l.expr(s.Tag)
		if e == nil {
			return nil
		}
		if !e.Type().IsScalar() {
			c.errorf(s.Tag.Pos(), "a switch in GPU code can only compare bool, integer and float values, not %s values", e.Type().Kind)
			return nil
		}
		tag = l.newVar("tag", e.Type())
		out = append(out, &Decl{V: tag, Init: e})
	}
	t := &jumpTarget{label: label, loops: l.loops, pos: s.Pos(), what: "switch"}
	l.targets = append(l.targets, t)
	defer func() { l.targets = l.targets[:len(l.targets)-1] }()
	type clause struct {
		cond Expr
		body []Stmt
	}
	var clauses []clause
	var def []Stmt
	for _, cc := range s.Body {
		var cond Expr
		for _, v := range syntax.UnpackListExpr(cc.Cases) {
			var e Expr
			if tag != nil {
				if x := l.expr(v); x != nil {
					e = l.binary(v.Pos(), syntax.Eql, &Ref{V: tag}, convertConst(x, tag.Type), tBool)
				}
			} else {
				e = l.cond(v)
			}
			if e == nil {
				continue
			}
			if cond == nil {
				cond = e
			} else {
				cond = l.binary(v.Pos(), syntax.OrOr, cond, e, tBool)
			}
		}
		body := l.block(cc.Body)
		switch {
		case cc.Cases == nil:
			def = body
		case cond != nil:
			clauses = append(clauses, clause{cond, body})
		}
	}
	chain := def
	for i := len(clauses) - 1; i >= 0; i-- {
		is := &If{Cond: clauses[i].cond, Then: clauses[i].body, Else: chain, kind: "switch"}
		c.pos[is] = s.Pos()
		chain = []Stmt{is}
	}
	out = append(out, &switchRegion{to: t, Body: chain})
	return []Stmt{&Block{Body: out}}
}

// convertConst returns x converted to t when it is a constant of another
// type.
func convertConst(x Expr, t *Type) Expr {
	k, ok := x.(*Const)
	if !ok || k.T == t || !t.IsNumeric() || !k.T.IsNumeric() {
		return x
	}
	v := k.Val
	if t.Kind == KFloat {
		v = constant.ToFloat(v)
	} else {
		v = constant.ToInt(v)
	}
	return &Const{T: t, Val: v}
}

// Several results.
//
// A helper with several results returns one struct that holds them,
// on every target. A call to it is always held in a variable, whose
// fields the assignment or return that made the call reads.

// resultsType returns the struct that holds the results res of obj.
// Helpers whose results have the same GPU types share it, in every
// package: its Key names the result types, and libraries intern imported
// structs by their Key.
func (c *compiler) resultsType(pos syntax.Pos, obj *types2.Func, res *types2.Tuple) *Type {
	var fields []*Field
	var keys []string
	for i := range res.Len() {
		r := res.At(i)
		t, why := c.typeOf(r.Type())
		if t == nil {
			c.errorf(pos, "result %d of %s, called from GPU code: %s", i+1, obj.Name(), why)
			return nil
		}
		if !t.IsValue() {
			c.errorf(pos, "result %d of %s, called from GPU code, cannot be a %s", i+1, obj.Name(), types2.TypeString(r.Type(), func(p *types2.Package) string { return p.Name() }))
			return nil
		}
		keys = append(keys, portableKey(t))
		fields = append(fields, &Field{Name: fmt.Sprintf("r%d", i), Type: t})
	}
	key := "fgo/gpu.results(" + strings.Join(keys, ",") + ")"
	if old := c.types["go:"+key]; old != nil {
		return old
	}
	st := &Type{Kind: KStruct, Name: c.uniqueName("fgo_results"), GoName: types2.TypeString(res, func(p *types2.Package) string { return "" }), Key: key, Fields: fields}
	c.types["go:"+key] = st
	c.types["struct "+st.Name] = st
	return st
}

// results lowers x, a call with n results, and returns a statement that
// holds them in a variable, and expressions that read each of them.
func (l *fn) results(x syntax.Expr, n int) ([]Stmt, []Expr) {
	if tup, ok := x.GetTypeInfo().Type.(*types2.Tuple); !ok || tup.Len() != n {
		l.c.errorf(x.Pos(), "this multiple-value assignment is not supported in GPU code")
		return nil, nil
	}
	e := l.expr(x)
	if e == nil {
		return nil, nil
	}
	return l.unpack(x.Pos(), e, n)
}

// unpack holds e, a struct of n results, in a variable, and returns the
// expressions that read them.
func (l *fn) unpack(pos syntax.Pos, e Expr, n int) ([]Stmt, []Expr) {
	t := e.Type()
	if t == nil || t.Kind != KStruct || len(t.Fields) != n {
		l.c.errorf(pos, "this multiple-value call is not supported in GPU code")
		return nil, nil
	}
	tmp := l.newVar("res", t)
	var rs []Expr
	for i, f := range t.Fields {
		rs = append(rs, &FieldOf{X: &Ref{V: tmp}, I: i, T: f.Type})
	}
	return []Stmt{&Decl{V: tmp, Init: e}}, rs
}

// returnStmt lowers the return statement s. A helper with several
// results returns them in its Result struct.
func (l *fn) returnStmt(s *syntax.ReturnStmt) []Stmt {
	results := syntax.UnpackListExpr(s.Results)
	var out []Stmt
	var exprs []Expr
	switch {
	case len(results) == 0:
		for _, v := range l.named {
			exprs = append(exprs, &Ref{V: v})
		}
	case l.nresults > 1 && len(results) == 1:
		// return f(), where f has results of the same types.
		e := l.expr(results[0])
		if e == nil {
			return nil
		}
		if e.Type() == l.f.Result {
			return []Stmt{&Return{Results: []Expr{e}}}
		}
		out, exprs = l.unpack(results[0].Pos(), e, l.nresults)
		if exprs == nil {
			return nil
		}
	default:
		for _, x := range results {
			exprs = append(exprs, l.expr(x))
		}
	}
	if l.nresults > 1 {
		for _, e := range exprs {
			if e == nil {
				return nil
			}
		}
		exprs = []Expr{&Composite{T: l.f.Result, Elems: exprs}}
	}
	return append(out, &Return{Results: exprs})
}
