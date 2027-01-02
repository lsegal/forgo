# forgo — agent instructions

This repository is **forgo**, a real git fork of [golang/go](https://github.com/golang/go)
(currently synced to the Go 1.28 release branch — see [README.md](README.md) for
the full design writeup and how the daily upstream sync works). Code in
this repo is **not plain Go** — it compiles with a custom `forgo`/`compile`
binary (built under `bin/`, `pkg/tool/`) that understands nine extra
language features. When you write or edit `.go` files in a forgo project,
use these features where they apply. Writing plain-Go idioms where a forgo
feature fits is a style regression, not a neutral choice.

Quick identification: a repo is a forgo project if it has a `bin/forgo`
(or `bin/forgo.exe`) built from this source tree, or if its code already
uses `?`, `throw`, postfix `if`, `with`, `enum`, `//fgo:comptime`,
`//fgo:macro`, `//fgo:nogc`, or `//fgo:kernel`. If unsure, check for a forgo `GOROOT` (a directory with
`src/cmd/compile/internal/forgo`).

## Rule 1: propagate errors with `?`, not manual `if err != nil` chains

**Default to this.** Any time you write a function that calls other
fallible functions and needs to bubble up their errors, give it a **named**
error result and use `?` instead of hand-written `if err != nil { return
..., err }` blocks.

```go
// Write this:
func loadConfig(path string) (cfg *Config, err error) {
	f := open(path)?
	data := parse(f)?
	cfg = data.normalize()?
	return
}

// Not this:
func loadConfig(path string) (*Config, error) {
	f, err := open(path)
	if err != nil {
		return nil, err
	}
	data, err := parse(f)
	if err != nil {
		return nil, err
	}
	cfg, err := data.normalize()
	if err != nil {
		return nil, err
	}
	return cfg, nil
}
```

Both compile to the same thing — `?` is lowered to exactly the manual form
before type-checking — but the `?` version is what a forgo codebase expects
to see. Only fall back to a manual `if err != nil` when you need to do
something with the error other than propagate it unchanged (wrap it with
extra context via `fmt.Errorf("...: %w", err)`, log it, retry, etc.).

### The rules `?` requires

1. **The enclosing function (or func literal) must declare its last result
   as a named `error`.** `func f() (T, err error)` or `func f() (err
   error)`. If you're adding `?` to a function that currently returns
   `(T, error)` with an unnamed result, **name the error result first**
   (e.g. `error` → `err error`) — this is a required, mechanical edit, not
   optional cleanup.
2. `expr?` used where a value is expected (`x := f()?`, `f()?.g()`, `if
   f()? { ... }`) assumes `expr` evaluates to exactly `(value, error)`.
3. `expr?` used as a whole statement (`f()?` alone on a line) assumes
   `expr` evaluates to a bare `error`. To discard a value from a
   `(value, error)` call in statement position, write `_ = f()?`, not bare
   `f()?`.
4. It chains: `?` is a postfix operator at the same precedence as `.` and
   `(...)`, so `foo()?.bar()?` parses as `(foo()?).bar()?`.
5. It works inside `if`/`for`/`switch` init clauses (`if f()?; cond { ... }`),
   in an `if` condition or `switch` tag (also after an init statement), in
   `switch`/`select` clause bodies, and inside a `for` loop's `Cond`/`Post`
   clauses — not just the function body.
6. It does **not** work: in a package-level `var`/`const` initializer;
   directly inside a labeled statement when that would require hoisting
   code before the label (put the fallible call above the label instead);
   in a `switch` case expression or a `select` case's send or receive;
   or in a `for` loop's `Cond`/`Post` when that clause is a channel send.

If a function's error result isn't named and can't be renamed (e.g. it's
part of a public API you can't change), keep using manual `if err != nil`
there — don't contort the signature just to use `?`.

## Rule 1b: bail out early with `throw`, not `return zero..., err`

**Default to this** for guard clauses that fail a function outright,
instead of spelling out every leading zero value by hand.

```go
// Write this:
func makeThing(s string) (*Thing, error) {
	if s == "" {
		throw errors.New("empty")
	}
	return &Thing{name: s}, nil
}

// Or, equivalently, for a plain message:
func makeThing(s string) (*Thing, error) {
	if s == "" {
		throw "empty"
	}
	return &Thing{name: s}, nil
}

// Not this:
func makeThing(s string) (*Thing, error) {
	if s == "" {
		return nil, errors.New("empty")
	}
	return &Thing{name: s}, nil
}
```

`throw EXPR` lowers to a `return` that passes `EXPR` through as the last
(error) result and fills every other result with its zero value — `throw
errors.New("empty")` and `throw "empty"` are exactly equivalent; the
second is sugar for the first. Unlike `?`, `throw` does **not** require a
named error result — it works in any function whose last result's type is
spelled `error`.

Constraints:
- Every result before the last must have a **syntactically obvious** zero
  value: pointer, slice, map, chan, func, interface (including `any` and
  `error`), or a basic type (`string`, `bool`, the numeric types). A named
  struct/array/defined type isn't nil-able and can't be zeroed without a
  type checker, so `throw` there is a compile error: `no default value for
  <result>`. Use a manual `return` in that case.
- `throw "literal text"` requires the file to already `import "errors"`
  (however it's named, or via `.`) — the compiler can't add an import for
  you after the fact, since `go build` computes a package's dependencies
  from the literal source text before the compiler ever runs.
- `throw` is a **contextual** keyword, not a reserved word: `throw(x)`,
  `throw.field`, `throw = x`, and a bare `throw` used as an identifier
  (e.g. `runtime.throw`) are unaffected and parse exactly as they did
  before. Only `throw` immediately followed by a new operand (another
  name or a literal) is read as the `throw` statement.

**Never hand-write `return nil, errors.New(...)` (or any other
`return zero..., err`-shaped statement that only exists to fail the
function out) when the last result is `error`** — that's exactly what
`throw` replaces. The only time a manual `return ..., err` belongs in a
forgo codebase is when `err` isn't a *new* error being introduced right
there (i.e. it's a value already bound to a variable from earlier in the
function) — that's not what `throw` is for; see Rule 1 for that case
(`?`), or write the manual `return` if `?` doesn't apply either (e.g. the
error result isn't named).

## Rule 1c: collapse a one-statement guard into postfix `if`

**Default to this** when a guard clause's body is a single eligible
statement — most often `throw`, `return`, or `continue`/`break` — instead
of writing out the block form.

```go
// Write this:
func check(s string) (n int, err error) {
	throw "empty" if s == ""
	n = len(s)
	return
}

// Not this:
func check(s string) (n int, err error) {
	if s == "" {
		throw "empty"
	}
	n = len(s)
	return
}
```

`STMT if COND` is exactly equivalent to `if COND { STMT }` — it's parsed
and lowered to that form before type-checking, so there's no behavioral
difference, only a more compact guard clause.

Eligible statement kinds: an expression statement, a channel send, a plain
(non-`:=`) assignment (including `++`/`--`), `return`, `throw`, and
`break`/`continue`/`goto`.

Constraints:
- **Never** use it for a short variable declaration (`x := f() if cond`) —
  that's a compile error, and intentionally so: wrapping `:=` in an
  implicit block would silently shrink the new variable's scope to just
  that block. Use the block form (`if cond { x := f() }`) instead, or, if
  the variable needs to outlive the guard, declare it above the guard and
  assign inside it (`var x T; x = f() if cond`).
- **Never** use it for `fallthrough` — it must remain the literal last
  statement of its `switch` case, not the body of a synthesized `if`.
- Only reach for it when the guard body really is one statement. Don't
  contort two-or-more-statement bodies to fit — use the ordinary block
  form there; postfix `if` is a compaction, not a control-flow rewrite you
  should chase for its own sake.
- It composes with `throw` and `?`: `throw "empty" if s == ""` and
  `x := f()? if cond` (the `?` inside the guarded statement) both lower
  correctly, in that order (postfix `if` unwraps first, so `throw`/`?`
  lowering see an ordinary statement inside a regular `if` afterward).

## Rule 1d: let a struct argument's type come from its parameter

**Default to this** when passing a struct literal straight to a parameter
of that struct type (or a pointer to it): leave the type name off.

```go
// Write this:
run(&{Name: "job", Retries: 3})
draw({X: 1, Y: 2})

// Not this:
run(&options{Name: "job", Retries: 3})
draw(point{X: 1, Y: 2})
```

For a parameter of struct type `T`, `{...}` means `T{...}`; for a
parameter of type `*T`, both `{...}` and `&{...}` mean `&T{...}` (prefer
`&{...}`, which keeps the pointer visible). Constraints:
- `&{...}` works only as a whole call argument — not `x := &{...}`, a
  return value, or an operand of a larger expression.
- Since Go 1.28, Go itself accepts `{...}` wherever the type it gets is
  known (a variable with a type, a return value, any parameter type),
  in modules whose `go.mod` says `go 1.28` or later. forgo also accepts
  it for struct and pointer-to-struct call arguments in older modules.
- Not a generic function whose type arguments are still being inferred
  (instantiate it explicitly, `f[T]({...})`, or name the type).

## Rule 1e: scope a resource's Close to a block with `with`

When a value must be closed once a block is done with it (a file, a
connection, a lock-like handle), write `with NAME := VALUE { ... }`
instead of `x := ...; defer x.Close()` whenever the resource's life is
shorter than the function — above all inside loops, where `defer` would
keep every iteration's resource open until the function returns:

```go
func countLines(paths []string) (n int, err error) {
	for _, p := range paths {
		with f := os.Open(p)? {
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				n++
			}
			sc.Err()?
		} // f closed here, every iteration
	}
	return n, nil
}
```

- `NAME.Close()` runs however the block is left: falling off its end,
  `break`/`continue`/`goto`, `return`/`throw`/`?`, or a panic.
- In a function whose last result is a named `error`, a `Close` error is
  returned (on normal exit) or kept as the error if none is set yet (on
  return). Prefer that signature for functions that write through the
  resource, where a failed `Close` means lost data.
- Keep `defer x.Close()` when the resource lives for the whole function
  anyway; `with` is for narrower scopes.
- In nogc code, `with t := build() { ... }` on a pointer without a
  `Close` method frees the object by the end of the block. Use it for a
  structure that lives for part of a function (a per-iteration index, a
  scratch tree). The value must be an allocation or a call's result, and
  nothing may keep a reference past the block (no storing it elsewhere,
  returning it, copying it to an outer variable, or capturing it): the
  compiler rejects those, and the end of the block panics if a callee
  handed the object to the GC anyway. Build such structures without
  assigning a field that could lead back to its object (rebuild the path
  instead, as `examples/rbtree` does), or nogc hands them to the GC.

## Rule 1f: model "one of these cases" as an `enum`, matched with an exhaustive type switch

**Default to this** when a value is exactly one of a fixed set of cases,
some of which carry data — instead of a sealed interface with a marker
method and one struct per case, or an `int` kind field next to fields that
only some kinds use.

```go
// Write this:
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

// Not this:
type Shape interface{ isShape() }
type Circle struct{ radius float64 }
type Rect struct{ w, h float64 }
func (Circle) isShape() {}
func (Rect) isShape()   {}
```

- Build values with constructors: `Shape.Circle(2)`, `Shape.Empty`. A
  generic enum infers its type arguments from a constructor's arguments
  (`Option.Some(x)`); spell them out when there are none
  (`Option[int].None`). Never write a struct literal of an enum type.
- Match with `switch v := x.(type)` and cases naming variants. In a case
  naming one variant with fields, `v` holds that variant's fields (`v.w`;
  positional fields are `v._0`, `v._1`, ...). In a case naming several
  variants, a unit variant, or `default`, `v` is the enum value.
- **Name every variant instead of writing `default`.** The compiler rejects
  a switch that misses a variant (`switch on Shape is not exhaustive:
  missing case Shape.Empty`), so adding a variant later points you at every
  switch that must handle it; a `default` silently swallows it instead.
  Only use `default` when the cases it covers genuinely share one meaning.
  `forgo vet -enumdefault` lists every `default` in an enum switch and the
  variants it hides; run it when auditing switches after adding a variant.
- An exhaustive switch (no `default`) whose cases all `return` or `panic`,
  with no `break` out of it, is a terminating statement. **Never write a
  trailing `panic("unreachable")` or dummy `return` after it** — the
  compiler already panics if an invalid (unsafe-built) value reaches it.
- The zero value is the first variant with zero fields — put the best
  default first. Enums compare with `==` when all fields are comparable,
  and `%v` prints `Circle{2}`.
- An enum whose variants carry no data (`type Level enum { Debug; Info;
  Warn }`) replaces an `iota` const block when the set is closed; an
  expression switch over it is checked for exhaustiveness too.
- Keep an interface when the set of cases is open (other packages add
  implementations) or the cases are distinguished by behavior (methods)
  rather than data.

## Rule 2: use `//fgo:comptime` for values that can be computed once, at compile time

If you're computing a `const` from a pure function of literal/constant
inputs — a table, a hash, a formatted string, a size — write the function
as `//fgo:comptime` and call it directly in the `const` declaration,
instead of computing it by hand or leaving it as a runtime `var`.

```go
//fgo:comptime
func crc(s string) uint32 {
	var c uint32 = 0xFFFFFFFF
	for i := 0; i < len(s); i++ {
		c ^= uint32(s[i])
		for b := 0; b < 8; b++ {
			if c&1 != 0 {
				c = (c >> 1) ^ 0xEDB88320
			} else {
				c >>= 1
			}
		}
	}
	return ^c
}

const magicHash = crc("forgo") // computed by the compiler, not at runtime
```

Constraints:
- The function is ordinary Go and also compiles/runs normally at runtime —
  `//fgo:comptime` only adds compile-time-callability, it doesn't remove
  the function from the binary.
- Folding only triggers when the comptime function is called **directly as
  a `const` initializer** (`const x = f(...)`), not in general
  constant-expression positions like an inline array length
  (`var a [f(3)]int` won't fold — assign to a `const` first, then use that
  `const`).
- The comptime interpreter supports a subset of Go: basic-type locals with
  Go's integer semantics (wraparound, truncating division, shifts,
  conversions), `if`, `for` (including `range`), `switch`,
  `break`/`continue` (also labeled), local constants (also `iota` groups),
  slices, arrays, structs, maps with string keys, pointers, type assertions
  and type switches, closures and function values, methods (each marked `//fgo:comptime` itself; embedding
  and interfaces work), generic functions and types, multiple results,
  package-level constants, calls to other `//fgo:comptime` functions (of
  this or an imported package), and
  `fmt.Sprintf`/`strconv.Itoa`. A comptime function may return a slice
  (or struct or map): `const table = build(n)` puts the table in the
  binary's data, so prefer it over building lookup tables in `init()`.
  The result can't hold pointers, functions or non-nil interface values
  (`json.Unmarshal[map[string]int]`, not `map[string]any`). A map constant
  is rebuilt at each use other than `m["constant key"]` and `len(m)`: copy
  it to a package-level `var` for run-time lookups.
  **No `defer`, `goto`, goroutines, channels, enums or package-level
  variables** inside a comptime function body: use parameters, or compute
  the value at runtime (`var`, `init()`) instead.
