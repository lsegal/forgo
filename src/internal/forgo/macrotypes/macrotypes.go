// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package macrotypes type checks packages that use macros for tools
// that need types for the source as it was written, not as it expands.
//
// The type checker sees an expanded copy of the package. [Package.Finish]
// then transfers what it recorded to the source: a macro call has the type of
// its expansion, the call's arguments have the types they have there, and
// errors inside an expansion are reported at the call.
//
// The macros and comptime functions of imported packages are found with
// forgo.PackageLibraries. Packages that the compiler exported have them
// already. For a package type checked from source, [Libraries] returns them.
//
// Macros are only ever expanded by internal/forgo, so whatever that package
// learns to expand is handled here as well.
//
// forgopls is the main user of this package. go vet, which works on the
// expansion, only uses [PackageImporter]. As a module outside the standard
// library, gopls can't import this package: scripts/build-forgopls.sh builds it
// with an overlay that makes what it needs available.
package macrotypes

import (
	"go/ast"
	"go/token"
	"go/types"
	"internal/fgoeval"
	"internal/forgo"
	"slices"
	"strconv"
	"strings"
)

// A Package is a package that declares or imports macros, with its macro
// calls expanded.
type Package struct {
	// Source are the source files, or copies of them where string literals
	// that macros take apart have the expressions in their holes. What Finish
	// returns is for these.
	Source []*ast.File

	// Ends has the ends of the identifiers in holes that are longer than their
	// names, because they have escapes in them.
	Ends map[*ast.Ident]token.Pos

	Files []*ast.File // expanded files, to be type checked
	Info  *types.Info // to be filled in by type checking Files

	fset  *token.FileSet
	x     *forgo.Expansion
	calls map[token.Pos]*ast.CallExpr // macro calls in the source by position
	ends  map[token.Pos]token.Pos     // of the ranges that macros reported errors about
	used  []token.Pos                 // what the package's own macros refer to; see UsedByMacro
}

// TrackInputs returns an Inputs that records the files and directories that
// comptime code and macros read when a package is expanded and type checked
// with conf. Hash identifies their contents in it. The paths are absolute if
// those of the package's files are.
func TrackInputs(conf *types.Config, hash func([]byte) string) *fgoeval.Inputs {
	in := &fgoeval.Inputs{Hash: hash}
	*forgo.ConfigInputs(conf) = in
	return in
}

// HasMacros reports whether files declare macros or import packages that do,
// so that they need Expand.
func HasMacros(files []*ast.File, imp types.Importer) bool {
	return forgo.HasMacros(files, PackageImporter(imp))
}

// PackageImporter returns imp as internal/forgo, which go/types imports, needs it.
func PackageImporter(imp types.Importer) func(path string) forgo.Package {
	return func(path string) forgo.Package {
		if pkg, err := imp.Import(path); err == nil && pkg != nil {
			return pkg
		}
		return nil // type checking reports it
	}
}

// Libraries returns the macros and comptime functions that importers of the
// package with the given path and files can run, for
// forgo.SetPackageLibraries. The packages they refer to must be among the
// package's imports, or theirs, when they are used.
func Libraries(fset *token.FileSet, path string, files []forgo.SourceFile, imp types.Importer) string {
	return forgo.ExportLibraries(fset, path, files, func(path string) (forgo.Imported, bool) {
		pkg, err := imp.Import(path)
		if err != nil || pkg == nil {
			return forgo.Imported{}, false
		}
		return forgo.Imported{Package: pkg, Object: func(name string) (declared, isConst bool) {
			obj := pkg.Scope().Lookup(name)
			_, isConst = obj.(*types.Const)
			return obj != nil, isConst
		}}, true
	})
}

// DeclareMacros changes the macro declarations in files, which are otherwise
// not valid Go, to declare functions from any to any. Type checking files
// while ignoring function bodies then declares them like [Package.Finish]
// does.
func DeclareMacros(files []*ast.File) {
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && forgo.IsMacro(fd) {
				fd.Type = anyFunc(fd.Type)
			}
		}
	}
}

// Expand expands the macro calls in a copy of files, which are not modified.
// It returns nil if there are no macros they could call: they can then be
// type checked directly, as path with conf. As with ExpandMacrosImporting in
// internal/forgo, identifiers must be resolved to objects for variables that
// shadow macros to be recognized.
//
// If holes is not set, p.Source are files, and what is in the holes of string
// literals has no types.
func Expand(conf *types.Config, path string, fset *token.FileSet, files []*ast.File, holes bool) *Package {
	x := forgo.ExpandCopy(conf, path, fset, files, holes, PackageImporter(conf.Importer))
	if x == nil {
		return nil
	}
	p := &Package{
		Source: x.Source,
		Ends:   x.Ends,
		Files:  x.Files,
		Info:   newInfo(),
		fset:   fset,
		x:      x,
		calls:  map[token.Pos]*ast.CallExpr{},
		ends:   map[token.Pos]token.Pos{},
	}
	for _, e := range x.Errors {
		p.ends[e.Pos] = max(p.ends[e.Pos], e.End)
	}
	for _, call := range x.Calls {
		p.calls[call.Pos()] = call
	}
	return p
}

