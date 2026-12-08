// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package ast lets //fgo:macro functions look into and build syntax.
//
// A macro's parameters are the syntax of the call's arguments, as Nodes, and
// its result is the Node that replaces the call. [Declare] also adds
// package-level declarations. This macro turns record("id", "name") into a
// call of a new function that returns a new struct type:
//
//	//fgo:macro
//	func record(columns ...ast.Node) ast.Node {
//		var fields []ast.Node
//		for _, c := range columns {
//			fields = append(fields, ast.Field(ast.Ident(c.Value()), ast.Ident("string")))
//		}
//		row := ast.Ident("row")
//		newRow := ast.Ident("newRow")
//		ast.Declare(
//			ast.TypeDecl(row, ast.StructType(fields...)),
//			ast.FuncDecl(newRow, ast.FuncType(nil, []ast.Node{ast.Field(ast.None(), row)}),
//				ast.Return(ast.Composite(row))),
//		)
//		return ast.Call(newRow)
//	}
//
// Nodes mix freely with templates: Splice puts a Node into a Quote template,
// and what Quote returns is a Node. Nodes never change, so one can be used
// in several places.
//
// The package only works while the compiler (or vet or forgopls) expands a
// macro, in the macro itself and in the //fgo:comptime functions it calls.
// Anywhere else its functions panic.
//
// # Names
//
// What a macro declares never gets in the way of other code. Every
// variable, constant, type, function, parameter and label that is declared
// with an identifier from [Ident] or from a template gets a new name, in
// each expansion. Identifiers with the same name in the same expansion
// refer to it wherever it is in scope, whichever template or function they
// are from. If the macro declares nothing by that name, the identifier means
// what it means where the macro is called. For a macro of another package,
// that is only so for identifiers from [Ident]: those in templates, and
// predeclared ones, mean what they do in the macro's own file. To refer to a
// declaration or macro of that package, use a template: Quote(func() { name }).
//
// Identifiers in the call's arguments, and those from [CallerIdent], are the
// caller's: they keep their name and only refer to the caller's
// declarations. Declaring one is how a macro declares something for its
// caller to use.
//
// Struct fields, methods and init functions keep their names. In a composite
// literal of a type that the macro did not declare, a key that is just an
// identifier is taken to be a field's name; put a variable that is a map key
// in parentheses. Embedding a type that the macro declares makes a field with
// the type's new name.
//
// # Errors
//
// A macro reports what is wrong with its arguments with [Node.Error],
// [Node.ErrorAt] and [Node.ErrorRange]. This one takes a string of words, and
// points at each one that is too long:
//
//	//fgo:macro
//	func words(text ast.Node) ast.Node {
//		s := text.StringValue()
//		start := 0
//		for i := 0; i <= len(s); i++ {
//			if i == len(s) || s[i] == ' ' || s[i] == '\n' {
//				if i-start > 8 {
//					text.ErrorRange(start, i, "word is too long: "+s[start:i])
//				}
//				start = i + 1
//			}
//		}
//		return text
//	}
//
// # Holes in strings
//
// A macro can take a string literal with Go expressions in it. [Node.Parts]
// splits it into its text and the expressions, which are in ${ and }. This
// macro turns join(`a ${x} b`) into "a " + fmt.Sprint(x) + " b":
//
//	//fgo:macro
//	func join(text ast.Node) ast.Node {
//		parts := text.Parts()
//		sum := parts[0]
//		for i := 1; i < len(parts); i += 2 {
//			hole := ast.Call(ast.Selector(ast.Ident("fmt"), ast.Ident("Sprint")), parts[i])
//			sum = ast.Binary("+", ast.Binary("+", sum, hole), parts[i+1])
//		}
//		return sum
//	}
//
// This is not a new kind of literal. ${ only means something to a macro that
// calls Parts, and only in the literals it calls it on. In all others,
// including the arguments of other macros, it is text.
//
// Between ${ and } is any one Go expression, in which there can be braces,
// strings, comments and newlines. Its identifiers are the caller's, like those
// in other arguments, and what it refers to is used if the expansion has it.
// That is also so if the literal is from a macro's template: the names in its
// holes are never the macro's.
//
// To have ${ in the text, write $${. Dollar signs right before a brace come in
// pairs that each stand for one, so $$${x} is a dollar sign and then a hole.
// Anywhere else they stand for themselves: $1, $$ and $x need no escape.
//
// Parts looks at the value of the literal. In a raw string, a hole cannot have
// a raw string in it. In an interpreted one, quotes and backslashes in a hole
// are escaped like those in the text: "${m[\"key\"]}".
//
// # Kinds and children
//
// [Node.Children] returns the parts of a node in a fixed order. An optional
// part that is absent is [None]. A list is a node of kind List with the
// items as its children, or None if it is empty. "..." stands for any number
// of children.
//
//	Ident         (see Node.Name)
//	Literal       (see Node.Value)
//	Composite     type or None, elements...
//	KeyValue      key, value
//	FuncLit       FuncType, Block
//	Paren         expression
//	Selector      expression, Ident
//	Index         expression, indices or type arguments...
//	Slice         expression, low or None, high or None, max or None
//	TypeAssert    expression, type
//	Call          function, arguments... (Op is "..." for f(x...))
//	Unary         operand (pointer types too)
//	Binary        left, right
//	Try           expression
//
//	ArrayType     length or None for [...]T, element type
//	SliceType     element type
//	StructType    Fields...
//	InterfaceType Fields...: methods, and embedded types without a name
//	FuncType      List of parameter Fields, List of result Fields
//	MapType       key type, element type
//	ChanType      element type (Op is "chan", "chan<-" or "<-chan")
//	EnumType      Variants...
//	Variadic      element type
//
//	Empty
//	Block         statements...
//	ExprStmt      expression
//	Send          channel, value
//	IncDec        operand
//	Assign        List of left sides, List of right sides
//	Go, Defer     Call
//	Return        results...
//	Branch        label or None (Op is "break", "continue", "goto" or "fallthrough")
//	Labeled       label, statement
//	If            init or None, condition, Block, else or None
//	PostfixIf     statement, condition
//	For           init or None, condition or None, post or None, Block
//	Range         key or None, value or None, expression, Block
//	Switch        init or None, tag or None, Cases...
//	TypeSwitch    init or None, variable or None, expression, Cases...
//	Select        Comms...
//	Throw         expression
//	With          variable, value, Block
//	DeclStmt      declarations...
//
//	ConstDecl     List of names, type or None, List of values
//	VarDecl       List of names, type or None, List of values
//	TypeDecl      name, List of type parameter Fields, type (Op is "=" for an alias)
//	FuncDecl      receiver Field or None, name, List of type parameter Fields, FuncType, Block
//
//	Field         name or None, type, tag or None
//	Variant       name, List of Fields
//	Case          List of expressions or None for default, statements...
//	Comm          send or receive or None for default, statements...
package ast

