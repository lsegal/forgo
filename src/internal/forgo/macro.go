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
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// NodeVal is a syntax tree that a macro works on.
type NodeVal = fgoeval.NodeVal

// EvalMacro runs a //fgo:macro function, binding its parameters to the
// unevaluated argument syntax trees, and returns the syntax tree the macro
// expands to. It calls in.Declare with the package-level declarations the
// macro adds. None of it shares nodes with the arguments or the macro. It
// reads files for the file containing node at. If the macro reports errors, err
// is a fgoeval.Diags.
func (in *Interp) EvalMacro(fn *ast.FuncDecl, at ast.Node, argNodes []ast.Node) (result ast.Node, err error) {
	expansion := new(fgoeval.Expansion)
	// Nothing has type-checked the macro, or the comptime functions it
	// calls, so evaluating them can apply an operation to values it is not
	// defined for. That is the program's error, not the compiler's.
	defer func() {
		if r := recover(); r != nil {
			result = nil
			if r == errTooLarge {
				err = errTooLarge
			} else if e, ok := r.(fgoeval.Error); ok {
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
	interp := in.interp()
	// The macro may use a comptime function whose body has macro calls to
	// expand first, in the middle of this.
	defer func(outer *fgoeval.Expansion) { interp.Expansion = outer }(interp.Expansion)
	expansion.Names, expansion.Pkg, expansion.Macro, expansion.MaxNodes = in.Names, in.MacroPkg, in.Macro, in.MaxNodes
	interp.Expansion = expansion
	if in.Types != nil {
		expansion.Types = typeHost{in.Types, in}
	}

	vargs := make([]Value, len(argNodes))
	for i, n := range argNodes {
		vargs[i] = NodeVal{Syntax: toNode(n)}
	}
	v, err := interp.Call(in.macroFn(fn), at, vargs)
	if err := expansion.Err(err); err != nil {
		return nil, err
	}
	nv, ok := v.(NodeVal)
	if !ok || nv.Syntax == nil {
		return nil, fmt.Errorf("macro %s did not return a quoted node", fn.Name.Name)
	}
	n, declNodes := expansion.Finish(nv.Syntax)
	c := fromNode{in}
	var decls []ast.Decl
	for _, d := range declNodes {
		decls = append(decls, c.decl(d))
	}
	if n.IsExpr() {
		result = c.expr(n)
	} else {
		result = c.stmt(n)
	}
	for _, d := range decls {
		if in.Declare == nil {
			return nil, fmt.Errorf("forgo: ast.Declare cannot be used here")
		}
		in.Declare(d)
	}
	return result, nil
}

// quote returns the expression evaluating call, a call of Quote in a macro:
// Quote(func() { ... }) is the function literal's body as a template, in which
// each Splice(x) is replaced by the value of x (see fgoeval.Template). The
// expression's arguments are those of the Splice calls.
func (in *Interp) quote(call *ast.CallExpr) fgoeval.Expr {
	h := &fgoeval.Host{Src: at(call)}
	splices := map[*ast.CallExpr]int{}
	ast.Inspect(call, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || spliceCall(c) == nil {
			return true
		}
		if len(c.Args) == 1 {
			splices[c] = len(h.Args)
			h.Args = append(h.Args, in.expr(c.Args[0]))
		}
		return false
	})
	h.Eval = func(arg func(i int) Value) Value {
		return in.evalQuote(call, func(c *ast.CallExpr) Value {
			i, ok := splices[c]
			if !ok {
				fail("forgo: Splice takes exactly one argument")
			}
			return arg(i)
		})
	}
	return h
}

// literal returns the expression evaluating call, a call of Literal in a
// macro.
func (in *Interp) literal(call *ast.CallExpr) fgoeval.Expr {
	h := &fgoeval.Host{Src: at(call)}
	for _, a := range call.Args {
		h.Args = append(h.Args, in.expr(a))
	}
	h.Eval = func(arg func(i int) Value) Value {
		if len(h.Args) != 1 {
			fail("forgo: Literal takes exactly one argument")
		}
		nv, ok := arg(0).(NodeVal)
		if !ok || nv.Syntax == nil {
			fail("forgo: Literal's argument must be syntax, such as a macro parameter")
		}
		return fgoeval.NodeMethod(in.interp().Expansion, nodeHost{in}, nv, "Value", nil)
	}
	return h
}

// evalQuote implements the Quote(func(){ ... }) builtin available inside
// //fgo:macro bodies. It captures the function literal's body as an AST
// template (without evaluating it), substitutes any Splice(x) call it finds
// for the value of x, which arg evaluates, and returns the
// result as a NodeVal. A single-statement expression template unwraps to
// that expression, so the macro can be used in expression position.
func (in *Interp) evalQuote(call *ast.CallExpr, arg func(splice *ast.CallExpr) Value) Value {
	if len(call.Args) != 1 {
		fail("forgo: Quote takes exactly one func literal argument")
	}
	lit, ok := call.Args[0].(*ast.FuncLit)
	if !ok {
		fail("forgo: Quote's argument must be a func literal, e.g. Quote(func(){ ... })")
	}

	body := in.subst(lit.Body, arg).(*ast.BlockStmt)

	if len(body.List) == 1 {
		if es, ok := body.List[0].(*ast.ExprStmt); ok {
			return NodeVal{Node: es.X}
		}
		return NodeVal{Node: body.List[0]}
	}
	return NodeVal{Node: body}
}

// subst deep-clones n, replacing every Splice(x) call expression it finds
// with the value of x in the macro: a copy of a syntax tree (a macro
// parameter or something quoted), or a literal for a computed scalar. A
// statement can be spliced where the template has Splice as a statement.
func (in *Interp) subst(n ast.Node, arg func(*ast.CallExpr) Value) ast.Node {
	return in.copyTree(n, func(n ast.Node) ast.Node {
		switch n := n.(type) {
		case *ast.ExprStmt:
			if call := spliceCall(n.X); call != nil {
				tree := in.splice(call, arg(call))
				x, ok := tree.(ast.Expr)
				if !ok {
					return tree
				}
				return &ast.ExprStmt{X: x}
			}
		case *ast.CallExpr:
			if call := spliceCall(n); call != nil {
				return in.splice(call, arg(call))
			}
		}
		return nil
	})
}

// spliceCall returns e if it is a call of Splice, or else nil.
func spliceCall(e ast.Expr) *ast.CallExpr {
	if call, ok := e.(*ast.CallExpr); ok {
		if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "Splice" {
			return call
		}
	}
	return nil
}

// A TypeHost is the type checker in which a typed macro is called. See
// fgoeval.TypeHost.
type TypeHost interface {
	Operand(e ast.Expr, probe bool) fgoeval.Operand
	Declared(name string) bool

	// Declare adds package-level declarations, from a macro call at pos.
	Declare(pos token.Pos, decls []ast.Decl)
}

// typeHost implements fgoeval.TypeHost.
type typeHost struct {
	TypeHost
	in *Interp
}

func (h typeHost) Operand(n *node, probe bool) fgoeval.Operand {
	return h.TypeHost.Operand(fromNode{h.in}.expr(n), probe)
}

// nodeHost implements fgoeval.NodeHost.
type nodeHost struct{ in *Interp }

func (h nodeHost) NewPos(src any) any { return src.(ast.Node).Pos() }

func (h nodeHost) Position(p any) (file string, line, col int) {
	if h.in.Fset == nil {
		return "", 0, 0
	}
	pos := call.Pos()
	if in.TemplatePos.IsValid() {
		pos = in.TemplatePos
	}
	return literalNode(pos, v)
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
	if h.in.Fset != nil {
		if f := h.in.Fset.File(pos); f != nil {
			if line := f.PositionFor(pos, false).Line + lines; line <= f.LineCount() {
				return f.LineStart(line) + token.Pos(cols)
			}
		}
	}
	return pos
}

var nodeType = reflect.TypeFor[ast.Node]()

// literalOf returns the value of literal e, or nil if e is not one.
func literalOf(e ast.Expr) constant.Value {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return literalOf(x.X)
	case *ast.BasicLit:
		if x.Kind != token.IMAG {
			return constant.MakeFromLiteral(x.Value, x.Kind, 0)
		}
	case *ast.UnaryExpr:
		if x.Op != token.SUB && x.Op != token.ADD {
			return nil
		}
		v := literalOf(x.X)
		if v == nil || v.Kind() != constant.Int && v.Kind() != constant.Float {
			return nil
		}
		return constant.UnaryOp(x.Op, v, 0)
	}
	return nil
}

// literalNode returns a new literal at pos with scalar value v. true and
// false are qualified names, whatever the package declares them as.
func literalNode(pos token.Pos, v Value) ast.Expr {
	text, kind, neg := fgoeval.LiteralText(v)
	if kind == token.IDENT {
		return &ast.Ident{NamePos: pos, Name: fgoeval.Qualified("", text)}
	}
	lit := &ast.BasicLit{ValuePos: pos, Kind: kind, Value: text}
	if !neg {
		return lit
	}
	return &ast.UnaryExpr{OpPos: pos, Op: token.SUB, X: lit}
}

var (
	nodeType = reflect.TypeFor[ast.Node]()
	posType  = reflect.TypeFor[token.Pos]()
)

// copyTree deep copies syntax tree n. If replace is set n is a template:
// nodes for which replace returns a node are replaced by it, and what the
// parser resolved identifiers to is dropped, since they are resolved where
// the template is used. The copies of a template are at in.TemplatePos.
func (in *Interp) copyTree(n ast.Node, replace func(ast.Node) ast.Node) ast.Node {
	var cp func(v reflect.Value) reflect.Value
	cp = func(v reflect.Value) reflect.Value {
		switch v.Kind() {
		case reflect.Pointer:
			if v.IsNil() || !v.Type().Implements(nodeType) {
				return v
			}
			if replace != nil {
				if r := replace(v.Interface().(ast.Node)); r != nil {
					return reflect.ValueOf(r)
				}
			}
			c := reflect.New(v.Type().Elem())
			c.Elem().Set(v.Elem())
			for i := 0; i < c.Elem().NumField(); i++ {
				if f := c.Elem().Field(i); f.CanSet() {
					f.Set(cp(f))
				}
			}
			if id, ok := c.Interface().(*ast.Ident); ok && replace != nil {
				id.Obj = nil
			}
			if in.Copied != nil {
				in.Copied(c.Interface().(ast.Node), v.Interface().(ast.Node), replace != nil)
			}
			return c
		case reflect.Interface:
			if v.IsNil() {
				return v
			}
			e := cp(v.Elem())
			if !e.Type().AssignableTo(v.Type()) {
				fail("forgo: Splice used where a %s can't be", e.Type())
			}
			c := reflect.New(v.Type()).Elem()
			c.Set(e)
			return c
		case reflect.Slice:
			if v.IsNil() {
				return v
			}
			c := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			for i := 0; i < v.Len(); i++ {
				c.Index(i).Set(cp(v.Index(i)))
			}
			return c
		}
		if v.Type() == posType && v.Int() != 0 && replace != nil && in.TemplatePos.IsValid() {
			return reflect.ValueOf(in.TemplatePos)
		}
		return v
	}
	return cp(reflect.ValueOf(n)).Interface().(ast.Node)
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
// expressions are in the place of those calls, and type errors with codes that
// MayFollowMacro in internal/types/errors reports should be ignored.
//
// It can't expand calls of //fgo:macro typed functions; see ExpandTypedMacros.
func ExpandMacrosImporting(fset *token.FileSet, files []*ast.File, importPkg func(path string) Package) error {
	return newExpander(fset).expand(files, importPkg)
}

// ExpandTypedMacros is like ExpandMacrosImporting, but expands calls of typed
// macros too. For that it needs the package's path, and conf, the
// *types.Config the package is going to be type-checked with.
func ExpandTypedMacros(conf any, path string, fset *token.FileSet, files []*ast.File, importPkg func(path string) Package) error {
	ex := newExpander(fset)
	ex.conf, ex.pkgPath = conf, path
	return ex.expand(files, importPkg)
}

func newExpander(fset *token.FileSet) *expander {
	ex := &expander{
		fset:     fset,
		macros:   map[string]*ast.FuncDecl{},
		shadowed: map[string]bool{},
		parsed:   map[string]bool{},
		states:   map[ast.Node]expandState{},
		files:    map[ast.Node]*ast.File{},
		holes:    map[token.Pos]holeScope{},
		added:    map[*ast.File][]ast.Decl{},
		typed:    map[*ast.CallExpr]*typedCall{},

		fileImports: map[*token.File][]*fileImport{},
	}
	ex.interp = &Interp{
		Fset:         fset,
		Prepare:      ex.prepare,
		PrepareConst: ex.prepareConst,
		Import:       ex.imported,
		Const:        ex.constant,
		Names:        new(fgoeval.Names),
		Declare:      func(d ast.Decl) { ex.declared = append(ex.declared, d) },
		HoleScope:    ex.holeScope,
	}
	return ex
}

// imports returns the imports of each of files, after adding the macros they
// make available to ex.macros.
func (ex *expander) imports(files []*ast.File, importPkg func(path string) Package) ([][]*fileImport, error) {
	imports := make([][]*fileImport, len(files))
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
			macros, lib, err := parseLibraries(ex.fset, PackageLibraries(imp.pkg), ex.parsed)
			if err != nil {
				return nil, err
			}
			maps.Copy(ex.macros, macros)
			ex.interp.DeclareLibrary(lib)
		}
		ex.fileImports[ex.fset.File(f.FileStart)] = imports[i]
	}
	return imports, nil
}