func newInfo() *types.Info {
	return &types.Info{
		Types:        map[ast.Expr]types.TypeAndValue{},
		Instances:    map[*ast.Ident]types.Instance{},
		Defs:         map[*ast.Ident]types.Object{},
		Uses:         map[*ast.Ident]types.Object{},
		Implicits:    map[ast.Node]types.Object{},
		Selections:   map[*ast.SelectorExpr]*types.Selection{},
		Scopes:       map[ast.Node]*types.Scope{},
		FileVersions: map[*ast.File]string{},
	}
}

// Finish completes the type checking of p.Files as pkg. It fills in info,
// whose maps must not be nil, for p.Source, and declares the macros
// in pkg as functions so that tools find them by name. It returns errs, the
// errors reported for p.Files, as errors in the source, along with those of
// macro calls that could not be expanded. conf is the configuration p.Files
// were checked with.
func (p *Package) Finish(conf *types.Config, pkg *types.Package, info *types.Info, errs []types.Error) []types.Error {
	p.transfer(info)
	p.checkMacros(conf, pkg, info)
	p.checkUnused(pkg, info)
	return p.errors(errs)
}

// transfer records in info what p.Info has for source nodes.
func (p *Package) transfer(info *types.Info) {
	copies := p.x.Copies
	sources := make(map[ast.Node]ast.Node, len(copies))
	for _, c := range copies {
		sources[c.Node] = c.Source
	}
	transfer(info.Types, p.Info.Types, copies, sources)
	transfer(info.Instances, p.Info.Instances, copies, sources)
	transfer(info.Defs, p.Info.Defs, copies, sources)
	transfer(info.Uses, p.Info.Uses, copies, sources)
	transfer(info.Implicits, p.Info.Implicits, copies, sources)
	transfer(info.Selections, p.Info.Selections, copies, sources)
	transfer(info.Scopes, p.Info.Scopes, copies, sources)
	transfer(info.FileVersions, p.Info.FileVersions, copies, sources)
	for _, r := range p.x.Results {
		if tv, ok := p.Info.Types[r.Expr]; ok {
			if _, ok := info.Types[r.Call]; !ok {
				info.Types[r.Call] = tv
			}
		}
	}
}

// transfer copies from to to, replacing copies of source nodes by the source
// nodes. The first copy of a node with an entry counts, so that information
// about related nodes comes from the same copy.
func transfer[K interface {
	comparable
	ast.Node
}, V any](to, from map[K]V, copies []forgo.Copy, sources map[ast.Node]ast.Node) {
	for k, v := range from {
		if _, ok := sources[k]; !ok {
			to[k] = v
		}
	}
	for _, c := range copies {
		k, ok := c.Node.(K)
		if !ok {
			continue
		}
		if v, ok := from[k]; ok {
			src := c.Source.(K)
			if _, ok := to[src]; !ok {
				to[src] = v
			}
		}
	}
}

