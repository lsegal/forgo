// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package macrotypes

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"internal/fgoeval"
	"internal/testenv"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestTrackInputs checks that both macros and constants record what they read,
// for each configuration separately.
func TestTrackInputs(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	dir := t.TempDir()
	check := func(name string) []fgoeval.Input {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0666); err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, filepath.Join(dir, "p.go"), `package p

import (
	"comptime/ast"
	"comptime/embed"
)

//fgo:macro
func exists(name ast.Node) ast.Node { return ast.Lit(embed.Exists(name.StringValue())) }

const text = embed.ReadFile("`+name+`")

var found bool = exists("missing")
`, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		conf := &types.Config{Importer: importer.Default()}
		in := TrackInputs(conf, func(b []byte) string { return "hash of " + string(b) })
		files := []*ast.File{f}
		p := Expand(conf, "p", fset, files, true)
		if p == nil {
			t.Fatal("no macros")
		}
		if _, err := conf.Check("p", fset, p.Files, p.Info); err != nil {
			t.Fatal(err)
		}
		return in.List()
	}
	for _, name := range []string{"a", "b"} {
		want := []fgoeval.Input{
			{Op: fgoeval.OpStat, Path: filepath.ToSlash(filepath.Join(dir, "missing")), State: "missing"},
			{Op: fgoeval.OpFile, Path: filepath.ToSlash(filepath.Join(dir, name)), State: "hash of " + name},
		}
		if got := check(name); !slices.Equal(got, want) {
			t.Errorf("got inputs %v, want %v", got, want)
		}
	}
}
