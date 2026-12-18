// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package macrotypes

import (
	"encoding/json"
	"go/ast"
	"go/format"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"internal/fgoeval"
	"internal/forgo"
	"internal/testenv"
	"internal/txtar"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// everything uses names in every kind of syntax, in a macro's template and in
// a comptime function.
const everything = `
-- every/go.mod --
module example.com/every

go 1.27

require (
	example.com/lib v0.0.0
	example.com/third v0.0.0
)

replace (
	example.com/lib => ../lib
	example.com/third => ../third
)
-- every/every.go --
package every

import (
	"errors"
	"fmt"
	str "strings"
	"unsafe"

	"example.com/lib"
	. "example.com/third"
)

//fgo:macro typed
func Typed(x Node) Node { return Quote(func() { fmt.Sprint(Splice(x)) }) }

type pair[K comparable, V any] struct {
	key K
	val V
}

type (
	grid  [size][]*point
	point struct{ x, y int }
	named map[string]point
	shape enum {
		round(radius int)
		flat
	}
)

const size, other = 2, "o"

var table = map[string]int{other: size}

func (p *point) sum() int { return p.x + p.y }

func (p *point) Close() error { return nil }

func fallible(n int) (int, error) { return n, nil }

func swap[A, B any](a A, b B) (B, A) { return b, a }

//fgo:macro
func Every(x Node, f Node) Node {
	return Quote(func() {
		func(size int, opt ...string) (res int, err error) {
			const local, third = iota + other2, len(other)
			var a, b = swap[int, string](size, other)
			var arr [third]point
			type inner[T any] struct {
				point
				next *inner[T]
			}
			_ = inner[int]{point: point{x: 1}}
			_ = grid{0: {{x: 1, y: local}, &point{2, 3}}}
			_ = named{other: {x: size}}
			_ = pair[string, point]{key: a, val: point{}}
			_ = [...]Wrapper{{N: b}, 1: {N: int(unsafe.Sizeof(arr))}}
			return
		}(Splice(x))
	})
}

const other2 = 3

//fgo:macro
func Statements(x Node, ch Node) Node {
	return Quote(func() {
	outer:
		for i, n := 0, size; i < n; i++ {
			switch y := any(Splice(x)).(type) {
			case point, *point:
				_ = y
			case nil:
				break outer
			}
			switch n := table[other]; n {
			case size, len(other):
				n++
			default:
				n += size
			}
		}
		for key, val := range table {
			table[key], table[other] = val, size
		}
		select {
		case v, ok := <-Splice(ch):
			fmt.Println(v, ok, size)
		case Splice(ch) <- size:
		default:
		}
		go func() { defer recover() }()
		if p := (&point{x: size}); p.sum() > 0 && !false {
			_ = p.x
		} else if q := p.y; q > size {
			_ = str.Repeat(other, q)[size:len(other):3]
		} else {
			lib.Describe(other)
		}
		func() (err error) {
			with p := (&point{}) {
				_ = p.sum()
			}
			v := fallible(size)?
			throw errors.New(other) if v > size
			return nil
		}()
		var i interface {
			sum() int
			fmt.Stringer
		}
		_, _ = i.(*point), map[chan<- point]func(point) shape{}
		_ = lib.Sum(Splice(x)) + lib.Offset(1) + Base(2)
		_ = func(s shape) { _ = (*point)(nil) }
	})
}

//fgo:macro
func Evaluates(x Node) Node {
	size := Literal(x)
	p := &point{x: helper(size)}
	p.scale(Base(size))
	text := func(n int) string { return fmt.Sprint(n, lib.Offset(n)) }
	return Quote(func() {
		size := len(other)
		fmt.Println(size, Splice(size+helper(p.x)), Splice(text(size)), Splice(Quote(func() { size + Splice(x) })))
	})
}

//fgo:comptime
func Comptime(n int, names []string) string {
	size := helper(n)
	for i := 0; i < size; i++ {
		if i == lib.Offset(0) {
			continue
		}
		size -= i
	}
	p := point{x: size, y: Base(other2)}
	m := map[string]int{other: p.x}
	return fmt.Sprint(str.ToUpper(names[0]), m[other], size)
}

//fgo:comptime
func helper(n int) int { return n + len(other) }

// Cursor has comptime and other methods.
type Cursor[T any, K comparable] struct {
	list[T]
	lib  map[K]*Wrapper // a comment
	errs [size]error
}

type list[T any] struct{ items []T }

type alias = list[Wrapper]

//fgo:comptime
func (c *Cursor[T, K]) Add(x T, err *alias) int {
	c.items = append(c.items, x)
	return len(c.items) + size
}

func (c Cursor[A, B]) plain(n int) {}

func (l *list[T]) plain() {}

//fgo:comptime
func (p *point) scale(n int) { p.x *= n * size }
`

// TestLibraries checks that Libraries returns the same as the compiler writes
// to export data: the same source, except for how types are formatted.
func TestLibraries(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Run("everything", func(t *testing.T) {
		testLibraries(t, "build_fgo_library.txt", everything, "every", "example.com/third", "example.com/lib", "example.com/every")
	})
	t.Run("features", func(t *testing.T) {
		testLibraries(t, "build_fgo_library_features.txt", "", "app", "example.com/lib")
	})
}

// testLibraries tests the packages with the given paths, which main depends
// on, in the modules of a cmd/go script and extra.
func testLibraries(t *testing.T, script, extra, main string, paths ...string) {
	dir := t.TempDir()
	data, err := os.ReadFile(filepath.Join(testenv.GOROOT(t), "src/cmd/go/testdata/script", script))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range append(txtar.Parse(data).Files, txtar.Parse([]byte(extra)).Files...) {
		name := filepath.Join(dir, f.Name)
		if err := os.MkdirAll(filepath.Dir(name), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, f.Data, 0o666); err != nil {
			t.Fatal(err)
		}
	}

	cmd := testenv.Command(t, testenv.GoToolPath(t), "list", "-export", "-deps", "-json=ImportPath,Export,Dir,GoFiles", ".")
	cmd.Dir = filepath.Join(dir, main)
	cmd.Env = append(cmd.Environ(), "GO111MODULE=on", "GOPROXY=off", "GOFLAGS=-mod=mod", "GOWORK=off")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, stderr.String())
	}
	type listed struct {
		ImportPath, Export, Dir string
		GoFiles                 []string
	}
	pkgs := map[string]listed{}
	for dec := json.NewDecoder(strings.NewReader(string(out))); ; {
		var p listed
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		pkgs[p.ImportPath] = p
	}

	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(pkgs[path].Export)
	})
	for _, path := range paths {
		compiled, err := imp.Import(path)
		if err != nil {
			t.Fatal(err)
		}
		var files []forgo.SourceFile
		for _, name := range pkgs[path].GoFiles {
			name = filepath.Join(pkgs[path].Dir, name)
			src, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			f, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, forgo.SourceFile{File: f, Src: src})
		}
		got, err := fgoeval.DecodeLibraries(Libraries(fset, path, files, imp))
		if err != nil {
			t.Fatal(err)
		}
		want, err := fgoeval.DecodeLibraries(forgo.PackageLibraries(compiled))
		if err != nil {
			t.Fatal(err)
		}
		if len(want) == 0 || len(got) != len(want) {
			t.Fatalf("%s: got %d libraries, want %d", path, len(got), len(want))
		}
		for i, g := range got {
			w := want[i]
			if gl, wl := normalized(t, g.Src), normalized(t, w.Src); !slices.Equal(gl, wl) {
				if len(gl) != len(wl) {
					t.Errorf("%s: source of %s has %d lines, want %d", path, w.Path, len(gl), len(wl))
				}
				for i := range min(len(gl), len(wl)) {
					if gl[i] != wl[i] {
						t.Errorf("%s: source of %s differs in line %d:\n got %s\nwant %s", path, w.Path, i+1, gl[i], wl[i])
						break
					}
				}
			}
			g.Src, w.Src = "", ""
			if !reflect.DeepEqual(g, w) {
				t.Errorf("%s: got library\n%+v\nwant\n%+v", path, g, w)
			}
		}
	}
}

