// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package forgo

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"internal/fgoeval"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	typeerrors "internal/types/errors"
)

// NodeVal is a syntax tree that a macro works on.
type NodeVal = fgoeval.NodeVal

// EvalMacro runs a //fgo:macro function, binding its parameters to the
// unevaluated argument syntax trees, and returns the syntax tree the macro
// expands to. It calls in.Declare with the package-level declarations the
// macro adds. None of it shares nodes with the arguments or the macro. If the
// macro reports errors, err is a fgoeval.Diags.
func (in *Interp) EvalMacro(fn *ast.FuncDecl, argNodes []ast.Node) (result ast.Node, err error) {
	expansion := new(fgoeval.Expansion)
	// Nothing has type-checked the macro, or the comptime functions it
	// calls, so evaluating them can apply an operation to values it is not
	// defined for. That is the program's error, not the compiler's.
	defer func() {
		if r := recover(); r != nil {
			result = nil
			if e, ok := r.(fgoeval.Error); ok {
				err = e.Err
			} else {
				err = fmt.Errorf("forgo: invalid operation in macro evaluation: %v", r)
			}
			err = expansion.Err(err)
		}
	}()
	if in.Names == nil {
		in.Names = new(fgoeval.Names)
	}
	outer := in.expansion // if a comptime function the macro calls is being expanded
	expansion.Names, expansion.Pkg, expansion.Macro = in.Names, in.MacroPkg, in.Macro
	in.expansion = expansion
	defer func() { in.expansion = outer }()

	vargs := make([]Value, len(argNodes))
	for i, n := range argNodes {
		vargs[i] = NodeVal{Syntax: toNode(n)}
	}
	v, err := in.call(fn, vargs, true)
	if err := expansion.Err(err); err != nil {
		return nil, err
	}
	nv, ok := v.(NodeVal)
	if !ok || nv.Syntax == nil {
		return nil, fmt.Errorf("macro %s did not return a quoted node", fn.Name.Name)
	}
	n, declNodes := expansion.Finish(nv.Syntax)
	var decls []ast.Decl
	for _, d := range declNodes {
		decls = append(decls, fromDecl(d))
	}
	if n.IsExpr() {
		result = fromExpr(n)
	} else {
		result = fromStmt(n)
	}
	for _, d := range decls {
		if in.Declare == nil {
			return nil, fmt.Errorf("forgo: ast.Declare cannot be used here")
		}
		in.Declare(d)
	}
	return result, nil
}

// evalQuote implements the Quote(func(){ ... }) builtin available inside
// //fgo:macro bodies. It captures the function literal's body as an AST
// template (without evaluating it), substitutes any Splice(x) call it finds
// for the value of x in the current macro scope (a syntax tree as it is, a
// computed scalar as a literal), and returns the result as a NodeVal. A
// single-statement expression template unwraps to that expression, so the
// macro can be used in expression position.
func (in *Interp) evalQuote(sc *scope, call *ast.CallExpr) Value {
	if len(call.Args) != 1 {
		fail("forgo: Quote takes exactly one func literal argument")
	}
	lit, ok := call.Args[0].(*ast.FuncLit)
	if !ok {
		fail("forgo: Quote's argument must be a func literal, e.g. Quote(func(){ ... })")
	}
	body := toNode(lit.Body)
	return fgoeval.Template(body, func(arg *node) Value {
		return in.eval(sc, arg.Src.(ast.Expr))
	})
}

