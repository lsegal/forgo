// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"go/constant"
	"go/token"
	"slices"
)

// This file declares the syntax trees Interp evaluates. They are what
// cmd/compile/internal/forgo and internal/forgo translate the compiler's
// and go/ast's trees to, so that both evaluate the same code the same way.

// Src is embedded in every node. It holds the syntax tree node (of the
// tree's own package) the node was translated from, for positions.
type Src struct{ Node any }

func (s Src) src() any { return s.Node }

// An Expr is an expression or a type expression.
type Expr interface{ src() any }

type (
	Name struct {
		Src
		Name string // may be a qualified name (see Library)

		global string // see Interp.global
	}

	Lit struct {
		Src
		Val  constant.Value
		Rune bool // a rune literal
	}

	// Unary is Op X. & takes an address, * dereferences a pointer or
	// makes a pointer type, and ~ is a constraint's type term.
	Unary struct {
		Src
		Op token.Token
		X  Expr
	}

	Binary struct {
		Src
		Op   token.Token
		X, Y Expr
	}

	Selector struct {
		Src
		X   Expr
		Sel string

		global   string // see Interp.global
		resolved bool
	}

	// Index is an index expression or the instantiation of a generic
	// function or type.
	Index struct {
		Src
		X    Expr
		Args []Expr
	}

	SliceExpr struct {
		Src
		X            Expr
		Lo, Hi, Full Expr // nil if absent
	}

	Call struct {
		Src
		Fun  Expr
		Args []Expr
		Dots bool
	}

	// TypeAssert is X.(Type).
	TypeAssert struct {
		Src
		X, Type Expr
	}

	Composite struct {
		Src
		Type  Expr // nil if elided
		Elems []Elem
	}

	FuncLit struct {
		Src
		Type *FuncType
		Body *Block
	}

	ArrayType struct {
		Src
		Slice bool
		Len   Expr // nil for a slice or [...]T
		Elem  Expr
	}

	MapType struct {
		Src
		Key, Elem Expr
	}

	StructType struct {
		Src
		Fields []Param // an embedded field has no name
	}

	InterfaceType struct {
		Src
		Methods []Method
		Embeds  []Expr
	}

	FuncType struct {
		Src
		Params   []Param
		Results  []Param
		Variadic bool // the last parameter's type is its element type
	}

	// Host is an expression the host package evaluates itself. arg
	// evaluates one of Args.
	Host struct {
		Src
		Args []Expr
		Eval func(arg func(i int) Value) Value
	}

	// Bad is an expression or statement that cannot be evaluated. It is
	// an error only if it is reached.
	Bad struct {
		Src
		What string // such as "defer statements"
	}
)

// Elem is an element of a composite literal.
type Elem struct {
	Key   Expr // nil if absent
	Value Expr
}

// Param is a parameter, result, field or type parameter. Name is "" if it
// has none.
type Param struct {
	Name string
	Type Expr
}

// Method is a method of an interface type.
type Method struct {
	Name string
	Type *FuncType
}

// A Stmt is a statement.
type Stmt interface{ src() any }

type (
	Block struct {
		Src
		List []Stmt
	}

	ExprStmt struct {
		Src
		X Expr
	}

	Var struct {
		Src
		Names  []string
		Type   Expr   // nil if absent
		Values []Expr // nil for zero values
	}

	// Const declares constants. One that repeats the type and values
	// before it in its group has those.
	Const struct {
		Src
		Names  []string
		Type   Expr // nil if absent
		Values []Expr
		Iota   int
	}

	// Assign is Lhs = Rhs (Op ASSIGN), Lhs := Rhs (Op DEFINE), or
	// Lhs Op= Rhs for a binary operator Op.
	Assign struct {
		Src
		Op       token.Token
		Lhs, Rhs []Expr
	}

	Return struct {
		Src
		Results []Expr
	}

	If struct {
		Src
		Init Stmt // or nil
		Cond Expr
		Then *Block
		Else Stmt // or nil
	}

	For struct {
		Src
		Label      string // "" if none, as in the other statements
		Init, Post Stmt   // or nil
		Cond       Expr   // or nil
		Body       *Block
	}

	Range struct {
		Src
		Label      string
		Key, Value Expr // or nil
		Def        bool
		X          Expr
		Body       *Block
	}

	Switch struct {
		Src
		Label   string
		Init    Stmt // or nil
		Tag     Expr // or nil
		Clauses []*Clause
	}

	// TypeSwitch is switch Name := X.(type), where the cases are types
	// or nil.
	TypeSwitch struct {
		Src
		Label   string
		Init    Stmt   // or nil
		Name    string // "" if none
		X       Expr
		Clauses []*Clause
	}

	// Branch is a break, continue or fallthrough.
	Branch struct {
		Src
		Tok   token.Token
		Label string
	}
)

// Clause is a clause of a switch.
type Clause struct {
	Default bool
	Cases   []Expr // nil if Default
	Body    *Block
}

// Labeled returns s, which is labeled label in the source.
func Labeled(label string, s Stmt) Stmt {
	switch s := s.(type) {
	case *For:
		s.Label = label
	case *Range:
		s.Label = label
	case *Switch:
		s.Label = label
	case *TypeSwitch:
		s.Label = label
	}
	return s // only goto uses other labels
}

// TypeDecl is a type declaration. A local one is also a Stmt.
type TypeDecl struct {
	Src
	Name    string
	TParams []Param
	Alias   bool
	Type    Expr
}

// FindConst returns the declaration in list, the translated declarations of
// a group, that declares the constant called name, or nil.
func FindConst(list []Stmt, name string) *Const {
	for _, s := range list {
		if c, ok := s.(*Const); ok && slices.Contains(c.Names, name) {
			return c
		}
	}
	return nil
}

// Func is a function or method declaration.
type Func struct {
	Src
	Name     string
	Recv     *Param // nil for a function
	TParams  []Param
	Type     *FuncType
	Body     *Block // nil if none
	Comptime bool   // may be evaluated
}

// splitRecv splits receiver type expression t into the name of its base type,
// the names of the type parameters it declares, and whether it is a
// pointer.
func splitRecv(t Expr) (name string, tparams []string, ptr bool) {
	if u, ok := t.(*Unary); ok && u.Op == token.MUL {
		t, ptr = u.X, true
	}
	if ix, ok := t.(*Index); ok {
		for _, a := range ix.Args {
			p, _ := a.(*Name)
			if p == nil {
				p = &Name{Name: "_"}
			}
			tparams = append(tparams, p.Name)
		}
		t = ix.X
	}
	if n, ok := t.(*Name); ok {
		name = n.Name
	}
	return name, tparams, ptr
}

// What Bad nodes stand for.
const (
	BadChan   = "channel operations"
	BadDefer  = "defer statements"
	BadGo     = "go statements"
	BadGoto   = "goto statements"
	BadSelect = "select statements"
	BadThrow  = "throw statements"
	BadTry    = "? operators"
	BadWith   = "with statements"
	BadEnum   = "enum types"
	BadExpr   = "expressions of this kind"
	BadStmt   = "statements of this kind"
	BadDecl   = "declarations of this kind"
)