func (ex *expander) expand(files []*ast.File, importPkg func(path string) Package) error {
	imports, err := ex.imports(files, importPkg)
	if err != nil {
		return err
	}
	macros := make([][]ast.Node, len(files))
	for i, f := range files {
		kept := f.Decls[:0]
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						ex.interp.DeclareType(spec)
					case *ast.ValueSpec:
						if d.Tok == token.CONST {
							for _, n := range spec.Names {
								ex.consts[n.Name] = true
							}
						}
					}
				}
			case *ast.FuncDecl:
				if d.Recv == nil && IsMacro(d) {
					ex.macros[d.Name.Name] = d
					macros[i] = append(macros[i], d)
					continue
				}
				ex.interp.DeclareFunc(d, IsComptime(d))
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
			ex.resolve(d, imports[i], false)
			ex.findHoles(d, imports[i])
		}
		for _, d := range macros[i] {
			ex.resolve(d, imports[i], true)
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
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				ex.fn = fd
				ex.funcBody(fd)
			}
		}
	}
	for _, f := range files {
		ex.file = f
		for _, d := range f.Decls {
			if ex.cp != nil && ex.cp.shared[d] {
				continue // it has no macro calls
			}
			ex.at = d
			ex.decl(d)
		}
	}
	ex.expandTyped(files)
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

