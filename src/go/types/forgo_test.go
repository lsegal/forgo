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
)

// TestForgoComptimeConst checks that go/types folds //fgo:comptime calls in
// const initializers the way the compiler's types2 does, including
// composite (struct/slice) results and field/index access on them.
func TestForgoComptimeConst(t *testing.T) {
	const src = `
package p

type Config struct {
	Name  string
	Ports []int
}

//fgo:comptime
func square(n int) int {
	r := 0
	for i := 0; i < n; i++ {
		r += n
	}
	return r
}

//fgo:comptime
func config(name string) Config {
	return Config{Name: name, Ports: []int{80, square(3)}}
}

const nine = square(3)
const cfg = config("web")
const name = cfg.Name
const port = cfg.Ports[1]

var a [nine]byte
var b [cfg.Ports[1] + 1]byte
`
	pkg := mustTypecheck(src, nil, nil)

	for _, test := range []struct {
		name string
		want string
	}{
		{"nine", "9"},
		{"name", `"web"`},
		{"port", "9"},
	} {
		c, ok := pkg.Scope().Lookup(test.name).(*Const)
		if !ok {
			t.Errorf("%s is not a constant", test.name)
			continue
		}
		if got := c.Val().ExactString(); got != test.want {
			t.Errorf("%s = %s, want %s", test.name, got, test.want)
		}
	}
	if c := pkg.Scope().Lookup("cfg").(*Const); c.Val().Kind() != constant.Composite {
		t.Errorf("cfg has kind %v, want Composite", c.Val().Kind())
	}
	for name, want := range map[string]string{"a": "[9]byte", "b": "[10]byte"} {
		if got := pkg.Scope().Lookup(name).Type().String(); got != want {
			t.Errorf("type of %s = %s, want %s", name, got, want)
		}
	}
}

// TestForgoComptimeConstError checks that a failing compile-time
// evaluation is reported rather than silently producing a constant.
func TestForgoComptimeConstError(t *testing.T) {
	const src = `
package p

//fgo:comptime
func at(i int) int {
	return []int{1, 2}[i]
}

const x = at(5)
`
	_, err := typecheck(src, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "compile-time evaluation failed") {
		t.Errorf("got error %v, want a compile-time evaluation failure", err)
	}
}

// TestForgoThrow checks that throw "..." counts as a use of the file's
// "errors" import, since it lowers to errors.New, and that throw and
// postfix if are handled by the terminating-statement analysis.
func TestForgoThrow(t *testing.T) {
	testenv.MustHaveGoBuild(t)

	const src = `
package p

import "errors"

func f(s string) (err error) {
	throw "empty" if s == ""
	return
}

// A trailing throw terminates the function like a return.
func g() (n int, err error) {
	throw "always"
}
`
	mustTypecheck(src, nil, nil)

	// A postfix-if break leaves the loop, so h is missing a return.
	const breakIf = `
package p

func h() (n int) {
	for {
		break if n > 3
		n++
	}
}
`
	_, err := typecheck(breakIf, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "missing return") {
		t.Errorf("got error %v, want missing return", err)
	}

	const noImport = `
package p

func f() (err error) {
	throw "empty"
}
`
	_, err = typecheck(noImport, nil, nil)
	if err == nil || !strings.Contains(err.Error(), `requires this file to already import "errors"`) {
		t.Errorf("got error %v, want a missing errors import error", err)
	}
}

