// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"go/constant"
	"go/token"
)

// Syntax is a node of the syntax trees //fgo:macro functions work on: the
// value of a comptime/ast Node. cmd/compile/internal/forgo and
// internal/forgo convert their own trees to these and back, so that
// templates, comptime/ast and hygiene are the same in both.
//
// The children of each kind are documented in comptime/ast. A nil child is
// an optional part that is absent.
type Syntax struct {
	Kind string // one of the Kind constants
	Text string // an identifier's name, a literal's source text, or an operator or keyword
	Lit  token.Token
	Kids []*Syntax

	// Fresh marks an identifier that the macro introduced, as opposed to
	// one from the macro call's arguments. Declaring it gives it a new
	// name; see Expansion.Finish.
	Fresh bool

	// Made marks a literal that a macro made out of a value, whose text is
	// not in the source.
	Made bool

	// Origin is set for a literal that is the text between the holes of
	// another, so that errors in it are reported there.
	Origin *Origin

	Pos any // in the tree the node was converted from
	End any // the position of the closing brace or colon, or nil
	Src any // the node it was converted from, or nil
}

// The kinds of Syntax nodes.
const (
	KindNone = "None"

	// Expressions.
	KindIdent      = "Ident"
	KindLiteral    = "Literal"
	KindComposite  = "Composite"
	KindKeyValue   = "KeyValue"
	KindFuncLit    = "FuncLit"
	KindParen      = "Paren"
	KindSelector   = "Selector"
	KindIndex      = "Index"
	KindSlice      = "Slice"
	KindTypeAssert = "TypeAssert"
	KindCall       = "Call"
	KindUnary      = "Unary"
	KindBinary     = "Binary"
	KindTry        = "Try"

	// Types.
	KindArrayType     = "ArrayType"
	KindSliceType     = "SliceType"
	KindStructType    = "StructType"
	KindInterfaceType = "InterfaceType"
	KindFuncType      = "FuncType"
	KindMapType       = "MapType"
	KindChanType      = "ChanType"
	KindEnumType      = "EnumType"
	KindVariadic      = "Variadic"

	// Statements.
	KindEmpty      = "Empty"
	KindBlock      = "Block"
	KindExprStmt   = "ExprStmt"
	KindSend       = "Send"
	KindIncDec     = "IncDec"
	KindAssign     = "Assign"
	KindGo         = "Go"
	KindDefer      = "Defer"
	KindReturn     = "Return"
	KindBranch     = "Branch"
	KindLabeled    = "Labeled"
	KindIf         = "If"
	KindPostfixIf  = "PostfixIf"
	KindFor        = "For"
	KindRange      = "Range"
	KindSwitch     = "Switch"
	KindTypeSwitch = "TypeSwitch"
	KindSelect     = "Select"
	KindThrow      = "Throw"
	KindWith       = "With"
	KindDeclStmt   = "DeclStmt"

	// Declarations.
	KindConstDecl = "ConstDecl"
	KindVarDecl   = "VarDecl"
	KindTypeDecl  = "TypeDecl"
	KindFuncDecl  = "FuncDecl"

	// Parts of other nodes.
	KindList    = "List"
	KindField   = "Field"
	KindVariant = "Variant"
	KindCase    = "Case"
	KindComm    = "Comm"

	// Syntax macros can pass around but not look into.
	KindOther = "Other"
)

// A syntaxClass is where a kind of node can be used.
type syntaxClass int

const (
	classNone syntaxClass = iota
	classExpr
	classStmt
	classDecl
	classField
	classVariant
	classCase
	classComm
	classList
)

