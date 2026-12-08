// Copyright 2026 The Fore Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package forgo implements compile-time execution ("comptime" functions) and
// AST macros for the forgo language, a fork of Go.
//
// A function marked with the //fgo:comptime pragma is ordinary Go that is
// additionally interpretable by this package, so it can be invoked directly
// inside a const declaration's initializer and its result folded into a
// constant at compile time (see cmd/compile/internal/types2's constDecl).
//
// A function marked with the //fgo:macro pragma receives the *unevaluated*
// syntax trees of its call-site arguments (as NodeVal) and returns a
// NodeVal-wrapped syntax tree that is spliced into the caller's AST in place
// of the macro call, before type checking runs (see
// cmd/compile/internal/noder's macro expansion pass). Inside a macro body,
// Quote(func(){ ... }) captures the enclosed statement/expression as an AST
// template without evaluating it, and Splice(x) marks a point in that
// template where the AST bound to local variable x should be substituted.
// Macro bodies can use everything comptime functions can, and call them:
// Literal(x) is the value of a literal argument, and Splice of a computed
// value substitutes a literal.
package forgo

import (
	"cmd/compile/internal/syntax"
	"errors"
	"go/constant"
	"internal/fgoeval"
	"maps"
	"path/filepath"
)

// What the interpreter shares with go/types' (see internal/fgoeval).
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
	Funcs map[string]*syntax.FuncDecl

	// Prepare, if not nil, is called with each comptime function or method
	// before it is first used. Macro expansion uses it to expand the macro
	// calls in its body. It may fail with fgoeval.Fail.
	Prepare func(*syntax.FuncDecl)

	// PrepareConst is like Prepare for declarations of the constants that
	// DeclareConsts added.
	PrepareConst func(*syntax.ConstDecl)

	// TemplatePos, if set, returns the position for the copy of a node of a
	// macro's template at pos.
	TemplatePos func(pos syntax.Pos) syntax.Pos

	// Import returns the qualified name of pkg.name, or of dot-imported
	// name if pkg is "", as written at pos. It returns "" if pkg is not an
	// imported package, or name not imported. If it is nil, packages go by
	// their usual names.
	Import func(pos syntax.Pos, pkg, name string) string

	// Const is fgoeval.Interp's.
	Const func(name string, local bool) (constant.Value, fgoeval.Expr, bool)

	// LocalType is fgoeval.Interp's.
	LocalType func(name string) bool

	methods map[methodKey]method
	types   map[string]*syntax.TypeDecl
	consts  map[string]*constDecl

	// ResolveHole, if not nil, gives the macro calls in x, an expression in
	// a hole of the string literal at lit, their qualified names.
	ResolveHole func(lit syntax.Pos, x syntax.Expr)

	// Declare adds a declaration a macro makes to the package.
	Declare func(syntax.Decl)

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
	lowered map[syntax.Node]any // *fgoeval.Func or *fgoeval.TypeDecl, by declaration
}

type methodKey struct{ typ, name string }

type method struct {
	decl     *syntax.FuncDecl
	comptime bool
}

// DeclareFunc adds a function or method of the package. Only a comptime
// one can be evaluated, but every method counts when looking one up.
func (in *Interp) DeclareFunc(fd *syntax.FuncDecl, comptime bool) {
	if fd.Recv == nil {
		if comptime {
			if in.Funcs == nil {
				in.Funcs = map[string]*syntax.FuncDecl{}
			}
			in.Funcs[fd.Name.Value] = fd
		}
		return
	}
	if in.methods == nil {
		in.methods = map[methodKey]method{}
	}
	in.methods[methodKey{recvTypeName(fd), fd.Name.Value}] = method{fd, comptime}
}

// DeclareType adds a package-level type.
func (in *Interp) DeclareType(d *syntax.TypeDecl) {
	if in.types == nil {
		in.types = map[string]*syntax.TypeDecl{}
	}
	in.types[d.Name.Value] = d
}

// A constDecl is a declaration of package-level constants.
type constDecl struct {
	decl    *syntax.ConstDecl
	init    *syntax.ConstDecl // has its type and values: decl, or one before it in its group
	iota    int
	lowered *fgoeval.Const // nil until it is used
}

