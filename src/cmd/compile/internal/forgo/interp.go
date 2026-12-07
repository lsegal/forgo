// Copyright 2026 The Fore Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package forgo implements compile-time execution ("comptime" functions) and
// AST macros for the forgo language, a fork of Go.
//
// A function marked with the //fgo:comptime pragma is ordinary Go that is
// additionally interpretable by this package, so it can be invoked directly
// inside a const declaration's initializer and its result folded into a
// constant at compile time (see cmd/compile/internal/types2's constDecl).
//
// A function marked with the //fgo:macro pragma receives the *unevaluated*
// syntax trees of its call-site arguments (as NodeVal) and returns a
// NodeVal-wrapped syntax tree that is spliced into the caller's AST in place
// of the macro call, before type checking runs (see
// cmd/compile/internal/noder's macro expansion pass). Inside a macro body,
// Quote(func(){ ... }) captures the enclosed statement/expression as an AST
// template without evaluating it, and Splice(x) marks a point in that
// template where the AST bound to local variable x should be substituted.
package forgo

import (
	"cmd/compile/internal/syntax"
	"errors"
	"fmt"
	"go/constant"
	"internal/fgoeval"
	"path/filepath"
)

// What the interpreter shares with go/types' (see internal/fgoeval).
type Value = fgoeval.Value

var fail = fgoeval.Fail

// HasNative reports whether pkg.fn is one of forgo's natively evaluated
// compile-time helpers (see fgoeval.HasNative).
func (in *Interp) HasNative(pkg, fn string) bool { return fgoeval.HasNative(pkg, fn) }

// ToConstant converts a Value EvalExprValue produced into a constant.
func ToConstant(v Value) (constant.Value, bool) { return fgoeval.ToConstant(v) }

// NodeVal wraps a syntax tree produced or manipulated by a macro.
type NodeVal struct {
	Node syntax.Node
}

// Interp evaluates //fgo:comptime and //fgo:macro function bodies. It
// translates them to fgoeval's trees (see lower.go), which fgoeval.Interp
// evaluates.
type Interp struct {
	// Funcs holds every //fgo:comptime/macro function declared in the
	// package, by name, so comptime/macro bodies can call one another.
	Funcs map[string]*syntax.FuncDecl

	methods map[methodKey]method
	types   map[string]*syntax.TypeDecl

	eval    *fgoeval.Interp
	lowered map[syntax.Node]any // *fgoeval.Func or *fgoeval.TypeDecl, by declaration
}

type methodKey struct{ typ, name string }

type method struct {
	decl     *syntax.FuncDecl
	comptime bool
}

// DeclareFunc adds a function or method of the package. Only a comptime
// one can be evaluated, but every method counts when looking one up.
func (in *Interp) DeclareFunc(fd *syntax.FuncDecl, comptime bool) {
	if fd.Recv == nil {
		if comptime {
			if in.Funcs == nil {
				in.Funcs = map[string]*syntax.FuncDecl{}
			}
			in.Funcs[fd.Name.Value] = fd
		}
		return
	}
	if in.methods == nil {
		in.methods = map[methodKey]method{}
	}
	in.methods[methodKey{recvTypeName(fd), fd.Name.Value}] = method{fd, comptime}
}

// DeclareType adds a package-level type.
func (in *Interp) DeclareType(d *syntax.TypeDecl) {
	if in.types == nil {
		in.types = map[string]*syntax.TypeDecl{}
	}
	in.types[d.Name.Value] = d
}

// HasMethod reports whether a type of the package has a comptime method
// called name.
func (in *Interp) HasMethod(name string) bool {
	for k, m := range in.methods {
		if k.name == name && m.comptime {
			return true
		}
	}
	return false
}

