// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"encoding/base64"
	"go/constant"
	"go/token"
	"strconv"
)

// Interp evaluates //fgo:comptime and //fgo:macro functions. Its fields
// look up the package's declarations, and those of other packages by
// qualified name (see Library).
type Interp struct {
	Func   func(name string) *Func      // the function called name, or nil
	Method func(typ, name string) *Func // the method of package-level type typ, or nil
	Type   func(name string) *TypeDecl  // the package-level type, or nil

	// Import returns the qualified name of pkg.name, or of dot-imported
	// name if pkg is "", as written at node at of the host's tree. It
	// returns "" if pkg is not an imported package, or name not imported.
	Import func(at any, pkg, name string) string

	// ConstDecl returns the declaration of the package-level constant
	// called name, which is evaluated when it is first used, or nil.
	// Macro expansion uses it, since it runs before the type checker
	// evaluates constants. It may be nil.
	ConstDecl func(name string) *Const

	// Const returns the value and type (nil if untyped) of the constant
	// called name. If local is set name is part of the expression being
	// folded, which may be in a function that declares constants;
	// otherwise it is in a comptime function, and declared outside of it.
	// It may be nil.
	Const func(name string, local bool) (constant.Value, Expr, bool)

	// LocalType reports whether name, part of the expression being folded,
	// is a type declared in the function the expression is in, which Type
	// doesn't know. It may be nil.
	LocalType func(name string) bool

	// Inputs is how the native calls read files.
	Inputs *Inputs

	// FileDir returns the directory of the file containing node at of the
	// host's tree.
	FileDir func(at any) string

	// Expansion is the expansion of the macro call being evaluated, or nil,
	// and Nodes knows where its syntax is.
	Expansion *Expansion
	Nodes     NodeHost

	evaluating bool   // in Eval or Call
	dir        string // directory of the file it reads files for

	instances map[*TypeDecl][]*Type
	funcs     map[*Func]*FuncVal
	consts    map[string]operand
	pending   map[string]bool // constants being evaluated
	at        any             // what is being evaluated, for errors
	depth     int             // of calls
}

const (
	maxElems = 1 << 24 // in an array, or made in a slice
	maxDepth = 10000   // of calls
)

// Values besides those fgoeval.go describes. A variable is a *Value, so
// that pointers to it and closures using it share it. Structs and arrays
// are Go pointers, so that pointers to their fields and elements work:
// reading one gives the variable's own, and everything that keeps a value
// copies it (see copyValue).
type (
	// Nil is a nil pointer, map, function or interface, or untyped nil.
	Nil struct{}

	// Unset is a value that is not known, such as a struct field missing
	// from JSON or the zero value of another package's type. Using it is
	// an error.
	Unset struct{}

	Pointer struct{ To *Value }

	StructVal struct {
		typ    *Type // its struct type
		Fields []Value
	}

	FixedVal struct{ Elems []Value } // an array

	MapVal struct {
		Keys  []string // in insertion order
		Elems map[string]*Value
	}

	// Iface is a non-nil interface value.
	Iface struct {
		typ *Type
		V   Value
	}

	FuncVal struct {
		name    string
		decl    *Func // nil for a method, an instance or a literal
		fn      *FuncType
		tparams []Param // type parameters without arguments yet
		body    *Block
		env     *scope
		sig     *Type // see funcSig

		// For a method value, its receiver.
		recv     string
		recvVal  Value
		recvType *Type
	}
)

// An operand is a value and its type, nil for an untyped constant or nil,
// or for a composite of unknown type.
type operand struct {
	v    Value
	t    *Type
	rune bool // an untyped rune constant
}

type entry struct {
	name string
	cell *Value // nil for a type
	typ  *Type  // nil for an untyped constant
	rune bool   // an untyped rune constant
}

// A scope holds the variables and types of a block.
type scope struct {
	parent *scope
	list   []entry
	frame  *frame
	fold   bool           // belongs to an expression being folded, not to a function
	iota   constant.Value // in a constant declaration
}

// A frame is a running call.
type frame struct {
	results []*Type
	named   []*Value // named results
	ret     []operand
	label   string // of the break or continue being executed
}

func newScope(parent *scope) *scope {
	sc := &scope{parent: parent}
	if parent != nil {
		sc.frame, sc.fold, sc.iota = parent.frame, parent.fold, parent.iota
	}
	return sc
}

func (s *scope) lookup(name string) *entry {
	for ; s != nil; s = s.parent {
		if e := s.local(name); e != nil {
			return e
		}
	}
	return nil
}

func (s *scope) local(name string) *entry {
	for i := range s.list {
		if s.list[i].name == name {
			return &s.list[i]
		}
	}
	return nil
}

// define declares variable name, returning it.
func (s *scope) define(name string, v Value, t *Type) *Value {
	cell := new(Value)
	*cell = v
	s.add(entry{name: name, cell: cell, typ: t})
	return cell
}

func (s *scope) defineType(name string, t *Type) { s.add(entry{name: name, typ: t}) }

func (s *scope) add(e entry) {
	if e.name == "_" || e.name == "" {
		return
	}
	if old := s.local(e.name); old != nil {
		*old = e
		return
	}
	s.list = append(s.list, e)
}

// PosError is an error evaluating Node, a node of the host's tree.
type PosError struct {
	Node any
	Err  error
}

func (e *PosError) Error() string { return e.Err.Error() }
func (e *PosError) Unwrap() error { return e.Err }

