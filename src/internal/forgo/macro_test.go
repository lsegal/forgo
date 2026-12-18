// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestExpandMacros(t *testing.T) {
	const src = `package p

//fgo:macro
func twice(x Node) Node {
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

func F(n int) int {
	inc(n)
	if twice(n) > 2 {
		return twice(twice(n))
	}
	return 0
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if err := ExpandMacros(fset, []*ast.File{f}); err != nil {
		t.Fatal(err)
	}
	if len(f.Decls) != 1 {
		t.Fatalf("got %d declarations, want only F (macros removed)", len(f.Decls))
	}
	var buf strings.Builder
	if err := format.Node(&buf, fset, f.Decls[0].(*ast.FuncDecl).Body); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(strings.Fields(buf.String()), " ")
	want := "{ n++ if n+n > 2 { return n + n + (n + n) } return 0 }"
	if got != want {
		t.Errorf("expanded body:\n%s\nwant:\n%s", got, want)
	}
}

func TestExpandMacrosError(t *testing.T) {
	const src = `package p

//fgo:macro
func bad(x Node) Node {
	return 1
}

func F() { bad(1) }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	err = ExpandMacros(fset, []*ast.File{f})
	if err == nil || !strings.Contains(err.Error(), "p.go:8:12: macro bad: macro bad did not return a quoted node") {
		t.Errorf("got error %v, want a macro evaluation error", err)
	}
}

// expand expands the macros in src, a package p, returning the
// declaration of F, or the error.
func expand(t *testing.T, src string) (string, *ast.File, error) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", "package p\n"+src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if err := ExpandMacros(fset, []*ast.File{f}); err != nil {
		return "", f, err
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "F" {
			var buf strings.Builder
			if err := format.Node(&buf, token.NewFileSet(), fd.Body); err != nil {
				t.Fatal(err)
			}
			return strings.Join(strings.Fields(buf.String()), " "), f, nil
		}
	}
	t.Fatal("no func F")
	return "", nil, nil
}

func TestMacroComptime(t *testing.T) {
	const decls = `
import "strconv"

//fgo:comptime
func isNumber(s string) bool {
	return false if s == ""
	for _, c := range s {
		return false if c < '0' || c > '9'
	}
	return true
}

//fgo:macro
func parse(s Node) Node {
	text := Literal(s)
	if isNumber(text) {
		return Quote(func() { number(Splice(text)) })
	}
	return Quote(func() { word(Splice(text), Splice(len(text))) })
}

//fgo:macro
func value(x Node) Node { v := Literal(x); return Quote(func() { Splice(v) }) }

//fgo:macro
func computed(x Node) Node { return Quote(func() { f(Splice(Literal(x) == 1), Splice(strconv.Itoa(Literal(x)*2))) }) }

//fgo:macro
func countdown(n Node) Node {
	if Literal(n) == 0 {
		return Quote(func() { done() })
	}
	return Quote(func() { next(countdown(Splice(Literal(n) - 1))) })
}

//fgo:macro
func stmts(c, x Node) Node {
	s := Quote(func() { Splice(x)++ })
	if Literal(c) > 0 {
		s = Quote(func() { Splice(x)-- })
	}
	return Quote(func() { Splice(s); use(Splice(x)) })
}

//fgo:macro
func pick(x Node) Node {
	switch v := Literal(x); v {
	case "a", "b":
		return Quote(func() { early(Splice(v)) })
	default:
		return Quote(func() { late2(Splice(x)) })
	}
}

// The types in a macro's signature are placeholders, even if they exist.
type Node interface{ eval() int }

type num int

//fgo:comptime
func (n num) eval() int { return int(n) }

type sum struct{ l, r Node }

//fgo:comptime
func (s *sum) eval() int { return s.l.eval() + s.r.eval() }

type parser struct {
	text string
	pos  int
}

//fgo:comptime
func (p *parser) num() Node {
	n := 0
	for p.pos < len(p.text) && p.text[p.pos] != '+' {
		n = twice(n)*5 + int(p.text[p.pos]-'0')
		p.pos++
	}
	return num(n)
}

//fgo:comptime
func (p *parser) sum() Node {
	x := p.num()
	for p.pos < len(p.text) {
		p.pos++
		x = &sum{x, p.num()}
	}
	return x
}

//fgo:macro
func calc(s Node) Node {
	p := &parser{text: Literal(s)}
	wrap := func(n int) Node { return Quote(func() { result(Splice(n)) }) }
	return wrap(p.sum().eval())
}

// The macro call in late's body must be expanded before useLate runs it.
//
//fgo:macro
func useLate(n Node) Node { return Quote(func() { Splice(late(Literal(n))) }) }
`
	for _, test := range []struct{ body, want string }{
		{`parse("123")`, `number("123")`},
		{"parse(`a\"b`)", `word("a\"b", 3)`},
		{`parse(("12"))`, `number("12")`},
		{`value(-5)`, `-5`},
		{`value(2.0)`, `2.0`},
		{`value(-1.5e300)`, `-1.5e+300`},
		{`value("\xff\n")`, `"\xff\n"`},
		{`computed(1)`, `f(true, "2")`},
		{`countdown(2)`, `next(next(done()))`},
		{`stmts(0, x)`, `x++ use(x)`},
		{`stmts(1, x)`, `x-- use(x)`},
		{`useLate(4)`, `8`},
		{`calc("12+30+1")`, `result(43)`},
		{`pick("b")`, `early("b")`},
		{`pick("c")`, `late2("c")`},
	} {
		src := decls + "func F() { " + test.body + " }\n" + `
//fgo:macro
func twice(x Node) Node { return Quote(func() { Splice(x) + Splice(x) }) }

//fgo:comptime
func late(n int) int { return twice(n) }
`
		got, _, err := expand(t, src)
		if err != nil {
			t.Errorf("%s: %v", test.body, err)
		} else if want := "{ " + test.want + " }"; got != want {
			t.Errorf("%s expanded to %s, want %s", test.body, got, want)
		}
	}
}

