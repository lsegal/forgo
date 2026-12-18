// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"internal/fgoeval"
	"maps"
	"path"
	"strconv"
)

// A Package is a *types.Package, which this package can't name because
// go/types imports it.
type Package interface {
	Path() string
	Name() string
}

// SetPackageLibraries and PackageLibraries store and return the macros and
// comptime functions that importers of a *types.Package can run, as they are
// in its export data (see fgoeval.Library). go/types sets them.
var (
	SetPackageLibraries func(pkg Package, data string)
	PackageLibraries    func(pkg Package) string
)

// PackageConst returns the value and type, as fgoeval.Interp's Const does, of
// the constant called name in the package with the given path, which is one of
// pkgs or one that they depend on. hasType is the HasType of the Interp it is
// for. Package macrotypes sets it, since go/types' checker, which only
// evaluates comptime functions, has its own way to find constants.
var PackageConst func(pkgs []Package, path, name string, hasType func(string) bool) (constant.Value, fgoeval.Expr, bool)

// ImportedLibrary returns the comptime functions that pkgs make available.
func ImportedLibrary[P Package](fset *token.FileSet, pkgs []P) (*Library, error) {
	all := newLibrary()
	parsed := map[string]bool{}
	for _, pkg := range pkgs {
		_, lib, err := parseLibraries(fset, PackageLibraries(pkg), parsed)
		if err != nil {
			return nil, err
		}
		maps.Copy(all.Funcs, lib.Funcs)
		maps.Copy(all.Types, lib.Types)
		all.Methods = append(all.Methods, lib.Methods...)
	}
	return all, nil
}

func newLibrary() *Library {
	return &Library{Funcs: map[string]*ast.FuncDecl{}, Types: map[string]*ast.TypeSpec{}}
}

// libraryFile is the file name that the source of libraries is parsed under.
const libraryFile = "<library>"

// InLibrary reports whether pos is in the source of another package's macro
// or comptime function, rather than in a file of the package being checked.
func InLibrary(fset *token.FileSet, pos token.Pos) bool {
	f := fset.File(pos)
	return f != nil && f.Name() == libraryFile
}

// parseLibraries parses the libraries in data, except those in parsed, which
// it adds the others to. It returns their macros, by qualified name, and
// their comptime functions.
func parseLibraries(fset *token.FileSet, data string, parsed map[string]bool) (macros map[string]*ast.FuncDecl, out *Library, err error) {
	out = newLibrary()
	if data == "" {
		return nil, out, nil
	}
	libs, err := fgoeval.DecodeLibraries(data)
	if err != nil {
		return nil, nil, fmt.Errorf("reading macros: %v", err)
	}
	macros = map[string]*ast.FuncDecl{}
	for _, lib := range libs {
		if parsed[lib.Path] {
			continue
		}
		parsed[lib.Path] = true
		// File names come from the line directives in Src, which are
		// relative to the directory of the file unless it has none.
		file, err := parser.ParseFile(fset, libraryFile, lib.Src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, fmt.Errorf("parsing the macros of %s: %v", lib.Path, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if n, ok := n.(*ast.Ident); ok {
				n.Name = lib.Resolve(n.Name)
			}
			return true
		})
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if spec, ok := spec.(*ast.TypeSpec); ok {
						spec.Name.Name = fgoeval.Qualified(lib.Path, spec.Name.Name)
						out.Types[spec.Name.Name] = spec
					}
				}
			case *ast.FuncDecl:
				key := fgoeval.Qualified(lib.Path, d.Name.Name)
				switch {
				case d.Recv != nil:
					out.Methods = append(out.Methods, d)
				case IsMacro(d):
					macros[key] = d
				default:
					out.Funcs[key] = d
				}
			}
		}
	}
	return macros, out, nil
}

// A fileImport is an import of a file whose macros are being expanded.
type fileImport struct {
	spec *ast.ImportSpec
	pkg  Package // nil if not known
	name string  // what the file calls the package; "." for a dot import
}

func newFileImport(spec *ast.ImportSpec, importPkg func(string) Package) *fileImport {
	p, err := strconv.Unquote(spec.Path.Value)
	if err != nil || p == "C" {
		return nil
	}
	imp := &fileImport{spec: spec, name: path.Base(p)}
	if importPkg != nil && p != "unsafe" {
		if imp.pkg = importPkg(p); imp.pkg != nil {
			imp.name = imp.pkg.Name()
		}
	}
	if spec.Name != nil {
		imp.name = spec.Name.Name
	}
	return imp
}

// usedDirective marks an import as used by a macro, for the type checker.
// It is only added to syntax trees, not written in source.
const usedDirective = "//fgo:used-by-macro"

func (imp *fileImport) markUsed() {
	if ImportUsed(imp.spec) {
		return
	}
	g := &ast.CommentGroup{}
	if imp.spec.Comment != nil {
		g.List = append(g.List, imp.spec.Comment.List...)
	}
	g.List = append(g.List, &ast.Comment{Slash: imp.spec.Path.End(), Text: usedDirective})
	imp.spec.Comment = g
}

// ImportUsed reports whether a macro uses the package spec imports, so that
// it is not unused even if nothing else in the file uses it.
func ImportUsed(spec *ast.ImportSpec) bool {
	if spec.Comment == nil {
		return false
	}
	for _, c := range spec.Comment.List {
		if c.Text == usedDirective {
			return true
		}
	}
	return false
}
