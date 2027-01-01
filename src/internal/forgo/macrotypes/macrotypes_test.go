// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package macrotypes

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"internal/testenv"
	"slices"
	"strings"
	"testing"
)

const macros = `package p

import "strings"

//fgo:macro
func double(x Node) Node {
	return Quote(func() {
		Splice(x) + Splice(x)
	})
}

//fgo:macro
func inc(x Node) Node {
	return Quote(func() {
		Splice(x)++
	})
}

//fgo:macro
func declare(name, x Node) Node {
	return Quote(func() {
		tmp := Splice(x)
		Splice(name) := helper(tmp)
	})
}

//fgo:macro
func ignore(x Node) Node {
	return Quote(func() {
		strings.ToUpper("a")
	})
}

//fgo:macro
func forever(x Node) Node {
	return Quote(func() {
		forever(Splice(x) + Splice(x))
	})
}

//fgo:macro
func notNode(x Node) Node {
	return 1
}

func helper(n int) int { return n }
`

type checked struct {
	t     *testing.T
	fset  *token.FileSet
	files []*ast.File
	pkg   *types.Package
	info  *types.Info
	m     *Package
	errs  []string // "line:col-line:col: message"
}

// check type checks macros and a file with src, and verifies that doing so
// leaves the source alone.
func check(t *testing.T, src string) *checked {
	t.Helper()
	testenv.MustHaveGoBuild(t) // for the importer
	return checkFiles(t, token.NewFileSet(), importer.Default(), "package p\n"+src, macros)
}

// checkAnyway is check for source that may not parse.
func checkAnyway(t *testing.T, src string) *checked {
	t.Helper()
	testenv.MustHaveGoBuild(t) // for the importer
	return checkSource(t, token.NewFileSet(), importer.Default(), true, "package p\n"+src, macros)
}

func checkFiles(t *testing.T, fset *token.FileSet, imp types.Importer, srcs ...string) *checked {
	t.Helper()
	return checkSource(t, fset, imp, false, srcs...)
}

func checkSource(t *testing.T, fset *token.FileSet, imp types.Importer, incomplete bool, srcs ...string) *checked {
	t.Helper()
	c := &checked{t: t, fset: fset, info: newInfo()}
	for i, s := range srcs {
		f, err := parser.ParseFile(c.fset, []string{"src.go", "macros.go"}[i], s, parser.ParseComments)
		if err != nil && !incomplete {
			t.Fatal(err)
		}
		c.files = append(c.files, f)
	}
	print := func() string {
		var buf bytes.Buffer
		for _, f := range c.files {
			format.Node(&buf, c.fset, f)
		}
		return buf.String()
	}
	before := print()

	var errs []types.Error
	conf := &types.Config{
		Importer: imp,
		Error:    func(err error) { errs = append(errs, err.(types.Error)) },
	}
	c.m = Expand(conf, "p", c.fset, c.files)
	if c.m == nil {
		t.Fatal("Expand found no macros")
	}
	c.pkg = types.NewPackage("p", "p")
	types.NewChecker(conf, c.fset, c.pkg, c.m.Info).Files(c.m.Files)
	for _, e := range c.m.Finish(conf, c.pkg, c.info, errs) {
		start, end, _ := c.m.Range(e.Pos, e.Pos, e.Pos)
		s, n := c.fset.Position(start), c.fset.Position(end)
		c.errs = append(c.errs, fmt.Sprintf("%d:%d-%d:%d: %s", s.Line, s.Column, n.Line, n.Column, e.Msg))
	}
	if after := print(); after != before {
		t.Errorf("source changed to:\n%s", after)
	}
	c.files = c.m.Source
	return c
}

// ident returns the nth identifier called name in src.
func (c *checked) ident(file int, name string, n int) *ast.Ident {
	c.t.Helper()
	var found *ast.Ident
	ast.Inspect(c.files[file], func(node ast.Node) bool {
		if id, ok := node.(*ast.Ident); ok && id.Name == name {
			if n == 0 && found == nil {
				found = id
			}
			n--
		}
		return true
	})
	if found == nil {
		c.t.Fatalf("no identifier %s", name)
	}
	return found
}

func (c *checked) wantErrors(want ...string) {
	c.t.Helper()
	if !slices.Equal(c.errs, want) {
		c.t.Errorf("got errors:\n%s\nwant:\n%s", strings.Join(c.errs, "\n"), strings.Join(want, "\n"))
	}
}