// TestForgoArgCompositeLit checks that an untyped composite literal call
// argument {...} or &{...} records the type it takes from its parameter,
// which is what the compiler's backend uses to build the literal.
func TestForgoArgCompositeLit(t *testing.T) {
	const src = `
package p

type S struct{ A int }

func val(S)  {}
func ptr(*S) {}

func _() {
	val({A: 1})
	ptr({A: 2})
	ptr(&{A: 3})
}
`
	info := &Info{Types: make(map[ast.Expr]TypeAndValue)}
	mustTypecheck(src, nil, info)

	want := map[string]string{"1": "p.S", "2": "*p.S", "3": "p.S"}
	got := make(map[string]string)
	for e, tv := range info.Types {
		lit, _ := e.(*ast.CompositeLit)
		if lit == nil || len(lit.Elts) != 1 {
			continue
		}
		v := lit.Elts[0].(*ast.KeyValueExpr).Value.(*ast.BasicLit).Value
		got[v] = tv.Type.String()
	}
	for v, typ := range want {
		if got[v] != typ {
			t.Errorf("type of literal {A: %s} = %q, want %q", v, got[v], typ)
		}
	}
}

// TestForgoComptimeSemantics checks Go's integer semantics, slices and
// composite constants in go/types' comptime folding.
func TestForgoComptimeSemantics(t *testing.T) {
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

// TestForgoMapConst checks the uses of constants that are or contain maps.
// go/types and types2 have the same test.
func TestForgoMapConst(t *testing.T) {
	testenv.MustHaveGoBuild(t) // for importing comptime/json

	const header = `package p

import "comptime/json"

type C struct{ M map[string]int }

const n = json.Unmarshal[map[string]int]("{\"A\":2,\"B\":3}")
const c = json.Unmarshal[C]("{\"M\":{\"A\":2}}")
const s = json.Unmarshal[map[string]C]("{\"c\":{\"M\":{\"A\":2}}}")

var k string

`
	for _, test := range []struct {
		src      string
		at, want string // error and the text it is at, or "" if src is valid
	}{
		// Constants.
		{`var _ [n["B"]]int = [3]int{}`, "", ""},
		{`var _ [(n)[("B")]]int = [3]int{}`, "", ""},
		{`var _ [n["none"]]int = [0]int{}`, "", ""},
		{`var _ [len(n)]int = [2]int{}`, "", ""},
		{`var _ [c.M["A"]]int = [2]int{}`, "", ""},
		{`var _ [s["c"].M["A"]]int = [2]int{}`, "", ""},
		{`const m = n; var _ [m["B"]]int = [3]int{}`, "", ""},

		// Values.
		{`var _ = n[k]`, "", ""},
		{`var _, _ any = n, c`, "", ""},
		{`var _ map[string]int = n`, "", ""},
		{`var _ = s["none"].M`, "", ""},
		{`var v, ok = n["B"]; var _ int = v; var _ bool = ok`, "", ""},
		{`func _() { v, ok := (n["none"]); _, _ = v, ok }`, "", ""},
		{`func _() { for k, v := range n { _, _ = k, v } }`, "", ""},
		{`func _() { m := n; m["B"] = 1; clear(m) }`, "", ""},
		{`const x = n[k]`, "n[k]", "n[k] (map index expression of type int) is not constant"},

		// Modifications.
		{`func _() { n["B"] = 1 }`, `n["B"]`, `cannot assign to n["B"] (element of a constant map)`},
		{`func _() { n[k]++ }`, "n[k]", "cannot assign to n[k] (element of a constant map)"},
		{`func _() { c.M["none"] = 1 }`, "c.M", `cannot assign to c.M["none"] (element of a constant map)`},
		{`func _() { delete(n, k) }`, "n, k", "invalid argument: delete cannot modify constant n"},
		{`func _() { clear(n) }`, "n)", "invalid argument: clear cannot modify constant n"},

		// Keys.
		{"const x = json.Unmarshal[map[int]int](`{\"1\":2}`)", "json",
			"compile-time value has type map[int]int, but a constant map must have string keys"},
		{"const x = json.Unmarshal[[]map[int]int](`[{\"1\":2}]`)", "json",
			"[0] in compile-time value has type map[int]int, but a constant map must have string keys"},
	} {
		var got []string
		fset := token.NewFileSet()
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
			col := strings.Index(test.src, test.at) + 1
			want = []string{fmt.Sprintf("%d:%d: %s", strings.Count(header, "\n")+1, col, test.want)}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s:\ngot  %q\nwant %q", test.src, got, want)
		}
	}
}

