// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"go/ast"
	"go/constant"
	"go/token"
	"internal/fgoeval"
)

// This file translates go/ast trees to the ones fgoeval evaluates.
// cmd/compile/internal/forgo/lower.go does the same for the compiler's;
// keep them in step.

func at(n ast.Node) fgoeval.Src { return fgoeval.Src{Node: n} }

func bad(n ast.Node, what string) *fgoeval.Bad {
	return &fgoeval.Bad{Src: at(n), What: what}
}

func (in *Interp) lowerFunc(fd *ast.FuncDecl) *fgoeval.Func {
	fn := &fgoeval.Func{
		Src:     at(fd),
		Name:    fd.Name.Name,
		TParams: in.params(fd.Type.TypeParams),
		Type:    in.funcType(fd.Type),
	}
	if fd.Recv != nil && len(fd.Recv.List) == 1 {
		fn.Recv = &in.params(fd.Recv)[0]
	}
	if fd.Body != nil {
		fn.Body = in.block(fd.Body)
	}
	return fn
}

func (in *Interp) lowerType(d *ast.TypeSpec) *fgoeval.TypeDecl {
	return &fgoeval.TypeDecl{
		Src:     at(d),
		Name:    d.Name.Name,
		TParams: in.params(d.TypeParams),
		Alias:   d.Assign.IsValid(),
		Type:    in.expr(d.Type),
	}
}

func (in *Interp) params(list *ast.FieldList) []fgoeval.Param {
	if list == nil {
		return nil
	}
	var out []fgoeval.Param
	for _, f := range list.List {
		t := f.Type
		if d, ok := t.(*ast.Ellipsis); ok {
			t = d.Elt
		}
		typ := in.expr(t)
		if len(f.Names) == 0 {
			out = append(out, fgoeval.Param{Type: typ})
		}
		for _, n := range f.Names {
			out = append(out, fgoeval.Param{Name: n.Name, Type: typ})
		}
	}
	return out
}

func (in *Interp) funcType(t *ast.FuncType) *fgoeval.FuncType {
	ft := &fgoeval.FuncType{Src: at(t), Params: in.params(t.Params), Results: in.params(t.Results)}
	if t.Params != nil {
		if n := len(t.Params.List); n > 0 {
			_, ft.Variadic = t.Params.List[n-1].Type.(*ast.Ellipsis)
		}
	}
	return ft
}

// ---------------------------------------------------------------------------
// Statements

func (in *Interp) block(b *ast.BlockStmt) *fgoeval.Block {
	return in.stmts(b, b.List)
}

// stmts returns list, the statements of n, as a block.
func (in *Interp) stmts(n ast.Node, list []ast.Stmt) *fgoeval.Block {
	out := &fgoeval.Block{Src: at(n)}
	for _, s := range list {
		switch s := s.(type) {
		case *ast.EmptyStmt:
		case *ast.DeclStmt:
			out.List = append(out.List, in.localDecl(s)...)
		default:
			out.List = append(out.List, in.stmt(s))
		}
	}
	return out
}

func (in *Interp) localDecl(s *ast.DeclStmt) []fgoeval.Stmt {
	gd, ok := s.Decl.(*ast.GenDecl)
	if !ok {
		return []fgoeval.Stmt{bad(s, fgoeval.BadDecl)}
	}
	var out []fgoeval.Stmt
	var last *fgoeval.Const // with its own type and values
	for i, spec := range gd.Specs {
		switch spec := spec.(type) {
		case *ast.ValueSpec:
			if gd.Tok == token.CONST {
				c := &fgoeval.Const{Src: at(spec), Type: in.optExpr(spec.Type), Values: in.exprs(spec.Values), Iota: i}
				for _, n := range spec.Names {
					c.Names = append(c.Names, n.Name)
				}
				if c.Type != nil || c.Values != nil {
					last = c
				} else if last != nil {
					c.Type, c.Values = last.Type, last.Values
				}
				out = append(out, c)
				continue
			}
			v := &fgoeval.Var{Src: at(spec), Type: in.optExpr(spec.Type), Values: in.exprs(spec.Values)}
			for _, n := range spec.Names {
				v.Names = append(v.Names, n.Name)
			}
			out = append(out, v)
		case *ast.TypeSpec:
			out = append(out, in.lowerType(spec))
		default:
			out = append(out, bad(spec, fgoeval.BadDecl))
		}
	}
	return out
}

// optStmt is stmt, or nil for nil.
func (in *Interp) optStmt(s ast.Stmt) fgoeval.Stmt {
	if s == nil {
		return nil
	}
	return in.stmt(s)
}

