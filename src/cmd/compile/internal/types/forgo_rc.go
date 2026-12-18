// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package types

import "reflect"

// FgoOwnedTag marks (as its Note) a nogc pointer parameter the callee
// takes ownership of. Other nogc pointer parameters are borrowed.
const FgoOwnedTag = "fgo:own"

// FgoParamOwned reports whether parameter f is an owned nogc pointer.
func FgoParamOwned(f *Field) bool { return f.Note == FgoOwnedTag }

// FgoIsRC reports whether t is a struct type that nogc code (see
// cmd/compile/internal/noder's forgo_nogc.go) allocates as a reference
// counted object. Any struct type can be, except the compiler's own
// (closures, method values), which are noalg.
func (t *Type) FgoIsRC() bool {
	return t != nil && t.IsStruct() && !t.IsFuncArgStruct() && !t.IsShape() && !t.NotInHeap() && !t.Noalg()
}

// FgoIsRCPtr reports whether t is a nogc pointer type: a pointer to a
// struct, which nogc code counts. The runtime counts the same types
// (runtime.fgoIsRCPtrType).
func (t *Type) FgoIsRCPtr() bool {
	return t != nil && t.IsPtr() && t.Elem().FgoIsRC()
}

// FgoHasRCFields reports whether struct type t has fields a counted object
// owns: nogc pointers (also nested in struct fields and array elements),
// slices of them, strings and scalar slices.
func FgoHasRCFields(t *Type) bool {
	for _, f := range t.Fields() {
		if FgoHoldsRCPtr(f.Type) || FgoPtrSliceType(f.Type) || FgoBufType(f.Type) || f.Type.FgoPinned() {
			return true
		}
	}
	return false
}

// FgoMutableFields records the fields of local types that nogc code
// assigns anywhere other than in a composite literal. The nogc checker
// fills it in before any function is compiled.
var FgoMutableFields = map[*Field]bool{}

// FgoGCTypes records the struct types whose objects nogc code allocates
// on the GC heap rather than as counted objects (see FgoAllocGC). The
// nogc checker fills it in before any function is compiled.
var FgoGCTypes = map[*Type]bool{}

// FgoAllocGC reports whether nogc code allocates objects of struct type t
// on the GC heap. Those are the types of the objects nogc code would hand
// to the GC anyway: types with a struct pointer field (not a slice of
// them) through which they can reach themselves again that nogc code
// assigns after construction (which
// hands the object, and what it stores there, to the GC), and every type
// such an object points to (handed off with it). Counting them until then
// only costs: once handed off, every count of theirs is an atomic slow
// path. Allocated by the GC, they are pointers nogc code does not count,
// which its inline checks pass over with one comparison.
func FgoAllocGC(t *Type) bool { return FgoGCTypes[t] }

// FgoStrictAllocTypes records the types of FgoGCTypes that strict nogc
// code allocates anyway, as counted objects (it never hands off). The
// nogc checker fills it in after escape analysis, before any function is
// compiled.
var FgoStrictAllocTypes = map[*Type]bool{}

// FgoUncounted reports whether nogc code that is not strict leaves the
// pointers to struct type t uncounted: no increments, decrements or
// count checks for them, as for any other GC pointer. That holds for the
// types it allocates on the GC heap (FgoAllocGC) that strict code does
// not allocate as counted objects: the package's other nogc code then
// never makes a counted object of the type, and what other code passes
// in is handed off already, or borrowed for a call that only reads it.
//
// Only the pointer itself goes uncounted: the nogc pointers such an
// object holds are counted as ever. Storing a counted object into one
// hands it to the GC, as storing it into any GC object does, and storing
// a pointer of type t into a counted object still goes through the
// runtime, which hands the counted object off.
func FgoUncounted(t *Type) bool { return FgoGCTypes[t] && !FgoStrictAllocTypes[t] }

// FgoFieldImmutable reports whether field f of struct type t never changes
// in a counted object after construction: recursive pointer fields never
// do (assigning one hands the object to the GC first), and other fields of
// local types do not if no nogc code assigns them. (Only nogc code
// changes counted objects; a pointer read from an object that has been
// handed off is on the stack, where the GC sees it.) A recursive slice
// field is like any other field: storing a new slice into it keeps the
// object counted unless that closes a cycle (see runtime.fgoPtrsPutRec),
// so it changes in place.
func FgoFieldImmutable(t *Type, f *Field) bool {
	if FgoTagged(f) {
		return false // any code may store into it
	}
	if FgoRecursiveField(t, f) && !FgoPtrSliceType(f.Type) {
		return true
	}
	s := t.Sym()
	return s != nil && s.Pkg == LocalPkg && !FgoMutableFields[f]
}

