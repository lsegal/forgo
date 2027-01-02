// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"go/ast"
	"go/token"
	"internal/fgoeval"
	"reflect"
)

// This file converts go/ast's trees to the ones macros work on and back.
// cmd/compile/internal/forgo/node.go does the same for the compiler's.

type node = fgoeval.Syntax

var operators = func() map[string]token.Token {
	m := map[string]token.Token{}
	for op := token.ADD; op <= token.TILDE; op++ {
		m[op.String()] = op
	}
	for _, op := range []token.Token{token.BREAK, token.CONTINUE, token.GOTO, token.FALLTHROUGH} {
		m[op.String()] = op
	}
	return m
}()

var chanDirs = map[ast.ChanDir]string{ast.SEND | ast.RECV: "chan", ast.SEND: "chan<-", ast.RECV: "<-chan"}

func newNode(src ast.Node, kind, text string, kids ...*node) *node {
	return &node{Kind: kind, Text: text, Kids: kids, Pos: src.Pos(), Src: src}
}

// toNode converts n, which may be nil.
func toNode(n ast.Node) *node {
	if n == nil || reflect.ValueOf(n).IsNil() {
		return nil
	}
	switch x := n.(type) {
	case *ast.Ident:
		return newNode(x, fgoeval.KindIdent, x.Name)
	case *ast.BasicLit:
		n := newNode(x, fgoeval.KindLiteral, x.Value)
		n.Lit = x.Kind
		n.Made = x.ValueEnd == x.ValuePos // see fromExpr
		return n
	case *ast.CompositeLit:
		return newNode(x, fgoeval.KindComposite, "", append([]*node{toNode(x.Type)}, toNodes(x.Elts)...)...)
	case *ast.KeyValueExpr:
		return newNode(x, fgoeval.KindKeyValue, "", toNode(x.Key), toNode(x.Value))
	case *ast.FuncLit:
		return newNode(x, fgoeval.KindFuncLit, "", toNode(x.Type), toNode(x.Body))
	case *ast.ParenExpr:
		return newNode(x, fgoeval.KindParen, "", toNode(x.X))
	case *ast.TryExpr:
		return newNode(x, fgoeval.KindTry, "", toNode(x.X))
	case *ast.SelectorExpr:
		return newNode(x, fgoeval.KindSelector, "", toNode(x.X), toNode(x.Sel))
	case *ast.IndexExpr:
		return newNode(x, fgoeval.KindIndex, "", toNode(x.X), toNode(x.Index))
	case *ast.IndexListExpr:
		return newNode(x, fgoeval.KindIndex, "", append([]*node{toNode(x.X)}, toNodes(x.Indices)...)...)
	case *ast.SliceExpr:
		return newNode(x, fgoeval.KindSlice, "", toNode(x.X), toNode(x.Low), toNode(x.High), toNode(x.Max))
	case *ast.TypeAssertExpr:
		if x.Type != nil {
			return newNode(x, fgoeval.KindTypeAssert, "", toNode(x.X), toNode(x.Type))
		}
	case *ast.StarExpr:
		return newNode(x, fgoeval.KindUnary, "*", toNode(x.X))
	case *ast.UnaryExpr:
		return newNode(x, fgoeval.KindUnary, x.Op.String(), toNode(x.X))
	case *ast.BinaryExpr:
		return newNode(x, fgoeval.KindBinary, x.Op.String(), toNode(x.X), toNode(x.Y))
	case *ast.CallExpr:
		n := newNode(x, fgoeval.KindCall, "", append([]*node{toNode(x.Fun)}, toNodes(x.Args)...)...)
		if x.Ellipsis.IsValid() {
			n.Text = "..."
		}
		return n

	case *ast.ArrayType:
		if x.Len == nil {
			return newNode(x, fgoeval.KindSliceType, "", toNode(x.Elt))
		}
		if e, ok := x.Len.(*ast.Ellipsis); ok && e.Elt == nil {
			return newNode(x, fgoeval.KindArrayType, "", nil, toNode(x.Elt))
		}
		return newNode(x, fgoeval.KindArrayType, "", toNode(x.Len), toNode(x.Elt))
	case *ast.Ellipsis:
		return newNode(x, fgoeval.KindVariadic, "", toNode(x.Elt))
	case *ast.StructType:
		return newNode(x, fgoeval.KindStructType, "", toFields(x.Fields)...)
	case *ast.InterfaceType:
		return newNode(x, fgoeval.KindInterfaceType, "", toFields(x.Methods)...)
	case *ast.FuncType:
		return newNode(x, fgoeval.KindFuncType, "", list(toFields(x.Params)), list(toFields(x.Results)))
	case *ast.MapType:
		return newNode(x, fgoeval.KindMapType, "", toNode(x.Key), toNode(x.Value))
	case *ast.ChanType:
		return newNode(x, fgoeval.KindChanType, chanDirs[x.Dir], toNode(x.Value))
	case *ast.EnumType:
		n := newNode(x, fgoeval.KindEnumType, "")
		for _, v := range x.Variants {
			n.Kids = append(n.Kids, newNode(v, fgoeval.KindVariant, "", toNode(v.Name), list(toFields(v.Params))))
		}
		return n

	case *ast.EmptyStmt:
		return newNode(x, fgoeval.KindEmpty, "")
	case *ast.LabeledStmt:
		return newNode(x, fgoeval.KindLabeled, "", toNode(x.Label), toNode(x.Stmt))
	case *ast.BlockStmt:
		n := newNode(x, fgoeval.KindBlock, "", toNodes(x.List)...)
		n.End = x.Rbrace
		return n
	case *ast.ExprStmt:
		return newNode(x, fgoeval.KindExprStmt, "", toNode(x.X))
	case *ast.SendStmt:
		return newNode(x, fgoeval.KindSend, "", toNode(x.Chan), toNode(x.Value))
	case *ast.DeclStmt:
		if gd, ok := x.Decl.(*ast.GenDecl); ok {
			n := newNode(x, fgoeval.KindDeclStmt, "")
			for _, spec := range gd.Specs {
				n.Kids = append(n.Kids, toSpec(gd.Tok, spec))
			}
			return n
		}
	case *ast.AssignStmt:
		return newNode(x, fgoeval.KindAssign, x.Tok.String(), list(toNodes(x.Lhs)), list(toNodes(x.Rhs)))
	case *ast.IncDecStmt:
		return newNode(x, fgoeval.KindIncDec, x.Tok.String(), toNode(x.X))
	case *ast.BranchStmt:
		return newNode(x, fgoeval.KindBranch, x.Tok.String(), toNode(x.Label))
	case *ast.GoStmt:
		return newNode(x, fgoeval.KindGo, "", toNode(x.Call))
	case *ast.DeferStmt:
		return newNode(x, fgoeval.KindDefer, "", toNode(x.Call))
	case *ast.ReturnStmt:
		return newNode(x, fgoeval.KindReturn, "", toNodes(x.Results)...)
	case *ast.ThrowStmt:
		return newNode(x, fgoeval.KindThrow, "", toNode(x.X))
	case *ast.WithStmt:
		return newNode(x, fgoeval.KindWith, "", toNode(x.Name), toNode(x.Value), toNode(x.Body))
	case *ast.IfStmt:
		return newNode(x, fgoeval.KindIf, "", toNode(x.Init), toNode(x.Cond), toNode(x.Body), toNode(x.Else))
	case *ast.PostfixIfStmt:
		return newNode(x, fgoeval.KindPostfixIf, "", toNode(x.Stmt), toNode(x.Cond))
	case *ast.ForStmt:
		return newNode(x, fgoeval.KindFor, "", toNode(x.Init), toNode(x.Cond), toNode(x.Post), toNode(x.Body))
	case *ast.RangeStmt:
		op := ""
		if x.Key != nil {
			op = x.Tok.String()
		}
		return newNode(x, fgoeval.KindRange, op, toNode(x.Key), toNode(x.Value), toNode(x.X), toNode(x.Body))
	case *ast.SwitchStmt:
		return newNode(x, fgoeval.KindSwitch, "", append([]*node{toNode(x.Init), toNode(x.Tag)}, toNodes(x.Body.List)...)...)
	case *ast.TypeSwitchStmt:
		var bind, guard *node
		switch a := x.Assign.(type) {
		case *ast.AssignStmt:
			bind, guard = toNode(a.Lhs[0]), toNode(a.Rhs[0].(*ast.TypeAssertExpr).X)
		case *ast.ExprStmt:
			guard = toNode(a.X.(*ast.TypeAssertExpr).X)
		}
		return newNode(x, fgoeval.KindTypeSwitch, "", append([]*node{toNode(x.Init), bind, guard}, toNodes(x.Body.List)...)...)
	case *ast.SelectStmt:
		return newNode(x, fgoeval.KindSelect, "", toNodes(x.Body.List)...)
	case *ast.CaseClause:
		return newNode(x, fgoeval.KindCase, "", append([]*node{list(toNodes(x.List))}, toNodes(x.Body)...)...)
	case *ast.CommClause:
		return newNode(x, fgoeval.KindComm, "", append([]*node{toNode(x.Comm)}, toNodes(x.Body)...)...)
	}
	return newNode(n, fgoeval.KindOther, "")
}

