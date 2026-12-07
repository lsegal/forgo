// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"fmt"
	"internal/fgoeval"
	"internal/pkgbits"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/forgo"
	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types"
)

// This file passes //fgo:macro and //fgo:comptime functions between
// packages: see fgoeval.Library for what is passed. It all happens before
// type checking, since that is when macros are expanded.

// A forgoImport is an import declaration of a file being compiled.
type forgoImport struct {
	decl *syntax.ImportDecl
	path string // resolved
	name string // what the file calls the package; "." for a dot import
	libs []*fgoeval.Library
	pr   *pkgbits.PkgDecoder
	objs map[string]pkgbits.CodeObj
}

// object returns the kind of the package-level declaration of imp called
// name.
func (imp *forgoImport) object(name string) (pkgbits.CodeObj, bool) {
	if imp.objs == nil {
		imp.objs = imp.pr.ForgoObjects()
	}
	tag, ok := imp.objs[name]
	return tag, ok
}

// forgoImports returns the imports of file. It leaves out those that can't
// be imported, which the type checker reports.
func forgoImports(file *syntax.File) []*forgoImport {
	var imps []*forgoImport
	for _, d := range file.DeclList {
		d, ok := d.(*syntax.ImportDecl)
		if !ok || d.Path == nil || d.Path.Bad {
			continue
		}
		path, err := strconv.Unquote(d.Path.Value)
		if err != nil || path == "" || path == "C" {
			continue
		}
		imp := &forgoImport{decl: d, path: path}
		if path == "unsafe" {
			imp.name = path
			imp.objs = map[string]pkgbits.CodeObj{}
		} else {
			if path, err = resolveImportPath(path); err != nil {
				continue
			}
			opened, err := openImport(path)
			if err != nil {
				continue
			}
			imp.path = path
			imp.pr = &opened.pr
			imp.name = imp.pr.ForgoPackage()
			imp.libs = forgoLoadLibraries(path, imp.pr)
		}
		if d.LocalPkgName != nil {
			imp.name = d.LocalPkgName.Value
		}
		imps = append(imps, imp)
	}
	return imps
}

// forgoLibraries holds the libraries read from each imported package, by
// its path, and forgoLibraryMacros the macros of all of them, by qualified
// name. Their comptime functions are in forgo.LibraryFuncs.
var (
	forgoLibraries     = map[string][]*fgoeval.Library{}
	forgoLibraryMacros = map[string]*syntax.FuncDecl{}
	forgoParsed        = map[string]bool{}
)

// forgoLoadLibraries makes the macros and comptime functions in the export
// data of the package with the given path available, along with those they
// use.
func forgoLoadLibraries(path string, pr *pkgbits.PkgDecoder) []*fgoeval.Library {
	if libs, ok := forgoLibraries[path]; ok {
		return libs
	}
	libs, err := fgoeval.DecodeLibraries(pr.ForgoLibraries())
	if err != nil {
		base.Fatalf("forgo: reading the macros of %s: %v", path, err)
	}
	forgoLibraries[path] = libs
	for _, lib := range libs {
		if !forgoParsed[lib.Path] {
			forgoParsed[lib.Path] = true
			forgoParseLibrary(lib)
		}
	}
	return libs
}

func forgoParseLibrary(lib *fgoeval.Library) {
	// File names come from the line directives in Src, which are relative
	// to the directory of the file unless it has none.
	fbase := syntax.NewTrimmedFileBase(lib.Name+".go", true)
	errh := func(err error) {
		base.Fatalf("forgo: parsing the macros of %s: %v", lib.Path, err)
	}
	pragma := func(pos syntax.Pos, blankLine bool, text string, old syntax.Pragma) syntax.Pragma {
		p, _ := old.(*pragmas)
		if p == nil {
			p = new(pragmas)
		}
		forgoPragma(p, text)
		return p
	}
	file, _ := syntax.Parse(fbase, strings.NewReader(lib.Src), errh, pragma, syntax.CheckBranches)
	syntax.Inspect(file, func(n syntax.Node) bool {
		if n, ok := n.(*syntax.Name); ok {
			n.Value = lib.Resolve(n.Value)
		}
		return true
	})
	for _, d := range file.DeclList {
		fd := d.(*syntax.FuncDecl)
		key := fgoeval.Qualified(lib.Path, fd.Name.Value)
		if forgoIsMacro(fd) {
			forgoLibraryMacros[key] = fd
		} else {
			forgo.LibraryFuncs[key] = fd
		}
	}
}

func forgoIsMacro(fd *syntax.FuncDecl) bool {
	fp, ok := fd.Pragma.(syntax.ForgoPragma)
	return ok && fd.Recv == nil && fp.ForgoMacro()
}

func forgoIsComptime(fd *syntax.FuncDecl) bool {
	fp, ok := fd.Pragma.(syntax.ForgoPragma)
	return ok && fd.Recv == nil && fp.ForgoComptime()
}