// FgoRecursiveField reports whether field f of struct type t is a nogc
// pointer (or slice of them) through which t can be reached again. f may
// be the field of a struct nested in t, holding a nogc pointer at some
// offset of t. Nogc code sets such a field of a counted object only when
// the object is constructed, which makes every counted object's children
// older than it and so rules out reference cycles; it hands the object to
// the GC before assigning a pointer field anywhere else, and when a store
// into a slice field adds an element that can reach the object
// (runtime.fgoPtrsPutRec).
func FgoRecursiveField(t *Type, f *Field) bool { return FgoRecursivePtr(t, f.Type) }

// FgoRecursivePtr reports whether ft is a nogc pointer type (or slice of
// them) through which struct type t can be reached again.
func FgoRecursivePtr(t, ft *Type) bool {
	if !ft.FgoIsRCPtr() && !FgoPtrSliceType(ft) {
		return false
	}
	seen := map[*Type]bool{}
	var reaches func(u *Type) bool
	// via reports whether a nogc pointer held in a value of type vt (also
	// nested in its struct fields and array elements) reaches t.
	var via func(vt *Type) bool
	via = func(vt *Type) bool {
		switch {
		case FgoPtrSliceType(vt):
			return reaches(vt.Elem().Elem())
		case vt.FgoIsRCPtr():
			return reaches(vt.Elem())
		case vt.IsArray():
			return vt.NumElem() > 0 && via(vt.Elem())
		case vt.IsStruct():
			for _, g := range vt.Fields() {
				if via(g.Type) {
					return true
				}
			}
		}
		return false
	}
	reaches = func(u *Type) bool {
		if Identical(u, t) {
			return true
		}
		if seen[u] {
			return false
		}
		seen[u] = true
		for _, g := range u.Fields() {
			if via(g.Type) {
				return true
			}
		}
		return false
	}
	return via(ft)
}

// FgoHoldsRCPtr reports whether a value of type t holds nogc pointers:
// it is one, or has them in its struct fields and array elements (not
// through other pointers). A counted object counts all of these
// (runtime.fgoRCDescOf).
func FgoHoldsRCPtr(t *Type) bool {
	switch {
	case t.FgoIsRCPtr():
		return true
	case t.IsArray():
		return t.NumElem() > 0 && FgoHoldsRCPtr(t.Elem())
	case t.IsStruct():
		for _, f := range t.Fields() {
			if FgoHoldsRCPtr(f.Type) {
				return true
			}
		}
	}
	return false
}

// FgoCountedValue reports whether a value of type t holds only scalars
// and nogc pointers, also in its struct fields and array elements. As a
// field of a counted object, it holds no GC values: the object counts its
// nogc pointers.
func FgoCountedValue(t *Type) bool {
	switch {
	case FgoScalar(t), t.FgoIsRCPtr():
		return true
	case t.IsArray():
		return FgoCountedValue(t.Elem())
	case t.IsStruct():
		for _, f := range t.Fields() {
			if !FgoCountedValue(f.Type) {
				return false
			}
		}
		return true
	}
	return false
}

// FgoFieldStep is one field selection on the way to a nogc pointer nested
// in a struct: Field of struct type Struct.
type FgoFieldStep struct {
	Struct *Type
	Field  *Field
}

// FgoRCPtrPath returns the type of the nogc pointer at byte offset off
// of a value of struct (or array) type t, nested in its struct fields and
// array elements, and the fields selected to reach it, outermost first.
// The last field is the pointer, or an array holding it. It returns nil
// if no nogc pointer starts there.
func FgoRCPtrPath(t *Type, off int64) (path []FgoFieldStep, pt *Type) {
	for {
		switch {
		case t.FgoIsRCPtr():
			if off != 0 || len(path) == 0 {
				return nil, nil
			}
			return path, t
		case t.IsStruct():
			var next *Field
			for _, f := range t.Fields() {
				if off >= f.Offset && off < f.Offset+f.Type.Size() {
					next = f
					break
				}
			}
			if next == nil {
				return nil, nil
			}
			path = append(path, FgoFieldStep{t, next})
			off -= next.Offset
			t = next.Type
		case t.IsArray():
			es := t.Elem().Size()
			if es == 0 {
				return nil, nil
			}
			off %= es
			t = t.Elem()
		default:
			return nil, nil
		}
	}
}