func toNodes[T ast.Node](list []T) []*node {
	var out []*node
	for _, n := range list {
		out = append(out, toNode(n))
	}
	return out
}

func list(kids []*node) *node {
	if len(kids) == 0 {
		return nil
	}
	return &node{Kind: fgoeval.KindList, Kids: kids, Pos: kids[0].Pos}
}

// toFields returns a node for each name in fields.
func toFields(fields *ast.FieldList) []*node {
	if fields == nil {
		return nil
	}
	var out []*node
	for _, f := range fields.List {
		var tag *node
		if f.Tag != nil {
			tag = toNode(f.Tag)
		}
		if len(f.Names) == 0 {
			out = append(out, newNode(f, fgoeval.KindField, "", nil, toNode(f.Type), tag))
		}
		for _, name := range f.Names {
			n := newNode(f, fgoeval.KindField, "", toNode(name), toNode(f.Type), tag)
			n.Pos = name.Pos()
			out = append(out, n)
		}
	}
	return out
}

func toSpec(tok token.Token, spec ast.Spec) *node {
	switch s := spec.(type) {
	case *ast.ValueSpec:
		kind := fgoeval.KindVarDecl
		if tok == token.CONST {
			kind = fgoeval.KindConstDecl
		}
		return newNode(s, kind, "", list(toNodes(s.Names)), toNode(s.Type), list(toNodes(s.Values)))
	case *ast.TypeSpec:
		n := newNode(s, fgoeval.KindTypeDecl, "", toNode(s.Name), list(toFields(s.TypeParams)), toNode(s.Type))
		if s.Assign.IsValid() {
			n.Text = "="
		}
		return n
	}
	fail("forgo: cannot use this declaration in a macro")
	panic("unreachable")
}

