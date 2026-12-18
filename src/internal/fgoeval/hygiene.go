// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import "strconv"

// Names makes up the names of what macros declare in one package, and has
// what else is shared by the package's macro calls.
type Names struct {
	used map[string]bool
	last map[string]int

	nested map[any]*Origin // of string literals in holes of others, by position
}

// Use records that the package has an identifier called name.
func (ns *Names) Use(name string) {
	if ns.used == nil {
		ns.used = map[string]bool{}
	}
	ns.used[name] = true
}

// fresh returns an identifier like name that is nowhere in the package. It
// only depends on what was asked for before, so that builds are
// reproducible. It is not exported, so that dot imports never see it.
func (ns *Names) fresh(name string) string {
	if ns.last == nil {
		ns.last = map[string]int{}
	}
	for {
		ns.last[name]++
		if s := "_" + name + "_" + strconv.Itoa(ns.last[name]); !ns.used[s] {
			ns.Use(s)
			return s
		}
	}
}

// An Expansion is the expansion of one macro call.
type Expansion struct {
	Names *Names
	Types TypeHost // nil unless the macro is a typed one

	// Pkg is the path of the macro's package, or "" if the macro is called
	// in its own package. Macro returns the name to call the macro called
	// name in the macro's package by, or "" if it has none. It may be nil.
	Pkg   string
	Macro func(name string) string

	// MaxNodes is MaxMacroNodes if it is 0.
	MaxNodes int

	decls []*Syntax // from ast.Declare
	diags Diags     // from Node.Error and the like
}

// Finish returns the syntax the macro call expands to, given the macro's
// result, and the package-level declarations it adds. No nodes are shared.
//
// What the macro declares gets new names. An identifier the macro
// introduced (a Fresh one) refers to the macro's declaration in scope, if
// any, whichever template or function it is from, and otherwise to what the
// name means where the macro is called, or, in a template of another package,
// in that package. All other identifiers are the caller's and keep their
// names.
func (e *Expansion) Finish(result *Syntax) (*Syntax, []*Syntax) {
	nodes := e.MaxNodes
	if nodes == 0 {
		nodes = MaxMacroNodes
	}
	result = copySyntax(result, &nodes)
	var decls []*Syntax
	for _, d := range e.decls {
		decls = append(decls, copySyntax(d, &nodes))
	}

	r := &renamer{e: e, names: e.Names, scope: &hygieneScope{}}
	for _, group := range decls {
		for _, d := range declsIn(group) {
			switch d.Kind {
			case KindTypeDecl:
				r.declareType(d)
			case KindVarDecl, KindConstDecl:
				r.declareList(d.Kids[0])
			case KindFuncDecl:
				// Methods belong to their type, and init functions
				// are not referred to.
				if d.Kids[0] == nil && d.Kids[1].Text != "init" {
					r.declare(d.Kids[1])
				}
			}
		}
	}
	for _, group := range decls {
		for _, d := range declsIn(group) {
			r.decl(d)
		}
	}
	r.function(func() {
		r.findLabels(result)
		if result != nil && result.Kind == KindBlock {
			// The statements become part of the block around the call.
			r.list(result.Kids)
		} else {
			r.node(result)
		}
	})
	return result, decls
}

// copySyntax returns a deep copy of n, in which no node is shared. It fails if
// that takes more than nodes, which it subtracts them from.
func copySyntax(n *Syntax, nodes *int) *Syntax {
	if n == nil {
		return nil
	}
	if *nodes--; *nodes < 0 {
		panic(Error{Err: ErrMacroSize})
	}
	c := *n
	c.Kids = make([]*Syntax, len(n.Kids))
	for i, k := range n.Kids {
		c.Kids[i] = copySyntax(k, nodes)
	}
	return &c
}

// declsIn returns the declarations in d, a declaration or a group of them.
func declsIn(d *Syntax) []*Syntax {
	if d.Kind == KindDeclStmt {
		return d.Kids
	}
	return []*Syntax{d}
}

// A hygieneScope has the new names of what a macro declares in a block.
type hygieneScope struct {
	parent *hygieneScope
	names  map[string]*hygieneName
}

type hygieneName struct {
	name string
	typ  *Syntax // of a type declaration
}

// lookup returns the macro's declaration that its identifier called name
// refers to, or nil.
func (r *renamer) lookup(name string) *hygieneName {
	// Names in another package's templates are qualified already if the
	// template itself does not declare them (see Library).
	if path, n, ok := SplitQualified(name); ok {
		if path != "" && path != r.e.Pkg {
			return nil
		}
		name = n
	}
	for s := r.scope; s != nil; s = s.parent {
		if n := s.names[name]; n != nil {
			return n
		}
	}
	return nil
}