// evalNodeCall evaluates a call of a function of comptime/ast, or of a
// method of a Node, reporting whether call was one.
func (in *Interp) evalNodeCall(sc *scope, call *ast.CallExpr) (Value, bool) {
	if name := in.astName(sc, call.Fun); name != "" {
		return fgoeval.NodeCall(in.expansion, call.Pos(), name, in.nodeArgs(sc, call)), true
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	if x, ok := sel.X.(*ast.Ident); ok {
		if _, isVar := sc.get(x.Name); !isVar {
			return nil, false // a package
		}
	}
	nv, ok := in.eval(sc, sel.X).(NodeVal)
	if !ok {
		return nil, false
	}
	return fgoeval.NodeMethod(in.expansion, nodeHost{in.Fset, in}, nv, sel.Sel.Name, in.nodeArgs(sc, call)), true
}

// astName returns the name of the function, type or constant of package
// comptime/ast that e refers to, or "".
func (in *Interp) astName(sc *scope, e ast.Expr) string {
	if sel, ok := e.(*ast.SelectorExpr); ok && in.Import == nil {
		// Without imports the package goes by its name.
		if x, ok := sel.X.(*ast.Ident); ok && x.Name == "ast" {
			if _, isVar := sc.get("ast"); !isVar {
				return sel.Sel.Name
			}
		}
	}
	path, name, _ := fgoeval.SplitQualified(in.imported(sc, e))
	if path != fgoeval.NodePackage {
		return ""
	}
	return name
}

// isNodeType reports whether type expression t is comptime/ast's Node, or a
// slice of them.
func (in *Interp) isNodeType(t ast.Expr) bool {
	switch t := t.(type) {
	case *ast.ArrayType:
		return t.Len == nil && in.isNodeType(t.Elt)
	case *ast.Ellipsis:
		return in.isNodeType(t.Elt)
	case *ast.Ident:
		if t.Name == "Node" {
			return true
		}
	}
	return in.astName(newScope(nil), t) == "Node"
}

func (in *Interp) nodeArgs(sc *scope, call *ast.CallExpr) []Value {
	var args []Value
	for i, a := range call.Args {
		if n, ok := a.(*ast.Ident); ok && n.Name == "nil" {
			args = append(args, nil)
			continue
		}
		v := in.eval(sc, a)
		if call.Ellipsis.IsValid() && i == len(call.Args)-1 {
			list, ok := v.(fgoeval.ArrayVal)
			if !ok {
				fail("forgo: cannot spread this value: it is not a slice")
			}
			args = append(args, list.Elems...)
			continue
		}
		args = append(args, v)
	}
	return args
}

// checkComptimeArg fails if v, argument i of comptime function fn, is
// syntax, unless that is what the function takes.
func (in *Interp) checkComptimeArg(fn *ast.FuncDecl, i int, v Value) {
	if _, ok := v.(NodeVal); !ok {
		return
	}
	for j, f := range fn.Type.Params.List {
		i -= max(len(f.Names), 1)
		if i < 0 || j == len(fn.Type.Params.List)-1 {
			if in.isNodeType(f.Type) {
				return
			}
			break
		}
	}
	fail("forgo: cannot pass unevaluated syntax to comptime function %s; use Literal(x) for the value of a literal macro argument", fn.Name.Name)
}

// evalLiteral implements the Literal(x) builtin available inside
// //fgo:macro bodies: the value of the literal that x, a syntax tree,
// consists of. A number may have a sign. Anything else is an error at x's
// position.
func (in *Interp) evalLiteral(sc *scope, call *ast.CallExpr) Value {
	if len(call.Args) != 1 {
		fail("forgo: Literal takes exactly one argument")
	}
	nv, ok := in.eval(sc, call.Args[0]).(NodeVal)
	if !ok || nv.Syntax == nil {
		fail("forgo: Literal's argument must be syntax, such as a macro parameter")
	}
	return fgoeval.NodeMethod(in.expansion, nodeHost{in.Fset, in}, nv, "Value", nil)
}

// nodeHost implements fgoeval.NodeHost.
type nodeHost struct {
	fset *token.FileSet
	in   *Interp
}

func (h nodeHost) Position(p any) (file string, line, col int) {
	if h.fset == nil {
		return "", 0, 0
	}
	pos := h.fset.Position(posOf(p))
	return filepath.Base(pos.Filename), pos.Line, pos.Column
}

func (nodeHost) End(n *node) any {
	if src, ok := n.Src.(ast.Node); ok {
		return src.End()
	}
	return nil
}

func (h nodeHost) Move(p any, lines, cols int) any {
	pos := posOf(p)
	if lines == 0 {
		return pos + token.Pos(cols)
	}
	// The parser removes carriage returns from raw strings, so their
	// length is no use here.
	if h.fset != nil {
		if f := h.fset.File(pos); f != nil {
			if line := f.PositionFor(pos, false).Line + lines; line <= f.LineCount() {
				return f.LineStart(line) + token.Pos(cols)
			}
		}
	}
	return pos
}

func (nodeHost) FailAt(n *node, msg string) {
	panic(fgoeval.Error{Err: &PosError{Pos: posOf(n.Start().Pos), Msg: msg}})
}

// ExpandMacros is like ExpandMacrosImporting for packages that don't call
// macros of other packages.
func ExpandMacros(fset *token.FileSet, files []*ast.File) error {
	return ExpandMacrosImporting(fset, files, nil)
}

// ExpandMacrosImporting removes every //fgo:macro function declaration from
// files (macros are never type-checked as ordinary functions) and rewrites
// every call to one, or to one exported by an imported package, into the AST
// it expands to, the way the compiler does before type checking. files must
// have been parsed with comments, so the directives are visible, and without
// parser.SkipObjectResolution, which is how variables that shadow macros and
// imports are told from them. It mutates files in place.
//
// importPkg returns the package with the given import path (a
// *types.Package), or nil. The type checker will import the same ones, so
// it should remember them.
//
// If macro calls cannot be expanded, the error is a MacroErrors. The files
// can still be type checked then, to report what else is wrong with them. Bad
// expressions are in the place of those calls, and the type errors that
// MacroErrors.MayCause reports should be ignored.
func ExpandMacrosImporting(fset *token.FileSet, files []*ast.File, importPkg func(path string) Package) error {
	ex := &expander{
		fset:     fset,
		macros:   map[string]*ast.FuncDecl{},
		shadowed: map[string]bool{},
		bodies:   map[*ast.FuncDecl]bodyState{},
		consts:   map[string]bool{},
		holes:    map[token.Pos]holeScope{},
		files:    map[*ast.FuncDecl]*ast.File{},
		added:    map[*ast.File][]ast.Decl{},

		fileImports: map[*token.File][]*fileImport{},
	}
	ex.interp = &Interp{
		Funcs:      map[string]*ast.FuncDecl{},
		Fset:       fset,
		BeforeCall: ex.beforeCall,
		Import:     ex.imported,
		Const:      ex.constant,
		HoleScope:  ex.holeScope,
		Names:      new(fgoeval.Names),
		Declare:    func(d ast.Decl) { ex.declared = append(ex.declared, d) },
	}
	imports := make([][]*fileImport, len(files))
	parsed := map[string]bool{}
	for i, f := range files {
		for _, spec := range f.Imports {
			imp := newFileImport(spec, importPkg)
			if imp == nil {
				continue
			}
			imports[i] = append(imports[i], imp)
			if imp.pkg == nil || PackageLibraries == nil {
				continue
			}
			macros, funcs, err := parseLibraries(fset, PackageLibraries(imp.pkg), parsed)
			if err != nil {
				return err
			}
			maps.Copy(ex.macros, macros)
			maps.Copy(ex.interp.Funcs, funcs)
		}
		ex.fileImports[fset.File(f.FileStart)] = imports[i]
	}
	macros := make([][]ast.Node, len(files))
	for i, f := range files {
		kept := f.Decls[:0]
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok && d.Tok == token.CONST {
						for _, n := range vs.Names {
							ex.consts[n.Name] = true
						}
					}
				}
			case *ast.FuncDecl:
				if d.Recv != nil {
					break
				}
				if IsMacro(d) {
					ex.macros[d.Name.Name] = d
					macros[i] = append(macros[i], d)
					continue
				}
				if IsComptime(d) {
					ex.interp.Funcs[d.Name.Name] = d
				}
			}
			kept = append(kept, d)
		}
		f.Decls = kept
	}

	if len(ex.macros) == 0 {
		return nil
	}

	for i, f := range files {
		for _, d := range f.Decls {
			ex.resolve(d, nil, imports[i], false)
		}
		for _, d := range macros[i] {
			ex.resolve(d, nil, imports[i], true)
		}
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				ex.interp.Names.Use(n.Name)
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					ex.interp.Names.UseHoles(n.Value)
				}
			}
			return true
		})
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				ex.files[fd] = f
			}
		}
	}
	for _, f := range files {
		ex.file = f
		for _, d := range f.Decls {
			ex.decl(d)
		}
	}
	for _, f := range files {
		f.Decls = append(f.Decls, ex.added[f]...)
	}
	if len(ex.errs) > 0 {
		slices.SortStableFunc(ex.errs, func(x, y *MacroError) int { return cmp.Compare(x.Pos, y.Pos) })
		return ex.errs
	}
	return nil
}