func posOf(p any) token.Pos {
	pos, _ := p.(token.Pos)
	return pos
}

// A fromNode converts what a macro expands to to go/ast.
type fromNode struct{ in *Interp }

// moved reports whether n is at in.TemplatePos: it does not come from the
// macro's arguments.
func (c fromNode) moved(n *node) bool {
	return c.in.TemplatePos.IsValid() && (n.Template || n.Src == nil && n.Kind != fgoeval.KindList)
}

func (c fromNode) pos(n *node) token.Pos {
	if n.Placed {
		return posOf(n.Pos)
	}
	if c.moved(n) {
		return c.in.TemplatePos
	}
	if n.Kind == fgoeval.KindList {
		return c.pos(n.Kids[0])
	}
	return posOf(n.Pos)
}

func (c fromNode) end(n *node) token.Pos {
	if n.Placed {
		return posOf(n.End)
	}
	if c.moved(n) {
		return c.in.TemplatePos
	}
	return posOf(n.End)
}

// copied calls in.Copied for d, the node that n was converted to.
func (c fromNode) copied(d ast.Node, n *node) {
	if c.in.Copied != nil {
		src, _ := n.Src.(ast.Node)
		c.in.Copied(d, src, n.Template || src == nil)
	}
}

// from returns the node that n was converted from, if it is a T, to take
// what nodes do not have (such as the positions of parentheses) from.
func from[T any](c fromNode, n *node) (d T, ok bool) {
	if src, ok := n.Src.(*T); ok && !c.moved(n) {
		return *src, true
	}
	return d, false
}

