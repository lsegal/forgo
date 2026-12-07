// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"go/constant"
	"go/scanner"
	"go/token"
	"strconv"
	"strings"
	"unicode/utf8"
)

// This file implements the method Parts of comptime/ast's Node, which takes
// a string literal with ${expr} holes apart. Only that method gives ${ a
// meaning. To everything else such a literal is an ordinary one.

// An Origin tells where the text between the holes of a literal comes from.
type Origin struct {
	lit     *Syntax // the literal it is a part of
	offsets []int   // of each of its bytes, and of its end, in the value of lit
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
		h.FailAt(n, "argument must be a string literal")
	}
	val := constant.StringVal(v)
	pos := valuePositions(h, n)
	source := n
	for source.Origin != nil {
		source = source.Origin.lit
	}

	var parts []Value
	failed := false
	var text []byte
	var offsets []int
	endText := func(end int) {
		offsets = append(offsets, end)
		start := offsets[0]
		parts = append(parts, NodeVal{&Syntax{
			Kind:   KindLiteral,
			Text:   strconv.Quote(string(text)),
			Lit:    token.STRING,
			Made:   true,
			Origin: &Origin{n, offsets},
			Pos:    pos(start),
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
		size, errOffset, msg := holeSize(val[start:])
		if msg != "" {
			e.report(Diag{Pos: pos(start + errOffset), Msg: "syntax error: " + msg})
			failed = true
			break // what follows may be in the hole or not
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
// closing brace follows, or else what is wrong, and where. An offset of
// -len("${") is the start of the hole.
func holeSize(src string) (size, errOffset int, msg string) {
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
		case token.LBRACE:
			depth++
		case token.RBRACE:
			if depth == 0 {
				return file.Offset(pos), 0, ""
			}
			depth--
		case token.EOF:
			if msg == "" {
				errOffset, msg = -len("${"), "${ without a closing }"
			}
			return 0, errOffset, msg
		}
	}
}

// valuePositions returns a function that returns where a byte of the value
// of n, a string literal, is. It can be called for many of them.
func valuePositions(h NodeHost, n *Syntax) func(offset int) any {
	if n.Origin != nil {
		at := valuePositions(h, n.Origin.lit)
		return func(offset int) any { return at(n.Origin.offsets[offset]) }
	}
	if n.Made {
		return func(int) any { return n.Pos }
	}
	// This is literalOffset and textPosition, for all offsets at once.
	type place struct{ line, col int }
	var places []place
	if n.Text[0] == '`' {
		p := place{0, 1}
		places = append(places, p)
		for _, c := range []byte(n.Text[1 : len(n.Text)-1]) {
			p.col++
			if c == '\n' {
				p = place{p.line + 1, 0}
			}
			if c != '\r' {
				places = append(places, p)
			}
		}
	} else {
		rest := n.Text[1 : len(n.Text)-1]
		for rest != "" {
			r, multibyte, tail, err := strconv.UnquoteChar(rest, '"')
			if err != nil {
				break // not a valid literal, which has no value
			}
			size := 1
			if multibyte {
				size = utf8.RuneLen(r)
			}
			for range size {
				places = append(places, place{0, len(n.Text) - 1 - len(rest)})
			}
			rest = tail
		}
		places = append(places, place{0, len(n.Text) - 1})
	}
	return func(offset int) any {
		p := places[offset]
		return h.Move(n.Pos, p.line, p.col)
	}
}

// valuePosition returns where byte offset of the value of n, a string
// literal, is, or if isEnd is set, where the bytes before it end.
func valuePosition(h NodeHost, n *Syntax, offset int64, isEnd bool) any {
	for n.Origin != nil {
		offsets := n.Origin.offsets
		if isEnd && offset > 0 {
			offset = int64(offsets[offset-1]) + 1
		} else {
			offset = int64(offsets[offset])
		}
		n = n.Origin.lit
	}
	if n.Made {
		return n.Pos
	}
	line, col := textPosition(n.Text, literalOffset(n.Text, offset, isEnd))
	return h.Move(n.Pos, line, col)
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