// A MacroError is an error in a macro call: one that the macro reports, or
// the reason why the call cannot be expanded.
type MacroError struct {
	Fset *token.FileSet
	Pos  token.Pos
	End  token.Pos // of what the macro reports an error about, if valid
	Msg  string
}

func (e *MacroError) Error() string {
	return fmt.Sprintf("%v: %s", e.Fset.Position(e.Pos), e.Msg)
}

// MacroErrors has the errors in a package's macro calls, sorted by position.
type MacroErrors []*MacroError

func (errs MacroErrors) Error() string {
	msgs := make([]string, len(errs))
	for i, e := range errs {
		msgs[i] = e.Error()
	}
	return strings.Join(msgs, "\n")
}

// MayCause reports whether a type error with the given code (see
// internal/types/errors) can be due to the macro calls not being expanded.
func (errs MacroErrors) MayCause(code int) bool {
	return len(errs) > 0 && fgoeval.MayFollow(typeerrors.Code(code))
}

// resolve gives the calls of other packages' macros in n their qualified
// names, and marks the imports that are used by them, or by n if it is a
// macro itself. Outer has the names that are declared in the function around
// n, if any.
func (ex *expander) resolve(n ast.Node, outer []string, imports []*fileImport, macro bool) {
	var path []ast.Node
	ast.Inspect(n, func(n ast.Node) bool {
		if n == nil {
			path = path[:len(path)-1]
			return false
		}
		path = append(path, n)
		switch n := n.(type) {
		case *ast.BasicLit:
			if n.Kind == token.STRING && fgoeval.HasHoles(n.Value) {
				ex.holes[n.Pos()] = holeScope{append(localNames(path), outer...), imports}
			}
		case *ast.Ident:
			if n.Obj != nil && fgoeval.IsPredeclared(n.Name) {
				ex.shadowed[n.Name] = true
			}
			if macro && n.Obj == nil {
				for _, imp := range imports {
					if imp.name == "." || imp.name == n.Name {
						imp.markUsed()
					}
				}
			}
		case *ast.CallExpr:
			var pkg, name *ast.Ident
			switch fun := ast.Unparen(n.Fun).(type) {
			case *ast.Ident:
				if fun.Obj != nil || ex.macros[fun.Name] != nil {
					return true
				}
				pkg, name = &ast.Ident{Name: "."}, fun
			case *ast.SelectorExpr:
				x, ok := fun.X.(*ast.Ident)
				if !ok || x.Obj != nil {
					return true
				}
				pkg, name = x, fun.Sel
			default:
				return true
			}
			for _, imp := range imports {
				if imp.pkg == nil || imp.name != pkg.Name || !name.IsExported() {
					continue
				}
				if key := fgoeval.Qualified(imp.pkg.Path(), name.Name); ex.macros[key] != nil {
					imp.markUsed()
					n.Fun = &ast.Ident{NamePos: n.Fun.Pos(), Name: key}
				}
			}
		}
		return true
	})
}

