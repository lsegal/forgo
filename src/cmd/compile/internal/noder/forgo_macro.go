// Copyright 2026 The Fore Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"errors"
	"go/constant"
	"internal/fgoeval"
	"maps"
	"strconv"

	"cmd/compile/internal/base"
	"cmd/compile/internal/forgo"
	"cmd/compile/internal/testimporter"
	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types"
	"cmd/compile/internal/types2"
	"cmd/internal/src"
)

// forgoExpandMacros removes every //fgo:macro function declaration from the
// parsed package (macros are never type-checked or compiled as ordinary
// functions) and rewrites every call to one, or to one exported by an
// imported package, into the AST it expands to. It must run after parsing
// and before the package is handed to the type checker.
//
// It first replaces the function of each macro call with its qualified name
// (see fgoeval.Library), which is when imports and what shadows them matter.
// The expansion then only looks for those.
func forgoExpandMacros(m posMap, noders []*noder) {
	imports := map[*syntax.File][]*forgoImport{}
	for _, p := range noders {
		imports[p.file] = forgoImports(p.file)
	}
	forgoExportLibrary(noders, imports)

	ex := &forgoExpander{
		m:        m,
		macros:   maps.Clone(forgoLibraryMacros),
		shadowed: map[string]bool{},
		states:   map[syntax.Decl]forgoExpandState{},
		imports:  imports,
		files:    map[syntax.Decl]*syntax.File{},
		holes:    map[syntax.Pos]forgoHoleScope{},
		added:    map[*syntax.File][]syntax.Decl{},
		typed:    map[*syntax.CallExpr]*forgoTypedCall{},
	}
	ex.interp = &forgo.Interp{
		Prepare:      ex.prepare,
		PrepareConst: ex.prepareConst,
		Const:        ex.constant,
		Names:        new(fgoeval.Names),
		Declare:      func(d syntax.Decl) { ex.declared = append(ex.declared, d) },
		Import: func(pos syntax.Pos, pkg, name string) string {
			for _, p := range noders {
				if p.file.Pos().FileBase() == pos.FileBase() {
					return ex.imported(imports[p.file], pkg, name)
				}
			}
			return ""
		},
		ResolveHole: func(lit syntax.Pos, x syntax.Expr) {
			scope, ok := ex.holes[lit]
			if !ok {
				// The literal is from a macro.
				scope.imports = imports[ex.file]
			}
			w := ex.names(scope.imports)
			w.scopes = []map[string]bool{scope.locals}
			w.expr(x)
		},
	}
	ex.interp.DeclareLibrary(&forgo.Imported)
	macros := map[*syntax.File][]*syntax.FuncDecl{}
	for _, p := range noders {
		ex.interp.DeclareConsts(p.file.DeclList)
		kept := p.file.DeclList[:0]
		for _, d := range p.file.DeclList {
			switch d := d.(type) {
			case *syntax.FuncDecl:
				if forgoIsMacro(d) {
					macros[p.file] = append(macros[p.file], d)
					ex.macros[fgoeval.Qualified(base.Ctxt.Pkgpath, d.Name.Value)] = d
					continue
				}
				ex.interp.DeclareFunc(d, forgoIsComptime(d.Pragma))
			case *syntax.TypeDecl:
				ex.interp.DeclareType(d)
			}
			kept = append(kept, d)
		}
		p.file.DeclList = kept
	}

	if len(ex.macros) == 0 {
		return
	}
	if base.SyntaxErrors() != 0 {
		base.ErrorExit() // don't run code that did not parse
	}

	for _, p := range noders {
		ex.resolve(p.file, macros[p.file], imports[p.file])
	}
	for _, p := range noders {
		syntax.Inspect(p.file, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.Name:
				ex.interp.Names.Use(n.Value)
			case *syntax.BasicLit:
				if n.Kind == syntax.StringLit {
					ex.interp.Names.UseHoles(n.Value)
				}
			}
			return true
		})
		for _, d := range p.file.DeclList {
			switch d.(type) {
			case *syntax.FuncDecl, *syntax.ConstDecl:
				ex.files[d] = p.file
			}
		}
	}
	for _, p := range noders {
		ex.file = p.file
		for _, d := range p.file.DeclList {
			ex.at = d
			ex.decl(d)
		}
	}
	ex.expandTyped(noders)
	for _, p := range noders {
		p.file.DeclList = append(p.file.DeclList, ex.added[p.file]...)
		if forgoMacroFailed {
			continue // labels can be missing
		}
		syntax.ForgoCheckBranches(p.file, func(err error) {
			e := err.(syntax.Error)
			ex.errorf(e.Pos, "%s", e.Msg)
		})
	}
	if !forgoMacroFailed {
		base.ExitIfErrors()
	}
}

