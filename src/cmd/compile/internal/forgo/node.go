// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"cmd/compile/internal/syntax"
	"go/token"
	"internal/fgoeval"
)

// This file converts the compiler's syntax trees to the ones macros work on
// and back. internal/forgo/node.go does the same for go/ast's.

type node = fgoeval.Syntax

var litKinds = map[syntax.LitKind]token.Token{
	syntax.IntLit:    token.INT,
	syntax.FloatLit:  token.FLOAT,
	syntax.ImagLit:   token.IMAG,
	syntax.RuneLit:   token.CHAR,
	syntax.StringLit: token.STRING,
}

var operators = func() map[string]syntax.Operator {
	m := map[string]syntax.Operator{}
	for op := syntax.Not; op <= syntax.Shr; op++ {
		m[op.String()] = op
	}
	return m
}()

var chanDirs = map[syntax.ChanDir]string{0: "chan", syntax.SendOnly: "chan<-", syntax.RecvOnly: "<-chan"}

// A toNode converts trees of the compiler, with their positions mapped by
// pos if it is not nil.
type toNode struct {
	pos func(syntax.Pos) syntax.Pos
}

func (c toNode) at(p syntax.Pos) syntax.Pos {
	if c.pos != nil && p.IsKnown() {
		return c.pos(p)
	}
	return p
}

func (c toNode) new(src syntax.Node, kind, text string, kids ...*node) *node {
	return &node{Kind: kind, Text: text, Kids: kids, Pos: c.at(src.Pos()), Src: src}
}

func (c toNode) expr(e syntax.Expr) *node {
	if e == nil {
		return nil
	}
	return c.node(e)
}

func (c toNode) name(n *syntax.Name) *node {
	if n == nil {
		return nil
	}
	return c.node(n)
}

// exprs returns the expressions in e, which may be a list.
func (c toNode) exprs(e syntax.Expr) []*node {
	switch e := e.(type) {
	case nil:
		return nil
	case *syntax.ListExpr:
		return c.each(e.ElemList)
	}
	return []*node{c.node(e)}
}

func (c toNode) each(list []syntax.Expr) []*node {
	var out []*node
	for _, e := range list {
		out = append(out, c.node(e))
	}
	return out
}

func list(kids []*node) *node {
	if len(kids) == 0 {
		return nil
	}
	return &node{Kind: fgoeval.KindList, Kids: kids, Pos: kids[0].Pos}
}

func (c toNode) names(names []*syntax.Name) *node {
	var out []*node
	for _, n := range names {
		out = append(out, c.node(n))
	}
	return list(out)
}

func (c toNode) field(f *syntax.Field, tag *syntax.BasicLit) *node {
	if f == nil {
		return nil
	}
	n := c.new(f, fgoeval.KindField, "", c.name(f.Name), c.expr(f.Type), nil)
	if tag != nil {
		n.Kids[2] = c.node(tag)
	}
	return n
}

func (c toNode) fields(fields []*syntax.Field) *node {
	var out []*node
	for _, f := range fields {
		out = append(out, c.field(f, nil))
	}
	return list(out)
}

func (c toNode) stmt(s syntax.Stmt) *node {
	if s == nil {
		return nil
	}
	return c.node(s)
}

func (c toNode) simple(s syntax.SimpleStmt) *node {
	if s == nil {
		return nil
	}
	return c.node(s)
}

func (c toNode) block(b *syntax.BlockStmt) *node {
	if b == nil {
		return nil
	}
	return c.node(b)
}

func (c toNode) stmts(list []syntax.Stmt) []*node {
	var out []*node
	for _, s := range list {
		out = append(out, c.node(s))
	}
	return out
}

