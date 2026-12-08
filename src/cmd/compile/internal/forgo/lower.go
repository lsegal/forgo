// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"cmd/compile/internal/syntax"
	"go/constant"
	"go/token"
	"internal/fgoeval"
)

// This file translates syntax trees to the ones fgoeval evaluates.
// internal/forgo/lower.go does the same for go/ast's; keep them in step.

func at(n syntax.Node) fgoeval.Src { return fgoeval.Src{Node: n} }

func bad(n syntax.Node, what string) *fgoeval.Bad {
	return &fgoeval.Bad{Src: at(n), What: what}
}

func (in *Interp) lowerFunc(fd *syntax.FuncDecl) *fgoeval.Func {
	fn := &fgoeval.Func{
		Src:     at(fd),
		Name:    fd.Name.Value,
		TParams: in.params(fd.TParamList),
		Type:    in.funcType(fd.Type),
	}
	if fd.Recv != nil {
		fn.Recv = &in.params([]*syntax.Field{fd.Recv})[0]
	}
	if fd.Body != nil {
		fn.Body = in.block(fd.Body)
	}
	return fn
}

func (in *Interp) lowerType(d *syntax.TypeDecl) *fgoeval.TypeDecl {
	return &fgoeval.TypeDecl{
		Src:     at(d),
		Name:    d.Name.Value,
		TParams: in.params(d.TParamList),
		Alias:   d.Alias,
		Type:    in.expr(d.Type),
	}
}

func (in *Interp) params(list []*syntax.Field) []fgoeval.Param {
	var out []fgoeval.Param
	for _, f := range list {
		p := fgoeval.Param{}
		if f.Name != nil {
			p.Name = f.Name.Value
		}
		t := f.Type
		if d, ok := t.(*syntax.DotsType); ok {
			t = d.Elem
		}
		p.Type = in.expr(t)
		out = append(out, p)
	}
	return out
}

func (in *Interp) funcType(t *syntax.FuncType) *fgoeval.FuncType {
	ft := &fgoeval.FuncType{Src: at(t), Params: in.params(t.ParamList), Results: in.params(t.ResultList)}
	if n := len(t.ParamList); n > 0 {
		_, ft.Variadic = t.ParamList[n-1].Type.(*syntax.DotsType)
	}
	return ft
}

// ---------------------------------------------------------------------------
// Statements

func (in *Interp) block(b *syntax.BlockStmt) *fgoeval.Block {
	return in.stmts(b, b.List)
}

// stmts returns list, the statements of n, as a block.
func (in *Interp) stmts(n syntax.Node, list []syntax.Stmt) *fgoeval.Block {
	out := &fgoeval.Block{Src: at(n)}
	for _, s := range list {
		switch s := s.(type) {
		case *syntax.EmptyStmt:
		case *syntax.DeclStmt:
			out.List = append(out.List, in.localDecls(s.DeclList)...)
		default:
			out.List = append(out.List, in.stmt(s))
		}
	}
	return out
}

// localDecls translates the declarations of one statement.
func (in *Interp) localDecls(list []syntax.Decl) []fgoeval.Stmt {
	var out []fgoeval.Stmt
	var last *fgoeval.Const // with its own type and values
	for i, d := range list {
		switch d := d.(type) {
		case *syntax.VarDecl:
			out = append(out, &fgoeval.Var{Src: at(d), Names: names(d.NameList), Type: in.optExpr(d.Type), Values: in.exprs(d.Values)})
		case *syntax.ConstDecl:
			c := &fgoeval.Const{Src: at(d), Names: names(d.NameList), Type: in.optExpr(d.Type), Values: in.exprs(d.Values), Iota: i}
			if c.Type != nil || c.Values != nil {
				last = c
			} else if last != nil {
				c.Type, c.Values = last.Type, last.Values
			}
			out = append(out, c)
		case *syntax.TypeDecl:
			out = append(out, in.lowerType(d))
		default:
			out = append(out, bad(d, fgoeval.BadDecl))
		}
	}
	return out
}

func names(list []*syntax.Name) []string {
	var out []string
	for _, n := range list {
		out = append(out, n.Value)
	}
	return out
}

// optStmt is stmt, or nil for nil.
func (in *Interp) optStmt(s syntax.Stmt) fgoeval.Stmt {
	if s == nil {
		return nil
	}
	return in.stmt(s)
}

