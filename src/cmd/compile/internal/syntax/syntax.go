// Copyright 2016 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package syntax

import (
	"fmt"
	"io"
	"os"
	"strings"
)

// Mode describes the parser mode.
type Mode uint

// Modes supported by the parser.
const (
	CheckBranches Mode = 1 << iota // check correct use of labels, break, continue, and goto statements
)

// Error describes a syntax error. Error implements the error interface.
type Error struct {
	Pos Pos
	Msg string
}

func (err Error) Error() string {
	return fmt.Sprintf("%s: %s", err.Pos, err.Msg)
}

var _ error = Error{} // verify that Error implements error

// An ErrorHandler is called for each error encountered reading a .go file.
type ErrorHandler func(err error)

// A Pragma value augments a package, import, const, func, type, or var declaration.
// Its meaning is entirely up to the PragmaHandler,
// except that nil is used to mean “no pragma seen.”
type Pragma any

// A PragmaHandler is used to process //go: directives while scanning.
// It is passed the current pragma value, which starts out being nil,
// and it returns an updated pragma value.
// The text is the directive, with the "//" prefix stripped.
// The current pragma is saved at each package, import, const, func, type, or var
// declaration, into the File, ImportDecl, ConstDecl, FuncDecl, TypeDecl, or VarDecl node.
//
// If text is the empty string, the pragma is being returned
// to the handler unused, meaning it appeared before a non-declaration.
// The handler may wish to report an error. In this case, pos is the
// current parser position, not the position of the pragma itself.
// Blank specifies whether the line is blank before the pragma.
type PragmaHandler func(pos Pos, blank bool, text string, current Pragma) Pragma

// ForgoPragma is implemented by a FuncDecl's Pragma value when it records
// forgo-specific directives ("//fgo:comptime", "//fgo:macro"). It lets
// packages other than the one that produced the Pragma (i.e. types2, which
// cannot import noder) recognize these directives without a shared
// concrete pragma type.
type ForgoPragma interface {
	ForgoComptime() bool
	ForgoMacro() bool
	ForgoTypedMacro() bool
}

// Parse parses a single Go source file from src and returns the corresponding
// syntax tree. If there are errors, Parse will return the first error found,
// and a possibly partially constructed syntax tree, or nil.
//
// If errh != nil, it is called with each error encountered, and Parse will
// process as much source as possible. In this case, the returned syntax tree
// is only nil if no correct package clause was found.
// If errh is nil, Parse will terminate immediately upon encountering the first
// error, and the returned syntax tree is nil.
//
// If pragh != nil, it is called with each pragma encountered.
func Parse(base *PosBase, src io.Reader, errh ErrorHandler, pragh PragmaHandler, mode Mode) (_ *File, first error) {
	defer func() {
		if p := recover(); p != nil {
			if err, ok := p.(Error); ok {
				first = err
				return
			}
			panic(p)
		}
	}()

	var p parser
	p.init(base, src, errh, pragh, mode)
	p.next()
	return p.fileOrNil(), p.first
}

// ForgoParseExpr parses src, an expression that is in a string literal, with
// a closing brace after it. Function at returns the position of each byte of
// src. The error, if any, is an Error.
func ForgoParseExpr(src string, at func(offset int) Pos) (x Expr, err error) {
	defer func() {
		if p := recover(); p != nil {
			e, ok := p.(Error)
			if !ok {
				panic(p)
			}
			x, err = nil, e
		}
	}()

	src += "}"
	lines := []int{0} // where each starts
	for i := range len(src) {
		if src[i] == '\n' {
			lines = append(lines, i+1)
		}
	}
	var p parser
	p.init(nil, strings.NewReader(src), nil, nil, 0)
	p.top = false
	p.forgoPos = func(line, col uint) Pos {
		// The scanner can be past the end.
		l := min(int(line-linebase), len(lines)-1)
		return at(min(lines[l]+int(col-colbase), len(src)-1))
	}
	p.next()
	x = p.expr()
	if p.tok == _Semi && p.lit == "newline" {
		p.next()
	}
	if p.tok != _Rbrace {
		p.syntaxError("expected }")
	}
	return x, nil
}

// ParseFile behaves like Parse but it reads the source from the named file.
func ParseFile(filename string, errh ErrorHandler, pragh PragmaHandler, mode Mode) (*File, error) {
	f, err := os.Open(filename)
	if err != nil {
		if errh != nil {
			errh(err)
		}
		return nil, err
	}
	defer f.Close()
	return Parse(NewFileBase(filename), f, errh, pragh, mode)
}