func TestMacroConstants(t *testing.T) {
	const decls = `
import (
	"comptime/json"
	"fmt"
)

const size = 2

const (
	_  = iota
	KB = 1 << (10 * iota)
	MB
)

type level uint8

//fgo:comptime
func (l level) String() string { return names[l] }

const (
	low, lowBit level = iota, 1 << iota
	mid, midBit
	high, highBit
)

const names = list()

//fgo:comptime
func list() []string { return []string{"low", "mid", "high"} }

const wrapped uint8 = 200

// Macro calls in constants, one of which uses an earlier one of its group.
const (
	base    = triple(size)
	onBase  = fromBase(iota) + iota
	onBase2
)

//fgo:macro
func fromBase(x Node) Node { return Quote(func() { Splice(base*10) + Splice(x) }) }

const (
	later    = derived + 1
	derived  = scaled(size)
	greeting = fmt.Sprintf("%s-%d", "v", derived)
	letter   = 'a'
	ratio    = 7 / 2.0
)

type config struct {
	Name  string
	Ports [size]int
}

const conf = json.Unmarshal[config]("{\"Name\": \"srv\", \"Ports\": [80, 443]}")

//fgo:comptime
func scaled(n int) int { return triple(n) * size }

//fgo:macro
func triple(x Node) Node { return Quote(func() { Splice(x) * 3 }) }

//fgo:comptime
func get(name string) string {
	switch name {
	case "size":
		return fmt.Sprintf("%d", size)
	case "iota":
		return fmt.Sprintf("%d %d", KB, MB)
	case "group":
		return fmt.Sprintf("%d %d %d %d %v %v", lowBit, midBit, highBit, high, mid, names[2])
	case "typed":
		x := wrapped + wrapped
		return fmt.Sprintf("%d", x)
	case "order":
		return fmt.Sprintf("%d %d %s", later, derived, greeting)
	case "macro":
		return fmt.Sprintf("%d %d %d", base, onBase, onBase2)
	case "rune":
		r := letter
		return fmt.Sprintf("%v", r == 97)
	case "ratio":
		return fmt.Sprintf("%v", ratio)
	case "struct":
		c := conf
		return fmt.Sprintf("%s %d %d", c.Name, conf.Ports[1], len(conf.Ports))
	case "local":
		const size = 5
		return fmt.Sprintf("%d", size)
	}
	return "?"
}

//fgo:macro
func value(name Node) Node { return Quote(func() { Splice(get(Literal(name))) }) }

//fgo:macro
func direct() Node {
	if size > 1 {
		return Quote(func() { big(Splice(size), size) })
	}
	return Quote(func() { small() })
}
`
	for _, test := range []struct{ body, want string }{
		{`direct()`, `big(2, size)`},
		{`value("size")`, `"2"`},
		{`value("iota")`, `"1024 1048576"`},
		{`value("group")`, `"1 2 4 2 mid high"`},
		{`value("typed")`, `"144"`},
		{`value("order")`, `"13 12 v-12"`},
		{`value("macro")`, `"6 62 64"`},
		{`value("rune")`, `"true"`},
		{`value("ratio")`, `"3.5"`},
		{`value("struct")`, `"srv 443 2"`},
		{`value("local")`, `"5"`},
	} {
		got, _, err := expand(t, decls+"func F() { "+test.body+" }\n")
		if err != nil {
			t.Errorf("%s: %v", test.body, err)
		} else if want := "{ " + test.want + " }"; got != want {
			t.Errorf("%s expanded to %s, want %s", test.body, got, want)
		}
	}

	got, _, err := expand(t, strings.Replace(decls, "const size = 2", "const size = 1", 1)+"func F() { direct() }\n")
	if err != nil || got != "{ small() }" {
		t.Errorf("with another constant, direct() expanded to %s, %v", got, err)
	}
}