// forgoExpansions has the position of the macro call that each position
// base in an expansion comes from. Errors are reported where the template
// is. The code is compiled as being where the call is, since a function's
// scopes must be in the order of their positions.
var forgoExpansions = map[*syntax.PosBase]syntax.Pos{}

// forgoCallPos returns the position of the macro call that pos is in an
// expansion of, or else pos.
func forgoCallPos(pos syntax.Pos) syntax.Pos {
	for {
		call, ok := forgoExpansions[pos.Base()]
		if !ok {
			return pos
		}
		pos = call
	}
}

// forgoMacroFailed is set if a macro call could not be expanded. The package
// is still type checked, to report what else is wrong with it, but errors
// that the missing expansion may have caused are not reported.
var forgoMacroFailed bool

type forgoExpander struct {
	m       posMap
	macros  map[string]*syntax.FuncDecl // by qualified name
	interp  *forgo.Interp
	depth   int  // nesting of macro calls produced by other macro calls
	aborted bool // an expansion does not end; stop

	outermost syntax.Pos  // start of the macro call in the source being expanded
	at        syntax.Node // the declaration of this package being expanded

	// holes has what is in scope at the package's string literals that can
	// have holes, by their position.
	holes map[syntax.Pos]forgoHoleScope

	// shadowed has the predeclared identifiers that the package declares
	// something else as, anywhere.
	shadowed map[string]bool

	states map[syntax.Decl]forgoExpandState // of functions and constants

	files    map[syntax.Decl]*syntax.File   // of functions and constants
	file     *syntax.File                   // being expanded
	declared []syntax.Decl                  // by the macro call just evaluated
	added    map[*syntax.File][]syntax.Decl // by macro calls in each file

	imports  map[*syntax.File][]*forgoImport
	packages map[string]*types2.Package // see importedConst

	// See forgo_typed.go.
	typed       map[*syntax.CallExpr]*forgoTypedCall
	finishing   bool          // replacing typed macro calls that have been expanded
	final       bool          // and all others, which the type checker did not get to
	typedDecls  []syntax.Decl // added by the typed macro call being expanded
	typedFailed int           // number of typed macro calls that could not be expanded
	typedPos    syntax.Pos    // the first of those
}

// forgoExpandState tells how far the macro calls in a function's body or a
// constant declaration are expanded.
type forgoExpandState int

const (
	forgoUnexpanded forgoExpandState = iota
	forgoExpanding
	forgoExpanded
)

// A forgoHoleScope is what is in scope at a string literal.
type forgoHoleScope struct {
	locals  map[string]bool
	imports []*forgoImport
}