// DeclareConsts adds the package-level constants in decls, the declarations
// of a file, to be evaluated when they are used instead of with Const.
func (in *Interp) DeclareConsts(decls []syntax.Decl) {
	if in.consts == nil {
		in.consts = map[string]*constDecl{}
	}
	var last *constDecl
	for _, d := range decls {
		d, ok := d.(*syntax.ConstDecl)
		if !ok {
			last = nil
			continue
		}
		c := &constDecl{decl: d, init: d}
		if last != nil && d.Group != nil && d.Group == last.decl.Group {
			c.iota = last.iota + 1
			if d.Type == nil && d.Values == nil {
				c.init = last.init
			}
		}
		last = c
		for _, n := range d.NameList {
			in.consts[n.Value] = c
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
			Names:  names(c.decl.NameList),
			Type:   in.optExpr(c.init.Type),
			Values: in.exprs(c.init.Values),
			Iota:   c.iota,
		}
	}
	return c.lowered
}

// DeclareLibrary adds the comptime functions of other packages.
func (in *Interp) DeclareLibrary(lib *Library) {
	if in.Funcs == nil {
		in.Funcs = map[string]*syntax.FuncDecl{}
	}
	maps.Copy(in.Funcs, lib.Funcs)
	for _, d := range lib.Types {
		in.DeclareType(d)
	}
	for _, fd := range lib.Methods {
		in.DeclareFunc(fd, isComptime(fd))
	}
}

// A Library holds the comptime functions that other packages make
// available, with the types they use and those types' methods. Functions
// are by qualified name; the names of types are qualified names too.
type Library struct {
	Funcs   map[string]*syntax.FuncDecl
	Types   map[string]*syntax.TypeDecl
	Methods []*syntax.FuncDecl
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
		in.lowered = map[syntax.Node]any{}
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
					return in.Import(at.(syntax.Node).Pos(), pkg, name)
				}
				return fgoeval.UsualImport(pkg, name)
			},
			ConstDecl: in.constDecl,
			Const:     in.Const,
			LocalType: in.LocalType,
			Inputs:    &Inputs,
			FileDir: func(at any) string {
				if n, ok := at.(syntax.Node); ok {
					return fileDir(n.Pos())
				}
				return ""
			},
			Nodes: nodeHost{in},
		}
	}
	return in.eval
}

// fn returns fd translated.
func (in *Interp) fn(fd *syntax.FuncDecl, comptime bool) *fgoeval.Func {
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
func (in *Interp) macroFn(fd *syntax.FuncDecl) *fgoeval.Func {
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
func (in *Interp) EvalExprValue(e syntax.Expr) (Value, error) {
	return in.interp().Eval(in.expr(e))
}

// ErrorNode returns the node err, returned by EvalExprValue, is about, or
// e if it is not known.
func ErrorNode(err error, e syntax.Expr) syntax.Node {
	var pe *fgoeval.PosError
	if errors.As(err, &pe) {
		if n, ok := pe.Node.(syntax.Node); ok {
			return n
		}
	}
	return e
}

// Inputs is what comptime evaluation in the package being compiled has read
// from the file system. The compiler compiles one package per process, so
// its interpreters share it.
var Inputs fgoeval.Inputs

// fileDir returns the directory of the file containing pos.
func fileDir(pos syntax.Pos) string {
	if base := pos.Base(); base != nil && base.Filename() != "" {
		return filepath.Dir(base.Filename())
	}
	return ""
}

func isComptime(fd *syntax.FuncDecl) bool {
	fp, ok := fd.Pragma.(syntax.ForgoPragma)
	return ok && fp.ForgoComptime()
}

// Imported holds what imported packages make available. The noder sets it
// before type checking.
var Imported = Library{
	Funcs: map[string]*syntax.FuncDecl{},
	Types: map[string]*syntax.TypeDecl{},
}

// Add adds declaration d of the package with the given path, in which names
// are qualified already.
func (lib *Library) Add(path string, d syntax.Decl) {
	switch d := d.(type) {
	case *syntax.TypeDecl:
		d.Name.Value = fgoeval.Qualified(path, d.Name.Value)
		lib.Types[d.Name.Value] = d
	case *syntax.FuncDecl:
		if d.Recv != nil {
			lib.Methods = append(lib.Methods, d)
		} else {
			lib.Funcs[fgoeval.Qualified(path, d.Name.Value)] = d
		}
	}
}

// recvTypeName returns the name of the type fd is a method of.
func recvTypeName(fd *syntax.FuncDecl) string {
	t := syntax.Unparen(fd.Recv.Type)
	if op, ok := t.(*syntax.Operation); ok && op.Op == syntax.Mul && op.Y == nil {
		t = syntax.Unparen(op.X)
	}
	if ix, ok := t.(*syntax.IndexExpr); ok {
		t = ix.X
	}
	if n, ok := t.(*syntax.Name); ok {
		return n.Value
	}
	return ""
}