// forgoExport is what this package's export data has for importers to run.
var forgoExport forgoExported

type forgoExported struct {
	data string          // encoded libraries; "" if there are none
	refs map[string]bool // all their Refs
}

// relocImported adds the declarations of other packages that the exported
// libraries refer to to the export data. Importers may not import those
// packages themselves, and only exported macros refer to declarations that
// are not exported.
func (x *forgoExported) relocImported(l *linker) {
	for _, ref := range slices.Sorted(maps.Keys(x.refs)) {
		path, name, _ := fgoeval.SplitQualified(ref)
		pkg, ok := types.PkgMap()[path]
		if !ok || pkg == types.LocalPkg {
			continue
		}
		if pri, ok := objReader[pkg.Lookup(name)]; ok {
			l.relocIdx(pri.pr, pkgbits.SectionObj, pri.idx)
		}
	}
}

// A forgoExporter collects the functions of this package that importers can
// run.
type forgoExporter struct {
	files  map[*syntax.FuncDecl]*forgoSource
	funcs  map[string]*syntax.FuncDecl // macros and comptime functions
	consts map[string]bool
	decls  map[string]bool // all other package-level declarations, and consts
	types  map[string]syntax.Expr

	lib     *fgoeval.Library
	imports map[string]int // indexes in lib.Imports
	refs    map[string]bool
	libs    map[string]*fgoeval.Library // other libraries used

	queue  []*syntax.FuncDecl
	queued map[*syntax.FuncDecl]bool
}

// A forgoSource is a file of this package.
type forgoSource struct {
	imports []*forgoImport
	text    []byte
	lines   []int // offsets
}

// forgoExportLibrary sets forgoExport. It must run before anything changes
// the package's syntax trees, which still have its macros.
func forgoExportLibrary(noders []*noder, imports map[*syntax.File][]*forgoImport) {
	x := &forgoExporter{
		files:   map[*syntax.FuncDecl]*forgoSource{},
		funcs:   map[string]*syntax.FuncDecl{},
		consts:  map[string]bool{},
		decls:   map[string]bool{},
		types:   map[string]syntax.Expr{},
		imports: map[string]int{},
		refs:    map[string]bool{},
		libs:    map[string]*fgoeval.Library{},
		queued:  map[*syntax.FuncDecl]bool{},
	}
	for _, p := range noders {
		src := &forgoSource{imports: imports[p.file]}
		for _, d := range p.file.DeclList {
			switch d := d.(type) {
			case *syntax.ConstDecl:
				for _, n := range d.NameList {
					x.decls[n.Value] = true
					x.consts[n.Value] = true
				}
			case *syntax.VarDecl:
				for _, n := range d.NameList {
					x.decls[n.Value] = true
				}
			case *syntax.TypeDecl:
				x.decls[d.Name.Value] = true
				x.types[d.Name.Value] = d.Type
			case *syntax.FuncDecl:
				if d.Recv != nil || d.Name.Value == "init" || d.Name.Value == "_" {
					continue
				}
				if d.Body == nil || !forgoIsMacro(d) && !forgoIsComptime(d) {
					x.decls[d.Name.Value] = true
					continue
				}
				x.funcs[d.Name.Value] = d
				x.files[d] = src
				if types.IsExported(d.Name.Value) {
					x.enqueue(d)
				}
			}
		}
	}
	if len(x.queue) == 0 || noders[0].file.PkgName.Value == "main" {
		return
	}

	x.lib = &fgoeval.Library{Path: base.Ctxt.Pkgpath, Name: noders[0].file.PkgName.Value}
	var out strings.Builder
	fmt.Fprintf(&out, "package %s\n", x.lib.Name)
	for len(x.queue) > 0 {
		fd := x.queue[0]
		x.queue = x.queue[1:]
		x.function(&out, fd)
	}
	x.lib.Src = out.String()
	x.lib.Refs = slices.Sorted(maps.Keys(x.refs))

	libs := []*fgoeval.Library{x.lib}
	for _, path := range slices.Sorted(maps.Keys(x.libs)) {
		libs = append(libs, x.libs[path])
	}
	forgoExport.data = fgoeval.EncodeLibraries(libs)
	forgoExport.refs = map[string]bool{}
	for _, lib := range libs {
		for _, ref := range lib.Refs {
			forgoExport.refs[ref] = true
		}
	}
}

func (x *forgoExporter) enqueue(fd *syntax.FuncDecl) {
	if !x.queued[fd] {
		x.queued[fd] = true
		x.queue = append(x.queue, fd)
	}
}

// mark returns the identifier for name in the package with the given path.
func (x *forgoExporter) mark(path, name string) string {
	i, ok := x.imports[path]
	if !ok {
		i = len(x.lib.Imports)
		x.imports[path] = i
		x.lib.Imports = append(x.lib.Imports, path)
	}
	return fgoeval.Marked(i, name)
}