func TestMacroComptimeErrors(t *testing.T) {
	for _, test := range []struct{ src, want string }{
		{"//fgo:macro\nfunc m(x, y Node) Node { v := Literal(y); return Quote(func() { Splice(v) }) }\nfunc F(s string) { m(1, s) }",
			"p.go:4:25: macro m: argument must be a literal"},
		{"//fgo:macro\nfunc m(x Node) Node { return Quote(func() { m(Splice(x)) }) }\nfunc F() { m(1) }",
			"macro m: expansion nested too deeply"},
		{"//fgo:macro\nfunc m(x Node) Node { v := Literal(x) + 1; return Quote(func() { Splice(v) }) }\nfunc F() { m(\"a\") }",
			`p.go:4:12: macro m: forgo: mismatched operands in comptime evaluation`},
		{"//fgo:macro\nfunc m(x Node) Node { v := !Literal(x); return Quote(func() { Splice(v) }) }\nfunc F() { m(1) }",
			"p.go:4:12: macro m: forgo: unsupported unary operator"},
		{"//fgo:comptime\nfunc c(n int) int { return n }\n//fgo:macro\nfunc m(x Node) Node { v := c(x); return Quote(func() { Splice(v) }) }\nfunc F() { m(1) }",
			"p.go:6:12: macro m: forgo: cannot pass unevaluated syntax to comptime function c"},
		{"//fgo:comptime\nfunc c(n int) int { return m(1) }\n//fgo:macro\nfunc m(x Node) Node { v := c(Literal(x)); return Quote(func() { Splice(v) }) }\nfunc F() { m(1) }",
			"p.go:3:28: macro m: forgo: cannot call c while expanding a macro call in its own body"},
		{"//fgo:macro\nfunc m(x Node) Node { v := []int{1}; return Quote(func() { Splice(v) }) }\nfunc F() { m(1) }",
			"p.go:4:12: macro m: forgo: cannot splice this value"},
		{"const a = b\nconst b = a + 1\n//fgo:macro\nfunc m() Node { v := a; return Quote(func() { Splice(v) }) }\nfunc F() { m() }",
			"p.go:6:12: macro m: forgo: constant a depends on itself"},
		{"const k = c()\n//fgo:comptime\nfunc c() int { return k }\n//fgo:macro\nfunc m() Node { v := k; return Quote(func() { Splice(v) }) }\nfunc F() { m() }",
			"p.go:7:12: macro m: forgo: constant k depends on itself"},
		{"const k = c()\n//fgo:macro\nfunc m() Node { v := k; return Quote(func() { Splice(v) }) }\nfunc F() { m() }\n//fgo:comptime\nfunc c() int { return m() }",
			"p.go:7:23: macro m: forgo: constant k depends on itself"},
		{"const k = c()\n//fgo:comptime\nfunc c() int { return m() }\n//fgo:macro\nfunc m() Node { v := k; return Quote(func() { Splice(v) }) }",
			"p.go:4:23: macro m: forgo: cannot call c while expanding a macro call in its own body"},
		{"const k = m()\n//fgo:macro\nfunc m() Node { v := k; return Quote(func() { Splice(v) }) }",
			"p.go:2:11: macro m: forgo: cannot use constant k while expanding a macro call in its own declaration"},
		{"//fgo:macro\nfunc m() Node { v := k; return Quote(func() { Splice(v) }) }\nfunc F() { m() }\nconst k = 1 + m()",
			"p.go:5:15: macro m: forgo: cannot use constant k while expanding a macro call in its own declaration"},
		{"const k = &struct{}{}\n//fgo:macro\nfunc m() Node { v := k; return Quote(func() { Splice(v) }) }\nfunc F() { m() }",
			"macro m: forgo: a pointer cannot be part of a constant"},
		{"const a, k = 1\n//fgo:macro\nfunc m() Node { v := k; return Quote(func() { Splice(v) }) }\nfunc F() { m() }",
			"macro m: forgo: missing init expr for constant k"},
		{"var k = 1\n//fgo:macro\nfunc m() Node { v := k; return Quote(func() { Splice(v) }) }\nfunc F() { m() }",
			"macro m: forgo: undefined: k"},
		{"import \"fmt\"\n//fgo:macro\nfunc m() Node { v := fmt.x; return Quote(func() { Splice(v) }) }\nfunc F() { m() }",
			"macro m: forgo: name x not exported by package fmt"},
	} {
		_, _, err := expand(t, test.src)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s\ngot error %v, want %q", test.src, err, test.want)
		}
	}
}

