// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file implements forgo's &{...} untyped composite literals.
// Since Go 1.28, an untyped composite literal {...} takes its type from
// the assignment context, and a pointer type *S makes it &S{...}. forgo
// also accepts an explicit &{...} where the context has a pointer type *S:
// the literal is checked as S{...}, so f(&{A: 1}) is f(&S{A: 1}).
package types2

import "cmd/compile/internal/syntax"

// forgoAddrLitTarget returns the target for the operand of the unary
// expression e, given the target T of e itself: the base type of a
// pointer target when e is &{...}, nil otherwise.
func forgoAddrLitTarget(e *syntax.Operation, T *target) *target {
	if T == nil || e.Op != syntax.And {
		return nil
	}
	if lit, _ := syntax.Unparen(e.X).(*syntax.CompositeLit); lit == nil || lit.Type != nil {
		return nil
	}
	if p, _ := CommonUnderlying(T.typ).(*Pointer); p != nil {
		return &target{p.base, T.desc, T.hint}
	}
	return nil
}
