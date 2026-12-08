// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package macrotypes

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"internal/testenv"
	"strings"
	"testing"
)

const partsMacros = `package p

import "comptime/ast"

//fgo:macro
func list(text ast.Node) ast.Node {
	return ast.Call(Quote(func() { values }), text.Parts()...)
}

//fgo:macro
func twice(text ast.Node) ast.Node {
	return Quote(func() { values(list(Splice(text)), list(Splice(text))) })
}

//fgo:macro
func text(text ast.Node) ast.Node { return text.Parts()[0] }

//fgo:macro typed
func typed(text ast.Node) ast.Node {
	parts := text.Parts()
	if parts[1].Type().Kind() != "int" {
		parts[1].Error("want an int")
	}
	return ast.Call(Quote(func() { values }), parts...)
}

//fgo:macro
func whole(text ast.Node) ast.Node { return text }

func values(args ...any) int { return len(args) }
`

// Identifiers in holes have the positions and objects that they have anywhere
// else, however often the literal is taken apart.
func TestHoleObjects(t *testing.T) {
	testenv.MustHaveGoBuild(t) // for the importer
	for _, test := range []struct {
		expr string
		want string // the source of each v and s in a hole
	}{
		{"list(`a ${v} b ${s.f + v}`)", "v s v"},
		{"list(`a\n\n${\nv}`)", "v"},
		{`list("\t\xc3\xa9${v} ${m[\"a\"] + v}")`, "v v"},
		{`list("${\x76 + v\x2bv} ${v}")`, `\x76 v v v`},
		{"twice(`${v} ${s.f}`)", "v s"},
		{"list(`${list(\"${v}\") + v}`)", "v v"},
		{`list("${list(\"\\t${v}\")}")`, "v"},
		{"list(`${func(x int) int { return x + v }(1)}`)", "v"},
		{"typed(`a ${v} ${list(\"${s.f}\")}`)", "v s"},
		{"list(`$${v} $v {v}`)", ""},
		// Not part of the expansion.
		{"text(`a ${v}`)", "v"},
		// Incomplete.
		{"list(`a ${s.} ${v}`)", "s v"},
		{"list(`a ${v +}`)", "v"},
		// Not closed.
		{"list(`a ${s.`)", "s"},
		{"list(`a ${v} ${v + s.\nit's ${v}`)", "v v s"},
		{"list(`a ${v b\n{v`)", "v"},
		{`list("\t${s.\n v")`, "s"},
		{`list("\t${\x76")`, `\x76`},
		// Nothing takes these apart.
		{"whole(`a ${v}`)", ""},
		{"values(`a ${v}`)", ""},
	} {
		src := "package p\nfunc F(v int, s struct{ f int }, m map[string]int) { _ = " + test.expr + " }\n"
		c := checkFiles(t, token.NewFileSet(), importer.Default(), src, partsMacros)
		scope := c.info.Scopes[c.files[0].Decls[0].(*ast.FuncDecl).Type]
		var got []string
		holes := 0
		var visit func(n ast.Node) bool
		visit = func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				holes++
				for _, h := range n.Holes {
					ast.Inspect(h, visit)
				}
				holes--
				return false
			case *ast.Ident:
				if holes == 0 || n.Name != "v" && n.Name != "s" {
					break
				}
				pos := c.fset.Position(n.Pos())
				if obj := c.info.Uses[n]; obj == nil || obj != scope.Lookup(n.Name) {
					t.Errorf("%s: %s at %s has object %v", test.expr, n.Name, pos, obj)
				}
				if c.info.TypeOf(n) == nil {
					t.Errorf("%s: %s at %s has no type", test.expr, n.Name, pos)
				}
				end, ok := c.m.Ends[n]
				if !ok {
					end = n.End()
				}
				got = append(got, src[pos.Offset:c.fset.Position(end).Offset])
			}
			return true
		}
		ast.Inspect(c.files[0], visit)
		if got := strings.Join(got, " "); got != test.want {
			t.Errorf("%s: got %q, want %q", test.expr, got, test.want)
		}
	}
}

// Files without holes are the source itself, and expanding the files with
// holes again makes no difference.
func TestHoleFiles(t *testing.T) {
	testenv.MustHaveGoBuild(t) // for the importer
	fset := token.NewFileSet()
	var files []*ast.File
	for _, src := range []string{
		"package p\nvar a, b = 1, list(`${a}`)\n",
		"package p\nvar c, d = whole(`c`), 1\nvar e = `${c}`\n",
		partsMacros,
	} {
		f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	conf := &types.Config{Importer: importer.Default()}
	p := Expand(conf, "p", fset, files, true)
	if p.Source[0] == files[0] || p.Source[1] != files[1] || p.Source[2] != files[2] {
		t.Error("only the first file should be a copy")
	}
	again := Expand(conf, "p", fset, p.Source, true)
	if plain := Expand(conf, "p", fset, files, false); plain.Source[0] != files[0] || len(plain.x.Holes) > 0 {
		t.Error("got holes that were not asked for")
	}
	for _, p := range []*Package{p, again} {
		holes := 0
		for n := range ast.Preorder(p.Source[0]) {
			if lit, ok := n.(*ast.BasicLit); ok {
				holes += len(lit.Holes)
			}
		}
		if holes != 1 || len(p.x.Calls) != 2 {
			t.Errorf("got %d holes and %d calls, want 1 and 2", holes, len(p.x.Calls))
		}
	}
}
