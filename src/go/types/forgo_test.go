// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package types_test

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"internal/testenv"
	"slices"
	"strings"
	"testing"

	. "go/types"
	"testing"
)

// TestForgoComptime checks that go/types folds //fgo:comptime calls in
// const declarations, as the compiler does.
func TestForgoComptime(t *testing.T) {
	const src = `package p

//fgo:comptime
func xorshift(s uint64) uint64 {
	s ^= s << 13
	s ^= s >> 7
	s ^= s << 17
	return s
}

//fgo:comptime
func words(n int) []string {
	var out []string
	s := uint64(5)
	for i := range n {
		s = xorshift(s)
		out = append(out, "w"+string(rune('a'+s%26))+string(rune('0'+i/2)))
	}
	return out
}

//fgo:comptime
func label(xs []string) string { return xs[1][:2] }

type Point struct{ X, Y int }

//fgo:comptime
func origin() Point { return Point{X: 3 / 2, Y: -1} }

const (
	ws    = words(3)
	n     = len(ws)
	first = ws[0]
	lbl   = label(words(2))
	two   = xorshift(xorshift(5))
	ox    = origin().X
	o     = origin()
	oy    = o.Y
)

var arr [n]int
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var conf Config
	info := &Info{Defs: map[*ast.Ident]Object{}}
	pkg, err := conf.Check("p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"first": `"wf0"`,
		"lbl":   `"wd"`,
		"two":   "5764964994168997191",
		"ox":    "1",
		"oy":    "-1",
	}
	for name, w := range want {
		c, ok := pkg.Scope().Lookup(name).(*Const)
		if !ok {
			t.Fatalf("%s is not a constant", name)
		}
		if got := c.Val().ExactString(); got != w {
			t.Errorf("%s = %s, want %s", name, got, w)
		}
	}
	if c := pkg.Scope().Lookup("ws").(*Const); c.Val().Kind() != constant.Composite || len(constant.CompositeElems(c.Val())) != 3 {
		t.Errorf("ws = %v, want a 3-element composite", c.Val())
	}
}

// TestForgoEnumInfo checks what go/types records for enum code, which
// go/types-based tools rely on: a variant selector's Sel uses a function
// (the constructor) or a variable (a unit variant) that is shared by
// every use and positioned at the variant's declaration, a constructor
// call has the enum type, and a type switch case has the type of the
// switch variable in that case.
func TestForgoEnumInfo(t *testing.T) {
	const src = `
package p

type Shape enum {
	Circle(radius float64)
	Empty
}

type Option[T any] enum { Some(T); None }

func f(s Shape) {
	c := Shape.Circle(1)
	e := Shape.Empty
	o := Option.Some("x")
	_, _, _ = c, e, o
	switch v := s.(type) {
	case Shape.Circle:
		_ = v.radius
	case Shape.Empty:
		_ = v
	}
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &Info{
		Types: make(map[ast.Expr]TypeAndValue),
		Defs:  make(map[*ast.Ident]Object),
		Uses:  make(map[*ast.Ident]Object),
	}
	if _, err := (&Config{}).Check("p", fset, []*ast.File{f}, info); err != nil {
		t.Fatal(err)
	}

	uses := make(map[string][]Object) // variant name -> objects used
	for id, obj := range info.Uses {
		switch id.Name {
		case "Circle", "Empty", "Some":
			uses[id.Name] = append(uses[id.Name], obj)
		}
	}
	for _, name := range []string{"Circle", "Empty", "Some"} {
		objs := uses[name]
		if len(objs) == 0 {
			t.Errorf("no use of %s recorded", name)
			continue
		}
		for _, obj := range objs[1:] {
			if obj != objs[0] {
				t.Errorf("uses of %s record different objects %v and %v", name, objs[0], obj)
			}
		}
		if line := fset.Position(objs[0].Pos()).Line; line != map[string]int{"Circle": 5, "Empty": 6, "Some": 9}[name] {
			t.Errorf("%s is declared at line %d", name, line)
		}
	}
	if fn, ok := uses["Circle"][0].(*Func); !ok || fn.Type().String() != "func(radius float64) p.Shape" {
		t.Errorf("Circle uses %v, want the constructor func(radius float64) p.Shape", uses["Circle"][0])
	}
	if v, ok := uses["Empty"][0].(*Var); !ok || v.Type().String() != "p.Shape" {
		t.Errorf("Empty uses %v, want a variable of type p.Shape", uses["Empty"][0])
	}
	if fn, ok := uses["Some"][0].(*Func); !ok || fn.Type().(*Signature).TypeParams().Len() != 1 {
		t.Errorf("Some uses %v, want a generic constructor", uses["Some"][0])
	}

	want := map[string]string{
		`Shape.Circle(1)`:   "p.Shape",
		`Shape.Empty`:       "p.Shape",
		`Option.Some("x")`:  "p.Option[string]",
		`v.radius`:          "float64",
		`Shape.Circle`:      "func(radius float64) p.Shape",
		`case Shape.Circle`: "struct{radius float64}",
		`case Shape.Empty`:  "p.Shape",
	}
	got := make(map[string]string)
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CaseClause:
			for _, e := range n.List {
				tv := info.Types[e]
				if !tv.IsType() {
					t.Errorf("case %s is not recorded as a type", ExprString(e))
				}
				got["case "+ExprString(e)] = tv.Type.String()
			}
			return true
		case ast.Expr:
			if tv, ok := info.Types[n]; ok {
				if _, seen := got[ExprString(n)]; !seen {
					got[ExprString(n)] = tv.Type.String()
				}
			}
		}
		return true
	})
	for expr, typ := range want {
		if got[expr] != typ {
			t.Errorf("type of %s = %q, want %q", expr, got[expr], typ)
		}
	}
}