- Called at run time, a comptime function is nogc code (a `//fgo:nogc`
  root, see Rule 4).
- Read schemas, specs and other data files with `comptime/embed`
  (`embed.ReadFile`, `ReadDir`, `Load`, ...) instead of generating code from
  them. Relative paths are relative to the directory of the package whose
  `const` is being computed, also inside a function it calls. Everything
  read, listed or tested for existence is a tracked build input: never add
  a dummy edit, `-a` or `forgo clean -cache` to pick up a changed file.
  Keep the files next to the package's source, since `forgo mod vendor`
  does not copy subdirectories unless a `//go:embed` names files in them.

## Rule 3: use `//fgo:macro` for AST-level code generation, not for things a normal function/generic can do

Reach for a macro only when you need to generate or transform *syntax* at
the call site — e.g. duplicating an argument expression, building
boilerplate control flow around a caller-supplied expression. If a regular
function, method, or generic would work, use that instead; macros are a
last resort because they are harder to read/debug than ordinary Go.

```go
//fgo:macro
func double(x Node) Node {
	return Quote(func() {
		Splice(x) + Splice(x)
	})
}

double(compute()) // expands, at compile time, to: compute() + compute()
```

- `Quote(func(){ ... })` captures the function literal's body as a syntax
  template. A single-expression body unwraps so the macro can be used in
  expression position; anything else makes it a statement-position macro.
- `Splice(x)` substitutes the syntax tree bound to macro parameter `x` (or
  something quoted) into the template. A computed int, float, string or
  bool is substituted as an untyped literal.
- `Literal(x)` is the value of an argument that is a string or number
  literal; anything else is a compile error at that argument.
- Macro bodies can use the control flow and locals comptime functions can,
  and call the package's `//fgo:comptime` functions and the native helpers
  (`fmt.Sprintf`, `strconv.Itoa`, `comptime/embed`, `comptime/json`), and use
  package-level constants. Put parsing and other logic in comptime functions,
  and pass them `Literal(x)`, not `x` itself, unless their parameter is an
  `ast.Node` or `[]ast.Node`.
- Macro parameters and results are `Node`s (`comptime/ast`'s `ast.Node`; the
  last can be `...Node`). Macro signatures are never type-checked, only their
  expansion is. Don't give macro parameters other Go types.
- For anything a template can't express (a computed field list, looking into
  an argument), import `comptime/ast`: `n.Kind()`, `n.Children()`,
  `n.Value()`, and constructors such as `ast.StructType(fields...)` and
  `ast.Call(f, args...)`. `ast.Declare(decls...)` adds package-level types,
  functions, variables and constants. See `examples/macronodes`.
- Macros are hygienic: what a macro declares is renamed in each expansion, so
  don't invent unlikely names, and don't expect the caller to see them. Take
  the name as an argument, or use `ast.CallerIdent("name")`, to declare
  something for the caller. Struct fields and methods keep their names.
- Report mistakes in arguments with `n.Error(msg)`, and those inside a string
  literal with `n.ErrorAt(offset, msg)` or `n.ErrorRange(start, end, msg)`
  (byte offsets into its value), so that the compile error is at the exact
  line and column. Report every mistake, then return anything.
- For text with Go expressions in it, call `n.Parts()` on a string literal
  argument: it returns text, hole, text, ..., text, where the holes are the
  expressions in `${expr}`. `$${` is a literal `${`. Don't parse holes by hand,
  and don't expect `${` to mean anything in a string that no macro calls
  `Parts` on. See `examples/macroparts`.