// resolve gives the calls of other packages' macros in n their qualified
// names, and marks the imports that are used by them, or by n if it is a
// macro itself.
func (ex *expander) resolve(n ast.Node, imports []*fileImport, macro bool) {
	ex.resolveIn(n, imports, macro, ex.cp == nil || ex.cp.owns(n))
}

func (ex *expander) resolveIn(n ast.Node, imports []*fileImport, macro, writable bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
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
			if imp, key := ex.libraryMacro(n, imports); imp != nil && writable {
				imp.markUsed()
				n.Fun = &ast.Ident{NamePos: n.Fun.Pos(), Name: key}
			}
		}
		return true
	})
}

// libraryMacro returns the qualified name of the macro of another package
// that call is a call of, and the import it comes from, or nil.
func (ex *expander) libraryMacro(call *ast.CallExpr, imports []*fileImport) (*fileImport, string) {
	pkg := "."
	var name *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		if fun.Obj != nil || ex.macros[fun.Name] != nil {
			return nil, ""
		}
		name = fun
	case *ast.SelectorExpr:
		x, ok := fun.X.(*ast.Ident)
		if !ok || x.Obj != nil {
			return nil, ""
		}
		pkg, name = x.Name, fun.Sel
	default:
		return nil, ""
	}
	for _, imp := range imports {
		if imp.pkg == nil || imp.name != pkg || !name.IsExported() {
			continue
		}
		if key := fgoeval.Qualified(imp.pkg.Path(), name.Name); ex.macros[key] != nil {
			return imp, key
		}
	}
	return nil, ""
}

