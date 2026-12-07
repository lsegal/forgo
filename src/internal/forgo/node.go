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

// from returns the node that n was converted from, if it is a T, to take
// what nodes do not have (such as the positions of parentheses) from.
func from[T any](n *node) (d T, ok bool) {
	if src, ok := n.Src.(*T); ok {
		return *src, true
	}
	return d, false
}

func posOf(p any) token.Pos {
	pos, _ := p.(token.Pos)
	return pos
}

func fromExpr(n *node) ast.Expr {
	if n == nil {
		return nil
	}
	pos := posOf(n.Pos)
	switch fgoeval.AsExpr(n); n.Kind {
	case fgoeval.KindIdent:
		return fromIdent(n)
	case fgoeval.KindLiteral:
		d, ok := from[ast.BasicLit](n)
		if !ok {
			d.ValuePos, d.ValueEnd = pos, pos
		}
		d.Kind, d.Value = n.Lit, n.Text
		return &d
	case fgoeval.KindComposite:
		d, ok := from[ast.CompositeLit](n)
		if !ok {
			d.Lbrace, d.Rbrace = pos, pos
		}
		d.Type, d.Elts = fromExpr(n.Kids[0]), fromExprs(n.Kids[1:])
		return &d
	case fgoeval.KindKeyValue:
		d, ok := from[ast.KeyValueExpr](n)
		if !ok {
			d.Colon = pos
		}
		d.Key, d.Value = fromExpr(n.Kids[0]), fromExpr(n.Kids[1])
		return &d
	case fgoeval.KindFuncLit:
		return &ast.FuncLit{Type: fromFuncType(n.Kids[0]), Body: fromBlock(n.Kids[1])}
	case fgoeval.KindParen:
		d, ok := from[ast.ParenExpr](n)
		if !ok {
			d.Lparen, d.Rparen = pos, pos
		}
		d.X = fromExpr(n.Kids[0])
		return &d
	case fgoeval.KindTry:
		d, ok := from[ast.TryExpr](n)
		if !ok {
			d.Question = pos
		}
		d.X = fromExpr(n.Kids[0])
		return &d
	case fgoeval.KindSelector:
		return &ast.SelectorExpr{X: fromExpr(n.Kids[0]), Sel: fromIdent(n.Kids[1])}
	case fgoeval.KindIndex:
		x, indices := fromExpr(n.Kids[0]), fromExprs(n.Kids[1:])
		if len(indices) == 1 {
			d, ok := from[ast.IndexExpr](n)
			if !ok {
				d.Lbrack, d.Rbrack = pos, pos
			}
			d.X, d.Index = x, indices[0]
			return &d
		}
		d, ok := from[ast.IndexListExpr](n)
		if !ok {
			d.Lbrack, d.Rbrack = pos, pos
		}
		d.X, d.Indices = x, indices
		return &d
	case fgoeval.KindSlice:
		d, ok := from[ast.SliceExpr](n)
		if !ok {
			d.Lbrack, d.Rbrack = pos, pos
		}
		d.X, d.Low, d.High, d.Max = fromExpr(n.Kids[0]), fromExpr(n.Kids[1]), fromExpr(n.Kids[2]), fromExpr(n.Kids[3])
		d.Slice3 = d.Max != nil
		return &d
	case fgoeval.KindTypeAssert:
		d, ok := from[ast.TypeAssertExpr](n)
		if !ok {
			d.Lparen, d.Rparen = pos, pos
		}
		d.X, d.Type = fromExpr(n.Kids[0]), fromExpr(n.Kids[1])
		return &d
	case fgoeval.KindUnary:
		if n.Text == "*" {
			return &ast.StarExpr{Star: pos, X: fromExpr(n.Kids[0])}
		}
		return &ast.UnaryExpr{OpPos: pos, Op: operators[n.Text], X: fromExpr(n.Kids[0])}
	case fgoeval.KindBinary:
		d, ok := from[ast.BinaryExpr](n)
		if !ok {
			d.OpPos = pos
		}
		d.Op, d.X, d.Y = operators[n.Text], fromExpr(n.Kids[0]), fromExpr(n.Kids[1])
		return &d
	case fgoeval.KindCall:
		return fromCall(n)

	case fgoeval.KindArrayType:
		d := &ast.ArrayType{Lbrack: pos, Len: fromExpr(n.Kids[0]), Elt: fromExpr(n.Kids[1])}
		if d.Len == nil {
			d.Len = &ast.Ellipsis{Ellipsis: pos}
		}
		return d
	case fgoeval.KindSliceType:
		return &ast.ArrayType{Lbrack: pos, Elt: fromExpr(n.Kids[0])}
	case fgoeval.KindVariadic:
		return &ast.Ellipsis{Ellipsis: pos, Elt: fromExpr(n.Kids[0])}
	case fgoeval.KindStructType:
		return &ast.StructType{Struct: pos, Fields: fromFields(n, pos)}
	case fgoeval.KindInterfaceType:
		return &ast.InterfaceType{Interface: pos, Methods: fromFields(n, pos)}
	case fgoeval.KindFuncType:
		return fromFuncType(n)
	case fgoeval.KindMapType:
		return &ast.MapType{Map: pos, Key: fromExpr(n.Kids[0]), Value: fromExpr(n.Kids[1])}
	case fgoeval.KindChanType:
		d, ok := from[ast.ChanType](n)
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
		d.Value = fromExpr(n.Kids[0])
		return &d
	case fgoeval.KindEnumType:
		d, ok := from[ast.EnumType](n)
		if !ok {
			d.Enum, d.Lbrace, d.Rbrace = pos, pos, pos
		}
		d.Variants = nil
		for _, v := range n.Kids {
			dv := &ast.EnumVariant{Name: fromIdent(v.Kids[0])}
			if v.Kids[1] != nil {
				dv.Params = fromFields(v.Kids[1], posOf(v.Pos))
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

func fromExprs(kids []*node) []ast.Expr {
	var out []ast.Expr
	for _, k := range kids {
		out = append(out, fromExpr(k))
	}
	return out
}

func fromListNode(n *node) []ast.Expr {
	if n == nil {
		return nil
	}
	return fromExprs(n.Kids)
}

func fromIdent(n *node) *ast.Ident {
	if n == nil {
		return nil
	}
	d := &ast.Ident{NamePos: posOf(fgoeval.AsIdent(n).Pos), Name: n.Text}
	if src, ok := n.Src.(*ast.Ident); ok {
		d.Obj = src.Obj // tells variables from macros and imports
	}
	return d
}

func fromIdents(n *node) []*ast.Ident {
	var out []*ast.Ident
	for _, k := range n.Kids {
		out = append(out, fromIdent(k))
	}
	return out
}

func fromCall(n *node) *ast.CallExpr {
	if n.Kind != fgoeval.KindCall {
		fail("forgo: cannot use a node of kind %s where a call is needed", n.Kind)
	}
	d, ok := from[ast.CallExpr](n)
	if !ok {
		d.Lparen, d.Rparen = posOf(n.Pos), posOf(n.Pos)
		if n.Text == "..." {
			d.Ellipsis = posOf(n.Pos)
		}
	}
	d.Fun, d.Args = fromExpr(n.Kids[0]), fromExprs(n.Kids[1:])
	return &d
}

// fromFields returns the fields in n, which is nil or is or starts at pos.
func fromFields(n *node, pos token.Pos) *ast.FieldList {
	d := &ast.FieldList{Opening: pos, Closing: pos}
	if n == nil {
		return d
	}
	for _, f := range n.Kids {
		df := &ast.Field{Type: fromExpr(f.Kids[1])}
		if f.Kids[0] != nil {
			df.Names = []*ast.Ident{fromIdent(f.Kids[0])}
		}
		if f.Kids[2] != nil {
			df.Tag = fromExpr(f.Kids[2]).(*ast.BasicLit)
		}
		d.List = append(d.List, df)
	}
	return d
}

func fromFuncType(n *node) *ast.FuncType {
	pos := posOf(n.Pos)
	d := &ast.FuncType{Func: pos, Params: fromFields(n.Kids[0], pos)}
	if n.Kids[1] != nil {
		d.Results = fromFields(n.Kids[1], posOf(n.Kids[1].Pos))
	}
	return d
}

func fromBlock(n *node) *ast.BlockStmt {
	if n == nil {
		return nil
	}
	n = fgoeval.AsBlock(n)
	return &ast.BlockStmt{Lbrace: posOf(n.Pos), List: fromStmts(n.Kids), Rbrace: posOf(n.End)}
}

func fromStmts(kids []*node) []ast.Stmt {
	var out []ast.Stmt
	for _, k := range kids {
		out = append(out, fromStmt(k))
	}
	return out
}

// fromSimple is fromStmt where only a simple statement can be.
func fromSimple(n *node) ast.Stmt {
	if n == nil {
		return nil
	}
	s := fromStmt(n)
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

func fromStmt(n *node) ast.Stmt {
	if n == nil {
		return nil
	}
	n = fgoeval.AsStmt(n)
	pos := posOf(n.Pos)
	switch n.Kind {
	case fgoeval.KindBlock:
		return fromBlock(n)
	case fgoeval.KindExprStmt:
		return &ast.ExprStmt{X: fromExpr(n.Kids[0])}
	case fgoeval.KindSend:
		d, ok := from[ast.SendStmt](n)
		if !ok {
			d.Arrow = pos
		}
		d.Chan, d.Value = fromExpr(n.Kids[0]), fromExpr(n.Kids[1])
		return &d
	case fgoeval.KindIncDec:
		d, ok := from[ast.IncDecStmt](n)
		if !ok {
			d.TokPos = pos
		}
		d.X, d.Tok = fromExpr(n.Kids[0]), operators[n.Text]
		return &d
	case fgoeval.KindAssign:
		d, ok := from[ast.AssignStmt](n)
		if !ok {
			d.TokPos = pos
		}
		d.Lhs, d.Tok, d.Rhs = fromListNode(n.Kids[0]), operators[n.Text], fromListNode(n.Kids[1])
		return &d
	case fgoeval.KindGo:
		return &ast.GoStmt{Go: pos, Call: fromCall(n.Kids[0])}
	case fgoeval.KindDefer:
		return &ast.DeferStmt{Defer: pos, Call: fromCall(n.Kids[0])}
	case fgoeval.KindReturn:
		return &ast.ReturnStmt{Return: pos, Results: fromExprs(n.Kids)}
	case fgoeval.KindBranch:
		return &ast.BranchStmt{TokPos: pos, Tok: operators[n.Text], Label: fromIdent(n.Kids[0])}
	case fgoeval.KindLabeled:
		d, ok := from[ast.LabeledStmt](n)
		if !ok {
			d.Colon = pos
		}
		d.Label, d.Stmt = fromIdent(n.Kids[0]), fromStmt(n.Kids[1])
		return &d
	case fgoeval.KindIf:
		return &ast.IfStmt{If: pos, Init: fromSimple(n.Kids[0]), Cond: fromExpr(n.Kids[1]), Body: fromBlock(n.Kids[2]), Else: fromStmt(n.Kids[3])}
	case fgoeval.KindPostfixIf:
		d, ok := from[ast.PostfixIfStmt](n)
		if !ok {
			d.If = pos
		}
		d.Stmt, d.Cond = fromStmt(n.Kids[0]), fromExpr(n.Kids[1])
		return &d
	case fgoeval.KindFor:
		return &ast.ForStmt{For: pos, Init: fromSimple(n.Kids[0]), Cond: fromExpr(n.Kids[1]), Post: fromSimple(n.Kids[2]), Body: fromBlock(n.Kids[3])}
	case fgoeval.KindRange:
		d, ok := from[ast.RangeStmt](n)
		if !ok {
			d.For, d.TokPos, d.Range = pos, pos, pos
		}
		d.Key, d.Value, d.X, d.Body = fromExpr(n.Kids[0]), fromExpr(n.Kids[1]), fromExpr(n.Kids[2]), fromBlock(n.Kids[3])
		d.Tok = operators[n.Text]
		if d.Key == nil {
			d.Tok, d.TokPos = token.ILLEGAL, token.NoPos
		}
		return &d
	case fgoeval.KindSwitch:
		d := &ast.SwitchStmt{Switch: pos, Init: fromSimple(n.Kids[0]), Tag: fromExpr(n.Kids[1])}
		src, _ := from[ast.SwitchStmt](n)
		d.Body = fromClauses(n.Kids[2:], src.Body, pos)
		return d
	case fgoeval.KindTypeSwitch:
		d := &ast.TypeSwitchStmt{Switch: pos, Init: fromSimple(n.Kids[0])}
		x := fromExpr(n.Kids[2])
		guard := &ast.TypeAssertExpr{X: x, Lparen: x.End(), Rparen: x.End()}
		if n.Kids[1] != nil {
			d.Assign = &ast.AssignStmt{Lhs: []ast.Expr{fromIdent(n.Kids[1])}, TokPos: posOf(n.Kids[1].Pos), Tok: token.DEFINE, Rhs: []ast.Expr{guard}}
		} else {
			d.Assign = &ast.ExprStmt{X: guard}
		}
		src, _ := from[ast.TypeSwitchStmt](n)
		d.Body = fromClauses(n.Kids[3:], src.Body, pos)
		return d
	case fgoeval.KindSelect:
		src, _ := from[ast.SelectStmt](n)
		return &ast.SelectStmt{Select: pos, Body: fromClauses(n.Kids, src.Body, pos)}
	case fgoeval.KindThrow:
		return &ast.ThrowStmt{Throw: pos, X: fromExpr(n.Kids[0])}
	case fgoeval.KindWith:
		return &ast.WithStmt{With: pos, Name: fromIdent(n.Kids[0]), Value: fromExpr(n.Kids[1]), Body: fromBlock(n.Kids[2])}
	case fgoeval.KindDeclStmt:
		return &ast.DeclStmt{Decl: fromDecl(n)}
	}
	d, ok := from[ast.EmptyStmt](n)
	if !ok {
		d.Semicolon = pos
	}
	return &d
}

// fromClauses returns the body of a switch or select statement at pos. src
// is the body it was converted from, or nil.
func fromClauses(kids []*node, src *ast.BlockStmt, pos token.Pos) *ast.BlockStmt {
	d := &ast.BlockStmt{Lbrace: pos, Rbrace: pos}
	if src != nil {
		d.Lbrace, d.Rbrace = src.Lbrace, src.Rbrace
	}
	for _, k := range kids {
		if k.Kind == fgoeval.KindCase {
			c, ok := from[ast.CaseClause](k)
			if !ok {
				c.Case, c.Colon = posOf(k.Pos), posOf(k.Pos)
			}
			c.List, c.Body = fromListNode(k.Kids[0]), fromStmts(k.Kids[1:])
			d.List = append(d.List, &c)
			continue
		}
		c, ok := from[ast.CommClause](k)
		if !ok {
			c.Case, c.Colon = posOf(k.Pos), posOf(k.Pos)
		}
		c.Comm, c.Body = fromSimple(k.Kids[0]), fromStmts(k.Kids[1:])
		d.List = append(d.List, &c)
	}
	return d
}

// fromDecl returns the declaration n, or the group of them.
func fromDecl(n *node) ast.Decl {
	pos := posOf(n.Pos)
	if n.Kind == fgoeval.KindFuncDecl {
		d := &ast.FuncDecl{Name: fromIdent(n.Kids[1]), Type: fromFuncType(n.Kids[3]), Body: fromBlock(n.Kids[4])}
		if recv := n.Kids[0]; recv != nil {
			d.Recv = fromFields(&node{Kids: []*node{recv}}, posOf(recv.Pos))
		}
		if n.Kids[2] != nil {
			d.Type.TypeParams = fromFields(n.Kids[2], posOf(n.Kids[2].Pos))
		}
		return d
	}

	kids := []*node{n}
	d := &ast.GenDecl{TokPos: pos, Tok: token.VAR}
	if n.Kind == fgoeval.KindDeclStmt {
		kids = n.Kids
		if src, ok := from[ast.DeclStmt](n); ok {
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
			d.Specs = append(d.Specs, &ast.ValueSpec{Names: fromIdents(k.Kids[0]), Type: fromExpr(k.Kids[1]), Values: fromListNode(k.Kids[2])})
		case fgoeval.KindTypeDecl:
			d.Tok = token.TYPE
			s := &ast.TypeSpec{Name: fromIdent(k.Kids[0]), Type: fromExpr(k.Kids[2])}
			if k.Kids[1] != nil {
				s.TypeParams = fromFields(k.Kids[1], posOf(k.Kids[1].Pos))
			}
			if k.Text == "=" {
				s.Assign = posOf(k.Pos)
			}
			d.Specs = append(d.Specs, s)
		default:
			fail("forgo: cannot use a node of kind %s where a declaration is needed", k.Kind)
		}
	}
	return d
}
