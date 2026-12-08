// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package macrotypes

import (
	"go/types"
	"slices"
	"testing"
)

const typedMacros = `
import "comptime/ast"

// pair returns a struct with x and its type's name.
//
//fgo:macro typed
func pair(x ast.Node) ast.Node {
	t := x.Type().Default()
	row := ast.Ident("row")
	ast.Declare(ast.TypeDecl(row, ast.StructType(
		ast.Field(ast.Ident("Value"), t.Node()), ast.Field(ast.Ident("Type"), ast.Ident("string")))))
	return ast.Composite(row, x, ast.Lit(t.String()))
}

//fgo:macro typed
func value(x ast.Node) ast.Node { return ast.Selector(x, ast.Ident("Value")) }

//fgo:macro typed
func show(x ast.Node) ast.Node { return Quote(func() { println(Splice(x)) }) }

//fgo:macro typed
func text(x ast.Node) ast.Node {
	if x.Type().Default().Kind() != "string" {
		x.Error("want a string, not " + x.Type().String())
	}
	return x
}

// hole returns the expression in the string s, which has to be a string.
//
//fgo:macro typed
func hole(s ast.Node) ast.Node {
	parts := s.Parts()
	if !parts[1].AssignableTo(ast.Ident("string").Type()) {
		parts[1].Error("not a string")
	}
	if w := parts[0].StringValue(); w != "" {
		parts[0].ErrorRange(0, len(w), "unexpected " + w)
	}
	return parts[1]
}
`

// callTypes returns the types of the macro calls in the source.
func (c *checked) callTypes() []string {
	var list []string
	for _, call := range c.m.x.Calls {
		typ := "none"
		if tv, ok := c.info.Types[call]; ok {
			typ = types.TypeString(tv.Type.Underlying(), types.RelativeTo(c.pkg))
		}
		list = append(list, macroName(call)+" "+typ)
	}
	return list
}

func TestTypedMacros(t *testing.T) {
	c := check(t, typedMacros+`
var a = pair(1)

func f(s []string) (string, int) {
	p := pair(s)
	q := value(pair(p.Value[0]))
	show(q)
	for _, x := range s {
		q += hole("${x}") + double(text(x))
	}
	return q, helper(a.Value)
}
`)
	if len(c.errs) > 0 {
		t.Errorf("errors: %q", c.errs)
	}
	want := []string{
		"pair struct{Value int; Type string}",
		"pair struct{Value []string; Type string}",
		"value string", "pair struct{Value string; Type string}",
		"show none",
		"hole string", "double string", "text string",
	}
	if got := c.callTypes(); !slices.Equal(got, want) {
		t.Errorf("types of calls:\n got %q\nwant %q", got, want)
	}
	// The variables have objects, and are used.
	for name, uses := range map[string]int{"q": 4, "s": 3} {
		for i := range uses {
			if id := c.ident(0, name, i); c.info.ObjectOf(id) == nil {
				t.Errorf("no object for %s at %v", name, c.fset.Position(id.Pos()))
			}
		}
	}
}

func TestTypedMacroErrors(t *testing.T) {
	c := check(t, typedMacros+`
func f(n int) {
	x := text(n)
	_ = x.Field + text(nope)
	show(double(undefined))
	_ = hole("a\n b${n}")
	_ = pair(n).Nope
	_ = text(text(n))
	var s string = n
}

var loop = pair(loop)
`)
	c.wantErrors(
		"45:12-45:13: want a string, not int",
		"48:19-48:20: not a string",
		"48:12-48:17: unexpected a\n b",
		"50:16-50:17: want a string, not int",
		"46:21-46:21: undefined: nope",
		"47:14-47:14: undefined: undefined",
		"49:14-49:14: _row_1{…}.Nope undefined (type _row_1 has no field or method Nope)",
		"51:17-51:17: cannot use n (variable of type int) as string value in variable declaration",
		"51:6-51:6: declared and not used: s",
		"54:5-54:5: initialization cycle: loop refers to itself",
	)
}

// Code that is being edited must not bring the expander down.
func TestTypedMacroIncomplete(t *testing.T) {
	for _, src := range []string{
		"var a = pair()",
		"var a = pair(1, 2)",
		"func f() { pair; text(; }",
		"func f() { x := hole(\"${\") }",
		"func f() { x := hole(y); y := hole(x) }",
		"func f(x T) { text(x.) }",
		"type T struct { f [len(pair(T{}).Type)]int }",
	} {
		t.Run(src, func(t *testing.T) {
			checkAnyway(t, typedMacros+src)
		})
	}
}
