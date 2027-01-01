---
title: Building syntax with `comptime/ast`
nav: Building syntax
description: Look into macro arguments and build expressions, types, statements and declarations from computed parts, with hygienic names.
---

Templates have a fixed shape. To build syntax out of computed parts, or to
look into an argument, a [macro](macros.html) imports `comptime/ast`:

```go
import "comptime/ast"

// record("ID", "Name") is a new struct with those string fields.
//
//fgo:macro
func record(names ...ast.Node) ast.Node {
	var fields []ast.Node
	for _, n := range names {
		fields = append(fields, ast.Field(ast.Ident(n.Value()), ast.Ident("string")))
	}
	row := ast.Ident("row")
	ast.Declare(
		ast.TypeDecl(row, ast.StructType(fields...)),
		Quote(func() { var count int }),
	)
	return Quote(func() {
		func() row { count++; return row{} }()
	})
}

var r = record("ID", "Name") // r.ID and r.Name are strings
```

- A `Node` has a `Kind`, `Children`, an identifier's `Name`, an operator's
  `Op`, a literal's `Value`, and a source position (`File`, `Line`,
  `Column`). There is a constructor for every kind of expression, type,
  statement and declaration. The [package documentation](https://github.com/lsegal/forgo/blob/release-branch.go1.28/src/comptime/ast/ast.go)
  lists them all.
- `ast.Declare` adds package-level types, functions, variables and constants
  to the package that calls the macro.
- `Splice` takes any node, and `Quote` returns one, so templates and
  constructors mix.
- Made nodes are compiled on the line of the macro call. `ast.At(pos, n)`
  puts the nodes the macro made in `n` at the start of `pos` instead, so a
  statement rebuilt from an argument keeps that argument's line in the
  debugger and in errors.

Runnable: [examples/macronodes](https://github.com/lsegal/forgo/blob/release-branch.go1.28/examples/macronodes/main.fgo)
makes a struct and a parser for it from a column list.

## Names {#macro-names}

What a macro declares never collides with the caller's names or with another
expansion, and the caller can't refer to it by name. Variables, parameters,
labels, types and functions a macro declares get a new name in each
expansion, such as `_row_1`. All templates and nodes of one expansion see
the same declarations. A name the macro uses but does not declare means what
it means at the call, or, in a template of another package's macro, what it
means there (see [macros from other packages](cross-package.html)).
`ast.Ident("name")` can't refer to another package's declarations or macros,
but `Quote(func() { name })` can.

Names in the arguments stay the caller's. To declare or use a caller-visible
name that is not in an argument, use `ast.CallerIdent("name")`.

Struct fields and methods keep their names. In a composite literal of a type
the macro did not declare, `k` in `{k: v}` is taken to be a field; write
`{(k): v}` if it is a variable of the macro and the type is a map.
