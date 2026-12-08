package forgopls

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const holesMacrosSrc = `package p

import "comptime/ast"

//fgo:macro
func list(text ast.Node) ast.Node {
	return ast.Call(Quote(func() { values }), text.Parts()...)
}

//fgo:macro
func whole(text ast.Node) ast.Node { return text }

func values(args ...any) int { return len(args) }
`

const holesSrc = "package p\n" + `
type point struct{ left, right int }

func Raw(pt point, count int) int {
	return list(` + "`" + `
		pt ${pt.left + count}
		${list("${count}")}` + "`" + `)
}

func Escaped(word map[string]int, num int) int {
	return list("\t\u00e9${word[\"num\"] + num} ${list(\"\\t${num}\")} ${n\x75m}")
}

func Text(num int) (int, string, string) {
	return num, whole("${num}"), "${num}"
}
`

func TestHoles(t *testing.T) {
	s := start(t, map[string]string{"macros.fgo": holesMacrosSrc, "use.fgo": holesSrc})
	s.wantDiagnostics("macros.fgo")
	s.wantDiagnostics("use.fgo")

	for _, test := range []struct{ at, hover, def string }{
		{"pt.left", "var pt point", "use.fgo:5"},
		{"left +", "field left int", "use.fgo:3"},
		{"count}\n", "var count int", "use.fgo:5"},
		{"count}\")", "var count int", "use.fgo:5"},
		{"list(\"${count", "func list(", "macros.fgo:6"},
		{"word[", "var word map[string]int", "use.fgo:11"},
		{"num} ${list", "var num int", "use.fgo:11"},
		{"num}\\\")", "var num int", "use.fgo:11"},
		{`n\x75m`, "var num int", "use.fgo:11"},
	} {
		if got := s.hover("use.fgo", test.at); !strings.Contains(got, test.hover) {
			t.Errorf("hover at %q: got %q, want %q", test.at, got, test.hover)
		}
		if got := s.locations("textDocument/definition", "use.fgo", test.at); !slices.Equal(got, []string{test.def}) {
			t.Errorf("definition at %q: got %v, want %s", test.at, got, test.def)
		}
	}

	for _, test := range []struct {
		at   string
		want []string
	}{
		{"count int", []string{"use.fgo:5", "use.fgo:7", "use.fgo:8"}},
		{"left, right", []string{"use.fgo:3", "use.fgo:7"}},
		{"num int) int", []string{"use.fgo:11", "use.fgo:12", "use.fgo:12", "use.fgo:12"}},
		// Other strings have no holes.
		{"num int) (int", []string{"use.fgo:15", "use.fgo:16"}},
	} {
		if got := s.locations("textDocument/references", "use.fgo", test.at); !slices.Equal(got, test.want) {
			t.Errorf("references at %q: got %v, want %v", test.at, got, test.want)
		}
	}

	for _, test := range []struct{ at, old, new string }{
		{"count int", "count", "total"},
		{"count}\n", "count", "total"}, // from inside a hole
		{"left, right", "left", "x"},
	} {
		want := strings.ReplaceAll(holesSrc, test.old, test.new)
		if got := s.renamed("use.fgo", test.at, test.new); got != want {
			t.Errorf("rename at %q: got\n%s\nwant\n%s", test.at, got, want)
		}
	}
	escaped := strings.NewReplacer(
		"num int) int", "é int) int",
		"+ num}", "+ é}",
		`\\t${num}`, `\\t${é}`,
		`${n\x75m}`, "${é}",
	).Replace(holesSrc)
	for _, at := range []string{"num int) int", `n\x75m`} {
		if got := s.renamed("use.fgo", at, "é"); got != escaped {
			t.Errorf("rename at %q: got\n%s\nwant\n%s", at, got, escaped)
		}
	}
}