func (c toNode) node(n syntax.Node) *node {
	switch x := n.(type) {
	case *syntax.Name:
		return c.new(x, fgoeval.KindIdent, x.Value)
	case *syntax.BasicLit:
		n := c.new(x, fgoeval.KindLiteral, x.Value)
		n.Lit, n.Made = litKinds[x.Kind], x.Made
		return n
	case *syntax.CompositeLit:
		n := c.new(x, fgoeval.KindComposite, "", append([]*node{c.expr(x.Type)}, c.each(x.ElemList)...)...)
		n.End = c.at(x.Rbrace)
		return n
	case *syntax.KeyValueExpr:
		return c.new(x, fgoeval.KindKeyValue, "", c.node(x.Key), c.node(x.Value))
	case *syntax.FuncLit:
		return c.new(x, fgoeval.KindFuncLit, "", c.node(x.Type), c.node(x.Body))
	case *syntax.ParenExpr:
		return c.new(x, fgoeval.KindParen, "", c.node(x.X))
	case *syntax.TryExpr:
		return c.new(x, fgoeval.KindTry, "", c.node(x.X))
	case *syntax.SelectorExpr:
		return c.new(x, fgoeval.KindSelector, "", c.node(x.X), c.node(x.Sel))
	case *syntax.IndexExpr:
		return c.new(x, fgoeval.KindIndex, "", append([]*node{c.node(x.X)}, c.exprs(x.Index)...)...)
	case *syntax.SliceExpr:
		return c.new(x, fgoeval.KindSlice, "", c.node(x.X), c.expr(x.Index[0]), c.expr(x.Index[1]), c.expr(x.Index[2]))
	case *syntax.AssertExpr:
		return c.new(x, fgoeval.KindTypeAssert, "", c.node(x.X), c.node(x.Type))
	case *syntax.Operation:
		if x.Y == nil {
			return c.new(x, fgoeval.KindUnary, x.Op.String(), c.node(x.X))
		}
		return c.new(x, fgoeval.KindBinary, x.Op.String(), c.node(x.X), c.node(x.Y))
	case *syntax.CallExpr:
		n := c.new(x, fgoeval.KindCall, "", append([]*node{c.node(x.Fun)}, c.each(x.ArgList)...)...)
		if x.HasDots {
			n.Text = "..."
		}
		return n

	case *syntax.ArrayType:
		return c.new(x, fgoeval.KindArrayType, "", c.expr(x.Len), c.node(x.Elem))
	case *syntax.SliceType:
		return c.new(x, fgoeval.KindSliceType, "", c.node(x.Elem))
	case *syntax.DotsType:
		return c.new(x, fgoeval.KindVariadic, "", c.node(x.Elem))
	case *syntax.StructType:
		n := c.new(x, fgoeval.KindStructType, "")
		for i, f := range x.FieldList {
			var tag *syntax.BasicLit
			if i < len(x.TagList) {
				tag = x.TagList[i]
			}
			n.Kids = append(n.Kids, c.field(f, tag))
		}
		return n
	case *syntax.InterfaceType:
		n := c.new(x, fgoeval.KindInterfaceType, "")
		for _, f := range x.MethodList {
			n.Kids = append(n.Kids, c.field(f, nil))
		}
		return n
	case *syntax.FuncType:
		return c.new(x, fgoeval.KindFuncType, "", c.fields(x.ParamList), c.fields(x.ResultList))
	case *syntax.MapType:
		return c.new(x, fgoeval.KindMapType, "", c.node(x.Key), c.node(x.Value))
	case *syntax.ChanType:
		return c.new(x, fgoeval.KindChanType, chanDirs[x.Dir], c.node(x.Elem))
	case *syntax.EnumType:
		n := c.new(x, fgoeval.KindEnumType, "")
		for _, v := range x.VariantList {
			n.Kids = append(n.Kids, c.new(v, fgoeval.KindVariant, "", c.name(v.Name), c.fields(v.ParamList)))
		}
		return n

	case *syntax.EmptyStmt:
		return c.new(x, fgoeval.KindEmpty, "")
	case *syntax.LabeledStmt:
		return c.new(x, fgoeval.KindLabeled, "", c.name(x.Label), c.node(x.Stmt))
	case *syntax.BlockStmt:
		n := c.new(x, fgoeval.KindBlock, "", c.stmts(x.List)...)
		n.End = c.at(x.Rbrace)
		return n
	case *syntax.ExprStmt:
		return c.new(x, fgoeval.KindExprStmt, "", c.node(x.X))
	case *syntax.SendStmt:
		return c.new(x, fgoeval.KindSend, "", c.node(x.Chan), c.node(x.Value))
	case *syntax.DeclStmt:
		n := c.new(x, fgoeval.KindDeclStmt, "")
		for _, d := range x.DeclList {
			n.Kids = append(n.Kids, c.node(d))
		}
		return n
	case *syntax.AssignStmt:
		if x.Rhs == nil {
			return c.new(x, fgoeval.KindIncDec, x.Op.String()+x.Op.String(), c.node(x.Lhs))
		}
		op := "="
		if x.Op != 0 {
			op = x.Op.String() + "="
		}
		return c.new(x, fgoeval.KindAssign, op, list(c.exprs(x.Lhs)), list(c.exprs(x.Rhs)))
	case *syntax.BranchStmt:
		tok := ""
		switch x.Tok {
		case syntax.Break:
			tok = "break"
		case syntax.Continue:
			tok = "continue"
		case syntax.Goto:
			tok = "goto"
		case syntax.Fallthrough:
			tok = "fallthrough"
		}
		return c.new(x, fgoeval.KindBranch, tok, c.name(x.Label))
	case *syntax.CallStmt:
		if x.Tok == syntax.Go {
			return c.new(x, fgoeval.KindGo, "", c.node(x.Call))
		}
		return c.new(x, fgoeval.KindDefer, "", c.node(x.Call))
	case *syntax.ReturnStmt:
		return c.new(x, fgoeval.KindReturn, "", c.exprs(x.Results)...)
	case *syntax.ThrowStmt:
		return c.new(x, fgoeval.KindThrow, "", c.node(x.X))
	case *syntax.WithStmt:
		return c.new(x, fgoeval.KindWith, "", c.name(x.Name), c.node(x.Value), c.node(x.Body))
	case *syntax.IfStmt:
		return c.new(x, fgoeval.KindIf, "", c.simple(x.Init), c.expr(x.Cond), c.block(x.Then), c.stmt(x.Else))
	case *syntax.PostfixIfStmt:
		return c.new(x, fgoeval.KindPostfixIf, "", c.node(x.Stmt), c.node(x.Cond))
	case *syntax.ForStmt:
		if r, ok := x.Init.(*syntax.RangeClause); ok {
			op := ""
			key := c.exprs(r.Lhs)
			if len(key) > 0 {
				op = "="
				if r.Def {
					op = ":="
				}
			}
			for len(key) < 2 {
				key = append(key, nil)
			}
			return c.new(x, fgoeval.KindRange, op, key[0], key[1], c.node(r.X), c.node(x.Body))
		}
		return c.new(x, fgoeval.KindFor, "", c.simple(x.Init), c.expr(x.Cond), c.simple(x.Post), c.node(x.Body))
	case *syntax.SwitchStmt:
		var n *node
		if g, ok := x.Tag.(*syntax.TypeSwitchGuard); ok {
			n = c.new(x, fgoeval.KindTypeSwitch, "", c.simple(x.Init), c.name(g.Lhs), c.node(g.X))
		} else {
			n = c.new(x, fgoeval.KindSwitch, "", c.simple(x.Init), c.expr(x.Tag))
		}
		for _, cl := range x.Body {
			k := c.new(cl, fgoeval.KindCase, "", append([]*node{list(c.exprs(cl.Cases))}, c.stmts(cl.Body)...)...)
			k.End = c.at(cl.Colon)
			n.Kids = append(n.Kids, k)
		}
		n.End = c.at(x.Rbrace)
		return n
	case *syntax.SelectStmt:
		n := c.new(x, fgoeval.KindSelect, "")
		for _, cl := range x.Body {
			k := c.new(cl, fgoeval.KindComm, "", append([]*node{c.simple(cl.Comm)}, c.stmts(cl.Body)...)...)
			k.End = c.at(cl.Colon)
			n.Kids = append(n.Kids, k)
		}
		n.End = c.at(x.Rbrace)
		return n

	case *syntax.ConstDecl:
		return c.new(x, fgoeval.KindConstDecl, "", c.names(x.NameList), c.expr(x.Type), list(c.exprs(x.Values)))
	case *syntax.VarDecl:
		return c.new(x, fgoeval.KindVarDecl, "", c.names(x.NameList), c.expr(x.Type), list(c.exprs(x.Values)))
	case *syntax.TypeDecl:
		n := c.new(x, fgoeval.KindTypeDecl, "", c.name(x.Name), c.fields(x.TParamList), c.expr(x.Type))
		if x.Alias {
			n.Text = "="
		}
		return n
	case *syntax.FuncDecl:
		return c.new(x, fgoeval.KindFuncDecl, "", c.field(x.Recv, nil), c.name(x.Name), c.fields(x.TParamList), c.node(x.Type), c.block(x.Body))
	}
	return c.new(n, fgoeval.KindOther, "")
}

