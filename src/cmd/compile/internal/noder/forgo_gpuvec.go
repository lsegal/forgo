// Copyright 2027 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/fgogpu"
	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types2"
)

// forgoLowerVecOps rewrites the operators on fgo/gpu vectors and
// matrices (see types2/forgo_gpuvec.go) into ordinary Go, once the GPU
// functions have been compiled from the operators themselves. It
// reports whether it rewrote any, so that the package must be type
// checked again.
//
// A vector operator becomes a call of a generic helper declared once in
// the package, which computes the result part by part:
//
//	p*1664525 + 1013904223
//
// becomes
//
//	_fgoVec3AddVS(_fgoVec3MulVS(p, 1664525), 1013904223)
//
// with
//
//	func _fgoVec3MulVS[T gpu.Scalar](a gpu.Vec3[T], s T) gpu.Vec3[T] {
//		return gpu.Vec3[T]{a.X * s, a.Y * s, a.Z * s}
//	}
//
// The helpers take their operands in source order, so they are
// evaluated as the operators' are. An assignment operation x op= y
// becomes x = helper(x, y) when evaluating x has no effect, and
// helperTo(&x, y) otherwise. A matrix product m * v becomes
// (m).MulVec(v), and m * n becomes (m).Mul(n).
func forgoLowerVecOps(m posMap, info *types2.Info, files []*syntax.File) bool {
	r := &forgoVecRewriter{m: m, need: map[string]string{}, seen: map[any]bool{}}
	for _, f := range files {
		for _, d := range f.DeclList {
			r.node(reflect.ValueOf(d))
		}
	}
	if r.n == 0 {
		return false
	}
	file, gpuName := forgoGPUFile(files, nil)
	if file == nil {
		base.ErrorfAt(m.makeXPos(r.first), 0, "operators on %s vectors need package %s imported by a file of this package", fgogpu.GPUPkg, fgogpu.GPUPkg)
		base.ErrorExit()
	}
	names := make([]string, 0, len(r.need))
	for name := range r.need {
		names = append(names, name)
	}
	sort.Strings(names)
	var src strings.Builder
	src.WriteString("package p\n")
	for _, name := range names {
		src.WriteString(strings.ReplaceAll(r.need[name], "_fgoGPU.", gpuName+"."))
	}
	pf, err := syntax.Parse(syntax.NewFileBase("<gpu vector operators>"), strings.NewReader(src.String()), nil, nil, 0)
	if err != nil {
		base.FatalfAt(m.makeXPos(r.first), "forgo: parsing generated vector operators: %v\n%s", err, src.String())
	}
	for _, d := range pf.DeclList {
		forgoSetPos(d, file.Pos())
	}
	file.DeclList = append(file.DeclList, pf.DeclList...)
	return true
}

type forgoVecRewriter struct {
	m     posMap
	n     int
	first syntax.Pos
	need  map[string]string // helper name -> declaration
	seen  map[any]bool
}

var (
	forgoExprType       = reflect.TypeFor[syntax.Expr]()
	forgoStmtType       = reflect.TypeFor[syntax.Stmt]()
	forgoSimpleStmtType = reflect.TypeFor[syntax.SimpleStmt]()
)

// node rewrites the operators in the syntax tree v, a syntax.Node or a
// slice or interface holding them.
func (r *forgoVecRewriter) node(v reflect.Value) {
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			r.node(v.Elem())
		}
	case reflect.Slice:
		for i := range v.Len() {
			r.slot(v.Index(i))
		}
	case reflect.Pointer:
		if v.IsNil() || v.Elem().Kind() != reflect.Struct {
			return
		}
		if _, ok := v.Interface().(syntax.Node); !ok || r.seen[v.Interface()] {
			return
		}
		r.seen[v.Interface()] = true
		s := v.Elem()
		for i := range s.NumField() {
			if s.Type().Field(i).Name == "Target" { // BranchStmt.Target points back up the tree
				continue
			}
			if f := s.Field(i); f.CanSet() {
				r.slot(f)
			}
		}
	}
}

// slot rewrites the syntax tree held by the settable value f, replacing
// it when it is an expression or statement that is rewritten.
func (r *forgoVecRewriter) slot(f reflect.Value) {
	switch f.Type() {
	case forgoExprType:
		if !f.IsNil() {
			f.Set(reflect.ValueOf(r.expr(f.Interface().(syntax.Expr))))
		}
		return
	case forgoStmtType, forgoSimpleStmtType:
		if !f.IsNil() {
			if s, ok := f.Interface().(*syntax.AssignStmt); ok {
				if repl := r.assign(s); repl != nil {
					f.Set(reflect.ValueOf(repl))
					return
				}
			}
		}
	}
	r.node(f)
}