func TestMacroImports(t *testing.T) {
	_, f, err := expand(t, `
import (
	"errors"
	"os"
	"strconv"
	"unused"
)

//fgo:macro
func m(x Node) Node {
	if Literal(x) == 0 {
		return Quote(func() { errors.New("zero") })
	}
	return Quote(func() { os.Exit(Splice(len(strconv.Itoa(Literal(x))))) })
}

func F() (err error) {
	m(1)
	throw "x"
}
`)
	if err != nil {
		t.Fatal(err)
	}
	for i, used := range []bool{true, true, true, false} {
		imp := f.Imports[i]
		if got := ImportUsed(imp); got != used {
			t.Errorf("import %s used by macros: %v, want %v", imp.Path.Value, got, used)
		}
	}
}

func TestMacroErrors(t *testing.T) {
	const decls = `import "comptime/ast"
//fgo:comptime
func c(n ast.Node, offset int) { n.ErrorAt(offset, "at") }
//fgo:macro
func m(x, i ast.Node) ast.Node { x.Error("whole"); c(x, i.IntValue()); x.ErrorRange(0, 1, "range"); return ast.None() }

`
	// The calls are on line 8. Errors are sorted by position.
	for _, test := range []struct{ call, want string }{
		{"m(\"a\\tbc\", 2)", "8:11-8:18: whole 8:12-8:13: range 8:15: at"},
		{"m(`a\nb\n cd`, 5)", "8:11-10:5: whole 8:12-8:13: range 10:2: at"},
		{"m(`a\r\nb\r\n cd`, 5)", "8:11-10:5: whole 8:12-8:13: range 10:2: at"},
		{"m((\"abc\"), 3)", "8:11-8:18: whole 8:13-8:14: range 8:16: at"},
		{"m(\"a\", 0) + m(\"b\", 9)", "8:11-8:14: whole 8:12: at 8:12-8:13: range 8:23-8:26: whole"},
	} {
		_, f, err := expand(t, decls+"var _ = "+test.call+"\nfunc F() {}")
		errs, ok := err.(MacroErrors)
		if !ok {
			t.Errorf("%q: got error %v, want MacroErrors", test.call, err)
			continue
		}
		var got []string
		for _, e := range errs {
			pos := e.Fset.Position(e.Pos)
			s := fmt.Sprintf("%d:%d", pos.Line, pos.Column)
			if e.End.IsValid() {
				end := e.Fset.Position(e.End)
				s += fmt.Sprintf("-%d:%d", end.Line, end.Column)
			}
			got = append(got, s+": "+e.Msg)
		}
		if got := strings.Join(got, " "); got != test.want {
			t.Errorf("%q: got errors %s, want %s", test.call, got, test.want)
		}
		// The call is gone, so that type checking does not fail on it.
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "m" {
				t.Errorf("%q: the call is still there", test.call)
			}
			return true
		})
	}
}

func TestExpandMacrosRecursive(t *testing.T) {
	const src = `package p

//fgo:macro
func forever(x Node) Node {
	return Quote(func() {
		forever(Splice(x))
	})
}

func F() { forever(1) }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	err = ExpandMacros(fset, []*ast.File{f})
	if err == nil || !strings.Contains(err.Error(), "macro forever: expansion nested too deeply") {
		t.Errorf("got error %v, want one about nesting", err)
	}
}