// from makes d, the node n is converted to, start out as the node n was
// converted from, if any, for what nodes do not have.
func from[T any, P interface {
	*T
	syntax.Node
}](n *node, d P) P {
	if src, ok := n.Src.(P); ok {
		*d = *src
	}
	d.SetPos(posOf(n.Pos))
	return d
}

func posOf(p any) syntax.Pos {
	pos, _ := p.(syntax.Pos)
	return pos
}

func fromExpr(n *node) syntax.Expr {
	if n == nil {
		return nil
	}
	switch fgoeval.AsExpr(n); n.Kind {
	case fgoeval.KindIdent:
		return fromName(n)
	case fgoeval.KindLiteral:
		d := from(n, new(syntax.BasicLit))
		d.Value, d.Made = n.Text, n.Made
		for k, tok := range litKinds {
			if tok == n.Lit {
				d.Kind = k
			}
		}
		return d
	case fgoeval.KindComposite:
		d := from(n, new(syntax.CompositeLit))
		d.Type, d.ElemList, d.NKeys, d.Rbrace = fromExpr(n.Kids[0]), fromEach(n.Kids[1:]), 0, posOf(n.End)
		for _, e := range d.ElemList {
			if _, ok := e.(*syntax.KeyValueExpr); ok {
				d.NKeys++
			}
		}
		return d
	case fgoeval.KindKeyValue:
		d := from(n, new(syntax.KeyValueExpr))
		d.Key, d.Value = fromExpr(n.Kids[0]), fromExpr(n.Kids[1])
		return d
	case fgoeval.KindFuncLit:
		d := from(n, new(syntax.FuncLit))
		d.Type, d.Body = fromExpr(n.Kids[0]).(*syntax.FuncType), fromBlock(n.Kids[1])
		return d
	case fgoeval.KindParen:
		d := from(n, new(syntax.ParenExpr))
		d.X = fromExpr(n.Kids[0])
		return d
	case fgoeval.KindTry:
		d := from(n, new(syntax.TryExpr))
		d.X = fromExpr(n.Kids[0])
		return d
	case fgoeval.KindSelector:
		d := from(n, new(syntax.SelectorExpr))
		d.X, d.Sel = fromExpr(n.Kids[0]), fromName(n.Kids[1])
		return d
	case fgoeval.KindIndex:
		d := from(n, new(syntax.IndexExpr))
		d.X, d.Index = fromExpr(n.Kids[0]), fromList(n.Kids[1:])
		return d
	case fgoeval.KindSlice:
		d := from(n, new(syntax.SliceExpr))
		d.X = fromExpr(n.Kids[0])
		for i := range d.Index {
			d.Index[i] = fromExpr(n.Kids[i+1])
		}
		d.Full = n.Kids[3] != nil
		return d
	case fgoeval.KindTypeAssert:
		d := from(n, new(syntax.AssertExpr))
		d.X, d.Type = fromExpr(n.Kids[0]), fromExpr(n.Kids[1])
		return d
	case fgoeval.KindUnary:
		d := from(n, new(syntax.Operation))
		d.Op, d.X = operators[n.Text], fromExpr(n.Kids[0])
		return d
	case fgoeval.KindBinary:
		d := from(n, new(syntax.Operation))
		d.Op, d.X, d.Y = operators[n.Text], fromExpr(n.Kids[0]), fromExpr(n.Kids[1])
		return d
	case fgoeval.KindCall:
		d := from(n, new(syntax.CallExpr))
		d.Fun, d.ArgList, d.HasDots = fromExpr(n.Kids[0]), fromEach(n.Kids[1:]), n.Text == "..."
		return d

	case fgoeval.KindArrayType:
		d := from(n, new(syntax.ArrayType))
		d.Len, d.Elem = fromExpr(n.Kids[0]), fromExpr(n.Kids[1])
		return d
	case fgoeval.KindSliceType:
		d := from(n, new(syntax.SliceType))
		d.Elem = fromExpr(n.Kids[0])
		return d
	case fgoeval.KindVariadic:
		d := from(n, new(syntax.DotsType))
		d.Elem = fromExpr(n.Kids[0])
		return d
	case fgoeval.KindStructType:
		d := from(n, new(syntax.StructType))
		d.FieldList, d.TagList = fromFields(n), nil
		for i, f := range n.Kids {
			if f.Kids[2] != nil {
				d.TagList = append(d.TagList, make([]*syntax.BasicLit, i+1-len(d.TagList))...)
				d.TagList[i] = fromExpr(f.Kids[2]).(*syntax.BasicLit)
			}
		}
		return d
	case fgoeval.KindInterfaceType:
		d := from(n, new(syntax.InterfaceType))
		d.MethodList = fromFields(n)
		return d
	case fgoeval.KindFuncType:
		d := from(n, new(syntax.FuncType))
		d.ParamList, d.ResultList = fromFields(n.Kids[0]), fromFields(n.Kids[1])
		return d
	case fgoeval.KindMapType:
		d := from(n, new(syntax.MapType))
		d.Key, d.Value = fromExpr(n.Kids[0]), fromExpr(n.Kids[1])
		return d
	case fgoeval.KindChanType:
		d := from(n, new(syntax.ChanType))
		d.Elem = fromExpr(n.Kids[0])
		for dir, text := range chanDirs {
			if text == n.Text {
				d.Dir = dir
			}
		}
		return d
	case fgoeval.KindEnumType:
		d := from(n, new(syntax.EnumType))
		d.VariantList = nil
		for _, v := range n.Kids {
			dv := from(v, new(syntax.EnumVariant))
			dv.Name, dv.ParamList = fromName(v.Kids[0]), fromFields(v.Kids[1])
			d.VariantList = append(d.VariantList, dv)
		}
		return d
	}
	if e, ok := n.Src.(syntax.Expr); ok {
		return e
	}
	fail("forgo: cannot use this syntax in a macro")
	panic("unreachable")
}

