// Copyright 2027 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package types2

// forgoUntypedDefault returns the type argument inferred for the type
// parameter tpar from untyped constant arguments of type typ, whose
// default type is d.
//
// Go infers d, which is an error when d is not in tpar's type set. In
// ForGo, an untyped numeric constant then takes the one basic numeric
// type in tpar's type set instead, when there is exactly one. This lets
// gpu.Sqrt(2), whose type parameter is float32 or a float32 vector, keep
// meaning gpu.Sqrt(float32(2)). Calls Go accepts are unchanged.
func forgoUntypedDefault(tpar *TypeParam, typ, d Type) Type {
	if !isNumeric(typ) {
		return d
	}
	ts := tpar.iface().typeSet()
	if !ts.hasTerms() || ts.terms.includes(d) {
		return d
	}
	var only *Basic
	for _, t := range ts.terms {
		b, _ := Unalias(t.typ).(*Basic)
		if b == nil || b.info&IsNumeric == 0 {
			continue
		}
		if only != nil && !Identical(only, b) {
			return d
		}
		only = b
	}
	if only == nil {
		return d
	}
	return only
}
