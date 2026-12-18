// Copyright 2026 The Fore Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"cmd/compile/internal/syntax"
	"fmt"
	"internal/fgoeval"
	"path/filepath"
	"reflect"
)

// NodeVal is a syntax tree that a macro works on.
type NodeVal = fgoeval.NodeVal

// EvalMacro runs a //fgo:macro function, binding its parameters to the
// unevaluated argument syntax trees, and returns the syntax tree the macro
// expands to. It calls in.Declare with the package-level declarations the
// macro adds. None of it shares nodes with the arguments or the macro. It
// reads files for the file containing node at. If the macro reports errors, err
// is a fgoeval.Diags.
func (in *Interp) EvalMacro(fn *syntax.FuncDecl, at syntax.Node, argNodes []syntax.Node) (result syntax.Node, err error) {
	expansion := new(fgoeval.Expansion)
	// Nothing has type-checked the macro, or the comptime functions it
	// calls, so evaluating them can apply an operation to values it is not
	// defined for. That is the program's error, not the compiler's.
	defer func() {
		if r := recover(); r != nil {
			result = nil
			if e, ok := r.(fgoeval.Error); ok {
				err = e.Err
			} else {
				err = fmt.Errorf("forgo: invalid operation in macro evaluation: %v", r)
			}
			err = expansion.Err(err)
		}
	}()
	if in.Names == nil {
		in.Names = new(fgoeval.Names)
	}
	interp := in.interp()
	// The macro may use a comptime function whose body has macro calls to
	// expand first, in the middle of this.
	defer func(outer *fgoeval.Expansion) { interp.Expansion = outer }(interp.Expansion)
	expansion.Names, expansion.Pkg, expansion.Macro = in.Names, in.MacroPkg, in.Macro
	interp.Expansion = expansion
	if in.Types != nil {
		expansion.Types = typeHost{in.Types}
	}

	vargs := make([]Value, len(argNodes))
	for i, n := range argNodes {
		vargs[i] = NodeVal{Syntax: toNode{}.node(n)}
	}
	v, err := interp.Call(in.macroFn(fn), at, vargs)
	if err := expansion.Err(err); err != nil {
		return nil, err
	}
	nv, ok := v.(NodeVal)
	if !ok || nv.Syntax == nil {
		return nil, fmt.Errorf("macro %s did not return a quoted node", fn.Name.Value)
	}
	n, declNodes := expansion.Finish(nv.Syntax)
	var decls []syntax.Decl
	for _, d := range declNodes {
		decls = append(decls, fromDecls(d)...)
	}
	if n.IsExpr() {
		result = fromExpr(n)
	} else {
		result = fromStmt(n)
	}
	for _, d := range decls {
		if in.Declare == nil {
			return nil, fmt.Errorf("forgo: ast.Declare cannot be used here")
		}
		in.Declare(d)
	}
	return result, nil
}

// quote returns the expression evaluating call, a call of Quote in a macro:
// Quote(func() { ... }) is the function literal's body as a template, in which
// each Splice(x) is replaced by the value of x (see fgoeval.Template). The
// expression's arguments are those of the Splice calls.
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
		if len(call.ArgList) != 1 {
			fail("forgo: Quote takes exactly one func literal argument")
		}
		lit, ok := call.ArgList[0].(*syntax.FuncLit)
		if !ok {
			fail("forgo: Quote's argument must be a func literal, e.g. Quote(func(){ ... })")
		}
		return fgoeval.Template(toNode{pos: in.TemplatePos}.node(lit.Body), func(splice *node) Value {
			i, ok := splices[splice.Src.(*syntax.CallExpr)]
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
		nv, ok := arg(0).(NodeVal)
		if !ok || nv.Syntax == nil {
			fail("forgo: Literal's argument must be syntax, such as a macro parameter")
		}
		return fgoeval.NodeMethod(in.interp().Expansion, nodeHost{in}, nv, "Value", nil)
	}
	return h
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

// A TypeHost is the type checker in which a typed macro is called. See
// fgoeval.TypeHost.
type TypeHost interface {
	Operand(e syntax.Expr, probe bool) fgoeval.Operand
	Declared(name string) bool

	// Declare adds package-level declarations, from a macro call at pos.
	Declare(pos syntax.Pos, decls []syntax.Decl)
}

// typeHost implements fgoeval.TypeHost.
type typeHost struct {
	TypeHost
}

func (h typeHost) Operand(n *node, probe bool) fgoeval.Operand {
	return h.TypeHost.Operand(fromExpr(n), probe)
}

// nodeHost implements fgoeval.NodeHost.
type nodeHost struct{ in *Interp }

func (h nodeHost) NewPos(src any) any {
	pos := syntax.StartPos(src.(syntax.Node))
	if h.in.TemplatePos != nil {
		pos = h.in.TemplatePos(pos)
	}
	return pos
}

func (h nodeHost) Position(p any) (file string, line, col int) {
	pos := posOf(p)
	if base := pos.Base(); base != nil {
		file = filepath.Base(pos.RelFilename())
	}
	return file, int(pos.RelLine()), int(pos.RelCol())
}

func (nodeHost) End(n *node) any { return nil } // compile errors don't have it

func (nodeHost) Move(p any, lines, cols int) any {
	pos := posOf(p)
	if lines == 0 {
		return syntax.MakePos(pos.Base(), pos.Line(), pos.Col()+uint(cols))
	}
	return syntax.MakePos(pos.Base(), pos.Line()+uint(lines), 1+uint(cols))
}

func (h nodeHost) ParseExpr(lit *node, src string, at func(offset int) any) (*node, *fgoeval.Diag) {
	x, err := syntax.ForgoParseExpr(src, func(offset int) syntax.Pos { return posOf(at(offset)) })
	if err != nil {
		e := err.(syntax.Error)
		return nil, &fgoeval.Diag{Pos: e.Pos, Msg: e.Msg}
	}
	if h.in.ResolveHole != nil {
		h.in.ResolveHole(posOf(lit.Pos), x)
	}
	return toNode{}.node(x), nil
}

func (nodeHost) OpenHole(lit *node, src string, at func(offset int) any) {} // only editors need it

// Replace returns a deep copy of n in which nodes for which replace returns
// a node are replaced by it.
func Replace(n syntax.Node, replace func(syntax.Node) syntax.Node) syntax.Node {
	return copyTree(n, replace)
}

var nodeType = reflect.TypeFor[syntax.Node]()

// copyTree deep copies syntax tree n, except that nodes for which replace
// returns a node are replaced by it. Pointers between nodes of the tree (such as a branch statement's target) point between the
// copies.
func copyTree(n syntax.Node, replace func(syntax.Node) syntax.Node) syntax.Node {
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
			if r := replace(v.Interface().(syntax.Node)); r != nil {
				return reflect.ValueOf(r)
			}
			c := reflect.New(v.Type().Elem())
			memo[v.Interface()] = c
			c.Elem().Set(v.Elem())
			for i := 0; i < c.Elem().NumField(); i++ {
				if f := c.Elem().Field(i); f.CanSet() {
					f.Set(cp(f))
				}
			}
			return c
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
