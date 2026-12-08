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