// A Node is a piece of syntax, or [None].
type Node struct{ _ byte }

// The values of [Node.Kind].
const (
	KindNone = "None"

	// Expressions.
	KindIdent      = "Ident"
	KindLiteral    = "Literal"
	KindComposite  = "Composite"
	KindKeyValue   = "KeyValue"
	KindFuncLit    = "FuncLit"
	KindParen      = "Paren"
	KindSelector   = "Selector"
	KindIndex      = "Index"
	KindSlice      = "Slice"
	KindTypeAssert = "TypeAssert"
	KindCall       = "Call"
	KindUnary      = "Unary"
	KindBinary     = "Binary"
	KindTry        = "Try"

	// Types.
	KindArrayType     = "ArrayType"
	KindSliceType     = "SliceType"
	KindStructType    = "StructType"
	KindInterfaceType = "InterfaceType"
	KindFuncType      = "FuncType"
	KindMapType       = "MapType"
	KindChanType      = "ChanType"
	KindEnumType      = "EnumType"
	KindVariadic      = "Variadic"

	// Statements.
	KindEmpty      = "Empty"
	KindBlock      = "Block"
	KindExprStmt   = "ExprStmt"
	KindSend       = "Send"
	KindIncDec     = "IncDec"
	KindAssign     = "Assign"
	KindGo         = "Go"
	KindDefer      = "Defer"
	KindReturn     = "Return"
	KindBranch     = "Branch"
	KindLabeled    = "Labeled"
	KindIf         = "If"
	KindPostfixIf  = "PostfixIf"
	KindFor        = "For"
	KindRange      = "Range"
	KindSwitch     = "Switch"
	KindTypeSwitch = "TypeSwitch"
	KindSelect     = "Select"
	KindThrow      = "Throw"
	KindWith       = "With"
	KindDeclStmt   = "DeclStmt"

	// Declarations.
	KindConstDecl = "ConstDecl"
	KindVarDecl   = "VarDecl"
	KindTypeDecl  = "TypeDecl"
	KindFuncDecl  = "FuncDecl"

	// Parts of other nodes.
	KindList    = "List"
	KindField   = "Field"
	KindVariant = "Variant"
	KindCase    = "Case"
	KindComm    = "Comm"

	// Syntax macros can pass around but not look into.
	KindOther = "Other"
)

