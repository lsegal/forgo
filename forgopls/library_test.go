package forgopls

import (
	"path"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/txtar"
)

// The consumer module that cmd/go's test builds has no diagnostics other than
// the compiler's errors.
func TestLibraryModule(t *testing.T) {
	files := scriptFiles(t, "build_fgo_library.txt")
	cache := t.TempDir()
	for _, name := range []string{"source", "cached"} {
		t.Run(name, func(t *testing.T) {
			s := startIn(t, "app", cache, files, "app/main.go", "app/dot.go", "app/renamed/renamed.go", "app/badarg/badarg.go")
			s.wantDiagnostics("app/main.go")
			s.wantDiagnostics("app/dot.go")
			s.wantDiagnostics("app/renamed/renamed.go")
			s.wantDiagnostics("app/badarg/badarg.go",
				`5:26-5:38: invalid operation: example.com/lib.helper(1) + example.com/third.Base(2) + "s" (mismatched types int and untyped string) (in expansion of macro Sum)`)
			if got, want := s.hover("app/renamed/renamed.go", "Doubled ="), "const Doubled int = same(mac.Offset(two)) // 42"; !strings.Contains(got, want) {
				t.Errorf("hover on Doubled: got %q, want %q", got, want)
			}
			s.wantDiagnostics("lib/macros.go")
			s.wantDiagnostics("lib/helpers.go")
			s.wantDiagnostics("app/shadow/shadow.go", "11:13-11:18: lib.Twice undefined (type T has no field or method Twice)")
			s.wantDiagnostics("app/unused/unused.go", `3:8-3:25: "example.com/lib" imported and not used`)
		})
	}
}

// scriptFiles returns the modules in a script of cmd/go's tests.
func scriptFiles(t *testing.T, name string) map[string]string {
	t.Helper()
	script, err := txtar.ParseFile("../src/cmd/go/testdata/script/" + name)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range script.Files {
		if path.Dir(f.Name) != "." {
			files[f.Name] = string(f.Data)
		}
	}
	return files
}

// Comptime functions of a library that use its types and their methods.
func TestLibraryFeatures(t *testing.T) {
	files := scriptFiles(t, "build_fgo_library_features.txt")
	cache := t.TempDir()
	for _, name := range []string{"source", "cached"} {
		t.Run(name, func(t *testing.T) {
			s := startIn(t, "app", cache, files, "app/main.go")
			// They really are.
			s.wantDiagnostics("app/main.go", `16:7-16:11: const "name" is unused`, `16:13-16:16: const "num" is unused`)
		})
	}
}

// An error in a library's comptime function is reported where it is called.
func TestLibraryComptimeError(t *testing.T) {
	files := libraryFiles()
	files["lib/fail.go"] = `package lib

//fgo:comptime
func Index(n int) int { return []int{1}[n] }
`
	files["app/fail.go"] = `package app

import "example.com/p/lib"

const First = lib.Index(0)

const Bad = lib.Index(3)
`
	s := startIn(t, ".", t.TempDir(), files, "app/fail.go")
	s.wantDiagnostics("app/fail.go", "7:13-7:25: compile-time evaluation failed: forgo: index 3 out of range in comptime evaluation (length 1)")
}

// Enums are in no switch of gopls over syntax or types.
func TestLibraryEnum(t *testing.T) {
	files := libraryFiles()
	files["lib/enum.fgo"] = `package lib

import "example.com/p/base"

type Shape enum {
	Round(radius base.Number)
	Flat
}

//fgo:macro
func Radius(x Node) Node {
	return Quote(func() {
		func(s Shape) base.Number {
			switch v := s.(type) {
			case Shape.Round:
				return v.radius
			case Shape.Flat:
			}
			return 0
		}(Splice(x))
	})
}
`
	files["base/number.go"] = "package base\n\ntype Number int\n"
	files["app/enum.go"] = `package app

import "example.com/p/lib"

func Radius() string {
	r := lib.Radius(lib.Shape.Round(2))
	return r
}
`
	cache := t.TempDir()
	for _, name := range []string{"source", "cached"} {
		t.Run(name, func(t *testing.T) {
			s := startIn(t, ".", cache, files, "app/enum.go")
			s.wantDiagnostics("lib/enum.fgo")
			s.wantDiagnostics("app/enum.go", "7:9-7:10: cannot use r (variable of int type base.Number) as string value in return statement")
		})
	}
}

// The code that a library's macro runs can use its unexported constants and
// those of packages that the caller doesn't import.
func TestLibraryConstants(t *testing.T) {
	files := libraryFiles()
	files["lib/limit.fgo"] = `package lib

import "example.com/p/size"

const limit = size.Max * 2

//fgo:macro
func Short(s Node) Node {
	if len(Literal(s)) <= limit {
		return Quote(func() { true })
	}
	return Quote(func() { "too long" })
}
`
	files["size/size.go"] = "package size\n\nconst Max = 2\n"
	files["app/limit.go"] = `package app

import "example.com/p/lib"

func Limits() (bool, bool) {
	return lib.Short("abcd"), lib.Short("abcde")
}
`
	const long = `6:28-6:46: cannot use "too long" (untyped string constant) as bool value in return statement (in expansion of macro Short)`
	cache := t.TempDir()
	for _, name := range []string{"source", "cached"} {
		t.Run(name, func(t *testing.T) {
			s := startIn(t, ".", cache, files, "app/limit.go")
			s.wantDiagnostics("lib/limit.fgo")
			s.wantDiagnostics("app/limit.go", long)
			s.replace("size/size.go", "Max = 2", "Max = 3")
			s.wantDiagnostics("app/limit.go")
			s.replace("size/size.go", "Max = 3", "Max = 2")
			s.wantDiagnostics("app/limit.go", long)
		})
	}
}