// normalized returns the lines of library source src with its types, and
// their methods without a body, in standard format.
func normalized(t *testing.T, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		t.Fatalf("%v in\n%s", err, src)
	}
	var out strings.Builder
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			file := fset.File(d.Pos())
			out.WriteString(src[file.Offset(d.Pos()):file.Offset(d.End())])
		} else {
			// Fields on lines of their own, without comments.
			ast.Inspect(d, func(n ast.Node) bool {
				if s, ok := n.(*ast.StructType); ok {
					for _, f := range s.Fields.List {
						f.Comment, f.Doc = nil, nil
					}
				}
				return true
			})
			var buf strings.Builder
			if err := format.Node(&buf, token.NewFileSet(), d); err != nil {
				t.Fatal(err)
			}
			out.WriteString(strings.Join(strings.Fields(buf.String()), " "))
		}
		out.WriteString("\n")
	}
	return strings.Split(out.String(), "\n")
}

const library = `package lib

import "strings"

type opts struct{ size int }

func (o opts) get() int { return o.size }

const scale = 10

// Size is a macro.
//
//fgo:macro
func Size(x Node) Node {
	return Quote(func() {
		opts{size: len(strings.ToUpper(Splice(x)))}.get()
	})
}

//fgo:macro
func Declare(name, x Node) Node {
	return Quote(func() {
		sum := Splice(x)
		sum += scale
		Splice(name) := sum
	})
}

//fgo:comptime
func Scaled(n int) int { return n * scale }
`

