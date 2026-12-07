// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"reflect"
)

// An Expansion is a package with its macro calls expanded in a copy of its
// syntax trees, for tools such as forgopls that type check the expansion but
// work on the source. See [ExpandCopy].
type Expansion struct {
	// Files are the expanded files, in the order of the source files. They
	// share every declaration without macro calls with the source.
	//
	// Nodes copied from the source, including macro arguments, keep their
	// positions. Nodes that come from a macro's own code have the position
	// of the macro call in the source.
	Files []*ast.File

	Macros  map[string]*ast.FuncDecl // macros by name, removed from Files
	Copies  []Copy                   // copies of source nodes in Files, in expansion order
	Calls   []*ast.CallExpr          // macro calls in the source
	Results []Result                 // what macro calls used as expressions expanded to
	Errors  []ExpandError            // macro calls that could not be expanded
}

// A Copy relates a node in an expanded file to the source node it is a copy
// of. A macro argument has a copy for each time the macro uses it.
type Copy struct{ Node, Source ast.Node }

// A Result is the expansion of a macro call used as an expression.
type Result struct {
	Call *ast.CallExpr // in the source
	Expr ast.Expr      // in the expanded files
}

// An ExpandError is a macro call that could not be expanded. The expanded
// files have an invalid call with the same arguments in its place, which
// type checks without further errors.
type ExpandError struct {
	Pos token.Pos // position of the call in the source
	Msg string
}

// ExpandCopy expands the macro calls in files the way [ExpandMacros] does,
// but leaves files alone and keeps going after errors. It returns nil if
// files declare no macros.
func ExpandCopy(fset *token.FileSet, files []*ast.File) *Expansion {
	x := &Expansion{Macros: map[string]*ast.FuncDecl{}}
	kept := make([][]ast.Decl, len(files))
	for i, f := range files {
		kept[i] = removeMacros(f.Decls, x.Macros)
	}
	if len(x.Macros) == 0 {
		return nil
	}

	ex := newExpander(fset, x.Macros)
	cp := &copyExpand{
		x:       x,
		source:  map[ast.Node]ast.Node{},
		copying: true,
		failing: map[*ast.FuncDecl]bool{},
		seen:    map[ExpandError]bool{},
	}
	ex.cp = cp
	for i, f := range files {
		for j, d := range kept[i] {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil && cp.findCalls(ex, fd) {
				kept[i][j] = cp.copy(fd, nil, token.NoPos).(*ast.FuncDecl)
			}
		}
		// Not a copy of *f: f.Scope and f.Unresolved, like ast.Ident.Obj,
		// may be set concurrently by gopls.
		nf := &ast.File{
			Doc:       f.Doc,
			Package:   f.Package,
			Name:      f.Name,
			Decls:     kept[i],
			FileStart: f.FileStart,
			FileEnd:   f.FileEnd,
			Imports:   f.Imports,
			Comments:  f.Comments,
			GoVersion: f.GoVersion,
		}
		x.Copies = append(x.Copies, Copy{nf, f})
		x.Files = append(x.Files, nf)
	}
	cp.copying = false
	for _, f := range x.Files {
		for _, d := range f.Decls {
			// Only copied declarations have macro calls, and the others
			// must not be written to.
			if fd, ok := d.(*ast.FuncDecl); ok && cp.source[fd] != nil {
				ex.block(fd.Body)
			}
		}
	}
	return x
}

// maxCopiedNodes limits the size of a macro call's expansion, which can grow
// exponentially: forgopls must survive whatever is being typed.
const maxCopiedNodes = 1 << 16

// copyExpand is the part of an expander specific to ExpandCopy.
type copyExpand struct {
	x       *Expansion
	source  map[ast.Node]ast.Node  // copy -> source node
	copying bool                   // copying the source, before expanding anything
	nodes   int                    // nodes copied for the current call in the source
	failing map[*ast.FuncDecl]bool // macros found to nest too deeply
	seen    map[ExpandError]bool
}

// findCalls records the macro calls in fd and reports whether it has any.
func (cp *copyExpand) findCalls(ex *expander, fd *ast.FuncDecl) bool {
	n := len(cp.x.Calls)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if _, ok := ex.macroFor(call); ok {
				cp.x.Calls = append(cp.x.Calls, call)
			}
		}
		return true
	})
	return len(cp.x.Calls) > n
}

var errTooLarge = errors.New("expansion is too large")