// names returns a forgoNames that gives macro calls in a file with the given
// imports their qualified names.
func (ex *forgoExpander) names(imports []*forgoImport) *forgoNames {
	w := &forgoNames{declare: ex.declareName}
	w.lit = func(lit *syntax.BasicLit) {
		if !fgoeval.HasHoles(lit.Value) {
			return
		}
		locals := map[string]bool{}
		for _, s := range w.scopes {
			maps.Copy(locals, s)
		}
		ex.holes[lit.Pos()] = forgoHoleScope{locals, imports}
	}
	w.call = func(call *syntax.CallExpr) {
		key := ""
		switch fun := call.Fun.(type) {
		case *syntax.Name:
			if w.local(fun.Value) {
				return
			}
			key = fgoeval.Qualified(base.Ctxt.Pkgpath, fun.Value)
			if ex.macros[key] != nil {
				break
			}
			for _, imp := range imports {
				k := fgoeval.Qualified(imp.path, fun.Value)
				if imp.name == "." && types.IsExported(fun.Value) && ex.macros[k] != nil {
					key = k
					imp.decl.ForgoUsed = true
				}
			}
		case *syntax.SelectorExpr:
			x, ok := fun.X.(*syntax.Name)
			if !ok || w.local(x.Value) || !types.IsExported(fun.Sel.Value) {
				return
			}
			for _, imp := range imports {
				k := fgoeval.Qualified(imp.path, fun.Sel.Value)
				if imp.name == x.Value && ex.macros[k] != nil {
					key = k
					imp.decl.ForgoUsed = true
				}
			}
		}
		if ex.macros[key] != nil {
			call.Fun = syntax.NewName(syntax.StartPos(call.Fun), key)
		}
	}
	return w
}

// declareName records that the package declares n, in any scope.
func (ex *forgoExpander) declareName(n *syntax.Name) {
	if fgoeval.IsPredeclared(n.Value) {
		ex.shadowed[n.Value] = true
	}
}

// resolve gives the macro calls in file, and in the macros that were
// declared in it, their qualified names, and marks the imports macros use.
func (ex *forgoExpander) resolve(file *syntax.File, macros []*syntax.FuncDecl, imports []*forgoImport) {
	declare := ex.declareName
	w := ex.names(imports)
	for _, d := range file.DeclList {
		switch d := d.(type) {
		case *syntax.ConstDecl:
			for _, n := range d.NameList {
				declare(n)
			}
			w.expr(d.Type)
			w.expr(d.Values)
		case *syntax.VarDecl:
			for _, n := range d.NameList {
				declare(n)
			}
			w.expr(d.Type)
			w.expr(d.Values)
		case *syntax.TypeDecl:
			declare(d.Name)
			w.push()
			w.tparams(d.TParamList)
			w.expr(d.Type)
			w.pop()
		case *syntax.FuncDecl:
			if d.Recv == nil {
				declare(d.Name)
			}
			w.funcDecl(d, false)
		}
	}

	// An import may only be there for the file's macros, which are gone.
	w.use = func(n *syntax.Name, sel *syntax.SelectorExpr) bool {
		for _, imp := range imports {
			if imp.name == "." || sel != nil && imp.name == n.Value {
				imp.decl.ForgoUsed = true
			}
		}
		return false
	}
	for _, fd := range macros {
		w.funcDecl(fd, true)
	}
}

// once expands the macro calls in d by calling expand, unless that was done
// before. It may be in the middle of expanding something else.
func (ex *forgoExpander) once(d syntax.Decl, expand func()) {
	if ex.states[d] != forgoUnexpanded {
		return
	}
	ex.states[d] = forgoExpanding
	depth, outermost, file := ex.depth, ex.outermost, ex.file
	if f := ex.files[d]; f != nil {
		// Not one that a macro added, whose own expansion may not end.
		ex.depth, ex.file = 0, f
	}
	expand()
	ex.depth, ex.outermost, ex.file = depth, outermost, file
	ex.states[d] = forgoExpanded
}

// funcBody expands the macro calls in fd's body.
func (ex *forgoExpander) funcBody(fd *syntax.FuncDecl) {
	ex.once(fd, func() { ex.block(fd.Body) })
}