func (in *Interp) stmt(s ast.Stmt) fgoeval.Stmt {
	switch x := s.(type) {
	case *ast.EmptyStmt:
		return &fgoeval.Block{Src: at(x)}
	case *ast.BlockStmt:
		return in.block(x)
	case *ast.ExprStmt:
		return &fgoeval.ExprStmt{Src: at(x), X: in.expr(x.X)}

	case *ast.AssignStmt:
		a := &fgoeval.Assign{Src: at(x), Op: x.Tok, Lhs: in.exprs(x.Lhs), Rhs: in.exprs(x.Rhs)}
		if op, ok := assignOps[x.Tok]; ok {
			a.Op = op
		}
		return a
	case *ast.IncDecStmt:
		a := &fgoeval.Assign{Src: at(x), Op: token.ADD, Lhs: []fgoeval.Expr{in.expr(x.X)}}
		if x.Tok == token.DEC {
			a.Op = token.SUB
		}
		a.Rhs = []fgoeval.Expr{&fgoeval.Lit{Src: at(x), Val: constant.MakeInt64(1)}}
		return a

	case *ast.ReturnStmt:
		return &fgoeval.Return{Src: at(x), Results: in.exprs(x.Results)}

	case *ast.IfStmt:
		return &fgoeval.If{Src: at(x), Init: in.optStmt(x.Init), Cond: in.expr(x.Cond), Then: in.block(x.Body), Else: in.optStmt(x.Else)}
	case *ast.PostfixIfStmt:
		then := &fgoeval.Block{Src: at(x), List: []fgoeval.Stmt{in.stmt(x.Stmt)}}
		return &fgoeval.If{Src: at(x), Cond: in.expr(x.Cond), Then: then}

	case *ast.RangeStmt:
		return &fgoeval.Range{Src: at(x), Key: in.optExpr(x.Key), Value: in.optExpr(x.Value),
			Def: x.Tok == token.DEFINE, X: in.expr(x.X), Body: in.block(x.Body)}
	case *ast.ForStmt:
		return &fgoeval.For{Src: at(x), Init: in.optStmt(x.Init), Cond: in.optExpr(x.Cond), Post: in.optStmt(x.Post), Body: in.block(x.Body)}

	case *ast.BranchStmt:
		if x.Tok == token.GOTO {
			return bad(x, fgoeval.BadGoto)
		}
		b := &fgoeval.Branch{Src: at(x), Tok: x.Tok}
		if x.Label != nil {
			b.Label = x.Label.Name
		}
		return b

	case *ast.LabeledStmt:
		return fgoeval.Labeled(x.Label.Name, in.stmt(x.Stmt))

	case *ast.SwitchStmt:
		return &fgoeval.Switch{Src: at(x), Init: in.optStmt(x.Init), Tag: in.optExpr(x.Tag), Clauses: in.clauses(x.Body)}
	case *ast.TypeSwitchStmt:
		out := &fgoeval.TypeSwitch{Src: at(x), Init: in.optStmt(x.Init), Clauses: in.clauses(x.Body)}
		var guard ast.Expr
		switch a := x.Assign.(type) {
		case *ast.ExprStmt:
			guard = a.X
		case *ast.AssignStmt:
			if n, ok := a.Lhs[0].(*ast.Ident); ok {
				out.Name = n.Name
			}
			guard = a.Rhs[0]
		}
		assert, ok := ast.Unparen(guard).(*ast.TypeAssertExpr)
		if !ok {
			return bad(x, fgoeval.BadStmt)
		}
		out.X = in.expr(assert.X)
		return out

	case *ast.SelectStmt:
		return bad(x, fgoeval.BadSelect)
	case *ast.SendStmt:
		return bad(x, fgoeval.BadChan)
	case *ast.ThrowStmt:
		return bad(x, fgoeval.BadThrow)
	case *ast.WithStmt:
		return bad(x, fgoeval.BadWith)
	case *ast.GoStmt:
		return bad(x, fgoeval.BadGo)
	case *ast.DeferStmt:
		return bad(x, fgoeval.BadDefer)
	}
	return bad(s, fgoeval.BadStmt)
}

func (in *Interp) clauses(body *ast.BlockStmt) []*fgoeval.Clause {
	var out []*fgoeval.Clause
	for _, s := range body.List {
		c := s.(*ast.CaseClause)
		out = append(out, &fgoeval.Clause{Default: c.List == nil, Cases: in.exprs(c.List), Body: in.stmts(c, c.Body)})
	}
	return out
}

// ---------------------------------------------------------------------------
// Expressions

func (in *Interp) exprs(list []ast.Expr) []fgoeval.Expr {
	var out []fgoeval.Expr
	for _, e := range list {
		out = append(out, in.expr(e))
	}
	return out
}

func (in *Interp) optExpr(e ast.Expr) fgoeval.Expr {
	if e == nil {
		return nil
	}
	return in.expr(e)
}