func (r *forgoVecRewriter) expr(e syntax.Expr) syntax.Expr {
	if x, ok := e.(*syntax.Operation); ok {
		if repl := r.operation(x); repl != nil {
			return repl
		}
	}
	r.node(reflect.ValueOf(e))
	return e
}

func forgoVecType(e syntax.Expr) (n int, ok bool) {
	tv := e.GetTypeInfo()
	if tv.Type == nil || !tv.IsValue() { // not the union of a constraint, Vec2[T] | Vec3[T]
		return 0, false
	}
	n, _, ok = types2.ForgoGPUVec(tv.Type)
	return n, ok
}

var forgoVecOpNames = map[syntax.Operator]string{
	syntax.Add: "Add", syntax.Sub: "Sub", syntax.Mul: "Mul", syntax.Div: "Div",
	syntax.Rem: "Rem", syntax.And: "And", syntax.Or: "Or", syntax.Xor: "Xor", syntax.AndNot: "AndNot",
	syntax.Shl: "Shl", syntax.Shr: "Shr",
}

// operation returns the rewritten form of x, or nil when x is not a
// vector or matrix operator.
func (r *forgoVecRewriter) operation(x *syntax.Operation) syntax.Expr {
	if x.Y == nil {
		n, ok := forgoVecType(x.X)
		if !ok || n == 0 {
			return nil
		}
		var name string
		switch x.Op {
		case syntax.Add:
			p := &syntax.ParenExpr{X: r.expr(x.X)}
			p.SetPos(x.Pos())
			return p
		case syntax.Sub:
			name = r.helper(n, "Neg", "")
		case syntax.Xor:
			name = r.helper(n, "Com", "")
		default:
			return nil
		}
		return r.call(x.Pos(), name, r.expr(x.X))
	}
	xn, xok := forgoVecType(x.X)
	yn, yok := forgoVecType(x.Y)
	opName, ok := forgoVecOpNames[x.Op]
	if !xok && !yok || !ok {
		return nil
	}
	a, b := r.expr(x.X), r.expr(x.Y)
	if xok && xn == 0 { // matrix products
		method := "MulVec"
		if yok && yn == 0 {
			method = "Mul"
		}
		return r.methodCall(x.Pos(), a, method, b)
	}
	form, n := "", xn
	switch {
	case xok && !yok:
		form = "VS"
	case !xok:
		form, n = "SV", yn
	}
	return r.call(x.Pos(), r.helper(n, opName, form), a, b)
}

// assign returns the rewritten form of s when it is an assignment
// operation on a vector, or nil.
func (r *forgoVecRewriter) assign(s *syntax.AssignStmt) syntax.SimpleStmt {
	if s.Op == 0 || s.Op == syntax.Def || s.Rhs == nil {
		return nil
	}
	n, ok := forgoVecType(s.Lhs)
	opName, isOp := forgoVecOpNames[s.Op]
	if !ok || n == 0 || !isOp {
		return nil
	}
	form := ""
	if _, yok := forgoVecType(s.Rhs); !yok {
		form = "VS"
	}
	name := r.helper(n, opName, form)
	rhs := r.expr(s.Rhs)
	r.node(reflect.ValueOf(s.Lhs)) // rewrite operators in index expressions
	if forgoPure(s.Lhs) {
		as := &syntax.AssignStmt{Lhs: s.Lhs, Rhs: r.call(s.Pos(), name, forgoCopyNode(s.Lhs, nil).(syntax.Expr), rhs)}
		as.SetPos(s.Pos())
		return as
	}
	if !s.Lhs.GetTypeInfo().Addressable() {
		base.ErrorfAt(r.m.makeXPos(s.Pos()), 0, "vector assignment operation %s= on %s: assign the result with = instead", s.Op, syntax.String(s.Lhs))
		return &syntax.EmptyStmt{}
	}
	addr := &syntax.Operation{Op: syntax.And, X: s.Lhs}
	addr.SetPos(s.Pos())
	es := &syntax.ExprStmt{X: r.call(s.Pos(), r.helperTo(n, opName, form), addr, rhs)}
	es.SetPos(s.Pos())
	return es
}

// forgoPure reports whether evaluating e, an assignable expression, has
// no effect, so it can be evaluated twice.
func forgoPure(e syntax.Expr) bool {
	switch e := e.(type) {
	case *syntax.Name, *syntax.BasicLit:
		return true
	case *syntax.ParenExpr:
		return forgoPure(e.X)
	case *syntax.SelectorExpr:
		return forgoPure(e.X)
	case *syntax.IndexExpr:
		return forgoPure(e.X) && forgoPure(e.Index)
	case *syntax.Operation:
		// *p: dereferencing a nil p panics the same way both times.
		return e.Op == syntax.Mul && e.Y == nil && forgoPure(e.X)
	}
	return false
}