// Uses of other packages' declarations are found too.
func TestHolesAcrossPackages(t *testing.T) {
	files := map[string]string{
		"go.mod":     "module example.com/p\n\ngo 1.25\n",
		"lib/lib.go": strings.Replace(strings.ReplaceAll(holesMacrosSrc, "func list(", "func List("), "package p", "package lib", 1) + "\nvar Limit = 1\n",
		"app/app.go": "package app\n\nimport \"example.com/p/lib\"\n\nvar _ = lib.List(`a ${lib.Limit}`)\n",
	}
	s := startIn(t, ".", t.TempDir(), files, "lib/lib.go", "app/app.go")
	s.wantDiagnostics("app/app.go")
	if got, want := s.locations("textDocument/references", "lib/lib.go", "Limit"), []string{"app.go:5", "lib.go:15"}; !slices.Equal(got, want) {
		t.Errorf("references: got %v, want %v", got, want)
	}
	if got, want := s.rename("lib/lib.go", "Limit", "Max"), []string{"app.go:5", "lib.go:15"}; !slices.Equal(got, want) {
		t.Errorf("rename: got edits %v, want %v", got, want)
	}
}

func TestHoleCompletion(t *testing.T) {
	for _, test := range []struct{ lit, at, want string }{
		{"`a ${pt.}`", "}`", "left"},
		{"`a ${pt.le}`", "}`", "left"},
		{"`a ${cou} b`", "} b", "count"},
		{"`a ${} b`", "} b", "count"},
		{"`a ${count + } b`", "} b", "count"},
		{`"\t${pt.} b"`, "} b", "left"},
		{`"\t${cou} b"`, "} b", "count"},
		// Without a closing brace.
		{"`a ${cou`", "`)", "count"},
		{"`a ${pt.`", "`)", "left"},
		{"`a ${pt.le`", "`)", "left"},
		{"`a ${`", "`)", "count"},
		{"`a ${cou\n\tit's b\n`", "\n\tit's", "count"},
		{"`a ${pt.\n\tb ${count} {\n`", "\n\tb", "left"},
		{"`a ${count} ${pt.\n\tb }`", "\n\tb", "left"},
		{"`a ${pt. b`", " b`", "left"},
		{`"\t${cou"`, `")`, "count"},
		{`"\t${pt."`, `")`, "left"},
		{`"\t${cou\n b"`, `\n b`, "count"},
		{`"\t${pt.\n b"`, `\n b`, "left"},
		{"`a ${count\ncou`", "`)", ""},
		{"`a $${cou`", "`)", ""},
		{"`a ${cou`", ")\n}", ""},
		{"`a ${pt.`", ")\n}", ""},
		{"`a ${count} cou`", "`)", ""},
		{"`a $${cou} b`", "} b", ""},
	} {
		src := "package p\n\ntype point struct{ left, right int }\n\nfunc F(pt point, count int) int {\n\treturn list(" + test.lit + ")\n}\n"
		s := start(t, map[string]string{"macros.fgo": holesMacrosSrc, "use.fgo": src})
		got := s.completion("use.fgo", test.at)
		if test.want == "" && len(got) > 0 || test.want != "" && !slices.Contains(got, test.want) {
			t.Errorf("completion in %s: got %v, want %q", test.lit, got, test.want)
		}
	}
}

// A string with holes is still one string, which editors color as such.
func TestHoleTokens(t *testing.T) {
	tokens := func(macro string) string {
		src := "package p\n\nfunc F(n int) any {\n\treturn " + macro + "(`a ${n + 1} b`)\n}\n"
		s := start(t, map[string]string{"macros.fgo": holesMacrosSrc, "use.fgo": src})
		var res struct {
			Data []int `json:"data"`
		}
		raw := s.call("textDocument/semanticTokens/full", map[string]any{"textDocument": map[string]any{"uri": s.uri("use.fgo")}})
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(res.Data)
		return string(data)
	}
	// The names have different lengths, so compare the number of tokens.
	count := func(s string) int { return strings.Count(s, ",") }
	if holes, text := tokens("list"), tokens("whole"); count(holes) != count(text) {
		t.Errorf("got tokens %s with holes and %s without", holes, text)
	}
}

