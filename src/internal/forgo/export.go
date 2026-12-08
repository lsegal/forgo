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
		types:     map[string]*exportType{},
		imports:   map[string]int{},
		refs:      map[string]bool{},
		libs:      map[string]*fgoeval.Library{},
		queued:    map[ast.Node]bool{},
		importPkg: importPkg,
		libMacros: map[string]*ast.FuncDecl{},
		libFuncs:  map[string]*ast.FuncDecl{},
		libTypes:  map[string]*ast.TypeSpec{},
		parsed:    map[string]bool{},
	}
	var methods []*ast.FuncDecl
	for _, f := range files {
		src := &exportFile{SourceFile: f}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				x.genDecl(d, src)
			case *ast.FuncDecl:
				if d.Recv != nil {
					methods = append(methods, d)
					x.files[d] = src
					continue
				}
				if d.Name.Name == "init" || d.Name.Name == "_" {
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
	for _, m := range methods {
		if t := x.types[recvTypeName(m)]; t != nil {
			t.methods = append(t.methods, m)
			t.comptime = t.comptime || IsComptime(m) && m.Body != nil
		}
	}
	for _, t := range x.order {
		if t.comptime && t.spec.Name.IsExported() {
			x.enqueue(t.spec)
		}
	}
	if len(x.queue) == 0 || files[0].Name.Name == "main" {
		return ""
	}

	// Code can have values of any type, through constants for example.
	for _, t := range x.order {
		if t.comptime {
			x.enqueue(t.spec)
		}
	}

	x.lib = &fgoeval.Library{Path: path, Name: files[0].Name.Name}
	var out strings.Builder
	fmt.Fprintf(&out, "package %s\n", x.lib.Name)
	for len(x.queue) > 0 {
		d := x.queue[0]
		x.queue = x.queue[1:]
		var text string
		switch d := d.(type) {
		case *ast.FuncDecl:
			text = x.function(d)
		case *ast.TypeSpec:
			text = x.typeDecl(x.types[d.Name.Name])
		}
		if parses(text) {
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

// parses reports whether decls can be part of a file.
func parses(decls string) bool {
	_, err := parser.ParseFile(token.NewFileSet(), "", "package p\n"+decls, parser.SkipObjectResolution)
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
	types  map[string]*exportType
	order  []*exportType // types in source order

	lib     *fgoeval.Library
	imports map[string]int // indexes in lib.Imports
	refs    map[string]bool
	libs    map[string]*fgoeval.Library // other libraries used

	queue  []ast.Node // functions and types (*ast.TypeSpec) to write
	queued map[ast.Node]bool

	importPkg func(path string) (Imported, bool)

	// What imported libraries have, by qualified name.
	libMacros map[string]*ast.FuncDecl
	libFuncs  map[string]*ast.FuncDecl
	libTypes  map[string]*ast.TypeSpec
	parsed    map[string]bool // libraries read, by path
}

// An exportType is a type declaration of the package.
type exportType struct {
	spec     *ast.TypeSpec
	src      *exportFile
	methods  []*ast.FuncDecl
	comptime bool // has a comptime method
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

func (x *exporter) genDecl(d *ast.GenDecl, src *exportFile) {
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
			t := &exportType{spec: spec, src: src}
			x.types[spec.Name.Name] = t
			x.order = append(x.order, t)
		}
	}
}

func (x *exporter) enqueue(d ast.Node) {
	if !x.queued[d] {
		x.queued[d] = true
		x.queue = append(x.queue, d)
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
			macros, lib, _ := parseLibraries(token.NewFileSet(), data, x.parsed)
			maps.Copy(x.libMacros, macros)
			if lib != nil {
				maps.Copy(x.libFuncs, lib.Funcs)
				maps.Copy(x.libTypes, lib.Types)
			}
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

// An exportEdit replaces part of a file's source, up to end.
type exportEdit struct {
	end  token.Pos
	text string
}

// source returns the source of src from start to end with the names in it
// marked, after walk has walked it. If lines is set, line directives keep the
// positions. It returns false if the source is not what was parsed, as after
// syntax errors.
func (x *exporter) source(src *exportFile, start, end token.Pos, lines bool, walk func(w *names)) (string, bool) {
	tok := x.fset.File(src.Package)
	if !start.IsValid() || !end.IsValid() || tok.Size() != len(src.Src) {
		return "", false
	}
	edits := map[int]exportEdit{} // by offset
	walk(x.names(src, func(from, name *ast.Ident, text string) {
		edits[tok.Offset(from.Pos())] = exportEdit{name.End(), text}
	}))

	var out strings.Builder
	if lines {
		out.WriteString(x.line(start, true))
	}
	off, limit := tok.Offset(start), tok.Offset(end)
	for _, start := range slices.Sorted(maps.Keys(edits)) {
		e := edits[start]
		if start < off || start >= limit {
			return "", false
		}
		out.Write(src.Src[off:start])
		out.WriteString(e.text)
		if lines {
			// What follows keeps its position.
			out.WriteString(x.line(e.end, false))
		}
		off = tok.Offset(e.end)
	}
	if off > limit {
		return "", false
	}
	out.Write(src.Src[off:limit])
	return out.String(), true
}

// function returns the source of fd with the names in it marked, or "".
func (x *exporter) function(fd *ast.FuncDecl) string {
	macro := fd.Recv == nil && IsMacro(fd)
	start := fd.Name.Pos()
	if fd.Recv != nil {
		start = fd.Recv.Opening
	}
	if !fd.Body.Rbrace.IsValid() {
		return ""
	}
	text, ok := x.source(x.files[fd], start, fd.Body.Rbrace+1, true, func(w *names) { w.funcDecl(fd, macro) })
	if !ok {
		return ""
	}
	if macro {
		directive := "//fgo:macro"
		if IsTypedMacro(fd) {
			directive = "//fgo:macro typed"
		}
		return "\n" + directive + "\nfunc " + text + "\n"
	}
	return "\n//fgo:comptime\nfunc " + text + "\n"
}

// typeDecl returns the source of type t with the names in it marked, or "",
// and queues its comptime methods.
func (x *exporter) typeDecl(t *exportType) string {
	var out strings.Builder
	text, ok := x.source(t.src, t.spec.Name.Pos(), t.spec.Type.End(), false, func(w *names) {
		w.push()
		w.tparams(t.spec.TypeParams)
		w.expr(t.spec.Type)
		w.pop()
	})
	if !ok {
		return ""
	}
	fmt.Fprintf(&out, "\ntype %s\n", text)

	for _, m := range t.methods {
		if IsComptime(m) && m.Body != nil {
			x.enqueue(m)
			continue
		}
		// Only that there is such a method matters.
		recv := m.Recv.List[0].Type
		text, ok := x.source(x.files[m], recv.Pos(), recv.End(), false, func(w *names) {
			w.push()
			for _, n := range recvTParams(recv) {
				w.def(n)
			}
			w.expr(recv)
			w.pop()
		})
		if ok {
			fmt.Fprintf(&out, "\nfunc (_ %s) %s()\n", text, m.Name.Name)
		}
	}
	return out.String()
}

// names returns a walker that calls replace for each name of file src that
// is not declared in what is walked, with the text to write instead. What to
// replace starts at from and ends with name.
func (x *exporter) names(src *exportFile, replace func(from, name *ast.Ident, text string)) *names {
	w := &names{typeExpr: func(name string) ast.Expr {
		if t := x.types[name]; t != nil {
			return t.spec.Type
		}
		return nil
	}}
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
			if t := x.types[n.Name]; t != nil && !w.template {
				x.enqueue(t.spec)
			}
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
	return w
}

// use records a use of name in imported package imp, by a template or by
// code that is evaluated. It reports whether there is such a name.
func (x *exporter) use(imp *exportImport, name string, template bool) bool {
	key := fgoeval.Qualified(imp.pkg.Path(), name)
	isFunc := x.libMacros[key] != nil || x.libFuncs[key] != nil || x.libTypes[key] != nil
	if isFunc {
		for _, lib := range imp.libs {
			x.libs[lib.Path] = lib
		}
	}
	declared, isConst := imp.object(name)
	if declared && (template || isConst) && x.libMacros[key] == nil {
		x.refs[key] = true
	}
	return declared || isFunc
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