func TestNoMacros(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", "package p\n\nfunc F() {}\n", parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if Expand(&types.Config{Importer: importer.Default()}, "p", fset, []*ast.File{f}) != nil {
		t.Error("Expand did not return nil for a package without macros")
	}
}

func TestInfo(t *testing.T) {
	c := check(t, `
func F(s string, n int) (string, int) {
	res := double(s)
	inc(n)
	declare(tmp, n)
	nested := double(double(n))
	fn := double(func(a int) int { b := a; return b }(n))
	return res, nested + tmp + fn
}
`)
	c.wantErrors()

	typeOf := func(name string, want string) {
		t.Helper()
		if got := c.info.TypeOf(c.ident(0, name, 0)); got == nil || got.String() != want {
			t.Errorf("type of %s is %v, want %s", name, got, want)
		}
	}
	typeOf("res", "string")
	typeOf("nested", "int")
	typeOf("fn", "int")
	typeOf("double", "func(x any) any")

	// Every identifier resolves, and each use of a variable to the same
	// object as its definition.
	ast.Inspect(c.files[0], func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name != "p" && c.info.ObjectOf(id) == nil {
			t.Errorf("%v: %s does not resolve", c.fset.Position(id.Pos()), id.Name)
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "double" && c.info.TypeOf(call) == nil {
				t.Errorf("%v: call has no type", c.fset.Position(call.Pos()))
			}
		}
		return true
	})
	for _, name := range []string{"n", "a", "b"} {
		def := c.info.Defs[c.ident(0, name, 0)]
		if use := c.info.Uses[c.ident(0, name, 1)]; def == nil || use != def {
			t.Errorf("use of %s resolves to %v, want its definition %v", name, use, def)
		}
	}

	// Macros resolve to their declarations.
	decl := c.ident(1, "double", 0)
	obj := c.info.Uses[c.ident(0, "double", 0)]
	if obj == nil || obj.Pos() != decl.Pos() || c.info.Defs[decl] != obj || c.pkg.Scope().Lookup("double") != obj {
		t.Errorf("double resolves to %v, want its declaration", obj)
	}
	// So do the parameters and the functions used in a macro.
	if def, use := c.info.Defs[c.ident(1, "x", 0)], c.info.Uses[c.ident(1, "x", 1)]; def == nil || def != use {
		t.Errorf("macro parameter x: definition %v, use %v", def, use)
	}
	if got, want := c.info.Uses[c.ident(1, "helper", 0)], c.pkg.Scope().Lookup("helper"); got != want {
		t.Errorf("helper in a template resolves to %v, want %v", got, want)
	}
	if n := len(c.pkg.Imports()); n != 1 {
		t.Errorf("package has %d imports, want 1", n)
	}

	// No expanded or copied node is left in the source's information.
	inSource := map[ast.Node]bool{}
	for _, f := range c.files {
		ast.Inspect(f, func(n ast.Node) bool { inSource[n] = true; return true })
	}
	for _, cp := range c.m.x.Copies {
		if e, ok := cp.Node.(ast.Expr); ok && !inSource[e] {
			if _, ok := c.info.Types[e]; ok {
				t.Errorf("information for copied node %T", e)
			}
		}
	}
}

func TestUnusedArgument(t *testing.T) {
	c := check(t, `
func F(n int) {
	ignore(n + 1)
}
`)
	if def, use := c.info.Defs[c.ident(0, "n", 0)], c.info.Uses[c.ident(0, "n", 1)]; def == nil || def != use {
		t.Errorf("argument resolves to %v, want %v", use, def)
	}
}

func TestArgumentErrors(t *testing.T) {
	c := check(t, `
func F(n int) int {
	inc(undefined1)
	return double(n + "a") + double(double(undefined2))
}
`)
	c.wantErrors(
		`4:6-4:6: undefined: undefined1`,
		`5:16-5:16: invalid operation: n + "a" (mismatched types int and untyped string)`,
		`5:41-5:41: undefined: undefined2`,
	)
}

func TestExpansionErrors(t *testing.T) {
	c := check(t, `
func F(b bool, s string) {
	_ = double(b)
	declare(r, s)
	_ = r
}
`)
	c.wantErrors(
		`4:13-4:13: invalid operation: operator + not defined on b (variable of type bool)`,
		`5:2-5:15: cannot use _tmp_1 (variable of type string) as int value in argument to helper (in expansion of macro declare)`,
	)
}