// Kind returns the kind of node n is, such as [KindCall].
func (n Node) Kind() string { panic(notInMacro) }

// Children returns the parts of n. The package documentation lists them for
// each kind of node.
func (n Node) Children() []Node { panic(notInMacro) }

// Name returns the name of n, an identifier.
func (n Node) Name() string { panic(notInMacro) }

// Op returns n's operator or keyword, or "".
func (n Node) Op() string { panic(notInMacro) }

// Value returns the value of n, a string, rune or number literal. A number
// may have a sign. If n is anything else, the macro call is an error, which
// is reported where n is. Macro bodies can use the result as it is, like that
// of the builtin Literal. Comptime functions are type-checked, so they need a
// type assertion or type switch to string, int or float64, or
// [Node.StringValue] or [Node.IntValue].
func (n Node) Value() any { panic(notInMacro) }

// StringValue is like [Node.Value] for a string literal.
func (n Node) StringValue() string { panic(notInMacro) }

// IntValue is like [Node.Value] for an integer or rune literal.
func (n Node) IntValue() int { panic(notInMacro) }

// Parts splits n, a string literal, at its ${expr} holes. The result is the
// text before the first hole, its expression, the text up to the next hole, and
// so on, and ends with the text after the last hole. So it has an odd number of
// nodes, and those at odd indices are the expressions. The text is a string
// literal each time, which can be empty. [Node.ErrorAt] and [Node.ErrorRange]
// take offsets into its value, and report errors where that is in n.
//
// If a hole has a syntax error, the macro call fails with it, and it is
// reported where it is in n.
func (n Node) Parts() []Node { panic(notInMacro) }

// File returns the name of the file that n is in, without its directory.
func (n Node) File() string { panic(notInMacro) }

// Line returns the line that n starts on.
func (n Node) Line() int { panic(notInMacro) }

// Column returns the column that n starts at, in bytes. The first is 1.
func (n Node) Column() int { panic(notInMacro) }

// Error makes the macro call fail with the error msg, which is reported where
// n is. The macro goes on, so that it can report more errors. What it returns
// and declares is ignored then, and it can return [None].
func (n Node) Error(msg string) { panic(notInMacro) }

// ErrorAt is like [Node.Error] for an error at a byte offset into the value
// of n, a string literal. The error is reported at the line and column of the
// source that the byte comes from, also if there are newlines or escape
// sequences before it. The offset can be the length of the value.
func (n Node) ErrorAt(offset int, msg string) { panic(notInMacro) }

// ErrorRange is like [Node.ErrorAt] for an error about the bytes from start up
// to end. Compile errors only have the start. Editors can show the range.
func (n Node) ErrorRange(start, end int, msg string) { panic(notInMacro) }

const notInMacro = "comptime/ast: only works while a macro expands"

// None returns the absence of a Node, for optional parts. The zero Node is
// the same.
func None() Node { panic(notInMacro) }

