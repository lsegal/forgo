---
title: Examples
nav: All examples
description: Runnable programs in the repository's `examples/` directory, each showing one forgo feature end to end.
---
Every directory under [`examples/`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples) is a small module you can build and run with an installed forgo toolchain. From a checkout of the repository:

```sh
forgo run ./examples/tryop
```

Each one is linked from the docs page that explains its feature; this page lists them all.

## Language

| Example | What it shows | Docs |
| --- | --- | --- |
| [`tryop`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/tryop) | `?` propagation, chaining and loop headers (`loops.fgo`), postfix `if` (`postfixif.fgo`) and struct literal arguments (`structargs.fgo`). | [`?`](../language/try.html), [postfix `if`](../language/postfix-if.html), [struct literal arguments](../language/struct-args.html) |
| [`with`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/with) | The `with` statement: closing a resource however a block is left, references that would outlive it, and freeing nogc objects. | [`with`](../language/with.html) |
| [`enum`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/enum) | Closed sum types whose variants carry their own fields, taken apart with an exhaustive type switch. | [`enum`](../language/enum.html) |

## Comptime and macros

| Example | What it shows | Docs |
| --- | --- | --- |
| [`factorial`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/factorial) | Compile-time math evaluated by a `//fgo:comptime` function. | [comptime functions](../comptime/functions.html) |
| [`mini`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/mini) | A minimal comptime function folded into a constant. | [comptime functions](../comptime/functions.html) |
| [`macros`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/macros) | Macro calls in every place a function body has room for one. | [macros](../comptime/macros.html) |
| [`macronodes`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/macronodes) | Macros that build syntax with `comptime/ast`: a struct type and a row parser made from a column list. | [macros](../comptime/macros.html) |
| [`macroparts`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/macroparts) | A macro over a string literal with `${expr}` holes, turning them into numbered query parameters. | [macros](../comptime/macros.html) |
| [`macrocomptime`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/macrocomptime) | Macros that call a comptime function while they expand. | [macros](../comptime/macros.html) |
| [`macrotyped`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/macrotyped) | Typed macros that expand differently depending on the types of their arguments. | [macros](../comptime/macros.html) |
| [`embeddedlang`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/embeddedlang) | Two small languages, SQL and URL patterns, checked at compile time by ordinary libraries. | [embedded languages](../comptime/embedded-languages.html) |

## Standard library

| Example | What it shows | Docs |
| --- | --- | --- |
| [`embedfile`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/embedfile) | Reading a file and inspecting the filesystem at compile time with `comptime/embed`. | [`comptime/embed`](../packages/embed.html) |
| [`embedfs`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/embedfs) | Embedding whole directory trees into an `FS` value at compile time. | [`comptime/embed`](../packages/embed.html) |
| [`schemajson`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/schemajson) | Decoding a JSON file into typed values at compile time with `comptime/json`. | [`comptime/json`](../packages/json.html) |

## Runtime and performance

| Example | What it shows | Docs |
| --- | --- | --- |
| [`gpu`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/gpu) | GPU kernels and shaders written as forgo functions and launched from host code. | [GPU shaders & compute](../runtime/gpu.html) |
| [`nogc`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/nogc) | Reference counted (nogc) memory: structs freed the moment their last reference dies. | [`//fgo:nogc`](../runtime/nogc.html) |
| [`nogcstrict`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/nogcstrict) | `//fgo:nogc strict`: nogc code that may not fall back on the garbage collector. | [`//fgo:nogc`](../runtime/nogc.html) |
| [`nogcstruct`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/nogcstruct) | `//fgo:nogc` on a type, and fields tagged `fgo:"nogc"`. | [`//fgo:nogc`](../runtime/nogc.html) |
| [`rbtree`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/rbtree) | The Perceus red-black tree benchmark, updated in place with no garbage collector involvement. | [`//fgo:nogc`](../runtime/nogc.html) |
| [`nogcbench`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/nogcbench) | Seven allocation-heavy workloads, run nogc and garbage collected. | [nogc vs GC benchmarks](nogc-benchmarks.html) |
| [`mandelbrot`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/mandelbrot) | Matching scalar and SIMD Mandelbrot kernels. | [SIMD Mandelbrot](simd-mandelbrot.html) |
| [`hotreload`](https://github.com/lsegal/forgo/tree/release-branch.go1.27/examples/hotreload) | `forgo run --watch`: edit a function and watch the running program pick it up. | [hot reload](../runtime/hot-reload.html) |