type expander struct {
	fset   *token.FileSet
	macros map[string]*ast.FuncDecl // by name, or qualified name for those of other packages
	interp *Interp

	// holes has what is in scope at the package's string literals that can
	// have holes, by their position.
	holes map[token.Pos]holeScope

	// shadowed has the predeclared identifiers that the package declares
	// something else as, anywhere.
	shadowed map[string]bool

	bodies map[*ast.FuncDecl]bodyState
	consts map[string]bool // the package's constants
	errs   MacroErrors

	depth   int  // of macro calls expanding into macro calls
	aborted bool // expansion never ended; stop

	fileImports map[*token.File][]*fileImport

	files    map[*ast.FuncDecl]*ast.File
	file     *ast.File                // being expanded
	declared []ast.Decl               // by the macro call just evaluated
	added    map[*ast.File][]ast.Decl // by macro calls in each file
}

// bodyState tells how far the macro calls in a function's body are
// expanded.
type bodyState int

const (
	bodyUnexpanded bodyState = iota
	bodyExpanding
	bodyExpanded
)

// funcBody expands the macro calls in fd's body, once.
func (ex *expander) funcBody(fd *ast.FuncDecl) {
	if ex.bodies[fd] != bodyUnexpanded {
		return
	}
	ex.bodies[fd] = bodyExpanding
	depth, file := ex.depth, ex.file
	if f := ex.files[fd]; f != nil {
		// Not one that a macro added, whose own expansion may not end.
		ex.depth, ex.file = 0, f
	}
	ex.block(fd.Body)
	ex.depth, ex.file = depth, file
	ex.bodies[fd] = bodyExpanded
}

