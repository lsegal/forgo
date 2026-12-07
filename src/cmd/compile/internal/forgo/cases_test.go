// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"cmd/compile/internal/syntax"
)

// A comptimeCase is a case of fgoeval's testdata/comptime.txt.
type comptimeCase struct {
	name, want, err string
	src             string // with //fgo:comptime directives
}

func comptimeCases(t *testing.T) []comptimeCase {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "internal", "fgoeval", "testdata", "comptime.txt"))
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

type comptimePragma struct{}

func (comptimePragma) ForgoComptime() bool { return true }
func (comptimePragma) ForgoMacro() bool    { return false }

// TestComptimeCases runs fgoeval's testdata/comptime.txt, as
// internal/forgo's test of the same name does.
func TestComptimeCases(t *testing.T) {
	for _, c := range comptimeCases(t) {
		t.Run(c.name, func(t *testing.T) {
			src := "package p\n" + c.src
			pragma := func(pos syntax.Pos, blank bool, text string, old syntax.Pragma) syntax.Pragma {
				if text == "fgo:comptime" {
					return comptimePragma{}
				}
				return old
			}
			f, err := syntax.Parse(syntax.NewFileBase("x.go"), strings.NewReader(src), nil, pragma, 0)
			if err != nil {
				t.Fatal(err)
			}
			in := &Interp{}
			var init syntax.Expr
			for _, d := range f.DeclList {
				switch d := d.(type) {
				case *syntax.FuncDecl:
					in.DeclareFunc(d, d.Pragma != nil)
				case *syntax.TypeDecl:
					in.DeclareType(d)
				case *syntax.ConstDecl:
					init = d.Values
				}
			}
			v, err := in.EvalExprValue(init)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("got error %v, want %q", err, c.err)
				}
				line := int(syntax.StartPos(ErrorNode(err, init)).Line())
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

// TestComptimeRun compiles the same cases and checks that each expression
// has the same value as a constant and at run time.
func TestComptimeRun(t *testing.T) {
	testenv.MustHaveGoRun(t)
	dir := t.TempDir()
	write := func(name, data string) {
		name = filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(name), 0777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0666); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module m\n\ngo 1.27\n")
	var imports, calls strings.Builder
	n := 0
	for i, c := range comptimeCases(t) {
		if c.err != "" {
			continue
		}
		n++
		expr := c.src[strings.Index(c.src, "const result = ")+len("const result = "):]
		expr, _, _ = strings.Cut(expr, "\n")
		write(fmt.Sprintf("c%d/c.go", i), fmt.Sprintf(`package c

import "fmt"
import "strconv"

var _ = strconv.Itoa

%s
func Check() {
	constant, atRunTime := fmt.Sprintf("%%#v", result), fmt.Sprintf("%%#v", %s)
	if constant != atRunTime {
		fmt.Printf("%%s: constant %%s, at run time %%s\n", %q, constant, atRunTime)
	}
}
`, c.src, expr, c.name))
		fmt.Fprintf(&imports, "import c%d \"m/c%d\"\n", i, i)
		fmt.Fprintf(&calls, "\tc%d.Check()\n", i)
	}
	if n == 0 {
		t.Fatal("no cases")
	}
	write("main.go", "package main\n\n"+imports.String()+"\nfunc main() {\n"+calls.String()+"}\n")

	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(out) > 0 {
		t.Errorf("%s", out)
	}
}