func (c fromNode) expr(n *node) ast.Expr {
	if n == nil {
		return nil
	}
	d := c.newExpr(n)
	switch n.Kind {
	case fgoeval.KindIdent, fgoeval.KindCall, fgoeval.KindFuncType, fgoeval.KindOther:
		// done already, or not copied
	default:
		c.copied(d, n)
	}
	return d
}

func (c fromNode) newExpr(n *node) ast.Expr {
	pos := c.pos(n)
	switch fgoeval.AsExpr(n); n.Kind {
	case fgoeval.KindIdent:
		return c.ident(n)
	case fgoeval.KindLiteral:
		d, ok := from[ast.BasicLit](c, n)
		if !ok {
			d.ValuePos, d.ValueEnd = pos, pos
		}
		d.Kind, d.Value = n.Lit, n.Text
		return &d
	case fgoeval.KindComposite:
		d, ok := from[ast.CompositeLit](c, n)
		if !ok {
			d.Lbrace, d.Rbrace = pos, pos
		}
		d.Type, d.Elts = c.expr(n.Kids[0]), c.exprs(n.Kids[1:])
		return &d
	case fgoeval.KindKeyValue:
		d, ok := from[ast.KeyValueExpr](c, n)
		if !ok {
			d.Colon = pos
		}
		d.Key, d.Value = c.expr(n.Kids[0]), c.expr(n.Kids[1])
		return &d
	case fgoeval.KindFuncLit:
		return &ast.FuncLit{Type: c.funcType(n.Kids[0]), Body: c.block(n.Kids[1])}
	case fgoeval.KindParen:
		d, ok := from[ast.ParenExpr](c, n)
		if !ok {
			d.Lparen, d.Rparen = pos, pos
		}
		d.X = c.expr(n.Kids[0])
		return &d
	case fgoeval.KindTry:
		d, ok := from[ast.TryExpr](c, n)
		if !ok {
			d.Question = pos
		}
		d.X = c.expr(n.Kids[0])
		return &d
	case fgoeval.KindSelector:
		return &ast.SelectorExpr{X: c.expr(n.Kids[0]), Sel: c.ident(n.Kids[1])}
	case fgoeval.KindIndex:
		x, indices := c.expr(n.Kids[0]), c.exprs(n.Kids[1:])
		if len(indices) == 1 {
			d, ok := from[ast.IndexExpr](c, n)
			if !ok {
				d.Lbrack, d.Rbrack = pos, pos
			}
			d.X, d.Index = x, indices[0]
			return &d
		}
		d, ok := from[ast.IndexListExpr](c, n)
		if !ok {
			d.Lbrack, d.Rbrack = pos, pos
		}
		d.X, d.Indices = x, indices
		return &d
	case fgoeval.KindSlice:
		d, ok := from[ast.SliceExpr](c, n)
		if !ok {
			d.Lbrack, d.Rbrack = pos, pos
		}
		d.X, d.Low, d.High, d.Max = c.expr(n.Kids[0]), c.expr(n.Kids[1]), c.expr(n.Kids[2]), c.expr(n.Kids[3])
		d.Slice3 = d.Max != nil
		return &d
	case fgoeval.KindTypeAssert:
		d, ok := from[ast.TypeAssertExpr](c, n)
		if !ok {
			d.Lparen, d.Rparen = pos, pos
		}
		d.X, d.Type = c.expr(n.Kids[0]), c.expr(n.Kids[1])
		return &d
	case fgoeval.KindUnary:
		if n.Text == "*" {
			return &ast.StarExpr{Star: pos, X: c.expr(n.Kids[0])}
		}
		return &ast.UnaryExpr{OpPos: pos, Op: operators[n.Text], X: c.expr(n.Kids[0])}
	case fgoeval.KindBinary:
		d, ok := from[ast.BinaryExpr](c, n)
		if !ok {
			d.OpPos = pos
		}
		d.Op, d.X, d.Y = operators[n.Text], c.expr(n.Kids[0]), c.expr(n.Kids[1])
		return &d
	case fgoeval.KindCall:
		return c.call(n)

	case fgoeval.KindArrayType:
		d := &ast.ArrayType{Lbrack: pos, Len: c.expr(n.Kids[0]), Elt: c.expr(n.Kids[1])}
		if d.Len == nil {
			d.Len = &ast.Ellipsis{Ellipsis: pos}
		}
		return d
	case fgoeval.KindSliceType:
		return &ast.ArrayType{Lbrack: pos, Elt: c.expr(n.Kids[0])}
	case fgoeval.KindVariadic:
		return &ast.Ellipsis{Ellipsis: pos, Elt: c.expr(n.Kids[0])}
	case fgoeval.KindStructType:
		return &ast.StructType{Struct: pos, Fields: c.fields(n, pos)}
	case fgoeval.KindInterfaceType:
		return &ast.InterfaceType{Interface: pos, Methods: c.fields(n, pos)}
	case fgoeval.KindFuncType:
		return c.funcType(n)
	case fgoeval.KindMapType:
		return &ast.MapType{Map: pos, Key: c.expr(n.Kids[0]), Value: c.expr(n.Kids[1])}
	case fgoeval.KindChanType:
		d, ok := from[ast.ChanType](c, n)
		if !ok {
			d.Begin = pos
			if n.Text != "chan" {
				d.Arrow = pos
			}
		}
		for dir, text := range chanDirs {
			if text == n.Text {
				d.Dir = dir
			}
		}
		d.Value = c.expr(n.Kids[0])
		return &d
	case fgoeval.KindEnumType:
		d, ok := from[ast.EnumType](c, n)
		if !ok {
			d.Enum, d.Lbrace, d.Rbrace = pos, pos, pos
		}
		d.Variants = nil
		for _, v := range n.Kids {
			dv := &ast.EnumVariant{Name: c.ident(v.Kids[0])}
			if v.Kids[1] != nil {
				dv.Params = c.fields(v.Kids[1], c.pos(v))
			}
			d.Variants = append(d.Variants, dv)
		}
		return &d
	}
	if e, ok := n.Src.(ast.Expr); ok {
		return e
	}
	fail("forgo: cannot use this syntax in a macro")
	panic("unreachable")
}