// fail reports an error at x.
func (in *Interp) fail(x Expr, format string, args ...any) {
	in.at = x.src()
	Fail("forgo: "+format, args...)
}

// catch turns a failure into an error.
func (in *Interp) catch(err *error) {
	if r := recover(); r != nil {
		e, ok := r.(Error)
		if !ok {
			panic(r)
		}
		*err = &PosError{in.at, e.Err}
	}
}

// Eval evaluates e, an expression outside any function, to a constant, an
// ObjectVal or an ArrayVal (see Plain).
func (in *Interp) Eval(e Expr) (v Value, err error) {
	// Evaluating a constant that e refers to can get here again.
	defer func(at any, depth int) { in.at, in.depth = at, depth }(in.at, in.depth)
	defer in.catch(&err)
	in.depth = 0
	if !in.evaluating {
		in.evaluating, in.dir = true, in.FileDir(e.src())
		defer func() { in.evaluating = false }()
	}
	sc := newScope(nil)
	sc.fold = true
	x := in.eval(sc, e, nil)
	in.at = e.src()
	return Plain(x.v), nil
}

// dirFor returns the directory relative paths are relative to in a call at
// node at if Inputs.Dir is not set: that of the file containing the
// expression being evaluated, not of the function it calls.
func (in *Interp) dirFor(at any) string {
	if in.evaluating {
		return in.dir
	}
	return in.FileDir(at)
}

// Call calls fn with args, which the interpreter does not look into
// (a macro's arguments), returning its result. It reads files for the file
// containing node at of the host's tree.
func (in *Interp) Call(fn *Func, at any, args []Value) (v Value, err error) {
	// Looking up a function that a macro calls can expand other macros.
	defer func(at any, depth int) { in.at, in.depth = at, depth }(in.at, in.depth)
	defer in.catch(&err)
	in.depth = 0
	if !in.evaluating {
		in.evaluating, in.dir = true, in.FileDir(at)
		defer func() { in.evaluating = false }()
	}
	in.at = fn.src()
	ops := make([]operand, len(args))
	for i, a := range args {
		ops[i] = operand{v: a}
	}
	n := len(fn.Type.Params)
	if fn.Type.Variadic && len(args) >= n-1 {
		rest := operand{v: ArrayVal{Elems: append([]Value(nil), args[n-1:]...)}, t: &Type{kind: sliceType, elem: typeNode}}
		ops = append(ops[:n-1], rest)
	}
	if len(ops) != n {
		Fail("forgo: %s takes %d arguments, not %d", fn.Name, n, len(args))
	}
	res := in.call(fn, in.declared(fn), ops)
	if len(res) != 1 {
		Fail("forgo: %s must return one value", fn.Name)
	}
	return concrete(res[0].v), nil
}

// Plain returns v as the constants, ObjectVals and ArrayVals that the
// native calls and ToConstant work on. It fails if v holds something that
// has no such form, such as a pointer.
func Plain(v Value) Value {
	switch v := v.(type) {
	case ArrayVal:
		if v.Elems == nil {
			return v
		}
		return plainArray(v.Elems)
	case *FixedVal:
		return plainArray(v.Elems)
	case ObjectVal:
		return v // already plain: it comes from a native call
	case *StructVal:
		obj := ObjectVal{Fields: map[string]Value{}}
		for i, f := range v.typ.fields {
			switch v.Fields[i].(type) {
			case Unset, Nil:
				continue // zero
			}
			obj.Keys = append(obj.Keys, f.name)
			obj.Fields[f.name] = Plain(v.Fields[i])
		}
		return obj
	case *MapVal:
		obj := ObjectVal{Keys: append([]string(nil), v.Keys...), Fields: map[string]Value{}}
		for k, e := range v.Elems {
			obj.Fields[k] = Plain(*e)
		}
		return obj
	case Iface:
		return Plain(v.V)
	case Nil:
		Fail("forgo: nil cannot be part of a constant")
	case Unset:
		Fail("forgo: value is not known in comptime evaluation")
	case Pointer:
		Fail("forgo: a pointer cannot be part of a constant")
	case *FuncVal:
		Fail("forgo: a function cannot be part of a constant")
	}
	return v
}

func plainArray(elems []Value) Value {
	a := ArrayVal{Elems: make([]Value, len(elems))}
	for i, e := range elems {
		a.Elems[i] = Plain(e)
	}
	return a
}

// copyValue returns a copy of v that shares no variables with it (other
// than through pointers, slices and maps, as in Go).
func copyValue(v Value) Value {
	switch v := v.(type) {
	case *StructVal:
		return &StructVal{v.typ, copyValues(v.Fields)}
	case *FixedVal:
		return &FixedVal{copyValues(v.Elems)}
	}
	return v
}

func copyValues(list []Value) []Value {
	c := make([]Value, len(list))
	for i, v := range list {
		c[i] = copyValue(v)
	}
	return c
}

// store sets *cell to v, a value nothing else holds. It sets the fields of
// a struct and the elements of an array in place, for pointers to them.
func store(cell *Value, v Value) {
	switch v := v.(type) {
	case *StructVal:
		if old, ok := (*cell).(*StructVal); ok && len(old.Fields) == len(v.Fields) {
			old.typ = v.typ
			for i := range v.Fields {
				store(&old.Fields[i], v.Fields[i])
			}
			return
		}
	case *FixedVal:
		if old, ok := (*cell).(*FixedVal); ok && len(old.Elems) == len(v.Elems) {
			for i := range v.Elems {
				store(&old.Elems[i], v.Elems[i])
			}
			return
		}
	}
	*cell = v
}

