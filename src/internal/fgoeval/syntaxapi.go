// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"go/constant"
	"go/token"
	"slices"
	"strings"
)

// This file implements the functions, methods and constants of comptime/ast.

// nodeFuncs has the functions of comptime/ast that make a node out of its
// parts: the kind of node, and what each argument is, which becomes its
// text or its next child.
//
//	op      an operator or keyword, one of those in nodeOps
//	ident   an identifier
//	expr    an expression
//	stmt    a statement, an expression or a declaration
//	block   a block, or a statement to put in one
//	field, variant, case, comm, func
//	[expr]  a slice of expressions, as a List
//	[ident], [field]
//
// "?" after it means that it can be None, or an empty slice. "..." means
// that it is variadic, and each argument is a child.
//
// A "-" stands for a child that is absent, rather than for an argument.
var nodeFuncs = map[string]struct{ kind, text, args string }{
	"Selector":   {KindSelector, "", "expr ident"},
	"Index":      {KindIndex, "", "expr expr..."},
	"Slice":      {KindSlice, "", "expr expr? expr? expr?"},
	"TypeAssert": {KindTypeAssert, "", "expr expr"},
	"Paren":      {KindParen, "", "expr"},
	"Unary":      {KindUnary, "", "op expr"},
	"Binary":     {KindBinary, "", "op expr expr"},
	"Call":       {KindCall, "", "expr expr..."},
	"CallSpread": {KindCall, "...", "expr expr..."},
	"Composite":  {KindComposite, "", "expr? expr..."},
	"KeyValue":   {KindKeyValue, "", "expr expr"},
	"FuncLit":    {KindFuncLit, "", "func block"},
	"Try":        {KindTry, "", "expr"},

	"PointerType":   {KindUnary, "*", "expr"},
	"ArrayType":     {KindArrayType, "", "expr? expr"},
	"SliceType":     {KindSliceType, "", "expr"},
	"MapType":       {KindMapType, "", "expr expr"},
	"ChanType":      {KindChanType, "", "op expr"},
	"StructType":    {KindStructType, "", "field..."},
	"InterfaceType": {KindInterfaceType, "", "field..."},
	"FuncType":      {KindFuncType, "", "[field]? [field]?"},
	"EnumType":      {KindEnumType, "", "variant..."},
	"Variadic":      {KindVariadic, "", "expr"},
	"Field":         {KindField, "", "ident? expr -"},
	"TaggedField":   {KindField, "", "ident? expr tag"},
	"Variant":       {KindVariant, "", "ident [field]?"},

	"Block":       {KindBlock, "", "stmt..."},
	"ExprStmt":    {KindExprStmt, "", "expr"},
	"Send":        {KindSend, "", "expr expr"},
	"IncDec":      {KindIncDec, "", "op expr"},
	"Assign":      {KindAssign, "", "op [expr] [expr]"},
	"Go":          {KindGo, "", "expr"},
	"Defer":       {KindDefer, "", "expr"},
	"Return":      {KindReturn, "", "expr..."},
	"Branch":      {KindBranch, "", "op ident?"},
	"Labeled":     {KindLabeled, "", "ident stmt"},
	"If":          {KindIf, "", "stmt? expr block else?"},
	"For":         {KindFor, "", "stmt? expr? stmt? block"},
	"Range":       {KindRange, "", "op expr? expr? expr block"},
	"Switch":      {KindSwitch, "", "stmt? expr? case..."},
	"TypeSwitch":  {KindTypeSwitch, "", "stmt? ident? expr case..."},
	"Select":      {KindSelect, "", "comm..."},
	"Case":        {KindCase, "", "[expr]? stmt..."},
	"Comm":        {KindComm, "", "stmt? stmt..."},
	"Throw":       {KindThrow, "", "expr"},
	"With":        {KindWith, "", "ident expr block"},
	"ConstDecl":   {KindConstDecl, "", "[ident] expr? [expr]?"},
	"VarDecl":     {KindVarDecl, "", "[ident] expr? [expr]?"},
	"TypeDecl":    {KindTypeDecl, "", "ident - expr"},
	"AliasDecl":   {KindTypeDecl, "=", "ident - expr"},
	"FuncDecl":    {KindFuncDecl, "", "- ident - func block"},
	"GenericType": {KindTypeDecl, "", "ident [field] expr"},
	"GenericFunc": {KindFuncDecl, "", "- ident [field] func block"},
	"MethodDecl":  {KindFuncDecl, "", "field ident - func block"},
	"DeclStmt":    {KindDeclStmt, "(", "decl..."},
	"EmptyStmt":   {KindEmpty, "", ""},
	"Fallthrough": {KindBranch, "fallthrough", "-"},
}