// decl expands the macro calls in d.
func (ex *expander) decl(d ast.Decl) {
	switch d := d.(type) {
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch spec := spec.(type) {
			case *ast.ValueSpec:
				spec.Type = ex.exprOrNil(spec.Type)
				ex.exprs(spec.Values)
			case *ast.TypeSpec:
				ex.fields(spec.TypeParams)
				spec.Type = ex.exprOrNil(spec.Type)
			}
		}
	case *ast.FuncDecl:
		ex.fields(d.Recv)
		ex.expr(d.Type)
		if d.Body != nil {
			ex.funcBody(d)
		}
	}
}

// fields expands the macro calls in the types of fields.
func (ex *expander) fields(list *ast.FieldList) {
	if list != nil {
		for _, f := range list.List {
			f.Type = ex.exprOrNil(f.Type)
		}
	}
}

// beforeCall readies comptime function fd to be run by a macro: the macro
// calls in its own body must be expanded first.
func (ex *expander) beforeCall(fd *ast.FuncDecl) {
	if fd.Body == nil {
		return
	}
	ex.funcBody(fd)
	if ex.bodies[fd] == bodyExpanding {
		fgoeval.Fail("forgo: cannot call %s while expanding a macro call in its own body", fd.Name.Name)
	}
}

// constant implements Interp's Const. The values of constants are not known
// yet, so using one is an error.
func (ex *expander) constant(name string, local bool) (constant.Value, string, bool) {
	if path, _, ok := fgoeval.SplitQualified(name); ok && path != "" || !ok && ex.consts[name] {
		fgoeval.Fail("forgo: cannot use %s in a macro, or in a comptime function it calls: macros are expanded before constants are evaluated", name)
	}
	return nil, "", false
}

// hasFunc reports whether macros can call the function with qualified name q.
func (ex *expander) hasFunc(q string) bool {
	if ex.interp.Funcs[q] != nil {
		return true
	}
	path, name, _ := fgoeval.SplitQualified(q)
	return fgoeval.HasNative(fgoeval.NativePackage(path), name) || path == fgoeval.NodePackage && fgoeval.HasNode(name)
}

// imported implements Interp's Import.
func (ex *expander) imported(pos token.Pos, pkg, name string) string {
	for _, imp := range ex.fileImports[ex.fset.File(pos)] {
		path, _ := strconv.Unquote(imp.spec.Path.Value)
		if imp.pkg != nil {
			path = imp.pkg.Path()
		}
		q := fgoeval.Qualified(path, name)
		if pkg != "" && imp.name == pkg || pkg == "" && imp.name == "." && ast.IsExported(name) && ex.hasFunc(q) {
			return q
		}
	}
	return ""
}

