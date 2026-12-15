---
title: Macros and comptime functions from other packages
nav: Across packages
description: Export macros and comptime functions from a library and call them from importing packages, with the build cache intact.
---

A package can export [macros](macros.html) and [comptime functions](functions.html)
like anything else, by giving them a capitalized name:

```go
package sql

import "example.com/sql/parse"

//fgo:macro
func Query(db, q Node) Node {
	return Quote(func() {
		run(Splice(db), Splice(q), parse.Options{Strict: strict})
	})
}

//fgo:comptime
func Columns(table string) int { return parse.Count(table) * perTable }
```

```go
import "example.com/sql" // or import db "example.com/sql", or a dot import

rows := sql.Query(conn, "SELECT 1")
const n = sql.Columns("a, b")
```

- Names in a template mean what they mean in the macro's own file: its
  package's declarations (unexported ones too, such as `run` and `strict`
  above, and unexported fields and methods), its imports, and the
  predeclared identifiers, whatever the caller has declared or imported. A
  name that is none of those is looked up where the macro is called.
- The packages a macro uses don't have to be imported by its caller, and an
  import that only a macro call or a macro's body uses is not unused.
- A comptime function can use the unexported comptime functions, constants
  and types (with their comptime methods) of its package, and the exported
  ones of the packages it imports. An importer can call the comptime methods
  of what it returns: `const n = sql.Parse("...").Columns()`.
- Errors in an expansion are reported at the template, the `comptime/ast`
  call or the argument they are in. Debug information and stack traces have
  the line of the call.
- `comptime/embed` paths in a macro or comptime function are relative to the
  directory of the package calling it, so a library can read its caller's
  files. A library's own files can be read into a constant of the library,
  which its macros and its comptime functions can use (see the [build inputs](../packages/embed.html#embed-build-inputs)
  of `comptime/embed`).

The source of these functions travels in the package's export data, next to
its types, so it works with the build cache, and changing only the body of a
macro, or of something it uses at compile time, rebuilds the importers.