// Macros can be called in package-level declarations, add some, and build
// syntax instead of copying a template.
func TestPackageLevel(t *testing.T) {
	c := check(t, `
import "comptime/ast"

//fgo:macro
func record(x ast.Node, names ...ast.Node) ast.Node {
	var fields []ast.Node
	for _, n := range names {
		fields = append(fields, ast.Field(ast.Ident(n.Value()), ast.Ident("int")))
	}
	row := ast.Ident("row")
	ast.Declare(
		ast.TypeDecl(row, ast.StructType(fields...)),
		ast.FuncDecl(ast.Ident("make"), ast.FuncType([]ast.Node{ast.Field(ast.Ident("n"), ast.Ident("int"))}, []ast.Node{ast.Field(ast.None(), row)}),
			ast.Return(ast.Composite(row, ast.Call(ast.Ident("helper"), ast.Ident("n"))))),
	)
	return ast.Call(ast.Ident("make"), x)
}

var count = 1
var pkg = record(count, "ID")
type array [double(2)]int

func F() (int, array) {
	local := record(undefined1 + count, "ID")
	return pkg.ID + local.ID + local.Missing, array{}
}
`)
	c.wantErrors(
		`25:18-25:18: undefined: undefined1`,
		`26:35-26:35: local.Missing undefined (type _row_2 has no field or method Missing)`,
	)
	if got := c.info.TypeOf(c.ident(0, "pkg", 0)); got == nil || !strings.HasPrefix(got.Underlying().String(), "struct{ID int") {
		t.Errorf("type of pkg is %v", got)
	}
	def := c.info.Defs[c.ident(0, "count", 0)]
	if use := c.info.Uses[c.ident(0, "count", 1)]; def == nil || use != def {
		t.Errorf("argument count resolves to %v, want %v", use, def)
	}
	if got, want := c.info.TypeOf(c.ident(0, "array", 0)).Underlying().String(), "[4]int"; got != want {
		t.Errorf("array is %s, want %s", got, want)
	}
}

// The size of an expansion is limited even if nothing is copied to make it.
func TestTooLarge(t *testing.T) {
	c := check(t, `
import "comptime/ast"

//fgo:macro
func grow(x ast.Node) ast.Node {
	for i := 0; i < 100; i++ {
		x = ast.Binary("+", x, x)
	}
	return x
}

func F() int { return grow(1) }
`)
	c.wantErrors(`13:23-13:30: macro grow: expansion is too large`)
}

func TestFailedExpansion(t *testing.T) {
	c := check(t, `
func F(n int) int {
	x := n
	v := inc(x)
	notNode(x)
	w := forever(x)
	return v + w + double(n)
}
`)
	c.wantErrors(
		`5:7-5:13: macro inc expands to statements, so it can't be used as an expression`,
		`6:2-6:12: macro notNode: macro notNode did not return a quoted node`,
		`7:7-7:17: macro forever: expansion is too large`,
	)
}

// A variable that shadows a macro is called like any other.
func TestShadowed(t *testing.T) {
	c := check(t, `
func F(n int) int {
	inc := func(n int) int { return n }
	return inc(n)
}
`)
	c.wantErrors()
	if def, use := c.info.Defs[c.ident(0, "inc", 0)], c.info.Uses[c.ident(0, "inc", 1)]; def == nil || def != use {
		t.Errorf("inc resolves to %v, want %v", use, def)
	}
}

// Macros are expanded everywhere in a function body.
func TestPositions(t *testing.T) {
	c := check(t, `
import "errors"

type closer struct{ n int }

func (closer) Close() error { return nil }

func two(n int) (int, error) { return n, nil }

func F(ch chan int, n int) (_ int, err error) {
	defer helper(double(n))
	go func() { ch <- double(n) }()
	for i := range double(n) {
		inc(i)
	}
	switch x := any(double(n)).(type) {
	case int:
		inc(x)
	}
	switch double(n) {
	case double(1):
		inc(n)
	}
	select {
	case ch <- double(n):
		inc(n)
	default:
		inc(n)
	}
	_ = []int{double(n), double(1): double(n)}[double(0):double(1)]
	inc(n) if double(n) > 2
	throw errors.New(double("a")) if n > 3
	with c := (closer{double(n)}) {
		inc(c.n)
	}
label:
	inc(n)
	if n < 0 {
		goto label
	}
	v := two(double(n))?
	a, b := double(v), double(v)
	return double(a) + b, nil
}
`)
	c.wantErrors()
}

