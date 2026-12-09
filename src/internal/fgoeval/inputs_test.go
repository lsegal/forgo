// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"crypto/sha256"
	"fmt"
	"go/constant"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func testHash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func writeFiles(t testing.TB, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		name = filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(name), 0777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0666); err != nil {
			t.Fatal(err)
		}
	}
}

func str(s string) Value { return constant.MakeString(s) }

// TestInputsReadOnce checks that many calls over one directory read it once.
func TestInputsReadOnce(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"m/a": "A", "m/b": "B"})
	in := &Inputs{Dir: dir, Hash: testHash}
	calls := func() {
		in.NativeCall("", "embed", "ReadDir", []Value{str("m")})
		in.NativeCall("", "embed", "Load", []Value{str("m")})
		in.NativeCall("", "embed", "ReadFile", []Value{str("m/a")})
		in.NativeCall("", "embed", "ReadFile", []Value{str("./m/b")})
		in.NativeCall("", "embed", "Exists", []Value{str("none")})
		in.NativeCall("", "embed", "IsDir", []Value{str("m")})
	}
	for range 100 {
		calls()
	}
	// The directory, its two files, and stats of it and of none.
	if in.DiskReads != 5 {
		t.Errorf("%d disk reads, want 5", in.DiskReads)
	}
	if n := len(in.List()); n != 5 {
		t.Errorf("%d inputs, want 5: %v", n, in.List())
	}
}

// TestIsDirMissing checks that embed.IsDir reports false for a missing path
// instead of failing, and still records the path, so that creating it later
// changes the input.
func TestIsDirMissing(t *testing.T) {
	dir := t.TempDir()
	in := &Inputs{Dir: dir, Hash: testHash}
	v, ok := in.NativeCall("", "embed", "IsDir", []Value{str("later")})
	if b, isConst := v.(constant.Value); !ok || !isConst || constant.BoolVal(b) {
		t.Fatalf("IsDir(missing) = %v, %v; want false, true", v, ok)
	}
	list := in.List()
	want := []Input{{Op: OpStat, Path: "later", State: StateMissing}}
	if !reflect.DeepEqual(list, want) {
		t.Fatalf("inputs = %v, want %v", list, want)
	}
	if err := os.Mkdir(filepath.Join(dir, "later"), 0777); err != nil {
		t.Fatal(err)
	}
	if got := list[0].Current(dir, "", testHash); got.State != stateIsDir {
		t.Errorf("state after mkdir = %q, want %q", got.State, stateIsDir)
	}
}

func TestInputsCurrent(t *testing.T) {
	files := map[string]string{"d/f": "x", "s": "y"}
	dir := t.TempDir()
	writeFiles(t, dir, files)
	in := &Inputs{Dir: dir, Hash: testHash}
	in.NativeCall("", "embed", "ReadFile", []Value{str("s")})
	in.NativeCall("", "embed", "ReadDir", []Value{str("d")})
	in.NativeCall("", "embed", "Exists", []Value{str("d/none")})
	in.NativeCall("", "embed", "Getwd", nil)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	list := filepath.Join(t.TempDir(), "list")
	if err := in.WriteList(list); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := ParseList(data)
	if err != nil {
		t.Fatal(err)
	}
	changed := func(dir, wd string) (ops []string) {
		for _, r := range recorded {
			if r.Current(dir, wd, testHash) != r {
				ops = append(ops, r.Op)
			}
		}
		return ops
	}

	// The list means the same in a copy of the directory.
	dir2 := t.TempDir()
	writeFiles(t, dir2, files)
	for _, d := range []string{dir, dir2} {
		if ops := changed(d, wd); ops != nil {
			t.Errorf("unchanged inputs changed: %v", ops)
		}
	}
	if ops := changed(dir, "elsewhere"); !reflect.DeepEqual(ops, []string{OpCwd}) {
		t.Errorf("after changing the working directory: %v", ops)
	}
	writeFiles(t, dir, map[string]string{"s": "z"})
	if ops := changed(dir, wd); !reflect.DeepEqual(ops, []string{OpFile}) {
		t.Errorf("after changing a file: %v", ops)
	}
	writeFiles(t, dir2, map[string]string{"d/none": ""})
	if ops := changed(dir2, wd); !reflect.DeepEqual(ops, []string{OpDir, OpStat}) {
		t.Errorf("after adding a file: %v", ops)
	}
}