// Refactorings are for the string, as code they write need not fit in it.
func TestHoleCodeActions(t *testing.T) {
	src := "package p\n\nfunc F(n int) int {\n\treturn list(`${n + len(\"a\")}`)\n}\n"
	s := start(t, map[string]string{"macros.fgo": holesMacrosSrc, "use.fgo": src})
	var actions []struct {
		Title string `json:"title"`
	}
	raw := s.call("textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": s.uri("use.fgo")},
		"range":        map[string]any{"start": s.at("use.fgo", "len(")["position"], "end": s.at("use.fgo", "}`")["position"]},
		"context":      map[string]any{"diagnostics": []any{}, "only": []string{"refactor"}},
	})
	if err := json.Unmarshal(raw, &actions); err != nil {
		t.Fatal(err)
	}
	converts := false
	for _, a := range actions {
		converts = converts || strings.Contains(a.Title, "string literal")
		if strings.Contains(a.Title, "Extract") {
			t.Errorf("got code action %q", a.Title)
		}
	}
	if !converts {
		t.Errorf("got code actions %v, want one that converts the literal", actions)
	}
}

const signatureSrc = `package p

import (
	"os"
	"strings"
)

func pick(key string, unused, count int) int { return len(key) + count }

type box struct{}

func (box) size(a string, b int) int { return b }

`

const signatureMacros = holesMacrosSrc + `
//fgo:macro typed
func typed(text ast.Node) ast.Node {
	for i, part := range text.Parts() {
		if i%2 == 1 && part.Type().String() != "int" {
			part.Error("not an int")
		}
	}
	return ast.Call(Quote(func() { values }), text.Parts()...)
}

// exact only takes one string.
//
//fgo:macro
func exact(text ast.Node) ast.Node {
	if text.Value() != "${pick(\"a\", 1, 2)}" {
		text.Error("not what it was")
	}
	return ast.Call(Quote(func() { values }), text.Parts()...)
}
`

