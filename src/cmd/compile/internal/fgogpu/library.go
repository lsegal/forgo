// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"encoding/json"
	"fmt"
	"go/constant"
	"go/token"
	"math/big"
	"strconv"
	"strings"

	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types2"
)

// GPU code can call the exported functions and value-receiver methods of
// other packages. The importing package only has their export data, so
// the package that declares them lowers them, once, and puts the IR in
// its export data (see ExportLibrary). A function that cannot run on a
// GPU is exported as the first error lowering it reported, which GPU
// code calling it reports at the call. A generic function is lowered for
// every list of type arguments its constraints allow, as long as each
// constraint has a finite type set (gpu.Scalar, gpu.Float, ...) and
// there are not too many of them.
//
// Lowering is not specialized for the calling entry point, so functions
// of other packages cannot take gpu.Buffer, gpu.Texture2D or gpu.Sampler
// parameters, and whether they can call gpu.Barrier is checked at the
// call.

// maxInstances is the most instances of a generic function a library
// exports.
const maxInstances = 64

// A library is the decoded GPU library of a package.
type library struct {
	entries map[string]*libEntry
}

// libEntry is a function of a library, by libKey.
type libEntry struct {
	Key   string    `json:"k"`
	Err   string    `json:"e,omitempty"` // the position and message of why it cannot run on a GPU
	Types []libType `json:"t,omitempty"`
	Funcs []libFunc `json:"f,omitempty"` // the function last, after those it calls
}

type libType struct {
	Kind   Kind       `json:"k"`
	Elem   int        `json:"e,omitempty"` // index+1
	N      int        `json:"n,omitempty"`
	Name   string     `json:"s,omitempty"` // struct: base of the emitted name
	GoName string     `json:"g,omitempty"`
	Key    string     `json:"q,omitempty"`
	Fields []libField `json:"f,omitempty"`
}

type libField struct {
	Name string `json:"s"`
	Type int    `json:"t"` // index
}

type libFunc struct {
	Key    string     `json:"k"`
	Pkg    string     `json:"q"` // the name of its package
	Name   string     `json:"s"` // base of the emitted name
	GoName string     `json:"g"`
	Vars   []libVar   `json:"v,omitempty"`
	Params []int      `json:"p,omitempty"` // indexes in Vars
	Result int        `json:"r,omitempty"` // type index+1
	Body   []*libNode `json:"b,omitempty"`
}

type libVar struct {
	Name string `json:"s"`
	Type int    `json:"t"`
}

// libNode is a statement or expression.
type libNode struct {
	K string     `json:"k"`
	T int        `json:"t,omitempty"` // type index+1
	V int        `json:"v,omitempty"` // var index+1
	F int        `json:"f,omitempty"` // func index+1
	N int        `json:"n,omitempty"` // operator, field index, constant kind, or break
	S string     `json:"s,omitempty"` // name or constant
	X []*libNode `json:"x,omitempty"`
	Y []*libNode `json:"y,omitempty"`
	Z []*libNode `json:"z,omitempty"`
	P string     `json:"p,omitempty"` // position
}