// Declare adds the package-level declarations decls to the package that the
// macro is called in. Each is from [TypeDecl], [FuncDecl] or the like, or is
// a template that is a declaration.
func Declare(decls ...Node) { panic(notInMacro) }

// Expressions.

// Ident returns an identifier that is the macro's own: see Names in the
// package documentation.
func Ident(name string) Node { panic(notInMacro) }

// CallerIdent returns an identifier that means what it does where the macro
// is called. Declaring it declares it for the caller.
func CallerIdent(name string) Node { panic(notInMacro) }

// Lit returns an untyped literal with value v: a string, number or bool.
func Lit(v any) Node { panic(notInMacro) }

// Selector returns x.sel.
func Selector(x, sel Node) Node { panic(notInMacro) }

// Index returns x[indices]: an element, or a generic function or type with
// its type arguments.
func Index(x Node, indices ...Node) Node { panic(notInMacro) }

// Slice returns x[low:high], or x[low:high:max]. Each can be [None].
func Slice(x, low, high, max Node) Node { panic(notInMacro) }

// TypeAssert returns x.(typ).
func TypeAssert(x, typ Node) Node { panic(notInMacro) }

// Paren returns (x). Nodes do not need it for precedence.
func Paren(x Node) Node { panic(notInMacro) }

// Unary returns op x. Op is one of + - ! ^ * & <- ~.
func Unary(op string, x Node) Node { panic(notInMacro) }

// Binary returns x op y.
func Binary(op string, x, y Node) Node { panic(notInMacro) }

// Call returns fun(args), which is also a conversion if fun is a type.
func Call(fun Node, args ...Node) Node { panic(notInMacro) }

// CallSpread returns fun(args...), which spreads the last of args.
func CallSpread(fun Node, args ...Node) Node { panic(notInMacro) }

// Composite returns typ{elems}. Typ is [None] if it is left out. Elements
// can be from [KeyValue].
func Composite(typ Node, elems ...Node) Node { panic(notInMacro) }

// KeyValue returns key: value.
func KeyValue(key, value Node) Node { panic(notInMacro) }

// FuncLit returns a function literal.
func FuncLit(typ, body Node) Node { panic(notInMacro) }

// Try returns x?.
func Try(x Node) Node { panic(notInMacro) }

// Types. Named types are from [Ident], [Selector] and [Index].

// PointerType returns *elem.
func PointerType(elem Node) Node { panic(notInMacro) }

// ArrayType returns [length]elem, or [...]elem if length is [None].
func ArrayType(length, elem Node) Node { panic(notInMacro) }

// SliceType returns []elem.
func SliceType(elem Node) Node { panic(notInMacro) }

// MapType returns map[key]elem.
func MapType(key, elem Node) Node { panic(notInMacro) }

// ChanType returns a channel type. Dir is "chan", "chan<-" or "<-chan".
func ChanType(dir string, elem Node) Node { panic(notInMacro) }

// StructType returns a struct type with fields from [Field] and
// [TaggedField].
func StructType(fields ...Node) Node { panic(notInMacro) }

// InterfaceType returns an interface type. A method is a [Field] with a
// [FuncType], and an embedded type is one without a name.
func InterfaceType(methods ...Node) Node { panic(notInMacro) }

// FuncType returns a function type with parameters and results from
// [Field]. Both can be nil.
func FuncType(params, results []Node) Node { panic(notInMacro) }

// EnumType returns an enum type with variants from [Variant].
func EnumType(variants ...Node) Node { panic(notInMacro) }

// Variadic returns ...elem, the type of a last parameter.
func Variadic(elem Node) Node { panic(notInMacro) }

// Field returns a field, method, parameter, result or type parameter. Name
// is [None] if it has none.
func Field(name, typ Node) Node { panic(notInMacro) }

// TaggedField returns a struct field with a tag.
func TaggedField(name, typ Node, tag string) Node { panic(notInMacro) }

// Variant returns a variant of an enum. Fields can be nil.
func Variant(name Node, fields []Node) Node { panic(notInMacro) }

