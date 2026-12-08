// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package types_test

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/importer"
	"go/parser"
	"go/token"
	. "go/types"
	"internal/forgo"
	"strings"
	"testing"
)

var (
	forgoTypedFset     = token.NewFileSet()
	forgoTypedImporter = importer.ForCompiler(forgoTypedFset, "source", nil) // caches packages
)

// expandTyped expands the macros in src, the source of a package p without
// its package clause and imports, and type-checks the result. It returns the
// package and the source of its declarations.
func expandTyped(t *testing.T, src string) (*Package, string, error) {
	t.Helper()
	fset := forgoTypedFset
	src = "package p\nimport (\"comptime/ast\"; \"comptime/embed\"; \"strconv\"; \"time\")\nvar _ time.Time\nvar _, _ = strconv.Itoa, embed.Exists\n" + src
	f, err := parser.ParseFile(fset, "p.fgo", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	conf := &Config{Importer: forgoTypedImporter}
	files := []*ast.File{f}
	if err := forgo.ExpandTypedMacros(conf, "p", fset, files, nil); err != nil {
		return nil, "", err
	}
	pkg, err := conf.Check("p", fset, files, nil)
	var out strings.Builder
	for _, d := range f.Decls {
		if err := format.Node(&out, fset, d); err != nil {
			t.Fatal(err)
		}
		out.WriteString("\n")
	}
	return pkg, out.String(), err
}

func TestForgoTypedQueries(t *testing.T) {
	const decls = `
type ID [16]byte
type Str string
type Pair[K comparable, V any] struct { Key K; Val V }
type Base struct{}
func (Base) Get() ID { return ID{} }
func (*Base) Set(id ID) {}
type User struct {
	Base
	ID   ID        "db:\"id\""
	When time.Time
	tags []string
}
type Shape enum { Circle(r float64); Empty }
var id ID
var user User
var pair Pair[string, *User]
var shape Shape
func two(n int, rest ...string) (int, error) { return 0, nil }
const limit Str = "a" + "b"
`
	for _, test := range []struct{ arg, query, want string }{
		{"id", `x.Type().String()`, "p.ID"},
		{"id", `x.Type().Underlying().String()`, "[16]byte"},
		{"id", `x.Type().Elem().Name()`, "byte"},
		{"id", `strconv.Itoa(x.Type().Len())`, "16"},
		{"id", `yes(x.Type().Identical(ast.Ident("ID").Type()))`, "yes"},
		{"id[:]", `yes(x.Type().Identical(ast.Ident("ID").Type()))`, "no"},
		{"id", `yes(x.Type().Comparable())`, "yes"},
		{"user", `yes(x.Type().Comparable())`, "no"},
		{"user.When", `x.Type().PkgPath() + " " + x.Type().PkgName() + " " + x.Type().Name()`, "time time Time"},
		{"time.Now()", `x.Type().String()`, "time.Time"},
		{"time.Second", `x.Mode() + " " + x.Type().String() + " " + x.Type().Kind()`, "const time.Duration int64"},
		{"time.Time", `x.Mode() + " " + x.Type().Kind()`, "type struct"},
		{"user.ID", `x.Mode()`, "var"},
		{"user.nope", `x.Mode()`, ""},
		{"limit", `x.Value()`, "ab"},
		{"limit", `x.StringValue() + x.Type().Name()`, "abStr"},
		{`"a"`, `x.Type().Kind() + ", " + x.Type().Default().Kind()`, "untyped string, string"},
		{"pair", `x.Type().Name() + " " + x.Type().TypeArgs()[1].Elem().Name()`, "Pair User"},
		{"shape", `x.Type().Kind()`, "enum"},
		{"two(1)", `x.Type().Kind() + " " + x.Type().Results()[1].String()`, "tuple error"},
		{"two", `x.Type().Params()[1].Kind() + yes(x.Type().Variadic())`, "sliceyes"},
		{"map[Str]bool{}", `x.Type().Key().Name() + x.Type().Elem().Name()`, "Strbool"},
		{"user", `fields(x.Type())`, "Base:struct!,ID:array,When:struct,tags:slice-,"},
		{"user", `x.Type().Fields()[1].Tag`, `db:"id"`},
		{"user", `methods(x.Type())`, "Get "},
		{"user", `methods(x.Type().Pointer())`, "Get Set "},
		{"time.Second", `yes(x.Type().Implements(ast.CallerIdent("Stringer").Type()))`, "yes"},
		{"id", `yes(x.Type().Implements(ast.CallerIdent("Stringer").Type()))`, "no"},
		{"id", `yes(x.Type().ConvertibleTo(ast.Ident("string").Type()))`, "no"},
		{"limit", `yes(x.Type().ConvertibleTo(ast.Ident("string").Type()))`, "yes"},
		{"limit", `yes(x.Type().AssignableTo(ast.Ident("string").Type()))`, "no"},
		{"256", `yes(x.AssignableTo(ast.Ident("byte").Type()))`, "no"},
		{"255", `yes(x.AssignableTo(ast.Ident("byte").Type()))`, "yes"},
		{"nil", `x.Mode() + yes(x.AssignableTo(ast.Ident("error").Type()))`, "nilyes"},
		{"0", `ast.Lookup("user").Type().Name()`, "User"},
		{"0", `ast.Lookup("nope").Kind()`, "None"},
		{"func(x int) { nope }", `x.Type().Kind()`, "func"},
	} {
		src := decls + fmt.Sprintf(`
type Stringer interface { String() string }

//fgo:comptime
func yes(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

//fgo:comptime
func fields(t ast.Type) string {
	s := ""
	for _, f := range t.Fields() {
		s += f.Name + ":" + f.Type.Kind()
		if f.Embedded {
			s += "!"
		}
		if !f.Exported {
			s += "-"
		}
		s += ","
	}
	return s
}

//fgo:comptime
func methods(t ast.Type) string {
	s := ""
	for _, m := range t.Methods() {
		s += m.Name + " "
	}
	return s
}

//fgo:macro typed
func query(x ast.Node) ast.Node { return ast.Lit(%s) }

const result = query(%s)
`, test.query, test.arg)
		pkg, _, err := expandTyped(t, src)
		if err != nil {
			t.Errorf("%s of %s: %v", test.query, test.arg, err)
			continue
		}
		if got := pkg.Scope().Lookup("result").(*Const).Val().ExactString(); got != fmt.Sprintf("%q", test.want) {
			t.Errorf("%s of %s = %s, want %q", test.query, test.arg, got, test.want)
		}
	}
}

// Types that macros turn into syntax denote the same type again.
func TestForgoTypedNode(t *testing.T) {
	for _, typ := range []string{
		"int", "byte", "error", "any", "Local", "time.Time", "*time.Time", "[]Local", "[3]string",
		"map[string][]time.Duration", "chan int", "<-chan int", "chan<- Local", "List[Local]",
		"func()", "func(int, ...string) (Local, error)",
		"struct { A int \"tag\"; Local; b *time.Time }",
		"interface { M(Local) error; error }",
	} {
		pkg, out, err := expandTyped(t, `
type Local struct{}
type List[T any] []T

//fgo:macro typed
func zero(x ast.Node) ast.Node {
	t := x.Type()
	return Quote(func() { *new(Splice(t)) })
}

var have = zero(want)
var want `+typ)
		if err != nil {
			t.Errorf("%s: %v", typ, err)
			continue
		}
		have, want := pkg.Scope().Lookup("have").Type(), pkg.Scope().Lookup("want").Type()
		if !Identical(have, want) {
			t.Errorf("have %s, want %s in:\n%s", have, want, out)
		}
	}
}

func TestForgoTypedErrors(t *testing.T) {
	for _, test := range []struct{ src, want string }{
		{`var a = str(b); var b = str(a)`, "initialization cycle"},
		{`type T struct { f [len(str(T{}))]int }`, "invalid recursive type"},
		{`func f() { var string int; _ = string; _ = zero("a" + "b") }`, ""}, // still the predeclared type
		{`func f() { type T int; x := T(1); { type T bool; _ = zero(x); _ = T(true) } }`, "cannot refer to type T here: T is not in scope, or means something else"},
		{`func f() { _ = str(nope) }`, "undefined: nope"},
		{`var _ = str(time)`, "time (a package) has no type"},
		{`//fgo:comptime
func c() string { return str(1) }
const x = str(c())
var _ = zero([len(x)]int{})`, ""},
	} {
		_, out, err := expandTyped(t, `
//fgo:macro typed
func str(x ast.Node) ast.Node { return ast.Lit(x.Type().String()) }

//fgo:macro typed
func zero(x ast.Node) ast.Node { return Quote(func() { *new(Splice(x.Type().Default())) }) }

`+test.src)
		if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
			t.Errorf("%s:\ngot error %v, want %q; expansion:\n%s", test.src, err, test.want, out)
		}
	}
}

// A comptime function that asks about types is run for each macro call, even
// if it also reads a file, whose results are otherwise remembered.
func TestForgoTypedNotRemembered(t *testing.T) {
	pkg, _, err := expandTyped(t, `
//fgo:comptime
func typeOf(name string) string {
	if embed.Exists("nosuchfile") {
		return ""
	}
	return ast.Lookup(name).Type().String()
}

//fgo:macro typed
func lookup() ast.Node { return ast.Lit(typeOf("x")) }

var x int
const a = lookup()
func f() { var x string; _ = x; const b = lookup(); var _ [len(b)]int = [6]int{} }
`)
	if err != nil {
		t.Fatal(err)
	}
	if got := pkg.Scope().Lookup("a").(*Const).Val().ExactString(); got != `"int"` {
		t.Errorf("a = %s", got)
	}
}

// Without a type checker, typed macro calls are an error rather than left
// alone.
func TestForgoTypedNeedsTypes(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.fgo", "package p\n//fgo:macro typed\nfunc m() Node { return Quote(func() { 1 }) }\nvar x = m()\n", parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if err := forgo.ExpandMacros(fset, []*ast.File{f}); err == nil || !strings.Contains(err.Error(), "without type information") {
		t.Errorf("got error %v", err)
	}
}
