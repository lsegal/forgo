// Copyright 2026 The Fore Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"cmd/compile/internal/syntax"
	"fmt"
	"internal/fgoeval"
	"path/filepath"
)

// NodeVal is a syntax tree that a macro works on.
type NodeVal = fgoeval.NodeVal

// EvalMacro runs a //fgo:macro function, binding its parameters to the
// unevaluated argument syntax trees, and returns the syntax tree the macro
// expands to. It calls in.Declare with the package-level declarations the
// macro adds. None of it shares nodes with the arguments or the macro. pos is
// in the file that the macro reads files for.
func (in *Interp) EvalMacro(fn *syntax.FuncDecl, pos syntax.Pos, argNodes []syntax.Node) (result syntax.Node, err error) {
	// Nothing has type-checked the macro, or the comptime functions it
	// calls, so evaluating them can apply an operation to values it is not
	// defined for. That is the program's error, not the compiler's.
	defer func() {
		if r := recover(); r != nil {
			result = nil
			if e, ok := r.(runtimeErr); ok {
				err = e.Err
			} else {
				err = fmt.Errorf("forgo: invalid operation in macro evaluation: %v", r)
			}
		}
	}()
	if !in.evaluating {
		in.evaluating, in.dir = true, fileDir(pos)
		defer func() { in.evaluating = false }()
	}
	if in.Names == nil {
		in.Names = new(fgoeval.Names)
	}
	outer := in.expansion // if a comptime function the macro calls is being expanded
	in.expansion = &fgoeval.Expansion{Names: in.Names, Pkg: in.MacroPkg, Macro: in.Macro}
	if in.Types != nil {
		in.expansion.Types = typeHost{in.Types}
	}
	defer func() { in.expansion = outer }()

	vargs := make([]Value, len(argNodes))
	for i, n := range argNodes {
		vargs[i] = NodeVal{Syntax: toNode{}.node(n)}
	}
	v, err := in.call(fn, vargs, true)
	if err != nil {
		return nil, err
	}
	nv, ok := v.(NodeVal)
	if !ok || nv.Syntax == nil {
		return nil, fmt.Errorf("macro %s did not return a quoted node", fn.Name.Value)
	}
	n, declNodes := in.expansion.Finish(nv.Syntax)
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

// evalQuote implements the Quote(func(){ ... }) builtin available inside
// //fgo:macro bodies. It captures the function literal's body as an AST
// template (without evaluating it), substitutes any Splice(x) call it finds
// for the value of x in the current macro scope (a syntax tree as it is, a
// computed scalar as a literal), and returns the result as a NodeVal. A
// single-statement expression template unwraps to that expression, so the
// macro can be used in expression position.
func (in *Interp) evalQuote(sc *scope, call *syntax.CallExpr) Value {
	if len(call.ArgList) != 1 {
		fail("forgo: Quote takes exactly one func literal argument")
	}
	lit, ok := call.ArgList[0].(*syntax.FuncLit)
	if !ok {
		fail("forgo: Quote's argument must be a func literal, e.g. Quote(func(){ ... })")
	}
	body := toNode{pos: in.TemplatePos}.node(lit.Body)
	return fgoeval.Template(body, func(arg *node) Value {
		return in.evalExpr(sc, arg.Src.(syntax.Expr))
	})
}

// evalNodeCall evaluates a call of a function of comptime/ast, or of a
// method of a Node, reporting whether call was one.
func (in *Interp) evalNodeCall(sc *scope, call *syntax.CallExpr) (Value, bool) {
	if name := in.astName(sc, call.Fun); name != "" {
		if name == "Declare" {
			Inputs.Effect()
		}
		return fgoeval.NodeCall(in.expansion, in.templatePos(syntax.StartPos(call)), name, in.nodeArgs(sc, call)), true
	}
	sel, ok := call.Fun.(*syntax.SelectorExpr)
	if !ok {
		return nil, false
	}
	if x, ok := sel.X.(*syntax.Name); ok {
		if _, isVar := sc.get(x.Value); !isVar {
			return nil, false // a package
		}
	}
	v := in.evalExpr(sc, sel.X)
	if t, ok := v.(fgoeval.TypeVal); ok {
		return in.typeMethod(syntax.StartPos(call), t, sel.Sel.Value, in.nodeArgs(sc, call)), true
	}
	nv, ok := v.(NodeVal)
	if !ok {
		return nil, false
	}
	args := in.nodeArgs(sc, call)
	if v, ok := in.expansion.TypedMethod(nv, sel.Sel.Value, args); ok {
		return v, true
	}
	return fgoeval.NodeMethod(nodeHost{}, nv, sel.Sel.Value, args), true
}

func (in *Interp) templatePos(pos syntax.Pos) syntax.Pos {
	if in.TemplatePos != nil {
		pos = in.TemplatePos(pos)
	}
	return pos
}

// astName returns the name of the function, type or constant of package
// comptime/ast that e refers to, or "".
func (in *Interp) astName(sc *scope, e syntax.Expr) string {
	if sel, ok := e.(*syntax.SelectorExpr); ok && in.Import == nil {
		// Without imports the package goes by its name.
		if x, ok := sel.X.(*syntax.Name); ok && x.Value == "ast" {
			if _, isVar := sc.get("ast"); !isVar {
				return sel.Sel.Value
			}
		}
	}
	path, name, _ := fgoeval.SplitQualified(in.imported(sc, e))
	if path != fgoeval.NodePackage {
		return ""
	}
	return name
}

// isNodeType reports whether type expression t is comptime/ast's Node, or a
// slice of them.
func (in *Interp) isNodeType(t syntax.Expr) bool {
	switch t := t.(type) {
	case *syntax.SliceType:
		return in.isNodeType(t.Elem)
	case *syntax.DotsType:
		return in.isNodeType(t.Elem)
	case *syntax.Name:
		if t.Value == "Node" {
			return true
		}
	}
	return in.astName(newScope(nil), t) == "Node"
}

func (in *Interp) nodeArgs(sc *scope, call *syntax.CallExpr) []Value {
	var args []Value
	for i, a := range call.ArgList {
		if n, ok := a.(*syntax.Name); ok && n.Value == "nil" {
			args = append(args, nil)
			continue
		}
		v := in.evalExpr(sc, a)
		if call.HasDots && i == len(call.ArgList)-1 {
			list, ok := v.(arrayVal)
			if !ok {
				fail("forgo: cannot spread this value: it is not a slice")
			}
			args = append(args, list.Elems...)
			continue
		}
		args = append(args, v)
	}
	return args
}

// checkComptimeArg fails if v, argument i of comptime function fn, is
// syntax, unless that is what the function takes.
func (in *Interp) checkComptimeArg(fn *syntax.FuncDecl, i int, v Value) {
	if _, ok := v.(NodeVal); !ok {
		return
	}
	if params := fn.Type.ParamList; len(params) > 0 {
		if t := params[min(i, len(params)-1)].Type; in.isNodeType(t) {
			return
		}
	}
	fail("forgo: cannot pass unevaluated syntax to comptime function %s; use Literal(x) for the value of a literal macro argument", fn.Name.Value)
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
	if !ok || nv.Syntax == nil {
		fail("forgo: Literal's argument must be syntax, such as a macro parameter")
	}
	return fgoeval.NodeMethod(nodeHost{}, nv, "Value", nil)
}

// typeMethod calls method m of a comptime/ast Type on t.
func (in *Interp) typeMethod(pos syntax.Pos, t fgoeval.TypeVal, m string, args []Value) Value {
	if m == "Node" && len(args) == 0 {
		return NodeVal{Syntax: t.TypeSyntax(in.templatePos(pos))}
	}
	return t.TypeMethod(m, args)
}

// A TypeHost is the type checker in which a typed macro is called. See
// fgoeval.TypeHost.
type TypeHost interface {
	Operand(e syntax.Expr, probe bool) fgoeval.Operand
	Declared(name string) bool
}

// typeHost implements fgoeval.TypeHost. The answers depend on where the macro
// is called, so each is an Effect: comptime functions that ask are not only
// run once.
type typeHost struct{ TypeHost }

func (h typeHost) Operand(n *node, probe bool) fgoeval.Operand {
	Inputs.Effect()
	return h.TypeHost.Operand(fromExpr(n), probe)
}

func (h typeHost) Declared(name string) bool {
	Inputs.Effect()
	return h.TypeHost.Declared(name)
}

// nodeHost implements fgoeval.NodeHost.
type nodeHost struct{}

func (nodeHost) Position(p any) (file string, line, col int) {
	pos := posOf(p)
	if base := pos.Base(); base != nil {
		file = filepath.Base(pos.RelFilename())
	}
	return file, int(pos.RelLine()), int(pos.RelCol())
}

func (nodeHost) FailAt(n *node, msg string) {
	panic(runtimeErr{Err: &PosError{Pos: posOf(n.Start().Pos), Msg: msg}})
}