// interp returns the interpreter that does the work.
func (in *Interp) interp() *fgoeval.Interp {
	if in.eval == nil {
		in.lowered = map[syntax.Node]any{}
		in.eval = &fgoeval.Interp{
			Func: func(name string) *fgoeval.Func {
				fd := in.Funcs[name]
				if fd == nil {
					return nil
				}
				return in.fn(fd, true)
			},
			Method: func(typ, name string) *fgoeval.Func {
				m, ok := in.methods[methodKey{typ, name}]
				if !ok {
					return nil
				}
				return in.fn(m.decl, m.comptime)
			},
			Type: func(name string) *fgoeval.TypeDecl {
				d := in.types[name]
				if d == nil {
					return nil
				}
				if t, ok := in.lowered[d]; ok {
					return t.(*fgoeval.TypeDecl)
				}
				t := in.lowerType(d)
				in.lowered[d] = t
				return t
			},
			Native: func(call any, pkg, fn string, args []Value) (Value, bool) {
				return in.nativeCall(call.(syntax.Node), pkg, fn, args)
			},
		}
	}
	return in.eval
}

// fn returns fd translated.
func (in *Interp) fn(fd *syntax.FuncDecl, comptime bool) *fgoeval.Func {
	if fn, ok := in.lowered[fd]; ok {
		return fn.(*fgoeval.Func)
	}
	fn := in.lowerFunc(fd)
	fn.Comptime = comptime
	in.lowered[fd] = fn
	return fn
}

// EvalMacro runs a //fgo:macro function, binding its parameters to the
// unevaluated argument syntax trees, and returns the syntax tree the macro
// expands to.
func (in *Interp) EvalMacro(fn *syntax.FuncDecl, argNodes []syntax.Node) (syntax.Node, error) {
	vargs := make([]Value, len(argNodes))
	for i, n := range argNodes {
		vargs[i] = NodeVal{Node: n}
	}
	interp := in.interp()
	v, err := interp.Call(in.fn(fn, true), vargs)
	if err != nil {
		return nil, err
	}
	nv, ok := v.(NodeVal)
	if !ok {
		return nil, fmt.Errorf("macro %s did not return a quoted node", fn.Name.Value)
	}
	return nv.Node, nil
}

// EvalExprValue evaluates a self-contained expression (literals,
// operators, composite literals, and calls to //fgo:comptime functions and
// methods or forgo's native compile-time helpers, optionally followed by
// field selection or indexing), returning whatever Value it produces: a
// scalar (constant.Value), or a struct, slice or map value. It folds a
// const declaration's initializer.
func (in *Interp) EvalExprValue(e syntax.Expr) (Value, error) {
	return in.interp().Eval(in.expr(e))
}

// ErrorNode returns the node err, returned by EvalExprValue, is about, or
// e if it is not known.
func ErrorNode(err error, e syntax.Expr) syntax.Node {
	var pe *fgoeval.PosError
	if errors.As(err, &pe) {
		if n, ok := pe.Node.(syntax.Node); ok {
			return n
		}
	}
	return e
}

// scope looks up the variables of a running macro.
type scope func(name string) (Value, bool)

func (s scope) get(name string) (Value, bool) { return s(name) }

// quote returns the expression evaluating call, a call of Quote.
func (in *Interp) quote(call *syntax.CallExpr) fgoeval.Expr {
	return &fgoeval.Host{Src: at(call), Eval: func(lookup func(string) (Value, bool)) Value {
		return in.evalQuote(lookup, call)
	}}
}

// nativeCall evaluates one of the native helpers called at call.
func (in *Interp) nativeCall(call syntax.Node, pkg, fn string, args []Value) (Value, bool) {
	dir := ""
	if base := call.Pos().Base(); base != nil && base.Filename() != "" {
		dir = filepath.Dir(base.Filename())
	}
	return fgoeval.NativeCall(dir, pkg, fn, args)
}

// recvTypeName returns the name of the type fd is a method of.
func recvTypeName(fd *syntax.FuncDecl) string {
	t := syntax.Unparen(fd.Recv.Type)
	if op, ok := t.(*syntax.Operation); ok && op.Op == syntax.Mul && op.Y == nil {
		t = syntax.Unparen(op.X)
	}
	if ix, ok := t.(*syntax.IndexExpr); ok {
		t = ix.X
	}
	if n, ok := t.(*syntax.Name); ok {
		return n.Value
	}
	return ""
}