var syntaxClasses = map[string]syntaxClass{
	KindIdent: classExpr, KindLiteral: classExpr, KindComposite: classExpr, KindKeyValue: classExpr,
	KindFuncLit: classExpr, KindParen: classExpr, KindSelector: classExpr, KindIndex: classExpr,
	KindSlice: classExpr, KindTypeAssert: classExpr, KindCall: classExpr, KindUnary: classExpr,
	KindBinary: classExpr, KindTry: classExpr, KindArrayType: classExpr, KindSliceType: classExpr,
	KindStructType: classExpr, KindInterfaceType: classExpr, KindFuncType: classExpr, KindMapType: classExpr,
	KindChanType: classExpr, KindEnumType: classExpr, KindVariadic: classExpr, KindOther: classExpr,

	KindEmpty: classStmt, KindBlock: classStmt, KindExprStmt: classStmt, KindSend: classStmt,
	KindIncDec: classStmt, KindAssign: classStmt, KindGo: classStmt, KindDefer: classStmt,
	KindReturn: classStmt, KindBranch: classStmt, KindLabeled: classStmt, KindIf: classStmt,
	KindPostfixIf: classStmt, KindFor: classStmt, KindRange: classStmt, KindSwitch: classStmt,
	KindTypeSwitch: classStmt, KindSelect: classStmt, KindThrow: classStmt, KindWith: classStmt,
	KindDeclStmt: classStmt,

	KindConstDecl: classDecl, KindVarDecl: classDecl, KindTypeDecl: classDecl, KindFuncDecl: classDecl,

	KindList: classList, KindField: classField, KindVariant: classVariant, KindCase: classCase, KindComm: classComm,
}

func (c syntaxClass) String() string {
	switch c {
	case classExpr:
		return "an expression"
	case classStmt:
		return "a statement"
	case classDecl:
		return "a declaration"
	case classField:
		return "a field"
	case classVariant:
		return "an enum variant"
	case classCase:
		return "a switch case"
	case classComm:
		return "a select case"
	}
	return "a node"
}

func classOf(n *Syntax) syntaxClass {
	if n == nil {
		return classNone
	}
	return syntaxClasses[n.Kind]
}

// IsExpr reports whether n is an expression or a type.
func (n *Syntax) IsExpr() bool { return classOf(n) == classExpr }

// AsExpr returns n, failing if it is not an expression.
func AsExpr(n *Syntax) *Syntax {
	if !n.IsExpr() {
		if classOf(n) == classStmt {
			Fail("forgo: cannot splice a statement where an expression is needed")
		}
		Fail("forgo: cannot use %s where an expression is needed", describe(n))
	}
	return n
}

// AsIdent returns n, failing if it is not an identifier.
func AsIdent(n *Syntax) *Syntax {
	if n == nil || n.Kind != KindIdent {
		Fail("forgo: cannot use %s where an identifier is needed", describe(n))
	}
	return n
}

// AsStmt returns statement n. An expression or a declaration is made one.
func AsStmt(n *Syntax) *Syntax {
	switch classOf(n) {
	case classStmt:
		return n
	case classExpr:
		return &Syntax{Kind: KindExprStmt, Kids: []*Syntax{n}, Pos: n.Pos}
	case classDecl:
		if n.Kind != KindFuncDecl {
			return &Syntax{Kind: KindDeclStmt, Kids: []*Syntax{n}, Pos: n.Pos}
		}
	}
	Fail("forgo: cannot use %s where a statement is needed", describe(n))
	panic("unreachable")
}

// AsBlock returns n as a block. Another statement is put in one.
func AsBlock(n *Syntax) *Syntax {
	if n != nil && n.Kind == KindBlock {
		return n
	}
	s := AsStmt(n)
	return &Syntax{Kind: KindBlock, Kids: []*Syntax{s}, Pos: s.Pos, End: s.Pos}
}

func describe(n *Syntax) string {
	if n == nil {
		return "None"
	}
	return "a node of kind " + n.Kind
}

// NodeVal is a macro's value that stands for unevaluated syntax. Its Syntax
// is nil for what comptime/ast calls None.
type NodeVal struct{ *Syntax }

// IsSyntaxTree implements SyntaxTree.
func (NodeVal) IsSyntaxTree() {}

