// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"go/constant"
	"go/scanner"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// This file implements the method Parts of comptime/ast's Node, which takes
// a string literal with ${expr} holes apart. Only that method gives ${ a
// meaning. To everything else such a literal is an ordinary one.

// An Origin tells where a literal that is a part of another comes from: the
// text between the holes of that one, or a literal in a hole.
type Origin struct {
	lit *Syntax // the literal it is a part of

	// starts has where each byte of its value, and the end of it, is in the
	// value of lit, and ends where the bytes before that end. They are nil if
	// all that is known is the position of lit.
	starts, ends []int
}

// located returns string literal n with its Origin set, if it is in a hole of
// another literal.
func (e *Expansion) located(n *Syntax) *Syntax {
	if o := e.Names.nested[n.Pos]; o != nil && !n.Made {
		c := *n
		c.Origin = o
		return &c
	}
	return n
}

// nest records that there is a string literal at offset of val, the value of
// n, in a hole. It can be an argument of another macro call, and the tree
// that the call is in has nothing but the literal's position to recognize it
// by. pos returns where a byte of val is.
func (e *Expansion) nest(n *Syntax, val string, offset int, pos func(offset int) any) {
	// The text that the parser returns may lack carriage returns.
	text, err := strconv.QuotedPrefix(val[offset:])
	if err != nil {
		return // the parser reports it
	}
	o := &Origin{lit: n}
	at := pos(offset)
	if at != n.Pos { // or else a macro made n, and everything in it is there
		o.starts, o.ends = literalOffsets(text)
		for i := range o.starts {
			o.starts[i] += offset
			o.ends[i] += offset
		}
	}
	if e.Names.nested == nil {
		e.Names.nested = map[any]*Origin{}
	}
	e.Names.nested[at] = o
}

// nodeParts calls the method Parts of n.
func nodeParts(e *Expansion, h NodeHost, n *Syntax) Value {
	if e == nil {
		Fail("forgo: Parts can only be called while a macro expands")
	}
	for n.Kind == KindParen {
		n = n.Kids[0]
	}
	v := n.LiteralValue()
	if v == nil || v.Kind() != constant.String {
		failAt(n, "argument must be a string literal")
	}
	val := constant.StringVal(v)
	n = e.located(n)
	at := valuePositions(h, n)
	pos := func(offset int) any { return at(offset, false) }
	source := n
	for source.Made && source.Origin != nil {
		source = source.Origin.lit
	}

	var parts []Value
	failed := false
	var text []byte
	var offsets []int
	endText := func(end int) {
		offsets = append(offsets, end)
		ends := []int{offsets[0]}
		for _, offset := range offsets[:len(offsets)-1] {
			ends = append(ends, offset+1)
		}
		parts = append(parts, NodeVal{&Syntax{
			Kind:   KindLiteral,
			Text:   strconv.Quote(string(text)),
			Lit:    token.STRING,
			Made:   true,
			Origin: &Origin{n, offsets, ends},
			Pos:    pos(offsets[0]),
		}})
		text, offsets = nil, nil
	}
	for i := 0; i < len(val); {
		// Dollar signs right before a brace come in pairs that each stand
		// for one. Another one starts a hole.
		dollars := 0
		for i+dollars < len(val) && val[i+dollars] == '$' {
			dollars++
		}
		if dollars == 0 || i+dollars == len(val) || val[i+dollars] != '{' {
			for range max(dollars, 1) {
				text = append(text, val[i])
				offsets = append(offsets, i)
				i++
			}
			continue
		}
		for range dollars / 2 {
			text = append(text, '$')
			offsets = append(offsets, i)
			i += 2
		}
		if dollars%2 == 0 {
			text = append(text, '{')
			offsets = append(offsets, i)
			i++
			continue
		}
		endText(i)
		start := i + len("${")
		size, lits, errOffset, msg := holeSize(val[start:])
		if msg != "" {
			e.report(Diag{Pos: pos(start + errOffset), Msg: "syntax error: " + msg})
			failed = true
			line, _, _ := strings.Cut(val[start:], "\n")
			h.OpenHole(source, line, func(offset int) any { return pos(start + offset) })
			break // what follows may be in the hole or not
		}
		for _, offset := range lits {
			e.nest(n, val, start+offset, pos)
		}
		hole, err := h.ParseExpr(source, val[start:start+size], func(offset int) any { return pos(start + offset) })
		if err != nil {
			e.report(*err)
			failed = true
		}
		parts = append(parts, NodeVal{hole})
		i = start + size + len("}")
	}
	if failed {
		Fail("forgo: syntax error in a hole") // not reported: the others are
	}
	endText(len(val))
	return ArrayVal{Elems: parts}
}