// Renaming the func keyword to a signature changes the signature to that, and
// all calls with it.
func TestHoleChangeSignature(t *testing.T) {
	const (
		pick   = "func pick(key string, unused, count int) int"
		remove = "func pick(key string, count int) int"
		move   = "func pick(count int, key string, unused int) int"
		// The imports are used in another hole.
		others = "\n\t_ = list(`${strings.ToUpper(os.Args[0])}`)"
	)
	for _, test := range []struct{ name, oldFunc, newFunc, old, new string }{
		{"raw", pick, remove,
			"_ = list(`\\t${pick(\"a\", os.Getpid(), 2)}\n\t\t$${pick(1)}`)" + others,
			"_ = list(`\\t${pick(\"a\", 2)}\n\t\t$${pick(1)}`)" + others},
		{"interpreted", pick, remove,
			`_ = list("\t\u00e9${pick(\"a\\n\", 1, 2) + 1} b")` + others,
			`_ = list("\t\u00e9${pick(\"a\\n\", 2) + 1} b")` + others},
		{"nested", pick, remove,
			`_ = list("${list(\"\\t${pick(\\\"a\\\", 1, 2)}\")}")` + others,
			`_ = list("${list(\"\\t${pick(\\\"a\\\", 2)}\")}")` + others},
		{"nested in raw", pick, remove,
			"_ = list(`${list(\"\\t${pick(\\\"a\\\", 1, 2)}\")}`)" + others,
			"_ = list(`${list(\"\\t${pick(\\\"a\\\", 2)}\")}`)" + others},
		{"move", pick, move,
			`_ = list("${pick(\"a\", 1, 2)}") + list(` + "`${pick(strings.ToUpper(os.Args[0]), 3, 4)}`)",
			`_ = list("${pick(2, \"a\", 1)}") + list(` + "`${pick(4, strings.ToUpper(os.Args[0]), 3)}`)"},
		{"several", pick, remove,
			`_ = pick("a", 1, 2) + list("${pick(\"b\", 1, 2) + pick(\"c\", 3, 4)}") + pick("d", 1, 2)` + others,
			`_ = pick("a", 2) + list("${pick(\"b\", 2) + pick(\"c\", 4)}") + pick("d", 2)` + others},
		{"outside", pick, remove, `_ = pick("a", 1, 2)` + others, `_ = pick("a", 2)` + others},
		{"typed", pick, remove,
			`_ = typed("${pick(\"a\", 1, 2)} ${pick(\"b\", 1, 2)}")` + others,
			`_ = typed("${pick(\"a\", 2)} ${pick(\"b\", 2)}")` + others},
		{"method", "func (box) size(a string, b int) int", "func (box) size(b int) int",
			`_ = list("${box{}.size(\"a\", 1)}")` + others,
			`_ = list("${box{}.size(1)}")` + others},
		{"unused variable", pick, remove,
			"v := 1\n\t" + `_ = list("${pick(\"a\", v, 2)}")` + others,
			"v := 1\n\t" + `_ = list("${func() int {\n\tvar _ int = v\n\treturn pick(\"a\", 2)\n}()}")` + others},
		{"unused import", pick, remove,
			`_ = list("${pick(strings.ToUpper(\"a\"), os.Getpid(), 2)}")`,
			`_ = list("${pick(strings.ToUpper(\"a\"), 2)}")`},
	} {
		t.Run(test.name, func(t *testing.T) {
			src := signatureSrc + "func Use() {\n\t" + test.old + "\n}\n"
			want := strings.NewReplacer(test.oldFunc, test.newFunc, test.old, test.new).Replace(src)
			if test.name == "unused import" {
				want = strings.Replace(want, "\t\"os\"\n", "", 1)
			}
			s := start(t, map[string]string{"macros.fgo": signatureMacros, "use.fgo": src})
			s.wantNoErrors("use.fgo")
			params := strings.TrimPrefix(strings.TrimPrefix(test.newFunc, "func pick"), "func (box) size")
			got := s.renamed("use.fgo", test.oldFunc, "func"+params)
			if got != want {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
			s.edit("use.fgo", src, got)
			s.wantNoErrors("use.fgo")
		})
	}
}

// If a call can't be rewritten, that is an error, and nothing changes.
func TestHoleChangeSignatureErrors(t *testing.T) {
	for _, test := range []struct{ typ, body, want string }{
		{"int", `_ = list("${pick(\"a\", 1, 2\x29}")`, "its closing parenthesis is an escape sequence"},
		{"int", `_ = list("${pick}")`, "non-call function reference"},
		{"int", `_ = exact("${pick(\"a\", 1, 2)}")`, "not what it was"},
		// The function literal that keeps v used needs its type.
		{"struct{ A int `json:\"a\"` }", "var v struct{ A int `json:\"a\"` }\n\t_ = list(`${pick(\"a\", v, 2)}`)", "can't be written in a raw string"},
	} {
		src := "package p\n\nfunc pick(key string, unused " + test.typ + ", count int) int { return len(key) + count }\n\nfunc Use() {\n\t" + test.body + "\n}\n"
		s := start(t, map[string]string{"macros.fgo": signatureMacros, "use.fgo": src})
		s.wantNoErrors("use.fgo")
		params := s.at("use.fgo", "func pick")
		params["newName"] = "func(key string, count int) int"
		if res, err := s.try("textDocument/rename", params); !strings.Contains(err, test.want) {
			t.Errorf("%s: got %s, error %q, want error %q", test.body, res, err, test.want)
		}
	}
}

func TestHoleChangeSignatureAcrossPackages(t *testing.T) {
	lib := strings.NewReplacer("func list(", "func List(", "package p", "package lib").Replace(holesMacrosSrc) +
		"\nfunc Pick(key string, unused, count int) int { return len(key) + count }\n"
	app := `package app

import (
	"os"

	"example.com/p/lib"
)

var _ = lib.List("${lib.Pick(\"a\", 1, 2)} ${lib.Pick(os.Args[0], 1, 2)}")
`
	s := startIn(t, ".", t.TempDir(), map[string]string{
		"go.mod":     "module example.com/p\n\ngo 1.25\n",
		"lib/lib.go": lib,
		"app/app.go": app,
	}, "lib/lib.go", "app/app.go")
	s.wantNoErrors("app/app.go")
	edits := s.renameEdits("lib/lib.go", "func Pick", "func(key string, count int) int")
	if got, want := apply(app, edits[s.uri("app/app.go")]), strings.ReplaceAll(app, "1, 2", "2"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got, want := apply(lib, edits[s.uri("lib/lib.go")]), strings.Replace(lib, "unused, count", "count", 1); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// wantNoErrors checks that the file has no diagnostics other than hints about
// unused functions and parameters.
func (s *server) wantNoErrors(name string) {
	s.t.Helper()
	for _, d := range s.diagnostics(name) {
		if !strings.Contains(d, "unused parameter") && !strings.HasSuffix(d, "\" is unused") {
			s.t.Errorf("%s:%s", name, d)
		}
	}
}