func isNil(v Value) bool {
	switch v := v.(type) {
	case Nil:
		return true
	case ArrayVal:
		return v.Elems == nil
	}
	return false
}

// defaultType is the type x has in a declaration without one.
func defaultType(x operand) *Type {
	if x.t != nil {
		return x.t
	}
	if x.rune {
		return typeRune
	}
	return universe[ValueType(x.v)]
}

// assignable returns a copy of x as a value of type t, to be kept in a
// variable.
func (in *Interp) assignable(x operand, t *Type) Value {
	if _, ok := x.v.(Unset); ok && x.t == nil {
		return in.zero(t)
	}
	u := in.underlying(t)
	if u == nil {
		return copyValue(x.v)
	}
	if u.kind == interfaceType {
		if isNil(x.v) && x.t == nil || in.kindOf(x.t) == interfaceType {
			return x.v
		}
		return Iface{defaultType(x), copyValue(x.v)}
	}
	switch v := x.v.(type) {
	case constant.Value:
		if v.Kind() == constant.Unknown { // null in JSON
			return in.zero(t)
		}
		if u.kind == basicType && u.name != "string" {
			return Convert(v, u.name)
		}
	case Nil:
		if x.t == nil {
			return in.zero(t)
		}
	case *FuncVal:
		if len(v.tparams) > 0 && u.kind == funcType {
			return in.inferFrom(v, u)
		}
	case ObjectVal:
		return in.typed(v, t)
	case ArrayVal:
		if x.t == nil {
			return in.typed(v, t)
		}
	}
	return copyValue(x.v)
}

// decoded is assignable for v, which is (part of) what was decoded from
// JSON. An interface holds the same types as with the encoding/json package.
func (in *Interp) decoded(v Value, t *Type) Value {
	u := in.underlying(t)
	switch cv, _ := v.(constant.Value); {
	case cv == nil || cv.Kind() == constant.Unknown || u == nil:
	case u.kind == pointerType:
		cell := new(Value)
		*cell = in.decoded(v, u.elem)
		return Pointer{cell}
	case in.isBytes(u) && cv.Kind() == constant.String:
		if data, err := base64.StdEncoding.DecodeString(constant.StringVal(cv)); err == nil {
			elems := make([]Value, len(data))
			for i, b := range data {
				elems[i] = constant.MakeInt64(int64(b))
			}
			return ArrayVal{elems}
		}
	case u.kind == basicType && IsFloatType(u.name) && isNumeric(cv.Kind()):
		return roundFloat(cv, u.name)
	}
	if in.kindOf(t) == interfaceType {
		switch v := v.(type) {
		case ObjectVal:
			return Iface{typeJSONObject, in.typed(v, typeJSONObject)}
		case ArrayVal:
			return Iface{typeJSONArray, in.typed(v, typeJSONArray)}
		case constant.Value:
			switch {
			case v.Kind() == constant.Unknown: // null
				return Nil{}
			case isNumeric(v.Kind()):
				return Iface{universe["float64"], roundFloat(v, "float64")}
			}
		}
	}
	return in.assignable(operand{v: v}, t)
}

// isBytes reports whether t, an underlying type, is a slice of bytes, which
// JSON has as a base64 string.
func (in *Interp) isBytes(t *Type) bool {
	return t.kind == sliceType && in.basicName(t.elem) == "uint8"
}

// roundFloat returns number v as a value of floating-point type t, which is
// infinite, and so an Unknown constant, if v overflows t.
func roundFloat(v constant.Value, t string) constant.Value {
	if t == "float32" {
		f, _ := constant.Float32Val(v)
		return constant.MakeFloat64(float64(f))
	}
	f, _ := constant.Float64Val(v)
	return constant.MakeFloat64(f)
}

// mismatch looks for a part of v, decoded from JSON, that doesn't fit its
// type in t. It returns the path from v to the first such part (such as
// ".Ports[0]", or "" for v itself), its type and what it is in JSON, or a nil
// type if there is none. Parts whose type isn't known, or has a method that
// decodes it, are left to the type checker.
func (in *Interp) mismatch(v Value, t *Type) (path string, bad *Type, what string) {
	u := in.underlying(t)
	if u == nil || u.kind == opaqueType || u.kind == interfaceType {
		return "", nil, ""
	}
	cv, _ := v.(constant.Value)
	if cv != nil && cv.Kind() == constant.Unknown { // null
		return "", nil, ""
	}
	if t.kind == namedType {
		for _, name := range []string{"UnmarshalJSON", "UnmarshalText"} {
			if m := in.member(pointerTo(t), name); m != nil && m.fn != nil {
				return "", nil, ""
			}
		}
	}
	if u.kind == pointerType {
		return in.mismatch(v, u.elem)
	}
	switch v := v.(type) {
	case ObjectVal:
		switch u.kind {
		case structType:
			for _, f := range u.fields {
				if fv, ok := v.Fields[f.name]; ok {
					if path, bad, what := in.mismatch(fv, f.typ); bad != nil {
						return "." + f.name + path, bad, what
					}
				}
			}
			return "", nil, ""
		case mapType:
			for _, k := range v.Keys {
				if path, bad, what := in.mismatch(v.Fields[k], u.elem); bad != nil {
					return "[" + strconv.Quote(k) + "]" + path, bad, what
				}
			}
			return "", nil, ""
		}
		return "", t, "object"
	case ArrayVal:
		if u.kind != sliceType && u.kind != arrayType {
			return "", t, "array"
		}
		for i, e := range v.Elems {
			if u.kind == arrayType && int64(i) >= u.len {
				break // dropped, as by the encoding/json package
			}
			if path, bad, what := in.mismatch(e, u.elem); bad != nil {
				return "[" + strconv.Itoa(i) + "]" + path, bad, what
			}
		}
		return "", nil, ""
	}
	fits := false
	switch cv.Kind() {
	case constant.Bool:
		what = "bool"
		fits = u.kind == basicType && u.name == "bool"
	case constant.String:
		what = "string"
		fits = u.kind == basicType && u.name == "string"
		if in.isBytes(u) {
			_, err := base64.StdEncoding.DecodeString(constant.StringVal(cv))
			what, fits = "string that isn't base64", err == nil
		}
	default:
		what = "number"
		if u.kind != basicType {
			break
		}
		switch {
		case IsIntType(u.name):
			what += " " + cv.String()
			i := constant.ToInt(cv)
			fits = i.Kind() == constant.Int && constant.Compare(i, token.EQL, Convert(i, u.name))
		case IsFloatType(u.name):
			what += " " + cv.String()
			fits = roundFloat(cv, u.name).Kind() != constant.Unknown
		}
	}
	if fits {
		return "", nil, ""
	}
	return "", t, what
}

