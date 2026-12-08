// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"errors"
	"fmt"
	"internal/fgoeval"
	"strings"
	"testing"

	"cmd/compile/internal/syntax"
)

// evalMacro parses decls, which declare macro m and comptime functions,
// and returns what the macro call expands to. (Expansion of whole packages
// is tested by cmd/go's build_fgo_macro_comptime script.)
func evalMacro(t *testing.T, decls, call string) (string, error) {
	t.Helper()
	src := "package p\n" + decls + "\nvar _ = " + call
	f, err := syntax.Parse(syntax.NewFileBase("x.go"), strings.NewReader(src), nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	in := &Interp{Funcs: map[string]*syntax.FuncDecl{}}
	var macro *syntax.FuncDecl
	var args []syntax.Node
	for _, d := range f.DeclList {
		switch d := d.(type) {
		case *syntax.FuncDecl:
			if d.Name.Value == "m" {
				macro = d
			} else {
				in.Funcs[d.Name.Value] = d
			}
		case *syntax.VarDecl:
			for _, a := range d.Values.(*syntax.CallExpr).ArgList {
				args = append(args, a)
			}
		}
	}
	n, err := in.EvalMacro(macro, macro, args)
	if err != nil {
		return "", err
	}
	return syntax.String(n), nil
}

func TestMacroComptime(t *testing.T) {
	const parse = `
func isNumber(s string) bool {
	return false if s == ""
	for _, c := range s {
		return false if c < '0' || c > '9'
	}
	return true
}
func m(s Node) Node {
	text := Literal(s)
	if isNumber(text) {
		return Quote(func() { number(Splice(text)) })
	}
	return Quote(func() { word(Splice(text), Splice(len(text))) })
}`
	const value = `func m(x Node) Node { v := Literal(x); return Quote(func() { Splice(v) }) }`
	for _, test := range []struct{ decls, call, want string }{
		{parse, `m("123")`, `number("123")`},
		{parse, "m(`a\"b`)", `word("a\"b", 3)`},
		{parse, `m(("12"))`, `number("12")`},
		{value, `m(-5)`, `-5`},
		{value, `m(2.0)`, `2.0`},
		{value, `m(-1.5e300)`, `-1.5e+300`},
		{value, `m("\xff\n")`, `"\xff\n"`},
		{`func m(x Node) Node { return Quote(func() { f(Splice(Literal(x) == 1), Splice(strconv.Itoa(Literal(x)*2))) }) }`, `m(1)`, `f(.true, "2")`},
		// Literal and Quote are only builtins in macros.
		{`func Literal(s string) string { return s + "!" }
func quoted(s string) string { return Literal(s) }
func m(x Node) Node { return Quote(func() { f(Splice(x), Splice(quoted("a"))) }) }`, `m(y)`, `f(y, "a!")`},
		{`func m(x Node) Node { s := Quote(func() { Splice(x)++ }); return Quote(func() { if c { Splice(s) } }) }`, `m(y)`, "if c { y++ }"},
	} {
		got, err := evalMacro(t, test.decls, test.call)
		if err != nil {
			t.Errorf("%s: %v", test.call, err)
		} else if got = strings.Join(strings.Fields(got), " "); got != test.want {
			t.Errorf("%s expanded to %s, want %s", test.call, got, test.want)
		}
	}
}

func TestMacroComptimeErrors(t *testing.T) {
	for _, test := range []struct{ decls, call, want string }{
		{`func m(x Node) Node { v := Literal(x) + 1; return Quote(func() { Splice(v) }) }`, `m("a")`, "mismatched operands in comptime evaluation"},
		{`func m(x Node) Node { v := !Literal(x); return Quote(func() { Splice(v) }) }`, `m(1)`, "unsupported unary operator"},
		{`func c(n int) int { return n }
func m(x Node) Node { v := c(x); return Quote(func() { Splice(v) }) }`, `m(1)`, "cannot pass unevaluated syntax to comptime function c"},
		{`func m(x Node) Node { v := []int{1}; return Quote(func() { Splice(v) }) }`, `m(1)`, "cannot splice this value"},
		{`func m(x Node) Node { v := x + 1; return v }`, `m(1)`, "operand is unevaluated syntax"},
	} {
		_, err := evalMacro(t, test.decls, test.call)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got error %v, want %q", test.decls, err, test.want)
		}
	}

	// A non-literal is reported where it is, not at the call.
	_, err := evalMacro(t, `func m(x, y Node) Node { v := Literal(y); return Quote(func() { Splice(v) }) }`, `m(1, a+b)`)
	var ae *fgoeval.ArgError
	if !errors.As(err, &ae) {
		t.Fatalf("got error %v, want an ArgError", err)
	}
	pos := syntax.StartPos(ae.Node.(syntax.Node))
	if line, col := pos.Line(), pos.Col(); line != 3 || col != 14 {
		t.Errorf("error at %d:%d, want 3:14", line, col)
	}
}

func TestMacroDiags(t *testing.T) {
	// The calls are on line 7.
	const decls = `
func c(n ast.Node, offset int) { n.ErrorAt(offset, "at") }
func m(x, i ast.Node) ast.Node { x.Error("whole"); c(x, i.IntValue()); x.ErrorRange(0, 1, "range"); return ast.None() }

`
	for _, test := range []struct {
		call string
		want string
	}{
		{"m(\"a\\tbc\", 2)", "7:11: whole 7:15: at 7:12: range"},
		{"m(`a\nb\n cd`, 5)", "7:11: whole 9:2: at 7:12: range"},
		{"m(`a\r\nb\r\n cd`, 5)", "7:11: whole 9:2: at 7:12: range"},
		{"m((\"abc\"), 3)", "7:11: whole 7:16: at 7:13: range"},
	} {
		_, err := evalMacro(t, decls, test.call)
		diags, ok := err.(fgoeval.Diags)
		if !ok {
			t.Errorf("%s: got error %v, want reported ones", test.call, err)
			continue
		}
		var got []string
		for _, d := range diags {
			pos := d.Pos.(syntax.Pos)
			got = append(got, fmt.Sprintf("%d:%d: %s", pos.Line(), pos.Col(), d.Msg))
		}
		if got := strings.Join(got, " "); got != test.want {
			t.Errorf("%q: got errors %s, want %s", test.call, got, test.want)
		}
	}
}