- Macros are called as `name(...)`, or as `pkg.Name(...)` if another
  package exports them. Names in an exported macro's template resolve in the
  macro's own file, including unexported declarations and its imports, so a
  caller needs neither.
- Macro calls are expanded before type-checking, in function bodies and in
  package-level declarations.
- A macro that needs to know a type is marked `//fgo:macro typed` and imports
  `comptime/ast`: `x.Type().Kind()`, `.Fields()`, `.Identical(u)` and so on,
  `x.Mode()`, and `ast.Lookup("name")`. It expands during type checking, and
  its call has the type of the expansion. The type of an unconverted literal
  is `untyped ...`: use `x.Type().Default()`. Use an ordinary macro when the
  expansion does not depend on types. See `examples/macrotyped`.
- To check a language in strings (SQL, routes, ...), write a library with a
  typed macro that calls `text.Parts()`, parses the text with comptime
  functions, checks each hole with `hole.AssignableTo(t)`, and reports errors
  with `ErrorRange`. Don't add a code generator. See README.md's "Writing an
  embedded language as a library" and `examples/embeddedlang`.

## Rule 4: mark allocation-heavy code `//fgo:nogc`

Reach for `//fgo:nogc` when code allocates a lot and either (a) profiling
or benchmarking shows GC pressure from it, or (b) it builds persistent,
tree-/DAG-shaped structures (trees, persistent maps, ASTs, tries). Put the
directive on the function that does the work (the root); it and every
function of the same package it calls allocate their structs outside the
GC heap, reference-counted and freed immediately on last use. No `free`
call, no new syntax, no change to the types: plain `*T` code, and the same
types and functions stay garbage collected for other callers.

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

//fgo:nogc
func checksum(d int) int {
	return sum(build(d)) // the tree is freed right after sum
}
```

- **Keep the hot path inside the root's package.** Calls to other
  packages' functions (unless inlined), func values, interface methods,
  generic functions and goroutines leave nogc code: an object passed to
  one that may keep it or change its pointers is handed to the GC, with
  everything it reaches. So is one stored in a map, interface, slice,
  global, closure or channel, one whose field address escapes, and one
  given a pointer to itself outside a composite literal (a cycle). That's
  always correct, but those objects are then freed by the GC, later.
- **Rebuild, or edit in place knowing the type is then the GC's.** To
  "change" a tree, rebuild the path (`&Node{Val: t.Val, Left:
  insert(t.Left, v), Right: t.Right}`), which reuses the dying nodes'
  memory for the new ones when the old tree isn't shared. Editing it in
  place instead (`t.Left = insert(t.Left, v)`, rotations) makes nogc
  code allocate that node type, and every struct type it points to, on
  the GC heap from the start: about as fast as garbage collected code,
  but not counted or freed early. Do that when the structure lives
  long and is edited a lot; rebuild when it is short-lived.
- **`//fgo:nogc strict`** makes each of those hand-offs a compile error
  (in the root and everything it calls), naming the object and where it
  goes. Use it where the code must never fall back on the GC, and to find
  out why something is handed off. Stores into an object nogc code didn't
  allocate (a receiver from GC code, say) are errors under strict too. See
  [examples/nogcstrict](examples/nogcstrict/main.fgo).
- **`//fgo:nogc` on a type** makes its methods strict roots. When such a
  type is allocated by GC code and keeps nogc objects, tag the fields
  holding them `fgo:"nogc"` (pointer-to-struct fields only): they hold
  counted references even in a GC object, shared between goroutines
  (counted atomically) and released when the GC frees the object. A
  struct holding a tagged field must never be copied (compile error):
  always use `*T`, never pass, return, assign or range over `T` by value.
  GC code reading the field hands the object off, so keep reads inside
  the type's methods. See
  [examples/nogcstruct](examples/nogcstruct/main.fgo).
- **Don't reach for this by default.** It's a targeted optimization, not a
  style preference: plain GC-backed code remains the default for anything
  that isn't on a hot, allocation-heavy path.
- Ownership of parameters, release timing, and reuse are all inferred by
  the compiler — don't try to manage this by hand. See
  [README.md](README.md)'s "`//fgo:nogc` — reference counted memory, no
  GC" section for the full rules and limits.
  [examples/nogc](examples/nogc/main.fgo) and
  [examples/rbtree](examples/rbtree/main.fgo) are runnable references.

## Rule 5: write GPU kernels and shaders as `//fgo:kernel` / `//fgo:vertex` / `//fgo:fragment` functions

When code needs GPU compute or shaders, write them as ordinary Go functions
in the same package, not as CUDA/GLSL/MSL/WGSL source strings or separate
shader files. The compiler lowers them to SPIR-V, MSL, GLSL and WGSL, and
kernels also to OpenCL C.

```go
//fgo:kernel workgroup(256)
func saxpy(out gpu.Buffer[float32], a float32, x, y gpu.Buffer[float32]) {
	i := gpu.GlobalInvocationID.X
	if i < uint32(len(out)) {
		out[i] = a*x[i] + y[i]
	}
}

err := gpu.Launch4(gpu.Default(), gpu.Threads(len(out)), saxpy, out, 2, x, y)
```