// checkMacros type checks the macro declarations themselves, ignoring
// errors. The compiler never does that: a macro's signature and its Quote
// and Splice calls have no types, and its templates need not make sense
// where they are. But it resolves what can be resolved, such as the macro's
// parameters and the functions a template calls.
func (p *Package) checkMacros(conf *types.Config, pkg *types.Package, info *types.Info) {
	macroInfo := newInfo()
	var files []*ast.File
	funcTypes := map[ast.Node]*ast.FuncType{} // stand-in -> source
	for _, c := range p.x.Copies {
		src, ok := c.Source.(*ast.File)
		if !ok {
			continue
		}
		f := &ast.File{
			Package:   src.Package,
			Name:      src.Name,
			FileStart: src.FileStart,
			FileEnd:   src.FileEnd,
			Imports:   src.Imports,
			GoVersion: src.GoVersion,
		}
		macros := false
		for _, d := range src.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				if d.Tok == token.IMPORT {
					f.Decls = append(f.Decls, d)
				}
			case *ast.FuncDecl:
				if p.x.Macros[d.Name.Name] == d {
					typ := anyFunc(d.Type)
					funcTypes[typ] = d.Type
					f.Decls = append(f.Decls, &ast.FuncDecl{Name: d.Name, Type: typ, Body: d.Body})
					macros = true
				}
			}
		}
		if macros {
			files = append(files, f)
		}
	}

	mconf := *conf
	mconf.Error = func(error) {}
	types.NewChecker(&mconf, p.fset, pkg, macroInfo).Files(files)

	// The imports were declared again. Use the original objects.
	pkgNames := map[types.Object]types.Object{}
	for _, f := range files {
		for _, spec := range f.Imports {
			if spec.Name != nil {
				pkgNames[macroInfo.Defs[spec.Name]] = info.Defs[spec.Name]
			} else {
				pkgNames[macroInfo.Implicits[spec]] = info.Implicits[spec]
			}
		}
	}
	for id, obj := range macroInfo.Uses {
		p.used = append(p.used, obj.Pos())
		if orig := pkgNames[obj]; orig != nil {
			macroInfo.Uses[id] = orig
		}
	}
	// ast.Ident("name") refers to name too.
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				name, _ := strconv.Unquote(lit.Value)
				if obj := pkg.Scope().Lookup(name); obj != nil {
					p.used = append(p.used, obj.Pos())
				}
			}
			return true
		})
	}
	for n, scope := range macroInfo.Scopes {
		if typ, ok := funcTypes[n]; ok {
			info.Scopes[typ] = scope
		}
	}
	add(info.Types, macroInfo.Types)
	add(info.Instances, macroInfo.Instances)
	add(info.Defs, macroInfo.Defs)
	add(info.Uses, macroInfo.Uses)
	add(info.Implicits, macroInfo.Implicits)
	add(info.Selections, macroInfo.Selections)
	for n, scope := range macroInfo.Scopes {
		if _, ok := n.(*ast.File); !ok && funcTypes[n] == nil {
			info.Scopes[n] = scope
		}
	}

	// Resolve the names of macros in calls.
	for _, call := range p.x.Calls {
		id, _ := call.Fun.(*ast.Ident)
		if id == nil || p.x.Macros[id.Name] == nil {
			// The macro is another package's, which declares it.
			types.CheckExpr(p.fset, pkg, call.Pos(), call.Fun, info)
			continue
		}
		obj := macroInfo.Defs[p.x.Macros[id.Name].Name]
		if obj == nil {
			continue
		}
		info.Uses[id] = obj
		if pkg.Scope().Lookup(id.Name) == obj {
			use := ast.NewIdent(id.Name)
			tmp := newInfo()
			if types.CheckExpr(p.fset, pkg, token.NoPos, use, tmp) == nil {
				info.Types[id] = tmp.Types[use]
			}
		}
	}
}

// add adds the entries of from that to doesn't have.
func add[K comparable, V any](to, from map[K]V) {
	for k, v := range from {
		if _, ok := to[k]; !ok {
			to[k] = v
		}
	}
}

// anyFunc returns the type of a macro with signature typ, where Node may
// only be a placeholder.
func anyFunc(typ *ast.FuncType) *ast.FuncType {
	return &ast.FuncType{
		Func:    typ.Func,
		Params:  anyFields(typ.Params),
		Results: anyFields(typ.Results),
	}
}

// anyFields returns fields with every type that is just a name, or ... and a
// name, replaced by any. It leaves ast.Node.
func anyFields(fields *ast.FieldList) *ast.FieldList {
	if fields == nil {
		return nil
	}
	list := make([]*ast.Field, len(fields.List))
	for i, f := range fields.List {
		var typ ast.Expr = &ast.Ident{NamePos: f.Type.Pos(), Name: "any"}
		switch t := f.Type.(type) {
		case *ast.SelectorExpr:
			typ = t
		case *ast.Ellipsis:
			if sel, ok := t.Elt.(*ast.SelectorExpr); ok {
				typ = sel
			}
			typ = &ast.Ellipsis{Ellipsis: t.Ellipsis, Elt: typ}
		}
		list[i] = &ast.Field{Names: f.Names, Type: typ}
	}
	return &ast.FieldList{Opening: fields.Opening, List: list, Closing: fields.Closing}
}

// checkUnused type checks the arguments and holes that are not part of their
// macro's expansion, as far as that is possible.
func (p *Package) checkUnused(pkg *types.Package, info *types.Info) {
	check := func(x ast.Expr) {
		if _, ok := info.Types[x]; ok {
			return
		}
		used := false
		ast.Inspect(x, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				used = used || info.Defs[id] != nil || info.Uses[id] != nil
			}
			_, isLit := n.(*ast.BasicLit) // with its own holes
			return !used && !isLit
		})
		if !used {
			types.CheckExpr(p.fset, pkg, x.Pos(), x, info) // ignore errors
		}
	}
	for _, call := range p.x.Calls {
		for _, arg := range call.Args {
			check(arg)
		}
	}
	for _, x := range p.x.Holes {
		check(x)
	}
}

