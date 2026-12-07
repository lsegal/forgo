// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"
)

// The same cases are in cmd/compile/internal/forgo.
var partsTests = []struct{ lit, want string }{
	{"``", `p("")`},
	{`"a"`, `p("a")`},
	{"`${x}`", `p("", x, "")`},
	{"(`a${x}b${y.z}`)", `p("a", x, "b", y.z, "")`},
	{"`${x}${y}`", `p("", x, "", y, "")`},
	{"`$${x}`", `p("${x}")`},
	{"`$$${x}`", `p("$", x, "")`},
	{"`$$$${x}`", `p("$${x}")`},
	{"`$ $$ $1 {x} $x }${x}$`", `p("$ $$ $1 {x} $x }", x, "$")`},
	{"`${f(\"}\", '}', T{})}`", `p("", f("}", '}', T{}), "")`},
	{"`${/* } */ x}`", `p("", x, "")`},
	{"`${\n\tx // }\n}`", `p("", x, "")`},
	{`"\t${m[\"a\\n\"]}\n"`, `p("\t", m["a\n"], "\n")`},
	{"\"${`a`}\"", "p(\"\", `a`, \"\")"},
	{"`${g(x)?}`", `p("", g(x)?, "")`},
	{"`${func() {}} }`", `p("", func() {}, " }")`},
	{"`${-x * (y + 1)}`", `p("", -x * (y + 1), "")`},
}

// Positions are in the macro call.
var partsErrorTests = []struct{ lit, want string }{
	{"`a ${}`", "1:8"},
	{"`a ${x y}`", "1:10"},
	{"`a ${x, y}`", "1:9"},
	{"`a\n ${x`", "2:2"},
	{"`a\n ${x +}`", "2:7"},
	{"`${\"x}`", "1:6"},
	{"`${/* x}`", "1:6"},
	{"\"\\x41\\n\\u00e9${x y}\"", "1:20"},
	{"`${x y} ${z} ${}`", "1:8 1:18"},
	{"`${x)}`", "1:7"},
}

const partsMacro = `func m(x Node) Node { return ast.Call(ast.CallerIdent("p"), x.Parts()...) }`

func TestParts(t *testing.T) {
	for _, test := range partsTests {
		got, err := expandAll(t, "//fgo:macro\n"+partsMacro+"\nvar _ = m("+test.lit+")")
		want := "var _ = " + test.want
		if err != nil {
			t.Errorf("%s: %v", test.lit, err)
		} else if strings.ReplaceAll(got, " ", "") != strings.ReplaceAll(want, " ", "") {
			t.Errorf("%s: got %s, want %s", test.lit, got, want)
		}
	}
}

func TestPartsErrors(t *testing.T) {
	for _, test := range partsErrorTests {
		_, err := expandAll(t, "//fgo:macro\n"+partsMacro+"\nvar _ = m("+test.lit+")")
		var errs MacroErrors
		if !errors.As(err, &errs) {
			t.Errorf("%s: got error %v, want MacroErrors", test.lit, err)
			continue
		}
		var got []string
		for _, e := range errs {
			pos := e.Fset.Position(e.Pos)
			line, col := pos.Line-3, pos.Column
			if line == 1 {
				col -= len("var _ = ")
			}
			got = append(got, fmt.Sprintf("%d:%d", line, col))
			if !strings.HasPrefix(e.Msg, "syntax error: ") {
				t.Errorf("%s: got message %q", test.lit, e.Msg)
			}
		}
		if got := strings.Join(got, " "); got != test.want {
			t.Errorf("%s: got errors at %s, want %s (%v)", test.lit, got, test.want, err)
		}
	}
}

// TestPartsPositions checks that everything in a hole has the position that it
// has when the same expression is an ordinary argument in the same place.
func TestPartsPositions(t *testing.T) {
	const expr = `f(a.b[1:2], func(x, y int) (T, error) {
	if x := <-c; x > 1 { return T{k: "v"}, nil }
	return *p, g(q...)?
}, []map[string]chan<- int{}, v.(interface{ M() }))`
	src := func(open, close string) string {
		return "package p\n//fgo:macro\nfunc m(x Node) Node { v := x.Parts(); return v[1] }\n" +
			"//fgo:macro\nfunc n(x Node) Node { return x }\nvar _ = " + open + expr + close
	}
	positions := func(src string) []string {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		if err := ExpandMacros(fset, []*ast.File{f}); err != nil {
			t.Fatal(err)
		}
		var out []string
		ast.Inspect(f.Decls[0].(*ast.GenDecl).Specs[0].(*ast.ValueSpec).Values[0], func(n ast.Node) bool {
			if n == nil {
				return false
			}
			out = append(out, fmt.Sprintf("%T", n))
			v := reflect.ValueOf(n).Elem()
			for i := range v.NumField() {
				if pos, ok := v.Field(i).Interface().(token.Pos); ok {
					out = append(out, v.Type().Field(i).Name+" "+fset.Position(pos).String())
				}
			}
			return true
		})
		return out
	}
	got, want := positions(src("m(`${", "}`)")), positions(src("n(   ", "  )"))
	if len(got) != len(want) {
		t.Fatalf("got %d positions, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("got %s, want %s", got[i], want[i])
		}
	}
}

func TestLocalNames(t *testing.T) {
	const src = `package p

var global int

func (r R) F(a int) (b int) {
	before := 1
	var v1, v2 = 1, 2
	{ inner := 1 }
	if i := 1; i > 0 {
		for k, v := range m {
			switch s := 1; t := x.(type) {
			case int:
				select {
				case c := <-ch:
					func(p int) {
						with w := open() {
							type T struct{}
							for n := 0; ; {
								later := "${here}"
							}
							after := 1
						}
					}(1)
				}
			}
		}
	}
}
`
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var path []ast.Node
	var got []string
	ast.Inspect(f.Decls[1], func(n ast.Node) bool {
		if n == nil {
			path = path[:len(path)-1]
			return false
		}
		path = append(path, n)
		if lit, ok := n.(*ast.BasicLit); ok && lit.Value == `"${here}"` {
			got = localNames(path)
		}
		return true
	})
	const want = "r a b before v1 v2 i k v s t c p w T n"
	if got := strings.Join(got, " "); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
