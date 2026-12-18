// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import "strings"

// forgoPragma recognizes forgo's own directive comments ("//fgo:comptime",
// "//fgo:macro", "//fgo:macro typed", "//fgo:nogc", "//fgo:nogc strict", "//fgo:kernel",
// "//fgo:vertex", "//fgo:fragment") and records them on pragma. It reports whether text was
// a forgo directive, so noder.pragma can skip its normal //go:... switch
// for it.
func forgoPragma(pragma *pragmas, text string) bool {
	switch text {
	case "fgo:comptime":
		pragma.IsComptime = true
	case "fgo:macro":
		pragma.IsMacro = true
	case "fgo:macro typed":
		pragma.IsMacro = true
		pragma.IsTyped = true
	case "fgo:nogc":
		pragma.IsNogc = true
	case "fgo:nogc strict":
		pragma.IsNogc = true
		pragma.IsStrict = true
	default:
		switch word, _, _ := strings.Cut(text, " "); word {
		case "fgo:kernel", "fgo:vertex", "fgo:fragment":
			pragma.GPU = text // parsed and checked by forgoGPU
			return true
		}
		return false
	}
	return true
}

// ForgoComptime reports whether the declaration carries //fgo:comptime.
// Implements syntax.ForgoPragma.
func (p *pragmas) ForgoComptime() bool { return p != nil && p.IsComptime }

// ForgoMacro reports whether the declaration carries //fgo:macro.
// Implements syntax.ForgoPragma.
func (p *pragmas) ForgoMacro() bool { return p != nil && p.IsMacro }

// ForgoTypedMacro reports whether the declaration carries //fgo:macro typed.
// Implements syntax.ForgoPragma.
func (p *pragmas) ForgoTypedMacro() bool { return p != nil && p.IsTyped }

// forgoTransform rewrites every forgo-specific construct (macro calls, the
// postfix-if statement modifier, the throw statement, the ? operator)
// found across noders' parsed files into ordinary syntax the rest of the
// compiler already understands. It must run after parsing and before type
// checking. With statements stay, lowered inside: their lowering depends
// on types (see forgoLowerWith, which checkFiles runs).
//
// forgoLowerPostfixIf runs before forgoLowerThrow/forgoLowerTry: it
// unwraps `STMT if COND` into `if COND { STMT }` first, so those two
// passes see the wrapped STMT as an ordinary statement inside a regular
// *syntax.IfStmt, which they already know how to walk into.
func forgoTransform(m posMap, noders []*noder) {
	forgoExpandMacros(m, noders)
	forgoLowerPostfixIf(noders)
	forgoLowerThrow(m, noders)
	forgoLowerTry(m, noders)
}
