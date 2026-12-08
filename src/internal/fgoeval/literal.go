// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"errors"
	"go/constant"
	"go/token"
	"math"
	"strconv"
	"strings"
)

// An ArgError is an error about Node, a node of the host's tree that is
// part of a macro's arguments.
type ArgError struct {
	Node any
	Msg  string
}

func (e *ArgError) Error() string { return e.Msg }

// MaxMacroDepth limits how deeply macro expansions may nest, so that a
// macro expanding to a call to itself is an error, ErrMacroDepth.
const MaxMacroDepth = 1000

var ErrMacroDepth = errors.New("expansion nested too deeply (does the macro expand to itself?)")

// MaxMacroNodes limits the size of what a macro call expands to: it can grow
// exponentially, and exceeding it is an error, ErrMacroSize.
const MaxMacroNodes = 1 << 22

var ErrMacroSize = errors.New("expansion is too large")

// LiteralText returns the source text of v, a value a macro splices into
// its expansion. Its kind is token.INT, FLOAT or STRING for a basic
// literal and token.IDENT for true and false. A negative number's text has
// no sign and neg is set, since Go spells it as an operation.
func LiteralText(v Value) (text string, kind token.Token, neg bool) {
	cv, ok := v.(constant.Value)
	if !ok {
		Fail("forgo: cannot splice this value: only syntax and scalar (int/float/string/bool) values can be spliced")
	}
	switch cv.Kind() {
	case constant.Bool:
		return strconv.FormatBool(constant.BoolVal(cv)), token.IDENT, false
	case constant.String:
		return strconv.Quote(constant.StringVal(cv)), token.STRING, false
	case constant.Int:
		text, neg = strings.CutPrefix(cv.ExactString(), "-")
		return text, token.INT, neg
	case constant.Float:
		f, _ := constant.Float64Val(cv)
		if math.IsInf(f, 0) {
			Fail("forgo: cannot splice %s: it overflows float64", cv)
		}
		text, neg = strings.CutPrefix(strconv.FormatFloat(f, 'g', -1, 64), "-")
		if !strings.ContainsAny(text, ".e") {
			text += ".0" // keep it a float literal
		}
		return text, token.FLOAT, neg
	}
	Fail("forgo: cannot splice a value of unknown or unsupported kind")
	panic("unreachable")
}
