---
title: Reporting errors in macro arguments
nav: Reporting errors
description: Report compile errors from a macro at an argument, or at an exact range inside a string literal.
---

With `comptime/ast`, a [macro](macros.html), or a comptime function it passes
a node to, can report errors exactly where they are, even inside a string
literal:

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
