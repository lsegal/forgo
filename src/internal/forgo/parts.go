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
	"maps"
	"reflect"
	"slices"
	"strings"
)

// This file parses the holes of string literals. See fgoeval/parts.go.

// A holeScope is what is in scope at a string literal.
type holeScope struct {
	locals  map[string]bool // declared in the function around it
	imports []*fileImport
}

// findHoles records what is in scope at the string literals in d that can have
// holes.
func (ex *expander) findHoles(d ast.Node, imports []*fileImport) {
	w := ex.holeFinder(nil, imports)
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Body != nil {
			w.funcDecl(d, false)
		}
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch spec := spec.(type) {
			case *ast.ValueSpec:
				w.expr(spec.Type)
				w.exprs(spec.Values)
			case *ast.TypeSpec:
				w.push()
				w.tparams(spec.TypeParams)
				w.expr(spec.Type)
				w.pop()
			}
		}
	}
}

// holeFinder returns a walker for findHoles that starts where locals are in
// scope.
func (ex *expander) holeFinder(locals map[string]bool, imports []*fileImport) *names {
	w := &names{
		use:      func(*ast.Ident, *ast.SelectorExpr) bool { return false },
		field:    func(*ast.Ident) {},
		typeExpr: func(string) ast.Expr { return nil },
	}
	w.scopes = []map[string]bool{locals}
	w.lit = func(lit *ast.BasicLit) {
		if !fgoeval.HasHoles(lit.Value) {
			return
		}
		scope := holeScope{map[string]bool{}, imports}
		for _, s := range w.scopes {
			maps.Copy(scope.locals, s)
		}
		ex.holes[lit.Pos()] = scope
	}
	return w
}

// holeScope implements Interp's HoleScope.
func (ex *expander) holeScope(lit token.Pos) (locals []string, resolve func(ast.Expr)) {
	scope, ok := ex.holes[lit]
	if !ok {
		// The literal is from a macro.
		scope.imports = ex.fileImports[ex.fset.File(ex.file.FileStart)]
	}
	return slices.Sorted(maps.Keys(scope.locals)), func(x ast.Expr) {
		ex.resolveIn(x, scope.imports, false, true)
		ex.holeFinder(scope.locals, scope.imports).expr(x) // in literals in the hole
	}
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
	var locals []string
	var resolve func(ast.Expr)
	if h.in.HoleScope != nil {
		locals, resolve = h.in.HoleScope(posOf(lit.Pos))
	}
	if _, err := parser.ParseExprFrom(token.NewFileSet(), "", src, parser.SkipObjectResolution); err != nil {
		h.incompleteHole(lit, src, locals, at)
		return nil, diag(err, 0)
	}
	x, start, err := parseHole(src, locals)
	if err != nil {
		return nil, diag(err, start)
	}
	h.placeHole(lit, x, src, at)
	if resolve != nil {
		resolve(x)
	}
	return toNode(x), nil
}

// OpenHole implements fgoeval.NodeHost.
func (h nodeHost) OpenHole(lit *node, src string, at func(offset int) any) {
	var locals []string
	if h.in.HoleScope != nil {
		locals, _ = h.in.HoleScope(posOf(lit.Pos))
	}
	h.incompleteHole(lit, src, locals, at)
}

// incompleteHole calls h.in.Hole, if it is set, with the expression that src
// starts with, as completion needs what there is.
func (h nodeHost) incompleteHole(lit *node, src string, locals []string, at func(offset int) any) {
	if h.in.Hole == nil {
		return
	}
	if x, _, _ := parseHole(src, locals); x != nil {
		h.placeHole(lit, x, src, at)
	}
}

// parseHole parses src in a function that declares locals, the names that the
// function around the literal declares, so that the parser resolves the
// identifiers. Positions in the result are offsets in src plus 1. If there is
// an error, which is at an offset from start, it may still return an
// expression.
func parseHole(src string, locals []string) (x ast.Expr, start int, err error) {
	var prefix strings.Builder
	prefix.WriteString("package p; func _() { ")
	for _, name := range locals {
		prefix.WriteString("{ var " + name + " int; ")
	}
	prefix.WriteString("_ = ")
	start = prefix.Len()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", prefix.String()+src+"\n"+strings.Repeat("}", len(locals)+1), 0)
	file := fset.File(f.Package)
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.AssignStmt); ok && x == nil && len(s.Rhs) > 0 && file.Offset(s.TokPos) == start-len("= ") {
			x = s.Rhs[0]
		}
		return x == nil
	})
	if x != nil {
		movePositions(x, func(pos token.Pos) token.Pos {
			return token.Pos(min(file.Offset(pos)-start, len(src)) + 1)
		})
	}
	return x, start, err
}

// placeHole gives x, which parseHole returned for src in lit, the positions of
// what it is in the literal, and calls h.in.Hole.
func (h nodeHost) placeHole(lit *node, x ast.Expr, src string, at func(offset int) any) {
	if bad, ok := x.(*ast.BadExpr); ok {
		bad.From, bad.To = 1, token.Pos(len(src)+1)
	}
	place := func(pos token.Pos) token.Pos { return posOf(at(int(pos) - 1)) }
	ends := map[*ast.Ident]token.Pos{}
	if h.in.Hole != nil {
		ast.Inspect(x, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && int(id.End())-1 <= len(src) { // it can be missing
				if end := place(id.End()); end != place(id.Pos())+token.Pos(len(id.Name)) {
					ends[id] = end
				}
			}
			return true
		})
	}
	movePositions(x, place)
	if h.in.Hole != nil && !lit.Template {
		if lit, ok := lit.Src.(*ast.BasicLit); ok {
			h.in.Hole(lit, x, ends)
		}
	}
}

// movePositions replaces the valid positions in n by what move returns.
func movePositions(n ast.Node, move func(token.Pos) token.Pos) {
	posType := reflect.TypeFor[token.Pos]()
	ast.Inspect(n, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		v := reflect.ValueOf(n).Elem()
		for i := range v.NumField() {
			if f := v.Field(i); f.Type() == posType && f.Int() != 0 {
				f.SetInt(int64(move(token.Pos(f.Int()))))
			}
		}
		return true
	})
}