// nodeOps has the operators and keywords of each kind that has them.
var nodeOps = map[string][]string{
	KindUnary:    {"+", "-", "!", "^", "*", "&", "<-", "~"},
	KindBinary:   {"||", "&&", "==", "!=", "<", "<=", ">", ">=", "+", "-", "|", "^", "*", "/", "%", "&", "&^", "<<", ">>"},
	KindChanType: {"chan", "chan<-", "<-chan"},
	KindIncDec:   {"++", "--"},
	KindAssign:   {"=", ":=", "+=", "-=", "|=", "^=", "*=", "/=", "%=", "&=", "&^=", "<<=", ">>="},
	KindBranch:   {"break", "continue", "goto", "fallthrough"},
	KindRange:    {"=", ":="},
}

// NodePackage is the path of the package this file implements.
const NodePackage = "comptime/ast"

// HasNode reports whether comptime/ast declares name.
func HasNode(name string) bool {
	_, isConst := NodeConst(name)
	return isConst || nodeTypes[Qualified(NodePackage, name)] != nil || slices.Contains(NodeFuncs(), name)
}

// NodeFuncs returns the names of comptime/ast's functions, in order.
func NodeFuncs() []string {
	names := []string{"Ident", "CallerIdent", "Lit", "None", "Declare", "Lookup", "At"}
	for name := range nodeFuncs {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// NodeConst returns the value of comptime/ast's constant called name.
func NodeConst(name string) (constant.Value, bool) {
	kind, ok := strings.CutPrefix(name, "Kind")
	if _, isKind := syntaxClasses[kind]; !ok || !isKind && kind != KindNone {
		return nil, false
	}
	return constant.MakeString(kind), true
}

// NodeCall calls comptime/ast's function fn at pos with args, in which a
// final args... is spread out. Expansion e is nil outside macros.
func NodeCall(e *Expansion, pos any, fn string, args []Value) Value {
	if e == nil {
		Fail("forgo: ast.%s can only be called while a macro expands", fn)
	}
	nargs := func(n int) {
		if len(args) != n {
			Fail("forgo: ast.%s takes %d argument(s), not %d", fn, n, len(args))
		}
	}
	switch fn {
	case "None":
		nargs(0)
		return NodeVal{}
	case "Ident", "CallerIdent":
		nargs(1)
		name := ScalarString(args[0], "ast."+fn)
		if !token.IsIdentifier(name) {
			Fail("forgo: ast.%s: %q is not an identifier", fn, name)
		}
		return NodeVal{&Syntax{Kind: KindIdent, Text: name, Fresh: fn == "Ident", Pos: pos}}
	case "Lookup":
		nargs(1)
		return e.lookup(pos, ScalarString(args[0], "ast.Lookup"))
	case "Lit":
		nargs(1)
		return NodeVal{LiteralSyntax(pos, Scalar(args[0], "ast.Lit"))}
	case "At":
		nargs(2)
		at := nodeArg(fn, args[0])
		if at == nil {
			Fail("forgo: ast.At: cannot use None as the position")
		}
		return NodeVal{positioned(nodeArg(fn, args[1]), at.Start().Pos)}
	case "Declare":
		for _, a := range args {
			d := nodeArg(fn, a)
			if c := classOf(d); c != classDecl && (c != classStmt || d.Kind != KindDeclStmt) {
				Fail("forgo: ast.Declare: cannot use %s where a declaration is needed", describe(d))
			}
			e.decls = append(e.decls, d)
		}
		return nil
	}

	f, ok := nodeFuncs[fn]
	if !ok {
		Fail("forgo: undefined: ast.%s", fn)
	}
	n := &Syntax{Kind: f.kind, Text: f.text, Pos: pos, End: pos}
	params := strings.Fields(f.args)
	i := 0
	for _, p := range params {
		if p == "-" {
			n.Kids = append(n.Kids, nil)
			continue
		}
		if p, variadic := strings.CutSuffix(p, "..."); variadic {
			for _, a := range args[min(i, len(args)):] {
				n.Kids = append(n.Kids, nodePart(fn, p, nodeArg(fn, a)))
			}
			i = max(i, len(args))
			break
		}
		if i >= len(args) {
			Fail("forgo: not enough arguments for ast.%s", fn)
		}
		a := args[i]
		i++
		p, optional := strings.CutSuffix(p, "?")
		switch {
		case p == "op":
			n.Text = ScalarString(a, "ast."+fn)
			if !slices.Contains(nodeOps[n.Kind], n.Text) {
				Fail("forgo: ast.%s: invalid operator %q", fn, n.Text)
			}
		case p == "tag":
			n.Kids = append(n.Kids, LiteralSyntax(pos, constant.MakeString(ScalarString(a, "ast."+fn))))
		case p[0] == '[':
			list := &Syntax{Kind: KindList, Pos: pos}
			for _, a := range nodeList(fn, a) {
				list.Kids = append(list.Kids, nodePart(fn, p[1:len(p)-1], nodeArg(fn, a)))
			}
			if len(list.Kids) > 0 {
				n.Kids = append(n.Kids, list)
			} else if optional {
				n.Kids = append(n.Kids, nil)
			} else {
				Fail("forgo: ast.%s: the list must not be empty", fn)
			}
		default:
			k := nodeArg(fn, a)
			if k != nil || !optional {
				k = nodePart(fn, p, k)
			}
			n.Kids = append(n.Kids, k)
		}
	}
	if i < len(args) {
		Fail("forgo: too many arguments for ast.%s", fn)
	}
	checkNode(fn, n)
	return NodeVal{n}
}

// positioned returns n with the nodes that the macro made, which are not from
// the macro call's arguments, at pos. Nodes are never changed, so it copies
// them.
func positioned(n *Syntax, pos any) *Syntax {
	if n == nil || n.Src != nil && !n.Template {
		return n
	}
	c := *n
	c.Pos, c.Placed = pos, true
	if c.End != nil {
		c.End = pos
	}
	c.Kids = make([]*Syntax, len(n.Kids))
	for i, k := range n.Kids {
		c.Kids[i] = positioned(k, pos)
	}
	return &c
}

// checkNode fails if n, made by ast's function fn, is not what the parser
// could have returned.
func checkNode(fn string, n *Syntax) {
	bad := func(why string) { Fail("forgo: ast.%s: %s", fn, why) }
	switch n.Kind {
	case KindIndex:
		if len(n.Kids) < 2 {
			bad("an index is needed")
		}
	case KindSlice:
		if n.Kids[3] != nil && n.Kids[2] == nil {
			bad("a slice with a capacity needs an upper bound")
		}
	case KindCall:
		if n.Text == "..." && len(n.Kids) < 2 {
			bad("an argument to spread is needed")
		}
	case KindGo, KindDefer:
		if n.Kids[0].Kind != KindCall {
			bad("a call is needed")
		}
	case KindAssign:
		if l, r := len(n.Kids[0].Kids), len(n.Kids[1].Kids); n.Text != "=" && n.Text != ":=" && (l != 1 || r != 1) {
			bad(n.Text + " takes one operand on each side")
		}
		if n.Text == ":=" {
			for _, k := range n.Kids[0].Kids {
				nodePart(fn, "ident", k)
			}
		}
	case KindRange:
		if n.Kids[0] == nil && n.Kids[1] != nil {
			bad("a range with a value needs a key, which can be _")
		}
	case KindBranch:
		if l := n.Kids[0]; n.Text == "goto" && l == nil || n.Text == "fallthrough" && l != nil {
			bad("wrong label for " + n.Text)
		}
	case KindConstDecl, KindVarDecl:
		if n.Kids[1] == nil && n.Kids[2] == nil && n.Kind == KindVarDecl {
			bad("a type or a value is needed")
		}
	case KindDeclStmt:
		for _, d := range n.Kids {
			if d.Kind != n.Kids[0].Kind || d.Kind == KindFuncDecl {
				bad("only constants, only variables or only types can be declared together")
			}
		}
	}
}

// nodeArg returns argument v of ast's function fn as a node.
func nodeArg(fn string, v Value) *Syntax {
	switch v := v.(type) {
	case NodeVal:
		return v.Syntax
	case Unset:
		return nil // the zero value of a variable of type Node
	case TypeVal:
		Fail("forgo: ast.%s: a Type is not a node; use its Node method", fn)
	case constant.Value:
		Fail("forgo: ast.%s: %s is not a node; use ast.Lit for a literal", fn, v)
	}
	Fail("forgo: ast.%s: argument is not a node", fn)
	panic("unreachable")
}

func nodeList(fn string, v Value) []Value {
	switch v := v.(type) {
	case ArrayVal:
		return v.Elems
	case Nil:
		return nil
	}
	Fail("forgo: ast.%s: argument is not a []ast.Node", fn)
	panic("unreachable")
}

// nodePart returns n as a part of the kind that nodeFuncs calls what.
func nodePart(fn, what string, n *Syntax) *Syntax {
	ok := false
	switch what {
	case "ident":
		if ok = n != nil && n.Kind == KindIdent; !ok {
			what = "identifier"
		}
	case "expr":
		ok, what = n.IsExpr(), "expression"
	case "func":
		ok, what = n != nil && n.Kind == KindFuncType, "function type"
	case "stmt", "block", "else":
		switch c := classOf(n); {
		case what == "block" && (c == classExpr || c == classStmt || c == classDecl && n.Kind != KindFuncDecl):
			return AsBlock(n)
		case what == "else" && c == classStmt && n.Kind != KindIf:
			return AsBlock(n)
		case c == classExpr || c == classStmt || c == classDecl && n.Kind != KindFuncDecl:
			return AsStmt(n)
		}
		what = "statement"
	case "decl":
		if n != nil && n.Kind == KindDeclStmt && len(n.Kids) == 1 {
			n = n.Kids[0] // quoted
		}
		ok, what = classOf(n) == classDecl, "declaration"
	case "field":
		ok = classOf(n) == classField
	case "variant":
		ok = classOf(n) == classVariant
	case "case":
		ok = classOf(n) == classCase
	case "comm":
		ok = classOf(n) == classComm
	}
	if !ok {
		Fail("forgo: ast.%s: cannot use %s as %s", fn, describe(n), what)
	}
	return n
}

// A NodeHost knows the positions in the host's tree.
type NodeHost interface {
	// NewPos returns the position of a node made by the call src of the
	// host's tree.
	NewPos(src any) any

	// Position returns where pos is. The file has no directory, so that
	// what macros do does not depend on where the source is.
	Position(pos any) (file string, line, col int)

	// End returns where the source text of n ends, or nil if that is not
	// known.
	End(n *Syntax) any

	// Move returns the position that is cols bytes after pos, or if lines
	// is not 0, after the start of the line that many lines below.
	Move(pos any, lines, cols int) any

	// ParseExpr parses src, the expression in a hole of string literal lit.
	// Function at returns where a byte of it is, or the one after it.
	ParseExpr(lit *Syntax, src string, at func(offset int) any) (*Syntax, *Diag)

	// OpenHole is called for a hole whose end is not known, which is an error
	// that is reported already, with the rest of its first line. The other
	// parameters are as for ParseExpr.
	OpenHole(lit *Syntax, src string, at func(offset int) any)
}

// failAt fails with an error at n, if it is part of the macro's arguments.
func failAt(n *Syntax, msg string) {
	if n.Src == nil {
		Fail("forgo: %s", msg)
	}
	panic(Error{Err: &ArgError{Node: n.Src, Msg: msg}})
}

// NodeMethod calls method m of comptime/ast's Node on v.
func NodeMethod(e *Expansion, h NodeHost, v NodeVal, m string, args []Value) Value {
	isError := m == "Error" || m == "ErrorAt" || m == "ErrorRange"
	if len(args) != 0 && !isError {
		Fail("forgo: ast.Node's method %s takes no arguments", m)
	}
	n := v.Syntax
	if n == nil {
		switch m {
		case "Kind":
			return constant.MakeString(KindNone)
		case "Children":
			return ArrayVal{}
		}
		Fail("forgo: cannot call %s on None", m)
	}
	if isError {
		nodeError(e, h, n, m, args)
		return nil
	}
	switch m {
	case "Kind":
		return constant.MakeString(n.Kind)
	case "Children":
		elems := make([]Value, len(n.Kids))
		for i, k := range n.Kids {
			elems[i] = NodeVal{k}
		}
		return ArrayVal{Elems: elems}
	case "Parts":
		return nodeParts(e, h, n)
	case "Name":
		if n.Kind != KindIdent {
			Fail("forgo: cannot call Name on %s", describe(n))
		}
		return constant.MakeString(n.Text)
	case "Op":
		return constant.MakeString(opText(n))
	case "Value", "StringValue", "IntValue":
		lit := n.LiteralValue()
		switch {
		case lit == nil && m == "Value":
			failAt(n, "argument must be a literal")
		case m == "StringValue" && (lit == nil || lit.Kind() != constant.String):
			failAt(n, "argument must be a string literal")
		case m == "IntValue" && (lit == nil || lit.Kind() != constant.Int):
			failAt(n, "argument must be an integer literal")
		}
		return lit
	case "File", "Line", "Column":
		file, line, col := h.Position(n.Start().Pos)
		switch m {
		case "Line":
			return constant.MakeInt64(int64(line))
		case "Column":
			return constant.MakeInt64(int64(col))
		}
		return constant.MakeString(file)
	}
	Fail("forgo: ast.Node has no method %s", m)
	panic("unreachable")
}

func opText(n *Syntax) string {
	switch n.Kind {
	case KindIdent, KindLiteral, KindDeclStmt:
		return ""
	}
	return n.Text
}