// holeSize returns the size of the expression that src starts with and a
// closing brace follows, and where the string literals in it start, or else
// what is wrong, and where. An offset of -len("${") is the start of the hole.
func holeSize(src string) (size int, lits []int, errOffset int, msg string) {
	fset := token.NewFileSet()
	file := fset.AddFile("", -1, len(src))
	var s scanner.Scanner
	s.Init(file, []byte(src), func(pos token.Position, m string) {
		// The parser reports the others.
		if msg == "" && strings.HasSuffix(m, "not terminated") {
			errOffset, msg = pos.Offset, m
		}
	}, 0)
	for depth := 0; ; {
		pos, tok, _ := s.Scan()
		switch tok {
		case token.STRING:
			lits = append(lits, file.Offset(pos))
		case token.LBRACE:
			depth++
		case token.RBRACE:
			if depth == 0 {
				return file.Offset(pos), lits, 0, ""
			}
			depth--
		case token.EOF:
			if msg == "" {
				errOffset, msg = -len("${"), "${ without a closing }"
			}
			return 0, nil, errOffset, msg
		}
	}
}

// valuePositions returns a function that returns where a byte of the value
// of n, a string literal, is, or if isEnd is set, where the bytes before it
// end. It can be called for many of them.
func valuePositions(h NodeHost, n *Syntax) func(offset int, isEnd bool) any {
	if o := n.Origin; o != nil && o.starts == nil {
		return func(int, bool) any { return o.lit.Pos }
	} else if o != nil {
		at := valuePositions(h, o.lit)
		return func(offset int, isEnd bool) any {
			if isEnd {
				return at(o.ends[offset], true)
			}
			return at(o.starts[offset], false)
		}
	}
	if n.Made {
		return func(int, bool) any { return n.Pos }
	}
	starts, ends := literalOffsets(n.Text)
	lines := []int{0} // where each line of n.Text starts
	for i := range n.Text {
		if n.Text[i] == '\n' {
			lines = append(lines, i+1)
		}
	}
	return func(offset int, isEnd bool) any {
		i := starts[offset]
		if isEnd {
			i = ends[offset]
		}
		line, _ := slices.BinarySearch(lines, i+1)
		line--
		return h.Move(n.Pos, line, i-lines[line])
	}
}

// literalOffsets returns where each byte of the value of a string literal, and
// the end of it, is in its text, and where the bytes before that end. The
// bytes that an escape sequence stands for are all at its start, and all but
// the first are at its end.
func literalOffsets(text string) (starts, ends []int) {
	ends = append(ends, 1)
	if text[0] == '`' {
		for i := 1; i < len(text)-1; i++ {
			if text[i] != '\r' { // not part of the value
				ends = append(ends, i+1)
			}
		}
		return slices.Clone(ends), ends
	}
	for i := 1; i < len(text)-1; {
		r, multibyte, tail, err := strconv.UnquoteChar(text[i:len(text)-1], '"')
		if err != nil {
			break // not a valid literal, which has no value
		}
		size := 1
		if multibyte {
			size = utf8.RuneLen(r)
		}
		end := len(text) - 1 - len(tail)
		for range size {
			starts = append(starts, i)
			ends = append(ends, end)
		}
		i = end
	}
	return append(starts, len(text)-1), ends
}

// HasHoles reports whether a string literal can have holes, given its source
// text.
func HasHoles(text string) bool {
	val, err := strconv.Unquote(text)
	return err == nil && strings.Contains(val, "${")
}

// UseHoles records the identifiers that are in the holes of a string
// literal, if it has any, given its source text.
func (ns *Names) UseHoles(text string) {
	if !HasHoles(text) {
		return
	}
	val, _ := strconv.Unquote(text)
	// A literal can be in a hole of another, so look at all there is.
	for _, word := range strings.FieldsFunc(val, func(r rune) bool { return !token.IsIdentifier("_" + string(r)) }) {
		ns.Use(word)
	}
}