func fromName(n *node) *syntax.Name {
	if n == nil {
		return nil
	}
	d := from(fgoeval.AsIdent(n), new(syntax.Name))
	d.Value = n.Text
	return d
}

func fromNames(n *node) []*syntax.Name {
	var out []*syntax.Name
	for _, k := range n.Kids {
		out = append(out, fromName(k))
	}
	return out
}

func fromEach(kids []*node) []syntax.Expr {
	var out []syntax.Expr
	for _, k := range kids {
		out = append(out, fromExpr(k))
	}
	return out
}

// fromList returns the expressions in kids as one, or nil if there are none.
func fromList(kids []*node) syntax.Expr {
	switch out := fromEach(kids); len(out) {
	case 0:
		return nil
	case 1:
		return out[0]
	default:
		l := &syntax.ListExpr{ElemList: out}
		l.SetPos(out[0].Pos())
		return l
	}
}

func fromListNode(n *node) syntax.Expr {
	if n == nil {
		return nil
	}
	return fromList(n.Kids)
}

func fromField(n *node) *syntax.Field {
	if n == nil {
		return nil
	}
	d := from(n, new(syntax.Field))
	d.Name, d.Type = fromName(n.Kids[0]), fromExpr(n.Kids[1])
	return d
}

func fromFields(n *node) []*syntax.Field {
	if n == nil {
		return nil
	}
	var out []*syntax.Field
	for i, f := range n.Kids {
		d := fromField(f)
		if src := f.Kids[1].Src; i > 0 && src != nil && src == n.Kids[i-1].Kids[1].Src {
			d.Type = out[i-1].Type // names declared together share their type
		}
		out = append(out, d)
	}
	return out
}

