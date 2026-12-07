// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package macrotypes type checks packages that use //fgo:macro for tools
// that need types for the source as it was written, not as it expands.
//
// The type checker sees an expanded copy of the package. [Package.Finish]
// then transfers what it recorded to the source: a macro call has the type of
// its expansion, the call's arguments have the types they have there, and
// errors inside an expansion are reported at the call.
//
// Macros are only ever expanded by internal/forgo, so whatever that package
// learns to expand is handled here as well.
//
// forgopls is the user of this package. scripts/build-forgopls.sh copies it,
// internal/forgo and internal/fgoeval into gopls, which as a module outside
// the standard library can't import them.
package macrotypes

import (
	"go/ast"
	"go/token"
	"go/types"
	"internal/forgo"
	"strings"
)

// A Package is a package that declares macros, with its macro calls
// expanded.
type Package struct {
	Files []*ast.File // expanded files, to be type checked
	Info  *types.Info // to be filled in by type checking Files

	fset  *token.FileSet
	x     *forgo.Expansion
	calls map[token.Pos]*ast.CallExpr // macro calls in the source by position
	ends  map[token.Pos]token.Pos     // of the ranges that macros reported errors about
}

// HasMacros reports whether files declare macros, so that they need Expand.
func HasMacros(files []*ast.File) bool { return forgo.HasMacros(files) }

// Expand expands the macro calls in a copy of files, which are not modified.
// It returns nil if files declare no macros: they can then be type checked
// directly. As with ExpandMacrosImporting in internal/forgo, identifiers must
// be resolved to objects for variables that shadow macros to be recognized.
func Expand(fset *token.FileSet, files []*ast.File) *Package {
	x := forgo.ExpandCopy(fset, files)
	if x == nil {
		return nil
	}
	p := &Package{
		Files: x.Files,
		Info:  newInfo(),
		fset:  fset,
		x:     x,
		calls: map[token.Pos]*ast.CallExpr{},
		ends:  map[token.Pos]token.Pos{},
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
// whose maps must not be nil, for the source files, and declares the macros
// in pkg as functions so that tools find them by name. It returns errs, the
// errors reported for p.Files, as errors in the source, along with those of
// macro calls that could not be expanded. conf is the configuration p.Files
// were checked with.
func (p *Package) Finish(conf *types.Config, pkg *types.Package, info *types.Info, errs []types.Error) []types.Error {
	p.transfer(info)
	p.checkMacros(conf, pkg, info)
	p.checkUnusedArgs(pkg, info)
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
					// Node may only be a placeholder; use any.
					typ := &ast.FuncType{
						Func:    d.Type.Func,
						Params:  anyFields(d.Type.Params),
						Results: anyFields(d.Type.Results),
					}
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
		if orig := pkgNames[obj]; orig != nil {
			macroInfo.Uses[id] = orig
		}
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
		id := call.Fun.(*ast.Ident)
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

// checkUnusedArgs type checks the arguments that are not part of their
// macro's expansion, as far as that is possible.
func (p *Package) checkUnusedArgs(pkg *types.Package, info *types.Info) {
	for _, call := range p.x.Calls {
		for _, arg := range call.Args {
			if _, ok := info.Types[arg]; ok {
				continue
			}
			used := false
			ast.Inspect(arg, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					used = used || info.Defs[id] != nil || info.Uses[id] != nil
				}
				return !used
			})
			if !used {
				types.CheckExpr(p.fset, pkg, arg.Pos(), arg, info) // ignore errors
			}
		}
	}
}

// errors returns errs, and the errors from expanding macros, as errors in
// the source.
func (p *Package) errors(errs []types.Error) []types.Error {
	var out []types.Error
	for _, e := range p.x.Errors {
		out = append(out, types.Error{Fset: p.fset, Pos: e.Pos, Msg: e.Msg})
	}
	// An argument that a macro uses several times has its errors reported
	// as often. Errors starting with a tab continue the one before.
	type key struct {
		pos token.Pos
		msg string
	}
	seen := map[key]bool{}
	drop := false
	for _, e := range errs {
		if call := p.calls[e.Pos]; call != nil {
			e.Msg += " (in expansion of macro " + call.Fun.(*ast.Ident).Name + ")"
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