// decl expands the macro calls in d.
func (ex *forgoExpander) decl(d syntax.Decl) {
	switch d := d.(type) {
	case *syntax.VarDecl:
		d.Type = ex.exprOrNil(d.Type)
		d.Values = ex.exprOrNil(d.Values)
	case *syntax.ConstDecl:
		ex.once(d, func() {
			d.Type = ex.exprOrNil(d.Type)
			d.Values = ex.exprOrNil(d.Values)
		})
	case *syntax.TypeDecl:
		ex.fields(d.TParamList)
		d.Type = ex.exprOrNil(d.Type)
	case *syntax.FuncDecl:
		if d.Recv != nil {
			d.Recv.Type = ex.expr(d.Recv.Type)
		}
		ex.fields(d.TParamList)
		ex.expr(d.Type)
		if d.Body != nil {
			ex.funcBody(d)
		}
	}
}

// fields expands the macro calls in the types of fields.
func (ex *forgoExpander) fields(list []*syntax.Field) {
	var from, to syntax.Expr
	for _, f := range list {
		// Names declared together share their type.
		if f.Type != from || from == nil {
			from, to = f.Type, ex.exprOrNil(f.Type)
		}
		f.Type = to
	}
}

// prepare readies comptime function fd to be run by a macro: the macro
// calls in its own body must be expanded first.
func (ex *forgoExpander) prepare(fd *syntax.FuncDecl) {
	if fd.Body == nil {
		return
	}
	ex.funcBody(fd)
	ex.Prepare(fd)
	if ex.states[fd] == forgoExpanding {
		fgoeval.Fail("forgo: cannot call %s while expanding a macro call in its own body", fd.Name.Value)
	}
}

// prepareConst is prepare for constants.
func (ex *forgoExpander) prepareConst(d *syntax.ConstDecl) {
	ex.decl(d)
	if d.Values != nil && ex.hasTyped(d.Values) != nil {
		d.Values = ex.Expanded(d.Values)
		if ex.hasTyped(d.Values) != nil {
			fgoeval.Fail("forgo: cannot use constant %s before the typed macro calls in its declaration are expanded", d.NameList[0].Value)
		}
	}
	if ex.states[d] == forgoExpanding {
		fgoeval.Fail("forgo: cannot use constant %s while expanding a macro call in its own declaration", d.NameList[0].Value)
	}
}

// constant implements Interp's Const for the constants of other packages.
// The interpreter evaluates those of this package itself.
func (ex *forgoExpander) constant(name string, local bool) (constant.Value, fgoeval.Expr, bool) {
	if c := ex.importedConst(name); c != nil {
		return types2.ForgoConst(c, nil, ex.interp.HasType)
	}
	return nil, nil, false
}

// importedConst returns the constant of another package with qualified name
// q, or nil. The export data of this package's imports has those that the
// libraries in it refer to, of whatever package and exported or not.
func (ex *forgoExpander) importedConst(q string) *types2.Const {
	path, name, ok := fgoeval.SplitQualified(q)
	if !ok || path == "" {
		return nil
	}
	if ex.packages == nil {
		// The type checker imports the packages again, into a context of
		// its own.
		ex.packages = map[string]*types2.Package{}
		ctxt := types2.NewContext()
		for _, imps := range ex.imports {
			for _, imp := range imps {
				if pkg := ex.packages[imp.path]; imp.pr != nil && (pkg == nil || !pkg.Complete()) {
					testimporter.ReadPackage(ctxt, ex.packages, *imp.pr)
				}
			}
		}
	}
	pkg := ex.packages[path]
	if pkg == nil {
		return nil
	}
	c, _ := pkg.Scope().Lookup(name).(*types2.Const)
	return c
}

// hasDecl reports whether macros can use the function, type or constant with
// qualified name q.
func (ex *forgoExpander) hasDecl(q string) bool {
	if ex.interp.Funcs[q] != nil || ex.interp.HasType(q) || ex.importedConst(q) != nil {
		return true
	}
	path, name, _ := fgoeval.SplitQualified(q)
	return fgoeval.HasNative(fgoeval.NativePackage(path), name) || path == fgoeval.NodePackage && fgoeval.HasNode(name)
}