// typed gives v, an ObjectVal or ArrayVal of unknown type that a native
// call returned, type t.
func (in *Interp) typed(v Value, t *Type) Value {
	u := in.underlying(t)
	switch v := v.(type) {
	case ObjectVal:
		switch u.kind {
		case structType:
			s := &StructVal{typ: u, Fields: make([]Value, len(u.fields))}
			for i, f := range u.fields {
				if fv, ok := v.Fields[f.name]; ok {
					s.Fields[i] = in.decoded(fv, f.typ)
				} else {
					s.Fields[i] = Unset{}
				}
			}
			return s
		case mapType:
			m := &MapVal{Elems: map[string]*Value{}}
			for _, k := range v.Keys {
				m.set(k, in.decoded(v.Fields[k], u.elem))
			}
			return m
		case pointerType:
			cell := new(Value)
			*cell = in.typed(v, u.elem)
			return Pointer{cell}
		}
	case ArrayVal:
		switch u.kind {
		case sliceType, arrayType:
			elems := make([]Value, len(v.Elems))
			for i, e := range v.Elems {
				elems[i] = in.decoded(e, u.elem)
			}
			if u.kind == sliceType {
				return ArrayVal{elems}
			}
			a := in.zero(u).(*FixedVal)
			copy(a.Elems, elems)
			return a
		}
	}
	return v
}

func (m *MapVal) set(k string, v Value) {
	e := m.Elems[k]
	if e == nil {
		e = new(Value)
		m.Elems[k] = e
		m.Keys = append(m.Keys, k)
	}
	*e = v
}

// ---------------------------------------------------------------------------
// Calls

// declared returns the function value of fn.
func (in *Interp) declared(fn *Func) *FuncVal {
	f := in.funcs[fn]
	if f == nil {
		f = &FuncVal{name: fn.Name, decl: fn, fn: fn.Type, tparams: fn.TParams, body: fn.Body}
		if in.funcs == nil {
			in.funcs = map[*Func]*FuncVal{}
		}
		in.funcs[fn] = f
	}
	return f
}

// funcSig returns the type of f, which must be instantiated.
func (in *Interp) funcSig(f *FuncVal) *Type {
	if f.sig == nil {
		f.sig = in.signature(f.env, f.fn)
	}
	return f.sig
}

// instantiate gives f type arguments args.
func (in *Interp) instantiate(f *FuncVal, args map[string]*Type) *FuncVal {
	c := *f
	c.env = newScope(f.env)
	for _, p := range f.tparams {
		if t := args[p.Name]; t != nil {
			c.env.defineType(p.Name, t)
		}
	}
	c.tparams, c.sig, c.decl = nil, nil, nil
	return &c
}

// inferFrom instantiates f to have type sig.
func (in *Interp) inferFrom(f *FuncVal, sig *Type) *FuncVal {
	inf := in.newInference(f)
	inf.unify(in.signature(inf.scope(f.env), f.fn), sig)
	return in.finishInference(inf, f)
}

func (in *Interp) newInference(f *FuncVal) *inference {
	inf := &inference{in, map[string]*Type{}}
	for _, p := range f.tparams {
		inf.args[p.Name] = nil
	}
	return inf
}

func (in *Interp) finishInference(inf *inference, f *FuncVal) *FuncVal {
	inf.constraints(f.env, f.tparams)
	for _, p := range f.tparams {
		if inf.args[p.Name] == nil && p.Name != "_" {
			Fail("forgo: cannot infer type argument %s of %s in comptime evaluation", p.Name, f.name)
		}
	}
	return in.instantiate(f, inf.args)
}

// needsType reports whether argument e is a composite literal that takes
// its type from the parameter.
func needsType(e Expr) bool {
	if u, ok := e.(*Unary); ok && u.Op == token.AND {
		e = u.X
	}
	c, ok := e.(*Composite)
	return ok && c.Type == nil
}

