---
title: Typed macros — `//fgo:macro typed`
nav: Typed macros
description: Macros that expand during type checking and can ask for the types of their arguments.
---

An ordinary [macro](macros.html) expands before type checking, so it can't
know the type of an argument. A macro marked `//fgo:macro typed` expands
during type checking and can ask:

```go
import "comptime/ast"

// sqlArg converts x to what the driver takes.
//
//fgo:macro typed
func sqlArg(x ast.Node) ast.Node {
	t := x.Type()
	if t.Kind() == "array" && t.Len() == 16 && t.Elem().Kind() == "uint8" {
		return Quote(func() { uuidText(Splice(x)) }) // uuid.UUID and the like
	}
	return x
}

arg := sqlArg(userID) // arg has the type of the expansion
```

- `n.Type()` is the type of any expression: a local variable, a field, a
  call, something from an imported package, or a type itself. Invalid
  arguments are ordinary type errors. Types have a `Kind`, `Name`, `PkgPath`
  and `String`, their parts (`Elem`, `Key`, `Len`, `Fields`, `Methods`,
  `Params`, `Results`, `TypeArgs`, `Underlying`), and relations
  (`Identical`, `AssignableTo`, `ConvertibleTo`, `Implements`,
  `Comparable`). `Splice(t)` or `t.Node()` writes the type in the expansion.
- `n.Mode()` tells types, constants, variables, packages and so on apart, and
  is `""` if `n` is not valid. `n.Value()` works for any constant, not only
  literals. `n.AssignableTo(t)` takes a constant's value into account.
- It works for the [holes in a string](interpolated-strings.html) too:
  `text.Parts()[1].Type()`.
- `ast.Lookup("name")` finds what is in scope at the call.
- A string literal's type is `untyped string`. Use `t.Default()` to treat it
  like a `string`.

## Expansion order {#typed-order}

The call has the type of what it expands to, so the result can be passed to
another typed macro, and `macro(...)?` works. Typed macro calls are expanded
after all ordinary ones, in the order in which their types are needed: those
in the arguments first, then statement by statement, and package-level
declarations when something first refers to them. If a call needs a type
that depends on its own expansion, that is an error.

## Limits {#typed-limits}

- In a generic function a macro call is expanded once, so a type can be a
  type parameter.
- A comptime function with typed macro calls in it can't be run before those
  calls are expanded.

Typed macros can be [exported](cross-package.html) like ordinary ones, and
forgopls expands them the way the compiler does.

Runnable: [examples/macrotyped](https://github.com/lsegal/forgo/blob/release-branch.go1.27/examples/macrotyped/main.fgo).