// libraryFiles is a module where app uses macros and comptime functions of
// lib, which uses base.
func libraryFiles() map[string]string {
	return map[string]string{
		"go.mod": "module example.com/p\n\ngo 1.27\n",
		"base/base.go": `package base

//fgo:comptime
func Count(n int) int { return n + one() }

//fgo:comptime
func one() int { return 1 }

func Text(n int) string { return "" }
`,
		"lib/lib.fgo": `package lib

import "example.com/p/base"

// Convert returns x as text.
//
//fgo:macro
func Convert(x Node) Node {
	return Quote(func() {
		base.Text(scale * Splice(x))
	})
}

const scale = 3

//fgo:comptime
func Columns(n int) int { return base.Count(n) }

type Config struct {
	Name  string
	Sizes []int
}

//fgo:comptime
func config(name string) Config { return Config{Name: name, Sizes: []int{1, 2}} }

// Default is a struct.
const Default = config("default")
`,
		"app/app.go": `package app

import "example.com/p/lib"

const width = lib.Columns(4)

var Row [5]int = [width]int{}

func Use(count int) string {
	text := lib.Convert(count)
	const name = lib.Default.Name
	return text + name
}
`,
	}
}

func TestLibrary(t *testing.T) {
	s := startIn(t, ".", t.TempDir(), libraryFiles(), "app/app.go")
	const app = "app/app.go"
	s.wantDiagnostics(app)
	s.wantDiagnostics("lib/lib.fgo")

	for _, test := range []struct{ at, want string }{
		{"text :=", "var text string"},
		{"Convert(count)", "Convert returns x as text."},
		{"count)\n", "var count int"},
		{"width =", "const width int = lib.Columns(4) // 5"},
		{"lib.Convert", "package lib"},
	} {
		if got := s.hover(app, test.at); !strings.Contains(got, test.want) {
			t.Errorf("hover at %q: got %q, want %q", test.at, got, test.want)
		}
	}
	for _, test := range []struct{ at, want string }{
		{"Convert(count)", "lib.fgo:8"},
		{"Columns(4)", "lib.fgo:17"},
		{"count)\n", "app.go:9"},
	} {
		if got := s.locations("textDocument/definition", app, test.at); !slices.Equal(got, []string{test.want}) {
			t.Errorf("definition at %q: got %v, want %s", test.at, got, test.want)
		}
	}
	for _, file := range []string{app, "lib/lib.fgo"} {
		want := []string{"app.go:10", "lib.fgo:8"}
		if got := s.locations("textDocument/references", file, "Convert("); !slices.Equal(got, want) {
			t.Errorf("references to Convert in %s: got %v, want %v", file, got, want)
		}
		// The doc comment has the name too.
		want = []string{"app.go:10", "lib.fgo:5", "lib.fgo:8"}
		if got := s.rename(file, "Convert(", "Renamed"); !slices.Equal(got, want) {
			t.Errorf("rename of Convert in %s: got edits %v, want %v", file, got, want)
		}
	}
	s.edit(app, "lib.Convert(count)", "lib.Conv")
	if got := s.completion(app, "\n\tconst name"); !slices.Contains(got, "Convert") {
		t.Errorf("completion: got %v, want Convert", got)
	}
}

// Changing only the body of a macro or comptime function updates importers,
// whether or not the file is open and however far away it is.
func TestLibraryEdit(t *testing.T) {
	s := startIn(t, ".", t.TempDir(), libraryFiles(), "app/app.go", "lib/lib.fgo")
	const app = "app/app.go"
	s.wantDiagnostics(app)

	s.edit("lib/lib.fgo", "base.Text(scale * Splice(x))", "scale * Splice(x)")
	mismatch := `12:9-12:20: invalid operation: text + name (mismatched types int and string)`
	s.wantDiagnostics(app, mismatch)
	if got := s.hover(app, "text :="); !strings.Contains(got, "var text int") {
		t.Errorf("hover on text: got %q", got)
	}
	s.edit("lib/lib.fgo", "scale * Splice(x)", "scale * ")
	s.call("textDocument/diagnostic", map[string]any{"textDocument": map[string]any{"uri": s.uri(app)}})
	s.edit("lib/lib.fgo", "scale * ", "base.Text(scale * Splice(x))")
	s.wantDiagnostics(app)

	// app does not import base.
	s.replace("base/base.go", "return 1 }", "return 2 }")
	s.wantDiagnostics(app, "7:18-7:30: cannot use [width]int{} (value of type [6]int) as [5]int value in variable declaration")
	s.replace("base/base.go", "return 2 }", "return 1 }")
	s.wantDiagnostics(app)
	s.replace("base/base.go", `Text(n int) string { return "" }`, `Text(n int) int { return 0 }`)
	s.wantDiagnostics(app, mismatch)
}

// Typing a library one character at a time must not bring forgopls down.
func TestLibraryTyping(t *testing.T) {
	files := libraryFiles()
	lib := files["lib/lib.fgo"]
	s := startIn(t, ".", t.TempDir(), files, "app/app.go", "lib/lib.fgo")
	for i := strings.Index(lib, "func Convert"); i < strings.Index(lib, "const scale"); i += 3 {
		s.edit("lib/lib.fgo", s.files["lib/lib.fgo"], lib[:i])
		s.call("textDocument/diagnostic", map[string]any{"textDocument": map[string]any{"uri": s.uri("app/app.go")}})
	}
	s.edit("lib/lib.fgo", s.files["lib/lib.fgo"], lib)
	s.wantDiagnostics("app/app.go")
}
