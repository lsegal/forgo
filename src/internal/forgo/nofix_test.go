// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

func TestNoFix(t *testing.T) {
	const src = `package p

func plain() {}

//fgo:comptime
func ct() {}

//fgo:macro
func m(x Node) Node { return x }

//fgo:macro typed
func tm(x Node) Node { return x }

//fgo:nogc
func ng() {}

//fgo:nogc strict
func ngs() {}

//fgo:kernel 64
func k() {}

//fgo:vertex
func v() {}

//fgo:fragment
func f() {}

// Not a directive: //fgo:comptime
func notDirective() {}

//fgo:comptimes
func otherWord() {}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	r := NoFix([]*ast.File{file})

	want := map[string]bool{
		"plain": false, "ct": true, "m": true, "tm": true, "ng": true, "ngs": true,
		"k": true, "v": true, "f": true, "notDirective": false, "otherWord": false,
	}
	for _, d := range file.Decls {
		fd := d.(*ast.FuncDecl)
		name := fd.Name.Name
		body := fd.Body
		if got := r.Overlaps(body.Lbrace, body.Rbrace+1); got != want[name] {
			t.Errorf("%s: Overlaps(body) = %v, want %v", name, got, want[name])
		}
		// An insertion inside the function body counts; one right
		// before the function does not.
		if got := r.Overlaps(body.Lbrace+1, token.NoPos); got != want[name] {
			t.Errorf("%s: Overlaps(insert in body) = %v, want %v", name, got, want[name])
		}
		if r.Overlaps(fd.Pos(), fd.Pos()) {
			t.Errorf("%s: Overlaps(insert before func) = true, want false", name)
		}
	}
	if len(r) != 8 {
		t.Errorf("len(NoFix) = %d, want 8", len(r))
	}
}
