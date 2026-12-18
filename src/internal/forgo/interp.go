// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package forgo implements forgo's compile-time execution ("comptime"
// functions) and AST macros over go/ast, for go/types and the tools built
// on it (such as cmd/vet and forgopls). It is a port of
// cmd/compile/internal/forgo, which does the same over
// cmd/compile/internal/syntax for the compiler; keep the two in sync.
// Everything but walking the syntax tree (values, Go's semantics for
// operations on them, the natively evaluated library calls) is shared
// with it in internal/fgoeval.
//
// A function marked with the //fgo:comptime directive is ordinary Go that
// is additionally interpretable by this package, so it can be invoked
// directly inside a const declaration's initializer and its result folded
// into a constant (see go/types' constDecl).
//
// A function marked with the //fgo:macro directive receives the
// *unevaluated* syntax trees of its call-site arguments (as NodeVal) and
// returns a NodeVal-wrapped syntax tree that is spliced into the caller's
// AST in place of the macro call, before type checking runs (see
// ExpandMacros). Inside a macro body, Quote(func(){ ... }) captures the
// enclosed statement/expression as an AST template without evaluating it,
// and Splice(x) marks a point in that template where the AST bound to local
// variable x should be substituted. Macro bodies can use everything
// comptime functions can, and call them: Literal(x) is the value of a
// literal argument, and Splice of a computed value substitutes a literal.
package forgo

import (
	"errors"
	"go/ast"
	"go/constant"
	"go/token"
	"internal/fgoeval"
	"maps"
	"path/filepath"
	"strings"
)

// What the interpreter shares with the compiler's (see internal/fgoeval).
type Value = fgoeval.Value

var fail = fgoeval.Fail

// HasNative reports whether pkg.fn is one of forgo's natively evaluated
// compile-time helpers (see fgoeval.HasNative).
func (in *Interp) HasNative(pkg, fn string) bool { return fgoeval.HasNative(pkg, fn) }

// ToConstant converts a Value EvalExprValue produced into a constant.
func ToConstant(v Value) (constant.Value, bool) { return fgoeval.ToConstant(v) }

// Interp evaluates //fgo:comptime and //fgo:macro function bodies. It
// translates them to fgoeval's trees (see lower.go), which fgoeval.Interp
// evaluates.
type Interp struct {
	// Funcs holds every //fgo:comptime function declared in the package,
	// by name, so comptime and macro bodies can call them.
	// Functions of other packages are there by qualified name (see
	// fgoeval.Library).
	Funcs map[string]*ast.FuncDecl

	// Prepare, if not nil, is called with each comptime function or method
	// before it is first used. Macro expansion uses it to expand the macro
	// calls in its body. It may fail with fgoeval.Fail.
	Prepare func(*ast.FuncDecl)

	// PrepareConst is like Prepare for declarations of the constants that
	// DeclareConsts added.
	PrepareConst func(*ast.ValueSpec)

	// Fset resolves positions to file names, so the "embed"
	// (comptime/embed) helpers can read files relative to the source
	// file containing the expression being evaluated. If nil, paths are
	// relative to the current directory.
	Fset *token.FileSet

	// Import returns the qualified name of pkg.name, or of dot-imported
	// name if pkg is "", as written at pos. It returns "" if pkg is not an
	// imported package, or name not imported. If it is nil, packages go by
	// their usual names.
	Import func(pos token.Pos, pkg, name string) string

	// Const is fgoeval.Interp's.
	Const func(name string, local bool) (constant.Value, fgoeval.Expr, bool)

	// LocalType is fgoeval.Interp's.
	LocalType func(name string) bool

	// TemplatePos is the position for the code that comes from a macro's
	// templates. If invalid, it has the positions of the templates.
	TemplatePos token.Pos

	// Copied, if set, is called for each node that expanding a macro makes.
	// If it is a copy of one of the arguments', that is orig. If the macro
	// made it, template is set, and orig may be nil.
	Copied func(node, orig ast.Node, template bool)

	// MaxNodes limits the size of an expansion, if not 0.
	MaxNodes int

	// Inputs is what comptime code reads files through. If it is nil, that
	// is PackageInputs, or else the interpreter's own.
	Inputs *fgoeval.Inputs
	inputs fgoeval.Inputs

	methods map[methodKey]method
	types   map[string]*ast.TypeSpec
	consts  map[string]*constDecl

	// Hole, if set, is called for each hole of a string literal lit that is
	// not from a macro. X is the expression in it, or what could be parsed of
	// it. Ends has the ends of the identifiers with escapes in them, which are
	// longer than their names.
	Hole func(lit *ast.BasicLit, x ast.Expr, ends map[*ast.Ident]token.Pos)

	// HoleScope returns the names that are declared in the function around
	// the string literal at lit, and a function that gives the macro calls
	// in an expression in a hole of it their qualified names. It may be nil.
	HoleScope func(lit token.Pos) (locals []string, resolve func(ast.Expr))

	// Declare adds a declaration a macro makes to the package.
	Declare func(ast.Decl)

	// Names makes up names for what macros declare. EvalMacro sets it if
	// it is nil.
	Names *fgoeval.Names

	// MacroPkg is the path of the package that the macro EvalMacro runs is
	// from, or "" if that is the package being compiled. Macro returns the
	// name to call that package's macro called name by, or "" if it has no
	// such macro. It may be nil.
	MacroPkg string
	Macro    func(name string) string

	// Types answers the questions of the typed macro being evaluated. It
	// is nil for other macros.
	Types TypeHost

	macro   bool // translating a macro, where Quote and Literal are builtins
	eval    *fgoeval.Interp
	lowered map[ast.Node]any // *fgoeval.Func or *fgoeval.TypeDecl, by declaration
}