// eval runs the macro and returns a copy of the node it produced that shares
// nothing with the macro or the call's arguments. If that fails, it records
// the error and returns an invalid call.
func (cp *copyExpand) eval(ex *expander, fdecl *ast.FuncDecl, call *ast.CallExpr) (node ast.Node) {
	if ex.depth == 0 {
		cp.nodes = 0
	}
	defer func() {
		// A macro can build a malformed tree, such as a statement spliced
		// where an expression is needed, which panics.
		if r := recover(); r != nil {
			err, ok := r.(error)
			if !ok || err != errTooLarge {
				err = fmt.Errorf("produced invalid syntax")
			}
			node = cp.failed(call, err)
		}
	}()
	if cp.failing[fdecl] {
		return cp.failed(call, errMacroDepth)
	}
	if cp.nodes >= maxCopiedNodes {
		return cp.failed(call, errTooLarge)
	}
	n, err := ex.runMacro(fdecl, call)
	if err != nil {
		if err == errMacroDepth {
			cp.failing[fdecl] = true
		}
		return cp.failed(call, err)
	}
	if n == nil {
		return cp.failed(call, errors.New("produced no syntax"))
	}
	args := map[ast.Node]bool{}
	for _, a := range call.Args {
		ast.Inspect(a, func(n ast.Node) bool {
			if n != nil {
				args[n] = true
			}
			return true
		})
	}
	return cp.copy(n, args, call.Pos())
}

// failed records that call could not be expanded and returns the invalid
// call to use instead.
func (cp *copyExpand) failed(call *ast.CallExpr, err error) *ast.CallExpr {
	name := call.Fun.(*ast.Ident).Name
	e := ExpandError{call.Pos(), fmt.Sprintf("macro %s: %v", name, err)}
	if !cp.seen[e] {
		cp.seen[e] = true
		cp.x.Errors = append(cp.x.Errors, e)
	}
	return &ast.CallExpr{
		Fun:    &ast.BadExpr{From: call.Pos(), To: call.Lparen},
		Lparen: call.Lparen,
		Args:   call.Args,
		Rparen: call.Rparen,
	}
}

// expanded records that call expanded to e.
func (cp *copyExpand) expanded(call *ast.CallExpr, e ast.Expr) {
	if src, ok := cp.source[call].(*ast.CallExpr); ok {
		cp.x.Results = append(cp.x.Results, Result{src, e})
	}
}

// copy returns a deep copy of n. If args is nil, n is source syntax.
// Otherwise n was produced by a macro called at pos with args, and only the
// nodes in args and below them are source syntax. The others get position
// pos.
func (cp *copyExpand) copy(n ast.Node, args map[ast.Node]bool, pos token.Pos) ast.Node {
	if args[n] {
		args, pos = nil, token.NoPos
	}
	cp.nodes++
	if !cp.copying && cp.nodes > maxCopiedNodes {
		panic(errTooLarge)
	}
	old := reflect.ValueOf(n).Elem()
	nn := reflect.New(old.Type())
	for i := range old.NumField() {
		t := old.Type().Field(i).Type
		switch t {
		case objectType, scopeType:
			// Deprecated object resolution; go/types doesn't use it.
			continue
		case commentType:
			nn.Elem().Field(i).Set(old.Field(i))
			continue
		}
		nn.Elem().Field(i).Set(cp.copyValue(old.Field(i), args, pos))
	}
	res := nn.Interface().(ast.Node)
	src, ok := cp.source[n]
	if !ok && cp.copying {
		src, ok = n, true
	}
	if ok {
		cp.source[res] = src
		cp.x.Copies = append(cp.x.Copies, Copy{res, src})
	}
	return res
}

func (cp *copyExpand) copyValue(v reflect.Value, args map[ast.Node]bool, pos token.Pos) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return v
		}
		if n, ok := v.Interface().(ast.Node); ok {
			return reflect.ValueOf(cp.copy(n, args, pos))
		}
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		s := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			s.Index(i).Set(cp.copyValue(v.Index(i), args, pos))
		}
		return s
	}
	if v.Type() == posType && pos.IsValid() && v.Int() != 0 {
		return reflect.ValueOf(pos)
	}
	return v
}

var (
	objectType  = reflect.TypeFor[*ast.Object]()
	scopeType   = reflect.TypeFor[*ast.Scope]()
	commentType = reflect.TypeFor[*ast.CommentGroup]()
	posType     = reflect.TypeFor[token.Pos]()
)