// sourceImporter imports package example.com/lib from source the way forgopls
// does.
type sourceImporter struct {
	types.Importer
	fset *token.FileSet
	src  string
	lib  *types.Package
}

func (m *sourceImporter) Import(path string) (*types.Package, error) {
	if path != "example.com/lib" {
		return m.Importer.Import(path)
	}
	if m.lib != nil {
		return m.lib, nil
	}
	f, _ := parser.ParseFile(m.fset, "lib.go", m.src, parser.ParseComments|parser.SkipObjectResolution)
	files := []*ast.File{f}
	libs := Libraries(m.fset, path, []forgo.SourceFile{{File: f, Src: []byte(m.src)}}, m)
	DeclareMacros(files)
	conf := types.Config{Importer: m, IgnoreFuncBodies: true, Error: func(error) {}}
	m.lib, _ = conf.Check(path, m.fset, files, nil)
	forgo.SetPackageLibraries(m.lib, libs)
	return m.lib, nil
}

func checkLibrary(t *testing.T, lib, src string) *checked {
	t.Helper()
	testenv.MustHaveGoBuild(t) // for the importer
	fset := token.NewFileSet()
	return checkFiles(t, fset, &sourceImporter{Importer: importer.Default(), fset: fset, src: lib}, src)
}

func TestImportedMacros(t *testing.T) {
	for _, test := range []struct{ name, imp, pkg string }{
		{"import", `"example.com/lib"`, "lib."},
		{"renamed", `mac "example.com/lib"`, "mac."},
		{"dot", `. "example.com/lib"`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := checkLibrary(t, library, `package p
import `+test.imp+`
func F(s string) int {
	n := `+test.pkg+`Size(s)
	`+test.pkg+`Declare(declared, n)
	const c = `+test.pkg+`Scaled(4)
	var _ [40]int = [c]int{}
	return n + declared
}
`)
			c.wantErrors()
			if got := c.info.TypeOf(c.ident(0, "n", 0)); got == nil || got.String() != "int" {
				t.Errorf("type of n is %v, want int", got)
			}
			for _, name := range []string{"Size", "Declare", "Scaled"} {
				obj := c.info.Uses[c.ident(0, name, 0)]
				if obj == nil || obj.Pkg().Path() != "example.com/lib" || !strings.HasPrefix(c.fset.Position(obj.Pos()).String(), "lib.go:") {
					t.Errorf("%s resolves to %v, want its declaration", name, obj)
				}
			}
			ast.Inspect(c.files[0], func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name != "p" && id.Name != "." && id.Name != "_" && c.info.ObjectOf(id) == nil {
					t.Errorf("%v: %s does not resolve", c.fset.Position(id.Pos()), id.Name)
				}
				if call, ok := n.(*ast.CallExpr); ok && macroName(call) == "Size" && (c.info.TypeOf(call) == nil || c.info.TypeOf(call.Fun) == nil) {
					t.Errorf("call has no type")
				}
				return true
			})
		})
	}
}

func TestImportedMacroErrors(t *testing.T) {
	c := checkLibrary(t, library, `package p
import "example.com/lib"
type T struct{}
func F(n int) {
	lib.Declare(r, "a"); _ = r
	_ = lib.Size(undefined)
	_ = lib.Size
	lib := T{}
	lib.Size(n)
}
var v = lib.Size("a")
`)
	c.wantErrors(
		`7:10-7:10: macro Size can only be called`,
		`5:2-5:21: invalid operation: _sum_1 += example.com/lib.scale (mismatched types string and untyped int) (in expansion of macro Declare)`,
		`6:15-6:15: undefined: undefined`,
		`9:6-9:6: lib.Size undefined (type T has no field or method Size)`,
	)
}