// callValue evaluates x, a call of f.
func (in *Interp) callValue(sc *scope, x *Call, f *FuncVal) []operand {
	var args []operand
	nparam := len(f.fn.Params)
	if len(x.Args) == 1 && nparam > 1 {
		if c, ok := x.Args[0].(*Call); ok {
			args = in.evalCall(sc, c) // f(g())
		}
	}
	if args == nil {
		args = make([]operand, len(x.Args))
		var sig *Type
		if len(f.tparams) == 0 {
			sig = in.funcSig(f)
		}
		late := false
		for i, a := range x.Args {
			if sig == nil && needsType(a) {
				late = true
				continue
			}
			args[i] = in.eval(sc, a, paramAt(sig, i, x.Dots))
			args[i].v = copyValue(args[i].v)
		}
		if sig == nil {
			f = in.inferCall(x, f, args)
			if late {
				sig = in.funcSig(f)
				for i, a := range x.Args {
					if needsType(a) {
						args[i] = in.eval(sc, a, paramAt(sig, i, x.Dots))
					}
				}
			}
		}
	} else if len(f.tparams) > 0 {
		f = in.inferCall(x, f, args)
	}

	if f.decl != nil || f.recvVal != nil {
		sig := in.funcSig(f)
		for i, a := range args {
			if _, ok := a.v.(NodeVal); ok && !takesNodes(paramAt(sig, i, x.Dots)) {
				in.fail(x, "cannot pass unevaluated syntax to comptime function %s; use Literal(x) for the value of a literal macro argument", f.name)
			}
		}
	}

	// Pack a variadic function's last arguments.
	if f.fn.Variadic {
		if !x.Dots {
			if len(args) < nparam-1 {
				in.fail(x, "not enough arguments in call to %s", f.name)
			}
			sig := in.funcSig(f)
			st := sig.params[nparam-1]
			rest := ArrayVal{}
			for _, a := range args[nparam-1:] {
				rest.Elems = append(rest.Elems, in.assignable(a, st.elem))
			}
			args = append(args[:nparam-1:nparam-1], operand{v: rest, t: st})
		}
	}
	if len(args) != nparam {
		in.fail(x, "wrong number of arguments in call to %s", f.name)
	}
	in.at = x.src()
	if f.decl == nil || len(f.fn.Results) != 1 {
		return in.call(x, f, args)
	}
	vals := make([]Value, len(args))
	for i, a := range args {
		vals[i] = a.v
		if p := in.funcSig(f).params[i]; in.kindOf(p) == interfaceType {
			vals[i] = in.assignable(a, p) // the result can depend on its type
		}
	}
	v, _ := in.Inputs.Call(f.decl, in.dirFor(x.src()), vals, func() (Value, error) {
		return in.call(x, f, args)[0].v, nil // or fails
	})
	return []operand{{v: v, t: in.funcSig(f).results[0]}}
}

// paramAt returns the type of sig's i'th argument.
func paramAt(sig *Type, i int, dots bool) *Type {
	if sig == nil {
		return nil
	}
	n := len(sig.params)
	if sig.variadic && !dots && i >= n-1 {
		return sig.params[n-1].elem
	}
	if i < n {
		return sig.params[i]
	}
	return nil
}

// inferCall instantiates f for a call with args.
func (in *Interp) inferCall(x *Call, f *FuncVal, args []operand) *FuncVal {
	inf := in.newInference(f)
	params := in.signature(inf.scope(f.env), f.fn)
	for i, a := range args {
		if a.t == nil {
			continue
		}
		inf.unify(paramAt(params, i, x.Dots), a.t)
	}
	// Untyped constants count only for type parameters nothing else
	// gives; of several, the one whose kind is the largest.
	untyped := map[string]operand{}
	for i, a := range args {
		p := paramAt(params, i, x.Dots)
		cv, ok := a.v.(constant.Value)
		if a.t != nil || !ok || p == nil || p.kind != paramType || inf.args[p.name] != nil {
			continue
		}
		old, ok := untyped[p.name]
		if !ok || old.v.(constant.Value).Kind() < cv.Kind() || old.v.(constant.Value).Kind() == cv.Kind() && a.rune {
			untyped[p.name] = a
		}
	}
	inf.constraints(f.env, f.tparams)
	for name, a := range untyped {
		if inf.args[name] == nil {
			inf.args[name] = defaultType(a)
		}
	}
	in.at = x.src()
	return in.finishInference(inf, f)
}

// call runs f, called at node at, with args, which are copies.
func (in *Interp) call(at Expr, f *FuncVal, args []operand) []operand {
	if f.body == nil {
		in.fail(at, "%s has no body", f.name)
	}
	if in.depth++; in.depth > maxDepth {
		in.fail(at, "%s recurses too deeply in comptime evaluation", f.name)
	}
	sc := newScope(f.env)
	fr := &frame{}
	sc.frame = fr
	if f.recvVal != nil {
		sc.define(f.recv, copyValue(f.recvVal), f.recvType)
	}
	sig := in.funcSig(f)
	for i, p := range f.fn.Params {
		sc.define(p.Name, in.assignable(args[i], sig.params[i]), sig.params[i])
	}
	fr.results = sig.results
	for i, r := range f.fn.Results {
		if r.Name != "" {
			fr.named = append(fr.named, sc.define(r.Name, in.zero(sig.results[i]), sig.results[i]))
		}
	}
	if in.block(sc, f.body) != ctlReturn && len(fr.results) > 0 {
		in.fail(at, "missing return in %s", f.name)
	}
	in.depth--
	return fr.ret
}

// ---------------------------------------------------------------------------
// Statements

// ctl is how a statement ended.
type ctl uint8

const (
	ctlNext ctl = iota
	ctlBreak
	ctlContinue
	ctlFallthrough
	ctlReturn
)