// imported returns the qualified name of pkg.name, or of dot-imported name
// if pkg is "", in a file with the given imports, or "".
func (ex *forgoExpander) imported(imports []*forgoImport, pkg, name string) string {
	for _, imp := range imports {
		q := fgoeval.Qualified(imp.path, name)
		if pkg != "" && imp.name == pkg {
			if !types.IsExported(name) { // the type checker doesn't see macros
				fgoeval.Fail("forgo: name %s not exported by package %s", name, pkg)
			}
			return q
		}
		if pkg == "" && imp.name == "." && types.IsExported(name) && ex.hasDecl(q) {
			return q
		}
	}
	return ""
}

func (ex *forgoExpander) errorf(pos syntax.Pos, format string, args ...any) {
	base.ErrorfAt(ex.m.makeXPos(pos), 0, format, args...)
}

// failed reports that the macro call at pos cannot be expanded.
func (ex *forgoExpander) failed(pos syntax.Pos, format string, args ...any) {
	forgoMacroFailed = true
	ex.errorf(pos, format, args...)
}

// report reports an error that a macro found in what is at pos. Two on one
// line are both reported even if the messages start with "syntax error".
func (ex *forgoExpander) report(pos syntax.Pos, msg string) {
	forgoMacroFailed = true
	xpos := ex.m.makeXPos(pos)
	where := base.FmtPos(xpos)
	// A src.XPos has no room for a column this large, which is common in
	// long strings.
	if pos.Base().IsFileBase() && pos.Col() > src.MaxColumn && base.Flag.C == 0 && base.Flag.L == 0 {
		where += ":" + strconv.FormatUint(uint64(pos.Col()), 10)
	}
	base.ForgoErrorAt(xpos, where, msg)
}

// forgoBad returns what is left of a macro call that could not be expanded.
// Nothing reports another error for it.
func forgoBad(call syntax.Node) syntax.Expr {
	bad := new(syntax.BadExpr)
	bad.SetPos(call.Pos())
	return bad
}