// TestForgoMismatchConst checks that a const initializer whose compile-time
// value doesn't fit its type is an error, whether the interpreter knows the
// type or not. go/types and types2 have the same test.
func TestForgoMismatchConst(t *testing.T) {
	testenv.MustHaveGoBuild(t) // for importing comptime/json

	const header = `package p

import ("comptime/json"; "time")

var _ time.Duration

type C struct {
	N  int
	I8 int8
	U  uint64
	F  float32
	S  string
	B  bool
	L  []int
	A  [2]int
	M  map[string]int
	P  *int
	D  time.Duration
	By []byte
	X  Custom
	C  []C
}

type Custom int

func (*Custom) UnmarshalJSON([]byte) error { return nil }

//fgo:comptime
func decode(s string) int { return len(json.Unmarshal[C](s).S) }

//fgo:comptime
func generic[T any](s string) int { v := json.Unmarshal[T](s); _ = v; return 1 }

`
	const (
		interp = "compile-time evaluation failed: forgo: json.Unmarshal: cannot decode JSON "
		value  = "compile-time value"
	)
	for _, test := range []struct {
		typ, json, sel string
		want           string // error, or "" if it is valid
	}{
		// The wrong kind.
		{"C", `{"N":"str"}`, "", interp + "string into .N of type int"},
		{"C", `{"N":"str"}`, ".N", interp + "string into .N of type int"},
		{"C", `{"N":true}`, "", interp + "bool into .N of type int"},
		{"C", `{"S":1}`, "", interp + "number into .S of type string"},
		{"C", `{"B":0}`, "", interp + "number into .B of type bool"},
		{"C", `{"F":"1"}`, "", interp + "string into .F of type float32"},
		{"C", `{"P":"1"}`, ".N", interp + "string into .P of type int"},
		{"int", `"str"`, "", interp + "string into int"},

		// Objects and arrays.
		{"C", `{"N":{}}`, "", interp + "object into .N of type int"},
		{"C", `{"S":[1]}`, "", interp + "array into .S of type string"},
		{"C", `{"L":{"a":1}}`, "", interp + "object into .L of type []int"},
		{"C", `{"L":1}`, "", interp + "number into .L of type []int"},
		{"C", `{"A":"a"}`, "", interp + "string into .A of type [2]int"},
		{"C", `{"M":[]}`, "", interp + "array into .M of type map[string]int"},
		{"C", `{"M":true}`, "", interp + "bool into .M of type map[string]int"},
		{"C", `[1]`, "", interp + "array into C"},
		{"C", `1`, "", interp + "number into C"},

		// Numbers that don't fit.
		{"C", `{"I8":300}`, "", interp + "number 300 into .I8 of type int8"},
		{"C", `{"I8":-129}`, "", interp + "number -129 into .I8 of type int8"},
		{"C", `{"N":1.5}`, "", interp + "number 1.5 into .N of type int"},
		{"C", `{"N":9223372036854775808}`, "", interp + "number 9223372036854775808 into .N of type int"},
		{"C", `{"U":-1}`, "", interp + "number -1 into .U of type uint64"},
		{"C", `{"F":1e39}`, "", interp + "number 1e+39 into .F of type float32"},

		// Elements.
		{"[]int", `[1,"a"]`, "", interp + "string into [1] of type int"},
		{"[2]int8", `[1,300]`, "", interp + "number 300 into [1] of type int8"},
		{"map[string]int", `{"a":"b"}`, `["a"]`, interp + `string into ["a"] of type int`},
		{"C", `{"C":[{},{"M":{"k":1.5}}]}`, "", interp + `number 1.5 into .C[1].M["k"] of type int`},

		// Types the interpreter doesn't know, or that decode themselves.
		{"time.Duration", `"1s"`, "", value + " is a string, which doesn't fit type time.Duration"},
		{"C", `{"D":"1s"}`, "", ".D in " + value + " is a string, which doesn't fit type time.Duration"},
		{"C", `{"D":1.5}`, "", ".D in " + value + " is the number 1.5, which doesn't fit type time.Duration"},
		{"[]time.Duration", `[1,[2]]`, "", "[1] in " + value + " is an array or slice, which doesn't fit type time.Duration"},
		{"map[string]time.Duration", `{"a":{"b":1}}`, "", `["a"] in ` + value + " is a struct or map, which doesn't fit type time.Duration"},
		{"C", `{"X":"1s"}`, "", ".X in " + value + " is a string, which doesn't fit type Custom"},

		// Values that fit.
		{"C", `{"N":-3,"I8":-128,"U":18446744073709551615,"F":1.5,"S":"s","B":true,"L":[1],"A":[1,2],"M":{"a":1},"D":5}`, "", ""},
		{"C", `{"N":null,"S":null,"L":null,"A":null,"D":null,"C":null}`, "", ""},
		{"C", `{"N":1e3,"F":1,"L":[],"M":{},"C":[],"other":"x"}`, "", ""},
		{"C", `{"A":[1,2,"dropped"],"By":"aGk="}`, "", ""},
		{"C", `{"P":1,"X":"1s","S":"s"}`, ".S", ""},
	} {
		src := "const x = json.Unmarshal[" + test.typ + "](`" + test.json + "`)" + test.sel
		got := forgoErrors(header + src)
		if test.want == "" && len(got) != 0 || test.want != "" && (len(got) != 1 || !strings.HasSuffix(got[0], ": "+test.want) && !strings.Contains(got[0], ": "+test.want+"\n")) {
			t.Errorf("%s:\ngot  %q\nwant %q", src, got, test.want)
		}
	}

	// In comptime functions, and with local types.
	for _, test := range []struct{ src, want string }{
		{"const x = decode(`{\"S\":1}`)", "number into .S of type string"},
		{"const x = decode(`{\"I8\":300}`)", "number 300 into .I8 of type int8"},
		{"const x = generic[[]int8](`[300]`)", "number 300 into [0] of type int8"},
		{"const x = decode(`{\"S\":\"abc\"}`); var _ [x]int = [3]int{}", ""},
		{"func _() { type L struct{ N int }; const x = json.Unmarshal[L](`{\"N\":\"a\"}`) }",
			".N in compile-time value is a string, which doesn't fit type int"},
		{"func _() { type C struct{ N string }; const x = json.Unmarshal[C](`{\"N\":\"a\"}`); const _ string = x.N }", ""},
		{"func _() { const x = json.Unmarshal[[]int](`[1,2]`); type int string; _ = x }", ""},
	} {
		got := forgoErrors(header + test.src)
		if test.want == "" && len(got) != 0 || test.want != "" && (len(got) == 0 || !strings.Contains(got[0], test.want)) {
			t.Errorf("%s:\ngot  %q\nwant %q", test.src, got, test.want)
		}
	}
}