// evalMacroCall runs the macro and returns the (not yet further-expanded)
// node it produced. If that fails, it records why and returns a bad
// expression.
func (ex *expander) evalMacroCall(fdecl *ast.FuncDecl, call *ast.CallExpr) ast.Node {
	if ex.aborted {
		return bad(call)
	}
	if ex.depth > fgoeval.MaxMacroDepth {
		ex.aborted = true
		ex.fail(call.Pos(), "macro %s: expansion does not end", fdecl.Name.Name)
		return bad(call)
	}
	argNodes := make([]ast.Node, len(call.Args))
	for i, a := range call.Args {
		argNodes[i] = a
	}
	path, _, _ := fgoeval.SplitQualified(ast.Unparen(call.Fun).(*ast.Ident).Name)
	defer func(pkg string, macro func(string) string) {
		ex.interp.MacroPkg, ex.interp.Macro = pkg, macro
	}(ex.interp.MacroPkg, ex.interp.Macro)
	ex.interp.MacroPkg = path
	ex.interp.Macro = func(name string) string {
		if path != "" {
			name = fgoeval.Qualified(path, name)
		}
		if ex.macros[name] != nil {
			return name
		}
		return ""
	}
	ex.declared = nil
	node, err := ex.interp.EvalMacro(fdecl, argNodes)
	if err != nil {
		if diags, ok := err.(fgoeval.Diags); ok {
			for _, d := range diags {
				e := &MacroError{Fset: ex.fset, Pos: posOf(d.Pos), End: posOf(d.End), Msg: d.Msg}
				if !e.Pos.IsValid() {
					e.Pos, e.End = call.Pos(), call.End()
				}
				ex.errs = append(ex.errs, e)
			}
			return bad(call)
		}
		if err == fgoeval.ErrReported {
			return bad(call)
		}
		pos := call.Pos()
		var pe *PosError
		if errors.As(err, &pe) {
			pos = pe.Pos
		}
		ex.fail(pos, "macro %s: %v", fdecl.Name.Name, err)
		return bad(call)
	}
	decls := ex.declared
	ex.unqualify(node)
	for _, d := range decls {
		ex.unqualify(d)
	}
	ex.added[ex.file] = append(ex.added[ex.file], decls...)
	ex.depth++
	for _, d := range decls {
		ex.decl(d)
	}
	ex.depth--
	return node
}

// fail records an error at pos.
func (ex *expander) fail(pos token.Pos, format string, args ...any) {
	ex.errs = append(ex.errs, &MacroError{Fset: ex.fset, Pos: pos, Msg: fmt.Sprintf(format, args...)})
}

// bad returns what is left of a macro call that could not be expanded. The
// type checker does not report another error for it.
func bad(call ast.Node) *ast.BadExpr {
	return &ast.BadExpr{From: call.Pos(), To: call.End()}
}

// unqualify makes the library's predeclared identifiers in n ordinary names
// again, unless they mean something else here.
func (ex *expander) unqualify(n ast.Node) {
	ast.Inspect(n, func(n ast.Node) bool {
		if n, ok := n.(*ast.Ident); ok {
			if path, name, ok := fgoeval.SplitQualified(n.Name); ok && path == "" && !ex.shadowed[name] {
				n.Name = name
			}
		}
		return true
	})
}

func (ex *expander) block(b *ast.BlockStmt) {
	b.List = ex.stmts(b.List)
}

func (ex *expander) stmts(list []ast.Stmt) []ast.Stmt {
	var out []ast.Stmt
	for _, s := range list {
		out = append(out, ex.stmt(s)...)
	}
	return out
}

// nodeToStmts flattens a macro expansion result for insertion into a
// statement list.
func nodeToStmts(n ast.Node) []ast.Stmt {
	switch x := n.(type) {
	case *ast.BlockStmt:
		return x.List
	case ast.Stmt:
		return []ast.Stmt{x}
	case ast.Expr:
		return []ast.Stmt{&ast.ExprStmt{X: x}}
	}
	panic(fmt.Sprintf("forgo: macro expansion produced unsupported node %T", n))
}

