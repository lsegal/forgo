# forgo

`forgo` is a fork of Go (currently synced to the 1.28 release branch) that adds
Nim-style compile-time execution and AST macros, plus Rust-style `?`
error-propagation, `throw` for failing a function out with a new error,
a Ruby/Perl-style postfix `if` for one-line guard clauses, and struct
literal arguments whose type comes from the parameter (`f({A: 1})`).

Using a coding agent on a forgo codebase? Point it at [AGENTS.md](AGENTS.md)
— it tells the agent when to reach for `?`, `throw`, postfix `if`,
`//fgo:comptime`, and `//fgo:macro` instead of plain-Go idioms,
including the rule that a forgo codebase should never hand-write `return
..., err` just to propagate or introduce an error — that's what `?` and
`throw` are for.

## Installing a prebuilt release

```bash
# Linux / macOS
curl -fsSL https://github.com/lsegal/forgo/releases/latest/download/install.sh | sh
```

```powershell
# Windows
irm https://github.com/lsegal/forgo/releases/latest/download/install.ps1 | iex
```

Both scripts install the latest [GitHub release](https://github.com/lsegal/forgo/releases)
to `~/.forgo` by default. Pass a specific version (`sh install.sh v0.2.0`, or
`-Version v0.2.0` on Windows) to install that release instead of latest; set
`FORGO_INSTALL_DIR`/`FORGO_REPO` env vars to change the install location or
fork. After installing, point `GOROOT` at the install directory and add its
`bin/` to `PATH` (the script prints the exact commands), then run `forgo`
(e.g. `forgo build`, `forgo run`). The release tarball also includes
`forgopls` in `bin/` — see the VS Code extension below.

Once installed, `forgo upgrade` (alias `forgo update`) re-runs the same
install script to pull the latest release over the current installation —
no need to re-fetch and re-run the one-liner above by hand. Pass a version
to install that instead of latest (`forgo upgrade v0.4.0`); it honors the
same `FORGO_INSTALL_DIR`/`FORGO_REPO` env vars as the scripts.

### VS Code extension

Forgo source lives in `.fgo` files (alongside plain `.go` files, which still
compile as before). The [Forgo VS Code extension](editors/vscode) adds `.fgo`
syntax highlighting for `?`, `//fgo:comptime`, and `//fgo:macro`, plus a
language client backed by **forgopls** — a build of
[gopls](https://pkg.go.dev/golang.org/x/tools/gopls) that understands `?`
well enough to type-check it correctly, and folds `//fgo:comptime`
constants and expands `//fgo:macro` calls the way the compiler does. A
macro call has the type of its expansion, and an error inside an expansion
is reported at the call, or at the argument it comes from. That includes
macros and comptime functions of other packages, and editing one updates the
packages that use it.
The extension also builds a package when you save one of its files, to
show the errors only the compiler finds (`//fgo:nogc`, `with`, comptime
evaluation), since forgopls only type-checks.
`forgopls` ships in the toolchain install above; download the extension's
`.vsix` from the [latest release](https://github.com/lsegal/forgo/releases)
and install it with:

```bash
code --install-extension forgo-<version>.vsix
```

or in VS Code: Extensions view → `...` menu → **Install from VSIX...**. See
[editors/vscode/README.md](editors/vscode/README.md) for settings and
building from source.

```go
//fgo:comptime
func calculateFactorial(n int) int {
	result := 1
	for i := 1; i <= n; i++ {
		result *= i
	}
	return result
}

//fgo:comptime
func factorialMessage(n int) string {
	return fmt.Sprintf("Factorial of %d is %d", n, calculateFactorial(n))
}

// Evaluated entirely by the compiler.
const factFive = calculateFactorial(5)
const msg = factorialMessage(5)
```

See [examples/factorial](examples/factorial/main.fgo) for a runnable version,
including proof that `factFive` is a real constant (it sizes an array).

Files using forgo-specific syntax use the `.fgo` extension instead of `.go`
— the toolchain treats the two identically everywhere (`forgo build`,
`forgo run`, `forgo test`, module resolution), so a package can freely mix
both. Files that are plain Go keep the `.go` extension.

## What's new

### `//fgo:comptime` functions

A function marked `//fgo:comptime` is ordinary Go — it type-checks and
compiles normally, and can be called at runtime like any other function.
Additionally, when it (or a chain of comptime functions calling each other)
is invoked directly as the initializer of a `const` declaration with
constant-foldable arguments, the compiler evaluates it during type-checking
and folds the result into a real Go constant — so it can be used anywhere
the language requires a constant expression (array lengths, other `const`
declarations, etc.).

Supported inside a comptime function body:

- locals of the basic types, with Go's semantics for them: integers wrap
  around at their type's size, integer division truncates, shifts and
  bitwise operators work, and conversions like `uint64(x)`, `byte(x)`,
  `string(r)` and `[]byte(s)` convert;
- `if`, `for` loops (3-clause, condition-only, and `range` over an int, a
  string, a slice or a map), `switch` (with `fallthrough`), `break` and
  `continue`, with or without a label, compound assignment, `++`/`--`;
- slices and arrays: literals, `make`, `append`, `len`, `cap`, indexing,
  element assignment, and slicing (of strings too); structs and maps with
  string keys, including `v, ok := m[k]`;
- methods with value and pointer receivers, on the package's named types,
  including methods and fields promoted from embedded fields, method values
  (`p.next`) and calls through an interface. A method needs its own
  `//fgo:comptime`;
- type assertions (`x.(T)`, and with `, ok`) and type switches. The type must
  be a predeclared one, one of the package, one that an imported package's
  comptime code uses, or made of those;
- pointers: `&x`, `&T{...}`, `new`, `*p`, fields through a pointer and
  comparison with `nil`;
- function literals, which share the variables they use with the code around
  them, and function values as arguments, results and fields;
- generic functions and generic types with their methods, with explicit or
  inferred type arguments;
- multiple results, and named ones;
- constants declared in the function, also in groups that use `iota` or
  repeat the previous value, and outside it, of this or another package;
- calls to other `//fgo:comptime` functions, including those of imported
  packages, and a small allow-list of real stdlib calls (`fmt.Sprintf`,
  `strconv.Itoa`, and the
  [`comptime/embed`](#comptimeembed--compile-time-file-reads) helpers
  below).

Anything else (`defer`, `goto`, `select`, goroutines, channels, enums,
package-level variables, ...) reports a compile error at its own position if
it is reached.

That is enough for a parser:

```go
type node struct {
	op          byte
	num         int
	left, right *node
}

type parser struct {
	src string
	pos int
}

//fgo:comptime
func (p *parser) binary(op byte, operand func() *node) *node {
	n := operand()
	for p.pos < len(p.src) && p.src[p.pos] == op {
		p.pos++
		n = &node{op: op, left: n, right: operand()}
	}
	return n
}

//fgo:comptime
func (p *parser) number() *node {
	n := &node{}
	for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
		n.num = n.num*10 + int(p.src[p.pos]-'0')
		p.pos++
	}
	return n
}

//fgo:comptime
func (n *node) eval() int {
	switch n.op {
	case '+':
		return n.left.eval() + n.right.eval()
	case '*':
		return n.left.eval() * n.right.eval()
	}
	return n.num
}

//fgo:comptime
func calc(src string) int {
	p := &parser{src: src}
	return p.binary('+', func() *node { return p.binary('*', p.number) }).eval()
}

const answer = calc("2+4*10") // 42
```

A `const`'s value cannot hold pointers or functions, so a result made of
them is an error: return what you compute from them instead. A comptime
function can return a slice, struct or map, which folds into a constant laid
out in the binary's data (see "Non-scalar (struct/slice/map) consts" below),
so building a table at compile time allocates nothing at run time:

```go
//fgo:comptime
func squares(n int) []int {
	s := make([]int, n)
	for i := range n {
		s[i] = i * i
	}
	return s
}

const sq = squares(1000)
```

Called at run time, a comptime function is nogc code: it is a
[`//fgo:nogc`](#fgonogc--reference-counted-memory-no-gc) root.

Folding only triggers for `const` initializers, not other
constant-expression contexts written directly as a call (an array length,
a `case` label, etc.) — go through an intermediate `const` if you need
that. The function can be from another package (`const n = pkg.F(3)`): see
[Macros and comptime functions from other packages](#macros-and-comptime-functions-from-other-packages).

### `//fgo:macro` functions — AST macros

A function marked `//fgo:macro` receives the *unevaluated* syntax tree of
each of its call-site arguments and returns a syntax tree that is spliced
into the caller's code in place of the macro call — before type checking
runs. Macro functions are never type-checked or compiled themselves; they
exist purely at compile time and are removed from the AST once expanded.

```go
//fgo:macro
func double(x Node) Node {
	return Quote(func() {
		Splice(x) + Splice(x)
	})
}

double(compute()) // expands to: compute() + compute()
```

- `Quote(func(){ ... })` captures the function literal's body as an AST
  template without evaluating it. A single-expression template unwraps so
  the macro can be used in expression position; anything else is treated as
  a statement-position macro.
- `Splice(x)` marks a point in a quoted template where the tree bound to
  macro variable `x` (a macro parameter, or something quoted) is
  substituted in. `x` can be any expression. A computed int, float, string
  or bool is substituted as an untyped literal.
- `Literal(x)` is the value of macro argument `x`, which must be a string
  or number literal, optionally signed or in parentheses. Anything else is
  a compile error at that argument.
- `Node` is [`comptime/ast`](src/comptime/ast/ast.go)'s `ast.Node` (see
  below). Macro signatures are never type-checked, so the plain name works
  without importing the package. A last parameter can be `...Node`.

A macro body can use the control flow and locals that
[`//fgo:comptime` functions](#fgocomptime-functions) support, and can call
comptime functions of its own and imported packages, `fmt.Sprintf`, `strconv.Itoa`,
`comptime/embed` and `comptime/json`. So a macro can parse the text it is
given and expand to different code depending on what it finds:

```go
//fgo:comptime
func isNumber(s string) bool { ... }

//fgo:macro
func column(s Node) Node {
	name := Literal(s)
	if isNumber(name) {
		return Quote(func() { columnByIndex(Splice(parseInt(name))) })
	}
	return Quote(func() { columnByName(Splice(name)) })
}

column("3")     // expands to: columnByIndex(3)
column("email") // expands to: columnByName("email")
column(x)       // compile error at x: argument must be a literal
```

A comptime function only takes syntax if its parameter is an `ast.Node` or
`[]ast.Node`: otherwise pass it `Literal(x)`, not `x`. A macro that fails, or
whose expansion never ends, is an ordinary compile error at the macro call.

Macro bodies and the comptime functions they call can use package-level
constants, including those of imported packages. Two kinds are compile errors:
a constant whose value depends on the macro using it, and one of the package
being compiled whose value needs something comptime functions can't use, such
as `unsafe.Sizeof`. See
[examples/macrocomptime](examples/macrocomptime/main.fgo) for a runnable
version.

#### Building syntax with `comptime/ast`

Templates have a fixed shape. To build syntax out of computed parts, or to
look into an argument, import `comptime/ast`:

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
  statement and declaration. The package documentation lists them all.
- `ast.Declare` adds package-level types, functions, variables and constants
  to the package that calls the macro.
- `Splice` takes any node, and `Quote` returns one, so templates and
  constructors mix.

See [examples/macronodes](examples/macronodes/main.fgo) for a runnable
version that makes a struct and a parser for it from a column list.

#### Names

What a macro declares never collides with the caller's names or with another
expansion, and the caller can't refer to it by name. Variables, parameters,
labels, types and functions a macro declares get a new name in each
expansion, such as `_row_1`. All templates and nodes of one expansion see
the same declarations. A name the macro uses but does not declare means what
it means at the call, or, in a template of another package's macro, what it
means there (see below). `ast.Ident("name")` can't refer to another package's
declarations or macros, but `Quote(func() { name })` can.

Names in the arguments stay the caller's. To declare or use a caller-visible
name that is not in an argument, use `ast.CallerIdent("name")`.

Struct fields and methods keep their names. In a composite literal of a type
the macro did not declare, `k` in `{k: v}` is taken to be a field; write
`{(k): v}` if it is a variable of the macro and the type is a map.

#### Where macros expand

Macro calls are expanded everywhere an expression or statement can be,
including package-level `var` and `const` initializers, and recursively in
their own expansions. A macro is called by its name, or as `pkg.Macro(...)`
if it is from another package, unless a variable shadows either. A
macro that expands to a call to itself is an error.

See [examples/macros](examples/macros/main.fgo) for a runnable version with a
macro call everywhere a function body has room for one.

### Macros and comptime functions from other packages

A package can export macros and comptime functions like anything else, by
giving them a capitalized name:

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
  which its macros and its comptime functions can use (see
  [Build inputs](#build-inputs)).

The source of these functions travels in the package's export data, next to
its types, so it works with the build cache, and changing only the body of a
macro, or of something it uses at compile time, rebuilds the importers.

#### Reporting errors in arguments

With `comptime/ast`, a macro, or a comptime function it passes a node to, can
report errors exactly where they are, even inside a string literal:

```go
//fgo:macro
func words(text ast.Node) ast.Node {
	s := text.StringValue()
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ' ' || s[i] == '\n' {
			if i-start > 8 {
				text.ErrorRange(start, i, "word is too long: "+s[start:i])
			}
			start = i + 1
		}
	}
	return text
}
```

- `n.Error(msg)` reports an error at node `n`, `n.ErrorAt(offset, msg)` at a
  byte offset into the value of string literal `n`, and
  `n.ErrorRange(start, end, msg)` about a range of it. Offsets are mapped back
  to the line and column in the source, through newlines in raw strings and
  escape sequences in interpreted ones.
- The message is reported as it is. The macro goes on after it, so one call
  can report several errors. What the macro returns is ignored then.
- The rest of the package is still checked. Errors that the missing expansion
  could have caused, such as unused variables and undefined names, are left
  out until the macro calls expand.
- `forgo vet` reports the same errors at the same positions.

#### Strings with expressions in them

`n.Parts()` splits a string literal at its `${expr}` holes, so that a macro
can take text with Go expressions in it:

```go
//fgo:macro
func join(text ast.Node) ast.Node {
	parts := text.Parts() // text, hole, text, hole, ..., text
	sum := parts[0]
	for i := 1; i < len(parts); i += 2 {
		hole := ast.Call(ast.Selector(ast.Ident("fmt"), ast.Ident("Sprint")), parts[i])
		sum = ast.Binary("+", ast.Binary("+", sum, hole), parts[i+1])
	}
	return sum
}

join(`${user.Name} has ${len(items)} items`)
```

- The nodes at even indices are the text, as string literals that can be
  empty. Those at odd indices are the expressions. `ErrorAt` and `ErrorRange`
  on a piece of text report errors where it is in the whole literal.
- A hole has any one Go expression, also with braces, strings, comments,
  newlines and macro calls in it. Its names are the caller's. Variables and
  imports that only holes use count as used if the expansion has the hole, as
  with any other argument.
- Syntax errors, undefined names and type errors in a hole are reported at
  their line and column inside the literal.
- `$${` is `${` as text. Dollar signs right before a `{` come in pairs that
  each stand for one, so `$$${x}` is a dollar sign and then a hole. Anywhere
  else, as in `$1` and `$$`, they need no escape.
- Raw and interpreted strings both work. `Parts` looks at the string's value,
  so in an interpreted one, quotes in a hole are escaped: `"${m[\"key\"]}"`.
- There is no new kind of literal. `${` only has a meaning in the literals
  that a macro calls `Parts` on. In every other string, such as a shell script,
  and in arguments of macros that don't call it, it is text. That is why
  `forgofmt` leaves holes as they are, and editors color them as text.
- In forgopls, holes are code: hover, go to definition, references, rename and
  completion work in them. Completion also works before the closing `}` is
  there, on the line that the hole starts on. Changing a function's signature
  rewrites the calls in holes too, with the escapes that the string needs. If
  that is not possible, it is an error, and nothing changes.

See [examples/macroparts](examples/macroparts/main.fgo) for a runnable example.

#### Typed macros

An ordinary macro expands before type checking, so it can't know the type of
an argument. A macro marked `//fgo:macro typed` expands during type checking
and can ask:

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
- It works for the holes in a string too: `text.Parts()[1].Type()`.
- `ast.Lookup("name")` finds what is in scope at the call.
- A string literal's type is `untyped string`. Use `t.Default()` to treat it
  like a `string`.

The call has the type of what it expands to, so the result can be passed to
another typed macro, and `macro(...)?` works. Typed macro calls are expanded
after all ordinary ones, in the order in which their types are needed: those
in the arguments first, then statement by statement, and package-level
declarations when something first refers to them. If a call needs a type
that depends on its own expansion, that is an error.

Limits: in a generic function a macro call is expanded once, so a type can be
a type parameter. A comptime function with typed macro calls in it can't be
run before those calls are expanded. Typed macros can be exported like
ordinary ones.

See [examples/macrotyped](examples/macrotyped/main.fgo) for a runnable
version.

### Writing an embedded language as a library

Together, these features let a library check a language inside Go strings when
its callers are compiled. [examples/embeddedlang](examples/embeddedlang) has
two such libraries, each in a module of its own. One is for SQL:

```go
users := sql.Query(ctx, db, `
	SELECT id, email, created_at FROM users
	WHERE id = ${userID} AND deleted_at IS NULL
`)?
// users is []struct{ ID uuid.UUID; Email string; CreatedAt time.Time }
```

The columns come from the `.sql` files in the caller's `migrations` directory.
A `string` for `userID` is a compile error at `userID`, and an unknown column is
one at its name in the string. There is no generated file and no step to run
before `forgo build`, and forgo itself knows nothing about SQL. The other
library, [route](examples/embeddedlang/route/route.fgo), matches URL paths, and
is a better one to read first: its macro is about 30 lines.

A library like that has these parts:

1. **A typed macro** that is exported and takes the string. `text.Parts()`
   splits it into text and holes.
2. **A parser** made of `//fgo:comptime` functions, types and methods, which
   takes the text as strings. Have each token remember which part it is in, and
   its start and end there. Return errors as values and go on after one where
   that makes sense, so that a caller sees all mistakes at once.
3. **Facts from files**, if the language needs any. A path in `comptime/embed`
   is relative to the package that calls the macro, so a library can read its
   caller's schema. The files are build inputs: changing one recompiles the
   package.
4. **Checks of the holes**: `hole.AssignableTo(t)`, where `t` is a type of the
   library's, such as `Quote(func() { uuid.UUID }).Type()`. Names in a template
   mean what they do in the library, so the caller need not import `uuid`.
5. **Errors where they are**: `part.ErrorRange(start, end, msg)` for text, and
   `hole.Error(msg)` for a hole. Report all of them, then return.
6. **The expansion**. Keep it small: put what is the same for all calls in an
   ordinary function. Make the holes arguments of one call, as both examples do,
   so that each is evaluated once and in order. Never paste a hole's value into
   the text. `sql.Query` sends `$1` and binds the value. For a call that returns
   a value and an error, `?` works as for any other.

To test it, call the macro in ordinary tests, and keep packages with mistakes in
`testdata`, with the errors that `forgo build` should report for them: see
[main_test.fgo](examples/embeddedlang/main_test.fgo). `forgo vet` and forgopls
report the same errors, and editors show the types of the results. When the
files from step 3 change, so do the errors and types in the editor.

The SQL is a subset, for showing how this is done: `SELECT` from one table with
`WHERE`, `ORDER BY` and `LIMIT`, and six column types. The package
[documents it](examples/embeddedlang/sql/sql.fgo).

For real PostgreSQL, use [forgo-pgq](https://github.com/lsegal/forgo-pgq), a
library built the same way. Its `pgq.Query` and `pgq.Exec` macros check each
statement against the `.sql` files in the `migrations` directory nearest the
calling package when it is compiled, send each `${value}` as a parameter, and
run it through pgx. It handles `SELECT` with joins and subqueries, `INSERT`,
`UPDATE` and `DELETE`, and its source is a fuller example of the parts above.

### `?` — Rust-style error propagation

`expr?` evaluates `expr`, and if it produced a non-nil error, returns
immediately from the enclosing function with that error; otherwise it
evaluates to the non-error value, so it chains:

```go
func loadConfig(path string) (name string, err error) {
	f := open(path)?      // returns early if open fails
	cfg := parse(f)?.normalize()?
	name = cfg.Name
	return
}
```

- `?` only works inside a function (or func literal) whose **last result is
  a named `error`**, e.g. `func f() (T, err error)` or `func g() (err
  error)`. On error it assigns to that named result and does a naked
  `return`, relying on Go's automatic zero-initialization of the other named
  results.
- `expr?` used where a value is expected (`x := f()?`, `f()?.g()`, `if f()?
  { ... }`, ...) assumes `expr` returns exactly `(value, error)`.
- `expr?` used as a whole statement (`f()?` alone on a line) assumes `expr`
  returns only `error`. To discard a value explicitly instead, write `_ =
  f()?`.
- Chaining works because `?` is parsed as a postfix operator at the same
  precedence as `.`/`(...)`, so `foo()?.bar()?` parses as `(foo()?).bar()?`:
  the first `?` unwraps to `foo`'s value, `.bar()` is then called on it, and
  the second `?` unwraps that call's result.
- `?` works in an `if`/`for` init clause (including a bare, value-discarding
  `if f()?; cond { ... }`), in an `if` condition or `switch` tag (the init
  statement still runs first), in `switch`/`select` clause bodies, and in a
  `for` loop's `Cond`/`Post` clauses. It is an error in a `switch` case
  expression, whose cases are evaluated one at a time, and in a `select`
  case's send or receive. A
  loop using `?` in `Cond`/`Post` is rewritten to an equivalent form with the
  condition checked (and `break` on failure) at the top of the body and the
  post statement moved to the bottom; `continue` targeting that loop
  (bare or labeled) is redirected to run the post statement first, so nested
  loops are unaffected.
- `?` is lowered before type-checking, so it can't verify its assumption
  that `expr` returns `(value, error)` or bare `error` — a mismatched call
  surfaces as an ordinary type-checking error rather than a `?`-specific
  one. It also can't be used directly inside a labeled statement (`L: for
  f()? { }`) if that would require hoisting code before the label — move
  the fallible call above the label instead.

See [examples/tryop](examples/tryop/main.fgo) for a runnable version,
including the literal `foo()?.bar()?` chained form, and
[examples/tryop/loops.fgo](examples/tryop/loops.fgo) for `?` in loop headers,
`continue`/`break`, and labeled loops.

### `throw` — fail a function out with a new error

`throw EXPR` returns immediately from the enclosing function, passing
`EXPR` through as the last (`error`) result and a zero value for every
other result — it's shorthand for the `return nil, ..., err`-shaped guard
clause you'd otherwise write by hand:

```go
func makeThing(s string) (*Thing, error) {
	if s == "" {
		throw errors.New("empty")     // same as: return nil, errors.New("empty")
	}
	return &Thing{name: s}, nil
}
```

`throw "some text"` (a bare string literal) is sugar for `throw
errors.New("some text")` — the two forms are exactly equivalent:

```go
func makeThing(s string) (*Thing, error) {
	if s == "" {
		throw "empty"                 // same as: throw errors.New("empty")
	}
	return &Thing{name: s}, nil
}
```

- `throw` works in any function (or func literal) whose **last result's
  type is spelled `error`** — unlike `?`, it doesn't need that result to
  be *named*, since it builds the `return`'s value list directly instead
  of relying on Go's naked-return zero-initialization.
- Every result before the last needs a zero value the compiler can work
  out from its syntax alone: pointer, slice, map, chan, func, interface
  (including `any`/`error`), or a basic type. A named struct, array, or
  other defined type isn't nil-able and can't be zeroed without a type
  checker, so `throw` there is a compile error — `no default value for
  <result>` — naming exactly which result couldn't be zeroed; fall back to
  a manual `return` for that function.
- `throw "literal text"` requires the file to already have `import
  "errors"` (under any name, or `.`) — a package's import graph is computed
  from the literal source text before the compiler runs, so an import added
  only during compilation wouldn't be visible to it. If `errors` isn't
  imported, `throw "..."` is a compile error telling you to add the import;
  `throw errors.New(...)` has no such requirement since you're already
  spelling out the import yourself.
- `throw` is a **contextual** keyword, not a reserved word — plain Go code
  that uses `throw` as an ordinary identifier or function name (like
  `runtime.throw` in the standard library) is completely unaffected.
  `throw` is only read as the statement when it's immediately followed by
  a new operand (another name or a literal, e.g. `throw errors.New(...)`
  or `throw "text"`); `throw(x)`, `throw.field`, `throw = x`, and a bare
  `throw` all still parse as the identifier `throw`.

See [examples/tryop/chain.fgo](examples/tryop/chain.fgo) for a runnable
version using both `throw` forms.

### `with` — close a resource however a block is left

`with NAME := VALUE { ... }` runs the block, then calls `NAME.Close()`,
however the block is left: by falling off its end, `break`, `continue`,
`goto`, `return`, `throw`, `?`, or a panic. `NAME` is scoped to the
statement. It's `defer NAME.Close()` scoped to a block instead of to the
function, so a loop closes each iteration's resource before the next:

```go
func copyUpper(dst, src string) (err error) {
	with in := os.Open(src)? {
		with out := os.Create(dst)? {
			w := bufio.NewWriter(out)
			sc := bufio.NewScanner(in)
			for sc.Scan() {
				fmt.Fprintln(w, strings.ToUpper(sc.Text()))
			}
			sc.Err()?
			w.Flush()?
		} // out closed here...
	} // ...then in
	return nil
}
```

- In a function whose last result is a **named** `error` (as `?`
  requires), a failed `Close` isn't lost. Leaving the block normally (or
  by `break`, `continue` or `goto`) returns the `Close` error like `?`
  would. Leaving it by `return`, `throw` or `?` evaluates the results
  first, then closes; a `Close` error becomes the function's error only if
  that is still `nil`, so the first error wins. Elsewhere `Close`'s results
  are dropped.
- Nested `with` statements close innermost first.
- `with` is a **contextual** keyword like `throw`: it's only the statement
  when it's followed directly by a name, which is never valid Go, so code
  using `with` as an identifier is unaffected.

**Freeing nogc objects.** In [nogc code](#fgonogc--reference-counted-memory-no-gc),
`with` also takes a pointer to an object with no `Close` method, and
frees the object by the end of the block, however it's left: the
object's lifetime is the block, the way a resource's is.

```go
//fgo:nogc
func mean(xs []int) int {
	m := 0
	with s := new(stats) {
		for _, x := range xs {
			s.add(x)
		}
		m = s.sum / s.n
	} // s is freed here
	return m
}
```

- The value must be a new object: an allocation (`new(T)`, or
  `(&T{...})` in parentheses, as in an `if` statement's header) or a
  function's result.
- Nothing may keep a reference to it past the block. Storing it in
  another object or a global, returning it, passing it to code that isn't
  nogc, copying it to a variable declared outside the block, assigning
  to `NAME`, or using it in a function literal is a compile error.
  Reading its fields, passing it to nogc functions, and walking it
  (`for p := t; p != nil; p = p.next`) are fine.
- If code the compiler can't follow still kept a reference at the end of
  the block (a callee that hands the object to the GC), the program
  panics there rather than leave the object to the GC silently.
- Outside nogc code, a value without `Close` is a compile error.

See [examples/with](examples/with/main.fgo) for a runnable version, and
[nogc.fgo](examples/with/nogc.fgo) there for freeing.

### Postfix `if` — one-line guard clauses

`STMT if COND` is shorthand for `if COND { STMT }`, Ruby/Perl-style — useful
for the kind of one-line guard clause `throw` is often used in:

```go
func check(s string) (n int, err error) {
	throw "empty" if s == ""     // same as: if s == "" { throw "empty" }
	return len(s), nil
}
```

It isn't limited to `throw` — it works as a modifier on any statement kind
that doesn't introduce a new binding into the surrounding scope:

```go
continue if i%2 == 0
total += i if want(i)
return errors.New("bad") if x < 0
```

- Eligible statement kinds: an expression statement, a channel send, a
  plain (non-`:=`) assignment (including `++`/`--`), `return`, `throw`, and
  `break`/`continue`/`goto`.
- `x := f() if cond` is **not** allowed — wrapping a short variable
  declaration in an implicit block would silently shrink its scope to just
  that block, which is exactly the kind of subtle bug postfix `if` should
  never introduce. Use the ordinary block form (`if cond { x := f() }`)
  when you need to declare inside the guard.
- `fallthrough if cond` is not allowed either, since `fallthrough` must
  remain the last statement of its `switch` case, not the body of a
  synthesized `if`.
- Unambiguous by construction: a statement must always be followed by `;`
  (explicit, or automatically inserted at a newline) before the next
  statement can begin, so `if` appearing immediately after a just-completed
  statement on the same line was always a syntax error before — there's no
  existing program this could misparse.

See [examples/tryop/postfixif.fgo](examples/tryop/postfixif.fgo) for a
runnable version.

### Struct literal arguments — `f({...})` and `f(&{...})`

When a parameter's type is a struct type `T` or a pointer type `*T`, a call
can leave the type off a composite literal argument, the same way Go
already lets a slice or map literal leave it off its elements:

```go
type options struct {
	Name    string
	Retries int
}

func run(o *options) { ... }

run(&{Name: "job"}) // same as: run(&options{Name: "job"})
run({Name: "job"})  // same as: run(&options{Name: "job"})
```

- `{...}` takes the parameter's type: `T` for a `T` parameter, and `&T{...}`
  for a `*T` parameter (as `[]*T{{...}}` does for slice elements).
  `&{...}` needs a `*T` parameter.
- The literal is then checked exactly as if `T` had been written, so an
  unknown field or a mistyped value is reported against `T`.
- It applies to each argument of an ordinary function or method call,
  including the extra arguments of a variadic one, but not to calls of a
  generic function whose type arguments still need inferring.
- Since Go 1.28, Go itself accepts `{...}` wherever its type is known (a
  typed variable, a return value, a parameter of any composite type), in
  modules that require `go 1.28` or later. forgo accepts struct and
  pointer-to-struct call arguments whatever the module's Go version.
- `&{...}` is only accepted as a whole call argument: `x := &{A: 1}`
  reports `missing type in composite literal`.

See [examples/tryop/structargs.fgo](examples/tryop/structargs.fgo) for a
runnable version.

### `enum` — sum types with exhaustive `switch`

An enum is a closed set of variants, each of which can carry its own
fields, like Rust's `enum`. Values are built with variant constructors and
taken apart with an ordinary type switch, and the compiler rejects a
switch that doesn't handle every variant:

```go
type Shape enum {
	Circle(radius float64)
	Rect(w, h float64)
	Empty
}

func area(s Shape) float64 {
	switch v := s.(type) {
	case Shape.Circle:
		return math.Pi * v.radius * v.radius
	case Shape.Rect:
		return v.w * v.h
	case Shape.Empty:
		return 0
	}
}

area(Shape.Circle(2))
area(Shape.Empty)
```

Leave out a case and the switch doesn't compile; the error is reported at
the switch and names every missing variant:

```
./main.go:12:2: switch on Shape is not exhaustive: missing cases Shape.Rect, Shape.Empty
```

So adding a variant to an enum breaks every switch over it that doesn't
handle the new variant, until it does (or has a `default`).

#### Declaration

- `type T enum { ... }` lists the variants, one per line or separated by
  `;`. A variant is a name, optionally followed by its fields written like
  a function's parameters: named (`Rect(w, h float64)`) or positional
  (`Some(T)`, `Pair(int, string)`). A variant without fields is a unit
  variant.
- Enums can be generic: `type Option[T any] enum { Some(T); None }`,
  `type Result[T, E any] enum { Ok(T); Err(E) }`.
- Methods can be declared on an enum type. A method can't share a
  variant's name.
- An enum is always a declared (named) type, local or package-level. It
  can't be the right-hand side of an alias. `enum` is only a keyword
  directly after `type Name` and before `{`, so existing identifiers named
  `enum` are unaffected.
- Variant names follow Go's export rules: a lower-case variant can only be
  constructed or named in a case by its own package, so other packages
  need a `default` to switch over such an enum.

#### Construction

- `Shape.Circle(2)` and `Shape.Rect(1, 2)` call the variant's constructor,
  type-checked like a function call. `Shape.Empty` is a unit variant's
  value. A constructor must be called; `f := Shape.Circle` is an error.
- A generic enum's constructor infers the type arguments from its
  arguments, as a generic function does: `Option.Some(1)` is an
  `Option[int]`. When there is nothing to infer from, write them:
  `Option[int].None`, `Result.Ok[int, error](1)`.
- Struct literals of an enum type (`Shape{}`), selecting its internal
  fields, and converting another type to an enum type are errors.

#### Matching

The primary (and only) matching form is the type switch,
`switch v := x.(type)`, with cases naming variants of `x`'s enum type
(`Shape.Circle`, `pkg.Shape.Circle`; a generic enum's variants can leave
out the type arguments, `Option.Some`):

- In a case naming one variant with fields, `v` holds that variant's
  fields: `v.radius`, and `v._0`, `v._1`, ... for positional fields.
- In a case naming several variants, a unit variant, or `default`, `v` is
  the enum value itself (as in a type switch over an interface).
- A switch without `default` must name every variant. A `default` clause
  turns the check off, which also means a variant added later goes to
  `default` silently; prefer naming every variant.
- Naming a variant twice is an error.
- A switch without `default` that names every variant, whose clauses all
  end in a terminating statement (`return`, `panic`, ...), and that no
  `break` leaves, is itself a terminating statement, like a switch with a
  `default`: a function that returns from every case needs nothing after
  the switch. The compiler gives such a switch an implicit `default` that
  panics with "forgo: enum value has an invalid tag", which only a value
  built with `unsafe` can reach.

An enum whose variants are all unit variants can also be used in an
expression switch, `switch c { case Color.Red, Color.Green: ... }`, which
is checked the same way: without a `default`, every variant must appear,
and an exhaustive switch whose clauses all terminate is terminating.

#### Values

- **Representation**: an enum value is a tag followed by each variant's
  fields, stored inline — a struct, never an interface. Constructing one
  doesn't allocate, and a switch over one compiles to a switch on the tag.
  Only the fields of the variant the tag names are ever non-zero.
- **Zero value**: the first variant, with zero-valued fields (`var s
  Shape` is `Shape.Circle(0)`). Put the variant that makes the best
  default first.
- **Equality**: enum values are comparable when all variants' fields are,
  and are equal when they hold the same variant with equal fields. They
  can be map keys under the same condition.
- **Printing**: `%v` prints the variant and its fields (`Circle{2}`,
  `Rect{1 2}`, `Empty`), `%+v` adds field names (`Rect{w:1 h:2}`), and `%#v`
  prints a constructor call (`main.Shape.Rect(1, 2)`). A `String` method
  on the enum takes precedence, as for any type.
- **Reflection**: `reflect` sees the representation: a struct whose first
  field is `_tag` (a `uint8`, or `uint16` beyond 256 variants) with the
  struct tag `fgo:"enum"`, followed by one field per variant, named after
  it, holding a struct of its fields. Tag value `i` means the variant in
  field `i+1`; positional fields are named `_0`, `_1`, ... and tagged
  `fgo:"pos"`. The `fgo:"enum"` tag on a `_tag` field is reserved: a struct
  written that way by hand is treated as an enum, too.
- **Encoding**: packages that work through reflection, such as
  `encoding/json` and `encoding/gob`, see that same struct, so only
  exported variant names with exported fields are encoded and the tag is
  not. Give an enum `MarshalJSON`/`UnmarshalJSON` (or the equivalent)
  methods to control its encoding.

#### Tooling

`gofmt`/`forgofmt` format enum declarations, `go/types` checks them (so
`go vet` and other `go/types`-based tools understand them), and
hot reload applies a change to an enum's variants in place like any other
type change: the enum's type is rebuilt, and the new code uses the new
layout. `go/types` treats an
exhaustive switch whose clauses all terminate as terminating, exactly as
the compiler does, so `go vet` and gopls don't report a missing return
either.

`forgo vet -enumdefault` adds a check, off by default, that reports a
`default` clause in a switch over an enum, naming the variants that reach
it (`default clause hides variants Shape.Rect, Shape.Empty and any added
later`). A `default` in a switch whose cases already name every variant is
reported as unreachable but still hiding variants added later. It is
opt-in because a `default` is sometimes the right choice; `-enumdefault`
runs it alongside the other vet checks rather than instead of them.

#### Migrating from an interface-based sum type

The usual Go pattern is a sealed interface plus one struct per variant:

```go
type Shape interface{ isShape() }

type Circle struct{ Radius float64 }
type Rect struct{ W, H float64 }
type Empty struct{}

func (Circle) isShape() {}
func (Rect) isShape()   {}
func (Empty) isShape()  {}

func area(s Shape) float64 {
	switch v := s.(type) {
	case Circle:
		return math.Pi * v.Radius * v.Radius
	case Rect:
		return v.W * v.H
	}
	return 0 // Empty, nil, and any variant added later all land here
}
```

As an enum:

1. Replace the interface and the variant structs with one `enum`
   declaration whose variants carry the structs' fields:
   `type Shape enum { Circle(Radius float64); Rect(W, H float64); Empty }`.
2. Replace composite literals with constructors: `Circle{Radius: 2}`
   becomes `Shape.Circle(2)`, `Empty{}` becomes `Shape.Empty`.
3. Keep the type switches, writing the cases as variants: `case Circle:`
   becomes `case Shape.Circle:`. Field access through `v` is unchanged.
4. Delete the marker methods, and the `default`/fallthrough `return` that
   covered unknown variants and `nil`: the compiler now proves the switch
   is complete, and an enum can't be `nil`.
5. Methods on individual variant structs become methods on the enum that
   switch on the variant.

The enum version doesn't box values in an interface, and a variant added
later is a compile error in every switch that misses it instead of a
silent fallthrough.

See [examples/enum](examples/enum/main.fgo) for a runnable version.

### `comptime/embed` — compile-time file reads

`comptime/embed` is a small stdlib package for reading files and inspecting
the filesystem at compile time, so a file's contents (or a directory
listing, or an existence check) can be folded into a `const` the same way a
`//fgo:comptime` function's result can:

```go
import "comptime/embed"

const banner = embed.ReadFile("banner.txt")   // read entirely by the compiler
const hasConfig = embed.Exists("config.json")
const assetNames = embed.ReadDir("assets")    // newline-joined entry names
```

It provides `ReadFile`, `ReadFileRange(path, offset, length)` (a "seek" for
pulling a slice out of a file without reading the whole thing), `Exists`,
`IsDir`, `ReadDir`, and `Getwd`. A relative path is resolved against the
directory of the package being compiled, not the compiler's working
directory (see "Build inputs" below). Every function panics
on error rather than returning one, since a `(string, error)` result can't
be folded into a single compile-time constant — a `comptime.ReadFile` on a
missing file surfaces as a compile error pointing at the `const` line, not
a runtime panic.

Unlike an ordinary `//fgo:comptime` function, these aren't interpreted by
walking their Go source — the compiler recognizes calls to `comptime/embed`
by name and executes them natively, the same way it special-cases
`fmt.Sprintf`/`strconv.Itoa` calls inside comptime function bodies. The
package's Go source is still real, working code that also runs normally
outside of a `const` initializer.

See [examples/embedfile](examples/embedfile/main.fgo) for a runnable
version.

`Load(patterns ...string) FS` goes further and embeds a whole tree of
files into an `FS` value, the way the standard library's `//go:embed`
directive populates an `embed.FS` — but folded through a `const`
initializer instead of a directive:

```go
const content = embed.Load("image", "template", "html/index.html")

data, _ := content.ReadFile("image/hello.jpg")
http.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(content))))
```

A pattern naming a directory embeds every file in that directory's
subtree (skipping names beginning with `.` or `_`); a plain path embeds
exactly that one file. `FS` implements `io/fs.FS`, `io/fs.ReadFileFS`,
and `io/fs.ReadDirFS`, so it works anywhere those are accepted — `content`
above is a genuine compile-time constant (see "Non-scalar (struct/slice/map)
consts" below for how a slice-shaped value like `FS`'s file list
materializes), not a value rebuilt from disk at every reference.

See [examples/embedfs](examples/embedfs/main.fgo) for a runnable version
that embeds a small file tree and serves it over HTTP.

#### Build inputs

Everything read this way is an input of the package that reads it, like its
source files. `forgo build`, `test`, `vet` and the other build commands
recompile the package when a file it read changes, when a name is added to
or removed from a directory it listed or loaded, or when a path it tested
with `Exists` or `IsDir` appears, disappears or changes kind. That includes
paths computed at compile time, such as each name in a listing. If none of
it changed, the cached package is used. There is no generation step and
nothing is fetched from the network.

- **Which paths can be read.** Any path the user running the build can
  read: relative paths, including ones that use `..`, and absolute paths.
  Prefer paths inside the package's module. A path outside it is tracked
  too, but the package only builds where that path exists.
- **Relative paths** are relative to the directory of the package being
  compiled, which is the package containing the `const`. A
  `//fgo:comptime` function or macro that reads a file reads it for its
  caller, so one that is given `"migrations"` reads the calling package's
  `migrations` directory. A library reads its own files by folding them
  into a package-level `const` of its own, which its comptime functions and
  its macros can use. (Tools that check source files without `cmd/go`, such
  as forgopls, use the directory of the file containing the `const`, which is
  the same directory.)
- **Repeated reads.** A package reads each file and directory once however
  many calls use it, and all of them see the same contents. A call to a
  comptime function that reads files is also evaluated once for the same
  scalar arguments, unless its result holds pointers or functions, so many
  `const`s can share one parsed schema.
- **`-trimpath`** changes neither which files are read nor when the
  package is rebuilt. Only `Getwd`, or an absolute path written in the
  source, can put a local directory name in the binary.
- **Modules and vendoring.** A dependency can read what its module zip
  contains. `forgo mod vendor` copies the files directly in a package's
  directory, but not its subdirectories unless a `//go:embed` directive in
  the package names files in them, so a package meant to be vendored should
  keep its inputs next to its source files or also name them in a
  `//go:embed`.
- **`-overlay`** replaces source files only. Compile-time reads always go
  to disk.
- **`forgo run --watch`** watches source files only. A changed input is
  picked up by the next reload.

### `comptime/json` — compile-time JSON marshal/unmarshal

`comptime/json` marshals and unmarshals JSON at compile time, so a value
built from a struct/slice/map composite literal can be folded into a
`const` string, and (combined with `comptime/embed`) a JSON file's fields
can be folded into `const`s of their own:

```go
import (
	"comptime/embed"
	"comptime/json"
)

type Schema struct {
	Name string
	Port int
}

const cfgJSON = json.Marshal(Schema{Name: "svc", Port: 8080})
const schema = json.Unmarshal[Schema](embed.ReadFile("schema.json"))

// schema is a real compile-time constant of type Schema -- see "Non-scalar
// (struct/slice/map) consts" below -- so schema.Name, schema.Port, etc.
// are themselves constants, usable anywhere Go requires one.
const port = schema.Port
```

`Unmarshal` is generic (`Unmarshal[T any](s string) T`) purely so real Go
type-checking accepts `.Field` on its result with a concrete field to point
at; matching against a struct's fields ignores Go's export-name
capitalization or `json:"..."` struct tags — keep a struct's field names
identical to the JSON keys you read them by (as `Schema` above already
does, since it's also what the real `encoding/json` used at runtime expects
for unadorned exported fields). Inside a `//fgo:comptime` function body, the
result is an ordinary value of type `T`; using a field that the JSON doesn't
have is an error.

See [examples/schemajson](examples/schemajson/main.fgo) for a runnable
version that loads and unmarshals a `schema.json` file entirely at compile
time.

### Non-scalar (struct/slice/map) consts

Ordinary Go restricts `const` to bool/numeric/string values — a struct,
slice, or map can never be a constant, in any Go compiler. forgo changes
that: a struct/map (an ordered field name → value mapping) or a
slice/array (an ordered element list) can be a real constant, alongside
the ordinary bool/string/int/float/complex kinds. In practice, this is what
lets `comptime/json`'s `Unmarshal[T]` fold into a real, named constant
instead of only a one-shot expression:

```go
type Schema struct {
	Name string
	Port int
	Tags []string
}

const schema = json.Unmarshal[Schema](embed.ReadFile("schema.json"))

// schema is a genuine compile-time constant, referenceable anywhere in the
// package, not just inside the expression that produced it.
const name = schema.Name
var proof [schema.Port % 16]byte // usable as an array length, like any const
```

`schema.Field` and `schema.Tags[0]` are themselves constants — so they
compose with everything an ordinary scalar `const` already does: sizing an
array, seeding another `const`, a `case` label, and so on.

**Current limits**, all bounded and enforced with a real compiler
diagnostic rather than a crash:

- A struct-, array-, or slice-shaped composite const (including nested
  combinations, like `embed.FS`'s struct-holding-a-slice-of-structs) can
  be used directly as an ordinary runtime value (`fmt.Println(schema)`,
  `content.ReadFile(...)`, passed to a function, etc.). Every reference to
  the same `const` reads from the same underlying data.
- Converting a composite const works as for a variable of its type
  (`string(b)` for a `[]byte`, `[2]byte(b)`), but the result is a run-time
  value, not a constant.
- A const that is or contains a *map* can be used as a value too, but Go
  can't lay out map data statically, so each use builds the map at run time,
  like a map literal written there. `m["key"]` with a constant key and
  `len(m)` are constants and build nothing (a missing key gives the zero
  value, as at run time); `m[k]` with a variable `k` builds the whole map for
  one lookup, so for those, copy the const to a variable once
  (`var table = m`). Assigning to an element of a const map, or calling
  `delete` or `clear` on it, is an error. The keys must be strings.
- A constant can't hold a value in an interface, at any depth, since Go has
  no constants of interface type: `json.Unmarshal[map[string]any](s)["port"]`
  as a `const` initializer is an error. Use a concrete type
  (`json.Unmarshal[map[string]int](s)["port"]`). An interface field that is
  nil, or that the JSON doesn't have, is fine.
- JSON that doesn't fit the type given to `json.Unmarshal` is an error that
  names the part: a string for an `int` field, an object for a slice, `300`
  for an `int8`. The whole value is checked, also in a comptime function, as
  at run time. Types with their own `UnmarshalJSON` or `UnmarshalText` method
  can't be decoded at compile time, though other fields can be selected.

### `//fgo:nogc` — reference counted memory, no GC

Mark a function `//fgo:nogc` and the structs it allocates live outside the
GC heap: the compiler counts references Perceus-style and frees each
object the moment its last reference dies. There's no `free` call, no new
syntax and no marker in your types: you write plain `*T` code with
ordinary structs, including types from other packages.

```go
type Node struct {
	Val         int
	Left, Right *Node
}

func build(d int) *Node {
	if d == 0 {
		return &Node{}
	}
	return &Node{Val: d, Left: build(d - 1), Right: build(d - 1)}
}

func sum(n *Node) int { // no count operations: see below
	if n == nil {
		return 0
	}
	return n.Val + sum(n.Left) + sum(n.Right)
}

//fgo:nogc
func run() int {
	t := build(20)
	return sum(t)
} // t's last use was sum(t): the whole tree is freed right after it
```

**Roots and callees.** A `//fgo:nogc` function is a *root*. The root and
every function of the same package it calls directly (and the ones those
call, and so on) run as nogc code: their `&T{...}` and `new(T)` of
structs are reference counted, and they count the pointers they hold.
A `//fgo:nogc` directive on a type makes its methods roots, strict ones
(see *Strict mode* below), and every `//fgo:comptime` function is a root.
To let such a type keep counted objects in a value garbage collected
code allocated, tag the fields that hold them `fgo:"nogc"` (see *Tagged
fields* below).

**The same code, both ways.** Being nogc belongs to where an object is
allocated, not to its type. The compiler keeps every function a root
reaches as it is, garbage collected, for other callers, and builds a
second, nogc copy of it that nogc code calls instead. So one binary can
run the same code and the same types both ways: `build` above allocates
counted nodes when `run` calls it and garbage collected ones when `main`
does. The count lives in a header in front of each counted object.

**Handing objects to the GC.** Nogc code can give its objects to any other
code. Code that doesn't count can't be trusted to keep the counts right,
so when a nogc object reaches it, the object is *handed off* to the
garbage collector first, along with every nogc object it can reach. From
then on its fields hold ordinary GC values, and the GC frees it once
nothing points to it (and nogc code no longer counts it). That happens
when nogc code:

- stores the pointer in an interface, a map, a slice, a global, a
  closure, a channel, or a field of a garbage collected object;
- passes it to a function that isn't nogc code (another package's, a
  func value, an interface method, a generic function, a goroutine) whose
  escape analysis says it may keep the pointer, return it or something
  inside it, or change pointers in what it points to. A callee that only
  reads, or only changes numbers in a struct with no pointers, leaves the
  object counted, and calls the compiler inlines are nogc code anyway;
- takes the address of one of the object's fields, other than to call a
  method that only changes numbers (`n.mu.Lock()` is fine);
- assigns a field through which the object can reach itself again
  (`l.Next = m`) outside a composite literal, which could form a cycle:
  the GC collects those. A store into such a slice field
  (`t.Kids = append(t.Kids, k)`) keeps the object counted unless a new
  element can reach the object (`t.Kids = append(t.Kids, t)`): that
  closes a cycle, so the store hands the object off. This is checked
  when the store runs, so strict mode does not report it;
- stores a garbage collected pointer into it: a counted object can only
  count nogc objects.

Because assigning such a field hands the object off anyway, nogc code
doesn't count the types it edits that way at all: a struct type with a
struct pointer field through which it can reach itself again, which nogc code in its
package assigns outside a composite literal, is allocated on the GC heap
by that package's nogc code, and so is every struct type it points to.
Code that edits a tree in place (`t.Left = ins(t.Left, k)`, rotations)
then runs at close to garbage collected speed, instead of paying an
atomic count on every node it touches after the hand-off. Strict code
still counts these types, and so does nogc code for a type a `with`
statement frees.

```go
//fgo:nogc
func index(words []string) map[string]*Entry {
	m := map[string]*Entry{}
	for _, w := range words {
		e := &Entry{Word: w} // counted
		m[w] = e             // into a map: handed to the GC
	}
	return m
}
```

**Strict mode.** `//fgo:nogc strict` turns every one of those hand-offs
into a compile error, for code that must never fall back on the garbage
collector. Methods of a `//fgo:nogc` type are always strict. The
functions a strict root calls are checked too, and so is a store into an
object nogc code didn't allocate (a receiver or parameter from garbage
collected code), since nogc code can't count references from it, unless
the field is tagged `fgo:"nogc"`:

```
$ forgo run -tags leak ./examples/nogcstrict
# example.com/nogcstrict
./leak.fgo:24:35: nogc: strict: n escapes to the garbage collector: stored in a map
./leak.fgo:29:9: nogc: strict: n escapes to the garbage collector: stored in global latest
./leak.fgo:35:14: nogc: strict: n escapes to the garbage collector: converted to an interface
./leak.fgo:45:5: nogc: strict: a nogc object escapes to the garbage collector: sent on a channel
./leak.fgo:51:5: nogc: strict: n escapes to the garbage collector: captured by a goroutine
./leak.fgo:56:2: nogc: strict: a nogc object escapes to the garbage collector: returned to code that is not nogc
./leak.fgo:63:10: nogc: strict: b escapes to the garbage collector: assigned to field Right, through which the object can reach itself (reference cycles are the GC's)
./leak.fgo:40:6: nogc: strict: n escapes to the garbage collector: stored in a map
```

The last error is the map store in `save`, reported again where
`viaHelper` calls it (inlined). See
[examples/nogcstrict](examples/nogcstrict/main.fgo): `forgo run .` runs a
strict program that keeps every object counted, and `-tags leak` adds
[leak.fgo](examples/nogcstrict/leak.fgo), one escape of each kind.

**Tagged fields.** A field of pointer-to-struct type tagged
`fgo:"nogc"` holds a counted reference wherever its struct lives,
including in a garbage collected object, so a type that garbage collected
code allocates can still own counted objects:

```go
//fgo:nogc
type Stack struct {
	mu  sync.Mutex
	top *item `fgo:"nogc"`
}

func (s *Stack) Push(v int) {
	s.mu.Lock()
	s.top = &item{val: v, next: s.top}
	s.mu.Unlock()
}

func (s *Stack) Pop() (v int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it := s.top
	if it == nil {
		return 0, false
	}
	s.top = it.next // it is freed when Pop returns
	return it.val, true
}

func main() {
	s := &Stack{} // garbage collected, but its nodes are counted
	s.Push(1)
	s.Pop()
}
```

- A garbage collected object can be shared by goroutines, so what a
  tagged field holds, and everything it reaches, becomes *shared*: still
  freed at its last reference, but counted atomically.
- When the GC frees an object holding a tagged field, it releases the
  reference the field held.
- Any code may store into a tagged field (the store is counted). Code
  that isn't nogc reading one hands what it reads to the GC, since it
  doesn't count the reference it keeps; comparing it, say with `nil`, is
  free.
- A struct holding a tagged field, directly or in a field or array
  element, is *pinned*: a copy would hold the reference uncounted, so
  copying one is a compile error. Use it through a pointer. It can't be
  assigned, passed or returned by value, converted to an interface, a map
  key or element, a channel element or a type argument, ranged over by
  value, or have value-receiver methods; a slice of it can't be appended
  to, copied or cleared; and a tagged field's address can't be taken.
  `go vet`'s copylocks check (and forgopls) reports copies too.

```
$ forgo run -tags copy ./examples/nogcstruct
./copy.fgo:9:4: fgo:"nogc": a field tagged fgo:"nogc" must be a pointer to a struct, not int
./copy.fgo:13:7: fgo:"nogc": copies a value of type main.Stack, which holds a field tagged fgo:"nogc"; use a *main.Stack
...
```

See [examples/nogcstruct](examples/nogcstruct/main.fgo) for a stack
shared by goroutines, released by the GC, and the compile errors
(`-tags copy`, and `-tags untagged` for the strict error without the
tag).

To change a structure without handing it off, rebuild it:

```go
func insert(t *Node, v int) *Node {
	if t == nil {
		return &Node{Val: v}
	}
	if v < t.Val {
		return &Node{Val: t.Val, Left: insert(t.Left, v), Right: t.Right}
	}
	return &Node{Val: t.Val, Left: t.Left, Right: insert(t.Right, v)}
}
```

When `t` isn't shared, this updates in place: each node on the path dies as
it's rebuilt, and its memory goes straight to its replacement (Koka's
"functional but in-place").

What the compiler does:

- **Escape analysis still applies.** A struct that doesn't outlive the
  function goes on the stack as usual, unless it has pointer, string or
  slice fields, which counted objects own.
- **Ownership of parameters is inferred** for the nogc copies of
  functions. A function that returns or stores a parameter, or allocates
  something of the same size, takes ownership of it: the caller hands
  over its reference (or adds one if it still needs the value). Other
  parameters are borrowed, which costs nothing.
- **Each owned value is released right after its last use**, not at the
  end of its scope.
- **A field read is counted only when it has to be.** A child read from a
  field that's never reassigned is kept alive by its parent, so walking a
  tree costs zero count operations. Other reads are counted, unless every
  use happens before any other memory operation.
- **Counting is inline.** Increments and decrements of counted objects are
  a few instructions in place; the runtime is called only for handed-off
  objects and for frees.
- **Reuse.** A release followed by an allocation of the same size, later in
  the same block or on every path after it, hands over the memory when it
  was the last reference. A release that has no such allocation is pushed
  into each branch that follows it, so each branch's own allocation can
  take the memory, as in `insert` above. That covers loops like
  `c = &Counter{N: c.N + 1}` and the recursive rebuilds above:
  `rev(l, acc)` in the example reverses a 100,000-element list without
  allocating. Fields read just before their parent's release aren't
  counted: if the parent goes, its references pass to the reads instead
  (Perceus's drop specialization), and a reused or new object that the
  literal writes in full isn't cleared first.
- **Panics release what unwound frames owned.** Each owned value sits in a
  stack slot listed in the function's metadata while it's owned. When
  `recover` discards frames, or `Goexit` ends a goroutine, the runtime
  releases what those slots hold.

**Strings.** A string field of a counted object owns its bytes, in a
buffer outside the GC heap that's freed with the object. Storing into it
copies the string. Reading it is free: you get an ordinary `string`
pointing into the buffer, and the compiler keeps the object alive for as
long as that string is used. Where the string outlives the function
(stored in a map or global, returned, or passed to something that keeps
it), escape analysis sees it and the read copies it onto the GC heap
instead.

**Slices.** A slice field of numbers, bools, or arrays or structs of them
works the same way: storing copies (capacity equals length, so `append`
to the field always copies into a new buffer), and reading gives a view
whose element writes change the object. A read that escapes is a copy.
In nogc code, storing into these fields copies into garbage collected
objects too.

**Slices of struct pointers.** In a counted object, a field like
`Kids []*Node` owns a reference to each element. Nogc code doesn't assign
its elements in place (that's a compile error): it stores a new slice,
built from a slice literal, `append`, or slicing of another such field.
When `t.Kids[j]` goes to an owned parameter and the code after the call
reads only `t.Kids[:j]` and `t.Kids[j+1:]` (the usual splice), the
compiler moves the child out of `t`'s slice when `t` is unique, so the
callee sees it unique too.

**Any other field.** Maps, interfaces, funcs, channels, pointers to
anything but structs, `[]string`: those values stay on the GC heap. While
an object holding them is alive, the GC scans it as a root.

**Current limits:**

- Generic functions aren't copied: calls to them leave nogc code.
- A cycle has to go through the GC: an object that can reach itself is
  handed off when the cycle is made, and a type whose cycle-forming
  fields nogc code assigns is garbage collected from the start.
- A handed-off object is freed after a GC cycle, not at its last use.
- Weak pointers to nogc objects hand them off; finalizers and cleanups
  on them aren't supported.
- Writing a tagged field through `unsafe` or `reflect` bypasses its
  counting.
- The race detector's instrumentation hands nogc objects to the GC, so
  under `-race` nogc code runs, but garbage collected.

**Benchmarks.** [examples/nogcbench](examples/nogcbench) runs seven
allocation-heavy workloads (the Benchmarks Game's binary trees, a
persistent red-black tree map, symbolic differentiation, word counting,
an adaptive quadtree Mandelbrot zoom, a chunked sorted index whose leaves
hold slices, and a trie whose nodes hold slices of children), each
written once and compiled both ways into one binary. With all cores free,
the GC build often finishes sooner, because its collector runs on other
cores, but it uses up to 3.9x the CPU time. With one core, nogc is 1.3x
to 2.4x faster on the tree workloads. nogc's peak memory is about half the
GC build's on `rbtree` and `chunks`, and it never pauses. The two slice
workloads (`chunks`, `trie`) are faster with nogc even with all cores
free. It is slower where every allocation is tiny and short-lived
(`binarytrees`, 1.3x the GC build's wall time with cores to spare) and
where rebuilding copies string fields (`wordfreq`, 1.4x).
[bench/](bench) compares forgo with idiomatic Rust on the same workloads,
each written for speed in both languages ([bench/forgo](bench/forgo), built
nogc and garbage collected), with matching checksums; examples/nogcbench
itself is not part of that comparison. The daily results against Rust, with
their history and methodology, are published on the
[benchmarks page](https://lsegal.github.io/forgo/docs/runtime/benchmarks.html)
and in the Performance section of the
[front page](https://lsegal.github.io/forgo/#performance).

| workload (scale 4) | gc wall, all cores | nogc wall | gc cpu | nogc cpu | gc wall, 1 core | nogc wall, 1 core | gc peak RSS | nogc peak RSS |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| binarytrees | 189 ms | 251 ms | 458 ms | 250 ms | 335 ms | 251 ms | 15.3 MB | 13.1 MB |
| rbtree | 614 ms | 627 ms | 2122 ms | 625 ms | 1305 ms | 622 ms | 55.4 MB | 29.5 MB |
| deriv | 2800 ms | 2931 ms | 6107 ms | 2910 ms | 4509 ms | 2899 ms | 120.7 MB | 103.3 MB |
| wordfreq | 218 ms | 314 ms | 228 ms | 313 ms | 226 ms | 304 ms | 9.9 MB | 9.0 MB |
| mandeltree | 6200 ms | 6188 ms | 6339 ms | 6164 ms | 6255 ms | 6122 ms | 31.7 MB | 23.0 MB |
| chunks | 619 ms | 541 ms | 1088 ms | 539 ms | 842 ms | 520 ms | 22.9 MB | 12.2 MB |
| trie | 698 ms | 529 ms | 2063 ms | 529 ms | 1245 ms | 525 ms | 22.2 MB | 17.2 MB |

See [examples/nogc](examples/nogc/main.fgo) for a runnable version that
checks live object counts and reuse, and
[examples/rbtree](examples/rbtree/main.fgo) for a full program: a
persistent red-black tree map, the benchmark from the Perceus paper.

```
$ forgo run ./examples/rbtree
insert 1,000,000 keys           1042.2ms  1000000 live 21693947 reused   0 GCs
overwrite every key              664.4ms  1000000 live 19454319 reused   0 GCs
scale every value                 37.3ms  1000000 live  1000000 reused   0 GCs
scale, keeping the old version    42.7ms  2000000 live        0 reused   0 GCs
after old's last use                      1000000 live
after t's last use                              0 live
```

Every insert rebuilds the path from the root, and every rebuilt node
takes the memory of the node it replaces, so the tree is updated in place
and the garbage collector never runs. Scaling a version that is still held
elsewhere copies it instead, and the old version stays valid until its
last use. The same program without the directive, garbage collected,
takes about 1.2s to insert and 0.62s to overwrite, with 91 and 18
collections.

### `//fgo:kernel` — GPU kernels and shaders written in Go

A directive turns an ordinary function into a GPU entry point: a compute
kernel (`//fgo:kernel`), a vertex shader (`//fgo:vertex`) or a fragment
shader (`//fgo:fragment`). The compiler type checks it as Go, checks it
against the subset of Go a GPU can run, and lowers it, with every function
of its package it calls, to one GPU IR. It then generates **SPIR-V**
(Vulkan), **MSL** (Metal), **GLSL** (OpenGL), **WGSL** (WebGPU) and, for
kernels, **OpenCL C** and **PTX** (CUDA) from that IR and embeds them in the binary. Nobody writes or checks in shader
source.

```go
import "fgo/gpu"

//fgo:kernel workgroup(256)
func saxpy(out gpu.Buffer[float32], a float32, x, y gpu.Buffer[float32]) {
	i := gpu.GlobalInvocationID.X
	if i < uint32(len(out)) {
		out[i] = a*x[i] + y[i]
	}
}

func main() {
	x, y, out := gpu.NewBuffer[float32](n), gpu.NewBuffer[float32](n), gpu.NewBuffer[float32](n)
	err := gpu.Launch4(gpu.Default(), gpu.Threads(n), saxpy, out, 2, x, y)
	...
}
```

- **Typed launches.** `gpu.Launch0` to `gpu.Launch8` take their type
  parameters from the kernel's own signature, so a missing, extra or
  mistyped argument is a compile error. There's no reflection and no
  kernel name strings. The kernel argument must be a `//fgo:kernel`
  function of the same package, and each argument must have exactly its
  parameter's type. `gpu.Buffer[T]` is its own type, so a host `[]float32`
  must be converted (`gpu.Buffer[float32](s)`) rather than passed
  silently. A kernel can't be called directly or used as a func value.
- **Devices.** `gpu.Metal()` runs kernels on Metal (darwin/arm64, without
  cgo). `gpu.Vulkan()` runs them on Vulkan 1.1 on Linux and Windows,
  loading the Vulkan loader (`libvulkan.so.1`, `vulkan-1.dll`) when it's
  first called. On Windows it needs no cgo. On Linux it needs cgo, because
  the Vulkan driver is C code that needs the C library set up the way only
  a cgo program does. `gpu.WebGPU()` runs them in the browser on js/wasm,
  through `navigator.gpu`. WebGPU is asynchronous, so a launch waits for
  the browser while the JavaScript event loop keeps running. Don't launch
  from inside a `js.FuncOf` callback, which holds up the event loop until
  it returns: that deadlocks. Launch from `main` or from a goroutine the
  callback starts. `gpu.CUDA()` runs kernels' PTX on an NVIDIA GPU
  through the CUDA driver API on Linux and Windows, loading the driver
  (`libcuda.so.1`, `nvcuda.dll`) when it's first called, with cgo on
  Linux, as for Vulkan; it needs a CUDA 11 driver and a device of
  compute capability 5.2 or later. `gpu.CPU()` runs kernels anywhere by calling the
  kernel as plain Go, one invocation at a time, which is handy for tests.
  `gpu.Default()` picks Metal when it's there, then Vulkan, then WebGPU,
  then the CPU.
  Buffers are copied to the device and back around each launch.
- **The GPU subset.** GPU code can use `bool`, `int32`, `uint32` and
  `float32` (`int` and `uint` are 32 bits on the GPU), `gpu.Vec2/3/4`,
  `gpu.Mat2/3/4`, arrays and structs of those, `if`, `for` (including
  `range` over an integer), `break`, `continue`, the arithmetic, bitwise
  and logical operators, numeric conversions, the vector and matrix
  operators (`v*2 - w`, `m * v`, `p ^ p>>16`, which also work outside GPU
  code), swizzles (`v.ZYX()`), the `Vec`/`Mat` methods (`Dot`, `MulVec`,
  ...), `gpu.Convert3` and `gpu.Splat4`, the `gpu` intrinsics (`Sqrt`,
  `Min`, `Clamp`, `Length`, `Cross`, `Transpose`, `Inverse`,
  `Determinant`, `AtomicAdd`, `Barrier`, `Sample`, ...)
  and plain functions and value-receiver methods of its package. Those
  helpers can take `gpu.Buffer[T]` parameters that the entry point passes
  through, so buffer reads, writes, `len` and atomics can live in a
  helper. The compiler specializes such a helper for each set of buffers
  it is called with. Package constants are folded in. Anything that needs the Go runtime is a
  compile error at the line that uses it: allocation, goroutines,
  channels, `defer`, maps, strings, interfaces, func values, closures,
  pointers, recursion, `panic`, package variables, `switch`, 64-bit and
  narrow numeric types, and calls into other packages.
- **Checked layouts.** A buffer's elements must be laid out the same way
  in Go and on the GPU, because buffers are copied byte for byte. The
  compiler reports element types that differ. A `Vec3` takes 16 bytes in
  a GPU array, for example, and a `float32` followed by a `Vec2` is
  padded on the GPU but not in Go. Value parameters are packed into the
  kernel's parameter block field by field, so any layout works for them.
- **Workgroup sizes.** `workgroup(x[, y[, z]])` (default 64) is checked
  against limits every backend supports. Each dimension must be at least
  1, x and y at most 1024, z at most 64, and the total at most 1024.
- **Workgroup shared memory.** A kernel declares a shared variable with
  `var tile gpu.Shared[[256]float32]` in its top-level block and uses it
  through `tile.V`. Every invocation of a workgroup sees the same value,
  so together with `gpu.Barrier` it's what reductions and tiling are
  built on. It becomes Workgroup storage in SPIR-V, `threadgroup` memory
  in MSL, a `shared` variable in GLSL and `var<workgroup>` in WGSL. Using
  `gpu.Shared` anywhere else (host code, helpers, shaders, nested blocks,
  with an initializer) is a compile error, and so is declaring more than
  16 KiB of it in one kernel. Shared memory starts out undefined, so write
  it before reading it. The CPU device refuses kernels that use it.
- **Barriers in uniform control flow.** Every invocation of a workgroup
  must reach the same `gpu.Barrier`, so the compiler rejects one inside an
  `if` or `for`, or after a `return`, `break` or `continue`, whose
  condition depends on the invocation (`GlobalInvocationID`,
  `LocalInvocationID`, data read from a `Buffer` or `Shared`, or values
  derived from them), also through helper functions. It follows WGSL's
  uniformity rules, which WebGPU enforces and which on other backends
  avoid hangs and wrong results. `gpu.Sample` follows the same rule in a
  fragment shader, because it picks the texture's mip level from
  neighboring fragments: sampling under a condition on the varyings,
  `FragCoord`, `FrontFacing`, or data read from a buffer or texture is a compile error
  (conditions on uniform structs are fine), so sample before the `if`.
  The derivatives `gpu.Dpdx`, `gpu.Dpdy` and `gpu.Fwidth` follow it too,
  and `gpu.Discard` drops a fragment; take derivatives before a
  discard that depends on the pixel.
- **Shaders.** A vertex shader's scalar and vector parameters are its
  attributes. Its struct parameters are uniform buffers (std140: array
  elements and nested structs start at 16-byte multiples; over 16 KiB
  they stay read-only storage buffers), and its `Buffer`,
  texture and sampler parameters are resources. It returns the clip
  position and, optionally, a struct of varyings. A fragment shader reads
  those varyings in its first parameter and returns its color.
  `gpu.NewPipeline(vert, frag)` pairs them, and the compiler checks the
  pairing: if the fragment shader's varyings aren't exactly the vertex
  shader's, that's a compile error, not a pipeline creation failure.
  `Pipeline.Compile(dev)` compiles both shaders with the device's own
  compiler.
- **Shader inputs and outputs.** Varyings can be `float32`, `int32`,
  `uint32` and vectors of them. Integer varyings are flat: every fragment
  of a triangle gets its first vertex's value. A float varying tagged
  `gpu:"flat"` is flat too, and it must be flat in both shaders of a
  pipeline. Vertex shaders read `gpu.VertexIndex` and `gpu.InstanceIndex`,
  fragment shaders `gpu.FragCoord` and `gpu.FrontFacing`. A fragment
  shader returns its color, or a struct whose `gpu.Vec4[float32]` fields
  are color outputs (locations 0, 1, ...) and whose one `float32` field
  tagged `gpu:"depth"` replaces the fragment's depth.
- **Textures.** Besides `gpu.Texture2D`, shaders take `Texture2DArray`,
  `TextureCube`, `Texture3D` and `DepthTexture2D` parameters, made on the
  host by `gpu.NewTexture2DArray`, `NewTextureCube`, `NewTexture3D` and
  `NewDepthTexture2D`. Fragment shaders sample them with
  `gpu.SampleArray`, `gpu.SampleCube` and `gpu.Sample3D` (or the types'
  `Sample` methods); every shader can read an explicit mipmap level
  (`SampleLevel`), a single texel (`Load`, except on cube maps) and the
  size (`Dimensions`, and `Layers` for arrays). `gpu.SampleCompare`
  compares a reference value with a depth texture's depths, as shadow
  maps do, giving 0 to 1, and `gpu.SampleCompareLevel` does the same at
  level 0, also under non-uniform conditions and outside fragment
  shaders. Comparisons take a `gpu.ComparisonSampler` (with its
  `Compare` function) and every other read a `gpu.Sampler`; they are
  different types, as WGSL requires, so a wrong one is a compile error.
  A shader cannot both compare and read the depths of one
  `DepthTexture2D` parameter, because OpenGL binds one kind of sampler to
  it. These become WGSL `texture_2d_array`, `texture_cube`, `texture_3d`
  and `texture_depth_2d`, GLSL `sampler2DArray`, `samplerCube`,
  `sampler3D` and `sampler2DShadow`, MSL `texture2d_array`, `texturecube`,
  `texture3d` and `depth2d`, and the matching SPIR-V images. Metal,
  Vulkan and WebGPU all draw with them and with a `ComparisonSampler`.
  WebGPU cannot filter depths read through a `Sampler`, so it reads the
  nearest depth there, and it keeps a depth texture's depths in [0, 1].
- **Drawing.** `p.Draw(dev, target, n, gpu.VertexArgs(vert, ...),
  gpu.FragmentArgs(frag, ...))` draws `n` vertices as triangles into a
  `gpu.Target`, an offscreen RGBA8 image in Go memory (`gpu.NewTarget(w,
  h)`, laid out like `image.RGBA`). `VertexArgs` and `FragmentArgs` bind
  a shader's parameters in order, and the compiler checks each one: a
  vertex attribute of type `T` takes a `gpu.Buffer[T]` with one `T` per
  vertex, and uniform structs, buffers, textures (`gpu.NewTexture2D`)
  and samplers (`gpu.Sampler{Filter: gpu.Linear, Address: gpu.Repeat}`)
  take a value of exactly their parameter's type. Successive draws into
  one target accumulate. `p.DrawInstances(dev, target, n, instances,
  ...)` draws the vertices `instances` times, and the vertex shader reads
  which instance it is drawing in `gpu.InstanceIndex`. Drawing runs on
  the Metal, Vulkan and WebGPU devices; the CPU device can't run shaders.
  A target has one color, so only color output 0 reaches it.
- **Clip space.** It is the same on every device: y points up and z
  runs from 0 to w, as in Metal and WebGPU. Vulkan's y points down, so
  the SPIR-V negates the y of the position a vertex shader returns;
  Vulkan code that loads the SPIR-V itself uses an ordinary viewport,
  not one of negative height.
- **Depth.** `target.ClearDepth(1)` gives a target a depth buffer
  (`target.Depth`, one `float32` per pixel, 0 near and 1 far), and
  `p.Depth = gpu.Depth{Test: true, Compare: gpu.Less, Write: true}` makes
  the pipeline test and write it, so nearer triangles hide farther ones
  whatever order they're drawn in. Depth is the clip-space z divided by
  w, in [0, 1] on every device. Without a depth buffer, or with the zero
  `gpu.Depth`, later triangles cover earlier ones.
- **Textures.** Helpers can take `Texture2D` and `Sampler` parameters
  passed through from the entry point. `gpu.Sample` works in fragment
  shaders; `gpu.SampleLevel`, `SampleGrad`, `Load` and `TextureSize`
  work everywhere, kernels included (on every device, CUDA too), and
  on `gpu.CPU()` they read the texture's texels with the sampler's
  filter and address mode.
- **Generated code.** `gpu.Source(fn, gpu.WGSL)` (or `SPIRV`, `MSL`,
  `GLSL`) returns what the compiler generated, and `gpu.EntryPoint(fn)`
  gives the entry point name for loading it into your own Vulkan,
  OpenGL or WebGPU code. Resources are bound in parameter order. A kernel's
  value parameters and its buffers' lengths come last, in one read-only
  storage block. By default fragment shaders use descriptor set (or bind
  group) 1, and in GLSL their bindings start at 8; a shader's directive
  can place them instead (`//fgo:fragment group(0) binding(4)`, or per
  parameter `binding(tex=9)`), and clashes are compile errors.
  `gpu.Bindings(fn, gpu.WGSL)` reports every parameter's kind, group,
  binding, size and field offsets, and `Binding.Append` packs a uniform
  struct's buffer. `gpu.Source(kernel, gpu.OpenCL)`
  returns OpenCL C 1.2 for `clCreateProgramWithSource`: the kernel takes
  each buffer as a `__global` pointer, then the parameter block as a
  `__global const` pointer, in that same order, with the same layout.
- **CUDA.** `gpu.Source(fn, gpu.PTX)` returns a kernel's PTX (ISA 7.0,
  `sm_52` and later), ready for `cuModuleLoadData`. The entry point takes a
  `.u64` device pointer for each buffer, in parameter order, then the
  parameter block by value, with the same layout as in the other backends.
  Its `.reqntid` is the workgroup size, so launch it with that block size
  and a grid counted in workgroups. `gpu.Shared` variables become `.shared`
  arrays. Shaders have no PTX. `gpu.CUDA()` loads and launches it for
  you.

See [examples/gpu](examples/gpu/main.fgo), and the
[`fgo/gpu` package documentation](src/fgo/gpu/gpu.go) for the full rules.

### `forgo run --watch` — hot reload

```bash
forgo run --watch ./examples/hotreload
```

Edit a function, save, and the running program picks up the new code
without restarting. Its goroutines keep running, its heap is untouched, and
every package-level variable keeps the value it had — counters keep
counting, caches stay warm, open files and connections stay open. This is
the same thing Dart and Flutter do, done for an ahead-of-time compiled
language.

```
$ forgo run --watch ./examples/hotreload
pid 44081 — edit render() in examples/hotreload/main.fgo and save
tick 1
tick 2
...                                    # edit render(), save
forgo: reloaded 1 function in 11.9s
GEN1 tick 104 (worker beat 51, 104 in history, up 51s)
GEN1 tick 105
```

Note the tick count and the uptime: same process, new code.

#### How it works

A Go binary is fully linked ahead of time, so "inject new code" has to mean
something concrete. It means this:

1. The first build is an ordinary one, except the linker also writes down a
   **record** of everything it linked: for each symbol, its address in the
   binary and a digest of its contents together with the *names* its
   relocations point at.
2. The program starts with a small agent (`runtime/fgohot`) linked in. The
   agent reserves half a gigabyte of address space within reach of the
   program's own code — close enough that ordinary PC-relative references
   from new code can still reach pinned code and data — and tells the watcher
   where it is.
3. On save, the whole program is linked again, against that record. Any
   symbol whose digest is unchanged is **pinned**: it keeps the address it
   already occupies in the running process, and is left out of the output
   entirely. Only what changed, plus anything genuinely new, is laid out —
   into the reserved region.

   This is the step that preserves state. A changed function's references
   to package-level variables, to the runtime, to type descriptors and
   itabs are all resolved by the linker to the addresses those things
   already live at. Nothing is copied, migrated, or re-initialized, because
   nothing moved.
4. The agent maps the resulting image, registers its `moduledata` with the
   runtime — so the garbage collector, the stack unwinder, profiles and
   panics all understand the new code — runs the initializers of packages
   that are new, and finally overwrites each changed function's aligned entry
   slot with a full-address indirect jump to its new body, with the world
   stopped. On amd64 that is a register-preserving 14-byte trampoline, so
   entry-point redirection is not limited to the `JMP rel32` ±2GB range.

A function already executing finishes its current call in the old code; the
next call runs the new code. Dart's hot reload makes the same bargain.

This has a sharp edge worth calling out explicitly: **a change inside a
function that is already running and never returns doesn't take effect,**
because the patch only redirects future calls, and there is no future call
— the function is still inside the one call it's already in. The most
common way to hit this is editing code written directly in `main()`'s own
loop body (as opposed to a function `main()` *calls* each iteration, like
`render()` in the example below) — `main()` never returns to be re-entered,
so a patch to its entry point never matters for the activation already
running. Move logic you want to be reloadable into an ordinary function
that gets called repeatedly, and edit that instead. (Flutter's hot reload
has the identical rule for a `State.build()` that's already mid-execution;
this isn't a corner cut, it's inherent to reloading via call redirection
rather than modifying a suspended stack frame in place.)

#### Changing types, signatures and initialization

No edit needs a restart. When an edit changes a type — a struct gains,
loses or retypes a field, an enum's variants change — the type is thrown
away and rebuilt: the reload carries a fresh type descriptor, and everything
in the program that refers to the type (pointer and slice types built on it,
itabs, the functions that use it) is rebuilt against it, so the new code
sees the new type throughout. Values already in the process keep the
descriptor they were built with, and package-level variables keep their
values; a value of the old type is not the new type, so asserting it to the
type yields false.

- **A function's signature changed.** The function is redirected to its new
  body like any other, and everything that refers to it is rebuilt with it.
- **A package's initialization changed.** Package initialization runs once
  per process, so an `init` function the program already ran is not run
  again, and a new one runs once. A package's variable initialization is a
  single function covering all its variables; when it changes it is not
  re-run, since that would reset the variables that hold the program's
  state, and the watcher prints a note: a new variable that needs code to
  initialize starts out zero.

#### Limits

- linux/amd64, windows/amd64, and darwin/arm64 (Apple Silicon) work end to
  end. darwin/amd64 (Intel Mac, or Rosetta on Apple Silicon) shares the same
  non-PIE, RWX-capable model as Linux and Windows and should work the same
  way, but hasn't been run end to end on real darwin/amd64 hardware.
- Apple Silicon enforces W^X, so a live text page can never be writable and
  executable at the same time. The agent copies each affected 16KB page to
  private writable memory, writes the entry-point jumps into the copy, seals
  it executable, then atomically overlays the original mapping with
  `mach_vm_remap` while the world is stopped. The original page remains
  executable until the replacement is installed; there is no RWX or
  non-executable window.
- Watch mode currently forces the Go internal linker. Ordinary cgo packages
  supported by that linker hot-reload, including edits to C function bodies.
  On Darwin the agent resolves each mapped Mach-O image's `__got` and lazy
  symbol pointers with `dlopen`/`dlsym`, since dyld never sees these manually
  mapped images. Packages that specifically require external linking — for
  example C++ or unsupported static libraries — still require a restart.
- On Windows, the watched build always uses `-buildmode=exe`, overriding
  the toolchain's PIE-by-default on windows/amd64. PIE's load address is
  chosen by the OS at every launch, which would make the addresses a hot
  link records meaningless from one run to the next; `-buildmode=exe`
  keeps the fixed load address every other platform already gets by
  default, so a hot link's `-T` reliably lands where the running
  program's pinned symbols actually are. The linker refuses to hot-link a
  PIE binary outright rather than silently producing bad relocations.
- Windows images are never handed to the OS's PE loader — the agent maps
  them itself — so it also performs the one step that requires: resolving
  the image's own Import Address Table (the DLL functions the runtime
  depends on, e.g. `kernel32.dll`) by walking the PE import directory and
  calling `GetProcAddress` directly, the way the OS loader would.
- The watched build compiles with inlining disabled (`-gcflags=all=-l`), so
  that changing a function cannot leave stale copies of its body inside
  callers that are not being replaced. Watch mode is therefore slower than
  a normal build — it is a development mode, not a production one.
- The watcher looks at the `.go` and `.fgo` files under the module root. Like
  `./...`, it skips folders whose names start with a dot (such as `.git`, or
  git worktrees kept in `.worktrees`), plus `vendor`, `testdata` and
  `node_modules`, so editing another checkout inside the module does not
  trigger a reload. The module root itself is always watched, even when it
  is inside a dot folder.
- Each reload consumes a slice of the reserved region; after a few hundred
  reloads the program must be restarted. It says so when that happens. A
  save that changes no code the program runs (`forgo: nothing to reload`)
  is not loaded and uses no room.
- A reload links the whole program, so it costs about as long as a link,
  not as long as a build from scratch — under a second to a couple of
  seconds for a small program on a native filesystem. (If you're
  developing forgo itself from WSL with `GOROOT` on a Windows-mounted
  drive, expect that link step to be much slower — the 9p filesystem
  bridge WSL uses for `/mnt/*` paths adds real overhead to the many small
  file reads a link does; this doesn't apply to programs whose `GOROOT`
  and module live entirely on a native filesystem, WSL's own or Windows'.)
- `--watch` runs the package with default build flags; other build flags
  passed alongside it are not yet forwarded to the watched build.

### Several Go runtimes in one process — c-shared plugins

Plugin hosts load every plugin into one process: a DAW loading VST3/CLAP
plugins, Python loading extension modules. A `-buildmode=c-shared` library
carries its own Go runtime, so two Go plugins mean two Go runtimes side by
side, and upstream Go does not support that (golang/go#65050). forgo
libraries can share a process with each other, with several instances of
the same plugin, and with copies of one plugin loaded from two paths (a
VST2 and a VST3 build of the same effect).

Each library keeps a fully separate runtime: its own heap, garbage
collector, scheduler, and goroutines. The libraries only meet through the
C ABI, the same way the host talks to them:

- The `g` register of each runtime lives in its own thread-local slot
  (per-module ELF TLS on Linux, a `pthread_key` on macOS, `TlsAlloc` on
  Windows), so on any thread each runtime only sees its own goroutine,
  and callbacks can nest host → A → C → B → C → A on one thread.
- No Go symbol is exported from the library. ELF output is linked with
  `-Bsymbolic`, Mach-O uses two-level namespaces, and PE exports only the
  `//export` set, so neither runtime's references can bind to the other's
  copy, even when the host loads with `RTLD_GLOBAL`.
- Signal handlers chain: the library loaded last handles a signal first and
  passes it on when the thread is not running its own Go code. Upstream Go
  only does that for faults. forgo also forwards the preemption (`SIGURG`)
  and profiling (`SIGPROF`) signals each runtime sends to its own threads.
  Without that, the library loaded last swallows the earlier library's
  preemption requests. The earlier runtime then can never stop a goroutine
  in a tight loop, and its next garbage collection hangs the process.

`TestMultiRuntime` in `src/cmd/cgo/internal/testcshared` checks all of this.
It runs two different libraries and two copies of one library from 8 host
threads with forced GCs, many instances of one plugin, nested cross-library
callbacks with recovered panics, recovered nil dereferences while the other
runtime is busy, preemption of a spinning goroutine, a host `SIGSEGV`
handler installed before the libraries, and the golang/go#65050 reproducer.
[`pluginval/`](pluginval/README.md) repeats the multi-runtime cases in a
real plugin host: it validates pure-Go VST3 plugins with Tracktion's pluginval
at its highest strictness, with four Go runtimes in one process.

Process-wide state. Some things a Go runtime sets belong to the whole
process, so several runtimes share them:

- `os/signal.Notify`: every forgo runtime that calls `Notify` for a signal
  gets it. A runtime whose handler sits on top of another forgo runtime's
  handles the signal and also hands it down, and a runtime that has called
  `Reset` or `Stop` passes what it is handed on to the next forgo runtime
  only. A C handler installed before the libraries loses the signal while
  any runtime is listening, as upstream documents for `Notify` in a library,
  and gets it back once they have all called `Reset`. On Linux, macOS, and
  FreeBSD the runtimes tell each other's handlers from C ones through the
  dynamic loader (`dladdr`, `dlopen`, `dlsym`), so this works between forgo
  c-shared libraries, but a c-archive runtime, an upstream Go library, and a
  statically linked program fall back to upstream's rule: the runtime that
  asked last gets the signal. Upstream Go also restored the handler it had
  found on `Reset` even when another runtime had installed one on top since,
  which took the signal away from that runtime. A forgo runtime leaves its
  handler in place and passes signals through instead. `signal.Ignore` still
  ignores the signal for the whole process.
- `SIGPIPE`: a Go write to a closed pipe or socket fails with `EPIPE` in
  whichever runtime made it. The handler chain passes the signal down to
  the runtime running on that thread.
- Open-file limit: a Go program raises its soft `RLIMIT_NOFILE` at startup
  and puts the original back in the processes it starts. A forgo c-shared or
  c-archive library leaves the limit to the host. A runtime loaded after
  another one could not tell the raised limit from the host's own, and
  would hand the raised limit to its child processes. A library that needs
  many open files should raise the limit itself with `syscall.Setrlimit`.
- Environment: each runtime copies the environment when it loads.
  `os.Setenv` updates the C environment and the calling runtime's copy, but
  not the copies of runtimes that are already loaded, just as when a C host
  calls `setenv`. A `GODEBUG` change applies only to the runtime that made
  it.
- Exit: `os.Exit` in any runtime ends the process at once, running only that
  runtime's exit hooks. The Go runtime registers no C `atexit` handlers.
- Crash reports: an unrecovered panic or fault in one library prints that
  library's goroutines only, whatever `GOTRACEBACK` says, while the other
  runtimes keep running until the process exits.
- Windows timer resolution: the runtime sleeps on high-resolution waitable
  timers and leaves the system timer alone. On Windows versions without
  them it falls back to `timeBeginPeriod`/`timeEndPeriod`, which Windows
  counts per call, so one runtime cannot cancel another's request.
- Windows console control events: every runtime registers a handler when it
  loads, and Windows calls the newest first. The runtimes also register in a
  per-process list (a named file mapping keyed by the process ID), and the
  first handler Windows calls delivers `os.Interrupt` or `SIGTERM` to every
  runtime that called `Notify` for it. If any of them did, the event stops
  there, so C handlers below lose it, as with one runtime. For a close,
  logoff, or shutdown event that handler then blocks until Windows ends the
  process, while every runtime that asked cleans up.

`TestMultiRuntime` covers `Notify` delivery to both runtimes and the
hand-back on `Reset`, Ctrl+Break on Windows, `SIGPIPE`, the open-file limit,
and the crash reports.

Rules for plugin authors:

- Pass only C data between libraries. Never hand a Go pointer, func value,
  channel, or interface to another library. The other runtime cannot scan
  or unwind it.
- All instances of a plugin loaded from one file share one library image and
  one runtime, however many times the host opens it. Package-level
  variables are therefore shared by every instance. Keep per-instance state
  in an object the host holds a handle to, such as a `runtime/cgo.Handle`
  or an index into a table guarded by a mutex.
- Expect several host threads to call into the library at once, and expect
  an instance to move between threads.
- A library can be unloaded and loaded again; see "Unloading and
  reloading" below for the goroutine rules.

Limits:

- On darwin/amd64 (Intel Macs and Rosetta), upstream Go keeps `g` in the
  Apple-reserved TLS slot `%gs:0x30` that every runtime shares. forgo uses a
  per-runtime `pthread_key` instead, whose offset from `%gs` is in
  `runtime.tls_g`. Debuggers that read `g` from `%gs:0x30` won't find it.
- Unloading is supported on linux/amd64, linux/arm64, darwin/amd64,
  darwin/arm64, windows/amd64 and windows/arm64. On other platforms a
  library stays loaded after `dlclose`, as with upstream Go.
- A library built by upstream Go does not forward preemption signals. If
  one is loaded after a forgo library, it can still swallow the forgo
  library's preemption requests. Load upstream-built libraries first when
  you control the order.

#### Unloading and reloading

Hosts unload a plugin (`dlclose`, `FreeLibrary`) when its last instance is
removed, and may load it again later. Upstream Go libraries cannot be
unloaded (golang/go#11100): on Linux they are linked with `-z nodelete`, and
elsewhere the runtime's threads keep running code that has just been
unmapped. forgo libraries shut their runtime down when they are unloaded,
and the next load starts a fresh runtime with fresh package variables.

When the host drops the last reference to the library, its destructor
stops the world, ends every thread the runtime created and waits until they
are gone, restores the signal handlers it installed (Unix) or removes its
exception, console and power-event handlers (Windows), closes the network
poller, and unmaps all the memory the runtime mapped. When the process
exits instead, nothing changes: the runtime is left running, as before.

Goroutine lifetime rules:

- Goroutines still alive at unload are discarded where they stand. A
  goroutine blocked on a channel, a lock, a timer, `time.Sleep`, or network
  I/O is simply never resumed; its deferred calls do not run. Do any cleanup
  (flushing files, closing connections) from the host's deinit callback,
  through an `//export` function, before the host unloads the library.
- A goroutine inside a blocking system call or a C call must return before
  the unload. The runtime waits up to five seconds for it. If it is still
  there, the unload is refused with the fatal error `unloading a Go library
  while goroutines are blocked in system calls or C code`, because the
  library's code is about to disappear under it. Stop such goroutines from
  the deinit callback, for example by closing the file or pipe they read.
- No host thread may be inside a call into the library while it is being
  unloaded; that is a fatal error too.
- Libraries can be unloaded in any order. Signal handlers form a chain: a
  library loaded later (or a crash reporter) saves the handler below it and
  forwards signals to it. On Unix a forgo library therefore installs its
  handler through a small forwarding stub mapped outside the library. While
  the library is loaded the stub forwards to its runtime; at unload it is
  pointed at the handler that was installed before the library's (or at the
  default or ignore action), so the handlers above keep working. The stub
  then stays mapped, two pages per such unload. Where the process cannot
  map executable memory, such as under a hardened runtime without the
  entitlement for unsigned executable memory, the library installs its
  handler directly, as before, and must be unloaded in the reverse order of
  loading: a handler left in the chain after its library is gone crashes
  the process when a signal is forwarded to it.

`TestMultiRuntime/*/unload` loads, uses and unloads one library 100 times
in one process while a second library stays loaded and busy. Each reload
must start with fresh package state, the library must really be gone after
every unload, the thread count and (on Linux) the number of memory mappings
must not grow, and the remaining library must still recover faults and
preempt goroutines afterwards. `UnloadBlocked` and `ExitBlocked` check the
refusal above and that exiting with such a goroutine still works.
`*/unloadbelow` loads A, then B, unloads A while B's handler sits on top of
A's, and checks that B still recovers faults and preempts goroutines and
that a host `SIGSEGV` handler installed before A still gets faults in C
code.

### SIMD Mandelbrot benchmark

[`examples/mandelbrot`](examples/mandelbrot) is an allocation-free Mandelbrot
benchmark with matching scalar and SIMD kernels. It validates the two
checksums (with a tight ARM64 boundary-rounding tolerance), then reports
calibrated frame time, pixel throughput, and speedup.
Forgo enables Go 1.28's experimental `simd/archsimd` package by default as a
language feature: the example uses eight-lane AVX2 on AMD64 and four-lane Neon
on ARM64 without requiring callers to set `GOEXPERIMENT`.

## Versioning

forgo has its own version, independent of the golang/go release it's synced
against — tracked in [`FORGO_VERSION`](FORGO_VERSION) at the repo root and
tagged as `vX.Y.Z`. Bump it locally with:

```bash
./scripts/version.sh show    # print the current version
./scripts/version.sh patch   # or minor / major — bumps and writes FORGO_VERSION
```

In practice this is normally driven by the [Release workflow](.github/workflows/release.yml)
(Actions → Release → Run workflow → pick `patch`/`minor`/`major`), which
bumps `FORGO_VERSION`, commits and tags it, builds the toolchain for
linux/amd64, darwin/arm64, and windows/amd64, and publishes them all to a
new GitHub release. (Intel Mac/darwin-amd64 isn't built; it runs fine under
Rosetta 2 on Apple Silicon, or build from source.) [CI](.github/workflows/ci.yml)
builds and smoke-tests the toolchain on every push/PR (Linux, macOS,
Windows) so a release build is never the first time a change gets built end
to end.

## Building

This repo's root *is* a Go distribution checkout (`src/`, plus `bin/`,
`pkg/`, `lib/`, `api/`, `go.env` needed to bootstrap-build it) — it's what
you get by forking golang/go. Build it like upstream Go:

```bash
cd src
GOROOT_BOOTSTRAP=/path/to/a/go1.26+/install ./make.bash   # Linux/macOS
# or ./make.bat on Windows, ./make.rc on Plan 9
```

This produces `bin/forgo`, the name you actually invoke:

```bash
GOROOT=/path/to/forgo /path/to/forgo/bin/forgo run ./examples/factorial
```