type expander struct {
	fset   *token.FileSet
	macros map[string]*ast.FuncDecl // by name, or qualified name for those of other packages
	parsed map[string]bool          // libraries in macros, by path
	interp *Interp
	depth  int         // nesting of macro calls produced by other macro calls
	cp     *copyExpand // if set, expand for ExpandCopy

	fn *ast.FuncDecl // the function of this package being expanded

	// holes has what is in scope at the package's string literals that can
	// have holes, by their position.
	holes map[token.Pos]holeScope

	// shadowed has the predeclared identifiers that the package declares
	// something else as, anywhere.
	shadowed map[string]bool

	states map[ast.Node]expandState // of functions and constants (*ast.ValueSpec)
	errs   MacroErrors

	reported int // number of errors, in errs or cp

	outermost token.Pos // of the macro call in the source being expanded
	aborted   bool      // an expansion does not end; stop

	fileImports map[*token.File][]*fileImport

	files    map[ast.Node]*ast.File   // of functions and constants
	file     *ast.File                // being expanded
	declared []ast.Decl               // by the macro call just evaluated
	added    map[*ast.File][]ast.Decl // by macro calls in each file

	// See typed.go.
	conf        any    // *types.Config, or nil
	pkgPath     string // only set with conf
	typed       map[*ast.CallExpr]*typedCall
	finishing   bool       // replacing typed macro calls that have been expanded
	final       bool       // and all others, which the type checker did not get to
	typedDecls  []ast.Decl // added by the typed macro call being expanded
	typedFailed int        // number of typed macro calls that could not be expanded
	typedPos    token.Pos  // the first of those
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
	if ex.cp != nil {
		if !ex.cp.owns(fd) && !InLibrary(ex.fset, fd.Pos()) {
			return // shared with the source: it has no macro calls
		}
		defer func(outer int) { ex.cp.nodes = outer }(ex.cp.nodes)
	}
	ex.states[n] = expanding
	depth, file, outermost := ex.depth, ex.file, ex.outermost
	if f := ex.files[n]; f != nil {
		// Not one that a macro added, whose own expansion may not end.
		ex.depth, ex.file = 0, f
	}
	expand()
	ex.depth, ex.file, ex.outermost = depth, file, outermost
	ex.states[n] = expanded
}