type methodKey struct{ typ, name string }

type method struct {
	decl     *ast.FuncDecl
	comptime bool
}

// DeclareFunc adds a function or method of the package. Only a comptime
// one can be evaluated, but every method counts when looking one up.
func (in *Interp) DeclareFunc(fd *ast.FuncDecl, comptime bool) {
	if fd.Recv == nil {
		if comptime {
			if in.Funcs == nil {
				in.Funcs = map[string]*ast.FuncDecl{}
			}
			in.Funcs[fd.Name.Name] = fd
		}
		return
	}
	if in.methods == nil {
		in.methods = map[methodKey]method{}
	}
	in.methods[methodKey{recvTypeName(fd), fd.Name.Name}] = method{fd, comptime}
}

// DeclareType adds a package-level type.
func (in *Interp) DeclareType(d *ast.TypeSpec) {
	if in.types == nil {
		in.types = map[string]*ast.TypeSpec{}
	}
	in.types[d.Name.Name] = d
}

// A constDecl is a declaration of package-level constants.
type constDecl struct {
	decl    *ast.ValueSpec
	init    *ast.ValueSpec // has its type and values: decl, or one before it in its group
	iota    int
	lowered *fgoeval.Const // nil until it is used
}

// DeclareConsts adds the package-level constants that d declares, to be
// evaluated when they are used instead of with Const.
func (in *Interp) DeclareConsts(d *ast.GenDecl) {
	if in.consts == nil {
		in.consts = map[string]*constDecl{}
	}
	var init *ast.ValueSpec
	for i, spec := range d.Specs {
		spec, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		if init == nil || spec.Type != nil || spec.Values != nil {
			init = spec
		}
		c := &constDecl{decl: spec, init: init, iota: i}
		for _, n := range spec.Names {
			in.consts[n.Name] = c
		}
	}
}

// constDecl returns the declaration of the constant called name translated,
// or nil if DeclareConsts did not add one.
func (in *Interp) constDecl(name string) *fgoeval.Const {
	c := in.consts[name]
	if c == nil {
		return nil
	}
	if c.lowered == nil {
		if in.PrepareConst != nil {
			in.PrepareConst(c.init)
		}
		c.lowered = &fgoeval.Const{
			Src:    at(c.decl),
			Type:   in.optExpr(c.init.Type),
			Values: in.exprs(c.init.Values),
			Iota:   c.iota,
		}
		for _, n := range c.decl.Names {
			c.lowered.Names = append(c.lowered.Names, n.Name)
		}
	}
	return c.lowered
}

// DeclareLibrary adds the comptime functions of other packages.
func (in *Interp) DeclareLibrary(lib *Library) {
	if in.Funcs == nil {
		in.Funcs = map[string]*ast.FuncDecl{}
	}
	maps.Copy(in.Funcs, lib.Funcs)
	for _, d := range lib.Types {
		in.DeclareType(d)
	}
	for _, fd := range lib.Methods {
		in.DeclareFunc(fd, IsComptime(fd))
	}
}

// A Library holds the comptime functions that other packages make
// available, with the types they use and those types' methods. Functions
// are by qualified name; the names of types are qualified names too.
type Library struct {
	Funcs   map[string]*ast.FuncDecl
	Types   map[string]*ast.TypeSpec
	Methods []*ast.FuncDecl
}

// HasType reports whether name is a type of the package, or the qualified
// name of one that another package makes available.
func (in *Interp) HasType(name string) bool { return in.types[name] != nil }

// HasMethod reports whether a type of the package has a comptime method
// called name.
func (in *Interp) HasMethod(name string) bool {
	for k, m := range in.methods {
		if k.name == name && m.comptime {
			return true
		}
	}
	return false
}

// interp returns the interpreter that does the work.
func (in *Interp) interp() *fgoeval.Interp {
	if in.eval == nil {
		in.lowered = map[ast.Node]any{}
		in.eval = &fgoeval.Interp{
			Func: func(name string) *fgoeval.Func {
				fd := in.Funcs[name]
				if fd == nil {
					return nil
				}
				return in.fn(fd, true)
			},
			Method: func(typ, name string) *fgoeval.Func {
				m, ok := in.methods[methodKey{typ, name}]
				if !ok {
					return nil
				}
				return in.fn(m.decl, m.comptime)
			},
			Type: func(name string) *fgoeval.TypeDecl {
				d := in.types[name]
				if d == nil {
					return nil
				}
				if t, ok := in.lowered[d]; ok {
					return t.(*fgoeval.TypeDecl)
				}
				t := in.lowerType(d)
				in.lowered[d] = t
				return t
			},
			Import: func(at any, pkg, name string) string {
				if in.Import != nil {
					return in.Import(at.(ast.Node).Pos(), pkg, name)
				}
				return fgoeval.UsualImport(pkg, name)
			},
			ConstDecl: in.constDecl,
			Const:     in.Const,
			LocalType: in.LocalType,
			FileDir: func(at any) string {
				if n, ok := at.(ast.Node); ok {
					return in.fileDir(n.Pos())
				}
				return ""
			},
			Nodes: nodeHost{in},
		}
	}
	in.eval.Inputs = in.fileInputs()
	return in.eval
}