// TestForgoConvertConst checks that composite constants convert like other
// values of their type. go/types and types2 have the same test.
func TestForgoConvertConst(t *testing.T) {
	testenv.MustHaveGoBuild(t) // for importing comptime/json

	const header = `package p

import "comptime/json"

type (
	B  byte
	Bs []byte
	S  string
	C  struct{ By []byte; N int }
	D  struct{ By []byte; N int }
	M  map[string]int
)

const (
	b  = json.Unmarshal[[]byte]("\"aGk=\"")
	nb = json.Unmarshal[[]B]("[104,105]")
	r  = json.Unmarshal[[]rune]("[104,105]")
	i  = json.Unmarshal[[]int]("[1,2]")
	a  = json.Unmarshal[[2]byte]("[1,2]")
	c  = json.Unmarshal[C]("{\"By\":\"aGk=\",\"N\":1}")
	m  = json.Unmarshal[map[string]int]("{\"a\":1}")
)

`
	for _, test := range []struct {
		src  string
		want string // error, or "" if src is valid
	}{
		{"var _ string = string(b)", ""},
		{"var _ S = S(b)", ""},
		{"var _ string = string((c.By))", ""},
		{"var _ string = string(nb)", ""},
		{"var _ string = string(r)", ""},
		{"var _ [2]byte = [2]byte(b)", ""},
		{"var _ *[2]byte = (*[2]byte)(b)", ""},
		{"var _ Bs = Bs(b)", ""},
		{"var _ string = string(Bs(b))", ""},
		{"var _ D = D(c)", ""},
		{"var _ M = M(m)", ""},
		{"var _ any = any(b)", ""},
		{"func _[T string | []byte]() { var _ T = T(b) }", ""},
		{"func _[T ~[]byte | ~[2]byte]() { var _ T = T(b) }", ""},

		{"var _ = string(i)", "cannot convert i (constant [1, 2] of type []int) to type string"},
		{"var _ = string(a)", "cannot convert a (constant [1, 2] of type [2]byte) to type string"},
		{"var _ = int(b)", "cannot convert b (constant [104, 105] of type []byte) to type int"},
		{"var _ = [2]int(b)", "cannot convert b (constant [104, 105] of type []byte) to type [2]int"},
		{"var _ = []rune(b)", "cannot convert b (constant [104, 105] of type []byte) to type []rune"},
		{"var _ = M(c)", "to type M"},
		{"func _[T string | int]() { _ = T(b) }", "to type T: cannot convert []byte to type int (in T)"},
		{"const _ = string(b)", "string(b) (value of type string) is not constant"},
	} {
		got := forgoErrors(header + test.src)
		if test.want == "" && len(got) != 0 || test.want != "" && (len(got) != 1 || !strings.Contains(got[0], test.want)) {
			t.Errorf("%s:\ngot  %q\nwant %q", test.src, got, test.want)
		}
	}
}