func fromBlock(n *node) *syntax.BlockStmt {
	if n == nil {
		return nil
	}
	n = fgoeval.AsBlock(n)
	d := from(n, new(syntax.BlockStmt))
	d.List, d.Rbrace = fromStmts(n.Kids), posOf(n.End)
	return d
}

func fromStmts(kids []*node) []syntax.Stmt {
	var out []syntax.Stmt
	for _, k := range kids {
		out = append(out, fromStmt(k))
	}
	return out
}

func fromSimple(n *node) syntax.SimpleStmt {
	if n == nil {
		return nil
	}
	s, ok := fromStmt(n).(syntax.SimpleStmt)
	if !ok {
		fail("forgo: cannot use a node of kind %s where a simple statement is needed", n.Kind)
	}
	return s
}

func fromStmt(n *node) syntax.Stmt {
	if n == nil {
		return nil
	}
	n = fgoeval.AsStmt(n)
	switch n.Kind {
	case fgoeval.KindBlock:
		return fromBlock(n)
	case fgoeval.KindExprStmt:
		d := from(n, new(syntax.ExprStmt))
		d.X = fromExpr(n.Kids[0])
		return d
	case fgoeval.KindSend:
		d := from(n, new(syntax.SendStmt))
		d.Chan, d.Value = fromExpr(n.Kids[0]), fromExpr(n.Kids[1])
		return d
	case fgoeval.KindIncDec:
		d := from(n, new(syntax.AssignStmt))
		d.Op, d.Lhs = operators[n.Text[:1]], fromExpr(n.Kids[0])
		return d
	case fgoeval.KindAssign:
		d := from(n, new(syntax.AssignStmt))
		d.Op, d.Lhs, d.Rhs = operators[n.Text[:len(n.Text)-1]], fromListNode(n.Kids[0]), fromListNode(n.Kids[1])
		if n.Text == ":=" {
			d.Op = syntax.Def
		}
		return d
	case fgoeval.KindGo, fgoeval.KindDefer:
		d := from(n, new(syntax.CallStmt))
		d.Tok, d.Call = syntax.Go, fromExpr(n.Kids[0])
		if n.Kind == fgoeval.KindDefer {
			d.Tok = syntax.Defer
		}
		return d
	case fgoeval.KindReturn:
		d := from(n, new(syntax.ReturnStmt))
		d.Results = fromList(n.Kids)
		return d
	case fgoeval.KindBranch:
		d := from(n, new(syntax.BranchStmt))
		d.Label, d.Target = fromName(n.Kids[0]), nil // set by syntax.ForgoCheckBranches
		switch n.Text {
		case "break":
			d.Tok = syntax.Break
		case "continue":
			d.Tok = syntax.Continue
		case "goto":
			d.Tok = syntax.Goto
		case "fallthrough":
			d.Tok = syntax.Fallthrough
		}
		return d
	case fgoeval.KindLabeled:
		d := from(n, new(syntax.LabeledStmt))
		d.Label, d.Stmt = fromName(n.Kids[0]), fromStmt(n.Kids[1])
		return d
	case fgoeval.KindIf:
		d := from(n, new(syntax.IfStmt))
		d.Init, d.Cond, d.Then, d.Else = fromSimple(n.Kids[0]), fromExpr(n.Kids[1]), fromBlock(n.Kids[2]), fromStmt(n.Kids[3])
		return d
	case fgoeval.KindPostfixIf:
		d := from(n, new(syntax.PostfixIfStmt))
		d.Stmt, d.Cond = fromStmt(n.Kids[0]), fromExpr(n.Kids[1])
		return d
	case fgoeval.KindFor:
		d := from(n, new(syntax.ForStmt))
		d.Init, d.Cond, d.Post, d.Body = fromSimple(n.Kids[0]), fromExpr(n.Kids[1]), fromSimple(n.Kids[2]), fromBlock(n.Kids[3])
		return d
	case fgoeval.KindRange:
		d := from(n, new(syntax.ForStmt))
		r := new(syntax.RangeClause)
		r.SetPos(posOf(n.Pos))
		if old, ok := d.Init.(*syntax.RangeClause); ok {
			r.SetPos(syntax.MakePos(r.Pos().Base(), old.Pos().Line(), old.Pos().Col()))
		}
		keys := n.Kids[:2]
		for len(keys) > 0 && keys[len(keys)-1] == nil {
			keys = keys[:len(keys)-1]
		}
		r.Lhs, r.Def, r.X = fromList(keys), n.Text == ":=" && len(keys) > 0, fromExpr(n.Kids[2])
		d.Init, d.Body = r, fromBlock(n.Kids[3])
		return d
	case fgoeval.KindSwitch, fgoeval.KindTypeSwitch:
		d := from(n, new(syntax.SwitchStmt))
		d.Init, d.Body, d.Rbrace = fromSimple(n.Kids[0]), nil, posOf(n.End)
		clauses := n.Kids[2:]
		if n.Kind == fgoeval.KindTypeSwitch {
			g := &syntax.TypeSwitchGuard{Lhs: fromName(n.Kids[1]), X: fromExpr(n.Kids[2])}
			g.SetPos(g.X.Pos())
			if g.Lhs != nil {
				g.SetPos(g.Lhs.Pos())
			}
			d.Tag, clauses = g, n.Kids[3:]
		} else {
			d.Tag = fromExpr(n.Kids[1])
		}
		for _, k := range clauses {
			cl := from(k, new(syntax.CaseClause))
			cl.Cases, cl.Body, cl.Colon = fromListNode(k.Kids[0]), fromStmts(k.Kids[1:]), posOf(k.End)
			d.Body = append(d.Body, cl)
		}
		return d
	case fgoeval.KindSelect:
		d := from(n, new(syntax.SelectStmt))
		d.Body, d.Rbrace = nil, posOf(n.End)
		for _, k := range n.Kids {
			cl := from(k, new(syntax.CommClause))
			cl.Comm, cl.Body, cl.Colon = fromSimple(k.Kids[0]), fromStmts(k.Kids[1:]), posOf(k.End)
			d.Body = append(d.Body, cl)
		}
		return d
	case fgoeval.KindThrow:
		d := from(n, new(syntax.ThrowStmt))
		d.X = fromExpr(n.Kids[0])
		return d
	case fgoeval.KindWith:
		d := from(n, new(syntax.WithStmt))
		d.Name, d.Value, d.Body = fromName(n.Kids[0]), fromExpr(n.Kids[1]), fromBlock(n.Kids[2])
		return d
	case fgoeval.KindDeclStmt:
		d := from(n, new(syntax.DeclStmt))
		d.DeclList = fromDecls(n)
		return d
	}
	return from(n, new(syntax.EmptyStmt))
}