// Statements. An expression or declaration can be used as a statement as it
// is, and any statement as a block.

// EmptyStmt returns a statement that does nothing.
func EmptyStmt() Node { panic(notInMacro) }

// Block returns { stmts }.
func Block(stmts ...Node) Node { panic(notInMacro) }

// ExprStmt returns x as a statement.
func ExprStmt(x Node) Node { panic(notInMacro) }

// Send returns ch <- value.
func Send(ch, value Node) Node { panic(notInMacro) }

// IncDec returns x++ or x--.
func IncDec(op string, x Node) Node { panic(notInMacro) }

// Assign returns lhs op rhs. Op is =, := or an operator with =, such as +=.
func Assign(op string, lhs, rhs []Node) Node { panic(notInMacro) }

// Go returns go call.
func Go(call Node) Node { panic(notInMacro) }

// Defer returns defer call.
func Defer(call Node) Node { panic(notInMacro) }

// Return returns return results.
func Return(results ...Node) Node { panic(notInMacro) }

// Branch returns a statement "break", "continue" or "goto". Label can be
// [None], except for "goto".
func Branch(keyword string, label Node) Node { panic(notInMacro) }

// Fallthrough returns fallthrough.
func Fallthrough() Node { panic(notInMacro) }

// Labeled returns label: stmt.
func Labeled(label, stmt Node) Node { panic(notInMacro) }

// If returns if init; cond then else els. Init and els can be [None].
func If(init, cond, then, els Node) Node { panic(notInMacro) }

// For returns for init; cond; post body. All but body can be [None].
func For(init, cond, post, body Node) Node { panic(notInMacro) }

// Range returns for key, value op range x body. Op is = or :=. Key and value
// can be [None].
func Range(op string, key, value, x, body Node) Node { panic(notInMacro) }

// Switch returns switch init; tag { cases }. Init and tag can be [None].
// Cases are from [Case].
func Switch(init, tag Node, cases ...Node) Node { panic(notInMacro) }

// TypeSwitch returns switch init; name := x.(type) { cases }. Init and name
// can be [None].
func TypeSwitch(init, name, x Node, cases ...Node) Node { panic(notInMacro) }

// Case returns a case of a switch, or its default case if exprs is empty.
func Case(exprs []Node, body ...Node) Node { panic(notInMacro) }

// Select returns select { cases }. Cases are from [Comm].
func Select(cases ...Node) Node { panic(notInMacro) }

// Comm returns a case of a select, or its default case if comm is [None].
func Comm(comm Node, body ...Node) Node { panic(notInMacro) }

// Throw returns throw x.
func Throw(x Node) Node { panic(notInMacro) }

// With returns with name := value body.
func With(name, value, body Node) Node { panic(notInMacro) }

// DeclStmt returns decls, which are all constants, all variables or all
// types, declared together.
func DeclStmt(decls ...Node) Node { panic(notInMacro) }

// Declarations.

// ConstDecl returns const names typ = values. Typ can be [None].
func ConstDecl(names []Node, typ Node, values []Node) Node { panic(notInMacro) }

// VarDecl returns var names typ = values. Typ can be [None], or values nil.
func VarDecl(names []Node, typ Node, values []Node) Node { panic(notInMacro) }

// TypeDecl returns type name typ.
func TypeDecl(name, typ Node) Node { panic(notInMacro) }

// AliasDecl returns type name = typ.
func AliasDecl(name, typ Node) Node { panic(notInMacro) }

// GenericType returns type name[tparams] typ, with type parameters from
// [Field].
func GenericType(name Node, tparams []Node, typ Node) Node { panic(notInMacro) }

// FuncDecl returns a function declaration.
func FuncDecl(name, typ, body Node) Node { panic(notInMacro) }

// GenericFunc returns a declaration of a generic function, with type
// parameters from [Field].
func GenericFunc(name Node, tparams []Node, typ, body Node) Node { panic(notInMacro) }

// MethodDecl returns a method declaration. The receiver is from [Field].
func MethodDecl(recv, name, typ, body Node) Node { panic(notInMacro) }