func (in *Interp) stmt(s syntax.Stmt) fgoeval.Stmt {
	switch x := s.(type) {
	case *syntax.EmptyStmt:
		return &fgoeval.Block{Src: at(x)}
	case *syntax.BlockStmt:
		return in.block(x)
	case *syntax.ExprStmt:
		return &fgoeval.ExprStmt{Src: at(x), X: in.expr(x.X)}

	case *syntax.AssignStmt:
		a := &fgoeval.Assign{Src: at(x), Op: token.ASSIGN, Lhs: in.exprs(x.Lhs), Rhs: in.exprs(x.Rhs)}
		switch {
		case x.Op == syntax.Def:
			a.Op = token.DEFINE
		case x.Op != 0:
			a.Op = operators[x.Op]
			if x.Rhs == nil { // x++, x--
				a.Rhs = []fgoeval.Expr{&fgoeval.Lit{Src: at(x), Val: constant.MakeInt64(1)}}
			}
		}
		return a

	case *syntax.ReturnStmt:
		return &fgoeval.Return{Src: at(x), Results: in.exprs(x.Results)}

	case *syntax.IfStmt:
		out := &fgoeval.If{Src: at(x), Cond: in.expr(x.Cond), Then: in.block(x.Then), Else: in.optStmt(x.Else)}
		if x.Init != nil {
			out.Init = in.stmt(x.Init)
		}
		return out
	case *syntax.PostfixIfStmt:
		then := &fgoeval.Block{Src: at(x), List: []fgoeval.Stmt{in.stmt(x.Stmt)}}
		return &fgoeval.If{Src: at(x), Cond: in.expr(x.Cond), Then: then}

	case *syntax.ForStmt:
		if r, ok := x.Init.(*syntax.RangeClause); ok {
			out := &fgoeval.Range{Src: at(x), Def: r.Def, X: in.expr(r.X), Body: in.block(x.Body)}
			lhs := in.exprs(r.Lhs)
			if len(lhs) > 0 {
				out.Key = lhs[0]
			}
			if len(lhs) > 1 {
				out.Value = lhs[1]
			}
			return out
		}
		out := &fgoeval.For{Src: at(x), Cond: in.optExpr(x.Cond), Body: in.block(x.Body)}
		if x.Init != nil {
			out.Init = in.stmt(x.Init)
		}
		if x.Post != nil {
			out.Post = in.stmt(x.Post)
		}
		return out

	case *syntax.BranchStmt:
		b := &fgoeval.Branch{Src: at(x)}
		switch x.Tok {
		case syntax.Break:
			b.Tok = token.BREAK
		case syntax.Continue:
			b.Tok = token.CONTINUE
		case syntax.Fallthrough:
			b.Tok = token.FALLTHROUGH
		default:
			return bad(x, fgoeval.BadGoto)
		}
		if x.Label != nil {
			b.Label = x.Label.Value
		}
		return b

	case *syntax.LabeledStmt:
		return fgoeval.Labeled(x.Label.Value, in.stmt(x.Stmt))

	case *syntax.SwitchStmt:
		var init fgoeval.Stmt
		if x.Init != nil {
			init = in.stmt(x.Init)
		}
		guard, ok := x.Tag.(*syntax.TypeSwitchGuard)
		if !ok {
			return &fgoeval.Switch{Src: at(x), Init: init, Tag: in.optExpr(x.Tag), Clauses: in.clauses(x.Body)}
		}
		out := &fgoeval.TypeSwitch{Src: at(x), Init: init, X: in.expr(guard.X), Clauses: in.clauses(x.Body)}
		if guard.Lhs != nil {
			out.Name = guard.Lhs.Value
		}
		return out

	case *syntax.SelectStmt:
		return bad(x, fgoeval.BadSelect)
	case *syntax.SendStmt:
		return bad(x, fgoeval.BadChan)
	case *syntax.ThrowStmt:
		return bad(x, fgoeval.BadThrow)
	case *syntax.WithStmt:
		return bad(x, fgoeval.BadWith)
	case *syntax.CallStmt:
		if x.Tok == syntax.Go {
			return bad(x, fgoeval.BadGo)
		}
		return bad(x, fgoeval.BadDefer)
	}
	return bad(s, fgoeval.BadStmt)
}

func (in *Interp) clauses(list []*syntax.CaseClause) []*fgoeval.Clause {
	var out []*fgoeval.Clause
	for _, c := range list {
		out = append(out, &fgoeval.Clause{Default: c.Cases == nil, Cases: in.exprs(c.Cases), Body: in.stmts(c, c.Body)})
	}
	return out
}

// ---------------------------------------------------------------------------
// Expressions

// exprs translates e, which may be a list or nil.
func (in *Interp) exprs(e syntax.Expr) []fgoeval.Expr {
	if e == nil {
		return nil
	}
	var out []fgoeval.Expr
	for _, e := range syntax.UnpackListExpr(e) {
		out = append(out, in.expr(e))
	}
	return out
}

func (in *Interp) optExpr(e syntax.Expr) fgoeval.Expr {
	if e == nil {
		return nil
	}
	return in.expr(e)
}

