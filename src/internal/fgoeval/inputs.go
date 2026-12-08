// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"encoding/json"
	"fmt"
	"go/constant"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// An Input is one thing comptime evaluation learned from outside the
// package's source files, and so something the compiled package depends
// on. cmd/go folds the inputs a compile reported into the package's action
// ID, so that a change to any of them rebuilds the package.
type Input struct {
	Op string // one of the Op constants

	// Path is the file or directory. A relative path is slash-separated
	// and relative to the package directory, so that it means the same
	// thing in another checkout of the same source (see -trimpath).
	Path string `json:",omitempty"`

	// State identifies what was found there.
	State string
}

const (
	OpFile = "file" // the contents of a file
	OpStat = "stat" // whether a path exists, and whether it is a directory
	OpDir  = "dir"  // the names in a directory, and which are directories
	OpCwd  = "cwd"  // the working directory
)

// States other than hashes.
const (
	stateMissing = "missing" // not there, or not readable
	stateIsDir   = "dir"
	stateIsFile  = "file"
)

// Current returns in with State set to what is there now, for a package in
// dir compiled with working directory cwd. The hash function must be the
// one the Inputs that recorded in used.
func (in Input) Current(dir, cwd string, hash func([]byte) string) Input {
	path := in.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, filepath.FromSlash(path))
	}
	switch in.Op {
	case OpFile:
		data, err := os.ReadFile(path)
		in.State = fileState(data, err, hash)
	case OpStat:
		info, err := os.Stat(path)
		in.State = statState(info, err)
	case OpDir:
		entries, err := os.ReadDir(path)
		in.State = dirState(entries, err, hash)
	case OpCwd:
		in.State = cwd
	default:
		in.State = stateMissing
	}
	return in
}

func fileState(data []byte, err error, hash func([]byte) string) string {
	if err != nil {
		return stateMissing
	}
	return hash(data)
}

func statState(info os.FileInfo, err error) string {
	switch {
	case err != nil:
		return stateMissing
	case info.IsDir():
		return stateIsDir
	}
	return stateIsFile
}

func dirState(entries []os.DirEntry, err error, hash func([]byte) string) string {
	if err != nil {
		return stateMissing
	}
	var b strings.Builder
	for _, e := range entries {
		fmt.Fprintf(&b, "%q %v\n", e.Name(), e.IsDir())
	}
	return hash([]byte(b.String()))
}

// Inputs is how comptime evaluation reads the file system. It reads each
// file and directory at most once, so every call in a package sees the same
// contents, and evaluates the same work on them only once.
type Inputs struct {
	// Dir is the directory of the package being compiled, which relative
	// paths are relative to. If empty, they are relative to the directory
	// of the file containing the expression being evaluated.
	Dir string

	// Hash, if not nil, asks for the inputs to be recorded (see List),
	// and identifies contents in their State.
	Hash func([]byte) string

	// DiskReads counts the file system operations performed.
	DiskReads int

	list     []Input
	recorded map[Input]bool // by Op and Path

	files map[string]fileResult
	stats map[string]statResult
	dirs  map[string]dirResult
	json  map[string]Value

	uses    int // number of calls that depended on an input
	effects int // calls of Effect
	calls   map[callKey]Value
}

type fileResult struct {
	data string
	err  error
}

type statResult struct {
	info os.FileInfo
	err  error
}

type dirResult struct {
	entries []os.DirEntry
	err     error
}

// List returns the inputs used so far, in the order they were first used.
func (in *Inputs) List() []Input { return in.list }

// resolve returns where path is, for a call evaluated for a file in
// callerDir, and the path to record for it.
func (in *Inputs) resolve(callerDir, path string) (full, record string) {
	if filepath.IsAbs(path) {
		path = filepath.Clean(path)
		return path, path
	}
	if in.Dir == "" {
		// Without a package directory the path has to stand on its own.
		full = filepath.Join(callerDir, path)
		return full, filepath.ToSlash(full)
	}
	return filepath.Join(in.Dir, path), filepath.ToSlash(filepath.Clean(path))
}

func (in *Inputs) record(op, path string, state func() string) {
	in.uses++
	if in.Hash == nil {
		return
	}
	key := Input{Op: op, Path: path}
	if in.recorded[key] {
		return
	}
	if in.recorded == nil {
		in.recorded = map[Input]bool{}
	}
	in.recorded[key] = true
	in.list = append(in.list, Input{op, path, state()})
}

func (in *Inputs) readFile(callerDir, path string) (string, error) {
	full, rec := in.resolve(callerDir, path)
	r, ok := in.files[full]
	if !ok {
		in.DiskReads++
		data, err := os.ReadFile(full)
		r = fileResult{string(data), err}
		if in.files == nil {
			in.files = map[string]fileResult{}
		}
		in.files[full] = r
	}
	in.record(OpFile, rec, func() string { return fileState([]byte(r.data), r.err, in.Hash) })
	return r.data, r.err
}

func (in *Inputs) stat(callerDir, path string) (os.FileInfo, error) {
	full, rec := in.resolve(callerDir, path)
	r, ok := in.stats[full]
	if !ok {
		in.DiskReads++
		r.info, r.err = os.Stat(full)
		if in.stats == nil {
			in.stats = map[string]statResult{}
		}
		in.stats[full] = r
	}
	in.record(OpStat, rec, func() string { return statState(r.info, r.err) })
	return r.info, r.err
}

