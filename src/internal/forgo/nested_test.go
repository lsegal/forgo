// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// TestPartsNested checks where errors in string literals that are in holes of
// others are. The compiler's are in cmd/go's build_fgo_macro_parts test.
func TestPartsNested(t *testing.T) {
	const macros = `package p
//fgo:macro
func m(x Node) Node { return x.Parts()[1] }
//fgo:macro
func find(x Node) Node {
	s := x.StringValue()
	for i := 0; i < len(s); i++ {
		for j := i; j < len(s); j++ {
			if s[i] == '<' && s[j] == '>' { x.ErrorRange(i, j+1, "range") }
		}
	}
	return x
}
//fgo:macro
func texts(x Node) Node {
	for i, p := range x.Parts() {
		if i%2 == 0 { p.ErrorRange(0, len(p.StringValue()), "range") }
	}
	return x
}
//fgo:macro
func made(x Node) Node { return Quote(func() { m(Splice("${[]any{find(\"<\"), find(\"  <a>\"), find(\"<b>\")}}")) }) }
var _ = `
	expand := func(call string) (*token.FileSet, MacroErrors) {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p.go", macros+call, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		var errs MacroErrors
		if err := ExpandMacros(fset, []*ast.File{f}); !errors.As(err, &errs) {
			t.Errorf("%s: got error %v, want MacroErrors", call, err)
		}
		return fset, errs
	}
	for _, test := range []struct{ call, want string }{
		{"m(`${find(\"\\t<a>\")}`)", "<a>"},
		{"m(`\n${find(\"\\t<a>\")}`)", "<a>"},
		{`m("${find(\"\\t\\\"<\\x41\\x3e\")}")`, `<\\x41\\x3e`},
		{`m("${find(\"\\t\\x3ca\\x3e\")}")`, `\\x3ca\\x3e`},
		{`m("\x41${find(\"<\\\\>\")}")`, `<\\\\>`},
		{"m(\"${find(`\\r\\n\\\"<a\\r\\nb>`)}\")", `<a\r\nb>`},
		{"m(`${m(\"${find(\\\"\\\\t<a>\\\")}\")}`)", `<a>`},
		{`m("${m(\"\\t${find(\\\"\\\\t<\\\\\\\">\\\")}\")}")`, `<\\\\\\\">`},
		{`m("${texts(\"\\t$${\\x41${1}b\\\"\")}")`, `\\t$${\\x41 b\\\"`},
		{"m(`${\"\" + find(\"<a>\") + \"\" + find(\"\\t<b>\")}`)", "<a> <b>"},
	} {
		src := macros + test.call
		fset, errs := expand(test.call)
		var got []string
		for _, e := range errs {
			got = append(got, src[fset.Position(e.Pos).Offset:fset.Position(e.End).Offset])
		}
		if got := strings.Join(got, " "); got != test.want {
			t.Errorf("%s: got errors about %s, want %s", test.call, got, test.want)
		}
	}

	// All of a literal that a macro made is in the same place.
	fset, errs := expand("made(1)")
	if len(errs) != 2 {
		t.Errorf("made literal: got errors %v, want two", errs)
	}
	want := strings.Index(macros, `Splice("`)
	for _, e := range errs {
		if got := fset.Position(e.Pos).Offset; got != want || e.Msg != "range" {
			t.Errorf("made literal: got error %q at offset %d, want %d", e.Msg, got, want)
		}
	}
}
