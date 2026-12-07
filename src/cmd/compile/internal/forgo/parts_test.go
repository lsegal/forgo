// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"cmd/compile/internal/syntax"
	"errors"
	"fmt"
	"internal/fgoeval"
	"strings"
	"testing"
)

// The same cases are in internal/forgo.
var partsTests = []struct{ lit, want string }{
	{"``", `p("")`},
	{`"a"`, `p("a")`},
	{"`${x}`", `p("", x, "")`},
	{"(`a${x}b${y.z}`)", `p("a", x, "b", y.z, "")`},
	{"`${x}${y}`", `p("", x, "", y, "")`},
	{"`$${x}`", `p("${x}")`},
	{"`$$${x}`", `p("$", x, "")`},
	{"`$$$${x}`", `p("$${x}")`},
	{"`$ $$ $1 {x} $x }${x}$`", `p("$ $$ $1 {x} $x }", x, "$")`},
	{"`${f(\"}\", '}', T{})}`", `p("", f("}", '}', T{}), "")`},
	{"`${/* } */ x}`", `p("", x, "")`},
	{"`${\n\tx // }\n}`", `p("", x, "")`},
	{`"\t${m[\"a\\n\"]}\n"`, `p("\t", m["a\n"], "\n")`},
	{"\"${`a`}\"", "p(\"\", `a`, \"\")"},
	{"`${g(x)?}`", `p("", g(x)?, "")`},
	{"`${func() {}} }`", `p("", func() {}, " }")`},
	{"`${-x * (y + 1)}`", `p("", -x * (y + 1), "")`},
}

// Positions are in the macro call.
var partsErrorTests = []struct{ lit, want string }{
	{"`a ${}`", "1:8"},
	{"`a ${x y}`", "1:10"},
	{"`a ${x, y}`", "1:9"},
	{"`a\n ${x`", "2:2"},
	{"`a\n ${x +}`", "2:7"},
	{"`${\"x}`", "1:6"},
	{"`${/* x}`", "1:6"},
	{"\"\\x41\\n\\u00e9${x y}\"", "1:20"},
	{"`${x y} ${z} ${}`", "1:8 1:18"},
	{"`${x)}`", "1:7"},
}

const partsMacro = `func m(x Node) Node { return ast.Call(ast.CallerIdent("p"), x.Parts()...) }`

func TestParts(t *testing.T) {
	for _, test := range partsTests {
		got, err := evalMacro(t, partsMacro, "m("+test.lit+")")
		if err != nil {
			t.Errorf("%s: %v", test.lit, err)
		} else if strings.ReplaceAll(got, " ", "") != strings.ReplaceAll(test.want, " ", "") {
			t.Errorf("%s: got %s, want %s", test.lit, got, test.want)
		}
	}
}

func TestPartsErrors(t *testing.T) {
	for _, test := range partsErrorTests {
		_, err := evalMacro(t, partsMacro, "m("+test.lit+")")
		var diags fgoeval.Diags
		if !errors.As(err, &diags) {
			t.Errorf("%s: got error %v, want Diags", test.lit, err)
			continue
		}
		var got []string
		for _, d := range diags {
			pos := d.Pos.(syntax.Pos)
			line, col := pos.Line()-2, pos.Col()
			if line == 1 {
				col -= uint(len("var _ = "))
			}
			got = append(got, fmt.Sprintf("%d:%d", line, col))
			if !strings.HasPrefix(d.Msg, "syntax error: ") {
				t.Errorf("%s: got message %q", test.lit, d.Msg)
			}
		}
		if got := strings.Join(got, " "); got != test.want {
			t.Errorf("%s: got errors at %s, want %s (%v)", test.lit, got, test.want, err)
		}
	}
}