func (c fromNode) exprs(kids []*node) []ast.Expr {
	var out []ast.Expr
	for _, k := range kids {
		out = append(out, c.expr(k))
	}
	return out
}

func (c fromNode) list(n *node) []ast.Expr {
	if n == nil {
		return nil
	}
	return c.exprs(n.Kids)
}

func (c fromNode) ident(n *node) *ast.Ident {
	if n == nil {
		return nil
	}
	d := &ast.Ident{NamePos: c.pos(fgoeval.AsIdent(n)), Name: n.Text}
	if src, ok := n.Src.(*ast.Ident); ok {
		d.Obj = src.Obj // tells variables from macros and imports
	}
	c.copied(d, n)
	return d
}

func (c fromNode) idents(n *node) []*ast.Ident {
	var out []*ast.Ident
	for _, k := range n.Kids {
		out = append(out, c.ident(k))
	}
	return out
}

func (c fromNode) call(n *node) *ast.CallExpr {
	if n.Kind != fgoeval.KindCall {
		fail("forgo: cannot use a node of kind %s where a call is needed", n.Kind)
	}
	d, ok := from[ast.CallExpr](c, n)
	if !ok {
		d.Lparen, d.Rparen = c.pos(n), c.pos(n)
		if n.Text == "..." {
			d.Ellipsis = c.pos(n)
		}
	}
	d.Fun, d.Args = c.expr(n.Kids[0]), c.exprs(n.Kids[1:])
	c.copied(&d, n)
	return &d
}

