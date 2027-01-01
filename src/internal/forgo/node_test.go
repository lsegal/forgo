// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/doc"
	"go/format"
	"go/parser"
	"go/token"
	"internal/fgoeval"
	"internal/testenv"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// expandAll returns package p with declarations src and its macros expanded.
func expandAll(t *testing.T, src string) (string, error) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "dir/p.go", `package p; import "comptime/ast"`+"\n"+src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if err := ExpandMacros(fset, []*ast.File{f}); err != nil {
		return "", err
	}
	var out []string
	for _, d := range f.Decls[1:] {
		var buf bytes.Buffer
		if err := format.Node(&buf, token.NewFileSet(), d); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Join(strings.Fields(buf.String()), " "))
	}
	return strings.Join(out, "; "), nil
}

func TestHygiene(t *testing.T) {
	for _, test := range []struct{ name, macro, src, want string }{
		{"local", `func m(x Node) Node { return Quote(func() { tmp := Splice(x); use(tmp) }) }`,
			`func F(tmp int) { m(tmp); m(tmp) }`,
			`func F(tmp int) { _tmp_1 := tmp; use(_tmp_1); _tmp_2 := tmp; use(_tmp_2) }`},
		{"taken", `func m(x Node) Node { return Quote(func() { tmp := Splice(x); use(tmp) }) }`,
			`func F(_tmp_1 int) { m(_tmp_1) }`,
			`func F(_tmp_1 int) { _tmp_2 := _tmp_1; use(_tmp_2) }`},
		{"before", `func m() Node { return Quote(func() { use(a); a := a; { a := a; use(a) }; use(a) }) }`,
			`func F() { m() }`,
			`func F() { use(a); _a_1 := a; { _a_2 := _a_1; use(_a_2) }; use(_a_1) }`},
		{"redeclare", `func m() Node { return Quote(func() { a, err := f(); b, err := f(); use(a, b, err) }) }`,
			`func F() { m() }`,
			`func F() { _a_1, _err_1 := f(); _b_1, _err_1 := f(); use(_a_1, _b_1, _err_1) }`},
		{"function", `func m(x Node) Node { return Quote(func() { func(a int) (b int) { a, c := a, b; return a + c + Splice(x) } }) }`,
			`var F = m(a)`,
			`var F = func(_a_1 int) (_b_1 int) { _a_1, _c_1 := _a_1, _b_1; return _a_1 + _c_1 + a }`},
		{"selector", `func m() Node { return Quote(func() { a := p.a; use(a.a, T{a: a}, []T{{a: a}}, map[string]int{a: 1}, M{(a): 1}) }) }`,
			`func F() { m() }`,
			`func F() { _a_1 := p.a; use(_a_1.a, T{a: _a_1}, []T{{a: _a_1}}, map[string]int{_a_1: 1}, M{(_a_1): 1}) }`},
		{"own type", `func m() Node { return Quote(func() { type T map[string]int; a := ""; use(T{a: 1}) }) }`,
			`func F() { m() }`,
			`func F() { type _T_1 map[string]int; _a_1 := ""; use(_T_1{_a_1: 1}) }`},
		{"label", `func m() Node { return Quote(func() { L: for { break L } }) }`,
			`func F() { L: for { m(); break L } }`,
			`func F() { L: for { _L_1: for { break _L_1 }; break L } }`},
		{"caller", `func m(x Node) Node { return ast.Assign(":=", []ast.Node{x, ast.CallerIdent("b"), ast.Ident("c")}, []ast.Node{ast.Ident("b")}) }`,
			`func F() { m(a) }`,
			`func F() { a, b, _c_1 := b }`},
		{"nested", `func m(x Node) Node { return Quote(func() { func(a int) int { return a }(Splice(x)) }) }`,
			`var F = m(m(a))`,
			`var F = func(_a_1 int) int { return _a_1 }(func(_a_2 int) int { return _a_2 }(a))`},
		{"shared", `func m() Node { a := Quote(func() { x := 1 }); return ast.Block(ast.Block(a, a), a) }`,
			`func F() { m() }`,
			`func F() { { _x_1 := 1; _x_1 := 1 }; _x_2 := 1 }`},
		{"declare", `func m(f Node) Node {
	ast.Declare(Quote(func() { type T struct { n int; next *T } }))
	ast.Declare(ast.MethodDecl(ast.Field(ast.Ident("t"), ast.PointerType(ast.Ident("T"))), ast.Ident("T"), ast.FuncType(nil, nil), ast.Call(ast.Ident("g"), ast.Ident("t"))))
	ast.Declare(ast.FuncDecl(ast.Ident("g"), ast.FuncType([]ast.Node{ast.Field(ast.Ident("T"), ast.PointerType(ast.Ident("T")))}, nil), ast.Call(f, ast.Ident("T"))))
	ast.Declare(ast.FuncDecl(ast.Ident("init"), ast.FuncType(nil, nil), ast.Block()))
	return ast.Ident("T")
}`,
			`var F, T = m(g), m(h)`,
			`var F, T = _T_1, _T_3; ` +
				`type _T_1 struct { n int next *_T_1 }; func (_t_1 *_T_1) T() { _g_1(_t_1) }; func _g_1(_T_2 *_T_1) { g(_T_2) }; func init() { }; ` +
				`type _T_3 struct { n int next *_T_3 }; func (_t_2 *_T_3) T() { _g_2(_t_2) }; func _g_2(_T_4 *_T_3) { h(_T_4) }; func init() { }`},
		{"generic", `func m() Node {
	T := ast.Ident("T")
	K := ast.Ident("K")
	ast.Declare(ast.GenericType(T, []ast.Node{ast.Field(K, ast.Ident("any"))}, ast.SliceType(K)))
	ast.Declare(ast.MethodDecl(ast.Field(ast.None(), ast.Index(T, K)), ast.Ident("F"), ast.FuncType(nil, []ast.Node{ast.Field(ast.None(), K)}), ast.Call(ast.Ident("panic"), ast.Lit(0))))
	return ast.Index(T, K)
}`,
			`var F = m()`,
			`var F = _T_1[K]; type _T_1[_K_1 any] []_K_1; func (_T_1[_K_2]) F() _K_2 { panic(0) }`},
	} {
		got, err := expandAll(t, "//fgo:macro\n"+test.macro+"\n\n"+test.src)
		if err != nil {
			t.Errorf("%s: %v", test.name, err)
			continue
		}
		// Statements on lines of their own have no semicolons.
		norm := func(s string) string { return strings.Join(strings.Fields(strings.ReplaceAll(s, ";", "")), " ") }
		if norm(got) != norm(test.want) {
			t.Errorf("%s:\n got %s\nwant %s", test.name, got, test.want)
		}
	}
}

