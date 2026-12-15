---
title: What forgo is
nav: Overview
description: A fork of Go with compile-time execution, AST macros, `?` error propagation and more, built and used like Go.
---
forgo is a fork of Go (currently synced to the 1.27 release branch) that adds Nim-style compile-time execution and AST macros, plus Rust-style [`?` error propagation](../language/try.html), [`throw`](../language/throw.html) for failing a function out with a new error, a Ruby/Perl-style [postfix `if`](../language/postfix-if.html) for one-line guard clauses, and [struct literal arguments](../language/struct-args.html) whose type comes from the parameter (`f({A: 1})`). The rest of these docs cover each addition with its rules and current limits; the [Go specification](../reference/spec.html) still describes everything forgo leaves unchanged.

## A first look

Functions marked [`//fgo:comptime`](../comptime/functions.html) run inside the compiler, and their results are real constants:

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

See [examples/factorial](https://github.com/lsegal/forgo/blob/release-branch.go1.27/examples/factorial/main.fgo) for a runnable version, including proof that `factFive` is a real constant (it sizes an array).

To try it, [install a release](install.html), put forgo code in [`.fgo` files](fgo-files.html), and set up an [editor](editors.html).

## Coding agents

Using a coding agent on a forgo codebase? Point it at [AGENTS.md](https://github.com/lsegal/forgo/blob/release-branch.go1.27/AGENTS.md). It tells the agent when to reach for `?`, `throw`, postfix `if`, `//fgo:comptime`, and `//fgo:macro` instead of plain-Go idioms, including the rule that a forgo codebase should never hand-write `return ..., err` just to propagate or introduce an error — that's what `?` and `throw` are for.