func TestInputsCall(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"j": `{"a": [1, 2]}`})
	in := &Inputs{Dir: dir}
	runs := 0
	parse := func() Value {
		v, err := in.Call("parse", "", []Value{str("j")}, func() (Value, error) {
			runs++
			s, _ := in.NativeCall("", "embed", "ReadFile", []Value{str("j")})
			v, _ := in.NativeCall("", "json", "Unmarshal", []Value{s})
			return v, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for range 3 {
		// Modifying a result must not affect the next one.
		a := parse().(ObjectVal).Fields["a"].(ArrayVal)
		if got := ScalarInt(a.Elems[0], "test"); got != 1 {
			t.Fatalf("a[0] = %d, want 1", got)
		}
		a.Elems[0] = constant.MakeInt64(9)
	}
	if runs != 1 {
		t.Errorf("ran %d times, want 1", runs)
	}

	// Calls that read nothing are not kept, nor are results sharing storage.
	elems := []Value{constant.MakeInt64(1)}
	for name, f := range map[string]func() Value{
		"pure": func() Value { return constant.MakeInt64(1) },
		"shared": func() Value {
			in.NativeCall("", "embed", "Exists", []Value{str("j")})
			return ArrayVal{Elems: []Value{ArrayVal{Elems: elems}, ArrayVal{Elems: elems}}}
		},
	} {
		runs = 0
		for range 2 {
			in.Call(name, "", nil, func() (Value, error) { runs++; return f(), nil })
		}
		if runs != 2 {
			t.Errorf("%s: ran %d times, want 2", name, runs)
		}
	}
}

// TestInputsCallComposite checks that calls returning structs, arrays and
// maps are kept, unless the result holds pointers.
func TestInputsCallComposite(t *testing.T) {
	dir := t.TempDir()
	in := &Inputs{Dir: dir}
	one := constant.MakeInt64(1)
	shared := new(Value)
	for _, test := range []struct {
		name string
		v    func() Value
		set  func(v Value)
		runs int
	}{
		{"struct", func() Value { return &StructVal{Fields: []Value{one, &FixedVal{[]Value{one}}}} },
			func(v Value) { v.(*StructVal).Fields[1].(*FixedVal).Elems[0] = nil }, 1},
		{"map", func() Value {
			m := &MapVal{Elems: map[string]*Value{}}
			m.set("a", one)
			return m
		}, func(v Value) { v.(*MapVal).set("a", nil) }, 1},
		{"pointer", func() Value { return &StructVal{Fields: []Value{Pointer{shared}}} },
			func(Value) {}, 3},
	} {
		runs := 0
		for range 3 {
			v, _ := in.Call(test.name, "", nil, func() (Value, error) {
				runs++
				in.NativeCall("", "embed", "Exists", []Value{str("x")})
				return test.v(), nil
			})
			if want := test.v(); !reflect.DeepEqual(v, want) {
				t.Errorf("%s: got %v, want %v", test.name, v, want)
			}
			test.set(v)
		}
		if runs != test.runs {
			t.Errorf("%s: ran %d times, want %d", test.name, runs, test.runs)
		}
	}
}

func BenchmarkLoad(b *testing.B) {
	dir := b.TempDir()
	files := map[string]string{}
	for i := range 100 {
		files[fmt.Sprintf("m/%03d.sql", i)] = "CREATE TABLE t (id int);"
	}
	writeFiles(b, dir, files)
	in := &Inputs{Dir: dir, Hash: testHash}
	for b.Loop() {
		in.NativeCall("", "embed", "Load", []Value{str("m")})
	}
	b.ReportMetric(float64(in.DiskReads), "diskreads")
}