// TestNodeRoundTrip checks that converting syntax to nodes and back, and
// taking it apart and building it again, changes nothing.
func TestNodeRoundTrip(t *testing.T) {
	const src = `package p

func F[T any, U ~int | string](a, b int, c ...string) (x T, err error) {
	var v, w = 1, 2.5
	var (
		u uint
		z *int
	)
	const (
		c0 = iota
		c1
	)
	type (
		A = []int
		B[P any] struct {
			X  int "tag"
			P1   P
			*A
		}
		I interface {
			m(int) string
			error
		}
	)
	v, w = w, v
	v += 1
	v &^= 2
	v++
	w--
	ch <- <-in
	f(a, b...)
	go f()
	defer func() { recover() }()
	if x := f(); x > 1 {
		return
	} else if !ok {
		return x, nil
	} else {
		goto L
	}
L:
	for i := 0; i < 10; i++ {
		continue L
	}
	for {
		break
	}
	for range 10 {
	}
	for k, v = range m {
	}
	for k := range m {
	}
	switch x := 1; x {
	case 1, 2:
		fallthrough
	default:
	}
	switch {
	}
	switch y := x.(type) {
	case int, *T:
	}
	switch x.(type) {
	}
	select {
	case x := <-ch:
	case ch <- 1:
	default:
	}
	_ = a[1:2:3]
	_ = a[:]
	_ = x.(int)
	_ = g[int, string](-1, 'a', 1i, "s", &T{1, K: 2}, [...]int{1}, [3]int{}, map[string][]int{"a": {1}})
	_ = func(chan int, <-chan int, chan<- int) {}
	_ = (a + b) * c.d
	_ = *p
	return x, nil if bad
	throw "x"
	with f := open()? {
	}
	{
	}
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	body := f.Decls[0].(*ast.FuncDecl).Body
	print := func(n ast.Node) string {
		var buf bytes.Buffer
		if err := format.Node(&buf, token.NewFileSet(), n); err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(buf.String()), " ")
	}
	want := print(body)
	n := toNode(body)
	if got := print(fromNode{new(Interp)}.stmt(n)); got != want {
		t.Errorf("round trip:\n got %s\nwant %s", got, want)
	}

	// Without the original nodes, as if built from scratch.
	var check func(n *fgoeval.Syntax)
	check = func(n *fgoeval.Syntax) {
		if n == nil {
			return
		}
		if n.Kind == fgoeval.KindOther {
			t.Errorf("%T has no kind", n.Src)
		}
		if n.Kind != fgoeval.KindDeclStmt { // which only its source tells to have parentheses
			n.Src = nil
		}
		for _, k := range n.Kids {
			check(k)
		}
	}
	check(n)
	if got := print(fromNode{new(Interp)}.stmt(n)); got != want {
		t.Errorf("rebuilt:\n got %s\nwant %s", got, want)
	}
}

func TestNodeMethods(t *testing.T) {
	got, err := expandAll(t, `
//fgo:comptime
func count(n ast.Node) int {
	total := 1
	for _, c := range n.Children() {
		total += count(c)
	}
	return total
}

//fgo:comptime
func first(list []ast.Node, kind string) ast.Node {
	for _, n := range list {
		if n.Kind() == kind {
			return n
		}
	}
	return ast.None()
}

//fgo:macro
func m(list ...Node) Node {
	b := first(list, ast.KindBinary)
	missing := first(list, ast.KindReturn)
	id := b.Children()[0]
	return ast.Call(ast.Ident("f"), ast.Lit(count(b)), ast.Lit(b.Op()), ast.Lit(id.Name()), ast.Lit(b.Children()[1].IntValue()),
		ast.Lit(b.File()), ast.Lit(b.Line()), ast.Lit(b.Column()), ast.Lit(missing.Kind() == ast.KindNone), ast.Lit(len(list)))
}

var F = m(1,
	x + 2)
`)
	if err != nil {
		t.Fatal(err)
	}
	if want := `var F = f(3, "+", "x", 2, "p.go", 32, 2, true, 2)`; !strings.Contains(got, want) {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Comptime code can keep nodes in variables, structs and closures.
func TestNodeValues(t *testing.T) {
	got, err := expandAll(t, `
type builder struct {
	stmts []ast.Node
	last  ast.Node
}

//fgo:comptime
func (b *builder) add(list ...ast.Node) {
	b.stmts = append(b.stmts, list...)
	b.last = list[len(list)-1]
}

//fgo:comptime
func each(list []ast.Node, f func(ast.Node) ast.Node) []ast.Node {
	out := make([]ast.Node, len(list))
	for i, n := range list {
		out[i] = f(n)
	}
	return out
}

//fgo:macro
func m(list ...Node) Node {
	b := &builder{}
	empty := b.last.Kind()
	f, calls := ast.Ident("f"), 0
	b.add(each(list, func(n ast.Node) ast.Node {
		calls++
		return ast.Call(f, n, ast.Lit(calls))
	})...)
	b.add(ast.Return(b.last, ast.Lit(empty)))
	return ast.Block(b.stmts...)
}

func F() { m(x, y) }
`)
	if err != nil {
		t.Fatal(err)
	}
	if want := `func F() { f(x, 1) f(y, 2) return f(y, 2), "None" }`; !strings.Contains(got, want) {
		t.Errorf("got %s, want %s", got, want)
	}
}

// Comptime functions can tell literals, and kinds of nodes, apart.
func TestNodeSwitch(t *testing.T) {
	got, err := expandAll(t, `
//fgo:comptime
func describe(n ast.Node) string {
	switch n.Kind() {
	case ast.KindLiteral, ast.KindUnary:
		v := n.Value()
		switch v := v.(type) {
		case string:
			return "string " + v
		case int:
			return "int"
		}
		_, ok := n.Value().(float64)
		return "float" if ok
	case ast.KindIdent:
		return n.Name()
	}
	return "other"
}

//fgo:macro
func m(list ...Node) Node {
	var out []ast.Node
	for _, n := range list {
		out = append(out, ast.Lit(describe(n)))
	}
	return ast.Call(ast.Ident("f"), out...)
}

var F = m("a", -1, 2.5, x, f())
`)
	if err != nil {
		t.Fatal(err)
	}
	if want := `var F = f("string a", "int", "float", "x", "other")`; !strings.Contains(got, want) {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestNodeErrors(t *testing.T) {
	for _, test := range []struct{ expr, want string }{
		{`ast.Nosuch()`, "undefined: ast.Nosuch"},
		{`ast.Ident("a b")`, `"a b" is not an identifier`},
		{`ast.Ident("func")`, `"func" is not an identifier`},
		{`ast.Binary("+", x)`, "not enough arguments for ast.Binary"},
		{`ast.Paren(x, x)`, "too many arguments for ast.Paren"},
		{`ast.Binary("!", x, x)`, `invalid operator "!"`},
		{`ast.Paren(1)`, "use ast.Lit for a literal"},
		{`ast.Paren(ast.None())`, "cannot use None as expression"},
		{`ast.Go(x)`, "a call is needed"},
		{`ast.Index(x)`, "an index is needed"},
		{`ast.FuncLit(x, x)`, "cannot use a node of kind Ident as function type"},
		{`ast.Block(ast.FuncDecl(x, ast.FuncType(nil, nil), x))`, "cannot use a node of kind FuncDecl as statement"},
		{`ast.Assign(":=", []ast.Node{ast.Lit(1)}, []ast.Node{x})`, "cannot use a node of kind Literal as identifier"},
		{`ast.If(ast.Return(), x, x, ast.None())`, "simple statement is needed"},
		{`ast.Field(x, x)`, "statement is needed"},
		{`ast.None()`, "did not return a quoted node"},
		{`x.Nosuch()`, "has no method Nosuch"},
		{`ast.Lit(x.IntValue())`, "dir/p.go:5:11: macro m: argument must be an integer literal"},
		{`Quote(func() { f(Splice(ast.Return())) })`, "cannot splice a statement where an expression is needed"},
		{`ast.At(x)`, "ast.At takes 2 argument(s), not 1"},
		{`ast.At(ast.None(), x)`, "ast.At: cannot use None as the position"},
		{`ast.At(x, 1)`, "use ast.Lit for a literal"},
	} {
		_, err := expandAll(t, "\n//fgo:macro\nfunc m(x Node) Node { return "+test.expr+" }\nvar F = m(y)\n")
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got error %v, want %q", test.expr, err, test.want)
		}
	}
}

// TestNodeAt checks that ast.At puts the nodes the macro made at the start of
// another node, and leaves those from the arguments where they are.
func TestNodeAt(t *testing.T) {
	src := `package p

import "comptime/ast"

//fgo:macro
func m(x, y Node) Node {
	made := ast.Binary("+", ast.Call(ast.Ident("f")), x)
	return ast.Binary("*", ast.At(y, made), made)
}

var F = m(a,
	b + c)
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "dir/p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if err := ExpandMacros(fset, []*ast.File{f}); err != nil {
		t.Fatal(err)
	}
	var mul *ast.BinaryExpr
	ast.Inspect(f, func(n ast.Node) bool {
		if b, ok := n.(*ast.BinaryExpr); ok && b.Op == token.MUL {
			mul = b
		}
		return true
	})
	if mul == nil {
		t.Fatal("no expansion")
	}
	pos := func(n ast.Node) string {
		p := fset.Position(n.Pos())
		return fmt.Sprintf("%d:%d", p.Line, p.Column)
	}
	at, made := mul.X.(*ast.BinaryExpr), mul.Y.(*ast.BinaryExpr)
	call := at.X.(*ast.CallExpr)
	for _, test := range []struct {
		what string
		n    ast.Node
		want string
	}{
		{"placed call", call, "12:2"},
		{"placed identifier", call.Fun, "12:2"},
		{"argument in placed node", at.Y, "11:11"},
		{"node made where it was", made.X, "7:35"},
		{"argument in made node", made.Y, "11:11"},
	} {
		if got := pos(test.n); got != test.want {
			t.Errorf("%s: at %s, want %s", test.what, got, test.want)
		}
	}
	if got := fset.Position(at.OpPos); got.Line != 12 {
		t.Errorf("placed operator at %v, want line 12", got)
	}
}

// TestNodeAPI checks that comptime/ast declares what fgoeval implements.
func TestNodeAPI(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filepath.Join(testenv.GOROOT(t), "src/comptime/ast/ast.go"), nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := doc.NewFromFiles(fset, []*ast.File{f}, "comptime/ast")
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string]bool{}
	declared := pkg.Funcs
	for _, t := range pkg.Types {
		declared = append(declared, t.Funcs...)
	}
	for _, fn := range declared {
		funcs[fn.Name] = true
		if !slices.Contains(fgoeval.NodeFuncs(), fn.Name) {
			t.Errorf("ast.%s is not implemented", fn.Name)
		}
	}
	for _, name := range fgoeval.NodeFuncs() {
		if !funcs[name] {
			t.Errorf("ast.%s is implemented but not declared", name)
		}
	}
	for _, name := range pkg.Consts[0].Names {
		if v, ok := fgoeval.NodeConst(name); !ok {
			t.Errorf("ast.%s is not implemented", name)
		} else if want := `"` + strings.TrimPrefix(name, "Kind") + `"`; v.ExactString() != want {
			t.Errorf("ast.%s = %s, want %s", name, v, want)
		}
	}
}
