// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A comptimeCase is a case of fgoeval's testdata/comptime.txt.
type comptimeCase struct {
	name, want, err string
	src             string // with //fgo:comptime directives
}

func comptimeCases(t *testing.T) []comptimeCase {
	data, err := os.ReadFile(filepath.Join("..", "fgoeval", "testdata", "comptime.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []comptimeCase
	for _, s := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n-- ")[1:] {
		name, s, _ := strings.Cut(s, " --\n")
		c := comptimeCase{name: name}
		expect, src, _ := strings.Cut(s, "\n")
		if w, ok := strings.CutPrefix(expect, "want "); ok {
			c.want = w
		} else {
			c.err = strings.TrimPrefix(expect, "error ")
		}
		src = regexp.MustCompile(`(?m)^func `).ReplaceAllString(src, "//fgo:comptime\nfunc ")
		c.src = regexp.MustCompile(`(?m)^//fgo:comptime\n(.*//runtime)$`).ReplaceAllString(src, "$1")
		cases = append(cases, c)
	}
	return cases
}

// TestComptimeCases runs fgoeval's testdata/comptime.txt, as
// cmd/compile/internal/forgo's test of the same name does.
func TestComptimeCases(t *testing.T) {
	for _, c := range comptimeCases(t) {
		t.Run(c.name, func(t *testing.T) {
			src := "package p\n" + c.src
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "x.go", src, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			in := &Interp{Fset: fset}
			var init ast.Expr
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					in.DeclareFunc(d, IsComptime(d))
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						switch spec := spec.(type) {
						case *ast.TypeSpec:
							in.DeclareType(spec)
						case *ast.ValueSpec:
							init = spec.Values[0]
						}
					}
				}
			}
			v, err := in.EvalExprValue(init)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("got error %v, want %q", err, c.err)
				}
				line := fset.Position(ErrorNode(err, init).Pos()).Line
				if got := strings.Split(src, "\n")[line-1]; !strings.Contains(got, "// ERROR") {
					t.Errorf("error is on line %d: %s", line, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			cv, ok := ToConstant(v)
			if !ok {
				t.Fatalf("not a constant: %v", v)
			}
			if got := show(cv); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

// show prints v, listing a composite's elements.
func show(v constant.Value) string {
	if v.Kind() == constant.Composite {
		var parts []string
		for _, k := range constant.CompositeKeys(v) {
			e, _ := constant.CompositeField(v, k)
			parts = append(parts, show(e))
		}
		for _, e := range constant.CompositeElems(v) {
			parts = append(parts, show(e))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	if v.Kind() == constant.Float {
		return v.String()
	}
	return v.ExactString()
}
