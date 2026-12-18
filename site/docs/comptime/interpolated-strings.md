---
title: Strings with expressions in them
nav: Strings with `${expr}`
description: Split a string literal at its ${expr} holes so a macro can take text with Go expressions in it.
---

`n.Parts()` splits a string literal at its `${expr}` holes, so that a
[macro](macros.html) can take text with Go expressions in it:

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
  on a piece of text report errors where it is in the whole literal (see
  [reporting errors](macro-errors.html)).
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

A [typed macro](typed-macros.html) can ask for the type of a hole:
`text.Parts()[1].Type()`. [Embedded languages](embedded-languages.html) shows a
library built on holes.

Runnable: [examples/macroparts](https://github.com/lsegal/forgo/blob/release-branch.go1.28/examples/macroparts/main.fgo).