// Start returns the node whose position is where the source text of n
// starts, since some trees have a binary expression where its operator is.
func (n *Syntax) Start() *Syntax {
	for {
		switch n.Kind {
		case KindBinary, KindSelector, KindIndex, KindSlice, KindTypeAssert, KindCall, KindTry,
			KindKeyValue, KindComposite, KindExprStmt, KindSend, KindIncDec, KindAssign, KindList,
			KindPostfixIf, KindLabeled:
			if len(n.Kids) > 0 && n.Kids[0] != nil {
				n = n.Kids[0]
				continue
			}
		}
		return n
	}
}

// LiteralValue returns the value of n, a literal or a signed number, or nil
// if it is not one.
func (n *Syntax) LiteralValue() constant.Value {
	if n == nil {
		return nil
	}
	switch n.Kind {
	case KindParen:
		return n.Kids[0].LiteralValue()
	case KindLiteral:
		if n.Lit != token.IMAG {
			v := constant.MakeFromLiteral(n.Text, n.Lit, 0)
			if v.Kind() != constant.Unknown {
				return v
			}
		}
	case KindUnary:
		op, ok := map[string]token.Token{"-": token.SUB, "+": token.ADD}[n.Text]
		if !ok {
			return nil
		}
		v := n.Kids[0].LiteralValue()
		if v == nil || v.Kind() != constant.Int && v.Kind() != constant.Float {
			return nil
		}
		return constant.UnaryOp(op, v, 0)
	}
	return nil
}

// LiteralSyntax returns a literal at pos with scalar value v.
func LiteralSyntax(pos any, v Value) *Syntax {
	text, kind, neg := LiteralText(v)
	if kind == token.IDENT {
		// true or false, whatever the package declares those as.
		return &Syntax{Kind: KindIdent, Text: Qualified("", text), Pos: pos}
	}
	n := &Syntax{Kind: KindLiteral, Text: text, Lit: kind, Made: true, Pos: pos}
	if neg {
		n = &Syntax{Kind: KindUnary, Text: "-", Kids: []*Syntax{n}, Pos: pos}
	}
	return n
}

// copy returns a deep copy of n, in which no node is shared.
func (n *Syntax) copy() *Syntax {
	if n == nil {
		return nil
	}
	c := *n
	c.Kids = make([]*Syntax, len(n.Kids))
	for i, k := range n.Kids {
		c.Kids[i] = k.copy()
	}
	return &c
}

// Template returns the value of Quote for a template: body is the syntax of
// the function literal's body. Every identifier in it is the macro's.
// splice returns the value of a call Splice(x) in it, given the node x was
// converted from. A template that is a single statement is that statement,
// and one that is a single expression is that expression.
func Template(body *Syntax, splice func(arg *Syntax) Value) NodeVal {
	var subst func(n *Syntax) *Syntax
	subst = func(n *Syntax) *Syntax {
		if n == nil {
			return nil
		}
		if n.Kind == KindCall && n.Kids[0].Kind == KindIdent && n.Kids[0].Text == "Splice" {
			if len(n.Kids) != 2 {
				Fail("forgo: Splice takes exactly one argument")
			}
			v := splice(n.Kids[1])
			if nv, ok := v.(NodeVal); ok {
				if nv.Syntax == nil {
					Fail("forgo: cannot splice None")
				}
				return nv.Syntax
			}
			return LiteralSyntax(n.Pos, v)
		}
		for i, k := range n.Kids {
			n.Kids[i] = subst(k)
		}
		if n.Kind == KindIdent {
			n.Fresh, n.Src = true, nil // what it refers to is not known yet
		}
		if n.Kind == KindExprStmt {
			return AsStmt(n.Kids[0]) // Splice of a statement
		}
		return n
	}
	body = subst(body)
	if len(body.Kids) != 1 {
		return NodeVal{body}
	}
	if s := body.Kids[0]; s.Kind != KindExprStmt {
		return NodeVal{s}
	} else {
		return NodeVal{s.Kids[0]}
	}
}