func (ex *expander) stmt(s ast.Stmt) []ast.Stmt {
	switch x := s.(type) {
	case *ast.BlockStmt:
		ex.block(x)
		return []ast.Stmt{x}

	case *ast.ExprStmt:
		if call, ok := x.X.(*ast.CallExpr); ok {
			if fdecl, ok := ex.macroFor(call); ok {
				node := ex.evalMacroCall(fdecl, call)
				ex.depth++
				defer func() { ex.depth-- }()
				return ex.expandProduced(node)
			}
		}
		x.X = ex.expr(x.X)
		return []ast.Stmt{x}

	case *ast.LabeledStmt:
		if out := ex.stmt(x.Stmt); len(out) == 1 {
			x.Stmt = out[0]
		} else {
			x.Stmt = &ast.BlockStmt{Lbrace: x.Stmt.Pos(), List: out, Rbrace: x.Stmt.End()}
		}
		return []ast.Stmt{x}

	case *ast.SendStmt:
		x.Chan = ex.expr(x.Chan)
		x.Value = ex.expr(x.Value)
		return []ast.Stmt{x}

	case *ast.GoStmt:
		x.Call = ex.callStmt(x.Call)
		return []ast.Stmt{x}

	case *ast.DeferStmt:
		x.Call = ex.callStmt(x.Call)
		return []ast.Stmt{x}

	case *ast.ThrowStmt:
		x.X = ex.expr(x.X)
		return []ast.Stmt{x}

	case *ast.WithStmt:
		x.Value = ex.expr(x.Value)
		ex.block(x.Body)
		return []ast.Stmt{x}

	case *ast.PostfixIfStmt:
		x.Cond = ex.expr(x.Cond)
		if out := ex.stmt(x.Stmt); len(out) == 1 {
			x.Stmt = out[0]
			return []ast.Stmt{x}
		} else {
			body := &ast.BlockStmt{Lbrace: x.Pos(), List: out, Rbrace: x.End()}
			return []ast.Stmt{&ast.IfStmt{If: x.Pos(), Cond: x.Cond, Body: body}}
		}

	case *ast.SwitchStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Tag = ex.exprOrNil(x.Tag)
		ex.clauses(x.Body)
		return []ast.Stmt{x}

	case *ast.TypeSwitchStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Assign = ex.simpleStmt(x.Assign)
		ex.clauses(x.Body)
		return []ast.Stmt{x}

	case *ast.SelectStmt:
		ex.clauses(x.Body)
		return []ast.Stmt{x}

	case *ast.ReturnStmt:
		ex.exprs(x.Results)
		return []ast.Stmt{x}

	case *ast.AssignStmt:
		ex.exprs(x.Lhs)
		ex.exprs(x.Rhs)
		return []ast.Stmt{x}

	case *ast.IncDecStmt:
		x.X = ex.expr(x.X)
		return []ast.Stmt{x}

	case *ast.IfStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Cond = ex.expr(x.Cond)
		ex.block(x.Body)
		switch e := x.Else.(type) {
		case *ast.BlockStmt:
			ex.block(e)
		case *ast.IfStmt:
			ex.stmt(e)
		}
		return []ast.Stmt{x}

	case *ast.ForStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Cond = ex.exprOrNil(x.Cond)
		x.Post = ex.simpleStmt(x.Post)
		ex.block(x.Body)
		return []ast.Stmt{x}

	case *ast.RangeStmt:
		x.Key = ex.exprOrNil(x.Key)
		x.Value = ex.exprOrNil(x.Value)
		x.X = ex.expr(x.X)
		ex.block(x.Body)
		return []ast.Stmt{x}

	case *ast.DeclStmt:
		ex.decl(x.Decl)
		return []ast.Stmt{x}

	default:
		return []ast.Stmt{s}
	}
}

// clauses expands macros in the clauses of a switch or select statement.
func (ex *expander) clauses(body *ast.BlockStmt) {
	for _, c := range body.List {
		switch c := c.(type) {
		case *ast.CaseClause:
			ex.exprs(c.List)
			c.Body = ex.stmts(c.Body)
		case *ast.CommClause:
			c.Comm = ex.simpleStmt(c.Comm)
			c.Body = ex.stmts(c.Body)
		}
	}
}

// callStmt expands macros in the call of a go or defer statement.
func (ex *expander) callStmt(call *ast.CallExpr) *ast.CallExpr {
	var b *ast.BadExpr
	switch x := ast.Unparen(ex.expr(call)).(type) {
	case *ast.CallExpr:
		return x
	case *ast.BadExpr:
		b = x
	default:
		ex.fail(call.Pos(), "macro call in go or defer statement does not expand to a call")
		b = bad(call)
	}
	return &ast.CallExpr{Fun: b, Lparen: b.To, Rparen: b.To}
}