// fromFields returns the fields in n, which is nil or is or starts at pos.
func (c fromNode) fields(n *node, pos token.Pos) *ast.FieldList {
	d := &ast.FieldList{Opening: pos, Closing: pos}
	if n == nil {
		return d
	}
	for _, f := range n.Kids {
		df := &ast.Field{Type: c.expr(f.Kids[1])}
		if f.Kids[0] != nil {
			df.Names = []*ast.Ident{c.ident(f.Kids[0])}
		}
		if f.Kids[2] != nil {
			df.Tag = c.expr(f.Kids[2]).(*ast.BasicLit)
		}
		c.copied(df, f)
		d.List = append(d.List, df)
	}
	return d
}

func (c fromNode) funcType(n *node) *ast.FuncType {
	pos := c.pos(n)
	d := &ast.FuncType{Func: pos, Params: c.fields(n.Kids[0], pos)}
	if n.Kids[1] != nil {
		d.Results = c.fields(n.Kids[1], c.pos(n.Kids[1]))
	}
	c.copied(d, n)
	return d
}

func (c fromNode) block(n *node) *ast.BlockStmt {
	if n == nil {
		return nil
	}
	n = fgoeval.AsBlock(n)
	d := &ast.BlockStmt{Lbrace: c.pos(n), List: c.stmts(n.Kids), Rbrace: c.end(n)}
	c.copied(d, n)
	return d
}

func (c fromNode) stmts(kids []*node) []ast.Stmt {
	var out []ast.Stmt
	for _, k := range kids {
		out = append(out, c.stmt(k))
	}
	return out
}

// fromSimple is fromStmt where only a simple statement can be.
func (c fromNode) simple(n *node) ast.Stmt {
	if n == nil {
		return nil
	}
	s := c.stmt(n)
	if !isSimple(s) {
		fail("forgo: cannot use a node of kind %s where a simple statement is needed", n.Kind)
	}
	return s
}

func isSimple(s ast.Stmt) bool {
	switch s.(type) {
	case *ast.EmptyStmt, *ast.ExprStmt, *ast.SendStmt, *ast.IncDecStmt, *ast.AssignStmt:
		return true
	}
	return false
}

func (c fromNode) stmt(n *node) ast.Stmt {
	if n == nil {
		return nil
	}
	n = fgoeval.AsStmt(n)
	d := c.newStmt(n)
	if n.Kind != fgoeval.KindBlock {
		c.copied(d, n)
	}
	return d
}