// leaves reports whether c, how the body of a loop or switch with the given
// label ended, also ends the statements around it. If not, a break or
// continue was for this statement.
func (fr *frame) leaves(c ctl, label string) bool {
	if c != ctlBreak && c != ctlContinue {
		return c != ctlNext
	}
	if fr.label != "" && fr.label != label {
		return true
	}
	fr.label = ""
	return false
}

func (in *Interp) block(parent *scope, b *Block) ctl {
	sc := newScope(parent)
	for _, s := range b.List {
		if c := in.stmt(sc, s); c != ctlNext {
			return c
		}
	}
	return ctlNext
}

func (in *Interp) stmt(sc *scope, s Stmt) ctl {
	in.at = s.src()
	switch x := s.(type) {
	case *Block:
		return in.block(sc, x)

	case *ExprStmt:
		if c, ok := x.X.(*Call); ok {
			in.evalCall(sc, c)
		} else {
			in.eval(sc, x.X, nil)
		}

	case *Var:
		in.varDecl(sc, x)

	case *Const:
		in.constDecl(sc, x)

	case *TypeDecl:
		if len(x.TParams) > 0 {
			in.fail(x, "generic local types are not supported in comptime functions")
		}
		if x.Alias {
			sc.defineType(x.Name, in.resolve(sc, x.Type))
			break
		}
		t := &Type{kind: namedType, name: x.Name, decl: x}
		sc.defineType(x.Name, t)
		t.scope = sc
		in.underlying(t) // before the names it uses are shadowed

	case *Assign:
		in.assign(sc, x)

	case *Return:
		in.returnStmt(sc, x)
		return ctlReturn

	case *If:
		child := newScope(sc)
		if x.Init != nil {
			in.stmt(child, x.Init)
		}
		if in.evalBool(child, x.Cond) {
			return in.block(child, x.Then)
		}
		if x.Else != nil {
			return in.stmt(child, x.Else)
		}

	case *For:
		child := newScope(sc)
		if x.Init != nil {
			in.stmt(child, x.Init)
		}
		for x.Cond == nil || in.evalBool(child, x.Cond) {
			c := in.block(child, x.Body)
			if sc.frame.leaves(c, x.Label) {
				return c
			}
			if c == ctlBreak {
				break
			}
			// Each iteration has its own copy of the loop variables.
			next := newScope(sc)
			for _, e := range child.list {
				next.define(e.name, copyValue(*e.cell), e.typ)
			}
			child = next
			if x.Post != nil {
				in.stmt(child, x.Post)
			}
		}

	case *Range:
		return in.rangeStmt(sc, x)

	case *Switch:
		return in.switchStmt(sc, x)

	case *TypeSwitch:
		return in.typeSwitch(sc, x)

	case *Branch:
		if x.Tok == token.FALLTHROUGH {
			return ctlFallthrough
		}
		sc.frame.label = x.Label
		if x.Tok == token.BREAK {
			return ctlBreak
		}
		return ctlContinue

	case *Bad:
		in.fail(x, "%s are not supported in comptime functions", x.What)

	default:
		in.fail(s, "unsupported statement in comptime function")
	}
	return ctlNext
}

func (in *Interp) switchStmt(sc *scope, x *Switch) ctl {
	sc = newScope(sc)
	if x.Init != nil {
		in.stmt(sc, x.Init)
	}
	tag := operand{v: constant.MakeBool(true), t: universe["bool"]}
	if x.Tag != nil {
		tag = in.eval(sc, x.Tag, nil)
		tag.v = copyValue(tag.v)
		if _, ok := tag.v.(constant.Value); ok && tag.t == nil {
			tag.t = defaultType(tag)
			tag.v = in.assignable(tag, tag.t)
		}
	}
	i := findClause(x.Clauses, func(e Expr) bool {
		y := in.eval(sc, e, nil)
		in.at = e.src()
		return in.equal(e, tag, y)
	})
	for ; i < len(x.Clauses); i++ {
		c := in.block(sc, x.Clauses[i].Body)
		if c != ctlFallthrough {
			return sc.frame.afterSwitch(c, x.Label)
		}
	}
	return ctlNext
}

// findClause returns the index of the first clause with a case that
// matches, else of the default clause, else len(list).
func findClause(list []*Clause, match func(Expr) bool) int {
	def := len(list)
	for i, c := range list {
		if c.Default {
			def = i
		}
		for _, e := range c.Cases {
			if match(e) {
				return i
			}
		}
	}
	return def
}

// afterSwitch returns how a switch ends if one of its clauses ended with c.
func (fr *frame) afterSwitch(c ctl, label string) ctl {
	if c == ctlContinue || fr.leaves(c, label) {
		return c // a continue is for a loop around it
	}
	return ctlNext
}

func (in *Interp) typeSwitch(sc *scope, x *TypeSwitch) ctl {
	sc = newScope(sc)
	if x.Init != nil {
		in.stmt(sc, x.Init)
	}
	v := nodeValue(in.eval(sc, x.X, nil))
	in.needInterface(x.X, v)
	var found operand // what the variable is if the clause has one case
	i := findClause(x.Clauses, func(e Expr) bool {
		found = v
		if n, ok := e.(*Name); ok && sc.lookup(n.Name) == nil && predeclaredName(in.global(sc, n)) == "nil" {
			return isNil(v.v)
		}
		t := in.resolve(sc, e)
		if isNil(v.v) || !in.hasType(e, v.v.(Iface).typ, t) {
			return false
		}
		found = asserted(v, t, in.kindOf(t))
		return true
	})
	if i == len(x.Clauses) {
		return ctlNext
	}
	clause := x.Clauses[i]
	sc = newScope(sc)
	if x.Name != "" {
		if len(clause.Cases) != 1 {
			found = v
		}
		in.declare(sc, x.Name, found, nil)
	}
	return sc.frame.afterSwitch(in.block(sc, clause.Body), x.Label)
}

