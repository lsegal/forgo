// Copyright 2026 The Fore Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"cmd/compile/internal/syntax"
	"go/constant"
	"go/token"
	"internal/fgoeval"
)

// evalQuote implements the Quote(func(){ ... }) builtin available inside
// //fgo:macro bodies. It captures the function literal's body as an AST
// template (without evaluating it), substitutes any Splice(x) call it finds
// for the value of x in the current macro scope, and returns the
// result as a NodeVal. A single-statement expression template unwraps to
// that expression, so the macro can be used in expression position.
func (in *Interp) evalQuote(sc *scope, call *syntax.CallExpr) Value {
	if len(call.ArgList) != 1 {
		fail("forgo: Quote takes exactly one func literal argument")
	}
	lit, ok := call.ArgList[0].(*syntax.FuncLit)
	if !ok {
		fail("forgo: Quote's argument must be a func literal, e.g. Quote(func(){ ... })")
	}

	body := in.subst(sc, lit.Body).(*syntax.BlockStmt)

	if len(body.List) == 1 {
		if es, ok := body.List[0].(*syntax.ExprStmt); ok {
			return NodeVal{Node: es.X}
		}
		return NodeVal{Node: body.List[0]}
	}
	return NodeVal{Node: body}
}

// subst deep-clones n, replacing every Splice(x) call expression it finds
// with the value of x in the macro: a syntax tree (a macro parameter or
// something quoted) as it is, a computed scalar as a literal.
func (in *Interp) subst(sc *scope, n syntax.Node) syntax.Node {
	if n == nil {
		return nil
	}
	switch x := n.(type) {
	case *syntax.Name:
		nn := *x
		return &nn

	case *syntax.BasicLit:
		nn := *x
		return &nn

	case *syntax.ParenExpr:
		nn := *x
		nn.X = in.substExpr(sc, x.X)
		return &nn

	case *syntax.Operation:
		nn := *x
		nn.X = in.substExpr(sc, x.X)
		if x.Y != nil {
			nn.Y = in.substExpr(sc, x.Y)
		}
		return &nn

	case *syntax.SelectorExpr:
		nn := *x
		nn.X = in.substExpr(sc, x.X)
		return &nn

	case *syntax.IndexExpr:
		nn := *x
		nn.X = in.substExpr(sc, x.X)
		nn.Index = in.substExpr(sc, x.Index)
		return &nn

	case *syntax.CallExpr:
		if name, ok := x.Fun.(*syntax.Name); ok && name.Value == "Splice" {
			if len(x.ArgList) != 1 {
				fail("forgo: Splice takes exactly one argument")
			}
			v := in.evalExpr(sc, x.ArgList[0])
			if nv, ok := v.(NodeVal); ok {
				return nv.Node
			}
			return literalNode(x.Pos(), v)
		}
		nn := *x
		nn.Fun = in.substExpr(sc, x.Fun)
		if x.ArgList != nil {
			args := make([]syntax.Expr, len(x.ArgList))
			for i, a := range x.ArgList {
				args[i] = in.substExpr(sc, a)
			}
			nn.ArgList = args
		}
		return &nn

	case *syntax.ExprStmt:
		nn := *x
		switch n := in.subst(sc, x.X).(type) {
		case syntax.Expr:
			nn.X = n
		default:
			return n // Splice of a statement
		}
		return &nn

	case *syntax.ReturnStmt:
		nn := *x
		if x.Results != nil {
			nn.Results = in.substExpr(sc, x.Results)
		}
		return &nn

	case *syntax.AssignStmt:
		nn := *x
		nn.Lhs = in.substExpr(sc, x.Lhs)
		if x.Rhs != nil {
			nn.Rhs = in.substExpr(sc, x.Rhs)
		}
		return &nn

	case *syntax.IfStmt:
		nn := *x
		nn.Cond = in.substExpr(sc, x.Cond)
		nn.Then = in.subst(sc, x.Then).(*syntax.BlockStmt)
		if x.Else != nil {
			nn.Else = in.subst(sc, x.Else).(syntax.Stmt)
		}
		return &nn

	case *syntax.BlockStmt:
		nn := *x
		list := make([]syntax.Stmt, len(x.List))
		for i, s := range x.List {
			list[i] = in.subst(sc, s).(syntax.Stmt)
		}
		nn.List = list
		return &nn

	default:
		// Node kinds not explicitly handled are returned unchanged; they
		// cannot contain a Splice(...) call created from macro parameters
		// in the templates forgo v1 supports.
		return n
	}
}

// substExpr is subst where the template needs an expression.
func (in *Interp) substExpr(sc *scope, e syntax.Expr) syntax.Expr {
	x, ok := in.subst(sc, e).(syntax.Expr)
	if !ok {
		fail("forgo: cannot splice a statement where an expression is needed")
	}
	return x
}

// checkComptimeArg fails if v, an argument of comptime function fn, is
// syntax: comptime functions take ordinary values.
func (in *Interp) checkComptimeArg(fn string, v Value) {
	if _, ok := v.(NodeVal); ok {
		fail("forgo: cannot pass unevaluated syntax to comptime function %s; use Literal(x) for the value of a literal macro argument", fn)
	}
}

// evalLiteral implements the Literal(x) builtin available inside
// //fgo:macro bodies: the value of the literal that x, a syntax tree,
// consists of. A number may have a sign. Anything else is an error at x's
// position.
func (in *Interp) evalLiteral(sc *scope, call *syntax.CallExpr) Value {
	if len(call.ArgList) != 1 {
		fail("forgo: Literal takes exactly one argument")
	}
	nv, ok := in.evalExpr(sc, call.ArgList[0]).(NodeVal)
	if !ok {
		fail("forgo: Literal's argument must be syntax, such as a macro parameter")
	}
	e, _ := nv.Node.(syntax.Expr)
	if v := literalOf(e); v != nil {
		return v
	}
	panic(runtimeErr{Err: &PosError{Pos: syntax.StartPos(nv.Node), Msg: "argument must be a literal"}})
}

// literalOf returns the value of literal e, or nil if e is not one.
func literalOf(e syntax.Expr) constant.Value {
	switch x := e.(type) {
	case *syntax.ParenExpr:
		return literalOf(x.X)
	case *syntax.BasicLit:
		if x.Kind != syntax.ImagLit {
			return literalValue(x)
		}
	case *syntax.Operation:
		if x.Y != nil || x.Op != syntax.Sub && x.Op != syntax.Add {
			return nil
		}
		v := literalOf(x.X)
		if v == nil || v.Kind() != constant.Int && v.Kind() != constant.Float {
			return nil
		}
		return constant.UnaryOp(tokenFor(x.Op), v, 0)
	}
	return nil
}

// literalNode returns a new literal at pos with scalar value v.
func literalNode(pos syntax.Pos, v Value) syntax.Expr {
	text, kind, neg := fgoeval.LiteralText(v)
	if kind == token.IDENT {
		return syntax.NewName(pos, text)
	}
	lit := &syntax.BasicLit{Value: text}
	lit.SetPos(pos)
	switch kind {
	case token.INT:
		lit.Kind = syntax.IntLit
	case token.FLOAT:
		lit.Kind = syntax.FloatLit
	case token.STRING:
		lit.Kind = syntax.StringLit
	}
	if !neg {
		return lit
	}
	op := &syntax.Operation{Op: syntax.Sub, X: lit}
	op.SetPos(pos)
	return op
}
