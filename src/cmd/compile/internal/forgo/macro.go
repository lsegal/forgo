// Copyright 2026 The Fore Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"cmd/compile/internal/syntax"
	"reflect"
)

// evalQuote implements the Quote(func(){ ... }) builtin available inside
// //fgo:macro bodies. It captures the function literal's body as an AST
// template (without evaluating it), substitutes any Splice(x) call it finds
// for the NodeVal bound to x in the current macro scope, and returns the
// result as a NodeVal. A single-statement expression template unwraps to
// that expression, so the macro can be used in expression position.
func (in *Interp) evalQuote(sc scope, call *syntax.CallExpr) Value {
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
// with a copy of the syntax tree bound to local variable x (which must hold
// a NodeVal, i.e. be a macro parameter or a value derived from one).
func (in *Interp) subst(sc scope, n syntax.Node) syntax.Node {
	return copyTree(n, in.TemplatePos, func(n syntax.Node) syntax.Node {
		call, ok := n.(*syntax.CallExpr)
		if !ok {
			return nil
		}
		if name, ok := call.Fun.(*syntax.Name); !ok || name.Value != "Splice" {
			return nil
		}
		if len(call.ArgList) != 1 {
			fail("forgo: Splice takes exactly one argument")
		}
		argName, ok := call.ArgList[0].(*syntax.Name)
		if !ok {
			fail("forgo: Splice's argument must be a local variable bound to a macro parameter")
		}
		v, ok := sc.get(argName.Value)
		if !ok {
			fail("forgo: undefined: %s", argName.Value)
		}
		nv, ok := v.(NodeVal)
		if !ok {
			fail("forgo: Splice(%s): %s is not a quoted node", argName.Value, argName.Value)
		}
		return copyTree(nv.Node, nil, nil)
	})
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
