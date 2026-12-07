// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import "cmd/compile/internal/syntax"

// TypedMacros expands the calls of //fgo:macro typed functions. The type
// checker calls it when it gets to one, and checks what it expands to in
// its place. internal/forgo has the same for go/types.
type TypedMacros interface {
	// IsTyped reports whether call is a call of a typed macro.
	IsTyped(call *syntax.CallExpr) bool

	// ExpandExpr returns the expression that call expands to, and the
	// package-level declarations to add to the package. It returns the same
	// expression if it is called again, but no declarations. It returns nil
	// if the expansion failed. It calls check with the arguments that have
	// typed macro calls in them, which are expanded first.
	ExpandExpr(call *syntax.CallExpr, host TypeHost, check func(syntax.Expr)) (syntax.Expr, []syntax.Decl)

	// ExpandStmt is ExpandExpr for a call that is a statement.
	ExpandStmt(call *syntax.CallExpr, host TypeHost, check func(syntax.Expr)) ([]syntax.Stmt, []syntax.Decl)

	// Expanded returns e with the typed macro calls that have been expanded
	// replaced.
	Expanded(e syntax.Expr) syntax.Expr

	// BeforeCall readies a comptime function to be run. It fails if it has
	// typed macro calls that have not been expanded.
	BeforeCall(fd *syntax.FuncDecl)
}
