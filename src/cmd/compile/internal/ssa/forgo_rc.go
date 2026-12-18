// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssa

// What ssagen and cmd/compile/internal/ssacompile's nogc reference
// counting pass (fgoRC) share: since Go 1.28 the SSA passes live in
// ssacompile, which ssagen does not import, so the records ssagen makes
// while building SSA for the pass to read, and the shadow slots the pass
// reports back to ssagen, live here.

import (
	"sync"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
)

// FgoOwnedCallees maps a callee's symbol name to which of its arguments
// (receiver first) it takes ownership of. ssagen records it as it builds
// each static call, from the parameter tags escape analysis wrote (or
// export data carried).
var FgoOwnedCallees sync.Map

// FgoNoteCallee records the argument ownership of static callee sym,
// whose declared type is t.
func FgoNoteCallee(sym *obj.LSym, t *types.Type) {
	var owned []bool
	any := false
	for _, f := range t.RecvParams() {
		o := types.FgoParamOwned(f)
		owned = append(owned, o)
		any = any || o
	}
	if any {
		FgoOwnedCallees.Store(sym.Name, owned)
	}
}

// FgoCalleeKeeps maps the names of statically called functions to
// what they may do with each parameter (receiver first).
var FgoCalleeKeeps sync.Map

// FgoNoteKeeps records, for a statically called function, what it may do
// with each parameter.
func FgoNoteKeeps(sym *obj.LSym, keeps []FgoKeep) {
	ks := append([]FgoKeep(nil), keeps...)
	FgoCalleeKeeps.Store(sym.Name, ks)
}

// FgoKeep is what a function may do with one of its parameters, from
// escape analysis.
type FgoKeep struct {
	Heap, Callee, Mutator, Result bool
}

// FgoShadowSlots maps a function (*ir.Func) to the shadow slots its
// reference counting uses, for ssagen to describe in FUNCDATA_FgoShadow.
var FgoShadowSlots sync.Map

// FgoShadow lists a function's shadow slots: those holding owned nogc
// pointers (released on unwind) and those holding reuse tokens (whose
// memory is freed on unwind).
type FgoShadow struct {
	Owned, Tokens, Bufs []*ir.Name
}

// FgoTakeShadowSlots returns and forgets the shadow slots recorded for fn.
func FgoTakeShadowSlots(fn *ir.Func) FgoShadow {
	v, ok := FgoShadowSlots.LoadAndDelete(fn)
	if !ok {
		return FgoShadow{}
	}
	return v.(FgoShadow)
}
