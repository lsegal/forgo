// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"errors"
	"go/constant"
)

// This file implements what comptime/ast offers to //fgo:macro typed
// functions, which expand while the package is type-checked. The type
// checkers implement TypeHost and TypeVal.

// A TypeHost answers a typed macro's questions. Everything is looked up
// where the macro is called.
type TypeHost interface {
	// Operand type-checks expression n. If probe is set, the macro wants to
	// know whether n is valid, so it is no error if it is not.
	Operand(n *Syntax, probe bool) Operand

	// Declared reports whether name is declared.
	Declared(name string) bool
}

// An Operand is what a type checker knows about an expression.
type Operand struct {
	Mode  string         // see comptime/ast's Node.Mode
	Type  TypeVal        // nil if it has none
	Const constant.Value // if Mode is "const"

	// AssignableTo reports whether the expression can be assigned to a
	// variable of type t.
	AssignableTo func(t TypeVal) bool
}

// A TypeVal is the value of a comptime/ast Type.
type TypeVal interface {
	// TypeMethod calls method m of comptime/ast's Type.
	TypeMethod(m string, args []Value) Value

	// TypeSyntax returns an expression at pos that denotes the type where
	// the macro is called.
	TypeSyntax(pos any) *Syntax
}

// ErrReported is the error of a macro that needs the type of an expression
// that is not valid, for which the type checker has reported an error.
var ErrReported = errors.New("forgo: the type of an expression it needs is not known")

// typed returns the type checker that answers for what.
func (e *Expansion) typed(what string) TypeHost {
	if e == nil {
		Fail("forgo: %s can only be called while a macro expands", what)
	}
	if e.Types == nil {
		Fail("forgo: %s can only be called in a macro that is marked //fgo:macro typed", what)
	}
	return e.Types
}

// TypedMethod calls method m of comptime/ast's Node on v, reporting whether
// it is one of those that need type information.
func (e *Expansion) TypedMethod(v NodeVal, m string, args []Value) (Value, bool) {
	nargs := 0
	switch m {
	case "Mode", "Type":
	case "AssignableTo":
		nargs = 1
	case "Value", "StringValue", "IntValue":
		// They are for literals, but here constants will do.
		if e == nil || e.Types == nil || !v.Syntax.IsExpr() || v.LiteralValue() != nil || len(args) != 0 {
			return nil, false
		}
		x := e.Types.Operand(v.Syntax, true)
		if x.Mode != "const" || x.Const == nil {
			return nil, false
		}
		k := x.Const.Kind()
		if k != constant.Bool && k != constant.String && k != constant.Int && k != constant.Float {
			return nil, false // a struct, say
		}
		if m == "StringValue" && k != constant.String || m == "IntValue" && k != constant.Int {
			return nil, false
		}
		return x.Const, true
	default:
		return nil, false
	}

	host := e.typed("ast.Node's method " + m)
	if len(args) != nargs {
		Fail("forgo: ast.Node's method %s takes %d argument(s), not %d", m, nargs, len(args))
	}
	if v.Syntax == nil {
		if m == "Mode" {
			return constant.MakeString(""), true
		}
		Fail("forgo: cannot call %s on None", m)
	}
	if !v.IsExpr() {
		if m == "Mode" {
			return constant.MakeString(""), true
		}
		Fail("forgo: cannot call %s on %s", m, describe(v.Syntax))
	}
	x := host.Operand(v.Syntax, m == "Mode")
	switch m {
	case "Mode":
		return constant.MakeString(x.Mode), true
	case "AssignableTo":
		return constant.MakeBool(x.AssignableTo != nil && x.AssignableTo(TypeArg(m, args[0]))), true
	}
	if x.Type == nil {
		Fail("forgo: %s has no type", describeMode(v.Syntax, x.Mode))
	}
	return x.Type, true
}

func describeMode(n *Syntax, mode string) string {
	name := "the expression"
	if n.Kind == KindIdent {
		name = n.Text
	}
	switch mode {
	case "package", "builtin":
		return name + " (a " + mode + ")"
	case "void":
		return name + " (a call without results)"
	}
	return name
}

// TypeArg returns argument v of a method m as a type.
func TypeArg(m string, v Value) TypeVal {
	t, ok := v.(TypeVal)
	if !ok {
		Fail("forgo: argument of %s is not an ast.Type", m)
	}
	return t
}

// lookup implements ast.Lookup.
func (e *Expansion) lookup(pos any, name string) Value {
	if !e.typed("ast.Lookup").Declared(name) {
		return NodeVal{}
	}
	return NodeVal{&Syntax{Kind: KindIdent, Text: name, Pos: pos}}
}

// A ProbeError is what a type checker reports instead of an error Err that
// is only one if the macro expands to what has it.
type ProbeError struct{ Err error }

func (e ProbeError) Error() string { return e.Err.Error() }