func (c fromNode) newStmt(n *node) ast.Stmt {
	pos := c.pos(n)
	switch n.Kind {
	case fgoeval.KindBlock:
		return c.block(n)
	case fgoeval.KindExprStmt:
		return &ast.ExprStmt{X: c.expr(n.Kids[0])}
	case fgoeval.KindSend:
		d, ok := from[ast.SendStmt](c, n)
		if !ok {
			d.Arrow = pos
		}
		d.Chan, d.Value = c.expr(n.Kids[0]), c.expr(n.Kids[1])
		return &d
	case fgoeval.KindIncDec:
		d, ok := from[ast.IncDecStmt](c, n)
		if !ok {
			d.TokPos = pos
		}
		d.X, d.Tok = c.expr(n.Kids[0]), operators[n.Text]
		return &d
	case fgoeval.KindAssign:
		d, ok := from[ast.AssignStmt](c, n)
		if !ok {
			d.TokPos = pos
		}
		d.Lhs, d.Tok, d.Rhs = c.list(n.Kids[0]), operators[n.Text], c.list(n.Kids[1])
		return &d
	case fgoeval.KindGo:
		return &ast.GoStmt{Go: pos, Call: c.call(n.Kids[0])}
	case fgoeval.KindDefer:
		return &ast.DeferStmt{Defer: pos, Call: c.call(n.Kids[0])}
	case fgoeval.KindReturn:
		return &ast.ReturnStmt{Return: pos, Results: c.exprs(n.Kids)}
	case fgoeval.KindBranch:
		return &ast.BranchStmt{TokPos: pos, Tok: operators[n.Text], Label: c.ident(n.Kids[0])}
	case fgoeval.KindLabeled:
		d, ok := from[ast.LabeledStmt](c, n)
		if !ok {
			d.Colon = pos
		}
		d.Label, d.Stmt = c.ident(n.Kids[0]), c.stmt(n.Kids[1])
		return &d
	case fgoeval.KindIf:
		return &ast.IfStmt{If: pos, Init: c.simple(n.Kids[0]), Cond: c.expr(n.Kids[1]), Body: c.block(n.Kids[2]), Else: c.stmt(n.Kids[3])}
	case fgoeval.KindPostfixIf:
		d, ok := from[ast.PostfixIfStmt](c, n)
		if !ok {
			d.If = pos
		}
		d.Stmt, d.Cond = c.stmt(n.Kids[0]), c.expr(n.Kids[1])
		return &d
	case fgoeval.KindFor:
		return &ast.ForStmt{For: pos, Init: c.simple(n.Kids[0]), Cond: c.expr(n.Kids[1]), Post: c.simple(n.Kids[2]), Body: c.block(n.Kids[3])}
	case fgoeval.KindRange:
		d, ok := from[ast.RangeStmt](c, n)
		if !ok {
			d.For, d.TokPos, d.Range = pos, pos, pos
		}
		d.Key, d.Value, d.X, d.Body = c.expr(n.Kids[0]), c.expr(n.Kids[1]), c.expr(n.Kids[2]), c.block(n.Kids[3])
		d.Tok = operators[n.Text]
		if d.Key == nil {
			d.Tok, d.TokPos = token.ILLEGAL, token.NoPos
		}
		return &d
	case fgoeval.KindSwitch:
		d := &ast.SwitchStmt{Switch: pos, Init: c.simple(n.Kids[0]), Tag: c.expr(n.Kids[1])}
		src, _ := from[ast.SwitchStmt](c, n)
		d.Body = c.clauses(n.Kids[2:], src.Body, pos)
		return d
	case fgoeval.KindTypeSwitch:
		d := &ast.TypeSwitchStmt{Switch: pos, Init: c.simple(n.Kids[0])}
		x := c.expr(n.Kids[2])
		guard := &ast.TypeAssertExpr{X: x, Lparen: x.End(), Rparen: x.End()}
		if n.Kids[1] != nil {
			d.Assign = &ast.AssignStmt{Lhs: []ast.Expr{c.ident(n.Kids[1])}, TokPos: c.pos(n.Kids[1]), Tok: token.DEFINE, Rhs: []ast.Expr{guard}}
		} else {
			d.Assign = &ast.ExprStmt{X: guard}
		}
		src, _ := from[ast.TypeSwitchStmt](c, n)
		d.Body = c.clauses(n.Kids[3:], src.Body, pos)
		return d
	case fgoeval.KindSelect:
		src, _ := from[ast.SelectStmt](c, n)
		return &ast.SelectStmt{Select: pos, Body: c.clauses(n.Kids, src.Body, pos)}
	case fgoeval.KindThrow:
		return &ast.ThrowStmt{Throw: pos, X: c.expr(n.Kids[0])}
	case fgoeval.KindWith:
		return &ast.WithStmt{With: pos, Name: c.ident(n.Kids[0]), Value: c.expr(n.Kids[1]), Body: c.block(n.Kids[2])}
	case fgoeval.KindDeclStmt:
		return &ast.DeclStmt{Decl: c.decl(n)}
	}
	d, ok := from[ast.EmptyStmt](c, n)
	if !ok {
		d.Semicolon = pos
	}
	return &d
}