// expandProduced recursively expands a freshly produced macro-expansion
// node (which may itself contain further macro calls) and flattens it into
// a statement list.
func (ex *expander) expandProduced(n ast.Node) []ast.Stmt {
	switch x := n.(type) {
	case *ast.BlockStmt:
		ex.block(x)
	case ast.Stmt:
		return ex.stmt(x)
	case ast.Expr:
		n = ex.expr(x)
	}
	return nodeToStmts(n)
}

func (ex *expander) simpleStmt(s ast.Stmt) ast.Stmt {
	if s == nil {
		return nil
	}
	b := bad(s)
	out := ex.stmt(s)
	if len(out) != 1 || !isSimple(out[0]) {
		ex.fail(b.From, "macro call does not expand to a simple statement")
		return &ast.ExprStmt{X: b}
	}
	return out[0]
}

func (ex *expander) exprOrNil(e ast.Expr) ast.Expr {
	if e == nil {
		return nil
	}
	return ex.expr(e)
}

func (ex *expander) exprs(list []ast.Expr) {
	for i, e := range list {
		list[i] = ex.expr(e)
	}
}

func (ex *expander) macroFor(call *ast.CallExpr) (*ast.FuncDecl, bool) {
	name, ok := call.Fun.(*ast.Ident)
	if !ok || name.Obj != nil && name.Obj.Kind != ast.Fun {
		return nil, false
	}
	fdecl, ok := ex.macros[name.Name]
	return fdecl, ok
}

func (ex *expander) expr(e ast.Expr) ast.Expr {
	if e == nil {
		return nil
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.UnaryExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.BinaryExpr:
		x.X = ex.expr(x.X)
		x.Y = ex.expr(x.Y)
		return x

	case *ast.SelectorExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.IndexExpr:
		x.X = ex.expr(x.X)
		x.Index = ex.expr(x.Index)
		return x

	case *ast.TryExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.StarExpr:
		x.X = ex.expr(x.X)
		return x

	case *ast.CompositeLit:
		x.Type = ex.exprOrNil(x.Type)
		ex.exprs(x.Elts)
		return x

	case *ast.KeyValueExpr:
		x.Key = ex.expr(x.Key)
		x.Value = ex.expr(x.Value)
		return x

	case *ast.FuncLit:
		ex.expr(x.Type)
		ex.block(x.Body)
		return x

	case *ast.SliceExpr:
		x.X = ex.expr(x.X)
		x.Low = ex.exprOrNil(x.Low)
		x.High = ex.exprOrNil(x.High)
		x.Max = ex.exprOrNil(x.Max)
		return x

	case *ast.TypeAssertExpr:
		x.X = ex.expr(x.X)
		x.Type = ex.exprOrNil(x.Type)
		return x

	case *ast.IndexListExpr:
		x.X = ex.expr(x.X)
		ex.exprs(x.Indices)
		return x

	case *ast.ArrayType:
		x.Len = ex.exprOrNil(x.Len)
		x.Elt = ex.expr(x.Elt)
		return x

	case *ast.Ellipsis:
		x.Elt = ex.exprOrNil(x.Elt)
		return x

	case *ast.MapType:
		x.Key = ex.expr(x.Key)
		x.Value = ex.expr(x.Value)
		return x

	case *ast.ChanType:
		x.Value = ex.expr(x.Value)
		return x

	case *ast.StructType:
		ex.fields(x.Fields)
		return x

	case *ast.InterfaceType:
		ex.fields(x.Methods)
		return x

	case *ast.FuncType:
		ex.fields(x.TypeParams)
		ex.fields(x.Params)
		ex.fields(x.Results)
		return x

	case *ast.EnumType:
		for _, v := range x.Variants {
			ex.fields(v.Params)
		}
		return x

	case *ast.CallExpr:
		if fdecl, ok := ex.macroFor(x); ok {
			node := ex.evalMacroCall(fdecl, x)
			if expr, ok := node.(ast.Expr); ok {
				ex.depth++
				defer func() { ex.depth-- }()
				return ex.expr(expr)
			}
			ex.fail(x.Pos(), "macro %s expands to statements, so it can't be used as an expression", fdecl.Name.Name)
			return bad(x)
		}
		ex.exprs(x.Args)
		x.Fun = ex.expr(x.Fun)
		return x

	default:
		return e
	}
}