// A renamer renames what a macro declares, following Go's scoping rules.
type renamer struct {
	e      *Expansion
	names  *Names
	scope  *hygieneScope
	labels map[string]string // in the function
}

func (r *renamer) inScope(f func()) {
	r.scope = &hygieneScope{parent: r.scope}
	f()
	r.scope = r.scope.parent
}

// function calls f to rename what is in a function, which has its own
// labels.
func (r *renamer) function(f func()) {
	labels := r.labels
	r.labels = map[string]string{}
	f()
	r.labels = labels
}

// findLabels declares the labels in n, which is in the current function.
func (r *renamer) findLabels(n *Syntax) {
	if n == nil || n.Kind == KindFuncLit {
		return
	}
	if n.Kind == KindLabeled && n.Kids[0].Fresh {
		if l := n.Kids[0]; r.labels[l.Text] == "" {
			r.labels[l.Text] = r.names.fresh(l.Text)
		}
	}
	for _, k := range n.Kids {
		r.findLabels(k)
	}
}

func (r *renamer) label(n *Syntax) {
	if n != nil && n.Fresh {
		if l := r.labels[n.Text]; l != "" {
			n.Text, n.Fresh = l, false
		}
	}
}

// declare declares identifier id in the current scope.
func (r *renamer) declare(id *Syntax) *hygieneName {
	if id == nil || id.Kind != KindIdent {
		return nil
	}
	if !id.Fresh {
		r.names.Use(id.Text)
		return nil
	}
	if id.Text == "_" {
		return nil
	}
	n := r.scope.names[id.Text]
	if n == nil {
		n = &hygieneName{name: r.names.fresh(id.Text)}
		if r.scope.names == nil {
			r.scope.names = map[string]*hygieneName{}
		}
		r.scope.names[id.Text] = n
	}
	// else it is redeclared: by :=, or it is an error, which stays one
	id.Text, id.Fresh = n.name, false
	return n
}

func (r *renamer) declareList(l *Syntax) {
	if l != nil {
		for _, id := range l.Kids {
			r.declare(id)
		}
	}
}

func (r *renamer) declareType(d *Syntax) {
	if n := r.declare(d.Kids[0]); n != nil {
		n.typ = d.Kids[2]
	}
}

func (r *renamer) list(list []*Syntax) {
	for _, n := range list {
		r.node(n)
	}
}

// body renames what is in function body b, which shares its scope with the
// parameters.
func (r *renamer) body(b *Syntax) {
	if b == nil {
		return
	}
	r.function(func() {
		r.findLabels(b)
		r.list(b.Kids)
	})
}

// signature renames what is in function type t and declares its parameters
// and results.
func (r *renamer) signature(t *Syntax) {
	for _, l := range t.Kids {
		r.fieldTypes(l)
	}
	for _, l := range t.Kids {
		r.declareFields(l)
	}
}

func (r *renamer) fieldTypes(l *Syntax) {
	if l != nil {
		for _, f := range l.Kids {
			r.list(f.Kids[1:])
		}
	}
}

func (r *renamer) declareFields(l *Syntax) {
	if l != nil {
		for _, f := range l.Kids {
			r.declare(f.Kids[0])
		}
	}
}

// decl renames what is in d, whose own name is declared already if it is a
// type or function.
func (r *renamer) decl(d *Syntax) {
	switch d.Kind {
	case KindConstDecl, KindVarDecl:
		r.node(d.Kids[1])
		r.node(d.Kids[2])
	case KindTypeDecl:
		r.inScope(func() {
			r.declareFields(d.Kids[1])
			r.fieldTypes(d.Kids[1])
			r.node(d.Kids[2])
		})
	case KindFuncDecl:
		r.inScope(func() {
			if recv := d.Kids[0]; recv != nil {
				t := recv.Kids[1]
				for t.Kind == KindParen || t.Kind == KindUnary {
					t = t.Kids[0]
				}
				if t.Kind == KindIndex {
					// The receiver's type arguments declare its type parameters.
					r.node(t.Kids[0])
					for _, p := range t.Kids[1:] {
						r.declare(p)
					}
				} else {
					r.node(t)
				}
				r.declare(recv.Kids[0])
			}
			r.declareFields(d.Kids[2])
			r.fieldTypes(d.Kids[2])
			r.signature(d.Kids[3])
			r.body(d.Kids[4])
		})
	}
}