func (in *Interp) returnStmt(sc *scope, x *Return) {
	fr := sc.frame
	if len(x.Results) == 0 {
		for i, cell := range fr.named {
			fr.ret = append(fr.ret, operand{v: copyValue(*cell), t: fr.results[i]})
		}
		return
	}
	var vals []operand
	if c, ok := x.Results[0].(*Call); ok && len(x.Results) == 1 {
		vals = in.evalCall(sc, c)
	} else {
		for i, e := range x.Results {
			v := in.eval(sc, e, frameResult(fr, i))
			v.v = copyValue(v.v)
			vals = append(vals, v)
		}
	}
	if len(vals) != len(fr.results) {
		in.fail(x, "wrong number of results in comptime function")
	}
	fr.ret = make([]operand, len(vals))
	for i, v := range vals {
		fr.ret[i] = operand{v: in.assignable(v, fr.results[i]), t: fr.results[i]}
	}
}

func frameResult(fr *frame, i int) *Type {
	if i < len(fr.results) {
		return fr.results[i]
	}
	return nil
}

// values evaluates the n values that list assigns.
func (in *Interp) values(sc *scope, at Expr, list []Expr, n int, hint func(i int) *Type) []operand {
	if len(list) == 1 && n > 1 {
		if c, ok := list[0].(*Call); ok {
			if vals := in.evalCall(sc, c); len(vals) == n {
				return vals
			}
		} else if n == 2 {
			if v, ok, valid := in.commaOK(sc, list[0]); valid {
				return []operand{{v: copyValue(v.v), t: v.t}, {v: constant.MakeBool(ok)}}
			}
		}
		in.fail(list[0], "this does not give %d values in comptime functions", n)
	}
	if len(list) != n {
		in.fail(at, "wrong number of values in assignment")
	}
	vals := make([]operand, n)
	for i, e := range list {
		vals[i] = in.eval(sc, e, hint(i))
		vals[i].v = copyValue(vals[i].v)
	}
	return vals
}

func (in *Interp) varDecl(sc *scope, x *Var) {
	var t *Type
	if x.Type != nil {
		t = in.resolve(sc, x.Type)
	}
	if x.Values == nil {
		for _, n := range x.Names {
			sc.define(n, in.zero(t), t)
		}
		return
	}
	vals := in.values(sc, x, x.Values, len(x.Names), func(int) *Type { return t })
	for i, n := range x.Names {
		in.declare(sc, n, vals[i], t)
	}
}

func (in *Interp) constDecl(sc *scope, x *Const) {
	var t *Type
	if x.Type != nil {
		t = in.resolve(sc, x.Type)
	}
	init := newScope(sc)
	init.iota = constant.MakeInt64(int64(x.Iota))
	vals := in.values(init, x, x.Values, len(x.Names), func(int) *Type { return t })
	for i, n := range x.Names {
		v := vals[i]
		if _, ok := v.v.(constant.Value); ok && v.t == nil && t == nil {
			sc.add(entry{name: n, cell: &v.v, rune: v.rune}) // untyped
			continue
		}
		in.declare(sc, n, v, t)
	}
}

// declare defines name with value x and type t, or x's type if t is nil.
func (in *Interp) declare(sc *scope, name string, x operand, t *Type) {
	if t == nil {
		t = defaultType(x)
	}
	sc.define(name, in.assignable(x, t), t)
}

func (in *Interp) assign(sc *scope, x *Assign) {
	switch x.Op {
	case token.DEFINE:
		vals := in.values(sc, x, x.Rhs, len(x.Lhs), func(int) *Type { return nil })
		for i, l := range x.Lhs {
			n, ok := l.(*Name)
			if !ok {
				in.fail(l, "cannot declare this in comptime functions")
			}
			if old := sc.local(n.Name); old != nil && old.cell != nil && len(x.Lhs) > 1 {
				store(old.cell, in.assignable(vals[i], old.typ))
				continue
			}
			in.declare(sc, n.Name, vals[i], nil)
		}

	case token.ASSIGN:
		places := make([]place, len(x.Lhs))
		for i, l := range x.Lhs {
			places[i] = in.place(sc, l)
		}
		vals := in.values(sc, x, x.Rhs, len(x.Lhs), func(i int) *Type { return places[i].t })
		in.at = x.src()
		for i, p := range places {
			p.set(in.assignable(vals[i], p.t))
		}

	default:
		p := in.place(sc, x.Lhs[0])
		y := in.eval(sc, x.Rhs[0], nil)
		p.set(in.assignable(in.binary(x, x.Op, operand{v: p.get(), t: p.t}, y), p.t))
	}
}

// A place is what can be assigned to: a variable or a map element.
type place struct {
	t    *Type
	cell *Value // nil for a map element or _
	get  func() Value
	set  func(Value)
}

func cellPlace(cell *Value, t *Type) place {
	return place{t, cell, func() Value { return *cell }, func(v Value) { store(cell, v) }}
}

