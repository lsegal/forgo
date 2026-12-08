// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package types2_test

import (
	"fmt"
	"internal/testenv"
	"slices"
	"strings"
	"testing"

	. "cmd/compile/internal/types2"
)

// TestForgoInterfaceConst checks that a const initializer whose compile-time
// value is, or contains, a value in an interface is an error at the
// initializer (it used to fail an assertion), and that the parts of such a
// value that have concrete types still fold. go/types and types2 have the
// same test.
func TestForgoInterfaceConst(t *testing.T) {
	testenv.MustHaveGoBuild(t) // for importing comptime/json

	const header = `package p

import "comptime/json"

type C struct {
	Port any
	N    int
	L    []map[string]any
}

`
	for _, test := range []struct {
		src  string
		want string // error, or "" if src is valid
	}{
		// The value itself.
		{"const x = json.Unmarshal[map[string]any](`{\"port\":8080}`)[\"port\"]; var _ = x",
			"compile-time value has interface type any, which a constant can't have (use a concrete type such as int instead)"},
		{"const x = json.Unmarshal[C](`{\"Port\":\"a\"}`).Port; var _ = x",
			"compile-time value has interface type any, which a constant can't have (use a concrete type such as string instead)"},
		{"const x = json.Unmarshal[[]any](`[1,2.5]`)[1]; var _ = x",
			"compile-time value has interface type any, which a constant can't have (use a concrete type such as float64 instead)"},
		{"const x = json.Unmarshal[any](`[1]`); var _ = x",
			"compile-time value has interface type any, which a constant can't have (use a concrete type instead)"},

		// Parts of a composite value.
		{"const x = json.Unmarshal[map[string]any](`{\"port\":true}`); var _ = x",
			`["port"] in compile-time value has interface type any, which a constant can't have (use a concrete type such as bool instead)`},
		{"const x = json.Unmarshal[C](`{\"Port\":8080}`); var _ = x.Port",
			".Port in compile-time value has interface type any, which a constant can't have (use a concrete type such as int instead)"},
		{"const x = json.Unmarshal[[]any](`[1,2.5]`); var _ = x[0]",
			"[0] in compile-time value has interface type any, which a constant can't have (use a concrete type such as int instead)"},
		{"const x = json.Unmarshal[[1]any](`[1]`); var _ = x[0]",
			"[0] in compile-time value has interface type any, which a constant can't have (use a concrete type such as int instead)"},
		{"const x = json.Unmarshal[C](`{\"L\":[{},{\"k\":1}]}`); var _ = x",
			`.L[1]["k"] in compile-time value has interface type any, which a constant can't have (use a concrete type such as int instead)`},

		// Concrete types, and nil interfaces.
		{"const x = json.Unmarshal[map[string]int](`{\"port\":8080}`)[\"port\"]; var _ [x]int", ""},
		{"const x = json.Unmarshal[C](`{\"Port\":8080,\"N\":3}`).N; var _ [x]int", ""},
		{"const x = json.Unmarshal[C](`{\"N\":3}`); var _ [x.N]int; var _ = x.Port", ""},
		{"const x = json.Unmarshal[[]any](`[]`); var _ = x", ""},
	} {
		var got []string
		conf := &Config{
			Importer: defaultImporter(),
			Error: func(err error) {
				e := err.(Error)
				line, col := e.Pos.Line(), e.Pos.Col()
				got = append(got, fmt.Sprintf("%d:%d: %s", line, col, e.Msg))
			},
		}
		typecheck(header+test.src, conf, nil)
		var want []string
		if test.want != "" {
			want = []string{fmt.Sprintf("%d:%d: %s", strings.Count(header, "\n")+1, len("const x = ")+1, test.want)}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s:\ngot  %q\nwant %q", test.src, got, want)
		}
	}
}

// TestForgoMapConst checks the uses of constants that are or contain maps.
// go/types and types2 have the same test.
func TestForgoMapConst(t *testing.T) {
	testenv.MustHaveGoBuild(t) // for importing comptime/json

	const header = `package p

import "comptime/json"

type C struct{ M map[string]int }

const n = json.Unmarshal[map[string]int]("{\"A\":2,\"B\":3}")
const c = json.Unmarshal[C]("{\"M\":{\"A\":2}}")
const s = json.Unmarshal[map[string]C]("{\"c\":{\"M\":{\"A\":2}}}")

var k string

`
	for _, test := range []struct {
		src      string
		at, want string // error and the text it is at, or "" if src is valid
	}{
		// Constants.
		{`var _ [n["B"]]int = [3]int{}`, "", ""},
		{`var _ [(n)[("B")]]int = [3]int{}`, "", ""},
		{`var _ [n["none"]]int = [0]int{}`, "", ""},
		{`var _ [len(n)]int = [2]int{}`, "", ""},
		{`var _ [c.M["A"]]int = [2]int{}`, "", ""},
		{`var _ [s["c"].M["A"]]int = [2]int{}`, "", ""},
		{`const m = n; var _ [m["B"]]int = [3]int{}`, "", ""},

		// Values.
		{`var _ = n[k]`, "", ""},
		{`var _, _ any = n, c`, "", ""},
		{`var _ map[string]int = n`, "", ""},
		{`var _ = s["none"].M`, "", ""},
		{`var v, ok = n["B"]; var _ int = v; var _ bool = ok`, "", ""},
		{`func _() { v, ok := (n["none"]); _, _ = v, ok }`, "", ""},
		{`func _() { for k, v := range n { _, _ = k, v } }`, "", ""},
		{`func _() { m := n; m["B"] = 1; clear(m) }`, "", ""},
		{`const x = n[k]`, "n[k]", "n[k] (map index expression of type int) is not constant"},

		// Modifications.
		{`func _() { n["B"] = 1 }`, `n["B"]`, `cannot assign to n["B"] (element of a constant map)`},
		{`func _() { n[k]++ }`, "n[k]", "cannot assign to n[k] (element of a constant map)"},
		{`func _() { c.M["none"] = 1 }`, "c.M", `cannot assign to c.M["none"] (element of a constant map)`},
		{`func _() { delete(n, k) }`, "n, k", "invalid argument: delete cannot modify constant n"},
		{`func _() { clear(n) }`, "n)", "invalid argument: clear cannot modify constant n"},

		// Keys.
		{"const x = json.Unmarshal[map[int]int](`{\"1\":2}`)", "json",
			"compile-time value has type map[int]int, but a constant map must have string keys"},
		{"const x = json.Unmarshal[[]map[int]int](`[{\"1\":2}]`)", "json",
			"[0] in compile-time value has type map[int]int, but a constant map must have string keys"},
	} {
		var got []string
		conf := &Config{
			Importer: defaultImporter(),
			Error: func(err error) {
				e := err.(Error)
				line, col := e.Pos.Line(), e.Pos.Col()
				got = append(got, fmt.Sprintf("%d:%d: %s", line, col, e.Msg))
			},
		}
		typecheck(header+test.src, conf, nil)
		var want []string
		if test.want != "" {
			col := strings.Index(test.src, test.at) + 1
			want = []string{fmt.Sprintf("%d:%d: %s", strings.Count(header, "\n")+1, col, test.want)}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s:\ngot  %q\nwant %q", test.src, got, want)
		}
	}
}
