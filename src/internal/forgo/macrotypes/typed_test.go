// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package macrotypes

import (
	"slices"
	"testing"
)

// Typed macros are not expanded here. Their calls have no type, which must
// not cause errors, but their arguments are checked.
func TestTypedMacros(t *testing.T) {
	c := check(t, `
//fgo:macro typed
func typed(x Node) Node { return x.Type().Node() }

var a = typed(1)

func f() int {
	x := typed(double(2))
	typed(x)
	y := x.Field + a
	return helper(y) + double(typed(nope))
}
`)
	slices.Sort(c.errs)
	if got := slices.Compact(c.errs); len(got) != 1 || got[0] != "12:34-12:34: undefined: nope" {
		t.Errorf("errors: %q", got)
	}
}
