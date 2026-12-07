// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"internal/fgoeval"
	"reflect"
	"strings"
)

// This file parses the holes of string literals. See fgoeval/parts.go.

// A holeScope is what is in scope at a string literal.
type holeScope struct {
	locals  []string // declared in the function around it
	imports []*fileImport
}

// holeScope implements Interp's HoleScope.
func (ex *expander) holeScope(lit token.Pos) (locals []string, resolve func(ast.Expr)) {
	scope, ok := ex.holes[lit]
	if !ok {
		// The literal is from a macro.
		scope.imports = ex.fileImports[ex.fset.File(ex.file.FileStart)]
	}
	return scope.locals, func(x ast.Expr) { ex.resolve(x, scope.locals, scope.imports, false) }
}

// ParseExpr implements fgoeval.NodeHost.
func (h nodeHost) ParseExpr(lit *node, src string, at func(offset int) any) (*node, *fgoeval.Diag) {
	diag := func(err error, start int) *fgoeval.Diag {
		d := &fgoeval.Diag{Pos: at(0), Msg: "syntax error: " + err.Error()}
		if list, ok := err.(scanner.ErrorList); ok {
			d.Pos = at(min(max(list[0].Pos.Offset-start, 0), len(src)))
			d.Msg = "syntax error: " + strings.Replace(list[0].Msg, "'EOF'", "'}'", 1)
		}
		return d
	}
	if _, err := parser.ParseExprFrom(token.NewFileSet(), "", src, parser.SkipObjectResolution); err != nil {
		return nil, diag(err, 0)
	}

	// Parse it again in a function that declares the same names as the one
	// around the literal, so that the parser resolves the identifiers.
	var locals []string
	var resolve func(ast.Expr)
	if h.in.HoleScope != nil {
		locals, resolve = h.in.HoleScope(posOf(lit.Pos))
	}
	var prefix strings.Builder
	prefix.WriteString("package p; func _() { ")
	for _, name := range locals {
		prefix.WriteString("{ var " + name + " int; ")
	}
	prefix.WriteString("_ = ")
	start := prefix.Len()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", prefix.String()+src+"\n"+strings.Repeat("}", len(locals)+1), 0)
	if err != nil {
		return nil, diag(err, start)
	}
	body := f.Decls[0].(*ast.FuncDecl).Body
	for range locals {
		body = body.List[len(body.List)-1].(*ast.BlockStmt)
	}
	x := body.List[len(body.List)-1].(*ast.AssignStmt).Rhs[0]

	// Give it the positions of what it is in the literal.
	file := fset.File(x.Pos())
	posType := reflect.TypeFor[token.Pos]()
	ast.Inspect(x, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		v := reflect.ValueOf(n).Elem()
		for i := range v.NumField() {
			if f := v.Field(i); f.Type() == posType && f.Int() != 0 {
				offset := file.Offset(token.Pos(f.Int())) - start
				f.SetInt(int64(posOf(at(min(offset, len(src))))))
			}
		}
		return true
	})
	if resolve != nil {
		resolve(x)
	}
	return toNode(x), nil
}

// localNames returns the names that are in scope at the last node of path
// and not declared at package level. Each node of path is in the one before
// it, and the first is a package-level declaration or an expression.
func localNames(path []ast.Node) []string {
	seen := map[string]bool{"_": true}
	var names []string
	add := func(exprs ...ast.Expr) {
		for _, e := range exprs {
			if id, ok := e.(*ast.Ident); ok && id != nil && !seen[id.Name] {
				seen[id.Name] = true
				names = append(names, id.Name)
			}
		}
	}
	idents := func(ids []*ast.Ident) {
		for _, id := range ids {
			add(id)
		}
	}
	fields := func(lists ...*ast.FieldList) {
		for _, list := range lists {
			if list != nil {
				for _, f := range list.List {
					idents(f.Names)
				}
			}
		}
	}
	specs := func(list []ast.Spec, next ast.Node) {
		for _, s := range list {
			if ast.Node(s) == next {
				break
			}
			switch s := s.(type) {
			case *ast.ValueSpec:
				idents(s.Names)
			case *ast.TypeSpec:
				add(s.Name)
			}
		}
	}
	var stmts func(list []ast.Stmt, next ast.Node)
	stmts = func(list []ast.Stmt, next ast.Node) {
		for _, s := range list {
			if s == nil || ast.Node(s) == next {
				break
			}
			switch s := s.(type) {
			case *ast.AssignStmt:
				if s.Tok == token.DEFINE {
					add(s.Lhs...)
				}
			case *ast.DeclStmt:
				specs(s.Decl.(*ast.GenDecl).Specs, nil)
			case *ast.LabeledStmt:
				stmts([]ast.Stmt{s.Stmt}, nil)
			}
		}
	}
	for i, n := range path[:len(path)-1] {
		next := path[i+1]
		switch n := n.(type) {
		case *ast.FuncDecl:
			fields(n.Type.TypeParams)
			if next == n.Body {
				fields(n.Recv, n.Type.Params, n.Type.Results)
			}
		case *ast.FuncLit:
			if next == n.Body {
				fields(n.Type.Params, n.Type.Results)
			}
		case *ast.GenDecl:
			if i > 0 {
				specs(n.Specs, next)
			}
		case *ast.TypeSpec:
			if i > 1 {
				add(n.Name)
			}
			fields(n.TypeParams)
		case *ast.BlockStmt:
			stmts(n.List, next)
		case *ast.CaseClause:
			stmts(n.Body, next)
		case *ast.CommClause:
			if next != n.Comm {
				stmts([]ast.Stmt{n.Comm}, nil)
				stmts(n.Body, next)
			}
		case *ast.IfStmt:
			stmts([]ast.Stmt{n.Init}, next)
		case *ast.ForStmt:
			stmts([]ast.Stmt{n.Init}, next)
		case *ast.SwitchStmt:
			stmts([]ast.Stmt{n.Init}, next)
		case *ast.TypeSwitchStmt:
			stmts([]ast.Stmt{n.Init, n.Assign}, next)
			if n.Init == nil {
				stmts([]ast.Stmt{n.Assign}, next)
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE && next == n.Body {
				add(n.Key, n.Value)
			}
		case *ast.WithStmt:
			if next == n.Body {
				add(n.Name)
			}
		}
	}
	return names
}
