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
	"unicode/utf8"

	typeerrors "internal/types/errors"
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

// MayFollow reports whether a type error with this code can be the result
// of macro calls that could not be expanded: the code that they would have
// expanded to could have declared, used or returned something.
func MayFollow(code typeerrors.Code) bool {
	switch code {
	case typeerrors.UnusedVar, typeerrors.UnusedImport, typeerrors.UnusedLabel,
		typeerrors.UndeclaredName, typeerrors.UndeclaredLabel,
		typeerrors.MissingFieldOrMethod, typeerrors.InvalidIfaceAssign,
		typeerrors.MissingReturn:
		return true
	}
	return false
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
		h.FailAt(n, "argument must be a string literal")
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
	d.Pos = n.Pos
	if !n.Made {
		at := func(offset int64, isEnd bool) any {
			line, col := textPosition(n.Text, literalOffset(n.Text, offset, isEnd))
			return h.Move(n.Pos, line, col)
		}
		d.Pos = at(start, false)
		if offsets == 2 {
			d.End = at(end, true)
		}
	}
	e.report(d)
}

// literalOffset returns where byte offset of the value of a string literal
// is in its text. The bytes that an escape sequence stands for are all at
// its start, or if isEnd is set, all but the first are at its end.
func literalOffset(text string, offset int64, isEnd bool) int {
	if text[0] == '`' {
		i := 1
		for ; offset > 0; i++ {
			if text[i] != '\r' { // not part of the value
				offset--
			}
		}
		return i
	}
	rest := text[1 : len(text)-1]
	for offset > 0 {
		r, multibyte, tail, err := strconv.UnquoteChar(rest, '"')
		if err != nil {
			break // not a valid literal, which has no value
		}
		size := int64(1)
		if multibyte {
			size = int64(utf8.RuneLen(r))
		}
		if offset < size && !isEnd {
			break
		}
		offset -= size
		rest = tail
	}
	return len(text) - 1 - len(rest)
}

// textPosition returns how many lines below the start of text offset is, and
// how many bytes after the start of that line, or if it is the first, of
// text.
func textPosition(text string, offset int) (line, col int) {
	before := text[:offset]
	return strings.Count(before, "\n"), offset - (strings.LastIndexByte(before, '\n') + 1)
}