// fromClauses returns the body of a switch or select statement at pos. src
// is the body it was converted from, or nil.
func (c fromNode) clauses(kids []*node, src *ast.BlockStmt, pos token.Pos) *ast.BlockStmt {
	d := &ast.BlockStmt{Lbrace: pos, Rbrace: pos}
	if src != nil {
		d.Lbrace, d.Rbrace = src.Lbrace, src.Rbrace
	}
	for _, k := range kids {
		if k.Kind == fgoeval.KindCase {
			cl, ok := from[ast.CaseClause](c, k)
			if !ok {
				cl.Case, cl.Colon = c.pos(k), c.pos(k)
			}
			cl.List, cl.Body = c.list(k.Kids[0]), c.stmts(k.Kids[1:])
			c.copied(&cl, k)
			d.List = append(d.List, &cl)
			continue
		}
		cl, ok := from[ast.CommClause](c, k)
		if !ok {
			cl.Case, cl.Colon = c.pos(k), c.pos(k)
		}
		cl.Comm, cl.Body = c.simple(k.Kids[0]), c.stmts(k.Kids[1:])
		c.copied(&cl, k)
		d.List = append(d.List, &cl)
	}
	return d
}

// fromDecl returns the declaration n, or the group of them.
func (c fromNode) decl(n *node) ast.Decl {
	pos := c.pos(n)
	if n.Kind == fgoeval.KindFuncDecl {
		d := &ast.FuncDecl{Name: c.ident(n.Kids[1]), Type: c.funcType(n.Kids[3]), Body: c.block(n.Kids[4])}
		if recv := n.Kids[0]; recv != nil {
			d.Recv = c.fields(&node{Kids: []*node{recv}}, c.pos(recv))
		}
		if n.Kids[2] != nil {
			d.Type.TypeParams = c.fields(n.Kids[2], c.pos(n.Kids[2]))
		}
		return d
	}

	kids := []*node{n}
	d := &ast.GenDecl{TokPos: pos, Tok: token.VAR}
	if n.Kind == fgoeval.KindDeclStmt {
		kids = n.Kids
		if src, ok := from[ast.DeclStmt](c, n); ok {
			gd := src.Decl.(*ast.GenDecl)
			d.Tok, d.Lparen, d.Rparen = gd.Tok, gd.Lparen, gd.Rparen
		} else if len(kids) != 1 {
			d.Lparen, d.Rparen = pos, pos
		}
	}
	for _, k := range kids {
		switch k.Kind {
		case fgoeval.KindConstDecl, fgoeval.KindVarDecl:
			d.Tok = token.VAR
			if k.Kind == fgoeval.KindConstDecl {
				d.Tok = token.CONST
			}
			d.Specs = append(d.Specs, &ast.ValueSpec{Names: c.idents(k.Kids[0]), Type: c.expr(k.Kids[1]), Values: c.list(k.Kids[2])})
		case fgoeval.KindTypeDecl:
			d.Tok = token.TYPE
			s := &ast.TypeSpec{Name: c.ident(k.Kids[0]), Type: c.expr(k.Kids[2])}
			if k.Kids[1] != nil {
				s.TypeParams = c.fields(k.Kids[1], c.pos(k.Kids[1]))
			}
			if k.Text == "=" {
				s.Assign = c.pos(k)
			}
			d.Specs = append(d.Specs, s)
		default:
			fail("forgo: cannot use a node of kind %s where a declaration is needed", k.Kind)
		}
	}
	return d
}
