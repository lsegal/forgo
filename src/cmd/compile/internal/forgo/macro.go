// Copyright 2026 The Fore Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"cmd/compile/internal/syntax"
	"go/constant"
	"go/token"
	"internal/fgoeval"
	"reflect"
)

// quote returns the expression evaluating call, a call of Quote in a macro.
// Its arguments are those of the Splice calls in the template.
func (in *Interp) quote(call *syntax.CallExpr) fgoeval.Expr {
	h := &fgoeval.Host{Src: at(call)}
	splices := map[*syntax.CallExpr]int{}
	syntax.Inspect(call, func(n syntax.Node) bool {
		c, ok := n.(*syntax.CallExpr)
		if !ok || spliceCall(c) == nil {
			return true
		}
		if len(c.ArgList) == 1 {
			splices[c] = len(h.Args)
			h.Args = append(h.Args, in.expr(c.ArgList[0]))
		}
		return false
	})
	h.Eval = func(arg func(i int) Value) Value {
		return in.evalQuote(call, func(c *syntax.CallExpr) Value {
			i, ok := splices[c]
			if !ok {
				fail("forgo: Splice takes exactly one argument")
			}
			return arg(i)
		})
	}
	return h
}

// literal returns the expression evaluating call, a call of Literal in a
// macro.
func (in *Interp) literal(call *syntax.CallExpr) fgoeval.Expr {
	h := &fgoeval.Host{Src: at(call)}
	for _, a := range call.ArgList {
		h.Args = append(h.Args, in.expr(a))
	}
	h.Eval = func(arg func(i int) Value) Value {
		if len(h.Args) != 1 {
			fail("forgo: Literal takes exactly one argument")
		}
		return evalLiteral(arg(0))
	}
	return h
}

// evalQuote implements the Quote(func(){ ... }) builtin available inside
// //fgo:macro bodies. It captures the function literal's body as an AST
// template (without evaluating it), substitutes any Splice(x) call it finds
// for the value of x, which arg evaluates, and returns the
// result as a NodeVal. A single-statement expression template unwraps to
// that expression, so the macro can be used in expression position.
func (in *Interp) evalQuote(call *syntax.CallExpr, arg func(splice *syntax.CallExpr) Value) Value {
	if len(call.ArgList) != 1 {
		fail("forgo: Quote takes exactly one func literal argument")
	}
	lit, ok := call.ArgList[0].(*syntax.FuncLit)
	if !ok {
		fail("forgo: Quote's argument must be a func literal, e.g. Quote(func(){ ... })")
	}

	body := in.subst(lit.Body, arg).(*syntax.BlockStmt)

	if len(body.List) == 1 {
		if es, ok := body.List[0].(*syntax.ExprStmt); ok {
			return NodeVal{Node: es.X}
		}
		return NodeVal{Node: body.List[0]}
	}
	return NodeVal{Node: body}
}

// subst deep-clones n, replacing every Splice(x) call expression it finds
// with the value of x in the macro: a copy of a syntax tree (a macro
// parameter or something quoted), or a literal for a computed scalar. A
// statement can be spliced where the template has Splice as a statement.
func (in *Interp) subst(n syntax.Node, arg func(*syntax.CallExpr) Value) syntax.Node {
	return copyTree(n, in.TemplatePos, func(n syntax.Node) syntax.Node {
		switch n := n.(type) {
		case *syntax.ExprStmt:
			if call := spliceCall(n.X); call != nil {
				tree := in.splice(call, arg(call))
				x, ok := tree.(syntax.Expr)
				if !ok {
					return tree
				}
				s := &syntax.ExprStmt{X: x}
				s.SetPos(x.Pos())
				return s
			}
		case *syntax.CallExpr:
			if call := spliceCall(n); call != nil {
				return in.splice(call, arg(call))
			}
		}
		return nil
	})
}

// spliceCall returns e if it is a call of Splice, or else nil.
func spliceCall(e syntax.Expr) *syntax.CallExpr {
	if call, ok := e.(*syntax.CallExpr); ok {
		if name, ok := call.Fun.(*syntax.Name); ok && name.Value == "Splice" {
			return call
		}
	}
	return nil
}

// splice returns the tree that call, a call of Splice, is replaced by if
// its argument is v.
func (in *Interp) splice(call *syntax.CallExpr, v Value) syntax.Node {
	if nv, ok := v.(NodeVal); ok {
		return copyTree(nv.Node, nil, nil)
	}
	pos := call.Pos()
	if in.TemplatePos != nil {
		pos = in.TemplatePos(pos)
	}
	return literalNode(pos, v)
}