func (in *Inputs) readDir(callerDir, path string) ([]os.DirEntry, error) {
	full, rec := in.resolve(callerDir, path)
	r, ok := in.dirs[full]
	if !ok {
		in.DiskReads++
		r.entries, r.err = os.ReadDir(full)
		if in.dirs == nil {
			in.dirs = map[string]dirResult{}
		}
		in.dirs[full] = r
	}
	in.record(OpDir, rec, func() string { return dirState(r.entries, r.err, in.Hash) })
	return r.entries, r.err
}

func (in *Inputs) getwd() (string, error) {
	wd, err := os.Getwd()
	in.record(OpCwd, "", func() string { return wd })
	return wd, err
}

// unmarshalJSON decodes s, only once for each distinct s.
func (in *Inputs) unmarshalJSON(s string) (Value, error) {
	v, ok := in.json[s]
	if !ok {
		var err error
		if v, err = parseJSON(s); err != nil {
			return nil, err
		}
		if in.json == nil {
			in.json = map[string]Value{}
		}
		in.json[s] = v
	}
	return clone(v), nil
}

// Effect records that the comptime functions being run did something other
// than return a result, so that Call runs them again for the same call.
func (in *Inputs) Effect() { in.effects++ }

type callKey struct {
	fn        any // the function's declaration
	callerDir string
	args      string
}

// Call returns the result of run, which calls the comptime function
// declared by fn with args. If the same call was made before, read inputs,
// took only scalars and had no Effect, Call returns the earlier result
// without running it again: a library that parses a schema for each of its
// callers parses it once per package.
func (in *Inputs) Call(fn any, callerDir string, args []Value, run func() (Value, error)) (Value, error) {
	if in.Dir != "" {
		callerDir = ""
	}
	var b strings.Builder
	for _, a := range args {
		cv, ok := a.(constant.Value)
		if !ok {
			return run()
		}
		switch cv.Kind() {
		case constant.Bool, constant.String, constant.Int, constant.Float:
		default:
			return run()
		}
		s := cv.ExactString()
		fmt.Fprintf(&b, "%d %d %s\n", cv.Kind(), len(s), s)
	}
	key := callKey{fn, callerDir, b.String()}
	if v, ok := in.calls[key]; ok {
		in.uses++
		return clone(v), nil
	}
	uses, effects := in.uses, in.effects
	v, err := run()
	if err == nil && in.uses != uses && in.effects == effects && isTree(v) {
		if in.calls == nil {
			in.calls = map[callKey]Value{}
		}
		in.calls[key] = clone(v)
	}
	return v, err
}

// clone returns a copy of v, which must be a tree (see isTree), that shares
// nothing that comptime code can modify.
func clone(v Value) Value {
	switch v := v.(type) {
	case ArrayVal:
		if v.Elems == nil {
			return v
		}
		all := v.Elems[:cap(v.Elems)]
		elems := make([]Value, len(all))
		for i, e := range all {
			elems[i] = clone(e)
		}
		return ArrayVal{Elems: elems[:len(v.Elems)]}
	case ObjectVal:
		c := ObjectVal{Keys: append([]string(nil), v.Keys...), Fields: make(map[string]Value, len(v.Fields))}
		for k, e := range v.Fields {
			c.Fields[k] = clone(e)
		}
		return c
	case *StructVal:
		return &StructVal{v.typ, cloneList(v.Fields)}
	case *FixedVal:
		return &FixedVal{cloneList(v.Elems)}
	case *MapVal:
		c := &MapVal{Elems: make(map[string]*Value, len(v.Elems))}
		for _, k := range v.Keys {
			c.set(k, clone(*v.Elems[k]))
		}
		return c
	case Iface:
		return Iface{v.typ, clone(v.V)}
	}
	return v
}

func cloneList(list []Value) []Value {
	c := make([]Value, len(list))
	for i, v := range list {
		c[i] = clone(v)
	}
	return c
}

// isTree reports whether clone can copy v faithfully: it consists of
// scalars, slices, structs and maps only, no two of which share storage.
func isTree(v Value) bool {
	elems := map[*Value]bool{}
	objects := map[uintptr]bool{}
	maps := map[*MapVal]bool{}
	var walk func(v Value) bool
	walk = func(v Value) bool {
		switch v := v.(type) {
		case nil, constant.Value, Nil, Unset:
			return true
		case ArrayVal:
			all := v.Elems[:cap(v.Elems)]
			for i := range all {
				if elems[&all[i]] {
					return false
				}
				elems[&all[i]] = true
				if !walk(all[i]) {
					return false
				}
			}
			return true
		case ObjectVal:
			p := reflect.ValueOf(v.Fields).Pointer()
			if p != 0 && objects[p] {
				return false
			}
			objects[p] = true
			for _, e := range v.Fields {
				if !walk(e) {
					return false
				}
			}
			return true
		case *StructVal:
			return walk(ArrayVal{v.Fields})
		case *FixedVal:
			return walk(ArrayVal{v.Elems})
		case *MapVal:
			if maps[v] {
				return false
			}
			maps[v] = true
			for _, e := range v.Elems {
				if !walk(*e) {
					return false
				}
			}
			return true
		case Iface:
			return walk(v.V)
		}
		return false
	}
	return walk(v)
}

// WriteList writes the inputs used so far to file, for ParseList to read.
// It writes nothing if there are none.
func (in *Inputs) WriteList(file string) error {
	if len(in.list) == 0 {
		return nil
	}
	data, err := json.Marshal(in.list)
	if err != nil {
		return err
	}
	return os.WriteFile(file, data, 0666)
}

// ParseList decodes a list written by WriteList.
func ParseList(data []byte) ([]Input, error) {
	var list []Input
	err := json.Unmarshal(data, &list)
	return list, err
}