// TestForgoComptimeMethods checks that comptime methods, including generic
// ones, fold in const initializers.
func TestForgoComptimeMethods(t *testing.T) {
	const src = `
package p

type stack[T any] struct{ items []T }

//fgo:comptime
func (s *stack[T]) push(x T) *stack[T] { s.items = append(s.items, x); return s }

//fgo:comptime
func (s *stack[T]) reduce(f func(a, b T) T) T {
	r := s.items[0]
	for _, x := range s.items[1:] {
		r = f(r, x)
	}
	return r
}

//fgo:comptime
func sum[T int | string](xs ...T) T {
	s := &stack[T]{}
	for _, x := range xs {
		s.push(x)
	}
	return s.reduce(func(a, b T) T { return a + b })
}

//fgo:comptime
func start() *stack[int] { return new(stack[int]) }

const (
	six   = sum(1, 2, 3)
	abc   = sum[string]("a", "b", "c")
	items = start().push(4).push(5).items
	two   = len(items)
)

var a [six]byte
`
	pkg := mustTypecheck(src, nil, nil)
	for name, want := range map[string]string{"six": "6", "abc": `"abc"`, "two": "2"} {
		if got := pkg.Scope().Lookup(name).(*Const).Val().ExactString(); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
}

// TestForgoComptimeErrorPos checks that a failing compile-time evaluation
// is reported where it fails, along with the initializer.
func TestForgoComptimeErrorPos(t *testing.T) {
	const src = `package p

//fgo:comptime
func f(n int) int {
	n++
	defer f(0)
	return n
}

const x = f(5)
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	conf := Config{Error: func(err error) { got = append(got, err.Error()) }}
	conf.Check("p", fset, []*ast.File{f}, nil)
	want := []string{
		"p.go:6:2: compile-time evaluation failed: forgo: defer statements are not supported in comptime functions",
		"p.go:10:11: \tevaluating this constant initializer",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got errors:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestForgoInterfaceConst checks that a const initializer whose compile-time
// value is, or contains, a value in an interface is an error at the
// initializer (it used to fail an assertion), and that the parts of such a
// value that have concrete types still fold. go/types and types2 have the
// same test.
func TestForgoInterfaceConst(t *testing.T) {
	testenv.MustHaveGoBuild(t) // for importing comptime/json

	const header = `package p

import "comptime/json"

type C struct {
	Port any
	N    int
	L    []map[string]any
}

`
	for _, test := range []struct {
		src  string
		want string // error, or "" if src is valid
	}{
		// The value itself.
		{"const x = json.Unmarshal[map[string]any](`{\"port\":8080}`)[\"port\"]; var _ = x",
			"compile-time value has interface type any, which a constant can't have (use a concrete type such as int instead)"},
		{"const x = json.Unmarshal[C](`{\"Port\":\"a\"}`).Port; var _ = x",
			"compile-time value has interface type any, which a constant can't have (use a concrete type such as string instead)"},
		{"const x = json.Unmarshal[[]any](`[1,2.5]`)[1]; var _ = x",
			"compile-time value has interface type any, which a constant can't have (use a concrete type such as float64 instead)"},
		{"const x = json.Unmarshal[any](`[1]`); var _ = x",
			"compile-time value has interface type any, which a constant can't have (use a concrete type instead)"},

		// Parts of a composite value.
		{"const x = json.Unmarshal[map[string]any](`{\"port\":true}`); var _ = x",
			`["port"] in compile-time value has interface type any, which a constant can't have (use a concrete type such as bool instead)`},
		{"const x = json.Unmarshal[C](`{\"Port\":8080}`); var _ = x.Port",
			".Port in compile-time value has interface type any, which a constant can't have (use a concrete type such as int instead)"},
		{"const x = json.Unmarshal[[]any](`[1,2.5]`); var _ = x[0]",
			"[0] in compile-time value has interface type any, which a constant can't have (use a concrete type such as int instead)"},
		{"const x = json.Unmarshal[[1]any](`[1]`); var _ = x[0]",
			"[0] in compile-time value has interface type any, which a constant can't have (use a concrete type such as int instead)"},
		{"const x = json.Unmarshal[C](`{\"L\":[{},{\"k\":1}]}`); var _ = x",
			`.L[1]["k"] in compile-time value has interface type any, which a constant can't have (use a concrete type such as int instead)`},

		// Concrete types, and nil interfaces.
		{"const x = json.Unmarshal[map[string]int](`{\"port\":8080}`)[\"port\"]; var _ [x]int", ""},
		{"const x = json.Unmarshal[C](`{\"Port\":8080,\"N\":3}`).N; var _ [x]int", ""},
		{"const x = json.Unmarshal[C](`{\"N\":3}`); var _ [x.N]int; var _ = x.Port", ""},
		{"const x = json.Unmarshal[[]any](`[]`); var _ = x", ""},
	} {
		fset := token.NewFileSet()
		var got []string
		conf := &Config{
			Importer: defaultImporter(fset),
			Error: func(err error) {
				e := err.(Error)
				pos := fset.Position(e.Pos)
				line, col := pos.Line, pos.Column
				got = append(got, fmt.Sprintf("%d:%d: %s", line, col, e.Msg))
			},
		}
		f, err := parser.ParseFile(fset, "p.go", header+test.src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		conf.Check("p", fset, []*ast.File{f}, nil)
		var want []string
		if test.want != "" {
			want = []string{fmt.Sprintf("%d:%d: %s", strings.Count(header, "\n")+1, len("const x = ")+1, test.want)}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s:\ngot  %q\nwant %q", test.src, got, want)
		}
	}
}
