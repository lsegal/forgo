// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo_test

import (
	"go/ast"
	"go/constant"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"internal/fgoeval"
	"internal/forgo"
	_ "internal/forgo/macrotypes" // for forgo.PackageConst
	"strings"
	"testing"
)

// libImporter imports package example.com/go-lib, called lib, with macros
// and comptime functions the way the compiler exports them.
type libImporter map[string]*types.Package

func (m libImporter) Import(path string) (*types.Package, error) {
	if path != "example.com/go-lib" {
		return nil, &types.ArgumentError{}
	}
	if pkg := m[path]; pkg != nil {
		return pkg, nil
	}
	const src = `package lib

type opts struct { size int }

func (o opts) get() int { return o.size }

func helper(n int) int { return n }

func Plain(n int) int { return n }

const scale = 10

const Limit uint8 = 3

var Var = 1

func Scaled(n int) int { return n * scale }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "lib.go", src, 0)
	if err != nil {
		return nil, err
	}
	pkg, err := new(types.Config).Check(path, fset, []*ast.File{f}, nil)
	if err != nil {
		return nil, err
	}
	self := func(name string) string { return fgoeval.Marked(0, name) }
	pkg2 := fgoeval.Marked(-1, "len")
	forgo.SetPackageLibraries(pkg, fgoeval.EncodeLibraries([]*fgoeval.Library{{
		Path:    path,
		Name:    "lib",
		Imports: []string{path},
		Src: `package lib

//fgo:macro
func /*line /src/lib/macros.go:10:6*/Size(x Node) Node {
	return Quote(func() {
		` + self("opts") + `{` + self("size") + `: ` + self("inner") + `(Splice(x))}.` + self("get") + `()
	})
}

//fgo:macro
func inner(x Node) Node {
	return Quote(func() {
		` + self("helper") + `(` + pkg2 + `(Splice(x)))
	})
}

//fgo:macro
func Times(x Node) Node {
	n := Literal(x) * ` + self("scale") + `
	return Quote(func() { Splice(n) })
}

//fgo:comptime
func Scaled(n int) int { return n * ` + self("scale") + ` }
`,
	}}))
	m[path] = pkg
	return pkg, nil
}

func check(t *testing.T, src string) (string, *types.Package, error) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	imp := libImporter{}
	files := []*ast.File{f}
	err = forgo.ExpandMacrosImporting(fset, files, func(path string) forgo.Package {
		if pkg, err := imp.Import(path); err == nil {
			return pkg
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	var buf strings.Builder
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			if err := format.Node(&buf, token.NewFileSet(), fd.Body); err != nil {
				t.Fatal(err)
			}
			buf.WriteByte(' ')
		}
	}
	pkg, err := (&types.Config{Importer: imp}).Check("p", fset, files, nil)
	return strings.Join(strings.Fields(buf.String()), " "), pkg, err
}

func TestLibraryMacros(t *testing.T) {
	const expansion = `{ return example.com/go-lib.opts{example.com/go-lib.size: example.com/go-lib.helper(len("abc"))}.example.com/go-lib.get() }`
	for _, test := range []struct{ name, src, want, err string }{
		{"import", `import "example.com/go-lib"; func F() int { return lib.Size("abc") }`, expansion, ""},
		{"renamed", `import l "example.com/go-lib"; func F() int { return l.Size("abc") }`, expansion, ""},
		{"dot", `import . "example.com/go-lib"; func F() int { return Size("abc") }`, expansion, ""},
		{"predeclared", `import "example.com/go-lib"; func F(len int) int { return lib.Size("abc") }`,
			strings.Replace(expansion, "len(", ".len(", 1), ""},
		{"nested", `import "example.com/go-lib"; func F() { _ = func() int { switch { default: return lib.Plain(lib.Size("a")) } } }`, "", ""},
		{"macro", `import "example.com/go-lib"
//fgo:macro
func m(x Node) Node { return Quote(func() { lib.Size(Splice(x)) }) }
func F() int { return m("abc") }`, expansion, ""},
		{"constant", `import "example.com/go-lib"; func F() int { return lib.Times(4) }`, "{ return 40 }", ""},
		{"constant in comptime function", `import "example.com/go-lib"
//fgo:macro
func m(x Node) Node { n := lib.Scaled(Literal(x)); return Quote(func() { Splice(n) }) }
func F() int { return m(5) }`, "{ return 50 }", ""},
		{"constant of import", `import "example.com/go-lib"
const twice = lib.Limit * 2
//fgo:macro
func m() Node { n := lib.Limit * 100 + twice; return Quote(func() { Splice(n) }) }
func F() int { return m() }`, "{ return 50 }", ""},
		{"constant of dot import", `import . "example.com/go-lib"
//fgo:macro
func m() Node { n := Limit; return Quote(func() { Splice(n) }) }
func F() int { return m() }`, "{ return 3 }", ""},
		{"unexported constant", `import "example.com/go-lib"
//fgo:macro
func m() Node { n := lib.scale; return Quote(func() { Splice(n) }) }
func F() int { return m() }`, "", "macro m: forgo: name scale not exported by package lib"},
		{"variable of import", `import "example.com/go-lib"
//fgo:macro
func m() Node { n := lib.Var; return Quote(func() { Splice(n) }) }
func F() int { return m() }`, "", "macro m: forgo: lib.Var cannot be used at compile time"},
		{"shadowed", `import "example.com/go-lib"; var _ = lib.Plain; func F() int { lib := 1; return lib.Size("abc") }`, "", "lib.Size undefined"},
		{"renamed away", `import l "example.com/go-lib"; func F() int { return l.Plain(lib.Size("abc")) }`, "", "undefined: lib"},
		{"unexported", `import "example.com/go-lib"; func F() int { return lib.inner("abc") }`, "", "undefined: lib.inner"},
		{"unused", `import "example.com/go-lib"; func F() {}`, "", "imported as lib and not used"},
		{"type error", `import "example.com/go-lib"; func F() int { return lib.Size(1) }`, "", "invalid argument: 1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, _, err := check(t, "package p; "+test.src)
			if test.err != "" {
				if err == nil || !strings.Contains(err.Error(), test.err) {
					t.Fatalf("got error %v, want %q", err, test.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if test.want != "" && !strings.HasPrefix(got, test.want) {
				t.Errorf("got %s\nwant %s", got, test.want)
			}
		})
	}
}

func TestLibraryComptime(t *testing.T) {
	_, pkg, err := check(t, `package p

import l "example.com/go-lib"

const two = 2
const A = l.Scaled(two)
const B = viaLocal(A)

//fgo:comptime
func viaLocal(n int) int { return l.Scaled(n) + two }

func F() {
	const two = 3
	const c = l.Scaled(two)
	var a [c]int
	var _ [30]int = a
}
`)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int64{"A": 20, "B": 202} {
		v := pkg.Scope().Lookup(name).(*types.Const).Val()
		if got, _ := constant.Int64Val(v); got != want {
			t.Errorf("%s = %v, want %d", name, v, want)
		}
	}

	_, _, err = check(t, `package p; import "example.com/go-lib"; const A = viaLocal()
//fgo:comptime
func viaLocal() int { return lib.Plain(1) }
`)
	if want := "lib.Plain is not a //fgo:comptime function"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("got error %v, want %q", err, want)
	}
}
