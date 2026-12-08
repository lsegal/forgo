// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package types2

import (
	"cmd/compile/internal/forgo"
	"cmd/compile/internal/syntax"
	"internal/fgoeval"
	"slices"
)

// This file expands the calls of //fgo:macro typed functions while the
// package is type-checked. When the checker gets to such a call, it has
// Config.ForgoMacros expand it, and checks what it expands to instead. The
// checker gets to things in the order of their dependencies (it checks the
// statements of a function in turn, and package-level declarations when
// they are first needed), so that is the order of the expansions too.
//
// The compiler only checks a package like this if it has typed macro calls.
// It then puts the expansions into the syntax trees, and checks the package
// again as usual. go/types/forgo_typed.go mirrors this file.

// forgoTypedExpr returns the expression that e expands to, and whether it
// is a typed macro call in the first place. The expression is nil if e could
// not be expanded.
func (check *Checker) forgoTypedExpr(e *syntax.CallExpr) (syntax.Expr, bool) {
	if !check.forgoIsTyped(e) {
		return nil, false
	}
	x, decls := check.conf.ForgoMacros.ExpandExpr(e, forgoHost{check}, check.forgoExpandArg)
	check.forgoDeclare(e.Pos(), decls)
	return x, true
}

// forgoTypedStmt returns the statements that e, which is a statement,
// expands to, and whether it is a typed macro call in the first place.
func (check *Checker) forgoTypedStmt(e syntax.Expr) ([]syntax.Stmt, bool) {
	call, ok := e.(*syntax.CallExpr)
	if !ok || !check.forgoIsTyped(call) {
		return nil, false
	}
	list, decls := check.conf.ForgoMacros.ExpandStmt(call, forgoHost{check}, check.forgoExpandArg)
	check.forgoDeclare(e.Pos(), decls)
	return list, true
}

func (check *Checker) forgoIsTyped(e *syntax.CallExpr) bool {
	m := check.conf.ForgoMacros
	return m != nil && m.IsTyped(e)
}

// forgoProbe calls f to check something for a typed macro. Errors are not
// errors of the package then. If needed is set, they make the macro call fail.
func (check *Checker) forgoProbe(needed bool, f func()) {
	report := check.conf.Error
	check.conf.Error = func(err error) {
		if _, ok := err.(fgoeval.ProbeError); !ok {
			err = fgoeval.ProbeError{Err: err, Needed: needed}
		}
		report(err)
	}
	defer func() { check.conf.Error = report }()
	f()
}

// forgoExpandArg checks e, an argument of a typed macro call, only to expand
// the typed macro calls in it.
func (check *Checker) forgoExpandArg(e syntax.Expr) {
	defer func(env environment) { check.environment = env }(check.environment)
	check.forgoProbe(false, func() {
		var x operand
		check.rawExpr(nil, &x, e, nil, true)
	})
}

// forgoDeclare adds the package-level declarations decls, which are from
// expanding a macro call at pos, to the package.
func (check *Checker) forgoDeclare(pos syntax.Pos, decls []syntax.Decl) {
	if len(decls) == 0 {
		return
	}
	fileScope := check.scope
	for fileScope.parent != check.pkg.scope {
		fileScope = fileScope.parent
	}

	// Collect them as if they were in a file of their own.
	env, files, methods, last := check.environment, check.files, check.methods, uint32(len(check.objMap))
	file := &syntax.File{PkgName: syntax.NewName(pos, check.pkg.name), DeclList: decls, EOF: pos}
	file.SetPos(pos)
	check.files, check.methods = []*syntax.File{file}, nil
	check.collectObjects()
	added := check.methods
	check.files, check.methods, check.environment = files, methods, env

	byOrder := func(a, b Object) int { return int(a.order()) - int(b.order()) }
	var objs []Object
	for obj, d := range check.objMap {
		if obj.order() > last {
			d.file, d.version = fileScope, env.version
			objs = append(objs, obj)
		}
	}
	slices.SortFunc(objs, byOrder)

	objList := check.objList
	check.objList = objs
	check.directCycles()
	check.objList = objList

	var bases []Object
	for base, list := range added {
		if check.methods == nil {
			check.methods = make(map[*TypeName][]*Func)
		}
		check.methods[base] = append(check.methods[base], list...)
		bases = append(bases, base)
	}
	slices.SortFunc(bases, byOrder)
	for _, base := range bases {
		// If the type is still being declared, that will collect them.
		if _, declaring := check.objPathIdx[base]; !declaring && base.Type() != nil {
			check.collectMethods(base.(*TypeName))
		}
	}

	// The order is that of packageObjects.
	for _, aliases := range []bool{false, true} {
		for _, obj := range objs {
			if tname, ok := obj.(*TypeName); ok && check.objMap[tname].tdecl.Alias == aliases {
				check.objDecl(obj)
			}
		}
	}
	check.later(func() {
		for _, obj := range objs {
			check.objDecl(obj)
		}
	})
}

// forgoHost answers a typed macro's questions about the place in the
// package that check is at.
type forgoHost struct{ check *Checker }

var _ forgo.TypeHost = forgoHost{}

// Declared implements forgo.TypeHost.
func (h forgoHost) Declared(name string) bool { return h.check.lookup(name) != nil }

// Declare implements forgo.TypeHost.
func (h forgoHost) Declare(pos syntax.Pos, decls []syntax.Decl) { h.check.forgoDeclare(pos, decls) }

// Operand implements forgo.TypeHost.
func (h forgoHost) Operand(e syntax.Expr, probe bool) fgoeval.Operand {
	check := h.check
	if n, ok := e.(*syntax.Name); ok {
		if _, ok := check.lookup(n.Value).(*PkgName); ok {
			return fgoeval.Operand{Mode: "package"}
		}
	}

	defer func(env environment) { check.environment = env }(check.environment)
	check.forgoQuery = true
	var x operand
	check.forgoProbe(!probe, func() { check.rawExpr(nil, &x, e, nil, true) })

	var op fgoeval.Operand
	switch {
	case !x.isValid():
		if !probe {
			panic(fgoeval.Error{Err: fgoeval.ErrReported})
		}
		return op
	case x.isNil():
		op.Mode = "nil"
	default:
		switch x.mode() {
		case novalue:
			return fgoeval.Operand{Mode: "void"}
		case builtin:
			return fgoeval.Operand{Mode: "builtin"}
		case typexpr:
			op.Mode = "type"
		case constant_:
			op.Mode, op.Const = "const", x.val
		case variable:
			op.Mode = "var"
		default:
			op.Mode = "value"
		}
	}
	if !isValid(x.typ()) {
		if !probe {
			panic(fgoeval.Error{Err: fgoeval.ErrReported})
		}
		return fgoeval.Operand{}
	}
	op.Type = forgoType{check, check.scope, Unalias(x.typ())}
	if op.Mode != "type" {
		op.AssignableTo = func(t fgoeval.TypeVal) bool {
			T, ok := t.(forgoType)
			if !ok {
				return false
			}
			T.under()
			x := x
			ok, _ = x.assignableTo(check, T.typ, nil)
			return ok
		}
	}
	return op
}