// fromDecls returns the declarations in n, a declaration or a group of them.
func fromDecls(n *node) []syntax.Decl {
	if n.Kind != fgoeval.KindDeclStmt {
		return []syntax.Decl{fromDecl(n, nil)}
	}
	var out []syntax.Decl
	group := new(syntax.Group)
	for _, k := range n.Kids {
		out = append(out, fromDecl(k, group))
	}
	return out
}

// groupOf returns the group of declaration n in group. If n was converted
// from a declaration, that was in group old, which is nil if it was alone.
func groupOf(n *node, old, group *syntax.Group) *syntax.Group {
	if n.Src != nil && old == nil {
		return nil
	}
	return group
}

func fromDecl(n *node, group *syntax.Group) syntax.Decl {
	switch n.Kind {
	case fgoeval.KindConstDecl:
		d := from(n, new(syntax.ConstDecl))
		d.Group, d.NameList, d.Type, d.Values = groupOf(n, d.Group, group), fromNames(n.Kids[0]), fromExpr(n.Kids[1]), fromListNode(n.Kids[2])
		return d
	case fgoeval.KindVarDecl:
		d := from(n, new(syntax.VarDecl))
		d.Group, d.NameList, d.Type, d.Values = groupOf(n, d.Group, group), fromNames(n.Kids[0]), fromExpr(n.Kids[1]), fromListNode(n.Kids[2])
		return d
	case fgoeval.KindTypeDecl:
		d := from(n, new(syntax.TypeDecl))
		d.Group, d.Name, d.TParamList, d.Alias, d.Type = groupOf(n, d.Group, group), fromName(n.Kids[0]), fromFields(n.Kids[1]), n.Text == "=", fromExpr(n.Kids[2])
		return d
	case fgoeval.KindFuncDecl:
		d := from(n, new(syntax.FuncDecl))
		d.Recv, d.Name, d.TParamList = fromField(n.Kids[0]), fromName(n.Kids[1]), fromFields(n.Kids[2])
		d.Type, d.Body = fromExpr(n.Kids[3]).(*syntax.FuncType), fromBlock(n.Kids[4])
		return d
	}
	fail("forgo: cannot use a node of kind %s where a declaration is needed", n.Kind)
	panic("unreachable")
}
