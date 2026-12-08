// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"errors"
	"go/constant"
	"slices"
	"strconv"
	"strings"
)

// This file implements the errors that macros report with the methods
// Error, ErrorAt and ErrorRange of comptime/ast's Node.

// A Diag is an error that a macro reports, at a position in the tree that
// its nodes were converted from.
type Diag struct {
	Pos any
	End any // the end of the source text that the error is about, or nil
	Msg string
}

// Diags is the error of a macro call that reported some.
type Diags []Diag

func (ds Diags) Error() string {
	msgs := make([]string, len(ds))
	for i, d := range ds {
		msgs[i] = d.Msg
	}
	return strings.Join(msgs, "\n")
}

// ErrReported is the error of evaluating code with a macro call that could
// not be expanded, which needs no error of its own.
var ErrReported = errors.New("forgo: a macro call could not be expanded")

// Err returns the error of a macro call that is evaluated, given what that
// returned. Once a macro has reported an error, its result does not matter,
// and neither does what goes wrong afterwards.
func (e *Expansion) Err(err error) error {
	if len(e.diags) > 0 {
		return e.diags
	}
	return err
}

// report adds d, unless it was reported before: an expression can be
// evaluated once more to find out its type.
func (e *Expansion) report(d Diag) {
	if !slices.Contains(e.diags, d) {
		e.diags = append(e.diags, d)
	}
}

// nodeError calls method m of n, one of Error, ErrorAt and ErrorRange.
func nodeError(e *Expansion, h NodeHost, n *Syntax, m string, args []Value) {
	if e == nil {
		Fail("forgo: %s can only be called while a macro expands", m)
	}
	offsets := map[string]int{"Error": 0, "ErrorAt": 1, "ErrorRange": 2}[m]
	if len(args) != offsets+1 {
		Fail("forgo: ast.Node's method %s takes %d argument(s), not %d", m, offsets+1, len(args))
	}
	d := Diag{Msg: ScalarString(args[offsets], m)}
	if d.Msg == "" {
		Fail("forgo: %s: the message must not be empty", m)
	}
	if offsets == 0 {
		d.Pos, d.End = n.Start().Pos, h.End(n)
		e.report(d)
		return
	}

	for n.Kind == KindParen {
		n = n.Kids[0]
	}
	v := n.LiteralValue()
	if v == nil || v.Kind() != constant.String {
		failAt(n, "argument must be a string literal")
	}
	start := ScalarInt(args[0], m)
	end := start
	if offsets == 2 {
		end = ScalarInt(args[1], m)
	}
	if size := int64(len(constant.StringVal(v))); start < 0 || end < start || end > size {
		what := strconv.FormatInt(start, 10)
		if offsets == 2 {
			what += ":" + strconv.FormatInt(end, 10)
		}
		Fail("forgo: %s: %s is out of range for a string of %d bytes", m, what, size)
	}
	n = e.located(n)
	at := valuePositions(h, n)
	d.Pos = at(int(start), false)
	if offsets == 2 && (!n.Made || n.Origin != nil) {
		d.End = at(int(end), true)
	}
	e.report(d)
}