- Launch through `gpu.LaunchN` (N = the kernel's parameter count). The
  kernel argument must name a `//fgo:kernel` function of the same package,
  and every argument must have exactly its parameter's type. Convert host
  slices explicitly: `gpu.Buffer[float32](s)`. Never call a GPU function
  directly or store it in a variable. The only other places it may appear
  are `gpu.NewPipeline`, `gpu.VertexArgs`, `gpu.FragmentArgs`,
  `gpu.Source`, `gpu.EntryPoint`, `gpu.WorkgroupSize` and
  `gpu.Bindings`.
- GPU code is a restricted subset: `bool`/`int32`/`uint32`/`float32`
  (plus `int`/`uint` as 32-bit), `gpu.Vec2/3/4`, `gpu.Mat2/3/4`, arrays and
  structs of those, `if`, `for`, and helper functions with at most one
  result: plain or generic functions of the same package, and exported
  functions and value-receiver methods of other packages that import
  `fgo/gpu` (their constants and struct types work too). Same-package
  helpers can take `gpu.Buffer[T]`, `gpu.Texture2D` and `gpu.Sampler`
  parameters that the entry point passes through; helpers of other
  packages cannot. `gpu.Sample` works only in fragment shaders (also
  through helpers); elsewhere read textures with `gpu.SampleLevel`,
  `gpu.SampleGrad`, `gpu.Load` and `gpu.TextureSize`. A generic helper of
  another package needs constraints with finite type sets
  (`gpu.Scalar`, `gpu.Float`). Put shared noise/color/lighting helpers
  in a library package instead of copying them. Write vector math with operators,
  as in a shading language: `v*2 - w`, `0.5 * v`, `m * v` (`Mat4 * Vec4`),
  `p ^ p>>16` on integer vectors, and `p += d`. They work part by part on
  vectors of the same type, or a vector and a number of its element type;
  mixed sizes or element types are compile errors. Swizzles are methods
  (`v.XY()`, `v.ZYX()`), `gpu.Convert3[float32](u)` changes the element
  type and `gpu.Splat4[float32](1)` makes a vector from one number. The
  operators work outside GPU code too, so CPU helpers and `gpu.CPU()`
  kernels use the same code.
  The `gpu` math functions (`gpu.Sin`, `gpu.Fract`, `gpu.Smoothstep`, `gpu.Mix`,
  ...) take float32 vectors as well as float32 and work component by component,
  so write `gpu.Floor(uv)` rather than one call per component.
  Matrices have `gpu.Transpose`, `gpu.Inverse` and `gpu.Determinant`.
  Allocation, goroutines, channels, `defer`, maps, strings, interfaces,
  closures, func values, pointers, recursion, `panic`, `switch`, package
  variables and calls into the standard library (`math`) are compile
  errors; a helper of another package that breaks a rule is an error at
  the call that names the helper's line. The
  built-in inputs (`gpu.GlobalInvocationID`, ...) can only be read in the
  entry point itself, so pass them to helpers.
- Integer `%` and shifts match Go on every backend (sign of the left
  operand; shifts by 32+ give 0 or -1). Division or `%` by zero cannot
  panic on a GPU and gives a backend-dependent value, so guard divisors.
- Buffer element types must have the same layout in Go and on the GPU:
  no `Vec3` or `Mat3` elements or fields, and pad structs so that every
  `Vec2`/`Vec4`/`Mat2`/`Mat4` field is naturally aligned. The compiler
  names the offending field. Uniform and kernel parameter structs are
  copied field by field, so a `Mat3` is fine there.
- Workgroup-shared memory is `var tile gpu.Shared[[256]float32]`,
  declared with `var` and no initializer in the kernel's top-level block,
  and used only through `tile.V` (`tile.V[lid] = x`, then `gpu.Barrier()`).
  It is a compile error anywhere else, and a kernel's shared variables are
  limited to 16384 bytes. Its contents start out undefined.
- `gpu.Barrier()` must be in uniform control flow: not inside an `if` or
  `for`, or after a `return`/`break`/`continue`, that depends on
  `GlobalInvocationID`, `LocalInvocationID`, data read from a `Buffer` or
  `Shared`, or values derived from them. Kernel parameters, `len(buf)`,
  `WorkgroupID` and constants are uniform. The compiler checks this
  (WGSL's rules), also through helpers: put the barrier before an early
  `return`, as in `if i >= n { return }`.
- `gpu.Sample` in a fragment shader must be in uniform control flow too
  (its mip level comes from neighboring fragments): not under a
  condition, or after a `return`, that depends on the varyings,
  `FragCoord`, `FrontFacing`, or data read from a `Buffer` or with `Sample`. Uniform
  struct parameters are uniform. Sample before the `if` and use the
  result inside it. The same goes for the derivatives `gpu.Dpdx`,
  `gpu.Dpdy` and `gpu.Fwidth`, also in helpers, and for both after a
  `gpu.Discard` under such a condition: take them first, then discard.
  `Discard` and the derivatives are fragment-shader only.
- Use `gpu.CPU()` in tests: it runs kernels as plain Go on any machine.
  It refuses kernels that call `gpu.Barrier` or use `gpu.Shared`, so test
  those on Metal.
- Shaders: scalar/vector vertex parameters are attributes, struct
  parameters are uniform blocks, and the varyings struct is the vertex
  shader's second result and the fragment shader's first parameter. Pair
  them with `gpu.NewPipeline(vert, frag)` so the compiler checks that
  they match, and draw with `p.Draw(dev, target, n,
  gpu.VertexArgs(vert, ...), gpu.FragmentArgs(frag, ...))`: a vertex
  attribute of type `T` takes a `gpu.Buffer[T]`, every other parameter a
  value of exactly its type (`gpu.NewTexture2D`, `gpu.Sampler{...}`,
  uniform structs), and the fragment shader's varyings take nothing.
  For depth, give the target a buffer with `target.ClearDepth(1)` and set
  `p.Depth = gpu.Depth{Test: true, Compare: gpu.Less, Write: true}`;
  clip-space z/w runs from 0 (near) to 1 (far).
- Varyings can be `float32`, `int32`, `uint32` and vectors of them.
  Integer varyings are never interpolated (flat); tag a float field
  `gpu:"flat"` to make it flat too, in both shaders. Vertex shaders read
  `gpu.InstanceIndex` (draw instances with `p.DrawInstances(dev, target,
  n, instances, ...)`), fragment shaders `gpu.FrontFacing`. A fragment
  shader may return a struct: each `gpu.Vec4[float32]` field is a color
  output (locations 0, 1, ... in field order) and one `float32` field
  tagged `gpu:"depth"` is the depth, which the depth test and write use.
- Besides `gpu.Texture2D` there are `Texture2DArray`, `TextureCube`,
  `Texture3D` and `DepthTexture2D` (made by `gpu.NewTexture2DArray`,
  `NewTextureCube`, `NewTexture3D`, `NewDepthTexture2D`). Read them with
  `gpu.SampleArray`, `SampleCube`, `Sample3D` (fragment shaders only) or
  their methods `SampleLevel`, `Load`, `Dimensions` (any shader).
  `gpu.SampleCompare` / `SampleCompareLevel` compare depths and take a
  `gpu.ComparisonSampler`, a different type from `gpu.Sampler`, so mixing
  them up is a compile error. One shader cannot both compare and read the
  same `DepthTexture2D` parameter (OpenGL binds one sampler type); use
  `SampleCompareLevel` under non-uniform conditions.
- Uniform structs are real uniform buffers (WGSL `var<uniform>`, GLSL
  `std140`, SPIR-V `Uniform`, MSL `constant`) with the std140 layout:
  array elements and nested structs start at 16-byte multiples. Go
  types need no padding. Structs over 16 KiB stay read-only storage
  buffers (std430). Place resources with `//fgo:fragment group(0)
  binding(4)` or per parameter `binding(tex=9)`; clashes are compile
  errors. `gpu.Bindings(fn, backend)` reports each parameter's kind,
  group, binding, size and field offsets, and `Binding.Append` packs a
  uniform struct's buffer.
- Only reach for this for real data-parallel work. Plain Go stays the
  default for everything else.

## Decision quick-reference

| You need to...                                                     | Use                        |
|----------------------------------------------------------------------|-----------------------------|
| Bubble up an error from a call unchanged                           | `?`                        |
| Bubble up an error with added context (`fmt.Errorf("...: %w", err)`) | manual `if err != nil`     |
| Fail a function outright with a new error                          | `throw`                    |
| Guard clause whose body is one statement (`throw`, `return`, `continue`, ...) | postfix `if` (`STMT if COND`) |
| Pass a struct literal to a `T` or `*T` parameter                    | `f({...})` / `f(&{...})`   |
| A value that is exactly one of a fixed set of cases, some carrying data | `enum` + exhaustive `switch v := x.(type)` |
| Compute a constant from literal inputs (hash, table, formatted str) | `//fgo:comptime` + `const`|
| Generate/duplicate syntax at a call site                           | `//fgo:macro`              |
| Check SQL, routes or another language in strings at compile time   | a library with a `//fgo:macro typed` |
| Close a resource when a block (often a loop body) is done with it | `with x := open()? { ... }` |
| A hot, allocation-heavy tree/DAG that's causing measurable GC pressure | `//fgo:nogc` on the function building it |
| nogc code that must never hand objects to the GC                    | `//fgo:nogc strict`        |
| A GC-allocated container whose nogc methods keep counted objects    | `//fgo:nogc` type + `` `fgo:"nogc"` `` fields |
| GPU compute or shaders                                              | `//fgo:kernel` / `//fgo:vertex` / `//fgo:fragment` + `gpu.LaunchN` |
| Anything a plain function or Go generic already does well          | plain Go — don't reach for a forgo feature just because it exists |

## Building and running

This directory *is* the forgo `GOROOT` (`src/`, `bin/`, `pkg/`, `lib/`, etc.
all present). To build or run forgo code, point `GOROOT` at this repo's
root and use its `bin/forgo` (the real, unmodified `cmd/go` build, renamed
from `bin/go` by the wrapper build scripts — see README.md's "Least
invasive by design"):

```bash
GOROOT=/path/to/forgo /path/to/forgo/bin/forgo run ./yourpackage
GOROOT=/path/to/forgo /path/to/forgo/bin/forgo build ./...
```

Using the system's regular `go` (not this repo's `bin/forgo`) on forgo
source will fail to parse `?`, `//fgo:comptime`, and `//fgo:macro` —
always use the `bin/forgo` built from `src/` in this repo.

If you change the compiler itself (anything under
`src/cmd/compile/internal/{syntax,noder,types2,forgo}`), rebuild before
testing code changes:

```bash
cd src && GOROOT_BOOTSTRAP=/path/to/a/plain/go1.24+/install ./make.bat   # or make.bash / make.rc
```

The build script itself renames the freshly built `bin/go` to `bin/forgo`
as its last step — no separate copy needed.

## Version, CI, releases, upstream sync

forgo has its own version (independent of the golang/go release it's synced
against), tracked in `FORGO_VERSION` at the repo root. Don't hand-edit that
file — use `./scripts/version.sh {show|patch|minor|major}`, or trigger the
"Release" GitHub Actions workflow (`workflow_dispatch`, pick
`patch`/`minor`/`major`), which bumps it, tags `vX.Y.Z`, builds the
toolchain for linux/amd64, darwin/arm64, and windows/amd64, and publishes a
GitHub release with prebuilt archives. The "CI" workflow builds and
smoke-tests the toolchain on Linux/macOS/Windows on every push/PR. The
"Upstream Sync" workflow runs daily, merging golang/go's default branch in
via a PR (auto-merged if CI passes, left open for manual resolution if
there are conflicts) — don't "fix" a stale-looking source file without
checking whether it's actually a few days behind upstream and about to sync.
Users install a release via `install/install.sh` (Linux/macOS) or
`install/install.ps1` (Windows) — see README.md.

forgo moved from Go 1.27 to Go 1.28 (`release-branch.go1.28`; the
`release-branch.go1.27` line is kept as it was). Upstream 1.28 changes that
forgo works around, so check these when syncing:
- `cmd/go` has its own copy of `go/build` (`cmd/go/internal/build`), which
  needs forgo's `.fgo` support too.
- `GOEXPERIMENT=runtimecgopurego` and `golistexportnewformat` are on, as
  in upstream's baseline. The c-shared unload and multi-runtime hooks exist
  in both implementations of runtime/cgo (`gcc_forgo_*.c` and
  `forgo_purego_*`), and `cmd/export`, the go/types-based `go list -export`
  tool, expands macros, records comptime inputs and writes macro libraries
  like vet's unitchecker (`go/types/exportdata/forgo.go`).
- A package build is an export action and an object action; comptime input
  tracking (`work/forgo_comptime.go`) spans both.

## Where the implementation lives (only relevant if you're editing the compiler, not writing forgo code)

- `src/cmd/compile/internal/forgo/` — the comptime/macro interpreter.
- `src/cmd/compile/internal/noder/forgo_try.go` — lowers `?` to plain
  `:=`/`if`/`return` statements.
- `src/cmd/compile/internal/noder/forgo_with.go` — lowers `with` once
  the package is type checked (types2 checks `*syntax.WithStmt` itself;
  postfix `if`, `throw` and `?` are lowered before that, inside it), then
  the package is checked again. A value with a `Close` method lowers to
  a block with a flag-guarded `defer` (return and panic paths) and an
  explicit close at the end and before each `break`/`continue`/`goto`
  leaving it; the `?` after each close is lowered by running
  `forgoLowerTry` again. A nogc pointer without one lowers to
  `NAME := _fgoWithBegin(VALUE)` and `_fgoWithEnd(NAME)` at each exit,
  generic markers it declares once per package; it reports copies of
  NAME into outer variables and function literals itself. The nogc pass
  (`ssacompile/forgo_rc.go`, `findWithEnds`) treats the begin call's result as
  the object, reports every use of it that keeps a reference, removes
  the begin call, and turns each end call into `runtime.fgoWithEnd`, a
  run-time check that the reference is the only one. Its
  terminating-statement check must agree with `go/types/return.go`'s and
  `types2/return.go`'s `WithStmt` cases.
- `src/cmd/compile/internal/noder/forgo_postfixif.go` — lowers postfix
  `if` (`STMT if COND`) to a plain `if COND { STMT }`; runs before
  `forgo_throw.go`/`forgo_try.go`.
- `src/cmd/compile/internal/types2/forgo_argcomplit.go` — struct literal
  arguments (`f({...})`, `f(&{...})`). Since Go 1.28 the parser accepts
  untyped composite literals and types2 gives them their target type;
  forgo passes a pointer parameter's base type through `&{...}` in call
  arguments (`forgoAddrLitTarget`) and skips the go1.28 version check for
  struct call arguments (`forgoArgLit`). `go/types/forgo_argcomplit.go`
  mirrors it.
- `src/cmd/compile/internal/noder/forgo_pragma.go` — parses
  `//fgo:comptime`/`//fgo:macro`.
- `src/cmd/compile/internal/noder/forgo_macro.go` — macro expansion pass.
  `internal/forgo/macro.go` mirrors it. Both run before anything is type
  checked, so `EvalMacro` turns panics on ill-typed code into errors, and
  before anything is lowered, so a comptime function's own macro calls are
  expanded before a macro first uses it (`Interp.Prepare`). The type checker
  has not evaluated constants yet, so `fgoeval.Interp` evaluates the package's
  own when they are used (`ConstDecl`), after expanding the macro calls in
  their declaration (`PrepareConst`). Those of imported packages come from
  export data: the compiler imports the packages with types2 for it
  (`importedConst`), and `internal/forgo/macrotypes/const.go` looks them up in
  `*types.Package` for vet and forgopls. `Quote`, with the arguments
  of the `Splice` calls in it, and `Literal` are `fgoeval.Host` expressions;
  `fgoeval.LiteralText` spells the literals computed values become.
- Macros work on `fgoeval.Syntax` trees, which both sides share.
  `cmd/compile/internal/forgo/node.go` and `internal/forgo/node.go` convert
  each side's trees to them and back: a new syntax node needs a case in both,
  in both directions, and in both expanders. `fgoeval/syntaxapi.go`
  implements `src/comptime/ast` (whose own functions only panic) from a table
  of constructors, which `fgoeval/syntaxinterp.go` makes available to the
  code being evaluated; `fgoeval/hygiene.go` renames what a macro declares and
  must follow the scoping rules of any new statement.
- Macros and comptime functions of other packages:
  `src/internal/fgoeval/library.go` documents the format (`Library`) and
  qualified names. `noder/forgo_library.go` writes the source of a package's
  exported macros and comptime functions, and of the types comptime code
  uses with their methods, with every name resolved, at the
  end of the export data's public root (`internal/pkgbits/forgo.go` reads
  it), and adds the declarations they refer to, exported or not, to the
  export data. `noder/forgo_scope.go` is the syntactic name resolution it
  and macro calls use. An expansion refers to another package's declarations
  with names like `example.com/lib.helper`, which
  `types2/forgo_qualified.go` and `go/types/forgo_qualified.go` look up.
  Each expansion has its own position bases (`forgoExpansions`), which the
  unified IR writer turns into the position of the call.
  `internal/forgo/library.go` is the `go/ast` side: `go/internal/gcimporter`
  attaches the data to the `*types.Package`, and
  `ExpandMacrosImporting` and `go/types` read it from there. Tests:
  `cmd/go/testdata/script/build_fgo_library*.txt` and
  `internal/forgo/library_test.go`.
- `fgoeval/diag.go` implements the errors macros report. `EvalMacro` returns
  them as `fgoeval.Diags`. Both expanders replace a macro call that fails with
  a bad expression, which nothing reports another error for
  (lowered to `fgoeval.BadMacro`, which fails with `fgoeval.ErrReported`), and the package
  is still type checked. `internal/types/errors.MayFollowMacro` has the codes of type errors that
  are left out then, by `noder/irgen.go` and vet's `unitchecker`.
  Errors have their ends for editors, in `internal/forgo`'s `ExpandError` for
  forgopls (`macrotypes.Range`) and `MacroError`.
- `fgoeval/parts.go` implements `Node.Parts`. It finds where holes end with
  `go/scanner`, so both sides agree on that, and `NodeHost.ParseExpr` parses
  each with the side's own parser (`syntax.ForgoParseExpr`, `go/parser`), with
  the positions mapped into the literal. The parsers know nothing about holes
  otherwise. `Names.UseHoles` keeps hygiene off the names in them. Macro calls
  are resolved before holes are parsed, so both expanders record what is in
  scope at each literal with `${` (`holes`) and resolve those in a hole with
  that: the walkers in `noder/forgo_scope.go` and
  `internal/forgo/names.go` find it.
- Typed macros (`//fgo:macro typed`): `noder/forgo_typed.go` is the
  expander's side. The expansion pass leaves their calls alone. If there are
  any, it type checks the package with `types2.Config.ForgoMacros` set,
  before anything is lowered (so types2 also checks `?`, `throw` and postfix
  `if`). `types2/forgo_typed.go` has each call expanded when the checker
  gets to it, checks the expansion in its place, and adds the package-level
  declarations from `ast.Declare`. The checker's own order and cycle
  detection are what orders the expansions. The expander then puts the
  expansions into the trees, and the package is checked again as usual.
  Of the first check, only errors in what a macro had to know the type of are
  reported; all others are found again. A call that fails becomes a bad
  expression, as for other macros.
  `types2/forgo_query.go` implements `comptime/ast`'s `Type`;
  `go/types/forgo_query.go` is generated from it. `go/types/forgo_typed.go`
  and `internal/forgo/typed.go` mirror the rest. Tools call
  `forgo.ExpandTypedMacros` with their `types.Config`, or `ExpandCopy`, as
  forgopls does. Tests:
  `go/types/forgo_typed_test.go` and
  `cmd/go/testdata/script/build_fgo_macro_typed.txt`.
- `src/cmd/compile/internal/types2/forgo.go` — folds `//fgo:comptime`
  calls in `const` initializers.
- Comptime code is evaluated by `src/internal/fgoeval`, which both the
  compiler and `go/types` use: `interp.go` (values, statements, calls),
  `expr.go`, `types.go` (types and type inference; bodies are not type
  checked yet when they run, so it works types out from declarations) and
  `fgoeval.go` (`BinaryOp`/`Convert` for Go's integer semantics, the native
  fmt/strconv/embed/json calls, `ToConstant`). It is listed in
  `cmd/dist/buildtool.go`'s bootstrap packages. It evaluates its own trees
  (`tree.go`), which `src/cmd/compile/internal/forgo/lower.go` makes from
  `syntax` trees and `src/internal/forgo/lower.go` from `go/ast` (for
  `go/types`, `go vet` and forgopls, plus the macro expansion pass; std
  can't import `cmd/`). Those two must stay in step: new syntax needs a
  case in both, and what neither supports becomes a `Bad` node, an error at
  its position if it is reached. `src/go/types/forgo.go` is the `go/types`
  copy of `types2/forgo.go`. Tests: `internal/fgoeval/testdata/comptime.txt`
  holds cases that `TestComptimeCases` runs in both packages and
  `TestComptimeRun` (`cmd/compile/internal/forgo`) compares with the same
  code at run time; also `cmd/compile/internal/forgo/interp_test.go` and
  `go/types/forgo_test.go`. Composite constants fold through field
  selection, indexing and `len` in both checkers (`go/types`' generated
  files come from `go test -run=Generate -write=all go/types`).
  `noder/forgo_mapconst.go` writes other uses of constants that are or
  contain maps as composite literals.
  `go/types` also treats `throw "..."` as a use of the file's `"errors"`
  import. `types2/forgo.go` caches folded values by initializer node
  (`forgoConstCache`), since the noder type checks a package twice when it
  has nogc roots.
- Macro expansion has two passes that must expand the same calls:
  `noder/forgo_macro.go` and `src/internal/forgo/macro.go`.
  `examples/macros` has a call in every position they cover; keep it
  building, and free of diagnostics in forgopls.
- forgopls type checks an expanded copy of each package that declares or
  imports macros (`forgo.ExpandCopy` in `src/internal/forgo/copy.go`), so that
  gopls keeps working on the source trees.
  `src/internal/forgo/macrotypes` transfers the types and objects back to
  the source nodes and errors to the call or argument.
  Analyzers run on the expanded files. `scripts/build-forgopls.sh` patches
  gopls to call these packages. It builds it with an overlay that adds the
  package `forgopls/macros` to the standard library, since gopls can't import
  internal packages. They can't be copied into gopls: typed macros need the
  `internal/forgo` that `go/types` uses. New macro
  abilities belong in `internal/forgo`'s expander, which forgopls and
  `go vet` both use.
- For the holes of string literals, `ExpandCopy` returns copies of the source
  files (`Expansion.Source`) whose literals have the expressions in
  `ast.BasicLit.Holes`. Nothing else sets that field. A hole that is
  incomplete, or has no closing brace yet (`NodeHost.OpenHole`), has what can
  be parsed, for completion. The gopls package uses
  those files, so features that walk its trees find what is in holes.
  `parsego.File.NodeEnd`, which the script adds, has the ends of identifiers
  with escapes in them. `forgopls/holes_test.go` tests this.
- Changing a signature rewrites calls in holes with `holes.go`, which the script
  adds to gopls. It escapes the new code, and type checks to find unused
  imports: gopls goes by syntax there, where a hole is text.
- forgopls type checks dependencies from source, so it can't read macros and
  comptime functions from the compiler's export data.
  `src/internal/forgo/{export,names}.go` is a `go/ast` port of
  `noder/forgo_library.go` and `forgo_scope.go` that returns the same
  `Library` values; change them together. `TestLibraries` in `macrotypes`
  compares the two, so add new syntax to its `everything` package. gopls keeps the result with its own export data, and its cache
  keys cover everything that a package with such functions depends on
  (`libraryDeps` in the script). `forgopls/library_test.go` tests this.
- What comptime code reads is an input of forgopls' cached results.
  `macrotypes.TrackInputs` has a `types.Config` record it, for the expander and
  the checker. `internal/cache/comptime.go` in the script explains how the cache
  keys cover it: each type-checked package has a list of the files that it and
  its imports read. forgopls asks the editor to watch those, and drops the
  packages in memory that used one that changed. A new kind of result in the
  file cache must use `cachedResult` or `withInputs`.
  `forgopls/inputs_test.go` tests this.
- `examples/embeddedlang` is the end-to-end test of embedded languages. The
  errors in its `testdata/*/want` files are what the compiler, vet and forgopls
  (`forgopls/embeddedlang_test.go`) all have to report. Nothing in forgo may be
  specific to the languages in it.
- After changing `go/types`, `internal/forgo` or `internal/fgoeval`,
  rebuild forgopls with `scripts/build-forgopls.sh`, and test it with
  `cd forgopls && FORGOPLS=$GOROOT/bin/forgopls forgo test ./...`.
- `src/cmd/compile/internal/syntax/{tokens,scanner,parser,nodes}.go` — the
  `?` token/operator and `//fgo:` pragma parsing.
- `src/vendor/golang.org/x/tools` (vendored into std since Go 1.28) —
  `go vet`/`go fix` walk the `go/ast` nodes for `?`, `throw`, `with`, and
  postfix `if` through patched copies of `go/ast/{inspector,edge,astutil}`,
  `go/cfg`, `refactor/satisfy`, and the `unreachable` and `httpresponse`
  passes, marked `// forgo`. `go/analysis/unitchecker` expands `//fgo:macro`
  calls with `internal/forgo` before type checking. Since Go 1.28 vet
  reads its own vetx files, not compiler export data, so unitchecker adds
  a package's macros and comptime functions and its import list after the
  facts, and `internal/exportdata` encodes composite constants and, for
  such packages, unexported objects; cmd/go gives vet every dependency's
  vetx file. `go mod vendor` would drop these patches; reapply them after
  re-vendoring.
  `cmd/vet/testdata/forgo` and `cmd/vet/testdata/comptime` cover them.

GPU functions (`//fgo:kernel`, `//fgo:vertex`, `//fgo:fragment`) live in:

- `src/cmd/compile/internal/noder/forgo_pragma.go` records the directive
  text (`pragmas.GPU`). `noder/forgo_gpu.go` (`forgoGPU`) runs after the
  first type check, in `checkFiles`' `didGPU` step before the nogc pass.
  It calls `fgogpu.Compile`, checks host uses (the `gpu.LaunchN` kernel
  argument and exact argument types, `gpu.NewPipeline` stage pairs and
  varyings, `gpu.VertexArgs`/`FragmentArgs` arguments against the
  shader's parameters (`forgoGPUShaderArgs`; attributes take a
  `gpu.Buffer[T]`), no other uses of GPU functions besides `gpu.Source`,
  `EntryPoint` and `WorkgroupSize`), appends
  `var _ = gpu.Register(fn, "<desc>")` to a file importing `fgo/gpu`,
  and has the package type checked again.
- `src/cmd/compile/internal/fgogpu/` holds the compiler side.
  `lower.go` turns types2-checked syntax into the GPU IR (`ir.go`),
  enforces the subset and buffer layouts, parses directives and
  workgroup limits, and encodes the descriptor (`describe`). A kernel's
  `gpu.Shared` variables (`declareShared`) become `Var`s with `Shared`
  set, listed in `Func.Shared`, which every backend declares in workgroup
  memory. The noder rejects `gpu.Shared` outside GPU functions. Each
  backend works from the IR alone: `spirv.go` (binary SPIR-V 1.3 with
  structured control flow and separate laid-out types for storage),
  `text.go` (MSL, GLSL, WGSL and, with the helpers in `opencl.go`,
  OpenCL C for kernels: arrays wrapped in structs, packed Vec3 struct
  fields and explicit padding, matrices as structs of columns) and `ptx.go`
  (PTX for CUDA, kernels only: every value is held as scalar registers,
  variables holding arrays or matrices live in local memory, helpers are
  `.func` with `.param` byte-array arguments). A helper
  with `gpu.Buffer`, `gpu.Texture2D` or `gpu.Sampler` parameters is
  lowered once per set of entry point resources it is called with
  (`helperKey`), its resource parameters bound to those resources, so
  the IR has no resource parameters. SPIR-V, GLSL and WGSL then use the
  global resource; MSL, OpenCL C and PTX pass each buffer (and the
  params block, or in PTX the buffer's length, for `len`), and MSL each
  texture and sampler (OpenCL C as `image2d_t` and `sampler_t`), that a
  helper uses as an extra parameter. PTX takes CUDA texture objects
  instead, which bind a sampler's state to the texture: one per texture
  and sampler pair that `SampleLevel`/`SampleGrad` reads, plus a
  point-filtered one per texture for `Load`/`TextureSize`
  (`ptxTextures`; the `ptxtex` descriptor field tells the CUDA device
  which to create), passed to helpers like buffers. Every device runs
  kernels that take textures (`textures` in the descriptor,
  `Device.textures`): Metal, Vulkan, WebGPU, CUDA and the CPU, Vulkan
  and WebGPU sharing the texture upload and sampler code of their
  drawing. `uniform.go` checks
  that every `gpu.Barrier` a kernel reaches, and every `gpu.Sample` or
  derivative a fragment shader reaches, directly or through helpers, is in uniform
  control flow, following WGSL's uniformity rules over the IR (positions come from `compiler.pos`). Tests are in
  `fgogpu/gpu_test.go` and `fgogpu/opencl_test.go`: the
  compile-error cases, plus a program that runs kernels on the CPU and
  Metal, Vulkan and WebGPU devices and checks the output with `spirv-val`,
  `glslangValidator`, `naga`, the Metal compiler, `clang -x cl` and
  `ptxas` when they're installed, and OpenCL struct layouts checked with
  clang. CI gets `ptxas` from the `nvidia-cuda-nvcc-cu12` wheel.
- `src/fgo/gpu/` is the host package: types and intrinsics with host
  implementations, `Register`/`Source`, the descriptor parser,
  `LaunchN`, the CPU device, the Metal device
  (`metal_darwin_arm64.go`), the Vulkan device (`vulkan.go`) and the
  CUDA device (`cuda.go`). `render.go` holds `Target` (with its
  optional `Depth` buffer), `Depth`/`Compare`,
  `NewTexture2D`, `VertexArgs`/`FragmentArgs` and `Pipeline.Draw`;
  `textures.go` the other texture types, `ComparisonSampler` and their
  reads (lowered as `Tex.*` intrinsics, see `fgogpu.texReads`); and
  `metal_render_darwin_arm64.go`, `vulkan_render.go` and
  `webgpu_render_js.go` draw on Metal, Vulkan and WebGPU. Each uploads
  the `Target`, renders into it with a load/store render pass, and
  copies it back. Clip space is Metal's on every device: the SPIR-V
  backend negates the vertex position's y (`spv.flipY`) rather than the
  Vulkan device flipping its viewport. A shader's descriptor
  carries an `args` record per parameter with its Metal slot
  (`fgogpu.shaderArgs`, `mslSlots`) and a `bind` record with its SPIR-V
  and WGSL binding (`fgogpu.shaderBindings`), which Vulkan and WebGPU
  use; vertex attribute `i` is read from
  Metal vertex buffer 30-`i`. The Metal device calls objc_msgSend through
  `runtime/sys_darwin.go`'s `fgo_gpu_syscalln`, the way
  `crypto/x509/internal/macos` does. The
  Vulkan device builds every Vulkan struct itself, at 64-bit offsets, in
  pinned Go memory (`cmem`), and calls the loader through `vkLoad` and
  `vkCall`, which wrap `cLibrary`, `cSymbol` and `cCall`: cgo and dlopen
  on Linux (`ccall_linux.go`, so `fgo/gpu` is in cmd/dist's
  `cgoPackages`), `syscall.SyscallN` on Windows (`ccall_windows.go`).
  Every kernel binding is a storage buffer in descriptor set 0. It
  draws with a render pass (Vulkan 1.1 has no dynamic rendering) and a
  graphics pipeline whose descriptor sets 0 and 1 hold the vertex and
  fragment shaders' resources; uniform blocks are read-only storage
  buffers. The CUDA device (`cuda.go`) loads the
  CUDA driver the same way, loads each kernel's PTX with
  `cuModuleLoadDataEx` in its primary context (cached per program), and
  launches it with one device pointer per buffer in binding order, then
  the parameter block by value. It also runs kernels only. Without a
  GPU, Vulkan tests run on Mesa's lavapipe: `mesa-vulkan-drivers` on
  Linux, and on Windows lavapipe from mesa-dist-win with LunarG's
  `vulkan-1.dll` copied into System32 and `lvp_icd.x86_64.json`
  registered under `HKLM\SOFTWARE\Khronos\Vulkan\Drivers` (an elevated
  loader ignores `VK_DRIVER_FILES`), as the CI jobs do. The WebGPU device (`webgpu_js.go`, js/wasm only)
  calls `navigator.gpu` through `syscall/js`, with an explicit bind group
  layout (buffers, then the read-only `params` block, in group 0), and
  blocks on promises with `awaitJS`, so it must not run inside a
  `js.FuncOf` callback. `fgogpu/webgpu_test.go` builds the run program
  for js/wasm and runs it in headless Chrome (`FORGO_CHROME`,
  `FORGO_GPU_REQUIRE_WEBGPU`), skipping without Chrome or an adapter.

Reference counted (`//fgo:nogc`) code lives in:

- `src/cmd/compile/internal/noder/forgo_nogc.go` — after a first type
  check, finds the roots (`//fgo:nogc` and `//fgo:comptime` functions,
  methods of `//fgo:nogc` types) and every same-package function they call directly (types2
  `Uses`/`Selections`; generic functions and calls in `go`/`defer` are
  left out), deep-copies each callee's syntax as `_fgonogc_<name>`
  (`ir.FgoNogcPrefix`) with its calls pointed at the copies, and has the
  package type checked again (the `didNogc` recheck in `irgen.go`, like
  the SIMD midway one). Copies and roots get `ir.FgoNogc`; closures
  inherit it in `reader.funcLit`; roots are `Noinline`. `ir.Func.FgoNogc`
  is "this is nogc code", `FgoNogcABI` "this is a copy, called only by nogc
  code" (owned results, maybe owned parameters). `//fgo:nogc strict` roots,
  and everything they reach, also get `ir.FgoNogcStrict` (`PragmaFlag` is
  a `uint32`; `ir.Name` stores type pragmas in 16 bits).
- `src/fgo/nogc/` — `Count`, `HandedOff`, `Live`, `Reuses` diagnostics.
- `src/cmd/compile/internal/fgorc/` — checks nogc code for the remaining
  error (writing elements of a pointer-slice field) and records which
  fields nogc code reassigns.
- `src/cmd/compile/internal/ssacompile/forgo_rc.go` — the SSA pass (before call
  expansion; Go 1.28 moved the passes from `ssa` to `ssacompile`, and
  `ssa/forgo_rc.go` keeps what the pass shares with ssagen) that inserts increments, releases and reuse; runs only in
  nogc code (`fgoRCNeeded`). It never counts slice arrays of
  pointer-free structs (`fgoSliceArray`: slice data pointers, growslice
  results, phis of them), which nogc code never allocates. A loop phi
  walking down from a parameter through pointers into slice arrays read
  from fields (`t = &t.Kids[j]`) is borrowed, not owned (`borrowDescents`,
  #211): those arrays are GC memory the phi keeps alive. The walk may
  also start at an address inside a parameter or inside a call result
  defined before the loop (`&p.A` once `count` is inlined, #219); the phi
  then borrows that object, which is kept alive over the walk. In strict code, `escapeAt` (every hand-off
  the pass inserts) and `lowerStores` (stores whose hand-off is decided at
  run time) report errors through `refuseAt`, for objects `fromNogc` says
  nogc code allocated or was given. `cmd/compile/internal/test`'s
  `TestForgoNogcStrict` covers the messages, and `TestForgoNogcRun` runs
  the programs in `testdata/fgonogc` (counts, leaks, tags, stress).
- Fields tagged `fgo:"nogc"`: `runtime/forgo_rc_tag.go` (shared state
  `fgoShared`/`fgoSharedBit`, `fgoShare`, `fgoTagStore` for GC code,
  `fgoRCStoreTag`/`fgoRCStoreTagGC` for nogc code, `fgoTagLoad`, and the
  `_KindSpecialFgoTag` heap special whose `fgoTagDead` the sweeper calls,
  queueing releases for `fgoTagDrain`); `fgoRCDescOf` counts the struct
  pointers nested in struct and array fields, tagged or not
  (`fgoNestFill`).
  `noder/forgo_pin.go` rejects copies of pinned structs and misplaced
  tags; `escape/forgo_rc.go` keeps pinned values and slices on the heap;
  `ssagen/forgo_rc.go` (`fgoTagStore`, `fgoTagRead`, `fgoCompared`) adds
  the barriers in GC code; the SSA pass finds tagged fields by address
  (`fgoTaggedAddr`, `types.FgoTaggedAt`) and routes their stores to
  `fgoRCStoreTag`. `types.FgoTagged`/`FgoPinned` are the predicates. The
  vendored copylocks pass (and forgopls, via `build-forgopls.sh`) reports
  copies too.
- `src/cmd/compile/internal/types/forgo_rc.go` — type predicates shared by
  the above (`FgoIsRCPtr`: any pointer to a non-compiler struct);
  `escape/forgo_rc.go` and `ssagen/forgo_rc.go` — keep nogc allocations
  with owned fields off the stack and route `ONEW` (only) to the runtime
  allocator in nogc code.
- `src/runtime/forgo_rc.go` — the allocator (per-M caches outside the GC
  heap, header in front of each object), inc/dec/release/reuse, hand-off
  to the GC.

- Types nogc code would hand off anyway: `fgorc.Check` records, in
  `types.FgoGCTypes` (`types.FgoAllocGC`), each struct type with a
  recursive struct pointer field (`FgoRecursiveField`; not a `[]*T`,
  whose stores hand off only on a cycle) that nogc code assigns, the type
  it points to, and everything those point to, minus pinned types and
  types a `with` statement frees (its `_fgoWithBegin` call). ssagen's
  `fgoNewObject` leaves their allocations to `runtime.newobject`
  except in strict code. Their pointers are outside the arena, so the
  inline count checks (`inlineCounts`, which tests the arena range
  before the chunk flag) skip them, and `inlineStores` turns
  `fgoRCStore`/`fgoRCStoreGC` calls whose object and value are both
  outside the arena into plain stores (with a write barrier);
  `runtime.fgoOutside` is the same check in the runtime.
  `testdata/fgonogc/inplace.fgo` tests this.
- Owned-parameter inference is `fgoParamTag` in `escape/forgo_rc.go`, for
  copies only; it replaces the parameter's escape tag with
  `types.FgoOwnedTag`. Borrow inference (`fgoBorrowable`, #192) keeps a
  parameter that would be owned only for memory reuse borrowed when every
  use only reads through it and a recursive call keeps the field it is
  passed. Either tag is safe (the callee counts what it keeps); the tag
  only moves counting. `-gcflags=-d=fgoborrow` prints each decision,
  `-d=fgonoborrow` turns inference off, and `GODEBUG=fgorcpoison=1`
  (`runtime/forgo_rc_poison.go`) poisons freed objects instead of reusing
  them. `TestForgoNogcBorrowVerify` and `FuzzForgoNogcBorrow` run programs
  both ways under poison. Panic unwinding uses `FUNCDATA_FgoShadow` (emitted
  from `ssagen/forgo_rc.go`, declared in `gc/forgo_rc.go`, read by
  `runtime/forgo_rc.go`).
- Calls: results of copies and of the runtime's allocators are owned;
  results of anything else get an increment. Before a call to code that
  isn't nogc, `fgoRCPass.handsOff` decides from the callee's escape tags
  (recorded by `ssagen.fgoNoteKeeps`) whether to hand the argument's
  object off: heap, callee or result leaks, or a mutator leak into a type
  with pointers.
- Stores: `lowerStores` turns each store into a struct-pointer field into
  `runtime.fgoRCStore` (or `fgoRCStoreGC` for a field that can lead back
  to the type), except the stores filling in a new object, which stay
  plain (no write barrier: `Func.FgoNoWB`) and get an inline check
  (`vetIf`, applied after `materialize`) that every stored pointer is a
  nogc object, calling `runtime.fgoRCVet` otherwise. `inlineCounts`
  replaces the pass's `fgoRCInc`/`fgoRCDec` calls with inline code for
  counted objects. Both read `runtime.fgoArena` (`lo`, `size`, `chunks`)
  at fixed offsets.
- Struct values (SSA-able structs holding struct pointers, also in
  nested struct fields; `fgoStructRefs`) count those pointers, like the
  fields of an object (#179). `splitStructs` makes each pointer a
  `StructSelect` of the call result or parameter, made once where the
  value is, turns every other whole use into a `StructMake` of those, and
  splits stores of struct values into field stores. Results of copies own
  their pointers (all are read, to be released); struct parameters are
  borrowed. `structUses` follows a pointer through `StructMake`s to where
  the value goes: a copy's result consumes it, a copy's call borrows it,
  anything else hands it off. Nested fields are found by offset
  (`types.FgoRCPtrPath`, `fgoRCLeaf`); they are immutable when recursive
  or when no field on the way is ever assigned (`fgorc` marks the outer
  field when nogc code assigns into a nested one).
- Anything the pass can't follow (a pointer into an object stored,
  returned, merged or passed on; whole-struct copies of structs in
  memory or arrays holding struct pointers; unknown uses) hands the
  object off (`handOff` in `use`) instead of failing to compile.
- Runtime states: a pointer in the arena points to a counted object unless
  its 64 KiB chunk is flagged in `fgoArena.chunks` (holds handed-off
  objects), where `fgoArena.state` marks handed-off objects' starts and
  `fgoStateSlow` tells their interiors apart (`fgoQuick` is the inlinable
  part). `fgoRCHandoff` sets `fgoHeld` and walks everything the object
  reaches, copying owned strings and slices onto the GC heap and handing
  the old buffers to the GC too (views may still point into them).
  Counts of handed-off objects change atomically. The GC scans handed-off
  objects with counted references as roots (`fgoMarkCounted`) and traces
  the others from `fgoEscMark` (called for every non-heap pointer it
  finds, with interior pointers resolved by `fgoHandedObj`), queuing them
  per M (`fgoEscReach`); `fgoEscSweeper` frees the unreached ones with no
  counted references. Weak pointers to nogc objects hand them off and use
  `fgoWeakHandle`/`fgoMakeStrong`. `GODEBUG=fgoesc=1` traces sweeps, `=2`
  hand-offs and frees, `=3` stops at the first hand-off with a traceback.
- String and scalar slice fields ("buffer fields", `types.FgoBufType`):
  `ir.FgoBufField` (`ir/forgo_rc.go`) recognizes them. The set/put
  runtime calls take the object as their last argument and copy onto the
  GC heap when it isn't a counted object.
- Slices of struct pointers (`types.FgoPtrSliceType`,
  `ir.FgoPtrSliceField`): `walk/forgo_rc.go` rewrites each stored value
  into `fgoPtrsMake/Append1/AppendN` calls (declared in
  `typecheck/_builtin/runtime.go`; regenerate `builtin.go` with
  `forgo run mkbuiltin.go`), which flag a buffer holding a pointer no
  counted object can count (`fgoPtrsTaint`), and ssagen's store hook
  hands the result to `runtime.fgoPtrsPut`. `takeElems` replaces an
  element passed to an owned parameter with `runtime.fgoPtrsTake`.
- Mixed types (`types.FgoMixed`: fields holding GC values; struct
  pointers nested in struct and array fields are counted, not GC values)
  allocate with
  `runtime.fgoRCNewMixed`: two link words before the header put each live
  one on `fgoMixed`, which the GC scans as a root (`fixedRootFgoMixed` in
  `mgcmark.go`). Its links are `uintptr`s, so the GC's scan of globals
  doesn't reach them, and `fgoMarkMixed` skips handed-off ones, which the
  GC scans only when it reaches them (otherwise they leak, #170).
- `planKeep` drops the increments of loads of an object's struct pointer
  fields that reach its release with no memory write in between, and the
  release becomes `runtime.fgoRCDecKeep`/`fgoRCDropReuseKeep` with a word
  mask. `fullInits` finds allocations whose fields are all stored right
  after and calls `fgoRCNewInit`/`fgoRCNewAtInit`, which don't clear.
- After compiler changes, build with `-a` (or `forgo clean -cache` both
  before and after installing the compiler): the build cache has served
  objects built by the previous compiler.

Their hooks into upstream files are single lines in `gc/main.go`,
`gc/obj.go`, `escape/utils.go`, `escape/escape.go`, `escape/expr.go`,
`escape/assign.go`, `ssagen/ssa.go` (including one that turns off the
in-place `x = append(x, ...)` path for buffer fields, which would bypass
the copying store), `walk/walk.go`, `typecheck/_builtin/runtime.go`,
`ssa/compile.go`, `ssa/writebarrier.go`, `ssa/func.go` (`fgoNoWB`),
`noder/irgen.go` (the recheck), `noder/reader.go` (closures),
`noder/noder.go` and `noder/lex.go` (the pragma), `ir/node.go` (the
`FgoNogc` flag), `runtime/runtime2.go` (`m` fields), `runtime/panic.go`
(recovery and Goexit), `runtime/mheap.go` (weak handles),
`runtime/mgcmark*.go`, `internal/abi/symtab.go` and `runtime/funcdata.h`
(the funcdata index), and `go/build/deps_test.go`.

Hot reload (`forgo run --watch`) lives in four places:

- `src/cmd/link/internal/ld/forgo_hot.go` — pins symbols that did not
  change to the address they already have in the running program, so only
  changed code is laid out; writes the symbol record and the reload
  manifest.
- `src/runtime/forgo_hot.go` — registers a reloaded module with the
  runtime and patches function entry points with the world stopped.
- `src/runtime/fgohot/` — the in-process agent the watcher talks to. The
  Windows build additionally resolves the hot-linked image's own PE
  import table (`pe_windows.go`) since the agent maps the image itself
  rather than handing it to the OS loader, which is the only thing that
  would otherwise do that.
- `src/cmd/go/internal/run/forgo_watch.go` — the `--watch` driver. Reads
  ELF program headers on Linux, PE section headers on Windows
  (`loadSegments`/`loadSegmentsPE`), and forces `-buildmode=exe` on
  Windows so the toolchain's PIE-by-default doesn't randomize the load
  address the linker relied on when it pinned symbols.

The hooks these need in upstream files are all single lines, marked by a
call to a `fgohot*` function (`main.go`, `data.go`, `lib.go`, `symtab.go`,
`typelink.go`, `fips140.go`, `pe.go`).

Several Go runtimes in one process (c-shared plugins loaded by one host):

- `src/runtime/forgo_multiruntime_unix.go` — forwards the preemption and
  profiling signals another runtime sent to its own threads, hooked into
  `sigtrampgo` in `signal_unix.go` with one line.
- `src/runtime/forgo_unload*.go` and `src/runtime/cgo/gcc_forgo_unload_unix.c`
  (plus `x_cgo_forgo_lib_init`/`forgo_unload` in `gcc_libinit_windows.c`) —
  unloading a c-shared library: the library destructor stops the world,
  ends every runtime thread, restores signal/exception handlers (on Unix
  installed through a forwarding stub mapped outside the library, hooked
  into `setsig` with one line, so a handler chained on top keeps working
  after the unload), and unmaps
  the memory recorded by the `forgoMemAdd` hooks in `mem_*.go`. Hooks into
  the scheduler call `forgoCheckExit` where Ms park. The linker drops
  `-z nodelete` for c-shared on linux (`forgoCSharedUnloadable`).
  `sigtrampgo` in `signal_unix.go` with one line. It also keeps
  `os/signal.Reset` from removing a handler another runtime installed on top
  (hooks in `sigenable`, `sigdisable`, and `sigignore`), and tells `syscall`
  whether it is in a library. A one-line hook at the top of `sigtrampgo`
  (`forgoSigNotifyFwd`) hands `os/signal.Notify` signals down to another
  forgo runtime's handler, marked in `si_errno`
  (`forgo_multiruntime_mark.go`).
- `src/runtime/cgo/gcc_forgo_multiruntime.c` — tells another forgo runtime's
  signal handler from a C one with `dladdr`/`dlopen`/`dlsym` (weak outside
  macOS) and exports `_forgo_cgo_sighandler` for that check.
- Since Go 1.28, upstream `stopTheWorldWithSema` re-takes the Ps of
  goroutines that entered a system call on every round of its wait, which
  fixes the unload hang `forgo_stw.go` used to patch;
  `forgo_stw_cgo_test.go` keeps the regression test.
- The C hooks above are built only with the C implementation of
  runtime/cgo (`GOEXPERIMENT=noruntimecgopurego`). With the pure Go one, the
  default since Go 1.28, `src/runtime/cgo/forgo_purego_*.go` and `.s` are
  the same hooks in Go and assembly: the stub's code and table are byte for
  byte the C ones, so runtimes built either way find each other. There is
  no C destructor, so `x_cgo_forgo_lib_init` registers the unload with
  `__cxa_atexit` for the library's `__dso_handle` (Unix) or with the DLL's
  own `atexit` (Windows). `runtime.libInit` calls `_cgo_forgo_lib_hooks`
  first to fill in the hooks, so executables link neither them nor
  `dlopen` and the other C functions they use.
- `src/runtime/forgo_multiruntime_windows.go` — a per-process registry of
  runtimes (named file mapping keyed by PID) through which the console
  control handler delivers events to every runtime; hooked into `ctrlHandler`
  and its registration in `os_windows.go`.
- `src/syscall/forgo_rlimit.go` — a library leaves the open-file limit to
  the host; one condition in `rlimit.go`'s `init`.
- `src/cmd/cgo/internal/testcshared/forgo_multiruntime_test.go` and
  `testdata/multiruntime/` — the C host and plugin libraries that exercise
  it. When writing c-shared plugin code, follow the author rules in
  README.md's "Several Go runtimes in one process": only C data crosses a
  library boundary, and per-instance state lives behind a handle, not in
  package globals.
- `pluginval/` — the same cases in a real plugin host: Go VST3 plugins
  validated with pluginval by `pluginval/run.sh`, which CI runs. The VST3
  ABI is implemented in Go (`pluginval/internal/vst3`), with no SDK, no
  C/C++ sources, and no `#include`. See `pluginval/README.md`.

These are all either new files (untouched by upstream merges) or single-line
hooks into existing files. Follow that same pattern if you're adding a new
forgo feature: put the logic in a new file, and touch existing upstream
files with only a single-line hook, so daily upstream merges stay
conflict-free.

See [README.md](README.md) for full design rationale, limitations, and
runnable examples under `examples/`.