func TestLibraryPositions(t *testing.T) {
	c := checkLibrary(t, library, `package p
import "example.com/lib"
//fgo:macro
func local(x Node) Node { return Quote(func() { helper(Splice(x)) }) }
func helper(n int) int { return n }
func unused() {}
func F(s string) int { return lib.Size(s) + local(1) }
`)
	c.wantErrors()
	size, local := c.m.x.Calls[0], c.m.x.Calls[1]
	if !c.m.InLibrary(size.Pos()) || c.m.InLibrary(size.Args[0].Pos()) || c.m.InLibrary(local.Pos()) {
		t.Error("InLibrary does not tell the code of the library from other code")
	}
	for name, want := range map[string]bool{"helper": true, "unused": false} {
		obj := c.pkg.Scope().Lookup(name)
		if got := c.m.UsedByMacro(obj.Pos(), obj.Pos()+1); got != want {
			t.Errorf("UsedByMacro for %s = %v, want %v", name, got, want)
		}
	}
}

// Functions that don't parse are left out, and the others work.
func TestBrokenLibrary(t *testing.T) {
	src := library + `
//fgo:macro
func Broken(x Node) Node {
	return Quote(func() { x +  })
}
`
	for _, src := range []string{src, src + "func (", src + "\nfunc Unfinished() {\n"} {
		c := checkLibrary(t, src, `package p
import "example.com/lib"
func F(s string) int {
	_ = lib.Broken(s)
	return lib.Size(s)
}
`)
		c.wantErrors()
	}
	// Every prefix of a library is something to be typed.
	imp := &sourceImporter{Importer: importer.Default()}
	for i := range len(library) {
		imp.fset, imp.src, imp.lib = token.NewFileSet(), library[:i], nil
		if lib, _ := imp.Import("example.com/lib"); lib != nil {
			if _, err := forgo.ImportedLibrary(imp.fset, []*types.Package{lib}); err != nil {
				t.Fatalf("library from %q: %v", library[:i], err)
			}
		}
	}
}

// An imported macro runs its package's comptime functions, whose own macro
// calls are expanded first.
func TestImportedMacroComptime(t *testing.T) {
	c := checkLibrary(t, `package lib

import "strconv"

//fgo:macro
func twice(x Node) Node { return Quote(func() { Splice(x) + Splice(x) }) }

//fgo:comptime
func count(s string) int { return twice(len(s)) }

//fgo:macro
func Parse(s Node) Node {
	if n := count(Literal(s)); n > 2 {
		return Quote(func() { Splice(n) })
	}
	return Quote(func() { Splice(strconv.Itoa(count(Literal(s)))) })
}
`, `package p
import "example.com/lib"
func F(s string) {
	a := lib.Parse("abc")
	b := lib.Parse("a")
	_ = lib.Parse(s)
	_, _ = a, b
}
`)
	c.wantErrors(`6:16-6:16: macro Parse: argument must be a literal`)
	for name, want := range map[string]string{"a": "int", "b": "string"} {
		if got := c.info.TypeOf(c.ident(0, name, 0)); got == nil || got.String() != want {
			t.Errorf("%s has type %v, want %s", name, got, want)
		}
	}
}

// The code that an imported macro runs can use constants of its package.
func TestImportedMacroConstants(t *testing.T) {
	c := checkLibrary(t, `package lib

type kind int

const (
	short kind = iota
	long
)

type rule struct {
	Name string
	Max  int
}

const rules = load()

//fgo:comptime
func load() []rule { return []rule{{"a", 1}, {"b", limit}} }

const limit = 4

//fgo:comptime
func kindOf(s string) kind {
	for _, r := range rules {
		if len(s) <= r.Max {
			return short
		}
	}
	return long
}

//fgo:macro
func Parse(s Node) Node {
	if kindOf(Literal(s)) == long {
		return Quote(func() { Splice(Literal(s)) })
	}
	return Quote(func() { Splice(limit) })
}
`, `package p
import "example.com/lib"
func F() {
	a := lib.Parse("abc")
	b := lib.Parse("abcde")
	_, _ = a, b
}
`)
	c.wantErrors()
	for name, want := range map[string]string{"a": "int", "b": "string"} {
		if got := c.info.TypeOf(c.ident(0, name, 0)); got == nil || got.String() != want {
			t.Errorf("%s has type %v, want %s", name, got, want)
		}
	}
}