// errors returns errs, and the errors from expanding macros, as errors in
// the source.
func (p *Package) errors(errs []types.Error) []types.Error {
	var out []types.Error
	// An argument that a macro uses several times has its errors reported
	// as often, and those that kept a typed macro from being expanded are found
	// again. Errors starting with a tab continue the one before.
	type key struct {
		pos token.Pos
		msg string
	}
	seen := map[key]bool{}
	for _, e := range p.x.Errors {
		out = append(out, types.Error{Fset: p.fset, Pos: e.Pos, Msg: e.Msg})
		seen[key{e.Pos, e.Msg}] = true
	}
	out = append(out, p.uncalled()...)
	drop := false
	for _, e := range errs {
		if e.Soft && len(p.x.Errors) > 0 {
			// Something is unused. A macro call that could not be expanded
			// may have used it, such as in a hole of a string.
			drop = true
			continue
		}
		if call := p.calls[e.Pos]; call != nil {
			e.Msg += " (in expansion of macro " + macroName(call) + ")"
		}
		if !strings.HasPrefix(e.Msg, "\t") {
			k := key{e.Pos, e.Msg}
			drop = seen[k]
			seen[k] = true
		}
		if !drop {
			out = append(out, e)
		}
	}
	return out
}

// uncalled returns an error for each use of another package's macro that is
// left after expanding. Importers see it as a function, but it isn't one.
func (p *Package) uncalled() []types.Error {
	var errs []types.Error
	for id, obj := range p.Info.Uses {
		if fn, ok := obj.(*types.Func); ok && fn.Pkg() != nil && fn.Signature().Recv() == nil &&
			p.x.Macros[fgoeval.Qualified(fn.Pkg().Path(), fn.Name())] != nil {
			msg := "macro " + fn.Name() + " can only be called"
			errs = append(errs, types.Error{Fset: p.fset, Pos: id.Pos(), Msg: msg})
		}
	}
	slices.SortFunc(errs, func(a, b types.Error) int { return int(a.Pos - b.Pos) })
	return errs
}

// macroName returns the name of the macro that call calls.
func macroName(call *ast.CallExpr) string {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return "" // can't happen
}

// LibraryErrors returns errs, from type checking a package, without positions
// in the source of other packages' comptime functions, which is not a file.
// The type checker adds where such a function is called from: that is where
// the error is in the package.
func LibraryErrors(fset *token.FileSet, errs []types.Error) []types.Error {
	var out []types.Error
	for i := 0; i < len(errs); i++ {
		e := errs[i]
		if forgo.InLibrary(fset, e.Pos) && i+1 < len(errs) && strings.HasPrefix(errs[i+1].Msg, "\t") {
			i++
			msg := e.Msg
			e = errs[i]
			e.Msg = msg
		}
		out = append(out, e)
	}
	return out
}

// Range returns the source range to report something at that was found at
// pos in the expanded files, where it has the range from start to end. If pos
// is in code that comes from a macro, that is the macro call. inMacro reports
// whether it is. If a macro reported an error at pos, it is the range of that.
func (p *Package) Range(pos, start, end token.Pos) (_, _ token.Pos, inMacro bool) {
	if call := p.calls[pos]; call != nil {
		return call.Pos(), call.End(), true
	}
	if end := p.ends[pos]; end.IsValid() {
		return pos, end, false
	}
	if pos < start || end < pos {
		// The range includes code from a macro.
		return pos, pos, false
	}
	return start, end, false
}

// InLibrary reports whether what is at pos in the expanded files is the code
// of another package's macro.
func (p *Package) InLibrary(pos token.Pos) bool {
	call := p.calls[pos]
	return call != nil && p.x.Macros[macroName(call)] == nil
}

// UsedByMacro reports whether one of the package's macros uses something
// declared between start and end. The macros are not in the expanded files,
// but importers can call them.
func (p *Package) UsedByMacro(start, end token.Pos) bool {
	return slices.ContainsFunc(p.used, func(pos token.Pos) bool { return start <= pos && pos < end })
}

// Overlaps reports whether the source range from start to end has any part
// of a macro call in it. Text edits computed from the expanded files can't be
// applied there.
func (p *Package) Overlaps(start, end token.Pos) bool {
	if !end.IsValid() {
		end = start
	}
	for _, call := range p.x.Calls {
		if start < call.End() && call.Pos() <= end {
			return true
		}
	}
	return false
}