func TestOverlaps(t *testing.T) {
	c := check(t, `
func F(n int) int {
	n = double(n)
	return n
}
`)
	call := c.m.x.Calls[0]
	if !c.m.Overlaps(call.Args[0].Pos(), call.Args[0].End()) {
		t.Error("argument does not overlap the call")
	}
	ret := c.files[0].Decls[0].(*ast.FuncDecl).Body.List[1]
	if c.m.Overlaps(ret.Pos(), ret.End()) {
		t.Error("other statement overlaps the call")
	}
}

// Macros run comptime functions, whose own macro calls are expanded first.
func TestComptime(t *testing.T) {
	c := check(t, `
import "strconv"

func F(s string) {
	a := parse("12")
	b := parse("x")
	_ = parse(s)
	_, _ = a, b
}

//fgo:macro
func parse(s Node) Node {
	text := Literal(s)
	if n := number(text); n >= 0 {
		return Quote(func() { Splice(n) })
	}
	return Quote(func() { Splice("bad " + strconv.Itoa(len(text))) })
}

//fgo:comptime
func number(s string) int {
	n := 0
	for _, c := range s {
		return -1 if c < '0' || c > '9'
		n = double(n)*5 + int(c-'0')
	}
	return n
}
`)
	c.wantErrors(`8:12-8:12: macro parse: argument must be a literal`)
	for name, want := range map[string]string{"a": "int", "b": "string"} {
		if obj := c.info.Defs[c.ident(0, name, 0)]; obj == nil || obj.Type().String() != want {
			t.Errorf("%s is %v, want type %s", name, obj, want)
		}
	}
}

// Errors that macros report have the range they are about.
func TestReportedErrors(t *testing.T) {
	c := check(t, "\n"+`import "comptime/ast"

//fgo:macro
func words(text ast.Node) ast.Node {
	text.ErrorRange(4, 8, "bad word")
	text.ErrorAt(2, "bad byte")
	return text
}

//fgo:macro
func outer() ast.Node { return Quote(func() { words("a template") }) }

func F(n int) {
	_ = words("a\tb word")
	_ = words(`+"`a\nb\nword`"+`)
	_ = outer()
	var s string = n
	_ = s
}
`)
	c.wantErrors(
		"16:18-16:22: bad word",
		"16:16-16:16: bad byte",
		"19:1-19:5: bad word",
		"18:1-18:1: bad byte",
		"20:6-20:13: bad word",
		"20:6-20:13: bad byte",
		"21:17-21:17: cannot use n (variable of type int) as string value in variable declaration",
	)
}

func TestHoles(t *testing.T) {
	const macros = `package p

import "comptime/ast"

//fgo:macro
func split(text ast.Node) ast.Node {
	list := Quote(func() { list })
	return ast.Call(list, text.Parts()...)
}

//fgo:macro
func double(x Node) Node { return Quote(func() { Splice(x) + Splice(x) }) }

func list(args ...any) []any { return args }
`
	for _, test := range []struct {
		body string
		want []string
	}{
		// What is only used in a hole is used.
		{"n := 1; split(`a ${n} b`)", nil},
		{"n := 1; split(`a ${double(n)} b`)", nil},
		{"double := func(s string) int { return 1 }; split(`${double(\"a\")}`)", nil},
		{"split(`a ${nosuch} b`)", []string{"2:23-2:23: undefined: nosuch"}},
		{"split(`a ${1 +} b`)", []string{"2:26-2:26: syntax error: expected operand, found '}'"}},
	} {
		c := checkFiles(t, token.NewFileSet(), importer.Default(), "package p\nfunc F() { "+test.body+" }\n", macros)
		if !slices.Equal(c.errs, test.want) {
			t.Errorf("%s: got errors %q, want %q", test.body, c.errs, test.want)
		}
	}
}

// Errors in what a macro made are reported at the macro call, or where
// ast.At put it.
func TestAt(t *testing.T) {
	c := check(t, "\n"+`import "comptime/ast"

//fgo:macro
func add(x ast.Node) ast.Node { return ast.At(x, ast.Binary("+", ast.Lit(1), ast.Lit("a"))) }

//fgo:macro
func addHere(x ast.Node) ast.Node { return ast.Binary("+", ast.Lit(1), ast.Lit("a")) }

func F(n int) {
	_ = add(   n)
	_ = addHere(   n)
}
`)
	c.wantErrors(
		`12:13-12:13: invalid operation: 1 + "a" (mismatched types untyped int and untyped string)`,
		`13:6-13:19: invalid operation: 1 + "a" (mismatched types untyped int and untyped string) (in expansion of macro addHere)`,
	)
}