func (r *forgoVecRewriter) call(pos syntax.Pos, name string, args ...syntax.Expr) syntax.Expr {
	r.note(pos)
	fn := syntax.NewName(pos, name)
	c := &syntax.CallExpr{Fun: fn, ArgList: args}
	c.SetPos(pos)
	return c
}

func (r *forgoVecRewriter) methodCall(pos syntax.Pos, recv syntax.Expr, method string, arg syntax.Expr) syntax.Expr {
	r.note(pos)
	p := &syntax.ParenExpr{X: recv}
	p.SetPos(pos)
	sel := &syntax.SelectorExpr{X: p, Sel: syntax.NewName(pos, method)}
	sel.SetPos(pos)
	c := &syntax.CallExpr{Fun: sel, ArgList: []syntax.Expr{arg}}
	c.SetPos(pos)
	return c
}

func (r *forgoVecRewriter) note(pos syntax.Pos) {
	if r.n == 0 {
		r.first = pos
	}
	r.n++
}

// The constraints of the helpers' type parameters: the gpu element types
// with integer operators, and the types of shift counts.
const (
	forgoVecInt   = "interface{ ~int32 | ~uint32 | ~int | ~uint }"
	forgoVecCount = "interface{ ~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr }"
)

var forgoVecOpText = map[string]string{
	"Add": "+", "Sub": "-", "Mul": "*", "Div": "/", "Rem": "%", "And": "&", "Or": "|", "Xor": "^", "AndNot": "&^",
	"Shl": "<<", "Shr": ">>", "Neg": "-", "Com": "^",
}

// helper declares the helper for op (Neg and Com are unary) on vectors
// of n parts, in form "" (two vectors, or one for a unary operator),
// "VS" (a vector and a number) or "SV" (a number and a vector), and
// returns its name. Its declaration uses _fgoGPU as the name of package
// fgo/gpu.
func (r *forgoVecRewriter) helper(n int, op, form string) string {
	name := fmt.Sprintf("_fgoVec%d%s%s", n, op, form)
	if _, ok := r.need[name]; ok {
		return name
	}
	vec := fmt.Sprintf("_fgoGPU.Vec%d[_fgoT]", n)
	constraint := "_fgoGPU.Scalar"
	switch op {
	case "Rem", "And", "Or", "Xor", "AndNot", "Shl", "Shr", "Com":
		constraint = forgoVecInt
	}
	tparams := "_fgoT " + constraint
	params := "_fgoA, _fgoB " + vec
	sym := forgoVecOpText[op]
	part := func(c string) string { return "_fgoA." + c + " " + sym + " _fgoB." + c }
	switch {
	case op == "Neg" || op == "Com":
		params = "_fgoA " + vec
		part = func(c string) string { return sym + "_fgoA." + c }
	case form == "VS" && (op == "Shl" || op == "Shr"):
		tparams += ", _fgoS " + forgoVecCount
		params = "_fgoA " + vec + ", _fgoB _fgoS"
		part = func(c string) string { return "_fgoA." + c + " " + sym + " _fgoB" }
	case form == "VS":
		params = "_fgoA " + vec + ", _fgoB _fgoT"
		part = func(c string) string { return "_fgoA." + c + " " + sym + " _fgoB" }
	case form == "SV":
		params = "_fgoA _fgoT, _fgoB " + vec
		part = func(c string) string { return "_fgoA " + sym + " _fgoB." + c }
	}
	var parts []string
	for _, c := range []string{"X", "Y", "Z", "W"}[:n] {
		parts = append(parts, part(c))
	}
	r.need[name] = fmt.Sprintf("func %s[%s](%s) %s { return %s{%s} }\n", name, tparams, params, vec, vec, strings.Join(parts, ", "))
	return name
}

// helperTo declares the helper for an assignment operation through a
// pointer to its vector operand, and returns its name.
func (r *forgoVecRewriter) helperTo(n int, op, form string) string {
	opName := r.helper(n, op, form)
	name := opName + "To"
	decl := r.need[opName]
	// Reuse the operator's type parameters and operands.
	tparams := decl[strings.Index(decl, "[")+1 : strings.Index(decl, "](")]
	params := decl[strings.Index(decl, "](")+2 : strings.Index(decl, ") _fgoGPU")]
	vec := fmt.Sprintf("_fgoGPU.Vec%d[_fgoT]", n)
	params = strings.Replace(params, "_fgoA, _fgoB "+vec, "_fgoA *"+vec+", _fgoB "+vec, 1)
	params = strings.Replace(params, "_fgoA "+vec, "_fgoA *"+vec, 1)
	r.need[name] = fmt.Sprintf("func %s[%s](%s) { *_fgoA = %s(*_fgoA, _fgoB) }\n", name, tparams, params, opName)
	return name
}
