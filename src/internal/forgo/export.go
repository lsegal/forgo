// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"internal/fgoeval"
	"maps"
	"slices"
	"strings"
)

// A SourceFile is a file of a package whose macros and comptime functions
// are to be exported.
type SourceFile struct {
	*ast.File        // parsed with comments
	Src       []byte // what it was parsed from
}

// An Imported is a package imported by the one being exported.
type Imported struct {
	Package

	// Object reports whether the package declares name, and whether that
	// is a constant. It doesn't matter whether macros are declared.
	Object func(name string) (declared, isConst bool)
}

// ExportLibraries returns the macros and comptime functions that packages
// importing the one with the given path and files can run, along with those
// of other packages they use, in the form [PackageLibraries] has them. It is
// "" if there are none. importPkg returns the package with the given import
// path, or false if there is no such package.
//
// The compiler does this for what it compiles, in
// cmd/compile/internal/noder/forgo_library.go. Tools that type check packages
// from source need the same; keep the two in sync. ExportLibraries copes with
// files that have errors in them: it leaves out functions that don't parse.
func ExportLibraries(fset *token.FileSet, path string, files []SourceFile, importPkg func(path string) (Imported, bool)) string {
	x := &exporter{
		fset:      fset,
		path:      path,
		files:     map[*ast.FuncDecl]*exportFile{},
		funcs:     map[string]*ast.FuncDecl{},
		consts:    map[string]bool{},
		decls:     map[string]bool{},
		types:     map[string]ast.Expr{},
		imports:   map[string]int{},
		refs:      map[string]bool{},
		libs:      map[string]*fgoeval.Library{},
		queued:    map[*ast.FuncDecl]bool{},
		importPkg: importPkg,
		libFuncs:  map[string]*ast.FuncDecl{},
		parsed:    map[string]bool{},
	}
	for _, f := range files {
		src := &exportFile{SourceFile: f}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				x.genDecl(d)
			case *ast.FuncDecl:
				if d.Recv != nil || d.Name.Name == "init" || d.Name.Name == "_" {
					continue
				}
				if d.Body == nil || !IsMacro(d) && !IsComptime(d) {
					x.decls[d.Name.Name] = true
					continue
				}
				x.funcs[d.Name.Name] = d
				x.files[d] = src
				if d.Name.IsExported() {
					x.enqueue(d)
				}
			}
		}
	}
	if len(x.queue) == 0 || files[0].Name.Name == "main" {
		return ""
	}

	x.lib = &fgoeval.Library{Path: path, Name: files[0].Name.Name}
	var out strings.Builder
	fmt.Fprintf(&out, "package %s\n", x.lib.Name)
	for len(x.queue) > 0 {
		fd := x.queue[0]
		x.queue = x.queue[1:]
		if text := x.function(fd); parses(text) {
			out.WriteString(text)
		}
	}
	x.lib.Src = out.String()
	x.lib.Refs = slices.Sorted(maps.Keys(x.refs))

	libs := []*fgoeval.Library{x.lib}
	for _, path := range slices.Sorted(maps.Keys(x.libs)) {
		libs = append(libs, x.libs[path])
	}
	return fgoeval.EncodeLibraries(libs)
}

func parses(decl string) bool {
	_, err := parser.ParseFile(token.NewFileSet(), "", "package p\n"+decl, parser.SkipObjectResolution)
	return err == nil
}

// An exporter collects the functions of a package that importers can run.
type exporter struct {
	fset   *token.FileSet
	path   string
	files  map[*ast.FuncDecl]*exportFile
	funcs  map[string]*ast.FuncDecl // macros and comptime functions
	consts map[string]bool
	decls  map[string]bool // all other package-level declarations, and consts
	types  map[string]ast.Expr

	lib     *fgoeval.Library
	imports map[string]int // indexes in lib.Imports
	refs    map[string]bool
	libs    map[string]*fgoeval.Library // other libraries used

	queue  []*ast.FuncDecl
	queued map[*ast.FuncDecl]bool

	importPkg func(path string) (Imported, bool)
	libFuncs  map[string]*ast.FuncDecl // functions of imported libraries, by qualified name
	parsed    map[string]bool          // libraries in libFuncs, by path
}

type exportFile struct {
	SourceFile
	imports  []*exportImport
	imported bool // imports is set
}

// An exportImport is an import of an exportFile.
type exportImport struct {
	*fileImport
	object func(name string) (declared, isConst bool)
	libs   []*fgoeval.Library
}

func (x *exporter) genDecl(d *ast.GenDecl) {
	for _, spec := range d.Specs {
		switch spec := spec.(type) {
		case *ast.ValueSpec:
			for _, n := range spec.Names {
				x.decls[n.Name] = true
				if d.Tok == token.CONST {
					x.consts[n.Name] = true
				}
			}
		case *ast.TypeSpec:
			x.decls[spec.Name.Name] = true
			x.types[spec.Name.Name] = spec.Type
		}
	}
}

func (x *exporter) enqueue(fd *ast.FuncDecl) {
	if !x.queued[fd] {
		x.queued[fd] = true
		x.queue = append(x.queue, fd)
	}
}