// evalLiteral implements the Literal(x) builtin available inside
// //fgo:macro bodies: the value of the literal that x, a syntax tree,
// consists of. A number may have a sign. Anything else is an error at x's
// position.
func evalLiteral(x Value) Value {
	nv, ok := x.(NodeVal)
	if !ok {
		fail("forgo: Literal's argument must be syntax, such as a macro parameter")
	}
	e, _ := nv.Node.(syntax.Expr)
	if v := literalOf(e); v != nil {
		return v
	}
	panic(fgoeval.Error{Err: &fgoeval.ArgError{Node: nv.Node, Msg: "argument must be a literal"}})
}

// literalOf returns the value of literal e, or nil if e is not one.
func literalOf(e syntax.Expr) constant.Value {
	switch x := e.(type) {
	case *syntax.ParenExpr:
		return literalOf(x.X)
	case *syntax.BasicLit:
		if x.Kind != syntax.ImagLit {
			return constant.MakeFromLiteral(x.Value, literals[x.Kind], 0)
		}
	case *syntax.Operation:
		if x.Y != nil || x.Op != syntax.Sub && x.Op != syntax.Add {
			return nil
		}
		v := literalOf(x.X)
		if v == nil || v.Kind() != constant.Int && v.Kind() != constant.Float {
			return nil
		}
		return constant.UnaryOp(operators[x.Op], v, 0)
	}
	return nil
}

// literalNode returns a new literal at pos with scalar value v. true and
// false are qualified names, whatever the package declares them as.
func literalNode(pos syntax.Pos, v Value) syntax.Expr {
	text, kind, neg := fgoeval.LiteralText(v)
	if kind == token.IDENT {
		return syntax.NewName(pos, fgoeval.Qualified("", text))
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

// Replace returns a deep copy of n in which nodes for which replace returns
// a node are replaced by it.
func Replace(n syntax.Node, replace func(syntax.Node) syntax.Node) syntax.Node {
	return copyTree(n, nil, replace)
}

var nodeType = reflect.TypeFor[syntax.Node]()

// copyTree deep copies syntax tree n, except that nodes for which replace
// returns a node are replaced by it. The copies are at the positions that
// newPos returns. Both functions may be nil. Pointers between
// nodes of the tree (such as a branch statement's target) point between the
// copies.
func copyTree(n syntax.Node, newPos func(syntax.Pos) syntax.Pos, replace func(syntax.Node) syntax.Node) syntax.Node {
	memo := map[any]reflect.Value{}
	var cp func(v reflect.Value) reflect.Value
	cp = func(v reflect.Value) reflect.Value {
		switch v.Kind() {
		case reflect.Pointer:
			if v.IsNil() || !v.Type().Implements(nodeType) || v.Elem().Kind() != reflect.Struct {
				return v // positions' bases, groups, pragmas: shared
			}
			if c, ok := memo[v.Interface()]; ok {
				return c
			}
			if replace != nil {
				if r := replace(v.Interface().(syntax.Node)); r != nil {
					return reflect.ValueOf(r)
				}
			}
			c := reflect.New(v.Type().Elem())
			memo[v.Interface()] = c
			c.Elem().Set(v.Elem())
			for i := 0; i < c.Elem().NumField(); i++ {
				if f := c.Elem().Field(i); f.CanSet() {
					f.Set(cp(f))
				}
			}
			if newPos != nil {
				c := c.Interface().(syntax.Node)
				c.SetPos(newPos(c.Pos()))
			}
			return c
		case reflect.Struct: // the positions of closing braces
			if pos, ok := v.Interface().(syntax.Pos); ok && newPos != nil {
				return reflect.ValueOf(newPos(pos))
			}
			return v
		case reflect.Interface:
			if v.IsNil() {
				return v
			}
			c := reflect.New(v.Type()).Elem()
			e := cp(v.Elem())
			if !e.Type().AssignableTo(v.Type()) {
				fail("forgo: Splice used where a %s can't be", e.Type())
			}
			c.Set(e)
			return c
		case reflect.Slice:
			if v.IsNil() {
				return v
			}
			c := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			for i := 0; i < v.Len(); i++ {
				c.Index(i).Set(cp(v.Index(i)))
			}
			return c
		case reflect.Array: // SliceExpr's indexes
			c := reflect.New(v.Type()).Elem()
			for i := 0; i < v.Len(); i++ {
				c.Index(i).Set(cp(v.Index(i)))
			}
			return c
		}
		return v
	}
	return cp(reflect.ValueOf(n)).Interface().(syntax.Node)
}
