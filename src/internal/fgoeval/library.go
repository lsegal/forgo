// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"encoding/json"
	"go/constant"
	"strconv"
	"strings"
)

// A Library is the source of the //fgo:macro and //fgo:comptime functions
// that packages importing Path can run. The compiler writes it into the
// export data of a package that exports such functions, along with the
// libraries those functions use themselves, so it reaches importers through
// the same file as the package's types, from the build cache too, and a
// change to a function's body changes what its importers' build IDs depend
// on.
//
// Src is a Go source file holding the functions, and the types that the
// comptime ones use with those types' methods (without a body or directive
// if they are not comptime). In it, every identifier
// that does not refer to something declared in the function it is in is
// resolved already, and written as a marked identifier (see Marked) that
// Resolve turns into a qualified name.
//
// Qualified names ("example.com/sql.quote") are identifiers that only occur
// in syntax trees, never in source. The type checkers look up the name
// before the last dot as a package path, whatever is in scope and whether or
// not the name is exported, which is what lets a macro's expansion refer to
// its library's declarations from any package. A qualified name with an
// empty path (".len") is a predeclared identifier.
type Library struct {
	Path    string   // package path
	Name    string   // package name
	Imports []string // paths of the packages Src refers to, by their number in marked identifiers
	Src     string

	// Refs are the qualified names of the declarations expansions of the
	// library's macros and calls of its comptime functions refer to. The
	// export data of every package that passes the library on has them.
	Refs []string
}

// EncodeLibraries returns the export data representation of libs.
func EncodeLibraries(libs []*Library) string {
	data, err := json.Marshal(libs)
	if err != nil {
		panic(err) // can't happen: only strings
	}
	return string(data)
}

// DecodeLibraries is the inverse of EncodeLibraries.
func DecodeLibraries(data string) (libs []*Library, err error) {
	if data == "" {
		return nil, nil
	}
	err = json.Unmarshal([]byte(data), &libs)
	return libs, err
}

const markPrefix = "_fgopkg"

// Marked returns the identifier that stands for name in the package with
// index i in Library.Imports, or for predeclared identifier name if i < 0.
func Marked(i int, name string) string {
	if i < 0 {
		return markPrefix + "_" + name
	}
	return markPrefix + strconv.Itoa(i) + "_" + name
}

// Resolve returns the qualified name that identifier id in lib.Src stands
// for, or id itself if it is not a marked one.
func (lib *Library) Resolve(id string) string {
	rest, ok := strings.CutPrefix(id, markPrefix)
	if !ok {
		return id
	}
	num, name, ok := strings.Cut(rest, "_")
	if !ok {
		return id
	}
	if num == "" {
		return Qualified("", name)
	}
	i, err := strconv.Atoi(num)
	if err != nil || i < 0 || i >= len(lib.Imports) {
		return id
	}
	return Qualified(lib.Imports[i], name)
}

// Qualified returns the qualified name of name in the package with the
// given path.
func Qualified(path, name string) string { return path + "." + name }

// SplitQualified splits a qualified name. It reports false for ordinary
// identifiers.
func SplitQualified(s string) (path, name string, ok bool) {
	i := strings.LastIndexByte(s, '.')
	if i < 0 || i == len(s)-1 {
		return "", s, false
	}
	return s[:i], s[i+1:], true
}

// Unqualified returns s without its package path, if it has one.
func Unqualified(s string) string {
	_, name, _ := SplitQualified(s)
	return name
}

// NativePackage returns the name HasNative and NativeCall know the package
// with the given path by, or "" if they don't.
func NativePackage(path string) string {
	switch path {
	case "fmt", "strconv":
		return path
	case "comptime/embed":
		return "embed"
	case "comptime/json":
		return "json"
	}
	return ""
}

// UsualImport is an Interp's Import for code whose imports are not known: the
// packages NativePackage knows go by their usual names.
func UsualImport(pkg, name string) string {
	switch pkg {
	case "fmt", "strconv":
		return Qualified(pkg, name)
	case "embed", "json", "ast":
		return Qualified("comptime/"+pkg, name)
	}
	return ""
}

// IsPredeclared reports whether name is a predeclared identifier that means
// the same wherever it is used (so not iota).
func IsPredeclared(name string) bool { return predeclared[name] }

var predeclared = func() map[string]bool {
	m := map[string]bool{}
	for _, name := range strings.Fields(`
		any bool byte comparable complex64 complex128 error float32 float64
		int int8 int16 int32 int64 rune string uint uint8 uint16 uint32
		uint64 uintptr true false nil append cap clear close complex copy
		delete imag len make max min new panic print println real recover`) {
		m[name] = true
	}
	return m
}()

// FromConstant is the inverse of ToConstant.
func FromConstant(v constant.Value) Value {
	if v.Kind() != constant.Composite {
		return v
	}
	if constant.CompositeIsArray(v) {
		elems := constant.CompositeElems(v)
		a := ArrayVal{Elems: make([]Value, len(elems))}
		for i, e := range elems {
			a.Elems[i] = FromConstant(e)
		}
		return a
	}
	obj := ObjectVal{Fields: map[string]Value{}}
	for _, k := range constant.CompositeKeys(v) {
		f, _ := constant.CompositeField(v, k)
		obj.Keys = append(obj.Keys, k)
		obj.Fields[k] = FromConstant(f)
	}
	return obj
}
