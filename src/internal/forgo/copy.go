// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"errors"
	"go/ast"
	"go/token"
	"internal/fgoeval"
	"maps"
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

	// Macros are the package's macros by name, which are not in Files, and
	// those of other packages by qualified name.
	Macros map[string]*ast.FuncDecl

	Copies  []Copy          // copies of source nodes in Files, in expansion order
	Calls   []*ast.CallExpr // macro calls in the source
	Results []Result        // what macro calls used as expressions expanded to
	Errors  []ExpandError   // macro calls that could not be expanded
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
	Pos token.Pos // position in the source of the call, or of what is at fault
	End token.Pos // of what the macro reports an error about, if valid
	Msg string
}

// HasMacros reports whether files declare macros, or import packages that
// make macros available. importPkg is as for [ExpandMacrosImporting].
func HasMacros(files []*ast.File, importPkg func(path string) Package) bool {
	for _, f := range files {
		for _, d := range f.Decls {
			if isMacroDecl(d) {
				return true
			}
		}
	}
	ex := newExpander(token.NewFileSet())
	ex.imports(files, importPkg)
	return len(ex.macros) > 0
}

func isMacroDecl(d ast.Decl) bool {
	fd, ok := d.(*ast.FuncDecl)
	return ok && fd.Recv == nil && IsMacro(fd)
}

// ExpandCopy expands the macro calls in files the way
// [ExpandMacrosImporting] does, but leaves files alone and keeps going after
// errors. It returns nil if there are no macros files could call.
//
// Conf and path are as for [ExpandTypedMacros].
func ExpandCopy(conf any, path string, fset *token.FileSet, files []*ast.File, importPkg func(path string) Package) *Expansion {
	ex := newExpander(fset)
	ex.conf, ex.pkgPath = conf, path
	imports, err := ex.imports(files, importPkg)
	if err != nil {
		return nil // can't happen: forgopls only has libraries that parse
	}
	x := &Expansion{Macros: maps.Clone(ex.macros)}
	for _, f := range files {
		for _, d := range f.Decls {
			if isMacroDecl(d) {
				fd := d.(*ast.FuncDecl)
				x.Macros[fd.Name.Name] = fd
			}
		}
	}

	if len(x.Macros) == 0 {
		return nil
	}

	cp := &copyExpand{
		x:       x,
		source:  map[ast.Node]ast.Node{},
		shared:  map[ast.Decl]bool{},
		results: map[ast.Node]*ast.CallExpr{},
		copying: true,
		failing: map[*ast.FuncDecl]bool{},
		seen:    map[ExpandError]bool{},
	}
	ex.cp = cp
	ex.interp.Copied = cp.copied

	// Copy what the expander writes to: files, imports, which it marks as
	// used, and functions with macro calls.
	for i, f := range files {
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
			case fd != nil && (isMacroDecl(d) || cp.findCalls(ex, fd, imports[i])):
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
				d = gd
			} else if isMacroDecl(d) || cp.findCalls(ex, d, imports[i]) {
				d = ex.interp.copyTree(d).(ast.Decl)
			} else {
				cp.shared[d] = true
			}
			nf.Decls = append(nf.Decls, d)
		}
		x.Copies = append(x.Copies, Copy{nf, f})
		x.Files = append(x.Files, nf)
	}
	cp.copying = false

	if err := ex.expand(x.Files, importPkg); err != nil {
		panic(err) // can't happen: the libraries are parsed already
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
	source  map[ast.Node]ast.Node      // copy -> source node
	shared  map[ast.Decl]bool          // declarations that are the source's own
	results map[ast.Node]*ast.CallExpr // see Expansion.Results
	copying bool                       // copying the source, before expanding anything
	nodes   int                        // nodes copied for the current call in the source
	failing map[*ast.FuncDecl]bool     // macros found to nest too deeply
	seen    map[ExpandError]bool
}

// findCalls records the macro calls in fd and reports whether it has any.
func (cp *copyExpand) findCalls(ex *expander, fd *ast.FuncDecl, imports []*fileImport) bool {
	if fd.Body == nil {
		return false
	}
	n := len(cp.x.Calls)
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			_, ok := macroFor(cp.x.Macros, call)
			if !ok {
				imp, _ := ex.libraryMacro(call, imports)
				ok = imp != nil
			}
			if ok {
				cp.x.Calls = append(cp.x.Calls, call)
			}
		}
		return true
	})
	return len(cp.x.Calls) > n
}

// owns reports whether n is a copy, which the expander may write to.
func (cp *copyExpand) owns(n ast.Node) bool { return cp.source[n] != nil }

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
	// A typed macro's arguments have the typed macro calls in them expanded.
	if call := cp.results[orig]; call != nil {
		cp.result(call, node.(ast.Expr))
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

// report records e once.
func (cp *copyExpand) report(e ExpandError) {
	if !cp.seen[e] {
		cp.seen[e] = true
		cp.x.Errors = append(cp.x.Errors, e)
	}
}

// expanded records that call expanded to e.
func (cp *copyExpand) expanded(call *ast.CallExpr, e ast.Expr) {
	if src, ok := cp.source[call].(*ast.CallExpr); ok {
		cp.result(src, e)
	}
}

func (cp *copyExpand) result(src *ast.CallExpr, e ast.Expr) {
	if cp.results[e] != src {
		cp.results[e] = src
		cp.x.Results = append(cp.x.Results, Result{src, e})
	}
}