func (in *Interp) expr(e ast.Expr) fgoeval.Expr {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return in.expr(x.X)
	case *ast.Ident:
		return &fgoeval.Name{Src: at(x), Name: x.Name}

	case *ast.BasicLit:
		v := constant.MakeFromLiteral(x.Value, x.Kind, 0)
		if v.Kind() == constant.Unknown {
			return bad(x, "invalid literals")
		}
		return &fgoeval.Lit{Src: at(x), Val: v, Rune: x.Kind == token.CHAR}

	case *ast.UnaryExpr:
		if x.Op == token.ARROW {
			return bad(x, fgoeval.BadChan)
		}
		return &fgoeval.Unary{Src: at(x), Op: x.Op, X: in.expr(x.X)}
	case *ast.StarExpr:
		return &fgoeval.Unary{Src: at(x), Op: token.MUL, X: in.expr(x.X)}
	case *ast.BinaryExpr:
		return &fgoeval.Binary{Src: at(x), Op: x.Op, X: in.expr(x.X), Y: in.expr(x.Y)}

	case *ast.SelectorExpr:
		return &fgoeval.Selector{Src: at(x), X: in.expr(x.X), Sel: fgoeval.Unqualified(x.Sel.Name)}
	case *ast.IndexExpr:
		return &fgoeval.Index{Src: at(x), X: in.expr(x.X), Args: []fgoeval.Expr{in.expr(x.Index)}}
	case *ast.IndexListExpr:
		return &fgoeval.Index{Src: at(x), X: in.expr(x.X), Args: in.exprs(x.Indices)}
	case *ast.SliceExpr:
		return &fgoeval.SliceExpr{Src: at(x), X: in.expr(x.X),
			Lo: in.optExpr(x.Low), Hi: in.optExpr(x.High), Full: in.optExpr(x.Max)}

	case *ast.CallExpr:
		if n, ok := x.Fun.(*ast.Ident); ok && in.macro {
			switch n.Name {
			case "Quote":
				return in.quote(x)
			case "Literal":
				return in.literal(x)
			}
		}
		return &fgoeval.Call{Src: at(x), Fun: in.expr(x.Fun), Args: in.exprs(x.Args), Dots: x.Ellipsis.IsValid()}

	case *ast.CompositeLit:
		c := &fgoeval.Composite{Src: at(x), Type: in.optExpr(x.Type)}
		for _, e := range x.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				c.Elems = append(c.Elems, fgoeval.Elem{Key: in.expr(kv.Key), Value: in.expr(kv.Value)})
			} else {
				c.Elems = append(c.Elems, fgoeval.Elem{Value: in.expr(e)})
			}
		}
		return c

	case *ast.FuncLit:
		return &fgoeval.FuncLit{Src: at(x), Type: in.funcType(x.Type), Body: in.block(x.Body)}

	case *ast.ArrayType:
		t := &fgoeval.ArrayType{Src: at(x), Slice: x.Len == nil, Elem: in.expr(x.Elt)}
		if _, dots := x.Len.(*ast.Ellipsis); !dots {
			t.Len = in.optExpr(x.Len)
		}
		return t
	case *ast.MapType:
		return &fgoeval.MapType{Src: at(x), Key: in.expr(x.Key), Elem: in.expr(x.Value)}
	case *ast.FuncType:
		return in.funcType(x)
	case *ast.StructType:
		return &fgoeval.StructType{Src: at(x), Fields: in.params(x.Fields)}
	case *ast.InterfaceType:
		t := &fgoeval.InterfaceType{Src: at(x)}
		for _, m := range x.Methods.List {
			for _, n := range m.Names {
				t.Methods = append(t.Methods, fgoeval.Method{Name: n.Name, Type: in.funcType(m.Type.(*ast.FuncType))})
			}
			if len(m.Names) == 0 {
				t.Embeds = append(t.Embeds, in.expr(m.Type))
			}
		}
		return t

	case *ast.TypeAssertExpr:
		return &fgoeval.TypeAssert{Src: at(x), X: in.expr(x.X), Type: in.optExpr(x.Type)}
	case *ast.TryExpr:
		return bad(x, fgoeval.BadTry)
	case *ast.BadExpr:
		return bad(x, fgoeval.BadMacro)
	case *ast.EnumType:
		return bad(x, fgoeval.BadEnum)
	case *ast.ChanType:
		return bad(x, fgoeval.BadChan)
	}
	return bad(e, fgoeval.BadExpr)
}

var assignOps = map[token.Token]token.Token{
	token.ADD_ASSIGN:     token.ADD,
	token.SUB_ASSIGN:     token.SUB,
	token.MUL_ASSIGN:     token.MUL,
	token.QUO_ASSIGN:     token.QUO,
	token.REM_ASSIGN:     token.REM,
	token.AND_ASSIGN:     token.AND,
	token.OR_ASSIGN:      token.OR,
	token.XOR_ASSIGN:     token.XOR,
	token.SHL_ASSIGN:     token.SHL,
	token.SHR_ASSIGN:     token.SHR,
	token.AND_NOT_ASSIGN: token.AND_NOT,
}
