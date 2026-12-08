// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"cmp"
	"errors"
	"go/ast"
	"go/token"
	"internal/fgoeval"
	"maps"
	"slices"
)

// An Expansion is a package with its macro calls expanded in a copy of its
// syntax trees, for tools such as forgopls that type check the expansion but
// work on the source. See [ExpandCopy].
type Expansion struct {
	// Source are the source files. Those with string literals that a macro
	// may take apart are copies, where the literals have the expressions in
	// their holes (see ast.BasicLit). Everything below that refers to the
	// source refers to these files.
	Source []*ast.File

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
	Holes   []ast.Expr      // expressions in the holes of literals in Source

	// Ends has the ends of the identifiers in Holes that are longer than
	// their names, because they have escapes in them.
	Ends map[*ast.Ident]token.Pos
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
// Conf and path are as for [ExpandTypedMacros]. If holes is not set, files are
// Expansion.Source, and it has no Holes.
func ExpandCopy(conf any, path string, fset *token.FileSet, files []*ast.File, holes bool, importPkg func(path string) Package) *Expansion {
	ex := newExpander(fset)
	ex.conf, ex.pkgPath = conf, path
	imports, err := ex.imports(files, importPkg)
	if err != nil {
		return nil // can't happen: forgopls only has libraries that parse
	}
	x := &Expansion{Macros: maps.Clone(ex.macros), Ends: map[*ast.Ident]token.Pos{}}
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
		lits:    map[*ast.BasicLit]bool{},
		shared:  map[ast.Decl]bool{},
		results: map[ast.Node]*ast.CallExpr{},
		copying: true,
		failing: map[*ast.FuncDecl]bool{},
		seen:    map[ExpandError]bool{},
	}
	ex.cp = cp
	ex.interp.Copied = cp.copied
	ex.interp.Hole = func(lit *ast.BasicLit, x ast.Expr, ends map[*ast.Ident]token.Pos) { cp.hole(ex, lit, x, ends) }
	ex.interp.MaxNodes = maxCopiedNodes

	// Copy what the expander writes to: files, imports, which it marks as
	// used, and functions with macro calls.
	for i, f := range files {
		src := *f
		src.Decls = nil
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
			calls := false
			if !isMacroDecl(d) {
				d, calls = cp.sourceDecl(ex, d, imports[i], holes)
			}
			src.Decls = append(src.Decls, d)
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.IMPORT {
				gd = ex.interp.copyTree(gd).(*ast.GenDecl)
				for _, spec := range gd.Specs {
					if spec, ok := spec.(*ast.ImportSpec); ok {
						nf.Imports = append(nf.Imports, spec)
					}
					d = gd
				}
				d = gd
			} else if isMacroDecl(d) || calls {
				d = ex.interp.copyTree(d).(ast.Decl)
			} else {
				cp.shared[d] = true
			}
			nf.Decls = append(nf.Decls, d)
		}
		if !slices.Equal(src.Decls, f.Decls) {
			f = &src
		}
		x.Source = append(x.Source, f)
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
	lits    map[*ast.BasicLit]bool     // literals in x.Source that can get holes
	copying bool                       // copying the source, before expanding anything
	nodes   int                        // nodes copied for the current call in the source
	failing map[*ast.FuncDecl]bool     // macros found to nest too deeply
	seen    map[ExpandError]bool
}

// sourceDecl returns what x.Source has for d: a copy if it has both macro
// calls and string literals that can have holes, and those are wanted.
func (cp *copyExpand) sourceDecl(ex *expander, d ast.Decl, imports []*fileImport, holes bool) (_ ast.Decl, calls bool) {
	src := d
	if holes && len(holeLits(d)) > 0 {
		src = new(Interp).copyTree(d).(ast.Decl)
	}
	if !cp.findCalls(ex, src, imports) {
		return d, false
	}
	if src != d {
		for _, lit := range holeLits(src) {
			lit.Holes = nil // d may be from an Expansion itself
			cp.lits[lit] = true
		}
	}
	return src, true
}

// holeLits returns the string literals in n that can have holes, other than
// those in the holes of others.
func holeLits(n ast.Node) (lits []*ast.BasicLit) {
	ast.Inspect(n, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if ok && lit.Kind == token.STRING && fgoeval.HasHoles(lit.Value) {
			lits = append(lits, lit)
		}
		return !ok
	})
	return lits
}

// hole implements Interp.Hole.
func (cp *copyExpand) hole(ex *expander, lit *ast.BasicLit, x ast.Expr, ends map[*ast.Ident]token.Pos) {
	src, ok := cp.source[lit].(*ast.BasicLit)
	if !ok || !cp.lits[src] {
		return
	}
	// The expander writes to x, and a literal can be taken apart many times.
	i, found := slices.BinarySearchFunc(src.Holes, x.Pos(), func(h ast.Expr, pos token.Pos) int {
		return cmp.Compare(h.Pos(), pos)
	})
	if !found {
		src.Holes = slices.Insert(src.Holes, i, new(Interp).copyTree(x).(ast.Expr))
		cp.x.Holes = append(cp.x.Holes, src.Holes[i])
		cp.findCalls(ex, src.Holes[i], ex.holes[lit.Pos()].imports)
		for _, lit := range holeLits(src.Holes[i]) {
			cp.lits[lit] = true
		}
	}
	sources := nodesIn(src.Holes[i])
	for i, n := range nodesIn(x) {
		cp.source[n] = sources[i]
		if n, ok := n.(*ast.Ident); ok && !found {
			id := sources[i].(*ast.Ident)
			id.Obj = nil // only findCalls needs it
			if end, ok := ends[n]; ok {
				cp.x.Ends[id] = end
			}
		}
	}
}

// nodesIn returns the nodes in x, without those in holes.
func nodesIn(x ast.Expr) (nodes []ast.Node) {
	ast.Inspect(x, func(n ast.Node) bool {
		if n != nil {
			nodes = append(nodes, n)
		}
		_, isLit := n.(*ast.BasicLit)
		return !isLit
	})
	return nodes
}

// findCalls records the macro calls in n and reports whether it has any.
func (cp *copyExpand) findCalls(ex *expander, n ast.Node, imports []*fileImport) bool {
	before := len(cp.x.Calls)
	ast.Inspect(n, func(n ast.Node) bool {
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
		_, isLit := n.(*ast.BasicLit) // which may have holes from before
		return !isLit
	})
	return len(cp.x.Calls) > before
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