// ExportLibrary lowers the exported functions and value-receiver methods
// of pkg so that GPU code of other packages can call them, and returns
// what the package's export data has for that, or "" if there is
// nothing. libraries is as for Compile; pos formats a position for
// messages of other packages.
func ExportLibrary(pkg *types2.Package, info *types2.Info, sizes types2.Sizes, files []*syntax.File, libraries func(path string) string, pos func(syntax.Pos) string) string {
	base := newCompiler(pkg, info, sizes, files, libraries)
	var entries []*libEntry
	seen := map[string]bool{}
	for _, f := range files {
		for _, d := range f.DeclList {
			fd, ok := d.(*syntax.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			obj, _ := info.Defs[fd.Name].(*types2.Func)
			if obj == nil || !obj.Exported() {
				continue
			}
			sig := obj.Type().(*types2.Signature)
			tparams := sig.TypeParams()
			if r := sig.Recv(); r != nil {
				n, ok := types2.Unalias(r.Type()).(*types2.Named)
				if !ok || !n.Obj().Exported() {
					continue // a pointer receiver, or a method of an unexported type
				}
				tparams = sig.RecvTypeParams()
			}
			for _, targs := range instances(tparams) {
				c := newCompiler(pkg, info, sizes, files, libraries)
				c.libs = base.libs
				key := libKey(c, obj, targs)
				if key == "" || seen[key] {
					continue
				}
				seen[key] = true
				entries = append(entries, exportFunc(c, key, fd, obj, targs, pos))
			}
			if tparams.Len() > 0 && len(instances(tparams)) == 0 {
				key := libName(obj)
				if !seen[key] {
					seen[key] = true
					entries = append(entries, &libEntry{Key: key, Err: pos(fd.Pos()) + ": " + obj.Name() + " is generic, and the constraints of its type parameters allow no types, or too many, to lower it for each"})
				}
			}
		}
	}
	if len(entries) == 0 {
		return ""
	}
	data, err := json.Marshal(entries)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// exportFunc lowers obj, declared by fd, with type arguments targs, for
// its package's library.
func exportFunc(c *compiler, key string, fd *syntax.FuncDecl, obj *types2.Func, targs []types2.Type, pos func(syntax.Pos) string) (e *libEntry) {
	e = &libEntry{Key: key}
	defer func() {
		// Lowering was written for GPU code, but this lowers every
		// exported function of the package: if host code trips it up,
		// the function just cannot be called from GPU code.
		if r := recover(); r != nil {
			e = &libEntry{Key: key, Err: fmt.Sprintf("%s: %s cannot be lowered to GPU code", pos(fd.Pos()), obj.Name())}
		}
	}()
	entry := &Func{Entry: true, Stage: Kernel, Builtins: map[string]bool{}}
	h := c.helper(fd.Pos(), obj, targs, entry, nil)
	if len(c.errs) > 0 {
		e.Err = pos(c.errs[0].Pos) + ": " + c.errs[0].Msg
		return e
	}
	if h == nil {
		e.Err = fmt.Sprintf("%s: %s cannot run on a GPU", pos(fd.Pos()), obj.Name())
		return e
	}
	encodeEntry(e, c, h, pos)
	return e
}

// instances returns the lists of type arguments to lower a function with
// type parameters tparams for: one empty list when it has none, and none
// when a constraint has no finite type set or there are too many.
func instances(tparams *types2.TypeParamList) [][]types2.Type {
	lists := [][]types2.Type{nil}
	for i := range tparams.Len() {
		set, ok := typeSet(tparams.At(i).Constraint())
		if !ok {
			return nil
		}
		var next [][]types2.Type
		for _, l := range lists {
			for _, t := range set {
				next = append(next, append(l[:len(l):len(l)], t))
			}
		}
		if len(next) > maxInstances {
			return nil
		}
		lists = next
	}
	var valid [][]types2.Type
	for _, l := range lists {
		ok := true
		for i, t := range l {
			if !types2.Satisfies(t, tparams.At(i).Constraint().Underlying().(*types2.Interface)) {
				ok = false
			}
		}
		if ok {
			valid = append(valid, l)
		}
	}
	return valid
}

// typeSet returns the types of the type set of constraint t, with each
// ~T term as T, or false if it is not finite.
func typeSet(t types2.Type) ([]types2.Type, bool) {
	if u, ok := t.(*types2.Union); ok {
		var list []types2.Type
		for i := range u.Len() {
			sub, ok := typeSet(u.Term(i).Type())
			if !ok {
				return nil, false
			}
			list = append(list, sub...)
		}
		return list, true
	}
	iface, ok := types2.Unalias(t).Underlying().(*types2.Interface)
	if !ok {
		return []types2.Type{t}, true
	}
	var list []types2.Type
	bounded := false
	for i := range iface.NumEmbeddeds() {
		sub, ok := typeSet(iface.EmbeddedType(i))
		if !ok {
			continue
		}
		if !bounded {
			list, bounded = sub, true
			continue
		}
		var both []types2.Type
		for _, a := range list {
			for _, b := range sub {
				if types2.Identical(a, b) {
					both = append(both, a)
					break
				}
			}
		}
		list = both
	}
	return list, bounded
}

// libName returns the name a library has obj under: Name, or Type.Name
// for a method.
func libName(obj *types2.Func) string {
	sig := obj.Type().(*types2.Signature)
	if r := sig.Recv(); r != nil {
		if n, ok := types2.Unalias(derefRecv(r.Type())).(*types2.Named); ok {
			return n.Obj().Name() + "." + obj.Name()
		}
	}
	return obj.Name()
}

// libKey returns the key of obj with type arguments targs in its
// package's library: its libName and, when it is generic, the GPU types
// of targs, which are the same for type arguments with the same
// underlying type. It returns "" if a type argument has no GPU type.
func libKey(c *compiler, obj *types2.Func, targs []types2.Type) string {
	key := libName(obj)
	if len(targs) == 0 {
		return key
	}
	var parts []string
	for _, t := range targs {
		gt, _ := c.typeOf(t)
		if gt == nil {
			return ""
		}
		parts = append(parts, portableKey(gt))
	}
	return key + "[" + strings.Join(parts, ",") + "]"
}

// portableKey identifies t the same way in every package.
func portableKey(t *Type) string {
	switch t.Kind {
	case KVec:
		return fmt.Sprintf("vec%d<%s>", t.N, portableKey(t.Elem))
	case KArray:
		return fmt.Sprintf("[%d]%s", t.N, portableKey(t.Elem))
	case KBuffer:
		return "buffer<" + portableKey(t.Elem) + ">"
	case KMat:
		return fmt.Sprintf("mat%d", t.N)
	case KStruct:
		return "go:" + t.Key
	}
	return t.Kind.String()
}

// funcKey identifies a Go function with type arguments targs in every
// package.
func funcKey(obj *types2.Func, targs []types2.Type) string {
	key := obj.Pkg().Path() + "." + libName(obj)
	if len(targs) > 0 {
		key += "[" + typeArgsString(targs) + "]"
	}
	return key
}

// importedCall returns the function of another package that GPU code
// calls at pos, from that package's library, or reports why it cannot.
func (c *compiler) importedCall(pos syntax.Pos, obj *types2.Func, targs []types2.Type, entry *Func) *Func {
	pkg := obj.Pkg()
	lib := c.library(pkg.Path())
	if lib == nil {
		c.errorf(pos, "calls to package %s are not supported in GPU code", pkg.Name())
		return nil
	}
	name := pkg.Name() + "." + obj.Name()
	if sig := obj.Type().(*types2.Signature); sig.Recv() != nil {
		rt := derefRecv(sig.Recv().Type())
		if _, ok := types2.Unalias(sig.Recv().Type()).(*types2.Pointer); ok {
			c.errorf(pos, "GPU code cannot call %s, which has a pointer receiver", obj.Name())
			return nil
		}
		if n, ok := types2.Unalias(rt).(*types2.Named); ok {
			name = pkg.Name() + "." + n.Obj().Name() + "." + obj.Name()
		}
	}
	key := libKey(c, obj.Origin(), targs)
	if key == "" {
		c.errorf(pos, "GPU code cannot call %s with type arguments [%s]", name, typeArgsString(targs))
		return nil
	}
	e := lib.entries[key]
	if e == nil && len(targs) > 0 {
		e = lib.entries[libName(obj.Origin())]
		if e == nil {
			c.errorf(pos, "GPU code cannot call %s with type arguments [%s]: package %s has no GPU code for them", name, typeArgsString(targs), pkg.Name())
			return nil
		}
	}
	if e == nil {
		c.errorf(pos, "GPU code cannot call %s: it is not an exported function or value-receiver method of an exported type", name)
		return nil
	}
	if e.Err != "" {
		c.errorf(pos, "GPU code cannot call %s: %s", name, e.Err)
		return nil
	}
	f := c.decodeEntry(e)
	if f == nil {
		c.errorf(pos, "GPU code cannot call %s: its GPU code in package %s is damaged", name, pkg.Name())
		return nil
	}
	if entry != nil && entry.Stage != Kernel {
		for _, g := range append(c.reach(f), f) {
			barrier := false
			walkFunc(g, func(x Expr) {
				if in, ok := x.(*Intrinsic); ok && in.Name == "Barrier" {
					barrier = true
				}
			})
			if barrier {
				c.errorf(pos, "GPU code cannot call %s in a %s: it calls gpu.Barrier, which is only available in a kernel", name, entry.Stage)
				return nil
			}
		}
	}
	return f
}

// library returns the decoded library of the package with the given
// path, or nil if it has none.
func (c *compiler) library(path string) *library {
	if lib, ok := c.libs[path]; ok {
		return lib
	}
	var lib *library
	if c.libraries != nil && path != GPUPkg {
		if data := c.libraries(path); data != "" {
			var entries []*libEntry
			if err := json.Unmarshal([]byte(data), &entries); err == nil {
				lib = &library{entries: map[string]*libEntry{}}
				for _, e := range entries {
					lib.entries[e.Key] = e
				}
			}
		}
	}
	c.libs[path] = lib
	return lib
}

// encodeEntry sets e to the IR of h and everything it calls.
func encodeEntry(e *libEntry, c *compiler, h *Func, pos func(syntax.Pos) string) {
	types := map[*Type]int{}
	var typeIdx func(t *Type) int
	typeIdx = func(t *Type) int {
		if i, ok := types[t]; ok {
			return i
		}
		lt := libType{Kind: t.Kind, N: t.N}
		if t.Elem != nil {
			lt.Elem = typeIdx(t.Elem) + 1
		}
		if t.Kind == KStruct {
			lt.Name, lt.GoName, lt.Key = t.Name, t.GoName, t.Key
			// Reserve the index first: fields cannot contain the struct.
			for _, f := range t.Fields {
				lt.Fields = append(lt.Fields, libField{Name: f.Name, Type: typeIdx(f.Type)})
			}
		}
		i := len(e.Types)
		types[t] = i
		e.Types = append(e.Types, lt)
		return i
	}
	funcs := map[*Func]int{}
	for _, g := range append(c.reach(h), h) {
		lf := libFunc{Key: g.key, Pkg: g.pkg, Name: g.Name, GoName: g.GoName}
		vars := map[*Var]int{}
		varIdx := func(v *Var) int {
			if i, ok := vars[v]; ok {
				return i
			}
			i := len(lf.Vars)
			vars[v] = i
			lf.Vars = append(lf.Vars, libVar{Name: v.Name, Type: typeIdx(v.Type)})
			return i
		}
		for _, p := range g.Params {
			lf.Params = append(lf.Params, varIdx(p))
		}
		if g.Result != nil {
			lf.Result = typeIdx(g.Result) + 1
		}
		enc := &encoder{c: c, pos: pos, typeIdx: typeIdx, varIdx: varIdx, funcs: funcs}
		lf.Body = enc.stmts(g.Body)
		funcs[g] = len(e.Funcs)
		e.Funcs = append(e.Funcs, lf)
	}
}

type encoder struct {
	c       *compiler
	pos     func(syntax.Pos) string
	typeIdx func(*Type) int
	varIdx  func(*Var) int
	funcs   map[*Func]int
}

func (enc *encoder) at(n *libNode, x any) *libNode {
	if p, ok := enc.c.pos[x]; ok {
		n.P = enc.pos(p)
	}
	return n
}

func (enc *encoder) stmts(list []Stmt) []*libNode {
	var out []*libNode
	for _, s := range list {
		out = append(out, enc.stmt(s))
	}
	return out
}

func (enc *encoder) exprs(list []Expr) []*libNode {
	var out []*libNode
	for _, e := range list {
		out = append(out, enc.expr(e))
	}
	return out
}

func (enc *encoder) opt(e Expr) []*libNode {
	if e == nil {
		return nil
	}
	return []*libNode{enc.expr(e)}
}

func (enc *encoder) stmt(s Stmt) *libNode {
	switch s := s.(type) {
	case *Decl:
		return &libNode{K: "decl", V: enc.varIdx(s.V) + 1, X: enc.opt(s.Init)}
	case *Assign:
		return &libNode{K: "assign", X: []*libNode{enc.expr(s.LHS), enc.expr(s.RHS)}}
	case *ExprStmt:
		return &libNode{K: "expr", X: []*libNode{enc.expr(s.X)}}
	case *If:
		return enc.at(&libNode{K: "if", X: []*libNode{enc.expr(s.Cond)}, Y: enc.stmts(s.Then), Z: enc.stmts(s.Else)}, s)
	case *Loop:
		n := &libNode{K: "loop", X: enc.opt(s.Cond), Y: enc.stmts(s.Body), Z: enc.stmts(s.Post)}
		return enc.at(n, s)
	case *Block:
		return &libNode{K: "block", Y: enc.stmts(s.Body)}
	case *Branch:
		n := &libNode{K: "branch"}
		if s.Break {
			n.N = 1
		}
		return n
	case *Return:
		return &libNode{K: "return", X: enc.exprs(s.Results)}
	}
	panic(fmt.Sprintf("fgogpu: cannot export statement %T", s))
}

func (enc *encoder) expr(e Expr) *libNode {
	switch e := e.(type) {
	case *Const:
		n := &libNode{K: "const", T: enc.typeIdx(e.T) + 1, N: int(e.Val.Kind())}
		switch e.Val.Kind() {
		case constant.Bool:
			n.S = strconv.FormatBool(constant.BoolVal(e.Val))
		case constant.Int:
			n.S = e.Val.ExactString()
		default:
			n.S = constant.Num(e.Val).ExactString() + "/" + constant.Denom(e.Val).ExactString()
		}
		return n
	case *Ref:
		return &libNode{K: "ref", V: enc.varIdx(e.V) + 1}
	case *Unary:
		return &libNode{K: "unary", N: int(e.Op), X: []*libNode{enc.expr(e.X)}}
	case *Binary:
		return enc.at(&libNode{K: "binary", N: int(e.Op), T: enc.typeIdx(e.T) + 1, X: []*libNode{enc.expr(e.X), enc.expr(e.Y)}}, e)
	case *Conv:
		return &libNode{K: "conv", T: enc.typeIdx(e.T) + 1, X: []*libNode{enc.expr(e.X)}}
	case *FieldOf:
		return &libNode{K: "field", N: e.I, T: enc.typeIdx(e.T) + 1, X: []*libNode{enc.expr(e.X)}}
	case *Swizzle:
		var parts strings.Builder
		for _, i := range e.Parts {
			parts.WriteByte(byte('0' + i))
		}
		return &libNode{K: "swizzle", S: parts.String(), T: enc.typeIdx(e.T) + 1, X: []*libNode{enc.expr(e.X)}}
	case *Index:
		return &libNode{K: "index", T: enc.typeIdx(e.T) + 1, X: []*libNode{enc.expr(e.X), enc.expr(e.I)}}
	case *Call:
		return enc.at(&libNode{K: "call", F: enc.funcs[e.Fn] + 1, X: enc.exprs(e.Args)}, e)
	case *Intrinsic:
		n := &libNode{K: "intrinsic", S: e.Name, X: enc.exprs(e.Args)}
		if e.T != nil {
			n.T = enc.typeIdx(e.T) + 1
		}
		return enc.at(n, e)
	case *Composite:
		return &libNode{K: "composite", T: enc.typeIdx(e.T) + 1, X: enc.exprs(e.Elems)}
	case *Zero:
		return &libNode{K: "zero", T: enc.typeIdx(e.T) + 1}
	}
	// Builtins, buffer lengths and buffers cannot be in a function of a
	// library: lowering one reports an error.
	panic(fmt.Sprintf("fgogpu: cannot export expression %T", e))
}

// decodeEntry returns the function of library entry e, adding it and
// what it calls to c. It returns nil if e is malformed.
func (c *compiler) decodeEntry(e *libEntry) (f *Func) {
	defer func() {
		if recover() != nil {
			f = nil
		}
	}()
	d := &decoder{c: c, e: e}
	d.types = make([]*Type, len(e.Types))
	for i := range e.Types {
		d.typ(i)
	}
	var funcs []*Func
	for _, lf := range e.Funcs {
		f = c.imported[lf.Key]
		if f == nil {
			f = d.fn(lf, funcs)
			c.imported[lf.Key] = f
		}
		funcs = append(funcs, f)
	}
	return f
}

type decoder struct {
	c     *compiler
	e     *libEntry
	types []*Type
	vars  []*Var
	funcs []*Func
}

func (d *decoder) typ(i int) *Type {
	if t := d.types[i]; t != nil {
		return t
	}
	lt := d.e.Types[i]
	c := d.c
	var t *Type
	switch lt.Kind {
	case KBool:
		t = tBool
	case KInt:
		t = tInt
	case KUint:
		t = tUint
	case KFloat:
		t = tFloat
	case KMat:
		t = c.matType(lt.N)
	case KTexture:
		t = tTex
	case KSampler:
		t = tSamp
	case KVec, KArray, KBuffer:
		t = c.intern(&Type{Kind: lt.Kind, Elem: d.typ(lt.Elem - 1), N: lt.N})
	case KStruct:
		key := "go:" + lt.Key
		if old := c.types[key]; old != nil {
			t = old
			break
		}
		name := strings.TrimPrefix(lt.Name, "fgo_")
		if i := strings.LastIndexByte(name, '_'); i > 0 {
			if _, err := strconv.Atoi(name[i+1:]); err == nil {
				name = name[:i] // a suffix uniqueName added
			}
		}
		st := &Type{Kind: KStruct, GoName: lt.GoName, Key: lt.Key, Name: c.uniqueName("fgo_" + name)}
		for _, f := range lt.Fields {
			st.Fields = append(st.Fields, &Field{Name: f.Name, Type: d.typ(f.Type)})
		}
		c.types[key] = st
		c.types["struct "+st.Name] = st
		t = st
	default:
		panic("bad type")
	}
	d.types[i] = t
	return t
}

func (d *decoder) typeOpt(i int) *Type {
	if i == 0 {
		return nil
	}
	return d.types[i-1]
}

func (d *decoder) fn(lf libFunc, funcs []*Func) *Func {
	c := d.c
	// lf.Name is the name the declaring package gave it. Qualify it with
	// the package, so that it reads well next to this package's.
	base := lf.Name
	if i := strings.LastIndexByte(base, '_'); i > 0 {
		if _, err := strconv.Atoi(base[i+1:]); err == nil {
			base = base[:i]
		}
	}
	if rest, ok := strings.CutPrefix(base, "fgo_"); ok {
		base = "fgo_" + sanitize(lf.Pkg) + "_" + rest
	}
	f := &Func{Name: c.uniqueName(base), GoName: lf.GoName, key: lf.Key, pkg: lf.Pkg, Result: d.typeOpt(lf.Result)}
	d.vars = nil
	for _, v := range lf.Vars {
		d.vars = append(d.vars, &Var{Name: v.Name, Type: d.types[v.Type]})
	}
	for _, p := range lf.Params {
		f.Params = append(f.Params, d.vars[p])
	}
	d.funcs = funcs
	f.Body = d.stmts(lf.Body)
	return f
}

func (d *decoder) at(x any, n *libNode) {
	if n.P == "" {
		return
	}
	file, line, col := n.P, 0, 0
	if i := strings.LastIndexByte(file, ':'); i >= 0 {
		col, _ = strconv.Atoi(file[i+1:])
		file = file[:i]
	}
	if i := strings.LastIndexByte(file, ':'); i >= 0 {
		line, _ = strconv.Atoi(file[i+1:])
		file = file[:i]
	}
	b := d.c.bases[file]
	if b == nil {
		b = syntax.NewTrimmedFileBase(file, true)
		d.c.bases[file] = b
	}
	d.c.pos[x] = syntax.MakePos(b, uint(line), uint(col))
}

func (d *decoder) stmts(list []*libNode) []Stmt {
	var out []Stmt
	for _, n := range list {
		out = append(out, d.stmt(n))
	}
	return out
}

func (d *decoder) exprs(list []*libNode) []Expr {
	var out []Expr
	for _, n := range list {
		out = append(out, d.expr(n))
	}
	return out
}

func (d *decoder) opt(list []*libNode) Expr {
	if len(list) == 0 {
		return nil
	}
	return d.expr(list[0])
}

func (d *decoder) stmt(n *libNode) Stmt {
	switch n.K {
	case "decl":
		return &Decl{V: d.vars[n.V-1], Init: d.opt(n.X)}
	case "assign":
		return &Assign{LHS: d.expr(n.X[0]), RHS: d.expr(n.X[1])}
	case "expr":
		return &ExprStmt{X: d.expr(n.X[0])}
	case "if":
		s := &If{Cond: d.expr(n.X[0]), Then: d.stmts(n.Y), Else: d.stmts(n.Z)}
		d.at(s, n)
		return s
	case "loop":
		s := &Loop{Cond: d.opt(n.X), Body: d.stmts(n.Y), Post: d.stmts(n.Z)}
		d.at(s, n)
		return s
	case "block":
		return &Block{Body: d.stmts(n.Y)}
	case "branch":
		return &Branch{Break: n.N == 1}
	case "return":
		return &Return{Results: d.exprs(n.X)}
	}
	panic("bad statement " + n.K)
}

func (d *decoder) expr(n *libNode) Expr {
	switch n.K {
	case "const":
		var v constant.Value
		switch constant.Kind(n.N) {
		case constant.Bool:
			v = constant.MakeBool(n.S == "true")
		case constant.Int:
			v = constant.MakeFromLiteral(n.S, token.INT, 0)
		default:
			num, den, _ := strings.Cut(n.S, "/")
			r, ok := new(big.Rat).SetString(num + "/" + den)
			if !ok {
				panic("bad constant")
			}
			v = constant.Make(r)
		}
		if v.Kind() == constant.Unknown {
			panic("bad constant")
		}
		return &Const{T: d.typeOpt(n.T), Val: v}
	case "ref":
		return &Ref{V: d.vars[n.V-1]}
	case "unary":
		return &Unary{Op: syntax.Operator(n.N), X: d.expr(n.X[0])}
	case "binary":
		e := &Binary{Op: syntax.Operator(n.N), X: d.expr(n.X[0]), Y: d.expr(n.X[1]), T: d.typeOpt(n.T)}
		d.at(e, n)
		return e
	case "conv":
		return &Conv{T: d.typeOpt(n.T), X: d.expr(n.X[0])}
	case "field":
		return &FieldOf{X: d.expr(n.X[0]), I: n.N, T: d.typeOpt(n.T)}
	case "swizzle":
		var parts []int
		for _, c := range n.S {
			parts = append(parts, int(c-'0'))
		}
		return &Swizzle{X: d.expr(n.X[0]), Parts: parts, T: d.typeOpt(n.T)}
	case "index":
		return &Index{X: d.expr(n.X[0]), I: d.expr(n.X[1]), T: d.typeOpt(n.T)}
	case "call":
		e := &Call{Fn: d.funcs[n.F-1], Args: d.exprs(n.X)}
		d.at(e, n)
		return e
	case "intrinsic":
		e := &Intrinsic{Name: n.S, Args: d.exprs(n.X), T: d.typeOpt(n.T)}
		d.at(e, n)
		return e
	case "composite":
		return &Composite{T: d.typeOpt(n.T), Elems: d.exprs(n.X)}
	case "zero":
		return &Zero{T: d.typeOpt(n.T)}
	}
	panic("bad expression " + n.K)
}
