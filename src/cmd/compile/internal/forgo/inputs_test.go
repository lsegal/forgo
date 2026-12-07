// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"go/constant"
	"internal/fgoeval"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cmd/compile/internal/syntax"
)

// TestInputsDir checks that a function reads files for the expression
// calling it, not for the file it is declared in, and that calls repeating
// the same reads are evaluated once. internal/forgo has the same test.
func TestInputsDir(t *testing.T) {
	defer func() { Inputs = fgoeval.Inputs{} }()

	tmp := t.TempDir()
	for _, name := range []string{"lib", "caller", "pkg"} {
		dir := filepath.Join(tmp, name)
		if err := os.Mkdir(dir, 0777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "name"), []byte(name), 0666); err != nil {
			t.Fatal(err)
		}
	}
	parse := func(dir, src string) *syntax.File {
		f, err := syntax.Parse(syntax.NewFileBase(filepath.Join(tmp, dir, "x.go")), strings.NewReader(src), nil, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	lib := parse("lib", `package p
func read(name string) string { return embed.ReadFile(name) }`)
	fn := lib.DeclList[0].(*syntax.FuncDecl)
	in := &Interp{Funcs: map[string]*syntax.FuncDecl{"read": fn}}

	eval := func(dir string) string {
		f := parse(dir, `package p
const c = read("name")`)
		v, err := in.EvalExprValue(f.DeclList[0].(*syntax.ConstDecl).Values)
		if err != nil {
			t.Fatal(err)
		}
		return constant.StringVal(v.(constant.Value))
	}
	for _, dir := range []string{"caller", "lib", "caller"} {
		if got := eval(dir); got != dir {
			t.Errorf("without a package directory, read %q for a file in %q", got, dir)
		}
	}
	if Inputs.DiskReads != 2 {
		t.Errorf("%d disk reads, want 2", Inputs.DiskReads)
	}

	Inputs = fgoeval.Inputs{Dir: filepath.Join(tmp, "pkg")}
	for range 10 {
		if got := eval("caller"); got != "pkg" {
			t.Errorf("with a package directory, read %q, want %q", got, "pkg")
		}
	}
	if Inputs.DiskReads != 1 {
		t.Errorf("%d disk reads, want 1", Inputs.DiskReads)
	}
}