func (r *renamer) node(n *Syntax) {
	if n == nil {
		return
	}
	switch n.Kind {
	case KindIdent:
		if n.Fresh {
			if d := r.lookup(n.Text); d != nil {
				n.Text = d.name
			} else if r.e.Pkg != "" && IsPredeclared(n.Text) {
				n.Text = Qualified("", n.Text) // from ast.Ident
			}
			n.Fresh = false
		} else {
			r.names.Use(n.Text)
		}

	case KindSelector:
		r.node(n.Kids[0])

	case KindCall:
		if f := n.Kids[0]; f.Kind == KindIdent && f.Fresh && r.e.Macro != nil && r.lookup(f.Text) == nil {
			if name := r.e.Macro(f.Text); name != "" {
				f.Text, f.Fresh = name, false
			}
		}
		r.list(n.Kids)

	case KindComposite:
		r.node(n.Kids[0])
		r.elements(n, n.Kids[0])

	case KindFuncLit:
		r.inScope(func() {
			r.signature(n.Kids[0])
			r.body(n.Kids[1])
		})

	case KindFuncType:
		r.inScope(func() { r.signature(n) })

	case KindStructType, KindInterfaceType:
		r.fieldTypes(n)

	case KindEnumType:
		for _, v := range n.Kids {
			r.fieldTypes(v.Kids[1])
		}

	case KindBlock:
		r.inScope(func() { r.list(n.Kids) })

	case KindAssign:
		r.node(n.Kids[1])
		if n.Text == ":=" {
			r.declareList(n.Kids[0])
		} else {
			r.node(n.Kids[0])
		}

	case KindBranch:
		r.label(n.Kids[0])

	case KindLabeled:
		r.label(n.Kids[0])
		r.node(n.Kids[1])

	case KindIf, KindFor, KindSwitch:
		r.inScope(func() { r.list(n.Kids) })

	case KindPostfixIf:
		r.node(n.Kids[1])
		r.inScope(func() { r.node(n.Kids[0]) })

	case KindRange:
		r.node(n.Kids[2])
		r.inScope(func() {
			if n.Text == ":=" {
				r.declare(n.Kids[0])
				r.declare(n.Kids[1])
			} else {
				r.node(n.Kids[0])
				r.node(n.Kids[1])
			}
			r.node(n.Kids[3])
		})

	case KindTypeSwitch:
		r.inScope(func() {
			r.node(n.Kids[0])
			r.node(n.Kids[2])
			// The variable is only in scope in the clauses' bodies,
			// but their types don't refer to variables.
			r.inScope(func() {
				r.declare(n.Kids[1])
				r.list(n.Kids[3:])
			})
		})

	case KindCase:
		r.node(n.Kids[0])
		r.inScope(func() { r.list(n.Kids[1:]) })

	case KindComm:
		r.inScope(func() { r.list(n.Kids) })

	case KindWith:
		r.node(n.Kids[1])
		r.inScope(func() {
			r.declare(n.Kids[0])
			r.node(n.Kids[2])
		})

	case KindDeclStmt:
		for _, d := range n.Kids {
			if d.Kind == KindTypeDecl {
				r.declareType(d)
				r.decl(d)
			} else {
				r.decl(d)
				r.declareList(d.Kids[0])
			}
		}

	default:
		r.list(n.Kids)
	}
}

// elements renames what is in the elements of composite literal lit of type
// t. A key that is an identifier is a field's name in a struct, and an
// expression otherwise. The types of other packages and of the caller are
// not known here, and are taken to be structs.
func (r *renamer) elements(lit, t *Syntax) {
	var key, elem *Syntax
	isStruct := true
	for range 100 { // types can be recursive
		if t == nil {
			break
		}
		if t.Kind == KindIdent {
			var typ *Syntax
			for s := r.scope; s != nil && typ == nil; s = s.parent {
				for _, n := range s.names {
					if n.name == t.Text {
						typ = n.typ
					}
				}
			}
			t = typ
			continue
		}
		if t.Kind == KindParen || t.Kind == KindUnary && t.Text == "*" || t.Kind == KindIndex {
			t = t.Kids[0]
			continue
		}
		switch t.Kind {
		case KindArrayType, KindMapType:
			key, elem, isStruct = t.Kids[0], t.Kids[1], false
			if t.Kind == KindArrayType {
				key = nil
			}
		case KindSliceType:
			elem, isStruct = t.Kids[0], false
		}
		break
	}
	value := func(v, t *Syntax) {
		if v != nil && v.Kind == KindComposite && v.Kids[0] == nil {
			r.elements(v, t) // the type is left out
		} else {
			r.node(v)
		}
	}
	for _, e := range lit.Kids[1:] {
		if e == nil || e.Kind != KindKeyValue {
			value(e, elem)
			continue
		}
		if k := e.Kids[0]; !isStruct || k.Kind != KindIdent {
			value(k, key)
		}
		value(e.Kids[1], elem)
	}
}