// function writes fd to out, marking the names in it.
func (x *forgoExporter) function(out *strings.Builder, fd *syntax.FuncDecl) {
	src := x.files[fd]
	if src.text == nil {
		src.read(fd.Pos().FileBase().Filename())
	}

	// edits are the texts that replace parts of the source, by offset.
	type edit struct {
		end  syntax.Pos
		text string
	}
	edits := map[int]edit{}
	replace := func(from, name *syntax.Name, text string) {
		end := syntax.MakePos(name.Pos().Base(), name.Pos().Line(), name.Pos().Col()+uint(len(name.Value)))
		edits[src.offset(from.Pos())] = edit{end, text}
	}

	w := &forgoNames{typeExpr: func(name string) syntax.Expr { return x.types[name] }}
	// Expansions refer to what templates do. Comptime functions are
	// evaluated from their source, and need the values of constants.
	self := base.Ctxt.Pkgpath
	w.use = func(n *syntax.Name, sel *syntax.SelectorExpr) bool {
		if f := x.funcs[n.Value]; f != nil {
			x.enqueue(f)
			if w.template && !forgoIsMacro(f) {
				x.refs[fgoeval.Qualified(self, n.Value)] = true
			}
			replace(n, n, x.mark(self, n.Value))
			return sel == nil
		}
		if x.decls[n.Value] {
			if w.template || x.consts[n.Value] {
				x.refs[fgoeval.Qualified(self, n.Value)] = true
			}
			replace(n, n, x.mark(self, n.Value))
			return sel == nil
		}
		for _, imp := range src.imports {
			name := n
			if imp.name == "." {
				if !types.IsExported(n.Value) || !x.imported(imp, n.Value, w.template) {
					continue
				}
			} else if sel != nil && imp.name == n.Value {
				name = sel.Sel
				x.imported(imp, name.Value, w.template)
			} else {
				continue
			}
			replace(n, name, x.mark(imp.path, name.Value))
			return name != n || sel == nil
		}
		if w.template && fgoeval.IsPredeclared(n.Value) {
			replace(n, n, fgoeval.Marked(-1, n.Value))
		}
		return false
	}
	w.field = func(n *syntax.Name) {
		if w.template && n.Value != "_" && !types.IsExported(n.Value) {
			replace(n, n, x.mark(self, n.Value))
		}
	}
	w.funcDecl(fd, forgoIsMacro(fd))

	if forgoIsMacro(fd) {
		out.WriteString("\n//fgo:macro\nfunc ")
	} else {
		out.WriteString("\n//fgo:comptime\nfunc ")
	}
	pos := fd.Name.Pos()
	out.WriteString(forgoLine(pos, true))
	off := src.offset(pos)
	for _, start := range slices.Sorted(maps.Keys(edits)) {
		e := edits[start]
		out.Write(src.text[off:start])
		out.WriteString(e.text)
		// What follows keeps its position.
		out.WriteString(forgoLine(e.end, false))
		off = src.offset(e.end)
	}
	out.Write(src.text[off : src.offset(fd.Body.Rbrace)+1])
	out.WriteString("\n")
}

// imported records a use of name in imported package imp, by a template or
// by code that is evaluated. It reports whether there is such a name.
func (x *forgoExporter) imported(imp *forgoImport, name string, template bool) bool {
	key := fgoeval.Qualified(imp.path, name)
	isFunc := forgoLibraryMacros[key] != nil || forgo.LibraryFuncs[key] != nil
	if isFunc {
		for _, lib := range imp.libs {
			x.libs[lib.Path] = lib
		}
	}
	tag, isObj := imp.object(name)
	if isObj && (template || tag == pkgbits.ObjConst) {
		x.refs[key] = true
	}
	return isObj || isFunc
}

func (src *forgoSource) read(filename string) {
	text, err := os.ReadFile(filename)
	if err != nil {
		base.Fatalf("forgo: exporting macros: %v", err)
	}
	src.text = text
	src.lines = []int{0}
	for i, c := range text {
		if c == '\n' {
			src.lines = append(src.lines, i+1)
		}
	}
}

func (src *forgoSource) offset(pos syntax.Pos) int {
	return src.lines[pos.Line()-1] + int(pos.Col()) - 1
}

// forgoLine returns the line directive for what is at pos. The file name
// can be left out when it does not change.
func forgoLine(pos syntax.Pos, file bool) string {
	col := pos.RelCol()
	name := ""
	if file || col == 0 {
		name = trimFilename(pos.Base())
	}
	if col == 0 {
		return fmt.Sprintf("/*line %s:%d*/", name, pos.RelLine())
	}
	return fmt.Sprintf("/*line %s:%d:%d*/", name, pos.RelLine(), col)
}