// evalMacroCall runs the macro and returns the (not yet further-expanded)
// node it produced. If that fails, it reports why and returns a bad
// expression.
func (ex *forgoExpander) evalMacroCall(fdecl *syntax.FuncDecl, call *syntax.CallExpr) syntax.Node {
	if ex.depth == 0 {
		ex.outermost = syntax.StartPos(call)
	}
	if ex.aborted {
		return forgoBad(call)
	}
	if ex.depth >= fgoeval.MaxMacroDepth {
		ex.aborted = true // the expansion may be exponentially large
		ex.failed(ex.outermost, "macro %s: %v", fdecl.Name.Value, fgoeval.ErrMacroDepth)
		return forgoBad(call)
	}
	argNodes := make([]syntax.Node, len(call.ArgList))
	for i, a := range call.ArgList {
		argNodes[i] = a
	}
	bases := map[*syntax.PosBase]*syntax.PosBase{}
	// The macro may run a comptime function whose body has macro calls to
	// expand first, in the middle of this.
	defer func(outer func(syntax.Pos) syntax.Pos) { ex.interp.TemplatePos = outer }(ex.interp.TemplatePos)
	ex.interp.TemplatePos = func(pos syntax.Pos) syntax.Pos {
		b := bases[pos.Base()]
		if b == nil {
			b = pos.Base().ForgoCopy()
			bases[pos.Base()] = b
			forgoExpansions[b] = call.Pos()
		}
		return syntax.MakePos(b, pos.Line(), pos.Col())
	}
	path, _, _ := fgoeval.SplitQualified(call.Fun.(*syntax.Name).Value)
	defer func(pkg string, macro func(string) string) {
		ex.interp.MacroPkg, ex.interp.Macro = pkg, macro
	}(ex.interp.MacroPkg, ex.interp.Macro)
	ex.interp.MacroPkg = path
	if path == base.Ctxt.Pkgpath {
		ex.interp.MacroPkg = ""
	}
	ex.interp.Macro = func(name string) string {
		if q := fgoeval.Qualified(path, name); ex.macros[q] != nil {
			return q
		}
		return ""
	}
	ex.declared = nil
	node, err := ex.interp.EvalMacro(fdecl, ex.at, argNodes)
	if err != nil {
		pos := syntax.StartPos(call)
		if diags, ok := err.(fgoeval.Diags); ok {
			for _, d := range diags {
				if p, ok := d.Pos.(syntax.Pos); ok && p.IsKnown() {
					ex.report(p, d.Msg)
				} else {
					ex.report(pos, d.Msg)
				}
			}
			return forgoBad(call)
		}
		if errors.Is(err, fgoeval.ErrReported) {
			return forgoBad(call)
		}
		var ae *fgoeval.ArgError
		if errors.As(err, &ae) {
			pos = syntax.StartPos(ae.Node.(syntax.Node))
		}
		ex.failed(pos, "macro %s: %v", fdecl.Name.Value, err)
		return forgoBad(call)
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

// unqualify makes the library's predeclared identifiers in n ordinary names
// again, unless they mean something else here.
func (ex *forgoExpander) unqualify(n syntax.Node) {
	syntax.Inspect(n, func(n syntax.Node) bool {
		if n, ok := n.(*syntax.Name); ok {
			if path, name, ok := fgoeval.SplitQualified(n.Value); ok && path == "" && !ex.shadowed[name] {
				n.Value = name
			}
		}
		return true
	})
}

func (ex *forgoExpander) block(b *syntax.BlockStmt) {
	b.List = ex.stmts(b.List)
}

func (ex *forgoExpander) stmts(list []syntax.Stmt) []syntax.Stmt {
	var out []syntax.Stmt
	for _, s := range list {
		out = append(out, ex.stmt(s)...)
	}
	return out
}

// nodeToStmts flattens a macro expansion result for insertion into a
// statement list.
func nodeToStmts(n syntax.Node) []syntax.Stmt {
	switch x := n.(type) {
	case *syntax.BlockStmt:
		return x.List
	case syntax.Stmt:
		return []syntax.Stmt{x}
	case syntax.Expr:
		s := &syntax.ExprStmt{X: x}
		s.SetPos(x.Pos())
		return []syntax.Stmt{s}
	}
	base.Fatalf("forgo: macro expansion produced unsupported node %T", n)
	return nil
}

func (ex *forgoExpander) stmt(s syntax.Stmt) []syntax.Stmt {
	switch x := s.(type) {
	case *syntax.BlockStmt:
		ex.block(x)
		return []syntax.Stmt{x}

	case *syntax.ExprStmt:
		if call, ok := x.X.(*syntax.CallExpr); ok {
			if t := ex.typedCall(call); t != nil {
				if !ex.finishing || t.state != forgoExpanded && !ex.final {
					return []syntax.Stmt{x}
				}
				if t.stmts == nil {
					x.X = ex.unreached(call)
					return []syntax.Stmt{x}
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
		return []syntax.Stmt{x}

	case *syntax.LabeledStmt:
		if out := ex.stmt(x.Stmt); len(out) == 1 {
			x.Stmt = out[0]
		} else {
			x.Stmt = &syntax.BlockStmt{List: out, Rbrace: x.Pos()}
			x.Stmt.SetPos(x.Pos())
		}
		return []syntax.Stmt{x}

	case *syntax.SendStmt:
		x.Chan = ex.expr(x.Chan)
		x.Value = ex.expr(x.Value)
		return []syntax.Stmt{x}

	case *syntax.CallStmt:
		x.Call = ex.expr(x.Call)
		if bad, ok := syntax.Unparen(x.Call).(*syntax.BadExpr); ok {
			// The type checker insists on a call here.
			call := &syntax.CallExpr{Fun: bad}
			call.SetPos(bad.Pos())
			x.Call = call
		}
		return []syntax.Stmt{x}

	case *syntax.ReturnStmt:
		x.Results = ex.exprOrNil(x.Results)
		return []syntax.Stmt{x}

	case *syntax.ThrowStmt:
		x.X = ex.expr(x.X)
		return []syntax.Stmt{x}

	case *syntax.WithStmt:
		x.Value = ex.expr(x.Value)
		ex.block(x.Body)
		return []syntax.Stmt{x}

	case *syntax.PostfixIfStmt:
		x.Cond = ex.expr(x.Cond)
		if out := ex.stmt(x.Stmt); len(out) == 1 {
			x.Stmt = out[0]
			return []syntax.Stmt{x}
		} else {
			then := &syntax.BlockStmt{List: out, Rbrace: x.Pos()}
			then.SetPos(x.Pos())
			s := &syntax.IfStmt{Cond: x.Cond, Then: then}
			s.SetPos(x.Pos())
			return []syntax.Stmt{s}
		}

	case *syntax.AssignStmt:
		x.Lhs = ex.expr(x.Lhs)
		x.Rhs = ex.exprOrNil(x.Rhs)
		return []syntax.Stmt{x}

	case *syntax.RangeClause:
		x.Lhs = ex.exprOrNil(x.Lhs)
		x.X = ex.expr(x.X)
		return []syntax.Stmt{x}

	case *syntax.IfStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Cond = ex.expr(x.Cond)
		ex.block(x.Then)
		switch e := x.Else.(type) {
		case *syntax.BlockStmt:
			ex.block(e)
		case *syntax.IfStmt:
			ex.stmt(e)
		}
		return []syntax.Stmt{x}

	case *syntax.ForStmt:
		x.Init = ex.simpleStmt(x.Init)
		x.Cond = ex.exprOrNil(x.Cond)
		x.Post = ex.simpleStmt(x.Post)
		ex.block(x.Body)
		return []syntax.Stmt{x}

	case *syntax.SwitchStmt:
		x.Init = ex.simpleStmt(x.Init)
		if guard, ok := x.Tag.(*syntax.TypeSwitchGuard); ok {
			guard.X = ex.expr(guard.X)
		} else {
			x.Tag = ex.exprOrNil(x.Tag)
		}
		for _, c := range x.Body {
			c.Cases = ex.exprOrNil(c.Cases)
			c.Body = ex.stmts(c.Body)
		}
		return []syntax.Stmt{x}

	case *syntax.SelectStmt:
		for _, c := range x.Body {
			c.Comm = ex.simpleStmt(c.Comm)
			c.Body = ex.stmts(c.Body)
		}
		return []syntax.Stmt{x}

	case *syntax.DeclStmt:
		for _, d := range x.DeclList {
			ex.decl(d)
		}
		return []syntax.Stmt{x}

	default:
		return []syntax.Stmt{s}
	}
}

// expandProduced recursively expands a freshly produced macro-expansion
// node (which may itself contain further macro calls) and flattens it into
// a statement list.
func (ex *forgoExpander) expandProduced(n syntax.Node) []syntax.Stmt {
	ex.depth++
	defer func() { ex.depth-- }()
	switch x := n.(type) {
	case *syntax.BlockStmt:
		ex.block(x)
	case syntax.Stmt:
		return ex.stmt(x)
	case syntax.Expr:
		n = ex.expr(x)
	}
	return nodeToStmts(n)
}

func (ex *forgoExpander) simpleStmt(s syntax.SimpleStmt) syntax.SimpleStmt {
	if s == nil {
		return nil
	}
	pos := syntax.StartPos(s)
	out := ex.stmt(s)
	if len(out) == 1 {
		if simp, ok := out[0].(syntax.SimpleStmt); ok {
			return simp
		}
	}
	ex.failed(pos, "macro call does not expand to a simple statement")
	bad := &syntax.ExprStmt{X: forgoBad(s)}
	bad.SetPos(s.Pos())
	return bad
}

func (ex *forgoExpander) exprOrNil(e syntax.Expr) syntax.Expr {
	if e == nil {
		return nil
	}
	return ex.expr(e)
}

func (ex *forgoExpander) exprs(list []syntax.Expr) {
	for i, e := range list {
		list[i] = ex.expr(e)
	}
}

func (ex *forgoExpander) macroFor(call *syntax.CallExpr) (*syntax.FuncDecl, bool) {
	name, ok := call.Fun.(*syntax.Name)
	if !ok {
		return nil, false
	}
	fdecl, ok := ex.macros[name.Value]
	return fdecl, ok
}

func (ex *forgoExpander) expr(e syntax.Expr) syntax.Expr {
	if e == nil {
		return nil
	}
	switch x := e.(type) {
	case *syntax.ParenExpr:
		x.X = ex.expr(x.X)
		return x

	case *syntax.Operation:
		x.X = ex.expr(x.X)
		x.Y = ex.exprOrNil(x.Y)
		return x

	case *syntax.TryExpr:
		x.X = ex.expr(x.X)
		return x

	case *syntax.ListExpr:
		for i, e := range x.ElemList {
			x.ElemList[i] = ex.expr(e)
		}
		return x

	case *syntax.CompositeLit:
		x.Type = ex.exprOrNil(x.Type)
		for i, e := range x.ElemList {
			x.ElemList[i] = ex.expr(e)
		}
		return x

	case *syntax.KeyValueExpr:
		x.Key = ex.expr(x.Key)
		x.Value = ex.expr(x.Value)
		return x

	case *syntax.FuncLit:
		ex.expr(x.Type)
		ex.block(x.Body)
		return x

	case *syntax.SliceExpr:
		x.X = ex.expr(x.X)
		for i, e := range x.Index {
			x.Index[i] = ex.exprOrNil(e)
		}
		return x

	case *syntax.AssertExpr:
		x.X = ex.expr(x.X)
		x.Type = ex.expr(x.Type)
		return x

	case *syntax.ArrayType:
		x.Len = ex.exprOrNil(x.Len)
		x.Elem = ex.expr(x.Elem)
		return x

	case *syntax.SliceType:
		x.Elem = ex.expr(x.Elem)
		return x

	case *syntax.DotsType:
		x.Elem = ex.expr(x.Elem)
		return x

	case *syntax.MapType:
		x.Key = ex.expr(x.Key)
		x.Value = ex.expr(x.Value)
		return x

	case *syntax.ChanType:
		x.Elem = ex.expr(x.Elem)
		return x

	case *syntax.StructType:
		ex.fields(x.FieldList)
		return x

	case *syntax.InterfaceType:
		ex.fields(x.MethodList)
		return x

	case *syntax.FuncType:
		ex.fields(x.ParamList)
		ex.fields(x.ResultList)
		return x

	case *syntax.EnumType:
		for _, v := range x.VariantList {
			ex.fields(v.ParamList)
		}
		return x

	case *syntax.SelectorExpr:
		x.X = ex.expr(x.X)
		return x

	case *syntax.IndexExpr:
		x.X = ex.expr(x.X)
		x.Index = ex.expr(x.Index)
		return x

	case *syntax.CallExpr:
		if t := ex.typedCall(x); t != nil {
			if t.expr == nil && ex.final {
				return ex.unreached(x)
			}
			if !ex.finishing || t.expr == nil {
				return x
			}
			t.expr = ex.expr(t.expr)
			return t.expr
		}
		if fdecl, ok := ex.macroFor(x); ok {
			node := ex.evalMacroCall(fdecl, x)
			if expr, ok := node.(syntax.Expr); ok {
				ex.depth++
				defer func() { ex.depth-- }()
				return ex.expr(expr)
			}
			ex.failed(syntax.StartPos(x), "macro %s expands to statements, so it can't be used as an expression", fdecl.Name.Value)
			return forgoBad(x)
		}
		for i, a := range x.ArgList {
			x.ArgList[i] = ex.expr(a)
		}
		x.Fun = ex.expr(x.Fun)
		return x

	default:
		return e
	}
}
