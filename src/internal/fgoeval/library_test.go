// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"go/constant"
	"reflect"
	"testing"
)

func TestLibraryResolve(t *testing.T) {
	lib := &Library{Path: "example.com/a.b", Imports: []string{"example.com/a.b", "fmt"}}
	for _, test := range []struct{ id, want string }{
		{Marked(0, "helper"), "example.com/a.b.helper"},
		{Marked(0, "_private_name"), "example.com/a.b._private_name"},
		{Marked(1, "Println"), "fmt.Println"},
		{Marked(-1, "len"), ".len"},
		{Marked(2, "x"), Marked(2, "x")}, // no such import
		{"x", "x"},
		{"_fgopkg", "_fgopkg"},
	} {
		got := lib.Resolve(test.id)
		if got != test.want {
			t.Errorf("Resolve(%q) = %q, want %q", test.id, got, test.want)
		}
	}
	path, name, ok := SplitQualified("example.com/a.b.helper")
	if path != "example.com/a.b" || name != "helper" || !ok {
		t.Errorf("SplitQualified = %q, %q, %v", path, name, ok)
	}
	for _, s := range []string{"x", "."} {
		if _, name, ok := SplitQualified(s); name != s || ok {
			t.Errorf("SplitQualified(%q) = %q, %v", s, name, ok)
		}
	}
}

func TestLibraryEncoding(t *testing.T) {
	libs := []*Library{{Path: "a", Name: "a", Imports: []string{"a"}, Src: "package a\n`<&>\x00`", Refs: []string{"a.b"}}}
	got, err := DecodeLibraries(EncodeLibraries(libs))
	if err != nil || !reflect.DeepEqual(got, libs) {
		t.Errorf("got %v, %v", got, err)
	}
	if got, err := DecodeLibraries(""); got != nil || err != nil {
		t.Errorf(`DecodeLibraries("") = %v, %v`, got, err)
	}
}

func TestFromConstant(t *testing.T) {
	v := ObjectVal{Keys: []string{"a", "b"}, Fields: map[string]Value{
		"a": constant.MakeInt64(1),
		"b": ArrayVal{Elems: []Value{constant.MakeString("x"), constant.MakeBool(true)}},
	}}
	c, ok := ToConstant(v)
	if !ok {
		t.Fatal("ToConstant failed")
	}
	if got := FromConstant(c); !reflect.DeepEqual(got, v) {
		t.Errorf("got %v, want %v", got, v)
	}
}