// fn returns fd translated.
func (in *Interp) fn(fd *ast.FuncDecl, comptime bool) *fgoeval.Func {
	if fn, ok := in.lowered[fd]; ok {
		return fn.(*fgoeval.Func)
	}
	if comptime && in.Prepare != nil {
		in.Prepare(fd)
	}
	fn := in.lowerFunc(fd)
	fn.Comptime = comptime
	in.lowered[fd] = fn
	return fn
}

// macroFn returns macro fd translated. The types in its signature are
// placeholders, whatever the package declares by their names.
func (in *Interp) macroFn(fd *ast.FuncDecl) *fgoeval.Func {
	if fn, ok := in.lowered[fd]; ok {
		return fn.(*fgoeval.Func)
	}
	in.macro = true
	fn := in.lowerFunc(fd)
	in.macro = false
	for _, list := range [][]fgoeval.Param{fn.Type.Params, fn.Type.Results} {
		for i := range list {
			list[i].Type = &fgoeval.Name{Name: "?"}
		}
	}
	in.lowered[fd] = fn
	return fn
}

// EvalExprValue evaluates a self-contained expression (literals,
// operators, composite literals, and calls to //fgo:comptime functions and
// methods or forgo's native compile-time helpers, optionally followed by
// field selection or indexing), returning whatever Value it produces: a
// scalar (constant.Value), or a struct, slice or map value. It folds a
// const declaration's initializer.
func (in *Interp) EvalExprValue(e ast.Expr) (Value, error) {
	return in.interp().Eval(in.expr(e))
}

// ErrorNode returns the node err, returned by EvalExprValue, is about, or
// e if it is not known.
func ErrorNode(err error, e ast.Expr) ast.Node {
	var pe *fgoeval.PosError
	if errors.As(err, &pe) {
		if n, ok := pe.Node.(ast.Node); ok {
			return n
		}
	}
	return e
}

// IsComptime reports whether fd is a function declaration carrying the
// //fgo:comptime directive.
func IsComptime(fd *ast.FuncDecl) bool { return hasDirective(fd, "//fgo:comptime") }

// IsMacro reports whether fd is a function declaration carrying the
// //fgo:macro directive.
func IsMacro(fd *ast.FuncDecl) bool { return hasDirective(fd, "//fgo:macro") || IsTypedMacro(fd) }

// IsTypedMacro reports whether fd is a function declaration carrying the
// //fgo:macro typed directive.
func IsTypedMacro(fd *ast.FuncDecl) bool { return hasDirective(fd, "//fgo:macro typed") }

func hasDirective(fd *ast.FuncDecl, directive string) bool {
	if fd.Doc == nil {
		return false
	}
	for _, c := range fd.Doc.List {
		if strings.TrimRight(c.Text, " \t\r") == directive {
			return true
		}
	}
	return false
}

// PackageInputs, if not nil, is shared by all interpreters, for a program
// that checks a single package and needs to know what comptime evaluation
// read, as cmd/vet does.
var PackageInputs *fgoeval.Inputs

// ConfigInputs returns where conf, a *types.Config, has the Inputs that all
// interpreters use for the package checked with it or a copy of it, for a
// program that checks several packages at a time, as forgopls does. Go/types
// sets it.
var ConfigInputs func(conf any) **fgoeval.Inputs

func (in *Interp) fileInputs() *fgoeval.Inputs {
	if in.Inputs != nil {
		return in.Inputs
	}
	if PackageInputs != nil {
		return PackageInputs
	}
	return &in.inputs
}

// fileDir returns the directory of the file containing pos.
func (in *Interp) fileDir(pos token.Pos) string {
	if in.Fset == nil {
		return ""
	}
	return filepath.Dir(in.Fset.Position(pos).Filename)
}

// recvTypeName returns the name of the type fd is a method of.
func recvTypeName(fd *ast.FuncDecl) string {
	if len(fd.Recv.List) == 0 {
		return ""
	}
	t := ast.Unparen(fd.Recv.List[0].Type)
	if p, ok := t.(*ast.StarExpr); ok {
		t = ast.Unparen(p.X)
	}
	switch ix := t.(type) {
	case *ast.IndexExpr:
		t = ix.X
	case *ast.IndexListExpr:
		t = ix.X
	}
	if n, ok := t.(*ast.Ident); ok {
		return n.Name
	}
	return ""
}