// TestForgoUntypedDefault checks that an untyped numeric constant
// argument whose default type is not in its type parameter's type set
// takes the one basic numeric type of that set, as gpu.Sqrt(2) needs,
// and that other inference is unchanged. go/types and types2 have the
// same test.
func TestForgoUntypedDefault(t *testing.T) {
	const header = `package p

type (
	Vec struct{ X, Y float32 }
	F   float32
)

func f[V float32 | Vec](x V) V            { return x }
func mix[V float32 | Vec](x, y V, t float32) V { return x }
func two[T int32 | uint32 | Vec](x T) T   { return x }
func wide[T ~float32 | ~float64](x T) T   { return x }
func named[T F | Vec](x T) T              { return x }
func str[T string | Vec](x T) T           { return x }

`
	for _, test := range []struct {
		src  string
		want string // error, or "" if src is valid
	}{
		{"var _ float32 = f(2)", ""},
		{"var _ float32 = f(2.5)", ""},
		{"var _ float32 = f('a')", ""},
		{"var _ float32 = mix(0, 1, 0.5)", ""},
		{"var _ Vec = f(Vec{})", ""},
		{"var _ float64 = wide(1.5)", ""},
		{"var _ float32 = f(1e100)", "overflows"},
		{"var _ = f(1 + 2i)", "cannot use 1 + 2i"},
		{"var _ = two(1)", "int does not satisfy"},
		{"var _ = named(1)", "int does not satisfy"},
		{`var _ = str(1)`, "int does not satisfy"},
		{`var _ = str("s")`, ""},
	} {
		got := forgoErrors(header + test.src)
		if test.want == "" && len(got) != 0 || test.want != "" && (len(got) != 1 || !strings.Contains(got[0], test.want)) {
			t.Errorf("%s:\ngot  %q\nwant %q", test.src, got, test.want)
		}
	}
}

// forgoErrors returns the errors from type checking src.
func forgoErrors(src string) (errs []string) {
	conf := &Config{
		Importer: defaultImporter(testFSet),
		Error:    func(err error) { errs = append(errs, err.Error()) },
	}
	typecheck(src, conf, nil)
	return errs
}
