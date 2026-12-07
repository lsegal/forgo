// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"internal/fgoeval"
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
	Pos token.Pos // position in the source of the call, or of the argument at fault
	Msg string
}

// HasMacros reports whether files declare macros.
func HasMacros(files []*ast.File) bool {
	for _, f := range files {
		for _, d := range f.Decls {
			if isMacroDecl(d) {
				return true
			}
		}
	}
	return false
}

func isMacroDecl(d ast.Decl) bool {
	fd, ok := d.(*ast.FuncDecl)
	return ok && fd.Recv == nil && IsMacro(fd)
}

// ExpandCopy expands the macro calls in files the way [ExpandMacros] does,
// but leaves files alone and keeps going after errors. It returns nil if
// files declare no macros.
func ExpandCopy(fset *token.FileSet, files []*ast.File) *Expansion {
	if !HasMacros(files) {
		return nil
	}
	x := &Expansion{Macros: map[string]*ast.FuncDecl{}}
	for _, f := range files {
		for _, d := range f.Decls {
			if isMacroDecl(d) {
				fd := d.(*ast.FuncDecl)
				x.Macros[fd.Name.Name] = fd
			}
		}
	}

	ex := newExpander(fset)
	cp := &copyExpand{
		x:       x,
		source:  map[ast.Node]ast.Node{},
		copying: true,
		failing: map[*ast.FuncDecl]bool{},
		seen:    map[ExpandError]bool{},
	}
	ex.cp = cp
	ex.interp.Copied = cp.copied

	// Copy what the expander writes to: files, imports, which it marks as
	// used, and functions with macro calls.
	for _, f := range files {
		nf := &ast.File{
			Doc:       f.Doc,
			Package:   f.Package,
			Name:      f.Name,
			FileStart: f.FileStart,
			FileEnd:   f.FileEnd,
			Comments:  f.Comments,
			GoVersion: f.GoVersion,
		}
		for _, d := range f.Decls {
			switch fd, _ := d.(*ast.FuncDecl); {
			case fd != nil && (isMacroDecl(d) || cp.findCalls(fd)):
				d = ex.interp.copyTree(d, nil).(ast.Decl)
			case fd == nil:
				if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.IMPORT {
					gd = ex.interp.copyTree(gd, nil).(*ast.GenDecl)
					for _, spec := range gd.Specs {
						if spec, ok := spec.(*ast.ImportSpec); ok {
							nf.Imports = append(nf.Imports, spec)
						}
					}
					d = gd
				}
			}
			nf.Decls = append(nf.Decls, d)
		}
		x.Copies = append(x.Copies, Copy{nf, f})
		x.Files = append(x.Files, nf)
	}
	cp.copying = false

	// Without libraries, which can fail to parse, there are no errors.
	if err := ex.expand(x.Files, nil); err != nil {
		panic(err)
	}
	return x
}

// maxCopiedNodes limits the size of a macro call's expansion, which can grow
// exponentially: forgopls must survive whatever is being typed.
const maxCopiedNodes = 1 << 16

var errTooLarge = errors.New("expansion is too large")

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
func (cp *copyExpand) findCalls(fd *ast.FuncDecl) bool {
	if fd.Body == nil {
		return false
	}
	n := len(cp.x.Calls)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if _, ok := macroFor(cp.x.Macros, call); ok {
				cp.x.Calls = append(cp.x.Calls, call)
			}
		}
		return true
	})
	return len(cp.x.Calls) > n
}

// owns reports whether fd is a copy, which the expander may write to.
func (cp *copyExpand) owns(fd *ast.FuncDecl) bool { return cp.source[fd] != nil }

// copied implements Interp.Copied.
func (cp *copyExpand) copied(node, orig ast.Node, template bool) {
	if cp.copying {
		cp.source[node] = orig
		cp.x.Copies = append(cp.x.Copies, Copy{node, orig})
		return
	}
	if cp.nodes++; cp.nodes > maxCopiedNodes {
		panic(errTooLarge)
	}
	// An argument can have code from another macro's template in it.
	if src, ok := cp.source[orig]; ok && !template {
		cp.source[node] = src
		cp.x.Copies = append(cp.x.Copies, Copy{node, src})
	}
}

// start prepares for running the macro.
func (cp *copyExpand) start(ex *expander, fdecl *ast.FuncDecl, call *ast.CallExpr) error {
	if ex.depth == 0 {
		cp.nodes = 0
	}
	ex.interp.TemplatePos = call.Pos()
	switch {
	case ex.depth >= fgoeval.MaxMacroDepth:
		cp.failing[fdecl] = true
		return fgoeval.ErrMacroDepth
	case cp.failing[fdecl]:
		return fgoeval.ErrMacroDepth
	case cp.nodes >= maxCopiedNodes:
		return errTooLarge
	}
	return nil
}

// recover is deferred while running a macro. Whatever goes wrong there must
// not bring forgopls down.
func (cp *copyExpand) recover(err *error) {
	switch r := recover(); r {
	case nil:
	case errTooLarge:
		*err = errTooLarge
	default:
		*err = errors.New("produced invalid syntax")
	}
}

// failed records that call could not be expanded, because of what is at pos, and returns the invalid
// call to use instead.
func (cp *copyExpand) failed(call *ast.CallExpr, pos token.Pos, format string, args ...any) *ast.CallExpr {
	e := ExpandError{pos, fmt.Sprintf(format, args...)}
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