// funcBody expands the macro calls in fd's body.
func (ex *expander) funcBody(fd *ast.FuncDecl) {
	ex.once(fd, func() { ex.block(fd.Body) })
}

// valueSpec expands the macro calls in spec.
func (ex *expander) valueSpec(spec *ast.ValueSpec) {
	spec.Type = ex.exprOrNil(spec.Type)
	ex.exprs(spec.Values)
}

// decl expands the macro calls in d.
func (ex *expander) decl(d ast.Decl) {
	switch d := d.(type) {
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch spec := spec.(type) {
			case *ast.ValueSpec:
				if d.Tok == token.CONST {
					ex.once(spec, func() { ex.valueSpec(spec) })
				} else {
					ex.valueSpec(spec)
				}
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

// prepare readies comptime function fd to be run by a macro: the macro
// calls in its own body must be expanded first.
func (ex *expander) prepare(fd *ast.FuncDecl) {
	if fd.Body == nil {
		return
	}
	ex.funcBody(fd)
	ex.Prepare(fd)
	if ex.states[fd] == expanding {
		fgoeval.Fail("forgo: cannot call %s while expanding a macro call in its own body", fd.Name.Name)
	}
}

// prepareConst is prepare for constants.
func (ex *expander) prepareConst(spec *ast.ValueSpec) {
	ex.once(spec, func() { ex.valueSpec(spec) })
	for i, v := range spec.Values {
		if ex.hasTyped(v) != nil {
			spec.Values[i] = ex.Expanded(v)
			if ex.hasTyped(spec.Values[i]) != nil {
				fgoeval.Fail("forgo: cannot use constant %s before the typed macro calls in its declaration are expanded", spec.Names[0].Name)
			}
		}
	}
	if ex.states[spec] == expanding {
		fgoeval.Fail("forgo: cannot use constant %s while expanding a macro call in its own declaration", spec.Names[0].Name)
	}
}

// constant implements Interp's Const for the constants of other packages.
// The interpreter evaluates those of this package itself.
func (ex *expander) constant(name string, local bool) (constant.Value, fgoeval.Expr, bool) {
	if path, _, ok := fgoeval.SplitQualified(name); ok && path != "" || !ok && ex.consts[name] {
		fgoeval.Fail("forgo: cannot use %s in a macro, or in a comptime function it calls: macros are expanded before constants are evaluated", name)
	}
	return nil, nil, false
}

// hasFunc reports whether macros can use the function or type with qualified
// name q.
func (ex *expander) hasFunc(q string) bool {
	if ex.interp.Funcs[q] != nil || ex.interp.HasType(q) {
		return true
	}
	path, name, _ := fgoeval.SplitQualified(q)
	return fgoeval.HasNative(fgoeval.NativePackage(path), name)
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
	if ex.depth == 0 {
		ex.outermost = call.Pos()
	}
	if ex.aborted {
		return ex.bad(call)
	}
	node, err := ex.runMacro(fdecl, call)
	if err != nil {
		return ex.failed(fdecl, call, err)
	}
	decls := ex.declared
	ex.unqualify(node)
	for _, d := range decls {
		ex.unqualify(d)
	}
	ex.added[ex.file] = append(ex.added[ex.file], decls...)
	ex.typedDecls = append(ex.typedDecls, decls...)
	ex.depth++
	for _, d := range decls {
		ex.decl(d)
	}
	ex.depth--
	return node
}

// failed records err, the error running the macro in call, and returns what
// to use instead of the call.
func (ex *expander) failed(fdecl *ast.FuncDecl, call *ast.CallExpr, err error) ast.Expr {
	var diags fgoeval.Diags
	switch {
	case errors.Is(err, fgoeval.ErrReported):
		// nothing new
	case errors.As(err, &diags):
		for _, d := range diags {
			pos, end := posOf(d.Pos), posOf(d.End)
			if !pos.IsValid() {
				pos, end = call.Pos(), call.End()
			}
			ex.report(pos, end, d.Msg)
		}
	case err == fgoeval.ErrMacroDepth && ex.cp == nil:
		ex.aborted = true // the expansion may be exponentially large
		ex.fail(ex.outermost, "macro %s: %v", fdecl.Name.Name, err)
	default:
		ex.fail(errorPos(err, call), "macro %s: %v", fdecl.Name.Name, err)
	}
	return ex.bad(call)
}

// fail records an error at pos.
func (ex *expander) fail(pos token.Pos, format string, args ...any) {
	ex.report(pos, token.NoPos, fmt.Sprintf(format, args...))
}

// report records an error about what is from pos to end, if that is valid.
func (ex *expander) report(pos, end token.Pos, msg string) {
	ex.reported++
	if ex.cp != nil {
		ex.cp.report(ExpandError{pos, end, msg})
		return
	}
	ex.errs = append(ex.errs, &MacroError{Fset: ex.fset, Pos: pos, End: end, Msg: msg})
}

// bad returns what is left of a macro call that could not be expanded. The
// type checker does not report another error for it.
func (ex *expander) bad(call *ast.CallExpr) ast.Expr {
	if ex.cp != nil {
		return badCall(call, call.Args) // for the types of the arguments
	}
	// The arguments need not make sense outside the macro.
	return &ast.BadExpr{From: call.Pos(), To: call.End()}
}

// isBad reports whether n is from bad.
func isBad(n ast.Node) bool {
	if call, ok := n.(*ast.CallExpr); ok {
		n = call.Fun
	}
	_, bad := n.(*ast.BadExpr)
	return bad
}

// badCall returns an invalid call with args in place of call.
func badCall(call *ast.CallExpr, args []ast.Expr) *ast.CallExpr {
	return &ast.CallExpr{
		Fun:    &ast.BadExpr{From: call.Pos(), To: call.Lparen},
		Lparen: call.Lparen,
		Args:   args,
		Rparen: call.Rparen,
	}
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
	return node
}

// errorPos returns the position of err, an error running the macro in call.
func errorPos(err error, call *ast.CallExpr) token.Pos {
	var ae *fgoeval.ArgError
	if errors.As(err, &ae) {
		return ae.Node.(ast.Node).Pos()
	}
	return call.Pos()
}

func (ex *expander) runMacro(fdecl *ast.FuncDecl, call *ast.CallExpr) (_ ast.Node, err error) {
	if ex.cp != nil {
		// This can be in the middle of running another macro (see prepare).
		defer func(outer token.Pos) { ex.interp.TemplatePos = outer }(ex.interp.TemplatePos)
		if err := ex.cp.start(ex, fdecl, call); err != nil {
			return nil, err
		}
		defer ex.cp.recover(&err)
	}
	if ex.depth >= fgoeval.MaxMacroDepth {
		return nil, fgoeval.ErrMacroDepth
	}
	argNodes := make([]ast.Node, len(call.Args))
	for i, a := range call.Args {
		argNodes[i] = a
	}
	return ex.interp.EvalMacro(fdecl, ex.fn, argNodes)
}

// misused reports a call of a macro whose expansion does not fit where the
// call is. It returns what to use instead of the call.
func (ex *expander) misused(call *ast.CallExpr, format string, args ...any) ast.Expr {
	ex.fail(call.Pos(), format, args...)
	return ex.bad(call)
}

func (ex *expander) block(b *ast.BlockStmt) {
	if b != nil { // it can be in source that doesn't parse
		b.List = ex.stmts(b.List)
	}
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
			if t := ex.typedCallOf(call); t != nil {
				if !ex.finishing || t.state != expanded && !ex.final {
					return []ast.Stmt{x}
				}
				if t.stmts == nil {
					x.X = ex.unreached(call)
					return []ast.Stmt{x}
				}
				t.stmts = ex.stmts(t.stmts)
				return t.stmts
			}
			if fdecl, ok := ex.macroFor(call); ok {
				node := ex.evalMacroCall(fdecl, call)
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
		if gd, ok := x.Decl.(*ast.GenDecl); ok {
			for _, spec := range gd.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					ex.exprs(vs.Values)
				}
			}
		}
		return []ast.Stmt{x}

	default:
		return []ast.Stmt{s}
	}
}

// clauses expands macros in the clauses of a switch or select statement.
func (ex *expander) clauses(body *ast.BlockStmt) {
	if body == nil {
		return
	}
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
	switch x := ast.Unparen(ex.expr(call)).(type) {
	case *ast.CallExpr:
		return x
	case *ast.BadExpr:
		return badCall(call, nil)
	}
	const msg = "macro call in go or defer statement does not expand to a call"
	if c, ok := ex.misused(call, msg).(*ast.CallExpr); ok {
		return c
	}
	return badCall(call, nil)
}

// expandProduced recursively expands a freshly produced macro-expansion
// node (which may itself contain further macro calls) and flattens it into
// a statement list.
func (ex *expander) expandProduced(n ast.Node) []ast.Stmt {
	ex.depth++
	defer func() { ex.depth-- }()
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
	pos, end := s.Pos(), s.End()
	out := ex.stmt(s)
	if len(out) == 1 && isSimple(out[0]) {
		return out[0]
	}
	const msg = "macro call does not expand to a simple statement"
	if es, ok := s.(*ast.ExprStmt); ok {
		if call, ok := es.X.(*ast.CallExpr); ok {
			return &ast.ExprStmt{X: ex.misused(call, msg)}
		}
	}
	ex.fail(pos, msg)
	return &ast.ExprStmt{X: &ast.BadExpr{From: pos, To: end}}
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
	return macroFor(ex.macros, call)
}

func macroFor(macros map[string]*ast.FuncDecl, call *ast.CallExpr) (*ast.FuncDecl, bool) {
	name, ok := call.Fun.(*ast.Ident)
	if !ok || name.Obj != nil && name.Obj.Kind != ast.Fun {
		return nil, false
	}
	fdecl, ok := macros[name.Name]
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
		ex.exprs(x.Elts)
		return x

	case *ast.KeyValueExpr:
		x.Key = ex.expr(x.Key)
		x.Value = ex.expr(x.Value)
		return x

	case *ast.FuncLit:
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
		return x

	case *ast.CallExpr:
		if t := ex.typedCallOf(x); t != nil {
			if t.expr == nil && ex.final {
				return ex.unreached(x)
			}
			if !ex.finishing || t.expr == nil {
				return x
			}
			t.expr = ex.expr(t.expr)
			if ex.cp != nil {
				ex.cp.expanded(x, t.expr)
			}
			return t.expr
		}
		if fdecl, ok := ex.macroFor(x); ok {
			node := ex.evalMacroCall(fdecl, x)
			if expr, ok := node.(ast.Expr); ok {
				ex.depth++
				expr = ex.expr(expr)
				ex.depth--
				if ex.cp != nil {
					ex.cp.expanded(x, expr)
				}
				return expr
			}
			return ex.misused(x, "macro %s expands to statements, so it can't be used as an expression", fdecl.Name.Name)
		}
		ex.exprs(x.Args)
		x.Fun = ex.expr(x.Fun)
		return x

	default:
		return e
	}
}