func (in *Interp) place(sc *scope, e Expr) place {
	if n, ok := e.(*Name); ok && n.Name == "_" {
		return place{set: func(Value) {}}
	}
	if ix, ok := e.(*Index); ok && len(ix.Args) == 1 {
		base := in.eval(sc, ix.X, nil)
		if u := in.underlying(base.t); u != nil && u.kind == mapType {
			k := in.mapKey(sc, ix.Args[0], u)
			in.at = ix.src()
			get := func() Value {
				if m, ok := base.v.(*MapVal); ok && m.Elems[k] != nil {
					return *m.Elems[k]
				}
				return in.zero(u.elem)
			}
			return place{u.elem, nil, get, func(v Value) {
				m, ok := base.v.(*MapVal)
				if !ok {
					in.fail(ix, "assignment to entry in nil map in comptime evaluation")
				}
				m.set(k, v)
			}}
		}
		cell, t := in.elem(sc, ix, base)
		return cellPlace(cell, t)
	}
	x, cell := in.evalRef(sc, e, true)
	if cell == nil {
		in.fail(e, "cannot assign to this in comptime functions")
	}
	return cellPlace(cell, x.t)
}

// deref returns the variable that pointer p points to.
func (in *Interp) deref(at Expr, p operand) (*Value, *Type) {
	u := in.underlying(p.t)
	ptr, ok := p.v.(Pointer)
	if !ok {
		if isNil(p.v) {
			in.fail(at, "nil pointer dereference in comptime evaluation")
		}
		in.fail(at, "cannot dereference this value in comptime evaluation")
	}
	in.at = at.src()
	if u == nil || u.kind != pointerType {
		return ptr.To, nil
	}
	return ptr.To, u.elem
}

// elem returns the element of slice or array base that x denotes.
func (in *Interp) elem(sc *scope, x *Index, base operand) (*Value, *Type) {
	if in.kindOf(base.t) == pointerType { // to an array
		cell, t := in.deref(x, base)
		base = operand{v: *cell, t: t}
	}
	var elems []Value
	switch b := base.v.(type) {
	case ArrayVal:
		elems = b.Elems
	case *FixedVal:
		elems = b.Elems
	default:
		in.fail(x, "cannot use an element of this value as a variable in comptime evaluation")
	}
	i := in.evalInt(sc, x.Args[0], "index expression")
	if i < 0 || i >= int64(len(elems)) {
		in.fail(x, "index %d out of range in comptime evaluation (length %d)", i, len(elems))
	}
	var t *Type
	if u := in.underlying(base.t); u != nil {
		t = u.elem
	}
	return &elems[i], t
}

// rangeStmt runs a range loop over an int, a string, a slice, an array or
// a map (in insertion order).
func (in *Interp) rangeStmt(sc *scope, r *Range) ctl {
	iter := func(k, v operand) (ctl, bool) {
		child := newScope(sc)
		for i, e := range []Expr{r.Key, r.Value} {
			if e == nil {
				continue
			}
			x := []operand{k, v}[i]
			if r.Def {
				n, ok := e.(*Name)
				if !ok {
					in.fail(e, "cannot declare this in comptime functions")
				}
				in.declare(child, n.Name, x, nil)
			} else {
				p := in.place(sc, e)
				p.set(in.assignable(x, p.t))
			}
		}
		c := in.block(child, r.Body)
		if sc.frame.leaves(c, r.Label) {
			return c, true
		}
		return ctlNext, c == ctlBreak
	}
	intVal := func(i int) operand { return operand{v: constant.MakeInt64(int64(i)), t: universe["int"]} }

	x := in.eval(sc, r.X, nil)
	in.at = r.X.src()
	if in.kindOf(x.t) == pointerType {
		cell, t := in.deref(r.X, x)
		x = operand{v: *cell, t: t}
	}
	var elem *Type
	if u := in.underlying(x.t); u != nil {
		elem = u.elem
	}
	switch v := x.v.(type) {
	case constant.Value:
		switch v.Kind() {
		case constant.Int:
			n := ScalarInt(v, "range")
			t := defaultType(x)
			for i := int64(0); i < n; i++ {
				if c, done := iter(operand{v: constant.MakeInt64(i), t: t}, operand{}); done {
					return c
				}
			}
			return ctlNext
		case constant.String:
			for i, c := range constant.StringVal(v) {
				if c, done := iter(intVal(i), operand{v: constant.MakeInt64(int64(c)), t: typeRune}); done {
					return c
				}
			}
			return ctlNext
		}
	case ArrayVal, *FixedVal:
		var elems []Value
		if a, ok := v.(ArrayVal); ok {
			elems = a.Elems
		} else {
			elems = copyValue(v).(*FixedVal).Elems
		}
		for i := range elems {
			if c, done := iter(intVal(i), operand{v: elems[i], t: elem}); done {
				return c
			}
		}
		return ctlNext
	case *MapVal:
		key := in.underlying(x.t).key
		for _, k := range append([]string(nil), v.Keys...) {
			if c, done := iter(operand{v: constant.MakeString(k), t: key}, operand{v: *v.Elems[k], t: elem}); done {
				return c
			}
		}
		return ctlNext
	case ObjectVal:
		for _, k := range v.Keys {
			if c, done := iter(operand{v: constant.MakeString(k), t: universe["string"]}, operand{v: v.Fields[k]}); done {
				return c
			}
		}
		return ctlNext
	case Nil:
		if in.kindOf(x.t) == mapType {
			return ctlNext
		}
	}
	in.fail(r.X, "cannot range over this value in comptime functions")
	panic("unreachable")
}