// FgoPathImmutable reports whether the nogc pointer of type pt reached by
// path from a counted object of struct type t never changes after
// construction: either it is recursive (storing into it hands the object
// to the GC first), or every field on the way is one of a local type that
// nogc code never assigns (assigning a field nested in another counts as
// assigning the outer one, see cmd/compile/internal/fgorc).
func FgoPathImmutable(t *Type, path []FgoFieldStep, pt *Type) bool {
	if len(path) == 0 {
		return false
	}
	if leaf := path[len(path)-1].Field; leaf.Type.FgoIsRCPtr() && FgoTagged(leaf) {
		return false
	}
	if FgoRecursivePtr(t, pt) {
		return true
	}
	for _, st := range path {
		s := st.Struct.Sym()
		if FgoTagged(st.Field) || s == nil || s.Pkg != LocalPkg || FgoMutableFields[st.Field] {
			return false
		}
	}
	return true
}

// FgoScalar reports whether t holds no pointers at all: numbers, bools,
// and arrays and structs of them.
func FgoScalar(t *Type) bool {
	switch {
	case t.IsBoolean(), t.IsInteger(), t.IsFloat(), t.IsComplex():
		return true
	case t.IsArray():
		return FgoScalar(t.Elem())
	case t.IsStruct():
		for _, f := range t.Fields() {
			if !FgoScalar(f.Type) {
				return false
			}
		}
		return true
	}
	return false
}

// FgoBufType reports whether a nogc object field of type t owns a buffer
// outside the GC heap: a string, or a slice of scalars.
func FgoBufType(t *Type) bool {
	return t.IsString() || t.IsSlice() && FgoScalar(t.Elem())
}

// FgoPtrSliceType reports whether t is a slice of nogc pointers. As a
// nogc object field, such a slice owns its elements' references, in a
// buffer outside the GC heap. Its elements are never assigned in place:
// the field is rebuilt (from a slice literal, append, or slicing of
// another such field) instead.
func FgoPtrSliceType(t *Type) bool {
	return t != nil && t.IsSlice() && t.Elem().FgoIsRCPtr()
}

// FgoMixed reports whether struct type t has fields holding GC managed
// values (maps, interfaces, funcs, channels, pointers to anything but
// structs, slices of anything but scalars and struct pointers, arrays
// and structs holding any of these). The runtime makes live counted
// objects of such types roots for the garbage collector. It counts the
// nogc pointers nested in array and struct fields (runtime.fgoRCDescOf),
// so fields holding only those and scalars are not GC managed.
func FgoMixed(t *Type) bool {
	if !t.FgoIsRC() {
		return false
	}
	for _, f := range t.Fields() {
		ft := f.Type
		if !FgoCountedValue(ft) && !FgoBufType(ft) && !FgoPtrSliceType(ft) {
			return true
		}
	}
	return false
}

// FgoTagged reports whether struct field f is tagged `fgo:"nogc"`: it
// holds a counted reference wherever its struct lives, including in a
// garbage collected object (see runtime/forgo_rc_tag.go).
func FgoTagged(f *Field) bool {
	return f.Note != "" && reflect.StructTag(f.Note).Get("fgo") == "nogc"
}

// FgoPinned reports whether a value of t holds a field tagged
// `fgo:"nogc"`, directly or in a field or array element: such values are
// never copied (the copy would hold an uncounted reference), and live on
// the heap, where the GC releases their references when it frees them.
func (t *Type) FgoPinned() bool {
	return fgoPinned(t, map[*Type]bool{})
}

func fgoPinned(t *Type, seen map[*Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	switch {
	case t.IsStruct():
		for _, f := range t.Fields() {
			if FgoTagged(f) || fgoPinned(f.Type, seen) {
				return true
			}
		}
	case t.IsArray():
		return fgoPinned(t.Elem(), seen)
	}
	return false
}

// FgoTaggedAt returns the field tagged `fgo:"nogc"` at offset off of a
// value of struct type t, nested in its struct and array fields, or nil.
// A counted object counts the references these hold, as it does its own
// nogc pointer fields (runtime.fgoNestFill).
func FgoTaggedAt(t *Type, off int64) *Field {
	switch {
	case t.IsStruct():
		for _, f := range t.Fields() {
			if off < f.Offset || off >= f.Offset+f.Type.Size() {
				continue
			}
			if FgoTagged(f) && off == f.Offset {
				return f
			}
			return FgoTaggedAt(f.Type, off-f.Offset)
		}
	case t.IsArray():
		if es := t.Elem().Size(); es > 0 {
			return FgoTaggedAt(t.Elem(), off%es)
		}
	}
	return nil
}