// fileImports returns the imports of src, without those that can't be
// imported.
func (x *exporter) fileImports(src *exportFile) []*exportImport {
	if src.imported {
		return src.imports
	}
	src.imported = true
	for _, spec := range src.Imports {
		var pkg Imported
		imp := newFileImport(spec, func(path string) Package {
			var ok bool
			if pkg, ok = x.importPkg(path); !ok {
				return nil
			}
			return pkg.Package
		})
		switch {
		case imp == nil:
		case imp.pkg != nil:
			data := PackageLibraries(imp.pkg)
			libs, _ := fgoeval.DecodeLibraries(data)
			macros, funcs, _ := parseLibraries(token.NewFileSet(), data, x.parsed)
			maps.Copy(x.libFuncs, macros)
			maps.Copy(x.libFuncs, funcs)
			src.imports = append(src.imports, &exportImport{imp, pkg.Object, libs})
		case spec.Path.Value == `"unsafe"`:
			imp.pkg = unsafePackage{}
			none := func(string) (bool, bool) { return false, false }
			src.imports = append(src.imports, &exportImport{imp, none, nil})
		}
	}
	return src.imports
}

type unsafePackage struct{}

func (unsafePackage) Path() string { return "unsafe" }
func (unsafePackage) Name() string { return "unsafe" }

// mark returns the identifier for name in the package with the given path.
func (x *exporter) mark(path, name string) string {
	i, ok := x.imports[path]
	if !ok {
		i = len(x.lib.Imports)
		x.imports[path] = i
		x.lib.Imports = append(x.lib.Imports, path)
	}
	return fgoeval.Marked(i, name)
}

// function returns the source of fd with the names in it marked.
func (x *exporter) function(fd *ast.FuncDecl) string {
	src := x.files[fd]
	tok := x.fset.File(fd.Pos())
	if !fd.Body.Rbrace.IsValid() || tok.Size() != len(src.Src) {
		return "" // a syntax error, or not what was parsed
	}

	// edits are the texts that replace parts of the source, by offset.
	type edit struct {
		end  token.Pos
		text string
	}
	edits := map[int]edit{}
	replace := func(from, name *ast.Ident, text string) {
		edits[tok.Offset(from.Pos())] = edit{name.End(), text}
	}

	w := &names{typeExpr: func(name string) ast.Expr { return x.types[name] }}
	// Expansions refer to what templates do. Comptime functions are
	// evaluated from their source, and need the values of constants.
	w.use = func(n *ast.Ident, sel *ast.SelectorExpr) bool {
		if f := x.funcs[n.Name]; f != nil {
			x.enqueue(f)
			if w.template && !IsMacro(f) {
				x.refs[fgoeval.Qualified(x.path, n.Name)] = true
			}
			replace(n, n, x.mark(x.path, n.Name))
			return sel == nil
		}
		if x.decls[n.Name] {
			if w.template || x.consts[n.Name] {
				x.refs[fgoeval.Qualified(x.path, n.Name)] = true
			}
			replace(n, n, x.mark(x.path, n.Name))
			return sel == nil
		}
		for _, imp := range x.fileImports(src) {
			name := n
			if imp.name == "." {
				if !n.IsExported() || !x.use(imp, n.Name, w.template) {
					continue
				}
			} else if sel != nil && imp.name == n.Name {
				name = sel.Sel
				x.use(imp, name.Name, w.template)
			} else {
				continue
			}
			replace(n, name, x.mark(imp.pkg.Path(), name.Name))
			return name != n || sel == nil
		}
		if w.template && fgoeval.IsPredeclared(n.Name) {
			replace(n, n, fgoeval.Marked(-1, n.Name))
		}
		return false
	}
	w.field = func(n *ast.Ident) {
		if w.template && n.Name != "_" && !n.IsExported() {
			replace(n, n, x.mark(x.path, n.Name))
		}
	}
	w.funcDecl(fd, IsMacro(fd))

	var out strings.Builder
	if IsMacro(fd) {
		out.WriteString("\n//fgo:macro\nfunc ")
	} else {
		out.WriteString("\n//fgo:comptime\nfunc ")
	}
	pos := fd.Name.Pos()
	out.WriteString(x.line(pos, true))
	off := tok.Offset(pos)
	for _, start := range slices.Sorted(maps.Keys(edits)) {
		e := edits[start]
		if start < off {
			return "" // a syntax tree made up after a syntax error
		}
		out.Write(src.Src[off:start])
		out.WriteString(e.text)
		// What follows keeps its position.
		out.WriteString(x.line(e.end, false))
		off = tok.Offset(e.end)
	}
	end := tok.Offset(fd.Body.Rbrace)
	if end < off || end >= len(src.Src) {
		return ""
	}
	out.Write(src.Src[off : end+1])
	out.WriteString("\n")
	return out.String()
}

// use records a use of name in imported package imp, by a template or by
// code that is evaluated. It reports whether there is such a name.
func (x *exporter) use(imp *exportImport, name string, template bool) bool {
	key := fgoeval.Qualified(imp.pkg.Path(), name)
	fd := x.libFuncs[key]
	if fd != nil {
		for _, lib := range imp.libs {
			x.libs[lib.Path] = lib
		}
	}
	declared, isConst := imp.object(name)
	if declared && (template || isConst) && (fd == nil || !IsMacro(fd)) {
		x.refs[key] = true
	}
	return declared || fd != nil
}

// line returns the line directive for what is at pos. The file name can be
// left out when it does not change.
func (x *exporter) line(pos token.Pos, file bool) string {
	p := x.fset.Position(pos)
	name := ""
	if file || p.Column == 0 {
		name = p.Filename
	}
	if p.Column == 0 {
		return fmt.Sprintf("/*line %s:%d*/", name, p.Line)
	}
	return fmt.Sprintf("/*line %s:%d:%d*/", name, p.Line, p.Column)
}
