// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"internal/fgoeval"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"

	"cmd/compile/internal/syntax"
)

// TestNodeRoundTrip checks that converting syntax to nodes and back, and
// building it from the nodes alone, changes nothing.
func TestNodeRoundTrip(t *testing.T) {
	root := testenv.GOROOT(t)
	var files []string
	for _, pattern := range []string{"src/cmd/compile/internal/types2/*.go", "src/net/http/*.go", "src/slices/*.go", "test/typeparam/*.go", "examples/*/*.fgo"} {
		m, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	for _, file := range files {
		f, err := syntax.ParseFile(file, nil, nil, 0)
		if err != nil {
			continue // a test of syntax errors
		}
		for _, d := range f.DeclList {
			skip := false
			syntax.Inspect(d, func(n syntax.Node) bool {
				switch n := n.(type) {
				case *syntax.ImportDecl:
					skip = true
				case *syntax.DeclStmt:
					skip = skip || len(n.DeclList) == 0 // Fprint can't print it
				}
				return !skip
			})
			if skip {
				continue
			}
			want := printNode(t, d)
			n := toNode{}.node(d)
			group := new(syntax.Group)
			if got := printNode(t, fromDecl(n, group)); got != want {
				t.Fatalf("%s: round trip:\n got %s\nwant %s", file, got, want)
			}
			unshareTypes(n)
			want = printNode(t, fromDecl(n, group))
			forgetSource(t, n)
			if got := printNode(t, fromDecl(n, group)); got != want {
				t.Fatalf("%s: rebuilt:\n got %s\nwant %s", file, got, want)
			}
		}
	}
}

func printNode(t *testing.T, n syntax.Node) string {
	var buf strings.Builder
	if _, err := syntax.Fprint(&buf, n, syntax.LineForm); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// unshareTypes makes a, b T fields a T and b T, since only their source tells
// those apart.
func unshareTypes(n *node) {
	if n == nil {
		return
	}
	if n.Kind == fgoeval.KindField {
		n.Kids[1].Src = nil
	}
	for _, k := range n.Kids {
		unshareTypes(k)
	}
}

func forgetSource(t *testing.T, n *node) {
	if n == nil {
		return
	}
	switch n.Kind {
	case fgoeval.KindOther:
		t.Fatalf("%T has no kind", n.Src)
	case fgoeval.KindConstDecl, fgoeval.KindVarDecl, fgoeval.KindTypeDecl:
		// Only the source tells whether a group of one has parentheses.
	default:
		n.Src = nil
	}
	for _, k := range n.Kids {
		forgetSource(t, k)
	}
}