func (in *Interp) expr(e syntax.Expr) fgoeval.Expr {
	switch x := e.(type) {
	case *syntax.ParenExpr:
		return in.expr(x.X)
	case *syntax.Name:
		return &fgoeval.Name{Src: at(x), Name: x.Value}

	case *syntax.BasicLit:
		v := constant.MakeFromLiteral(x.Value, literals[x.Kind], 0)
		if v.Kind() == constant.Unknown {
			return bad(x, "invalid literals")
		}
		return &fgoeval.Lit{Src: at(x), Val: v, Rune: x.Kind == syntax.RuneLit}

	case *syntax.Operation:
		op := operators[x.Op]
		if x.Op == syntax.Recv || op == token.ILLEGAL {
			return bad(x, fgoeval.BadChan)
		}
		if x.Y == nil {
			return &fgoeval.Unary{Src: at(x), Op: op, X: in.expr(x.X)}
		}
		return &fgoeval.Binary{Src: at(x), Op: op, X: in.expr(x.X), Y: in.expr(x.Y)}

	case *syntax.SelectorExpr:
		return &fgoeval.Selector{Src: at(x), X: in.expr(x.X), Sel: fgoeval.Unqualified(x.Sel.Value)}
	case *syntax.IndexExpr:
		return &fgoeval.Index{Src: at(x), X: in.expr(x.X), Args: in.exprs(x.Index)}
	case *syntax.SliceExpr:
		return &fgoeval.SliceExpr{Src: at(x), X: in.expr(x.X),
			Lo: in.optExpr(x.Index[0]), Hi: in.optExpr(x.Index[1]), Full: in.optExpr(x.Index[2])}

	case *syntax.CallExpr:
		if n, ok := x.Fun.(*syntax.Name); ok && in.macro {
			switch n.Value {
			case "Quote":
				return in.quote(x)
			case "Literal":
				return in.literal(x)
			}
		}
		c := &fgoeval.Call{Src: at(x), Fun: in.expr(x.Fun), Dots: x.HasDots}
		for _, a := range x.ArgList {
			c.Args = append(c.Args, in.expr(a))
		}
		return c

	case *syntax.CompositeLit:
		c := &fgoeval.Composite{Src: at(x), Type: in.optExpr(x.Type)}
		for _, e := range x.ElemList {
			if kv, ok := e.(*syntax.KeyValueExpr); ok {
				c.Elems = append(c.Elems, fgoeval.Elem{Key: in.expr(kv.Key), Value: in.expr(kv.Value)})
			} else {
				c.Elems = append(c.Elems, fgoeval.Elem{Value: in.expr(e)})
			}
		}
		return c

	case *syntax.FuncLit:
		return &fgoeval.FuncLit{Src: at(x), Type: in.funcType(x.Type), Body: in.block(x.Body)}

	case *syntax.ArrayType:
		return &fgoeval.ArrayType{Src: at(x), Len: in.optExpr(x.Len), Elem: in.expr(x.Elem)}
	case *syntax.SliceType:
		return &fgoeval.ArrayType{Src: at(x), Slice: true, Elem: in.expr(x.Elem)}
	case *syntax.MapType:
		return &fgoeval.MapType{Src: at(x), Key: in.expr(x.Key), Elem: in.expr(x.Value)}
	case *syntax.FuncType:
		return in.funcType(x)
	case *syntax.StructType:
		return &fgoeval.StructType{Src: at(x), Fields: in.params(x.FieldList)}
	case *syntax.InterfaceType:
		t := &fgoeval.InterfaceType{Src: at(x)}
		for _, m := range x.MethodList {
			if m.Name != nil {
				t.Methods = append(t.Methods, fgoeval.Method{Name: m.Name.Value, Type: in.funcType(m.Type.(*syntax.FuncType))})
			} else {
				t.Embeds = append(t.Embeds, in.expr(m.Type))
			}
		}
		return t

	case *syntax.AssertExpr:
		return &fgoeval.TypeAssert{Src: at(x), X: in.expr(x.X), Type: in.expr(x.Type)}
	case *syntax.TryExpr:
		return bad(x, fgoeval.BadTry)
	case *syntax.BadExpr:
		return bad(x, fgoeval.BadMacro)
	case *syntax.EnumType:
		return bad(x, fgoeval.BadEnum)
	case *syntax.ChanType:
		return bad(x, fgoeval.BadChan)
	}
	return bad(e, fgoeval.BadExpr)
}

var literals = map[syntax.LitKind]token.Token{
	syntax.IntLit:    token.INT,
	syntax.FloatLit:  token.FLOAT,
	syntax.ImagLit:   token.IMAG,
	syntax.RuneLit:   token.CHAR,
	syntax.StringLit: token.STRING,
}

var operators = map[syntax.Operator]token.Token{
	syntax.Not:    token.NOT,
	syntax.Tilde:  token.TILDE,
	syntax.OrOr:   token.LOR,
	syntax.AndAnd: token.LAND,
	syntax.Eql:    token.EQL,
	syntax.Neq:    token.NEQ,
	syntax.Lss:    token.LSS,
	syntax.Leq:    token.LEQ,
	syntax.Gtr:    token.GTR,
	syntax.Geq:    token.GEQ,
	syntax.Add:    token.ADD,
	syntax.Sub:    token.SUB,
	syntax.Or:     token.OR,
	syntax.Xor:    token.XOR,
	syntax.Mul:    token.MUL,
	syntax.Div:    token.QUO,
	syntax.Rem:    token.REM,
	syntax.And:    token.AND,
	syntax.AndNot: token.AND_NOT,
	syntax.Shl:    token.SHL,
	syntax.Shr:    token.SHR,
}
