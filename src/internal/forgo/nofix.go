// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"go/ast"
	"go/token"
	"strings"
)

// Regions are the source ranges of the functions whose code analyzers'
// suggested fixes must leave as written: //fgo:comptime functions and
// //fgo:macro templates, which the interpreter runs at compile time,
// //fgo:nogc functions, whose allocations are reference counted, and the
// //fgo:kernel, //fgo:vertex and //fgo:fragment functions compiled for
// the GPU. A rewrite that is fine for ordinary Go, such as building a
// string with a strings.Builder ('forgo fix' modernize) or inlining a
// call, may use what those cannot, or change what they allocate.
type Regions []Region

// A Region is the source range [Pos, End) of one function.
type Region struct{ Pos, End token.Pos }

// NoFix returns the Regions of files.
func NoFix(files []*ast.File) Regions {
	var r Regions
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && noFix(fd) {
				r = append(r, Region{fd.Pos(), fd.End()})
			}
		}
	}
	return r
}

// noFix reports whether fd carries a directive that puts it in Regions.
func noFix(fd *ast.FuncDecl) bool {
	if fd.Doc == nil {
		return false
	}
	for _, c := range fd.Doc.List {
		word, _, _ := strings.Cut(strings.TrimRight(c.Text, " \t\r"), " ")
		switch word {
		case "//fgo:comptime", "//fgo:macro", "//fgo:nogc",
			"//fgo:kernel", "//fgo:vertex", "//fgo:fragment":
			return true
		}
	}
	return false
}

// Overlaps reports whether an edit replacing [pos, end) touches one of r.
// An insertion (end is pos or token.NoPos) touches a region it falls
// strictly inside.
func (r Regions) Overlaps(pos, end token.Pos) bool {
	if !end.IsValid() || end < pos {
		end = pos
	}
	for _, g := range r {
		if pos == end {
			if g.Pos < pos && pos < g.End {
				return true
			}
		} else if pos < g.End && end > g.Pos {
			return true
		}
	}
	return false
}
